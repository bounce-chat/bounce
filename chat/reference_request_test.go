package chat

import (
	"bytes"
	"fmt"
	"github.com/bounce-chat/bounce/chat/internal/wire"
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
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	dms := messagesFrom(me, alice.currentUserID(), 12)
	saveTestDirectMessages(t, me, dms)
	references := []frameReference{}
	for _, dm := range dms {
		references = append(references, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}
	sample := testFrameFor(me, dms[0])
	budget := 5 * (len(sample.Payload) + len(sample.SignatureData))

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
					if r.Text != "" {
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
	observer.limits.catchUpPayloadBudget.Store(int64(budget))
	observer.limits.catchUpLoadBatchSize.Store(4)
	cu := observer.generateCatchUpFor(alice.localDeviceID, referenceRequest{References: references})
	assert.Equal(t, 5, len(cu.Frames))
	assert.True(t, cu.Incomplete)
	assert.Equal(t, int64(8), loaded.Load(), "loading must stop at the batch that fills the budget without loading later batches")
}

func TestEncryptedReferenceRequestLoadsOnlyOnePart(t *testing.T) {
	t.Parallel()
	b := &Bounce{encrypted: true, platform: Platform{ConfigDirectory: t.TempDir()}}
	_, err := b.openEncryptedDatabase(randomTestBytes(masterKeySize))
	assert.NoError(t, err)
	database, err := b.database.DB()
	assert.NoError(t, err)
	t.Cleanup(func() { database.Close() })

	// The peer has asked for one mailbox, and every stored copy is in it
	peer := newTestnet().deviceID
	label := randomTestBytes(mailboxLabelSize)
	b.encryptedHost.peerMailboxLabelsMutex.Lock()
	b.encryptedHost.peerMailboxLabels = map[ID]map[string]bool{
		peer: {string(label): true},
	}
	b.encryptedHost.peerMailboxLabelsMutex.Unlock()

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
	smallBudget(t, 3*payloadSize, b)
	b.limits.catchUpLoadBatchSize.Store(2)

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
	t.Parallel()
	me, peer, _ := rawReferenceOfferPeer(t)
	peerID := peer.localDeviceID
	rd := me.getRemoteDevice(peerID)
	assert.True(t, rd.BeginCatchUp())
	t.Cleanup(rd.FinishCatchUp)

	offer := me.getReferenceOfferFor(peerID)
	payload, err := msgpack.Marshal(&referenceRequest{References: offer.References})
	assert.NoError(t, err)
	queued := len(rd.Messages)
	me.handleReferenceRequest(peerID, payload, nil, false)
	assert.Equal(t, queued, len(rd.Messages))
}

func TestBackedUpQueueDropsCatchUpAndReleasesSlot(t *testing.T) {
	t.Parallel()
	rd := newRemoteDevice(NewID())
	rd.Messages = make(chan sendable, 1)
	rd.Messages <- &keepAlive{}
	rd.Sockets = []*socket{{Alive: true, LastRead: time.Now()}}
	assert.True(t, rd.BeginCatchUp())

	cu := &catchUp{OnComplete: rd.FinishCatchUp}
	rd.Send(cu)
	assert.Equal(t, 1, len(rd.Messages))
	assert.True(t, rd.BeginCatchUp(), "the dropped catch up did not release the peer's slot")
	rd.FinishCatchUp()
}

func TestDisconnectReleasesQueuedCatchUp(t *testing.T) {
	t.Parallel()
	rd := newRemoteDevice(NewID())
	assert.True(t, rd.BeginCatchUp())
	rd.Messages <- &catchUp{OnComplete: rd.FinishCatchUp}

	drain(rd.Messages)
	assert.True(t, rd.BeginCatchUp(), "the disconnected peer's queued catch up did not release its slot")
	rd.FinishCatchUp()
}

func TestGenerateCatchUpSyncFastPathAndScopedContactAuth(t *testing.T) {
	t.Parallel()
	me, alice, bob, _ := createUsersAndGroups(t)
	disconnectFrom(t, me, alice)
	disconnectFrom(t, me, bob)

	meSync := newBounceUser("MeSync")
	t.Cleanup(meSync.Shutdown)
	now := time.Now().Unix()
	syncDev := device{ContentFrame: wire.ContentFrame{ID: meSync.localDeviceID,
		Nonce: newNonce()}, UserID: me.currentUserID(),
		SignatureGeneration: meSync.localSigGen,
		PublicSigningKey:    meSync.localPublicSignKey,
		Timestamp:           now,
		SelfSignature:       []byte("sig"),
		Listeners: []listener{{
			ID:        NewID(),
			DeviceID:  meSync.localDeviceID,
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
	smallOffers(t, 2, me)

	var allRefs []frameReference
	for _, dm := range aliceDMs {
		allRefs = append(allRefs, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}
	for _, dm := range bobDMs {
		allRefs = append(allRefs, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}

	// Mark 1 Alice DM already delivered to meSync; sync fast-path should serve the remaining 7.
	syncID := meSync.localDeviceID
	me.markFrameDelivered(aliceDMs[0].ID, typeDirectMessage, syncID)
	syncCU := me.generateCatchUpFor(syncID, referenceRequest{References: allRefs})
	assert.Equal(t, 7, len(syncCU.Frames), "sync peer should receive all requested undelivered frames beyond offer cap")
	for _, fr := range syncCU.Frames {
		assert.NotEqual(t, aliceDMs[0].ID, fr.ID, "already-delivered frame must be skipped")
	}

	// Contact Alice asks for all 6 of her DMs plus Bob's 2 DMs -> receives all 6 of hers and 0 of Bob's.
	aliceCU := me.generateCatchUpFor(alice.localDeviceID, referenceRequest{References: allRefs})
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
	me.devicePool.RevokedMutex.Lock()
	me.devicePool.RevokedDevices[syncID] = true
	me.devicePool.RevokedMutex.Unlock()
	revoke := updateDevice{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, Author: me.currentUserID(),
		Target:    syncDev.ID,
		Type:      updateDeviceTypeRevoke,
		Timestamp: now + 1,
	}
	revoke.ID = revoke.generateID()
	revokeSig := testSignStruct(me, typeUpdateDevice, &revoke)
	testSaveSignedFrame(t, me, &revoke, revokeSig)

	revokedReqs := append([]frameReference{{FrameID: revoke.ID, Type: typeUpdateDevice}}, allRefs...)
	revokedCU := me.generateCatchUpFor(syncID, referenceRequest{References: revokedReqs})
	assert.Equal(t, 1, len(revokedCU.Frames), "revoked device must receive only its own revocation frame")
	assert.Equal(t, revoke.ID, revokedCU.Frames[0].ID)
}
