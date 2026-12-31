package chat

import (
	"errors"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var readReceiptTargetTypeString = map[uint16]string{
	typeGroupMessage:  TypeGroupMessage,
	typeDirectMessage: TypeDirectMessage,
	typeUpdateGroup:   TypeUpdateGroup,
	typeUpdateDM:      TypeUpdateDM,
	typeGroupCreation: TypeGroupCreation,
	typeUpdateUser:    TypeUpdateUser,
}

var readReceiptTargetTypeInt = map[string]uint16{
	TypeGroupMessage:  typeGroupMessage,
	TypeDirectMessage: typeDirectMessage,
	TypeUpdateGroup:   typeUpdateGroup,
	TypeUpdateDM:      typeUpdateDM,
	TypeGroupCreation: typeGroupCreation,
	TypeUpdateUser:    typeUpdateUser,
}

var errUnknownReadReceiptTargetType = errors.New("unknown target type for read receipt")
var errSeenTargetNotFound = errors.New("item to mark as seen not found")
var errReadReceiptActorNotParticipant = errors.New("read receipt actor is not a participant of the thread the message belongs to")

type readReceipt struct {
	wire.SignedContentFrame `msgpack:",inline" gorm:"embedded"`
	Actor                   ID  `gorm:"uniqueIndex:idx_read_receipt_actor_target"`
	Destination             ID  `msgpack:"-"`
	Scope                   int `msgpack:"-"`
	Private                 bool
	Target                  ID     `gorm:"uniqueIndex:idx_read_receipt_actor_target"`
	TargetType              uint16 `gorm:"uniqueIndex:idx_read_receipt_actor_target"`
	Timestamp               int64
}

func (rr *readReceipt) generateID() ID {
	private := uint16(0)
	if rr.Private {
		private = 1
	}
	return newContentHasher(typeReadReceipt, rr.Nonce).
		id(rr.Actor).
		id(rr.Target).
		uint16(rr.TargetType).
		int64(rr.Timestamp).
		uint16(private).
		id(rr.Signer).
		generate()
}

func (rr *readReceipt) BeforeCreate(tx *gorm.DB) error {
	return beforeCreateSignedContent(rr, "read receipt")
}

func (rr *readReceipt) AfterDelete(tx *gorm.DB) error {
	return afterDeleteFrame(tx, rr.ID, typeReadReceipt, true)
}

func (rr *readReceipt) getScope(_ ID) int      { return rr.Scope }
func (rr *readReceipt) getDestination(_ ID) ID { return rr.Destination }
func (rr *readReceipt) FrameType() uint16      { return typeReadReceipt }
func (rr *readReceipt) getAuthor() ID          { return rr.Actor }
func (rr *readReceipt) getTimestamp() int64    { return rr.Timestamp }

func (b *Bounce) handleReadReceipt(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	b.locks.readReceipt.Lock()
	defer b.locks.readReceipt.Unlock()

	var targetTypeString string
	var targetAuthor ID
	earlySaved := false

	br, created := ingestSignedFrame[readReceipt](b, peer, payload, sig, signedIngestOpts[readReceipt]{
		name:                 "read receipt",
		frameType:            typeReadReceipt,
		revokedTimestampZero: true,
		checkAuthor:          func(rr *readReceipt) ID { return rr.Actor },
		onConflictDoNothing:  true,
		dropOnConflict:       true,
		validate: func(rr *readReceipt) ingestAction {
			var ok bool
			targetTypeString, ok = readReceiptTargetTypeString[rr.TargetType]
			if !ok {
				log.WithError(errUnknownReadReceiptTargetType).Error("error parsing read receipt")
				return ingestDrop
			}
			// Only accept one read receipt per (actor, target, target_type).
			if _, exists := findOne[readReceipt](b.database, "actor = ? AND target = ? AND target_type = ?", rr.Actor, rr.Target, rr.TargetType); exists {
				return ingestAck
			}
			destination, author, scope, err := b.getReadReceiptDestinationAuthorAndScope(rr.Target, targetTypeString, rr.Actor)
			if err == nil {
				if rr.Private {
					scope = scopeSync
				}
				rr.Destination = destination
				rr.Scope = scope
				targetAuthor = author
				return ingestAccept
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				if !hasEarlyFrameCapacity[readReceipt](b.database, "actor", rr.Actor, b.limits.getMaximumEarlyReadReceiptsPerActor(), b.limits.getMaximumEarlyReadReceipts()) {
					log.WithFields(log.Fields{"id": rr.ID, "actor": rr.Actor}).Warn("dropping early read receipt: early read receipt limit reached")
					return ingestDrop
				}
				_, saveErr := saveWithSignature(b.database, rr, sig, rr.ID, true, nil)
				mustDB(saveErr, "database error saving read receipt")
				earlySaved = true
				return ingestAck
			}
			if errors.Is(err, errReadReceiptActorNotParticipant) {
				log.WithFields(log.Fields{"id": rr.ID, "actor": rr.Actor, "target": rr.Target, "peer": peer}).Warn("ignoring read receipt from a user who is not a participant of the message's thread")
				return ingestDrop
			}
			log.WithError(err).Error("error parsing read receipt")
			return ingestDrop
		},
		onSaved: func(rr *readReceipt) {
			if rr.Actor == b.currentUserID() {
				b.markSeenInDatabase(rr.Target, targetTypeString)
				if !catchUp {
					b.emit(MessageSeen{ID: rr.Target})
				}
				b.emit(ClearNotification{ID: rr.Target.String()})
			} else if targetAuthor == b.currentUserID() && rr.Scope != scopeSync && !catchUp {
				b.emit(ReceivedReadReceipt{ReadReceipt: ReadReceipt{
					ID:     rr.ID,
					Actor:  rr.Actor,
					Target: rr.Target,
				}})
			}
		},
	})
	if earlySaved {
		return nil, false
	}
	return br, created
}

func (b *Bounce) rejectMessage(peer ID, messageType uint16, messageID ID) {
	go b.sendAck(peer, messageType, messageID)
	b.discardEarlyReadReceiptsFor(messageID, messageType)
}

func (b *Bounce) discardEarlyReadReceiptsFor(messageID ID, messageType uint16) {
	err := deleteEach[readReceipt](b.database, "target = ? AND target_type = ? AND destination = ?", messageID, messageType, NilID)
	if err != nil {
		log.WithFields(log.Fields{
			"error":      err.Error(),
			"message_id": messageID,
		}).Error("error discarding read receipts that arrived before a rejected message")
	}
}

func (b *Bounce) pruneEarlyReadReceipts() {
	err := deleteEach[readReceipt](b.database, "destination = ? AND saved_at < ?", NilID, time.Now().Add(-b.limits.getUndeliverableAfter()).Unix())
	mustDB(err, "error pruning read receipts whose messages never arrived")
}

func (b *Bounce) processEarlyReadReceipts(messageID ID, messageType uint16, notify bool) (bool, []ReadReceipt) {
	// Find any read receipts for this message that came early, add missing data, and send to the UI
	var rrs []readReceipt
	err := b.database.Where("target = ? AND target_type = ?", messageID, messageType).Find(&rrs).Error
	mustDB(err, "error looking up read receipts")

	rrsToNotify := []ReadReceipt{}
	seen := false
	for _, rr := range rrs {
		targetTypeString, ok := readReceiptTargetTypeString[rr.TargetType]
		if !ok {
			log.WithError(errUnknownReadReceiptTargetType).Error("error parsing read receipt that arrived before message")

			continue
		}
		destination, author, scope, err := b.getReadReceiptDestinationAuthorAndScope(rr.Target, targetTypeString, rr.Actor)
		if err != nil {
			if errors.Is(err, errReadReceiptActorNotParticipant) {
				// The receipt was saved before we had the message, so we could not check the actor then.  Now that
				// we can, it turns out they are not in this thread, so remove it rather than leaving it around forever.
				log.WithFields(log.Fields{
					"id":    rr.ID,
					"actor": rr.Actor,
				}).Warn("deleting early read receipt from a user who is not a participant of the message's thread")
				err = deleteEach[readReceipt](b.database, "id = ?", rr.ID)
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
						"id":    rr.ID,
					}).Error("error deleting early read receipt from non-participant")
				}
				continue
			}
			log.WithFields(log.Fields{
				"error": err.Error(),
				"id":    rr.ID,
			}).Error("error getting read receipt data while processing read receipt that arrived before message")

			continue
		}
		if rr.Private {
			scope = scopeSync
		}
		rr.Destination = destination
		rr.Scope = scope
		// An update never reports not found, only how many rows it touched
		result := b.database.Table("read_receipts").Where("id = ?", rr.ID).Updates(map[string]interface{}{
			"destination": destination,
			"scope":       scope,
		})
		if result.Error != nil {
			log.WithFields(log.Fields{
				"error": result.Error.Error(),
				"id":    rr.ID,
			}).Fatal("database error updating read receipt")
		}
		if result.RowsAffected == 0 {
			log.WithField("id", rr.ID).Error("read receipt not found for update")
			continue
		}

		if rr.Actor == b.currentUserID() {
			b.markSeenInDatabase(rr.Target, targetTypeString)
			seen = true
			if notify {
				b.emit(MessageSeen{ID: rr.Target})
			}
			b.emit(ClearNotification{ID: rr.Target.String()})
		} else if author == b.currentUserID() {
			if rr.Scope != scopeSync {
				exportedRR := ReadReceipt{
					ID:     rr.ID,
					Actor:  rr.Actor,
					Target: rr.Target,
				}
				rrsToNotify = append(rrsToNotify, exportedRR)
				if notify {
					b.emit(ReceivedReadReceipt{ReadReceipt: exportedRR})
				}
			}
		}

		b.broadcast(&rr)
	}

	return seen, rrsToNotify
}

