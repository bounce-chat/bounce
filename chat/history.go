package chat

import (
	"encoding/binary"
	"errors"
	"slices"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

func nextDMHistoryCursor(dms []directMessage, hasMoreMsgs bool, udms []updateDM, hasMoreUpdates bool) HistoryCursor {
	if hasMoreMsgs && len(dms) > 0 {
		return HistoryCursor{Timestamp: dms[0].WrittenAt, SavedAt: dms[0].SavedAt, ID: dms[0].ID}
	}
	if hasMoreUpdates && len(udms) > 0 {
		return HistoryCursor{Timestamp: udms[0].Timestamp, SavedAt: 0, ID: udms[0].ID}
	}
	return HistoryCursor{}
}

func nextGroupHistoryCursor(gms []groupMessage, hasMoreMsgs bool, ugs []updateGroup, hasMoreUpdates bool) HistoryCursor {
	if hasMoreMsgs && len(gms) > 0 {
		return HistoryCursor{Timestamp: gms[0].WrittenAt, SavedAt: gms[0].SavedAt, ID: gms[0].ID}
	}
	if hasMoreUpdates && len(ugs) > 0 {
		return HistoryCursor{Timestamp: ugs[0].Timestamp, SavedAt: 0, ID: ugs[0].ID}
	}
	return HistoryCursor{}
}

func (b *Bounce) unreadCountsByThread(selfID ID) (map[ID]int, map[ID]int) {
	dmUnread := map[ID]int{}
	gmUnread := map[ID]int{}
	if selfID == NilID {
		return dmUnread, gmUnread
	}

	type threadUnreadRow struct {
		ThreadKey ID
		Count     int
	}

	var dmRows []threadUnreadRow
	err := b.database.
		Table("direct_messages").
		Select("xor AS thread_key, COUNT(*) AS count").
		Where("seen = 0 AND author != ?", selfID).
		Group("xor").
		Scan(&dmRows).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error counting unread direct messages")
	}
	for _, r := range dmRows {
		dmUnread[r.ThreadKey] = r.Count
	}

	var gmRows []threadUnreadRow
	err = b.database.
		Table("group_messages").
		Select("destination AS thread_key, COUNT(*) AS count").
		Where("seen = 0 AND author != ?", selfID).
		Group("destination").
		Scan(&gmRows).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error counting unread group messages")
	}
	for _, r := range gmRows {
		gmUnread[r.ThreadKey] = r.Count
	}

	return dmUnread, gmUnread
}

func (b *Bounce) unreadCountForDM(selfID, userID ID) int {
	if selfID == NilID || userID == selfID {
		return 0
	}
	var count int64
	err := b.database.
		Table("direct_messages").
		Where("xor = ? AND seen = 0 AND author != ?", xor(selfID, userID), selfID).
		Count(&count).Error
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": userID,
			"error":   err.Error(),
		}).Fatal("database error counting unread direct messages for thread")
	}
	return int(count)
}

func (b *Bounce) readReceiptsForTargets(targetType uint16, targetIDs []ID) map[ID][]ReadReceipt {
	if len(targetIDs) == 0 {
		return map[ID][]ReadReceipt{}
	}
	byTarget := make(map[ID][]ReadReceipt)
	const batchSize = 500
	for start := 0; start < len(targetIDs); start += batchSize {
		batch := targetIDs[start:min(start+batchSize, len(targetIDs))]
		rows, err := b.database.
			Table("read_receipts").
			Select("id", "actor", "target").
			Where("target_type = ? AND destination != ? AND target IN ?", targetType, NilID, batch).
			Rows()
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error looking up read receipts")
		}
		for rows.Next() {
			var id, actor, target ID
			if err := rows.Scan(&id, &actor, &target); err != nil {
				rows.Close()
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error scanning read receipt")
			}
			existing := byTarget[target]
			dup := false
			for _, rr := range existing {
				if rr.Actor == actor {
					dup = true
					break
				}
			}
			if !dup {
				byTarget[target] = append(existing, ReadReceipt{
					ID:     id,
					Actor:  actor,
					Target: target,
				})
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error iterating read receipts")
		}
		rows.Close()
	}
	return byTarget
}

func (b *Bounce) pendingFileProgressForMessages(msgIDs []ID) []FileProgress {
	if len(msgIDs) == 0 {
		return []FileProgress{}
	}
	const batchSize = 500
	var pendingFiles []file
	for start := 0; start < len(msgIDs); start += batchSize {
		batch := msgIDs[start:min(start+batchSize, len(msgIDs))]
		var batchFiles []file
		err := b.database.
			Where("downloaded = ? AND wanted = ? AND size > ? AND attached_to IN ?", false, true, EmbeddedFileLimit, batch).
			Find(&batchFiles).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up files in progress")
		}
		pendingFiles = append(pendingFiles, batchFiles...)
	}
	return b.fileProgressForFiles(pendingFiles)
}

