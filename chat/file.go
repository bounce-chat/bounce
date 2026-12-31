package chat

import (
	"bytes"
	crand "crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/ioutil"
	"os"
	"slices"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// forgetDownloadProgress drops a file's progress once it is complete, abandoned or cancelled, so the map only holds
// downloads that are under way
func (b *Bounce) forgetDownloadProgress(fileID ID) {
	b.files.fileDataDownloadedMutex.Lock()
	delete(b.files.fileDataDownloaded, fileID)
	b.files.fileDataDownloadedMutex.Unlock()
}

// chunksFor is the number of chunks a file of the given size is split into
func chunksFor(size int64) int64 {
	return (size + int64(fileChunkSize) - 1) / int64(fileChunkSize)
}

// downloadedBytes is how much of a file its downloaded chunks amount to.  Every chunk is a full chunk except the last,
// which is whatever the size leaves over, a full chunk when the size is an exact multiple.
func downloadedBytes(f file, chunks []chunk) int64 {
	last := chunksFor(f.Size) - 1
	downloaded := int64(0)
	for _, c := range chunks {
		if !c.Downloaded {
			continue
		}
		if int64(c.Index) == last {
			downloaded += f.Size - last*int64(fileChunkSize)
		} else {
			downloaded += int64(fileChunkSize)
		}
	}
	return downloaded
}

const EmbeddedFileLimit = 1024 * 1024 * 20 // 20MiB
const fileChunkSize = 1024 * 1024          // 1MiB

const downloadExtension = ".bouncedownload"

// A file being copied into the blobs directory has this in front of a random name until its ID is known
const copyingPrefix = "copying-"

const fileTypeGroupImage = 0
const fileTypeUserImage = 1
const fileTypeMessageAttachment = 2

var ErrFileTooBig = errors.New("file is too large")
var ErrFileEmpty = errors.New("file is empty")
var errFileNotFound = errors.New("file not found")
var errChunkDataNotFound = errors.New("chunk data not found")
var errInvalidImage = errors.New("invalid image data")

type file struct {
	wire.SignedContentFrame `msgpack:",inline" gorm:"embedded"`
	Name                    string
	Type                    int
	AttachedTo              ID
	Hash                    string
	Size                    int64
	HashList                string
	EncryptedHashList       string
	EncryptedDeviceKey      []byte // EncryptedDeviceKey seals the file's chunks for encrypted devices.  Everyone the file is sent to holds it.
	LocalKey                []byte `msgpack:"-"` // LocalKey seals the file in this install's blobs directory.  It is made here and never leaves.
	Path                    string `msgpack:"-" gorm:"not null"`
	Wanted                  bool   `msgpack:"-"`
	Downloaded              bool   `msgpack:"-"`
	Referenced              bool   `msgpack:"-" gorm:"index:idx_file_referenced_author,priority:1"`
	Scope                   int
	Destination             ID
	Author                  ID `gorm:"index:idx_file_referenced_author,priority:2"`
	Timestamp               int64
	Chunks                  []chunk `msgpack:"-"`
}

// A file's ID is generated from the data, by its hashes, and from how it is encrypted, scoped and authored.  What
// the file is attached to and sent towards is left out: the message, group or user that refers to a file names its
// ID in their own content, so the file's ID has to exist before they do.  The signature still covers both fields.
func (f *file) generateID() ID {
	return newContentHasher(typeFile, f.Nonce).
		bytes([]byte(f.Name)).
		int64(int64(f.Type)).
		bytes([]byte(f.Hash)).
		int64(f.Size).
		bytes([]byte(f.HashList)).
		bytes([]byte(f.EncryptedHashList)).
		bytes(f.EncryptedDeviceKey).
		int64(int64(f.Scope)).
		id(f.Author).
		int64(f.Timestamp).
		id(f.Signer).
		generate()
}

func (f *file) BeforeCreate(tx *gorm.DB) error {
	return beforeCreateSignedContent(f, "file")
}

func (f *file) AfterDelete(tx *gorm.DB) error {
	if f.ID == NilID {
		return nil
	}
	if err := tx.Where("file_id = ?", f.ID).Delete(&chunk{}).Error; err != nil {
		return err
	}
	if err := deleteOffersForFile[chunkOffer](tx, f.ID, typeChunkOffer); err != nil {
		return err
	}
	if err := deleteOffersForFile[encryptedChunkOffer](tx, f.ID, typeEncryptedChunkOffer); err != nil {
		return err
	}
	if err := afterDeleteFrame(tx, f.ID, typeFile, true); err != nil {
		return err
	}
	if f.Path == "" {
		return nil
	}

	// A download that was still under way leaves a partial file, which nothing can resume once the record is gone
	platform, _ := tx.Statement.Context.Value(platformContextKey{}).(Platform)
	if f.Wanted && !f.Downloaded {
		removePartialDownload(platform, f.Path)
	}

	// A file in the blobs directory is the engine's own copy and goes with its record
	if platform.IsBlobPath(f.Path) {
		if err := os.Remove(f.Path); err != nil && !os.IsNotExist(err) {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"path":  f.Path,
			}).Warn("error removing file that is being deleted from disk")
		}
		return nil
	}

	// A file anywhere else is where the user keeps it, and stays there.  The platform is told the engine is
	// finished with the location, unless another record is still served from the same place.
	var served int64
	if err := tx.Model(&file{}).Where("path = ?", f.Path).Count(&served).Error; err != nil {
		return err
	}
	if served == 0 && platform.Files != nil {
		if err := platform.Files.Release(f.Path); err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"path":  f.Path,
			}).Warn("error releasing the location of a file that is being deleted")
		}
	}

	return nil
}

func (f *file) getScope(_ ID) int { return f.Scope }
func (f *file) getDestination(myID ID) ID {
	if f.Scope == scopeSync {
		return myID
	}
	if f.Scope == scopeUser {
		return xor(f.Destination, myID)
	}
	return f.Destination
}
func (f *file) FrameType() uint16   { return typeFile }
func (f *file) getAuthor() ID       { return f.Author }
func (f *file) getTimestamp() int64 { return f.Timestamp }

func (b *Bounce) validateFileOrChunkScope(peer ID, frameType uint16, frameID ID, scope int, destination, author ID, allowGlobalReseed bool, allowGroupImageID ID) bool {
	ackNonBlockedPeer := func() {
		if peerDev, ok := b.getDeviceByID(peer); ok && !b.blockedUser(peerDev.UserID) {
			go b.sendAck(peer, frameType, frameID)
		}
	}
	switch scope {
	case scopeSync:
		return author == b.currentUserID()
	case scopeUser:
		return author == b.currentUserID() || xor(destination, author) == b.currentUserID()
	case scopeGlobal:
		if !allowGlobalReseed {
			return destination == author
		}
		return author == b.currentUserID() || destination == author || destination == b.currentUserID() || b.usersShareGroup(author, destination)
	case scopeGroup:
		gs, err := b.currentGroupState(destination)
		if err != nil {
			return false
		}
		if !gs.isMember(author) {
			ackNonBlockedPeer()
			return false
		}
		return true
	case scopeGroupWithInvites:
		gs, err := b.currentGroupState(destination)
		if err != nil {
			return false
		}
		if allowGroupImageID != NilID {
			return gs.isMember(author) || slices.Contains(gs.images, allowGroupImageID)
		}
		if !gs.isMember(author) && !gs.isInvited(author) {
			ackNonBlockedPeer()
			return false
		}
		return true
	default:
		return false
	}
}

