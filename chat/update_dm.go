package chat

import (
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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
	Signer    ID `msgpack:"-" gorm:"not null"`
	ID        ID `gorm:"primary_key;"`
	Nonce     nonce
	Actor     ID
	Target    ID // XOR of two users in the DM
	Timestamp int64
	SavedAt   int64 `msgpack:"-"`
	Seen      bool  `msgpack:"-"`
	Type      uint16
	Data      []byte
}

func (ud *updateDM) getNonce() nonce {
	return ud.Nonce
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
	if ud.Signer == NilID || !idMatchesContent(ud) {
		return errors.New("update DM ID is not generated from its content")
	}
	ud.SavedAt = time.Now().Unix()

	return nil
}

func (ud *updateDM) AfterDelete(tx *gorm.DB) error {
	if ud.ID == NilID {
		return nil
	}
	if err := tx.Where("frame_id = ? AND frame_type = ?", ud.ID, typeUpdateDM).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	return deleteSignature(tx, ud.ID, typeUpdateDM)
}

func (ud *updateDM) getID() ID {
	return ud.ID
}

func (ud *updateDM) getScope(_ ID) int {
	if ud.Target != NilID && (ud.Type == updateDMTypeChangeRetention || ud.Type == updateDMTypeSetClearBefore || ud.Type == updateDMTypeOfferRetention || ud.Type == updateDMTypeSetDMSecret) {
		return scopeUser
	}

	return scopeSync
}

func (ud *updateDM) getDestination(myID ID) ID {
	return xor(myID, ud.Target)
}

func (ud *updateDM) getType() uint16 {
	return typeUpdateDM
}

func (ud *updateDM) getPayload() []byte {
	bytes, err := msgpack.Marshal(ud)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update direct message")
	}

	return bytes
}

func (ud *updateDM) getAuthor() ID {
	return ud.Actor
}

func (ud *updateDM) getTimestamp() int64 {
	return ud.Timestamp
}

