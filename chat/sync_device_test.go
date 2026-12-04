package chat

import (
	"context"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

type syncDeviceTestUI struct {
	*testUI
}

func (u *syncDeviceTestUI) SyncDeviceRequestAccepted(User, []Device, bool) {
	u.called <- call{function: "SyncDeviceRequestAccepted"}
}

func (u *syncDeviceTestUI) InitialSyncComplete() {
	u.called <- call{function: "InitialSyncComplete"}
}

func (u *syncDeviceTestUI) SyncDeviceProfileRefused(reason string) {
	u.called <- call{function: "SyncDeviceProfileRefused", args: []interface{}{reason}}
}

func awaitSyncDeviceCall(t *testing.T, ui *syncDeviceTestUI, function string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ui.Lock()
		found := false
		for _, c := range ui.calls {
			if c.function == function {
				found = true
				break
			}
		}
		ui.Unlock()
		if found {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timeout waiting for " + function)
}

func TestSyncDeviceOfferDoesNotSaveProvisionalDevice(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	assert.NoError(t, offer.database.Create(&syncDeviceOffer{Timestamp: time.Now().Unix(), Secret: "pair"}).Error)

	newKey := bnc01NewOnion()
	request, err := msgpack.Marshal(&syncDeviceRequest{
		Secret:    "pair",
		Signature: newKey.sign(deviceIntroductionRequestHash(newKey.addr(), offer.network.Address())),
	})
	assert.NoError(t, err)
	offer.handleSyncDeviceRequest(newKey.addr(), request, false)

	_, exists := offer.getDeviceFromAddress(newKey.addr())
	assert.False(t, exists, "only the requester can produce the self-signature that completes pairing")
}

func TestSyncDevicePairingSelfSignsAndCompletesInitialSync(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	ui := &syncDeviceTestUI{testUI: newTestUI()}
	requester := newBounceWithUI(ui)
	t.Cleanup(requester.Shutdown)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})

	assert.NoError(t, requester.RequestToSync(offer.GetNewSyncString()))
	awaitSyncDeviceCall(t, ui, "SyncDeviceRequestAccepted")

	profile, exists := requester.currentUser()
	assert.True(t, exists)
	assert.Equal(t, offer.currentUserID(), profile.ID)
	localDeviceIndex := -1
	for i, dev := range profile.Devices {
		if dev.Address == requester.network.Address() {
			localDeviceIndex = i
			assert.True(t, requester.hasValidSelfSignature(dev))
		}
	}
	assert.NotEqual(t, -1, localDeviceIndex)
	localDevice := profile.Devices[localDeviceIndex]

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stored, found := offer.getDeviceFromAddress(requester.network.Address())
		if found {
			assert.Equal(t, localDevice.ID, stored.ID)
			assert.True(t, offer.hasValidSelfSignature(stored))
			awaitSyncDeviceCall(t, ui, "InitialSyncComplete")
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
	ui := &syncDeviceTestUI{testUI: newTestUI()}
	requester := newBounceWithUI(ui)
	t.Cleanup(requester.Shutdown)

	// The offer device's own record no longer matches its ID, the way a record from an older version does not
	assert.NoError(t, offer.database.Model(&device{}).Where("address = ?", offer.network.Address()).Update("network", "a network from before").Error)

	assert.NoError(t, requester.RequestToSync(offer.GetNewSyncString()))
	awaitSyncDeviceCall(t, ui, "SyncDeviceProfileRefused")

	ui.Lock()
	for _, c := range ui.calls {
		assert.NotEqual(t, "SyncDeviceRequestAccepted", c.function)
		if c.function == "SyncDeviceProfileRefused" {
			assert.Equal(t, []interface{}{"a device in its profile is not valid"}, c.args)
		}
	}
	ui.Unlock()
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

func (n *heldNetwork) Sign(data []byte) []byte {
	if n.holdSigns.Load() {
		n.reached <- "sign"
		<-n.proceed
	}
	return n.testnet.Sign(data)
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

func syncDeviceCalls(ui *syncDeviceTestUI, function string) int {
	ui.Lock()
	defer ui.Unlock()
	count := 0
	for _, c := range ui.calls {
		if c.function == function {
			count++
		}
	}
	return count
}

// A request that is cancelled while it is still dialling sends nothing: the offer it was for is still there to be
// used, which it would not be had the request gone out.  Once an answer has been accepted there is nothing to cancel.
func TestSyncRequestCancelledWhileDiallingSendsNothing(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	ui := &syncDeviceTestUI{testUI: newTestUI()}
	network := newHeldNetwork()
	requester := newBounceOnNetwork(ui, network)
	t.Cleanup(requester.Shutdown)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})
	code := offer.GetNewSyncString()

	network.holdDials.Store(true)
	result := make(chan error, 1)
	go func() { result <- requester.RequestToSync(code) }()
	awaitHeld(t, network, "dial")
	assert.True(t, requester.CancelSyncRequest())
	network.holdDials.Store(false)
	network.proceed <- struct{}{}
	assert.IsError(t, <-result, ErrSyncRequestCancelled)

	// The same offer still works, so the cancelled request never reached the device that made it
	assert.NoError(t, requester.RequestToSync(code))
	awaitSyncDeviceCall(t, ui, "SyncDeviceRequestAccepted")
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
	ui := &syncDeviceTestUI{testUI: newTestUI()}
	requester := newBounceWithUI(ui)
	t.Cleanup(requester.Shutdown)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})
	code := offer.GetNewSyncString()
	_, secret, err := offer.parseSyncString(code)
	assert.NoError(t, err)

	// The offer device is kept from answering until the request has been cancelled
	syncDeviceRequestMutex.Lock()
	err = requester.RequestToSync(code)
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
	assert.Equal(t, 0, syncDeviceCalls(ui, "SyncDeviceRequestAccepted"))

	assert.NoError(t, requester.RequestToSync(offer.GetNewSyncString()))
	awaitSyncDeviceCall(t, ui, "SyncDeviceRequestAccepted")
	assert.Equal(t, 1, syncDeviceCalls(ui, "SyncDeviceRequestAccepted"))
}

