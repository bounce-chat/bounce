package chat

import (
	"sort"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm/clause"
)

// What an encrypted device sends a reader for one stored frame: the copy's host ID, the sealed payload, and the
// mailbox entry the reader asked for (see mailbox.go).  The reader derives the wrap key from the mailbox's secret
// and the copy's host ID, unwraps the DEK, and opens the frame.
type encryptedReceive struct {
	ID         ID
	Payload    []byte
	Label      []byte
	WrappedDEK []byte
}

func (er encryptedReceive) getID() ID {
	return er.ID
}

func (er encryptedReceive) getPayload() []byte {
	bytes, err := msgpack.Marshal(&er)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal encrypted receive")
	}
	return bytes
}

func (er encryptedReceive) getType() uint16 {
	return typeEncryptedReceive
}

// A catch up of frames stored on an encrypted device, staged the same way as a plain catch up: at most
// catchUpPayloadBudget bytes per catch up, the earliest first, with Incomplete set when more is waiting.  A host
// orders frames by when it received them, which is all it knows about them.
type encryptedCatchUp struct {
	Frames     []encryptedReceive
	Incomplete bool
	onComplete func()
}

func (ecu *encryptedCatchUp) complete() {
	if ecu.onComplete != nil {
		complete := ecu.onComplete
		ecu.onComplete = nil
		complete()
	}
}

func (ecu *encryptedCatchUp) getType() uint16 {
	return typeEncryptedCatchUp
}

func (ecu *encryptedCatchUp) getPayload() []byte {
	bytes, err := msgpack.Marshal(ecu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal catch up")
	}
	return bytes
}

// recordHostDelivery remembers that a host delivered one of its copies to us, so that it is acked rather than
// requested the next time the host offers it
func (b *Bounce) recordHostDelivery(peer ID, hostID ID) {
	err := b.database.Clauses(clause.OnConflict{DoNothing: true}).Create(&deliveryRecord{
		Destination: peer,
		FrameID:     hostID,
		FrameType:   typeEncryptedFrame,
	}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
			"id":    hostID,
			"peer":  peer,
		}).Error("error saving delivery tracking for encrypted receive")
	}
}

// handleEncryptedCatchUp opens the frames a host served and replays them through the normal catch up, which knows
// them by the copy IDs the host does: those are what it acks, refuses and re-requests, so the host never sees the
// ID or type of a frame it stored.
func (b *Bounce) handleEncryptedCatchUp(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	if b.peerIsBlocked(peer) {
		return nil, false
	}
	if owner := b.encryptedDeviceOwner(peer); owner == NilID || b.blockedUser(owner) {
		return nil, false
	}

	var ecu encryptedCatchUp
	err := unmarshalMsgpack(payload, &ecu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling encrypted catch up")
		return nil, false
	}

	index := b.mailboxIndex()
	cu := catchUp{Incomplete: ecu.Incomplete}
	hostCopies := []ID{}
	for _, er := range ecu.Frames {
		decrypted, err := index.open(er)
		if err != nil {
			// Not acked, and never asked for from this host again: it is in none of the mailboxes we can read now
			log.WithFields(log.Fields{
				"id":    er.ID,
				"peer":  peer,
				"error": err.Error(),
			}).Warn("could not open frame in encrypted catch up")
			b.refuseReference(peer, er.ID, typeEncryptedFrame)
			continue
		}
		cu.Frames = append(cu.Frames, decrypted)
		hostCopies = append(hostCopies, er.ID)
	}

	b.applyCatchUp(peer, cu, hostCopies)
	go b.sendDirect(peer, requestECRO{})
	return nil, false
}