func (b *Bounce) handleFile(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	b.files.fileMutex.Lock()
	defer b.files.fileMutex.Unlock()

	lockedReferrer := false
	defer func() {
		if lockedReferrer {
			b.files.fileReferrerMutex.Unlock()
		}
	}()

	return ingestSignedFrame[file](b, peer, payload, sig, signedIngestOpts[file]{
		name:                 "file",
		frameType:            typeFile,
		revokedTimestampZero: true,
		checkAuthor:          func(f *file) ID { return f.Author },
		validate: func(f *file) ingestAction {
			if len(f.HashList) == 0 || f.Size <= 0 {
				return ingestDrop
			}
			switch f.Type {
			case fileTypeGroupImage:
				if f.Scope != scopeGroupWithInvites || !f.embedded() {
					return ingestDrop
				}
			case fileTypeUserImage:
				if f.Scope != scopeGlobal || !f.embedded() {
					return ingestDrop
				}
			case fileTypeMessageAttachment:
				if f.Scope != scopeSync && f.Scope != scopeUser && f.Scope != scopeGroup {
					return ingestDrop
				}
			default:
				return ingestDrop
			}
			if !b.validateFileOrChunkScope(peer, typeFile, f.ID, f.Scope, f.Destination, f.Author, false, f.ID) {
				return ingestDrop
			}

			encryptedHashes := make(map[int]string)
			for i, h := range strings.Split(f.EncryptedHashList, ",") {
				encryptedHashes[i] = h
			}
			chunkList := strings.Split(f.HashList, ",")
			if len(chunkList) > 1024*1024 || int64(len(chunkList)) != chunksFor(f.Size) {
				return ingestDrop
			}
			if f.EncryptedHashList != "" && len(encryptedHashes) != len(chunkList) {
				return ingestDrop
			}
			for i, chunkHash := range chunkList {
				if !isLowerHexHash(chunkHash) {
					return ingestDrop
				}
				hashBytes, err := hex.DecodeString(chunkHash)
				if err != nil {
					return ingestDrop
				}
				var chunkID ID
				copy(chunkID[:], hashBytes)
				f.Chunks = append(f.Chunks, chunk{
					ID:            xor(f.ID, chunkID),
					Hash:          chunkHash,
					EncryptedHash: encryptedHashes[i],
					Index:         i,
				})
			}
			if f.embedded() {
				f.Path = b.platform.ConfigDirectory + "/blobs/" + f.ID.String()
				f.LocalKey = newLocalKey()
			}

			b.files.fileReferrerMutex.Lock()
			lockedReferrer = true
			f.Referenced = b.fileHasReferrer(*f)
			if !f.Referenced && countRows[file](b.database, "referenced = ? AND author = ?", false, f.Author) >= b.limits.getMaximumUnreferencedFilesPerAuthor() {
				log.WithFields(log.Fields{"id": f.ID, "author": f.Author, "peer": peer}).Warn("ignoring unreferenced file because author reached unreferenced file cap")
				return ingestDrop
			}
			if f.Referenced && f.embedded() {
				f.Wanted = true
			}
			return ingestAccept
		},
		onSaved: func(f *file) {
			if lockedReferrer {
				b.files.fileReferrerMutex.Unlock()
				lockedReferrer = false
			}
			if f.Wanted {
				b.background(func() { b.startEmbeddedFileDownload(*f) })
			}
		},
	})
}

func (f *file) embedded() bool {
	return f.Size <= EmbeddedFileLimit
}

func (b *Bounce) feedChunkOffersToEngine(fileID ID, c chunk) {
	for _, co := range findAll[chunkOffer](b.database, "file_id = ? AND hash = ?", fileID, c.Hash) {
		b.addChunkOfferToChunkEngine(&co)
	}
	if c.EncryptedHash != "" {
		for _, eco := range findAll[encryptedChunkOffer](b.database, "hash = ?", c.EncryptedHash) {
			b.addEncryptedChunkOfferToChunkEngine(&eco)
		}
	}
}

// startEmbeddedFileDownload fills an embedded file from local chunks (only for our own files, e.g. sync devices)
// or feeds any chunk offers that arrived before the file became wanted into the chunk engine.  A file can have
// many chunks, so this stops between two of them when the engine does.
func (b *Bounce) startEmbeddedFileDownload(f file) {
	for _, c := range f.Chunks {
		select {
		case <-b.lifecycle.done:
			return
		default:
		}
		var data []byte
		err := errChunkDataNotFound
		if f.Author == b.currentUserID() {
			data, err = b.getChunkData(c.Hash)
		}
		if err == nil {
			c.Data = data
			b.writeChunkToDisk(c)
		} else {
			b.feedChunkOffersToEngine(f.ID, c)
		}
	}
}

