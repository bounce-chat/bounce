package chat

import (
	"errors"
	"sync"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/references"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type (
	referenceOffer        = references.ReferenceOffer
	requestReferenceOffer = references.RequestReferenceOffer
)

type referenceState struct {
	offers                           *references.OfferCoordinator
	syncProgressMutex                sync.Mutex
	syncProgress                     map[ID]*peerSyncState
	syncCompleted                    bool
	syncDone                         chan struct{}
	referenceRetryScheduled          bool       // guarded by Bounce.locks.referenceRequest
	activeCatchUpPeers               map[ID]int // guarded by Bounce.locks.referenceRequest
	initialSync                      references.InitialSync
	pendingCatchUpNotificationsMutex sync.Mutex
	pendingCatchUpNotifications      map[ID]*pendingCatchUpNotificationSet
}

func newReferenceState() *referenceState {
	return &referenceState{
		offers:                      references.NewOfferCoordinator(),
		syncProgress:                map[ID]*peerSyncState{},
		syncDone:                    make(chan struct{}),
		activeCatchUpPeers:          map[ID]int{},
		pendingCatchUpNotifications: map[ID]*pendingCatchUpNotificationSet{},
	}
}

func (b *Bounce) registerPendingReferenceOffer(peer, offerID ID) <-chan struct{} {
	return b.referenceState.offers.RegisterPending(peer, offerID)
}
func (b *Bounce) ackPendingReferenceOffer(peer, offerID ID) {
	b.referenceState.offers.AckPending(peer, offerID)
}
func (b *Bounce) cancelPendingReferenceOffers(peer ID) {
	b.referenceState.offers.CancelPeer(peer)
}
func (b *Bounce) consumePendingReferenceOfferAck(peer, offerID ID) bool {
	return b.referenceState.offers.ConsumeAck(peer, offerID)
}
func (b *Bounce) clearAndCheckCancelledReferenceOffer(peer, offerID ID) bool {
	return b.referenceState.offers.ClearAndCheckCancelled(peer, offerID)
}
func (b *Bounce) clearPendingReferenceOffer(peer, offerID ID) {
	b.referenceState.offers.ClearPending(peer, offerID)
}
func (b *Bounce) incompleteOfferFrom(peer ID) bool {
	return b.referenceState.offers.IsIncomplete(peer)
}
func (b *Bounce) setIncompleteOfferFrom(peer ID, incomplete bool) {
	b.referenceState.offers.SetIncomplete(peer, incomplete)
}

func (b *Bounce) isKnownReferencePeer(peer ID) bool {
	if b.encrypted {
		b.encryptedHost.peerUserKeyMutex.Lock()
		_, known := b.encryptedHost.peerUserKeys[peer]
		b.encryptedHost.peerUserKeyMutex.Unlock()
		return known
	}
	_, known := b.peerOwner(peer)
	return known
}

func (b *Bounce) handleRequestReferenceOffer(peer ID, _ []byte, _ *signature, _ bool) (broadcastable, bool) {
	if b.encrypted {
		go b.sendDirect(peer, b.hostOfferFor(peer))
		return nil, false
	}
	b.scheduleSendReferences(peer)
	return nil, false
}

// scheduleSendReferences runs sendReferences as a tracked background task so Shutdown joins it.
func (b *Bounce) scheduleSendReferences(peer ID) {
	b.background(func() { b.sendReferences(peer) })
}

// sendReferences coalesces every trigger into one active run and at most one pending follow-up per peer.
func (b *Bounce) sendReferences(peer ID) {
	b.referenceState.offers.RunCoalesced(peer, b.lifecycle.shutdownStarted.Load, func() {
		b.sendReferenceOffer(peer)
	})
}

