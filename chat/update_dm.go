package chat

import (
	"encoding/binary"
	"errors"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const updateDMTypeChangeMutedUntil = uint16(0)
const updateDMTypeChangeRetention = uint16(1)
const updateDMTypeSetClearBefore = uint16(2)
const updateDMTypeSetReadReceipts = uint16(3)
const updateDMTypeSetTypingIndicators = uint16(4)
const updateDMTypeSetOpen = uint16(5)
const updateDMTypeSetAlias = uint16(6)
const updateDMTypeSetNotes = uint16(7)
const updateDMTypeSetBlocked = uint16(8)
const updateDMTypeOfferRetention = uint16(9)
const updateDMTypeSetDMSecret = uint16(10)

var errUpdateDMWithUnknownType = errors.New("update DM has unknown update type")
var errInvalidNotes = errors.New("notes are not valid text or are too long")
var errInvalidPayloadLength = errors.New("invalid payload length")
var errInvalidOverriddenValue = errors.New("invalid value for overridden byte")
var errInvalidEnabledValue = errors.New("invalid value for enabled byte")
var errSyncScopedMessageFromNonSyncSource = errors.New("sync scoped frame can only come from sync device")
var errInvalidSetOpenValue = errors.New("invalid value for setting DM open state")
var errInvalidSetBlockedValue = errors.New("invalid value for setting user blocked state")
var errCannotBlockSelf = errors.New("cannot block or unblock self")

const readReceiptsDefaultValue = 0x00
const readReceiptsOverriddenValue = 0x01
const readReceiptsEnabledValue = 0x00
const readReceiptsDisabledValue = 0x01
const typingIndicatorsDefaultValue = 0x00
const typingIndicatorsOverriddenValue = 0x01
const typingIndicatorsEnabledValue = 0x00
const typingIndicatorsDisabledValue = 0x01
const dmClosed = 0x00
const dmOpen = 0x01
const userNotBlocked = 0x00
const userBlocked = 0x01

const maximumUpdateDMHistoryPerType = 100

// An updateDM frame changes the settings of a direct message thread, such as retention or notification settings.
// Some settings, like retention, must be observed by both participants of the DM, where others like notification
// settings are only sent to sync devices.  The data field of the structure contains different data depending on
// the type of update.
type updateDM struct {
	wire.SignedContentFrame `msgpack:",inline" gorm:"embedded"`
	Actor                   ID
	Target                  ID // XOR of two users in the DM
	Timestamp               int64
	Seen                    bool `msgpack:"-"`
	Type                    uint16
	Data                    []byte
}

func (ud *updateDM) generateID() ID {
	return newContentHasher(typeUpdateDM, ud.Nonce).
		id(ud.Actor).
		id(ud.Target).
		int64(ud.Timestamp).
		uint16(ud.Type).
		bytes(ud.Data).
		id(ud.Signer).
		generate()
}

func (ud *updateDM) BeforeCreate(tx *gorm.DB) error {
	return beforeCreateSignedContent(ud, "update DM")
}

func (ud *updateDM) AfterDelete(tx *gorm.DB) error {
	return afterDeleteFrame(tx, ud.ID, typeUpdateDM, true)
}

func (ud *updateDM) getScope(_ ID) int {
	if ud.Target != NilID && (ud.Type == updateDMTypeChangeRetention || ud.Type == updateDMTypeSetClearBefore || ud.Type == updateDMTypeOfferRetention || ud.Type == updateDMTypeSetDMSecret) {
		return scopeUser
	}
	return scopeSync
}

func (ud *updateDM) getDestination(myID ID) ID { return xor(myID, ud.Target) }
func (ud *updateDM) FrameType() uint16         { return typeUpdateDM }
func (ud *updateDM) getAuthor() ID             { return ud.Actor }
func (ud *updateDM) getTimestamp() int64       { return ud.Timestamp }

func (ud *updateDM) validPayload() error {
	switch ud.Type {
	case updateDMTypeSetReadReceipts:
		if len(ud.Data) != 2 {
			return errInvalidPayloadLength
		}
		if !(ud.Data[0] == readReceiptsDefaultValue || ud.Data[0] == readReceiptsOverriddenValue) {
			return errInvalidOverriddenValue
		}
		if !(ud.Data[1] == readReceiptsEnabledValue || ud.Data[1] == readReceiptsDisabledValue) {
			return errInvalidEnabledValue
		}
	case updateDMTypeSetTypingIndicators:
		if len(ud.Data) != 2 {
			return errInvalidPayloadLength
		}
		if !(ud.Data[0] == typingIndicatorsDefaultValue || ud.Data[0] == typingIndicatorsOverriddenValue) {
			return errInvalidOverriddenValue
		}
		if !(ud.Data[1] == typingIndicatorsEnabledValue || ud.Data[1] == typingIndicatorsDisabledValue) {
			return errInvalidEnabledValue
		}
	case updateDMTypeSetOpen:
		if len(ud.Data) != 1 {
			return errInvalidPayloadLength
		}
		if !(ud.Data[0] == dmOpen || ud.Data[0] == dmClosed) {
			return errInvalidSetOpenValue
		}
	case updateDMTypeSetAlias:
		if !(validUserName(string(ud.Data)) || string(ud.Data) == "") {
			return errInvalidUserName
		}
	case updateDMTypeSetBlocked:
		if len(ud.Data) != 1 {
			return errInvalidPayloadLength
		}
		if !(ud.Data[0] == userNotBlocked || ud.Data[0] == userBlocked) {
			return errInvalidSetBlockedValue
		}
		if ud.Target == NilID {
			return errCannotBlockSelf
		}
	case updateDMTypeChangeRetention, updateDMTypeChangeMutedUntil, updateDMTypeOfferRetention:
		if len(ud.Data) != 8 {
			return errInvalidPayloadLength
		}
	case updateDMTypeSetClearBefore:
		if len(ud.Data) != 0 {
			return errInvalidPayloadLength
		}
	case updateDMTypeSetNotes:
		notes := string(ud.Data)
		if !utf8.ValidString(notes) || utf8.RuneCountInString(notes) > MaximumNotesCharacters {
			return errInvalidNotes
		}
	case updateDMTypeSetDMSecret:
		if ud.Target == NilID {
			return errInvalidDMSecretPayload
		}
		if _, err := validDMSecretPayload(ud.Data); err != nil {
			return err
		}
	default:
		return errUpdateDMWithUnknownType
	}

	return nil
}

func (b *Bounce) handleUpdateDM(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	if len(payload) > maximumSmallControlFramePayload {
		log.WithFields(log.Fields{"peer": peer, "size": len(payload)}).Warn("ignoring update DM larger than maximum allowed payload size")
		return nil, false
	}

	b.locks.updateDM.Lock()
	defer b.locks.updateDM.Unlock()

	return ingestSignedFrame[updateDM](b, peer, payload, sig, signedIngestOpts[updateDM]{
		name:        "update DM",
		frameType:   typeUpdateDM,
		checkAuthor: func(ud *updateDM) ID { return ud.Actor },
		validate: func(ud *updateDM) ingestAction {
			if ud.Type == updateDMTypeSetClearBefore && ud.Timestamp > time.Now().Add(15*time.Minute).Unix() {
				log.WithField("id", ud.ID).Warn("ignoring update DM clear before frame with timestamp too far in the future")
				return ingestAck
			}
			counterparty := xor(b.currentUserID(), ud.Target)
			if ud.Actor != b.currentUserID() && ud.Actor != counterparty {
				return ingestDrop
			}
			if ud.getScope(b.currentUserID()) == scopeSync && ud.Actor != b.currentUserID() {
				return ingestDrop
			}
			if err := ud.validPayload(); err != nil {
				log.WithFields(log.Fields{"id": ud.ID, "peer": peer, "error": err}).Warn("ignoring update DM with invalid data")
				return ingestDrop
			}
			if ud.Type == updateDMTypeSetDMSecret {
				p, err := validDMSecretPayload(ud.Data)
				if err != nil || !dmSecretPayloadMatchesUsers(p, b.currentUserID(), counterparty) {
					log.WithFields(log.Fields{"id": ud.ID, "peer": peer}).Warn("ignoring setDMSecret update DM whose wraps do not match participants")
					return ingestDrop
				}
			}
			if _, found := findOne[user](b.database, "id = ?", counterparty); !found {
				return ingestDrop
			}
			return ingestAccept
		},
		onSaved: func(ud *updateDM) {
			b.pruneUpdateDMHistory(ud)
			if ud.Type == updateDMTypeSetDMSecret {
				b.applyDMKeyPayload(ud.Target, ud.ID, ud.Timestamp, ud.Data)
			}
			b.informUIOfUpdateDM(ud)
			if !catchUp || ud.Type == updateDMTypeSetBlocked {
				b.updateDMState(xor(ud.Target, b.currentUserID()))
			}
		},
	})
}

func (b *Bounce) updateDMState(userID ID) {
	var u user
	err := b.database.First(&u, "id = ?", userID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"user_id": userID,
				"error":   err.Error(),
			}).Error("user not found when updating DM state")
			return
		} else {
			log.WithFields(log.Fields{
				"user_id": userID,
				"error":   err.Error(),
			}).Fatal("database error looking up user")
		}
	}

	profile, ok := b.currentUser()
	if !ok {
		log.Fatal("cannot set DM state before profile exists")
	}

	// Set the initial values for the DM
	retention := profile.ProfileSettings.DefaultDMRetention
	if userID == b.currentUserID() {
		retention = int64(0) // Note to self lasts forever by default
	}
	mutedUntil := int64(0)
	clearBefore := int64(0)
	readReceiptsOverridden := false
	readReceiptsEnabled := true
	typingIndicatorsOverridden := false
	typingIndicatorsEnabled := true
	open := b.dmOpenByDefault(userID)
	alias := ""
	notes := ""
	blocked := false

	// Track states related to setting retention for the first time
	anyoneEverSetRetention := false
	profileOfferedRetention := false
	profileDefaultRetention := int64(0)
	counterpartyOfferedRetention := false
	counterpartyDefaultRetention := int64(0)

	// Find all updates
	uds := []updateDM{}
	err = b.database.Where("target = ?", xor(userID, b.currentUserID())).Order("timestamp asc").Find(&uds).Error
	mustDB(err, "database error looking up updateDMs")

	// Update the DM fields in the orders of the updates
	for _, ud := range uds {
		if b.deviceWasRevokedAt(ud.Signer, ud.Timestamp) {
			continue
		}

		err := ud.validPayload()
		if err != nil {
			log.WithFields(log.Fields{
				"id":    ud.ID,
				"error": err.Error(),
			}).Error("skipping update DM with invalid payload")
			continue
		}

		switch ud.Type {
		case updateDMTypeChangeMutedUntil:
			mutedUntil = int64(binary.BigEndian.Uint64(ud.Data))
		case updateDMTypeChangeRetention:
			retention = int64(binary.BigEndian.Uint64(ud.Data))
			anyoneEverSetRetention = true
		case updateDMTypeSetClearBefore:
			clearBefore = ud.Timestamp
		case updateDMTypeSetReadReceipts:
			readReceiptsOverridden = ud.Data[0] == readReceiptsOverriddenValue
			readReceiptsEnabled = ud.Data[1] == readReceiptsEnabledValue
		case updateDMTypeSetTypingIndicators:
			typingIndicatorsOverridden = ud.Data[0] == typingIndicatorsOverriddenValue
			typingIndicatorsEnabled = ud.Data[1] == typingIndicatorsEnabledValue
		case updateDMTypeSetOpen:
			open = ud.Data[0] == dmOpen
		case updateDMTypeSetAlias:
			alias = string(ud.Data)
		case updateDMTypeSetNotes:
			notes = string(ud.Data)
		case updateDMTypeSetBlocked:
			blocked = ud.Data[0] == userBlocked
			open = !blocked
		case updateDMTypeOfferRetention:
			if ud.Actor == profile.ID {
				if !profileOfferedRetention {
					profileOfferedRetention = true
					profileDefaultRetention = int64(binary.BigEndian.Uint64(ud.Data))
				}
			} else {
				if !counterpartyOfferedRetention {
					counterpartyOfferedRetention = true
					counterpartyDefaultRetention = int64(binary.BigEndian.Uint64(ud.Data))
				}
			}
		case updateDMTypeSetDMSecret:
			// DM mailbox keys are stored in dm_keys and do not change UI DM settings
		default:
			log.WithField("type", ud.Type).Warn("ignoring update DM with unknown type")
		}
	}

	// If retention has never been set, advertise our default retention and see if one needs to be set.
	// Skip minting new frames while initial sync is still importing history from an existing device.
	bothSharedSameDefault := profileOfferedRetention && counterpartyOfferedRetention && profileDefaultRetention == counterpartyDefaultRetention
	if !anyoneEverSetRetention && userID != b.currentUserID() {
		if bothSharedSameDefault {
			retention = profileDefaultRetention
		} else if b.waitingForInitialSyncFrom() == NilID {
			if counterpartyOfferedRetention {
				myDefault := profile.ProfileSettings.DefaultDMRetention
				if myDefault == 0 {
					myDefault = math.MaxInt64
				}
				theirDefault := counterpartyDefaultRetention
				if theirDefault == 0 {
					theirDefault = math.MaxInt64
				}

				if myDefault < theirDefault {
					set := &updateDM{
						Actor:     b.currentUserID(),
						Target:    xor(userID, b.currentUserID()),
						Timestamp: time.Now().Unix(),
						Type:      updateDMTypeChangeRetention,
						Data:      encodeInt64BE(profile.ProfileSettings.DefaultDMRetention),
					}
					b.publishSignedFrame(set, nil)
					b.updateDMState(userID)
					b.informUIUpdateDMChangeRetention(u, set)
					return
				}
			}

			if !profileOfferedRetention {
				offer := &updateDM{
					Actor:     b.currentUserID(),
					Target:    xor(userID, b.currentUserID()),
					Timestamp: time.Now().Unix(),
					Type:      updateDMTypeOfferRetention,
					Data:      encodeInt64BE(profile.ProfileSettings.DefaultDMRetention),
				}
				b.publishSignedFrame(offer, nil)
			}
		}
	}

	// Capture whether the DM was previously closed or blocked so reopening can deliver history atomically
	// and unblocking can immediately clear any dial cooldown for the contact's devices.
	var prevUser user
	wasOpen := true
	wasBlocked := false
	if err := b.database.Select("open_dm", "blocked").Where("id = ?", userID).Take(&prevUser).Error; err == nil {
		wasOpen = prevUser.OpenDM
		wasBlocked = prevUser.Blocked
	}

	// Set the values in the database.  An update never reports not found, only how many rows it touched.
	result := b.database.Model(&user{}).Where("id = ?", userID).Updates(map[string]interface{}{
		"open_dm":                      open,
		"retention":                    retention,
		"muted_until":                  mutedUntil,
		"clear_before":                 clearBefore,
		"read_receipts_overridden":     readReceiptsOverridden,
		"read_receipts_enabled":        readReceiptsEnabled,
		"typing_indicators_overridden": typingIndicatorsOverridden,
		"typing_indicators_enabled":    typingIndicatorsEnabled,
		"alias":                        alias,
		"notes":                        notes,
		"blocked":                      blocked,
	})
	if result.Error != nil {
		log.WithError(result.Error).Fatal("database error updating user fields")
	}
	if result.RowsAffected == 0 {
		log.WithField("user_id", userID).Error("user not found when updating DM fields")
		return
	}

	if blocked {
		b.cacheBlockedUser(userID)
	} else {
		b.cacheUnblockedUser(userID)
		if wasBlocked {
			var uWithDevices user
			if err := b.database.Preload("Devices").First(&uWithDevices, "id = ?", userID).Error; err == nil {
				for _, dev := range uWithDevices.Devices {
					b.devicePool.ClearDialCooldown(dev.ID)
				}
				for _, encID := range uWithDevices.encryptedDeviceIDs() {
					b.devicePool.ClearDialCooldown(encID)
				}
			}
		}
	}

	// Update the user in case the alias or notes changed, from the row as just written
	var updated user
	err = b.database.Where("id = ?", userID).Take(&updated).Error
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": userID,
			"error":   err.Error(),
		}).Fatal("database error reloading user after updating DM fields")
	}

	// Inform the UI of the current state
	events := []Event{
		SetDMState{
			ID: userID,
			State: DMState{
				Open:                           open,
				Retention:                      retention,
				MutedUntil:                     mutedUntil,
				OverrideReadReceiptSetting:     readReceiptsOverridden,
				ReadReceiptsEnabled:            readReceiptsEnabled,
				OverrideTypingIndicatorSetting: typingIndicatorsOverridden,
				TypingIndicatorsEnabled:        typingIndicatorsEnabled,
			},
		},
		SetUserState{User: updated.exportedUser()},
	}
	if !wasOpen && open {
		events = append(events, DMHistory{
			UserID:  userID,
			History: b.getDMHistory(userID),
		})
	}
	b.emit(events...)
}

