package chat

import (
	"encoding/binary"
	"errors"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const disabled = 0x00
const enabled = 0x01

const updateSettingsTypeSetDefaultGroupRetention = uint16(0)
const updateSettingsTypeSetDefaultReadReceipts = uint16(1)
const updateSettingsTypeSetDefaultTypingIndicators = uint16(2)
const updateSettingsTypeSetNewGroupRestrictUserManagement = uint16(3)
const updateSettingsTypeSetNewGroupRestrictGroupEdits = uint16(4)
const updateSettingsTypeSetNewGroupRestrictPosting = uint16(5)
const updateSettingsTypeSetAutoJoinGroups = uint16(6)
const updateSettingsTypeSetDefaultDMRetention = uint16(7)

var errInvalidPayloadValue = errors.New("invalid payload value")
var errUnsupportedUpdateSettingsType = errors.New("unsupported update settings type")

type updateSettings struct {
	Signer    ID `msgpack:"-" gorm:"not null"`
	ID        ID `gorm:"primary_key;"`
	Nonce     nonce
	Type      uint16
	Data      []byte
	Timestamp int64
	SavedAt   int64 `msgpack:"-"`
}

func (us *updateSettings) getNonce() nonce {
	return us.Nonce
}

func (us *updateSettings) generateID() ID {
	return newContentHasher(typeUpdateSettings, us.Nonce).
		int64(us.Timestamp).
		uint16(us.Type).
		bytes(us.Data).
		id(us.Signer).
		generate()
}

func (us *updateSettings) BeforeCreate(tx *gorm.DB) error {
	if us.Signer == NilID || !idMatchesContent(us) {
		return errors.New("update settings ID is not generated from its content")
	}
	us.SavedAt = time.Now().Unix()

	return nil
}

func (us *updateSettings) AfterDelete(tx *gorm.DB) error {
	if us.ID == NilID {
		return nil
	}
	if err := tx.Where("frame_id = ? AND frame_type = ?", us.ID, typeUpdateSettings).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	return deleteSignature(tx, us.ID, typeUpdateSettings)
}

func (us *updateSettings) getID() ID {
	return us.ID
}

func (us *updateSettings) getScope(_ ID) int {
	return scopeSync
}

func (us *updateSettings) getDestination(myID ID) ID {
	return myID
}

func (us *updateSettings) getType() uint16 {
	return typeUpdateSettings
}

func (us *updateSettings) getPayload() []byte {
	bytes, err := msgpack.Marshal(us)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update settings")
	}

	return bytes
}

func (us *updateSettings) getAuthor() ID {
	// Author isn't needed for these and it can only ever be us
	return NilID
}

func (us *updateSettings) getTimestamp() int64 {
	return us.Timestamp
}

func (us *updateSettings) getSavedAt() int64 {
	return us.SavedAt
}

func (us *updateSettings) validPayload() error {
	switch us.Type {
	case updateSettingsTypeSetDefaultGroupRetention:
		if len(us.Data) != 8 {
			return errInvalidPayloadLength
		}
	case updateSettingsTypeSetDefaultReadReceipts:
		if len(us.Data) != 1 {
			return errInvalidPayloadLength
		}
		if !(us.Data[0] == enabled || us.Data[0] == disabled) {
			return errInvalidPayloadValue
		}
	case updateSettingsTypeSetDefaultTypingIndicators:
		if len(us.Data) != 1 {
			return errInvalidPayloadLength
		}
		if !(us.Data[0] == enabled || us.Data[0] == disabled) {
			return errInvalidPayloadValue
		}
	case updateSettingsTypeSetNewGroupRestrictUserManagement:
		if len(us.Data) != 1 {
			return errInvalidPayloadLength
		}
		if !(us.Data[0] == enabled || us.Data[0] == disabled) {
			return errInvalidPayloadValue
		}
	case updateSettingsTypeSetNewGroupRestrictGroupEdits:
		if len(us.Data) != 1 {
			return errInvalidPayloadLength
		}
		if !(us.Data[0] == enabled || us.Data[0] == disabled) {
			return errInvalidPayloadValue
		}
	case updateSettingsTypeSetNewGroupRestrictPosting:
		if len(us.Data) != 1 {
			return errInvalidPayloadLength
		}
		if !(us.Data[0] == enabled || us.Data[0] == disabled) {
			return errInvalidPayloadValue
		}
	case updateSettingsTypeSetAutoJoinGroups:
		if len(us.Data) != 1 {
			return errInvalidPayloadLength
		}
		val := int(us.Data[0])
		if !(val == OnlyAutoJoinGroupsWithNoNewUsers || val == NeverAutoJoinGroups || val == AlwaysAutoJoinGroups) {
			return errInvalidPayloadValue
		}
	case updateSettingsTypeSetDefaultDMRetention:
		if len(us.Data) != 8 {
			return errInvalidPayloadLength
		}
	default:
		return errUnsupportedUpdateSettingsType
	}
	return nil
}

