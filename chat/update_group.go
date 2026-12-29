package chat

import (
	"encoding/binary"
	"errors"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const updateGroupTypeChangeName = uint16(0)
const updateGroupTypeInviteUser = uint16(1)
const updateGroupTypeRemoveUser = uint16(2)
const updateGroupTypeChangeMutedUntil = uint16(3)
const updateGroupTypeChangeRetention = uint16(4)
const updateGroupTypeSetClearBefore = uint16(5)
const updateGroupTypePromoteAdmin = uint16(6)
const updateGroupTypeDemoteAdmin = uint16(7)
const updateGroupTypeChangeUserManagementPermission = uint16(8)
const updateGroupTypeChangeGroupEditsPermission = uint16(9)
const updateGroupTypeChangePostingPermission = uint16(10)
const updateGroupTypeDelete = uint16(11)
const updateGroupTypeBlock = uint16(12)
const updateGroupTypeSetReadReceiptSettings = uint16(13)
const updateGroupTypeSetTypingIndicatorSettings = uint16(14)
const updateGroupTypeSetImage = uint16(15)
const updateGroupTypeRevokeInvite = uint16(16)
const updateGroupTypeRespondToInvite = uint16(17)
const updateGroupTypeRotateKey = uint16(18)

const permissionUnrestricted = 0x00
const permissionRestricted = 0x01

const rejectInvite = 0x00
const acceptInvite = 0x01

// A user record, with its device group, travels inside group invites and group creations.  Both are capped here to
// prevent a disk filling attack; the largest legitimate record (1024 devices, longest names) is a little over half.
const maximumUserRecordBytes = 40 * 1024 * 1024

var errUpdateGroupWithUnknownType = errors.New("update group has unknown update type")
var errInvalidGroupName = errors.New("invalid group name")
var errMutedUntilOnlyMutableBySelf = errors.New("group muted until settings can only be modified by current user")
var errReadReceiptOnlyMutableBySelf = errors.New("group read receipt settings can only be modified by current user")
var errTypingIndicatorOnlyMutableBySelf = errors.New("group typing indicator settings can only be modified by current user")
var errUserNotFound = errors.New("no user found with that ID")
var errNoPermissionToEditGroup = errors.New("user does not have permission to edit group")
var errNoPermissionToManageUsers = errors.New("user does not have permission to manage users")
var errCannotPromoteAdminNotInGroup = errors.New("cannot promote a user that is not a member of a group to admin")
var errInvalidPermissionPayloadLength = errors.New("permission payload must be one byte")
var errInvalidPermissionByte = errors.New("invalid permission byte")
var errUpdateNotApplied = errors.New("update could not be applied")
var errGroupNotFound = errors.New("group not found")
var errUserNotInGroup = errors.New("user is not in group")

var errAdminRequired = errors.New("this action can only be performed by admins")
var errCannotDemoteAdminWhoDeletedGroup = errors.New("admins who deleted group cannot be demoted")
var errAlreadyDeleted = errors.New("group already deleted")
var errMustBeInvitedToRespond = errors.New("user must have active invite to group in order to respond to invite")
var errNonAdminCannotRemoveAdmin = errors.New("non-admin users cannot remove admins from groups")

// An updateGroup frame changes the settings and status of a group, such as permissions, membership, retention, or notification settings.
// Some settings, like retention and membership, must be observed by all participants of the group, where others like notification are only
// sent to sync devices.  The data field of the structure contains different data depending on the type of update.
type updateGroup struct {
	Signer        ID `msgpack:"-" gorm:"not null"`
	ID            ID `gorm:"primary_key;"`
	Nonce         nonce
	Actor         ID
	Target        ID
	Timestamp     int64
	SavedAt       int64 `msgpack:"-"`
	Type          uint16
	Data          []byte
	CustomScope   ID             `msgpack:"-"`
	Confirmations []confirmation `msgpack:"-"`

	// Group key material, see group_key.go.  Updates that shrink the membership, and explicit key rotations, carry a
	// fresh secret wrapped for every remaining member; invites carry the chain so far wrapped for the invitee.
	KeyWraps            []groupKeyWrap `gorm:"serializer:json"`
	KeySecretHash       []byte
	KeyBaseEpoch        ID
	Applied             bool `msgpack:"-"`
	Notified            bool `msgpack:"-"`
	UnverifiedSignature bool `msgpack:"-"`
	Seen                bool `msgpack:"-"`
	ServedBy            ID   `msgpack:"-"`
	DeliveryCleared     bool `msgpack:"-"`
}

func (ug *updateGroup) getNonce() nonce {
	return ug.Nonce
}

// The key material is part of the content: the ID is what members confirm, so it has to name one set of wraps and
// one commitment to the secret, or an author could hand different members different ones under the same update.
func (ug *updateGroup) generateID() ID {
	hasher := newContentHasher(typeUpdateGroup, ug.Nonce).
		id(ug.Actor).
		id(ug.Target).
		int64(ug.Timestamp).
		uint16(ug.Type).
		bytes(ug.Data).
		id(ug.Signer)
	return hashGroupKeyMaterial(hasher, ug.KeyWraps, ug.KeySecretHash).id(ug.KeyBaseEpoch).generate()
}

func (ug *updateGroup) BeforeCreate(tx *gorm.DB) error {
	if ug.Signer == NilID || !idMatchesContent(ug) {
		return errors.New("update group ID is not generated from its content")
	}
	if err := validGroupKeyMaterial(ug.KeyWraps, ug.KeySecretHash); err != nil {
		return err
	}
	ug.SavedAt = time.Now().Unix()

	if len(ug.CustomScope) == 0 {
		ug.CustomScope = NilID
	}

	return nil
}

func (ug *updateGroup) AfterDelete(tx *gorm.DB) error {
	if ug.ID == NilID {
		return nil
	}
	err := deleteEach[confirmation](tx, "update_group_id = ?", ug.ID)
	if err != nil {
		return err
	}

	// A deleted group's updates share one custom scope, so it goes only with the last of them
	if ug.CustomScope != NilID {
		var updates, confirmations int64
		err = tx.Model(&updateGroup{}).Where("custom_scope = ? AND id != ?", ug.CustomScope, ug.ID).Count(&updates).Error
		if err != nil {
			return err
		}
		err = tx.Model(&confirmation{}).Where("custom_scope = ?", ug.CustomScope).Count(&confirmations).Error
		if err != nil {
			return err
		}
		if updates == 0 && confirmations == 0 {
			err = tx.Where("id = ?", ug.CustomScope).Delete(&customScope{}).Error
			if err != nil {
				return err
			}
		}
	}

	if err := tx.Where("frame_id = ? AND frame_type = ?", ug.ID, typeUpdateGroup).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	return deleteSignature(tx, ug.ID, typeUpdateGroup)
}

func (ug *updateGroup) getID() ID {
	return ug.ID
}

func (ug *updateGroup) getScope(myID ID) int {
	if ug.Type == updateGroupTypeChangeMutedUntil || ug.Type == updateGroupTypeSetReadReceiptSettings || ug.Type == updateGroupTypeSetTypingIndicatorSettings {
		return scopeSync
	}

	if ug.CustomScope != NilID {
		return scopeCustom
	}

	return scopeGroupWithInvites
}

func (ug *updateGroup) getDestination(myID ID) ID {
	if ug.CustomScope != NilID {
		return ug.CustomScope
	}
	return ug.Target
}

func (ug *updateGroup) getType() uint16 {
	return typeUpdateGroup
}

func (ug *updateGroup) getPayload() []byte {
	bytes, err := msgpack.Marshal(ug)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update group")
	}

	return bytes
}

