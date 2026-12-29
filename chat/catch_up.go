package chat

import (
	"bytes"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

var catchUpMutex sync.Mutex

const defaultCatchUpPayloadBudget = 2 * 1024 * 1024

var catchUpPayloadBudget atomic.Int64

func currentCatchUpPayloadBudget() int {
	if budget := int(catchUpPayloadBudget.Load()); budget > 0 {
		return budget
	}
	return defaultCatchUpPayloadBudget
}

// A frame contains the ID, type, marshalled payload, and optional header signature of any other frame
type frame struct {
	ID               ID
	Type             uint16
	Payload          []byte
	SignatureVersion uint32
	SignatureData    []byte
}

// A catch up is a frame that is used to transport a set of frames that are chronologically ordered.  A catch up
// carries at most catchUpPayloadBudget bytes of frames; when what a peer asked for does not fit, the earliest frames
// are sent and Incomplete is set, and the peer asks again for the rest once it has handled these (see
// requestOutstandingReferencesFrom).  Staging this way keeps catch ups in order, since the next stage is only ever
// requested after the previous one was processed, and keeps every frame well under the size a peer will accept.
type catchUp struct {
	Frames     []frame
	Incomplete bool
	onComplete func()
}

func (cu *catchUp) getType() uint16 {
	return typeCatchUp
}

func (cu *catchUp) complete() {
	if cu.onComplete != nil {
		complete := cu.onComplete
		cu.onComplete = nil
		complete()
	}
}

func (b *Bounce) packCatchUp(sendables sortableCatchUpAbles) *catchUp {
	sort.Sort(sendables)
	cu := &catchUp{Frames: []frame{}}
	total := 0
	budget := currentCatchUpPayloadBudget()
	for _, br := range sendables {
		frameType, payload, sigVersion, sigData, ok := b.resolveWireFrame(br)
		if !ok {
			continue
		}
		size := len(payload) + len(sigData)
		if len(cu.Frames) > 0 && total+size > budget {
			cu.Incomplete = true
			break
		}
		cu.Frames = append(cu.Frames, frame{
			ID:               br.getID(),
			Type:             frameType,
			Payload:          payload,
			SignatureVersion: sigVersion,
			SignatureData:    sigData,
		})
		total += size
	}
	return cu
}

func (cu *catchUp) getPayload() []byte {
	bytes, err := msgpack.Marshal(cu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal catch up")
	}
	return bytes
}

const catchUpMetadataBatchSize = 500

type catchUpFrameMetadata struct {
	ID      ID
	Type    uint16
	SavedAt int64
}

type sortableCatchUpFrameMetadata []catchUpFrameMetadata

func (m sortableCatchUpFrameMetadata) Len() int {
	return len(m)
}
func (m sortableCatchUpFrameMetadata) Swap(i, j int) {
	m[i], m[j] = m[j], m[i]
}
func (m sortableCatchUpFrameMetadata) Less(i, j int) bool {
	if m[i].SavedAt == m[j].SavedAt {
		iOrder, iKnown := catchUpOrder[m[i].Type]
		jOrder, jKnown := catchUpOrder[m[j].Type]
		return iKnown && jKnown && iOrder < jOrder
	}
	return m[i].SavedAt < m[j].SavedAt
}

func loadCatchUpFrameMetadata(db *gorm.DB, table string, ids []ID) []catchUpFrameMetadata {
	metadata := make([]catchUpFrameMetadata, 0, len(ids))
	for start := 0; start < len(ids); start += catchUpMetadataBatchSize {
		end := min(start+catchUpMetadataBatchSize, len(ids))
		batch := []catchUpFrameMetadata{}
		if err := db.Table(table).Select("id, saved_at").Where("id IN ?", ids[start:end]).Scan(&batch).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error loading requested frame metadata")
		}
		metadata = append(metadata, batch...)
	}
	return metadata
}

// initialSyncState tracks an in-progress initial history sync from a single sync peer.
// Stored on referenceState so each engine instance owns its own sync lifecycle.
type initialSyncState struct {
	handleMutex  sync.Mutex // serializes handleCatchUp while importing initial history
	mutex        sync.Mutex // guards all fields below
	source       ID
	announced    bool
	total        int
	completed    int
	maxCompleted int
}

func (b *Bounce) waitingForInitialSyncFrom() ID {
	if b.referenceState == nil {
		return NilID
	}
	state := &b.referenceState.initialSync
	state.mutex.Lock()
	source := state.source
	state.mutex.Unlock()
	return source
}

func (b *Bounce) setWaitingForInitialSyncFrom(peer ID) {
	state := &b.referenceState.initialSync
	state.mutex.Lock()
	state.source = peer
	state.announced = false
	state.total = 0
	state.completed = 0
	state.maxCompleted = 0
	state.mutex.Unlock()
}

func (b *Bounce) announceInitialSync(peer ID) {
	state := &b.referenceState.initialSync
	state.mutex.Lock()
	if state.source != peer || state.announced {
		state.mutex.Unlock()
		return
	}
	state.announced = true
	state.mutex.Unlock()
	b.emit(InitialSyncStarting{})
}

func (b *Bounce) emitInitialSyncProgress(done, total int) {
	if total <= 0 {
		return
	}
	if done > total {
		done = total
	}
	state := &b.referenceState.initialSync
	state.mutex.Lock()
	if done < state.maxCompleted {
		done = state.maxCompleted
	} else {
		state.maxCompleted = done
	}
	if done > total {
		done = total
	}
	state.mutex.Unlock()
	b.emit(InitialSyncProgress{
		Completed: done,
		Total:     total,
	})
}