func (b *Bounce) saveAndDisplayUpdateDM(ud *updateDM) error {
	// Only sync devices can change sync scoped messages
	if ud.getScope(b.currentUserID()) == scopeSync {
		if ud.Actor != b.currentUserID() {
			return errSyncScopedMessageFromNonSyncSource
		}
	}

	// Validate payload
	err := ud.validPayload()
	if err != nil {
		return err
	}

	sig := b.signFrame(typeUpdateDM, marshalPayload(ud))
	_, err = saveWithSignature(b.database, ud, sig, ud.ID, false, nil)
	mustDB(err, "database error saving update DM")
	b.pruneUpdateDMHistory(ud)
	b.informUIOfUpdateDM(ud)
	return nil
}

func (b *Bounce) informUIOfUpdateDM(ud *updateDM) {
	// Look up the user that we're updating
	counterpartyID := xor(ud.Target, b.currentUserID())
	var u user
	err := b.database.Where("id = ?", counterpartyID).First(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithField("user_id", counterpartyID).Error("update DM specifies user not found in database")
			return
		} else {
			log.WithError(err).Fatal("database error looking up user")
		}
	}

	// Apply the function that handles this type of update
	switch ud.Type {
	case updateDMTypeChangeMutedUntil:
		// nothing to show in thread
	case updateDMTypeChangeRetention:
		b.informUIUpdateDMChangeRetention(u, ud)
	case updateDMTypeSetClearBefore:
		b.informUIUpdateDMSetClearBefore(u, ud)
	case updateDMTypeSetReadReceipts:
		// No UI status changes for read receipt settings
	case updateDMTypeSetTypingIndicators:
		// No UI status changes for typing indicator settings
	case updateDMTypeSetOpen:
		// No UI status changes for opening and closing DMs
	case updateDMTypeSetAlias:
		// An alias is a private note to ourselves; the new display name reaches the UI through SetUserState
	case updateDMTypeSetNotes:
		// No UI status changes for notes
	case updateDMTypeSetBlocked:
		// Blocking a user does not affect conversation activity order
		return
	case updateDMTypeOfferRetention:
		// Retention negotiation does not affect the UI or conversation activity order
		return
	case updateDMTypeSetDMSecret:
		// DM mailbox key rotation does not affect the UI or conversation activity order
		return
	default:
		log.WithField("type", ud.Type).Warn("received update DM with unknown type")
		return
	}

	// Update the activity timestamp on the user model
	if ud.getScope(b.currentUserID()) != scopeSync {
		b.updateLastUserActivity(xor(b.currentUserID(), ud.Target), ud.Timestamp)
	}
}