func (b *Bounce) fileProgressForFiles(pendingFiles []file) []FileProgress {
	fileProgress := make([]FileProgress, 0, len(pendingFiles))
	for _, f := range pendingFiles {
		var chunks []chunk
		err := b.database.Where("file_id = ?", f.ID).Find(&chunks).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up chunks")
		}
		downloadedSize := downloadedBytes(f, chunks)
		b.files.fileDataDownloadedMutex.Lock()
		if b.files.fileDataDownloaded == nil {
			b.files.fileDataDownloaded = map[ID]int64{}
		}
		b.files.fileDataDownloaded[f.ID] = downloadedSize
		b.files.fileDataDownloadedMutex.Unlock()
		fileProgress = append(fileProgress, FileProgress{
			ID:       f.ID,
			Progress: float64(downloadedSize) / float64(f.Size),
		})
	}
	return fileProgress
}

func (b *Bounce) loadDirectMessagesPage(threadXOR ID, before HistoryCursor, limit int) ([]directMessage, bool) {
	q := b.database.
		Select("id", "author", "xor", "written_at", "saved_at", "delete_at", "text", "seen", "undeliverable").
		Where("xor = ?", threadXOR)
	if before.IsSet() {
		q = q.Where(
			"(written_at < ? OR (written_at = ? AND saved_at < ?) OR (written_at = ? AND saved_at = ? AND id < ?))",
			before.Timestamp, before.Timestamp, before.SavedAt, before.Timestamp, before.SavedAt, before.ID,
		)
	}
	var dms []directMessage
	err := q.Order("written_at DESC, saved_at DESC, id DESC").Limit(limit + 1).Find(&dms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up direct messages")
	}
	hasMore := false
	if len(dms) > limit {
		hasMore = true
		dms = dms[:limit]
	}
	slices.Reverse(dms)
	return dms, hasMore
}

func (b *Bounce) loadGroupMessagesPage(groupID ID, before HistoryCursor, limit int) ([]groupMessage, bool) {
	q := b.database.
		Select("id", "author", "destination", "written_at", "saved_at", "delete_at", "text", "seen", "undeliverable").
		Where("destination = ?", groupID)
	if before.IsSet() {
		q = q.Where(
			"(written_at < ? OR (written_at = ? AND saved_at < ?) OR (written_at = ? AND saved_at = ? AND id < ?))",
			before.Timestamp, before.Timestamp, before.SavedAt, before.Timestamp, before.SavedAt, before.ID,
		)
	}
	var gms []groupMessage
	err := q.Order("written_at DESC, saved_at DESC, id DESC").Limit(limit + 1).Find(&gms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up group messages")
	}
	hasMore := false
	if len(gms) > limit {
		hasMore = true
		gms = gms[:limit]
	}
	slices.Reverse(gms)
	return gms, hasMore
}

func (b *Bounce) loadUpdateDMsWindow(threadXOR ID, minMsgTS int64, before HistoryCursor, limit int, hasMoreMsgs bool) ([]updateDM, bool) {
	if hasMoreMsgs {
		q := b.database.
			Select("id", "target", "actor", "timestamp", "type", "data", "seen").
			Where("target = ? AND timestamp >= ?", threadXOR, minMsgTS)
		if before.IsSet() {
			q = q.Where("timestamp <= ?", before.Timestamp)
		}
		var udms []updateDM
		err := q.Order("timestamp ASC, id ASC").Find(&udms).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up update DMs")
		}
		return udms, false
	}

	q := b.database.
		Select("id", "target", "actor", "timestamp", "type", "data", "seen").
		Where("target = ?", threadXOR)
	if before.IsSet() {
		q = q.Where(
			"(timestamp < ? OR (timestamp = ? AND id < ?))",
			before.Timestamp, before.Timestamp, before.ID,
		)
	}
	var udms []updateDM
	err := q.Order("timestamp DESC, id DESC").Limit(limit + 1).Find(&udms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update DMs")
	}
	hasMore := false
	if len(udms) > limit {
		hasMore = true
		udms = udms[:limit]
	}
	slices.Reverse(udms)
	return udms, hasMore
}

