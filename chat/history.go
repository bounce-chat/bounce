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
	mustDB(err, "database error counting unread direct messages")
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
	mustDB(err, "database error counting unread group messages")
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
		mustDB(err, "error looking up read receipts")
		for rows.Next() {
			var id, actor, target ID
			if err := rows.Scan(&id, &actor, &target); err != nil {
				rows.Close()
				log.WithError(err).Fatal("error scanning read receipt")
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
			log.WithError(err).Fatal("error iterating read receipts")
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
		mustDB(err, "database error looking up files in progress")
		pendingFiles = append(pendingFiles, batchFiles...)
	}
	return b.fileProgressForFiles(pendingFiles)
}

func (b *Bounce) fileProgressForFiles(pendingFiles []file) []FileProgress {
	fileProgress := make([]FileProgress, 0, len(pendingFiles))
	for _, f := range pendingFiles {
		var chunks []chunk
		err := b.database.Where("file_id = ?", f.ID).Find(&chunks).Error
		mustDB(err, "database error looking up chunks")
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

func loadMessagePage[T any](db *gorm.DB, keyCol string, keyVal ID, before HistoryCursor, limit int) ([]T, bool) {
	q := db.Select("id", "author", keyCol, "written_at", "saved_at", "delete_at", "text", "seen", "undeliverable").
		Where(keyCol+" = ?", keyVal)
	if before.IsSet() {
		q = q.Where(
			"(written_at < ? OR (written_at = ? AND saved_at < ?) OR (written_at = ? AND saved_at = ? AND id < ?))",
			before.Timestamp, before.Timestamp, before.SavedAt, before.Timestamp, before.SavedAt, before.ID,
		)
	}
	var rows []T
	mustDB(q.Order("written_at DESC, saved_at DESC, id DESC").Limit(limit+1).Find(&rows).Error, "database error looking up messages")
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	slices.Reverse(rows)
	return rows, hasMore
}

func (b *Bounce) loadDirectMessagesPage(threadXOR ID, before HistoryCursor, limit int) ([]directMessage, bool) {
	return loadMessagePage[directMessage](b.database, "xor", threadXOR, before, limit)
}

func (b *Bounce) loadGroupMessagesPage(groupID ID, before HistoryCursor, limit int) ([]groupMessage, bool) {
	return loadMessagePage[groupMessage](b.database, "destination", groupID, before, limit)
}

func loadUpdateWindow[T any](db *gorm.DB, where string, args []any, minMsgTS int64, before HistoryCursor, limit int, hasMoreMsgs bool) ([]T, bool) {
	q := db.Select("id", "target", "actor", "timestamp", "type", "data", "seen").Where(where, args...)
	if hasMoreMsgs {
		q = q.Where("timestamp >= ?", minMsgTS)
		if before.IsSet() {
			q = q.Where("timestamp <= ?", before.Timestamp)
		}
		var rows []T
		mustDB(q.Order("timestamp ASC, id ASC").Find(&rows).Error, "database error looking up thread updates")
		return rows, false
	}
	if before.IsSet() {
		q = q.Where("(timestamp < ? OR (timestamp = ? AND id < ?))", before.Timestamp, before.Timestamp, before.ID)
	}
	var rows []T
	mustDB(q.Order("timestamp DESC, id DESC").Limit(limit+1).Find(&rows).Error, "database error looking up thread updates")
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	slices.Reverse(rows)
	return rows, hasMore
}

func (b *Bounce) loadUpdateDMsWindow(threadXOR ID, minMsgTS int64, before HistoryCursor, limit int, hasMoreMsgs bool) ([]updateDM, bool) {
	return loadUpdateWindow[updateDM](b.database, "target = ?", []any{threadXOR}, minMsgTS, before, limit, hasMoreMsgs)
}

func (b *Bounce) loadUpdateGroupsWindow(groupID ID, minMsgTS int64, before HistoryCursor, limit int, hasMoreMsgs bool) ([]updateGroup, bool) {
	return loadUpdateWindow[updateGroup](b.database, "target = ? AND applied = true AND custom_scope = ?", []any{groupID, NilID}, minMsgTS, before, limit, hasMoreMsgs)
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
		mustDB(err, "database error looking up update users")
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
		mustDB(err, "database error looking up update users")
		for _, uu := range batchRows {
			if uu.Timestamp >= userFloor[uu.Target] {
				out = append(out, uu)
			}
		}
	}
	return out
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (b *Bounce) exportDirectMessages(selfID ID, dms []directMessage, imagesByMsg map[ID][]ImageAttachment, filesByMsg map[ID][]FileAttachment, rrMap map[ID][]ReadReceipt, drMap map[ID][]ID) []DirectMessage {
	exported := make([]DirectMessage, 0, len(dms))
	for _, dm := range dms {
		exported = append(exported, DirectMessage{
			ID: dm.ID, Author: dm.Author, Thread: dm.getDestination(selfID),
			WrittenAt: dm.WrittenAt, SavedAt: dm.SavedAt, ExpiresAt: dm.DeleteAt,
			Text: dm.Text, Seen: dm.Seen, Undeliverable: dm.Undeliverable,
			ImageAttachments: orEmpty(imagesByMsg[dm.ID]),
			FileAttachments:  orEmpty(filesByMsg[dm.ID]),
			ReadReceipts:     orEmpty(rrMap[dm.ID]),
			DeliveredTo:      orEmpty(drMap[dm.ID]),
		})
	}
	return exported
}

func (b *Bounce) exportGroupMessages(selfID ID, gms []groupMessage, imagesByMsg map[ID][]ImageAttachment, filesByMsg map[ID][]FileAttachment, rrMap map[ID][]ReadReceipt, drMap map[ID][]ID) []GroupMessage {
	exported := make([]GroupMessage, 0, len(gms))
	for _, gm := range gms {
		exported = append(exported, GroupMessage{
			ID: gm.ID, Author: gm.Author, Thread: gm.getDestination(selfID),
			WrittenAt: gm.WrittenAt, SavedAt: gm.SavedAt, ExpiresAt: gm.DeleteAt,
			Text: gm.Text, Seen: gm.Seen, Undeliverable: gm.Undeliverable,
			ImageAttachments: orEmpty(imagesByMsg[gm.ID]),
			FileAttachments:  orEmpty(filesByMsg[gm.ID]),
			ReadReceipts:     orEmpty(rrMap[gm.ID]),
			DeliveredTo:      orEmpty(drMap[gm.ID]),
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
				log.WithField("id", udm.ID).Warn("refusing to load invalid update DM from database")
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
		ev, ok := updateGroupEvent(ug)
		if !ok {
			continue
		}
		switch e := ev.(type) {
		case UpdateGroupName:
			out.names = append(out.names, e)
		case UpdateGroupRetention:
			out.retentions = append(out.retentions, e)
		case UpdateGroupInviteUser:
			out.invitedUsers = append(out.invitedUsers, e)
		case UpdateGroupRemoveUser:
			out.removeUsers = append(out.removeUsers, e)
		case UpdateGroupClearHistory:
			out.clearHistories = append(out.clearHistories, e)
		case UpdateGroupAdminPromoted:
			out.adminPromotions = append(out.adminPromotions, e)
		case UpdateGroupAdminDemoted:
			out.adminDemotions = append(out.adminDemotions, e)
		case UpdateGroupUserManagementRestricted:
			out.userManagementsRestricted = append(out.userManagementsRestricted, e)
		case UpdateGroupUserManagementUnrestricted:
			out.userManagementsUnrestricted = append(out.userManagementsUnrestricted, e)
		case UpdateGroupEditsRestricted:
			out.editsRestricted = append(out.editsRestricted, e)
		case UpdateGroupEditsUnrestricted:
			out.editsUnrestricted = append(out.editsUnrestricted, e)
		case UpdateGroupPostingRestricted:
			out.postingsRestricted = append(out.postingsRestricted, e)
		case UpdateGroupPostingUnrestricted:
			out.postingsUnrestricted = append(out.postingsUnrestricted, e)
		case UserBlockedGroup:
			out.userBlockedGroups = append(out.userBlockedGroups, e)
		case UpdateGroupUserChangedGroupImage:
			out.userChangedGroupImages = append(out.userChangedGroupImages, e)
		case UpdateGroupInviteRevoked:
			out.invitesRevoked = append(out.invitesRevoked, e)
		case UpdateGroupInviteAccepted:
			out.invitesAccepted = append(out.invitesAccepted, e)
		case UpdateGroupInviteRejected:
			out.invitesRejected = append(out.invitesRejected, e)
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