func (b *Bounce) sendReferenceOffer(peer ID) {
	if b.lifecycle.shutdownStarted.Load() {
		return
	}
	if _, exists := b.currentUser(); !exists {
		return
	}
	owner, known := b.peerOwner(peer)
	if !known || b.blockedUser(owner) {
		return
	}
	if _, exists := b.getDeviceByID(b.localDeviceID); !exists {
		return
	}
	rd := b.getRemoteDevice(peer)
	if rd.ConnectedSockets() < 1 {
		return
	}

	// An encrypted device stores sealed copies under random IDs and cannot match real frame IDs; push sealed catch-up batches directly.
	if b.isEncryptedDevice(peer) {
		b.sendEncryptedUploadCatchUp(peer)
		return
	}

	syncPeer := owner == b.currentUserID()
	giveUpTime := time.Now().Add(1 * time.Minute)
	for {
		if b.lifecycle.shutdownStarted.Load() || rd.ConnectedSockets() < 1 {
			return
		}
		ro := b.getReferenceOfferFor(peer)
		if len(ro.References) == 0 && !syncPeer {
			return
		}

		acked := b.registerPendingReferenceOffer(peer, ro.ID)
		b.sendDirect(peer, ro)

		timer := time.NewTimer(b.limits.getReferenceRetryInterval())
		select {
		case <-acked:
			timer.Stop()
		case <-timer.C:
		case <-b.lifecycle.done:
			timer.Stop()
			b.clearPendingReferenceOffer(peer, ro.ID)
			return
		}

		if b.consumePendingReferenceOfferAck(peer, ro.ID) {
			if len(ro.References) == 0 {
				b.noteSyncOutboundComplete(peer)
			} else {
				b.noteSyncOfferAcked(peer)
			}
			return
		}
		if b.clearAndCheckCancelledReferenceOffer(peer, ro.ID) {
			return
		}
		if time.Now().After(giveUpTime) {
			log.WithField("destination", peer).Warn("gave up attempting to deliver reference offer")
			return
		}
	}
}

func (b *Bounce) hasAnyReferencesFor(address ID) bool {
	userID, ok := b.peerOwner(address)
	if !ok {
		log.WithField("address", address).Warn("cannot generate reference offer for unknown device")
		return false
	}
	return b.hasAnyReferencesForUser(address, userID)
}

func (b *Bounce) hasAnyReferencesForUser(address, userID ID) bool {
	b.locks.catchUp.Lock()
	defer b.locks.catchUp.Unlock()
	b.locks.deliveryRecord.Lock()
	defer b.locks.deliveryRecord.Unlock()

	if b.encrypted {
		log.Fatal("cannot generate reference offer from encrypted device")
	}
	for _, spec := range referencedFrames {
		if len(spec.offer(b, address, userID, 1)) > 0 {
			return true
		}
	}
	return false
}

// countReferencesForSyncDevice counts all undelivered frames a newly paired or re-syncing sync device will receive.
func (b *Bounce) countReferencesForSyncDevice(address, userID ID) int {
	b.locks.catchUp.Lock()
	defer b.locks.catchUp.Unlock()
	b.locks.deliveryRecord.Lock()
	defer b.locks.deliveryRecord.Unlock()

	if b.encrypted {
		log.Fatal("cannot count references from encrypted device")
	}
	if b.devicePool.IsRevoked(address) || userID != b.currentUserID() {
		return 0
	}

	var total int64
	for _, rf := range referencedFrames {
		q := b.undeliveredQuery(rf.table, rf.frameType, address)
		switch rf.frameType {
		case typeGroupMessage:
			q = q.Where("group_messages.destination IN (?)", b.userGroupIDsSubquery(userID))
		case typeConfirmation:
			q = q.Where("confirmations.destination != ?", NilID)
		case typeReadReceipt:
			q = q.Where("read_receipts.destination != ?", NilID)
		}
		var n int64
		mustDB(q.Count(&n).Error, "database error counting references for sync device")
		total += n
	}
	return int(total)
}

func (b *Bounce) getReferenceOfferFor(address ID) *referenceOffer {
	b.locks.catchUp.Lock()
	defer b.locks.catchUp.Unlock()
	b.locks.deliveryRecord.Lock()
	defer b.locks.deliveryRecord.Unlock()

	if b.encrypted {
		log.Fatal("cannot generate reference offer from encrypted device")
	}
	userID, ok := b.peerOwner(address)
	if !ok {
		log.WithField("address", address).Warn("cannot generate reference offer for unknown device")
		return &referenceOffer{}
	}

	maxPerOffer := b.limits.getMaximumReferencesPerOffer()
	budget := maxPerOffer + 1
	references := []frameReference{}
	for _, rf := range referencedFrames {
		need := budget - len(references)
		if need <= 0 {
			break
		}
		references = append(references, rf.offer(b, address, userID, need)...)
	}

	incomplete := false
	if len(references) > maxPerOffer {
		references = references[:maxPerOffer]
		incomplete = true
	}
	return &referenceOffer{ID: NewID(), References: references, Incomplete: incomplete}
}