// fileHasReferrer reports whether a stored message, user record, or applied group state references f.
// It queries SQLite directly and must not acquire consensus or handler locks because callers hold fileReferrerMutex.
func (b *Bounce) fileHasReferrer(f file) bool {
	switch f.Type {
	case fileTypeMessageAttachment:
		if f.AttachedTo == NilID {
			return false
		}
		var messageCount int64
		switch f.Scope {
		case scopeGroup:
			err := b.database.Model(&groupMessage{}).
				Where("id = ? AND author = ? AND destination = ?", f.AttachedTo, f.Author, f.Destination).
				Count(&messageCount).Error
			mustDB(err, "database error checking group message referrer for file")
		case scopeUser, scopeSync:
			err := b.database.Model(&directMessage{}).
				Where("id = ? AND author = ? AND xor = ?", f.AttachedTo, f.Author, f.Destination).
				Count(&messageCount).Error
			mustDB(err, "database error checking direct message referrer for file")
		default:
			return false
		}
		if messageCount == 0 {
			return false
		}

		var imageCount int64
		err := b.database.Model(&imageAttachment{}).
			Where("file_id = ? AND message_id = ?", f.ID, f.AttachedTo).
			Count(&imageCount).Error
		mustDB(err, "database error checking image attachment referrer for file")
		if imageCount > 0 {
			return true
		}

		var fileCount int64
		err = b.database.Model(&fileAttachment{}).
			Where("file_id = ? AND message_id = ?", f.ID, f.AttachedTo).
			Count(&fileCount).Error
		mustDB(err, "database error checking file attachment referrer for file")
		return fileCount > 0

	case fileTypeUserImage:
		var u user
		err := b.database.Select("images").Where("id = ?", f.Author).Take(&u).Error
		if err == nil {
			if slices.Contains(u.images(), f.ID) {
				return true
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithError(err).Fatal("database error checking user referrer for image file")
		}

		var updateCount int64
		err = b.database.Model(&updateUser{}).
			Where("target = ? AND type = ? AND data = ?", f.Author, updateUserTypeUpdateImage, f.ID[:]).
			Count(&updateCount).Error
		mustDB(err, "database error checking update user referrer for image file")
		return updateCount > 0

	case fileTypeGroupImage:
		var g group
		err := b.database.Select("images").Where("id = ?", f.Destination).Take(&g).Error
		if err == nil {
			images, _ := parseIDList(g.Images)
			if slices.Contains(images, f.ID) {
				return true
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithError(err).Fatal("database error checking group referrer for image file")
		}

		var gc groupCreation
		err = b.database.Select("data").Where("id = ?", f.Destination).Take(&gc).Error
		if err == nil {
			var initialGroup group
			if unmarshalErr := unmarshalMsgpack(gc.Data, &initialGroup); unmarshalErr == nil {
				images, _ := parseIDList(initialGroup.Images)
				if slices.Contains(images, f.ID) {
					return true
				}
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithError(err).Fatal("database error checking group creation referrer for image file")
		}

		var updateCount int64
		err = b.database.Model(&updateGroup{}).
			Where("target = ? AND type = ? AND data = ? AND applied = ?", f.Destination, updateGroupTypeSetImage, f.ID[:], true).
			Count(&updateCount).Error
		mustDB(err, "database error checking update group referrer for image file")
		return updateCount > 0

	default:
		return false
	}
}

// activateReferencedFile promotes a previously stored unreferenced file once its referrer has been persisted,
// and starts downloading it if it is an embedded file.
func (b *Bounce) activateReferencedFile(fileID ID) {
	if fileID == NilID {
		return
	}

	var f file
	startDownload := false

	b.files.fileReferrerMutex.Lock()
	err := b.database.Preload("Chunks").Where("id = ? AND referenced = ?", fileID, false).First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		b.files.fileReferrerMutex.Unlock()
		return
	}
	if err != nil {
		b.files.fileReferrerMutex.Unlock()
		log.WithError(err).Fatal("database error looking up unreferenced file to activate")
	}
	if !b.fileHasReferrer(f) {
		b.files.fileReferrerMutex.Unlock()
		return
	}

	updates := map[string]any{"referenced": true}
	if f.embedded() && !f.Downloaded {
		f.Wanted = true
		updates["wanted"] = true
		startDownload = true
	}
	err = b.database.Model(&file{}).Where("id = ?", f.ID).Updates(updates).Error
	b.files.fileReferrerMutex.Unlock()
	mustDB(err, "database error activating referenced file")

	if startDownload {
		b.background(func() { b.startEmbeddedFileDownload(f) })
	}
}

func (b *Bounce) activateReferencedAttachments(images []imageAttachment, files []fileAttachment) {
	for _, ia := range images {
		b.activateReferencedFile(ia.FileID)
	}
	for _, fa := range files {
		b.activateReferencedFile(fa.FileID)
	}
}

// pruneUnreferencedFiles drops file records (along with their chunks and chunk offers via AfterDelete)
// that never received a matching referrer within unreferencedFileLifetime.
func (b *Bounce) pruneUnreferencedFiles() {
	cutoff := time.Now().Unix() - int64(b.limits.getUnreferencedFileLifetime().Seconds())
	var ids []ID
	err := b.database.Model(&file{}).
		Where("referenced = ? AND saved_at < ?", false, cutoff).
		Pluck("id", &ids).Error
	mustDB(err, "database error finding unreferenced files to prune")

	for _, id := range ids {
		var f file
		startDownload := false

		b.files.fileReferrerMutex.Lock()
		err := b.database.Preload("Chunks").Where("id = ? AND referenced = ?", id, false).First(&f).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			b.files.fileReferrerMutex.Unlock()
			continue
		}
		if err != nil {
			b.files.fileReferrerMutex.Unlock()
			log.WithError(err).Fatal("database error reloading unreferenced file to prune")
		}

		if b.fileHasReferrer(f) {
			updates := map[string]any{"referenced": true}
			if f.embedded() && !f.Downloaded {
				f.Wanted = true
				updates["wanted"] = true
				startDownload = true
			}
			err = b.database.Model(&file{}).Where("id = ?", f.ID).Updates(updates).Error
			b.files.fileReferrerMutex.Unlock()
			mustDB(err, "database error promoting referenced file during prune")
			if startDownload {
				b.background(func() { b.startEmbeddedFileDownload(f) })
			}
			continue
		}

		err = deleteEach[file](b.database, "id = ?", f.ID)
		b.files.fileReferrerMutex.Unlock()
		if err != nil {
			log.WithFields(log.Fields{
				"id":    f.ID,
				"error": err.Error(),
			}).Error("error pruning unreferenced file")
		}
	}
}

type chunkOffer struct {
	wire.SignedBase `msgpack:",inline" gorm:"embedded"`
	Scope           int `gorm:"index:idx_chunk_offers_scope_dest"`
	Destination     ID  `gorm:"index:idx_chunk_offers_scope_dest"`
	Author          ID  `gorm:"index"`
	FileID          ID
	Hash            string
	Location        ID
	Timestamp       int64
	LastRequestTime int64 `msgpack:"-"`
}

func (co *chunkOffer) BeforeCreate(tx *gorm.DB) error { co.SavedAt = time.Now().Unix(); return nil }

func (co *chunkOffer) AfterDelete(tx *gorm.DB) error {
	return afterDeleteFrame(tx, co.ID, typeChunkOffer, true)
}

func (co *chunkOffer) getScope(_ ID) int { return co.Scope }
func (co *chunkOffer) getDestination(myID ID) ID {
	if co.Scope == scopeSync {
		return myID
	}
	if co.Scope == scopeUser {
		return xor(co.Destination, myID)
	}
	return co.Destination
}
func (co *chunkOffer) FrameType() uint16   { return typeChunkOffer }
func (co *chunkOffer) getAuthor() ID       { return co.Author }
func (co *chunkOffer) getTimestamp() int64 { return co.Timestamp }

func (b *Bounce) handleChunkOffer(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	b.files.chunkOfferMutex.Lock()
	defer b.files.chunkOfferMutex.Unlock()

	return ingestSignedFrame[chunkOffer](b, peer, payload, sig, signedIngestOpts[chunkOffer]{
		name:                 "chunk offer",
		frameType:            typeChunkOffer,
		skipContentID:        true,
		revokedTimestampZero: true,
		checkAuthor:          func(co *chunkOffer) ID { return co.Author },
		validate: func(co *chunkOffer) ingestAction {
			if !b.validateFileOrChunkScope(peer, typeChunkOffer, co.ID, co.Scope, co.Destination, co.Author, true, NilID) {
				return ingestDrop
			}
			return ingestAccept
		},
		onSaved: func(co *chunkOffer) {
			var chunks []chunk
			mustDB(b.database.Select("id", "downloaded").Where("file_id = ? AND hash = ?", co.FileID, co.Hash).Find(&chunks).Error, "database error looking up chunks")
			for _, c := range chunks {
				if !c.Downloaded {
					b.addChunkOfferToChunkEngine(co)
					return
				}
			}
		},
	})
}

type chunkRequest struct {
	FileID ID
	Hash   string
}

func (cr *chunkRequest) FrameType() uint16 {
	return typeChunkRequest
}

func (b *Bounce) handleChunkRequest(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	// Unmarshal the request
	var cr chunkRequest
	err := unmarshalMsgpack(payload, &cr)
	if err != nil {
		log.WithError(err).Error("error unmarshalling chunk request")
		return nil, false
	}

	// Make sure we aren't currently writing or queued to write this data to this peer already
	writingKey := peer.String() + cr.FileID.String() + cr.Hash
	b.files.writingChunkMutex.Lock()
	if b.files.writingChunk == nil {
		b.files.writingChunk = map[string]bool{}
	}
	if _, alreadyWriting := b.files.writingChunk[writingKey]; alreadyWriting {
		log.WithFields(log.Fields{
			"peer":    peer,
			"file_id": cr.FileID,
			"hash":    cr.Hash,
		}).Debug("ignoring chunk request that is already queued")
		b.files.writingChunkMutex.Unlock()
		return nil, false
	} else {
		b.files.writingChunk[writingKey] = true
		b.files.writingChunkMutex.Unlock()
		defer func() {
			b.files.writingChunkMutex.Lock()
			delete(b.files.writingChunk, writingKey)
			b.files.writingChunkMutex.Unlock()
		}()
	}

	if b.encrypted {
		// Make sure the chunk string is safe to pass to the filesystem call
		if !isLowerHexHash(cr.Hash) {
			log.WithField("chunk", cr.Hash).Error("refusing to attempt filesystem read for encrypted chunk in unexpected format")
			return nil, false
		}

		var srs []encryptedChunkStorageRequest
		err = b.database.Preload(clause.Associations).Where("hash = ?", cr.Hash).Find(&srs).Error
		mustDB(err, "database error looking up encrypted chunk storage requests")

		allowed := false
		for _, sr := range srs {
			for _, r := range sr.RecipientUsers {
				if b.peerCanReadLabel(peer, r.Label) {
					allowed = true
					break
				}
			}
			if allowed {
				break
			}
		}

		if !allowed {
			log.WithFields(log.Fields{
				"peer": peer,
				"hash": cr.Hash,
			}).Warn("peer requested encrypted chunk they are not allowed to have")
			return nil, false
		}

		chunkData, err := ioutil.ReadFile(b.platform.ConfigDirectory + "/blobs/" + cr.Hash)
		if err == nil {
			b.sendDirect(peer, &chunk{Data: chunkData})
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"hash":  cr.Hash,
				"peer":  peer,
			}).Warn("error getting requested encrypted chunk")
			b.sendDirect(peer, &chunkUnavailable{Hash: cr.Hash})
		}
	} else {
		b.contacts.encryptedDeviceCacheMutex.Lock()
		encryptedUserID, encryptedPeer := b.contacts.encryptedDeviceCache[peer]
		b.contacts.encryptedDeviceCacheMutex.Unlock()

		if encryptedPeer {
			if b.blockedUser(encryptedUserID) {
				return nil, false
			}
			var candidates []chunk
			if err := b.database.Where("encrypted_hash = ? AND downloaded = ?", cr.Hash, true).Find(&candidates).Error; err != nil || len(candidates) == 0 {
				log.WithField("encrypted_hash", cr.Hash).Warn("could not find chunk by encrypted hash")
				b.sendDirect(peer, &chunkUnavailable{Hash: cr.Hash})
				return nil, false
			}
			allowedFiles := b.getFilesUserCanHaveViaEncryptedDevice(encryptedUserID)
			allowed := make(map[ID]bool, len(allowedFiles))
			for _, fID := range allowedFiles {
				allowed[fID] = true
			}
			var c chunk
			var f file
			found := false
			for _, candidate := range candidates {
				if !allowed[candidate.FileID] {
					continue
				}
				if err := b.database.Take(&f, "id = ?", candidate.FileID).Error; err == nil {
					c = candidate
					found = true
					break
				}
			}
			if !found {
				log.WithFields(log.Fields{
					"peer": peer,
					"hash": cr.Hash,
				}).Warn("encrypted peer requested chunk they are not allowed to have")
				return nil, false
			}

			plaintextData, err := b.readChunkFromFile(f, c)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
					"hash":  c.Hash,
					"peer":  peer,
				}).Warn("error getting requested chunk")
				b.sendDirect(peer, &chunkUnavailable{Hash: cr.Hash})
				return nil, false
			}

			gcm, err := protocolSuite.Symmetric.NewAEAD(f.EncryptedDeviceKey)
			if err != nil {
				log.WithError(err).Error("error encrypting chunk")
				return nil, false
			}

			indexBytes := encryptedChunkNonce(gcm.NonceSize(), c.Index)
			encryptedData := gcm.Seal(nil, indexBytes, plaintextData, nil)

			b.sendDirect(peer, &chunk{Data: encryptedData})
		} else {
			peerDev, peerKnown := b.getDeviceByID(peer)
			if !peerKnown || peerDev.RevokedAt != 0 || b.blockedUser(peerDev.UserID) {
				log.WithFields(log.Fields{
					"peer":    peer,
					"file_id": cr.FileID,
					"hash":    cr.Hash,
				}).Warn("ignoring chunk request from unknown, revoked, or blocked peer")
				return nil, false
			}

			// Look up the specific file requested and authorize the peer against that file alone
			var f file
			err := b.database.First(&f, "id = ?", cr.FileID).Error
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					log.WithFields(log.Fields{
						"peer":    peer,
						"file_id": cr.FileID,
						"hash":    cr.Hash,
					}).Warn("peer requested chunk for unknown file")
					return nil, false
				}
				log.WithError(err).Fatal("database error looking up file for chunk request")
			}

			if !slices.Contains(b.getBroadcastScope(&f, false), peer) {
				log.WithFields(log.Fields{
					"peer":    peer,
					"file_id": cr.FileID,
					"hash":    cr.Hash,
				}).Warn("peer requested chunk they are not allowed to have")
				return nil, false
			}

			chunkData, err := b.getFileChunkData(f, cr.Hash)
			if err == nil {
				b.sendDirect(peer, &chunk{FileID: cr.FileID, Data: chunkData})
			} else {
				log.WithFields(log.Fields{
					"error":   err.Error(),
					"file_id": cr.FileID,
					"hash":    cr.Hash,
					"peer":    peer,
				}).Warn("error getting requested chunk")
				b.sendDirect(peer, &chunkUnavailable{FileID: cr.FileID, Hash: cr.Hash})
			}
		}
	}

	return nil, false
}

