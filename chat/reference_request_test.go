package chat

import (
	"bytes"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestReferenceRequestLoadsOnlyOnePart(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)
	dms := messagesFrom(me, alice.currentUserID(), 12)
	references := []frameReference{}
	for _, dm := range dms {
		assert.NoError(t, me.database.Create(dm).Error)
		references = append(references, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}
	smallBudget(t, 5*len(dms[0].getPayload()))
	prevBatch := catchUpLoadBatchSize.Swap(4)
	t.Cleanup(func() { catchUpLoadBatchSize.Store(prevBatch) })

	// Open an isolated GORM handle on the same sql.DB so registering a test callback never races with
	// background peer goroutines querying me.database.
	sqlDB, err := me.database.DB()
	assert.NoError(t, err)
	observedDB, err := gorm.Open(sqlite.Dialector{Conn: sqlDB}, &gorm.Config{Logger: logger.Discard})
	assert.NoError(t, err)

	var loaded atomic.Int64
	assert.NoError(t, observedDB.Callback().Query().After("gorm:query").Register(
		"count_reference_request_direct_messages",
		func(db *gorm.DB) {
			if rows, ok := db.Statement.Dest.(*[]directMessage); ok {
				for _, r := range *rows {
					if len(r.OriginalPayload) > 0 {
						loaded.Add(1)
					}
				}
			}
		},
	))

	observer := &Bounce{
		database:          observedDB,
		referenceDatabase: me.referenceDatabase,
		network:           me.network,
		localDeviceID:     me.localDeviceID,
		referenceState:    newReferenceState(),
		consensusStore:    me.consensusStore,
		devicePool:        me.devicePool,
	}
	cu := observer.generateCatchUpFor(alice.currentDeviceID(), referenceRequest{References: references})
	assert.Equal(t, 5, len(cu.Frames))
	assert.True(t, cu.Incomplete)
	assert.Equal(t, int64(8), loaded.Load(), "loading must stop at the batch that fills the budget without loading later batches")
}

func TestEncryptedReferenceRequestLoadsOnlyOnePart(t *testing.T) {
	b := &Bounce{encrypted: true, platform: Platform{ConfigDirectory: t.TempDir()}}
	b.openEncryptedDatabase(randomTestBytes(masterKeySize))
	database, err := b.database.DB()
	assert.NoError(t, err)
	t.Cleanup(func() { database.Close() })

	// The peer has asked for one mailbox, and every stored copy is in it
	peer := newTestnet().deviceID
	label := randomTestBytes(mailboxLabelSize)
	b.peerMailboxLabelsMutex.Lock()
	b.peerMailboxLabels = map[ID]map[string]bool{
		peer: {string(label): true},
	}
	b.peerMailboxLabelsMutex.Unlock()

	const payloadSize = 64
	references := []frameReference{}
	for i := 0; i < 6; i++ {
		ef := encryptedFrame{
			ID:      NewID(),
			Payload: bytes.Repeat([]byte{byte(i)}, payloadSize),
			Slot:    randomSlot(),
			Mailboxes: []mailboxEntry{{
				Label:      label,
				Tag:        randomTestBytes(mailboxTagSize),
				WrappedDEK: randomTestBytes(60),
			}},
		}
		assert.NoError(t, b.database.Create(&ef).Error)
		references = append(references, frameReference{FrameID: ef.ID, Type: typeEncryptedFrame})
	}
	smallBudget(t, 3*payloadSize)
	prevBatch := catchUpLoadBatchSize.Swap(2)
	t.Cleanup(func() { catchUpLoadBatchSize.Store(prevBatch) })

	var loaded atomic.Int64
	assert.NoError(t, b.database.Callback().Query().After("gorm:query").Register(
		"count_reference_request_encrypted_frames",
		func(db *gorm.DB) {
			if rows, ok := db.Statement.Dest.(*[]encryptedFrame); ok {
				loaded.Add(int64(len(*rows)))
			}
		},
	))

	ecu := b.generateEncryptedCatchUpFor(peer, referenceRequest{References: references})
	assert.Equal(t, 3, len(ecu.Frames))
	assert.True(t, ecu.Incomplete)
	assert.Equal(t, int64(4), loaded.Load(), "only the batches up to the payload budget are loaded")
	for i, er := range ecu.Frames {
		assert.Equal(t, references[i].FrameID, er.ID, "the copies are served in the order they arrived")
	}
}

func TestReferenceRequestIsIgnoredWhileCatchUpIsInFlight(t *testing.T) {
	me, peer, _ := rawReferenceOfferPeer(t)
	peerID := peer.currentDeviceID()
	rd := me.getRemoteDevice(peerID)
	assert.True(t, rd.beginCatchUp())
	t.Cleanup(rd.finishCatchUp)

	offer := me.getReferenceOfferFor(peerID)
	payload, err := msgpack.Marshal(&referenceRequest{References: offer.References})
	assert.NoError(t, err)
	queued := len(rd.messages)
	me.handleReferenceRequest(peerID, payload, false)
	assert.Equal(t, queued, len(rd.messages))
}

func TestBackedUpQueueDropsCatchUpAndReleasesSlot(t *testing.T) {
	rd := newRemoteDevice(NewID())
	rd.messages = make(chan sendable, 1)
	rd.messages <- &keepAlive{}
	rd.sockets = []*socket{{alive: true, lastRead: time.Now()}}
	assert.True(t, rd.beginCatchUp())

	cu := &catchUp{onComplete: rd.finishCatchUp}
	rd.send(cu)
	assert.Equal(t, 1, len(rd.messages))
	assert.True(t, rd.beginCatchUp(), "the dropped catch up did not release the peer's slot")
	rd.finishCatchUp()
}

func TestDisconnectReleasesQueuedCatchUp(t *testing.T) {
	rd := newRemoteDevice(NewID())
	assert.True(t, rd.beginCatchUp())
	rd.messages <- &catchUp{onComplete: rd.finishCatchUp}

	drain(rd.messages)
	assert.True(t, rd.beginCatchUp(), "the disconnected peer's queued catch up did not release its slot")
	rd.finishCatchUp()
}

func TestGenerateCatchUpSyncFastPathAndScopedContactAuth(t *testing.T) {
	me, alice, bob, _ := createUsersAndGroups(t)
	disconnectFrom(t, me, alice)
	disconnectFrom(t, me, bob)

	meSync := newBounceUser("MeSync")
	t.Cleanup(meSync.Shutdown)
	now := time.Now().Unix()
	syncDev := device{
		ID:                  meSync.currentDeviceID(),
		Nonce:               newNonce(),
		UserID:              me.currentUserID(),
		SignatureGeneration: meSync.localSigGen,
		PublicSigningKey:    meSync.localPublicSignKey,
		Timestamp:           now,
		SelfSignature:       []byte("sig"),
		Listeners: []listener{{
			ID:        NewID(),
			DeviceID:  meSync.currentDeviceID(),
			Timestamp: now,
			Network:   meSync.network.Name(),
			Address:   meSync.network.Address(),
		}},
	}
	assert.NoError(t, me.database.Create(&syncDev).Error)

	for i := 0; i < 6; i++ {
		assert.NoError(t, me.sendDirectMessage(alice.currentUserID(), fmt.Sprintf("cu alice %d", i), nil, NilID))
	}
	for i := 0; i < 2; i++ {
		assert.NoError(t, me.sendDirectMessage(bob.currentUserID(), fmt.Sprintf("cu bob %d", i), nil, NilID))
	}

	var aliceDMs, bobDMs []directMessage
	assert.NoError(t, me.database.Where("xor = ?", xor(me.currentUserID(), alice.currentUserID())).Order("saved_at asc").Find(&aliceDMs).Error)
	assert.NoError(t, me.database.Where("xor = ?", xor(me.currentUserID(), bob.currentUserID())).Order("saved_at asc").Find(&bobDMs).Error)
	assert.Equal(t, 6, len(aliceDMs))
	assert.Equal(t, 2, len(bobDMs))

	// Shrink maximumReferencesPerOffer below the request count to prove generateCatchUpFor
	// does not truncate authorized requests via getReferenceOfferFor's per-offer cap.
	smallOffers(t, 2)

	var allRefs []frameReference
	for _, dm := range aliceDMs {
		allRefs = append(allRefs, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}
	for _, dm := range bobDMs {
		allRefs = append(allRefs, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}

	// Mark 1 Alice DM already delivered to meSync; sync fast-path should serve the remaining 7.
	syncID := meSync.currentDeviceID()
	me.markFrameDelivered(aliceDMs[0].ID, typeDirectMessage, syncID)
	syncCU := me.generateCatchUpFor(syncID, referenceRequest{References: allRefs})
	assert.Equal(t, 7, len(syncCU.Frames), "sync peer should receive all requested undelivered frames beyond offer cap")
	for _, fr := range syncCU.Frames {
		assert.NotEqual(t, aliceDMs[0].ID, fr.ID, "already-delivered frame must be skipped")
	}

	// Contact Alice asks for all 6 of her DMs plus Bob's 2 DMs -> receives all 6 of hers and 0 of Bob's.
	aliceCU := me.generateCatchUpFor(alice.currentDeviceID(), referenceRequest{References: allRefs})
	assert.Equal(t, 6, len(aliceCU.Frames), "contact should receive all authorized frames beyond offer cap")
	served := map[ID]bool{}
	for _, fr := range aliceCU.Frames {
		served[fr.ID] = true
	}
	for _, dm := range aliceDMs {
		assert.True(t, served[dm.ID])
	}
	for _, dm := range bobDMs {
		assert.False(t, served[dm.ID], "contact must not receive another contact's DMs")
	}

	// Revoked device can still request its own revocation frame and nothing else.
	assert.NoError(t, me.database.Model(&device{}).Where("id = ?", syncDev.ID).Update("revoked_at", now+1).Error)
	me.devicePool.revokedMutex.Lock()
	me.devicePool.revokedDevices[syncID] = true
	me.devicePool.revokedMutex.Unlock()
	revoke := updateDevice{
		SignedFrame: SignedFrame{
			OriginalPayload: []byte("revoke-payload"),
			Signature:       []byte("sig"),
			Signer:          me.currentDeviceID(),
		},
		Nonce:     newNonce(),
		Author:    me.currentUserID(),
		Target:    syncDev.ID,
		Type:      updateDeviceTypeRevoke,
		Timestamp: now + 1,
	}
	revoke.ID = revoke.generateID()
	assert.NoError(t, me.database.Create(&revoke).Error)

	revokedReqs := append([]frameReference{{FrameID: revoke.ID, Type: typeUpdateDevice}}, allRefs...)
	revokedCU := me.generateCatchUpFor(syncID, referenceRequest{References: revokedReqs})
	assert.Equal(t, 1, len(revokedCU.Frames), "revoked device must receive only its own revocation frame")
	assert.Equal(t, revoke.ID, revokedCU.Frames[0].ID)
}