func (b *Bounce) loadUpdateGroupsWindow(groupID ID, minMsgTS int64, before HistoryCursor, limit int, hasMoreMsgs bool) ([]updateGroup, bool) {
	if hasMoreMsgs {
		q := b.database.
			Select("id", "target", "actor", "timestamp", "type", "data", "seen").
			Where("target = ? AND applied = true AND custom_scope = ? AND timestamp >= ?", groupID, NilID, minMsgTS)
		if before.IsSet() {
			q = q.Where("timestamp <= ?", before.Timestamp)
		}
		var ugs []updateGroup
		err := q.Order("timestamp ASC, id ASC").Find(&ugs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up update groups")
		}
		return ugs, false
	}

	q := b.database.
		Select("id", "target", "actor", "timestamp", "type", "data", "seen").
		Where("target = ? AND applied = true AND custom_scope = ?", groupID, NilID)
	if before.IsSet() {
		q = q.Where(
			"(timestamp < ? OR (timestamp = ? AND id < ?))",
			before.Timestamp, before.Timestamp, before.ID,
		)
	}
	var ugs []updateGroup
	err := q.Order("timestamp DESC, id DESC").Limit(limit + 1).Find(&ugs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update groups")
	}
	hasMore := false
	if len(ugs) > limit {
		hasMore = true
		ugs = ugs[:limit]
	}
	slices.Reverse(ugs)
	return ugs, hasMore
}

func (b *Bounce) loadUpdateUsersForThread(targets []ID, floorTS int64, before HistoryCursor, hasMore bool) []updateUser {
	seen := make(map[ID]struct{}, len(targets))
	unique := make([]ID, 0, len(targets))
	for _, id := range targets {
		if id == NilID {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return nil
	}

	types := []uint16{updateUserTypeUpdateName, updateUserTypeUpdateImage}
	const batchSize = 500
	var uus []updateUser
	for start := 0; start < len(unique); start += batchSize {
		batch := unique[start:min(start+batchSize, len(unique))]
		q := b.database.
			Select("id", "target", "type", "data", "previous_data", "timestamp").
			Where("type IN ? AND target IN ? AND timestamp >= ?", types, batch, floorTS)
		if before.IsSet() {
			if hasMore {
				q = q.Where("timestamp <= ?", before.Timestamp)
			} else {
				q = q.Where(
					"(timestamp < ? OR (timestamp = ? AND id < ?))",
					before.Timestamp, before.Timestamp, before.ID,
				)
			}
		}
		var batchRows []updateUser
		err := q.Order("timestamp ASC, id ASC").Find(&batchRows).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up update users")
		}
		uus = append(uus, batchRows...)
	}
	return uus
}

func (b *Bounce) loadUpdateUsersForInitialState(userFloor map[ID]int64) []updateUser {
	if len(userFloor) == 0 {
		return nil
	}
	targets := make([]ID, 0, len(userFloor))
	var globalMin int64
	first := true
	for uid, floor := range userFloor {
		if uid == NilID {
			continue
		}
		targets = append(targets, uid)
		if first || floor < globalMin {
			globalMin = floor
			first = false
		}
	}
	if len(targets) == 0 {
		return nil
	}

	types := []uint16{updateUserTypeUpdateName, updateUserTypeUpdateImage}
	const batchSize = 500
	var out []updateUser
	for start := 0; start < len(targets); start += batchSize {
		batch := targets[start:min(start+batchSize, len(targets))]
		var batchRows []updateUser
		err := b.database.
			Select("id", "target", "type", "data", "previous_data", "timestamp").
			Where("type IN ? AND target IN ? AND timestamp >= ?", types, batch, globalMin).
			Order("timestamp ASC, id ASC").
			Find(&batchRows).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up update users")
		}
		for _, uu := range batchRows {
			if uu.Timestamp >= userFloor[uu.Target] {
				out = append(out, uu)
			}
		}
	}
	return out
}