// createEmptyFile creates the file at a location, or empties the one already there, and returns it open for writing
func (b *Bounce) createEmptyFile(location string) (*os.File, error) {
	fh, err := b.platform.Files.Create(location)
	if err != nil {
		return nil, err
	}
	err = fh.Truncate(0)
	if err != nil {
		fh.Close()
		return nil, err
	}
	return fh, nil
}

func (b *Bounce) readChunkFromFile(f file, c chunk) ([]byte, error) {
	filename := f.Path
	if !f.Downloaded {
		filename = b.platform.Files.Partial(f.Path)
	}
	fh, err := b.platform.Files.Open(filename)
	if err != nil {
		log.WithFields(log.Fields{
			"file_id": c.FileID,
			"path":    f.Path,
			"error":   err.Error(),
		}).Warn("error opening file containing chunk data")
		return nil, err
	}

	// Read exactly this chunk: a single Read may return less than asked for on some storage, which would hash wrong
	start := int64(c.Index) * int64(fileChunkSize)
	want := min(int64(fileChunkSize), f.Size-start)
	if want <= 0 {
		fh.Close()
		log.WithFields(log.Fields{
			"path":  f.Path,
			"index": c.Index,
		}).Warn("chunk index lies beyond the file's size")
		return nil, errChunkDataNotFound
	}
	var data []byte
	if b.platform.IsBlobPath(f.Path) {
		data, err = readSealedChunk(fh, f.LocalKey, c.Index, want)
	} else {
		data = make([]byte, want)
		_, err = fh.ReadAt(data, start)
	}
	fh.Close()
	if err != nil {
		log.WithFields(log.Fields{
			"path":  f.Path,
			"error": err.Error(),
		}).Warn("error reading file containing chunk data")
		return nil, err
	}

	if c.Hash != hashString(protocolSuite.Hash.Sum(data)) {
		log.WithFields(log.Fields{
			"chunk":  c.ID,
			"hash":   c.Hash,
			"actual": hashString(protocolSuite.Hash.Sum(data)),
			"length": len(data),
			"file":   c.FileID,
		}).Warn("chunk data does not match hash")
		return nil, errChunkDataNotFound
	}

	return data, nil
}

func (b *Bounce) getFileChunkData(f file, hash string) ([]byte, error) {
	var cs []chunk
	err := b.database.Find(&cs, "file_id = ? AND hash = ? AND downloaded = ?", f.ID, hash, true).Error
	mustDB(err, "database error looking up file chunks")

	for _, c := range cs {
		data, err := b.readChunkFromFile(f, c)
		if err == nil {
			return data, nil
		}
	}

	return []byte{}, errChunkDataNotFound
}

func (b *Bounce) getChunkData(hash string) ([]byte, error) {
	// Find all the possible chunks with the data that is being requested
	var cs []chunk
	err := b.database.Find(&cs, "hash = ? AND downloaded = ?", hash, true).Error
	mustDB(err, "database error looking up chunks")

	for _, c := range cs {
		// Find the file that this chunk is a part of
		var f file
		err = b.database.Select("path", "size", "downloaded", "local_key").Where("id = ?", c.FileID).First(&f).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Another file may hold the same chunk, so look at the next copy rather than giving up
			log.WithFields(log.Fields{
				"file_id":  c.FileID,
				"chunk_id": c.ID,
			}).Warn("chunk belongs to a file we no longer have")
			continue
		} else if err != nil {
			log.WithError(err).Fatal("database error looking up file")
		}

		data, err := b.readChunkFromFile(f, c)
		if err == nil {
			return data, nil
		}
	}

	return []byte{}, errChunkDataNotFound
}

func isLowerHexHash(s string) bool {
	if len(s) != hex.EncodedLen(protocolSuite.Hash.Size()) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

type chunk struct {
	ID            ID     `gorm:"primary_key;" msgpack:"-"`
	FileID        ID     `msgpack:"-" gorm:"index"`
	Hash          string `msgpack:"-" gorm:"index"`
	EncryptedHash string `msgpack:"-"`
	Index         int    `msgpack:"-"`
	Downloaded    bool   `msgpack:"-"`
	Data          []byte `gorm:"-"`
}

func (c *chunk) FrameType() uint16 {
	return typeChunk
}

func (c *chunk) RawPayload() []byte {
	if c.FileID == NilID {
		return c.Data
	}
	out := make([]byte, len(c.FileID)+len(c.Data))
	copy(out, c.FileID[:])
	copy(out[len(c.FileID):], c.Data)
	return out
}

func (b *Bounce) handleChunk(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	b.files.chunkMutex.Lock()
	defer b.files.chunkMutex.Unlock()

	var fileID ID
	var hash string

	// Decrypt the data if this peer is encrypted; otherwise the frame is prefixed with the file ID
	encryptedPeer := b.isEncryptedDevice(peer)
	if encryptedPeer {
		hash = hashString(protocolSuite.Hash.Sum(payload))
		var encryptedChunk chunk
		err := b.database.Where("encrypted_hash = ?", hash).Take(&encryptedChunk).Error
		if err != nil {
			log.WithFields(log.Fields{
				"peer": peer,
				"hash": hash,
			}).Warn("received encrypted chunk not found in database")
			return nil, false
		}

		var f file
		err = b.database.Take(&f, "id = ?", encryptedChunk.FileID).Error
		if err != nil {
			log.WithFields(log.Fields{
				"peer":     peer,
				"hash":     hash,
				"file_id":  encryptedChunk.FileID,
				"chunk_id": encryptedChunk.ID,
			}).Warn("received encrypted chunk without file")
			return nil, false
		}

		gcm, err := protocolSuite.Symmetric.NewAEAD(f.EncryptedDeviceKey)
		if err != nil {
			log.WithError(err).Error("error creating gcm")
			return nil, false
		}

		indexBytes := encryptedChunkNonce(gcm.NonceSize(), encryptedChunk.Index)

		decrypted, err := gcm.Open(nil, indexBytes, payload, nil)
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"peer":     peer,
				"hash":     hash,
				"file_id":  encryptedChunk.FileID,
				"chunk_id": encryptedChunk.ID,
			}).Error("error decrypting chunk")
			return nil, false
		}

		fileID = encryptedChunk.FileID
		payload = decrypted
		hash = hashString(protocolSuite.Hash.Sum(payload))
	} else {
		if len(payload) <= len(ID{}) {
			log.WithFields(log.Fields{
				"peer": peer,
				"size": len(payload),
			}).Warn("ignoring chunk frame too short to carry file ID and data")
			return nil, false
		}
		var err error
		fileID, err = IDFromBytes(payload[:len(ID{})])
		if err != nil {
			log.WithFields(log.Fields{
				"peer":  peer,
				"error": err.Error(),
			}).Warn("ignoring chunk frame with invalid file ID")
			return nil, false
		}
		payload = payload[len(ID{}):]
		hash = hashString(protocolSuite.Hash.Sum(payload))
	}

	// Find any chunks in this file that have this hash and are empty
	var targetChunks []chunk
	err := b.database.Where("file_id = ? AND hash = ? AND downloaded = ?", fileID, hash, false).Find(&targetChunks).Error
	mustDB(err, "database error looking up chunks")
	for _, c := range targetChunks {
		c.Data = payload

		b.writeChunkToDisk(c)
	}
	key := chunkKey{fileID: fileID, hash: hash}
	if !b.chunkWanted(key) {
		b.chunkEngine.completed(key)
	}

	return nil, false
}