func (ud *updateDM) getSavedAt() int64 {
	return ud.SavedAt
}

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
		log.WithFields(log.Fields{
			"peer": peer,
			"size": len(payload),
		}).Warn("ignoring update DM larger than maximum allowed payload size")
		return nil, false
	}

	b.locks.updateDM.Lock()
	defer b.locks.updateDM.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}
	var ud updateDM
	err := unmarshalMsgpack(payload, &ud)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling update dm")
		return nil, false
	}
	ud.Signer = sig.DeviceID

	// Make sure the ID is generated from the content
	if !idMatchesContent(&ud) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         ud.getID(),
			"content_id": ud.generateID(),
		}).Error("rejecting update DM with an ID not generated from its content")
		return nil, false
	}

	// Make sure the signing device was not revoked before creating this
	var signerDevice device
	err = b.database.Select("revoked_at").Where("id = ?", ud.Signer).First(&signerDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			entry := log.WithFields(log.Fields{
				"signer": ud.Signer,
			})
			if catchUp {
				entry.Warn("signer device not found for update DM")
			} else {
				entry.Debug("signer device not found for update DM")
			}
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"signer": ud.Signer,
				"error":  err.Error(),
			}).Fatal("database error looking up signing device")
		}
	}
	// Do not allow frames from revoked devices
	if b.rejectRevokedSigner(peer, signerDevice, ud.Timestamp) {
		log.WithFields(log.Fields{
			"id":     ud.ID,
			"signer": ud.Signer,
		}).Warn("ignoring update DM signed by revoked device")
		go b.sendAck(peer, typeUpdateDM, ud.ID)
		return nil, false
	}

	// Make sure the device that signed this message belongs to the author
	if !sig.signedByUser(ud.Actor) {
		log.WithFields(log.Fields{
			"id":     ud.ID,
			"signer": sig.DeviceID,
			"author": ud.Actor,
		}).Warn("received update DM signed by a different user than the author, ignoring")
		return nil, false
	}

	// Ignore anything from a blocked user
	if ud.Actor != b.currentUserID() && b.blockedUser(ud.Actor) {
		log.WithFields(log.Fields{
			"id":     ud.ID,
			"author": ud.Actor,
		}).Warn("ignoring update DM from blocked user")

		if peerDev, ok := b.getDeviceByID(peer); ok {
			if !b.blockedUser(peerDev.UserID) {
				go b.sendAck(peer, typeUpdateDM, ud.ID)
			}
		}
		return nil, false
	}

	// Ignore clearBefore frames that target a time significantly in the future
	if ud.Type == updateDMTypeSetClearBefore {
		if ud.Timestamp > time.Now().Add(15*time.Minute).Unix() {
			log.WithFields(log.Fields{
				"id": ud.ID,
			}).Warn("ignoring update DM clear before frame with timestamp too far in the future")
			go b.sendAck(peer, typeUpdateDM, ud.ID)
			return nil, false
		}
	}

	// Make sure the payload of this update is valid for its type
	counterparty := xor(b.currentUserID(), ud.Target)
	if ud.Actor != b.currentUserID() && ud.Actor != counterparty {
		return nil, false
	}
	if ud.getScope(b.currentUserID()) == scopeSync && ud.Actor != b.currentUserID() {
		return nil, false
	}
	err = ud.validPayload()
	if err != nil {
		log.WithFields(log.Fields{
			"id":    ud.ID,
			"peer":  peer,
			"error": err,
		}).Warn("ignoring update DM with invalid data")
		return nil, false
	}
	if ud.Type == updateDMTypeSetDMSecret {
		p, err := validDMSecretPayload(ud.Data)
		if err != nil || !dmSecretPayloadMatchesUsers(p, b.currentUserID(), counterparty) {
			log.WithFields(log.Fields{
				"id":   ud.ID,
				"peer": peer,
			}).Warn("ignoring setDMSecret update DM whose wraps do not match participants")
			return nil, false
		}
	}

	// Find the user this applies to
	var targetUser user
	err = b.database.Preload(clause.Associations).First(&targetUser, "id = ?", counterparty).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			entry := log.WithFields(log.Fields{
				"user_id": counterparty,
			})
			if catchUp {
				entry.Warn("cannot update DM settings for unknown user")
			} else {
				entry.Debug("cannot update DM settings for unknown user")
			}
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up user for DM settings update")
		}
	}

	// If we already have this update, we just mark that this peer has it too, ack it, and return
	var existingUD updateDM
	err = b.database.Where("id = ?", ud.ID).First(&existingUD).Error
	if err == nil {
		return &existingUD, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update DM")
	}

	// Save the update and its signature atomically
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&ud).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, ud.ID)
	})
	if err == nil {
		b.pruneUpdateDMHistory(&ud)
	}
	if err != nil {
		log.WithFields(log.Fields{
			"user":  xor(ud.Target, b.currentUserID()),
			"type":  ud.Type,
			"error": err.Error(),
		}).Error("error saving update DM")
		return nil, false
	}

	if ud.Type == updateDMTypeSetDMSecret {
		b.applyDMKeyPayload(ud.Target, ud.ID, ud.Timestamp, ud.Data)
	}

	// Inform the UI
	b.informUIOfUpdateDM(&ud)

	// If we're not in a catchup, set the state now
	if !catchUp || ud.Type == updateDMTypeSetBlocked {
		b.updateDMState(xor(ud.Target, b.currentUserID()))
	}

	return &ud, true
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
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up updateDMs")
	}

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
			log.WithFields(log.Fields{
				"type": ud.Type,
			}).Warn("ignoring update DM with unknown type")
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
					// Set the retention to my default
					payload := make([]byte, 8)
					binary.BigEndian.PutUint64(payload, uint64(profile.ProfileSettings.DefaultDMRetention))

					set := &updateDM{
						Signer:    b.localDeviceID,
						Nonce:     newNonce(),
						Actor:     b.currentUserID(),
						Target:    xor(userID, b.currentUserID()),
						Timestamp: time.Now().Unix(),
						Type:      updateDMTypeChangeRetention,
						Data:      payload,
					}

					set.ID = set.generateID()
					wirePayload, err := msgpack.Marshal(&set)
					if err != nil {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Fatal("error marshalling update DM")
					}
					sig := b.signFrame(typeUpdateDM, wirePayload)

					err = b.database.Transaction(func(tx *gorm.DB) error {
						if err := tx.Create(set).Error; err != nil {
							return err
						}
						return saveSignature(tx, sig, set.ID)
					})
					if err != nil {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Fatal("database error saving update DM")
					}

					b.broadcast(set)
					b.updateDMState(userID)
					b.informUIUpdateDMChangeRetention(u, set)

					return
				}
			}

			if !profileOfferedRetention {
				// Offer my retention
				payload := make([]byte, 8)
				binary.BigEndian.PutUint64(payload, uint64(profile.ProfileSettings.DefaultDMRetention))

				offer := &updateDM{
					Signer:    b.localDeviceID,
					Nonce:     newNonce(),
					Actor:     b.currentUserID(),
					Target:    xor(userID, b.currentUserID()),
					Timestamp: time.Now().Unix(),
					Type:      updateDMTypeOfferRetention,
					Data:      payload,
				}

				offer.ID = offer.generateID()
				wirePayload, err := msgpack.Marshal(offer)
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("error marshalling update DM")
				}
				sig := b.signFrame(typeUpdateDM, wirePayload)

				err = b.database.Transaction(func(tx *gorm.DB) error {
					if err := tx.Create(offer).Error; err != nil {
						return err
					}
					return saveSignature(tx, sig, offer.ID)
				})
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error saving update DM")
				}

				b.broadcast(offer)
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
		log.WithFields(log.Fields{
			"error": result.Error.Error(),
		}).Fatal("database error updating user fields")
	}
	if result.RowsAffected == 0 {
		log.WithFields(log.Fields{
			"user_id": userID,
		}).Error("user not found when updating DM fields")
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
					b.devicePool.clearDialCooldown(dev.ID)
				}
				for _, encID := range uWithDevices.encryptedDeviceIDs() {
					b.devicePool.clearDialCooldown(encID)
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

	wirePayload, err := msgpack.Marshal(&ud)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update DM")
	}
	sig := b.signFrame(typeUpdateDM, wirePayload)

	// Save the update DM and its signature atomically
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(ud).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, ud.ID)
	})
	if err == nil {
		b.pruneUpdateDMHistory(ud)
	}
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving update DM")
	}

	// Inform the UI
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
			log.WithFields(log.Fields{
				"user_id": counterpartyID,
			}).Error("update DM specifies user not found in database")
			return
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up user")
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
		log.WithFields(log.Fields{
			"type": ud.Type,
		}).Warn("received update DM with unknown type")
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
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting direct messages to delete while clearing chat history")
	}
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