func (b *Bounce) informUIUpdateDMChangeRetention(u user, ud *updateDM) {
	// Decode the new retention value
	retention := int64(binary.BigEndian.Uint64(ud.Data))

	// Inform the UI
	b.emit(UpdateDMRetention{
		ID:        ud.ID,
		Thread:    u.ID,
		Actor:     ud.Actor,
		Timestamp: ud.Timestamp,
		Retention: retention,
	})
}

func (b *Bounce) informUIUpdateDMSetClearBefore(u user, ud *updateDM) {
	// Decode the new retention value
	clearBefore := ud.Timestamp

	// Find and delete any DMs older than the retention value
	dms := []directMessage{}
	err := b.database.Select("id").Where("written_at <= ? AND xor = ?", clearBefore, ud.Target).Find(&dms).Error
	mustDB(err, "error selecting direct messages to delete while clearing chat history")
	for _, dm := range dms {
		err := b.database.Delete(&dm).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"id":    dm.ID,
			}).Fatal("error deleting direct message while clearing chat history")
		}
		b.emit(DeleteItem{ID: dm.ID})
	}
	b.emit(UpdateDMClearHistory{
		ID:        ud.ID,
		Thread:    u.ID,
		Actor:     ud.Actor,
		Timestamp: ud.Timestamp,
		ClearTime: clearBefore,
	})
}

