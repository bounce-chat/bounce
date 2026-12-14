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
	b.markMessagesDelivered(b.database, br.getType(), []ID{br.getID()})
}

func (b *Bounce) markMessagesDelivered(db *gorm.DB, frameType uint16, ids []ID) {
	if len(ids) == 0 {
		return
	}
	var table string
	switch frameType {
	case typeDirectMessage:
		table = "direct_messages"
	case typeGroupMessage:
		table = "group_messages"
	default:
		return
	}
	const batchSize = 500
	for start := 0; start < len(ids); start += batchSize {
		batch := ids[start:min(start+batchSize, len(ids))]
		if err := db.Table(table).Where("id IN ? AND delivered = 0", batch).Update("delivered", true).Error; err != nil {
			log.WithFields(log.Fields{
				"table": table,
				"error": err.Error(),
			}).Fatal("error marking messages delivered")
		}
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

func (b *Bounce) allPeerOwners() map[string]ID {
	owners := map[string]ID{}
	if b.encrypted {
		return owners
	}
	encryptedDeviceCacheMutex.Lock()
	for addr, uid := range encryptedDeviceCache {
		owners[addr] = uid
	}
	encryptedDeviceCacheMutex.Unlock()

	rows, err := b.database.Table("devices").Select("address", "user_id").Rows()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error loading device owners")
	}
	defer rows.Close()

	for rows.Next() {
		var addr string
		var userID ID
		if err := rows.Scan(&addr, &userID); err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error scanning device owner")
		}
		// Verified devices win over encryptedDeviceCache claims (matching peerOwner)
		owners[addr] = userID
	}
	if err := rows.Err(); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error iterating device owners")
	}
	return owners
}

func (b *Bounce) deliveredUsers(frameType uint16, frameIDs []ID) map[ID][]ID {
	delivered := map[ID][]ID{}
	if frameIDs != nil && len(frameIDs) == 0 {
		return delivered
	}
	owners := b.allPeerOwners()

	consume := func(q *gorm.DB) {
		rows, err := q.Rows()
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error looking up delivery records")
		}
		defer rows.Close()

		for rows.Next() {
			var frameID ID
			var destination string
			if err := rows.Scan(&frameID, &destination); err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error scanning delivery record")
			}
			owner, ok := owners[destination]
			if !ok {
				continue
			}
			existing := delivered[frameID]
			dup := false
			for _, u := range existing {
				if u == owner {
					dup = true
					break
				}
			}
			if !dup {
				delivered[frameID] = append(existing, owner)
			}
		}
		if err := rows.Err(); err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error iterating delivery records")
		}
	}

	if frameIDs == nil {
		consume(b.database.Table("delivery_records").Select("frame_id", "destination").Where("frame_type = ?", frameType))
		return delivered
	}
	const batchSize = 500
	for start := 0; start < len(frameIDs); start += batchSize {
		batch := frameIDs[start:min(start+batchSize, len(frameIDs))]
		consume(b.database.Table("delivery_records").Select("frame_id", "destination").Where("frame_type = ? AND frame_id IN ?", frameType, batch))
	}
	return delivered
}

func (b *Bounce) frameIDsWithDeliveryRecords(frameType uint16, frameIDs []ID) map[ID]bool {
	present := make(map[ID]bool, len(frameIDs))
	const batchSize = 500
	for start := 0; start < len(frameIDs); start += batchSize {
		batch := frameIDs[start:min(start+batchSize, len(frameIDs))]
		var found []ID
		if err := b.database.
			Table("delivery_records").
			Distinct("frame_id").
			Where("frame_type = ? AND frame_id IN ?", frameType, batch).
			Pluck("frame_id", &found).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error checking delivery records")
		}
		for _, id := range found {
			present[id] = true
		}
	}
	return present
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
	b.markMessagesDelivered(b.database, frameType, []ID{id})
}

func (b *Bounce) markFramesDelivered(refs []frameReference, destination string) {
	if len(refs) == 0 {
		return
	}

	records := make([]deliveryRecord, 0, len(refs))
	var dmIDs []ID
	var gmIDs []ID
	for _, fr := range refs {
		if fr.FrameID == NilID {
			log.Warn("tracking delivery of broadcastable with nil ID")
		}
		records = append(records, deliveryRecord{
			Destination: destination,
			FrameID:     fr.FrameID,
			FrameType:   fr.Type,
		})
		switch fr.Type {
		case typeDirectMessage:
			dmIDs = append(dmIDs, fr.FrameID)
		case typeGroupMessage:
			gmIDs = append(gmIDs, fr.FrameID)
		}
	}

	err := b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(records, catchUpMetadataBatchSize).Error; err != nil {
			return err
		}
		b.markMessagesDelivered(tx, typeDirectMessage, dmIDs)
		b.markMessagesDelivered(tx, typeGroupMessage, gmIDs)
		return nil
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating delivery records")
	}
}