// getReadReceiptDestinationAuthorAndScope resolves where a read receipt for the given message should be sent, who
// wrote that message, and the scope to send it at.  The actor is the user claiming to have read the message, and must
// be a participant of the thread the message belongs to, otherwise errReadReceiptActorNotParticipant is returned.  A
// contact can name any message ID they like in a read receipt, so this is what stops them planting "read by" markers
// in DMs and groups they are not part of.
func (b *Bounce) getReadReceiptDestinationAuthorAndScope(id ID, frameType string, actor ID) (ID, ID, int, error) {
	var defaultSendReadReceipts bool
	err := b.database.Model(&profileSettings{}).Select("default_send_read_receipts").Where("user_id = ?", b.currentUserID()).First(&defaultSendReadReceipts).Error
	mustDB(err, "error selecting profile user default send read receipts")

	switch frameType {
	case TypeGroupMessage:
		// Find the group message
		var gm groupMessage
		err := b.database.Select("destination", "author").First(&gm, "id = ?", id).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return NilID, NilID, scopeSync, err
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
					"id":    id,
				}).Fatal("database error looking up group message")
			}
		}

		// Make sure the actor is actually in the group this message was sent to
		if actor != gm.Author && !b.userIsInGroup(gm.Destination, actor) {
			return NilID, NilID, scopeSync, errReadReceiptActorNotParticipant
		}

		// Find the group
		var g group
		err = b.database.Select("read_receipts_overridden", "read_receipts_enabled").First(&g, "id = ?", gm.Destination).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return NilID, NilID, scopeSync, err
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
					"id":    gm.Destination,
				}).Fatal("database error looking up group")
			}
		}

		if (g.ReadReceiptsOverridden && g.ReadReceiptsEnabled) || (!g.ReadReceiptsOverridden && defaultSendReadReceipts) {
			return gm.Destination, gm.Author, scopeGroup, nil
		} else {
			return gm.Destination, gm.Author, scopeSync, nil
		}
	case TypeDirectMessage:
		// Find the direct message
		var dm directMessage
		err := b.database.Select("xor", "author").First(&dm, "id = ?", id).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithField("id", id).Debug("direct message not found while marking as read")
				return NilID, NilID, scopeSync, err
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
					"id":    id,
				}).Fatal("database error looking up direct message")
			}
		}

		// Make sure the actor is one of the two users in this DM.  For a DM to ourselves the xor is nil, so the
		// only participant is the author.
		if actor != dm.Author && actor != xor(dm.Xor, dm.Author) {
			return NilID, NilID, scopeSync, errReadReceiptActorNotParticipant
		}

		// Find the user
		userID := xor(dm.Xor, b.currentUserID())
		var u user
		err = b.database.Select("read_receipts_overridden", "read_receipts_enabled").First(&u, "id = ?", userID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithField("id", userID).Error("user not found while marking as read")
				return NilID, NilID, scopeSync, err
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
					"id":    userID,
				}).Fatal("database error looking up user")
			}
		}

		if (u.ReadReceiptsOverridden && u.ReadReceiptsEnabled) || (!u.ReadReceiptsOverridden && defaultSendReadReceipts) {
			if userID == b.currentUserID() {
				return userID, dm.Author, scopeSync, nil
			} else {
				return userID, dm.Author, scopeUser, nil
			}
		} else {
			return userID, dm.Author, scopeSync, nil
		}
	case TypeUpdateGroup:
		// Currently not sending these, but could send and display in the future
	case TypeUpdateDM:
		// Currently not sending these, but could send and display in the future
	}

	return NilID, NilID, scopeSync, errUnknownReadReceiptTargetType
}