// ---- Shared SQL query builders for offer queries ----

func applyOfferLimit(q *gorm.DB, limit int) *gorm.DB {
	if limit > 0 {
		return q.Limit(limit)
	}
	return q
}

func (b *Bounce) undeliveredQuery(table string, frameType uint16, address ID) *gorm.DB {
	return b.database.
		Table(table).
		Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == "+table+".id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, frameType).
		Where("delivery_records.id IS NULL")
}

func (b *Bounce) userGroupIDsSubquery(userID ID) *gorm.DB {
	return b.database.Model(&group{}).Distinct().Select("groups.id").
		Joins("JOIN group_users ON group_users.group_id = groups.id").
		Where("group_users.user_id = ?", userID)
}

func (b *Bounce) userInvitedGroupIDsSubquery(userID ID) *gorm.DB {
	return b.database.Model(&group{}).Distinct().Select("id").
		Where("invites LIKE ?", "%"+userID.String()+"%")
}

func (b *Bounce) userOverlapUsersSubquery(userID ID) *gorm.DB {
	return b.database.Model(&user{}).Distinct().Select("users.id").
		Joins("JOIN group_users ON group_users.user_id = users.id").
		Where("group_users.group_id IN (?)", b.userGroupIDsSubquery(userID))
}

func (b *Bounce) deviceCustomScopesSubquery(address ID) *gorm.DB {
	return b.database.Model(&customScope{}).Distinct().Select("id").
		Where("devices LIKE ?", "%"+address.String()+"%")
}

func pluckOfferRefs(q *gorm.DB, col string, frameType uint16, limit int) []frameReference {
	var ids []ID
	mustDB(applyOfferLimit(q.Distinct(col), limit).Pluck(col, &ids).Error, "database error selecting frames for reference offer")
	refs := make([]frameReference, len(ids))
	for i, id := range ids {
		refs[i] = frameReference{FrameID: id, Type: frameType}
	}
	return refs
}

func (b *Bounce) getDirectMessagesToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	q := b.undeliveredQuery("direct_messages", typeDirectMessage, address).Order("direct_messages.saved_at asc")
	if userID != b.currentUserID() {
		q = q.Where("direct_messages.written_at >= ? AND direct_messages.xor = ?",
			time.Now().Add(-b.limits.getUndeliverableAfter()).Unix(),
			xor(userID, b.currentUserID()))
	}
	return pluckOfferRefs(q, "direct_messages.id", typeDirectMessage, limit)
}

func (b *Bounce) getGroupMessagesToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	oldest := int64(0)
	if userID != b.currentUserID() {
		oldest = time.Now().Add(-b.limits.getUndeliverableAfter()).Unix()
	}
	q := b.undeliveredQuery("group_messages", typeGroupMessage, address).
		Where("group_messages.written_at >= ? AND group_messages.destination IN (?)", oldest, b.userGroupIDsSubquery(userID)).
		Order("group_messages.saved_at asc")
	return pluckOfferRefs(q, "group_messages.id", typeGroupMessage, limit)
}

func (b *Bounce) getUpdateDMsToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	if userID == b.currentUserID() {
		return pluckOfferRefs(b.undeliveredQuery("update_dms", typeUpdateDM, address), "update_dms.id", typeUpdateDM, limit)
	}
	var unsent []updateDM
	mustDB(b.undeliveredQuery("update_dms", typeUpdateDM, address).
		Select("update_dms.*").
		Where("update_dms.target = ?", xor(userID, b.currentUserID())).
		Find(&unsent).Error, "database error selecting update DM for reference offer")
	refs := []frameReference{}
	for _, ud := range unsent {
		if ud.getScope(b.currentUserID()) == scopeSync {
			continue
		}
		refs = append(refs, frameReference{FrameID: ud.ID, Type: typeUpdateDM})
		if limit > 0 && len(refs) >= limit {
			break
		}
	}
	return refs
}

