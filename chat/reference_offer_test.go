package chat

import (
	"fmt"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"io"
	"net"
	"runtime"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"gorm.io/gorm"
)

func rawReferenceOfferPeer(t *testing.T) (*Bounce, *Bounce, net.Conn) {
	t.Helper()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	peer := newBounceUser("Peer")
	t.Cleanup(peer.Shutdown)

	profile, ok := peer.currentUser()
	assert.True(t, ok)
	peer.attachUserDeviceListeners(&profile)
	peer.attachUserUpdates(&profile)
	raw, err := msgpack.Marshal(profile)
	assert.NoError(t, err)
	var contact user
	assert.NoError(t, msgpack.Unmarshal(raw, &contact))
	seedCarriedUser(t, me, contact)

	conn := dialTestEngine(t, peer, me)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		connected := me.getRemoteDevice(peer.localDeviceID).ConnectedSockets() > 0
		if connected && len(me.getReferenceOfferFor(peer.localDeviceID).References) > 0 {
			return me, peer, conn
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("reference offer peer was not connected with references to offer")
	return nil, nil, nil
}

func readReferenceOfferFrom(t *testing.T, conn net.Conn) referenceOffer {
	t.Helper()
	assert.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	for {
		frameType, payload, _, _, err := readFrame(conn, true)
		assert.NoError(t, err)
		if frameType != typeReferenceOffer {
			continue
		}
		var offer referenceOffer
		assert.NoError(t, msgpack.Unmarshal(payload, &offer))
		return offer
	}
}

func TestReferenceOfferRequestsDoNotPileUp(t *testing.T) {
	// Not t.Parallel(): asserts process-wide runtime.NumGoroutine() delta.
	me, peer, conn := rawReferenceOfferPeer(t)
	go io.Copy(io.Discard, conn)
	time.Sleep(100 * time.Millisecond)

	before := runtime.NumGoroutine()
	const requests = 2000
	for range requests {
		assert.NoError(t, writeFrame(conn, typeRequestReferenceOffer, []byte{}, 0, nil))
	}
	time.Sleep(300 * time.Millisecond)
	after := runtime.NumGoroutine()

	assert.True(t, after-before < requests/10,
		"reference offer requests left %d extra goroutines after %d requests", after-before, requests)
	assert.True(t, me.getRemoteDevice(peer.localDeviceID).ConnectedSockets() > 0)
}

func TestReferenceOfferRequestDuringSendRunsAfterIt(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, peer, conn := rawReferenceOfferPeer(t)
	first := readReferenceOfferFrom(t, conn)

	returned := make(chan struct{})
	go func() {
		me.sendReferences(peer.localDeviceID)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("a reference offer request waited behind the active send")
	}

	acknowledgement, err := msgpack.Marshal(&ack{References: []frameReference{{
		FrameID: first.ID,
		Type:    typeReferenceOffer,
	}}})
	assert.NoError(t, err)
	me.handleAck(peer.localDeviceID, acknowledgement, nil, false)

	second := readReferenceOfferFrom(t, conn)
	assert.NotEqual(t, first.ID, second.ID, "the request made during the active send must not be lost")
}

func TestIncompleteOffersAreTrackedPerEngine(t *testing.T) {
	t.Parallel()
	me := &Bounce{referenceState: newReferenceState()}
	other := &Bounce{referenceState: newReferenceState()}
	peer := newTestnet().deviceID

	me.setIncompleteOfferFrom(peer, true)
	other.setIncompleteOfferFrom(peer, false)

	assert.True(t, me.incompleteOfferFrom(peer))
	assert.False(t, other.incompleteOfferFrom(peer))
}

func TestAlreadyHeldIncompleteOfferRequestsNextPart(t *testing.T) {
	t.Parallel()
	me, peer, conn := rawReferenceOfferPeer(t)
	local, exists := me.getDeviceByID(me.localDeviceID)
	assert.True(t, exists)
	payload, err := msgpack.Marshal(&referenceOffer{
		ID:         NewID(),
		References: []frameReference{{FrameID: local.ID, Type: typeDevice}},
		Incomplete: true,
	})
	assert.NoError(t, err)
	assert.NoError(t, writeFrame(conn, typeReferenceOffer, payload, 0, nil))

	assert.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	for {
		frameType, _, _, _, err := readFrame(conn, true)
		assert.NoError(t, err)
		if frameType == typeRequestReferenceOffer {
			assert.False(t, me.incompleteOfferFrom(peer.localDeviceID))
			return
		}
	}
}

func offerContainsFrame(offer *referenceOffer, frameType uint16, id ID) bool {
	for _, ref := range offer.References {
		if ref.Type == frameType && ref.FrameID == id {
			return true
		}
	}
	return false
}

func TestDepartedMemberCannotReopenUpdateGroupOfferWindow(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	bobID := bob.currentUserID()
	bobDevID := bob.localDeviceID
	aliceID := alice.currentUserID()
	aliceDevID := alice.localDeviceID

	// Add a non-member contact (Dave) who knows Me, so we can also test the never-a-member variant.
	dave := newBounceUser("Dave")
	t.Cleanup(dave.Shutdown)
	assert.NoError(t, me.requestToAddUser(dave.newAddUserString()))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := me.getDeviceByID(dave.localDeviceID); found {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Disconnect everyone so delivery records are not written in the background while checking offers.
	offlineTestnet(me.network.Address())
	sever(t, me, alice)
	sever(t, me, bob)
	sever(t, me, dave)
	me.networkOffline()

	// Remove Bob, then rename the group at a strictly later timestamp so the control holds before any forgery.
	assert.NoError(t, me.removeUserFromGroup(groupID, bobID))
	var bobRemoval updateGroup
	assert.NoError(t, me.database.Where("target = ? AND type = ? AND data = ?", groupID, updateGroupTypeRemoveUser, bobID[:]).First(&bobRemoval).Error)
	assert.NoError(t, me.applyAndBroadcastUpdateGroup(&updateGroup{
		Actor:     me.currentUserID(),
		Target:    groupID,
		Timestamp: bobRemoval.Timestamp + 1,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("After Bob Left"),
	}))
	var renameAfterBob updateGroup
	assert.NoError(t, me.database.Where("target = ? AND type = ? AND data = ?", groupID, updateGroupTypeChangeName, []byte("After Bob Left")).First(&renameAfterBob).Error)

	t.Run("ForgedFutureDepartureByRemovedMember", func(t *testing.T) {
		bobOffer := me.getReferenceOfferFor(bobDevID)
		assert.True(t, offerContainsFrame(bobOffer, typeUpdateGroup, bobRemoval.ID), "departed member must still be offered their removal")
		assert.False(t, offerContainsFrame(bobOffer, typeUpdateGroup, renameAfterBob.ID), "control: post-removal rename is not offered before forgery")

		forgedReject := bnc01BuildUG(bob, bobID, groupID, int64(1)<<60, updateGroupTypeRespondToInvite, []byte{rejectInvite})
		deliverStored(me, bobDevID, bob, forgedReject, false)

		bobOfferAfterForgery := me.getReferenceOfferFor(bobDevID)
		assert.False(t, offerContainsFrame(bobOfferAfterForgery, typeUpdateGroup, renameAfterBob.ID),
			"forged future-dated departure must not reopen update-group offers for a removed member")
	})

	t.Run("FutureDatedSelfRemoval", func(t *testing.T) {
		futureLeave := bnc01BuildUG(alice, aliceID, groupID, int64(1)<<60, updateGroupTypeRemoveUser, aliceID[:])
		deliverStored(me, aliceDevID, alice, futureLeave, false)
		assert.False(t, me.userIsInGroup(groupID, aliceID))

		assert.NoError(t, me.renameGroup(groupID, "After Alice Future Left"))
		var renameAfterAlice updateGroup
		assert.NoError(t, me.database.Where("target = ? AND type = ? AND data = ?", groupID, updateGroupTypeChangeName, []byte("After Alice Future Left")).First(&renameAfterAlice).Error)

		aliceOffer := me.getReferenceOfferFor(aliceDevID)
		assert.False(t, offerContainsFrame(aliceOffer, typeUpdateGroup, renameAfterAlice.ID),
			"future-dated real departure must not expose updates saved after the departure")
	})

	t.Run("ForgedDepartureByNeverMember", func(t *testing.T) {
		daveReject := bnc01BuildUG(dave, dave.currentUserID(), groupID, int64(1)<<60, updateGroupTypeRespondToInvite, []byte{rejectInvite})
		deliverStored(me, dave.localDeviceID, dave, daveReject, false)

		daveOffer := me.getReferenceOfferFor(dave.localDeviceID)
		assert.False(t, offerContainsFrame(daveOffer, typeUpdateGroup, renameAfterBob.ID),
			"a contact who was never a member must not be offered group updates via a forged departure")
	})
}

func TestReferenceOfferLimitAndSyncCount(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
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
		assert.NoError(t, me.sendDirectMessage(alice.currentUserID(), fmt.Sprintf("limit msg %d", i), nil, NilID))
	}

	syncID := meSync.localDeviceID
	fullOffer := me.getReferenceOfferFor(syncID)
	assert.False(t, fullOffer.Incomplete)
	total := len(fullOffer.References)
	assert.True(t, total >= 6)

	// countReferencesForSyncDevice must match the exact uncapped sync offer count.
	assert.Equal(t, total, me.countReferencesForSyncDevice(syncID, me.currentUserID()))

	// Exact boundary: limit == total must NOT mark Incomplete.
	smallOffers(t, total, me)
	exactOffer := me.getReferenceOfferFor(syncID)
	assert.Equal(t, total, len(exactOffer.References))
	assert.False(t, exactOffer.Incomplete, "offer matching maximumReferencesPerOffer exactly must not be Incomplete")

	// One below total: limit == total-1 MUST mark Incomplete and stop at total-1 references.
	smallOffers(t, total-1, me)
	splitOffer := me.getReferenceOfferFor(syncID)
	assert.Equal(t, total-1, len(splitOffer.References))
	assert.True(t, splitOffer.Incomplete, "offer with remaining frames beyond limit must be Incomplete")
}

func TestProcessReferenceOfferSyncFastPathAndContactPrivacy(t *testing.T) {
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

	// Create 6 DMs to Alice and 2 DMs to Bob.
	for i := 0; i < 6; i++ {
		assert.NoError(t, me.sendDirectMessage(alice.currentUserID(), fmt.Sprintf("alice dm %d", i), nil, NilID))
	}
	for i := 0; i < 2; i++ {
		assert.NoError(t, me.sendDirectMessage(bob.currentUserID(), fmt.Sprintf("bob dm %d", i), nil, NilID))
	}

	var aliceDMs, bobDMs []directMessage
	assert.NoError(t, me.database.Where("xor = ?", xor(me.currentUserID(), alice.currentUserID())).Find(&aliceDMs).Error)
	assert.NoError(t, me.database.Where("xor = ?", xor(me.currentUserID(), bob.currentUserID())).Find(&bobDMs).Error)
	assert.Equal(t, 6, len(aliceDMs))
	assert.Equal(t, 2, len(bobDMs))

	// Shrink maximumReferencesPerOffer below the number of DMs to prove processReferenceOffer
	// does not silently drop acks for already-held frames beyond the per-offer cap.
	smallOffers(t, 2, me)

	// 1. Sync device offers all 6 Alice DMs + 2 Bob DMs -> all 8 must be acked despite smallOffers(2).
	var syncOffered []frameReference
	for _, dm := range aliceDMs {
		syncOffered = append(syncOffered, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}
	for _, dm := range bobDMs {
		syncOffered = append(syncOffered, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}
	reqs, acks := me.processReferenceOffer(meSync.localDeviceID, syncOffered)
	assert.Equal(t, 0, len(reqs))
	assert.Equal(t, len(syncOffered), len(acks), "sync device must ack every already-held frame beyond offer cap")

	// 2. Contact Alice offers all 6 of her DMs plus Bob's 2 DMs (probing) ->
	//    all 6 of Alice's DMs must be acked (not capped at 2), and Bob's 2 DMs must NOT be acked.
	reqs, acks = me.processReferenceOffer(alice.localDeviceID, syncOffered)
	assert.Equal(t, 0, len(reqs))
	assert.Equal(t, len(aliceDMs), len(acks), "contact must ack all authorized already-held frames beyond offer cap")
	acked := map[ID]bool{}
	for _, a := range acks {
		acked[a.FrameID] = true
	}
	for _, dm := range aliceDMs {
		assert.True(t, acked[dm.ID])
	}
	for _, dm := range bobDMs {
		assert.False(t, acked[dm.ID], "contact must not be able to probe another contact's DM via referenceOffer")
	}

	// 3. Re-offering the same Alice DMs after delivery records exist uses the batched delivery_records path.
	reqs, acks = me.processReferenceOffer(alice.localDeviceID, syncOffered)
	assert.Equal(t, 0, len(reqs))
	assert.Equal(t, len(aliceDMs), len(acks))
}

func TestSplitReferenceOfferOrdersStateBeforeMessagesAndMessagesChronologically(t *testing.T) {
	t.Parallel()
	// Every identity, settings, and group-consensus frame must precede bulk content frames so split
	// offers never deliver DMs/GMs before group-introduced users, confirmations, or blocked-group settings.
	stateTypes := []uint16{
		typeAddUser,
		typeDevice,
		typeUpdateDevice,
		typeUpdateSettings,
		typeUpdateUser,
		typeGroupCreation,
		typeUpdateGroup,
		typeConfirmation,
		typeUpdateDM,
	}
	contentTypes := []uint16{
		typeDirectMessage,
		typeGroupMessage,
		typeReadReceipt,
		typeFile,
		typeChunkOffer,
		typeEncryptedChunkOffer,
		typeDraft,
	}
	for _, st := range stateTypes {
		for _, ct := range contentTypes {
			assert.True(t, catchUpOrder[st] < catchUpOrder[ct], "state frame type %d must precede content frame type %d", st, ct)
		}
	}

	// When a split offer caps direct messages, getDirectMessagesToOffer must offer the earliest saved_at rows first.
	me, alice, _, _ := createUsersAndGroups(t)
	aliceDevID := alice.localDeviceID
	now := time.Now().Unix()

	dms := messagesFrom(me, alice.currentUserID(), 6)
	// Assign distinct SavedAt timestamps in reverse slice order so insertion order != chronological order.
	for i, dm := range dms {
		dm.SavedAt = now - int64(i)*10
		dm.WrittenAt = dm.SavedAt
		dm.ID = dm.generateID()
		assert.NoError(t, me.database.Session(&gorm.Session{SkipHooks: true}).Create(dm).Error)
	}

	offered := me.getDirectMessagesToOffer(aliceDevID, alice.currentUserID(), 3)
	assert.Equal(t, 3, len(offered))
	// dms[5], dms[4], dms[3] have the smallest SavedAt values (now-50, now-40, now-30).
	assert.Equal(t, dms[5].ID, offered[0].FrameID, "oldest saved_at DM must be offered first")
	assert.Equal(t, dms[4].ID, offered[1].FrameID, "second oldest saved_at DM must be offered second")
	assert.Equal(t, dms[3].ID, offered[2].FrameID, "third oldest saved_at DM must be offered third")
}
