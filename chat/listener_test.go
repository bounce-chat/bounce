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
) []byte {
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
		Nonce:     newNonce(),
		Target:    deviceID,
		Type:      updateDeviceTypeAddListener,
		Data:      payloadBytes,
		Timestamp: timestamp,
	}
	ud.Signer = deviceID
	ud.ID = ud.generateID()
	orig, err := msgpack.Marshal(&ud)
	assert.NoError(t, err)

	sig, err := signWithDeviceKey(sigGen, privKey, signedContainerHash(typeUpdateDevice, orig), deviceSignedContainerContext)
	assert.NoError(t, err)
	scBytes, err := msgpack.Marshal(signedContainer{
		Payload:   orig,
		Signature: sig,
		Signer:    deviceID,
	})
	assert.NoError(t, err)
	return scBytes
}

func TestListenerConsentValidationRejectsTamperedFields(t *testing.T) {
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)

	peerNet := newTestnet()
	now := time.Now().Unix()

	// Valid baseline
	validRaw := buildSignedAddListenerFrame(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, nil)
	_, l, err := me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, validRaw)
	assert.NoError(t, err)
	assert.Equal(t, peerNet.Name(), l.Network)
	assert.Equal(t, peerNet.Address(), l.Address)
	assert.Equal(t, peerNet.deviceID, l.DeviceID)

	// 1. Tampered network signature
	badConsent := append([]byte(nil), peerNet.Sign(listenerNetworkConsentHash(peerNet.deviceID, peerNet.Name(), peerNet.Address(), now))...)
	badConsent[0] ^= 0xff
	raw := buildSignedAddListenerFrame(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, badConsent)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 2. Network consent signed for a different device ID
	wrongDevConsent := peerNet.Sign(listenerNetworkConsentHash(NewID(), peerNet.Name(), peerNet.Address(), now))
	raw = buildSignedAddListenerFrame(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, wrongDevConsent)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 3. Network consent signed for a different timestamp
	wrongTSConsent := peerNet.Sign(listenerNetworkConsentHash(peerNet.deviceID, peerNet.Name(), peerNet.Address(), now-10))
	raw = buildSignedAddListenerFrame(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, wrongTSConsent)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 4. Network consent signed by a different network key than the claimed address
	otherNet := newTestnet()
	otherKeyConsent := otherNet.Sign(listenerNetworkConsentHash(peerNet.deviceID, peerNet.Name(), peerNet.Address(), now))
	raw = buildSignedAddListenerFrame(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, peerNet.Name(), peerNet.Address(), now, otherKeyConsent)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 5. Unsupported network name
	raw = buildSignedAddListenerFrame(t, peerNet.deviceID, peerNet.sigGen, peerNet.privSignKey, peerNet, "unknown-net", peerNet.Address(), now, nil)
	_, _, err = me.verifyAddListenerUpdate(peerNet.deviceID, peerNet.sigGen, peerNet.pubSignKey, raw)
	assert.Error(t, err)

	// 6. Wrong device signing key wrapping the updateDevice container
	_, _, err = me.verifyAddListenerUpdate(otherNet.deviceID, otherNet.sigGen, otherNet.pubSignKey, validRaw)
	assert.Error(t, err)
}