func (b *Bounce) SetDMMutedUntil(userID ID, mutedUntil int64, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setDMMutedUntil(userID, mutedUntil)
	})
}

func (b *Bounce) setDMMutedUntil(userID ID, mutedUntil int64) error {
	payload := make([]byte, 8)
	binary.BigEndian.PutUint64(payload, uint64(mutedUntil))

	return b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeChangeMutedUntil,
		Data:      payload,
	})
}

func (b *Bounce) SetDMRetention(userID ID, retention int64, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setDMRetention(userID, retention)
	})
}

func (b *Bounce) setDMRetention(userID ID, retention int64) error {
	payload := make([]byte, 8)
	binary.BigEndian.PutUint64(payload, uint64(retention))

	return b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeChangeRetention,
		Data:      payload,
	})
}

func (b *Bounce) ClearDMChatHistory(userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.clearDMChatHistory(userID)
	})
}

func (b *Bounce) clearDMChatHistory(userID ID) error {
	b.background(func() { b.updateEncryptedClearBefore(xor(userID, b.currentUserID()), time.Now().Unix()) })

	return b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeSetClearBefore,
	})
}

func (b *Bounce) SetDMReadReceiptSettings(userID ID, override bool, enabled bool, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setDMReadReceiptSettings(userID, override, enabled)
	})
}

func (b *Bounce) setDMReadReceiptSettings(userID ID, override bool, enabled bool) error {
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

	return b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeSetReadReceipts,
		Data:      payload,
	})
}

func (b *Bounce) SetDMTypingIndicatorSettings(userID ID, override bool, enabled bool, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setDMTypingIndicatorSettings(userID, override, enabled)
	})
}

func (b *Bounce) setDMTypingIndicatorSettings(userID ID, override bool, enabled bool) error {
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

	return b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeSetTypingIndicators,
		Data:      payload,
	})
}

func (b *Bounce) SetOpenDM(userID ID, open bool, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setOpenDM(userID, open)
	})
}

func (b *Bounce) setOpenDM(userID ID, open bool) error {
	payload := []byte{}
	if open {
		payload = append(payload, dmOpen)
	} else {
		payload = append(payload, dmClosed)
	}

	return b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeSetOpen,
		Data:      payload,
	})
}

func (b *Bounce) AliasUser(userID ID, alias string, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.aliasUser(userID, alias)
	})
}

func (b *Bounce) aliasUser(userID ID, alias string) error {
	return b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeSetAlias,
		Data:      []byte(strings.TrimSpace(alias)),
	})
}

func (b *Bounce) SetUserNotes(userID ID, notes string, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.setUserNotes(userID, notes)
	})
}

func (b *Bounce) setUserNotes(userID ID, notes string) error {
	return b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeSetNotes,
		Data:      []byte(notes),
	})
}

func (b *Bounce) BlockUser(userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.blockUser(userID)
	})
}

func (b *Bounce) blockUser(userID ID) error {
	if userID == b.currentUserID() {
		return errCannotBlockSelf
	}

	b.cacheBlockedUser(userID)

	err := b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeSetBlocked,
		Data:      []byte{userBlocked},
	})
	if err != nil {
		return err
	}

	b.updateConsensusForGroupsWithUser(userID)

	return nil
}

func (b *Bounce) UnblockUser(userID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.unblockUser(userID)
	})
}

func (b *Bounce) unblockUser(userID ID) error {
	if userID == b.currentUserID() {
		return errCannotBlockSelf
	}

	return b.applyAndBroadcastUpdateDM(&updateDM{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    xor(userID, b.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeSetBlocked,
		Data:      []byte{userNotBlocked},
	})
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
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error applying update DM")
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
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error selecting update DMs to prune")
	}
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