func (b *Bounce) endActiveCatchUp(peer ID) {
	referenceRequestMutex.Lock()
	if b.referenceState.activeCatchUpPeers[peer] <= 1 {
		delete(b.referenceState.activeCatchUpPeers, peer)
	} else {
		b.referenceState.activeCatchUpPeers[peer]--
	}
	referenceRequestMutex.Unlock()
}

func (b *Bounce) noteInitialSyncOffered(remaining int) {
	state := &b.referenceState.initialSync
	state.mutex.Lock()
	estimate := state.completed + remaining
	if estimate > state.total {
		state.total = estimate
	}
	state.mutex.Unlock()
}

func (b *Bounce) advanceInitialSyncCompleted(delta int) {
	if delta <= 0 {
		return
	}
	state := &b.referenceState.initialSync
	state.mutex.Lock()
	state.completed += delta
	done := state.completed
	total := state.total
	state.mutex.Unlock()
	if total > 0 {
		b.emitInitialSyncProgress(done, total)
	}
}

func (b *Bounce) handleCatchUp(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	if b.waitingForInitialSyncFrom() == peer {
		b.announceInitialSync(peer)

		b.referenceState.initialSync.handleMutex.Lock()
		defer b.referenceState.initialSync.handleMutex.Unlock()
	}

	// Unmarshal the catch up
	var cu catchUp
	err := unmarshalMsgpack(payload, &cu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling catch up")
		return nil, false
	}

	// On an encrypted device, frames arrive as sealed encryptedFrame copies pushed directly in upload catch-ups.
	if b.encrypted {
		for _, fr := range cu.Frames {
			b.handleEncryptedFrame(peer, fr.Payload, nil, true)
		}
		return nil, false
	}

	b.applyCatchUp(peer, cu, nil)
	return nil, false
}

