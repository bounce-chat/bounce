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

type pendingOfferKey struct {
	peer    ID
	offerID ID
}

type pendingOfferAck struct {
	done      chan struct{}
	closed    bool
	acked     bool
	cancelled bool
}

type referenceState struct {
	referenceOfferStatesMutex        sync.Mutex
	referenceOfferStates             map[ID]*referenceOfferState
	incompleteOffersMutex            sync.Mutex
	incompleteOffers                 map[ID]bool
	pendingOfferAcksMutex            sync.Mutex
	pendingOfferAcks                 map[pendingOfferKey]*pendingOfferAck
	syncProgressMutex                sync.Mutex
	syncProgress                     map[ID]*peerSyncState
	syncCompleted                    bool
	syncDone                         chan struct{}
	referenceRetryScheduled          bool       // guarded by Bounce.locks.referenceRequest
	activeCatchUpPeers               map[ID]int // guarded by Bounce.locks.referenceRequest
	initialSync                      initialSyncState
	pendingCatchUpNotificationsMutex sync.Mutex
	pendingCatchUpNotifications      map[ID]*pendingCatchUpNotificationSet
}

func newReferenceState() *referenceState {
	return &referenceState{
		referenceOfferStates:        map[ID]*referenceOfferState{},
		incompleteOffers:            map[ID]bool{},
		pendingOfferAcks:            map[pendingOfferKey]*pendingOfferAck{},
		syncProgress:                map[ID]*peerSyncState{},
		syncDone:                    make(chan struct{}),
		activeCatchUpPeers:          map[ID]int{},
		pendingCatchUpNotifications: map[ID]*pendingCatchUpNotificationSet{},
	}
}

func (b *Bounce) registerPendingReferenceOffer(peer ID, offerID ID) <-chan struct{} {
	entry := &pendingOfferAck{done: make(chan struct{})}
	b.referenceState.pendingOfferAcksMutex.Lock()
	b.referenceState.pendingOfferAcks[pendingOfferKey{peer: peer, offerID: offerID}] = entry
	b.referenceState.pendingOfferAcksMutex.Unlock()
	return entry.done
}

func (b *Bounce) ackPendingReferenceOffer(peer ID, offerID ID) {
	key := pendingOfferKey{peer: peer, offerID: offerID}
	b.referenceState.pendingOfferAcksMutex.Lock()
	if entry, pending := b.referenceState.pendingOfferAcks[key]; pending {
		entry.acked = true
		if !entry.closed {
			entry.closed = true
			close(entry.done)
		}
	} else {
		log.WithFields(log.Fields{
			"peer": peer,
			"id":   offerID,
		}).Debug("ignoring ack for reference offer not in flight")
	}
	b.referenceState.pendingOfferAcksMutex.Unlock()
}

func (b *Bounce) cancelPendingReferenceOffers(peer ID) {
	b.referenceState.pendingOfferAcksMutex.Lock()
	for key, entry := range b.referenceState.pendingOfferAcks {
		if key.peer == peer && !entry.closed {
			entry.cancelled = true
			entry.closed = true
			close(entry.done)
		}
	}
	b.referenceState.pendingOfferAcksMutex.Unlock()
}

func (b *Bounce) consumePendingReferenceOfferAck(peer ID, offerID ID) bool {
	key := pendingOfferKey{peer: peer, offerID: offerID}
	b.referenceState.pendingOfferAcksMutex.Lock()
	entry, pending := b.referenceState.pendingOfferAcks[key]
	acked := pending && entry.acked
	if acked {
		delete(b.referenceState.pendingOfferAcks, key)
	}
	b.referenceState.pendingOfferAcksMutex.Unlock()
	return acked
}

func (b *Bounce) clearAndCheckCancelledReferenceOffer(peer ID, offerID ID) bool {
	key := pendingOfferKey{peer: peer, offerID: offerID}
	b.referenceState.pendingOfferAcksMutex.Lock()
	entry, pending := b.referenceState.pendingOfferAcks[key]
	cancelled := pending && entry.cancelled
	if pending {
		delete(b.referenceState.pendingOfferAcks, key)
	}
	b.referenceState.pendingOfferAcksMutex.Unlock()
	return cancelled
}

func (b *Bounce) clearPendingReferenceOffer(peer ID, offerID ID) {
	b.referenceState.pendingOfferAcksMutex.Lock()
	delete(b.referenceState.pendingOfferAcks, pendingOfferKey{peer: peer, offerID: offerID})
	b.referenceState.pendingOfferAcksMutex.Unlock()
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

func (b *Bounce) incompleteOfferFrom(peer ID) bool {
	b.referenceState.incompleteOffersMutex.Lock()
	defer b.referenceState.incompleteOffersMutex.Unlock()
	return b.referenceState.incompleteOffers[peer]
}

func (b *Bounce) setIncompleteOfferFrom(peer ID, incomplete bool) {
	b.referenceState.incompleteOffersMutex.Lock()
	defer b.referenceState.incompleteOffersMutex.Unlock()
	if incomplete {
		b.referenceState.incompleteOffers[peer] = true
	} else {
		delete(b.referenceState.incompleteOffers, peer)
	}
}

type referenceOfferState struct {
	sync.Mutex
	running bool
	pending bool
}

// A reference offer is a message sent to a newly connected device that provides the IDs of any frames that device
// should have, but that we didn't deliver to it.  Reference offers are delivery tracked using acks in order to
// support re-send logic, so they do have an ID even though they are only ever sent directly.
type referenceOffer struct {
	ID                ID
	References        []frameReference
	Incomplete        bool   // more frames than fit in one offer; ask again once these are handled
	MailboxGeneration uint64 // echoed from the peer's latest mailboxRequest on an encrypted host
}

// A requestReferenceOffer asks a peer for its next reference offer.  It is sent once an Incomplete offer has been
// drained, and the peer answers with a fresh offer that naturally leaves out everything delivered since.
type requestReferenceOffer struct{}

func (rro requestReferenceOffer) getType() uint16 {
	return typeRequestReferenceOffer
}

func (rro requestReferenceOffer) getPayload() []byte {
	return []byte{}
}

func (b *Bounce) handleRequestReferenceOffer(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	if b.encrypted {
		// An encrypted device's offers are of what it holds in the mailboxes the peer asked for
		go b.sendDirect(peer, b.hostOfferFor(peer))
		return nil, false
	}
	b.scheduleSendReferences(peer)
	return nil, false
}

func (ro *referenceOffer) getType() uint16 {
	return typeReferenceOffer
}

func (ro *referenceOffer) getPayload() []byte {
	bytes, err := msgpack.Marshal(ro)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal reference offer")
	}
	return bytes
}