func (b *Bounce) handleUpdateSettings(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	if len(payload) > maximumSmallControlFramePayload {
		log.WithFields(log.Fields{
			"peer": peer,
			"size": len(payload),
		}).Warn("ignoring update settings larger than maximum allowed payload size")
		return nil, false
	}

	b.locks.updateSettings.Lock()
	defer b.locks.updateSettings.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}
	var us updateSettings
	err := unmarshalMsgpack(payload, &us)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling update settings")
		return nil, false
	}
	us.Signer = sig.DeviceID

	// Make sure the ID is generated from the content
	if !idMatchesContent(&us) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         us.getID(),
			"content_id": us.generateID(),
		}).Error("rejecting update settings with an ID not generated from its content")
		return nil, false
	}

	// Validate payload
	err = us.validPayload()
	if err != nil {
		log.WithFields(log.Fields{
			"peer":  peer,
			"id":    us.getID(),
			"error": err.Error(),
		}).Error("rejecting update settings with invalid payload")
		return nil, false
	}

	// Make sure the signing device was not revoked before creating this
	var signerDevice device
	err = b.database.Select("revoked_at").Where("id = ?", us.Signer).First(&signerDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"signer": us.Signer,
			}).Error("signer device not found for update settings")
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"signer": us.Signer,
				"error":  err.Error(),
			}).Fatal("database error looking up signing device")
		}
	}

	// Do not allow frames from revoked devices
	if b.rejectRevokedSigner(peer, signerDevice, us.Timestamp) {
		log.WithFields(log.Fields{
			"id":     us.ID,
			"signer": us.Signer,
		}).Warn("ignoring update settings signed by revoked device")
		go b.sendAck(peer, typeUpdateSettings, us.ID)
		return nil, false
	}

	// Make sure the device that signed this message belongs to the author
	if !sig.signedByUser(b.currentUserID()) {
		log.WithFields(log.Fields{
			"id":     us.ID,
			"signer": us.Signer,
		}).Warn("received update settings signed by a different user than the author, ignoring")
		return nil, false
	}

	// If we already have this update, we just mark that this peer has it too, ack it, and return
	var existingUS updateSettings
	err = b.database.Where("id = ?", us.ID).First(&existingUS).Error
	if err == nil {
		return &existingUS, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update settings")
	}

	// Save the update and its signature atomically
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&us).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, us.ID)
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving update settings")
	}

	// Update the database state if we're not in a catch up
	if !catchUp {
		b.updateSettingsStateLocked()
	}

	return &us, true
}

func (b *Bounce) updateSettingsState() {
	b.locks.updateSettings.Lock()
	defer b.locks.updateSettings.Unlock()
	b.updateSettingsStateLocked()
}

