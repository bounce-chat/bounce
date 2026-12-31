package chat

import (
	"bytes"
	"sort"

	"github.com/bounce-chat/bounce/chat/internal/references"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const defaultCatchUpPayloadBudget = 2 * 1024 * 1024
const catchUpMetadataBatchSize = references.MetadataBatchSize

type (
	frame   = references.Frame
	catchUp = references.CatchUp
)

type catchUpFrameMetadata struct {
	ID      ID
	Type    uint16
	SavedAt int64
}

type sortableCatchUpFrameMetadata []catchUpFrameMetadata

func (m sortableCatchUpFrameMetadata) Len() int      { return len(m) }
func (m sortableCatchUpFrameMetadata) Swap(i, j int) { m[i], m[j] = m[j], m[i] }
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
	forEachBatch(ids, catchUpMetadataBatchSize, func(batch []ID) {
		var rows []catchUpFrameMetadata
		mustDB(db.Table(table).Select("id, saved_at").Where("id IN ?", batch).Scan(&rows).Error, "database error loading requested frame metadata")
		metadata = append(metadata, rows...)
	})
	return metadata
}

func (b *Bounce) waitingForInitialSyncFrom() ID {
	if b.referenceState == nil {
		return NilID
	}
	return b.referenceState.initialSync.Source()
}

func (b *Bounce) setWaitingForInitialSyncFrom(peer ID) {
	b.referenceState.initialSync.SetSource(peer)
}

func (b *Bounce) announceInitialSync(peer ID) {
	if b.referenceState.initialSync.TryAnnounce(peer) {
		b.emit(InitialSyncStarting{})
	}
}

func (b *Bounce) emitInitialSyncProgress(done, total int) {
	if clamped, ok := b.referenceState.initialSync.ClampProgress(done, total); ok {
		b.emit(InitialSyncProgress{Completed: clamped, Total: total})
	}
}

func (b *Bounce) endActiveCatchUp(peer ID) {
	b.locks.referenceRequest.Lock()
	if b.referenceState.activeCatchUpPeers[peer] <= 1 {
		delete(b.referenceState.activeCatchUpPeers, peer)
	} else {
		b.referenceState.activeCatchUpPeers[peer]--
	}
	b.locks.referenceRequest.Unlock()
}

func (b *Bounce) noteInitialSyncOffered(remaining int) {
	b.referenceState.initialSync.NoteOffered(remaining)
}

func (b *Bounce) advanceInitialSyncCompleted(delta int) {
	if done, total, ok := b.referenceState.initialSync.Advance(delta); ok {
		b.emit(InitialSyncProgress{Completed: done, Total: total})
	}
}

func (b *Bounce) handleCatchUp(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	if b.waitingForInitialSyncFrom() == peer {
		b.announceInitialSync(peer)
		b.referenceState.initialSync.HandleMutex.Lock()
		defer b.referenceState.initialSync.HandleMutex.Unlock()
	}

	var cu catchUp
	if err := unmarshalMsgpack(payload, &cu); err != nil {
		log.WithError(err).Error("error unmarshalling catch up")
		return nil, false
	}

	if b.encrypted {
		for _, fr := range cu.Frames {
			b.handleEncryptedFrame(peer, fr.Payload, nil, true)
		}
		return nil, false
	}

	b.applyCatchUp(peer, cu, nil)
	return nil, false
}

type orderedCatchUpItem struct {
	fr       frame
	hostCopy ID
}

type handledCatchUpRef struct {
	ref      frameReference
	hostCopy ID
	groupID  ID
}

type catchUpPartition struct {
	identityAndGroup         []orderedCatchUpItem
	deviceUpdates            []orderedCatchUpItem
	confirmations            []orderedCatchUpItem
	content                  []orderedCatchUpItem
	hasUserIntroducingFrames bool
	hasDeviceFrames          bool
}

