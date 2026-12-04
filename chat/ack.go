package chat

import (
	"errors"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// An ack is a frame that contains any number of frame references.  Acks indicate that a peer has received
// a frame, and are sent in response to most frames as well as to indicate that frames offered during a
// reference offer have already been delivered to a device.
type ack struct {
	References []frameReference
}

func (a *ack) getType() uint16 {
	return typeAck
}

func (a *ack) getPayload() []byte {
	bytes, err := msgpack.Marshal(a)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal ack")
	}
	return bytes
}

func (b *Bounce) handleAck(peer string, payload []byte, _ bool) (broadcastable, bool) {
	var a ack
	err := unmarshalMsgpack(payload, &a)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling ack")
		return nil, false
	}

	if len(a.References) > maximumReferencesPerOffer {
		log.WithFields(log.Fields{
			"peer":       peer,
			"references": len(a.References),
		}).Warn("ack names more references than allowed at once, ignoring the rest")
		a.References = a.References[:maximumReferencesPerOffer]
	}

	ackedRegularFrame := false
	for _, fr := range a.References {
		// Reference offer acks only complete offers we actually have in flight for this peer
		if fr.Type == typeReferenceOffer {
			b.ackPendingReferenceOffer(peer, fr.FrameID)
			continue
		}

		// An encrypted device acks the copy we sealed for it by the random ID we gave that copy; map it back to the
		// frame it was so delivery is tracked against the real frame
		if fr.Type == typeEncryptedFrame && !b.encrypted {
			if original, ok := sealedCopyReference(fr.FrameID, peer); ok {
				b.markFrameDelivered(original.FrameID, original.Type, peer)
				b.handleAckSideEffects(original, peer)
			}
			b.noteEncryptedUploadAck(peer, fr.FrameID)
			continue
		}

		// Make sure we have the frame before creating a delivery record
		if !b.ackedFrameExists(fr.FrameID, fr.Type) {
			log.WithFields(log.Fields{
				"id":   fr.FrameID,
				"type": fr.Type,
				"peer": peer,
			}).Debug("ignoring ack for a frame we do not have")
			continue
		}

		// All other delivery records are stored in the main database
		b.markFrameDelivered(fr.FrameID, fr.Type, peer)
		ackedRegularFrame = true

		// Handle side effects for some types
		if !b.encrypted {
			b.handleAckSideEffects(fr, peer)
		}
	}

	if ackedRegularFrame && !b.encrypted {
		b.checkSyncOutboundAfterAck(peer)
	}

	return nil, false
}

// Frames that are delivery tracked through acks but are not part of the reference flow, so they have no entry
// in typeTable, along with the table they are stored in
var ackedOnlyTypeTable = map[uint16]string{
	typeEncryptedClearBefore: "encrypted_clear_befores",
}

// ackedFrameExists reports whether we hold a frame with this ID and type.   On an encrypted device frames live
// in encrypted_frames keyed by the ID of the stored copy, apart from encrypted chunk offers which have their own table.
func (b *Bounce) ackedFrameExists(id ID, frameType uint16) bool {
	if id == NilID {
		return false
	}

	var count int64
	var err error
	if b.encrypted {
		if frameType == typeEncryptedChunkOffer {
			err = b.database.Model(&encryptedChunkOffer{}).Where("id = ?", id).Count(&count).Error
		} else {
			err = b.database.Model(&encryptedFrame{}).Where("id = ?", id).Count(&count).Error
		}
	} else {
		table, ok := typeTable[frameType]
		if !ok {
			table, ok = ackedOnlyTypeTable[frameType]
		}
		if !ok {
			return false
		}
		err = b.database.Table(table).Where("id = ?", id).Count(&count).Error
	}
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
			"id":    id,
			"type":  frameType,
		}).Fatal("database error checking if an acked frame exists")
	}

	return count > 0
}

func (b *Bounce) handleAckSideEffects(fr frameReference, peer string) {
	switch fr.Type {
	case typeDirectMessage:
		if owner, ok := b.peerOwner(peer); ok {
			b.emit(MessageDeliveredEvent{MessageID: fr.FrameID, UserID: owner})
		} else {
			log.WithFields(log.Fields{
				"peer": peer,
			}).Warn("direct message acked by unknown peer")
		}
		// If we're waiting to check if this message becomes undeliverable, we can stop that now
		dmDeliveryNotificationMutex.Lock()
		notifier, ok := dmDeliveryNotifications[fr.FrameID]
		if ok {
			delete(dmDeliveryNotifications, fr.FrameID)
			notifier <- true
		}
		dmDeliveryNotificationMutex.Unlock()
	case typeGroupMessage:
		if owner, ok := b.peerOwner(peer); ok {
			b.emit(MessageDeliveredEvent{MessageID: fr.FrameID, UserID: owner})
		} else {
			log.WithFields(log.Fields{
				"peer": peer,
			}).Warn("group message acked by unknown peer")
		}

		// If we're waiting to check if this message becomes undeliverable, we can stop that now
		gmDeliveryNotificationMutex.Lock()
		notifier, ok := gmDeliveryNotifications[fr.FrameID]
		if ok {
			delete(gmDeliveryNotifications, fr.FrameID)
			notifier <- true
		}
		gmDeliveryNotificationMutex.Unlock()
	case typeAddUser:
		go b.sendReferences(peer)
	case typeUpdateGroup:
		var ug updateGroup
		err := b.database.First(&ug, "id = ?", fr.FrameID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"id":   fr.FrameID,
					"peer": peer,
				}).Warn("unknown update group acked")
				return
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error querying for update group")
			}
		}

		if ug.CustomScope != NilID {
			var cs customScope
			err = b.database.First(&cs, "id = ?", ug.CustomScope).Error
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					log.WithFields(log.Fields{
						"id":   ug.ID,
						"peer": peer,
					}).Debug("update group missing custom scope")
					err = b.database.Delete(&ug).Error
					if err != nil {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Fatal("database error deleting update group")
					}
					return
				} else {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error querying for custom scope")
				}
			}

			allDelivered := true
			for _, addr := range cs.addresses() {
				if b.devicePool.isRevoked(addr) {
					continue
				}
				if !b.isDeliveredTo(&ug, addr) {
					allDelivered = false
				}
			}

			if allDelivered {
				err = b.database.Delete(&ug).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error deleting update group")
				}
			}
		}
	}
}

// sendAck tells a peer that we have a frame, or have no use for it, so that the peer stops offering it.
//
// An encrypted device is the exception.  It knows three things by the IDs we know them by: its reference offers, the
// copies it holds and its offers of the chunks it holds.  Every other frame reaches us from it sealed inside a copy,
// and is acked by the ID of that copy where the copy is opened (see applyCatchUp and handleEncryptedReceive).  The ID
// and type of the frame inside are what an encrypted device must not learn, so a handler that acks a frame it was
// handed has nothing to say when it was an encrypted device that handed it over.
func (b *Bounce) sendAck(peer string, frameType uint16, frameID ID) {
	if !b.encrypted && frameType != typeReferenceOffer && frameType != typeEncryptedFrame && frameType != typeEncryptedChunkOffer {
		encryptedDeviceCacheMutex.Lock()
		_, encryptedPeer := encryptedDeviceCache[peer]
		encryptedDeviceCacheMutex.Unlock()
		if encryptedPeer {
			return
		}
	}

	b.sendDirect(peer, &ack{
		References: []frameReference{frameReference{Type: frameType, FrameID: frameID}},
	})
}