func (ug *updateGroup) getAuthor() ID {
	return ug.Actor
}

func (ug *updateGroup) getTimestamp() int64 {
	return ug.Timestamp
}

func (ug *updateGroup) getSavedAt() int64 {
	return ug.SavedAt
}

func (ug *updateGroup) confirmingUsers(possibleUsers []ID) int {
	possible := map[ID]bool{}
	for _, id := range possibleUsers {
		possible[id] = true
	}

	users := make(map[ID]bool)
	for _, c := range ug.Confirmations {
		if _, ok := possible[c.Author]; ok {
			users[c.Author] = true
		} else {
			log.WithFields(log.Fields{
				"update_group_id": ug.ID,
				"offending_user":  c.Author,
			}).Warn("update group has a confirmation that wasn't created by a possible user")
		}
	}
	if _, ok := possible[ug.getAuthor()]; ok {
		users[ug.getAuthor()] = true
	}

	return len(users)
}

func (ug *updateGroup) permissionPayloadIsRestricted() (bool, error) {
	if len(ug.Data) != 1 {
		return true, errInvalidPermissionPayloadLength
	}

	if ug.Data[0] == permissionRestricted {
		return true, nil
	} else if ug.Data[0] == permissionUnrestricted {
		return false, nil
	}

	return true, errInvalidPermissionByte
}

func (ug *updateGroup) validPayloadFormat() bool {
	if ug.Timestamp < 0 {
		return false
	}

	// Key material is stored as it arrives, so its shape and size are checked here, and only the updates that have
	// a use for it may carry any: an invite carries the chain, and a removal, a revoked invite or a rotation carries
	// a secret
	if validGroupKeyMaterial(ug.KeyWraps, ug.KeySecretHash) != nil {
		return false
	}
	switch ug.Type {
	case updateGroupTypeInviteUser:
		if len(ug.KeySecretHash) != 0 || ug.KeyBaseEpoch != NilID {
			return false
		}
	case updateGroupTypeRemoveUser, updateGroupTypeRevokeInvite, updateGroupTypeRotateKey:
	default:
		if !ug.carriesNoGroupKeyMaterial() {
			return false
		}
	}

	switch ug.Type {
	case updateGroupTypeChangeName:
		return validGroupName(string(ug.Data))
	case updateGroupTypeSetImage:
		_, err := IDFromBytes(ug.Data)
		return err == nil
	case updateGroupTypeInviteUser:
		if len(ug.Data) > maximumUserRecordBytes {
			return false
		}
		var u user
		err := unmarshalMsgpack(ug.Data, &u)
		if err != nil {
			return false
		}
		return validUserRecord(u) == nil
	case updateGroupTypeRemoveUser:
		_, err := IDFromBytes(ug.Data)
		return err == nil
	case updateGroupTypeChangeRetention:
		return len(ug.Data) == 8
	case updateGroupTypeChangeMutedUntil:
		return len(ug.Data) == 8
	case updateGroupTypeSetClearBefore:
		return len(ug.Data) == 0
	case updateGroupTypePromoteAdmin:
		_, err := IDFromBytes(ug.Data)
		return err == nil
	case updateGroupTypeDemoteAdmin:
		_, err := IDFromBytes(ug.Data)
		return err == nil
	case updateGroupTypeChangeUserManagementPermission:
		_, err := ug.permissionPayloadIsRestricted()
		return err == nil
	case updateGroupTypeChangeGroupEditsPermission:
		_, err := ug.permissionPayloadIsRestricted()
		return err == nil
	case updateGroupTypeChangePostingPermission:
		_, err := ug.permissionPayloadIsRestricted()
		return err == nil
	case updateGroupTypeDelete:
		return len(ug.Data) == 0
	case updateGroupTypeBlock:
		return len(ug.Data) == 0
	case updateGroupTypeSetReadReceiptSettings:
		if len(ug.Data) != 2 {
			return false
		}
		if !(ug.Data[0] == readReceiptsDefaultValue || ug.Data[0] == readReceiptsOverriddenValue) {
			return false
		}
		if !(ug.Data[1] == readReceiptsEnabledValue || ug.Data[1] == readReceiptsDisabledValue) {
			return false
		}
		return true
	case updateGroupTypeSetTypingIndicatorSettings:
		if len(ug.Data) != 2 {
			return false
		}
		if !(ug.Data[0] == typingIndicatorsDefaultValue || ug.Data[0] == typingIndicatorsOverriddenValue) {
			return false
		}
		if !(ug.Data[1] == typingIndicatorsEnabledValue || ug.Data[1] == typingIndicatorsDisabledValue) {
			return false
		}
		return true
	case updateGroupTypeRevokeInvite:
		_, err := IDFromBytes(ug.Data)
		return err == nil
	case updateGroupTypeRespondToInvite:
		if len(ug.Data) != 1 {
			return false
		}
		if !(ug.Data[0] == acceptInvite || ug.Data[0] == rejectInvite) {
			return false
		}
		return true
	case updateGroupTypeRotateKey:
		return len(ug.Data) == 0 && ug.carriesGroupKeySecret()
	default:
		log.WithFields(log.Fields{
			"type": ug.Type,
		}).Warn("cannot validate payload format for update group with unknown type")
		return false
	}
}

