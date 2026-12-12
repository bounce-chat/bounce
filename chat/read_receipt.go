package chat

import (
	"errors"
	"sync"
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

var (
	maximumEarlyReadReceiptsPerActor = 200
	maximumEarlyReadReceipts         = 2000
)

var readReceiptMutex sync.Mutex

type readReceipt struct {
	SignedFrame
	ID          ID `gorm:"primary_key;"`
	Nonce       nonce
	Actor       ID  `gorm:"uniqueIndex:idx_read_receipt_actor_target"`
	Destination ID  `msgpack:"-"`
	Scope       int `msgpack:"-"`
	Private     bool
	Target      ID     `gorm:"uniqueIndex:idx_read_receipt_actor_target"`
	TargetType  uint16 `gorm:"uniqueIndex:idx_read_receipt_actor_target"`
	Timestamp   int64
	SavedAt     int64 `msgpack:"-"`
}

func (rr *readReceipt) getNonce() nonce {
	return rr.Nonce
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
		bytes([]byte(rr.Signer)).
		generate()
}

func (rr *readReceipt) BeforeCreate(tx *gorm.DB) error {
	if rr.Signer == "" || !idMatchesContent(rr) {
		return errors.New("read receipt ID is not generated from its content")
	}
	rr.SavedAt = time.Now().Unix()

	return nil
}

func (rr *readReceipt) AfterDelete(tx *gorm.DB) error {
	if rr.ID == NilID {
		return nil
	}
	return tx.Where("frame_id = ? AND frame_type = ?", rr.ID, typeReadReceipt).Delete(&deliveryRecord{}).Error
}

func (rr *readReceipt) getID() ID {
	return rr.ID
}

func (rr *readReceipt) getScope(myID ID) int {
	return rr.Scope
}

func (rr *readReceipt) getDestination(myID ID) ID {
	return rr.Destination
}

func (rr *readReceipt) getType() uint16 {
	return typeReadReceipt
}

func (rr *readReceipt) getPayload() []byte {
	bytes, err := msgpack.Marshal(signedContainer{
		Payload:   rr.OriginalPayload,
		Signature: rr.Signature,
		Signer:    rr.Signer,
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling read receipt's signed container")
	}

	return bytes
}

func (rr *readReceipt) getAuthor() ID {
	return rr.Actor
}

func (rr *readReceipt) getTimestamp() int64 {
	return rr.Timestamp
}

func (rr *readReceipt) getSavedAt() int64 {
	return rr.SavedAt
}

func (b *Bounce) handleReadReceipt(peer string, payload []byte, catchUp bool) (broadcastable, bool) {
	readReceiptMutex.Lock()
	defer readReceiptMutex.Unlock()

	// Unpack the signed container
	sc, err := b.unpackSignedContainer(typeReadReceipt, payload)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unpacking signed container for read receipt")
		return nil, false
	}
	var rr readReceipt
	err = unmarshalMsgpack(sc.Payload, &rr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling read receipt")
		return nil, false
	}
	rr.OriginalPayload = sc.Payload
	rr.Signature = sc.Signature
	rr.Signer = sc.Signer

	// Make sure the signing device has not been revoked
	var signerDevice device
	err = b.database.Select("revoked_at").Where("address = ?", rr.Signer).First(&signerDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"address": rr.Signer,
			}).Error("signer device not found for read receipt")
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"address": rr.Signer,
				"error":   err.Error(),
			}).Fatal("database error looking up signing device")
		}
	}
	if b.rejectRevokedSigner(peer, signerDevice, 0) {
		log.WithFields(log.Fields{
			"id":     rr.ID,
			"signer": rr.Signer,
		}).Warn("ignoring read receipt signed by revoked device")
		if peer != "" && peer != b.network.Address() {
			go b.sendAck(peer, typeReadReceipt, rr.ID)
		}
		return nil, false
	}

	// Make sure the ID is generated from the content
	if !idMatchesContent(&rr) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         rr.getID(),
			"content_id": rr.generateID(),
		}).Error("rejecting read receipt with an ID not generated from its content")
		return nil, false
	}

	// Make sure that the user that created this signed container is the actor
	if !b.signedByUser(sc, rr.Actor) {
		log.WithFields(log.Fields{
			"peer":           peer,
			"actor":          rr.Actor,
			"signing_device": sc.Signer,
		}).Warn("ignoring read receipt that was not signed by the supposed actor")
		return nil, false
	}

	// Ignore anything from a blocked user
	if blockedUser(rr.getAuthor()) {
		log.WithFields(log.Fields{
			"id":     rr.ID,
			"author": rr.getAuthor(),
		}).Warn("ignoring read receipt from blocked user")

		if peerDev, ok := b.getDeviceFromAddress(peer); ok {
			if !blockedUser(peerDev.UserID) {
				go b.sendAck(peer, typeReadReceipt, rr.ID)
			}
		}
		return nil, false
	}

	// Check if it already exists in the database
	var existingRR readReceipt
	err = b.database.Where("id = ?", rr.ID).First(&existingRR).Error
	if err == nil {
		return &existingRR, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up read receipt")
	}

	// Assign the scope based on if read receipts are enabled
	targetTypeString, ok := readReceiptTargetTypeString[rr.TargetType]
	if !ok {
		log.WithFields(log.Fields{
			"error": errUnknownReadReceiptTargetType.Error(),
		}).Error("error parsing read receipt")
		return nil, false
	}

	// Only accept one read receipt per (actor, target, target_type).
	var existingForTarget readReceipt
	err = b.database.Select("id").Where("actor = ? AND target = ? AND target_type = ?", rr.Actor, rr.Target, rr.TargetType).First(&existingForTarget).Error
	if err == nil {
		log.WithFields(log.Fields{
			"id":          rr.ID,
			"existing_id": existingForTarget.ID,
			"actor":       rr.Actor,
			"target":      rr.Target,
		}).Debug("ignoring duplicate read receipt for actor and target")
		go b.sendAck(peer, typeReadReceipt, rr.ID)
		return nil, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up existing read receipt for target")
	}

	destination, author, scope, err := b.getReadReceiptDestinationAuthorAndScope(rr.Target, targetTypeString, rr.Actor)
	if err == nil {
		if rr.Private {
			scope = scopeSync
		}
		rr.Destination = destination
		rr.Scope = scope

		// Save to database
		result := b.database.Clauses(clause.OnConflict{DoNothing: true}).Create(&rr)
		if result.Error != nil {
			log.WithFields(log.Fields{
				"error": result.Error.Error(),
			}).Fatal("database error saving read receipt")
		}
		if result.RowsAffected == 0 {
			go b.sendAck(peer, typeReadReceipt, rr.ID)
			return nil, false
		}

		// Update the database and UI
		if rr.Actor == b.currentUserID() {
			b.markSeenInDatabase(rr.Target, targetTypeString)
			if !catchUp {
				b.emit(MessageSeen{ID: rr.Target})
			}
			b.emit(ClearNotification{ID: rr.Target.String()})
		} else if author == b.currentUserID() {
			if rr.Scope != scopeSync && !catchUp {
				b.emit(ReceivedReadReceipt{ReadReceipt: ReadReceipt{
					ID:     rr.ID,
					Actor:  rr.Actor,
					Target: rr.Target,
				}})
			}
		}

		return &rr, true
	} else if errors.Is(err, gorm.ErrRecordNotFound) {
		// Cap unresolved early read receipts so a peer cannot fill the table with receipts for nonexistent targets.
		// Over-cap receipts are dropped without acking so honest out-of-order receipts can be re-offered once the
		// message arrives.
		var actorEarlyCount int64
		err = b.database.Model(&readReceipt{}).
			Where("destination = ? AND actor = ?", NilID, rr.Actor).
			Count(&actorEarlyCount).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error counting early read receipts for actor")
		}
		if actorEarlyCount >= int64(maximumEarlyReadReceiptsPerActor) {
			log.WithFields(log.Fields{
				"id":    rr.ID,
				"actor": rr.Actor,
				"count": actorEarlyCount,
			}).Warn("dropping early read receipt: actor early read receipt limit reached")
			return nil, false
		}

		var totalEarlyCount int64
		err = b.database.Model(&readReceipt{}).
			Where("destination = ?", NilID).
			Count(&totalEarlyCount).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error counting early read receipts")
		}
		if totalEarlyCount >= int64(maximumEarlyReadReceipts) {
			log.WithFields(log.Fields{
				"id":    rr.ID,
				"actor": rr.Actor,
				"count": totalEarlyCount,
			}).Warn("dropping early read receipt: global early read receipt limit reached")
			return nil, false
		}

		// A read receipt may have arrived before the message, just save it and ack but don't broadcast,
		// additional details will be saved on this read receipt when the message arrives
		result := b.database.Clauses(clause.OnConflict{DoNothing: true}).Create(&rr)
		if result.Error != nil {
			log.WithFields(log.Fields{
				"error": result.Error.Error(),
			}).Fatal("database error saving read receipt")
		}
		go b.sendAck(peer, typeReadReceipt, rr.ID)

		return nil, false
	} else if errors.Is(err, errReadReceiptActorNotParticipant) {
		log.WithFields(log.Fields{
			"id":     rr.ID,
			"actor":  rr.Actor,
			"target": rr.Target,
			"peer":   peer,
		}).Warn("ignoring read receipt from a user who is not a participant of the message's thread")
		return nil, false
	} else {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error parsing read receipt")
		return nil, false
	}
}

