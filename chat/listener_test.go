package chat

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

func buildSignedAddListenerFrame(
	t *testing.T,
	deviceID ID,
	sigGen uint32,
	privKey []byte,
	netProvider Network,
	networkName string,
	address string,
	timestamp int64,
	consentSig []byte,
) ([]byte, *signature) {
	t.Helper()
	if consentSig == nil {
		consentSig = netProvider.Sign(listenerNetworkConsentHash(deviceID, networkName, address, timestamp))
	}
	payloadBytes, err := msgpack.Marshal(addListenerPayload{
		Network:          networkName,
		Address:          address,
		NetworkSignature: consentSig,
	})
	assert.NoError(t, err)

	ud := updateDevice{
		Signer:    deviceID,
		Nonce:     newNonce(),
		Target:    deviceID,
		Type:      updateDeviceTypeAddListener,
		Data:      payloadBytes,
		Timestamp: timestamp,
	}
	ud.ID = ud.generateID()
	orig, err := msgpack.Marshal(&ud)
	assert.NoError(t, err)

	rawSig, err := signWithDeviceKey(sigGen, privKey, signedFrameHash(typeUpdateDevice, orig), deviceSignedContainerContext)
	assert.NoError(t, err)
	sig := &signature{
		FrameID:   ud.ID,
		FrameType: typeUpdateDevice,
		Version:   sigGen,
		DeviceID:  deviceID,
		Data:      rawSig,
		Payload:   orig,
		Verified:  true,
	}
	return orig, sig
}

func buildCarriedAddListenerBlob(
	t *testing.T,
	deviceID ID,
	sigGen uint32,
	privKey []byte,
	netProvider Network,
	networkName string,
	address string,
	timestamp int64,
	consentSig []byte,
) []byte {
	t.Helper()
	_, sig := buildSignedAddListenerFrame(t, deviceID, sigGen, privKey, netProvider, networkName, address, timestamp, consentSig)
	return marshalSignedFrameBlob(sig)
}

func TestListenerConsentValidationRejectsTamperedFields(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)

	peerNet := newTestnet()
	now := time.Now().Unix()

	// Valid baseline
	validRaw := buildCarriedAddListenerBlob(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, nil)
	_, l, err := me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, validRaw)
	assert.NoError(t, err)
	assert.Equal(t, peerNet.Name(), l.Network)
	assert.Equal(t, peerNet.Address(), l.Address)
	assert.Equal(t, peerNet.deviceID, l.DeviceID)

	// 1. Tampered network signature
	badConsent := append([]byte(nil), peerNet.Sign(listenerNetworkConsentHash(peerNet.deviceID, peerNet.Name(), peerNet.Address(), now))...)
	badConsent[0] ^= 0xff
	raw := buildCarriedAddListenerBlob(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, badConsent)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 2. Network consent signed for a different device ID
	wrongDevConsent := peerNet.Sign(listenerNetworkConsentHash(NewID(), peerNet.Name(), peerNet.Address(), now))
	raw = buildCarriedAddListenerBlob(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, wrongDevConsent)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 3. Network consent signed for a different timestamp
	wrongTSConsent := peerNet.Sign(listenerNetworkConsentHash(peerNet.deviceID, peerNet.Name(), peerNet.Address(), now-10))
	raw = buildCarriedAddListenerBlob(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, wrongTSConsent)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 4. Network consent signed by a different network key than the claimed address
	otherNet := newTestnet()
	otherKeyConsent := otherNet.Sign(listenerNetworkConsentHash(peerNet.deviceID, peerNet.Name(), peerNet.Address(), now))
	raw = buildCarriedAddListenerBlob(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, otherKeyConsent)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 5. Unsupported network name
	raw = buildCarriedAddListenerBlob(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, "unknown-net", peerNet.Address(), now, nil)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 6. Wrong device signing key wrapping the updateDevice container
	_, _, err = me.verifyAddListenerUpdate(otherNet.deviceID, otherNet.sigGen, otherNet.pubSignKey, validRaw)
	assert.Error(t, err)
}