// evictOldestChunk deletes every storage request for the oldest downloaded chunk matching the conditions.  The
// rows' delete hook removes the blob and adjusts the storage counter once the last row for the hash is gone, so
// nothing is removed or counted here.  Returns gorm.ErrRecordNotFound when no chunk matches.
func (b *Bounce) evictOldestChunk(query string, args ...interface{}) error {
	var oldest encryptedChunkStorageRequest
	err := b.database.Distinct("hash").Where(query, args...).Order("downloaded_at asc").Limit(1).Take(&oldest).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		log.WithError(err).Fatal("database error looking up encrypted chunk storage request")
	}

	err = deleteEach[encryptedChunkStorageRequest](b.database, "hash = ?", oldest.Hash)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
			"hash":  oldest.Hash,
		}).Error("error deleting storage requests for the oldest downloaded chunk")
		return err
	}
	log.WithField("hash", oldest.Hash).Debug("removed old chunk to free disk space")
	return nil
}

// deleteOldestChunkDownloadedBefore frees the oldest chunk that finished downloading before the given time
func (b *Bounce) deleteOldestChunkDownloadedBefore(before int64) error {
	err := b.evictOldestChunk("downloaded = ? AND downloaded_at < ?", true, before)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		log.Error("unable to find oldest storage request while freeing disk space")
	}
	return err
}

// deleteOldestChunk frees the oldest chunk, preferring ones the owner of this device did not ask to store
func (b *Bounce) deleteOldestChunk() error {
	err := b.evictOldestChunk("downloaded = ? AND owner_requested = ?", true, false)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = b.evictOldestChunk("downloaded = ? AND owner_requested = ?", true, true)
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		log.Error("unable to find oldest storage request while freeing disk space")
	}
	return err
}

func (b *Bounce) chunkStorageWasRequestedByDeviceOwner(hash string) bool {
	var ownerSR encryptedChunkStorageRequest
	err := b.database.Where("hash = ? AND owner_requested = ?", hash, true).Take(&ownerSR).Error
	return err == nil
}

func (b *Bounce) handleEncryptedChunk(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	b.files.chunkMutex.Lock()
	defer b.files.chunkMutex.Unlock()
	b.encryptedHost.chunkRequestMutex.Lock()
	defer b.encryptedHost.chunkRequestMutex.Unlock()

	// Confirm that we have a valid request to store this chunk from this peer
	hash := hashString(protocolSuite.Hash.Sum(payload))
	var ecsr encryptedChunkStorageRequest
	err := b.database.Select("id").Where("hash = ? AND source = ?", hash, peer).Take(&ecsr).Error
	if err != nil {
		log.WithFields(log.Fields{
			"peer": peer,
			"hash": hash,
		}).Error("received chunk without an encrypted chunk storage request")
		return nil, false
	}

	// A chunk we already hold, from another source or a resend, is not written or counted again; the new source's
	// request is just marked downloaded below
	var alreadyStored int64
	err = b.database.Model(&encryptedChunkStorageRequest{}).Where("hash = ? AND downloaded = ?", hash, true).Count(&alreadyStored).Error
	mustDB(err, "database error checking for a stored encrypted chunk")

	// Remove the oldest chunks if we're running out of allocated storage space
	if alreadyStored == 0 && os.Getenv("UNLIMITED_STORAGE") != "true" {
		newData := int64(len(payload))

		for b.getEncryptedBlobStorageSize()+newData > encryptedBlobStorageLimit {
			if b.chunkStorageWasRequestedByDeviceOwner(hash) {
				// Device owners can evict any data when the disk is full
				err := b.deleteOldestChunk()
				if err != nil {
					log.WithField("peer", peer).Error("unable to free enough disk space to write chunk")
					return nil, false
				}
			} else {
				// Other users can only evict old data
				aWeekAgo := time.Now().Add(-7 * 24 * time.Hour).Unix()
				err := b.deleteOldestChunkDownloadedBefore(aWeekAgo)
				if err != nil {
					log.WithField("peer", peer).Error("unable to free enough disk space to write chunk")
					return nil, false
				}
			}
		}
	}

	// Save it to disk
	if alreadyStored == 0 {
		path := b.platform.ConfigDirectory + "/blobs/" + hash
		err = ioutil.WriteFile(path, payload, 0600)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"path":  path,
			}).Error("error writing encrypted chunk data")
			return nil, false
		}
		b.incrementEncryptedBlobStorageSize(int64(len(payload)))
	}

	// Set all of the storage requests as downloaded
	err = b.database.Table("encrypted_chunk_storage_requests").Where("hash = ?", hash).Updates(map[string]interface{}{
		"downloaded":    true,
		"downloaded_at": time.Now().Unix(),
	}).Error
	if err != nil {
		log.WithError(err).Error("database error updating encrypted chunk storage requests")
	}

	// Reuse the existing encrypted chunk offer for this (hash, location) if already stored so connected peers always
	// receive and ack the ID persisted in our database.
	var eco *encryptedChunkOffer
	var existingECO encryptedChunkOffer
	if err = b.database.Where("hash = ? AND location = ?", hash, b.localDeviceID).Take(&existingECO).Error; err == nil {
		eco = &existingECO
	} else {
		eco = &encryptedChunkOffer{
			SignedBase: wire.SignedBase{Signer: b.localDeviceID, ID: NewID()},
			Hash:       hash,
			Location:   b.localDeviceID,
			Timestamp:  time.Now().Unix(),
		}
		sig := b.signFrame(typeEncryptedChunkOffer, marshalPayload(eco))
		if _, err := saveWithSignature(b.database, eco, sig, eco.ID, true, nil); err != nil {
			log.WithError(err).Error("database error creating encrypted chunk offer")
		}
	}
	var srs []encryptedChunkStorageRequest
	err = b.database.Preload(clause.Associations).Where("hash = ?", hash).Find(&srs).Error
	mustDB(err, "database error looking up encrypted chunk storage requests")
	// Offer the chunk to every connected peer that asked for one of the mailboxes it was stored for
	peersToSendTo := map[ID]bool{}
	for _, sr := range srs {
		for _, r := range sr.RecipientUsers {
			b.encryptedHost.peerMailboxLabelsMutex.Lock()
			for peerID, labels := range b.encryptedHost.peerMailboxLabels {
				if labels[string(r.Label)] {
					peersToSendTo[peerID] = true
				}
			}
			b.encryptedHost.peerMailboxLabelsMutex.Unlock()
		}
	}
	for peerID := range peersToSendTo {
		rd := b.getRemoteDevice(peerID)
		if rd.ConnectedSockets() > 0 {
			go b.sendDirect(peerID, eco)
		}
	}

	b.wakeEncryptedChunkRequests()

	return nil, false
}

func (b *Bounce) writeChunkToDisk(c chunk) {
	b.files.chunkWritingMutex.Lock()
	defer b.files.chunkWritingMutex.Unlock()

	// Find the file that contains this chunk
	var f file
	err := b.database.Select("path", "size", "hash", "wanted", "local_key").Where("id = ?", c.FileID).First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithField("file_id", c.FileID).Warn("file not found for chunk")
		return
	} else if err != nil {
		log.WithError(err).Fatal("database error looking up file")
	}
	if !f.Wanted {
		return
	}
	if f.Path == "" {
		log.WithField("file_id", c.FileID).Warn("refusing to write to file with empty path")
		return
	}

	// Every chunk is a full chunk except the last, which is what the size leaves over.  A chunk of any other length
	// would not sit where the next one expects it to end.
	start := int64(c.Index) * int64(fileChunkSize)
	if int64(len(c.Data)) != min(int64(fileChunkSize), f.Size-start) {
		log.WithFields(log.Fields{
			"file_id":  c.FileID,
			"chunk_id": c.ID,
		}).Warn("ignoring chunk that is not the length its place in the file calls for")
		return
	}

	// A download is written where the platform keeps one until it is complete, which is beside the destination when
	// it can be and the destination itself when it cannot
	partial := b.platform.Files.Partial(f.Path)
	fh, err := b.platform.Files.Create(partial)
	if err != nil {
		log.WithFields(log.Fields{
			"path":  f.Path,
			"error": err.Error(),
		}).Warn("error opening file for writing chunk data")
		return
	}
	defer fh.Close()

	if b.platform.IsBlobPath(f.Path) {
		err = writeSealedChunk(fh, f.LocalKey, c.Index, c.Data)
	} else {
		_, err = fh.WriteAt(c.Data, start)
	}
	if err != nil {
		log.WithFields(log.Fields{
			"path":  f.Path,
			"error": err.Error(),
		}).Warn("error writing file containing chunk data")
		return
	}
	fh.Close()

	// A chunk's bytes count towards progress once, however many times a copy of it arrives
	var alreadyHad int64
	b.database.Model(&chunk{}).Where("id = ? AND downloaded = ?", c.ID, true).Count(&alreadyHad)
	if !f.embedded() && alreadyHad == 0 {
		b.files.fileDataDownloadedMutex.Lock()
		if b.files.fileDataDownloaded == nil {
			b.files.fileDataDownloaded = map[ID]int64{}
		}
		progress, _ := b.files.fileDataDownloaded[c.FileID]
		progress += int64(len(c.Data))
		b.files.fileDataDownloaded[c.FileID] = progress
		b.files.fileDataDownloadedMutex.Unlock()
		b.emit(FileDownloadProgress{ID: c.FileID, Progress: float64(progress) / float64(f.Size)})
	}

	// Update the download status
	err = b.database.Model(&c).Update("downloaded", true).Error
	if err != nil {
		log.WithError(err).Error("database error updating chunk data")
	}

	// Offer this chunk
	b.offerChunk(c)

	// Mark the file as downloaded if this was the last chunk to get
	var otherEmptyChunks []chunk
	err = b.database.Where("file_id = ? AND downloaded = ?", c.FileID, false).Find(&otherEmptyChunks).Error
	mustDB(err, "database error checking for remaining empty chunks")
	if len(otherEmptyChunks) == 0 {
		_, hash := b.hashFileAt(f, partial)
		if hash != f.Hash {
			log.WithFields(log.Fields{
				"file_id":  c.FileID,
				"expected": f.Hash,
				"actual":   hash,
				"path":     partial,
			}).Error("downloaded file does not have expected hash, giving up on it")

			err = b.database.Table("files").Where("id = ?", c.FileID).Update("wanted", false).Error
			mustDB(err, "database error giving up on a corrupt file")
			b.forgetDownloadProgress(c.FileID)

			err = b.platform.Files.Remove(partial)
			if err != nil {
				log.WithFields(log.Fields{
					"path":  partial,
					"error": err.Error(),
				}).Warn("error removing corrupt download")
			}

			return
		}

		if partial != f.Path {
			err = b.platform.Files.Rename(partial, f.Path)
			if err != nil {
				log.WithError(err).Error("error renaming completed file")
				return
			}
		}

		err = b.database.Table("files").Where("id = ?", c.FileID).Update("downloaded", true).Error
		mustDB(err, "database error setting file as downloaded")
		b.forgetDownloadProgress(c.FileID)

		b.emit(FileCompleted{ID: c.FileID})
	}
}