func (b *Bounce) updateSettingsStateLocked() {
	// Set initial values
	defaultGroupRetention := int64(time.Duration(24 * time.Hour * 7 * 4).Seconds())
	defaultSendReadReceipts := true
	defaultSendTypingIndicators := true
	newGroupRestrictUserManagement := true
	newGroupRestrictGroupEdits := false
	newGroupRestrictPosting := false
	autoJoinGroups := 0
	defaultDMRetention := int64(time.Duration(24 * time.Hour * 7 * 4).Seconds())

	// Find all updates
	uss := []updateSettings{}
	err := b.database.Order("timestamp asc").Find(&uss).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update settings")
	}

	// Update the DM fields in the orders of the updates
	for _, us := range uss {
		if b.deviceWasRevokedAt(us.Signer, us.Timestamp) {
			continue
		}

		err := us.validPayload()
		if err != nil {
			log.WithFields(log.Fields{
				"id":    us.ID,
				"error": err.Error(),
			}).Error("skipping update settings with invalid payload")
			continue
		}

		switch us.Type {
		case updateSettingsTypeSetDefaultGroupRetention:
			defaultGroupRetention = int64(binary.BigEndian.Uint64(us.Data))
		case updateSettingsTypeSetDefaultReadReceipts:
			defaultSendReadReceipts = us.Data[0] == enabled
		case updateSettingsTypeSetDefaultTypingIndicators:
			defaultSendTypingIndicators = us.Data[0] == enabled
		case updateSettingsTypeSetNewGroupRestrictUserManagement:
			newGroupRestrictUserManagement = us.Data[0] == enabled
		case updateSettingsTypeSetNewGroupRestrictGroupEdits:
			newGroupRestrictGroupEdits = us.Data[0] == enabled
		case updateSettingsTypeSetNewGroupRestrictPosting:
			newGroupRestrictPosting = us.Data[0] == enabled
		case updateSettingsTypeSetAutoJoinGroups:
			autoJoinGroups = int(us.Data[0])
		case updateSettingsTypeSetDefaultDMRetention:
			defaultDMRetention = int64(binary.BigEndian.Uint64(us.Data))
		default:
			log.WithFields(log.Fields{
				"type": us.Type,
			}).Warn("ignoring update settings with unknown type")
		}
	}

	// Set the values in the database.  An update never reports not found, only how many rows it touched.
	result := b.database.Table("profile_settings").Where("user_id = ?", b.currentUserID()).Updates(map[string]interface{}{
		"default_group_retention":            defaultGroupRetention,
		"default_send_read_receipts":         defaultSendReadReceipts,
		"default_send_typing_indicators":     defaultSendTypingIndicators,
		"new_group_restrict_user_management": newGroupRestrictUserManagement,
		"new_group_restrict_group_edits":     newGroupRestrictGroupEdits,
		"new_group_restrict_posting":         newGroupRestrictPosting,
		"auto_join_groups":                   autoJoinGroups,
		"default_dm_retention":               defaultDMRetention,
	})
	if result.Error != nil {
		log.WithFields(log.Fields{
			"error": result.Error.Error(),
		}).Fatal("database error updating settings fields")
	}
	if result.RowsAffected == 0 {
		log.Error("profile settings not found when updating settings fields")
		return
	}

	// Inform the UI of the current state
	b.emit(SetSettings{
		Settings: Settings{
			DefaultGroupRetention:          defaultGroupRetention,
			DefaultSendReadReceipts:        defaultSendReadReceipts,
			DefaultSendTypingIndicators:    defaultSendTypingIndicators,
			NewGroupRestrictUserManagement: newGroupRestrictUserManagement,
			NewGroupRestrictGroupEdits:     newGroupRestrictGroupEdits,
			NewGroupRestrictPosting:        newGroupRestrictPosting,
			AutoJoinGroups:                 autoJoinGroups,
			DefaultDMRetention:             defaultDMRetention,
		},
	})
}

func (b *Bounce) SetNewGroupRetention(value int64) {
	b.enqueueAction(func() {
		payload := make([]byte, 8)
		binary.BigEndian.PutUint64(payload, uint64(value))

		b.applyAndBroadcastUpdateSettings(updateSettings{
			Nonce:     newNonce(),
			Timestamp: b.nowUnix(),
			Type:      updateSettingsTypeSetDefaultGroupRetention,
			Data:      payload,
		})
	})
}