// A cancel that arrives while the answer is being checked wins: the handler has already decided the answer is one it
// asked for, and must still not save the profile
func TestSyncRequestCancelledWhileItsAnswerIsCheckedSavesNothing(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	ui := &syncDeviceTestUI{testUI: newTestUI()}
	network := newHeldNetwork()
	requester := newBounceOnNetwork(ui, network)
	t.Cleanup(requester.Shutdown)

	assert.NoError(t, requester.RequestToSync(offer.GetNewSyncString()))
	network.holdSigns.Store(true)
	awaitHeld(t, network, "sign")
	assert.True(t, requester.CancelSyncRequest())
	network.holdSigns.Store(false)
	network.proceed <- struct{}{}

	time.Sleep(200 * time.Millisecond)
	_, exists := requester.currentUser()
	assert.False(t, exists, "a profile was saved for a request that had been cancelled")
	assert.Equal(t, 0, syncDeviceCalls(ui, "SyncDeviceRequestAccepted"))
	_, found := offer.getDeviceFromAddress(requester.network.Address())
	assert.False(t, found, "the offer device saved a device that never accepted its answer")
}

// reopenTestnet creates a fresh testnet endpoint with the same identity keys as prev and registers it in hosts
// so a device that shut down can come back online under the same address.
func reopenTestnet(t *testing.T, prev *testnet) *testnet {
	t.Helper()
	next := &testnet{
		publicKey:  prev.publicKey,
		privateKey: prev.privateKey,
		incoming:   make(chan net.Conn),
	}
	hostsMutex.Lock()
	hosts[next.Address()] = next
	hostsMutex.Unlock()
	t.Cleanup(func() {
		hostsMutex.Lock()
		if hosts[next.Address()] == next {
			delete(hosts, next.Address())
		}
		hostsMutex.Unlock()
	})
	return next
}

