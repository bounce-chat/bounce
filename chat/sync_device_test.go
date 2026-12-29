package chat

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

func countRecordedEvents(b *Bounce, eventType string) int {
	count := 0
	for _, ev := range recorderFor(b).snapshot() {
		if ev.EventType() == eventType {
			count++
		}
	}
	return count
}

func TestSyncDeviceOfferDoesNotSaveProvisionalDevice(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	assert.NoError(t, offer.database.Create(&syncDeviceOffer{Timestamp: time.Now().Unix(), Secret: "pair"}).Error)

	newKey := bnc01NewOnion()
	request, err := msgpack.Marshal(&syncDeviceRequest{
		Secret:              "pair",
		SignatureGeneration: newKey.sigGen,
		PublicSigningKey:    newKey.pubSignKey,
		CarriedAddListeners: [][]byte{newKey.carriedAddListener()},
		Signature:           newKey.signDevice(deviceIntroductionRequestHash(newKey.id(), offer.currentDeviceID()), deviceIntroductionContext),
	})
	assert.NoError(t, err)
	offer.handleSyncDeviceRequest(newKey.id(), request, false)

	_, exists := offer.getDeviceByID(newKey.id())
	assert.False(t, exists, "only the requester can produce the self-signature that completes pairing")
}

func TestSyncDevicePairingSelfSignsAndCompletesInitialSync(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	requester := newBounce()
	t.Cleanup(requester.Shutdown)

	assert.NoError(t, requester.requestToSync(offer.newSyncString()))
	awaitEventOfType(t, requester, "SyncDeviceRequestAccepted", 3*time.Second)
	awaitEventOfType(t, requester, "SetDMState", 3*time.Second)
	awaitEventOfType(t, requester, "SetSettings", 3*time.Second)

	profile, exists := requester.currentUser()
	assert.True(t, exists)
	assert.Equal(t, offer.currentUserID(), profile.ID)
	localDeviceIndex := -1
	for i, dev := range profile.Devices {
		if dev.ID == requester.currentDeviceID() {
			localDeviceIndex = i
			assert.True(t, requester.hasValidSelfSignature(dev))
		}
	}
	assert.NotEqual(t, -1, localDeviceIndex)
	localDevice := profile.Devices[localDeviceIndex]

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stored, found := offer.getDeviceByID(requester.currentDeviceID())
		if found {
			assert.Equal(t, localDevice.ID, stored.ID)
			assert.True(t, offer.hasValidSelfSignature(stored))
			awaitEventOfType(t, requester, "InitialSyncComplete", 3*time.Second)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("offer device did not accept the requester's signed device frame")
}

// An install whose own device record was written before device IDs changed still answers a pairing request, and the
// device asking refuses what it is sent.  The user is waiting on that answer, so the refusal has to reach the UI.
func TestSyncDeviceProfileThatIsRefusedIsReportedToTheUI(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	requester := newBounce()
	t.Cleanup(requester.Shutdown)

	// The offer device's own record no longer matches its ID, the way a record from an older version does not
	assert.NoError(t, offer.database.Model(&device{}).Where("id = ?", offer.currentDeviceID()).Update("signature_generation", uint32(999)).Error)

	assert.NoError(t, requester.requestToSync(offer.newSyncString()))
	refused := awaitEventOfType(t, requester, "SyncDeviceProfileRefused", 3*time.Second).(SyncDeviceProfileRefused)
	assert.Equal(t, "a device in its profile is not valid", refused.Reason)
	assert.Equal(t, 0, countRecordedEvents(requester, "SyncDeviceRequestAccepted"))
	_, exists := requester.currentUser()
	assert.False(t, exists, "a refused profile was saved")
}

// A heldNetwork is the test network with two places a test can stop it at.  One is a dial, which on a real network
// takes its time.  The other is a signature, which the handler of a sync answer makes after it has decided to take
// the answer and before it saves the profile.  A stop that is switched on reports that it was reached, and then
// waits to be let through.
type heldNetwork struct {
	*testnet
	holdDials atomic.Bool
	holdSigns atomic.Bool
	reached   chan string
	proceed   chan struct{}
}

func newHeldNetwork() *heldNetwork {
	return &heldNetwork{testnet: newTestnet(), reached: make(chan string), proceed: make(chan struct{})}
}

func (n *heldNetwork) Dial(address string) (net.Conn, error) {
	if n.holdDials.Load() {
		n.reached <- "dial"
		<-n.proceed
	}
	return n.testnet.Dial(address)
}

func (n *heldNetwork) VerifySignature(address string, data []byte, signature []byte) bool {
	if n.holdSigns.Load() {
		n.reached <- "sign"
		<-n.proceed
	}
	return n.testnet.VerifySignature(address, data, signature)
}

func awaitHeld(t *testing.T, n *heldNetwork, place string) {
	t.Helper()
	select {
	case reached := <-n.reached:
		assert.Equal(t, place, reached)
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for the network to be stopped at a " + place)
	}
}

// A request that is cancelled while it is still dialling sends nothing: the offer it was for is still there to be
// used, which it would not be had the request gone out.  Once an answer has been accepted there is nothing to cancel.
func TestSyncRequestCancelledWhileDiallingSendsNothing(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	network := newHeldNetwork()
	requester := newBounceOnNetwork(network)
	t.Cleanup(requester.Shutdown)
	code := offer.newSyncString()

	network.holdDials.Store(true)
	result := make(chan error, 1)
	go func() { result <- requester.requestToSync(code) }()
	awaitHeld(t, network, "dial")
	assert.True(t, requester.CancelSyncRequest())
	network.holdDials.Store(false)
	network.proceed <- struct{}{}
	assert.IsError(t, <-result, ErrSyncRequestCancelled)

	// The same offer still works, so the cancelled request never reached the device that made it
	assert.NoError(t, requester.requestToSync(code))
	awaitEventOfType(t, requester, "SyncDeviceRequestAccepted", 3*time.Second)
	_, exists := requester.currentUser()
	assert.True(t, exists)
	assert.False(t, requester.CancelSyncRequest(), "a request whose answer was accepted was reported as cancelled")
	_, exists = requester.currentUser()
	assert.True(t, exists)
}

// A request that is cancelled after it was sent has its answer ignored, and asking again afterwards still works
func TestSyncRequestCancelledAfterSendingIgnoresTheAnswer(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	requester := newBounce()
	t.Cleanup(requester.Shutdown)
	code := offer.newSyncString()
	_, _, _, secret, err := offer.parseSyncString(code)
	assert.NoError(t, err)

	// The offer device is kept from answering until the request has been cancelled
	syncDeviceRequestMutex.Lock()
	err = requester.requestToSync(code)
	cancelled := err == nil && requester.CancelSyncRequest()
	syncDeviceRequestMutex.Unlock()
	assert.NoError(t, err)
	assert.True(t, cancelled)

	// Its answer goes out as soon as it has claimed the offer, and is given a moment to be handled
	deadline := time.Now().Add(3 * time.Second)
	for !secretRecentlyUsed("sync-device-request"+secret) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	assert.True(t, secretRecentlyUsed("sync-device-request"+secret), "the offer device never handled the request")
	time.Sleep(200 * time.Millisecond)
	_, exists := requester.currentUser()
	assert.False(t, exists, "the answer to a cancelled request was accepted")
	assert.Equal(t, 0, countRecordedEvents(requester, "SyncDeviceRequestAccepted"))

	assert.NoError(t, requester.requestToSync(offer.newSyncString()))
	awaitEventOfType(t, requester, "SyncDeviceRequestAccepted", 3*time.Second)
	awaitEventOfType(t, requester, "SetDMState", 3*time.Second)
	awaitEventOfType(t, requester, "SetSettings", 3*time.Second)
	assert.Equal(t, 1, countRecordedEvents(requester, "SyncDeviceRequestAccepted"))
}

// A cancel that arrives while the answer is being checked wins: the handler has already decided the answer is one it
// asked for, and must still not save the profile
func TestSyncRequestCancelledWhileItsAnswerIsCheckedSavesNothing(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	network := newHeldNetwork()
	requester := newBounceOnNetwork(network)
	t.Cleanup(requester.Shutdown)

	assert.NoError(t, requester.requestToSync(offer.newSyncString()))
	network.holdSigns.Store(true)
	awaitHeld(t, network, "sign")
	assert.True(t, requester.CancelSyncRequest())
	network.holdSigns.Store(false)
	network.proceed <- struct{}{}

	time.Sleep(200 * time.Millisecond)
	_, exists := requester.currentUser()
	assert.False(t, exists, "a profile was saved for a request that had been cancelled")
	assert.Equal(t, 0, countRecordedEvents(requester, "SyncDeviceRequestAccepted"))
	_, found := offer.getDeviceByID(requester.currentDeviceID())
	assert.False(t, found, "the offer device saved a device that never accepted its answer")
}

// reopenTestnet creates a fresh testnet endpoint with the same identity keys as prev and registers it in hostsByNetwork
// so a device that shut down can come back online under the same address.
func reopenTestnet(t *testing.T, prev *testnet) *testnet {
	t.Helper()
	name := prev.Name()
	next := &testnet{
		name:        name,
		publicKey:   prev.publicKey,
		privateKey:  prev.privateKey,
		incoming:    make(chan net.Conn),
		sigGen:      prev.sigGen,
		pubSignKey:  prev.pubSignKey,
		privSignKey: prev.privSignKey,
		deviceID:    prev.deviceID,
	}
	hostsMutex.Lock()
	if hostsByNetwork[name] == nil {
		hostsByNetwork[name] = map[string]*testnet{}
	}
	hostsByNetwork[name][next.Address()] = next
	hostsMutex.Unlock()
	t.Cleanup(func() {
		hostsMutex.Lock()
		if hostsByNetwork[name] != nil && hostsByNetwork[name][next.Address()] == next {
			delete(hostsByNetwork[name], next.Address())
		}
		hostsMutex.Unlock()
	})
	return next
}

func offlineTestnet(addr string) {
	hostsMutex.Lock()
	for _, netHosts := range hostsByNetwork {
		delete(netHosts, addr)
	}
	hostsMutex.Unlock()
}

func newPersistentTestInstall(t *testing.T) (Platform, *testnet) {
	t.Helper()
	dir := os.TempDir() + "/bounce-sync-test-" + NewID().String()
	assert.NoError(t, os.MkdirAll(dir+"/blobs/", 0700))
	t.Cleanup(func() { os.RemoveAll(dir) })

	netw := newTestnet()
	t.Cleanup(func() { offlineTestnet(netw.Address()) })
	return Platform{
		ConfigDirectory: dir,
		Secrets:         &testSecretStore{},
		Files:           &testFileStore{},
	}, netw
}

func awaitNotificationWithContent(r *testEventRecorder, substr string) bool {
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		for _, ev := range r.snapshot() {
			if n, ok := ev.(PostNotification); ok && n.Text == substr {
				return true
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func runBackgroundSync(network Network, platform Platform, timeout time.Duration) (*testEventRecorder, bool, error) {
	engine, err := Open([]Network{network}, []string{network.Name()}, platform, "")
	if err != nil {
		return nil, false, err
	}
	rec := attachTestRecorder(engine.(*Bounce))
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	synced := engine.WaitForSync(ctx)
	cancel()
	engine.Shutdown()
	<-rec.done
	return rec, synced, nil
}

func TestBackgroundSyncReturnsPasswordRequiredWithoutStarting(t *testing.T) {
	platform, netw := newPersistentTestInstall(t)
	e, err := Open([]Network{netw}, []string{netw.Name()}, platform, "")
	assert.NoError(t, err)
	attachTestRecorder(e.(*Bounce))
	mustAction(t, e.(*Bounce), func(id ID) { e.SetProfile("Me", []byte{}, "Phone", id) })
	mustAction(t, e.(*Bounce), func(id ID) { e.SetPassword("", "hunter2", id) })
	e.Shutdown()

	freshNet := reopenTestnet(t, netw)
	_, synced, err := runBackgroundSync(freshNet, platform, 5*time.Second)
	assert.False(t, synced)
	assert.IsError(t, err, ErrPasswordRequired)
}

func TestBackgroundSyncWithNoSyncDevicesWaitsForTimeout(t *testing.T) {
	platform, netw := newPersistentTestInstall(t)
	e, err := Open([]Network{netw}, []string{netw.Name()}, platform, "")
	assert.NoError(t, err)
	attachTestRecorder(e.(*Bounce))
	mustAction(t, e.(*Bounce), func(id ID) { e.SetProfile("Solo", []byte{}, "Phone", id) })

	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	offer := getAddUserString(t, alice)
	mustAction(t, e.(*Bounce), func(id ID) { e.RequestToAddUser(offer, id) })
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := e.(*Bounce).getDeviceByID(alice.currentDeviceID()); found {
			if _, found := alice.getDeviceByID(e.(*Bounce).currentDeviceID()); found {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	soloID := e.CurrentUserID()
	e.Shutdown()
	offlineTestnet(netw.Address())

	// Alice writes a DM while Solo is offline
	assert.NoError(t, alice.sendDirectMessage(soloID, "hello solo", nil, NewID()))

	// Solo has no other sync devices, so Sync runs for the timeout window and picks up Alice's DM in the meantime
	freshNet := reopenTestnet(t, netw)
	start := time.Now()
	rec, synced, err := runBackgroundSync(freshNet, platform, 600*time.Millisecond)
	elapsed := time.Since(start)

	assert.NoError(t, err)
	assert.False(t, synced, "with no sync devices, Sync should wait out the timeout and report synced=false")
	assert.True(t, elapsed >= 500*time.Millisecond, "Sync returned too early (%v) with no sync devices", elapsed)
	assert.True(t, awaitNotificationWithContent(rec, "hello solo"), "contacts should still deliver messages during the timeout window")
}

func TestBackgroundSyncWithRegularSyncDevice(t *testing.T) {
	me1 := newBounceUser("Me")
	t.Cleanup(me1.Shutdown)
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)

	assert.NoError(t, me1.requestToAddUser(alice.newAddUserString()))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := me1.getDeviceByID(alice.currentDeviceID()); found {
			if _, found := alice.getDeviceByID(me1.currentDeviceID()); found {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Pair a second device (me2) on a persistent install so we can shut it down and reopen via Sync
	platform, me2Net := newPersistentTestInstall(t)
	e2, err := Open([]Network{me2Net}, []string{me2Net.Name()}, platform, "")
	assert.NoError(t, err)
	attachTestRecorder(e2.(*Bounce))
	syncOffer := getSyncString(t, me1)
	mustAction(t, e2.(*Bounce), func(id ID) { e2.RequestToSync(syncOffer, id) })
	awaitEventOfType(t, e2.(*Bounce), "SyncDeviceRequestAccepted", 3*time.Second)

	// Wait until pairing and initial catch-up settle on both me1 and me2
	me2ID := e2.(*Bounce).currentDeviceID()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, me1KnowsMe2 := me1.getDeviceByID(me2ID)
		_, me2KnowsAlice := e2.(*Bounce).getDeviceByID(alice.currentDeviceID())
		if me1KnowsMe2 && me2KnowsAlice {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, me1KnowsMe2 := me1.getDeviceByID(me2ID)
	_, me2KnowsAlice := e2.(*Bounce).getDeviceByID(alice.currentDeviceID())
	assert.True(t, me1KnowsMe2)
	assert.True(t, me2KnowsAlice)
	e2.Shutdown()
	offlineTestnet(me2Net.Address())

	// Case 1: Already up to date (empty reference offers in both directions) completes well under retry interval
	upToDateStart := time.Now()
	_, synced, err := runBackgroundSync(reopenTestnet(t, me2Net), platform, 5*time.Second)
	assert.NoError(t, err)
	assert.True(t, synced, "Sync should complete quickly when already up to date with a regular sync device")
	assert.True(t, time.Since(upToDateStart) < 4*time.Second, "empty-offer sync took too long: %v", time.Since(upToDateStart))
	offlineTestnet(me2Net.Address())

	// Case 2: Bidirectional delta - me1 has a new DM from Alice, and me2 has a locally written DM to upload.
	// Take Alice offline after me1 receives her message so me2 can only get it from me1.
	assert.NoError(t, alice.sendDirectMessage(me1.currentUserID(), "from alice via me1", nil, NewID()))
	var inboundDM directMessage
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := me1.database.First(&inboundDM, "text = ?", "from alice via me1").Error; err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.NotEqual(t, NilID, inboundDM.ID)
	sever(t, me1, alice)
	offlineTestnet(alice.network.Address())

	// Open me2 while severed from me1 to queue an outbound DM locally, then shut down
	me1Testnet := me1.network.(*testnet)
	me1Testnet.setOffline(true)

	offlineNet := reopenTestnet(t, me2Net)
	e2Offline, err := Open([]Network{offlineNet}, []string{offlineNet.Name()}, platform, "")
	assert.NoError(t, err)
	attachTestRecorder(e2Offline.(*Bounce))
	mustAction(t, e2Offline.(*Bounce), func(id ID) { e2Offline.SendDirectMessage(alice.currentUserID(), "from me2 offline", nil, id) })
	var outboundDM directMessage
	assert.NoError(t, e2Offline.(*Bounce).database.First(&outboundDM, "text = ?", "from me2 offline").Error)
	e2Offline.Shutdown()
	offlineTestnet(me2Net.Address())

	// Bring me1 back on testnet so me2 can sync with it
	me1Testnet.setOffline(false)

	syncRec, synced, err := runBackgroundSync(reopenTestnet(t, me2Net), platform, 5*time.Second)
	assert.NoError(t, err)
	assert.True(t, synced, "Sync should complete after bidirectional reference flow with regular sync device")
	assert.True(t, awaitNotificationWithContent(syncRec, "from alice via me1"), "Sync should fire notification for inbound DM")

	// Verify both directions landed before Sync returned
	var me1Copy directMessage
	assert.NoError(t, me1.database.First(&me1Copy, "id = ?", outboundDM.ID).Error, "me1 must have received me2's outbound DM before Sync returned")

	verifyNet := reopenTestnet(t, me2Net)
	verifyEngine, err := Open([]Network{verifyNet}, []string{verifyNet.Name()}, platform, "")
	assert.NoError(t, err)
	defer verifyEngine.Shutdown()
	var me2Copy directMessage
	assert.NoError(t, verifyEngine.(*Bounce).database.First(&me2Copy, "id = ?", inboundDM.ID).Error, "me2 must have persisted the inbound DM")
}

func TestBackgroundSyncWithEncryptedSyncDevice(t *testing.T) {
	me1 := newBounceUser("Me")
	me1Down := false
	t.Cleanup(func() {
		if !me1Down {
			me1.Shutdown()
		}
	})
	alice := newBounceUser("Alice")
	aliceDown := false
	t.Cleanup(func() {
		if !aliceDown {
			alice.Shutdown()
		}
	})

	assert.NoError(t, me1.requestToAddUser(alice.newAddUserString()))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := me1.getDeviceByID(alice.currentDeviceID()); found {
			if _, found := alice.getDeviceByID(me1.currentDeviceID()); found {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Claim an encrypted sync device on me1
	host, setupKey := newEncryptedDevice(t)
	claimEncryptedDevice(t, me1, host, setupKey)
	waitForOwnerMailboxes(t, host)

	// Pair me2 on a persistent install so it inherits the encrypted sync device
	platform, me2Net := newPersistentTestInstall(t)
	e2, err := Open([]Network{me2Net}, []string{me2Net.Name()}, platform, "")
	assert.NoError(t, err)
	attachTestRecorder(e2.(*Bounce))
	syncOffer := getSyncString(t, me1)
	mustAction(t, e2.(*Bounce), func(id ID) { e2.RequestToSync(syncOffer, id) })
	awaitEventOfType(t, e2.(*Bounce), "SyncDeviceRequestAccepted", 3*time.Second)

	// Wait until me2 finishes its initial sync and knows Alice, the DM key, and the encrypted sync device
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var ed encryptedDevice
		esdKnown := e2.(*Bounce).database.Where("id = ? AND user_id = ?", host.currentDeviceID(), me1.currentUserID()).First(&ed).Error == nil
		_, aliceKnown := e2.(*Bounce).getDeviceByID(alice.currentDeviceID())
		_, dmKeyKnown := e2.(*Bounce).currentDMKey(alice.currentUserID())
		if esdKnown && aliceKnown && dmKeyKnown && e2.(*Bounce).waitingForInitialSyncFrom() == NilID {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e2.Shutdown()
	offlineTestnet(me2Net.Address())

	// While me2 is offline: Alice sends a DM, and me1 creates a brand-new group and posts in it.
	// Wait until all of those frames are stored on the encrypted host.
	assert.NoError(t, alice.sendDirectMessage(me1.currentUserID(), "dm via encrypted host", nil, NewID()))
	var dm directMessage
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := me1.database.First(&dm, "text = ?", "dm via encrypted host").Error; err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.NotEqual(t, NilID, dm.ID)

	assert.NoError(t, me1.createGroup(NewGroup{
		Name:           "New Poll Group",
		InitialInvites: []ID{alice.currentUserID()},
	}))
	var grp group
	assert.NoError(t, me1.database.First(&grp, "name = ?", "New Poll Group").Error)
	assert.NoError(t, me1.sendGroupMessage(grp.ID, "group msg via encrypted host", nil, NewID()))
	var gm groupMessage
	assert.NoError(t, me1.database.First(&gm, "text = ?", "group msg via encrypted host").Error)

	// Wait until me1 has delivered the DM, group creation, and group message to host
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if me1.frameIsDeliveredTo(dm.ID, typeDirectMessage, host.currentDeviceID()) &&
			me1.frameIsDeliveredTo(grp.ID, typeGroupCreation, host.currentDeviceID()) &&
			me1.frameIsDeliveredTo(gm.ID, typeGroupMessage, host.currentDeviceID()) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	assert.True(t, me1.frameIsDeliveredTo(dm.ID, typeDirectMessage, host.currentDeviceID()))
	assert.True(t, me1.frameIsDeliveredTo(grp.ID, typeGroupCreation, host.currentDeviceID()))
	assert.True(t, me1.frameIsDeliveredTo(gm.ID, typeGroupMessage, host.currentDeviceID()))

	// Take both me1 and Alice offline so me2 can ONLY sync through the encrypted sync device
	me1Down = true
	me1.Shutdown()
	offlineTestnet(me1.network.Address())
	aliceDown = true
	alice.Shutdown()
	offlineTestnet(alice.network.Address())

	// Run Sync on me2: it must discover the new group via sync mailbox, refresh its mailbox request,
	// pull the group message and DM, and finish cleanly.
	syncRec, synced, err := runBackgroundSync(reopenTestnet(t, me2Net), platform, 5*time.Second)
	assert.NoError(t, err)
	assert.True(t, synced, "Sync should complete with the encrypted sync device")
	assert.True(t, awaitNotificationWithContent(syncRec, "dm via encrypted host"), "Sync should notify on DM from encrypted host")

	// Verify both the DM and the group message inside the newly discovered group were saved before Sync returned
	verifyNet := reopenTestnet(t, me2Net)
	verifyEngine, err := Open([]Network{verifyNet}, []string{verifyNet.Name()}, platform, "")
	assert.NoError(t, err)
	verifyClosed := false
	t.Cleanup(func() {
		if !verifyClosed {
			verifyEngine.Shutdown()
		}
	})
	var savedDM directMessage
	assert.NoError(t, verifyEngine.(*Bounce).database.First(&savedDM, "id = ?", dm.ID).Error)
	var savedGM groupMessage
	assert.NoError(t, verifyEngine.(*Bounce).database.First(&savedGM, "id = ?", gm.ID).Error, "Sync must wait for mailbox refresh so messages in a newly discovered group arrive too")
	verifyClosed = true
	verifyEngine.Shutdown()
	offlineTestnet(me2Net.Address())

	// A second Sync when nothing new is waiting should also succeed quickly
	start := time.Now()
	_, synced, err = runBackgroundSync(reopenTestnet(t, me2Net), platform, 5*time.Second)
	assert.NoError(t, err)
	assert.True(t, synced)
	assert.True(t, time.Since(start) < 4*time.Second, "already-caught-up encrypted sync took too long: %v", time.Since(start))
}

func TestWaitForSyncCanBeCancelledAndEngineStaysLive(t *testing.T) {
	platform, netw := newPersistentTestInstall(t)
	e, err := Open([]Network{netw}, []string{netw.Name()}, platform, "")
	assert.NoError(t, err)
	defer e.Shutdown()
	attachTestRecorder(e.(*Bounce))
	mustAction(t, e.(*Bounce), func(id ID) { e.SetProfile("Interactive", []byte{}, "Phone", id) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		done <- e.WaitForSync(ctx)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case synced := <-done:
		assert.False(t, synced)
	case <-time.After(time.Second):
		t.Fatal("WaitForSync did not return promptly on context cancellation")
	}

	// Engine remains open and usable for the foreground UI
	state := e.(*Bounce).getInitialState()
	assert.Equal(t, "Interactive", state.Profile.Name)
}

func TestSyncDeviceOffersKeepRecentSecretsUpToCap(t *testing.T) {
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)

	secretOf := func(syncStr string) string {
		_, _, _, secret, err := me.parseSyncString(syncStr)
		assert.NoError(t, err)
		return secret
	}

	// Generating a second offer must not invalidate the first while within the window.
	first := secretOf(me.newSyncString())
	second := secretOf(me.newSyncString())
	assert.NotEqual(t, first, second)

	_, found, repeat := me.claimSyncDeviceOffer(first)
	assert.True(t, found && !repeat, "earlier sync-device offer should still be claimable after regenerating")

	// Claiming consumes only that secret: replaying it is a repeat, while the second stays valid.
	_, found, repeat = me.claimSyncDeviceOffer(first)
	assert.True(t, found && repeat, "claimed sync-device offer must not be reusable")
	_, found, repeat = me.claimSyncDeviceOffer(second)
	assert.True(t, found && !repeat, "second sync-device offer should remain valid after first is claimed")

	// Expired offers are pruned when creating a new one.
	expiredSecret := "expired-sync-device-secret"
	assert.NoError(t, me.database.Create(&syncDeviceOffer{
		Timestamp: time.Now().Unix() - syncDeviceOfferValidForSeconds - 10,
		Secret:    expiredSecret,
	}).Error)

	// Generating more than maximumActiveSyncDeviceOffers keeps only the newest cap.
	generated := make([]string, maximumActiveSyncDeviceOffers+2)
	for i := range generated {
		generated[i] = secretOf(me.newSyncString())
	}

	var count int64
	assert.NoError(t, me.database.Model(&syncDeviceOffer{}).Where("secret = ?", expiredSecret).Count(&count).Error)
	assert.Equal(t, int64(0), count, "expired sync-device offer should have been pruned")

	for i := 0; i < 2; i++ {
		_, found, _ := me.claimSyncDeviceOffer(generated[i])
		assert.False(t, found, "oldest sync-device offer beyond cap should be evicted")
	}
	for i := 2; i < len(generated); i++ {
		_, found, repeat := me.claimSyncDeviceOffer(generated[i])
		assert.True(t, found && !repeat, "recent sync-device offer within cap should remain claimable")
	}
}

func TestSyncedDeviceMatchesIntroductionTimesAndSkipsRetentionOffers(t *testing.T) {
	quickReferenceRetries(t)

	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	bob := newBounceUser("Bob")
	t.Cleanup(bob.Shutdown)
	dave := newBounceUser("Dave")
	t.Cleanup(dave.Shutdown)
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)

	// Keep Bob from auto-joining so invite time and accept time fall in distinct seconds.
	bob.SetAutoJoinGroups(NeverAutoJoinGroups)
	drainActions(t, bob)

	waitForTheNextSecond(t)
	assert.NoError(t, alice.requestToAddUser(bob.newAddUserString()))
	assert.NoError(t, alice.requestToAddUser(dave.newAddUserString()))
	assert.NoError(t, alice.requestToAddUser(carol.newAddUserString()))

	waitForUser := func(b *Bounce, uid ID) user {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var u user
			if err := b.database.First(&u, "id = ?", uid).Error; err == nil {
				return u
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for user %s", uid)
		return user{}
	}
	waitForUser(alice, bob.currentUserID())
	waitForUser(alice, dave.currentUserID())
	waitForUser(alice, carol.currentUserID())
	waitForUser(bob, alice.currentUserID())

	// Alice creates a group with Dave first, then invites Bob in a later second.
	waitForTheNextSecond(t)
	assert.NoError(t, alice.createGroup(NewGroup{Name: "Club", InitialInvites: []ID{dave.currentUserID()}, Retention: 3600}))
	var club group
	assert.NoError(t, alice.database.Where("name = ?", "Club").First(&club).Error)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if gs, err := alice.currentGroupState(club.ID); err == nil && (gs.isInvited(dave.currentUserID()) || gs.isMember(dave.currentUserID())) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	waitForTheNextSecond(t)
	assert.NoError(t, alice.inviteUserToGroup(club.ID, bob.currentUserID()))
	bobDave := waitForUser(bob, dave.currentUserID())

	// Bob accepts in a later second so gs.acceptedAt > gs.invitedAt.
	waitForTheNextSecond(t)
	assert.NoError(t, bob.acceptInvite(club.ID))
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if bob.userIsInGroup(club.ID, bob.currentUserID()) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.True(t, bob.userIsInGroup(club.ID, bob.currentUserID()))

	// Carol is invited to the group after Bob has already joined.
	waitForTheNextSecond(t)
	assert.NoError(t, alice.inviteUserToGroup(club.ID, carol.currentUserID()))
	bobCarol := waitForUser(bob, carol.currentUserID())

	// Pair bob2 in a later second so any time.Now() fallback would visibly diverge.
	waitForTheNextSecond(t)
	bob2 := newBounce()
	t.Cleanup(bob2.Shutdown)
	assert.NoError(t, bob2.requestToSync(bob.newSyncString()))
	awaitEventOfType(t, bob2, "SyncDeviceRequestAccepted", 3*time.Second)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var uCount int64
		bob2.database.Model(&user{}).Where("id IN ?", []ID{bob.currentUserID(), alice.currentUserID(), dave.currentUserID(), carol.currentUserID()}).Count(&uCount)
		if uCount == 4 && bob2.userIsInGroup(club.ID, bob.currentUserID()) && bob2.waitingForInitialSyncFrom() == NilID {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.Equal(t, NilID, bob2.waitingForInitialSyncFrom(), "bob2 must finish initial sync")

	bobSelf := waitForUser(bob, bob.currentUserID())
	bob2Self := waitForUser(bob2, bob.currentUserID())
	bobAlice := waitForUser(bob, alice.currentUserID())
	bob2Alice := waitForUser(bob2, alice.currentUserID())
	bob2Dave := waitForUser(bob2, dave.currentUserID())
	bob2Carol := waitForUser(bob2, carol.currentUserID())

	assert.Equal(t, bobSelf.IntroductionTime, bob2Self.IntroductionTime, "self-DM IntroductionTime must match after sync")
	assert.Equal(t, bobAlice.IntroductionTime, bob2Alice.IntroductionTime, "addUser IntroductionTime must match after sync")
	assert.Equal(t, bobDave.IntroductionTime, bob2Dave.IntroductionTime, "pre-existing group member IntroductionTime must match Bob's invite time after sync")
	assert.Equal(t, bobCarol.IntroductionTime, bob2Carol.IntroductionTime, "later-invited group member IntroductionTime must match after sync")

	bobGS, err := bob.currentGroupState(club.ID)
	assert.NoError(t, err)
	assert.Equal(t, bobGS.invitedAt, bobDave.IntroductionTime, "pre-existing group member should be introduced when Bob was invited, not when Bob accepted")
	assert.True(t, bobCarol.IntroductionTime > bobGS.acceptedAt, "Carol invited after Bob joined should be introduced at her invite time, not Bob's join time")

	var bob2Offers int64
	assert.NoError(t, bob2.database.Model(&updateDM{}).Where("type = ? AND signer = ?", updateDMTypeOfferRetention, bob2.currentDeviceID()).Count(&bob2Offers).Error)
	assert.Equal(t, int64(0), bob2Offers, "synced device must not mint new offerRetention frames during initial sync")
}

func TestActiveSyncPeerRelaysPreRevocationHistoryAndRejectsUntrustedPeers(t *testing.T) {
	quickReferenceRetries(t)

	me1, alice, _, groupID := createUsersAndGroups(t)

	// Pair meOld onto me1 so meOld can author legitimate history before being revoked.
	meOld := newBounce()
	t.Cleanup(meOld.Shutdown)
	assert.NoError(t, meOld.requestToSync(me1.newSyncString()))
	awaitEventOfType(t, meOld, "SyncDeviceRequestAccepted", 3*time.Second)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, me1KnowsOld := me1.getDeviceByID(meOld.currentDeviceID())
		_, oldKnowsAlice := meOld.getDeviceByID(alice.currentDeviceID())
		if me1KnowsOld && oldKnowsAlice && meOld.userIsInGroup(groupID, me1.currentUserID()) && meOld.waitingForInitialSyncFrom() == NilID {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	meOldDev, ok := me1.getDeviceByID(meOld.currentDeviceID())
	assert.True(t, ok)

	// Alice sends a DM that meOld marks seen (creating a readReceipt signed by meOld).
	assert.NoError(t, alice.sendDirectMessage(me1.currentUserID(), "from alice before revoke", nil, NilID))
	var aliceDM directMessage
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := meOld.database.Where("text = ?", "from alice before revoke").First(&aliceDM).Error; err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.NotEqual(t, NilID, aliceDM.ID)

	// Author DM, GM, read receipt, updateDM (alias), updateUser (profile name), and updateSettings from meOld.
	assert.NoError(t, meOld.sendDirectMessage(alice.currentUserID(), "dm from retired device", nil, NilID))
	assert.NoError(t, meOld.sendGroupMessage(groupID, "gm from retired device", nil, NilID))
	assert.NoError(t, meOld.sendReadReceipt(aliceDM.ID, TypeDirectMessage))
	mustAction(t, meOld, func(id ID) { meOld.AliasUser(alice.currentUserID(), "Ally", id) })
	assert.NoError(t, meOld.updateProfileName("Me Renamed"))
	meOld.SetNewDMRetention(7200)
	drainActions(t, meOld)

	// Wait until me1 holds all of meOld's pre-revocation frames and applied state.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var dmCount, gmCount, rrCount int64
		me1.database.Model(&directMessage{}).Where("text = ?", "dm from retired device").Count(&dmCount)
		me1.database.Model(&groupMessage{}).Where("text = ?", "gm from retired device").Count(&gmCount)
		me1.database.Model(&readReceipt{}).Where("target = ? AND signer = ?", aliceDM.ID, meOld.currentDeviceID()).Count(&rrCount)
		me1Prof, _ := me1.currentUser()
		var me1Alice user
		_ = me1.database.First(&me1Alice, "id = ?", alice.currentUserID()).Error
		if dmCount == 1 && gmCount == 1 && rrCount == 1 && me1Prof.Name == "Me Renamed" && me1Alice.Alias == "Ally" && me1Prof.ProfileSettings.DefaultDMRetention == 7200 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Revoke meOld strictly after its pre-revocation frames.
	waitForTheNextSecond(t)
	assert.NoError(t, me1.revokeDevice(meOldDev.ID))
	revokedDev, ok := me1.getDeviceByID(meOld.currentDeviceID())
	assert.True(t, ok)
	assert.True(t, revokedDev.RevokedAt != 0)

	// Pair a brand-new sync device me2 onto me1.  sdra.Profile.DeviceRevocations marks meOld revoked
	// BEFORE initial catch-up starts; me2 must still recover all of meOld's pre-revocation history from me1.
	waitForTheNextSecond(t)
	me2 := newBounce()
	t.Cleanup(me2.Shutdown)
	assert.NoError(t, me2.requestToSync(me1.newSyncString()))
	awaitEventOfType(t, me2, "SyncDeviceRequestAccepted", 3*time.Second)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var dmCount, gmCount int64
		me2.database.Model(&directMessage{}).Where("text = ?", "dm from retired device").Count(&dmCount)
		me2.database.Model(&groupMessage{}).Where("text = ?", "gm from retired device").Count(&gmCount)
		if dmCount == 1 && gmCount == 1 && me2.waitingForInitialSyncFrom() == NilID {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.Equal(t, NilID, me2.waitingForInitialSyncFrom(), "me2 must finish initial sync")

	var syncedDM directMessage
	assert.NoError(t, me2.database.Where("text = ?", "dm from retired device").First(&syncedDM).Error, "pre-revocation DM from retired device must sync to me2")
	var syncedGM groupMessage
	assert.NoError(t, me2.database.Where("text = ?", "gm from retired device").First(&syncedGM).Error, "pre-revocation GM from retired device must sync to me2")
	var syncedAliceDM directMessage
	assert.NoError(t, me2.database.Where("id = ?", aliceDM.ID).First(&syncedAliceDM).Error)
	assert.True(t, syncedAliceDM.Seen, "pre-revocation read receipt from retired device must mark message seen on me2")

	var me2Alice user
	assert.NoError(t, me2.database.First(&me2Alice, "id = ?", alice.currentUserID()).Error)
	assert.Equal(t, "Ally", me2Alice.Alias, "pre-revocation updateDM from retired device must apply on me2")

	me2Prof, ok := me2.currentUser()
	assert.True(t, ok)
	assert.Equal(t, "Me Renamed", me2Prof.Name, "pre-revocation updateUser from retired device must apply on me2")
	assert.Equal(t, int64(7200), me2Prof.ProfileSettings.DefaultDMRetention, "pre-revocation updateSettings from retired device must apply on me2")

	// Security boundaries on me2:
	// 1. A post-revocation frame (timestamp > RevokedAt) signed by meOld is rejected even from active sync peer me1.
	postDM := directMessage{
		SignedFrame: SignedFrame{Signer: meOld.currentDeviceID()},
		Nonce:       newNonce(),
		Author:      me1.currentUserID(),
		Xor:         xor(me1.currentUserID(), alice.currentUserID()),
		Text:        "forged after revoke",
		WrittenAt:   revokedDev.RevokedAt + 10,
	}
	postDM.ID = postDM.generateID()
	postPayload, err := msgpack.Marshal(postDM)
	assert.NoError(t, err)
	postSC := meOld.createSignedContainer(typeDirectMessage, postPayload)
	postDM.OriginalPayload = postPayload
	postDM.Signature = postSC.Signature
	br, accepted := me2.handleDirectMessage(me1.currentDeviceID(), postDM.getPayload(), true)
	assert.False(t, accepted)
	assert.True(t, br == nil, "post-revocation frame must be rejected even from an active sync peer")

	// 2. A backdated pre-revocation frame (timestamp < RevokedAt) signed by meOld is rejected from
	//    a contact, a stranger, meOld itself, and an encrypted host.
	backdatedDM := directMessage{
		SignedFrame: SignedFrame{Signer: meOld.currentDeviceID()},
		Nonce:       newNonce(),
		Author:      me1.currentUserID(),
		Xor:         xor(me1.currentUserID(), alice.currentUserID()),
		Text:        "backdated from untrusted peer",
		WrittenAt:   revokedDev.RevokedAt - 10,
	}
	backdatedDM.ID = backdatedDM.generateID()
	backdatedPayload, err := msgpack.Marshal(backdatedDM)
	assert.NoError(t, err)
	backdatedSC := meOld.createSignedContainer(typeDirectMessage, backdatedPayload)
	backdatedDM.OriginalPayload = backdatedPayload
	backdatedDM.Signature = backdatedSC.Signature
	backdatedWire := backdatedDM.getPayload()

	host, setupKey := newEncryptedDevice(t)
	claimEncryptedDevice(t, me2, host, setupKey)

	for _, untrustedPeer := range []ID{
		alice.currentDeviceID(),
		newTestnet().deviceID,
		meOld.currentDeviceID(),
		host.currentDeviceID(),
	} {
		br, accepted = me2.handleDirectMessage(untrustedPeer, backdatedWire, true)
		assert.False(t, accepted)
		assert.True(t, br == nil, "backdated revoked-signer frame must be rejected from untrusted peer %s", untrustedPeer)
	}
}

type fatalOnStopNetwork struct {
	*testnet
	stopped       chan struct{}
	stopOnce      sync.Once
	shutdownCalls atomic.Int32
}

func (n *fatalOnStopNetwork) Accept() (net.Conn, error, bool) {
	<-n.stopped
	return nil, errors.New("network is stopped"), true
}

func (n *fatalOnStopNetwork) Shutdown() {
	n.shutdownCalls.Add(1)
	n.stopOnce.Do(func() { close(n.stopped) })
}

func TestGoOfflineAfterRevocationStopsAcceptLoopCleanly(t *testing.T) {
	netw := &fatalOnStopNetwork{
		testnet: newTestnet(),
		stopped: make(chan struct{}),
	}
	b := &Bounce{
		network:    netw,
		devicePool: newDevicePool(),
	}
	b.networkIsOnline.Store(true)

	acceptReturned := make(chan struct{})
	go func() {
		defer close(acceptReturned)
		b.acceptConnections(netw)
	}()

	b.goOfflineAfterRevocation()

	select {
	case <-acceptReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("acceptConnections did not return after goOfflineAfterRevocation")
	}
	assert.False(t, b.networkIsOnline.Load())
	assert.True(t, b.networkStopped.Load())
	assert.Equal(t, int32(1), netw.shutdownCalls.Load())

	// Repeated shutdown must not call network.Shutdown() twice.
	b.goOfflineAfterRevocation()
	assert.Equal(t, int32(1), netw.shutdownCalls.Load())
}
