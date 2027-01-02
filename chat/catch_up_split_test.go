package chat

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"gorm.io/gorm"
)

// A catch up is bounded in size.  When a peer asks for more than fits, it gets the earliest frames and a flag saying
// there is more; once it has handled those it immediately asks for the rest.  Stages therefore arrive in order
// however the wire reorders them, because each is requested only after the previous one was processed, and the
// answering device remembers nothing between stages.

// smallBudget shrinks catch ups on the given engines so that a handful of messages need several stages
func smallBudget(t *testing.T, bytes int, engines ...*Bounce) {
	t.Helper()
	for _, b := range engines {
		if b != nil {
			b.limits.catchUpPayloadBudget.Store(int64(bytes))
		}
	}
}

// messagesFrom builds n signed direct messages from author to counterparty, saved one second apart
func messagesFrom(author *Bounce, counterparty ID, n int) []*directMessage {
	dms := []*directMessage{}
	base := time.Now().Unix() - int64(n)
	for i := 0; i < n; i++ {
		dm := &directMessage{Signer: author.localDeviceID, Nonce: newNonce(), Author: author.currentUserID(), Xor: xor(author.currentUserID(), counterparty), Text: fmt.Sprintf("message %02d", i), WrittenAt: base + int64(i), SavedAt: base + int64(i)}
		dm.ID = dm.generateID()
		sig := testSignStruct(author, typeDirectMessage, dm)
		testCacheSig(dm.ID, sig)
		dms = append(dms, dm)
	}
	return dms
}

func saveTestDirectMessages(t *testing.T, b *Bounce, dms []*directMessage) {
	t.Helper()
	for _, dm := range dms {
		sig, ok := testCachedSig(dm.ID)
		assert.True(t, ok)
		testSaveSignedFrame(t, b, dm, sig)
	}
}

func TestACatchUpStopsAtItsBudgetAndSaysSo(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	// Keep me and alice disconnected so background catch-ups cannot deliver and ack dms mid-test.
	sever(t, me, alice)
	dms := messagesFrom(me, alice.currentUserID(), 12)
	savedAts := make([]int64, len(dms))
	for i, dm := range dms {
		savedAts[i] = dm.SavedAt
	}
	saveTestDirectMessages(t, me, dms)
	for i, dm := range dms {
		assert.NoError(t, me.database.Model(&directMessage{}).Where("id = ?", dm.ID).Update("saved_at", savedAts[i]).Error)
	}
	sample := testFrameFor(me, dms[0])
	oneFrame := len(sample.Payload) + len(sample.SignatureData)
	smallBudget(t, 5*oneFrame, me)

	refsFor := func(msgs []*directMessage) referenceRequest {
		refs := make([]frameReference, len(msgs))
		for i, dm := range msgs {
			refs[i] = frameReference{FrameID: dm.ID, Type: typeDirectMessage}
		}
		return referenceRequest{References: refs}
	}

	// Stage one: the earliest five, and a flag
	cu := me.generateCatchUpFor(alice.localDeviceID, refsFor(dms))
	var stage catchUp
	assert.NoError(t, msgpack.Unmarshal(cu.getPayload(), &stage))
	assert.True(t, stage.Incomplete)
	assert.Equal(t, 5, len(stage.Frames))
	for i, fr := range stage.Frames {
		assert.Equal(t, dms[i].ID, fr.ID, "frames come in the order they were saved")
	}

	// Later stages: what was left, until it all fits
	remaining := me.generateCatchUpFor(alice.localDeviceID, refsFor(dms[5:]))
	assert.NoError(t, msgpack.Unmarshal(remaining.getPayload(), &stage))
	assert.True(t, stage.Incomplete)
	assert.Equal(t, dms[5].ID, stage.Frames[0].ID)
	last := me.generateCatchUpFor(alice.localDeviceID, refsFor(dms[10:]))
	assert.NoError(t, msgpack.Unmarshal(last.getPayload(), &stage))
	assert.False(t, stage.Incomplete)
	assert.Equal(t, 2, len(stage.Frames))

	// A single frame larger than the whole budget still goes, alone, rather than never
	smallBudget(t, oneFrame/2, me)
	alone := me.generateCatchUpFor(alice.localDeviceID, refsFor(dms[:2]))
	assert.NoError(t, msgpack.Unmarshal(alone.getPayload(), &stage))
	assert.Equal(t, 1, len(stage.Frames))
	assert.True(t, stage.Incomplete)
}

