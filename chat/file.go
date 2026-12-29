package chat

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	crand "crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/ioutil"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"github.com/zeebo/blake3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var writingChunk = map[string]bool{}
var writingChunkMutex sync.Mutex
var fileDataDownloaded = map[ID]int64{}
var fileDataDownloadedMutex sync.Mutex

// forgetDownloadProgress drops a file's progress once it is complete, abandoned or cancelled, so the map only holds
// downloads that are under way
func forgetDownloadProgress(fileID ID) {
	fileDataDownloadedMutex.Lock()
	delete(fileDataDownloaded, fileID)
	fileDataDownloadedMutex.Unlock()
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

var fileMutex sync.Mutex
var fileReferrerMutex sync.Mutex
var chunkOfferMutex sync.Mutex
var chunkMutex sync.Mutex

// An unreferenced file frame is kept briefly in case its message or image update arrives right behind it,
// without marking it wanted or writing anything to blobs/.  Capping the unreferenced backlog per author and
// pruning orphans after a day stops a peer from filling disk or the files table with unreferenced small files.
var maximumUnreferencedFilesPerAuthor = int64(128)
var unreferencedFileLifetime = 24 * time.Hour

var ErrFileTooBig = errors.New("file is too large")
var ErrFileEmpty = errors.New("file is empty")
var errFileNotFound = errors.New("file not found")
var errChunkDataNotFound = errors.New("chunk data not found")
var errInvalidImage = errors.New("invalid image data")

type file struct {
	Signer             ID `msgpack:"-" gorm:"not null"`
	ID                 ID `gorm:"primary_key;index:idx_file_downloaded"`
	Nonce              nonce
	Name               string
	Type               int
	AttachedTo         ID
	Hash               string
	Size               int64
	HashList           string
	EncryptedHashList  string
	EncryptedDeviceKey []byte // EncryptedDeviceKey seals the file's chunks for encrypted devices.  Everyone the file is sent to holds it.
	LocalKey           []byte `msgpack:"-"` // LocalKey seals the file in this install's blobs directory.  It is made here and never leaves.
	Path               string `msgpack:"-" gorm:"not null"`
	Wanted             bool   `msgpack:"-"`
	Downloaded         bool   `msgpack:"-" gorm:"index:idx_file_downloaded"`
	Referenced         bool   `msgpack:"-" gorm:"index:idx_file_referenced_author,priority:1"`
	Scope              int
	Destination        ID
	Author             ID `gorm:"index:idx_file_referenced_author,priority:2"`
	Timestamp          int64
	SavedAt            int64   `msgpack:"-"`
	Chunks             []chunk `msgpack:"-"`
}

func (f *file) getNonce() nonce {
	return f.Nonce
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
	if f.Signer == NilID || !idMatchesContent(f) {
		return errors.New("file ID is not generated from its content")
	}
	f.SavedAt = time.Now().Unix()
	return nil
}

func (f *file) AfterDelete(tx *gorm.DB) error {
	if f.ID == NilID {
		return nil
	}
	err := tx.Where("file_id = ?", f.ID).Delete(&chunk{}).Error
	if err != nil {
		return err
	}
	var chunkOfferIDs []ID
	if err = tx.Model(&chunkOffer{}).Where("file_id = ?", f.ID).Pluck("id", &chunkOfferIDs).Error; err != nil {
		return err
	}
	if len(chunkOfferIDs) > 0 {
		if err = tx.Where("frame_id IN ? AND frame_type = ?", chunkOfferIDs, typeChunkOffer).Delete(&deliveryRecord{}).Error; err != nil {
			return err
		}
		if err = deleteSignatures(tx, chunkOfferIDs, typeChunkOffer); err != nil {
			return err
		}
		if err = tx.Where("id IN ?", chunkOfferIDs).Delete(&chunkOffer{}).Error; err != nil {
			return err
		}
	}
	var encOfferIDs []ID
	if err = tx.Model(&encryptedChunkOffer{}).Where("file_id = ?", f.ID).Pluck("id", &encOfferIDs).Error; err != nil {
		return err
	}
	if len(encOfferIDs) > 0 {
		if err = tx.Where("frame_id IN ? AND frame_type = ?", encOfferIDs, typeEncryptedChunkOffer).Delete(&deliveryRecord{}).Error; err != nil {
			return err
		}
		if err = deleteSignatures(tx, encOfferIDs, typeEncryptedChunkOffer); err != nil {
			return err
		}
		if err = tx.Where("id IN ?", encOfferIDs).Delete(&encryptedChunkOffer{}).Error; err != nil {
			return err
		}
	}
	if err = tx.Where("frame_id = ? AND frame_type = ?", f.ID, typeFile).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	if err = deleteSignature(tx, f.ID, typeFile); err != nil {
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
	if platform.isBlobPath(f.Path) {
		err = os.Remove(f.Path)
		if err != nil && !os.IsNotExist(err) {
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
	err = tx.Model(&file{}).Where("path = ?", f.Path).Count(&served).Error
	if err != nil {
		return err
	}
	if served == 0 && platform.Files != nil {
		err = platform.Files.Release(f.Path)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"path":  f.Path,
			}).Warn("error releasing the location of a file that is being deleted")
		}
	}

	return nil
}

func (f *file) getID() ID {
	return f.ID
}

func (f *file) getScope(myID ID) int {
	return f.Scope
}

func (f *file) getDestination(myID ID) ID {
	if f.Scope == scopeSync {
		return myID
	}
	if f.Scope == scopeUser {
		return xor(f.Destination, myID)
	}
	return f.Destination
}

func (f *file) getType() uint16 {
	return typeFile
}

func (f *file) getPayload() []byte {
	bytes, err := msgpack.Marshal(f)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling file")
	}

	return bytes
}

func (f *file) getAuthor() ID {
	return f.Author
}

func (f *file) getTimestamp() int64 {
	return f.Timestamp
}

func (f *file) getSavedAt() int64 {
	return f.SavedAt
}