func (b *Bounce) exportDirectMessages(
	selfID ID,
	dms []directMessage,
	imagesByMsg map[ID][]ImageAttachment,
	filesByMsg map[ID][]FileAttachment,
	rrMap map[ID][]ReadReceipt,
	drMap map[ID][]ID,
) []DirectMessage {
	exported := make([]DirectMessage, 0, len(dms))
	for _, dm := range dms {
		readReceipts := rrMap[dm.ID]
		if readReceipts == nil {
			readReceipts = []ReadReceipt{}
		}
		deliveredTo := drMap[dm.ID]
		if deliveredTo == nil {
			deliveredTo = []ID{}
		}
		imgAtts := imagesByMsg[dm.ID]
		if imgAtts == nil {
			imgAtts = []ImageAttachment{}
		}
		fileAtts := filesByMsg[dm.ID]
		if fileAtts == nil {
			fileAtts = []FileAttachment{}
		}
		exported = append(exported, DirectMessage{
			ID:               dm.ID,
			Author:           dm.Author,
			Thread:           dm.getDestination(selfID),
			WrittenAt:        dm.WrittenAt,
			SavedAt:          dm.SavedAt,
			ExpiresAt:        dm.DeleteAt,
			Text:             dm.Text,
			ImageAttachments: imgAtts,
			FileAttachments:  fileAtts,
			Seen:             dm.Seen,
			Undeliverable:    dm.Undeliverable,
			ReadReceipts:     readReceipts,
			DeliveredTo:      deliveredTo,
		})
	}
	return exported
}

func (b *Bounce) exportGroupMessages(
	selfID ID,
	gms []groupMessage,
	imagesByMsg map[ID][]ImageAttachment,
	filesByMsg map[ID][]FileAttachment,
	rrMap map[ID][]ReadReceipt,
	drMap map[ID][]ID,
) []GroupMessage {
	exported := make([]GroupMessage, 0, len(gms))
	for _, gm := range gms {
		readReceipts := rrMap[gm.ID]
		if readReceipts == nil {
			readReceipts = []ReadReceipt{}
		}
		deliveredTo := drMap[gm.ID]
		if deliveredTo == nil {
			deliveredTo = []ID{}
		}
		imgAtts := imagesByMsg[gm.ID]
		if imgAtts == nil {
			imgAtts = []ImageAttachment{}
		}
		fileAtts := filesByMsg[gm.ID]
		if fileAtts == nil {
			fileAtts = []FileAttachment{}
		}
		exported = append(exported, GroupMessage{
			ID:               gm.ID,
			Author:           gm.Author,
			Thread:           gm.getDestination(selfID),
			WrittenAt:        gm.WrittenAt,
			SavedAt:          gm.SavedAt,
			ExpiresAt:        gm.DeleteAt,
			Text:             gm.Text,
			ImageAttachments: imgAtts,
			FileAttachments:  fileAtts,
			Seen:             gm.Seen,
			Undeliverable:    gm.Undeliverable,
			ReadReceipts:     readReceipts,
			DeliveredTo:      deliveredTo,
		})
	}
	return exported
}

func exportUpdateDMs(selfID ID, udms []updateDM) ([]UpdateDMRetention, []UpdateDMClearHistory) {
	retentions := []UpdateDMRetention{}
	clears := []UpdateDMClearHistory{}
	for _, udm := range udms {
		switch udm.Type {
		case updateDMTypeChangeRetention:
			if len(udm.Data) != 8 {
				log.WithFields(log.Fields{
					"id": udm.ID,
				}).Warn("refusing to load invalid update DM from database")
				continue
			}
			retentions = append(retentions, UpdateDMRetention{
				ID:        udm.ID,
				Thread:    xor(udm.Target, selfID),
				Actor:     udm.Actor,
				Timestamp: udm.Timestamp,
				Seen:      udm.Seen,
				Retention: int64(binary.BigEndian.Uint64(udm.Data)),
			})
		case updateDMTypeSetClearBefore:
			clears = append(clears, UpdateDMClearHistory{
				ID:        udm.ID,
				Thread:    xor(udm.Target, selfID),
				Actor:     udm.Actor,
				Timestamp: udm.Timestamp,
				Seen:      udm.Seen,
				ClearTime: udm.Timestamp,
			})
		}
	}
	return retentions, clears
}

type exportedGroupUpdates struct {
	retentions                  []UpdateGroupRetention
	names                       []UpdateGroupName
	invitedUsers                []UpdateGroupInviteUser
	removeUsers                 []UpdateGroupRemoveUser
	clearHistories              []UpdateGroupClearHistory
	adminPromotions             []UpdateGroupAdminPromoted
	adminDemotions              []UpdateGroupAdminDemoted
	userManagementsRestricted   []UpdateGroupUserManagementRestricted
	userManagementsUnrestricted []UpdateGroupUserManagementUnrestricted
	editsRestricted             []UpdateGroupEditsRestricted
	editsUnrestricted           []UpdateGroupEditsUnrestricted
	postingsRestricted          []UpdateGroupPostingRestricted
	postingsUnrestricted        []UpdateGroupPostingUnrestricted
	userBlockedGroups           []UserBlockedGroup
	userChangedGroupImages      []UpdateGroupUserChangedGroupImage
	invitesRevoked              []UpdateGroupInviteRevoked
	invitesAccepted             []UpdateGroupInviteAccepted
	invitesRejected             []UpdateGroupInviteRejected
}