// Creating a file we author is two steps.  Preparing it reads or hashes the data, generates the file's ID from it
// and writes the blob, so everything that can go wrong with the data goes wrong before anything refers to the file.
// Publishing it then names what it is attached to, signs it, stores it and sends it.  The split exists because a
// file's ID appears in the content of whatever carries it, a message or a group or user record, so that content
// cannot be built until the file has its ID, and the file cannot be published until that content exists.

// prepareEmbeddedFile prepares a file from data held in memory, which is embedded in the blobs directory
func (b *Bounce) prepareEmbeddedFile(data []byte, scope int, fileType int) (*file, error) {
	return b.prepareEmbeddedFileForAuthor(b.currentUserID(), data, scope, fileType)
}

// prepareEmbeddedFileForAuthor is prepareEmbeddedFile with an explicit author ID, used during SetProfile before the
// profile row exists in the database for currentUserID to look up.
func (b *Bounce) prepareEmbeddedFileForAuthor(author ID, data []byte, scope int, fileType int) (*file, error) {
	if len(data) > EmbeddedFileLimit {
		return nil, ErrFileTooBig
	}
	if len(data) == 0 {
		return nil, ErrFileEmpty
	}

	key := make([]byte, protocolSuite.Symmetric.KeySize())
	crand.Read(key)
	hash := protocolSuite.Hash.Sum(data)
	chunks, hashList, encryptedHashList := splitChunks(NilID, data, key)

	f := &file{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Type: fileType,
		Hash:               hashString(hash),
		EncryptedDeviceKey: key,
		LocalKey:           newLocalKey(),
		Size:               int64(len(data)),
		Wanted:             true,
		Downloaded:         true,
		Referenced:         true,
		Scope:              scope,
		Timestamp:          time.Now().Unix(),
		Author:             author,
		HashList:           hashList,
		EncryptedHashList:  encryptedHashList,
		Chunks:             chunks,
	}
	f.Signer = b.localDeviceID
	f.ID = f.generateID()
	f.Path = b.platform.ConfigDirectory + "/blobs/" + f.ID.String()
	bindChunksToFile(f)

	sealed, err := sealBlob(f.LocalKey, data)
	if err != nil {
		return nil, err
	}
	err = os.WriteFile(f.Path, sealed, 0600)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// prepareSeededFile prepares a file that stays where it is on disk and is served from there.  The whole file is
// read to hash it, which is what makes the ID, so this takes as long as reading the file does.
func (b *Bounce) prepareSeededFile(path string, scope int, fileType int) (*file, error) {
	fh, err := b.platform.Files.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()

	info, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 {
		return nil, ErrFileEmpty
	}

	chunks := []chunk{}
	hashList := []string{}
	hasher := newHasher()
	read := int64(0)
	for i := 0; read < info.Size(); i++ {
		// Exactly a chunk, or what is left: a single Read may return less on some storage and would hash wrong
		chunkData := make([]byte, min(int64(fileChunkSize), info.Size()-read))
		if _, err := io.ReadFull(fh, chunkData); err != nil {
			return nil, err
		}
		read += int64(len(chunkData))

		hasher.Write(chunkData)
		chunkHash := hashString(protocolSuite.Hash.Sum(chunkData))
		chunks = append(chunks, chunk{Hash: chunkHash, Index: i, Downloaded: true})
		hashList = append(hashList, chunkHash)
	}
	allDataHash := hasher.Sum(nil)

	f := &file{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Type: fileType,
		Path:       path,
		Hash:       hashString(allDataHash),
		Size:       info.Size(),
		Wanted:     true,
		Downloaded: true,
		Referenced: true,
		Scope:      scope,
		Timestamp:  time.Now().Unix(),
		Author:     b.currentUserID(),
		HashList:   strings.Join(hashList, ","),
		Chunks:     chunks,
	}
	f.Signer = b.localDeviceID
	f.ID = f.generateID()
	bindChunksToFile(f)
	return f, nil
}

// prepareCopiedFile prepares a file too large to embed whose source cannot be served from later.  The data is copied
// into the blobs directory, sealed, in the same pass that hashes it, under a temporary name because the file has no
// ID until its last byte has been read, and it is served from that copy.
func (b *Bounce) prepareCopiedFile(source io.Reader, scope int, fileType int) (*file, error) {
	blobs := b.platform.ConfigDirectory + "/blobs/"
	copying, err := os.CreateTemp(blobs, copyingPrefix+"*")
	if err != nil {
		return nil, err
	}
	localKey := newLocalKey()
	blob, err := blobCipher(localKey)
	if err != nil {
		copying.Close()
		os.Remove(copying.Name())
		return nil, err
	}

	chunks := []chunk{}
	hashList := []string{}
	hasher := newHasher()
	size := int64(0)
	chunkData := make([]byte, fileChunkSize)
	for i := 0; ; i++ {
		// Exactly a chunk, or what is left: a single Read may return less and would hash wrong
		read, err := io.ReadFull(source, chunkData)
		if read > 0 {
			_, writeErr := copying.Write(sealChunk(blob, i, chunkData[:read]))
			if writeErr != nil {
				copying.Close()
				os.Remove(copying.Name())
				return nil, writeErr
			}
			size += int64(read)

			hasher.Write(chunkData[:read])
			chunkHash := hashString(protocolSuite.Hash.Sum(chunkData[:read]))
			chunks = append(chunks, chunk{Hash: chunkHash, Index: i, Downloaded: true})
			hashList = append(hashList, chunkHash)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			copying.Close()
			os.Remove(copying.Name())
			return nil, err
		}
	}
	err = copying.Close()
	if err != nil {
		os.Remove(copying.Name())
		return nil, err
	}
	if size == 0 {
		os.Remove(copying.Name())
		return nil, ErrFileEmpty
	}
	allDataHash := hasher.Sum(nil)

	f := &file{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Type: fileType,
		Hash:       hashString(allDataHash),
		LocalKey:   localKey,
		Size:       size,
		Wanted:     true,
		Downloaded: true,
		Referenced: true,
		Scope:      scope,
		Timestamp:  time.Now().Unix(),
		Author:     b.currentUserID(),
		HashList:   strings.Join(hashList, ","),
		Chunks:     chunks,
	}
	f.Signer = b.localDeviceID
	f.ID = f.generateID()
	f.Path = blobs + f.ID.String()
	bindChunksToFile(f)

	err = os.Rename(copying.Name(), f.Path)
	if err != nil {
		os.Remove(copying.Name())
		return nil, err
	}
	return f, nil
}

// removeUnfinishedCopies removes what prepareCopiedFile was writing when an earlier run ended.  Such a copy never
// became a file, so no record points at it and nothing else would ever remove it.
func (b *Bounce) removeUnfinishedCopies() {
	blobs := b.platform.ConfigDirectory + "/blobs/"
	entries, err := os.ReadDir(blobs)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
			"path":  blobs,
		}).Warn("error looking for unfinished copies in the blobs directory")
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), copyingPrefix) {
			continue
		}
		err = os.Remove(blobs + entry.Name())
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"path":  blobs + entry.Name(),
			}).Warn("error removing an unfinished copy from the blobs directory")
		}
	}
}