func TestDeviceAdmissionAndPersistenceRequireValidListener(t *testing.T) {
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
	_, accepted := me.handleDevice(alice.currentDeviceID(), noListenerDev.getPayload(), false)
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
	// Open Me with both "testnet" and "testnet2" configured (listening on both, preferring "testnet"),
	// and Alice initially on "testnet" only so we can test appending "testnet2" dynamically.
	meNet1 := newTestnet()
	meNet2 := newNamedTestnet("testnet2")
	me := newBounceOnNetworks([]Network{meNet1, meNet2}, []string{"testnet"})
	t.Cleanup(me.Shutdown)
	assert.NoError(t, me.setProfile("Me", []byte{}, "me-device"))

	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	introduce(t, me, alice)

	aliceNet2 := newNamedTestnet("testnet2")

	now := time.Now().Unix()
	origListeners := me.deviceListeners(alice.currentDeviceID())
	assert.Equal(t, 1, len(origListeners))
	assert.Equal(t, "testnet", origListeners[0].Network)

	// 1. Attempting to replace Alice's existing "testnet" listener with a new address on "testnet" must be rejected
	altTestnet := newTestnet()
	replaceRaw := buildSignedAddListenerFrame(
		t,
		alice.currentDeviceID(),
		alice.localSigGen,
		alice.localPrivateSignKey,
		altTestnet,
		"testnet",
		altTestnet.Address(),
		now+1,
		nil,
	)
	br, first := me.handleUpdateDevice(alice.currentDeviceID(), replaceRaw, false)
	assert.True(t, br == nil)
	assert.False(t, first)
	afterReplace := me.deviceListeners(alice.currentDeviceID())
	assert.Equal(t, 1, len(afterReplace))
	assert.Equal(t, origListeners[0].Address, afterReplace[0].Address)

	// 2. Appending a listener on a new network ("testnet2") succeeds for Alice
	addNet2Raw := buildSignedAddListenerFrame(
		t,
		alice.currentDeviceID(),
		alice.localSigGen,
		alice.localPrivateSignKey,
		aliceNet2,
		"testnet2",
		aliceNet2.Address(),
		now+2,
		nil,
	)
	br, first = me.handleUpdateDevice(alice.currentDeviceID(), addNet2Raw, false)
	assert.True(t, br != nil)
	assert.True(t, first)

	afterAdd := me.deviceListeners(alice.currentDeviceID())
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

	syncNet2 := newNamedTestnet("testnet2")
	recorderFor(me).reset()
	syncAddNet2Raw := buildSignedAddListenerFrame(
		t,
		meSync.currentDeviceID(),
		meSync.localSigGen,
		meSync.localPrivateSignKey,
		syncNet2,
		"testnet2",
		syncNet2.Address(),
		now+3,
		nil,
	)
	br, first = me.handleUpdateDevice(meSync.currentDeviceID(), syncAddNet2Raw, false)
	assert.True(t, br != nil && first)
	ev := awaitEventOfType(t, me, "DeviceListenerAdded", 2*time.Second).(DeviceListenerAdded)
	assert.Equal(t, meSync.currentDeviceID(), ev.DeviceID)
	assert.Equal(t, "testnet2", ev.Listener.Network)
	assert.Equal(t, syncNet2.Address(), ev.Listener.Address)

	// 4. Attempting to add a second "testnet2" listener for Alice is also rejected (unique per network)
	altNet2 := newNamedTestnet("testnet2")
	dupNet2Raw := buildSignedAddListenerFrame(
		t,
		alice.currentDeviceID(),
		alice.localSigGen,
		alice.localPrivateSignKey,
		altNet2,
		"testnet2",
		altNet2.Address(),
		now+3,
		nil,
	)
	br, first = me.handleUpdateDevice(alice.currentDeviceID(), dupNet2Raw, false)
	assert.True(t, br == nil)
	assert.False(t, first)
	assert.Equal(t, 2, len(me.deviceListeners(alice.currentDeviceID())))
}