func (b *Bounce) rejectMessage(peer string, messageType uint16, messageID ID) {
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
	err := deleteEach[readReceipt](b.database, "destination = ? AND saved_at < ?", NilID, time.Now().Add(-undeliverableAfter).Unix())
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error pruning read receipts whose messages never arrived")
	}
}

func (b *Bounce) processEarlyReadReceipts(messageID ID, messageType uint16, notify bool) (bool, []ReadReceipt) {
	// Find any read receipts for this message that came early, add missing data, and send to the UI
	var rrs []readReceipt
	err := b.database.Where("target = ? AND target_type = ?", messageID, messageType).Find(&rrs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error looking up read receipts")
	}

	rrsToNotify := []ReadReceipt{}
	seen := false
	for _, rr := range rrs {
		targetTypeString, ok := readReceiptTargetTypeString[rr.TargetType]
		if !ok {
			log.WithFields(log.Fields{
				"error": errUnknownReadReceiptTargetType.Error(),
			}).Error("error parsing read receipt that arrived before message")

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
			log.WithFields(log.Fields{
				"id": rr.ID,
			}).Error("read receipt not found for update")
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
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting profile user default send read receipts")
	}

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
				log.WithFields(log.Fields{
					"id": id,
				}).Debug("direct message not found while marking as read")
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
				log.WithFields(log.Fields{
					"id": userID,
				}).Error("user not found while marking as read")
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
	readReceiptMutex.Lock()
	defer readReceiptMutex.Unlock()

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
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up existing read receipt")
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

	rr := readReceipt{
		SignedFrame: SignedFrame{Signer: b.network.Address()},
		Nonce:       newNonce(),
		Actor:       b.currentUserID(),
		Destination: destination,
		Scope:       scope,
		Private:     scope == scopeSync,
		Target:      id,
		TargetType:  targetTypeInt,
		Timestamp:   time.Now().Unix(),
	}
	rr.ID = rr.generateID()

	// Sign it
	rr.OriginalPayload, err = msgpack.Marshal(rr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling read receipt")
	}
	sc := b.createSignedContainer(typeReadReceipt, rr.OriginalPayload)
	rr.Signature = sc.Signature
	rr.Signer = sc.Signer

	// Save to database
	result := b.database.Clauses(clause.OnConflict{DoNothing: true}).Create(&rr)
	if result.Error != nil {
		log.WithFields(log.Fields{
			"error": result.Error.Error(),
		}).Fatal("database error saving read receipt")
	}
	if result.RowsAffected == 0 {
		return nil
	}

	// Broadcast
	go b.broadcast(&rr)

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

	go func() {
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
	}()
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

	go func() {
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
	}()
}

// groupReadReceiptsByTarget indexes read receipts by target message ID while ensuring at most one entry per
// (target, actor) pair reaches callers even if older rows existed prior to deduplication.
func groupReadReceiptsByTarget(rrs []readReceipt) map[ID][]ReadReceipt {
	rrMap := map[ID][]ReadReceipt{}
	seen := map[ID]map[ID]struct{}{}
	for _, rr := range rrs {
		actors, ok := seen[rr.Target]
		if !ok {
			actors = map[ID]struct{}{}
			seen[rr.Target] = actors
		}
		if _, dup := actors[rr.Actor]; dup {
			continue
		}
		actors[rr.Actor] = struct{}{}
		rrMap[rr.Target] = append(
			rrMap[rr.Target],
			ReadReceipt{
				ID:     rr.ID,
				Actor:  rr.Actor,
				Target: rr.Target,
			},
		)
	}
	return rrMap
}