func partitionCatchUpFrames(frames []frame, hostCopies []ID) catchUpPartition {
	fromHost := hostCopies != nil
	var p catchUpPartition
	var updateGroupFrames []orderedCatchUpItem

	for i, fr := range frames {
		var copyID ID
		if fromHost {
			copyID = hostCopies[i]
		}
		item := orderedCatchUpItem{fr: fr, hostCopy: copyID}
		switch fr.Type {
		case typeAddUser, typeGroupCreation:
			p.hasUserIntroducingFrames = true
			p.identityAndGroup = append(p.identityAndGroup, item)
		case typeUpdateGroup:
			p.hasUserIntroducingFrames = true
			updateGroupFrames = append(updateGroupFrames, item)
		case typeDevice:
			p.hasDeviceFrames = true
			p.identityAndGroup = append(p.identityAndGroup, item)
		case typeUpdateSettings:
			p.identityAndGroup = append(p.identityAndGroup, item)
		case typeUpdateDevice:
			p.deviceUpdates = append(p.deviceUpdates, item)
		case typeConfirmation:
			p.confirmations = append(p.confirmations, item)
		default:
			p.content = append(p.content, item)
		}
	}

	// Sort updateGroups in canonical (Timestamp, ID) order so invites precede updates by invited users.
	if len(updateGroupFrames) > 1 {
		type timestampPeek struct{ Timestamp int64 }
		timestamps := make([]int64, len(updateGroupFrames))
		for i, item := range updateGroupFrames {
			var ug timestampPeek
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
	p.identityAndGroup = append(p.identityAndGroup, updateGroupFrames...)
	return p
}

// applyCatchUp replays the frames of a catch up through their handlers and does everything that follows from them.
// A catch up served by an encrypted device arrives sealed (see handleEncryptedCatchUp); once opened it is applied
// here like any other, with hostCopies naming, by position, the ID the host knows each frame's copy by.
func (b *Bounce) applyCatchUp(peer ID, cu catchUp, hostCopies []ID) {
	fromHost := hostCopies != nil
	dev, deviceExists := b.getDeviceByID(peer)
	encrypted := b.isEncryptedDevice(peer)
	if b.peerIsBlocked(peer) {
		return
	}

	groupsToUpdateConsensus := map[ID]bool{}
	groupFramesToReference := map[ID][]broadcastable{}
	usersToUpdate := map[ID]bool{}
	dmsToUpdate := map[ID]bool{}
	devicesToReference := map[ID]bool{}
	devicesToUpdate := map[ID]bool{}
	settingsUpdated := false
	draftsUpdated := false

	gmsToDisplay := []*groupMessage{}
	dmsToDisplay := []*directMessage{}
	rrsToDisplay := []*readReceipt{}
	handledRefs := make([]handledCatchUpRef, 0, len(cu.Frames))

	part := partitionCatchUpFrames(cu.Frames, hostCopies)

	frameCount := len(cu.Frames)
	isInitialSync := b.waitingForInitialSyncFrom() == peer
	knownRemaining := frameCount
	b.locks.referenceRequest.Lock()
	b.referenceState.activeCatchUpPeers[peer]++
	if isInitialSync {
		if outstanding := int(b.outstandingReferencesFrom(peer)); outstanding > knownRemaining {
			knownRemaining = outstanding
		}
	}
	b.locks.referenceRequest.Unlock()

	b.locks.catchUp.Lock()
	var syncChunkStart, syncTotal int
	if isInitialSync {
		syncChunkStart, syncTotal = b.referenceState.initialSync.BeginChunk(knownRemaining)
	}
	progressMod := max(1, max(syncTotal, frameCount)/1000)

	deliveredRefs := make([]frameReference, 0, frameCount)
	var progressedRefs int64
	progressedInLoop := 0
	recordRefuse := func(id ID, ft uint16) {
		if r := b.refuseReference(peer, id, ft); r > 0 {
			progressedRefs += r
			progressedInLoop += int(r)
			if isInitialSync && syncTotal > 0 && (syncChunkStart+progressedInLoop)%progressMod == 0 {
				b.emitInitialSyncProgress(syncChunkStart+progressedInLoop, syncTotal)
			}
		}
	}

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
			phaseItems = part.identityAndGroup
		case phaseDeferredIdentity:
			phaseItems = deferredIdentityFrames
		case phaseDeviceUpdates:
			phaseItems = part.deviceUpdates
		case phaseConfirmations:
			phaseItems = part.confirmations
		case phaseContent:
			phaseItems = part.content
		}
		for _, item := range phaseItems {
			fr := item.fr
			refusedID, refusedType := fr.ID, fr.Type
			if fromHost {
				refusedID, refusedType = item.hostCopy, typeEncryptedFrame
			}
			if !allowedCatchUpFrames[fr.Type] {
				log.WithFields(log.Fields{"frame_type": fr.Type, "peer": peer}).Warn("ignoring frame in catch up with a type that is not allowed in catch ups")
				recordRefuse(refusedID, refusedType)
				continue
			}
			handler, ok := b.handlerFor(fr.Type, b.encrypted)
			if !ok {
				log.WithFields(log.Fields{"peer": peer, "type": fr.Type}).Warn("peer sent a catch up frame type that doesn't have a handler")
				recordRefuse(refusedID, refusedType)
				continue
			}
			sig, sigOK, unknownAlgo := b.resolveIncomingSignature(fr.Type, fr.SignatureVersion, fr.Payload, fr.SignatureData, true)
			if !sigOK {
				if !unknownAlgo {
					recordRefuse(refusedID, refusedType)
				}
				continue
			}

			br, firstTimeSeeing := handler(b, peer, fr.Payload, sig, true)
			if br == nil {
				if phase == phaseIdentityAndGroups && ((fr.Type == typeDevice && part.hasUserIntroducingFrames) || (fr.Type == typeAddUser && part.hasDeviceFrames)) {
					deferredIdentityFrames = append(deferredIdentityFrames, item)
					continue
				}
				recordRefuse(refusedID, refusedType)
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
			ref := frameReference{FrameID: br.GetID(), Type: br.FrameType()}
			deliveredRefs = append(deliveredRefs, ref)
			frameScope := br.getScope(b.currentUserID())
			refGroupID := NilID
			if fr.Type == typeGroupCreation || fr.Type == typeUpdateGroup || fr.Type == typeConfirmation || frameScope == scopeGroup || frameScope == scopeGroupWithInvites {
				refGroupID = br.getDestination(b.currentUserID())
			}
			handledRefs = append(handledRefs, handledCatchUpRef{ref: ref, hostCopy: item.hostCopy, groupID: refGroupID})

			if frameScope == scopeGroup || frameScope == scopeGroupWithInvites {
				dstGroup := br.getDestination(b.currentUserID())
				groupFramesToReference[dstGroup] = append(groupFramesToReference[dstGroup], br)
			} else {
				for _, dst := range b.getBroadcastScope(br, true) {
					if dst != peer {
						devicesToReference[dst] = true
					}
				}
			}

			switch fr.Type {
			case typeUpdateGroup, typeGroupCreation:
				groupsToUpdateConsensus[br.getDestination(b.currentUserID())] = true
			case typeConfirmation:
				dstGroup := br.getDestination(b.currentUserID())
				groupsToUpdateConsensus[dstGroup] = true
				confirmationGroups[dstGroup] = true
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
					if gm, ok := br.(*groupMessage); ok {
						gmsToDisplay = append(gmsToDisplay, gm)
					}
				}
			case typeDirectMessage:
				if firstTimeSeeing {
					if dm, ok := br.(*directMessage); ok {
						dmsToDisplay = append(dmsToDisplay, dm)
					}
				}
			case typeReadReceipt:
				if firstTimeSeeing {
					if rr, ok := br.(*readReceipt); ok {
						rrsToDisplay = append(rrsToDisplay, rr)
					}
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
				mustDB(b.database.Table("update_groups").Distinct("target").Where("signer IN ?", newDeviceIDs).Find(&affectedGroups).Error,
					"database error looking up update groups for newly added devices")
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
		b.locks.updateDM.Lock()
		b.updateDMState(userID)
		b.locks.updateDM.Unlock()
	}
	if draftsUpdated {
		b.ephemeral.draftMutex.Lock()
		for _, d := range b.ephemeral.draftCache {
			b.emit(SetDraft{Draft: Draft{Thread: d.Thread, Text: d.Text}})
		}
		b.ephemeral.draftMutex.Unlock()
		b.syncDrafts()
	}

	rejectedGroups := map[ID]bool{}
	for groupID := range groupsToUpdateConsensus {
		if !b.haveGroupCreation(groupID) {
			rejectedGroups[groupID] = true
		}
	}
	b.locks.catchUp.Unlock()

	completedPeers, extraProgressed := b.commitCatchUpAcks(peer, fromHost, handledRefs, rejectedGroups)
	progressedRefs += extraProgressed

	if isInitialSync {
		batchDone := int(progressedRefs)
		if batchDone == 0 {
			batchDone = progressedInLoop
		}
		if batchDone > 0 {
			done := syncChunkStart + batchDone
			b.referenceState.initialSync.Advance(done - syncChunkStart)
			if !preparingEmitted {
				b.emitInitialSyncProgress(done, syncTotal)
			}
		}
	}
	for _, otherPeer := range completedPeers {
		b.noteSyncInboundComplete(otherPeer)
	}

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

	if !encrypted && !deviceExists {
		if dev, deviceExists = b.getDeviceByID(peer); deviceExists {
			b.locks.referenceRequest.Lock()
			err := b.referenceDatabase.Table("frame_references").Where("peer = ?", peer).Update("known_peer", true).Error
			b.locks.referenceRequest.Unlock()
			mustDB(err, "error promoting frame references for newly learned device")
			b.scheduleSendReferences(peer)
			go b.sendDirect(peer, requestReferenceOffer{})
		} else if !b.isEncryptedDevice(peer) {
			log.WithFields(log.Fields{"peer": peer, "frame_count": len(cu.Frames)}).Warn("catch up from unknown device did not result in learning device identity")
		}
	}

	source := NilID
	if deviceExists {
		source = dev.UserID
	}
	bulkUpdate, unseenDMs, unseenGMs, ok := b.buildCatchUpBulkUpdate(source, gmsToDisplay, dmsToDisplay, rrsToDisplay)
	if !ok {
		b.endActiveCatchUp(peer)
		return
	}
	b.emit(CatchUpMessages{Update: bulkUpdate, InitialSync: b.waitingForInitialSyncFrom() == peer})

	notifyDMs, notifyGMs := b.mergeCatchUpNotifications(peer, unseenDMs, unseenGMs, bulkUpdate.Seen, !cu.Incomplete)
	b.emitCatchUpNotifications(notifyDMs, notifyGMs)

	for address := range devicesToReference {
		b.scheduleSendReferences(address)
	}
	b.background(b.auditPeers)

	offerIncomplete := b.incompleteOfferFrom(peer)
	var remainingFromPeer int64
	if cu.Incomplete {
		if progressedRefs > 0 {
			b.requestOutstandingReferencesFrom(peer)
		}
		b.endActiveCatchUp(peer)
	} else {
		if offerIncomplete && b.outstandingReferencesFrom(peer) == 0 {
			b.setIncompleteOfferFrom(peer, false)
			go b.sendDirect(peer, requestReferenceOffer{})
		}
		b.locks.referenceRequest.Lock()
		if b.referenceState.activeCatchUpPeers[peer] <= 1 {
			delete(b.referenceState.activeCatchUpPeers, peer)
		} else {
			b.referenceState.activeCatchUpPeers[peer]--
		}
		b.makeReferenceRequests()
		remainingFromPeer = b.outstandingReferencesFrom(peer)
		if remainingFromPeer > 0 {
			b.scheduleReferenceRetry()
		}
		b.locks.referenceRequest.Unlock()
	}

	if !b.encrypted && !cu.Incomplete && !offerIncomplete && remainingFromPeer == 0 {
		b.noteSyncInboundComplete(peer)
	}
	if b.waitingForInitialSyncFrom() == peer && !cu.Incomplete && !offerIncomplete {
		b.setWaitingForInitialSyncFrom(NilID)
		b.emit(InitialSyncComplete{})
	}
	for _, otherPeer := range completedPeers {
		if b.waitingForInitialSyncFrom() == otherPeer {
			b.setWaitingForInitialSyncFrom(NilID)
			b.emit(InitialSyncComplete{})
		}
	}

	if encrypted && !b.encrypted {
		b.getManagementKeyHash(peer)
		b.background(func() { b.sendEncryptedClearBefores(peer) })
		if !cu.Incomplete && !offerIncomplete {
			b.scheduleSendReferences(peer)
		}
	}
}

func (b *Bounce) commitCatchUpAcks(peer ID, fromHost bool, handledRefs []handledCatchUpRef, rejectedGroups map[ID]bool) ([]ID, int64) {
	a := &ack{}
	hostAck := &ack{}
	var progressed int64

	b.locks.referenceRequest.Lock()
	for _, h := range handledRefs {
		if h.groupID != NilID && rejectedGroups[h.groupID] {
			if fromHost {
				progressed += b.refuseReference(peer, h.hostCopy, typeEncryptedFrame)
			} else {
				progressed += b.refuseReference(peer, h.ref.FrameID, h.ref.Type)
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
		progressed += hostDrained
	} else {
		progressed += drained
	}
	b.locks.referenceRequest.Unlock()

	if fromHost {
		if len(hostAck.References) > 0 {
			go b.sendDirect(peer, hostAck)
		}
	} else if len(a.References) > 0 {
		go b.sendDirect(peer, a)
	}
	return completedPeers, progressed
}

func (b *Bounce) buildCatchUpBulkUpdate(source ID, gms []*groupMessage, dms []*directMessage, rrs []*readReceipt) (BulkUpdate, map[ID]*directMessage, map[ID]*groupMessage, bool) {
	bulkUpdate := BulkUpdate{
		Source:         source,
		Seen:           make([]ID, 0),
		GroupMessages:  make(map[ID][]GroupMessage),
		DirectMessages: make(map[ID][]DirectMessage),
		ReadReceipts:   make(map[ID][]ReadReceipt),
	}

	mostRecentUnseenGMs := map[ID]*groupMessage{}
	gmIDs := make([]ID, len(gms))
	for i, gm := range gms {
		gmIDs[i] = gm.ID
	}
	gmDelivered := b.deliveredUsers(typeGroupMessage, gmIDs)
	for i, gm := range gms {
		gs, err := b.currentGroupState(gm.getDestination(b.currentUserID()))
		if err != nil || !gs.isMember(b.currentUserID()) || gs.isBlocked(b.currentUserID()) || gs.deletedBy != nil {
			continue
		}
		if !gm.Seen && gs.acceptedAt != 0 && gm.WrittenAt < gs.acceptedAt {
			gm.Seen = true
			if err := b.database.Table("group_messages").Where("id = ?", gm.ID).Updates(map[string]interface{}{"seen": true}).Error; err != nil {
				log.WithFields(log.Fields{"error": err.Error(), "message_id": gm.ID}).Error("error marking group message from before we joined as seen")
			}
		}
		bulkUpdate.GroupMessages[gm.Destination] = append(bulkUpdate.GroupMessages[gm.Destination], GroupMessage{
			ID:               gm.ID,
			Author:           gm.Author,
			Thread:           gm.Destination,
			WrittenAt:        gm.WrittenAt,
			SavedAt:          gm.SavedAt,
			ExpiresAt:        gm.DeleteAt,
			Seen:             gm.Seen,
			Text:             gm.Text,
			ImageAttachments: exportImageAttachments(gm.ImageAttachments),
			FileAttachments:  exportFileAttachments(gm.FileAttachments),
			DeliveredTo:      gmDelivered[gm.ID],
		})
		seen, earlyRRs := b.processEarlyReadReceipts(gm.ID, typeGroupMessage, false)
		if seen {
			bulkUpdate.Seen = append(bulkUpdate.Seen, gm.ID)
		} else if !gm.Seen && gm.Author != b.currentUserID() {
			mostRecentUnseenGMs[gm.Destination] = gms[i]
		}
		bulkUpdate.ReadReceipts[gm.ID] = append(bulkUpdate.ReadReceipts[gm.ID], earlyRRs...)
		b.updateLastGroupActivity(gm.Destination, gm.SavedAt)
	}

	mostRecentUnseenDMs := map[ID]*directMessage{}
	dmIDs := make([]ID, len(dms))
	for i, dm := range dms {
		dmIDs[i] = dm.ID
	}
	dmDelivered := b.deliveredUsers(typeDirectMessage, dmIDs)
	for i, dm := range dms {
		dest := dm.getDestination(b.currentUserID())
		bulkUpdate.DirectMessages[dest] = append(bulkUpdate.DirectMessages[dest], DirectMessage{
			ID:               dm.ID,
			Author:           dm.Author,
			Thread:           dest,
			WrittenAt:        dm.WrittenAt,
			SavedAt:          dm.SavedAt,
			ExpiresAt:        dm.DeleteAt,
			Seen:             dm.Seen,
			Text:             dm.Text,
			ImageAttachments: exportImageAttachments(dm.ImageAttachments),
			FileAttachments:  exportFileAttachments(dm.FileAttachments),
			DeliveredTo:      dmDelivered[dm.ID],
		})
		seen, earlyRRs := b.processEarlyReadReceipts(dm.ID, typeDirectMessage, false)
		if seen {
			bulkUpdate.Seen = append(bulkUpdate.Seen, dm.ID)
		} else if !dm.Seen && dm.Author != b.currentUserID() {
			mostRecentUnseenDMs[dest] = dms[i]
		}
		bulkUpdate.ReadReceipts[dm.ID] = append(bulkUpdate.ReadReceipts[dm.ID], earlyRRs...)
	}

	for _, rr := range rrs {
		targetTypeString, ok := readReceiptTargetTypeString[rr.TargetType]
		if !ok {
			log.WithError(errUnknownReadReceiptTargetType).Error("error parsing read receipt")
			return BulkUpdate{}, nil, nil, false
		}
		_, author, _, err := b.getReadReceiptDestinationAuthorAndScope(rr.Target, targetTypeString, rr.Actor)
		if err != nil {
			log.WithFields(log.Fields{"id": rr.ID, "error": err.Error()}).Warn("error processing read receipt for bulk update in catch up")
			continue
		}
		if rr.Actor == b.currentUserID() {
			bulkUpdate.Seen = append(bulkUpdate.Seen, rr.Target)
		} else if author == b.currentUserID() && rr.Scope != scopeSync {
			bulkUpdate.ReadReceipts[rr.Target] = append(bulkUpdate.ReadReceipts[rr.Target], ReadReceipt{
				ID:     rr.ID,
				Actor:  rr.Actor,
				Target: rr.Target,
			})
		}
	}
	return bulkUpdate, mostRecentUnseenDMs, mostRecentUnseenGMs, true
}

func (b *Bounce) settleCatchUpGroupConsensus(groups map[ID]bool, reload bool) {
	for groupID := range groups {
		var originalUserIDs []ID
		mustDB(b.database.Table("group_users").Select("user_id").Where("group_id = ?", groupID).Find(&originalUserIDs).Error, "database error getting user IDs in group")
		originalIDs := make(map[ID]bool, len(originalUserIDs))
		for _, id := range originalUserIDs {
			originalIDs[id] = true
		}

		if reload {
			if err := b.reloadGroupConsensus(groupID); err != nil {
				log.WithFields(log.Fields{"group_id": groupID, "error": err.Error()}).Debug("error reloading group consensus after catch up")
				continue
			}
		}
		if err := b.writeGroupConsensus(groupID); err != nil {
			log.WithFields(log.Fields{"group_id": groupID, "error": err.Error()}).Error("error writing group consensus after catch up")
		}

		var updatedUserIDs []ID
		mustDB(b.database.Table("group_users").Select("user_id").Where("group_id = ?", groupID).Find(&updatedUserIDs).Error, "database error getting user IDs in group")
		for _, id := range updatedUserIDs {
			if originalIDs[id] || id == b.currentUserID() {
				continue
			}
			var deviceIDs []ID
			mustDB(b.database.Table("devices").Select("id").Where("user_id = ?", id).Find(&deviceIDs).Error, "database error getting IDs from devices")
			for _, devID := range deviceIDs {
				b.scheduleSendReferences(devID)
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
	b.referenceState.pendingCatchUpNotificationsMutex.Lock()
	defer b.referenceState.pendingCatchUpNotificationsMutex.Unlock()

	pending := b.referenceState.pendingCatchUpNotifications[peer]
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
		if b.referenceState.pendingCatchUpNotifications == nil {
			b.referenceState.pendingCatchUpNotifications = make(map[ID]*pendingCatchUpNotificationSet)
		}
		b.referenceState.pendingCatchUpNotifications[peer] = pending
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
	delete(b.referenceState.pendingCatchUpNotifications, peer)
	return pending.dms, pending.gms
}

func (b *Bounce) flushCatchUpNotifications(peer ID) {
	b.referenceState.pendingCatchUpNotificationsMutex.Lock()
	pending := b.referenceState.pendingCatchUpNotifications[peer]
	delete(b.referenceState.pendingCatchUpNotifications, peer)
	b.referenceState.pendingCatchUpNotificationsMutex.Unlock()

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
