package chat

import (
	"errors"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

type ingestAction uint8

const (
	ingestAccept ingestAction = iota
	ingestDrop
	ingestAck
	ingestReject
)

type signedFrameModel interface {
	broadcastable
	SetSigner(ID)
}

type mintableFrame interface {
	broadcastable
	contentAddressable
	SetNonce(nonce)
	SetSigner(ID)
	SetID(ID)
}

func (b *Bounce) ackNonLocal(peer ID, frameType uint16, frameID ID) {
	if peer != NilID && peer != b.localDeviceID {
		go b.sendAck(peer, frameType, frameID)
	}
}

func (b *Bounce) replyDrop(peer ID, frameType uint16, frameID ID, action ingestAction) {
	switch action {
	case ingestAck:
		b.ackNonLocal(peer, frameType, frameID)
	case ingestReject:
		b.rejectMessage(peer, frameType, frameID)
	}
}

// lookupSignerRevoked returns (revokedAt, found).
func (b *Bounce) lookupSignerDevice(signer ID) (device, bool) {
	var d device
	err := b.database.Select("revoked_at").Where("id = ?", signer).First(&d).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return d, false
		}
		log.WithFields(log.Fields{"signer": signer, "error": err.Error()}).Fatal("database error looking up signing device")
	}
	return d, true
}

// dropBlockedAuthor returns true if author is blocked (and notifies a non-blocked relay peer to stop offering the frame).
func (b *Bounce) dropBlockedAuthor(peer ID, frameType uint16, frameID ID, author ID, useReject bool) bool {
	if !b.blockedUser(author) {
		return false
	}
	log.WithFields(log.Fields{"id": frameID, "author": author, "type": frameType}).Warn("ignoring frame from blocked user")
	if peerDev, ok := b.getDeviceByID(peer); ok && !b.blockedUser(peerDev.UserID) {
		if useReject {
			b.rejectMessage(peer, frameType, frameID)
		} else {
			b.ackNonLocal(peer, frameType, frameID)
		}
	}
	return true
}

// hasEarlyFrameCapacity checks per-author and global caps for unresolved early frames (confirmations, read receipts).
func hasEarlyFrameCapacity[T any](db *gorm.DB, authorCol string, author ID, perAuthorLimit, globalLimit int) bool {
	if countRows[T](db, "destination = ? AND "+authorCol+" = ?", NilID, author) >= int64(perAuthorLimit) {
		return false
	}
	if countRows[T](db, "destination = ?", NilID) >= int64(globalLimit) {
		return false
	}
	return true
}

type signedIngestOpts[T any] struct {
	name                 string
	frameType            uint16
	useRejectMessage     bool // true for directMessage/groupMessage; false uses sendAck
	skipContentID        bool
	skipRevocationCheck  bool
	revokedTimestampZero bool // true for readReceipt (passes 0 to rejectRevokedSigner)
	revokedAnyTime       bool // true for draft (checks signerDevice.RevokedAt != 0)
	checkAuthor          func(f *T) ID
	skipBlockedCheck     bool
	skipDuplicateCheck   bool
	onConflictDoNothing  bool
	dropOnConflict       bool
	preAuthValidate      func(f *T) ingestAction // runs before signer/auth checks (optional)
	validate             func(f *T) ingestAction // runs after duplicate check (optional)
	extraTx              func(tx *gorm.DB, f *T) error
	onSaved              func(f *T)
}