func (b *Bounce) sendReadReceipt(id ID, frameType string) error {
	b.locks.readReceipt.Lock()
	defer b.locks.readReceipt.Unlock()

	// Create read receipt
	targetTypeInt, ok := readReceiptTargetTypeInt[frameType]
	if !ok {
		return errUnknownReadReceiptTargetType
	}
	var existingRR readReceipt
	err := b.database.Select("id").Where("actor = ? AND target = ? AND target_type = ?", b.currentUserID(), id, targetTypeInt).First(&existingRR).Error
	if err == nil {
		return nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithError(err).Fatal("database error looking up existing read receipt")
	}

	destination, author, scope, err := b.getReadReceiptDestinationAuthorAndScope(id, frameType, b.currentUserID())
	if err != nil {
		if errors.Is(err, errUnknownReadReceiptTargetType) {
			return nil
		}
		return err
	}
	if author == b.currentUserID() {
		return nil
	}

	rr := readReceipt{SignedContentFrame: wire.SignedContentFrame{Signer: b.localDeviceID,
		Nonce: newNonce()}, Actor: b.currentUserID(),
		Destination: destination,
		Scope:       scope,
		Private:     scope == scopeSync,
		Target:      id,
		TargetType:  targetTypeInt,
		Timestamp:   time.Now().Unix(),
	}
	rr.ID = rr.generateID()

	// Sign it
	wirePayload, err := msgpack.Marshal(rr)
	mustDB(err, "error marshalling read receipt")
	sig := b.signFrame(typeReadReceipt, wirePayload)

	// Save to database atomically with signature
	var rowsAffected int64
	err = b.database.Transaction(func(tx *gorm.DB) error {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rr)
		if res.Error != nil {
			return res.Error
		}
		rowsAffected = res.RowsAffected
		if res.RowsAffected > 0 {
			return saveSignature(tx, sig, rr.ID)
		}
		return nil
	})
	mustDB(err, "database error saving read receipt")
	if rowsAffected == 0 {
		return nil
	}

	// Broadcast
	b.background(func() { b.broadcast(&rr) })

	return nil
}