func encodeInt64BE(v int64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(v))
	return b
}

func encodeOverrideEnabled(override, isEnabled bool) []byte {
	var o, e byte
	if override {
		o = readReceiptsOverriddenValue
	}
	if !isEnabled {
		e = readReceiptsDisabledValue
	}
	return []byte{o, e}
}

func (b *Bounce) sendDMUpdate(userID ID, updateType uint16, data []byte) error {
	return b.applyAndBroadcastUpdateDM(&updateDM{
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateType,
		Data:      data,
	})
}

func (b *Bounce) SetDMMutedUntil(userID ID, mutedUntil int64, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.setDMMutedUntil(userID, mutedUntil) })
}
func (b *Bounce) setDMMutedUntil(userID ID, mutedUntil int64) error {
	return b.sendDMUpdate(userID, updateDMTypeChangeMutedUntil, encodeInt64BE(mutedUntil))
}

func (b *Bounce) SetDMRetention(userID ID, retention int64, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.setDMRetention(userID, retention) })
}
func (b *Bounce) setDMRetention(userID ID, retention int64) error {
	return b.sendDMUpdate(userID, updateDMTypeChangeRetention, encodeInt64BE(retention))
}

func (b *Bounce) ClearDMChatHistory(userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.clearDMChatHistory(userID) })
}
func (b *Bounce) clearDMChatHistory(userID ID) error {
	b.background(func() { b.updateEncryptedClearBefore(xor(userID, b.currentUserID()), time.Now().Unix()) })
	return b.sendDMUpdate(userID, updateDMTypeSetClearBefore, nil)
}