func (b *Bounce) getReferenceOfferStateForPeer(peer ID) *referenceOfferState {
	b.referenceState.referenceOfferStatesMutex.Lock()
	defer b.referenceState.referenceOfferStatesMutex.Unlock()

	state, ok := b.referenceState.referenceOfferStates[peer]
	if !ok {
		state = &referenceOfferState{}
		b.referenceState.referenceOfferStates[peer] = state
	}

	return state
}

// scheduleSendReferences runs sendReferences as a tracked background task so Shutdown joins it.
func (b *Bounce) scheduleSendReferences(peer ID) {
	b.background(func() { b.sendReferences(peer) })
}

// sendReferences coalesces every trigger into one active run and at most one pending follow-up per peer. Calls made
// while a run is active return immediately instead of accumulating behind its retry loop.
func (b *Bounce) sendReferences(peer ID) {
	state := b.getReferenceOfferStateForPeer(peer)
	state.Lock()
	if state.running {
		state.pending = true
		state.Unlock()
		return
	}
	state.running = true
	state.Unlock()

	for {
		if b.lifecycle.shutdownStarted.Load() {
			state.Lock()
			state.pending = false
			state.running = false
			state.Unlock()
			return
		}
		b.sendReferenceOffer(peer)

		state.Lock()
		if state.pending && !b.lifecycle.shutdownStarted.Load() {
			state.pending = false
			state.Unlock()
		} else {
			state.pending = false
			state.running = false
			state.Unlock()
			return
		}
	}
}

func (b *Bounce) sendReferenceOffer(peer ID) {
	if b.lifecycle.shutdownStarted.Load() {
		return
	}
	if _, exists := b.currentUser(); !exists {
		// Our profile hasn't been setup yet, we have nothing to offer
		return
	}

	owner, known := b.peerOwner(peer)
	if !known {
		// We have nothing to offer a device that we don't know about
		return
	}
	if b.blockedUser(owner) {
		// Offer nothing to a blocked user's devices, encrypted ones included
		return
	}

	_, exists := b.getDeviceByID(b.localDeviceID)
	if !exists {
		// Our own device doesn't exist yet, we're probably going to be added as a new sync
		// device now.  In the meantime there's nothing to do.
		return
	}

	rd := b.getRemoteDevice(peer)
	if rd.connectedSockets() < 1 {
		// Can't send references to a device we're not connected to
		return
	}

	// An encrypted device stores sealed copies under random IDs and cannot match real frame IDs, so never send it
	// a plaintext referenceOffer (which would leak real frame IDs and types); push sealed catch-up batches directly.
	encryptedPeer := b.isEncryptedDevice(peer)
	if encryptedPeer {
		b.sendEncryptedUploadCatchUp(peer)
		return
	}

	// Reference offers are often sent when connections are interrupted and sockets might be disconnected
	// but not yet reporting errors.  It's important to ensure references are delivered, so we send them
	// until they are ack'd, then delete the delivery record since this isn't a stored frame.
	syncPeer := owner == b.currentUserID()
	giveUpTime := time.Now().Add(1 * time.Minute)
	for {
		if b.lifecycle.shutdownStarted.Load() || rd.connectedSockets() < 1 {
			return
		}

		// Generate a reference offer.  For contacts, stop here if there is nothing to offer; for our own
		// sync devices, still send an empty offer so a polling sibling knows immediately that we have
		// nothing waiting for it.
		referenceOffer := b.getReferenceOfferFor(peer)
		if len(referenceOffer.References) == 0 && !syncPeer {
			return
		}

		// Register the offer ID as in flight before sending so only its ack can complete it
		acked := b.registerPendingReferenceOffer(peer, referenceOffer.ID)
		b.sendDirect(peer, referenceOffer)

		// Wait for the offer ack, waking immediately when it arrives instead of sitting out the retry interval
		timer := time.NewTimer(b.limits.getReferenceRetryInterval())
		select {
		case <-acked:
			timer.Stop()
		case <-timer.C:
		case <-b.lifecycle.done:
			timer.Stop()
			b.clearPendingReferenceOffer(peer, referenceOffer.ID)
			return
		}

		if b.consumePendingReferenceOfferAck(peer, referenceOffer.ID) {
			if len(referenceOffer.References) == 0 {
				b.noteSyncOutboundComplete(peer)
			} else {
				b.noteSyncOfferAcked(peer)
			}
			return
		}
		if b.clearAndCheckCancelledReferenceOffer(peer, referenceOffer.ID) {
			return
		}

		// Stop attempting to deliver an offer after a timeout
		if time.Now().After(giveUpTime) {
			log.WithFields(log.Fields{
				"destination": peer,
			}).Warn("gave up attempting to deliver reference offer")
			return
		}
	}
}

func (b *Bounce) hasAnyReferencesFor(address ID) bool {
	userID, ok := b.peerOwner(address)
	if !ok {
		log.WithFields(log.Fields{
			"address": address,
		}).Warn("cannot generate reference offer for unknown device")
		return false
	}
	return b.hasAnyReferencesForUser(address, userID)
}

func (b *Bounce) hasAnyReferencesForUser(address ID, userID ID) bool {
	// Make sure we don't generate references while we're in the middle of handling a catch up,
	// in order to not generate incomplete references of update group histories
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

// countReferencesForSyncDevice counts all undelivered frames a newly paired or re-syncing
// sync device will receive, using SQL COUNT(*) queries so syncDeviceRequestAccepted can
// report the upfront progress denominator without loading every ID into memory.
func (b *Bounce) countReferencesForSyncDevice(address ID, userID ID) int {
	b.locks.catchUp.Lock()
	defer b.locks.catchUp.Unlock()
	b.locks.deliveryRecord.Lock()
	defer b.locks.deliveryRecord.Unlock()

	if b.encrypted {
		log.Fatal("cannot count references from encrypted device")
	}
	if b.devicePool.isRevoked(address) || userID != b.currentUserID() {
		return 0
	}

	var total int64
	for _, rf := range referencedFrames {
		q := b.database.
			Table(rf.table).
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == "+rf.table+".id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, rf.frameType).
			Where("delivery_records.id IS NULL")
		switch rf.frameType {
		case typeGroupMessage:
			q = q.Where(
				"group_messages.destination IN (?)",
				b.database.
					Model(&group{}).
					Distinct().
					Select("groups.id").
					Joins("JOIN group_users ON groups.id = group_users.group_id").
					Where("group_users.user_id = ?", userID),
			)
		case typeConfirmation:
			q = q.Where("confirmations.destination != ?", NilID)
		case typeReadReceipt:
			q = q.Where("read_receipts.destination != ?", NilID)
		}
		var n int64
		if err := q.Count(&n).Error; err != nil {
			log.WithFields(log.Fields{
				"table": rf.table,
				"error": err.Error(),
			}).Fatal("database error counting references for sync device")
		}
		total += n
	}
	return int(total)
}