func exportUpdateGroups(ugs []updateGroup) exportedGroupUpdates {
	out := exportedGroupUpdates{
		retentions:                  []UpdateGroupRetention{},
		names:                       []UpdateGroupName{},
		invitedUsers:                []UpdateGroupInviteUser{},
		removeUsers:                 []UpdateGroupRemoveUser{},
		clearHistories:              []UpdateGroupClearHistory{},
		adminPromotions:             []UpdateGroupAdminPromoted{},
		adminDemotions:              []UpdateGroupAdminDemoted{},
		userManagementsRestricted:   []UpdateGroupUserManagementRestricted{},
		userManagementsUnrestricted: []UpdateGroupUserManagementUnrestricted{},
		editsRestricted:             []UpdateGroupEditsRestricted{},
		editsUnrestricted:           []UpdateGroupEditsUnrestricted{},
		postingsRestricted:          []UpdateGroupPostingRestricted{},
		postingsUnrestricted:        []UpdateGroupPostingUnrestricted{},
		userBlockedGroups:           []UserBlockedGroup{},
		userChangedGroupImages:      []UpdateGroupUserChangedGroupImage{},
		invitesRevoked:              []UpdateGroupInviteRevoked{},
		invitesAccepted:             []UpdateGroupInviteAccepted{},
		invitesRejected:             []UpdateGroupInviteRejected{},
	}
	for _, ug := range ugs {
		switch ug.Type {
		case updateGroupTypeChangeName:
			out.names = append(out.names, UpdateGroupName{
				ID:        ug.ID,
				Thread:    ug.Target,
				Actor:     ug.Actor,
				Timestamp: ug.Timestamp,
				Seen:      ug.Seen,
				Name:      string(ug.Data),
			})
		case updateGroupTypeChangeRetention:
			if len(ug.Data) != 8 {
				log.WithFields(log.Fields{
					"id": ug.ID,
				}).Warn("refusing to load invalid update group from database")
				continue
			}
			out.retentions = append(out.retentions, UpdateGroupRetention{
				ID:        ug.ID,
				Thread:    ug.Target,
				Actor:     ug.Actor,
				Timestamp: ug.Timestamp,
				Seen:      ug.Seen,
				Retention: int64(binary.BigEndian.Uint64(ug.Data)),
			})
		case updateGroupTypeInviteUser:
			var u user
			if err := unmarshalMsgpack(ug.Data, &u); err != nil {
				log.WithFields(log.Fields{
					"id":    ug.ID,
					"error": err.Error(),
				}).Fatal("error unmarshalling user in update group invite user in database")
			}
			out.invitedUsers = append(out.invitedUsers, UpdateGroupInviteUser{
				ID:        ug.ID,
				Thread:    ug.Target,
				Actor:     ug.Actor,
				Timestamp: ug.Timestamp,
				Seen:      ug.Seen,
				User:      User{ID: u.ID, Name: u.Name},
			})
		case updateGroupTypeRemoveUser:
			userID, err := IDFromBytes(ug.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"data":  ug.Data,
					"error": err.Error(),
				}).Fatal("error parsing user ID for remove user in database")
			}
			out.removeUsers = append(out.removeUsers, UpdateGroupRemoveUser{
				ID:        ug.ID,
				Thread:    ug.Target,
				Actor:     ug.Actor,
				Timestamp: ug.Timestamp,
				Seen:      ug.Seen,
				User:      userID,
			})
		case updateGroupTypeSetClearBefore:
			out.clearHistories = append(out.clearHistories, UpdateGroupClearHistory{
				ID:        ug.ID,
				Thread:    ug.Target,
				Actor:     ug.Actor,
				Timestamp: ug.Timestamp,
				Seen:      ug.Seen,
				ClearTime: ug.Timestamp,
			})
		case updateGroupTypePromoteAdmin:
			userID, err := IDFromBytes(ug.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"data":  ug.Data,
					"error": err.Error(),
				}).Fatal("error parsing user ID for admin promotion in database")
			}
			out.adminPromotions = append(out.adminPromotions, UpdateGroupAdminPromoted{
				ID:        ug.ID,
				Thread:    ug.Target,
				Actor:     ug.Actor,
				Timestamp: ug.Timestamp,
				Seen:      ug.Seen,
				UserID:    userID,
			})
		case updateGroupTypeDemoteAdmin:
			userID, err := IDFromBytes(ug.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"data":  ug.Data,
					"error": err.Error(),
				}).Fatal("error parsing user ID for admin demotion in database")
			}
			out.adminDemotions = append(out.adminDemotions, UpdateGroupAdminDemoted{
				ID:        ug.ID,
				Thread:    ug.Target,
				Actor:     ug.Actor,
				Timestamp: ug.Timestamp,
				Seen:      ug.Seen,
				UserID:    userID,
			})
		case updateGroupTypeChangeUserManagementPermission:
			restricted, err := ug.permissionPayloadIsRestricted()
			if err != nil {
				log.WithFields(log.Fields{
					"id":    ug.ID,
					"error": err.Error(),
				}).Fatal("invalid update group permission payload in database")
			}
			if restricted {
				out.userManagementsRestricted = append(out.userManagementsRestricted, UpdateGroupUserManagementRestricted{
					ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp, Seen: ug.Seen,
				})
			} else {
				out.userManagementsUnrestricted = append(out.userManagementsUnrestricted, UpdateGroupUserManagementUnrestricted{
					ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp, Seen: ug.Seen,
				})
			}
		case updateGroupTypeChangeGroupEditsPermission:
			restricted, err := ug.permissionPayloadIsRestricted()
			if err != nil {
				log.WithFields(log.Fields{
					"id":    ug.ID,
					"error": err.Error(),
				}).Fatal("invalid update group permission payload in database")
			}
			if restricted {
				out.editsRestricted = append(out.editsRestricted, UpdateGroupEditsRestricted{
					ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp, Seen: ug.Seen,
				})
			} else {
				out.editsUnrestricted = append(out.editsUnrestricted, UpdateGroupEditsUnrestricted{
					ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp, Seen: ug.Seen,
				})
			}
		case updateGroupTypeChangePostingPermission:
			restricted, err := ug.permissionPayloadIsRestricted()
			if err != nil {
				log.WithFields(log.Fields{
					"id":    ug.ID,
					"error": err.Error(),
				}).Fatal("invalid update group permission payload in database")
			}
			if restricted {
				out.postingsRestricted = append(out.postingsRestricted, UpdateGroupPostingRestricted{
					ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp, Seen: ug.Seen,
				})
			} else {
				out.postingsUnrestricted = append(out.postingsUnrestricted, UpdateGroupPostingUnrestricted{
					ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp, Seen: ug.Seen,
				})
			}
		case updateGroupTypeBlock:
			out.userBlockedGroups = append(out.userBlockedGroups, UserBlockedGroup{
				ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp,
			})
		case updateGroupTypeSetImage:
			out.userChangedGroupImages = append(out.userChangedGroupImages, UpdateGroupUserChangedGroupImage{
				ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp,
			})
		case updateGroupTypeRevokeInvite:
			userID, err := IDFromBytes(ug.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"data":  ug.Data,
					"error": err.Error(),
				}).Fatal("error parsing user ID for invite revocation in database")
			}
			out.invitesRevoked = append(out.invitesRevoked, UpdateGroupInviteRevoked{
				ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp, UserID: userID, Seen: ug.Seen,
			})
		case updateGroupTypeRespondToInvite:
			if len(ug.Data) != 1 {
				log.WithFields(log.Fields{
					"id": ug.ID,
				}).Error("invalid payload length for update group respond to invite")
				continue
			}
			if ug.Data[0] == acceptInvite {
				out.invitesAccepted = append(out.invitesAccepted, UpdateGroupInviteAccepted{
					ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp, Seen: ug.Seen,
				})
			} else if ug.Data[0] == rejectInvite {
				out.invitesRejected = append(out.invitesRejected, UpdateGroupInviteRejected{
					ID: ug.ID, Thread: ug.Target, Actor: ug.Actor, Timestamp: ug.Timestamp, Seen: ug.Seen,
				})
			} else {
				log.WithFields(log.Fields{
					"id":      ug.ID,
					"payload": ug.Data[0],
				}).Error("invalid payload for update group respond to invite")
			}
		}
	}
	return out
}

