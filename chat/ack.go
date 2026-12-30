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

func (b *Bounce) handleAck(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	return b.handleAckWithClearGen(peer, payload, b.locks.deliveryClearGen.Load())
}

func (b *Bounce) handleAckWithClearGen(peer ID, payload []byte, clearGen uint64) (broadcastable, bool) {
	var a ack
	err := unmarshalMsgpack(payload, &a)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling ack")
		return nil, false
	}

	maxPerOffer := b.limits.getMaximumReferencesPerOffer()
	if len(a.References) > maxPerOffer {
		log.WithFields(log.Fields{
			"peer":       peer,
			"references": len(a.References),
		}).Warn("ack names more references than allowed at once, ignoring the rest")
		a.References = a.References[:maxPerOffer]
	}

	ackedRegularFrame := false
	candidates := make([]frameReference, 0, len(a.References))
	var encryptedOriginals []frameReference
	var encryptedCopyIDs []ID
	for _, fr := range a.References {
		// Reference offer acks only complete offers we actually have in flight for this peer
		if fr.Type == typeReferenceOffer {
			b.ackPendingReferenceOffer(peer, fr.FrameID)
			continue
		}

		// An encrypted device acks the copy we sealed for it by the random ID we gave that copy; map it back to the
		// frame it was so delivery is tracked against the real frame
		if fr.Type == typeEncryptedFrame && !b.encrypted {
			if original, ok := b.sealedCopyReference(fr.FrameID, peer); ok {
				encryptedOriginals = append(encryptedOriginals, original)
			}
			encryptedCopyIDs = append(encryptedCopyIDs, fr.FrameID)
			continue
		}

		candidates = append(candidates, fr)
	}

	if len(encryptedOriginals) > 0 {
		b.markFramesDeliveredIfGen(encryptedOriginals, peer, clearGen)
		b.handleAckSideEffects(encryptedOriginals, peer)
	}
	for _, copyID := range encryptedCopyIDs {
		b.noteEncryptedUploadAck(peer, copyID)
	}

	if len(candidates) > 0 {
		existing := b.existingAckedFrames(candidates)
		if len(existing) > 0 {
			b.markFramesDeliveredIfGen(existing, peer, clearGen)
			ackedRegularFrame = true

			if !b.encrypted {
				b.handleAckSideEffects(existing, peer)
			}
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

// existingAckedFrames filters refs to those that exist in our database, deduplicated by (Type, FrameID).
// On an encrypted device frames live in encrypted_frames keyed by the ID of the stored copy, apart from
// encrypted chunk offers which have their own table.
func (b *Bounce) existingAckedFrames(refs []frameReference) []frameReference {
	type refKey struct {
		frameType uint16
		id        ID
	}

	idsByTable := map[string][]ID{}
	tableForType := map[uint16]string{}
	seen := make(map[refKey]struct{}, len(refs))
	ordered := make([]frameReference, 0, len(refs))

	for _, fr := range refs {
		if fr.FrameID == NilID {
			continue
		}
		key := refKey{frameType: fr.Type, id: fr.FrameID}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		table, ok := tableForType[fr.Type]
		if !ok {
			if b.encrypted {
				if fr.Type == typeEncryptedChunkOffer {
					table = "encrypted_chunk_offers"
				} else {
					table = "encrypted_frames"
				}
				ok = true
			} else {
				table, ok = typeTable[fr.Type]
				if !ok {
					table, ok = ackedOnlyTypeTable[fr.Type]
				}
			}
			if !ok {
				continue
			}
			tableForType[fr.Type] = table
		}

		idsByTable[table] = append(idsByTable[table], fr.FrameID)
		ordered = append(ordered, fr)
	}

	foundByTable := make(map[string]map[ID]struct{}, len(idsByTable))
	for table, ids := range idsByTable {
		foundSet := make(map[ID]struct{}, len(ids))
		for start := 0; start < len(ids); start += catchUpMetadataBatchSize {
			end := min(start+catchUpMetadataBatchSize, len(ids))
			var found []ID
			if err := b.database.Table(table).Where("id IN ?", ids[start:end]).Pluck("id", &found).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
					"table": table,
				}).Fatal("database error checking if acked frames exist")
			}
			for _, id := range found {
				foundSet[id] = struct{}{}
			}
		}
		foundByTable[table] = foundSet
	}

	existing := make([]frameReference, 0, len(ordered))
	for _, fr := range ordered {
		table := tableForType[fr.Type]
		if _, ok := foundByTable[table][fr.FrameID]; ok {
			existing = append(existing, fr)
		} else {
			log.WithFields(log.Fields{
				"id":   fr.FrameID,
				"type": fr.Type,
			}).Debug("ignoring ack for a frame we do not have")
		}
	}
	return existing
}

