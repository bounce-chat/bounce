package chat

import (
	"time"

	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// A confirmation is a signature of an update group from a device which is broadcast to the entire group.
// This is used to establish which update groups are to be applied to a group in the case of a conflict
// and reduce the risk of a malicious former admin manipulating the update history.
type confirmation struct {
	wire.SignedContentFrame `msgpack:",inline" gorm:"embedded"`
	UpdateGroupID           ID
	Destination             ID `msgpack:"-"`
	Author                  ID `msgpack:"-"`
	CustomScope             ID `msgpack:"-"`
	Timestamp               int64
}

// A confirmation's ID is generated from the update it confirms, the device that signed it, and its timestamp.
// The author, destination and scope are resolved locally from those, so they are not content.
func (c *confirmation) generateID() ID {
	return newContentHasher(typeConfirmation, c.Nonce).
		id(c.UpdateGroupID).
		id(c.Signer).
		int64(c.Timestamp).
		generate()
}

func (c *confirmation) BeforeCreate(tx *gorm.DB) error {
	return beforeCreateSignedContent(c, "confirmation")
}

func (c *confirmation) AfterDelete(tx *gorm.DB) error {
	return afterDeleteFrame(tx, c.ID, typeConfirmation, true)
}

func (c *confirmation) getScope(_ ID) int {
	if c.CustomScope != NilID {
		return scopeCustom
	}
	return scopeGroup
}

// A custom scoped confirmation is addressed to its scope rather than its group, as with update groups
func (c *confirmation) getDestination(_ ID) ID {
	if c.CustomScope != NilID {
		return c.CustomScope
	}
	return c.Destination
}

func (c *confirmation) FrameType() uint16   { return typeConfirmation }
func (c *confirmation) getAuthor() ID       { return c.Author }
func (c *confirmation) getTimestamp() int64 { return c.Timestamp }

func (b *Bounce) handleConfirmation(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	if len(payload) > maximumSmallControlFramePayload {
		log.WithFields(log.Fields{"peer": peer, "size": len(payload)}).Warn("ignoring confirmation larger than maximum allowed payload size")
		return nil, false
	}

	if !catchUp {
		b.locks.catchUp.Lock()
		defer b.locks.catchUp.Unlock()
	}
	b.locks.group.Lock()
	defer b.locks.group.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}

	var c confirmation
	if err := unmarshalMsgpack(payload, &c); err != nil {
		log.WithError(err).Error("error unmarshalling confirmation")
		return nil, false
	}
	c.Signer = sig.DeviceID

	if !idMatchesContent(&c) {
		log.WithFields(log.Fields{"peer": peer, "id": c.GetID(), "content_id": c.generateID()}).Error("rejecting confirmation with an ID not generated from its content")
		return nil, false
	}

	dev, ok := b.getDeviceByID(c.Signer)
	if !ok {
		log.WithFields(log.Fields{"update_group_id": c.UpdateGroupID, "confirmation_id": c.ID, "signing_device": c.Signer}).Warn("ignoring confirmation from unknown device")
		return nil, false
	}
	c.Author = dev.UserID

	if b.rejectRevokedSigner(peer, dev, c.Timestamp) {
		log.WithFields(log.Fields{"id": c.ID, "signing_device": c.Signer}).Warn("ignoring confirmation signed by a device after it was revoked")
		b.ackNonLocal(peer, typeConfirmation, c.ID)
		return nil, false
	}
	if b.dropBlockedAuthor(peer, typeConfirmation, c.ID, c.Author, false) {
		return nil, false
	}

	// A device can confirm an update once; a second confirmation with a different nonce adds nothing to consensus.
	if existing, found := findOne[confirmation](b.database, "signer = ? AND update_group_id = ?", c.Signer, c.UpdateGroupID); found {
		if existing.ID == c.ID {
			return &existing, false
		}
		b.ackNonLocal(peer, typeConfirmation, c.ID)
		return nil, false
	}

	ug, found := findOne[updateGroup](b.database, "id = ?", c.UpdateGroupID)
	if !found {
		if !hasEarlyFrameCapacity[confirmation](b.database, "author", c.Author, b.limits.getMaximumEarlyConfirmationsPerAuthor(), b.limits.getMaximumEarlyConfirmations()) {
			log.WithFields(log.Fields{"id": c.ID, "author": c.Author}).Warn("dropping early confirmation: early confirmation limit reached")
			return nil, false
		}
		_, err := saveWithSignature(b.database, &c, sig, c.ID, false, nil)
		mustDB(err, "database error saving confirmation")
		b.markDeliveredTo(&c, peer)
		go b.sendAck(peer, typeConfirmation, c.ID)
		return nil, false
	}
	c.Destination = ug.Target
	c.CustomScope = ug.CustomScope

	_, err := saveWithSignature(b.database, &c, sig, c.ID, false, nil)
	mustDB(err, "database error saving confirmation")

	// Custom scoped updates remove us from a group, no need to update consensus there.
	// During catch-up, consensus is reloaded and written once at the end of the confirmations phase.
	if ug.CustomScope == NilID && !catchUp {
		b.reloadGroupConsensusSince(ug.Target, ug.Timestamp)
		b.writeGroupConsensus(ug.Target)
	}
	return &c, true
}

func (b *Bounce) sendConfirmation(ug updateGroup) *confirmation {
	if _, exists := findOne[confirmation](b.database, "signer = ? AND update_group_id = ?", b.localDeviceID, ug.ID); exists {
		return nil
	}
	c := &confirmation{
		UpdateGroupID: ug.ID,
		Destination:   ug.Target,
		Author:        b.currentUserID(),
		Timestamp:     time.Now().Unix(),
	}
	b.publishSignedFrame(c, nil)
	return c
}