func exportUpdateUsers(uus []updateUser) ([]UpdateUserUpdateName, []UpdateUserUpdateImage) {
	names := []UpdateUserUpdateName{}
	images := []UpdateUserUpdateImage{}
	for _, uu := range uus {
		switch uu.Type {
		case updateUserTypeUpdateName:
			names = append(names, UpdateUserUpdateName{
				ID:        uu.ID,
				User:      uu.Target,
				Name:      string(uu.Data),
				OldName:   string(uu.PreviousData),
				Timestamp: uu.Timestamp,
			})
		case updateUserTypeUpdateImage:
			images = append(images, UpdateUserUpdateImage{
				ID:        uu.ID,
				User:      uu.Target,
				Timestamp: uu.Timestamp,
			})
		case updateUserTypeAddEncryptedDevice,
			updateUserTypeRemoveEncryptedDevice,
			updateUserTypeSetEncryptedDeviceName,
			updateUserTypeReplaceKeys,
			updateUserTypeReplaceKEMPublicKey:
			// Internal updates do not create timeline status changes
		default:
			log.WithFields(log.Fields{
				"id":      uu.ID,
				"type":    uu.Type,
				"user_id": uu.Target,
			}).Warn("unsupported update user type")
		}
	}
	return names, images
}

func earliestDMWindowTS(dms []directMessage, udms []updateDM) (int64, bool) {
	var minTS int64
	found := false
	if len(dms) > 0 {
		minTS = dms[0].WrittenAt
		found = true
	}
	if len(udms) > 0 && (!found || udms[0].Timestamp < minTS) {
		minTS = udms[0].Timestamp
		found = true
	}
	return minTS, found
}