func TestAnIncompleteCatchUpIsFollowedAtOnceByARequestForTheRest(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	dms := messagesFrom(me, alice.currentUserID(), 6)

	// Alice has been offered all six by me and has requested them
	offered := []frameReference{}
	for _, dm := range dms {
		offered = append(offered, frameReference{FrameID: dm.ID, Type: typeDirectMessage})
	}
	alice.loadReferenceOffer(me.localDeviceID, offered)
	alice.referenceDatabase.Table("frame_references").Where("peer = ?", me.localDeviceID).Updates(map[string]interface{}{"state": referenceStateRequested, "last_action": 1})

	// The first stage carries three and says more is coming
	stage := catchUp{Incomplete: true}
	for _, dm := range dms[:3] {
		stage.Frames = append(stage.Frames, testFrameFor(me, dm))
	}
	payload, _ := msgpack.Marshal(stage)
	alice.handleCatchUp(me.localDeviceID, payload, nil, false)

	// Alice holds the three, has forgotten their references, and has just re-requested the other three from me
	for _, dm := range dms[:3] {
		var n int64
		alice.database.Model(&directMessage{}).Where("id = ?", dm.ID).Count(&n)
		assert.Equal(t, int64(1), n)
	}
	// (The live fixture may have offered Alice other frames of mine meanwhile; those are swept into the same request,
	// so the check is on the six we know about rather than on the total.)
	var left []frameReference
	alice.referenceDatabase.Where("peer = ?", me.localDeviceID).Find(&left)
	remaining := map[ID]frameReference{}
	for _, fr := range left {
		remaining[fr.FrameID] = fr
	}
	for _, dm := range dms[:3] {
		_, still := remaining[dm.ID]
		assert.False(t, still, "a delivered frame's reference is gone")
	}
	for _, dm := range dms[3:] {
		fr, still := remaining[dm.ID]
		assert.True(t, still)
		assert.Equal(t, referenceStateRequested, fr.State)
		assert.True(t, fr.LastAction >= time.Now().UnixMilli()-2000, "requested again just now, not left for the retry timer")
	}
}

func TestInitialSyncCompletesOnlyWithTheFinalStage(t *testing.T) {
	t.Parallel()
	_, alice, _, _ := createUsersAndGroups(t)
	// A source that is not a live peer, so no real catch up from it can arrive mid-test and end the sync for us
	source := newTestnet().deviceID
	alice.setWaitingForInitialSyncFrom(source)

	incomplete, _ := msgpack.Marshal(catchUp{Incomplete: true})
	alice.handleCatchUp(source, incomplete, nil, false)
	assert.Equal(t, source, alice.waitingForInitialSyncFrom(), "still syncing while stages remain")

	complete, _ := msgpack.Marshal(catchUp{})
	alice.handleCatchUp(source, complete, nil, false)
	assert.Equal(t, NilID, alice.waitingForInitialSyncFrom())
}