func (b *Bounce) getDevicesToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	q := b.undeliveredQuery("devices", typeDevice, address)
	if userID != b.currentUserID() {
		q = q.Where("devices.id != ? AND (devices.user_id = ? OR devices.user_id = ? OR devices.user_id IN (?))",
			address, b.currentUserID(), userID, b.userOverlapUsersSubquery(userID))
	}
	return pluckOfferRefs(q, "devices.id", typeDevice, limit)
}

func (b *Bounce) getAddUsersToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	q := b.undeliveredQuery("add_users", typeAddUser, address)
	if userID != b.currentUserID() {
		q = q.Where("add_users.xor = ?", xor(b.currentUserID(), userID))
	}
	return pluckOfferRefs(q, "add_users.id", typeAddUser, limit)
}

func (b *Bounce) getGroupCreationsToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	q := b.undeliveredQuery("group_creations", typeGroupCreation, address)
	if userID != b.currentUserID() {
		q = q.Joins("JOIN groups ON groups.id = group_creations.id").
			Joins("JOIN group_users ON groups.id = group_users.group_id JOIN users ON group_users.user_id = users.id").
			Where("group_users.user_id = ? OR groups.invites LIKE ?", userID, "%"+userID.String()+"%")
	}
	return pluckOfferRefs(q, "group_creations.id", typeGroupCreation, limit)
}

func (b *Bounce) getUpdateGroupsToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	if userID == b.currentUserID() {
		return pluckOfferRefs(b.undeliveredQuery("update_groups", typeUpdateGroup, address), "update_groups.id", typeUpdateGroup, limit)
	}

	var unsent []updateGroup
	mustDB(b.undeliveredQuery("update_groups", typeUpdateGroup, address).
		Preload(clause.Associations).
		Distinct().
		Select("update_groups.*").
		Joins("LEFT JOIN groups ON groups.id = update_groups.target").
		Joins("LEFT JOIN group_users ON update_groups.target = group_users.group_id").
		Where("(((group_users.user_id = ? OR groups.invites LIKE ?) AND update_groups.custom_scope == ?) OR update_groups.custom_scope IN (?))",
			userID, "%"+userID.String()+"%", NilID, b.deviceCustomScopesSubquery(address)).
		Find(&unsent).Error, "error selecting unsent update groups in reference offer")

	// Include applied history up through the user's latest departure from groups they left/rejected/were kicked from.
	var groupsUserLeft []ID
	mustDB(b.database.Model(&updateGroup{}).Distinct().Select("target").
		Where("applied = true AND custom_scope = ? AND (((type = ? OR type = ?) AND data = ?) OR (type = ? AND data = ? AND actor = ?))",
			NilID, updateGroupTypeRemoveUser, updateGroupTypeRevokeInvite, userID[:],
			updateGroupTypeRespondToInvite, []byte{rejectInvite}, userID).
		Find(&groupsUserLeft).Error, "error finding groups a user has left")

	for _, groupID := range groupsUserLeft {
		if b.userIsInGroup(groupID, userID) || b.isInvited(groupID, userID) {
			continue
		}
		var lastDeparture struct {
			ID        ID
			Actor     ID
			Timestamp int64
			SavedAt   int64
			RowID     int64 `gorm:"column:rowid"`
		}
		err := b.database.Table("update_groups").Select("id, actor, timestamp, saved_at, rowid").
			Where("applied = true AND custom_scope = ? AND target = ? AND (((type = ? OR type = ?) AND data = ?) OR (type = ? AND data = ? AND actor = ?))",
				NilID, groupID, updateGroupTypeRemoveUser, updateGroupTypeRevokeInvite, userID[:],
				updateGroupTypeRespondToInvite, []byte{rejectInvite}, userID).
			Order("timestamp desc, saved_at desc, rowid desc").
			Take(&lastDeparture).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			mustDB(err, "error looking up users last departure from group")
		}
		if lastDeparture.Actor == userID && b.frameIsDeliveredTo(lastDeparture.ID, typeUpdateGroup, address) {
			continue
		}
		var ugs []updateGroup
		mustDB(b.undeliveredQuery("update_groups", typeUpdateGroup, address).
			Select("update_groups.*").
			Where("update_groups.applied = true AND update_groups.custom_scope = ? AND update_groups.target = ? AND update_groups.timestamp <= ? AND update_groups.saved_at <= ? AND update_groups.rowid <= ?",
				NilID, groupID, lastDeparture.Timestamp, lastDeparture.SavedAt, lastDeparture.RowID).
			Find(&ugs).Error, "error getting update groups for departed user")
		unsent = append(unsent, ugs...)
	}

	// Include group blocks authored by this user.
	var blocks []updateGroup
	mustDB(b.undeliveredQuery("update_groups", typeUpdateGroup, address).
		Select("update_groups.*").
		Where("update_groups.actor = ? AND update_groups.type = ?", userID, updateGroupTypeBlock).
		Find(&blocks).Error, "error getting update group blocks for user")
	unsent = append(unsent, blocks...)

	refs := []frameReference{}
	included := make(map[ID]bool, len(unsent))
	for _, ug := range unsent {
		if included[ug.ID] || ug.getScope(b.currentUserID()) == scopeSync {
			continue
		}
		included[ug.ID] = true
		refs = append(refs, frameReference{FrameID: ug.ID, Type: typeUpdateGroup})
		if limit > 0 && len(refs) >= limit {
			break
		}
	}
	return refs
}