func TestDeviceAdmissionAndPersistenceRequireValidListener(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	now := time.Now().Unix()

	// 1. Direct DB persistence rejects a device with 0 listeners (BeforeCreate invariant)
	nakedKey := bnc01NewOnion()
	nakedDev := device{
		ID:                  nakedKey.id(),
		Nonce:               newNonce(),
		UserID:              alice.currentUserID(),
		SignatureGeneration: nakedKey.sigGen,
		PublicSigningKey:    nakedKey.pubSignKey,
		Timestamp:           now,
	}
	nakedDev.SelfSignature = nakedKey.signDevice(deviceSelfSignatureDigest(nakedDev), deviceSelfSignatureContext)
	assert.Error(t, me.database.Create(&nakedDev).Error)

	// 2. handleDevice rejects a properly introduced device that carries 0 listeners
	noListenerDev := introducedByBounce(alice.currentUserID(), alice, bnc01NewOnion(), now)
	noListenerDev.Listeners = nil
	noListenerDev.CarriedAddListeners = nil
	_, accepted := me.handleDevice(alice.localDeviceID, noListenerDev.getPayload(), nil, false)
	assert.False(t, accepted)
	_, exists := me.getDeviceByID(noListenerDev.ID)
	assert.False(t, exists)

	// 3. hasValidDeviceGroup rejects a user whose device carries 0 listeners
	u := bnc01SyntheticUser("NoListenerUser", bnc01NewOnion(), now)
	u.Devices[0].CarriedAddListeners = nil
	assert.False(t, me.hasValidDeviceGroup(u))

	// 4. isValidAddition rejects an addition carrying 0 listeners
	var aliceUser user
	assert.NoError(t, me.database.Preload("Devices.Signature").Preload("Devices.Listeners").Where("id = ?", alice.currentUserID()).First(&aliceUser).Error)
	assert.False(t, me.isValidAddition(aliceUser, noListenerDev))
}