// bindChunksToFile gives a prepared file's chunks the IDs they have as chunks of that file, once the file's ID is known
func bindChunksToFile(f *file) {
	for i := range f.Chunks {
		chunkHash, err := ParseID(f.Chunks[i].Hash)
		mustDB(err, "prepared chunk has an invalid hash")
		f.Chunks[i].ID = xor(f.ID, chunkHash)
		f.Chunks[i].FileID = f.ID
	}
}

// publishFile stores and sends a prepared file as attached to something, towards a destination
func (b *Bounce) publishFile(f *file, destination ID, attachedTo ID) error {
	f.Destination = destination
	f.AttachedTo = attachedTo
	f.Signer = b.localDeviceID

	sig := b.signFrame(typeFile, marshalPayload(f))
	if _, err := saveWithSignature(b.database, f, sig, f.ID, false, nil); err != nil {
		return err
	}

	b.broadcast(f)
	for _, c := range f.Chunks {
		b.offerChunk(c)
	}
	return nil
}

// embedFile prepares and publishes a file held in memory in one step, for files whose referrer already exists
func (b *Bounce) embedFile(data []byte, scope int, destination ID, fileType int, attachedTo ID) (*file, error) {
	f, err := b.prepareEmbeddedFile(data, scope, fileType)
	if err != nil {
		return nil, err
	}
	return f, b.publishFile(f, destination, attachedTo)
}

func (b *Bounce) DownloadFileToDisk(fileID ID, destination string) {
	b.enqueueAction(func() {
		b.downloadFileToDisk(fileID, destination)
	})
}

func (b *Bounce) markFileDownloadedAt(fileID ID, destination string) {
	if err := b.database.Table("chunks").Where("file_id = ?", fileID).Update("downloaded", true).Error; err != nil {
		log.WithError(err).Error("database error updating chunks")
	}
	if err := b.database.Table("files").Where("id = ?", fileID).Updates(map[string]any{"downloaded": true, "path": destination}).Error; err != nil {
		log.WithError(err).Error("database error updating file")
	}
}

func (b *Bounce) downloadFileToDisk(fileID ID, destination string) {
	// The file's download state is changed under the same lock that chunk writes hold, so a chunk landing while the
	// download is set up or cancelled sees either the old state or the new, never half of each
	b.files.chunkWritingMutex.Lock()
	defer b.files.chunkWritingMutex.Unlock()

	f, found := findOne[file](b.database, "id = ?", fileID)
	if !found {
		log.WithField("file_id", fileID).Error("cannot download unknown file")
		return
	}
	if f.Wanted && !f.Downloaded && f.Path == destination {
		return
	}

	// The blobs directory is the engine's own.  What is kept there is encrypted, and a download is the user's
	// file, written as it is.
	if b.platform.IsBlobPath(destination) {
		log.WithField("file_id", fileID).Error("refusing to download a file into the blobs directory")
		return
	}

	abandoning := f.Wanted && !f.Downloaded

	// Check if it is already on disk anywhere
	destinationExists, destinationHash := b.hashFileAt(f, destination)
	sourceExists, sourceHash := b.hashFileAt(f, f.Path)
	if destinationExists && destinationHash == f.Hash {
		log.WithField("path", destination).Info("file requested for download already exists")
		if abandoning {
			removePartialDownload(b.platform, f.Path)
		}
		b.markFileDownloadedAt(fileID, destination)
		return
	} else if sourceExists && sourceHash == f.Hash {
		sourceHandler, err := b.readFileAt(f, f.Path)
		if err != nil {
			log.WithFields(log.Fields{"path": f.Path, "error": err.Error()}).Error("error opening file")
			return
		}
		destinationHandler, err := b.createEmptyFile(destination)
		if err != nil {
			sourceHandler.Close()
			log.WithFields(log.Fields{"path": destination, "error": err.Error()}).Error("error opening file")
			return
		}
		_, err = io.Copy(destinationHandler, io.NewSectionReader(sourceHandler, 0, sourceHandler.Size()))
		sourceHandler.Close()
		destinationHandler.Close()
		if err != nil {
			log.WithFields(log.Fields{"source": f.Path, "destination": destination, "error": err.Error()}).Error("error copying data into new destination")
			return
		}
		b.markFileDownloadedAt(fileID, destination)
		return
	}

	// Make sure we're able to create the destination file
	testHandler, err := b.createEmptyFile(destination)
	if err != nil {
		log.WithFields(log.Fields{"path": destination, "error": err.Error()}).Error("error creating destination file")
		return
	}
	testHandler.Close()
	if abandoning {
		removePartialDownload(b.platform, f.Path)
	}

	// Set up the database for downloading
	if err := b.database.Table("chunks").Where("file_id = ?", fileID).Update("downloaded", false).Error; err != nil {
		log.WithError(err).Error("database error updating chunks")
	}
	if err := b.database.Table("files").Where("id = ?", fileID).Updates(map[string]any{"downloaded": false, "path": destination, "wanted": true}).Error; err != nil {
		log.WithError(err).Error("database error updating file")
	}

	for _, c := range findAll[chunk](b.database, "file_id = ?", fileID) {
		b.feedChunkOffersToEngine(fileID, c)
	}

	b.files.fileDataDownloadedMutex.Lock()
	if b.files.fileDataDownloaded == nil {
		b.files.fileDataDownloaded = map[ID]int64{}
	}
	b.files.fileDataDownloaded[fileID] = 0
	b.files.fileDataDownloadedMutex.Unlock()
	b.emit(FileDownloadProgress{ID: fileID, Progress: 0})
}

// hashFileAt hashes what is at a location as the contents of a file, and reports whether anything readable was there
func (b *Bounce) hashFileAt(f file, location string) (bool, string) {
	reader, err := b.readFileAt(f, location)
	if err != nil {
		return false, ""
	}
	defer reader.Close()

	hasher := newHasher()
	chunkData := make([]byte, fileChunkSize)
	for read := int64(0); read < reader.Size(); {
		length := min(int64(fileChunkSize), reader.Size()-read)
		if _, err := reader.ReadAt(chunkData[:length], read); err != nil {
			return false, ""
		}
		read += length
		hasher.Write(chunkData[:length])
	}

	return true, hashString(hasher.Sum(nil))
}

func (b *Bounce) CancelDownload(fileID ID) {
	b.enqueueAction(func() {
		b.cancelDownload(fileID)
	})
}

func (b *Bounce) cancelDownload(fileID ID) {
	b.files.chunkWritingMutex.Lock()
	defer b.files.chunkWritingMutex.Unlock()
	b.forgetDownloadProgress(fileID)

	// What the file was before it is cancelled decides whether anything is removed afterwards
	var f file
	err := b.database.Select("path", "wanted", "downloaded").Where("id = ?", fileID).First(&f).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"file_id": fileID,
		}).Warn("error looking up file to cancel its download")
		return
	}
	underWay := f.Wanted && !f.Downloaded

	if err := b.database.Table("files").Where("id = ?", fileID).Updates(map[string]any{"wanted": false, "downloaded": false}).Error; err != nil {
		log.WithError(err).Error("database error updating file")
	}
	if err := b.database.Table("chunks").Where("file_id = ?", fileID).Update("downloaded", false).Error; err != nil {
		log.WithError(err).Error("database error updating chunks")
	}

	// A file that is complete is the user's, as is one this device sent, and neither is a partial download
	if underWay {
		removePartialDownload(b.platform, f.Path)
	}
}

// removePartialDownload removes what an unfinished download leaves at its destination once nothing can use it any
// more: the partial file, and the empty file that holds the destination's name until the download completes.  A
// file with anything in it at the destination is never touched when the partial file is kept beside it.  On a
// platform that writes a download straight into the file the user picked, that file is the partial one and is
// removed, so this must only be called for a download that was under way.
func removePartialDownload(platform Platform, destination string) {
	files := platform.Files
	if destination == "" || files == nil {
		return
	}
	partial := files.Partial(destination)
	err := files.Remove(partial)
	if err != nil && !os.IsNotExist(err) {
		log.WithFields(log.Fields{
			"error": err.Error(),
			"path":  partial,
		}).Warn("error removing partially downloaded file from disk")
	}
	if partial == destination {
		return
	}
	placeholder, err := files.Open(destination)
	if err != nil {
		return
	}
	info, err := placeholder.Stat()
	placeholder.Close()
	if err == nil && info.Size() == 0 {
		files.Remove(destination)
	}
}