func offlineTestnet(addr string) {
	hostsMutex.Lock()
	delete(hosts, addr)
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

func awaitNotificationWithContent(ui *testUI, substr string) bool {
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		ui.Lock()
		for _, c := range ui.calls {
			if c.function == "PostNotification" && len(c.args) >= 3 {
				if content, ok := c.args[2].(string); ok && content == substr {
					ui.Unlock()
					return true
				}
			}
		}
		ui.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func runBackgroundSync(ui UI, network Network, platform Platform, timeout time.Duration) (bool, error) {
	engine, err := Open(ui, network, platform, "")
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	synced := engine.WaitForSync(ctx)
	cancel()
	engine.Shutdown()
	return synced, nil
}

func TestBackgroundSyncReturnsPasswordRequiredWithoutStarting(t *testing.T) {
	platform, netw := newPersistentTestInstall(t)
	e, err := Open(newTestUI(), netw, platform, "")
	assert.NoError(t, err)
	assert.NoError(t, e.SetProfile("Me", []byte{}, "Phone"))
	assert.NoError(t, e.SetPassword("", "hunter2"))
	e.Shutdown()

	freshNet := reopenTestnet(t, netw)
	synced, err := runBackgroundSync(newTestUI(), freshNet, platform, 5*time.Second)
	assert.False(t, synced)
	assert.IsError(t, err, ErrPasswordRequired)
}

func TestBackgroundSyncWithNoSyncDevicesWaitsForTimeout(t *testing.T) {
	platform, netw := newPersistentTestInstall(t)
	e, err := Open(newTestUI(), netw, platform, "")
	assert.NoError(t, err)
	assert.NoError(t, e.SetProfile("Solo", []byte{}, "Phone"))

	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	assert.NoError(t, e.RequestToAddUser(alice.GetNewAddUserString()))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := e.(*Bounce).getDeviceFromAddress(alice.network.Address()); found {
			if _, found := alice.getDeviceFromAddress(netw.Address()); found {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	soloID := e.CurrentUserID()
	e.Shutdown()
	offlineTestnet(netw.Address())

	// Alice writes a DM while Solo is offline
	assert.NoError(t, alice.SendDirectMessage(soloID, "hello solo", nil, NewID()))

	// Solo has no other sync devices, so Sync runs for the timeout window and picks up Alice's DM in the meantime
	ui := newTestUI()
	freshNet := reopenTestnet(t, netw)
	start := time.Now()
	synced, err := runBackgroundSync(ui, freshNet, platform, 600*time.Millisecond)
	elapsed := time.Since(start)

	assert.NoError(t, err)
	assert.False(t, synced, "with no sync devices, Sync should wait out the timeout and report synced=false")
	assert.True(t, elapsed >= 500*time.Millisecond, "Sync returned too early (%v) with no sync devices", elapsed)
	assert.True(t, awaitNotificationWithContent(ui, "hello solo"), "contacts should still deliver messages during the timeout window")
}

func TestBackgroundSyncWithRegularSyncDevice(t *testing.T) {
	me1 := newBounceUser("Me")
	t.Cleanup(me1.Shutdown)
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)

	assert.NoError(t, me1.RequestToAddUser(alice.GetNewAddUserString()))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := me1.getDeviceFromAddress(alice.network.Address()); found {
			if _, found := alice.getDeviceFromAddress(me1.network.Address()); found {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Pair a second device (me2) on a persistent install so we can shut it down and reopen via Sync
	platform, me2Net := newPersistentTestInstall(t)
	pairUI := &syncDeviceTestUI{testUI: newTestUI()}
	e2, err := Open(pairUI, me2Net, platform, "")
	assert.NoError(t, err)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})
	assert.NoError(t, e2.RequestToSync(me1.GetNewSyncString()))
	awaitSyncDeviceCall(t, pairUI, "SyncDeviceRequestAccepted")

	// Wait until pairing and initial catch-up settle on both me1 and me2
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, me1KnowsMe2 := me1.getDeviceFromAddress(me2Net.Address())
		_, me2KnowsAlice := e2.(*Bounce).getDeviceFromAddress(alice.network.Address())
		if me1KnowsMe2 && me2KnowsAlice {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, me1KnowsMe2 := me1.getDeviceFromAddress(me2Net.Address())
	_, me2KnowsAlice := e2.(*Bounce).getDeviceFromAddress(alice.network.Address())
	assert.True(t, me1KnowsMe2)
	assert.True(t, me2KnowsAlice)
	e2.Shutdown()
	offlineTestnet(me2Net.Address())

	// Case 1: Already up to date (empty reference offers in both directions) completes well under retry interval
	upToDateStart := time.Now()
	synced, err := runBackgroundSync(newTestUI(), reopenTestnet(t, me2Net), platform, 5*time.Second)
	assert.NoError(t, err)
	assert.True(t, synced, "Sync should complete quickly when already up to date with a regular sync device")
	assert.True(t, time.Since(upToDateStart) < 4*time.Second, "empty-offer sync took too long: %v", time.Since(upToDateStart))
	offlineTestnet(me2Net.Address())

	// Case 2: Bidirectional delta - me1 has a new DM from Alice, and me2 has a locally written DM to upload.
	// Take Alice offline after me1 receives her message so me2 can only get it from me1.
	assert.NoError(t, alice.SendDirectMessage(me1.currentUserID(), "from alice via me1", nil, NewID()))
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
	me1Addr := me1.network.Address()
	hostsMutex.Lock()
	me1Host := hosts[me1Addr]
	delete(hosts, me1Addr)
	hostsMutex.Unlock()

	offlineNet := reopenTestnet(t, me2Net)
	e2Offline, err := Open(newTestUI(), offlineNet, platform, "")
	assert.NoError(t, err)
	assert.NoError(t, e2Offline.SendDirectMessage(alice.currentUserID(), "from me2 offline", nil, NewID()))
	var outboundDM directMessage
	assert.NoError(t, e2Offline.(*Bounce).database.First(&outboundDM, "text = ?", "from me2 offline").Error)
	e2Offline.Shutdown()
	offlineTestnet(me2Net.Address())

	// Bring me1 back on testnet so me2 can sync with it
	hostsMutex.Lock()
	hosts[me1Addr] = me1Host
	hostsMutex.Unlock()

	syncUI := newTestUI()
	synced, err = runBackgroundSync(syncUI, reopenTestnet(t, me2Net), platform, 5*time.Second)
	assert.NoError(t, err)
	assert.True(t, synced, "Sync should complete after bidirectional reference flow with regular sync device")
	assert.True(t, awaitNotificationWithContent(syncUI, "from alice via me1"), "Sync should fire notification for inbound DM")

	// Verify both directions landed before Sync returned
	var me1Copy directMessage
	assert.NoError(t, me1.database.First(&me1Copy, "id = ?", outboundDM.ID).Error, "me1 must have received me2's outbound DM before Sync returned")

	verifyEngine, err := Open(newTestUI(), reopenTestnet(t, me2Net), platform, "")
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

	assert.NoError(t, me1.RequestToAddUser(alice.GetNewAddUserString()))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := me1.getDeviceFromAddress(alice.network.Address()); found {
			if _, found := alice.getDeviceFromAddress(me1.network.Address()); found {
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
	pairUI := &syncDeviceTestUI{testUI: newTestUI()}
	e2, err := Open(pairUI, me2Net, platform, "")
	assert.NoError(t, err)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})
	assert.NoError(t, e2.RequestToSync(me1.GetNewSyncString()))
	awaitSyncDeviceCall(t, pairUI, "SyncDeviceRequestAccepted")

	// Wait until me2 finishes its initial sync and knows Alice, the DM key, and the encrypted sync device
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var esd encryptedSyncDevice
		esdKnown := e2.(*Bounce).database.First(&esd, "address = ?", host.network.Address()).Error == nil
		_, aliceKnown := e2.(*Bounce).getDeviceFromAddress(alice.network.Address())
		_, dmKeyKnown := e2.(*Bounce).currentDMKey(alice.currentUserID())
		if esdKnown && aliceKnown && dmKeyKnown && waitingForInitialSyncFrom() == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e2.Shutdown()
	offlineTestnet(me2Net.Address())

	// While me2 is offline: Alice sends a DM, and me1 creates a brand-new group and posts in it.
	// Wait until all of those frames are stored on the encrypted host.
	assert.NoError(t, alice.SendDirectMessage(me1.currentUserID(), "dm via encrypted host", nil, NewID()))
	var dm directMessage
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := me1.database.First(&dm, "text = ?", "dm via encrypted host").Error; err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.NotEqual(t, NilID, dm.ID)

	assert.NoError(t, me1.CreateGroup(NewGroup{
		Name:           "New Poll Group",
		InitialInvites: []ID{alice.currentUserID()},
	}))
	var grp group
	assert.NoError(t, me1.database.First(&grp, "name = ?", "New Poll Group").Error)
	assert.NoError(t, me1.SendGroupMessage(grp.ID, "group msg via encrypted host", nil, NewID()))
	var gm groupMessage
	assert.NoError(t, me1.database.First(&gm, "text = ?", "group msg via encrypted host").Error)

	// Wait until me1 has delivered the DM, group creation, and group message to host
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if me1.frameIsDeliveredTo(dm.ID, typeDirectMessage, host.network.Address()) &&
			me1.frameIsDeliveredTo(grp.ID, typeGroupCreation, host.network.Address()) &&
			me1.frameIsDeliveredTo(gm.ID, typeGroupMessage, host.network.Address()) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	assert.True(t, me1.frameIsDeliveredTo(dm.ID, typeDirectMessage, host.network.Address()))
	assert.True(t, me1.frameIsDeliveredTo(grp.ID, typeGroupCreation, host.network.Address()))
	assert.True(t, me1.frameIsDeliveredTo(gm.ID, typeGroupMessage, host.network.Address()))

	// Take both me1 and Alice offline so me2 can ONLY sync through the encrypted sync device
	me1Down = true
	me1.Shutdown()
	offlineTestnet(me1.network.Address())
	aliceDown = true
	alice.Shutdown()
	offlineTestnet(alice.network.Address())

	// Run Sync on me2: it must discover the new group via sync mailbox, refresh its mailbox request,
	// pull the group message and DM, and finish cleanly.
	syncUI := newTestUI()
	synced, err := runBackgroundSync(syncUI, reopenTestnet(t, me2Net), platform, 5*time.Second)
	assert.NoError(t, err)
	assert.True(t, synced, "Sync should complete with the encrypted sync device")
	assert.True(t, awaitNotificationWithContent(syncUI, "dm via encrypted host"), "Sync should notify on DM from encrypted host")

	// Verify both the DM and the group message inside the newly discovered group were saved before Sync returned
	verifyEngine, err := Open(newTestUI(), reopenTestnet(t, me2Net), platform, "")
	assert.NoError(t, err)
	var savedDM directMessage
	assert.NoError(t, verifyEngine.(*Bounce).database.First(&savedDM, "id = ?", dm.ID).Error)
	var savedGM groupMessage
	assert.NoError(t, verifyEngine.(*Bounce).database.First(&savedGM, "id = ?", gm.ID).Error, "Sync must wait for mailbox refresh so messages in a newly discovered group arrive too")
	verifyEngine.Shutdown()
	offlineTestnet(me2Net.Address())

	// A second Sync when nothing new is waiting should also succeed quickly
	start := time.Now()
	synced, err = runBackgroundSync(newTestUI(), reopenTestnet(t, me2Net), platform, 5*time.Second)
	assert.NoError(t, err)
	assert.True(t, synced)
	assert.True(t, time.Since(start) < 4*time.Second, "already-caught-up encrypted sync took too long: %v", time.Since(start))
}

func TestWaitForSyncCanBeCancelledAndEngineStaysLive(t *testing.T) {
	platform, netw := newPersistentTestInstall(t)
	e, err := Open(newTestUI(), netw, platform, "")
	assert.NoError(t, err)
	defer e.Shutdown()
	assert.NoError(t, e.SetProfile("Interactive", []byte{}, "Phone"))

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
	state := e.GetInitialState()
	assert.Equal(t, "Interactive", state.Profile.Name)
}

func TestSyncDeviceOffersKeepRecentSecretsUpToCap(t *testing.T) {
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)

	secretOf := func(syncStr string) string {
		_, secret, err := me.parseSyncString(syncStr)
		assert.NoError(t, err)
		return secret
	}

	// Generating a second offer must not invalidate the first while within the window.
	first := secretOf(me.GetNewSyncString())
	second := secretOf(me.GetNewSyncString())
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
		generated[i] = secretOf(me.GetNewSyncString())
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