func (b *Bounce) getReferenceOfferFor(address ID) *referenceOffer {
	// Make sure we don't generate references while we're in the middle of handling a catch up,
	// in order to not generate incomplete references of update group histories
	b.locks.catchUp.Lock()
	defer b.locks.catchUp.Unlock()
	b.locks.deliveryRecord.Lock()
	defer b.locks.deliveryRecord.Unlock()

	if b.encrypted {
		log.Fatal("cannot generate reference offer from encrypted device")
	}

	userID, ok := b.peerOwner(address)
	if !ok {
		log.WithFields(log.Fields{
			"address": address,
		}).Warn("cannot generate reference offer for unknown device")
		return &referenceOffer{}
	}

	// The registry order puts what everything else depends on first, so the first part of a large history is the
	// one worth having first.  Request one extra item beyond maximumReferencesPerOffer so we know whether more
	// frames remain without loading the entire database into memory.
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
	return &referenceOffer{
		ID:         NewID(),
		References: references,
		Incomplete: incomplete,
	}
}

func applyOfferLimit(q *gorm.DB, limit int) *gorm.DB {
	if limit > 0 {
		return q.Limit(limit)
	}
	return q
}

func (b *Bounce) getDirectMessagesToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	// All DMs we have sent to or received from this user in the past week
	var dms []directMessage
	if userID == b.currentUserID() {
		q := b.database.
			Select("direct_messages.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == direct_messages.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeDirectMessage).
			Where("delivery_records.id IS NULL").
			Order("direct_messages.saved_at asc")
		err := applyOfferLimit(q, limit).Find(&dms).Error
		if err != nil {
			log.WithFields(log.Fields{
				"peer":  address,
				"error": err.Error(),
			}).Fatal("error loading DMs for reference offer")
		}
	} else {
		q := b.database.
			Select("direct_messages.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == direct_messages.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeDirectMessage).
			Where(
				"delivery_records.id IS NULL AND direct_messages.written_at >= ? AND direct_messages.xor = ?",
				time.Now().Add(-b.limits.getUndeliverableAfter()).Unix(),
				xor(userID, b.currentUserID()),
			).
			Order("direct_messages.saved_at asc")
		err := applyOfferLimit(q, limit).Find(&dms).Error
		if err != nil {
			log.WithFields(log.Fields{
				"peer":  address,
				"error": err.Error(),
			}).Fatal("error loading DMs for reference offer")
		}
	}

	// Collect IDs from the DMs
	references := []frameReference{}
	for _, dm := range dms {
		references = append(references, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}
	return references
}

func (b *Bounce) getGroupMessagesToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	oldestAllowedMessage := int64(0)
	if userID != b.currentUserID() {
		oldestAllowedMessage = time.Now().Add(-b.limits.getUndeliverableAfter()).Unix()
	}

	// All group messages that this device's user is a part of that are less than a week old
	var gms []groupMessage
	q := b.database.
		Select("group_messages.id").
		Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == group_messages.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeGroupMessage).
		Where(
			"delivery_records.id IS NULL AND group_messages.written_at >= ? AND group_messages.destination IN (?)",
			oldestAllowedMessage,
			b.database.
				Model(&group{}).
				Distinct().
				Select("groups.id").
				Joins("JOIN group_users ON groups.id = group_users.group_id").
				Where("group_users.user_id = ?", userID),
		).
		Order("group_messages.saved_at asc")
	err := applyOfferLimit(q, limit).Find(&gms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"peer":  address,
			"error": err.Error(),
		}).Fatal("error loading group messages for reference offer")
	}

	references := []frameReference{}
	for _, gm := range gms {
		references = append(references, frameReference{FrameID: gm.ID, Type: typeGroupMessage})
	}
	return references
}

func (b *Bounce) getUpdateDMsToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentUpdateDMs []updateDM

	if userID == b.currentUserID() {
		// Select all update DMs from any DM
		q := b.database.
			Select("update_dms.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_dms.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateDM).
			Where("delivery_records.id IS NULL")
		err := applyOfferLimit(q, limit).Find(&unsentUpdateDMs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting update DM for reference offer")
		}
	} else {
		// Select updateDMs related to this user
		err := b.database.
			Select("update_dms.*").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_dms.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateDM).
			Where("update_dms.target = ? AND delivery_records.id IS NULL", xor(userID, b.currentUserID())).
			Find(&unsentUpdateDMs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting update DM for reference offer")
		}
	}

	references := []frameReference{}
	for _, ud := range unsentUpdateDMs {
		// Ignore sync scoped update DMs unless this is a sync device
		if userID != b.currentUserID() && ud.getScope(b.currentUserID()) == scopeSync {
			continue
		}
		references = append(references, frameReference{FrameID: ud.ID, Type: typeUpdateDM})
		if limit > 0 && len(references) >= limit {
			break
		}
	}

	return references
}

func (b *Bounce) getDevicesToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentDevices []device

	if userID == b.currentUserID() {
		// Sync devices can learn about any device we know about
		q := b.database.
			Select("devices.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == devices.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeDevice).
			Where("delivery_records.id IS NULL")
		err := applyOfferLimit(q, limit).Find(&unsentDevices).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting devices for reference offer")
		}
	} else {
		// Get any device that belongs to us or them, or any users that share a group with this user
		q := b.database.
			Distinct("devices.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == devices.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeDevice).
			Where(
				"devices.id != ? AND (devices.user_id = ? OR devices.user_id = ? OR devices.user_id IN (?)) AND delivery_records.id IS NULL",
				address,
				b.currentUserID(),
				userID,
				b.database.
					Model(&user{}).
					Distinct().
					Select("users.id").
					Joins("JOIN group_users ON group_users.user_id = users.id").
					Where(
						"group_users.group_id IN (?)",
						b.database.
							Model(&group{}).
							Distinct().
							Select("groups.id").
							Joins("JOIN group_users ON group_users.group_id = groups.id").
							Where("user_id = ?", userID),
					),
			)
		err := applyOfferLimit(q, limit).Find(&unsentDevices).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting devices for reference offer")
		}
	}

	references := []frameReference{}
	for _, dev := range unsentDevices {
		references = append(references, frameReference{FrameID: dev.ID, Type: typeDevice})
	}

	return references
}

func (b *Bounce) getAddUsersToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentAddUsers []addUser

	if userID == b.currentUserID() {
		q := b.database.
			Select("add_users.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == add_users.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeAddUser).
			Where("delivery_records.id IS NULL")
		err := applyOfferLimit(q, limit).Find(&unsentAddUsers).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting users for reference offer")
		}
	} else {
		q := b.database.
			Select("add_users.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == add_users.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeAddUser).
			Where("delivery_records.id IS NULL AND add_users.xor = ?", xor(b.currentUserID(), userID))
		err := applyOfferLimit(q, limit).Find(&unsentAddUsers).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting users for reference offer")
		}
	}

	references := []frameReference{}
	for _, au := range unsentAddUsers {
		references = append(references, frameReference{FrameID: au.ID, Type: typeAddUser})
	}

	return references
}