// sever closes every socket between two peers and waits until both sides agree
func sever(t *testing.T, a, b *Bounce) {
	t.Helper()
	for _, n := range a.localNetworks() {
		a.devicePool.updateLastDialOnNetwork(b.localDeviceID, n.Name())
	}
	for _, n := range b.localNetworks() {
		b.devicePool.updateLastDialOnNetwork(a.localDeviceID, n.Name())
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.devicePool.closePendingHandshakes()
		b.devicePool.closePendingHandshakes()
		a.getRemoteDevice(b.localDeviceID).shutdown()
		b.getRemoteDevice(a.localDeviceID).shutdown()
		if a.getRemoteDevice(b.localDeviceID).connectedSockets() == 0 && b.getRemoteDevice(a.localDeviceID).connectedSockets() == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("peers never disconnected")
}

// redial has a dial b again, ignoring the dial cooldown, and waits until both sides see a connected socket
func redial(t *testing.T, a, b *Bounce) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if a.getRemoteDevice(b.localDeviceID).connectedSockets() > 0 && b.getRemoteDevice(a.localDeviceID).connectedSockets() > 0 {
			return
		}
		if a.getRemoteDevice(b.localDeviceID).connectedSockets() == 0 {
			a.devicePool.clearDialCooldown(b.localDeviceID)
			a.tryDialing(b.localDeviceID, a.defaultNetworkPreference())
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("peers never reconnected")
}

func TestABacklogSyncsInStagesOverTheNetwork(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, alice, _, _ := createUsersAndGroups(t)
	sample := testFrameFor(me, messagesFrom(me, alice.currentUserID(), 1)[0])
	oneFrame := len(sample.Payload) + len(sample.SignatureData)
	smallBudget(t, 4*oneFrame, me, alice)

	// Alice goes offline and I write her twenty messages
	sever(t, me, alice)
	for i := 0; i < 20; i++ {
		me.sendDirectMessage(alice.currentUserID(), fmt.Sprintf("while you were out %02d", i), nil, NilID)
	}

	// She comes back; the reference flow delivers all twenty in several catch ups, each requested only after the
	// previous one was handled
	redial(t, alice, me)
	deadline := time.Now().Add(15 * time.Second)
	var n int64
	for time.Now().Before(deadline) {
		alice.database.Model(&directMessage{}).Where("text LIKE ?", "while you were out%").Count(&n)
		if n == 20 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	assert.Equal(t, int64(20), n)
}

// Catch ups to and from an encrypted device are staged the same way.  The host cannot read what it stores, so the
// only order it has is the order copies arrived in, and that is the order it serves them in.

func TestAHostServesTheEarliestCopiesThatFitAndSaysThereIsMore(t *testing.T) {
	t.Parallel()
	_, alice, bob, _ := createUsersAndGroups(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	sever(t, bob, host)

	// Twelve copies arrive within the same second, so nothing but their arrival tells them apart
	requested := referenceRequest{}
	copies := []*encryptedFrame{}
	for _, dm := range messagesFrom(bob, alice.currentUserID(), 12) {
		ef := sealForHost(t, bob, dm, host)
		payload, _ := msgpack.Marshal(ef)
		host.handleEncryptedFrame(bob.localDeviceID, payload, nil, false)
		copies = append(copies, ef)
		// Asked for newest first, to show the answer does not follow the order of the request
		requested.References = append([]frameReference{{FrameID: ef.ID, Type: typeEncryptedFrame}}, requested.References...)
	}
	smallBudget(t, 5*len(copies[0].Payload), host)

	stage := host.generateEncryptedCatchUpFor(bob.localDeviceID, requested)
	assert.True(t, stage.Incomplete)
	assert.Equal(t, 5, len(stage.Frames))
	for i, er := range stage.Frames {
		assert.Equal(t, copies[i].ID, er.ID, "copies are served in the order they arrived")
	}

	// What is left, asked for again, picks up where the first stage stopped
	rest := referenceRequest{}
	for _, ef := range copies[5:] {
		rest.References = append(rest.References, frameReference{FrameID: ef.ID, Type: typeEncryptedFrame})
	}
	stage = host.generateEncryptedCatchUpFor(bob.localDeviceID, rest)
	assert.True(t, stage.Incomplete)
	assert.Equal(t, copies[5].ID, stage.Frames[0].ID)
	last := referenceRequest{}
	for _, ef := range copies[10:] {
		last.References = append(last.References, frameReference{FrameID: ef.ID, Type: typeEncryptedFrame})
	}
	stage = host.generateEncryptedCatchUpFor(bob.localDeviceID, last)
	assert.False(t, stage.Incomplete)
	assert.Equal(t, 2, len(stage.Frames))

	// A peer that never asked for the mailbox is served nothing, however it asks
	stage = host.generateEncryptedCatchUpFor(newTestnet().deviceID, requested)
	assert.Equal(t, 0, len(stage.Frames))
}

func TestABacklogOnAHostReachesItsOwnerInStages(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	alice, bob := connectUsers(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), host.localDeviceID)
	connectTo(t, alice, host.localDeviceID)

	// Bob drops off the network and Alice writes him twenty messages, which only his host can take
	disconnectFrom(t, bob, alice)
	disconnectFrom(t, bob, host)
	for i := 0; i < 20; i++ {
		assert.NoError(t, alice.sendDirectMessage(bob.currentUserID(), fmt.Sprintf("held for you %02d", i), nil, NilID))
	}
	var sent []directMessage
	assert.NoError(t, alice.database.Where("text LIKE ?", "held for you%").Find(&sent).Error)
	assert.Equal(t, 20, len(sent))
	var stored encryptedFrame
	for _, dm := range sent {
		stored = waitForStoredCopyOf(t, host, alice, dm.ID)
	}

	// He comes back to his host alone, with catch ups small enough that the backlog takes several
	smallBudget(t, 4*len(stored.Payload), host)
	connectTo(t, bob, host.localDeviceID)
	deadline := time.Now().Add(15 * time.Second)
	var n int64
	for time.Now().Before(deadline) {
		bob.database.Model(&directMessage{}).Where("text LIKE ?", "held for you%").Count(&n)
		if n == 20 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	assert.Equal(t, int64(20), n)

	// Every copy was acked by the ID the host knows it by, and nothing is left outstanding
	for _, dm := range sent {
		copy := waitForStoredCopyOf(t, host, alice, dm.ID)
		delivered := false
		for time.Now().Before(deadline) && !delivered {
			delivered = host.frameIsDeliveredTo(copy.ID, typeEncryptedFrame, bob.localDeviceID)
			if !delivered {
				time.Sleep(25 * time.Millisecond)
			}
		}
		assert.True(t, delivered, "the host was never told its copy of a message arrived")
	}
	assert.Equal(t, int64(0), bob.outstandingReferencesFrom(host.localDeviceID))
}

func TestAnOwnersBacklogReachesItsHostInStages(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	alice, bob := connectUsers(t)

	// Bob has twenty messages before he has anywhere to store them
	for i := 0; i < 20; i++ {
		assert.NoError(t, bob.sendDirectMessage(alice.currentUserID(), fmt.Sprintf("before the host %02d", i), nil, NilID))
	}
	var sent []directMessage
	assert.NoError(t, bob.database.Where("text LIKE ?", "before the host%").Order("saved_at asc").Find(&sent).Error)
	assert.Equal(t, 20, len(sent))

	// He claims a host, and his history goes to it sealed, a few copies at a time, without waiting for him to
	// connect to it again
	sample, err := bob.sealFrame(&sent[0], [][]byte{syncThreadSecret(mustCurrentUser(bob).PrivateKEMKey)}, copySettings{})
	assert.NoError(t, err)
	smallBudget(t, 4*len(sample.getPayload()), bob)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)

	deadline := time.Now().Add(20 * time.Second)
	held := map[ID]bool{}
	for time.Now().Before(deadline) {
		held = idsOf(framesOpenableBy(t, host, bob))
		missing := 0
		for _, dm := range sent {
			if !held[dm.ID] {
				missing++
			}
		}
		if missing == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, dm := range sent {
		assert.True(t, held[dm.ID], "a message never reached the host")
	}

	// Each message is there once, however many stages re-requested it
	opened := framesOpenableBy(t, host, bob)
	seen := map[ID]int{}
	for _, f := range opened {
		seen[f.ID]++
	}
	for _, dm := range sent {
		assert.Equal(t, 1, seen[dm.ID])
	}
}

func TestLoadCatchUpFrameMetadataAcrossMultipleBatches(t *testing.T) {
	t.Parallel()
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	total := catchUpMetadataBatchSize*2 + 25
	rows := make([]directMessage, total)
	ids := make([]ID, total)
	now := time.Now().Unix()
	uid := alice.currentUserID()
	for i := 0; i < total; i++ {
		dm := directMessage{
			Signer:    alice.localDeviceID,
			Nonce:     newNonce(),
			SavedAt:   now + int64(i),
			WrittenAt: now + int64(i),
			Author:    uid,
			Xor:       xor(uid, uid),
			Text:      fmt.Sprintf("msg %d", i),
		}
		dm.ID = dm.generateID()
		rows[i] = dm
		ids[i] = dm.ID
	}
	assert.NoError(t, alice.database.Session(&gorm.Session{SkipHooks: true}).CreateInBatches(rows, 500).Error)

	loaded := loadCatchUpFrameMetadata(alice.database, "direct_messages", ids)
	assert.Equal(t, total, len(loaded))
	got := make(map[ID]bool, len(loaded))
	for _, m := range loaded {
		got[m.ID] = true
	}
	for _, id := range ids {
		assert.True(t, got[id], "missing frame metadata ID from multi-batch load")
	}
}

func TestInitialSyncProgressAdvancesMonotonicallyAcrossSplitOffersAndStages(t *testing.T) {
	t.Parallel()
	alice, bob := connectUsers(t)
	smallOffers(t, 8, alice, bob)
	alice.network.(*testnet).setOffline(true)
	bob.network.(*testnet).setOffline(true)
	sever(t, alice, bob)
	alice.networkOffline(alice.network.Name())
	bob.networkOffline(bob.network.Name())

	// 1. Verify getReferenceOfferFor stops at maximumReferencesPerOffer and flags Incomplete
	for i := 0; i < 12; i++ {
		assert.NoError(t, alice.sendDirectMessage(bob.currentUserID(), fmt.Sprintf("offer total %02d", i), nil, NilID))
	}

	offer := alice.getReferenceOfferFor(bob.localDeviceID)
	assert.True(t, offer.Incomplete)
	assert.Equal(t, 8, len(offer.References))

	// 2. Verify monotonic InitialSyncProgress across 2 split offers and 3 split catch-up stages (4 + 4 + 4 = 12 frames)
	var sent []directMessage
	assert.NoError(t, alice.database.Where("text LIKE ?", "offer total%").Order("saved_at asc").Find(&sent).Error)
	assert.Equal(t, 12, len(sent))

	source := alice.localDeviceID
	bob.setWaitingForInitialSyncFrom(source)
	bob.noteInitialSyncOffered(12) // matches sdra.ReferenceCount set in handleSyncDeviceRequestAccepted

	rec := recorderFor(bob)
	rec.reset()

	makeOfferRefs := func(dms []directMessage) []frameReference {
		refs := make([]frameReference, len(dms))
		for i, dm := range dms {
			refs[i] = frameReference{FrameID: dm.ID, Type: typeDirectMessage}
		}
		return refs
	}
	makeCatchUp := func(dms []directMessage, incomplete bool) []byte {
		frames := make([]frame, len(dms))
		for i := range dms {
			frames[i] = testFrameFor(alice, &dms[i])
		}
		raw, err := msgpack.Marshal(catchUp{Frames: frames, Incomplete: incomplete})
		assert.NoError(t, err)
		return raw
	}

	readStats := func() (starts, prepares, completes int, progresses []float64) {
		for _, ev := range rec.snapshot() {
			switch e := ev.(type) {
			case InitialSyncStarting:
				starts++
			case InitialSyncProgress:
				if e.Total > 0 {
					progresses = append(progresses, float64(e.Completed)/float64(e.Total))
				}
			case InitialSyncPreparing:
				prepares++
			case InitialSyncComplete:
				completes++
			}
		}
		return
	}
	waitProgressCount := func(minCount int) {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			_, _, _, p := readStats()
			if len(p) >= minCount {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d InitialSyncProgress events", minCount)
	}

	// Offer part 1: 8 frames in this offer
	offer1Bytes, err := msgpack.Marshal(&referenceOffer{
		ID:         NewID(),
		References: makeOfferRefs(sent[:8]),
		Incomplete: true,
	})
	assert.NoError(t, err)
	bob.handleReferenceOffer(source, offer1Bytes, nil, false)

	// Stage 1 (4/12) and Stage 2 (8/12) of offer part 1
	bob.handleCatchUp(source, makeCatchUp(sent[0:4], true), nil, false)
	waitProgressCount(1)
	time.Sleep(25 * time.Millisecond)
	_, prepares, _, progresses := readStats()
	assert.True(t, progresses[len(progresses)-1] < 0.5, "stage 1 should be ~4/12, got %f", progresses[len(progresses)-1])
	assert.Equal(t, 0, prepares)

	afterStage1 := len(progresses)
	bob.handleCatchUp(source, makeCatchUp(sent[4:8], false), nil, false)
	waitProgressCount(afterStage1 + 1)
	time.Sleep(25 * time.Millisecond)
	_, prepares, _, progresses = readStats()
	assert.True(t, progresses[len(progresses)-1] > 0.5 && progresses[len(progresses)-1] < 1.0,
		"stage 2 should be ~8/12, got %f", progresses[len(progresses)-1])
	assert.Equal(t, 0, prepares)

	// Offer part 2: final 4 frames remaining
	offer2Bytes, err := msgpack.Marshal(&referenceOffer{
		ID:         NewID(),
		References: makeOfferRefs(sent[8:12]),
		Incomplete: false,
	})
	assert.NoError(t, err)
	bob.handleReferenceOffer(source, offer2Bytes, nil, false)

	// Stage 3 (12/12): final catch-up of final offer
	bob.handleCatchUp(source, makeCatchUp(sent[8:12], false), nil, false)
	awaitEventOfType(t, bob, "InitialSyncComplete", 2*time.Second)

	starts, prepares, completes, progresses := readStats()
	assert.Equal(t, 1, starts)
	assert.Equal(t, 1, prepares)
	assert.Equal(t, 1, completes)
	for i := 1; i < len(progresses); i++ {
		assert.True(t, progresses[i] >= progresses[i-1], "progress regressed from %f to %f", progresses[i-1], progresses[i])
	}
	assert.Equal(t, 1.0, progresses[len(progresses)-1])
}

func TestDroppedStageReferenceRequestRetriesAutomatically(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, alice, _, _ := createUsersAndGroups(t)

	// Let any fixture-startup one-shot retry goroutines finish so recovery depends solely on
	// requestOutstandingReferencesFrom arming the retry loop.
	time.Sleep(300 * time.Millisecond)

	dms := messagesFrom(me, alice.currentUserID(), 8)
	saveTestDirectMessages(t, me, dms)
	sample := testFrameFor(me, dms[0])
	oneFrame := len(sample.Payload) + len(sample.SignatureData)
	smallBudget(t, 3*oneFrame, me, alice)

	// Hold me -> alice's catch-up slot so the immediate referenceRequest from
	// requestOutstandingReferencesFrom is dropped.
	rd := me.getRemoteDevice(alice.localDeviceID)
	slotDeadline := time.Now().Add(5 * time.Second)
	held := false
	for time.Now().Before(slotDeadline) {
		if rd.beginCatchUp() {
			held = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.True(t, held, "timed out waiting to acquire catch-up slot")
	defer func() {
		if held {
			rd.finishCatchUp()
		}
	}()

	// Seed Alice's reference table directly (without loadReferenceOffer) as if an earlier offer
	// had already been requested and stage 1 is now arriving.
	alice.locks.referenceRequest.Lock()
	for _, dm := range dms {
		assert.NoError(t, alice.referenceDatabase.Create(&frameReference{
			FrameID:    dm.ID,
			Type:       typeDirectMessage,
			Peer:       me.localDeviceID,
			KnownPeer:  true,
			State:      referenceStateRequested,
			LastAction: 1,
		}).Error)
	}
	alice.locks.referenceRequest.Unlock()

	stage1 := catchUp{Incomplete: true}
	for _, dm := range dms[:3] {
		stage1.Frames = append(stage1.Frames, testFrameFor(me, dm))
	}
	payload, err := msgpack.Marshal(stage1)
	assert.NoError(t, err)
	alice.handleCatchUp(me.localDeviceID, payload, nil, false)

	// Wait for the immediate stage-2 referenceRequest to reach me and be dropped while the slot is held.
	time.Sleep(80 * time.Millisecond)
	dmIDs := make([]ID, len(dms))
	for i, dm := range dms {
		dmIDs[i] = dm.ID
	}
	var count int64
	assert.NoError(t, alice.database.Model(&directMessage{}).Where("id IN ?", dmIDs).Count(&count).Error)
	assert.Equal(t, int64(3), count, "stage 2 should have been dropped while catch-up slot was busy")

	// Release the stalled slot; Alice's retry timer must re-request and deliver stages 2 and 3.
	rd.finishCatchUp()
	held = false

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		assert.NoError(t, alice.database.Model(&directMessage{}).Where("id IN ?", dmIDs).Count(&count).Error)
		if count == int64(len(dms)) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, int64(len(dms)), count, "dropped stage referenceRequest should retry automatically and deliver remaining stages")
}

func TestInitialSyncProgressSurvivesOfferArrivingBeforeWaitingFlag(t *testing.T) {
	t.Parallel()
	alice, bob := connectUsers(t)
	alice.network.(*testnet).setOffline(true)
	bob.network.(*testnet).setOffline(true)
	sever(t, alice, bob)
	alice.networkOffline(alice.network.Name())
	bob.networkOffline(bob.network.Name())

	for i := 0; i < 12; i++ {
		assert.NoError(t, alice.sendDirectMessage(bob.currentUserID(), fmt.Sprintf("raced sync %02d", i), nil, NilID))
	}
	var sent []directMessage
	assert.NoError(t, alice.database.Where("text LIKE ?", "raced sync%").Order("saved_at ASC, id ASC").Find(&sent).Error)
	assert.Equal(t, 12, len(sent))

	source := alice.localDeviceID
	t.Cleanup(func() {
		bob.setIncompleteOfferFrom(source, false)
	})

	makeOfferRefs := func(dms []directMessage) []frameReference {
		refs := make([]frameReference, len(dms))
		for i, dm := range dms {
			refs[i] = frameReference{FrameID: dm.ID, Type: typeDirectMessage}
		}
		return refs
	}
	makeCatchUp := func(dms []directMessage, incomplete bool) []byte {
		frames := make([]frame, len(dms))
		for i := range dms {
			frames[i] = testFrameFor(alice, &dms[i])
		}
		raw, err := msgpack.Marshal(catchUp{Frames: frames, Incomplete: incomplete})
		assert.NoError(t, err)
		return raw
	}

	// Offer part 1 arrives BEFORE setWaitingForInitialSyncFrom(source), simulating the
	// concurrent handler race between SyncDeviceRequestAccepted and ReferenceOffer.
	offer1Bytes, err := msgpack.Marshal(&referenceOffer{
		ID:         NewID(),
		References: makeOfferRefs(sent[:8]),
		Incomplete: true,
	})
	assert.NoError(t, err)
	bob.handleReferenceOffer(source, offer1Bytes, nil, false)

	// Now SyncDeviceRequestAccepted sets waitingForInitialSyncFrom and the upfront ReferenceCount (12).
	bob.setWaitingForInitialSyncFrom(source)
	bob.noteInitialSyncOffered(12)

	rec := recorderFor(bob)
	rec.reset()

	// Stage 1 (4/12): must NOT jump to 1.0, must stay ~4/12.
	bob.handleCatchUp(source, makeCatchUp(sent[0:4], true), nil, false)
	// Stage 2 (8/12): must advance monotonically past stage 1, still < 1.0.
	bob.handleCatchUp(source, makeCatchUp(sent[4:8], false), nil, false)

	// Wait briefly for events to settle and verify monotonic progress with no premature 1.0.
	deadline := time.Now().Add(2 * time.Second)
	var progresses []float64
	for time.Now().Before(deadline) {
		progresses = nil
		for _, ev := range rec.snapshot() {
			if p, ok := ev.(InitialSyncProgress); ok && p.Total > 0 {
				progresses = append(progresses, float64(p.Completed)/float64(p.Total))
			}
		}
		if len(progresses) >= 8 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.True(t, len(progresses) >= 2, "expected InitialSyncProgress events across stages")
	for i := 1; i < len(progresses); i++ {
		assert.True(t, progresses[i] >= progresses[i-1], "progress regressed from %f to %f", progresses[i-1], progresses[i])
	}
	assert.True(t, progresses[len(progresses)-1] < 0.8, "progress after 8/12 should be ~0.67, got %f", progresses[len(progresses)-1])

	// Final offer arrives carrying only frames Bob already has -> InitialSyncComplete still fires.
	finalOfferBytes, err := msgpack.Marshal(&referenceOffer{
		ID:         NewID(),
		References: makeOfferRefs(sent[:4]),
		Incomplete: false,
	})
	assert.NoError(t, err)
	bob.handleReferenceOffer(source, finalOfferBytes, nil, false)
	awaitEventOfType(t, bob, "InitialSyncComplete", 2*time.Second)
	assert.Equal(t, NilID, bob.waitingForInitialSyncFrom())
}

func TestSlowFrameReadKeepsSocketLastReadFresh(t *testing.T) {
	t.Parallel()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	stale := time.Now().Add(-socketIdleTimeout - time.Minute)
	sock := &socket{
		underlying: &deviceTunnel{conn: server, localID: NewID(), remoteID: NewID()},
		alive:      true,
		lastRead:   stale,
		closer:     make(chan struct{}),
	}
	rd := newRemoteDevice(NewID())
	rd.sockets = append(rd.sockets, sock)

	done := make(chan error, 1)
	var gotType uint16
	var gotPayload []byte
	go func() {
		var err error
		gotType, gotPayload, _, _, err = readFrameWithLimit(readTrackingConn{Conn: server, sock: sock}, 1024*1024)
		done <- err
	}()

	payload := make([]byte, 1024)
	for i := range payload {
		payload[i] = byte(i)
	}
	header := make([]byte, headerSize)
	binary.BigEndian.PutUint16(header[0:2], typeCatchUp)
	binary.BigEndian.PutUint32(header[2:6], uint32(len(payload)))

	// Send only the header and the first half of the payload (frame still in flight).
	_, err := client.Write(header)
	assert.NoError(t, err)
	_, err = client.Write(payload[:512])
	assert.NoError(t, err)

	// Mid-frame bytes must have advanced lastRead so pruneSockets does not kill the live transfer.
	rd.pruneSockets()
	assert.Equal(t, 1, rd.connectedSockets(), "active mid-frame read must not be pruned as idle")
	sock.Lock()
	assert.True(t, sock.lastRead.After(stale), "lastRead should advance as bytes arrive")
	sock.Unlock()

	// Complete the frame and verify it arrives intact.
	_, err = client.Write(payload[512:])
	assert.NoError(t, err)
	assert.NoError(t, <-done)
	assert.Equal(t, uint16(typeCatchUp), gotType)
	assert.Equal(t, payload, gotPayload)
}

func TestRetryDoesNotReRequestActiveCatchUpPeer(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	dms := messagesFrom(me, alice.currentUserID(), 4)
	peer := me.localDeviceID

	alice.locks.referenceRequest.Lock()
	for _, dm := range dms {
		assert.NoError(t, alice.referenceDatabase.Create(&frameReference{
			FrameID:    dm.ID,
			Type:       typeDirectMessage,
			Peer:       peer,
			KnownPeer:  true,
			State:      referenceStateRequested,
			Attempts:   0,
			LastAction: 1,
		}).Error)
	}
	// Simulate applyCatchUp actively processing a slow batch from peer (>30s old).
	alice.referenceState.activeCatchUpPeers[peer] = 1
	alice.makeReferenceRequests()
	alice.locks.referenceRequest.Unlock()

	dmIDs := make([]ID, len(dms))
	for i, dm := range dms {
		dmIDs[i] = dm.ID
	}
	var rows []frameReference
	assert.NoError(t, alice.referenceDatabase.Where("peer = ? AND frame_id IN ?", peer, dmIDs).Find(&rows).Error)
	assert.Equal(t, len(dms), len(rows))
	for _, row := range rows {
		assert.Equal(t, 0, row.Attempts, "must not re-request expired rows while peer's catch-up is actively applying")
	}

	// Once applyCatchUp finishes, any genuinely expired rows are retried normally.
	alice.locks.referenceRequest.Lock()
	delete(alice.referenceState.activeCatchUpPeers, peer)
	alice.makeReferenceRequests()
	alice.locks.referenceRequest.Unlock()

	rows = nil
	assert.NoError(t, alice.referenceDatabase.Where("peer = ? AND frame_id IN ?", peer, dmIDs).Find(&rows).Error)
	for _, row := range rows {
		assert.Equal(t, 1, row.Attempts, "expired rows should retry once catch-up is no longer active")
	}

	// emitInitialSyncProgress must never move backwards.
	alice.setWaitingForInitialSyncFrom(NilID)
	rec := recorderFor(alice)
	rec.reset()
	alice.emitInitialSyncProgress(8, 10)
	alice.emitInitialSyncProgress(5, 10)
	alice.emitInitialSyncProgress(9, 10)
	deadline := time.Now().Add(2 * time.Second)
	var events []InitialSyncProgress
	for time.Now().Before(deadline) {
		events = nil
		for _, ev := range rec.snapshot() {
			if p, ok := ev.(InitialSyncProgress); ok {
				events = append(events, p)
			}
		}
		if len(events) >= 3 || (len(events) > 0 && events[len(events)-1].Completed >= 9) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.True(t, len(events) >= 1)
	for i := 1; i < len(events); i++ {
		assert.True(t, events[i].Completed >= events[i-1].Completed, "completed regressed from %d to %d", events[i-1].Completed, events[i].Completed)
	}
	last := events[len(events)-1]
	assert.Equal(t, 9, last.Completed)
	assert.Equal(t, 10, last.Total)
}

func TestDuplicateIncompleteCatchUpDoesNotReRequestOrBypassWireObserver(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	dms := messagesFrom(me, alice.currentUserID(), 3)
	peer := me.localDeviceID

	// Pre-store dms[0] and dms[1] on Alice, and leave dms[2] as a pending reference from peer.
	// dms[0] and dms[1] have no rows in referenceDatabase (already drained by an earlier catch-up).
	assert.NoError(t, alice.database.Create(&dms[0]).Error)
	assert.NoError(t, alice.database.Create(&dms[1]).Error)
	alice.locks.referenceRequest.Lock()
	assert.NoError(t, alice.referenceDatabase.Create(&frameReference{
		FrameID:    dms[2].ID,
		Type:       typeDirectMessage,
		Peer:       peer,
		KnownPeer:  true,
		State:      referenceStateOffered,
		Attempts:   0,
		LastAction: 1,
	}).Error)
	alice.locks.referenceRequest.Unlock()

	// Replay a duplicate incomplete catch-up containing only the already-applied dms[0] and dms[1].
	cu := catchUp{
		Incomplete: true,
		Frames: []frame{
			testFrameFor(me, dms[0]),
			testFrameFor(me, dms[1]),
		},
	}
	alice.applyCatchUp(peer, cu, nil)

	// Because the duplicate drained 0 references, it must NOT trigger a new referenceRequest for dms[2].
	var ref frameReference
	assert.NoError(t, alice.referenceDatabase.Where("peer = ? AND frame_id = ?", peer, dms[2].ID).First(&ref).Error)
	assert.Equal(t, referenceStateOffered, ref.State, "duplicate incomplete catch-up must not re-trigger requestOutstandingReferencesFrom")

	// Also verify that streaming a catch-up frame on the wire marks peer as active in activeCatchUpPeers
	// for the entire duration of readFrameWithLimit so retries never fire mid-download.
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})
	sock := &socket{underlying: &deviceTunnel{conn: server, localID: alice.localDeviceID, remoteID: peer}, lastRead: time.Now()}
	tracked := &readTrackingConn{Conn: server, sock: sock, bounce: alice, peer: peer}

	payload := bytes.Repeat([]byte("c"), 1024)
	header := make([]byte, headerSize)
	binary.BigEndian.PutUint16(header[0:2], typeCatchUp)
	binary.BigEndian.PutUint32(header[2:6], uint32(len(payload)))

	done := make(chan error, 1)
	go func() {
		_, _, _, _, err := readFrameWithLimit(tracked, 64*1024)
		done <- err
	}()

	_, err := client.Write(header)
	assert.NoError(t, err)
	_, err = client.Write(payload[:256])
	assert.NoError(t, err)

	// Wait briefly for the reader goroutine to finish reading the header + first chunk.
	deadline := time.Now().Add(2 * time.Second)
	activeMidRead := false
	for time.Now().Before(deadline) {
		alice.locks.referenceRequest.Lock()
		activeMidRead = alice.referenceState.activeCatchUpPeers[peer] > 0
		alice.locks.referenceRequest.Unlock()
		if activeMidRead {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	assert.True(t, activeMidRead, "peer must be marked active in activeCatchUpPeers while a catch-up frame is streaming")

	// Finish the frame and verify the active count clears back to 0.
	_, err = client.Write(payload[256:])
	assert.NoError(t, err)
	assert.NoError(t, <-done)

	alice.locks.referenceRequest.Lock()
	activeAfterRead := alice.referenceState.activeCatchUpPeers[peer]
	alice.locks.referenceRequest.Unlock()
	assert.Equal(t, 0, activeAfterRead, "activeCatchUpPeers must clear after catch-up frame read completes")
}

func TestInitialSyncTotalDoesNotInflateWithOverlappingPeersAndRetryOffers(t *testing.T) {
	t.Parallel()
	alice, bob := connectUsers(t)
	alice.network.(*testnet).setOffline(true)
	bob.network.(*testnet).setOffline(true)
	sever(t, alice, bob)
	alice.networkOffline(alice.network.Name())
	bob.networkOffline(bob.network.Name())

	const totalFrames = 12
	for i := 0; i < totalFrames; i++ {
		assert.NoError(t, alice.sendDirectMessage(bob.currentUserID(), fmt.Sprintf("overlap sync %02d", i), nil, NilID))
	}
	var dms []directMessage
	assert.NoError(t, alice.database.Where("text LIKE ?", "overlap sync%").Order("saved_at asc").Find(&dms).Error)
	assert.Equal(t, totalFrames, len(dms))
	source := alice.localDeviceID
	otherPeer := NewID()

	bob.setWaitingForInitialSyncFrom(source)
	bob.noteInitialSyncOffered(totalFrames)

	rec := recorderFor(bob)
	rec.reset()

	makeOfferRefs := func(items []directMessage) []frameReference {
		refs := make([]frameReference, len(items))
		for i, dm := range items {
			refs[i] = frameReference{FrameID: dm.ID, Type: typeDirectMessage}
		}
		return refs
	}
	makeCatchUp := func(items []directMessage, incomplete bool) []byte {
		frames := make([]frame, len(items))
		for i := range items {
			frames[i] = testFrameFor(alice, &items[i])
		}
		raw, err := msgpack.Marshal(catchUp{Frames: frames, Incomplete: incomplete})
		assert.NoError(t, err)
		return raw
	}

	// Both the initial-sync source (alice) and another online peer offer the same 12 frames.
	offerRaw, err := msgpack.Marshal(referenceOffer{ID: NewID(), References: makeOfferRefs(dms), Incomplete: false})
	assert.NoError(t, err)
	bob.handleReferenceOffer(source, offerRaw, nil, false)
	bob.handleReferenceOffer(otherPeer, offerRaw, nil, false)

	// Stage 1 (4 frames) from alice: loadCatchUp deletes 4 rows for alice AND 4 rows for otherPeer.
	bob.handleCatchUp(source, makeCatchUp(dms[0:4], true), nil, false)

	// Simulate a retry offer from alice containing the remaining 8 frames before Stage 2 arrives.
	retryOfferRaw, err := msgpack.Marshal(referenceOffer{ID: NewID(), References: makeOfferRefs(dms[4:12]), Incomplete: false})
	assert.NoError(t, err)
	bob.handleReferenceOffer(source, retryOfferRaw, nil, false)

	// Stages 2 & 3 (4 frames each) complete the sync.
	bob.handleCatchUp(source, makeCatchUp(dms[4:8], true), nil, false)
	bob.handleCatchUp(source, makeCatchUp(dms[8:12], false), nil, false)

	awaitEventOfType(t, bob, "InitialSyncComplete", 2*time.Second)

	var progresses []InitialSyncProgress
	for _, ev := range rec.snapshot() {
		if p, ok := ev.(InitialSyncProgress); ok {
			progresses = append(progresses, p)
		}
	}
	assert.True(t, len(progresses) > 0)
	for _, p := range progresses {
		assert.Equal(t, totalFrames, p.Total, "initial-sync total must stay at %d, got %d/%d", totalFrames, p.Completed, p.Total)
	}
	last := progresses[len(progresses)-1]
	assert.Equal(t, totalFrames, last.Completed)
	assert.Equal(t, totalFrames, last.Total)
}