func (b *Bounce) getConfirmationsToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	q := b.undeliveredQuery("confirmations", typeConfirmation, address)
	if userID == b.currentUserID() {
		q = q.Where("confirmations.destination != ?", NilID)
	} else {
		q = q.Joins("JOIN update_groups ON update_groups.id == confirmations.update_group_id").
			Joins("LEFT JOIN group_users ON update_groups.target == group_users.group_id").
			Where("((group_users.user_id = ? AND confirmations.custom_scope == ?) OR confirmations.custom_scope IN (?))",
				userID, NilID, b.deviceCustomScopesSubquery(address))
	}
	return pluckOfferRefs(q, "confirmations.id", typeConfirmation, limit)
}

func (b *Bounce) getUpdateUsersToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	q := b.undeliveredQuery("update_users", typeUpdateUser, address)
	if userID != b.currentUserID() {
		q = q.Where("update_users.type NOT IN (?) AND (update_users.target = ? OR update_users.target = ? OR update_users.target IN (?))",
			[]uint16{updateUserTypeSetEncryptedDeviceName, updateUserTypeReplaceKeys},
			userID, b.currentUserID(), b.userOverlapUsersSubquery(userID))
	}
	return pluckOfferRefs(q, "update_users.id", typeUpdateUser, limit)
}

func (b *Bounce) getUpdateDevicesToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		if dev, ok := b.getDeviceByID(address); ok {
			if revoke, found := findOne[updateDevice](b.database, "target = ? AND type = ?", dev.ID, updateDeviceTypeRevoke); found {
				return []frameReference{{FrameID: revoke.ID, Type: typeUpdateDevice}}
			}
			return []frameReference{}
		}
	}
	q := b.undeliveredQuery("update_devices", typeUpdateDevice, address)
	if userID != b.currentUserID() {
		q = q.Where("update_devices.type IN (?, ?) AND (update_devices.author = ? OR update_devices.author = ? OR update_devices.author IN (?))",
			updateDeviceTypeRevoke, updateDeviceTypeAddListener,
			userID, b.currentUserID(), b.userOverlapUsersSubquery(userID))
	}
	return pluckOfferRefs(q, "update_devices.id", typeUpdateDevice, limit)
}

func (b *Bounce) getReadReceiptsToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	q := b.undeliveredQuery("read_receipts", typeReadReceipt, address)
	if userID == b.currentUserID() {
		q = q.Where("read_receipts.destination != ?", NilID)
	} else {
		q = q.Where("((read_receipts.target_type == ? AND read_receipts.destination = ?) OR (read_receipts.target_type = ? AND read_receipts.destination IN (?))) AND read_receipts.scope != ?",
			typeDirectMessage, userID, typeGroupMessage, b.userGroupIDsSubquery(userID), scopeSync)
	}
	return pluckOfferRefs(q, "read_receipts.id", typeReadReceipt, limit)
}