func (b *Bounce) handleFile(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	fileMutex.Lock()
	defer fileMutex.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}
	var f file
	err := unmarshalMsgpack(payload, &f)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling file")
		return nil, false
	}
	f.Signer = sig.DeviceID

	// Make sure the ID is generated from the content
	if !idMatchesContent(&f) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         f.getID(),
			"content_id": f.generateID(),
		}).Error("rejecting file with an ID not generated from its content")
		return nil, false
	}

	// Make sure the signing device was not revoked before creating this
	var signerDevice device
	err = b.database.Select("revoked_at").Where("id = ?", f.Signer).First(&signerDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"signer": f.Signer,
			}).Error("signer device not found for file")
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"signer": f.Signer,
				"error":  err.Error(),
			}).Fatal("database error looking up signing device")
		}
	}
	if b.rejectRevokedSigner(peer, signerDevice, 0) {
		log.WithFields(log.Fields{
			"id":     f.ID,
			"signer": f.Signer,
		}).Warn("ignoring file signed by revoked device")
		go b.sendAck(peer, typeFile, f.ID)
		return nil, false
	}

	// Make sure the device that signed this message belongs to the author
	if !sig.signedByUser(f.Author) {
		log.WithFields(log.Fields{
			"id":     f.ID,
			"group":  f.Destination,
			"signer": sig.DeviceID,
			"author": f.Author,
		}).Warn("received file signed by a different user than the author, ignoring")
		return nil, false
	}

	// Ignore anything from a blocked user
	if blockedUser(f.getAuthor()) {
		log.WithFields(log.Fields{
			"id":     f.ID,
			"author": f.getAuthor(),
		}).Warn("ignoring file from blocked user")

		if peerDev, ok := b.getDeviceByID(peer); ok {
			if !blockedUser(peerDev.UserID) {
				go b.sendAck(peer, typeFile, f.ID)
			}
		}
		return nil, false
	}

	// If we have already seen this file, all we need to do is mark that this peer has the file and ack it
	var existingFile file
	err = b.database.Where("id = ?", f.ID).First(&existingFile).Error
	if err == nil {
		return &existingFile, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up file")
	}

	// Validate the file
	if len(f.HashList) == 0 {
		log.WithFields(log.Fields{
			"id":   f.ID,
			"peer": peer,
		}).Warn("ignoring file with no hashes")
		return nil, false
	}
	if f.Size <= 0 {
		log.WithFields(log.Fields{
			"id":   f.ID,
			"peer": peer,
		}).Warn("ignoring empty file")
		return nil, false
	}
	switch f.Type {
	case fileTypeGroupImage:
		if f.Scope != scopeGroupWithInvites {
			log.WithFields(log.Fields{
				"id":    f.ID,
				"peer":  peer,
				"scope": f.Scope,
				"type":  f.Type,
			}).Warn("ignoring group image file with unexpected scope")
			return nil, false
		}
	case fileTypeUserImage:
		if f.Scope != scopeGlobal {
			log.WithFields(log.Fields{
				"id":    f.ID,
				"peer":  peer,
				"scope": f.Scope,
				"type":  f.Type,
			}).Warn("ignoring user image file with unexpected scope")
			return nil, false
		}
	case fileTypeMessageAttachment:
		if f.Scope != scopeSync && f.Scope != scopeUser && f.Scope != scopeGroup {
			log.WithFields(log.Fields{
				"id":    f.ID,
				"peer":  peer,
				"scope": f.Scope,
				"type":  f.Type,
			}).Warn("ignoring attachment file with unexpected scope")
			return nil, false
		}
	default:
		log.WithFields(log.Fields{
			"id":   f.ID,
			"peer": peer,
		}).Warn("ignoring file with unknown type")
		return nil, false
	}
	if (f.Type == fileTypeGroupImage || f.Type == fileTypeUserImage) && !f.embedded() {
		log.WithFields(log.Fields{
			"id":   f.ID,
			"peer": peer,
		}).Warn("ignoring file too large for the type")
		return nil, false
	}

	// Make sure the author belongs to the scope this file targets
	switch f.Scope {
	case scopeSync:
		if f.Author != b.currentUserID() {
			log.WithFields(log.Fields{
				"id":     f.ID,
				"peer":   peer,
				"author": f.Author,
			}).Warn("ignoring sync-scoped file from another user")
			return nil, false
		}
	case scopeUser:
		if !(f.Author == b.currentUserID() || xor(f.Destination, f.Author) == b.currentUserID()) {
			log.WithFields(log.Fields{
				"id":          f.ID,
				"peer":        peer,
				"author":      f.Author,
				"destination": f.Destination,
			}).Warn("ignoring user-scoped file whose destination does not match author")
			return nil, false
		}
	case scopeGlobal:
		if f.Destination != f.Author {
			log.WithFields(log.Fields{
				"id":          f.ID,
				"peer":        peer,
				"author":      f.Author,
				"destination": f.Destination,
			}).Warn("ignoring global-scoped file whose destination does not match author")
			return nil, false
		}
	case scopeGroup:
		gs, err := b.currentGroupState(f.Destination)
		if err != nil {
			log.WithFields(log.Fields{
				"id":       f.ID,
				"group_id": f.Destination,
				"error":    err.Error(),
			}).Debug("ignoring group-scoped file without group state")
			return nil, false
		}
		if !gs.isMember(f.Author) {
			log.WithFields(log.Fields{
				"id":     f.ID,
				"author": f.Author,
				"group":  f.Destination,
			}).Warn("ignoring group-scoped file from user not in group")
			if peerDev, ok := b.getDeviceByID(peer); ok {
				if !blockedUser(peerDev.UserID) {
					go b.sendAck(peer, typeFile, f.ID)
				}
			}
			return nil, false
		}
	case scopeGroupWithInvites:
		gs, err := b.currentGroupState(f.Destination)
		if err != nil {
			log.WithFields(log.Fields{
				"id":       f.ID,
				"group_id": f.Destination,
				"error":    err.Error(),
			}).Debug("ignoring group image file without group state")
			return nil, false
		}
		if !gs.isMember(f.Author) && !slices.Contains(gs.images, f.ID) {
			log.WithFields(log.Fields{
				"id":     f.ID,
				"author": f.Author,
				"group":  f.Destination,
			}).Warn("ignoring group image file from user not in group")
			return nil, false
		}
	}

	// Create the empty chunks of the file
	var encryptedHashes = make(map[int]string)
	for i, encryptedChunkHash := range strings.Split(f.EncryptedHashList, ",") {
		encryptedHashes[i] = encryptedChunkHash
	}

	// Limit the amount of chunks to prevent resource exhaustion.  This cap limits
	// total file size to 1 TiB, which would still be expensive to process, but puts
	// an upper bound that devices should still plausibly be able to handle.
	chunkList := strings.Split(f.HashList, ",")
	if len(chunkList) > 1024*1024 {
		log.WithFields(log.Fields{
			"id":   f.ID,
			"peer": peer,
		}).Error("ignoring file with too many chunks")
		return nil, false
	}
	if int64(len(chunkList)) != chunksFor(f.Size) {
		log.WithFields(log.Fields{
			"id":     f.ID,
			"peer":   peer,
			"size":   f.Size,
			"chunks": len(chunkList),
		}).Warn("ignoring file whose hash list does not match its size")
		return nil, false
	}
	if f.EncryptedHashList != "" && len(encryptedHashes) != len(chunkList) {
		log.WithFields(log.Fields{
			"id":   f.ID,
			"peer": peer,
		}).Warn("ignoring file whose encrypted hash list does not match its hash list")
		return nil, false
	}

	// Create the chunks
	for i, chunkHash := range chunkList {
		if !isLowerHex64(chunkHash) {
			log.WithFields(log.Fields{
				"hash": chunkHash,
			}).Error("ignoring file that contains chunk with invalid hash")
			return nil, false
		}
		chunkID, err := ParseID(chunkHash)
		if err != nil {
			log.WithFields(log.Fields{
				"hash": chunkHash,
			}).Error("ignoring file that contains chunk with invalid hash")
			return nil, false
		}
		encryptedHash, _ := encryptedHashes[i]
		c := chunk{
			ID:            xor(f.ID, chunkID),
			Hash:          chunkHash,
			EncryptedHash: encryptedHash,
			Index:         i,
		}

		f.Chunks = append(f.Chunks, c)
	}

	if f.embedded() {
		f.Path = b.platform.ConfigDirectory + "/blobs/" + f.ID.String()
		f.LocalKey = newLocalKey()
	}

	// Only mark embedded files wanted once a stored message, user, or group references them.
	// Unreferenced files are capped per author so a peer cannot flood the files table or blobs/.
	fileReferrerMutex.Lock()
	f.Referenced = b.fileHasReferrer(f)
	if !f.Referenced {
		var unreferenced int64
		err = b.database.Model(&file{}).Where("referenced = ? AND author = ?", false, f.Author).Count(&unreferenced).Error
		if err != nil {
			fileReferrerMutex.Unlock()
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error counting unreferenced files")
		}
		if unreferenced >= maximumUnreferencedFilesPerAuthor {
			fileReferrerMutex.Unlock()
			log.WithFields(log.Fields{
				"id":     f.ID,
				"author": f.Author,
				"peer":   peer,
			}).Warn("ignoring unreferenced file because author reached unreferenced file cap")
			return nil, false
		}
	}
	if f.Referenced && f.embedded() {
		f.Wanted = true
	}

	// Save the new file and its signature atomically
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&f).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, f.ID)
	})
	fileReferrerMutex.Unlock()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error saving file")
	}

	if f.Wanted {
		b.background(func() { b.startEmbeddedFileDownload(f) })
	}

	return &f, true
}

