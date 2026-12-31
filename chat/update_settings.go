package chat

import (
	"encoding/binary"
	"errors"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/wire"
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
	wire.SignedContentFrame `msgpack:",inline" gorm:"embedded"`
	Type                    uint16
	Data                    []byte
	Timestamp               int64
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
	return beforeCreateSignedContent(us, "update settings")
}

func (us *updateSettings) AfterDelete(tx *gorm.DB) error {
	return afterDeleteFrame(tx, us.ID, typeUpdateSettings, true)
}

func (us *updateSettings) getScope(_ ID) int         { return scopeSync }
func (us *updateSettings) getDestination(myID ID) ID { return myID }
func (us *updateSettings) FrameType() uint16         { return typeUpdateSettings }
func (us *updateSettings) getAuthor() ID             { return NilID }
func (us *updateSettings) getTimestamp() int64       { return us.Timestamp }

func (us *updateSettings) validPayload() error {
	switch us.Type {
	case updateSettingsTypeSetDefaultGroupRetention, updateSettingsTypeSetDefaultDMRetention:
		if len(us.Data) != 8 {
			return errInvalidPayloadLength
		}
	case updateSettingsTypeSetDefaultReadReceipts,
		updateSettingsTypeSetDefaultTypingIndicators,
		updateSettingsTypeSetNewGroupRestrictUserManagement,
		updateSettingsTypeSetNewGroupRestrictGroupEdits,
		updateSettingsTypeSetNewGroupRestrictPosting:
		if len(us.Data) != 1 {
			return errInvalidPayloadLength
		}
		if us.Data[0] != enabled && us.Data[0] != disabled {
			return errInvalidPayloadValue
		}
	case updateSettingsTypeSetAutoJoinGroups:
		if len(us.Data) != 1 {
			return errInvalidPayloadLength
		}
		val := int(us.Data[0])
		if val != OnlyAutoJoinGroupsWithNoNewUsers && val != NeverAutoJoinGroups && val != AlwaysAutoJoinGroups {
			return errInvalidPayloadValue
		}
	default:
		return errUnsupportedUpdateSettingsType
	}
	return nil
}

func (b *Bounce) handleUpdateSettings(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	if len(payload) > maximumSmallControlFramePayload {
		log.WithFields(log.Fields{"peer": peer, "size": len(payload)}).Warn("ignoring update settings larger than maximum allowed payload size")
		return nil, false
	}

	b.locks.updateSettings.Lock()
	defer b.locks.updateSettings.Unlock()

	return ingestSignedFrame[updateSettings](b, peer, payload, sig, signedIngestOpts[updateSettings]{
		name:             "update settings",
		frameType:        typeUpdateSettings,
		checkAuthor:      func(_ *updateSettings) ID { return b.currentUserID() },
		skipBlockedCheck: true,
		preAuthValidate: func(us *updateSettings) ingestAction {
			if err := us.validPayload(); err != nil {
				log.WithFields(log.Fields{"peer": peer, "id": us.GetID(), "error": err.Error()}).Error("rejecting update settings with invalid payload")
				return ingestDrop
			}
			return ingestAccept
		},
		onSaved: func(_ *updateSettings) {
			if !catchUp {
				b.updateSettingsStateLocked()
			}
		},
	})
}

func (b *Bounce) updateSettingsState() {
	b.locks.updateSettings.Lock()
	defer b.locks.updateSettings.Unlock()
	b.updateSettingsStateLocked()
}