func (b *Bounce) markSeenInDatabase(id ID, frameType string) error {
	tableName := ""
	switch frameType {
	case TypeGroupMessage:
		tableName = "group_messages"
	case TypeDirectMessage:
		tableName = "direct_messages"
	case TypeUpdateGroup:
		tableName = "update_groups"
	case TypeUpdateDM:
		tableName = "update_dms"
	case TypeUpdateUser:
		tableName = "update_users"
	case TypeGroupCreation:
		// Seen tracking is not supported for group creations
		return nil
	default:
		return errUnknownReadReceiptTargetType
	}

	// An update never reports not found, only how many rows it touched
	result := b.database.Table(tableName).Where("id = ?", id).Updates(map[string]interface{}{"seen": true})
	if result.Error != nil {
		log.WithFields(log.Fields{
			"error":      result.Error.Error(),
			"id":         id,
			"frame_type": frameType,
		}).Fatal("database error marking item as seen")
	}
	if result.RowsAffected == 0 {
		log.WithFields(log.Fields{
			"id":         id,
			"frame_type": frameType,
		}).Error("item not found while marking as seen")
		return errSeenTargetNotFound
	}

	return nil
}

func (b *Bounce) MarkAsRead(id ID, frameType string) {
	b.enqueueAction(func() {
		b.markAsRead(id, frameType)
	})
}