func (f *file) embedded() bool {
	return f.Size <= EmbeddedFileLimit
}

// startEmbeddedFileDownload fills an embedded file from local chunks (only for our own files, e.g. sync devices)
// or feeds any chunk offers that arrived before the file became wanted into the chunk engine.  A file can have
// many chunks, so this stops between two of them when the engine does.
func (b *Bounce) startEmbeddedFileDownload(f file) {
	for _, c := range f.Chunks {
		select {
		case <-b.done:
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
			// If we have any chunk offers that came in
			// before the file became wanted, load them into the chunk
			// engine now
			var offers []chunkOffer
			err = b.database.Where("file_id = ? AND hash = ?", f.ID, c.Hash).Find(&offers).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up chunk offers")
			}
			for _, co := range offers {
				b.addChunkOfferToChunkEngine(&co)
			}

			if c.EncryptedHash != "" {
				var encryptedOffers []encryptedChunkOffer
				err = b.database.Where("hash = ?", c.EncryptedHash).Find(&encryptedOffers).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error looking up encrypted chunk offers")
				}
				for _, eco := range encryptedOffers {
					b.addEncryptedChunkOfferToChunkEngine(&eco)
				}
			}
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
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error checking group message referrer for file")
			}
		case scopeUser, scopeSync:
			err := b.database.Model(&directMessage{}).
				Where("id = ? AND author = ? AND xor = ?", f.AttachedTo, f.Author, f.Destination).
				Count(&messageCount).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error checking direct message referrer for file")
			}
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
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error checking image attachment referrer for file")
		}
		if imageCount > 0 {
			return true
		}

		var fileCount int64
		err = b.database.Model(&fileAttachment{}).
			Where("file_id = ? AND message_id = ?", f.ID, f.AttachedTo).
			Count(&fileCount).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error checking file attachment referrer for file")
		}
		return fileCount > 0

	case fileTypeUserImage:
		var u user
		err := b.database.Select("images").Where("id = ?", f.Author).Take(&u).Error
		if err == nil {
			if slices.Contains(u.images(), f.ID) {
				return true
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error checking user referrer for image file")
		}

		var updateCount int64
		err = b.database.Model(&updateUser{}).
			Where("target = ? AND type = ? AND data = ?", f.Author, updateUserTypeUpdateImage, f.ID[:]).
			Count(&updateCount).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error checking update user referrer for image file")
		}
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
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error checking group referrer for image file")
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
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error checking group creation referrer for image file")
		}

		var updateCount int64
		err = b.database.Model(&updateGroup{}).
			Where("target = ? AND type = ? AND data = ? AND applied = ?", f.Destination, updateGroupTypeSetImage, f.ID[:], true).
			Count(&updateCount).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error checking update group referrer for image file")
		}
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

	fileReferrerMutex.Lock()
	err := b.database.Preload("Chunks").Where("id = ? AND referenced = ?", fileID, false).First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		fileReferrerMutex.Unlock()
		return
	}
	if err != nil {
		fileReferrerMutex.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up unreferenced file to activate")
	}
	if !b.fileHasReferrer(f) {
		fileReferrerMutex.Unlock()
		return
	}

	updates := map[string]any{"referenced": true}
	if f.embedded() && !f.Downloaded {
		f.Wanted = true
		updates["wanted"] = true
		startDownload = true
	}
	err = b.database.Model(&file{}).Where("id = ?", f.ID).Updates(updates).Error
	fileReferrerMutex.Unlock()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error activating referenced file")
	}

	if startDownload {
		go b.startEmbeddedFileDownload(f)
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
	cutoff := time.Now().Unix() - int64(unreferencedFileLifetime.Seconds())
	var ids []ID
	err := b.database.Model(&file{}).
		Where("referenced = ? AND saved_at < ?", false, cutoff).
		Pluck("id", &ids).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error finding unreferenced files to prune")
	}

	for _, id := range ids {
		var f file
		startDownload := false

		fileReferrerMutex.Lock()
		err := b.database.Preload("Chunks").Where("id = ? AND referenced = ?", id, false).First(&f).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fileReferrerMutex.Unlock()
			continue
		}
		if err != nil {
			fileReferrerMutex.Unlock()
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error reloading unreferenced file to prune")
		}

		if b.fileHasReferrer(f) {
			updates := map[string]any{"referenced": true}
			if f.embedded() && !f.Downloaded {
				f.Wanted = true
				updates["wanted"] = true
				startDownload = true
			}
			err = b.database.Model(&file{}).Where("id = ?", f.ID).Updates(updates).Error
			fileReferrerMutex.Unlock()
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error promoting referenced file during prune")
			}
			if startDownload {
				go b.startEmbeddedFileDownload(f)
			}
			continue
		}

		err = deleteEach[file](b.database, "id = ?", f.ID)
		fileReferrerMutex.Unlock()
		if err != nil {
			log.WithFields(log.Fields{
				"id":    f.ID,
				"error": err.Error(),
			}).Error("error pruning unreferenced file")
		}
	}
}

