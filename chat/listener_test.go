package chat

import (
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
	me, alice, _, _ := createUsersAndGroups(t)

	// Register a second network provider ("testnet2") on both engines
	meNet2 := newNamedTestnet("testnet2")
	aliceNet2 := newNamedTestnet("testnet2")
	me.addExtraNetwork(meNet2)
	alice.addExtraNetwork(aliceNet2)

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
	meSync.addExtraNetwork(syncNet2)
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
	me, alice, _, _ := createUsersAndGroups(t)

	meNet2 := newNamedTestnet("testnet2")
	aliceNet2 := newNamedTestnet("testnet2")
	me.addExtraNetwork(meNet2)
	alice.addExtraNetwork(aliceNet2)

	// Alice generates and stores her local "testnet2" listener (without broadcasting yet via ensureLocalListeners's
	// path; we create and persist it locally then deliver her device frame with CarriedAddListeners populated).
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
	me, alice, _, _ := createUsersAndGroups(t)

	// Start a second network ("testnet2") on both Me and Alice
	meNet2 := newNamedTestnet("testnet2")
	aliceNet2 := newNamedTestnet("testnet2")
	me.addExtraNetwork(meNet2)
	alice.addExtraNetwork(aliceNet2)

	t.Cleanup(meNet2.Shutdown)
	t.Cleanup(aliceNet2.Shutdown)
	go me.acceptConnections(meNet2)
	go alice.acceptConnections(aliceNet2)

	// Publish Alice's testnet2 listener to Me
	ud, l := alice.createLocalAddListenerUpdate(aliceNet2)
	assert.NoError(t, alice.database.Create(&ud).Error)
	assert.NoError(t, alice.database.Create(&l).Error)
	br, first := me.handleUpdateDevice(alice.currentDeviceID(), ud.getPayload(), false)
	assert.True(t, br != nil && first)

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
	alice.network.(*testnet).setOffline(true)
	t.Cleanup(func() { alice.network.(*testnet).setOffline(false) })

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
	alice.network.(*testnet).setOffline(false)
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