func ingestSignedFrame[T any, PT interface {
	*T
	signedFrameModel
}](b *Bounce, peer ID, payload []byte, sig *signature, opts signedIngestOpts[T]) (broadcastable, bool) {
	if sig == nil || !sig.Verified {
		return nil, false
	}
	var frame T
	fp := PT(&frame)
	if err := unmarshalMsgpack(payload, fp); err != nil {
		log.WithError(err).Errorf("error unmarshalling %s", opts.name)
		return nil, false
	}
	fp.SetSigner(sig.DeviceID)

	if !opts.skipContentID {
		if ca, ok := any(fp).(contentAddressable); ok && !idMatchesContent(ca) {
			log.WithFields(log.Fields{"peer": peer, "id": fp.GetID(), "content_id": ca.generateID()}).Errorf("rejecting %s with an ID not generated from its content", opts.name)
			return nil, false
		}
	}

	if opts.preAuthValidate != nil {
		if act := opts.preAuthValidate(&frame); act != ingestAccept {
			b.replyDrop(peer, opts.frameType, fp.GetID(), act)
			return nil, false
		}
	}

	if !opts.skipRevocationCheck {
		signerDev, found := b.lookupSignerDevice(sig.DeviceID)
		if !found {
			log.WithField("signer", sig.DeviceID).Debugf("signer device not found for %s", opts.name)
			return nil, false
		}
		var revoked bool
		if opts.revokedAnyTime {
			revoked = signerDev.RevokedAt != 0
		} else {
			ts := fp.getTimestamp()
			if opts.revokedTimestampZero {
				ts = 0
			}
			revoked = b.rejectRevokedSigner(peer, signerDev, ts)
		}
		if revoked {
			log.WithFields(log.Fields{"id": fp.GetID(), "signer": sig.DeviceID}).Warnf("ignoring %s signed by revoked device", opts.name)
			if opts.useRejectMessage {
				b.rejectMessage(peer, opts.frameType, fp.GetID())
			} else {
				b.ackNonLocal(peer, opts.frameType, fp.GetID())
			}
			return nil, false
		}
	}

	if opts.checkAuthor != nil {
		author := opts.checkAuthor(&frame)
		if !sig.signedByUser(author) {
			log.WithFields(log.Fields{"id": fp.GetID(), "signer": sig.DeviceID, "author": author}).Warnf("ignoring %s signed by wrong user", opts.name)
			return nil, false
		}
		if !opts.skipBlockedCheck && author != b.currentUserID() && b.dropBlockedAuthor(peer, opts.frameType, fp.GetID(), author, opts.useRejectMessage) {
			return nil, false
		}
	}

	if !opts.skipDuplicateCheck {
		if existing, exists := findOne[T](b.database, "id = ?", fp.GetID()); exists {
			return PT(&existing), false
		}
	}

	if opts.validate != nil {
		if act := opts.validate(&frame); act != ingestAccept {
			b.replyDrop(peer, opts.frameType, fp.GetID(), act)
			return nil, false
		}
	}

	var extra func(*gorm.DB) error
	if opts.extraTx != nil {
		extra = func(tx *gorm.DB) error { return opts.extraTx(tx, &frame) }
	}
	inserted, err := saveWithSignature(b.database, fp, sig, fp.GetID(), opts.onConflictDoNothing, extra)
	mustDB(err, "database error saving "+opts.name)
	if !inserted && opts.dropOnConflict {
		b.ackNonLocal(peer, opts.frameType, fp.GetID())
		return nil, false
	}

	if opts.onSaved != nil {
		opts.onSaved(&frame)
	}
	return fp, true
}

// mintSignedFrame assigns nonce, local signer, and content ID, signs the frame, and persists frame + signature atomically.
func (b *Bounce) mintSignedFrame(f mintableFrame, extra func(*gorm.DB) error) *signature {
	f.SetNonce(newNonce())
	f.SetSigner(b.localDeviceID)
	f.SetID(f.generateID())
	sig := b.signFrame(f.FrameType(), marshalPayload(f))
	_, err := saveWithSignature(b.database, f, sig, f.GetID(), false, extra)
	mustDB(err, "database error saving signed frame")
	return sig
}

// publishSignedFrame mints, persists, and broadcasts a content-addressed signed frame.
func (b *Bounce) publishSignedFrame(f mintableFrame, extra func(*gorm.DB) error) *signature {
	sig := b.mintSignedFrame(f, extra)
	b.broadcast(f)
	return sig
}