type chunkOffer struct {
	Signer          ID  `msgpack:"-" gorm:"not null"`
	ID              ID  `gorm:"primary_key;"`
	Scope           int `gorm:"index:idx_chunk_offers_scope_dest"`
	Destination     ID  `gorm:"index:idx_chunk_offers_scope_dest"`
	Author          ID  `gorm:"index"`
	FileID          ID
	Hash            string
	Location        ID
	Timestamp       int64
	SavedAt         int64 `msgpack:"-"`
	LastRequestTime int64 `msgpack:"-"`
}

func (co *chunkOffer) BeforeCreate(tx *gorm.DB) error {
	co.SavedAt = time.Now().Unix()
	return nil
}

func (co *chunkOffer) AfterDelete(tx *gorm.DB) error {
	if co.ID == NilID {
		return nil
	}
	if err := tx.Where("frame_id = ? AND frame_type = ?", co.ID, typeChunkOffer).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	return deleteSignature(tx, co.ID, typeChunkOffer)
}

func (co *chunkOffer) getID() ID {
	return co.ID
}

func (co *chunkOffer) getScope(myID ID) int {
	return co.Scope
}

func (co *chunkOffer) getDestination(myID ID) ID {
	if co.Scope == scopeSync {
		return myID
	}
	if co.Scope == scopeUser {
		return xor(co.Destination, myID)
	}
	return co.Destination
}

func (co *chunkOffer) getType() uint16 {
	return typeChunkOffer
}

func (co *chunkOffer) getPayload() []byte {
	bytes, err := msgpack.Marshal(co)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling chunk offer")
	}

	return bytes
}

func (co *chunkOffer) getAuthor() ID {
	return co.Author
}

func (co *chunkOffer) getTimestamp() int64 {
	return co.Timestamp
}

func (co *chunkOffer) getSavedAt() int64 {
	return co.SavedAt
}

func (b *Bounce) handleChunkOffer(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	chunkOfferMutex.Lock()
	defer chunkOfferMutex.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}
	var co chunkOffer
	err := unmarshalMsgpack(payload, &co)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling chunk offer")
		return nil, false
	}
	co.Signer = sig.DeviceID

	// Make sure that the user that signed this offer is the actor
	if !sig.signedByUser(co.Author) {
		log.WithFields(log.Fields{
			"peer":           peer,
			"author":         co.Author,
			"signing_device": sig.DeviceID,
		}).Warn("ignoring chunk offer that could not be signature validated")
		return nil, false
	}
	if signerDevice, known := b.getDeviceByID(sig.DeviceID); known && b.rejectRevokedSigner(peer, signerDevice, 0) {
		log.WithFields(log.Fields{
			"id":     co.ID,
			"signer": sig.DeviceID,
		}).Warn("ignoring chunk offer signed by revoked device")
		go b.sendAck(peer, typeChunkOffer, co.ID)
		return nil, false
	}

	// Ignore anything from a blocked user
	if blockedUser(co.getAuthor()) {
		log.WithFields(log.Fields{
			"id":     co.ID,
			"author": co.getAuthor(),
		}).Warn("ignoring chunk offer from blocked user")

		if peerDev, ok := b.getDeviceByID(peer); ok {
			if !blockedUser(peerDev.UserID) {
				go b.sendAck(peer, typeChunkOffer, co.ID)
			}
		}
		return nil, false
	}

	// Check if we already have this offer
	var existingChunkOffer chunkOffer
	err = b.database.Where("id = ?", co.ID).First(&existingChunkOffer).Error
	if err == nil {
		return &existingChunkOffer, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up chunk offer")
	}

	// Validate the scope and make sure the author belongs to it
	switch co.Scope {
	case scopeSync:
		if co.Author != b.currentUserID() {
			log.WithFields(log.Fields{
				"id":     co.ID,
				"peer":   peer,
				"author": co.Author,
			}).Warn("ignoring sync-scoped chunk offer from another user")
			return nil, false
		}
	case scopeUser:
		if !(co.Author == b.currentUserID() || xor(co.Destination, co.Author) == b.currentUserID()) {
			log.WithFields(log.Fields{
				"id":          co.ID,
				"peer":        peer,
				"author":      co.Author,
				"destination": co.Destination,
			}).Warn("ignoring user-scoped chunk offer whose destination does not match author")
			return nil, false
		}
	case scopeGlobal:
		// A user may offer chunks of their own profile image, our own profile image, or (via a sync device)
		// any profile image we hold; another user re-seeding a third user's avatar must share a group with them.
		if co.Author != b.currentUserID() && co.Destination != co.Author && co.Destination != b.currentUserID() && !b.usersShareGroup(co.Author, co.Destination) {
			log.WithFields(log.Fields{
				"id":          co.ID,
				"peer":        peer,
				"author":      co.Author,
				"destination": co.Destination,
			}).Warn("ignoring global-scoped chunk offer for unrelated user")
			return nil, false
		}
	case scopeGroup:
		gs, err := b.currentGroupState(co.Destination)
		if err != nil {
			log.WithFields(log.Fields{
				"id":       co.ID,
				"group_id": co.Destination,
				"error":    err.Error(),
			}).Debug("ignoring group-scoped chunk offer without group state")
			return nil, false
		}
		if !gs.isMember(co.Author) {
			log.WithFields(log.Fields{
				"id":     co.ID,
				"author": co.Author,
				"group":  co.Destination,
			}).Warn("ignoring group-scoped chunk offer from user not in group")
			if peerDev, ok := b.getDeviceByID(peer); ok {
				if !blockedUser(peerDev.UserID) {
					go b.sendAck(peer, typeChunkOffer, co.ID)
				}
			}
			return nil, false
		}
	case scopeGroupWithInvites:
		gs, err := b.currentGroupState(co.Destination)
		if err != nil {
			log.WithFields(log.Fields{
				"id":       co.ID,
				"group_id": co.Destination,
				"error":    err.Error(),
			}).Debug("ignoring group image chunk offer without group state")
			return nil, false
		}
		if !gs.isMember(co.Author) && !gs.isInvited(co.Author) {
			log.WithFields(log.Fields{
				"id":     co.ID,
				"author": co.Author,
				"group":  co.Destination,
			}).Warn("ignoring group image chunk offer from user not in group")
			if peerDev, ok := b.getDeviceByID(peer); ok {
				if !blockedUser(peerDev.UserID) {
					go b.sendAck(peer, typeChunkOffer, co.ID)
				}
			}
			return nil, false
		}
	default:
		log.WithFields(log.Fields{
			"id":    co.ID,
			"peer":  peer,
			"scope": co.Scope,
		}).Warn("ignoring chunk offer with unknown scope")
		return nil, false
	}

	// Save the offer and its signature atomically
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&co).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, co.ID)
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving chunk offer")
	}

	// Find any chunks of this file that have this hash, make requests if we're missing any of them
	var chunks []chunk
	err = b.database.Select("id", "downloaded").Where("file_id = ? AND hash = ?", co.FileID, co.Hash).Find(&chunks).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up chunks")
	}
	if len(chunks) == 0 {
		// Sometimes chunk offers come in on the wire before the files do, so we might
		// get offers before we know about the files they are for
		return &co, true
	}
	allDownloaded := true
	for _, c := range chunks {
		if !c.Downloaded {
			allDownloaded = false
			break
		}
	}
	if !allDownloaded {
		b.addChunkOfferToChunkEngine(&co)
	}
	return &co, true
}