func (b *Bounce) offerChunk(c chunk) {
	// Get the scope and destination from the chunk's file
	var f file
	err := b.database.Select("scope", "destination").Where("id = ?", c.FileID).First(&f).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"chunk_id": c.ID,
				"hash":     c.Hash,
				"file_id":  c.FileID,
			}).Error("file not found when trying to offer chunk, cannot attach scope and destination to offer")
			return
		} else {
			log.WithError(err).Fatal("database error looking up file")
		}
	}

	// Return if we have already created this chunk offer
	var offered int64
	err = b.database.Model(&chunkOffer{}).Where("file_id = ? AND hash = ? AND location = ? AND scope = ? AND destination = ?", c.FileID, c.Hash, b.localDeviceID, f.Scope, f.Destination).Count(&offered).Error
	mustDB(err, "database error looking up our chunk offers")
	if offered > 0 {
		return
	}

	co := &chunkOffer{
		SignedBase:  wire.SignedBase{Signer: b.localDeviceID, ID: NewID()},
		Author:      b.currentUserID(),
		FileID:      c.FileID,
		Hash:        c.Hash,
		Location:    b.localDeviceID,
		Timestamp:   time.Now().Unix(),
		Scope:       f.Scope,
		Destination: f.Destination,
	}
	sig := b.signFrame(typeChunkOffer, marshalPayload(co))
	_, err = saveWithSignature(b.database, co, sig, co.ID, false, nil)
	mustDB(err, "error saving new chunk offer")
	b.broadcast(co)

	// A seeded file is served from where it sits on disk and has no encrypted form, so there is nothing for an
	// encrypted device to store: files too large to embed are not relayed through encrypted devices
	if c.EncryptedHash == "" {
		return
	}

	// Request that each encrypted device that could store this chunk does so, addressed to the mailboxes of the
	// conversation the file belongs to that the device's owner can read
	deleteAt, canBatchDelete := b.getDeleteAtAndCanBatchDelete(c.FileID)
	for addr := range b.onlineEncryptedDevicesOf(b.getUsersInScope(co)) {
		secrets, err := b.hostSecretsFor(co, addr)
		if err != nil {
			log.WithFields(log.Fields{
				"file_id": c.FileID,
				"host":    addr,
				"error":   err.Error(),
			}).Warn("cannot derive mailboxes for chunk, not requesting encrypted storage")
			continue
		}
		b.sendDirect(addr, encryptedChunkStorageRequest{
			ID:             NewID(),
			Hash:           c.EncryptedHash,
			Labels:         mailboxLabels(secrets),
			DeleteAt:       deleteAt,
			CanBatchDelete: canBatchDelete,
		})
	}
}

// getDeleteAtAndCanBatchDelete returns what a host is told about a chunk it stores besides its mailboxes: when to
// delete it on its own, and whether it goes when the history of a mailbox it is in is cleared.  Message attachments
// do; a profile or group image outlives any one conversation.  The host is not told which conversation: a clear
// names mailboxes, and the chunk's labels already say which of those it is in.
func (b *Bounce) getDeleteAtAndCanBatchDelete(fileID ID) (int64, bool) {
	var f file
	err := b.database.Take(&f, "id = ?", fileID).Error
	if err != nil {
		log.WithError(err).Error("cannot find file attempting to get delete at and whether it can be batch deleted")
		return 0, false
	}
	if f.Type != fileTypeMessageAttachment {
		return 0, false
	}

	deleteAt := int64(0)
	var dm directMessage
	err = b.database.Select("delete_at").Take(&dm, "id = ?", f.AttachedTo).Error
	if err == nil {
		deleteAt = dm.DeleteAt
	} else {
		var gm groupMessage
		err = b.database.Select("delete_at").Take(&gm, "id = ?", f.AttachedTo).Error
		if err == nil {
			deleteAt = gm.DeleteAt
		}
	}

	return deleteAt, true
}

type chunkUnavailable struct {
	FileID ID
	Hash   string
}

func (cu *chunkUnavailable) FrameType() uint16 {
	return typeChunkUnavailable
}

func (b *Bounce) handleChunkUnavailable(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	var cu chunkUnavailable
	err := unmarshalMsgpack(payload, &cu)
	if err != nil {
		log.WithError(err).Error("error unmarshalling chunk unavailable")
		return nil, false
	}

	if b.encrypted {
		err := deleteEach[encryptedChunkStorageRequest](b.database, "hash = ? and source = ?", cu.Hash, peer)
		if err != nil {
			log.WithError(err).Error("error deleting encrypted chunk storage request")
		}
	} else {
		encryptedPeer := b.isEncryptedDevice(peer)

		if encryptedPeer {
			err := deleteEach[encryptedChunkOffer](b.database, "hash = ? and location = ?", cu.Hash, peer)
			if err != nil {
				log.WithError(err).Error("error deleting encrypted chunk offer")
			}

			var c chunk
			err = b.database.Where("encrypted_hash = ?", cu.Hash).Take(&c).Error
			if err == nil {
				b.chunkEngine.remove(peer, chunkKey{fileID: c.FileID, hash: c.Hash})
			}
		} else {
			err := deleteEach[chunkOffer](b.database, "file_id = ? AND hash = ? AND location = ?", cu.FileID, cu.Hash, peer)
			if err != nil {
				log.WithError(err).Error("error deleting chunk offer")
			}
			b.chunkEngine.remove(peer, chunkKey{fileID: cu.FileID, hash: cu.Hash})
		}
	}

	return nil, false
}

// GetFileData returns the whole of a file the install has all of, decrypted if it is kept in the blobs directory
func (b *Bounce) GetFileData(fileID ID) ([]byte, error) {
	reader, err := b.OpenFile(fileID)
	if err != nil {
		return []byte{}, err
	}
	defer reader.Close()

	data := make([]byte, reader.Size())
	_, err = reader.ReadAt(data, 0)
	if err != nil {
		return []byte{}, err
	}
	return data, nil
}

// GetFilePath returns where the user keeps a file the install has all of: the place it was attached from or
// downloaded to, which a UI can open for itself.  A file in the blobs directory has no such place and returns
// ErrFileInBlobs.
func (b *Bounce) GetFilePath(fileID ID) (string, error) {
	var f file
	err := b.database.Select("path").Where("id = ? AND downloaded = ?", fileID, true).Take(&f).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", errFileNotFound
		} else {
			log.WithError(err).Fatal("database error looking up file")
		}
	}
	if b.platform.IsBlobPath(f.Path) {
		return "", ErrFileInBlobs
	}

	return f.Path, nil
}

func (b *Bounce) FileDownloaded(fileID ID) bool {
	f, ok := findOne[file](b.database.Select("downloaded"), "id = ?", fileID)
	return ok && f.Downloaded
}

func (b *Bounce) FileEmbedded(fileID ID) bool {
	f, ok := findOne[file](b.database.Select("size"), "id = ?", fileID)
	return ok && f.Size <= EmbeddedFileLimit
}

func (b *Bounce) FileWanted(fileID ID) bool {
	f, ok := findOne[file](b.database.Select("wanted"), "id = ?", fileID)
	return ok && f.Wanted
}

func splitChunks(fileID ID, data, key []byte) ([]chunk, string, string) {
	chunks := []chunk{}
	hashes := []string{}
	encryptedHashes := []string{}

	// Every chunk is a full chunk except the last, which is what is left over.  Nothing is left over when the data
	// ends on a chunk boundary, and then the last chunk is a full one too.
	for index := 0; len(data) > 0; index++ {
		chunkData := data[:min(fileChunkSize, len(data))]
		data = data[len(chunkData):]

		c := makeChunk(fileID, index, chunkData, key)
		chunks = append(chunks, c)
		hashes = append(hashes, c.Hash)
		encryptedHashes = append(encryptedHashes, c.EncryptedHash)
	}

	return chunks, strings.Join(hashes, ","), strings.Join(encryptedHashes, ",")
}

func makeChunk(fileID ID, index int, data, key []byte) chunk {
	hash := protocolSuite.Hash.Sum(data)
	var chunkID ID
	copy(chunkID[:], hash)

	gcm, err := protocolSuite.Symmetric.NewAEAD(key)
	if err != nil {
		log.WithError(err).Error("error encrypting chunk")
	}

	indexBytes := encryptedChunkNonce(gcm.NonceSize(), index)
	ciphertext := gcm.Seal(nil, indexBytes, data, nil)
	encryptedHash := protocolSuite.Hash.Sum(ciphertext)

	return chunk{
		ID:            xor(fileID, chunkID),
		Hash:          hashString(hash),
		EncryptedHash: hashString(encryptedHash),
		Index:         index,
		Downloaded:    true,
	}
}

func encryptedChunkNonce(nonceSize, index int) []byte {
	nonce := make([]byte, nonceSize)
	binary.BigEndian.PutUint32(nonce[len(nonce)-4:], uint32(index))
	return nonce
}

func hashString(hash []byte) string {
	return hex.EncodeToString(hash)
}

func validImage(data []byte) bool {
	_, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		log.WithError(err).Debug("invalid image data")
	}
	return err == nil
}