func (b *Bounce) handleUpdateGroup(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	if len(payload) > maximumUpdateGroupFramePayload {
		log.WithFields(log.Fields{
			"peer": peer,
			"size": len(payload),
		}).Warn("ignoring update group larger than maximum allowed payload size")
		return nil, false
	}

	if !catchUp {
		b.locks.catchUp.Lock()
		defer b.locks.catchUp.Unlock()
	}
	b.locks.group.Lock()
	defer b.locks.group.Unlock()

	if sig == nil {
		return nil, false
	}
	var ug updateGroup
	err := unmarshalMsgpack(payload, &ug)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling update group")
		return nil, false
	}

	// During catch-up a member's device key may live in groupCreation or an InviteUser before writeGroupConsensus
	// saves it; attempt verification against group keys if parseSignature could not yet resolve the signer.
	if !sig.Verified {
		sigGen, pubKey, keyKnown := b.lookupGroupDeviceSigningKey(ug.Target, sig.DeviceID)
		if keyKnown {
			if !verifySignatureWithKey(sig, sigGen, pubKey) {
				log.WithFields(log.Fields{
					"error": errInvalidSignature.Error(),
				}).Error("rejecting update group with invalid signature")
				return nil, false
			}
		} else if !catchUp {
			log.WithFields(log.Fields{
				"id":     ug.ID,
				"actor":  ug.Actor,
				"signer": sig.DeviceID,
				"peer":   peer,
			}).Debug("ignoring update group from a device we do not know")
			return nil, false
		}
	}
	ug.Signer = sig.DeviceID
	ug.ServedBy = peer
	ug.UnverifiedSignature = !sig.Verified

	// Validate that the ID is generated from the content
	if !idMatchesContent(&ug) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         ug.getID(),
			"content_id": ug.generateID(),
		}).Error("rejecting update group with an ID not generated from its content")
		return nil, false
	}

	// Make sure signer of the update is the actor
	signerDevice, signerKnown := b.getDeviceByID(sig.DeviceID)
	if signerKnown && signerDevice.UserID != ug.Actor {
		log.WithFields(log.Fields{
			"id":     ug.ID,
			"actor":  ug.Actor,
			"signer": ug.Signer,
			"peer":   peer,
		}).Warn("ignoring update group signed by a device of another user")
		return nil, false
	}

	// Track whether this update's timestamp is later than the signer's recorded revocation.
	// Consensus keeps majority-confirmed updates pinned despite a backdated device revoke, so we do
	// not unconditionally drop-and-ack here when an unrevoked known peer delivers the frame (for
	// example during catch-up to a lagging member); instead, post-revocation updates are gated by the
	// unverified peer check and quota below and only apply if majority-confirmed.
	signerRevokedAfter := signerKnown && signerDevice.RevokedAt != 0 && signerDevice.RevokedAt < ug.Timestamp

	// If the signer device is not known and this isn't a catch up, ignore this catch up for now without an ack.
	// It could be us being invited by a user this device isn't aware of yet, in which case we can rely on it
	// being re-offered after we learn the identity of the signer.
	if !signerKnown && !catchUp {
		log.WithFields(log.Fields{
			"id":     ug.ID,
			"actor":  ug.Actor,
			"signer": ug.Signer,
			"peer":   peer,
		}).Debug("ignoring update group from a device we do not know")
		return nil, false
	}

	// Ignore update groups for blocked groups
	for _, blockedGroup := range b.blockedGroups() {
		if ug.Target == blockedGroup {
			go b.sendAck(peer, typeUpdateGroup, ug.ID)
			return nil, false
		}
	}

	// Ignore clearBefore frames that target a time significantly in the future
	if ug.Type == updateGroupTypeSetClearBefore {
		if ug.Timestamp > time.Now().Add(15*time.Minute).Unix() {
			log.WithFields(log.Fields{
				"id": ug.ID,
			}).Warn("ignoring update group clear before frame with timestamp too far in the future")
			go b.sendAck(peer, typeUpdateGroup, ug.ID)
			return nil, false
		}
	}

	// If we already have this update, we just mark that this peer has it too and return.
	// If an earlier unverified catch-up row occupied this ID with an invalid signature (before its signer's key
	// was known), allow a newly verified frame to replace its signature and clear UnverifiedSignature in place
	// without cascading away any valid confirmations already held for this update ID.
	replacingUnverified := false
	var existingUG updateGroup
	err = b.database.Where("id = ?", ug.ID).First(&existingUG).Error
	if err == nil {
		if sig.Verified && existingUG.UnverifiedSignature {
			existingSig, hasExistingSig := b.loadSignature(existingUG.ID, typeUpdateGroup)
			existingSigGen, existingPubKey, existingKeyKnown := b.lookupGroupDeviceSigningKey(ug.Target, existingUG.Signer)
			if !hasExistingSig || !existingKeyKnown || !verifySignatureWithKey(existingSig, existingSigGen, existingPubKey) {
				replacingUnverified = true
			} else {
				return &existingUG, false
			}
		} else {
			return &existingUG, false
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update group")
	}

	// Make sure the payload of this update is valid for its type
	if !ug.validPayloadFormat() {
		log.WithFields(log.Fields{
			"id":   ug.ID,
			"peer": peer,
		}).Warn("ignoring update group with invalid data")
		return nil, false
	}

	// Gate and bound unverified / non-participant update groups to prevent resource exhaustion and quota pinning.
	haveCreation := b.haveGroupCreation(ug.Target)
	incomingBytes := int64(len(ug.Data) + len(sig.Payload))

	signerVerified := signerKnown
	actorIsParticipant := false
	hasStack := false
	if haveCreation {
		b.consensusStore.Lock()
		stack, ok := b.consensusStore.groups[ug.Target]
		invitesDirty := b.consensusStore.invitesDirty[ug.Target]
		if ok {
			if !signerVerified {
				if mappedUser, mapped := stack.addressMap[ug.Signer]; mapped && mappedUser == ug.Actor {
					signerVerified = true
				}
			}
			if top, topErr := stack.top(); topErr == nil {
				hasStack = true
				actorIsParticipant = top.isMember(ug.Actor) || top.isInvited(ug.Actor)
			}
		}
		b.consensusStore.Unlock()

		// During catch-up, group creation and invite replays are deferred until the end of the phase.
		// Reload on demand only when we do not have a stack yet or deferred invites might verify an
		// otherwise-unverified signer or non-participant actor.
		if !ok || (invitesDirty && (!signerVerified || (hasStack && !actorIsParticipant))) {
			if b.reloadGroupConsensus(ug.Target) == nil {
				b.consensusStore.Lock()
				if cur, exists := b.consensusStore.groups[ug.Target]; exists {
					if !signerVerified {
						if mappedUser, mapped := cur.addressMap[ug.Signer]; mapped && mappedUser == ug.Actor {
							signerVerified = true
						}
					}
					if top, topErr := cur.top(); topErr == nil {
						hasStack = true
						actorIsParticipant = top.isMember(ug.Actor) || top.isInvited(ug.Actor)
					}
				}
				b.consensusStore.Unlock()
			}
		}
	}

	if !haveCreation || !signerVerified || signerRevokedAfter {
		// Unverified or post-revocation updates (no group creation held yet, signer neither in devices
		// nor verified in the group's stack, or signer revoked before ug.Timestamp) are only accepted
		// from a transport-authenticated known, non-revoked, non-blocked peer (or a known encrypted device
		// of an unblocked user) and are bounded by the unverified quota.
		// Checking stack.addressMap first still allows an unknown group creator/member to deliver a catch-up
		// carrying a groupCreation + chain of invites ending in a known contact's invite to us.
		peerDev, peerKnown := b.getDeviceByID(peer)
		peerAllowed := peerKnown && peerDev.RevokedAt == 0 && !b.blockedUser(peerDev.UserID)
		if !peerAllowed {
			if encOwner := b.encryptedDeviceOwner(peer); encOwner != NilID && !b.blockedUser(encOwner) {
				peerAllowed = true
			}
		}
		if !peerAllowed {
			log.WithFields(log.Fields{
				"id":     ug.ID,
				"target": ug.Target,
				"signer": ug.Signer,
				"peer":   peer,
			}).Warn("dropping unverified update group from unknown, revoked, or blocked peer")
			return nil, false
		}
		if !b.unverifiedUpdateGroupAllowed(peer, incomingBytes) {
			log.WithFields(log.Fields{
				"id":     ug.ID,
				"target": ug.Target,
				"signer": ug.Signer,
				"peer":   peer,
			}).Warn("dropping unverified update group because limit has been reached")
			return nil, false
		}
	} else if hasStack && !actorIsParticipant && !(signerKnown && signerDevice.UserID == b.currentUserID()) {
		if !b.nonParticipantUpdateGroupAllowed(ug.Target, ug.Actor, incomingBytes) {
			log.WithFields(log.Fields{
				"id":     ug.ID,
				"target": ug.Target,
				"actor":  ug.Actor,
				"signer": ug.Signer,
			}).Warn("dropping unapplied update group from non-participant because limit has been reached")
			return nil, false
		}
	}

	// If we hold a departure tombstone for this group and no group creation, ignore any frame already stored
	// in that tombstone (e.g. our own departure echoed back by another member), and ignore pre-departure
	// updates for our own voluntary leave or invite rejection since no earlier update can invalidate it.
	if !hasStack && !b.haveGroupCreation(ug.Target) {
		if tombstoneFrames, _, dg := b.loadDepartedGroupFrames(ug.Target); dg != nil {
			voluntarySelfDeparture := false
			for _, tf := range tombstoneFrames {
				if tf.ID == ug.ID {
					return nil, false
				}
				if tf.Timestamp == dg.DepartureTimestamp && tf.Actor == b.currentUserID() &&
					(tf.Type == updateGroupTypeRemoveUser || tf.Type == updateGroupTypeRespondToInvite) {
					voluntarySelfDeparture = true
				}
			}
			if voluntarySelfDeparture && ug.Timestamp <= dg.DepartureTimestamp {
				return nil, false
			}
		}
	}

	// Save this update and its signature atomically. A concurrent tombstone revival in rescopeIfReAddedToGroup
	// may re-insert the same row between our existence check above and this insert, so treat a duplicate key as already saved.
	var rowsAffected int64
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if replacingUnverified {
			res := tx.Model(&updateGroup{}).
				Where("id = ? AND unverified_signature = ?", ug.ID, true).
				Updates(map[string]interface{}{
					"unverified_signature": false,
					"served_by":            ug.ServedBy,
					"saved_at":             time.Now().Unix(),
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected > 0 {
				rowsAffected = res.RowsAffected
				if err := deleteSignature(tx, ug.ID, typeUpdateGroup); err != nil {
					return err
				}
				if err := saveSignature(tx, sig, ug.ID); err != nil {
					return err
				}
				return tx.Where("frame_id = ? AND frame_type = ?", ug.ID, typeUpdateGroup).Delete(&deliveryRecord{}).Error
			}
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Omit("Confirmations").Create(&ug)
		if res.Error != nil {
			return res.Error
		}
		rowsAffected = res.RowsAffected
		if res.RowsAffected > 0 {
			return saveSignature(tx, sig, ug.ID)
		}
		return nil
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving update group")
	}
	if rowsAffected == 0 {
		var existingUG updateGroup
		if err := b.database.Where("id = ?", ug.ID).First(&existingUG).Error; err == nil {
			return &existingUG, false
		}
	}

	if !haveCreation {
		// We are getting an update that isn't a part of a valid consensus stack.  This is probably an invite for
		// us to join a group that we aren't aware of yet, or a pre-departure update for a group we provisionally
		// departed.  If a known device invited us before we have the group creation, bootstrap our group keys from
		// the invite so encrypted devices can immediately serve us the group creation and history.
		if signerKnown {
			b.bootstrapGroupKeysFromInvite(ug)
		}
		// If we have a departure tombstone for this group and this update could invalidate that
		// departure or re-invite us, re-queue refused known-peer references so we re-fetch the group creation.
		var dg departedGroup
		if dgErr := b.database.First(&dg, "group_id = ?", ug.Target).Error; dgErr == nil {
			couldRevive := ug.Timestamp < dg.DepartureTimestamp
			if !couldRevive && ug.Type == updateGroupTypeInviteUser && ug.Timestamp > dg.DepartureTimestamp {
				var invited user
				if parseErr := unmarshalMsgpack(ug.Data, &invited); parseErr == nil && invited.ID == b.currentUserID() {
					couldRevive = true
				}
			}
			if couldRevive {
				b.background(b.retryRefusedKnownReferences)
			}
		}
		return nil, false
	}

	if catchUp {
		// Defer consensus replay until the end of the catch-up phase so all updates for this group
		// are replayed together once in canonical order.  Mark invites dirty so a subsequent update
		// in the same catch-up from a newly invited user can reload on demand to verify its signer.
		if ug.Type == updateGroupTypeInviteUser {
			b.consensusStore.Lock()
			if b.consensusStore.invitesDirty == nil {
				b.consensusStore.invitesDirty = make(map[ID]bool)
			}
			b.consensusStore.invitesDirty[ug.Target] = true
			b.consensusStore.Unlock()
		}
	} else {
		// Update the group state without committing to the database or sending to the UI
		if err = b.reloadGroupConsensusSince(ug.Target, ug.Timestamp); err != nil {
			return nil, false
		}
	}

	// If there are confirmations for this update group already in the database, make sure their author
	// was allowed to confirm the update and set the broadcast info for the confirmation
	b.processEarlyConfirmations(ug)

	if !catchUp {
		// Update the group state in the database and UI
		b.writeGroupConsensus(ug.Target)

		// Reload the update in case a custom scope was added
		err = b.database.First(&ug, "id = ?", ug.ID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"update_group_id": ug.ID,
					"error":           err.Error(),
				}).Error("update group not found after save in handler")
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up update group")
			}
		}

		// If this is a remove user frame, make sure to send it to the devices of the user who was removed
		if ug.Type == updateGroupTypeRemoveUser || ug.Type == updateGroupTypeBlock {
			// Find the user ID that's being removed or is blocking the group
			userID := NilID
			switch ug.Type {
			case updateGroupTypeRemoveUser:
				userID, err = IDFromBytes(ug.Data)
				if err != nil {
					log.WithFields(log.Fields{
						"error":   err.Error(),
						"actor":   ug.Actor,
						"user_id": ug.Data,
					}).Error("update group attempted to remove user with invalid ID")
					return nil, false
				}
			case updateGroupTypeBlock:
				userID = ug.Actor
			}

			// Broadcast directly to that user's devices since they are no longer in the group scope
			if userID != b.currentUserID() {
				var u user
				err := b.database.Preload(clause.Associations).Where("id = ?", userID).First(&u).Error
				if err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						log.WithFields(log.Fields{
							"user_id": userID,
						}).Error("user not found for direct remove from group broadcast")
						return nil, false
					} else {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Fatal("error looking up user")
					}
				}

				for _, dev := range u.Devices {
					if dev.ID == peer {
						continue
					}
					rd := b.getRemoteDevice(dev.ID)
					if rd.connectedSockets() > 0 {
						go b.sendDirect(dev.ID, &ug)
					}
				}
			}
		}

		// Return false to prevent broadcasting of update groups that we did not apply
		if !ug.Applied {
			return &ug, false
		}
	}

	// Never ack or gossip an update whose signer could not be verified as a device of its actor
	if !signerVerified {
		return nil, false
	}

	return &ug, true
}

