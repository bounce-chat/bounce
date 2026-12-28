package chat

import (
	"errors"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// A group creation captures the original state of a group.  This is the original source of truth on the structure of a group, and all
// modifications from this point on are done with updateGroup frames.  The ID of a group is determined by a hash of the original
// marshalled group that is contained in this structure.  This prevents any modification to the group during broadcast, as future frames
// are referencing this group via a hash of its original state.
type groupCreation struct {
	SignedFrame
	ID        ID `gorm:"primary_key;"`
	Nonce     nonce
	Timestamp int64
	SavedAt   int64  `msgpack:"-"`
	Data      []byte `gorm:"not null"` // Original group structure, msgpacked

	// The secret that establishes the group's first key, wrapped for the creator (see group_key.go)
	KeyWraps      []groupKeyWrap `gorm:"serializer:json"`
	KeySecretHash []byte
}

func (gc *groupCreation) getNonce() nonce {
	return gc.Nonce
}

func (gc *groupCreation) generateID() ID {
	hasher := newContentHasher(typeGroupCreation, gc.Nonce).
		int64(gc.Timestamp).
		bytes(gc.Data).
		id(gc.Signer)
	return hashGroupKeyMaterial(hasher, gc.KeyWraps, gc.KeySecretHash).generate()
}

func (gc *groupCreation) BeforeCreate(tx *gorm.DB) error {
	if gc.Signer == NilID || !idMatchesContent(gc) {
		return errors.New("group creation ID is not generated from its content")
	}
	if err := validGroupKeyMaterial(gc.KeyWraps, gc.KeySecretHash); err != nil {
		return err
	}
	gc.SavedAt = time.Now().Unix()
	return nil
}

func (gc *groupCreation) AfterDelete(tx *gorm.DB) error {
	if gc.ID == NilID {
		return nil
	}
	return tx.Where("frame_id = ? AND frame_type = ?", gc.ID, typeGroupCreation).Delete(&deliveryRecord{}).Error
}

func (gc *groupCreation) getID() ID {
	return gc.ID
}

func (gc *groupCreation) getScope(_ ID) int {
	return scopeGroupWithInvites
}

func (gc *groupCreation) getDestination(_ ID) ID {
	return gc.ID
}

func (gc *groupCreation) getType() uint16 {
	return typeGroupCreation
}

func (gc *groupCreation) getPayload() []byte {
	bytes, err := msgpack.Marshal(signedContainer{
		Payload:   gc.OriginalPayload,
		Signature: gc.Signature,
		Signer:    gc.Signer,
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling group creation's signed container")
	}

	return bytes
}

func (gc *groupCreation) getAuthor() ID {
	// Since group creations will never be broadcast globally, we don't
	// need to accurately report the author
	return NilID
}

func (gc *groupCreation) getTimestamp() int64 {
	return gc.Timestamp
}

func (gc *groupCreation) getSavedAt() int64 {
	return gc.SavedAt
}

func (b *Bounce) handleGroupCreation(peer ID, payload []byte, catchUp bool) (broadcastable, bool) {
	if !catchUp {
		catchUpMutex.Lock()
		defer catchUpMutex.Unlock()
	}
	groupMutex.Lock()
	defer groupMutex.Unlock()

	// Unmarshal the signed container first; the creator's device public key travels inside gc.Data so even a
	// stranger's groupCreation can be cryptographically verified before their user row exists in our DB.
	var sc signedContainer
	err := unmarshalMsgpack(payload, &sc)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling signed container for group creation")
		return nil, false
	}
	var gc groupCreation
	err = unmarshalMsgpack(sc.Payload, &gc)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling group creation")
		return nil, false
	}
	gc.OriginalPayload = sc.Payload
	gc.Signature = sc.Signature
	gc.Signer = sc.Signer

	// Ignore group creations for blocked groups
	for _, blockedGroup := range b.blockedGroups() {
		if gc.ID == blockedGroup {
			return nil, false
		}
	}

	// A creation carries one user record, the creator's, so its size is bounded the same way an invite's is.  The
	// largest legitimate creation, a creator with the maximum number of devices and the longest names, is a little
	// over half of this.  Checked before the blob is decoded or hashed, so an oversized one costs nothing.
	if len(gc.Data) > maximumUserRecordBytes {
		log.WithFields(log.Fields{
			"peer": peer,
			"size": len(gc.Data),
		}).Warn("rejecting group creation that is too large")
		return nil, false
	}

	// Make sure the ID of this group creation is generated from its content
	if !idMatchesContent(&gc) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         gc.getID(),
			"content_id": gc.generateID(),
		}).Error("rejecting group creation with an ID not generated from its content")
		return nil, false
	}

	// Unmarshall the group
	var g group
	err = unmarshalMsgpack(gc.Data, &g)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling group")
		return nil, false
	}

	// Assign the group ID as the group creation ID
	g.ID = gc.ID

	// Make sure the timestamps match
	if gc.Timestamp != g.CreatedAt {
		log.WithFields(log.Fields{
			"timestamp":        gc.Timestamp,
			"group_created_at": g.CreatedAt,
		}).Error("rejecting group creation with timestamp mismatch")
		return nil, false
	}

	// Validate the fields on the group
	if err := validGroupCreationRecord(g); err != nil {
		log.WithFields(log.Fields{
			"peer":     peer,
			"group_id": g.ID,
			"error":    err.Error(),
		}).Warn("rejecting group creation with invalid group record")
		return nil, false
	}

	// The creation wraps the group's first secret for its creator, who is the only member, and for nobody else
	if err := validGroupKeyMaterial(gc.KeyWraps, gc.KeySecretHash); err != nil || len(gc.KeyWraps) > 1 {
		log.WithFields(log.Fields{
			"peer":     peer,
			"group_id": g.ID,
		}).Warn("rejecting group creation with invalid key material")
		return nil, false
	}
	if len(gc.KeyWraps) == 1 && gc.KeyWraps[0].UserID != g.CreatedBy {
		log.WithFields(log.Fields{
			"peer":     peer,
			"group_id": g.ID,
		}).Warn("rejecting group creation whose key is wrapped for someone other than its creator")
		return nil, false
	}

	// Make sure this group has one user, who is also the admin and creator
	if len(g.Users) != 1 {
		log.Warn("ignoring group creation that contains more than one user")
		return nil, false
	}
	if g.Users[0].ID != g.CreatedBy {
		log.Warn("ignoring group creation that does not include the creator as the only user in the group")
		return nil, false
	}
	if g.Users[0].ID.String() != g.Admins {
		log.Warn("ignoring group creation that does not have the only user as the only admin")
		return nil, false
	}

	// Make sure that one of the devices in this group signed the creation of this group, and verify its ML-DSA-87 signature
	var signerDev device
	signingDeviceInGroup := false
	for _, u := range g.Users {
		for _, dev := range u.Devices {
			if dev.ID == gc.Signer {
				signerDev = dev
				signingDeviceInGroup = true
				break
			}
		}
	}
	if !signingDeviceInGroup {
		log.WithFields(log.Fields{
			"signing_device": gc.Signer,
		}).Warn("rejecting group creation not signed by any of the original devices")
		return nil, false
	}
	if !validDeviceSigningPublicKey(signerDev.SignatureGeneration, signerDev.PublicSigningKey) ||
		deviceIDFromSigningKey(signerDev.SignatureGeneration, signerDev.PublicSigningKey) != gc.Signer ||
		!verifyWithDeviceKey(signerDev.SignatureGeneration, signerDev.PublicSigningKey, signedContainerHash(typeGroupCreation, sc.Payload), sc.Signature, deviceSignedContainerContext) {
		log.WithFields(log.Fields{
			"signing_device": gc.Signer,
		}).Warn("rejecting group creation with invalid signed container signature")
		return nil, false
	}

	// Check that the creator user has valid fields and a valid device group
	if err := validUserRecord(g.Users[0]); err != nil {
		log.WithFields(log.Fields{
			"peer":    peer,
			"user_id": g.Users[0].ID,
			"error":   err.Error(),
		}).Warn("ignoring group creation that contains invalid user record")
		return nil, false
	}
	if !b.hasValidDeviceGroup(g.Users[0]) {
		log.WithFields(log.Fields{
			"peer":    peer,
			"user_id": g.Users[0].ID,
		}).Warn("ignoring group that contains user with invalid device group")
		return nil, false
	}

	// If we already know about this group, ack it, mark as delivered, and return
	var existingGroupCreation groupCreation
	err = b.database.Where("id = ?", gc.ID).First(&existingGroupCreation).Error
	if err == nil {
		return &existingGroupCreation, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error looking up group creation")
	}

	// Do not accept a newly arriving group creation signed by an already-revoked device unless an
	// unrevoked, non-blocked known peer (or known encrypted device of an unblocked user) is sharing an existing group with us.
	if signerDev, ok := b.getDeviceByID(gc.Signer); ok && signerDev.RevokedAt != 0 {
		peerDev, peerKnown := b.getDeviceByID(peer)
		peerAllowed := peerKnown && peerDev.RevokedAt == 0 && !blockedUser(peerDev.UserID)
		if !peerAllowed {
			if encOwner := b.encryptedDeviceOwner(peer); encOwner != NilID && !blockedUser(encOwner) {
				peerAllowed = true
			}
		}
		if !peerAllowed {
			log.WithFields(log.Fields{
				"id":             gc.ID,
				"signing_device": gc.Signer,
				"peer":           peer,
			}).Warn("rejecting group creation signed by revoked device")
			return nil, false
		}
	}

	// Save the group creation in the database
	err = b.database.Create(&gc).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error saving new group creation")
		return nil, false
	}
	groupImages, _ := parseIDList(g.Images)
	for _, imageID := range groupImages {
		b.activateReferencedFile(imageID)
	}

	// Ack and delivery track all of the devices included in this group creation
	for _, u := range g.Users {
		for _, dev := range u.Devices {
			go b.sendAck(peer, typeDevice, dev.ID)
			b.markDeliveredTo(&dev, peer)
		}
	}

	// Start tracking this group's state in the consensus store, and notify
	// the UI / update the database if this is in real time.  During catch-up,
	// consensus is reloaded once at the end of the phase.
	if !catchUp {
		b.reloadGroupConsensus(g.ID)
		b.writeGroupConsensus(g.ID)
	}

	return &gc, true
}

func (b *Bounce) groupCreationEmbeddedGroup(groupID ID) (group, error) {
	var gc groupCreation
	err := b.database.First(&gc, "id = ?", groupID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return group{}, err
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up group creation")
		}
	}

	var g group
	err = unmarshalMsgpack(gc.Data, &g)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling group in group creation")
		return group{}, err
	}
	g.ID = groupID

	return g, nil
}