func (b *Bounce) getGroupCreationsToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentGroupCreations []groupCreation

	if userID == b.currentUserID() {
		// Our own devices should know everything we know, so they get every creation we still hold, including the
		// groups we have since left; the update history of those groups is already offered to them, and without the
		// creation it could not be verified
		q := b.database.
			Select("group_creations.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == group_creations.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeGroupCreation).
			Where("delivery_records.id IS NULL")
		err := applyOfferLimit(q, limit).Find(&unsentGroupCreations).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent group creations in reference offer")
		}
	} else {
		q := b.database.
			Distinct("group_creations.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == group_creations.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeGroupCreation).
			Joins("JOIN groups ON groups.id = group_creations.id").
			Joins("JOIN group_users ON groups.id = group_users.group_id JOIN users ON group_users.user_id = users.id").
			Where("delivery_records.id IS NULL AND (group_users.user_id = ? OR groups.invites LIKE ?)", userID, "%"+userID.String()+"%")
		err := applyOfferLimit(q, limit).Find(&unsentGroupCreations).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent group creations in reference offer")
		}
	}

	references := []frameReference{}
	for _, gc := range unsentGroupCreations {
		references = append(references, frameReference{FrameID: gc.ID, Type: typeGroupCreation})
	}

	return references
}

func (b *Bounce) getUpdateGroupsToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentUpdateGroups []updateGroup

	if userID == b.currentUserID() {
		q := b.database.
			Select("update_groups.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_groups.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateGroup).
			Where("delivery_records.id IS NULL")
		err := applyOfferLimit(q, limit).Find(&unsentUpdateGroups).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent update groups in reference offer")
		}
	} else {
		// Find all update groups for groups this user is in
		err := b.database.
			Preload(clause.Associations).
			Distinct().
			Select("update_groups.*").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_groups.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateGroup).
			Joins("LEFT JOIN groups ON groups.id = update_groups.target").
			Joins("LEFT JOIN group_users ON update_groups.target = group_users.group_id").
			Where(
				"delivery_records.id IS NULL AND (((group_users.user_id = ? OR groups.invites LIKE ?) AND update_groups.custom_scope == ?) OR update_groups.custom_scope IN (?))",
				userID,
				"%"+userID.String()+"%",
				NilID,
				b.database.
					Model(&customScope{}).
					Distinct().
					Select("id").
					Where("devices LIKE ?", "%"+address.String()+"%"),
			).
			Find(&unsentUpdateGroups).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent update groups in reference offer")
		}

		// Find all the groups this user has ever left, rejected, or been kicked from
		groupsUserLeft := []ID{}
		err = b.database.
			Model(&updateGroup{}).
			Distinct().
			Select("target").
			Where(
				"applied = true AND custom_scope = ? AND (((type = ? OR type = ?) AND data = ?) OR (type = ? AND data = ? AND actor = ?))",
				NilID,
				updateGroupTypeRemoveUser,
				updateGroupTypeRevokeInvite,
				userID[:],
				updateGroupTypeRespondToInvite,
				[]byte{rejectInvite},
				userID,
			).
			Find(&groupsUserLeft).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error finding groups a user has left")

		}
		for _, groupID := range groupsUserLeft {
			// Make sure they were not re-added to the group
			if b.userIsInGroup(groupID, userID) || b.isInvited(groupID, userID) {
				continue
			}

			// Find the user's latest applied departure from this group, including its local insertion order so a
			// future-dated departure cannot open the offer window to updates saved afterwards.  The departure rows
			// found a moment ago can be gone by now, for instance when the group was deleted in between, so not
			// finding one means there is nothing to offer rather than a broken database.
			var lastDeparture struct {
				ID        ID
				Actor     ID
				Timestamp int64
				SavedAt   int64
				RowID     int64 `gorm:"column:rowid"`
			}
			err := b.database.
				Table("update_groups").
				Select("id, actor, timestamp, saved_at, rowid").
				Where(
					"applied = true AND custom_scope = ? AND target = ? AND (((type = ? OR type = ?) AND data = ?) OR (type = ? AND data = ? AND actor = ?))",
					NilID,
					groupID,
					updateGroupTypeRemoveUser,
					updateGroupTypeRevokeInvite,
					userID[:],
					updateGroupTypeRespondToInvite,
					[]byte{rejectInvite},
					userID,
				).
				Order("timestamp desc, saved_at desc, rowid desc").
				Take(&lastDeparture).Error
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error looking up users last departure from group")
			}

			// If the user departed voluntarily and this device already has that departure, do not offer
			// earlier group updates without a group creation.
			if lastDeparture.Actor == userID && b.frameIsDeliveredTo(lastDeparture.ID, typeUpdateGroup, address) {
				continue
			}

			// Find all the undelivered applied update groups up until their last departure
			var ugs []updateGroup
			err = b.database.
				Select("update_groups.*").
				Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_groups.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateGroup).
				Where(
					"delivery_records.id IS NULL AND update_groups.applied = true AND update_groups.custom_scope = ? AND update_groups.target = ? AND update_groups.timestamp <= ? AND update_groups.saved_at <= ? AND update_groups.rowid <= ?",
					NilID,
					groupID,
					lastDeparture.Timestamp,
					lastDeparture.SavedAt,
					lastDeparture.RowID,
				).Find(&ugs).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error getting update groups for departed user")
			}

			// Include these update groups in the reference offer
			for _, ug := range ugs {
				unsentUpdateGroups = append(unsentUpdateGroups, ug)
			}
		}

		// Find all the groups this user has blocked, where we haven't delivered the block to this device
		var ugs []updateGroup
		err = b.database.
			Select("update_groups.*").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_groups.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateGroup).
			Where(
				"delivery_records.id IS NULL AND update_groups.actor = ? AND update_groups.type = ?",
				userID,
				updateGroupTypeBlock,
			).Find(&ugs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error getting update group blocks for user")
		}
		for _, ug := range ugs {
			unsentUpdateGroups = append(unsentUpdateGroups, ug)
		}
	}

	// Collect all these update groups into a set of references
	references := []frameReference{}
	included := map[ID]bool{}
	for _, ug := range unsentUpdateGroups {
		if _, ok := included[ug.ID]; ok {
			continue
		} else {
			included[ug.ID] = true
		}
		// Ignore sync scoped update groups unless this is a sync device
		if userID != b.currentUserID() && ug.getScope(b.currentUserID()) == scopeSync {
			continue
		}
		references = append(references, frameReference{FrameID: ug.ID, Type: typeUpdateGroup})
		if limit > 0 && len(references) >= limit {
			break
		}
	}

	return references
}