func (b *Bounce) haveGroupCreation(groupID ID) bool {
	var count int64
	err := b.database.Model(&groupCreation{}).Where("id = ?", groupID).Count(&count).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up group creation")
	}
	return count > 0
}

type updateGroupUsage struct {
	Count int64
	Bytes int64
}

// updateGroupIsPruneExempt reports whether an unverified or unapplied update group must not be evicted or pruned.
// Exemptions are gated on authenticated device ownership so an unknown signer cannot forge an exemption by setting
// Actor or InviteUser.Data to our user ID.
func (b *Bounce) updateGroupIsPruneExempt(ug updateGroup, myID ID, haveCreation bool) bool {
	if ug.CustomScope != NilID {
		return true
	}
	signerDev, signerKnown := b.getDeviceByID(ug.Signer)
	if !signerKnown {
		return false
	}
	if signerDev.RevokedAt != 0 && signerDev.RevokedAt < ug.Timestamp {
		return false
	}
	if ug.Actor == myID && signerDev.UserID == myID {
		return true
	}
	if !haveCreation && ug.Type == updateGroupTypeInviteUser {
		var invited user
		if unmarshalMsgpack(ug.Data, &invited) == nil && invited.ID == myID {
			return true
		}
	}
	return false
}

// unverifiedUpdateGroupAllowed checks the per-serving-peer and global quotas for unverified update groups.
// If the global limit is full, it evicts the oldest non-exempt unverified rows (unknown-target first) so one or more
// malicious peers cannot permanently pin the global quota against legitimate group joins.
func (b *Bounce) unverifiedUpdateGroupAllowed(peer ID, incomingBytes int64) bool {
	unverifiedWhere := `custom_scope = ? AND (target NOT IN (SELECT id FROM group_creations) OR (applied = ? AND (signer NOT IN (SELECT id FROM devices) OR EXISTS (SELECT 1 FROM devices WHERE devices.id = update_groups.signer AND devices.revoked_at > 0 AND devices.revoked_at < update_groups.timestamp))))`

	payloadLenExpr := "COALESCE((SELECT LENGTH(payload) FROM signatures WHERE signatures.frame_id = update_groups.id AND signatures.frame_type = ?), 0)"

	var byPeer updateGroupUsage
	err := b.database.
		Model(&updateGroup{}).
		Select("COUNT(*) AS count, COALESCE(SUM(LENGTH(data) + "+payloadLenExpr+"), 0) AS bytes", typeUpdateGroup).
		Where(unverifiedWhere+" AND served_by = ?", NilID, false, peer).
		Scan(&byPeer).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error counting unverified update groups for peer")
	}
	if byPeer.Count >= b.limits.getMaximumUnverifiedUpdateGroupsPerPeer() || byPeer.Bytes+incomingBytes > b.limits.getMaximumUnverifiedUpdateGroupBytesPerPeer() {
		return false
	}

	var total updateGroupUsage
	err = b.database.
		Model(&updateGroup{}).
		Select("COUNT(*) AS count, COALESCE(SUM(LENGTH(data) + "+payloadLenExpr+"), 0) AS bytes", typeUpdateGroup).
		Where(unverifiedWhere, NilID, false).
		Scan(&total).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error counting unverified update groups")
	}
	if total.Count < b.limits.getMaximumUnverifiedUpdateGroups() && total.Bytes+incomingBytes <= b.limits.getMaximumUnverifiedUpdateGroupBytes() {
		return true
	}

	type evictCandidate struct {
		ID          ID
		Actor       ID
		Target      ID
		Timestamp   int64
		Type        uint16
		Data        []byte
		Signer      ID
		CustomScope ID
		RowBytes    int64
	}
	var candidates []evictCandidate
	err = b.database.
		Model(&updateGroup{}).
		Select("id, actor, target, timestamp, type, data, signer, custom_scope, LENGTH(data) + "+payloadLenExpr+" AS row_bytes", typeUpdateGroup).
		Where(unverifiedWhere, NilID, false).
		Order("CASE WHEN target NOT IN (SELECT id FROM group_creations) THEN 0 ELSE 1 END ASC, saved_at ASC, rowid ASC").
		Find(&candidates).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error selecting unverified update groups to evict")
	}

	myID := b.currentUserID()
	creationCache := map[ID]bool{}
	for _, cand := range candidates {
		if total.Count < b.limits.getMaximumUnverifiedUpdateGroups() && total.Bytes+incomingBytes <= b.limits.getMaximumUnverifiedUpdateGroupBytes() {
			break
		}
		haveCreation, cached := creationCache[cand.Target]
		if !cached {
			haveCreation = b.haveGroupCreation(cand.Target)
			creationCache[cand.Target] = haveCreation
		}
		ug := updateGroup{
			Signer:      cand.Signer,
			ID:          cand.ID,
			Actor:       cand.Actor,
			Target:      cand.Target,
			Timestamp:   cand.Timestamp,
			Type:        cand.Type,
			Data:        cand.Data,
			CustomScope: cand.CustomScope,
		}
		if b.updateGroupIsPruneExempt(ug, myID, haveCreation) {
			continue
		}
		if err = b.database.Delete(&ug).Error; err != nil {
			log.WithFields(log.Fields{
				"id":    cand.ID,
				"error": err.Error(),
			}).Error("error evicting unverified update group")
			continue
		}
		total.Count--
		total.Bytes -= cand.RowBytes
	}

	return total.Count < b.limits.getMaximumUnverifiedUpdateGroups() && total.Bytes+incomingBytes <= b.limits.getMaximumUnverifiedUpdateGroupBytes()
}

