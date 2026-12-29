package chat

import (
	"bytes"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type customScope struct {
	ID        ID `gorm:"primary_key;"`
	CreatedAt int64
	Devices   string `gorm:"not null"` // comma-separated device IDs; not foreign-keyed in case devices are deleted
}

// departedGroup records the signed departure or deletion update(s) for a group we left, rejected,
// were removed from, or saw deleted. Unlike custom-scoped rows (which are deleted once delivered or
// expired), this tombstone persists so replaying pre-departure frames cannot resurrect the group,
// while genuine re-invites (with a later timestamp) or consensus self-heals still clear it cleanly.
type departedGroup struct {
	GroupID            ID `gorm:"primary_key;"`
	DepartureTimestamp int64
	DepartureType      uint16
	Frames             []byte `gorm:"not null"` // msgpack-encoded [][]byte of signed updateGroup payloads
	SavedAt            int64
}

func (cs *customScope) BeforeCreate(tx *gorm.DB) error {
	cs.CreatedAt = time.Now().Unix()
	if cs.ID == NilID {
		return errors.New("custom scope must have an ID assigned before creation")
	}
	return nil
}

func (cs *customScope) deviceIDs() []ID {
	if len(cs.Devices) == 0 {
		log.WithFields(log.Fields{
			"id": cs.ID,
		}).Error("custom scope has no devices")
		return []ID{}
	}

	ids, err := parseIDList(cs.Devices)
	if err != nil {
		log.WithFields(log.Fields{
			"id":    cs.ID,
			"error": err.Error(),
		}).Error("skipping invalid IDs in custom scope")
	}
	return ids
}

func (b *Bounce) createCustomScopeFromGroup(groupID ID) error {
	var gc groupCreation
	err := b.database.Where("id = ?", groupID).First(&gc).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"group_id": groupID,
			}).Error("cannot create custom scope for unknown group")
			return err
		} else {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    err.Error(),
			}).Fatal("database error looking up group")
		}
	}

	deviceStrings := []string{}
	users := b.getUsersInGroupWithInvitesScope(&gc)
	for _, u := range users {
		for _, dev := range u.Devices {
			if dev.ID == b.localDeviceID {
				continue
			}
			deviceStrings = append(deviceStrings, dev.ID.String())
		}

		for _, encID := range u.encryptedDeviceIDs() {
			deviceStrings = append(deviceStrings, encID.String())
		}
	}

	cs := &customScope{
		ID:      groupID,
		Devices: strings.Join(deviceStrings, ","),
	}

	err = b.database.Clauses(clause.OnConflict{DoNothing: true}).Create(cs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating custom scope")
	}

	return nil
}

func (b *Bounce) createCustomScopeForSync() ID {
	syncIDs := b.getSyncScope(nil, false)
	deviceStrings := make([]string, 0, len(syncIDs))
	for _, id := range syncIDs {
		deviceStrings = append(deviceStrings, id.String())
	}

	cs := &customScope{
		ID:      NewID(),
		Devices: strings.Join(deviceStrings, ","),
	}

	err := b.database.Create(cs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating custom scope")
	}

	return cs.ID
}

// saveDepartedGroup persists a durable tombstone carrying the signed departure/deletion update
// (and any supporting membership/admin updates needed to validate its actor on replay).
func (b *Bounce) saveDepartedGroup(groupID ID, departureUG updateGroup, supportingIDs []ID) {
	idSet := map[ID]bool{departureUG.ID: true}
	ids := []ID{departureUG.ID}
	for _, id := range supportingIDs {
		if id != NilID && !idSet[id] {
			idSet[id] = true
			ids = append(ids, id)
		}
	}

	var fullUGs []updateGroup
	if err := b.database.Where("id IN ?", ids).Order("timestamp asc, id").Find(&fullUGs).Error; err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error loading update groups for departed group tombstone")
	}

	frames := make([][]byte, 0, len(fullUGs))
	for _, ug := range fullUGs {
		sig, ok := b.loadSignature(ug.ID, typeUpdateGroup)
		if !ok {
			continue
		}
		frames = append(frames, marshalSignedFrameBlob(sig))
	}
	if len(frames) == 0 {
		return
	}

	encoded, err := msgpack.Marshal(frames)
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("error marshalling departed group tombstone frames")
	}

	dg := departedGroup{
		GroupID:            groupID,
		DepartureTimestamp: departureUG.Timestamp,
		DepartureType:      departureUG.Type,
		Frames:             encoded,
		SavedAt:            time.Now().Unix(),
	}
	if err := b.database.Clauses(clause.OnConflict{UpdateAll: true}).Create(&dg).Error; err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error saving departed group tombstone")
	}
}

