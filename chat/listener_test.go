package chat

import (
	"errors"
	"os"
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
	alice.devicePool.lastDial[me.localDeviceID] = time.Now().Add(time.Hour)
	alice.devicePool.lastDialMutex.Unlock()

	clearDialCooldown := func() {
		me.devicePool.lastDialMutex.Lock()
		delete(me.devicePool.lastDial, alice.localDeviceID)
		delete(me.devicePool.lastFailedDial, alice.localDeviceID)
		me.devicePool.lastDialMutex.Unlock()
	}

	// 1. Primary "testnet" is offline on Alice -> tryDialing([]string{"testnet", "testnet2"}) fails over to "testnet2"
	aliceNet1.setOffline(true)
	t.Cleanup(func() { aliceNet1.setOffline(false) })
	// Close any in-flight handshakes and wait until both sides have 0 sockets so no stale "testnet" socket lingers.
	me.devicePool.closePendingHandshakes()
	alice.devicePool.closePendingHandshakes()
	sever(t, me, alice)

	clearDialCooldown()
	assert.True(t, me.tryDialing(alice.localDeviceID, []string{"testnet", "testnet2"}))
	rd := me.getRemoteDevice(alice.localDeviceID)
	rd.Lock()
	assert.True(t, len(rd.sockets) > 0)
	chosenNet := rd.sockets[0].underlying.underlyingNet
	chosenAddr := rd.sockets[0].underlying.underlyingAddr
	rd.Unlock()
	assert.Equal(t, "testnet2", chosenNet)
	assert.Equal(t, aliceNet2.Address(), chosenAddr)

	// 2. With both networks online, preference ["testnet2", "testnet"] dials "testnet2" first
	aliceNet1.setOffline(false)
	me.devicePool.closePendingHandshakes()
	alice.devicePool.closePendingHandshakes()
	sever(t, me, alice)

	clearDialCooldown()
	assert.True(t, me.tryDialing(alice.localDeviceID, []string{"testnet2", "testnet"}))
	rd.Lock()
	assert.True(t, len(rd.sockets) > 0)
	assert.Equal(t, "testnet2", rd.sockets[0].underlying.underlyingNet)
	rd.Unlock()

	// 3. Preference ["testnet", "testnet2"] dials "testnet" first when both are online
	me.devicePool.closePendingHandshakes()
	alice.devicePool.closePendingHandshakes()
	sever(t, me, alice)

	clearDialCooldown()
	assert.True(t, me.tryDialing(alice.localDeviceID, []string{"testnet", "testnet2"}))
	rd.Lock()
	assert.True(t, len(rd.sockets) > 0)
	assert.Equal(t, "testnet", rd.sockets[0].underlying.underlyingNet)
	rd.Unlock()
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

func TestParseAddListenerPayloadValidatesI2PAddress(t *testing.T) {
	t.Parallel()

	validB32 := "abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrst"
	rawValid, err := msgpack.Marshal(addListenerPayload{
		Network:          "i2p",
		Address:          validB32,
		NetworkSignature: []byte{1, 2, 3},
	})
	assert.NoError(t, err)
	parsed, err := parseAddListenerPayload(rawValid)
	assert.NoError(t, err)
	assert.Equal(t, "i2p", parsed.Network)
	assert.Equal(t, validB32, parsed.Address)

	for _, bad := range []string{
		validB32 + ".b32.i2p",
		validB32[:51],
		validB32 + "a",
		"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOPQRST",
		"0189efghijklmnopqrstuvwxyz234567abcdefghijklmnopqrst",
	} {
		rawBad, err := msgpack.Marshal(addListenerPayload{
			Network:          "i2p",
			Address:          bad,
			NetworkSignature: []byte{1, 2, 3},
		})
		assert.NoError(t, err)
		_, err = parseAddListenerPayload(rawBad)
		assert.True(t, errors.Is(err, errInvalidAddress), "expected errInvalidAddress for %q, got %v", bad, err)
	}
}