// nonParticipantUpdateGroupAllowed caps unapplied update groups stored for a known group from an actor who is not
// currently a member or invitee (e.g. a removed member).
func (b *Bounce) nonParticipantUpdateGroupAllowed(target ID, actor ID, incomingBytes int64) bool {
	payloadLenExpr := "COALESCE((SELECT LENGTH(payload) FROM signatures WHERE signatures.frame_id = update_groups.id AND signatures.frame_type = ?), 0)"
	var usage updateGroupUsage
	err := b.database.
		Model(&updateGroup{}).
		Select("COUNT(*) AS count, COALESCE(SUM(LENGTH(data) + "+payloadLenExpr+"), 0) AS bytes", typeUpdateGroup).
		Where("target = ? AND actor = ? AND applied = ? AND custom_scope = ?", target, actor, false, NilID).
		Scan(&usage).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error counting unapplied update groups for non-participant")
	}
	return usage.Count < b.limits.getMaximumUnappliedUpdateGroupsPerActor() && usage.Bytes+incomingBytes <= b.limits.getMaximumUnappliedUpdateGroupBytesPerActor()
}

func (b *Bounce) processEarlyConfirmations(ug updateGroup) {
	var confirmations []confirmation
	err := b.database.Find(&confirmations, "update_group_id = ?", ug.ID).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error finding all confirmations")
	}
	for _, c := range confirmations {
		err = b.database.Model(&confirmation{}).
			Where("id = ?", c.ID).
			Select("destination", "custom_scope").
			Updates(map[string]interface{}{
				"destination":  ug.Target,
				"custom_scope": ug.CustomScope,
			}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"confirmation_id": c.ID,
				"error":           err.Error(),
			}).Fatal("error updating confirmation destination and custom scope")
		}
		c.Destination = ug.Target
		c.CustomScope = ug.CustomScope
		b.background(func() { b.broadcast(&c) })
	}
}

func (b *Bounce) RenameGroup(groupID ID, newName string, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.renameGroup(groupID, newName)
	})
}

func (b *Bounce) renameGroup(groupID ID, newName string) error {
	if !validGroupName(newName) {
		return errInvalidGroupName
	}

	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeChangeName,
		Data:      []byte(newName),
	})
}

func (b *Bounce) SetGroupImage(groupID ID, image []byte, actionID ID) {
	cloned := cloneBytes(image)
	b.enqueueTrackedAction(actionID, func() error {
		return b.setGroupImage(groupID, cloned)
	})
}

func (b *Bounce) setGroupImage(groupID ID, image []byte) error {
	if !validImage(image) {
		return errInvalidImage
	}

	f, err := b.embedFile(image, scopeGroupWithInvites, groupID, fileTypeGroupImage, groupID)
	if err != nil {
		return err
	}

	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeSetImage,
		Data:      f.ID[:],
	})
}

func (b *Bounce) SetGroupMutedUntil(groupID ID, mutedUntil int64, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setGroupMutedUntil(groupID, mutedUntil)
	})
}

func (b *Bounce) setGroupMutedUntil(groupID ID, mutedUntil int64) error {
	payload := make([]byte, 8)
	binary.BigEndian.PutUint64(payload, uint64(mutedUntil))

	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeChangeMutedUntil,
		Data:      payload,
	})
}

