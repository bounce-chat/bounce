package chat

import (
	"sort"
	"sync/atomic"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
)

// A reference request is sent in response to a reference offer if the offer contained frame references that
// are needed by the device
type referenceRequest struct {
	References []frameReference
}

func (rr *referenceRequest) getType() uint16 {
	return typeReferenceRequest
}

func (rr *referenceRequest) getPayload() []byte {
	bytes, err := msgpack.Marshal(rr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal reference request")
	}
	return bytes
}

func (b *Bounce) handleReferenceRequest(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	// Unmarshal the reference request
	var rr referenceRequest
	err := unmarshalMsgpack(payload, &rr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling reference request")
		return nil, false
	}

	rd := b.getRemoteDevice(peer)
	if !rd.beginCatchUp() {
		return nil, false
	}
	handedOff := false
	defer func() {
		if !handedOff {
			rd.finishCatchUp()
		}
	}()

	if b.encrypted {
		ecu := b.generateEncryptedCatchUpFor(peer, rr)
		ecu.onComplete = rd.finishCatchUp
		handedOff = true
		go b.sendDirect(peer, ecu)
		return nil, false
	}

	// Plaintext devices push sealed catch-ups directly to encrypted devices without reference offers or requests;
	// ignore any referenceRequest from a known encrypted device.
	encryptedDeviceCacheMutex.Lock()
	_, encryptedPeer := encryptedDeviceCache[peer]
	encryptedDeviceCacheMutex.Unlock()
	if encryptedPeer {
		return nil, false
	}

	cu := b.generateCatchUpFor(peer, rr)
	if len(cu.Frames) == 0 {
		return nil, false
	}
	cu.onComplete = rd.finishCatchUp
	handedOff = true
	go b.sendDirect(peer, cu)
	return nil, false
}

const defaultCatchUpLoadBatchSize = 128

var catchUpLoadBatchSize atomic.Int64

func currentCatchUpLoadBatchSize() int {
	if size := int(catchUpLoadBatchSize.Load()); size > 0 {
		return size
	}
	return defaultCatchUpLoadBatchSize
}

func (b *Bounce) generateCatchUpFor(peer ID, rr referenceRequest) *catchUp {
	peerDev, hasPeerDev := b.getDeviceByID(peer)
	if !hasPeerDev {
		return &catchUp{}
	}

	myID := b.currentUserID()
	requestedIDs := referencedIDs(rr.References)
	isActiveSyncPeer := b.isActiveSyncPeer(peer)

	metadata := []catchUpFrameMetadata{}
	if isActiveSyncPeer {
		// Non-revoked sync devices are authorized for every frame in the DB; skip
		// scanning all 16 offer queries and just exclude frames already delivered to peer.
		delivered := b.framesDeliveredTo(rr.References, peer)
		for _, rf := range referencedFrames {
			req := requestedIDs[rf.frameType]
			if len(req) == 0 {
				continue
			}
			deliverable := make([]ID, 0, len(req))
			seen := make(map[ID]struct{}, len(req))
			for _, id := range req {
				if _, dup := seen[id]; dup {
					continue
				}
				seen[id] = struct{}{}
				if delivered[frameReference{FrameID: id, Type: rf.frameType}] {
					continue
				}
				deliverable = append(deliverable, id)
			}
			if len(deliverable) == 0 {
				continue
			}
			loaded := loadCatchUpFrameMetadata(b.database, rf.table, deliverable)
			for i := range loaded {
				loaded[i].Type = rf.frameType
			}
			metadata = append(metadata, loaded...)
		}
	} else {
		// For contacts (and revoked devices requesting their own revocation), query only
		// the specific frame types requested without the per-offer size cap.
		catchUpMutex.Lock()
		deliveryRecordMutex.Lock()
		offeredByType := map[uint16][]ID{}
		for _, rf := range referencedFrames {
			if len(requestedIDs[rf.frameType]) == 0 {
				continue
			}
			refs := rf.offer(b, peer, peerDev.UserID, 0)
			if len(refs) == 0 {
				continue
			}
			ids := make([]ID, len(refs))
			for i, ref := range refs {
				ids[i] = ref.FrameID
			}
			offeredByType[rf.frameType] = ids
		}
		deliveryRecordMutex.Unlock()
		catchUpMutex.Unlock()

		for _, rf := range referencedFrames {
			deliverable := getValidRequestedIDs(offeredByType[rf.frameType], requestedIDs[rf.frameType])
			if len(deliverable) == 0 {
				continue
			}
			loaded := loadCatchUpFrameMetadata(b.database, rf.table, deliverable)
			for i := range loaded {
				loaded[i].Type = rf.frameType
			}
			metadata = append(metadata, loaded...)
		}
	}
	sort.Sort(sortableCatchUpFrameMetadata(metadata))

	cu := &catchUp{}
	total := 0
	budget := currentCatchUpPayloadBudget()
	batchSize := currentCatchUpLoadBatchSize()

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
			if br.getScope(myID) == scopeSync && !isActiveSyncPeer {
				log.WithFields(log.Fields{
					"id":   br.getID(),
					"type": br.getType(),
					"peer": peer,
				}).Error("refusing to serve sync-scoped frame to a device that is not a sync device")
				continue
			}

			s, ok := br.(catchUpAble)
			if !ok {
				log.Error("broadcastable frame is not also a catchUpAble frame")
				continue
			}

			frameType, payload, sigVersion, sigData, ok := b.resolveWireFrame(s)
			if !ok {
				continue
			}
			frameSize := len(payload) + len(sigData)
			if len(cu.Frames) > 0 && total+frameSize > budget {
				cu.Incomplete = true
				break frames
			}
			cu.Frames = append(cu.Frames, frame{
				ID:               s.getID(),
				Type:             frameType,
				Payload:          payload,
				SignatureVersion: sigVersion,
				SignatureData:    sigData,
			})
			total += frameSize
		}
	}

	return cu
}

// Given two lists of IDs, one representing the original offer and the other representing what
// was requested by the peer, separate them into the valid requested IDs and the IDs that we
// can assume were already delivered because they were not requested.
func getValidRequestedIDs(originalOffer []ID, requested []ID) []ID {
	requestedSet := []ID{}

	offeredCache := make(map[ID]bool)
	for _, offeredID := range originalOffer {
		if _, present := offeredCache[offeredID]; present {
			log.WithFields(log.Fields{
				"id": offeredID,
			}).Warn("duplicate ID in reference offer generated locally")
			continue
		}
		offeredCache[offeredID] = true
	}

	for _, requestedID := range requested {
		// Make sure that this requested ID is something we are still offering, and skip it if not.
		// This can sometimes happen for legitimate reasons and is not automatically evidence of bad
		// behavior from a client.
		if _, present := offeredCache[requestedID]; !present {
			log.WithFields(log.Fields{
				"id": requestedID,
			}).Debug("reference request asks for ID not present in reference offer")
			continue
		}

		// Include the requested ID in the requested set
		requestedSet = append(requestedSet, requestedID)
	}

	return requestedSet
}