func (b *Bounce) SetReadReceiptsByDefault(value bool) {
	b.enqueueAction(func() {
		payload := []byte{}
		if value {
			payload = append(payload, enabled)
		} else {
			payload = append(payload, disabled)
		}

		b.applyAndBroadcastUpdateSettings(updateSettings{
			Nonce:     newNonce(),
			Timestamp: b.nowUnix(),
			Type:      updateSettingsTypeSetDefaultReadReceipts,
			Data:      payload,
		})
	})
}

func (b *Bounce) SetTypingIndicatorsByDefault(value bool) {
	b.enqueueAction(func() {
		payload := []byte{}
		if value {
			payload = append(payload, enabled)
		} else {
			payload = append(payload, disabled)
		}

		b.applyAndBroadcastUpdateSettings(updateSettings{
			Nonce:     newNonce(),
			Timestamp: b.nowUnix(),
			Type:      updateSettingsTypeSetDefaultTypingIndicators,
			Data:      payload,
		})
	})
}

func (b *Bounce) SetNewGroupRestrictUserManagement(value bool) {
	b.enqueueAction(func() {
		payload := []byte{}
		if value {
			payload = append(payload, enabled)
		} else {
			payload = append(payload, disabled)
		}

		b.applyAndBroadcastUpdateSettings(updateSettings{
			Nonce:     newNonce(),
			Timestamp: b.nowUnix(),
			Type:      updateSettingsTypeSetNewGroupRestrictUserManagement,
			Data:      payload,
		})
	})
}

func (b *Bounce) SetNewGroupRestrictGroupEdits(value bool) {
	b.enqueueAction(func() {
		payload := []byte{}
		if value {
			payload = append(payload, enabled)
		} else {
			payload = append(payload, disabled)
		}

		b.applyAndBroadcastUpdateSettings(updateSettings{
			Nonce:     newNonce(),
			Timestamp: b.nowUnix(),
			Type:      updateSettingsTypeSetNewGroupRestrictGroupEdits,
			Data:      payload,
		})
	})
}

func (b *Bounce) SetNewGroupRestrictPosting(value bool) {
	b.enqueueAction(func() {
		payload := []byte{}
		if value {
			payload = append(payload, enabled)
		} else {
			payload = append(payload, disabled)
		}

		b.applyAndBroadcastUpdateSettings(updateSettings{
			Nonce:     newNonce(),
			Timestamp: b.nowUnix(),
			Type:      updateSettingsTypeSetNewGroupRestrictPosting,
			Data:      payload,
		})
	})
}

func (b *Bounce) SetAutoJoinGroups(value int) {
	b.enqueueAction(func() {
		b.applyAndBroadcastUpdateSettings(updateSettings{
			Nonce:     newNonce(),
			Timestamp: b.nowUnix(),
			Type:      updateSettingsTypeSetAutoJoinGroups,
			Data:      []byte{byte(value)},
		})
	})
}

func (b *Bounce) SetNewDMRetention(value int64) {
	b.enqueueAction(func() {
		payload := make([]byte, 8)
		binary.BigEndian.PutUint64(payload, uint64(value))

		b.applyAndBroadcastUpdateSettings(updateSettings{
			Nonce:     newNonce(),
			Timestamp: b.nowUnix(),
			Type:      updateSettingsTypeSetDefaultDMRetention,
			Data:      payload,
		})
	})
}

func (b *Bounce) applyAndBroadcastUpdateSettings(us updateSettings) error {
	// Give the update its nonce and derive the ID from content
	if us.Nonce == noNonce {
		us.Nonce = newNonce()
	}
	us.Signer = b.localDeviceID
	us.ID = us.generateID()

	// Validate payload
	err := us.validPayload()
	if err != nil {
		return err
	}

	// Sign it
	wirePayload, err := msgpack.Marshal(&us)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update settings")
	}
	sig := b.signFrame(typeUpdateSettings, wirePayload)

	// Save the update and its signature atomically
	b.locks.updateSettings.Lock()
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&us).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, us.ID)
	})
	if err != nil {
		b.locks.updateSettings.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving update settings")
	}

	// Set the database and UI states
	b.updateSettingsStateLocked()
	b.locks.updateSettings.Unlock()

	// Broadcast
	b.broadcast(&us)

	return nil
}