func (b *Bounce) handleEncryptedReceive(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	if b.peerIsBlocked(peer) {
		return nil, false
	}
	if owner := b.encryptedDeviceOwner(peer); owner == NilID || b.blockedUser(owner) {
		return nil, false
	}

	var er encryptedReceive
	err := unmarshalMsgpack(payload, &er)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling encrypted receive")
		return nil, false
	}

	decrypted, err := b.mailboxIndex().open(er)
	if err != nil {
		log.WithFields(log.Fields{
			"id":    er.ID,
			"peer":  peer,
			"error": err.Error(),
		}).Warn("could not open encrypted receive")
		return nil, false
	}

	if _, present := allowedCatchUpFrames[decrypted.Type]; !present {
		log.WithFields(log.Fields{
			"frame_type": decrypted.Type,
			"peer":       peer,
		}).Warn("ignoring frame in encrypted receive with a type that is not allowed")
		return nil, false
	}

	handlers := b.getHandlers(false)
	handler, ok := handlers[decrypted.Type]
	if !ok {
		log.WithFields(log.Fields{
			"type": decrypted.Type,
		}).Error("encrypted receive type does not have a handler")
		return nil, false
	}

	sig, sigOK, _ := b.resolveIncomingSignature(decrypted.Type, decrypted.SignatureVersion, decrypted.Payload, decrypted.SignatureData, false)
	if !sigOK {
		return nil, false
	}

	// Pre-record delivery to this host before invoking handler so a concurrent encrypted upload
	// catch-up cannot observe the newly saved frame without a delivery record and bounce an owner
	// copy right back to the host that just delivered it (replacing the host's copy).
	preMarked := decrypted.ID != NilID && !b.frameIsDeliveredTo(decrypted.ID, decrypted.Type, peer)
	if preMarked {
		b.markFrameDelivered(decrypted.ID, decrypted.Type, peer)
	}

	// The host is acked by the ID of its copy, never the ID of the frame inside, which is why this is done here and
	// the frame is not handed back to the read loop to ack.  Otherwise the frame is treated as one that arrived from
	// any other device: the host is recorded as holding it, and the first time we see it, it is passed on.
	br, firstTimeSeen := handler(peer, decrypted.Payload, sig, false)
	if br != nil {
		go b.sendAck(peer, typeEncryptedFrame, er.ID)
		b.recordHostDelivery(peer, er.ID)
		b.markDeliveredTo(br, peer)
		if firstTimeSeen {
			b.broadcast(br)
		}
	} else if preMarked {
		_ = b.database.Where("frame_id = ? AND frame_type = ? AND destination = ?", decrypted.ID, decrypted.Type, peer).Delete(&deliveryRecord{}).Error
	}

	return nil, false
}

// How many IDs go into one query when looking up requested frames, well under what SQLite will bind
const encryptedCatchUpLookupBatch = 500

// generateEncryptedCatchUpFor serves the frames a peer requested from the mailboxes it asked for.  A frame is only
// served through a mailbox entry whose label the peer presented, so the host never hands out a wrap for a mailbox
// the peer did not prove it can read.  The earliest frames that fit the budget are sent, and Incomplete is set when
// any were left for the next request.
func (b *Bounce) generateEncryptedCatchUpFor(peer ID, rr referenceRequest) *encryptedCatchUp {
	ecu := &encryptedCatchUp{}

	requested := []ID{}
	for _, reference := range rr.References {
		if reference.Type == typeEncryptedFrame {
			requested = append(requested, reference.FrameID)
		}
	}

	// Put what was asked for in the order it arrived here, without loading any payloads yet
	type arrival struct {
		ID      ID
		SavedAt int64
		Arrived int64
	}
	arrivals := []arrival{}
	for start := 0; start < len(requested); start += encryptedCatchUpLookupBatch {
		batch := requested[start:min(start+encryptedCatchUpLookupBatch, len(requested))]
		var found []arrival
		err := b.database.
			Model(&encryptedFrame{}).
			Select("id, saved_at, rowid AS arrived").
			Where("id IN ?", batch).
			Scan(&found).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up requested encrypted frames")
		}
		arrivals = append(arrivals, found...)
	}
	sort.Slice(arrivals, func(i, j int) bool {
		if arrivals[i].SavedAt == arrivals[j].SavedAt {
			return arrivals[i].Arrived < arrivals[j].Arrived
		}
		return arrivals[i].SavedAt < arrivals[j].SavedAt
	})

	total := 0
	budget := b.limits.getCatchUpPayloadBudget()
	batchSize := b.limits.getCatchUpLoadBatchSize()