func TestCarriedListenersPropagateToExistingKnownDevice(t *testing.T) {
	meNet1 := newTestnet()
	meNet2 := newNamedTestnet("testnet2")
	me := newBounceOnNetworks([]Network{meNet1, meNet2}, []string{"testnet", "testnet2"})
	t.Cleanup(me.Shutdown)
	assert.NoError(t, me.setProfile("Me", []byte{}, "me-device"))

	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	introduce(t, me, alice)

	// Alice generates a new "testnet2" addListener update and includes it in CarriedAddListeners on her device frame.
	aliceNet2 := newNamedTestnet("testnet2")
	ud, l := alice.createLocalAddListenerUpdate(aliceNet2)
	assert.NoError(t, alice.database.Create(&ud).Error)
	assert.NoError(t, alice.database.Create(&l).Error)

	aliceDev, ok := alice.getDeviceByID(alice.currentDeviceID())
	assert.True(t, ok)
	alice.attachDeviceListeners(&aliceDev)
	assert.Equal(t, 2, len(aliceDev.CarriedAddListeners))

	// Deliver Alice's device frame (for an already-known device) to Me -> Me must learn "testnet2"
	me.handleDevice(alice.currentDeviceID(), aliceDev.getPayload(), false)

	gotListeners := me.deviceListeners(alice.currentDeviceID())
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
	meNet1 := newTestnet()
	meNet2 := newNamedTestnet("testnet2")
	me := newBounceOnNetworks([]Network{meNet1, meNet2}, []string{"testnet", "testnet2"})
	t.Cleanup(me.Shutdown)
	assert.NoError(t, me.setProfile("Me", []byte{}, "me-device"))

	aliceNet1 := newTestnet()
	aliceNet2 := newNamedTestnet("testnet2")
	alice := newBounceOnNetworks([]Network{aliceNet1, aliceNet2}, []string{"testnet", "testnet2"})
	t.Cleanup(alice.Shutdown)
	assert.NoError(t, alice.setProfile("Alice", []byte{}, "alice-device"))

	introduce(t, me, alice)
	assert.Equal(t, 2, len(me.deviceListeners(alice.currentDeviceID())))

	clearDialCooldown := func() {
		me.devicePool.lastDialMutex.Lock()
		delete(me.devicePool.lastDial, alice.currentDeviceID())
		delete(me.devicePool.lastFailedDial, alice.currentDeviceID())
		me.devicePool.lastDialMutex.Unlock()
	}

	// Disconnect existing connections between Me and Alice
	disconnectFrom(t, me, alice)
	disconnectFrom(t, alice, me)

	// 1. Primary "testnet" is offline on Alice -> tryDialing([]string{"testnet", "testnet2"}) fails over to "testnet2"
	aliceNet1.setOffline(true)
	t.Cleanup(func() { aliceNet1.setOffline(false) })

	clearDialCooldown()
	assert.True(t, me.tryDialing(alice.currentDeviceID(), []string{"testnet", "testnet2"}))
	rd := me.getRemoteDevice(alice.currentDeviceID())
	rd.Lock()
	assert.True(t, len(rd.sockets) > 0)
	chosenNet := rd.sockets[0].underlying.underlyingNet
	chosenAddr := rd.sockets[0].underlying.underlyingAddr
	rd.Unlock()
	assert.Equal(t, "testnet2", chosenNet)
	assert.Equal(t, aliceNet2.Address(), chosenAddr)

	// 2. With both networks online, preference ["testnet2", "testnet"] dials "testnet2" first
	aliceNet1.setOffline(false)
	disconnectFrom(t, me, alice)
	disconnectFrom(t, alice, me)

	clearDialCooldown()
	assert.True(t, me.tryDialing(alice.currentDeviceID(), []string{"testnet2", "testnet"}))
	rd.Lock()
	assert.True(t, len(rd.sockets) > 0)
	assert.Equal(t, "testnet2", rd.sockets[0].underlying.underlyingNet)
	rd.Unlock()

	// 3. Preference ["testnet", "testnet2"] dials "testnet" first when both are online
	disconnectFrom(t, me, alice)
	disconnectFrom(t, alice, me)

	clearDialCooldown()
	assert.True(t, me.tryDialing(alice.currentDeviceID(), []string{"testnet", "testnet2"}))
	rd.Lock()
	assert.True(t, len(rd.sockets) > 0)
	assert.Equal(t, "testnet", rd.sockets[0].underlying.underlyingNet)
	rd.Unlock()
}