type chunkRequest struct {
	FileID ID
	Hash   string
}

func (cr *chunkRequest) getType() uint16 {
	return typeChunkRequest
}

func (cr *chunkRequest) getPayload() []byte {
	bytes, err := msgpack.Marshal(cr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal chunk request")
	}

	return bytes
}

func (b *Bounce) handleChunkRequest(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	// Unmarshal the request
	var cr chunkRequest
	err := unmarshalMsgpack(payload, &cr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling chunk request")
		return nil, false
	}

	// Make sure we aren't currently writing or queued to write this data to this peer already
	writingKey := peer.String() + cr.FileID.String() + cr.Hash
	writingChunkMutex.Lock()
	if _, alreadyWriting := writingChunk[writingKey]; alreadyWriting {
		log.WithFields(log.Fields{
			"peer":    peer,
			"file_id": cr.FileID,
			"hash":    cr.Hash,
		}).Debug("ignoring chunk request that is already queued")
		writingChunkMutex.Unlock()
		return nil, false
	} else {
		writingChunk[writingKey] = true
		writingChunkMutex.Unlock()
		defer func() {
			writingChunkMutex.Lock()
			delete(writingChunk, writingKey)
			writingChunkMutex.Unlock()
		}()
	}

	if b.encrypted {
		// Make sure the chunk string is safe to pass to the filesystem call
		allowed := encryptedChunkHashFormat.MatchString(cr.Hash)
		if !allowed {
			log.WithFields(log.Fields{
				"chunk": cr.Hash,
			}).Error("refusing to attempt filesystem read for encrypted chunk in unexpected format")
			return nil, false
		}

		var srs []encryptedChunkStorageRequest
		err = b.database.Preload(clause.Associations).Where("hash = ?", cr.Hash).Find(&srs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up encrypted chunk storage requests")
		}

		allowed = false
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
		encryptedDeviceCacheMutex.Lock()
		encryptedUserID, encryptedPeer := encryptedDeviceCache[peer]
		encryptedDeviceCacheMutex.Unlock()

		if encryptedPeer {
			if blockedUser(encryptedUserID) {
				return nil, false
			}
			var candidates []chunk
			if err := b.database.Where("encrypted_hash = ? AND downloaded = ?", cr.Hash, true).Find(&candidates).Error; err != nil || len(candidates) == 0 {
				log.WithFields(log.Fields{
					"encrypted_hash": cr.Hash,
				}).Warn("could not find chunk by encrypted hash")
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

			block, err := aes.NewCipher(f.EncryptedDeviceKey)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error creating encryption block")
				return nil, false
			}
			gcm, err := cipher.NewGCM(block)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error encrypting chunk")
				return nil, false
			}

			indexBytes := encryptedChunkNonce(gcm.NonceSize(), c.Index)
			encryptedData := gcm.Seal(nil, indexBytes, plaintextData, nil)

			b.sendDirect(peer, &chunk{Data: encryptedData})
		} else {
			peerDev, peerKnown := b.getDeviceByID(peer)
			if !peerKnown || peerDev.RevokedAt != 0 || blockedUser(peerDev.UserID) {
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
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up file for chunk request")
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
	if b.platform.isBlobPath(f.Path) {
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

	if c.Hash != hashString(blake3.Sum256(data)) {
		log.WithFields(log.Fields{
			"chunk":  c.ID,
			"hash":   c.Hash,
			"actual": hashString(blake3.Sum256(data)),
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
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up file chunks")
	}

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
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up chunks")
	}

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
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up file")
		}

		data, err := b.readChunkFromFile(f, c)
		if err == nil {
			return data, nil
		}
	}

	return []byte{}, errChunkDataNotFound
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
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

func (c *chunk) getType() uint16 {
	return typeChunk
}

func (c *chunk) getPayload() []byte {
	if c.FileID == NilID {
		return c.Data
	}
	out := make([]byte, len(c.FileID)+len(c.Data))
	copy(out, c.FileID[:])
	copy(out[len(c.FileID):], c.Data)
	return out
}

func (b *Bounce) handleChunk(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	chunkMutex.Lock()
	defer chunkMutex.Unlock()

	var fileID ID
	var hash string

	// Decrypt the data if this peer is encrypted; otherwise the frame is prefixed with the file ID
	encryptedDeviceCacheMutex.Lock()
	_, encryptedPeer := encryptedDeviceCache[peer]
	encryptedDeviceCacheMutex.Unlock()
	if encryptedPeer {
		hash = hashString(blake3.Sum256(payload))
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

		block, err := aes.NewCipher(f.EncryptedDeviceKey)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error creating block")
			return nil, false
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error creating gcm")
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
		hash = hashString(blake3.Sum256(payload))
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
		hash = hashString(blake3.Sum256(payload))
	}

	// Find any chunks in this file that have this hash and are empty
	var targetChunks []chunk
	err := b.database.Where("file_id = ? AND hash = ? AND downloaded = ?", fileID, hash, false).Find(&targetChunks).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up chunks")
	}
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
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up encrypted chunk storage request")
	}

	err = deleteEach[encryptedChunkStorageRequest](b.database, "hash = ?", oldest.Hash)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
			"hash":  oldest.Hash,
		}).Error("error deleting storage requests for the oldest downloaded chunk")
		return err
	}
	log.WithFields(log.Fields{
		"hash": oldest.Hash,
	}).Debug("removed old chunk to free disk space")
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
	chunkMutex.Lock()
	defer chunkMutex.Unlock()
	encryptedChunkRequestMutex.Lock()
	defer encryptedChunkRequestMutex.Unlock()

	// Confirm that we have a valid request to store this chunk from this peer
	hash := hashString(blake3.Sum256(payload))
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
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error checking for a stored encrypted chunk")
	}

	// Remove the oldest chunks if we're running out of allocated storage space
	if alreadyStored == 0 && os.Getenv("UNLIMITED_STORAGE") != "true" {
		newData := int64(len(payload))

		for b.getEncryptedBlobStorageSize()+newData > encryptedBlobStorageLimit {
			if b.chunkStorageWasRequestedByDeviceOwner(hash) {
				// Device owners can evict any data when the disk is full
				err := b.deleteOldestChunk()
				if err != nil {
					log.WithFields(log.Fields{
						"peer": peer,
					}).Error("unable to free enough disk space to write chunk")
					return nil, false
				}
			} else {
				// Other users can only evict old data
				aWeekAgo := time.Now().Add(-7 * 24 * time.Hour).Unix()
				err := b.deleteOldestChunkDownloadedBefore(aWeekAgo)
				if err != nil {
					log.WithFields(log.Fields{
						"peer": peer,
					}).Error("unable to free enough disk space to write chunk")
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
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error updating encrypted chunk storage requests")
	}

	// Reuse the existing encrypted chunk offer for this (hash, location) if already stored so connected peers always
	// receive and ack the ID persisted in our database.
	var eco *encryptedChunkOffer
	var existingECO encryptedChunkOffer
	if err = b.database.Where("hash = ? AND location = ?", hash, b.localDeviceID).Take(&existingECO).Error; err == nil {
		eco = &existingECO
	} else {
		eco = &encryptedChunkOffer{
			Signer:    b.localDeviceID,
			ID:        NewID(),
			Hash:      hash,
			Location:  b.localDeviceID,
			Timestamp: time.Now().Unix(),
		}
		wirePayload, err := msgpack.Marshal(eco)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error marshalling encrypted chunk offer")
		}
		sig := b.signFrame(typeEncryptedChunkOffer, wirePayload)

		err = b.database.Transaction(func(tx *gorm.DB) error {
			res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(eco)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected > 0 {
				return saveSignature(tx, sig, eco.ID)
			}
			return nil
		})
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("database error creating encrypted chunk offer")
		}
	}
	var srs []encryptedChunkStorageRequest
	err = b.database.Preload(clause.Associations).Where("hash = ?", hash).Find(&srs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up encrypted chunk storage requests")
	}
	// Offer the chunk to every connected peer that asked for one of the mailboxes it was stored for
	peersToSendTo := map[ID]bool{}
	for _, sr := range srs {
		for _, r := range sr.RecipientUsers {
			b.peerMailboxLabelsMutex.Lock()
			for peerID, labels := range b.peerMailboxLabels {
				if labels[string(r.Label)] {
					peersToSendTo[peerID] = true
				}
			}
			b.peerMailboxLabelsMutex.Unlock()
		}
	}
	for peerID := range peersToSendTo {
		rd := b.getRemoteDevice(peerID)
		if rd.connectedSockets() > 0 {
			go b.sendDirect(peerID, eco)
		}
	}

	b.wakeEncryptedChunkRequests()

	return nil, false
}