// applyCatchUp replays the frames of a catch up through their handlers and does everything that follows from them.
// A catch up served by an encrypted device arrives sealed (see handleEncryptedCatchUp); once opened it is applied
// here like any other, with hostCopies naming, by position, the ID the host knows each frame's copy by.  Those copy
// IDs are what the host is acked with and what the reference engine tracks for it, so the IDs and types of the
// frames inside are never sent back to the host.
func (b *Bounce) applyCatchUp(peer ID, cu catchUp, hostCopies []ID) {
	fromHost := hostCopies != nil

	// Check if we're aware of the peer identity before processing this catch up.  If we don't know
	// who this device belongs to, we should be able to learn after handling all of the frames inside
	// it and we'll want to check to make sure that happened.
	dev, deviceExists := b.getDeviceByID(peer)
	encryptedDeviceCacheMutex.Lock()
	_, encrypted := encryptedDeviceCache[peer]
	encryptedDeviceCacheMutex.Unlock()

	// Do not allow catch ups from blocked users
	if b.peerIsBlocked(peer) {
		return
	}

	// Keep track of things that are impacted by this catch up
	groupsToUpdateConsensus := map[ID]bool{}
	groupFramesToReference := map[ID][]broadcastable{}
	usersToUpdate := map[ID]bool{}
	dmsToUpdate := map[ID]bool{}
	devicesToReference := map[ID]bool{}
	settingsUpdated := false
	draftsUpdated := false
	devicesToUpdate := map[ID]bool{}

	// Keep track of frames that will be shared with the UI in a BulkUpdate after everything else is processed
	gmsToDisplay := []*groupMessage{}
	dmsToDisplay := []*directMessage{}
	rrsToDisplay := []*readReceipt{}

	// Collect handled frames; acks and reference-engine cleanup run after writeGroupConsensus so
	// frames of a group rejected/deleted by consensus are refused instead of acked across peers.
	// When fromHost is true, hostCopy keeps the opaque copy ID paired with each frame so the host is
	// only ever acked or refused by copy ID, never by the inner frame's ID or type.
	type handledCatchUpRef struct {
		ref      frameReference
		hostCopy ID
		groupID  ID
	}
	handledRefs := make([]handledCatchUpRef, 0, len(cu.Frames))

	// Process identity, settings, and group consensus frames before devices, device updates, and
	// dependent content frames in the same catch-up so group-introduced users, membership,
	// clear-before, permissions, and revocations have settled before dependent frames are judged.
	// Keep each frame paired with its hostCopy ID when partitioning across phases.
	type orderedCatchUpItem struct {
		fr       frame
		hostCopy ID
	}
	var identityAndGroupFrames []orderedCatchUpItem
	var updateGroupFrames []orderedCatchUpItem
	var deviceUpdateFrames []orderedCatchUpItem
	var confirmationFrames []orderedCatchUpItem
	var contentFrames []orderedCatchUpItem
	hasUserIntroducingFrames := false
	hasDeviceFrames := false
	for i, fr := range cu.Frames {
		var copyID ID
		if fromHost {
			copyID = hostCopies[i]
		}
		item := orderedCatchUpItem{fr: fr, hostCopy: copyID}
		switch fr.Type {
		case typeAddUser, typeGroupCreation:
			hasUserIntroducingFrames = true
			identityAndGroupFrames = append(identityAndGroupFrames, item)
		case typeUpdateGroup:
			hasUserIntroducingFrames = true
			updateGroupFrames = append(updateGroupFrames, item)
		case typeDevice:
			hasDeviceFrames = true
			identityAndGroupFrames = append(identityAndGroupFrames, item)
		case typeUpdateSettings:
			identityAndGroupFrames = append(identityAndGroupFrames, item)
		case typeUpdateDevice:
			deviceUpdateFrames = append(deviceUpdateFrames, item)
		case typeConfirmation:
			confirmationFrames = append(confirmationFrames, item)
		default:
			contentFrames = append(contentFrames, item)
		}
	}
	// Run group creations (and identity frames) before updateGroups, and process updateGroups in
	// canonical (Timestamp, ID) order so invites always precede updates by the invited user even
	// when a peer's saved_at timestamps tie within the same second.
	if len(updateGroupFrames) > 1 {
		type updateGroupTimestampPeek struct {
			Timestamp int64
		}
		timestamps := make([]int64, len(updateGroupFrames))
		for i, item := range updateGroupFrames {
			var ug updateGroupTimestampPeek
			if err := unmarshalMsgpack(item.fr.Payload, &ug); err == nil {
				timestamps[i] = ug.Timestamp
			}
		}
		indices := make([]int, len(updateGroupFrames))
		for i := range indices {
			indices[i] = i
		}
		sort.SliceStable(indices, func(i, j int) bool {
			ti, tj := timestamps[indices[i]], timestamps[indices[j]]
			if ti != tj {
				return ti < tj
			}
			return bytes.Compare(updateGroupFrames[indices[i]].fr.ID[:], updateGroupFrames[indices[j]].fr.ID[:]) < 0
		})
		sorted := make([]orderedCatchUpItem, len(updateGroupFrames))
		for i, idx := range indices {
			sorted[i] = updateGroupFrames[idx]
		}
		updateGroupFrames = sorted
	}
	identityAndGroupFrames = append(identityAndGroupFrames, updateGroupFrames...)

	// Handle each frame in the catch up using its handler
	handlers := b.getHandlers(b.encrypted)
	frameCount := len(cu.Frames)
	isInitialSync := b.waitingForInitialSyncFrom() == peer
	knownRemaining := frameCount
	referenceRequestMutex.Lock()
	b.referenceState.activeCatchUpPeers[peer]++
	if isInitialSync {
		// Floor the remaining-work estimate by the currently tracked outstanding references
		// so progress stays monotonic even if the upfront count was omitted or exceeded.
		if outstanding := int(b.outstandingReferencesFrom(peer)); outstanding > knownRemaining {
			knownRemaining = outstanding
		}
	}
	referenceRequestMutex.Unlock()
	catchUpMutex.Lock()
	var syncChunkStart, syncTotal int
	if isInitialSync {
		state := &b.referenceState.initialSync
		state.mutex.Lock()
		syncChunkStart = state.completed
		if syncChunkStart+knownRemaining > state.total {
			state.total = syncChunkStart + knownRemaining
		}
		syncTotal = state.total
		state.mutex.Unlock()
	}
	progressMod := 1
	if syncTotal > 1000 {
		progressMod = syncTotal / 1000
	} else if frameCount > 1000 {
		progressMod = frameCount / 1000
	}
	deliveredRefs := make([]frameReference, 0, frameCount)
	var progressedRefs int64
	progressedInLoop := 0
	const (
		phaseIdentityAndGroups = iota
		phaseDeferredIdentity
		phaseDeviceUpdates
		phaseConfirmations
		phaseContent
		catchUpPhaseCount
	)
	var deferredIdentityFrames []orderedCatchUpItem
	newDeviceIDs := []ID{}
	confirmationGroups := map[ID]bool{}
	for phase := 0; phase < catchUpPhaseCount; phase++ {
		var phaseItems []orderedCatchUpItem
		switch phase {
		case phaseIdentityAndGroups:
			phaseItems = identityAndGroupFrames
		case phaseDeferredIdentity:
			phaseItems = deferredIdentityFrames
		case phaseDeviceUpdates:
			phaseItems = deviceUpdateFrames
		case phaseConfirmations:
			phaseItems = confirmationFrames
		case phaseContent:
			phaseItems = contentFrames
		}
		for _, item := range phaseItems {
			fr := item.fr
			refusedID, refusedType := fr.ID, fr.Type
			if fromHost {
				refusedID, refusedType = item.hostCopy, typeEncryptedFrame
			}
			if _, present := allowedCatchUpFrames[fr.Type]; !present {
				log.WithFields(log.Fields{
					"frame_type": fr.Type,
					"peer":       peer,
				}).Warn("ignoring frame in catch up with a type that is not allowed in catch ups")
				if r := b.refuseReference(peer, refusedID, refusedType); r > 0 {
					progressedRefs += r
					progressedInLoop += int(r)
					if isInitialSync && syncTotal > 0 && (syncChunkStart+progressedInLoop)%progressMod == 0 {
						b.emitInitialSyncProgress(syncChunkStart+progressedInLoop, syncTotal)
					}
				}
				continue
			}

			handler, ok := handlers[fr.Type]
			if !ok {
				log.WithFields(log.Fields{
					"peer": peer,
					"type": fr.Type,
				}).Warn("peer sent a catch up frame type that doesn't have a handler")
				if r := b.refuseReference(peer, refusedID, refusedType); r > 0 {
					progressedRefs += r
					progressedInLoop += int(r)
					if isInitialSync && syncTotal > 0 && (syncChunkStart+progressedInLoop)%progressMod == 0 {
						b.emitInitialSyncProgress(syncChunkStart+progressedInLoop, syncTotal)
					}
				}
				continue
			}
			sig, sigOK, unknownAlgo := b.resolveIncomingSignature(fr.Type, fr.SignatureVersion, fr.Payload, fr.SignatureData, true)
			if !sigOK {
				if unknownAlgo {
					// Unknown signature algorithm: drop without acking or refusing so the peer re-offers after upgrade.
					continue
				}
				if r := b.refuseReference(peer, refusedID, refusedType); r > 0 {
					progressedRefs += r
					progressedInLoop += int(r)
					if isInitialSync && syncTotal > 0 && (syncChunkStart+progressedInLoop)%progressMod == 0 {
						b.emitInitialSyncProgress(syncChunkStart+progressedInLoop, syncTotal)
					}
				}
				continue
			}

			br, firstTimeSeeing := handler(peer, fr.Payload, sig, true)
			if br == nil {
				// A device frame for a group- or addUser-introduced user (or an addUser signed by a
				// device frame later in the same catch-up) may arrive before its dependency settles;
				// retry it once in phaseDeferredIdentity before refusing.
				if phase == phaseIdentityAndGroups && ((fr.Type == typeDevice && hasUserIntroducingFrames) || (fr.Type == typeAddUser && hasDeviceFrames)) {
					deferredIdentityFrames = append(deferredIdentityFrames, item)
					continue
				}
				log.WithFields(log.Fields{
					"id":   fr.ID,
					"type": fr.Type,
				}).Debug("handler for frame in catch up did not return broadcastable")
				if r := b.refuseReference(peer, refusedID, refusedType); r > 0 {
					progressedRefs += r
					progressedInLoop += int(r)
					if isInitialSync && syncTotal > 0 && (syncChunkStart+progressedInLoop)%progressMod == 0 {
						b.emitInitialSyncProgress(syncChunkStart+progressedInLoop, syncTotal)
					}
				}
				continue
			}
			if firstTimeSeeing {
				progressedInLoop++
				if isInitialSync && syncTotal > 0 && (syncChunkStart+progressedInLoop)%progressMod == 0 {
					b.emitInitialSyncProgress(syncChunkStart+progressedInLoop, syncTotal)
				}
				if fr.Type == typeDevice {
					if savedDev, ok := br.(*device); ok {
						newDeviceIDs = append(newDeviceIDs, savedDev.ID)
					}
				}
			}
			ref := frameReference{FrameID: br.getID(), Type: br.getType()}
			deliveredRefs = append(deliveredRefs, ref)
			frameScope := br.getScope(b.currentUserID())
			refGroupID := NilID
			if fr.Type == typeGroupCreation || fr.Type == typeUpdateGroup || fr.Type == typeConfirmation || frameScope == scopeGroup || frameScope == scopeGroupWithInvites {
				refGroupID = br.getDestination(b.currentUserID())
			}
			handledRefs = append(handledRefs, handledCatchUpRef{
				ref:      ref,
				hostCopy: item.hostCopy,
				groupID:  refGroupID,
			})
			log.WithFields(log.Fields{
				"id":   br.getID(),
				"type": br.getType(),
				"peer": peer,
			}).Debug("handling frame inside a catch up")

			// Keep track of any device we would broadcast this to so that we can reference them.
			// Defer group-scoped frames until after writeGroupConsensus confirms the group is live and we
			// are a member or invitee, so replayed/deleted groups never spread onward to other devices.
			if frameScope == scopeGroup || frameScope == scopeGroupWithInvites {
				dstGroup := br.getDestination(b.currentUserID())
				groupFramesToReference[dstGroup] = append(groupFramesToReference[dstGroup], br)
			} else {
				destinations := b.getBroadcastScope(br, true)
				for _, dst := range destinations {
					if dst == peer {
						continue
					}
					devicesToReference[dst] = true
				}
			}

			// Track any follow up actions we need to take on these frames after this phase or catch up completes
			switch fr.Type {
			case typeUpdateGroup:
				groupsToUpdateConsensus[br.getDestination(b.currentUserID())] = true
			case typeConfirmation:
				dstGroup := br.getDestination(b.currentUserID())
				groupsToUpdateConsensus[dstGroup] = true
				confirmationGroups[dstGroup] = true
			case typeGroupCreation:
				groupsToUpdateConsensus[br.getDestination(b.currentUserID())] = true
			case typeUpdateUser:
				usersToUpdate[br.getAuthor()] = true
			case typeUpdateDM:
				dmsToUpdate[br.getDestination(b.currentUserID())] = true
			case typeUpdateSettings:
				settingsUpdated = true
			case typeUpdateDevice:
				devicesToUpdate[br.getDestination(b.currentUserID())] = true
			case typeGroupMessage:
				if firstTimeSeeing {
					gm, ok := br.(*groupMessage)
					if !ok {
						log.WithFields(log.Fields{
							"id": br.getID(),
						}).Warn("group message handler returned broadcastable that is not group message")
						continue
					}
					gmsToDisplay = append(gmsToDisplay, gm)
				}
			case typeDirectMessage:
				if firstTimeSeeing {
					dm, ok := br.(*directMessage)
					if !ok {
						log.WithFields(log.Fields{
							"id": br.getID(),
						}).Warn("direct message handler returned broadcastable that is not direct message")
						continue
					}
					dmsToDisplay = append(dmsToDisplay, dm)
				}
			case typeReadReceipt:
				if firstTimeSeeing {
					rr, ok := br.(*readReceipt)
					if !ok {
						log.WithFields(log.Fields{
							"id": br.getID(),
						}).Warn("read receipt handler returned broadcastable that is not read receipt")
						continue
					}
					rrsToDisplay = append(rrsToDisplay, rr)
				}
			case typeDraft:
				draftsUpdated = true
			}
		}

		switch phase {
		case phaseIdentityAndGroups:
			if settingsUpdated {
				b.updateSettingsState()
			}
			b.settleCatchUpGroupConsensus(groupsToUpdateConsensus, true)
		case phaseDeferredIdentity:
			if len(newDeviceIDs) > 0 {
				var affectedGroups []ID
				err := b.database.Table("update_groups").
					Distinct("target").
					Where("signer IN ?", newDeviceIDs).
					Find(&affectedGroups).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error looking up update groups for newly added devices")
				}
				if len(affectedGroups) > 0 {
					reloadGroups := map[ID]bool{}
					for _, gid := range affectedGroups {
						reloadGroups[gid] = true
						groupsToUpdateConsensus[gid] = true
					}
					b.settleCatchUpGroupConsensus(reloadGroups, true)
				}
			}
		case phaseDeviceUpdates:
			for deviceID := range devicesToUpdate {
				b.updateDeviceState(deviceID)
			}
			if settingsUpdated && len(devicesToUpdate) > 0 {
				b.updateSettingsState()
			}
		case phaseConfirmations:
			b.settleCatchUpGroupConsensus(confirmationGroups, true)
		}
	}

	b.markFramesDelivered(deliveredRefs, peer)

	preparingEmitted := false
	if isInitialSync {
		if progressedInLoop > 0 {
			b.emitInitialSyncProgress(syncChunkStart+progressedInLoop, syncTotal)
		}
		if !cu.Incomplete && !b.incompleteOfferFrom(peer) {
			preparingEmitted = true
			b.emit(InitialSyncPreparing{})
		}
	}

	for userID := range usersToUpdate {
		b.updateUserState(userID)
	}

	for userID := range dmsToUpdate {
		b.updateDMState(userID)
	}

	if draftsUpdated {
		draftMutex.Lock()
		for _, d := range draftCache {
			b.emit(SetDraft{Draft: Draft{Thread: d.Thread, Text: d.Text}})
		}
		draftMutex.Unlock()
		b.syncDrafts()
	}

	// Determine which updated groups were rejected/deleted by consensus so their frames are refused
	// for this peer rather than acked across all peers (preventing a peer serving an incomplete
	// history from causing us to ack away a complete re-offer from another peer).
	rejectedGroups := map[ID]bool{}
	for groupID := range groupsToUpdateConsensus {
		if !b.haveGroupCreation(groupID) {
			rejectedGroups[groupID] = true
		}
	}
	catchUpMutex.Unlock()

	a := &ack{}
	hostAck := &ack{}
	referenceRequestMutex.Lock()
	for _, h := range handledRefs {
		if h.groupID != NilID && rejectedGroups[h.groupID] {
			if fromHost {
				progressedRefs += b.refuseReference(peer, h.hostCopy, typeEncryptedFrame)
			} else {
				progressedRefs += b.refuseReference(peer, h.ref.FrameID, h.ref.Type)
			}
			continue
		}
		a.References = append(a.References, h.ref)
		if fromHost {
			hostAck.References = append(hostAck.References, frameReference{FrameID: h.hostCopy, Type: typeEncryptedFrame})
			b.recordHostDelivery(peer, h.hostCopy)
		}
	}
	completedPeers, drained := b.loadCatchUp(peer, a.References)
	if fromHost {
		hostCompleted, hostDrained := b.loadCatchUp(peer, hostAck.References)
		completedPeers = append(completedPeers, hostCompleted...)
		progressedRefs += hostDrained
	} else {
		progressedRefs += drained
	}
	referenceRequestMutex.Unlock()
	if isInitialSync {
		batchDone := int(progressedRefs)
		if batchDone == 0 {
			batchDone = progressedInLoop
		}
		if batchDone > 0 {
			done := syncChunkStart + batchDone
			state := &b.referenceState.initialSync
			state.mutex.Lock()
			if done > state.completed {
				state.completed = done
			}
			state.mutex.Unlock()
			if !preparingEmitted {
				b.emitInitialSyncProgress(done, syncTotal)
			}
		}
	}
	for _, otherPeer := range completedPeers {
		b.noteSyncInboundComplete(otherPeer)
	}
	if fromHost {
		if len(hostAck.References) > 0 {
			go b.sendDirect(peer, hostAck)
		}
	} else if len(a.References) > 0 {
		go b.sendDirect(peer, a)
	}

	// Only reference group-scoped frames onward when consensus confirmed the group is live and we
	// remain a member or invitee.
	for groupID, frames := range groupFramesToReference {
		gs, err := b.currentGroupState(groupID)
		if err != nil || gs.deletedBy != nil || gs.blockedBy != nil || (!gs.isMember(b.currentUserID()) && !gs.isInvited(b.currentUserID())) {
			continue
		}
		for _, br := range frames {
			for _, dst := range b.getBroadcastScope(br, true) {
				devicesToReference[dst] = true
			}
		}
	}

	// If we didn't know who this device belonged to at first, check to make sure we know who it belongs to
	// after handling all of the frames
	if !encrypted && !deviceExists {
		if dev, deviceExists = b.getDeviceByID(peer); deviceExists {
			// An unknown device sent a catch up that included frames that prove we should add the device.
			// Promote any remaining references from it to known, offer our own references now that we
			// have context on what this device is, and ask it for a fresh reference offer in case part
			// of its initial offer was capped while it was still unknown.
			referenceRequestMutex.Lock()
			err := b.referenceDatabase.Table("frame_references").Where("peer = ?", peer).Update("known_peer", true).Error
			referenceRequestMutex.Unlock()
			if err != nil {
				log.WithFields(log.Fields{
					"peer":  peer,
					"error": err.Error(),
				}).Fatal("error promoting frame references for newly learned device")
			}
			go b.sendReferences(peer)
			go b.sendDirect(peer, requestReferenceOffer{})
		} else {
			encryptedDeviceCacheMutex.Lock()
			_, encrypted := encryptedDeviceCache[peer]
			encryptedDeviceCacheMutex.Unlock()
			if !encrypted {
				log.WithFields(log.Fields{
					"peer":        peer,
					"frame_count": len(cu.Frames),
				}).Warn("catch up from unknown device did not result in learning device identity")
			}
		}
	}

	// Display the group messages we received for the first time in this catch up, as long as we are still in the groups
	bulkUpdate := BulkUpdate{
		Source:         NilID,
		Seen:           make([]ID, 0),
		GroupMessages:  make(map[ID][]GroupMessage),
		DirectMessages: make(map[ID][]DirectMessage),
		ReadReceipts:   make(map[ID][]ReadReceipt),
	}
	if deviceExists {
		bulkUpdate.Source = dev.UserID
	}

	var mostRecentUnseenGMs = map[ID]*groupMessage{}
	// Delivery so far, including the record just written for this peer, so the UI's snapshot matches the database
	gmIDs := make([]ID, 0, len(gmsToDisplay))
	for _, gm := range gmsToDisplay {
		gmIDs = append(gmIDs, gm.ID)
	}
	gmDelivered := b.deliveredUsers(typeGroupMessage, gmIDs)
	for i, gm := range gmsToDisplay {
		groupID := gm.getDestination(b.currentUserID())
		gs, err := b.currentGroupState(groupID)
		if err != nil {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    err.Error(),
			}).Error("error getting group state while checking if group message should be displayed")
			continue
		}
		if !gs.isMember(b.currentUserID()) || gs.isBlocked(b.currentUserID()) || gs.deletedBy != nil {
			// Do not display group messages for groups that we are no longer displaying
			continue
		}

		uiImageAttachments := []ImageAttachment{}
		for _, ia := range gm.ImageAttachments {
			uiImageAttachments = append(uiImageAttachments, ImageAttachment{
				ID:       ia.FileID,
				Name:     ia.Name,
				Size:     ia.Size,
				Width:    ia.Width,
				Height:   ia.Height,
				BlurHash: ia.BlurHash,
			})
		}
		uiFileAttachments := []FileAttachment{}
		for _, fa := range gm.FileAttachments {
			uiFileAttachments = append(uiFileAttachments, FileAttachment{
				ID:   fa.FileID,
				Name: fa.Name,
				Size: fa.Size,
			})
		}

		// If this was written before we joined the group (and we now know that because we've just updated consensus for this new group)
		// then we should mark the message as seen first, and save that in the database
		if !gm.Seen && gs.acceptedAt != 0 && gm.WrittenAt < gs.acceptedAt {
			gm.Seen = true
			err = b.database.Table("group_messages").Where("id = ?", gm.ID).Updates(map[string]interface{}{"seen": true}).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error":      err.Error(),
					"message_id": gm.ID,
				}).Error("error marking group message from before we joined as seen")
			}
		}

		// Inform the UI about the new message
		bulkUpdate.GroupMessages[gm.Destination] = append(bulkUpdate.GroupMessages[gm.Destination], GroupMessage{
			ID:               gm.ID,
			Author:           gm.Author,
			Thread:           gm.Destination,
			WrittenAt:        gm.WrittenAt,
			SavedAt:          gm.SavedAt,
			ExpiresAt:        gm.DeleteAt,
			Seen:             gm.Seen,
			Text:             gm.Text,
			ImageAttachments: uiImageAttachments,
			FileAttachments:  uiFileAttachments,
			DeliveredTo:      gmDelivered[gm.ID],
		})

		// Find any read receipts for this message that came early, add missing data, broadcast and send to the UI
		seen, rrs := b.processEarlyReadReceipts(gm.ID, typeGroupMessage, false)
		if seen {
			bulkUpdate.Seen = append(bulkUpdate.Seen, gm.ID)
		} else if !gm.Seen && gm.Author != b.currentUserID() {
			mostRecentUnseenGMs[gm.Destination] = gmsToDisplay[i]
		}
		bulkUpdate.ReadReceipts[gm.ID] = append(bulkUpdate.ReadReceipts[gm.ID], rrs...)

		// Update last activity time if it is the latest
		b.updateLastGroupActivity(gm.Destination, gm.SavedAt)
	}

	var mostRecentUnseenDMs = map[ID]*directMessage{}
	dmIDs := make([]ID, 0, len(dmsToDisplay))
	for _, dm := range dmsToDisplay {
		dmIDs = append(dmIDs, dm.ID)
	}
	dmDelivered := b.deliveredUsers(typeDirectMessage, dmIDs)
	for i, dm := range dmsToDisplay {
		uiImageAttachments := []ImageAttachment{}
		for _, ia := range dm.ImageAttachments {
			uiImageAttachments = append(uiImageAttachments, ImageAttachment{
				ID:       ia.FileID,
				Name:     ia.Name,
				Size:     ia.Size,
				Width:    ia.Width,
				Height:   ia.Height,
				BlurHash: ia.BlurHash,
			})
		}
		uiFileAttachments := []FileAttachment{}
		for _, fa := range dm.FileAttachments {
			uiFileAttachments = append(uiFileAttachments, FileAttachment{
				ID:   fa.FileID,
				Name: fa.Name,
				Size: fa.Size,
			})
		}

		// Inform the UI about the new message
		destination := dm.getDestination(b.currentUserID())
		bulkUpdate.DirectMessages[destination] = append(bulkUpdate.DirectMessages[destination], DirectMessage{
			ID:               dm.ID,
			Author:           dm.Author,
			Thread:           destination,
			WrittenAt:        dm.WrittenAt,
			SavedAt:          dm.SavedAt,
			ExpiresAt:        dm.DeleteAt,
			Seen:             dm.Seen,
			Text:             dm.Text,
			ImageAttachments: uiImageAttachments,
			FileAttachments:  uiFileAttachments,
			DeliveredTo:      dmDelivered[dm.ID],
		})

		// Find any read receipts for this message that came early, add missing data, broadcast and send to the UI
		seen, rrs := b.processEarlyReadReceipts(dm.ID, typeDirectMessage, false)
		if seen {
			bulkUpdate.Seen = append(bulkUpdate.Seen, dm.ID)
		} else if !dm.Seen && dm.Author != b.currentUserID() {
			mostRecentUnseenDMs[dm.getDestination(b.currentUserID())] = dmsToDisplay[i]
		}
		bulkUpdate.ReadReceipts[dm.ID] = append(bulkUpdate.ReadReceipts[dm.ID], rrs...)
	}

	for _, rr := range rrsToDisplay {
		targetTypeString, ok := readReceiptTargetTypeString[rr.TargetType]
		if !ok {
			log.WithFields(log.Fields{
				"error": errUnknownReadReceiptTargetType.Error(),
			}).Error("error parsing read receipt")
			b.endActiveCatchUp(peer)
			return
		}
		_, author, _, err := b.getReadReceiptDestinationAuthorAndScope(rr.Target, targetTypeString, rr.Actor)
		if err != nil {
			log.WithFields(log.Fields{
				"id":    rr.ID,
				"error": err.Error(),
			}).Warn("error processing read receipt for bulk update in catch up")
			continue
		}
		if rr.Actor == b.currentUserID() {
			bulkUpdate.Seen = append(bulkUpdate.Seen, rr.Target)
		} else if author == b.currentUserID() {
			if rr.Scope != scopeSync {
				bulkUpdate.ReadReceipts[rr.Target] = append(
					bulkUpdate.ReadReceipts[rr.Target],
					ReadReceipt{
						ID:     rr.ID,
						Actor:  rr.Actor,
						Target: rr.Target,
					},
				)
			}
		}
	}
	b.emit(CatchUpMessages{Update: bulkUpdate, InitialSync: b.waitingForInitialSyncFrom() == peer})

	notifyDMs, notifyGMs := b.mergeCatchUpNotifications(peer, mostRecentUnseenDMs, mostRecentUnseenGMs, bulkUpdate.Seen, !cu.Incomplete)
	b.emitCatchUpNotifications(notifyDMs, notifyGMs)

	// Send references to any device we would have broadcast to
	for address, _ := range devicesToReference {
		go b.sendReferences(address)
	}

	// We might have learned about new devices from this catch up, so we should see if there's anyone else we
	// now want to dial
	go b.auditPeers()

	// The peer had more for us than fit in this catch up.  Ask for the rest now that this stage is handled; the
	// reference engine knows exactly what is still outstanding from them.
	// Once nothing is outstanding, a peer whose offer was itself one part of a larger one is asked for the next part.
	offerIncomplete := b.incompleteOfferFrom(peer)
	var remainingFromPeer int64
	if cu.Incomplete {
		// Only request the next stage if this catch-up actually drained or refused at least one
		// outstanding reference; a duplicate catch-up for already-handled frames must not trigger
		// another duplicate request for the next stage.
		if progressedRefs > 0 {
			b.requestOutstandingReferencesFrom(peer)
		}
		b.endActiveCatchUp(peer)
	} else {
		if offerIncomplete && b.outstandingReferencesFrom(peer) == 0 {
			b.setIncompleteOfferFrom(peer, false)
			go b.sendDirect(peer, requestReferenceOffer{})
		}
		// Any newer offers from this peer that arrived while this catch-up was in flight waited for
		// it to finish so catch-ups from the same peer do not race or reorder.
		referenceRequestMutex.Lock()
		if b.referenceState.activeCatchUpPeers[peer] <= 1 {
			delete(b.referenceState.activeCatchUpPeers, peer)
		} else {
			b.referenceState.activeCatchUpPeers[peer]--
		}
		b.makeReferenceRequests()
		remainingFromPeer = b.outstandingReferencesFrom(peer)
		referenceRequestMutex.Unlock()
	}

	if !b.encrypted && !cu.Incomplete && !offerIncomplete && remainingFromPeer == 0 {
		b.noteSyncInboundComplete(peer)
	}

	if b.waitingForInitialSyncFrom() == peer && !cu.Incomplete && !offerIncomplete {
		b.setWaitingForInitialSyncFrom(NilID)
		b.emit(InitialSyncComplete{})
	}

	// If this is an encrypted device (and we aren't), check if we manage it, and if so check if we need to re-key it,
	// send any pending history clears it has not received yet, and once we have drained everything the host had for
	// us, upload whatever it is still missing.
	if encrypted && !b.encrypted {
		b.getManagementKeyHash(peer)
		go b.sendEncryptedClearBefores(peer)
		if !cu.Incomplete && !offerIncomplete {
			go b.sendReferences(peer)
		}
	}
}