func (b *Bounce) SetGroupRetention(groupID ID, retention int64, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setGroupRetention(groupID, retention)
	})
}

func (b *Bounce) setGroupRetention(groupID ID, retention int64) error {
	payload := make([]byte, 8)
	binary.BigEndian.PutUint64(payload, uint64(retention))

	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeChangeRetention,
		Data:      payload,
	})
}

func (b *Bounce) ClearGroupChatHistory(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.clearGroupChatHistory(groupID)
	})
}

func (b *Bounce) clearGroupChatHistory(groupID ID) error {
	b.background(func() { b.updateEncryptedClearBefore(groupID, time.Now().Unix()) })

	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeSetClearBefore,
	})
}

func (b *Bounce) InviteUserToGroup(groupID, userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.inviteUserToGroup(groupID, userID)
	})
}

func (b *Bounce) buildGroupInvite(groupID, userID ID) (*updateGroup, user, error) {
	// Look up the user to add with all associations
	var newUser user
	err := b.database.
		Preload("Devices.Signature").
		Preload(clause.Associations).
		Where("id = ?", userID).First(&newUser).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, user{}, errUserNotFound
		} else {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error looking up user")
		}
	}

	// Create an update group that adds this user, carrying the group's keys for them
	b.attachUserDeviceListeners(&newUser)
	b.attachDeviceRevocations(&newUser)
	b.attachUserUpdates(&newUser)
	newUserBytes, err := msgpack.Marshal(newUser)
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": newUser.ID,
			"error":   err.Error(),
		}).Fatal("error marshalling user while adding user to group")
	}
	invite := &updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeInviteUser,
		Data:      newUserBytes,
	}
	err = b.attachGroupKeyChain(invite, newUser)
	if err != nil {
		return nil, user{}, err
	}
	return invite, newUser, nil
}

func (b *Bounce) inviteUserToGroup(groupID, userID ID) error {
	invite, newUser, err := b.buildGroupInvite(groupID, userID)
	if err != nil {
		return err
	}
	err = b.applyAndBroadcastUpdateGroup(invite)
	if err != nil {
		return err
	}

	// Connect to this new user to send the new group
	b.userConnectionDesired(userID)

	// Do a reference flow with any devices we're currently connected to
	for _, dev := range newUser.Devices {
		b.scheduleSendReferences(dev.ID)
	}

	return nil
}

// inviteInitialUsersToGroup saves and applies all initial invites for a newly created group in one
// transaction before broadcasting or triggering reference flows, so no invitee can receive the group
// creation alongside only a subset of the initial invites.
func (b *Bounce) inviteInitialUsersToGroup(groupID ID, userIDs []ID) {
	if len(userIDs) == 0 {
		return
	}

	seen := make(map[ID]bool, len(userIDs))
	invites := make([]*updateGroup, 0, len(userIDs))
	inviteSigs := make([]*signature, 0, len(userIDs))
	users := make([]user, 0, len(userIDs))
	var minTimestamp int64
	for _, userID := range userIDs {
		if seen[userID] {
			continue
		}
		seen[userID] = true

		invite, newUser, err := b.buildGroupInvite(groupID, userID)
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"user_id":  userID,
				"group_id": groupID,
			}).Error("error inviting user to new group")
			continue
		}
		sig, err := b.signUpdateGroup(invite)
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"user_id":  userID,
				"group_id": groupID,
			}).Error("error inviting user to new group")
			continue
		}
		if len(invites) == 0 || invite.Timestamp < minTimestamp {
			minTimestamp = invite.Timestamp
		}
		invites = append(invites, invite)
		inviteSigs = append(inviteSigs, sig)
		users = append(users, newUser)
	}
	if len(invites) == 0 {
		return
	}

	err := b.database.Transaction(func(tx *gorm.DB) error {
		for i, invite := range invites {
			if err := tx.Create(invite).Error; err != nil {
				return err
			}
			if err := saveSignature(tx, inviteSigs[i], invite.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error saving initial group invites")
	}

	b.reloadGroupConsensusSince(groupID, minTimestamp)
	b.writeGroupConsensus(groupID)

	for i, invite := range invites {
		err = b.database.First(invite, "id = ?", invite.ID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"update_group_id": invite.ID,
					"error":           err.Error(),
				}).Error("update group not found after save")
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up update group")
			}
			continue
		}
		if !invite.Applied {
			log.WithFields(log.Fields{
				"error":    errUpdateNotApplied.Error(),
				"user_id":  users[i].ID,
				"group_id": groupID,
			}).Error("error inviting user to new group")
			continue
		}
		b.broadcast(invite)
	}

	for _, newUser := range users {
		b.userConnectionDesired(newUser.ID)
		for _, dev := range newUser.Devices {
			b.scheduleSendReferences(dev.ID)
		}
	}
}

func (b *Bounce) RemoveUserFromGroup(groupID, userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.removeUserFromGroup(groupID, userID)
	})
}

func (b *Bounce) removeUserFromGroup(groupID, userID ID) error {
	// Create an update group
	ug := &updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeRemoveUser,
		Data:      userID[:],
	}

	// Rotate the group key for everyone who remains.  When we are the one leaving, the others cannot trust a
	// rotation from us, so we leave it to them (see ensureGroupKeyFresh).
	if userID != b.currentUserID() {
		gs, err := b.currentGroupState(groupID)
		if err != nil {
			return err
		}
		err = b.attachGroupKeySecret(ug, gs, userID)
		if err != nil {
			return err
		}
	}

	err := b.applyAndBroadcastUpdateGroup(ug)
	if err != nil {
		return err
	}

	// If we're not removing ourselves and are therefore using a group scope, since we're already removed the user from the group,
	// we need to directly broadcast this removal to the user's online devices
	if userID != b.currentUserID() {
		var u user
		err := b.database.Preload(clause.Associations).Where("id = ?", userID).First(&u).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"user_id": userID,
				}).Error("user not found for direct remove from group broadcast")
				return err
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error looking up user")
			}
		}

		for _, dev := range u.Devices {
			rd := b.getRemoteDevice(dev.ID)
			if rd.connectedSockets() > 0 {
				go b.sendDirect(dev.ID, ug)
			}
		}
	}

	return nil
}

func (b *Bounce) DeleteGroup(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.deleteGroup(groupID)
	})
}

func (b *Bounce) deleteGroup(groupID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeDelete,
	})
}

func (b *Bounce) PromoteGroupAdmin(groupID, userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.promoteGroupAdmin(groupID, userID)
	})
}

func (b *Bounce) promoteGroupAdmin(groupID, userID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypePromoteAdmin,
		Data:      userID[:],
	})
}

func (b *Bounce) DemoteGroupAdmin(groupID, userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.demoteGroupAdmin(groupID, userID)
	})
}

func (b *Bounce) demoteGroupAdmin(groupID, userID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeDemoteAdmin,
		Data:      userID[:],
	})
}

func (b *Bounce) RestrictUserManagement(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.restrictUserManagement(groupID)
	})
}

func (b *Bounce) restrictUserManagement(groupID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeChangeUserManagementPermission,
		Data:      []byte{permissionRestricted},
	})
}

func (b *Bounce) UnrestrictUserManagement(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.unrestrictUserManagement(groupID)
	})
}

func (b *Bounce) unrestrictUserManagement(groupID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeChangeUserManagementPermission,
		Data:      []byte{permissionUnrestricted},
	})
}

func (b *Bounce) RestrictGroupEdits(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.restrictGroupEdits(groupID)
	})
}