func (b *Bounce) SetDMReadReceiptSettings(userID ID, override bool, enabled bool, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.setDMReadReceiptSettings(userID, override, enabled) })
}
func (b *Bounce) setDMReadReceiptSettings(userID ID, override bool, enabled bool) error {
	return b.sendDMUpdate(userID, updateDMTypeSetReadReceipts, encodeOverrideEnabled(override, enabled))
}

func (b *Bounce) SetDMTypingIndicatorSettings(userID ID, override bool, enabled bool, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.setDMTypingIndicatorSettings(userID, override, enabled) })
}
func (b *Bounce) setDMTypingIndicatorSettings(userID ID, override bool, enabled bool) error {
	return b.sendDMUpdate(userID, updateDMTypeSetTypingIndicators, encodeOverrideEnabled(override, enabled))
}

func (b *Bounce) SetOpenDM(userID ID, open bool, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.setOpenDM(userID, open) })
}
func (b *Bounce) setOpenDM(userID ID, open bool) error {
	v := byte(dmClosed)
	if open {
		v = dmOpen
	}
	return b.sendDMUpdate(userID, updateDMTypeSetOpen, []byte{v})
}

func (b *Bounce) AliasUser(userID ID, alias string, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.aliasUser(userID, alias) })
}
func (b *Bounce) aliasUser(userID ID, alias string) error {
	return b.sendDMUpdate(userID, updateDMTypeSetAlias, []byte(strings.TrimSpace(alias)))
}