func (b *Bounce) getConfirmationsToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentConfirmations []confirmation
	if userID == b.currentUserID() {
		// Our own devices get every resolved confirmation we hold, excluding unresolved orphan early confirmations
		q := b.database.
			Select("confirmations.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == confirmations.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeConfirmation).
			Where("delivery_records.id IS NULL AND confirmations.destination != ?", NilID)
		err := applyOfferLimit(q, limit).Find(&unsentConfirmations).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent confirmations in reference offer")
		}
	} else {
		q := b.database.
			Distinct("confirmations.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == confirmations.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeConfirmation).
			Joins("JOIN update_groups ON update_groups.id == confirmations.update_group_id").
			Joins("LEFT JOIN group_users ON update_groups.target == group_users.group_id").
			Where(
				"delivery_records.id IS NULL AND ((group_users.user_id = ? AND confirmations.custom_scope == ?) OR confirmations.custom_scope IN (?))",
				userID,
				NilID,
				b.database.
					Model(&customScope{}).
					Distinct().
					Select("id").
					Where("devices LIKE ?", "%"+address.String()+"%"),
			)
		err := applyOfferLimit(q, limit).Find(&unsentConfirmations).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent confirmations in reference offer")
		}
	}

	references := []frameReference{}
	for _, c := range unsentConfirmations {
		references = append(references, frameReference{FrameID: c.ID, Type: typeConfirmation})
	}

	return references
}

func (b *Bounce) getUpdateUsersToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentUpdateUsers []updateUser

	if userID == b.currentUserID() {
		q := b.database.
			Distinct("update_users.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_users.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateUser).
			Where("delivery_records.id IS NULL")
		err := applyOfferLimit(q, limit).Find(&unsentUpdateUsers).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent update users in reference offer")
		}
	} else {
		q := b.database.
			Distinct("update_users.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_users.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateUser).
			Where(
				"update_users.type NOT IN (?) AND (update_users.target = ? OR update_users.target = ? OR update_users.target IN (?)) AND delivery_records.id IS NULL",
				[]uint16{updateUserTypeSetEncryptedDeviceName, updateUserTypeReplaceKeys},
				userID,
				b.currentUserID(),
				b.database.
					Model(&user{}).
					Distinct().
					Select("users.id").
					Joins("JOIN group_users ON group_users.user_id = users.id").
					Where(
						"group_users.group_id IN (?)",
						b.database.
							Model(&group{}).
							Distinct().
							Select("groups.id").
							Joins("JOIN group_users ON group_users.group_id = groups.id").
							Where("user_id = ?", userID),
					),
			)
		err := applyOfferLimit(q, limit).Find(&unsentUpdateUsers).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent update users in reference offer")
		}
	}

	references := []frameReference{}
	for _, uu := range unsentUpdateUsers {
		references = append(references, frameReference{FrameID: uu.ID, Type: typeUpdateUser})
	}

	return references
}

func (b *Bounce) getUpdateDevicesToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		dev, ok := b.getDeviceByID(address)
		if ok {
			var revoke updateDevice
			err := b.database.Where("target = ? AND type = ?", dev.ID, updateDeviceTypeRevoke).First(&revoke).Error
			if err != nil {
				log.WithFields(log.Fields{
					"peer":  address,
					"error": err.Error(),
				}).Error("error finding revoke update for revoked device")
				return []frameReference{}
			}
			return []frameReference{frameReference{
				FrameID: revoke.ID,
				Type:    typeUpdateDevice,
			}}
		}
	}

	var unsentUpdateDevices []updateDevice

	if userID == b.currentUserID() {
		q := b.database.
			Distinct("update_devices.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_devices.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateDevice).
			Where("delivery_records.id IS NULL")
		err := applyOfferLimit(q, limit).Find(&unsentUpdateDevices).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent update devices in reference offer")
		}
	} else {
		// Get global-scoped device updates (revocations and listener additions) using overlap scope
		q := b.database.
			Distinct("update_devices.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_devices.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateDevice).
			Where(
				"update_devices.type IN (?, ?) AND (update_devices.author = ? OR update_devices.author = ? OR update_devices.author IN (?)) AND delivery_records.id IS NULL",
				updateDeviceTypeRevoke,
				updateDeviceTypeAddListener,
				userID,
				b.currentUserID(),
				b.database.
					Model(&user{}).
					Distinct().
					Select("users.id").
					Joins("JOIN group_users ON group_users.user_id = users.id").
					Where(
						"group_users.group_id IN (?)",
						b.database.
							Model(&group{}).
							Distinct().
							Select("groups.id").
							Joins("JOIN group_users ON group_users.group_id = groups.id").
							Where("user_id = ?", userID),
					),
			)
		err := applyOfferLimit(q, limit).Find(&unsentUpdateDevices).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent update devices in reference offer")
		}
	}

	references := []frameReference{}
	for _, ud := range unsentUpdateDevices {
		references = append(references, frameReference{FrameID: ud.ID, Type: typeUpdateDevice})
	}

	return references
}

func (b *Bounce) getReadReceiptsToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentReadReceipts []readReceipt

	if userID == b.currentUserID() {
		q := b.database.
			Distinct("read_receipts.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == read_receipts.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeReadReceipt).
			Where("read_receipts.destination != ? AND delivery_records.id IS NULL", NilID)
		err := applyOfferLimit(q, limit).Find(&unsentReadReceipts).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent read receipts in reference offer")
		}
	} else {
		// read receipts where
		//	target type is direct message and destination is this device's user
		//	target type is group message and destination is any group this user is in
		//	either way, scope is not sync
		q := b.database.
			Distinct("read_receipts.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == read_receipts.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeReadReceipt).
			Where(
				"((read_receipts.target_type == ? AND read_receipts.destination = ?) OR (read_receipts.target_type = ? AND read_receipts.destination IN (?))) AND read_receipts.scope != ? AND delivery_records.id IS NULL",
				typeDirectMessage,
				userID,
				typeGroupMessage,
				b.database.
					Model(&group{}).
					Distinct().
					Select("groups.id").
					Joins("JOIN group_users ON group_users.group_id = groups.id").
					Where("user_id = ?", userID),
				scopeSync,
			)
		err := applyOfferLimit(q, limit).Find(&unsentReadReceipts).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting unsent read receipts in reference offer")
		}
	}

	references := []frameReference{}
	for _, rr := range unsentReadReceipts {
		references = append(references, frameReference{FrameID: rr.ID, Type: typeReadReceipt})
	}

	return references
}