var chunkWritingMutex sync.Mutex

func (b *Bounce) writeChunkToDisk(c chunk) {
	chunkWritingMutex.Lock()
	defer chunkWritingMutex.Unlock()

	// Find the file that contains this chunk
	var f file
	err := b.database.Select("path", "size", "hash", "wanted", "local_key").Where("id = ?", c.FileID).First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"file_id": c.FileID,
		}).Warn("file not found for chunk")
		return
	} else if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up file")
	}
	if !f.Wanted {
		return
	}
	if f.Path == "" {
		log.WithFields(log.Fields{
			"file_id": c.FileID,
		}).Warn("refusing to write to file with empty path")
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

	if b.platform.isBlobPath(f.Path) {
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
		fileDataDownloadedMutex.Lock()
		progress, _ := fileDataDownloaded[c.FileID]
		progress += int64(len(c.Data))
		fileDataDownloaded[c.FileID] = progress
		fileDataDownloadedMutex.Unlock()
		b.emit(FileDownloadProgress{ID: c.FileID, Progress: float64(progress) / float64(f.Size)})
	}

	// Update the download status
	err = b.database.Model(&c).Update("downloaded", true).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error updating chunk data")
	}

	// Offer this chunk
	b.offerChunk(c)

	// Mark the file as downloaded if this was the last chunk to get
	var otherEmptyChunks []chunk
	err = b.database.Where("file_id = ? AND downloaded = ?", c.FileID, false).Find(&otherEmptyChunks).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error checking for remaining empty chunks")
	}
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
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error giving up on a corrupt file")
			}
			forgetDownloadProgress(c.FileID)

			err = b.platform.Files.Remove(partial)
			if err != nil {
				log.WithFields(log.Fields{
					"path":  partial,
					"error": err.Error(),
				}).Warn("error removing corrupt download")
			}

			return
		}

		err = b.database.Table("files").Where("id = ?", c.FileID).Update("downloaded", true).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error setting file as downloaded")
		}
		forgetDownloadProgress(c.FileID)
		if partial != f.Path {
			err = b.platform.Files.Rename(partial, f.Path)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error renaming completed file")
			}
		}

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

	key := make([]byte, 32)
	crand.Read(key)
	hash := blake3.Sum256(data)
	chunks, hashList, encryptedHashList := splitChunks(NilID, data, key)

	f := &file{
		Nonce:              newNonce(),
		Type:               fileType,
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
	hasher := blake3.New()
	read := int64(0)
	for i := 0; read < info.Size(); i++ {
		// Exactly a chunk, or what is left: a single Read may return less on some storage and would hash wrong
		chunkData := make([]byte, min(int64(fileChunkSize), info.Size()-read))
		if _, err := io.ReadFull(fh, chunkData); err != nil {
			return nil, err
		}
		read += int64(len(chunkData))

		hasher.Write(chunkData)
		chunkHash := hashString(blake3.Sum256(chunkData))
		chunks = append(chunks, chunk{Hash: chunkHash, Index: i, Downloaded: true})
		hashList = append(hashList, chunkHash)
	}
	var allDataHash [32]byte
	hasher.Digest().Read(allDataHash[:])

	f := &file{
		Nonce:      newNonce(),
		Type:       fileType,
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
	hasher := blake3.New()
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
			chunkHash := hashString(blake3.Sum256(chunkData[:read]))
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
	var allDataHash [32]byte
	hasher.Digest().Read(allDataHash[:])

	f := &file{
		Nonce:      newNonce(),
		Type:       fileType,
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
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("prepared chunk has an invalid hash")
		}
		f.Chunks[i].ID = xor(f.ID, chunkHash)
		f.Chunks[i].FileID = f.ID
	}
}