func TestOpenValidatesNetworksAndSupportsListenOnlyNetworks(t *testing.T) {
	dir := os.TempDir() + "/bounce-test-" + NewID().String()
	assert.NoError(t, os.MkdirAll(dir+"/blobs", 0700))
	t.Cleanup(func() { os.RemoveAll(dir) })
	plat := Platform{ConfigDirectory: dir, Secrets: &testSecretStore{}, Files: &testFileStore{}}

	net1 := newTestnet()
	net2 := newNamedTestnet("testnet2")

	// Empty networks or empty preference rejected
	_, err := Open(nil, []string{"testnet"}, plat, "")
	assert.True(t, errors.Is(err, errInvalidNetworkConfig))
	_, err = Open([]Network{net1}, nil, plat, "")
	assert.True(t, errors.Is(err, errInvalidNetworkConfig))

	// Preferred network not present in networks rejected
	_, err = Open([]Network{net1}, []string{"testnet", "missing"}, plat, "")
	assert.True(t, errors.Is(err, errInvalidNetworkConfig))

	// Duplicate network or duplicate preference rejected
	_, err = Open([]Network{net1, newTestnet()}, []string{"testnet"}, plat, "")
	assert.True(t, errors.Is(err, errInvalidNetworkConfig))
	_, err = Open([]Network{net1}, []string{"testnet", "testnet"}, plat, "")
	assert.True(t, errors.Is(err, errInvalidNetworkConfig))

	// Listen-only network: "testnet2" is in networks but omitted from networkPreference.
	// Me prefers "testnet" (b.network == net1), publishes listeners for both, accepts on "testnet2",
	// and never dials "testnet2" under default preferences.
	me := newBounceOnNetworks([]Network{net1, net2}, []string{"testnet"})
	t.Cleanup(me.Shutdown)
	assert.NoError(t, me.setProfile("Me", []byte{}, "me-device"))
	assert.Equal(t, net1.Address(), me.network.Address())
	assert.Equal(t, []string{"testnet"}, me.defaultNetworkPreference())
	assert.Equal(t, 2, len(me.deviceListeners(me.currentDeviceID())))

	// Alice has both networks preferred and introduces with Me
	aliceNet1 := newTestnet()
	aliceNet2 := newNamedTestnet("testnet2")
	alice := newBounceOnNetworks([]Network{aliceNet1, aliceNet2}, []string{"testnet", "testnet2"})
	t.Cleanup(alice.Shutdown)
	assert.NoError(t, alice.setProfile("Alice", []byte{}, "alice-device"))
	introduce(t, me, alice)

	disconnectFrom(t, me, alice)
	disconnectFrom(t, alice, me)

	// Take Alice's "testnet" offline: Me's default preference ["testnet"] must NOT dial "testnet2"
	aliceNet1.setOffline(true)
	t.Cleanup(func() { aliceNet1.setOffline(false) })
	me.devicePool.lastDialMutex.Lock()
	delete(me.devicePool.lastDial, alice.currentDeviceID())
	delete(me.devicePool.lastFailedDial, alice.currentDeviceID())
	me.devicePool.lastDialMutex.Unlock()
	assert.False(t, me.tryDialing(alice.currentDeviceID(), nil))

	// Meanwhile, Me IS listening on "testnet2", so Alice CAN dial Me over "testnet2" even with Me's "testnet" offline
	net1.setOffline(true)
	t.Cleanup(func() { net1.setOffline(false) })
	alice.devicePool.lastDialMutex.Lock()
	delete(alice.devicePool.lastDial, me.currentDeviceID())
	delete(alice.devicePool.lastFailedDial, me.currentDeviceID())
	alice.devicePool.lastDialMutex.Unlock()
	assert.True(t, alice.tryDialing(me.currentDeviceID(), nil))
	rd := alice.getRemoteDevice(me.currentDeviceID())
	rd.Lock()
	assert.True(t, len(rd.sockets) > 0)
	assert.Equal(t, "testnet2", rd.sockets[0].underlying.underlyingNet)
	rd.Unlock()
}

func TestEncryptedDeviceIdentityAndListenersCarriedInUpdateUser(t *testing.T) {
	alice, bob := connectUsers(t)
	host, setupKey := newEncryptedDevice(t)

	// Encrypted device has its own ML-DSA-87 identity and a verified local listener
	assert.NotEqual(t, NilID, host.currentDeviceID())
	assert.Equal(t, uint32(signatureGenerationMLDSA87), host.localSigGen)
	hostListeners := host.deviceListeners(host.currentDeviceID())
	assert.Equal(t, 1, len(hostListeners))
	assert.Equal(t, "testnet", hostListeners[0].Network)
	assert.Equal(t, host.network.Address(), hostListeners[0].Address)

	// Bob claims the encrypted device -> Alice learns both the encryptedDeviceRecord and its listener via updateUser
	claimEncryptedDevice(t, bob, host, setupKey)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var rec encryptedDeviceRecord
		if alice.database.Where("id = ?", host.currentDeviceID()).First(&rec).Error == nil {
			if len(alice.deviceListeners(host.currentDeviceID())) == 1 {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	var rec encryptedDeviceRecord
	assert.NoError(t, alice.database.Where("id = ?", host.currentDeviceID()).First(&rec).Error)
	assert.Equal(t, bob.currentUserID(), rec.UserID)
	assert.Equal(t, host.localSigGen, rec.SignatureGeneration)
	assert.Equal(t, host.localPublicSignKey, rec.PublicSigningKey)

	aliceHostListeners := alice.deviceListeners(host.currentDeviceID())
	assert.Equal(t, 1, len(aliceHostListeners))
	assert.Equal(t, "testnet", aliceHostListeners[0].Network)
	assert.Equal(t, host.network.Address(), aliceHostListeners[0].Address)
}