func (b *Bounce) handleAckSideEffects(refs []frameReference, peer ID) {
	if len(refs) == 0 {
		return
	}

	owner, ownerKnown := b.peerOwner(peer)
	warnedUnknown := false
	triggeredReferences := false
	var deliveredEvents []Event
	var updateGroupIDs []ID

	for _, fr := range refs {
		switch fr.Type {
		case typeDirectMessage:
			if ownerKnown {
				deliveredEvents = append(deliveredEvents, MessageDelivered{MessageID: fr.FrameID, UserID: owner})
			} else if !warnedUnknown {
				warnedUnknown = true
				log.WithFields(log.Fields{
					"peer": peer,
				}).Warn("direct message acked by unknown peer")
			}
		case typeGroupMessage:
			if ownerKnown {
				deliveredEvents = append(deliveredEvents, MessageDelivered{MessageID: fr.FrameID, UserID: owner})
			} else if !warnedUnknown {
				warnedUnknown = true
				log.WithFields(log.Fields{
					"peer": peer,
				}).Warn("group message acked by unknown peer")
			}
		case typeAddUser:
			if !triggeredReferences {
				triggeredReferences = true
				b.scheduleSendReferences(peer)
			}
		case typeUpdateGroup:
			updateGroupIDs = append(updateGroupIDs, fr.FrameID)
		}
	}

	if len(deliveredEvents) > 0 {
		b.emit(deliveredEvents...)
	}

	for start := 0; start < len(updateGroupIDs); start += catchUpMetadataBatchSize {
		end := min(start+catchUpMetadataBatchSize, len(updateGroupIDs))
		var customScoped []updateGroup
		if err := b.database.Where("id IN ? AND custom_scope != ?", updateGroupIDs[start:end], NilID).Find(&customScoped).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error querying for custom-scoped update groups")
		}
		if len(customScoped) == 0 {
			continue
		}
		// Serialize custom-scope cleanup against writeGroupConsensus / rescopeIfReAddedToGroup
		// so a concurrent re-invite clearing CustomScope and deleting the customScope row cannot
		// cause us to delete a now-active group update.
		b.consensusStore.Lock()
		for i := range customScoped {
			var ug updateGroup
			if err := b.database.First(&ug, "id = ?", customScoped[i].ID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				b.consensusStore.Unlock()
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error re-checking custom-scoped update group")
			}
			if ug.CustomScope == NilID {
				continue
			}
			var cs customScope
			err := b.database.First(&cs, "id = ?", ug.CustomScope).Error
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					log.WithFields(log.Fields{
						"id":   ug.ID,
						"peer": peer,
					}).Debug("update group missing custom scope")
					if err = b.database.Delete(&ug).Error; err != nil {
						b.consensusStore.Unlock()
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Fatal("database error deleting update group")
					}
					continue
				}
				b.consensusStore.Unlock()
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error querying for custom scope")
			}

			allDelivered := true
			for _, devID := range cs.deviceIDs() {
				if b.devicePool.isRevoked(devID) {
					continue
				}
				if !b.isDeliveredTo(&ug, devID) {
					allDelivered = false
				}
			}

			if allDelivered {
				if err = b.database.Delete(&ug).Error; err != nil {
					b.consensusStore.Unlock()
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error deleting update group")
				}
			}
		}
		b.consensusStore.Unlock()
	}
}

// sendAck tells a peer that we have a frame, or have no use for it, so that the peer stops offering it.
//
// An encrypted device is the exception.  It knows three things by the IDs we know them by: its reference offers, the
// copies it holds and its offers of the chunks it holds.  Every other frame reaches us from it sealed inside a copy,
// and is acked by the ID of that copy where the copy is opened (see applyCatchUp and handleEncryptedReceive).  The ID
// and type of the frame inside are what an encrypted device must not learn, so a handler that acks a frame it was
// handed has nothing to say when it was an encrypted device that handed it over.
func (b *Bounce) sendAck(peer ID, frameType uint16, frameID ID) {
	if !b.encrypted && frameType != typeReferenceOffer && frameType != typeEncryptedFrame && frameType != typeEncryptedChunkOffer {
		if b.isEncryptedDevice(peer) {
			return
		}
	}

	b.sendDirect(peer, &ack{
		References: []frameReference{frameReference{Type: frameType, FrameID: frameID}},
	})
}