func (b *Bounce) getUpdateSettingsToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) || userID != b.currentUserID() {
		return []frameReference{}
	}
	return pluckOfferRefs(b.undeliveredQuery("update_settings", typeUpdateSettings, address), "update_settings.id", typeUpdateSettings, limit)
}

func (b *Bounce) getDraftsToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) || userID != b.currentUserID() {
		return []frameReference{}
	}
	return pluckOfferRefs(b.undeliveredQuery("drafts", typeDraft, address), "drafts.id", typeDraft, limit)
}

func (b *Bounce) getFilesToOffer(address, userID ID, limit int) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	q := b.undeliveredQuery("files", typeFile, address)
	if userID != b.currentUserID() {
		q = q.Where(`files.scope != ? AND (
			(files.scope == ? AND files.destination = ?) OR
			(files.scope = ? AND files.destination IN (?)) OR
			(files.scope = ? AND (files.destination IN (?) OR files.destination IN (?))) OR
			(files.scope == ? AND (files.author == ? OR files.author == ? OR files.author IN (?)))
		)`,
			scopeSync,
			scopeUser, xor(b.currentUserID(), userID),
			scopeGroup, b.userGroupIDsSubquery(userID),
			scopeGroupWithInvites, b.userGroupIDsSubquery(userID), b.userInvitedGroupIDsSubquery(userID),
			scopeGlobal, b.currentUserID(), userID, b.userOverlapUsersSubquery(userID),
		)
	}
	return pluckOfferRefs(q, "files.id", typeFile, limit)
}

// scopedChunkOfferRefs serves both chunk_offers and encrypted_chunk_offers using a single LEFT JOIN delivery_records pattern.
func (b *Bounce) scopedChunkOfferRefs(table string, frameType uint16, address, userID ID, limit int, includeMyProfileLocal bool) []frameReference {
	if b.devicePool.IsRevoked(address) {
		return []frameReference{}
	}
	if userID == b.currentUserID() {
		return pluckOfferRefs(b.undeliveredQuery(table, frameType, address), table+".id", frameType, limit)
	}

	var groupIDs, peerIDs, inviteIDs []ID
	b.database.Table("group_users").Where("user_id = ?", userID).Pluck("group_id", &groupIDs)
	if len(groupIDs) > 0 {
		b.database.Table("group_users").Where("group_id IN ?", groupIDs).Pluck("user_id", &peerIDs)
	}
	b.database.Model(&group{}).Where("invites LIKE ?", "%"+userID.String()+"%").Pluck("id", &inviteIDs)
	accessibleGroupIDs := append(append([]ID{}, groupIDs...), inviteIDs...)

	var allIDs []ID
	collect := func(q *gorm.DB) {
		var ids []ID
		q.Distinct(table+".id").Pluck(table+".id", &ids)
		allIDs = append(allIDs, ids...)
	}

	if includeMyProfileLocal {
		var myDevices []ID
		b.database.Model(&device{}).Where("user_id = ?", b.currentUserID()).Pluck("id", &myDevices)
		if len(myDevices) > 0 {
			collect(b.undeliveredQuery(table, frameType, address).
				Where(table+".location IN (?) AND "+table+".scope = ? AND "+table+".destination = ?", myDevices, scopeGlobal, b.currentUserID()))
		}
	}
	collect(b.undeliveredQuery(table, frameType, address).
		Where(table+".scope = ? AND "+table+".destination = ?", scopeUser, xor(userID, b.currentUserID())))
	if len(groupIDs) > 0 {
		collect(b.undeliveredQuery(table, frameType, address).
			Where(table+".scope = ? AND "+table+".destination IN ?", scopeGroup, groupIDs))
	}
	if len(accessibleGroupIDs) > 0 {
		collect(b.undeliveredQuery(table, frameType, address).
			Where(table+".scope = ? AND "+table+".destination IN ?", scopeGroupWithInvites, accessibleGroupIDs))
	}
	if len(peerIDs) > 0 {
		collect(b.undeliveredQuery(table, frameType, address).
			Where(table+".scope = ? AND ("+table+".author IN ? OR "+table+".author = ?)", scopeGlobal, peerIDs, b.currentUserID()))
	} else {
		collect(b.undeliveredQuery(table, frameType, address).
			Where(table+".scope = ? AND "+table+".author = ?", scopeGlobal, b.currentUserID()))
	}

	refs := []frameReference{}
	seen := make(map[ID]bool, len(allIDs))
	for _, id := range allIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		refs = append(refs, frameReference{FrameID: id, Type: frameType})
		if limit > 0 && len(refs) >= limit {
			break
		}
	}
	return refs
}