func TestListenerAppendOnlyAndUniquePerNetwork(t *testing.T) {
	t.Parallel()
	// Open Me with both "testnet" and "testnet2" configured (listening on both, preferring "testnet"),
	// and Alice initially on "testnet" only so we can test appending "testnet2" dynamically.
	meNet1 := newTestnet()
	meNet2 := newNamedTestnet("testnet2")
	me := newBounceOnNetworks([]Network{meNet1, meNet2})
	t.Cleanup(me.Shutdown)
	assert.NoError(t, me.setProfile("Me", []byte{}, "me-device"))

	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	introduce(t, me, alice)

	aliceNet2 := newNamedTestnet("testnet2")

	now := time.Now().Unix()
	origListeners := me.deviceListeners(alice.localDeviceID)
	assert.Equal(t, 1, len(origListeners))
	assert.Equal(t, "testnet", origListeners[0].Network)

	// 1. Attempting to replace Alice's existing "testnet" listener with a new address on "testnet" must be rejected
	altTestnet := newTestnet()
	replacePayload, replaceSig := buildSignedAddListenerFrame(
		t,
		alice.localDeviceID,
		alice.localSigGen,
		alice.localPrivateSignKey,
		altTestnet,
		"testnet",
		altTestnet.Address(),
		now+1,
		nil,
	)
	br, first := deliverSigned(me, alice.localDeviceID, replacePayload, replaceSig, false)
	assert.True(t, br == nil)
	assert.False(t, first)
	afterReplace := me.deviceListeners(alice.localDeviceID)
	assert.Equal(t, 1, len(afterReplace))
	assert.Equal(t, origListeners[0].Address, afterReplace[0].Address)

	// 2. Appending a listener on a new network ("testnet2") succeeds for Alice
	addNet2Payload, addNet2Sig := buildSignedAddListenerFrame(
		t,
		alice.localDeviceID,
		alice.localSigGen,
		alice.localPrivateSignKey,
		aliceNet2,
		"testnet2",
		aliceNet2.Address(),
		now+2,
		nil,
	)
	br, first = deliverSigned(me, alice.localDeviceID, addNet2Payload, addNet2Sig, false)
	assert.True(t, br != nil)
	assert.True(t, first)

	afterAdd := me.deviceListeners(alice.localDeviceID)
	assert.Equal(t, 2, len(afterAdd))
	foundNet2 := false
	for _, l := range afterAdd {
		if l.Network == "testnet2" && l.Address == aliceNet2.Address() {
			foundNet2 = true
		}
	}
	assert.True(t, foundNet2)

	// 3. Appending a listener for one of our own sync devices also emits DeviceListenerAdded to the UI
	meSync := newBounce()
	t.Cleanup(meSync.Shutdown)
	assert.NoError(t, meSync.requestToSync(me.newSyncString()))
	awaitEventOfType(t, meSync, "SyncDeviceRequestAccepted", 3*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, known := me.getDeviceByID(meSync.localDeviceID); known {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, known := me.getDeviceByID(meSync.localDeviceID)
	assert.True(t, known, "offer device must receive self-signed sync device frame before accepting its updates")

	syncNet2 := newNamedTestnet("testnet2")
	recorderFor(me).reset()
	syncAddNet2Payload, syncAddNet2Sig := buildSignedAddListenerFrame(
		t,
		meSync.localDeviceID,
		meSync.localSigGen,
		meSync.localPrivateSignKey,
		syncNet2,
		"testnet2",
		syncNet2.Address(),
		now+3,
		nil,
	)
	br, first = deliverSigned(me, meSync.localDeviceID, syncAddNet2Payload, syncAddNet2Sig, false)
	assert.True(t, br != nil && first)
	ev := awaitEventOfType(t, me, "DeviceListenerAdded", 2*time.Second).(DeviceListenerAdded)
	assert.Equal(t, meSync.localDeviceID, ev.DeviceID)
	assert.Equal(t, "testnet2", ev.Listener.Network)
	assert.Equal(t, syncNet2.Address(), ev.Listener.Address)

	// 4. Attempting to add a second "testnet2" listener for Alice is also rejected (unique per network)
	altNet2 := newNamedTestnet("testnet2")
	dupNet2Payload, dupNet2Sig := buildSignedAddListenerFrame(
		t,
		alice.localDeviceID,
		alice.localSigGen,
		alice.localPrivateSignKey,
		altNet2,
		"testnet2",
		altNet2.Address(),
		now+3,
		nil,
	)
	br, first = deliverSigned(me, alice.localDeviceID, dupNet2Payload, dupNet2Sig, false)
	assert.True(t, br == nil)
	assert.False(t, first)
	assert.Equal(t, 2, len(me.deviceListeners(alice.localDeviceID)))
}

func TestCarriedListenersPropagateToExistingKnownDevice(t *testing.T) {
	t.Parallel()
	meNet1 := newTestnet()
	meNet2 := newNamedTestnet("testnet2")
	me := newBounceOnNetworks([]Network{meNet1, meNet2})
	t.Cleanup(me.Shutdown)
	assert.NoError(t, me.setProfile("Me", []byte{}, "me-device"))

	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	introduce(t, me, alice)

	// Alice generates a new "testnet2" addListener update and includes it in CarriedAddListeners on her device frame.
	aliceNet2 := newNamedTestnet("testnet2")
	ud, udSig, l := alice.createLocalAddListenerUpdate(aliceNet2)
	testSaveSignedFrame(t, alice, &ud, udSig)
	assert.NoError(t, alice.database.Create(&l).Error)

	aliceDev, ok := alice.getDeviceByID(alice.localDeviceID)
	assert.True(t, ok)
	alice.attachDeviceListeners(&aliceDev)
	assert.Equal(t, 2, len(aliceDev.CarriedAddListeners))

	// Deliver Alice's device frame (for an already-known device) to Me -> Me must learn "testnet2"
	me.handleDevice(alice.localDeviceID, aliceDev.getPayload(), nil, false)

	gotListeners := me.deviceListeners(alice.localDeviceID)
	assert.Equal(t, 2, len(gotListeners))
	foundNet2 := false
	for _, l := range gotListeners {
		if l.Network == "testnet2" && l.Address == aliceNet2.Address() {
			foundNet2 = true
		}
	}
	assert.True(t, foundNet2)
}

func TestTryDialingNetworkPreferenceAndFailover(t *testing.T) {
	t.Parallel()
	meNet1 := newTestnet()
	meNet2 := newNamedTestnet("testnet2")
	me := newBounceOnNetworks([]Network{meNet1, meNet2})
	t.Cleanup(me.Shutdown)
	assert.NoError(t, me.setProfile("Me", []byte{}, "me-device"))

	aliceNet1 := newTestnet()
	aliceNet2 := newNamedTestnet("testnet2")
	alice := newBounceOnNetworks([]Network{aliceNet1, aliceNet2})
	t.Cleanup(alice.Shutdown)
	assert.NoError(t, alice.setProfile("Alice", []byte{}, "alice-device"))

	// Wait for both networks on both engines to finish their initial NetworkOnline audits before seeding
	// contacts, so startup audits cannot race the explicit tryDialing calls below.
	onlineDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(onlineDeadline) {
		if me.isNetworkOnline("testnet") && me.isNetworkOnline("testnet2") &&
			alice.isNetworkOnline("testnet") && alice.isNetworkOnline("testnet2") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	me.devicePool.auditing.Lock()
	me.devicePool.auditing.Unlock()
	alice.devicePool.auditing.Lock()
	alice.devicePool.auditing.Unlock()

	// Seed each user directly without triggering background UserConnectionDesired dials so every
	// socket observed below comes exclusively from the explicit tryDialing calls under test.
	meUser, ok := me.currentUser()
	assert.True(t, ok)
	aliceUser, ok := alice.currentUser()
	assert.True(t, ok)
	me.attachUserDeviceListeners(&meUser)
	me.attachUserUpdates(&meUser)
	alice.attachUserDeviceListeners(&aliceUser)
	alice.attachUserUpdates(&aliceUser)
	var meCopy, aliceCopy user
	mb, err := msgpack.Marshal(meUser)
	assert.NoError(t, err)
	assert.NoError(t, msgpack.Unmarshal(mb, &meCopy))
	ab, err := msgpack.Marshal(aliceUser)
	assert.NoError(t, err)
	assert.NoError(t, msgpack.Unmarshal(ab, &aliceCopy))
	seedCarriedUser(t, me, aliceCopy)
	seedCarriedUser(t, alice, meCopy)
	assert.Equal(t, 2, len(me.deviceListeners(alice.localDeviceID)))

	// Prevent Alice's background peer loop from dialing Me on an unintended network while testing Me's tryDialing.
	alice.devicePool.lastDialMutex.Lock()
	alice.devicePool.lastDial[dialCooldownKey{deviceID: me.localDeviceID, network: "testnet"}] = time.Now().Add(time.Hour)
	alice.devicePool.lastDial[dialCooldownKey{deviceID: me.localDeviceID, network: "testnet2"}] = time.Now().Add(time.Hour)
	alice.devicePool.lastDialMutex.Unlock()

	// 1. Primary "testnet" is offline on Alice -> parallel tryDialing connects over "testnet2" and only puts
	//    (alice, "testnet") on failed dial cooldown.
	aliceNet1.setOffline(true)
	t.Cleanup(func() { aliceNet1.setOffline(false) })
	me.devicePool.closePendingHandshakes()
	alice.devicePool.closePendingHandshakes()
	sever(t, me, alice)

	me.devicePool.clearDialCooldown(alice.localDeviceID)
	assert.True(t, me.tryDialing(alice.localDeviceID, nil))
	rd := me.getRemoteDevice(alice.localDeviceID)
	assert.Equal(t, 0, rd.socketCountOnNetwork("testnet"))
	assert.Equal(t, 1, rd.socketCountOnNetwork("testnet2"))
	assert.True(t, me.shouldCooldownDialOnNetwork(alice.localDeviceID, "testnet"))
	assert.False(t, me.devicePool.getLastFailedDialOnNetwork(alice.localDeviceID, "testnet").IsZero())
	assert.True(t, me.devicePool.getLastFailedDialOnNetwork(alice.localDeviceID, "testnet2").IsZero())

	// 2. With both networks online, parallel tryDialing opens sockets on BOTH networks simultaneously.
	aliceNet1.setOffline(false)
	me.devicePool.closePendingHandshakes()
	alice.devicePool.closePendingHandshakes()
	sever(t, me, alice)

	me.devicePool.clearDialCooldown(alice.localDeviceID)
	assert.True(t, me.tryDialing(alice.localDeviceID, nil))
	assert.Equal(t, 1, rd.socketCountOnNetwork("testnet"))
	assert.Equal(t, 1, rd.socketCountOnNetwork("testnet2"))
	assert.Equal(t, 2, rd.connectedSockets())

	// 3. dialMissingSockets fills the chunkDuty network up to 2 sockets while keeping 1 socket on the other network
	//    (3 sockets total), without evicting the non-chunkDuty network.
	chunkNet := rd.chunkDutyNetwork()
	otherNet := "testnet2"
	if chunkNet == "testnet2" {
		otherNet = "testnet"
	}
	me.devicePool.clearDialCooldown(alice.localDeviceID)
	assert.Equal(t, []string{chunkNet}, rd.missingNetworks([]string{"testnet", "testnet2"}))
	assert.True(t, me.tryDialing(alice.localDeviceID, []string{chunkNet}))
	assert.Equal(t, 2, rd.socketCountOnNetwork(chunkNet))
	assert.Equal(t, 1, rd.socketCountOnNetwork(otherNet))
	assert.Equal(t, 3, rd.connectedSockets())
	assert.Equal(t, 0, len(rd.missingNetworks([]string{"testnet", "testnet2"})))
}

func TestCompoundSyncStringAndParallelPairingRace(t *testing.T) {
	t.Parallel()
	meNet1 := newTestnet()
	meNet2 := newNamedTestnet("testnet2")
	me := newBounceOnNetworks([]Network{meNet1, meNet2})
	t.Cleanup(me.Shutdown)
	assert.NoError(t, me.setProfile("Me", []byte{}, "me-device"))

	aliceNet1 := newTestnet()
	aliceNet2 := newNamedTestnet("testnet2")
	alice := newBounceOnNetworks([]Network{aliceNet1, aliceNet2})
	t.Cleanup(alice.Shutdown)
	assert.NoError(t, alice.setProfile("Alice", []byte{}, "alice-device"))

	// Wait for both networks on both engines to finish their initial NetworkOnline audits before seeding
	// contacts, so startup audits cannot race the explicit tryDialing calls below.
	onlineDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(onlineDeadline) {
		if me.isNetworkOnline("testnet") && me.isNetworkOnline("testnet2") &&
			alice.isNetworkOnline("testnet") && alice.isNetworkOnline("testnet2") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	me.devicePool.auditing.Lock()
	me.devicePool.auditing.Unlock()
	alice.devicePool.auditing.Lock()
	alice.devicePool.auditing.Unlock()

	// Compound sync string includes both online local networks in order.
	offer := alice.newAddUserString()
	endpoints, devID, secret, err := me.parseSyncString(offer)
	assert.NoError(t, err)
	assert.Equal(t, alice.localDeviceID, devID)
	assert.True(t, len(secret) > 0)
	assert.Equal(t, 2, len(endpoints))
	assert.Equal(t, syncEndpoint{Network: "testnet", Address: aliceNet1.Address()}, endpoints[0])
	assert.Equal(t, syncEndpoint{Network: "testnet2", Address: aliceNet2.Address()}, endpoints[1])

	// When one network is offline, buildSyncString omits it and keeps only online networks.
	alice.lifecycle.networkStatusMutex.Lock()
	alice.lifecycle.onlineNetworks["testnet2"] = false
	alice.lifecycle.networkStatusMutex.Unlock()
	onlineOnly := alice.buildSyncString(secret)
	onlineOnlyEndpoints, _, _, err := me.parseSyncString(onlineOnly)
	assert.NoError(t, err)
	assert.Equal(t, 1, len(onlineOnlyEndpoints))
	assert.Equal(t, "testnet", onlineOnlyEndpoints[0].Network)

	// Restore both online and verify the byte budget stops before pushing over the limit.
	alice.lifecycle.networkStatusMutex.Lock()
	alice.lifecycle.onlineNetworks["testnet2"] = true
	alice.lifecycle.networkStatusMutex.Unlock()
	fullLen := len(alice.buildSyncString(secret))
	capped := alice.buildSyncStringWithLimit(secret, fullLen-1)
	assert.True(t, len(capped) <= fullLen-1)
	cappedEndpoints, _, _, err := me.parseSyncString(capped)
	assert.NoError(t, err)
	assert.Equal(t, 1, len(cappedEndpoints))
	assert.Equal(t, "testnet", cappedEndpoints[0].Network)

	// When zero networks are online yet (e.g., encrypted device startup), fall back to all local networks up to the limit.
	alice.lifecycle.networkStatusMutex.Lock()
	alice.lifecycle.onlineNetworks["testnet"] = false
	alice.lifecycle.onlineNetworks["testnet2"] = false
	alice.lifecycle.networkStatusMutex.Unlock()
	offlineFallback := alice.buildSyncString(secret)
	offlineEndpoints, _, _, err := me.parseSyncString(offlineFallback)
	assert.NoError(t, err)
	assert.Equal(t, 2, len(offlineEndpoints))
	alice.lifecycle.networkStatusMutex.Lock()
	alice.lifecycle.onlineNetworks["testnet"] = true
	alice.lifecycle.onlineNetworks["testnet2"] = true
	alice.lifecycle.networkStatusMutex.Unlock()

	// A single-network client ignores unsupported schemes in a compound sync string cleanly.
	singleNet := newBounceUser("Single")
	t.Cleanup(singleNet.Shutdown)
	singleEndpoints, singleDevID, singleSecret, err := singleNet.parseSyncString(offer)
	assert.NoError(t, err)
	assert.Equal(t, alice.localDeviceID, singleDevID)
	assert.Equal(t, secret, singleSecret)
	assert.Equal(t, 1, len(singleEndpoints))
	assert.Equal(t, "testnet", singleEndpoints[0].Network)

	// Duplicate networks and zero-supported-network strings are rejected.
	dup := fmt.Sprintf("testnet://%s,testnet://%s:%s:%s", aliceNet1.Address(), aliceNet1.Address(), alice.localDeviceID.String(), secret)
	_, _, _, err = me.parseSyncString(dup)
	assert.Error(t, err)
	unsupported := fmt.Sprintf("unknownnet://abc:%s:%s", alice.localDeviceID.String(), secret)
	_, _, _, err = me.parseSyncString(unsupported)
	assert.Error(t, err)

	// Take Alice's primary "testnet" offline; Me's requestToAddUser races both endpoints and pairs over "testnet2".
	aliceNet1.setOffline(true)
	t.Cleanup(func() { aliceNet1.setOffline(false) })
	assert.NoError(t, me.requestToAddUser(offer))

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var u user
		if me.database.Where("id = ?", alice.currentUserID()).First(&u).Error == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	var added user
	assert.NoError(t, me.database.Where("id = ?", alice.currentUserID()).First(&added).Error)
	assert.Equal(t, 0, me.getRemoteDevice(alice.localDeviceID).socketCountOnNetwork("testnet"))
	assert.True(t, me.getRemoteDevice(alice.localDeviceID).socketCountOnNetwork("testnet2") >= 1)
}

func TestOpenValidatesNetworksAndCreatesListenersOnUpgrade(t *testing.T) {
	t.Parallel()
	dir := os.TempDir() + "/bounce-test-" + NewID().String()
	assert.NoError(t, os.MkdirAll(dir+"/blobs", 0700))
	t.Cleanup(func() { os.RemoveAll(dir) })
	plat := Platform{ConfigDirectory: dir, Secrets: &testSecretStore{}, Files: &testFileStore{}}

	net1 := newTestnet()

	// Empty networks, nil entry, and duplicate network names are rejected
	_, err := Open(nil, plat, "")
	assert.True(t, errors.Is(err, errInvalidNetworkConfig))
	_, err = Open([]Network{nil}, plat, "")
	assert.True(t, errors.Is(err, errInvalidNetworkConfig))
	_, err = Open([]Network{net1, newTestnet()}, plat, "")
	assert.True(t, errors.Is(err, errInvalidNetworkConfig))

	// Open with a single network ("testnet"), create a profile, then shut down
	eng1, err := Open([]Network{net1}, plat, "")
	assert.NoError(t, err)
	b1 := eng1.(*Bounce)
	assert.NoError(t, b1.setProfile("Me", []byte{}, "me-device"))
	profileID := b1.currentUserID()
	assert.Equal(t, 1, len(b1.deviceListeners(b1.localDeviceID)))
	b1.Shutdown()

	// Reopen the same install with a newly added preferred network ("testnet2") first in the slice:
	// b.network becomes net2, defaultNetworkPreference follows slice order ["testnet2", "testnet"],
	// and ensureLocalListeners creates the new listener + updateDevice with Author == profileID.
	net2 := newNamedTestnet("testnet2")
	eng2, err := Open([]Network{net2, reopenTestnet(t, net1)}, plat, "")
	assert.NoError(t, err)
	t.Cleanup(eng2.Shutdown)
	b2 := eng2.(*Bounce)

	assert.Equal(t, net2.Address(), b2.network.Address())
	assert.Equal(t, []string{"testnet2", "testnet"}, b2.defaultNetworkPreference())
	assert.Equal(t, 2, len(b2.deviceListeners(b2.localDeviceID)))

	var updates []updateDevice
	assert.NoError(t, b2.database.Where("target = ? AND type = ?", b2.localDeviceID, updateDeviceTypeAddListener).Find(&updates).Error)
	assert.Equal(t, 2, len(updates))
	for _, ud := range updates {
		assert.Equal(t, profileID, ud.Author, "every local addListener updateDevice must carry Author == profileID")
	}
}

func TestEncryptedDeviceIdentityAndListenersCarriedInUpdateUser(t *testing.T) {
	t.Parallel()
	alice, bob := connectUsers(t)
	host, setupKey := newEncryptedDevice(t)

	// Encrypted device has its own signing identity and a verified local listener
	assert.NotEqual(t, NilID, host.localDeviceID)
	assert.Equal(t, protocolSuite.DefaultSignatureGeneration, host.localSigGen)
	hostListeners := host.deviceListeners(host.localDeviceID)
	assert.Equal(t, 1, len(hostListeners))
	assert.Equal(t, "testnet", hostListeners[0].Network)
	assert.Equal(t, host.network.Address(), hostListeners[0].Address)

	// Bob claims the encrypted device -> Alice learns both the encryptedDevice and its listener via updateUser
	claimEncryptedDevice(t, bob, host, setupKey)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var ed encryptedDevice
		if alice.database.Where("id = ?", host.localDeviceID).First(&ed).Error == nil {
			if len(alice.deviceListeners(host.localDeviceID)) == 1 {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	var ed encryptedDevice
	assert.NoError(t, alice.database.Where("id = ?", host.localDeviceID).First(&ed).Error)
	assert.Equal(t, bob.currentUserID(), ed.UserID)
	assert.Equal(t, host.localSigGen, ed.SignatureGeneration)
	assert.Equal(t, host.localPublicSignKey, ed.PublicSigningKey)

	aliceHostListeners := alice.deviceListeners(host.localDeviceID)
	assert.Equal(t, 1, len(aliceHostListeners))
	assert.Equal(t, "testnet", aliceHostListeners[0].Network)
	assert.Equal(t, host.network.Address(), aliceHostListeners[0].Address)
}

func TestListenerAndSyncStringValidateAddressViaNetwork(t *testing.T) {
	t.Parallel()

	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	peer := newBounceUser("Peer")
	t.Cleanup(peer.Shutdown)

	validAddr := peer.network.Address()
	secret := "0123456789abcdef"

	// parseSyncString delegates address validation to Network.ValidAddress.
	goodSync := fmt.Sprintf("%s://%s:%s:%s", peer.network.Name(), validAddr, peer.localDeviceID.String(), secret)
	eps, _, _, err := me.parseSyncString(goodSync)
	assert.NoError(t, err)
	assert.Equal(t, 1, len(eps))
	assert.Equal(t, validAddr, eps[0].Address)

	for _, bad := range []string{
		validAddr + ".onion",
		strings.ToUpper(validAddr),
		"not-a-valid-address",
	} {
		badSync := fmt.Sprintf("%s://%s:%s:%s", peer.network.Name(), bad, peer.localDeviceID.String(), secret)
		_, _, _, err := me.parseSyncString(badSync)
		assert.True(t, errors.Is(err, errInvalidAddress), "expected errInvalidAddress for sync string addr %q, got %v", bad, err)

		// verifyAddListenerUpdate also rejects addresses that fail Network.ValidAddress.
		ts := peer.nowUnix()
		payloadBytes, mErr := msgpack.Marshal(addListenerPayload{
			Network:          peer.network.Name(),
			Address:          bad,
			NetworkSignature: peer.network.Sign(listenerNetworkConsentHash(peer.localDeviceID, peer.network.Name(), bad, ts)),
		})
		assert.NoError(t, mErr)
		ud := updateDevice{
			Nonce:     newNonce(),
			Target:    peer.localDeviceID,
			Type:      updateDeviceTypeAddListener,
			Data:      payloadBytes,
			Timestamp: ts,
			Signer:    peer.localDeviceID,
		}
		ud.ID = ud.generateID()
		wirePayload, mErr := msgpack.Marshal(&ud)
		assert.NoError(t, mErr)
		sig := peer.signFrame(typeUpdateDevice, wirePayload)
		blob := marshalSignedFrameBlob(sig)

		_, _, err = me.verifyAddListenerUpdate(peer.localDeviceID, peer.localSigGen, peer.localPublicSignKey, blob)
		assert.True(t, errors.Is(err, errInvalidAddress), "expected errInvalidAddress for listener addr %q, got %v", bad, err)
	}
}