frames:
	for start := 0; start < len(arrivals); start += batchSize {
		end := min(start+batchSize, len(arrivals))
		window := arrivals[start:end]
		windowIDs := make([]ID, len(window))
		for i, next := range window {
			windowIDs[i] = next.ID
		}

		var rows []encryptedFrame
		if err := b.database.Preload("Mailboxes").Where("id IN ?", windowIDs).Find(&rows).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up encrypted frames")
		}
		byID := make(map[ID]encryptedFrame, len(rows))
		for _, ef := range rows {
			byID[ef.ID] = ef
		}

		for _, next := range window {
			ef, ok := byID[next.ID]
			if !ok {
				continue
			}

			entry, ok := b.mailboxEntryFor(peer, ef)
			if !ok {
				log.WithFields(log.Fields{
					"id":   next.ID,
					"peer": peer,
				}).Warn("encrypted frame requested by a peer that did not ask for any of its mailboxes")
				continue
			}

			size := len(ef.Payload)
			if len(ecu.Frames) > 0 && total+size > budget {
				ecu.Incomplete = true
				break frames
			}
			total += size

			ecu.Frames = append(ecu.Frames, encryptedReceive{
				ID:         ef.ID,
				Payload:    ef.Payload,
				Label:      entry.Label,
				WrappedDEK: entry.WrappedDEK,
			})
		}
	}

	return ecu
}

// encryptedUploadBatch tracks the host copy IDs sent in one upload catch-up batch to an encrypted device so the
// uploader knows as soon as the host has acked them (and marked the underlying real frames delivered).
type encryptedUploadBatch struct {
	remaining map[ID]bool
	acked     int
	done      chan struct{}
}

func (b *Bounce) registerEncryptedUploadBatch(peer ID, copyIDs []ID) *encryptedUploadBatch {
	batch := &encryptedUploadBatch{
		remaining: make(map[ID]bool, len(copyIDs)),
		done:      make(chan struct{}),
	}
	for _, id := range copyIDs {
		batch.remaining[id] = true
	}
	b.encryptedHost.uploadBatchesMutex.Lock()
	if b.encryptedHost.uploadBatches == nil {
		b.encryptedHost.uploadBatches = map[ID]*encryptedUploadBatch{}
	}
	b.encryptedHost.uploadBatches[peer] = batch
	b.encryptedHost.uploadBatchesMutex.Unlock()
	return batch
}

func (b *Bounce) clearEncryptedUploadBatch(peer ID, batch *encryptedUploadBatch) int {
	b.encryptedHost.uploadBatchesMutex.Lock()
	defer b.encryptedHost.uploadBatchesMutex.Unlock()
	if b.encryptedHost.uploadBatches[peer] == batch {
		delete(b.encryptedHost.uploadBatches, peer)
	}
	return batch.acked
}

func (b *Bounce) noteEncryptedUploadAck(peer ID, hostID ID) {
	b.encryptedHost.uploadBatchesMutex.Lock()
	defer b.encryptedHost.uploadBatchesMutex.Unlock()
	batch, ok := b.encryptedHost.uploadBatches[peer]
	if !ok || !batch.remaining[hostID] {
		return
	}
	delete(batch.remaining, hostID)
	batch.acked++
	if len(batch.remaining) == 0 {
		close(batch.done)
	}
}