func (b *Bounce) getChunkOffersToOffer(address, userID ID, limit int) []frameReference {
	return b.scopedChunkOfferRefs("chunk_offers", typeChunkOffer, address, userID, limit, true)
}

func (b *Bounce) getEncryptedChunkOffersToOffer(address, userID ID, limit int) []frameReference {
	return b.scopedChunkOfferRefs("encrypted_chunk_offers", typeEncryptedChunkOffer, address, userID, limit, false)
}

func (b *Bounce) handleReferenceOffer(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	if b.devicePool.IsRevoked(peer) {
		return nil, false
	}

	var ro referenceOffer
	if err := unmarshalMsgpack(payload, &ro); err != nil {
		log.WithError(err).Error("error unmarshalling reference offer")
		return nil, false
	}

	encryptedPeer := b.isEncryptedDevice(peer)
	if len(ro.References) == 0 && !b.encrypted && encryptedPeer {
		b.noteSyncOfferReceived(peer, ro.MailboxGeneration)
		go b.sendAck(peer, typeReferenceOffer, ro.ID)
		b.getManagementKeyHash(peer)
		b.background(func() { b.sendEncryptedClearBefores(peer) })
		b.locks.referenceRequest.Lock()
		remaining := b.outstandingReferencesFrom(peer)
		b.locks.referenceRequest.Unlock()
		if remaining == 0 {
			b.noteSyncInboundComplete(peer)
		}
		b.scheduleSendReferences(peer)
		return nil, false
	}

	maxPerOffer := b.limits.getMaximumReferencesPerOffer()
	if len(ro.References) > maxPerOffer {
		log.WithFields(log.Fields{"peer": peer, "references": len(ro.References)}).Warn("reference offer names more frames than we will consider at once, ignoring the rest")
		ro.References = ro.References[:maxPerOffer]
	}
	if ro.Incomplete && len(ro.References) > 0 {
		b.setIncompleteOfferFrom(peer, true)
	}

	var hostReferences, otherReferences []frameReference
	for _, reference := range ro.References {
		if reference.Type == typeEncryptedFrame {
			hostReferences = append(hostReferences, reference)
		} else {
			otherReferences = append(otherReferences, reference)
		}
	}

	var refs, acks []frameReference
	if encryptedPeer && !b.encrypted {
		for _, reference := range hostReferences {
			if b.frameIsDeliveredTo(reference.FrameID, typeEncryptedFrame, peer) {
				acks = append(acks, reference)
			} else {
				refs = append(refs, reference)
			}
		}
	} else {
		refs, acks = b.processReferenceOffer(peer, otherReferences)
	}

	dropped := 0
	if len(refs) > 0 {
		dropped = b.loadReferenceOffer(peer, refs)
	}
	if !b.encrypted {
		b.noteSyncOfferReceived(peer, ro.MailboxGeneration)
	}
	if b.waitingForInitialSyncFrom() == peer && len(refs) > 0 {
		b.noteInitialSyncOffered(int(b.outstandingReferencesFrom(peer)))
		b.announceInitialSync(peer)
	}

	b.locks.referenceRequest.Lock()
	remaining := b.outstandingReferencesFrom(peer)
	b.locks.referenceRequest.Unlock()
	ackOffer := dropped == 0 || !b.isKnownReferencePeer(peer)
	requestNext := ro.Incomplete && len(acks) > 0 && remaining == 0 && dropped == 0
	if requestNext {
		b.setIncompleteOfferFrom(peer, false)
	}
	if ackOffer || len(acks) > 0 || requestNext {
		go func() {
			if ackOffer {
				b.sendAck(peer, typeReferenceOffer, ro.ID)
			}
			if len(acks) > 0 {
				b.sendDirect(peer, &ack{References: acks})
			}
			if requestNext {
				b.sendDirect(peer, requestReferenceOffer{})
			}
		}()
	}

	if !requestNext && !b.encrypted && !ro.Incomplete && dropped == 0 {
		if remaining == 0 {
			b.noteSyncInboundComplete(peer)
			if b.waitingForInitialSyncFrom() == peer {
				b.setWaitingForInitialSyncFrom(NilID)
				b.emit(InitialSyncComplete{})
			}
		}
		if encryptedPeer && len(refs) == 0 {
			b.scheduleSendReferences(peer)
		}
	}

	return nil, false
}