func (b *Bounce) SetUserNotes(userID ID, notes string, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.setUserNotes(userID, notes) })
}
func (b *Bounce) setUserNotes(userID ID, notes string) error {
	return b.sendDMUpdate(userID, updateDMTypeSetNotes, []byte(notes))
}

func (b *Bounce) BlockUser(userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.blockUser(userID) })
}
func (b *Bounce) blockUser(userID ID) error {
	if userID == b.currentUserID() {
		return errCannotBlockSelf
	}
	b.cacheBlockedUser(userID)
	if err := b.sendDMUpdate(userID, updateDMTypeSetBlocked, []byte{userBlocked}); err != nil {
		return err
	}
	b.updateConsensusForGroupsWithUser(userID)
	return nil
}

func (b *Bounce) UnblockUser(userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error { return b.unblockUser(userID) })
}
func (b *Bounce) unblockUser(userID ID) error {
	if userID == b.currentUserID() {
		return errCannotBlockSelf
	}
	return b.sendDMUpdate(userID, updateDMTypeSetBlocked, []byte{userNotBlocked})
}

func (b *Bounce) applyAndBroadcastUpdateDM(ud *updateDM) error {
	// Give the update its nonce and derive the ID from content
	if ud.Nonce == noNonce {
		ud.Nonce = newNonce()
	}
	ud.Signer = b.localDeviceID
	ud.ID = ud.generateID()

	b.locks.updateDM.Lock()
	// Save and display the update to the UI
	err := b.saveAndDisplayUpdateDM(ud)
	if err != nil {
		b.locks.updateDM.Unlock()
		log.WithError(err).Error("error applying update DM")
		return err
	}

	// Update the database
	b.updateDMState(xor(ud.Target, b.currentUserID()))
	b.locks.updateDM.Unlock()

	// Broadcast
	b.background(func() { b.broadcast(ud) })

	return nil
}

// Cap the number of update DMs that we keep per type+thread, to prevent a flood of updates from filling the database
func (b *Bounce) pruneUpdateDMHistory(ud *updateDM) {
	var stale []updateDM
	err := b.database.
		Where("actor = ? AND target = ? AND type = ?", ud.Actor, ud.Target, ud.Type).
		Order("timestamp DESC, saved_at DESC").
		Offset(maximumUpdateDMHistoryPerType).
		Limit(maximumUpdateDMHistoryPerType).
		Find(&stale).Error
	mustDB(err, "database error selecting update DMs to prune")
	for _, old := range stale {
		err = b.database.Delete(&old).Error
		if err != nil {
			log.WithFields(log.Fields{
				"id":    old.ID,
				"error": err.Error(),
			}).Fatal("database error pruning update DM")
		}
		b.emit(DeleteItem{ID: old.ID})
	}
}