func (b *Bounce) restrictGroupEdits(groupID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeChangeGroupEditsPermission,
		Data:      []byte{permissionRestricted},
	})
}

func (b *Bounce) UnrestrictGroupEdits(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.unrestrictGroupEdits(groupID)
	})
}

func (b *Bounce) unrestrictGroupEdits(groupID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeChangeGroupEditsPermission,
		Data:      []byte{permissionUnrestricted},
	})
}

func (b *Bounce) RestrictPosting(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.restrictPosting(groupID)
	})
}

func (b *Bounce) restrictPosting(groupID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeChangePostingPermission,
		Data:      []byte{permissionRestricted},
	})
}

func (b *Bounce) UnrestrictPosting(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.unrestrictPosting(groupID)
	})
}

func (b *Bounce) unrestrictPosting(groupID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeChangePostingPermission,
		Data:      []byte{permissionUnrestricted},
	})
}

func (b *Bounce) BlockGroup(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.blockGroup(groupID)
	})
}

func (b *Bounce) blockGroup(groupID ID) error {
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeBlock,
	})
}

func (b *Bounce) SetGroupReadReceiptSettings(groupID ID, override bool, enabled bool, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setGroupReadReceiptSettings(groupID, override, enabled)
	})
}

func (b *Bounce) setGroupReadReceiptSettings(groupID ID, override bool, enabled bool) error {
	payload := []byte{}
	if override {
		payload = append(payload, readReceiptsOverriddenValue)
	} else {
		payload = append(payload, readReceiptsDefaultValue)

	}
	if enabled {
		payload = append(payload, readReceiptsEnabledValue)
	} else {
		payload = append(payload, readReceiptsDisabledValue)
	}

	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeSetReadReceiptSettings,
		Data:      payload,
	})
}

func (b *Bounce) SetGroupTypingIndicatorSettings(groupID ID, override bool, enabled bool, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setGroupTypingIndicatorSettings(groupID, override, enabled)
	})
}

func (b *Bounce) setGroupTypingIndicatorSettings(groupID ID, override bool, enabled bool) error {
	payload := []byte{}
	if override {
		payload = append(payload, typingIndicatorsOverriddenValue)
	} else {
		payload = append(payload, typingIndicatorsDefaultValue)

	}
	if enabled {
		payload = append(payload, typingIndicatorsEnabledValue)
	} else {
		payload = append(payload, typingIndicatorsDisabledValue)
	}

	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeSetTypingIndicatorSettings,
		Data:      payload,
	})
}

func (b *Bounce) RevokeInvite(groupID, userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.revokeInvite(groupID, userID)
	})
}

func (b *Bounce) revokeInvite(groupID, userID ID) error {
	ug := &updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: b.nowUnix(),
		Type:      updateGroupTypeRevokeInvite,
		Data:      userID[:],
	}

	// The invitee held the group's keys, so rotate for everyone who remains
	gs, err := b.currentGroupState(groupID)
	if err != nil {
		return err
	}
	err = b.attachGroupKeySecret(ug, gs, userID)
	if err != nil {
		return err
	}

	err = b.applyAndBroadcastUpdateGroup(ug)
	if err != nil {
		return err
	}

	// Broadcast this removal directly to the removed device since it is no longer in scope
	var u user
	err = b.database.Preload(clause.Associations).Where("id = ?", userID).First(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"user_id": userID,
			}).Error("user not found for direct revoked invite broadcast")
			return err
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error looking up user")
		}
	}

	for _, dev := range u.Devices {
		rd := b.getRemoteDevice(dev.ID)
		if rd.connectedSockets() > 0 {
			go b.sendDirect(dev.ID, ug)
		}
	}

	return nil
}

func (b *Bounce) AcceptInvite(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.acceptInvite(groupID)
	})
}

func (b *Bounce) acceptInvite(groupID ID) error {
	ts := b.nowUnix()
	gs, gsErr := b.currentGroupState(groupID)
	if gsErr != nil {
		log.WithFields(log.Fields{
			"error":    gsErr.Error(),
			"group_id": groupID,
		}).Error("error getting current group state")
	} else if ts == gs.invitedAt {
		ts++
	}

	err := b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: ts,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	})
	if err != nil {
		return err
	}
	if gsErr == nil {
		b.acceptUsersOf(gs)
	}
	return nil
}

// acceptUsersOf marks everyone in a group state, members and invitees, as accepted contacts
func (b *Bounce) acceptUsersOf(gs groupState) {
	ids := []ID{}
	for _, userID := range gs.users {
		ids = append(ids, userID)
	}
	for _, userID := range gs.invites {
		ids = append(ids, userID)
	}

	err := b.database.Table("users").Where("id IN (?)", ids).Updates(map[string]interface{}{"accepted": true}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error marking all users in a group as accepted")
	}
}

func (b *Bounce) RejectInvite(groupID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.rejectInvite(groupID)
	})
}

func (b *Bounce) rejectInvite(groupID ID) error {
	ts := b.nowUnix()
	if gs, err := b.currentGroupState(groupID); err == nil && ts == gs.invitedAt {
		ts++
	}
	return b.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: ts,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{rejectInvite},
	})
}

func (b *Bounce) signUpdateGroup(ug *updateGroup) (*signature, error) {
	// Give the update its nonce, bind the signer, and derive the ID from content
	if ug.Nonce == noNonce {
		ug.Nonce = newNonce()
	}
	ug.Signer = b.localDeviceID
	ug.ID = ug.generateID()

	// Find the group we're updating
	var g group
	err := b.database.Preload(clause.Associations).Where("id = ?", ug.Target).First(&g).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"group_id": ug.Target,
			}).Error("error looking up group for update")
			return nil, errGroupNotFound
		} else {
			log.WithFields(log.Fields{
				"group_id": ug.Target,
			}).Fatal("database error looking up group")
		}
	}

	if err = stateChangeAllowed(g.state(), *ug, b.currentUserID()); err != nil {
		return nil, err
	}

	wirePayload, err := msgpack.Marshal(ug)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling group update")
	}
	return b.signFrame(typeUpdateGroup, wirePayload), nil
}

func (b *Bounce) applyAndBroadcastUpdateGroup(ug *updateGroup) error {
	sig, err := b.signUpdateGroup(ug)
	if err != nil {
		return err
	}

	b.locks.group.Lock()

	// Save this update and its signature atomically
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(ug).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, ug.ID)
	})
	if err != nil {
		b.locks.group.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving update group")
	}

	// Update the group state
	b.reloadGroupConsensusSince(ug.Target, ug.Timestamp)
	b.writeGroupConsensus(ug.Target)

	// Check if this update was applied while evaluating group consensus and broadcast / ack if so
	err = b.database.First(ug, "id = ?", ug.ID).Error
	b.locks.group.Unlock()
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"update_group_id": ug.ID,
				"error":           err.Error(),
			}).Error("update group not found after save")
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up update group")
		}
	}
	if ug.Applied {
		// Broadcast it
		b.broadcast(ug)
	} else {
		return errUpdateNotApplied
	}

	return nil
}