func (b *Bounce) processReferenceOffer(peer ID, offered []frameReference) ([]frameReference, []frameReference) {
	requests := []frameReference{}
	acks := []frameReference{}
	typesToIDs := referencedIDs(offered)

	b.locks.catchUp.Lock()
	if !b.isKnownReferencePeer(peer) {
		for _, frameType := range referencedTypes {
			for _, id := range typesToIDs[frameType] {
				requests = append(requests, frameReference{FrameID: id, Type: frameType})
			}
		}
		b.locks.catchUp.Unlock()
		return requests, acks
	}

	alreadyHave := []frameReference{}
	for _, frameType := range referencedTypes {
		missing, have := b.determineFramesAlreadyReceived(typesToIDs[frameType], frameType)
		requests = append(requests, missing...)
		alreadyHave = append(alreadyHave, have...)
	}
	b.locks.catchUp.Unlock()
	if len(alreadyHave) == 0 {
		return requests, acks
	}

	if b.isActiveSyncPeer(peer) {
		b.markFramesDelivered(alreadyHave, peer)
		return requests, alreadyHave
	}

	peerDev, hasPeerDev := b.getDeviceByID(peer)
	delivered := b.framesDeliveredTo(alreadyHave, peer)
	var remainingByType map[uint16][]frameReference
	for _, ref := range alreadyHave {
		if delivered[ref] {
			acks = append(acks, ref)
			continue
		}
		if remainingByType == nil {
			remainingByType = map[uint16][]frameReference{}
		}
		remainingByType[ref.Type] = append(remainingByType[ref.Type], ref)
	}

	if len(remainingByType) > 0 && hasPeerDev && peerDev.RevokedAt == 0 {
		b.locks.catchUp.Lock()
		b.locks.deliveryRecord.Lock()
		for frameType, refs := range remainingByType {
			rf, ok := referencedFramesByType[frameType]
			if !ok {
				continue
			}
			allowedIDs := map[ID]bool{}
			for _, offeredRef := range rf.offer(b, peer, peerDev.UserID, 0) {
				allowedIDs[offeredRef.FrameID] = true
			}
			for _, ref := range refs {
				if allowedIDs[ref.FrameID] {
					acks = append(acks, ref)
				}
			}
		}
		b.locks.deliveryRecord.Unlock()
		b.locks.catchUp.Unlock()
	}
	b.markFramesDelivered(acks, peer)
	return requests, acks
}

func (b *Bounce) determineFramesAlreadyReceived(offeredIDs []ID, frameType uint16) ([]frameReference, []frameReference) {
	dontHave := []frameReference{}
	alreadyHave := []frameReference{}
	if len(offeredIDs) == 0 {
		return dontHave, alreadyHave
	}
	table, ok := typeTable[frameType]
	if !ok {
		log.WithField("type", frameType).Warn("attempted to get frame that doesn't have database table")
		return dontHave, alreadyHave
	}

	existing := make(map[ID]bool, len(offeredIDs))
	forEachBatch(offeredIDs, catchUpMetadataBatchSize, func(batch []ID) {
		var found []ID
		mustDB(b.database.Table(table).Where("id IN ?", batch).Pluck("id", &found).Error, "database error getting frame to request or ack")
		for _, id := range found {
			existing[id] = true
		}
	})

	for _, id := range offeredIDs {
		ref := frameReference{FrameID: id, Type: frameType}
		if existing[id] {
			alreadyHave = append(alreadyHave, ref)
		} else {
			dontHave = append(dontHave, ref)
		}
	}
	return dontHave, alreadyHave
}