func (b *Bounce) settleCatchUpGroupConsensus(groups map[ID]bool, reload bool) {
	for groupID := range groups {
		originalIDmap := make(map[ID]bool)
		var originalUserIDs []ID
		err := b.database.Table("group_users").
			Select("user_id").
			Where("group_id = ?", groupID).
			Find(&originalUserIDs).
			Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error getting user IDs in group")
		}
		for _, id := range originalUserIDs {
			originalIDmap[id] = true
		}

		if reload {
			if err := b.reloadGroupConsensus(groupID); err != nil {
				log.WithFields(log.Fields{
					"group_id": groupID,
					"error":    err.Error(),
				}).Debug("error reloading group consensus after catch up")
				continue
			}
		}

		if err := b.writeGroupConsensus(groupID); err != nil {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    err.Error(),
			}).Error("error writing group consensus after catch up")
		}

		// Get the user IDs for this group again, send references to any new users
		// TODO: or any removed users?
		var updatedUserIDs []ID
		err = b.database.Table("group_users").
			Select("user_id").
			Where("group_id = ?", groupID).
			Find(&updatedUserIDs).
			Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error getting user IDs in group")
		}
		for _, id := range updatedUserIDs {
			if _, present := originalIDmap[id]; !present {
				if id == b.currentUserID() {
					continue
				}
				var deviceIDs []ID
				err := b.database.Table("devices").
					Select("id").
					Where("user_id = ?", id).
					Find(&deviceIDs).
					Error
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error getting IDs from devices")
				}
				for _, devID := range deviceIDs {
					go b.sendReferences(devID)
				}
			}
		}
	}
}