// publishFile stores and sends a prepared file as attached to something, towards a destination
func (b *Bounce) publishFile(f *file, destination ID, attachedTo ID) error {
	f.Destination = destination
	f.AttachedTo = attachedTo

	f.Signer = b.localDeviceID
	wirePayload, err := msgpack.Marshal(f)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling file")
	}
	sig := b.signFrame(typeFile, wirePayload)
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(f).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, f.ID)
	})
	if err != nil {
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

func (b *Bounce) downloadFileToDisk(fileID ID, destination string) {
	// The file's download state is changed under the same lock that chunk writes hold, so a chunk landing while the
	// download is set up or cancelled sees either the old state or the new, never half of each
	chunkWritingMutex.Lock()
	defer chunkWritingMutex.Unlock()

	// Find the file we want to download
	var f file
	err := b.database.Where("id = ?", fileID).First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"file_id": fileID,
		}).Error("cannot download unknown file")
		return
	} else if err != nil {
		log.WithFields(log.Fields{
			"file_id": fileID,
		}).Fatal("database error looking up file")
	}
	if f.Wanted && !f.Downloaded && f.Path == destination {
		// Already downloading to this very place; a second click must not throw away the chunks that have arrived
		return
	}

	// The blobs directory is the engine's own.  What is kept there is encrypted, and a download is the user's
	// file, written as it is.
	if b.platform.isBlobPath(destination) {
		log.WithFields(log.Fields{
			"file_id": fileID,
		}).Error("refusing to download a file into the blobs directory")
		return
	}

	// A download still under way to some other place is abandoned once this one takes over the record.  What
	// arrived there cannot be carried over, so it is removed when that happens.
	abandoning := f.Wanted && !f.Downloaded

	// Check if it is already on disk anywhere
	destinationExists, destinationHash := b.hashFileAt(f, destination)
	sourceExists, sourceHash := b.hashFileAt(f, f.Path)
	if destinationExists && destinationHash == f.Hash {
		// If we have the file already at the requested destination, mark it as done in the database and return
		log.WithFields(log.Fields{
			"path": destination,
		}).Info("file requested for download already exists")
		if abandoning {
			removePartialDownload(b.platform, f.Path)
		}
		err = b.database.Table("chunks").Where("file_id = ?", fileID).Update("downloaded", true).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("database error updating chunks")
		}
		err = b.database.Table("files").Where("id = ?", fileID).Update("downloaded", true).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("database error updating file")
		}
		err = b.database.Table("files").Where("id = ?", fileID).Update("path", destination).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("database error updating file")
		}
		return
	} else if sourceExists && sourceHash == f.Hash {
		// The file doesn't exist at the destination, but it is still on disk at the last location we had it,
		// so we create a copy at the new destination and update the database
		sourceHandler, err := b.readFileAt(f, f.Path)
		if err != nil {
			log.WithFields(log.Fields{
				"path":  f.Path,
				"error": err.Error(),
			}).Error("error opening file")
			return
		}

		destinationHandler, err := b.createEmptyFile(destination)
		if err != nil {
			sourceHandler.Close()
			log.WithFields(log.Fields{
				"path":  destination,
				"error": err.Error(),
			}).Error("error opening file")
			return
		}

		_, err = io.Copy(destinationHandler, io.NewSectionReader(sourceHandler, 0, sourceHandler.Size()))
		sourceHandler.Close()
		destinationHandler.Close()
		if err != nil {
			log.WithFields(log.Fields{
				"source":      f.Path,
				"destination": destination,
				"error":       err.Error(),
			}).Error("error copying data into new destination")
			return
		}

		err = b.database.Table("chunks").Where("file_id = ?", fileID).Update("downloaded", true).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("database error updating chunks")
		}
		err = b.database.Table("files").Where("id = ?", fileID).Update("downloaded", true).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("database error updating file")
		}
		err = b.database.Table("files").Where("id = ?", fileID).Update("path", destination).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("database error updating file")
		}

		return
	}

	// Make sure we're able to create the destination file
	testHandler, err := b.createEmptyFile(destination)
	if err != nil {
		log.WithFields(log.Fields{
			"path":  destination,
			"error": err.Error(),
		}).Error("error creating destination file")
		return
	} else {
		testHandler.Close()
	}
	if abandoning {
		removePartialDownload(b.platform, f.Path)
	}

	// Set up the database for downloading
	err = b.database.Table("chunks").Where("file_id = ?", fileID).Update("downloaded", false).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error updating chunks")
	}
	err = b.database.Table("files").Where("id = ?", fileID).Update("downloaded", false).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error updating file")
	}
	err = b.database.Table("files").Where("id = ?", fileID).Update("path", destination).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error updating file")
	}
	err = b.database.Table("files").Where("id = ?", fileID).Update("wanted", true).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error updating file")
	}

	// Make sure the chunk engine is aware of all offers
	var allChunks []chunk
	err = b.database.Where("file_id = ?", fileID).Find(&allChunks).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up chunks")
	}
	for _, c := range allChunks {
		var allOffers []chunkOffer
		err = b.database.Where("file_id = ? AND hash = ?", fileID, c.Hash).Find(&allOffers).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up chunk offers")
		}
		for i := range len(allOffers) {
			co := allOffers[i]
			b.addChunkOfferToChunkEngine(&co)
		}

		if c.EncryptedHash != "" {
			var allEncryptedOffers []encryptedChunkOffer
			err = b.database.Where("hash = ?", c.EncryptedHash).Find(&allEncryptedOffers).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up encrypted chunk offers")
			}
			for i := range len(allEncryptedOffers) {
				eco := allEncryptedOffers[i]
				b.addEncryptedChunkOfferToChunkEngine(&eco)
			}
		}
	}

	// Start requesting chunks
	fileDataDownloadedMutex.Lock()
	fileDataDownloaded[fileID] = 0
	fileDataDownloadedMutex.Unlock()
	b.emit(FileDownloadProgress{ID: fileID, Progress: 0})
}