func (b *Bounce) getUpdateSettingsToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	if userID != b.currentUserID() {
		return []frameReference{}
	}

	// Select all update settings that have not been delivered
	var unsentUpdateSettings []updateSettings
	q := b.database.
		Select("update_settings.id").
		Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_settings.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeUpdateSettings).
		Where("delivery_records.id IS NULL")
	err := applyOfferLimit(q, limit).Find(&unsentUpdateSettings).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error selecting update settings for reference offer")
	}

	references := []frameReference{}
	for _, ud := range unsentUpdateSettings {
		references = append(references, frameReference{FrameID: ud.ID, Type: typeUpdateSettings})
	}

	return references
}

func (b *Bounce) getFilesToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentFiles []file

	if userID == b.currentUserID() {
		// If this is a sync device, send all unsent files
		q := b.database.
			Select("files.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == files.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeFile).
			Where("delivery_records.id IS NULL")
		err := applyOfferLimit(q, limit).Find(&unsentFiles).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting files for reference offer")
		}
	} else {
		// If this is not a sync device, get all files where
		// 	scope is not sync AND
		// 	scope is user and the destination is this device's user OR
		// 	scope is group and the destination is a group that this device's user is in OR
		//	scope is group with invites and the destination is a group that this device's user is in OR it is a group that this device's user has been invited to OR
		// 	scope is global and the author is me or this device's user OR
		// 	scope is global and the author is someone who shares a group with this device's user
		q := b.database.
			Distinct("files.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == files.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeFile).
			Where(
				`
					delivery_records.id IS NULL AND files.scope != ? AND
					(
						(
							files.scope == ? AND files.destination = ?
						) OR (
							files.scope = ? AND files.destination IN (?)
						) OR (
							files.scope = ? AND (files.destination IN (?) OR files.destination IN (?))
						) OR (
							files.scope == ? AND (
								files.author == ? OR
								files.author == ? OR
								files.author IN (?)
							)
						)
					)`,
				scopeSync,
				scopeUser,
				xor(b.currentUserID(), userID),
				scopeGroup,
				b.database.
					Model(&group{}).
					Distinct().
					Select("groups.id").
					Joins("JOIN group_users ON group_users.group_id = groups.id").
					Where("user_id = ?", userID),
				scopeGroupWithInvites,
				b.database.
					Model(&group{}).
					Distinct().
					Select("groups.id").
					Joins("JOIN group_users ON group_users.group_id = groups.id").
					Where("user_id = ?", userID),
				b.database.
					Model(&group{}).
					Distinct().
					Select("id").
					Where("invites LIKE ?", "%"+userID.String()+"%"),
				scopeGlobal,
				b.currentUserID(),
				userID,
				b.database.
					Model(&user{}).
					Distinct().
					Select("users.id").
					Joins("JOIN group_users ON group_users.user_id = users.id").
					Where(
						"group_users.group_id IN (?)",
						b.database.
							Model(&group{}).
							Distinct().
							Select("groups.id").
							Joins("JOIN group_users ON group_users.group_id = groups.id").
							Where("user_id = ?", userID),
					),
			)
		err := applyOfferLimit(q, limit).Find(&unsentFiles).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting files for reference offer")
		}
	}

	references := []frameReference{}
	for _, f := range unsentFiles {
		references = append(references, frameReference{FrameID: f.ID, Type: typeFile})
	}

	return references
}

func (b *Bounce) getChunkOffersToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentChunkOffers []chunkOffer
	const undeliveredChunkOfferJoin = "LEFT JOIN delivery_records ON delivery_records.frame_id == chunk_offers.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?"

	if userID == b.currentUserID() {
		q := b.database.Model(&chunkOffer{}).
			Distinct("chunk_offers.id").
			Joins(undeliveredChunkOfferJoin, address, typeChunkOffer).
			Where("delivery_records.id IS NULL")
		applyOfferLimit(q, limit).Find(&unsentChunkOffers)
	} else {
		// Groups the user is in
		var groupIDs []ID
		b.database.Table("group_users").
			Where("user_id = ?", userID).
			Pluck("group_id", &groupIDs)

		// All the users in the groups this user is in
		var peerIDs []ID
		if len(groupIDs) > 0 {
			b.database.Table("group_users").
				Where("group_id IN ?", groupIDs).
				Pluck("user_id", &peerIDs)
		}

		// Groups that this user is invited to
		var groupInviteIDs []ID
		b.database.Model(&group{}).
			Where("invites LIKE ?", "%"+userID.String()+"%").
			Pluck("id", &groupInviteIDs)

		// All groups that the user has metadata access to
		allAccessibleGroupIDs := append(groupIDs, groupInviteIDs...)

		var myDevices []ID
		b.database.Model(&device{}).
			Where("user_id = ?", b.currentUserID()).
			Pluck("id", &myDevices)

		// Get all of the chunk offers for my profile images
		var globalProfileScoped []chunkOffer
		b.database.Model(&chunkOffer{}).
			Distinct("chunk_offers.id").
			Joins(undeliveredChunkOfferJoin, address, typeChunkOffer).
			Where("delivery_records.id IS NULL AND chunk_offers.location IN (?) AND chunk_offers.scope = ? AND chunk_offers.destination = ?", myDevices, scopeGlobal, b.currentUserID()).
			Find(&globalProfileScoped)
		unsentChunkOffers = append(unsentChunkOffers, globalProfileScoped...)

		// Get all the user scoped chunk offers for our xor
		var userScoped []chunkOffer
		b.database.Model(&chunkOffer{}).
			Distinct("chunk_offers.id").
			Joins(undeliveredChunkOfferJoin, address, typeChunkOffer).
			Where("delivery_records.id IS NULL AND chunk_offers.scope = ? AND chunk_offers.destination = ?", scopeUser, xor(userID, b.currentUserID())).
			Find(&userScoped)
		unsentChunkOffers = append(unsentChunkOffers, userScoped...)

		// Get the group scoped chunks for groups the user is a member of, and the group-with-invites scoped
		// chunks for any group they have metadata access to; an invitee may see the icon but not the attachments
		if len(groupIDs) > 0 {
			var groupScoped []chunkOffer
			b.database.Model(&chunkOffer{}).
				Distinct("chunk_offers.id").
				Joins(undeliveredChunkOfferJoin, address, typeChunkOffer).
				Where("delivery_records.id IS NULL AND chunk_offers.scope = ? AND chunk_offers.destination IN ?", scopeGroup, groupIDs).
				Find(&groupScoped)
			unsentChunkOffers = append(unsentChunkOffers, groupScoped...)
		}
		if len(allAccessibleGroupIDs) > 0 {
			var groupWithInvitesScoped []chunkOffer
			b.database.Model(&chunkOffer{}).
				Distinct("chunk_offers.id").
				Joins(undeliveredChunkOfferJoin, address, typeChunkOffer).
				Where("delivery_records.id IS NULL AND chunk_offers.scope = ? AND chunk_offers.destination IN ?", scopeGroupWithInvites, allAccessibleGroupIDs).
				Find(&groupWithInvitesScoped)
			unsentChunkOffers = append(unsentChunkOffers, groupWithInvitesScoped...)
		}

		// Get any overlap scoped offers
		var globalScoped []chunkOffer
		b.database.Model(&chunkOffer{}).
			Distinct("chunk_offers.id").
			Joins(undeliveredChunkOfferJoin, address, typeChunkOffer).
			Where("delivery_records.id IS NULL AND chunk_offers.scope = ? AND (chunk_offers.author IN ? OR chunk_offers.author = ?)", scopeGlobal, peerIDs, b.currentUserID()).
			Find(&globalScoped)
		unsentChunkOffers = append(unsentChunkOffers, globalScoped...)
	}

	references := []frameReference{}
	alreadyIn := map[ID]bool{}
	for _, co := range unsentChunkOffers {
		if _, in := alreadyIn[co.ID]; in {
			continue
		}
		references = append(references, frameReference{FrameID: co.ID, Type: typeChunkOffer})
		alreadyIn[co.ID] = true
		if limit > 0 && len(references) >= limit {
			break
		}
	}

	return references
}