type pendingCatchUpNotificationSet struct {
	dms map[ID]*directMessage
	gms map[ID]*groupMessage
}

func (b *Bounce) mergeCatchUpNotifications(
	peer ID,
	dms map[ID]*directMessage,
	gms map[ID]*groupMessage,
	seenIDs []ID,
	flush bool,
) (map[ID]*directMessage, map[ID]*groupMessage) {
	b.pendingCatchUpNotificationsMutex.Lock()
	defer b.pendingCatchUpNotificationsMutex.Unlock()

	pending := b.pendingCatchUpNotifications[peer]
	if pending == nil && flush {
		return dms, gms
	}
	if pending == nil {
		if len(dms) == 0 && len(gms) == 0 {
			return nil, nil
		}
		pending = &pendingCatchUpNotificationSet{
			dms: make(map[ID]*directMessage),
			gms: make(map[ID]*groupMessage),
		}
		if b.pendingCatchUpNotifications == nil {
			b.pendingCatchUpNotifications = make(map[ID]*pendingCatchUpNotificationSet)
		}
		b.pendingCatchUpNotifications[peer] = pending
	}

	if len(seenIDs) > 0 {
		seenSet := make(map[ID]struct{}, len(seenIDs))
		for _, id := range seenIDs {
			seenSet[id] = struct{}{}
		}
		for thread, dm := range pending.dms {
			if _, ok := seenSet[dm.ID]; ok {
				delete(pending.dms, thread)
			}
		}
		for thread, gm := range pending.gms {
			if _, ok := seenSet[gm.ID]; ok {
				delete(pending.gms, thread)
			}
		}
	}

	for thread, dm := range dms {
		pending.dms[thread] = dm
	}
	for thread, gm := range gms {
		pending.gms[thread] = gm
	}

	if !flush {
		return nil, nil
	}
	delete(b.pendingCatchUpNotifications, peer)
	return pending.dms, pending.gms
}

func (b *Bounce) flushCatchUpNotifications(peer ID) {
	b.pendingCatchUpNotificationsMutex.Lock()
	pending := b.pendingCatchUpNotifications[peer]
	delete(b.pendingCatchUpNotifications, peer)
	b.pendingCatchUpNotificationsMutex.Unlock()

	if pending != nil {
		b.emitCatchUpNotifications(pending.dms, pending.gms)
	}
}

func (b *Bounce) emitCatchUpNotifications(dms map[ID]*directMessage, gms map[ID]*groupMessage) {
	if b.encrypted {
		return
	}
	for _, dm := range dms {
		if b.shouldNotifyDM(dm) {
			if notification, ok := b.buildDMNotification(dm); ok {
				b.emit(notification)
			}
		}
	}
	for _, gm := range gms {
		if b.shouldNotifyGM(gm) {
			if notification, ok := b.buildGMNotification(gm); ok {
				b.emit(notification)
			}
		}
	}
}
