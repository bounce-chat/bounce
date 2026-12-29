package chat

import (
	"errors"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

var (
	maximumEarlyConfirmationsPerAuthor = 200
	maximumEarlyConfirmations          = 2000
)

// A confirmation is a signature of an update group from a device which is broadcast to the entire group.
// This is used to establish which update groups are to be applied to a group in the case of a conflict
// and reduce the risk of a malicious former admin manipulating the update history.
type confirmation struct {
	Signer        ID `msgpack:"-" gorm:"not null"`
	ID            ID `gorm:"primary_key;"`
	Nonce         nonce
	UpdateGroupID ID
	Destination   ID `msgpack:"-"`
	Author        ID `msgpack:"-"`
	CustomScope   ID `msgpack:"-"`
	Timestamp     int64
	SavedAt       int64 `msgpack:"-"`
}

func (c *confirmation) getNonce() nonce {
	return c.Nonce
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
	if c.Signer == NilID || !idMatchesContent(c) {
		return errors.New("confirmation ID is not generated from its content")
	}
	c.SavedAt = time.Now().Unix()
	return nil
}

func (c *confirmation) AfterDelete(tx *gorm.DB) error {
	if c.ID == NilID {
		return nil
	}
	if err := tx.Where("frame_id = ? AND frame_type = ?", c.ID, typeConfirmation).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	return deleteSignature(tx, c.ID, typeConfirmation)
}

func (c *confirmation) getID() ID {
	return c.ID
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

func (c *confirmation) getType() uint16 {
	return typeConfirmation
}

func (c *confirmation) getPayload() []byte {
	bytes, err := msgpack.Marshal(c)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling confirmation")
	}

	return bytes
}

func (c *confirmation) getAuthor() ID {
	return c.Author
}

func (c *confirmation) getTimestamp() int64 {
	return c.Timestamp
}

func (c *confirmation) getSavedAt() int64 {
	return c.SavedAt
}

func (b *Bounce) handleConfirmation(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	if len(payload) > maximumSmallControlFramePayload {
		log.WithFields(log.Fields{
			"peer": peer,
			"size": len(payload),
		}).Warn("ignoring confirmation larger than maximum allowed payload size")
		return nil, false
	}

	if !catchUp {
		catchUpMutex.Lock()
		defer catchUpMutex.Unlock()
	}
	groupMutex.Lock()
	defer groupMutex.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}

	// Unmarshal the confirmation
	var c confirmation
	err := unmarshalMsgpack(payload, &c)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling confirmation")
		return nil, false
	}
	c.Signer = sig.DeviceID

	// Make sure the ID is generated from the content
	if !idMatchesContent(&c) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         c.getID(),
			"content_id": c.generateID(),
		}).Error("rejecting confirmation with an ID not generated from its content")
		return nil, false
	}

	// Look up and assign the user who signed this confirmation
	dev, ok := b.getDeviceByID(c.Signer)
	if !ok {
		log.WithFields(log.Fields{
			"update_group_id": c.UpdateGroupID,
			"confirmation_id": c.ID,
			"signing_device":  c.Signer,
		}).Warn("ignoring confirmation from unknown device")
		return nil, false
	}
	c.Author = dev.UserID

	// Do not allow frames from revoked devices
	if b.rejectRevokedSigner(peer, dev, c.Timestamp) {
		log.WithFields(log.Fields{
			"id":             c.ID,
			"signing_device": c.Signer,
		}).Warn("ignoring confirmation signed by a device after it was revoked")
		if peer != NilID && peer != b.localDeviceID {
			go b.sendAck(peer, typeConfirmation, c.ID)
		}
		return nil, false
	}

	// Ignore anything from a blocked user
	if blockedUser(c.Author) {
		log.WithFields(log.Fields{
			"id":     c.ID,
			"author": c.getAuthor(),
		}).Warn("ignoring confirmation from blocked user")

		if peerDev, ok := b.getDeviceByID(peer); ok {
			if !blockedUser(peerDev.UserID) {
				go b.sendAck(peer, typeConfirmation, c.ID)
			}
		}
		return nil, false
	}

	// Check if we already have this specific confirmation, or the same confirmation with a different nonce.
	// A device can confirm an update once, a second confirmation of the same update from the same device with
	// a different nonce and ID adds nothing to consensus and is neither stored nor passed on.
	var existingConfirmation confirmation
	err = b.database.Where("signer = ? AND update_group_id = ?", c.Signer, c.UpdateGroupID).First(&existingConfirmation).Error
	if err == nil {
		if existingConfirmation.ID == c.ID {
			return &existingConfirmation, false
		}
		log.WithFields(log.Fields{
			"update_group_id": c.UpdateGroupID,
			"signing_device":  c.Signer,
			"held":            existingConfirmation.ID,
			"received":        c.ID,
		}).Debug("ignoring repeated confirmation of an update by a device")
		if peer != NilID && peer != b.localDeviceID {
			go b.sendAck(peer, typeConfirmation, c.ID)
		}
		return nil, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up confirmation")
	}

	// Look up the update group that is being signed
	var ug updateGroup
	err = b.database.Where("id = ?", c.UpdateGroupID).First(&ug).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Cap unresolved early confirmations so a contact cannot fill the table with confirmations
			// for nonexistent update IDs.  Over-cap confirmations are dropped without acking so honest
			// out-of-order confirmations can be re-offered once the update arrives.
			var authorEarlyCount int64
			err = b.database.Model(&confirmation{}).
				Where("destination = ? AND author = ?", NilID, c.Author).
				Count(&authorEarlyCount).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error counting early confirmations for author")
			}
			if authorEarlyCount >= int64(maximumEarlyConfirmationsPerAuthor) {
				log.WithFields(log.Fields{
					"id":     c.ID,
					"author": c.Author,
					"count":  authorEarlyCount,
				}).Warn("dropping early confirmation: author early confirmation limit reached")
				return nil, false
			}

			var totalEarlyCount int64
			err = b.database.Model(&confirmation{}).
				Where("destination = ?", NilID).
				Count(&totalEarlyCount).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error counting early confirmations")
			}
			if totalEarlyCount >= int64(maximumEarlyConfirmations) {
				log.WithFields(log.Fields{
					"id":     c.ID,
					"author": c.Author,
					"count":  totalEarlyCount,
				}).Warn("dropping early confirmation: global early confirmation limit reached")
				return nil, false
			}

			// We have a confirmation for an update group that we don't have yet, save the confirmation
			// and its signature atomically so that it can be taken into account whenever the update group shows up
			err = b.database.Transaction(func(tx *gorm.DB) error {
				if err := tx.Create(&c).Error; err != nil {
					return err
				}
				return saveSignature(tx, sig, c.ID)
			})
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error saving confirmation")
			}
			// We can't broadcast it yet without a destination, but we do manually ack to the peer that sent it
			b.markDeliveredTo(&c, peer)
			go b.sendAck(peer, typeConfirmation, c.ID)
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up update group")
		}
	}
	c.Destination = ug.Target
	c.CustomScope = ug.CustomScope

	// Save it atomically with its signature
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&c).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, c.ID)
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving confirmation")
	}

	// Custom scoped updates remove us from a group, no need to update consensus there.
	// During catch-up, consensus is reloaded and written once at the end of the confirmations phase.
	if ug.CustomScope == NilID && !catchUp {
		// Update the group state without committing to the database or sending to the UI
		b.reloadGroupConsensusSince(ug.Target, ug.Timestamp)

		// Update the group state in the database and UI
		b.writeGroupConsensus(ug.Target)
	}
	return &c, true
}

func (b *Bounce) sendConfirmation(ug updateGroup) *confirmation {
	// Check if we already confirmed this update
	var existingConfirmation confirmation
	err := b.database.Where("signer = ? AND update_group_id = ?", b.localDeviceID, ug.ID).First(&existingConfirmation).Error
	if err == nil {
		// We already signed this update group
		return nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up confirmation")
	}

	// Create a confirmation
	c := confirmation{
		Signer:        b.localDeviceID,
		Nonce:         newNonce(),
		UpdateGroupID: ug.ID,
		Destination:   ug.Target,
		Author:        b.currentUserID(),
		Timestamp:     time.Now().Unix(),
	}
	c.ID = c.generateID()
	wirePayload, err := msgpack.Marshal(&c)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling confirmation")
	}
	sig := b.signFrame(typeConfirmation, wirePayload)

	// Save it atomically with its signature
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&c).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, c.ID)
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving confirmation")
	}

	// Broadcast it
	b.broadcast(&c)
	return &c
}