func (b *Bounce) getDraftsToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	if userID != b.currentUserID() {
		return []frameReference{}
	}

	// Select all drafts that have not been delivered
	var unsentDrafts []draft
	q := b.database.
		Select("drafts.id").
		Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == drafts.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", address, typeDraft).
		Where("delivery_records.id IS NULL")
	err := applyOfferLimit(q, limit).Find(&unsentDrafts).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error selecting drafts for reference offer")
	}

	references := []frameReference{}
	for _, ud := range unsentDrafts {
		references = append(references, frameReference{FrameID: ud.ID, Type: typeDraft})
	}

	return references
}

func (b *Bounce) getEncryptedChunkOffersToOffer(address ID, userID ID, limit int) []frameReference {
	if b.devicePool.isRevoked(address) {
		return []frameReference{}
	}

	var unsentEncryptedChunkOffers []encryptedChunkOffer

	if userID == b.currentUserID() {
		var deliveredIDs []ID
		b.database.Model(&deliveryRecord{}).
			Where("destination = ? AND frame_type = ?", address, typeEncryptedChunkOffer).
			Pluck("frame_id", &deliveredIDs)

		// An empty NOT IN list renders as NOT IN (NULL), which matches nothing, so only add it when there is something to exclude
		query := b.database.Model(&encryptedChunkOffer{}).Distinct("id")
		if len(deliveredIDs) > 0 {
			query = query.Where("id NOT IN (?)", deliveredIDs)
		}
		query.Find(&unsentEncryptedChunkOffers)
	} else {
		// Groups the user is in
		var groupIDs []ID
		b.database.Table("group_users").
			Where("user_id = ?", userID).
			Pluck("group_id", &groupIDs)

		// All the users in the groups this user is in
		var peerIDs []ID
		if len(groupIDs) > 0 {
			b.database.Table("group_users").
				Where("group_id IN ?", groupIDs).
				Pluck("user_id", &peerIDs)
		}

		// Groups that this user is invited to
		var groupInviteIDs []ID
		b.database.Model(&group{}).
			Where("invites LIKE ?", "%"+userID.String()+"%").
			Pluck("id", &groupInviteIDs)

		// All groups that the user has metadata access to
		allAccessibleGroupIDs := append(groupIDs, groupInviteIDs...)

		// All delivered chunk offers
		var deliveredIDs []ID
		b.database.Model(&deliveryRecord{}).
			Where("destination = ? AND frame_type = ?", address, typeEncryptedChunkOffer).
			Pluck("frame_id", &deliveredIDs)

		if len(deliveredIDs) == 0 {
			// First, get all the user scoped chunk offers for our xor
			var userScoped []encryptedChunkOffer
			b.database.Model(&encryptedChunkOffer{}).
				Distinct("id").
				Where("scope = ? AND destination = ?", scopeUser, xor(userID, b.currentUserID())).
				Find(&userScoped)
			unsentEncryptedChunkOffers = append(unsentEncryptedChunkOffers, userScoped...)

			// Next, the group scoped chunks for groups the user is a member of, and the group-with-invites scoped
			// chunks for any group they have metadata access to
			var groupScoped []encryptedChunkOffer
			b.database.Model(&encryptedChunkOffer{}).
				Distinct("id").
				Where("scope = ? AND destination IN ?", scopeGroup, groupIDs).
				Find(&groupScoped)
			unsentEncryptedChunkOffers = append(unsentEncryptedChunkOffers, groupScoped...)
			var groupWithInvitesScoped []encryptedChunkOffer
			b.database.Model(&encryptedChunkOffer{}).
				Distinct("id").
				Where("scope = ? AND destination IN ?", scopeGroupWithInvites, allAccessibleGroupIDs).
				Find(&groupWithInvitesScoped)
			unsentEncryptedChunkOffers = append(unsentEncryptedChunkOffers, groupWithInvitesScoped...)

			// Lastly, get any overlap scoped offers
			var globalScoped []encryptedChunkOffer
			b.database.Model(&encryptedChunkOffer{}).
				Distinct("id").
				Where("scope = ? AND (author IN ? OR author = ?)", scopeGlobal, peerIDs, b.currentUserID()).
				Find(&globalScoped)
			unsentEncryptedChunkOffers = append(unsentEncryptedChunkOffers, globalScoped...)
		} else {
			// First, get all the user scoped chunk offers for our xor
			var userScoped []encryptedChunkOffer
			b.database.Model(&encryptedChunkOffer{}).
				Distinct("id").
				Where("id NOT IN (?) AND scope = ? AND destination = ?", deliveredIDs, scopeUser, xor(userID, b.currentUserID())).
				Find(&userScoped)
			unsentEncryptedChunkOffers = append(unsentEncryptedChunkOffers, userScoped...)

			// Next, the group scoped chunks for groups the user is a member of, and the group-with-invites scoped
			// chunks for any group they have metadata access to
			var groupScoped []encryptedChunkOffer
			b.database.Model(&encryptedChunkOffer{}).
				Distinct("id").
				Where("id NOT IN (?) AND scope = ? AND destination IN ?", deliveredIDs, scopeGroup, groupIDs).
				Find(&groupScoped)
			unsentEncryptedChunkOffers = append(unsentEncryptedChunkOffers, groupScoped...)
			var groupWithInvitesScoped []encryptedChunkOffer
			b.database.Model(&encryptedChunkOffer{}).
				Distinct("id").
				Where("id NOT IN (?) AND scope = ? AND destination IN ?", deliveredIDs, scopeGroupWithInvites, allAccessibleGroupIDs).
				Find(&groupWithInvitesScoped)
			unsentEncryptedChunkOffers = append(unsentEncryptedChunkOffers, groupWithInvitesScoped...)

			// Lastly, get any overlap scoped offers
			var globalScoped []encryptedChunkOffer
			b.database.Model(&encryptedChunkOffer{}).
				Distinct("id").
				Where("id NOT IN (?) AND scope = ? AND (author IN ? OR author = ?)", deliveredIDs, scopeGlobal, peerIDs, b.currentUserID()).
				Find(&globalScoped)
			unsentEncryptedChunkOffers = append(unsentEncryptedChunkOffers, globalScoped...)
		}
	}

	references := []frameReference{}
	alreadyIn := map[ID]bool{}
	for _, eco := range unsentEncryptedChunkOffers {
		if alreadyIn[eco.ID] {
			continue
		}
		references = append(references, frameReference{FrameID: eco.ID, Type: typeEncryptedChunkOffer})
		alreadyIn[eco.ID] = true
		if limit > 0 && len(references) >= limit {
			break
		}
	}

	return references
}