func (b *Bounce) updateSettingsStateLocked() {
	settings := Settings{
		DefaultGroupRetention:          int64((24 * time.Hour * 7 * 4).Seconds()),
		DefaultSendReadReceipts:        true,
		DefaultSendTypingIndicators:    true,
		NewGroupRestrictUserManagement: true,
		DefaultDMRetention:             int64((24 * time.Hour * 7 * 4).Seconds()),
	}

	var uss []updateSettings
	mustDB(b.database.Order("timestamp asc").Find(&uss).Error, "database error looking up update settings")

	for _, us := range uss {
		if b.deviceWasRevokedAt(us.Signer, us.Timestamp) {
			continue
		}
		if err := us.validPayload(); err != nil {
			log.WithFields(log.Fields{"id": us.ID, "error": err.Error()}).Error("skipping update settings with invalid payload")
			continue
		}
		switch us.Type {
		case updateSettingsTypeSetDefaultGroupRetention:
			settings.DefaultGroupRetention = int64(binary.BigEndian.Uint64(us.Data))
		case updateSettingsTypeSetDefaultReadReceipts:
			settings.DefaultSendReadReceipts = us.Data[0] == enabled
		case updateSettingsTypeSetDefaultTypingIndicators:
			settings.DefaultSendTypingIndicators = us.Data[0] == enabled
		case updateSettingsTypeSetNewGroupRestrictUserManagement:
			settings.NewGroupRestrictUserManagement = us.Data[0] == enabled
		case updateSettingsTypeSetNewGroupRestrictGroupEdits:
			settings.NewGroupRestrictGroupEdits = us.Data[0] == enabled
		case updateSettingsTypeSetNewGroupRestrictPosting:
			settings.NewGroupRestrictPosting = us.Data[0] == enabled
		case updateSettingsTypeSetAutoJoinGroups:
			settings.AutoJoinGroups = int(us.Data[0])
		case updateSettingsTypeSetDefaultDMRetention:
			settings.DefaultDMRetention = int64(binary.BigEndian.Uint64(us.Data))
		}
	}

	result := b.database.Table("profile_settings").Where("user_id = ?", b.currentUserID()).Updates(map[string]interface{}{
		"default_group_retention":            settings.DefaultGroupRetention,
		"default_send_read_receipts":         settings.DefaultSendReadReceipts,
		"default_send_typing_indicators":     settings.DefaultSendTypingIndicators,
		"new_group_restrict_user_management": settings.NewGroupRestrictUserManagement,
		"new_group_restrict_group_edits":     settings.NewGroupRestrictGroupEdits,
		"new_group_restrict_posting":         settings.NewGroupRestrictPosting,
		"auto_join_groups":                   settings.AutoJoinGroups,
		"default_dm_retention":               settings.DefaultDMRetention,
	})
	mustDB(result.Error, "database error updating settings fields")
	if result.RowsAffected == 0 {
		log.Error("profile settings not found when updating settings fields")
		return
	}

	b.emit(SetSettings{Settings: settings})
}

func (b *Bounce) enqueueSettingBool(settingType uint16, value bool) {
	b.enqueueAction(func() {
		v := byte(disabled)
		if value {
			v = enabled
		}
		b.applyAndBroadcastUpdateSettings(updateSettings{Timestamp: b.nowUnix(), Type: settingType, Data: []byte{v}})
	})
}

func (b *Bounce) enqueueSettingInt64(settingType uint16, value int64) {
	b.enqueueAction(func() {
		payload := make([]byte, 8)
		binary.BigEndian.PutUint64(payload, uint64(value))
		b.applyAndBroadcastUpdateSettings(updateSettings{Timestamp: b.nowUnix(), Type: settingType, Data: payload})
	})
}

func (b *Bounce) SetNewGroupRetention(value int64) {
	b.enqueueSettingInt64(updateSettingsTypeSetDefaultGroupRetention, value)
}
func (b *Bounce) SetReadReceiptsByDefault(value bool) {
	b.enqueueSettingBool(updateSettingsTypeSetDefaultReadReceipts, value)
}
func (b *Bounce) SetTypingIndicatorsByDefault(value bool) {
	b.enqueueSettingBool(updateSettingsTypeSetDefaultTypingIndicators, value)
}
func (b *Bounce) SetNewGroupRestrictUserManagement(value bool) {
	b.enqueueSettingBool(updateSettingsTypeSetNewGroupRestrictUserManagement, value)
}
func (b *Bounce) SetNewGroupRestrictGroupEdits(value bool) {
	b.enqueueSettingBool(updateSettingsTypeSetNewGroupRestrictGroupEdits, value)
}
func (b *Bounce) SetNewGroupRestrictPosting(value bool) {
	b.enqueueSettingBool(updateSettingsTypeSetNewGroupRestrictPosting, value)
}
func (b *Bounce) SetAutoJoinGroups(value int) {
	b.enqueueAction(func() {
		b.applyAndBroadcastUpdateSettings(updateSettings{
			Timestamp: b.nowUnix(),
			Type:      updateSettingsTypeSetAutoJoinGroups,
			Data:      []byte{byte(value)},
		})
	})
}
func (b *Bounce) SetNewDMRetention(value int64) {
	b.enqueueSettingInt64(updateSettingsTypeSetDefaultDMRetention, value)
}

func (b *Bounce) applyAndBroadcastUpdateSettings(us updateSettings) error {
	if us.Nonce == noNonce {
		us.Nonce = newNonce()
	}
	us.Signer = b.localDeviceID
	us.ID = us.generateID()
	if err := us.validPayload(); err != nil {
		return err
	}

	sig := b.signFrame(typeUpdateSettings, marshalPayload(&us))
	b.locks.updateSettings.Lock()
	_, err := saveWithSignature(b.database, &us, sig, us.ID, false, nil)
	if err != nil {
		b.locks.updateSettings.Unlock()
		log.WithError(err).Fatal("database error saving update settings")
	}
	b.updateSettingsStateLocked()
	b.locks.updateSettings.Unlock()

	b.broadcast(&us)
	return nil
}
