package chat

import (
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// deliveryRecordMutex serializes multi-table group delivery-record clears against reference offer
// generation so a peer never observes group messages cleared before the group creation and updates
// they depend on.
var deliveryRecordMutex sync.Mutex

type deliveryRecord struct {
	ID          ID `gorm:"primary_key;"`
	CreatedAt   int64
	Destination string `gorm:"index;uniqueIndex:idx_destination_frame_id_frame_type"`
	FrameID     ID     `gorm:"index;uniqueIndex:idx_destination_frame_id_frame_type;index:idx_delivery_records_frame_id_type,priority:1"`
	FrameType   uint16 `gorm:"index;uniqueIndex:idx_destination_frame_id_frame_type;index:idx_delivery_records_frame_id_type,priority:2"`
}

func (dr *deliveryRecord) BeforeCreate(tx *gorm.DB) error {
	if dr.ID != NilID {
		log.Fatal("cannot create a delivery record with an ID already set")
	}
	dr.ID = NewID()
	dr.CreatedAt = time.Now().Unix()
	return nil
}

func (b *Bounce) markDeliveredTo(br broadcastable, destination string) {
	if br.getID() == NilID {
		log.Warn("tracking delivery of broadcastable with nil ID")
	}

	err := b.database.Clauses(clause.OnConflict{DoNothing: true}).Create(&deliveryRecord{
		Destination: destination,
		FrameID:     br.getID(),
		FrameType:   br.getType(),
	}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating delivery record")
	}
}

func (b *Bounce) isDeliveredTo(br broadcastable, destination string) bool {
	return b.frameIsDeliveredTo(br.getID(), br.getType(), destination)
}

func (b *Bounce) frameIsDeliveredTo(frameID ID, frameType uint16, peer string) bool {
	var count int64
	err := b.database.Model(&deliveryRecord{}).Where("destination = ? AND frame_id = ? AND frame_type = ?", peer, frameID, frameType).Count(&count).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up delivery record")
	}
	return count > 0
}

func (b *Bounce) framesDeliveredTo(refs []frameReference, destination string) map[frameReference]bool {
	delivered := make(map[frameReference]bool, len(refs))
	if len(refs) == 0 {
		return delivered
	}
	byType := map[uint16][]ID{}
	for _, fr := range refs {
		byType[fr.Type] = append(byType[fr.Type], fr.FrameID)
	}
	for frameType, ids := range byType {
		for start := 0; start < len(ids); start += catchUpMetadataBatchSize {
			end := min(start+catchUpMetadataBatchSize, len(ids))
			var found []ID
			if err := b.database.
				Model(&deliveryRecord{}).
				Where("destination = ? AND frame_type = ? AND frame_id IN ?", destination, frameType, ids[start:end]).
				Pluck("frame_id", &found).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up delivery records")
			}
			for _, id := range found {
				delivered[frameReference{FrameID: id, Type: frameType}] = true
			}
		}
	}
	return delivered
}

func (b *Bounce) deliveredUsers(frameType uint16, frameIDs []ID) map[ID][]ID {
	var records []deliveryRecord
	if frameIDs == nil {
		if err := b.database.Where("frame_type = ?", frameType).Find(&records).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error looking up delivery records")
		}
	} else {
		if len(frameIDs) == 0 {
			return map[ID][]ID{}
		}
		const batchSize = 500
		for start := 0; start < len(frameIDs); start += batchSize {
			var batch []deliveryRecord
			if err := b.database.Where("frame_type = ? AND frame_id IN ?", frameType, frameIDs[start:min(start+batchSize, len(frameIDs))]).Find(&batch).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error looking up delivery records")
			}
			records = append(records, batch...)
		}
	}

	owners := map[string]ID{}
	unknown := map[string]bool{}
	delivered := map[ID][]ID{}
	for _, dr := range records {
		owner, known := owners[dr.Destination]
		if !known {
			if unknown[dr.Destination] {
				continue
			}
			var ok bool
			owner, ok = b.peerOwner(dr.Destination)
			if !ok {
				unknown[dr.Destination] = true
				continue
			}
			owners[dr.Destination] = owner
		}
		delivered[dr.FrameID] = append(delivered[dr.FrameID], owner)
	}
	return delivered
}

func (b *Bounce) markFrameDelivered(id ID, frameType uint16, destination string) {
	if id == NilID {
		log.Warn("tracking delivery of broadcastable with nil ID")
	}

	err := b.database.Clauses(clause.OnConflict{DoNothing: true}).Create(&deliveryRecord{
		Destination: destination,
		FrameID:     id,
		FrameType:   frameType,
	}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating delivery record")
	}
}

func (b *Bounce) markFramesDelivered(refs []frameReference, destination string) {
	if len(refs) == 0 {
		return
	}

	records := make([]deliveryRecord, 0, len(refs))
	for _, fr := range refs {
		if fr.FrameID == NilID {
			log.Warn("tracking delivery of broadcastable with nil ID")
		}
		records = append(records, deliveryRecord{
			Destination: destination,
			FrameID:     fr.FrameID,
			FrameType:   fr.Type,
		})
	}

	err := b.database.Transaction(func(tx *gorm.DB) error {
		return tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(records, catchUpMetadataBatchSize).Error
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating delivery records")
	}
}