// generateEncryptedUploadCatchUpFor seals the next catchUpPayloadBudget batch of undelivered frames for an encrypted
// device directly, without ever sending real frame IDs or frame types in a referenceOffer.  It returns the catch-up,
// the random host copy IDs placed inside it, and whether more undelivered frames remain.
func (b *Bounce) generateEncryptedUploadCatchUpFor(peer ID, offerable *referenceOffer) (*catchUp, []ID, bool) {
	offeredIDs := referencedIDs(offerable.References)
	metadata := []catchUpFrameMetadata{}
	for _, rf := range referencedFrames {
		ids := offeredIDs[rf.frameType]
		if len(ids) == 0 {
			continue
		}
		loaded := loadCatchUpFrameMetadata(b.database, rf.table, ids)
		for i := range loaded {
			loaded[i].Type = rf.frameType
		}
		metadata = append(metadata, loaded...)
	}
	sort.Sort(sortableCatchUpFrameMetadata(metadata))

	cu := &catchUp{}
	copyIDs := []ID{}
	total := 0
	budget := b.limits.getCatchUpPayloadBudget()
	batchSize := b.limits.getCatchUpLoadBatchSize()
	owner, ownerKnown := b.peerOwner(peer)
	myID := b.currentUserID()

frames:
	for start := 0; start < len(metadata); start += batchSize {
		end := min(start+batchSize, len(metadata))
		window := metadata[start:end]

		idsByType := map[uint16][]ID{}
		for _, item := range window {
			idsByType[item.Type] = append(idsByType[item.Type], item.ID)
		}
		loaded := make(map[frameReference]broadcastable, len(window))
		for frameType, ids := range idsByType {
			rf := referencedFramesByType[frameType]
			for _, br := range rf.load(b, ids) {
				loaded[frameReference{FrameID: br.getID(), Type: br.getType()}] = br
			}
		}

		for _, item := range window {
			br, ok := loaded[frameReference{FrameID: item.ID, Type: item.Type}]
			if !ok {
				continue
			}
			if br.getScope(myID) == scopeSync && (!ownerKnown || owner != myID) {
				log.WithFields(log.Fields{
					"id":   br.getID(),
					"type": br.getType(),
					"peer": peer,
				}).Error("refusing to serve sync-scoped frame to a device that is not a sync device")
				continue
			}

			// An encrypted device is sent a sealed copy of the frame.  It cannot order what it cannot read, so the
			// copies go in the order a plain catch up carries the frames inside them, and the host keeps the order
			// they arrive in.
			ef := b.sealForHost(br, peer)
			if ef == nil {
				log.WithFields(log.Fields{
					"id":   br.getID(),
					"type": br.getType(),
				}).Debug("excluding broadcastable from catch up that could not be encrypted")
				continue
			}

			payload := ef.getPayload()
			if len(cu.Frames) > 0 && total+len(payload) > budget {
				// This copy was sealed and is not being sent, so no ack will ever name it
				b.forgetSealedCopy(ef.ID)
				cu.Incomplete = true
				break frames
			}
			cu.Frames = append(cu.Frames, frame{ID: ef.ID, Type: ef.getType(), Payload: payload})
			copyIDs = append(copyIDs, ef.ID)
			total += len(payload)
		}
	}

	return cu, copyIDs, cu.Incomplete || offerable.Incomplete
}

// sendEncryptedUploadCatchUp streams undelivered frames directly to an encrypted device as sealed catch-up batches.
// Plaintext devices never send referenceOffers to encrypted devices, because an encrypted device cannot recognise
// real frame IDs and would otherwise learn every frame's real ID and type before it is sealed.
func (b *Bounce) sendEncryptedUploadCatchUp(peer ID) {
	rd := b.getRemoteDevice(peer)
	if !rd.beginEncryptedUpload() {
		return
	}
	done := false
	defer func() {
		if !done {
			rd.finishCatchUp()
		}
	}()

	for {
		b.runEncryptedUploadCatchUp(peer, rd)
		if !rd.finishEncryptedUpload(!b.lifecycle.shutdownStarted.Load() && rd.connectedSockets() > 0) {
			done = true
			return
		}
	}
}

func (b *Bounce) runEncryptedUploadCatchUp(peer ID, rd *remoteDevice) {
	giveUpTime := time.Now().Add(1 * time.Minute)
	for {
		if b.lifecycle.shutdownStarted.Load() || rd.connectedSockets() < 1 {
			return
		}
		offerable := b.getReferenceOfferFor(peer)
		if len(offerable.References) == 0 {
			b.noteSyncOutboundComplete(peer)
			return
		}

		cu, copyIDs, more := b.generateEncryptedUploadCatchUpFor(peer, offerable)
		if len(cu.Frames) == 0 {
			b.noteSyncOutboundComplete(peer)
			return
		}

		batch := b.registerEncryptedUploadBatch(peer, copyIDs)
		b.sendDirect(peer, cu)

		timer := time.NewTimer(b.limits.getReferenceRetryInterval())
		select {
		case <-batch.done:
			timer.Stop()
		case <-b.lifecycle.done:
			timer.Stop()
			b.clearEncryptedUploadBatch(peer, batch)
			return
		case <-timer.C:
		}
		acked := b.clearEncryptedUploadBatch(peer, batch)

		if acked == len(copyIDs) {
			if !more {
				b.noteSyncOutboundComplete(peer)
				return
			}
			// All copies in this batch were acked and marked delivered; stream the next batch immediately.
			giveUpTime = time.Now().Add(1 * time.Minute)
			continue
		}

		// Some or all copies were not acked (for example during initial claim while the host's ownership
		// challenge is still finishing, or if untrusted storage is temporarily full). Retry until giveUpTime.
		if time.Now().After(giveUpTime) {
			return
		}
	}
}