func earliestGroupWindowTS(gms []groupMessage, ugs []updateGroup) (int64, bool) {
	var minTS int64
	found := false
	if len(gms) > 0 {
		minTS = gms[0].WrittenAt
		found = true
	}
	if len(ugs) > 0 && (!found || ugs[0].Timestamp < minTS) {
		minTS = ugs[0].Timestamp
		found = true
	}
	return minTS, found
}

func (b *Bounce) LoadThreadHistory(threadID ID, isGroup bool, beforeTimestamp int64, beforeSavedAt int64, beforeID ID, limit int) {
	b.enqueueAction(func() {
		page := b.loadThreadHistory(threadID, isGroup, HistoryCursor{
			Timestamp: beforeTimestamp,
			SavedAt:   beforeSavedAt,
			ID:        beforeID,
		}, limit)
		b.events.emit(page)
	})
}

func (b *Bounce) loadThreadHistory(threadID ID, isGroup bool, before HistoryCursor, limit int) ThreadHistoryPage {
	if limit <= 0 {
		limit = DefaultThreadHistoryPageSize
	} else if limit > maxThreadHistoryPageSize {
		limit = maxThreadHistoryPageSize
	}
	selfID := b.currentUserID()
	if selfID == NilID || threadID == NilID {
		return ThreadHistoryPage{Thread: threadID, IsGroup: isGroup, HasMore: false}
	}

	if !isGroup {
		var u user
		if err := b.database.Select("id", "introduction_time").Where("id = ?", threadID).First(&u).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ThreadHistoryPage{Thread: threadID, IsGroup: false, HasMore: false}
			}
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": threadID,
			}).Fatal("database error looking up user for thread history")
		}

		threadXOR := xor(selfID, threadID)
		dms, hasMoreMsgs := b.loadDirectMessagesPage(threadXOR, before, limit)
		var minMsgTS int64
		if len(dms) > 0 {
			minMsgTS = dms[0].WrittenAt
		}
		udms, hasMoreUpdates := b.loadUpdateDMsWindow(threadXOR, minMsgTS, before, limit, hasMoreMsgs)
		hasMore := hasMoreMsgs || hasMoreUpdates

		floorTS := u.IntroductionTime
		if hasMore {
			if earliest, ok := earliestDMWindowTS(dms, udms); ok && earliest > floorTS {
				floorTS = earliest
			}
		}
		uus := b.loadUpdateUsersForThread([]ID{selfID, threadID}, floorTS, before, hasMore)

		dmIDs := make([]ID, 0, len(dms))
		outgoingDMIDs := make([]ID, 0, len(dms))
		for _, dm := range dms {
			dmIDs = append(dmIDs, dm.ID)
			if dm.Author == selfID {
				outgoingDMIDs = append(outgoingDMIDs, dm.ID)
			}
		}
		imagesByMsg, filesByMsg := b.messageAttachments(dmIDs)
		dmRRmap := b.readReceiptsForTargets(typeDirectMessage, outgoingDMIDs)
		dmDRmap := b.deliveredUsers(typeDirectMessage, outgoingDMIDs)
		fileProgress := b.pendingFileProgressForMessages(dmIDs)

		exportedDMs := b.exportDirectMessages(selfID, dms, imagesByMsg, filesByMsg, dmRRmap, dmDRmap)
		exportedRetentions, exportedClears := exportUpdateDMs(selfID, udms)
		exportedNames, exportedImages := exportUpdateUsers(uus)

		return ThreadHistoryPage{
			Thread:     threadID,
			IsGroup:    false,
			HasMore:    hasMore,
			NextCursor: nextDMHistoryCursor(dms, hasMoreMsgs, udms, hasMoreUpdates),
			History: InitialState{
				DirectMessages:         exportedDMs,
				UpdateDMRetentions:     exportedRetentions,
				UpdateDMClearHistories: exportedClears,
				UpdateUserUpdateNames:  exportedNames,
				UpdateUserUpdateImages: exportedImages,
				FileProgress:           fileProgress,
			},
		}
	}

	var g group
	if err := b.database.Preload("Users").Where("id = ?", threadID).First(&g).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ThreadHistoryPage{Thread: threadID, IsGroup: true, HasMore: false}
		}
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": threadID,
		}).Fatal("database error looking up group for thread history")
	}

	gms, hasMoreMsgs := b.loadGroupMessagesPage(threadID, before, limit)
	var minMsgTS int64
	if len(gms) > 0 {
		minMsgTS = gms[0].WrittenAt
	}
	ugs, hasMoreUpdates := b.loadUpdateGroupsWindow(threadID, minMsgTS, before, limit, hasMoreMsgs)
	hasMore := hasMoreMsgs || hasMoreUpdates

	floorTS := g.CreatedAt
	if hasMore {
		if earliest, ok := earliestGroupWindowTS(gms, ugs); ok && earliest > floorTS {
			floorTS = earliest
		}
	}
	participants := make([]ID, 0, len(g.Users)+1)
	participants = append(participants, selfID)
	for _, member := range g.Users {
		participants = append(participants, member.ID)
	}
	uus := b.loadUpdateUsersForThread(participants, floorTS, before, hasMore)

	gmIDs := make([]ID, 0, len(gms))
	outgoingGMIDs := make([]ID, 0, len(gms))
	for _, gm := range gms {
		gmIDs = append(gmIDs, gm.ID)
		if gm.Author == selfID {
			outgoingGMIDs = append(outgoingGMIDs, gm.ID)
		}
	}
	imagesByMsg, filesByMsg := b.messageAttachments(gmIDs)
	gmRRmap := b.readReceiptsForTargets(typeGroupMessage, outgoingGMIDs)
	gmDRmap := b.deliveredUsers(typeGroupMessage, outgoingGMIDs)
	fileProgress := b.pendingFileProgressForMessages(gmIDs)

	exportedGMs := b.exportGroupMessages(selfID, gms, imagesByMsg, filesByMsg, gmRRmap, gmDRmap)
	gu := exportUpdateGroups(ugs)
	exportedNames, exportedImages := exportUpdateUsers(uus)

	return ThreadHistoryPage{
		Thread:     threadID,
		IsGroup:    true,
		HasMore:    hasMore,
		NextCursor: nextGroupHistoryCursor(gms, hasMoreMsgs, ugs, hasMoreUpdates),
		History: InitialState{
			GroupMessages:                          exportedGMs,
			UpdateGroupRetentions:                  gu.retentions,
			UpdateGroupNames:                       gu.names,
			UpdateGroupInvitedUsers:                gu.invitedUsers,
			UpdateGroupRemoveUsers:                 gu.removeUsers,
			UpdateGroupClearHistories:              gu.clearHistories,
			UpdateGroupAdminPromotions:             gu.adminPromotions,
			UpdateGroupAdminDemotions:              gu.adminDemotions,
			UpdateGroupUserManagementsRestricted:   gu.userManagementsRestricted,
			UpdateGroupUserManagementsUnrestricted: gu.userManagementsUnrestricted,
			UpdateGroupEditsRestricted:             gu.editsRestricted,
			UpdateGroupEditsUnrestricted:           gu.editsUnrestricted,
			UpdateGroupPostingsRestricted:          gu.postingsRestricted,
			UpdateGroupPostingsUnrestricted:        gu.postingsUnrestricted,
			UpdateGroupUserBlockedGroups:           gu.userBlockedGroups,
			UpdateGroupUserChangedGroupImages:      gu.userChangedGroupImages,
			UpdateGroupRevokedInvites:              gu.invitesRevoked,
			UpdateGroupAcceptedInvites:             gu.invitesAccepted,
			UpdateGroupRejectedInvites:             gu.invitesRejected,
			UpdateUserUpdateNames:                  exportedNames,
			UpdateUserUpdateImages:                 exportedImages,
			FileProgress:                           fileProgress,
		},
	}
}