func (b *Bounce) handleReferenceOffer(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	if b.devicePool.isRevoked(peer) {
		return nil, false
	}

	// Unpack the offer
	var ro referenceOffer
	err := unmarshalMsgpack(payload, &ro)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling reference offer")
		return nil, false
	}

	encryptedPeer := b.isEncryptedDevice(peer)
	if len(ro.References) == 0 && !b.encrypted && encryptedPeer {
		// An encrypted device may send an empty reference offer in order to trigger the peer
		// to request the management key hash, so that the peer can check if the encrypted device needs
		// to be re-keyed.  An encrypted device answers a mailbox request with an offer even when it
		// has nothing for us, so this is not answered with another mailbox request.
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
		log.WithFields(log.Fields{
			"peer":       peer,
			"references": len(ro.References),
		}).Warn("reference offer names more frames than we will consider at once, ignoring the rest")
		ro.References = ro.References[:maxPerOffer]
	}
	// Only raise the incomplete-offer flag here; never clear an already-pending flag on an
	// out-of-order or retried earlier offer whose Incomplete bit was false.  The flag is cleared
	// once the peer's outstanding references drain and we request the next offer part (or on disconnect).
	if ro.Incomplete && len(ro.References) > 0 {
		b.setIncompleteOfferFrom(peer, true)
	}

	// References to frames stored on an encrypted device are opaque copy IDs.  We cannot tell from the outside whether
	// we already hold the frame inside one, so we request every copy this host has not delivered to us before, and
	// ack the ones it has.  Only an encrypted device we know of is taken up on such an offer, and an encrypted device
	// is never answered on non-copy references so it cannot probe which inner frames we hold.
	hostReferences := []frameReference{}
	otherReferences := []frameReference{}
	for _, reference := range ro.References {
		if reference.Type == typeEncryptedFrame {
			hostReferences = append(hostReferences, reference)
		} else {
			otherReferences = append(otherReferences, reference)
		}
	}

	var references, acks []frameReference
	if encryptedPeer && !b.encrypted {
		for _, reference := range hostReferences {
			if b.frameIsDeliveredTo(reference.FrameID, typeEncryptedFrame, peer) {
				acks = append(acks, reference)
			} else {
				references = append(references, reference)
			}
		}
	} else {
		references, acks = b.processReferenceOffer(peer, otherReferences)
	}

	// Inform the reference engine that this peer has these frames that we don't know about
	dropped := 0
	if len(references) > 0 {
		dropped = b.loadReferenceOffer(peer, references)
	}
	// Record offer receipt only after loadReferenceOffer has persisted any wanted references, so a
	// concurrent noteSyncInboundComplete cannot observe the new MailboxGeneration alongside 0 rows.
	if !b.encrypted {
		b.noteSyncOfferReceived(peer, ro.MailboxGeneration)
	}

	if b.waitingForInitialSyncFrom() == peer && len(references) > 0 {
		b.noteInitialSyncOffered(int(b.outstandingReferencesFrom(peer)))
		b.announceInitialSync(peer)
	}

	// Ack the offer unless we had to drop part of a known peer's offer for lack of room, in which case
	// leaving it unacked lets the sender's retry loop re-offer once capacity frees up.  Unknown peers
	// are always acked so they cannot probe table fullness.
	// Send the offer ack, any already-received frame acks, and any immediate next-offer request
	// sequentially so the sender receives the acks before rebuilding the next offer.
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
				b.sendDirect(peer, &ack{
					References: acks,
				})
			}
			if requestNext {
				b.sendDirect(peer, requestReferenceOffer{})
			}
		}()
	}

	// If this was the final offer and we have nothing left to pull from this peer, mark inbound sync
	// complete (and for an encrypted device, start uploading our own backlog now that we know what the host holds).
	if !requestNext && !b.encrypted && !ro.Incomplete && dropped == 0 {
		if remaining == 0 {
			b.noteSyncInboundComplete(peer)
			if b.waitingForInitialSyncFrom() == peer {
				b.setWaitingForInitialSyncFrom(NilID)
				b.emit(InitialSyncComplete{})
			}
		}
		if encryptedPeer && len(references) == 0 {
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
	peerIsKnown := b.isKnownReferencePeer(peer)
	if !peerIsKnown {
		for _, frameType := range referencedTypes {
			for _, id := range typesToIDs[frameType] {
				// If the device is unknown we request everything so that a random device isn't able
				// to determine what we already have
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
		// If we have nothing that is being offered, there's nothing to ack and we can make the request now
		return requests, acks
	}

	// Fast path for our own non-revoked sync devices: they are authorized to know about
	// every frame we hold, so we don't need to scan offer queries or re-check scope.
	if b.isActiveSyncPeer(peer) {
		acks = alreadyHave
		b.markFramesDelivered(acks, peer)
		return requests, acks
	}

	peerDev, hasPeerDev := b.getDeviceByID(peer)

	// Make sure that anything we ack to a contact is something this peer was allowed to offer us.
	// If not, they might be trying to figure out what we have.  First batch-check delivery_records
	// so already-delivered duplicates need no frame-table queries, then query only the specific
	// frame types still remaining (without the per-offer size cap).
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
		log.WithFields(log.Fields{
			"type": frameType,
		}).Warn("attempted to get frame that doesn't have database table")
		return dontHave, alreadyHave
	}

	existing := make(map[ID]bool, len(offeredIDs))
	for start := 0; start < len(offeredIDs); start += catchUpMetadataBatchSize {
		end := min(start+catchUpMetadataBatchSize, len(offeredIDs))
		var found []ID
		if err := b.database.Table(table).Where("id IN ?", offeredIDs[start:end]).Pluck("id", &found).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error getting frame to request or ack")
		}
		for _, id := range found {
			existing[id] = true
		}
	}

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