// hashFileAt hashes what is at a location as the contents of a file, and reports whether anything readable was there
func (b *Bounce) hashFileAt(f file, location string) (bool, string) {
	reader, err := b.readFileAt(f, location)
	if err != nil {
		return false, ""
	}
	defer reader.Close()

	hasher := blake3.New()
	chunkData := make([]byte, fileChunkSize)
	for read := int64(0); read < reader.Size(); {
		length := min(int64(fileChunkSize), reader.Size()-read)
		if _, err := reader.ReadAt(chunkData[:length], read); err != nil {
			return false, ""
		}
		read += length
		hasher.Write(chunkData[:length])
	}

	allDataHash := make([]byte, 32)
	hasher.Digest().Read(allDataHash)
	return true, hashString([32]byte(allDataHash[:32]))
}

func (b *Bounce) CancelDownload(fileID ID) {
	b.enqueueAction(func() {
		b.cancelDownload(fileID)
	})
}

func (b *Bounce) cancelDownload(fileID ID) {
	chunkWritingMutex.Lock()
	defer chunkWritingMutex.Unlock()
	forgetDownloadProgress(fileID)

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

	err = b.database.Table("files").Where("id = ?", fileID).Update("wanted", false).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error updating file")
	}
	err = b.database.Table("files").Where("id = ?", fileID).Update("downloaded", false).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error updating file")
	}
	err = b.database.Table("chunks").Where("file_id = ?", fileID).Update("downloaded", false).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error updating chunks")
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
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up file")
		}
	}

	// Return if we have already created this chunk offer
	var offered int64
	err = b.database.Model(&chunkOffer{}).Where("file_id = ? AND hash = ? AND location = ? AND scope = ? AND destination = ?", c.FileID, c.Hash, b.localDeviceID, f.Scope, f.Destination).Count(&offered).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up our chunk offers")
	}
	if offered > 0 {
		return
	}

	// Create the chunk offer
	co := &chunkOffer{
		Signer:      b.localDeviceID,
		ID:          NewID(),
		Author:      b.currentUserID(),
		FileID:      c.FileID,
		Hash:        c.Hash,
		Location:    b.localDeviceID,
		Timestamp:   time.Now().Unix(),
		Scope:       f.Scope,
		Destination: f.Destination,
	}

	// Sign it
	wirePayload, err := msgpack.Marshal(co)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling chunk offer")
	}
	sig := b.signFrame(typeChunkOffer, wirePayload)

	// Save atomically with its signature and broadcast it
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(co).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, co.ID)
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error saving new chunk offer")
	}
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
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("cannot find file attempting to get delete at and whether it can be batch deleted")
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

func (cu *chunkUnavailable) getType() uint16 {
	return typeChunkUnavailable
}

func (cu *chunkUnavailable) getPayload() []byte {
	bytes, err := msgpack.Marshal(cu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal chunk unavailable")
	}
	return bytes
}

func (b *Bounce) handleChunkUnavailable(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	var cu chunkUnavailable
	err := unmarshalMsgpack(payload, &cu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling chunk unavailable")
		return nil, false
	}

	if b.encrypted {
		err := deleteEach[encryptedChunkStorageRequest](b.database, "hash = ? and source = ?", cu.Hash, peer)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error deleting encrypted chunk storage request")
		}
	} else {
		encryptedDeviceCacheMutex.Lock()
		_, encryptedPeer := encryptedDeviceCache[peer]
		encryptedDeviceCacheMutex.Unlock()

		if encryptedPeer {
			err := deleteEach[encryptedChunkOffer](b.database, "hash = ? and location = ?", cu.Hash, peer)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error deleting encrypted chunk offer")
			}

			var c chunk
			err = b.database.Where("encrypted_hash = ?", cu.Hash).Take(&c).Error
			if err == nil {
				b.chunkEngine.remove(peer, chunkKey{fileID: c.FileID, hash: c.Hash})
			}
		} else {
			err := deleteEach[chunkOffer](b.database, "file_id = ? AND hash = ? AND location = ?", cu.FileID, cu.Hash, peer)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error deleting chunk offer")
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
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up file")
		}
	}
	if b.platform.isBlobPath(f.Path) {
		return "", ErrFileInBlobs
	}

	return f.Path, nil
}

func (b *Bounce) FileDownloaded(fileID ID) bool {
	var f file
	err := b.database.Select("downloaded").Where("id = ?", fileID).First(&f).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up file")
		}
	}

	return f.Downloaded
}

func (b *Bounce) FileEmbedded(fileID ID) bool {
	var f file
	err := b.database.Select("size").Where("id = ?", fileID).First(&f).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up file")
		}
	}

	return f.Size <= EmbeddedFileLimit
}

func (b *Bounce) FileWanted(fileID ID) bool {
	var f file
	err := b.database.Select("wanted").Where("id = ?", fileID).First(&f).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up file")
		}
	}

	return f.Wanted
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
	hash := blake3.Sum256(data)
	chunkID := ID(hash)

	block, err := aes.NewCipher(key)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error encrypting chunk")
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error encrypting chunk")
	}

	indexBytes := encryptedChunkNonce(gcm.NonceSize(), index)
	ciphertext := gcm.Seal(nil, indexBytes, data, nil)
	encryptedHash := blake3.Sum256(ciphertext)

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

func hashString(hash [32]byte) string {
	return hex.EncodeToString(hash[:])
}

func validImage(data []byte) bool {
	_, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Debug("invalid image data")
	}
	return err == nil
}