func (b *Bounce) markAsRead(id ID, frameType string) {
	b.emit(ClearNotification{ID: id.String()})

	err := b.markSeenInDatabase(id, frameType)
	if err != nil {
		log.WithFields(log.Fields{
			"id":         id,
			"frame_type": frameType,
			"error":      err.Error(),
		}).Error("error marking frame as read in database")
		return
	}

	err = b.sendReadReceipt(id, frameType)
	if err != nil {
		log.WithFields(log.Fields{
			"id":         id,
			"frame_type": frameType,
			"error":      err.Error(),
		}).Error("error sending read receipt for frame")
	}
}

func (b *Bounce) MarkAllGroupMessagesAsRead(groupID ID) {
	b.enqueueAction(func() {
		b.markAllGroupMessagesAsRead(groupID)
	})
}

func (b *Bounce) markAllGroupMessagesAsRead(groupID ID) {
	var gms []groupMessage
	err := b.database.Select("id").Where("destination = ? AND seen = ?", groupID, false).Find(&gms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error selecting unseen group messages")
	}
	if len(gms) == 0 {
		return
	}

	err = b.database.Table("group_messages").Where("destination = ? AND seen = ?", groupID, false).Updates(map[string]interface{}{"seen": true}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error marking all group messages as seen")
	}

	b.background(func() {
		for _, gm := range gms {
			err = b.sendReadReceipt(gm.ID, TypeGroupMessage)
			if err != nil {
				log.WithFields(log.Fields{
					"id":         gm.ID,
					"frame_type": TypeGroupMessage,
					"error":      err.Error(),
				}).Error("error sending read receipt")
			}
		}
	})
}

func (b *Bounce) MarkAllDirectMessagesAsRead(userID ID) {
	b.enqueueAction(func() {
		b.markAllDirectMessagesAsRead(userID)
	})
}

func (b *Bounce) markAllDirectMessagesAsRead(userID ID) {
	var dms []directMessage
	err := b.database.Select("id").Where("xor = ? AND seen = ?", xor(userID, b.currentUserID()), false).Find(&dms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": userID,
			"error":   err.Error(),
		}).Fatal("database error selecting unseen direct messages")
	}
	if len(dms) == 0 {
		return
	}

	err = b.database.Table("direct_messages").Where("xor = ? AND seen = ?", xor(userID, b.currentUserID()), false).Updates(map[string]interface{}{"seen": true}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": userID,
			"error":   err.Error(),
		}).Fatal("database error marking all direct messages as seen")
	}

	b.background(func() {
		for _, dm := range dms {
			err = b.sendReadReceipt(dm.ID, TypeDirectMessage)
			if err != nil {
				log.WithFields(log.Fields{
					"id":         dm.ID,
					"frame_type": TypeDirectMessage,
					"error":      err.Error(),
				}).Error("error sending read receipt")
			}
		}
	})
}