func updateGroupEvent(ug updateGroup) (Event, bool) {
	switch ug.Type {
	case updateGroupTypeChangeName:
		return updateGroupChangeNameEvent(ug)
	case updateGroupTypeInviteUser:
		return updateGroupInviteUserEvent(ug)
	case updateGroupTypeRemoveUser:
		return updateGroupRemoveUserEvent(ug)
	case updateGroupTypeChangeRetention:
		return updateGroupChangeRetentionEvent(ug)
	case updateGroupTypeChangeMutedUntil:
		return nil, false
	case updateGroupTypeSetClearBefore:
		return updateGroupSetClearBeforeEvent(ug)
	case updateGroupTypePromoteAdmin:
		return updateGroupPromoteAdminEvent(ug)
	case updateGroupTypeDemoteAdmin:
		return updateGroupDemoteAdminEvent(ug)
	case updateGroupTypeChangeUserManagementPermission:
		return updateGroupChangeUserManagementPermissionEvent(ug)
	case updateGroupTypeChangeGroupEditsPermission:
		return updateGroupChangeGroupEditsPermissionEvent(ug)
	case updateGroupTypeChangePostingPermission:
		return updateGroupChangePostingPermissionEvent(ug)
	case updateGroupTypeDelete:
		return nil, false
	case updateGroupTypeBlock:
		return updateGroupBlockEvent(ug)
	case updateGroupTypeSetReadReceiptSettings:
		return nil, false
	case updateGroupTypeSetTypingIndicatorSettings:
		return nil, false
	case updateGroupTypeSetImage:
		return updateGroupSetImageEvent(ug)
	case updateGroupTypeRevokeInvite:
		return updateGroupRevokeInviteEvent(ug)
	case updateGroupTypeRespondToInvite:
		return updateGroupRespondToInviteEvent(ug)
	case updateGroupTypeRotateKey:
		return nil, false
	default:
		log.WithFields(log.Fields{
			"type": ug.Type,
		}).Warn("cannot inform UI of update group with unknown type")
		return nil, false
	}
}

func updateGroupChangeNameEvent(ug updateGroup) (Event, bool) {
	newName := string(ug.Data)
	if !validGroupName(newName) {
		log.WithFields(log.Fields{
			"name": newName,
		}).Error("cannot inform UI of update group with invalid name")
		return nil, false
	}

	return UpdateGroupName{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
		Name:      newName,
	}, true
}

func updateGroupInviteUserEvent(ug updateGroup) (Event, bool) {
	// Unmarshall the new user
	var u user
	err := unmarshalMsgpack(ug.Data, &u)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling user")
		return nil, false
	}

	return UpdateGroupInviteUser{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
		User: User{
			ID:   u.ID,
			Name: u.Name,
		},
	}, true
}

func updateGroupRemoveUserEvent(ug updateGroup) (Event, bool) {
	// Parse the user ID
	userID, err := IDFromBytes(ug.Data)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"actor":   ug.Actor,
			"user_id": ug.Data,
		}).Error("update group attempted to remove user with invalid ID")
		return nil, false
	}

	return UpdateGroupRemoveUser{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
		User:      userID,
	}, true
}

func updateGroupChangeRetentionEvent(ug updateGroup) (Event, bool) {
	if len(ug.Data) != 8 {
		log.WithFields(log.Fields{
			"id": ug.ID,
		}).Error("cannot inform UI of update group with invalid payload")
		return nil, false
	}

	return UpdateGroupRetention{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
		Retention: int64(binary.BigEndian.Uint64(ug.Data)),
	}, true
}

func updateGroupSetClearBeforeEvent(ug updateGroup) (Event, bool) {
	return UpdateGroupClearHistory{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
		ClearTime: ug.Timestamp,
	}, true
}

func updateGroupPromoteAdminEvent(ug updateGroup) (Event, bool) {
	// Parse the ID
	userID, err := IDFromBytes(ug.Data)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"actor":   ug.Actor,
			"user_id": ug.Data,
		}).Error("update group attempted to promote admin with invalid ID")
		return nil, false
	}

	return UpdateGroupAdminPromoted{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
		UserID:    userID,
	}, true
}

func updateGroupDemoteAdminEvent(ug updateGroup) (Event, bool) {
	// Parse the ID
	userID, err := IDFromBytes(ug.Data)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"actor":   ug.Actor,
			"user_id": ug.Data,
		}).Error("update group attempted to demote admin with invalid ID")
		return nil, false
	}

	return UpdateGroupAdminDemoted{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
		UserID:    userID,
	}, true
}

func updateGroupChangeUserManagementPermissionEvent(ug updateGroup) (Event, bool) {
	restricted, err := ug.permissionPayloadIsRestricted()
	if err != nil {
		return nil, false
	}
	if restricted {
		return UpdateGroupUserManagementRestricted{
			ID:        ug.ID,
			Thread:    ug.Target,
			Actor:     ug.Actor,
			Timestamp: ug.Timestamp,
			Seen:      ug.Seen,
		}, true
	}
	return UpdateGroupUserManagementUnrestricted{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
	}, true
}

func updateGroupChangeGroupEditsPermissionEvent(ug updateGroup) (Event, bool) {
	restricted, err := ug.permissionPayloadIsRestricted()
	if err != nil {
		return nil, false
	}
	if restricted {
		return UpdateGroupEditsRestricted{
			ID:        ug.ID,
			Thread:    ug.Target,
			Actor:     ug.Actor,
			Timestamp: ug.Timestamp,
			Seen:      ug.Seen,
		}, true
	}
	return UpdateGroupEditsUnrestricted{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
	}, true
}

func updateGroupChangePostingPermissionEvent(ug updateGroup) (Event, bool) {
	restricted, err := ug.permissionPayloadIsRestricted()
	if err != nil {
		return nil, false
	}
	if restricted {
		return UpdateGroupPostingRestricted{
			ID:        ug.ID,
			Thread:    ug.Target,
			Actor:     ug.Actor,
			Timestamp: ug.Timestamp,
			Seen:      ug.Seen,
		}, true
	}
	return UpdateGroupPostingUnrestricted{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
	}, true
}

func updateGroupBlockEvent(ug updateGroup) (Event, bool) {
	return UserBlockedGroup{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
	}, true
}

func updateGroupSetImageEvent(ug updateGroup) (Event, bool) {
	return UpdateGroupUserChangedGroupImage{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
	}, true
}

func updateGroupRevokeInviteEvent(ug updateGroup) (Event, bool) {
	// Parse the ID
	userID, err := IDFromBytes(ug.Data)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"actor":   ug.Actor,
			"user_id": ug.Data,
		}).Error("update group attempted to revoke invite with invalid ID")
		return nil, false
	}

	return UpdateGroupInviteRevoked{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
		UserID:    userID,
	}, true
}

func updateGroupRespondToInviteEvent(ug updateGroup) (Event, bool) {
	if len(ug.Data) != 1 {
		log.WithFields(log.Fields{
			"id": ug.ID,
		}).Error("invalid payload length for update group respond to invite")
		return nil, false
	}
	rejected := ug.Data[0] == rejectInvite
	accepted := ug.Data[0] == acceptInvite

	if !accepted && !rejected {
		log.WithFields(log.Fields{
			"id":      ug.ID,
			"payload": ug.Data[0],
		}).Error("invalid payload for update group respond to invite")
		return nil, false
	}

	if accepted {
		return UpdateGroupInviteAccepted{
			ID:        ug.ID,
			Thread:    ug.Target,
			Actor:     ug.Actor,
			Timestamp: ug.Timestamp,
			Seen:      ug.Seen,
		}, true
	}

	return UpdateGroupInviteRejected{
		ID:        ug.ID,
		Thread:    ug.Target,
		Actor:     ug.Actor,
		Timestamp: ug.Timestamp,
		Seen:      ug.Seen,
	}, true
}