// loadDepartedGroupFrames unpacks the signed updateGroup frames stored in a departedGroup tombstone.
func (b *Bounce) loadDepartedGroupFrames(groupID ID) ([]updateGroup, []*signature, *departedGroup) {
	var dg departedGroup
	err := b.database.First(&dg, "group_id = ?", groupID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, nil
		}
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error looking up departed group tombstone")
	}

	var rawFrames [][]byte
	if err := unmarshalMsgpack(dg.Frames, &rawFrames); err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Error("error unmarshalling departed group tombstone frames")
		return nil, nil, &dg
	}

	result := make([]updateGroup, 0, len(rawFrames))
	sigs := make([]*signature, 0, len(rawFrames))
	for _, raw := range rawFrames {
		sig, err := b.parseSignedFrameBlob(typeUpdateGroup, raw)
		if err != nil || !sig.Verified {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    err,
			}).Warn("skipping invalid signed frame in departed group tombstone")
			continue
		}
		var ug updateGroup
		if err := unmarshalMsgpack(sig.Payload, &ug); err != nil {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    err.Error(),
			}).Warn("skipping invalid update group in departed group tombstone")
			continue
		}
		ug.Signer = sig.DeviceID
		ug.CustomScope = NilID
		if !idMatchesContent(&ug) {
			continue
		}
		result = append(result, ug)
		sigs = append(sigs, sig)
	}
	return result, sigs, &dg
}

// mergeDepartedGroupFrames merges any tombstone updateGroups at or after minTimestamp into ugs
// (deduplicated by ID and sorted in canonical timestamp asc, id asc order) without mutating the DB.
func (b *Bounce) mergeDepartedGroupFrames(groupID ID, minTimestamp int64, ugs []updateGroup) []updateGroup {
	tombstoneUGs, _, _ := b.loadDepartedGroupFrames(groupID)
	if len(tombstoneUGs) == 0 {
		return ugs
	}

	existing := make(map[ID]bool, len(ugs))
	for _, ug := range ugs {
		existing[ug.ID] = true
	}

	added := false
	for _, ug := range tombstoneUGs {
		if ug.Timestamp < minTimestamp || existing[ug.ID] {
			continue
		}
		// Load any stored confirmations for this update ID so replay sees the complete frame set.
		var confs []confirmation
		if err := b.database.Where("update_group_id = ?", ug.ID).Find(&confs).Error; err != nil {
			log.WithFields(log.Fields{
				"update_group_id": ug.ID,
				"error":           err.Error(),
			}).Fatal("database error loading confirmations for tombstone update group")
		}
		ug.Confirmations = confs
		ugs = append(ugs, ug)
		existing[ug.ID] = true
		added = true
	}
	if !added {
		return ugs
	}

	sort.Slice(ugs, func(i, j int) bool {
		if ugs[i].Timestamp != ugs[j].Timestamp {
			return ugs[i].Timestamp < ugs[j].Timestamp
		}
		return bytes.Compare(ugs[i].ID[:], ugs[j].ID[:]) < 0
	})
	return ugs
}

// This function is called once consensus confirms we are legitimately back in a group we previously
// departed (via a later re-invite or a rejected premature removal) and cleans up custom scopes and tombstones.
func (b *Bounce) rescopeIfReAddedToGroup(groupID ID, canonical map[ID]bool) error {
	// Remove custom scopes from updateGroups for this group
	err := b.database.Model(&updateGroup{}).Where("custom_scope = ?", groupID).Select("custom_scope").Update("custom_scope", NilID).Error
	if err != nil {
		return err
	}

	// Remove custom scopes from confirmations for this group
	err = b.database.Model(&confirmation{}).Where("custom_scope = ?", groupID).Updates(map[string]interface{}{"custom_scope": NilID}).Error
	if err != nil {
		return err
	}

	// Delete the custom scope
	err = b.database.Where("id = ?", groupID).Delete(&customScope{}).Error
	if err != nil {
		return err
	}

	// Persist any canonical tombstone updates back into update_groups before clearing the tombstone so
	// future cold reloads keep the complete history.
	tombstoneUGs, tombstoneSigs, dg := b.loadDepartedGroupFrames(groupID)
	if dg != nil {
		for i, ug := range tombstoneUGs {
			if canonical != nil && !canonical[ug.ID] {
				continue
			}
			ug.Applied = true
			ug.Notified = true
			ug.CustomScope = NilID
			err := b.database.Transaction(func(tx *gorm.DB) error {
				res := tx.Clauses(clause.OnConflict{DoNothing: true}).Omit("Confirmations").Create(&ug)
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected > 0 {
					return saveSignature(tx, tombstoneSigs[i], ug.ID)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		if err := b.database.Where("group_id = ?", groupID).Delete(&departedGroup{}).Error; err != nil {
			return err
		}
	}

	return nil
}
