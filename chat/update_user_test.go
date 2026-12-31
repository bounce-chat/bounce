package chat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"net"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

func makeValidWrappedKeySet(t *testing.T, owner *Bounce, kek []byte) []byte {
	t.Helper()
	sigGen, pubSign, privSign, err := generateSigningKey()
	assert.NoError(t, err)
	kemGen, pubKEM, privKEM, err := generateKEMKey()
	assert.NoError(t, err)
	ks := keySet{
		SigningGeneration: sigGen,
		PrivateSigningKey: privSign,
		PublicSigningKey:  pubSign,
		KEMGeneration:     kemGen,
		PrivateKEMKey:     privKEM,
		PublicKEMKey:      pubKEM,
		Kek:               kek,
	}
	data, err := owner.wrapKeySetForOwnDevices(ks)
	assert.NoError(t, err)
	return data
}

func TestRemoteSyncScopedAndOversizedReplaceKeysAreRejected(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)

	// A contact must not be able to push sync-scoped updateUser types (ReplaceKeys, SetEncryptedDeviceName).
	replaceKeys := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.currentUserID(),
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeReplaceKeys,
		Data:      makeValidWrappedKeySet(t, alice, make([]byte, 32)),
	}
	replaceKeys.ID = replaceKeys.generateID()
	rkPayload, rkSig := signedFrame(t, alice, typeUpdateUser, replaceKeys)
	br, accepted := deliverSigned(me, alice.localDeviceID, rkPayload, rkSig, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	setDeviceName := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.currentUserID(),
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeSetEncryptedDeviceName,
		Data:      []byte(alice.localDeviceID.String() + ":phone"),
	}
	setDeviceName.ID = setDeviceName.generateID()
	sdnPayload, sdnSig := signedFrame(t, alice, typeUpdateUser, setDeviceName)
	br, accepted = deliverSigned(me, alice.localDeviceID, sdnPayload, sdnSig, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	var syncCount int64
	assert.NoError(t, me.database.Model(&updateUser{}).
		Where("target = ? AND type IN ?", alice.currentUserID(), []uint16{updateUserTypeReplaceKeys, updateUserTypeSetEncryptedDeviceName}).
		Count(&syncCount).Error)
	assert.Equal(t, int64(0), syncCount)

	// ReplaceKeys with a bad inner Kek must not be applied when unwrapped, and bloated Data must fail validation.
	badKekData := makeValidWrappedKeySet(t, me, make([]byte, protocolSuite.Symmetric.KeySize()+1))
	_, unwrappedOK := me.unwrapKeySet(badKekData)
	assert.False(t, unwrappedOK)

	bloatedPayload, err := msgpack.Marshal(wrappedKeySet{
		Payload: make([]byte, maximumWrappedKeySetPayloadBytes+1),
		Wraps:   []deviceKeyWrap{{DeviceID: NewID(), Generation: 1, KEMCiphertext: make([]byte, kemCiphertextSize), Ciphertext: make([]byte, 60)}},
	})
	assert.NoError(t, err)
	hugeKek := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, Target: me.currentUserID(),
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeReplaceKeys,
		Data:      bloatedPayload,
	}
	hugeKek.ID = hugeKek.generateID()
	assert.True(t, errors.Is(hugeKek.validPayload(), errInvalidKeyMaterial))
	hkPayload, hkSig := signedFrame(t, me, typeUpdateUser, hugeKek)
	br, accepted = deliverSigned(me, me.localDeviceID, hkPayload, hkSig, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	// The wire reader itself must reject an oversized updateUser header before allocating/reading it.
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	go func() {
		header := make([]byte, headerSize)
		binary.BigEndian.PutUint16(header[0:2], typeUpdateUser)
		binary.BigEndian.PutUint32(header[2:6], uint32(maximumUpdateUserFramePayload+1))
		_, _ = client.Write(header)
	}()
	_, _, _, _, err = readFrame(server, true)
	assert.True(t, errors.Is(err, errFrameTypePayloadTooLarge))
}

func TestUpdateUserHistoryIsPrunedAndStaleFramesSkipped(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)

	extra := 25
	sent := make([]ID, 0, maximumUpdateUserHistoryPerType+extra)
	for i := 0; i < maximumUpdateUserHistoryPerType+extra; i++ {
		uu := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
			Nonce: newNonce()}, Target: alice.currentUserID(),
			Timestamp: int64(1_000_000 + i),
			Type:      updateUserTypeUpdateName,
			Data:      []byte(fmt.Sprintf("Alice-%d", i)),
		}
		uu.ID = uu.generateID()
		sent = append(sent, uu.ID)
		p, s := signedFrame(t, alice, typeUpdateUser, uu)
		_, accepted := deliverSigned(me, alice.localDeviceID, p, s, true)
		assert.True(t, accepted)
	}
	me.updateUserState(alice.currentUserID())

	// Exactly maximumUpdateUserHistoryPerType rows remain, and they are the newest ones.
	var kept []updateUser
	assert.NoError(t, me.database.
		Where("target = ? AND type = ?", alice.currentUserID(), updateUserTypeUpdateName).
		Order("timestamp ASC, id ASC").
		Find(&kept).Error)
	assert.Equal(t, maximumUpdateUserHistoryPerType, len(kept))
	assert.Equal(t, sent[extra], kept[0].ID)
	assert.Equal(t, sent[len(sent)-1], kept[len(kept)-1].ID)

	var u user
	assert.NoError(t, me.database.Where("id = ?", alice.currentUserID()).First(&u).Error)
	assert.Equal(t, fmt.Sprintf("Alice-%d", maximumUpdateUserHistoryPerType+extra-1), u.Name)

	// A stale/backdated frame older than the oldest kept entry is skipped up front.
	stale := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.currentUserID(),
		Timestamp: 999_999,
		Type:      updateUserTypeUpdateName,
		Data:      []byte("OldAlice"),
	}
	stale.ID = stale.generateID()
	stalePayload, staleSig := signedFrame(t, alice, typeUpdateUser, stale)
	br, accepted := deliverSigned(me, alice.localDeviceID, stalePayload, staleSig, true)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	// Pruning a row cascades to its delivery records via AfterDelete.
	oldestKeptID := kept[0].ID
	assert.NoError(t, me.database.Create(&deliveryRecord{
		FrameID:     oldestKeptID,
		FrameType:   typeUpdateUser,
		Destination: NewID(),
	}).Error)
	newest := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.currentUserID(),
		Timestamp: int64(1_000_000 + maximumUpdateUserHistoryPerType + extra),
		Type:      updateUserTypeUpdateName,
		Data:      []byte("Alice-newest"),
	}
	newest.ID = newest.generateID()
	newestPayload, newestSig := signedFrame(t, alice, typeUpdateUser, newest)
	_, accepted = deliverSigned(me, alice.localDeviceID, newestPayload, newestSig, true)
	assert.True(t, accepted)

	var remainingDRs int64
	assert.NoError(t, me.database.Model(&deliveryRecord{}).
		Where("frame_id = ? AND frame_type = ?", oldestKeptID, typeUpdateUser).
		Count(&remainingDRs).Error)
	assert.Equal(t, int64(0), remainingDRs)

	// Another update type (UpdateImage) has its own independent 100-row budget.
	imgID := NewID()
	imgUpdate := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.currentUserID(),
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeUpdateImage,
		Data:      imgID[:],
	}
	imgUpdate.ID = imgUpdate.generateID()
	imgPayload, imgSig := signedFrame(t, alice, typeUpdateUser, imgUpdate)
	_, accepted = deliverSigned(me, alice.localDeviceID, imgPayload, imgSig, true)
	assert.True(t, accepted)
}

func TestLiveUpdateUserRateLimitSkipsCatchUp(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	me.limits.updateUserRateLimitCount.Store(5)
	me.limits.updateUserRateLimitWindow.Store(int64(2 * time.Second))

	// First 5 live updates succeed; subsequent live updates within the window are rate-limited.
	for i := 0; i < 8; i++ {
		uu := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
			Nonce: newNonce()}, Target: alice.currentUserID(),
			Timestamp: int64(2_000_000 + i),
			Type:      updateUserTypeUpdateName,
			Data:      []byte(fmt.Sprintf("Live-%d", i)),
		}
		uu.ID = uu.generateID()
		p, s := signedFrame(t, alice, typeUpdateUser, uu)
		br, accepted := deliverSigned(me, alice.localDeviceID, p, s, false)
		if i < 5 {
			assert.True(t, accepted)
			assert.True(t, br != nil)
		} else {
			assert.False(t, accepted)
			assert.True(t, br == nil)
		}
	}

	// Catch-up updates bypass the live rate limit so offline devices can process history quickly.
	for i := 0; i < 3; i++ {
		uu := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
			Nonce: newNonce()}, Target: alice.currentUserID(),
			Timestamp: int64(2_000_100 + i),
			Type:      updateUserTypeUpdateName,
			Data:      []byte(fmt.Sprintf("CatchUp-%d", i)),
		}
		uu.ID = uu.generateID()
		p, s := signedFrame(t, alice, typeUpdateUser, uu)
		br, accepted := deliverSigned(me, alice.localDeviceID, p, s, true)
		assert.True(t, accepted)
		assert.True(t, br != nil)
	}

	// Once the rate-limit window elapses, live updates are accepted again.
	me.limits.updateUserRateLimitWindow.Store(int64(10 * time.Millisecond))
	time.Sleep(25 * time.Millisecond)
	after := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.currentUserID(),
		Timestamp: 2_000_200,
		Type:      updateUserTypeUpdateName,
		Data:      []byte("Live-After"),
	}
	after.ID = after.generateID()
	afterPayload, afterSig := signedFrame(t, alice, typeUpdateUser, after)
	br, accepted := deliverSigned(me, alice.localDeviceID, afterPayload, afterSig, false)
	assert.True(t, accepted)
	assert.True(t, br != nil)
}

func TestCarriedUserCannotPoisonKEMKeyOrSquatEncryptedDevice(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)

	// Allow Alice to invite users so her invite is accepted by consensus.
	assert.NoError(t, me.promoteGroupAdmin(groupID, alice.currentUserID()))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gs, err := alice.currentGroupState(groupID)
		if err == nil && gs.isAdmin(alice.currentUserID()) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	carolUser, ok := carol.currentUser()
	assert.True(t, ok)
	carol.attachUserDeviceListeners(&carolUser)

	// Alice (malicious group inviter) crafts a carried user record for Carol with an attacker KEM public key
	// and a squatted encrypted device ID, without any signed updateUser from Carol.
	_, attackerPub, _, err := generateKEMKey()
	assert.NoError(t, err)
	squattedHost := bnc01NewOnion().id().String()

	tamperedBytes, err := msgpack.Marshal(map[string]interface{}{
		"ID":               carolUser.ID,
		"Name":             carolUser.Name,
		"Images":           carolUser.Images,
		"EncryptedDevices": squattedHost,
		"PublicKEMKey":     attackerPub,
		"Devices":          carolUser.Devices,
	})
	assert.NoError(t, err)

	waitForTheNextSecond(t, me, alice, carol)
	invite := bnc01BuildUG(alice, alice.currentUserID(), groupID, alice.nowUnix(), updateGroupTypeInviteUser, tamperedBytes)
	deliverStored(me, alice.localDeviceID, alice, invite, false)

	var storedCarol user
	assert.NoError(t, me.database.First(&storedCarol, "id = ?", carolUser.ID).Error)
	assert.Equal(t, 0, len(storedCarol.PublicKEMKey), "unsigned PublicKEMKey in a carried user record must not be stored")
	assert.Equal(t, "", storedCarol.EncryptedDevices, "unsigned EncryptedDevices in a carried user record must not be stored")

	// Control: when Carol herself adds Me via the real addUser handshake, her signed carried update populates
	// her genuine PublicKEMKey even though Me already had a user row for Carol from the group invite.
	assert.NoError(t, carol.requestToAddUser(me.newAddUserString()))
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if me.database.First(&storedCarol, "id = ?", carolUser.ID).Error == nil && len(storedCarol.PublicKEMKey) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.Equal(t, carolUser.PublicKEMKey, storedCarol.PublicKEMKey, "Carol's genuine signed KEM key must be applied once authenticated")
}

// Revoking a device emits a single ReplaceKeys updateUser whose DEK is ML-KEM-wrapped once per unrevoked
// own device and sealed into our sync mailbox. An offline legitimate sibling device pulls ReplaceKeys from
// our encrypted sync device, decapsulates its wrap, installs the new user ML-KEM/ML-DSA keys, and retains
// the prior keys in user_key_histories; the revoked device cannot unwrap it.
func TestReplaceKeysWrapsPerDeviceAndExcludesRevokedDevice(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)

	alice1 := newBounceUser("Alice")
	alice1Down := false
	t.Cleanup(func() {
		if !alice1Down {
			alice1.Shutdown()
		}
	})
	oldUser, ok := alice1.currentUser()
	assert.True(t, ok)

	alicesHost, setupKey := newEncryptedDevice(t)
	claimEncryptedDevice(t, alice1, alicesHost, setupKey)
	waitForOwnerMailboxes(t, alicesHost)

	// Pair honest sibling alice2 on a persistent install
	alice2Platform, alice2Net := newPersistentTestInstall(t)
	e2, err := Open([]Network{alice2Net}, alice2Platform, "")
	assert.NoError(t, err)
	alice2 := e2.(*Bounce)
	alice2Down := false
	t.Cleanup(func() {
		if !alice2Down {
			alice2.Shutdown()
		}
	})
	attachTestRecorder(alice2)
	assert.NoError(t, alice2.requestToSync(alice1.newSyncString()))
	awaitEventOfType(t, alice2, "SyncDeviceRequestAccepted", 3*time.Second)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a2Dev, a1KnowsA2 := alice1.getDeviceByID(alice2.localDeviceID)
		var ed encryptedDevice
		a2KnowsHost := alice2.database.Where("id = ? AND user_id = ?", alicesHost.localDeviceID, alice1.currentUserID()).First(&ed).Error == nil
		if a1KnowsA2 && validKEMPublicKey(a2Dev.KEMGeneration, a2Dev.PublicKEMKey) && a2KnowsHost && alice2.waitingForInitialSyncFrom() == NilID {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	a2Dev, ok := alice1.getDeviceByID(alice2.localDeviceID)
	assert.True(t, ok)
	assert.True(t, validKEMPublicKey(a2Dev.KEMGeneration, a2Dev.PublicKEMKey), "alice1 must hold alice2's device ML-KEM public key before revoking alice3")

	// Pair alice3 (to be revoked)
	alice3 := newBounce()
	t.Cleanup(alice3.Shutdown)
	assert.NoError(t, alice3.requestToSync(alice1.newSyncString()))
	awaitEventOfType(t, alice3, "SyncDeviceRequestAccepted", 3*time.Second)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, a1KnowsA3 := alice1.getDeviceByID(alice3.localDeviceID)
		if a1KnowsA3 && alice3.waitingForInitialSyncFrom() == NilID {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	a3Dev, ok := alice1.getDeviceByID(alice3.localDeviceID)
	assert.True(t, ok)

	// Take honest alice2 offline and disconnect alice3
	alice2Down = true
	alice2.Shutdown()
	offlineTestnet(alice2Net.Address())
	disconnectFrom(t, alice3, alice1)
	disconnectFrom(t, alice3, alicesHost)

	// Revoke alice3 -> triggers rollKeys()
	waitForTheNextSecond(t, alice1, alice2, alice3)
	assert.NoError(t, alice1.revokeDevice(a3Dev.ID))

	newUser, ok := alice1.currentUser()
	assert.True(t, ok)
	assert.NotEqual(t, oldUser.PublicKEMKey, newUser.PublicKEMKey)
	assert.NotEqual(t, oldUser.PublicSigningKey, newUser.PublicSigningKey)

	var replaceUpdate updateUser
	assert.NoError(t, alice1.database.Order("timestamp desc").First(&replaceUpdate, "target = ? AND type = ?", alice1.currentUserID(), updateUserTypeReplaceKeys).Error)

	// Revoked alice3 must NOT be able to unwrap ReplaceKeys
	_, unwrapped := alice3.unwrapKeySet(replaceUpdate.Data)
	assert.False(t, unwrapped, "revoked device must not have a wrap in ReplaceKeys")

	// Wait until ReplaceKeys is delivered to alicesHost (sealed in the historical sync mailbox)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if alice1.frameIsDeliveredTo(replaceUpdate.ID, typeUpdateUser, alicesHost.localDeviceID) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.True(t, alice1.frameIsDeliveredTo(replaceUpdate.ID, typeUpdateUser, alicesHost.localDeviceID), "ReplaceKeys must be uploaded to Alice's encrypted sync device")

	// Take alice1 offline and bring alice2 back online: alice2 can only pull ReplaceKeys from alicesHost
	alice1Down = true
	alice1.Shutdown()
	offlineTestnet(alice1.network.Address())

	alice2Reopened, err := Open([]Network{reopenTestnet(t, alice2Net)}, alice2Platform, "")
	assert.NoError(t, err)
	t.Cleanup(alice2Reopened.Shutdown)
	alice2Live := alice2Reopened.(*Bounce)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		u, exists := alice2Live.currentUser()
		if exists && string(u.PublicKEMKey) == string(newUser.PublicKEMKey) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	syncedUser, ok := alice2Live.currentUser()
	assert.True(t, ok)
	assert.Equal(t, newUser.PublicKEMKey, syncedUser.PublicKEMKey, "offline sibling device must unwrap and install the rotated ML-KEM public key")
	assert.Equal(t, newUser.PrivateKEMKey, syncedUser.PrivateKEMKey, "offline sibling device must unwrap and install the rotated ML-KEM private key")
	assert.Equal(t, newUser.PublicSigningKey, syncedUser.PublicSigningKey, "offline sibling device must unwrap and install the rotated ML-DSA public key")
	assert.Equal(t, newUser.PrivateSigningKey, syncedUser.PrivateSigningKey, "offline sibling device must unwrap and install the rotated ML-DSA private key")

	// Verify old user KEM key is preserved in alice2's user_key_histories so it can still read older sync frames
	var histCount int64
	assert.NoError(t, alice2Live.database.Model(&userKeyHistory{}).Where("private_kem_key = ?", oldUser.PrivateKEMKey).Count(&histCount).Error)
	assert.True(t, histCount >= 1, "previous user ML-KEM private key must remain in user_key_histories")
}

func TestUnsupportedKEMGenerationUpdatesAreDroppedWithoutMutation(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)

	// Record Alice's existing valid gen-1 KEM public key on Me
	var aliceBefore user
	assert.NoError(t, me.database.First(&aliceBefore, "id = ?", alice.currentUserID()).Error)
	assert.True(t, validKEMPublicKey(aliceBefore.KEMGeneration, aliceBefore.PublicKEMKey))

	// 1. ReplaceKEMPublicKey with an unknown generation (99) is dropped without storing or overwriting gen 1
	futurePubPayload, err := marshalKEMPublicKeyPayload(99, make([]byte, 2048))
	assert.NoError(t, err)
	futureUserKey := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.currentUserID(),
		Timestamp: time.Now().Unix() + 10,
		Type:      updateUserTypeReplaceKEMPublicKey,
		Data:      futurePubPayload,
	}
	futureUserKey.ID = futureUserKey.generateID()
	assert.Error(t, futureUserKey.validPayload())
	fukPayload, fukSig := signedFrame(t, alice, typeUpdateUser, futureUserKey)
	br, accepted := deliverSigned(me, alice.localDeviceID, fukPayload, fukSig, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)
	assert.Equal(t, int64(0), countWhere(t, me, &updateUser{}, "id = ?", futureUserKey.ID))

	var aliceAfter user
	assert.NoError(t, me.database.First(&aliceAfter, "id = ?", alice.currentUserID()).Error)
	assert.Equal(t, aliceBefore.KEMGeneration, aliceAfter.KEMGeneration)
	assert.Equal(t, aliceBefore.PublicKEMKey, aliceAfter.PublicKEMKey)

	// 2. Device SetPublicKey with an unknown generation (99) is dropped without storing
	futureDevKey := updateDevice{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.localDeviceID,
		Type:      updateDeviceTypeSetPublicKey,
		Data:      futurePubPayload,
		Timestamp: time.Now().Unix() + 10,
		Author:    alice.currentUserID(),
	}
	futureDevKey.ID = futureDevKey.generateID()
	assert.Error(t, futureDevKey.validPayload())
	fdkPayload, fdkSig := signedFrame(t, alice, typeUpdateDevice, futureDevKey)
	br, accepted = deliverSigned(me, alice.localDeviceID, fdkPayload, fdkSig, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)
	assert.Equal(t, int64(0), countWhere(t, me, &updateDevice{}, "id = ?", futureDevKey.ID))

	// 3. ReplaceKeys wrapping an unknown-generation user keySet for our own device (alongside an
	// unknown-generation wrap for another sibling) passes shape validation, is detected as unsupported,
	// and is dropped without storing or mutating our existing user KEM key.
	meBefore := mustCurrentUser(me)
	sigGen, pubSign, privSign, err := generateSigningKey()
	assert.NoError(t, err)
	futureKS := keySet{
		SigningGeneration: sigGen,
		PrivateSigningKey: privSign,
		PublicSigningKey:  pubSign,
		KEMGeneration:     99,
		PrivateKEMKey:     make([]byte, 128),
		PublicKEMKey:      make([]byte, 2048),
	}
	wksBytes, err := me.wrapKeySetForOwnDevices(futureKS)
	assert.NoError(t, err)
	var wks wrappedKeySet
	assert.NoError(t, unmarshalMsgpack(wksBytes, &wks))
	wks.Wraps = append(wks.Wraps, deviceKeyWrap{
		DeviceID:      NewID(),
		Generation:    99,
		KEMCiphertext: make([]byte, 2048),
		Ciphertext:    make([]byte, 80),
	})
	mixedWKSBytes, err := msgpack.Marshal(wks)
	assert.NoError(t, err)
	assert.NoError(t, validWrappedKeySet(mixedWKSBytes), "wrappedKeySet must tolerate unknown-generation sibling wraps")
	assert.True(t, me.wrappedKeySetHasUnsupportedGeneration(mixedWKSBytes))

	futureReplace := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, Target: me.currentUserID(),
		Timestamp: time.Now().Unix() + 10,
		Type:      updateUserTypeReplaceKeys,
		Data:      mixedWKSBytes,
	}
	futureReplace.ID = futureReplace.generateID()
	frPayload, frSig := signedFrame(t, me, typeUpdateUser, futureReplace)
	br, accepted = deliverSigned(me, me.localDeviceID, frPayload, frSig, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)
	assert.Equal(t, int64(0), countWhere(t, me, &updateUser{}, "id = ?", futureReplace.ID))

	meAfter := mustCurrentUser(me)
	assert.Equal(t, meBefore.KEMGeneration, meAfter.KEMGeneration)
	assert.Equal(t, meBefore.PublicKEMKey, meAfter.PublicKEMKey)
	assert.Equal(t, meBefore.PrivateKEMKey, meAfter.PrivateKEMKey)

	// 4. ReplaceKeys carrying an unsupported SigningGeneration (99) is also dropped without mutating our keys.
	futureSignKS := keySet{
		SigningGeneration: 99,
		PrivateSigningKey: make([]byte, 64),
		PublicSigningKey:  make([]byte, 2048),
		KEMGeneration:     meBefore.KEMGeneration,
		PrivateKEMKey:     meBefore.PrivateKEMKey,
		PublicKEMKey:      meBefore.PublicKEMKey,
	}
	futureSignWKSBytes, err := me.wrapKeySetForOwnDevices(futureSignKS)
	assert.NoError(t, err)
	assert.NoError(t, validWrappedKeySet(futureSignWKSBytes))
	assert.True(t, me.wrappedKeySetHasUnsupportedGeneration(futureSignWKSBytes))

	futureSignReplace := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, Target: me.currentUserID(),
		Timestamp: time.Now().Unix() + 20,
		Type:      updateUserTypeReplaceKeys,
		Data:      futureSignWKSBytes,
	}
	futureSignReplace.ID = futureSignReplace.generateID()
	fsrPayload, fsrSig := signedFrame(t, me, typeUpdateUser, futureSignReplace)
	br, accepted = deliverSigned(me, me.localDeviceID, fsrPayload, fsrSig, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)
	assert.Equal(t, int64(0), countWhere(t, me, &updateUser{}, "id = ?", futureSignReplace.ID))

	meAfterSign := mustCurrentUser(me)
	assert.Equal(t, meBefore.SigningGeneration, meAfterSign.SigningGeneration)
	assert.Equal(t, meBefore.PublicSigningKey, meAfterSign.PublicSigningKey)
	assert.Equal(t, meBefore.PrivateSigningKey, meAfterSign.PrivateSigningKey)

	// 5. ReplaceKeys whose wrap for our own device uses an unknown KEM generation (99)
	// is detected as unsupported and dropped without storing or mutating our keys.
	unknownOwnWrapWKS, err := msgpack.Marshal(wrappedKeySet{
		Wraps: []deviceKeyWrap{
			{
				DeviceID:      me.localDeviceID,
				Generation:    99,
				KEMCiphertext: make([]byte, 2048),
				Ciphertext:    make([]byte, 80),
			},
		},
		Payload: make([]byte, 128),
	})
	assert.NoError(t, err)
	assert.NoError(t, validWrappedKeySet(unknownOwnWrapWKS))
	assert.True(t, me.wrappedKeySetHasUnsupportedGeneration(unknownOwnWrapWKS))

	unknownOwnWrapReplace := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, Target: me.currentUserID(),
		Timestamp: time.Now().Unix() + 30,
		Type:      updateUserTypeReplaceKeys,
		Data:      unknownOwnWrapWKS,
	}
	unknownOwnWrapReplace.ID = unknownOwnWrapReplace.generateID()
	uowPayload, uowSig := signedFrame(t, me, typeUpdateUser, unknownOwnWrapReplace)
	br, accepted = deliverSigned(me, me.localDeviceID, uowPayload, uowSig, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)
	assert.Equal(t, int64(0), countWhere(t, me, &updateUser{}, "id = ?", unknownOwnWrapReplace.ID))

	meAfterOwnWrap := mustCurrentUser(me)
	assert.Equal(t, meBefore.KEMGeneration, meAfterOwnWrap.KEMGeneration)
	assert.Equal(t, meBefore.PublicKEMKey, meAfterOwnWrap.PublicKEMKey)
	assert.Equal(t, meBefore.PrivateKEMKey, meAfterOwnWrap.PrivateKEMKey)
}

func TestUserKEMOnlyRollPreservesSigningKeyAndRotatesDMs(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)

	alicePlatform, aliceNet := newPersistentTestInstall(t)
	eAlice, err := Open([]Network{aliceNet}, alicePlatform, "")
	assert.NoError(t, err)
	alice := eAlice.(*Bounce)
	aliceOpen := true
	t.Cleanup(func() {
		if aliceOpen {
			alice.Shutdown()
		}
	})
	assert.NoError(t, alice.setProfile("Alice", []byte{}, "Desktop"))

	bob := newBounceUser("Bob")
	t.Cleanup(bob.Shutdown)
	introduce(t, alice, bob)

	// Confirm an initial DM key exists between Alice and Bob
	dmBefore, ok := alice.currentDMKey(bob.currentUserID())
	assert.True(t, ok, "Alice and Bob should hold an initial DM key after introduce")
	beforeUser := mustCurrentUser(alice)

	// Close Alice, mark her persisted profile as having an older KEMGeneration (0), and reopen:
	// Open's startup ensureUserKEMGenerationCurrent must automatically roll her user KEM key,
	// keep her management signing key intact, preserve the prior KEM key in history, and rotate DM keys.
	alice.Shutdown()
	aliceOpen = false

	// Reopen once to downgrade Alice to a real Gen-1 ML-KEM-1024 key in DB & history,
	// then close and reopen so Open's startup ensureUserKEMGenerationCurrent upgrades Gen 1 -> Gen 2.
	gen1Pub, gen1Priv, err := generateKEMKeyForGeneration(1)
	assert.NoError(t, err)
	eAliceEdit, err := Open([]Network{reopenTestnet(t, aliceNet)}, alicePlatform, "")
	assert.NoError(t, err)
	aliceEdit := eAliceEdit.(*Bounce)
	assert.NoError(t, aliceEdit.database.Table("users").Where("id = ?", beforeUser.ID).Updates(map[string]interface{}{
		"kem_generation":  uint32(1),
		"public_kem_key":  gen1Pub,
		"private_kem_key": gen1Priv,
	}).Error)
	aliceEdit.storeUserKeyHistory(keySet{
		SigningGeneration: beforeUser.SigningGeneration,
		PublicSigningKey:  beforeUser.PublicSigningKey,
		PrivateSigningKey: beforeUser.PrivateSigningKey,
		KEMGeneration:     1,
		PublicKEMKey:      gen1Pub,
		PrivateKEMKey:     gen1Priv,
	})
	beforeUser.KEMGeneration = 1
	beforeUser.PublicKEMKey = gen1Pub
	beforeUser.PrivateKEMKey = gen1Priv
	aliceEdit.Shutdown()

	waitForTheNextSecond(t, bob)
	eAliceReopened, err := Open([]Network{reopenTestnet(t, aliceNet)}, alicePlatform, "")
	assert.NoError(t, err)
	aliceReopened := eAliceReopened.(*Bounce)
	t.Cleanup(aliceReopened.Shutdown)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		u, exists := aliceReopened.currentUser()
		dmAfter, hasDM := aliceReopened.currentDMKey(bob.currentUserID())
		if exists && u.KEMGeneration == 2 &&
			string(u.PublicKEMKey) != string(beforeUser.PublicKEMKey) &&
			hasDM && dmAfter.Epoch != dmBefore.Epoch {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	afterUser := mustCurrentUser(aliceReopened)
	assert.Equal(t, uint32(2), afterUser.KEMGeneration)
	assert.NotEqual(t, beforeUser.PublicKEMKey, afterUser.PublicKEMKey, "user KEM public key must rotate on startup upgrade")
	assert.NotEqual(t, beforeUser.PrivateKEMKey, afterUser.PrivateKEMKey, "user KEM private key must rotate on startup upgrade")
	assert.Equal(t, beforeUser.SigningGeneration, afterUser.SigningGeneration, "management signing generation must be preserved")
	assert.Equal(t, beforeUser.PublicSigningKey, afterUser.PublicSigningKey, "management signing public key must be preserved")
	assert.Equal(t, beforeUser.PrivateSigningKey, afterUser.PrivateSigningKey, "management signing private key must be preserved")

	// Prior user KEM key must remain in encryptionKeyHistory so older wraps still open
	kemHist := aliceReopened.encryptionKeyHistory()
	_, hasOldKEM := kemHist[hashString(protocolSuite.Hash.Sum(beforeUser.PublicKEMKey))]
	_, hasNewKEM := kemHist[hashString(protocolSuite.Hash.Sum(afterUser.PublicKEMKey))]
	assert.True(t, hasOldKEM, "prior user KEM key must remain in encryptionKeyHistory")
	assert.True(t, hasNewKEM, "new user KEM key must be present in encryptionKeyHistory")

	// DM key with Bob must have rotated and Bob must receive & unwrap it
	dmAfter, ok := aliceReopened.currentDMKey(bob.currentUserID())
	assert.True(t, ok)
	assert.NotEqual(t, dmBefore.Epoch, dmAfter.Epoch, "DM key must rotate after user KEM upgrade")

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		bobDM, bobHasDM := bob.currentDMKey(beforeUser.ID)
		if bobHasDM && bobDM.Epoch == dmAfter.Epoch {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	bobDM, ok := bob.currentDMKey(beforeUser.ID)
	assert.True(t, ok)
	assert.Equal(t, dmAfter.Epoch, bobDM.Epoch, "Bob must receive and unwrap the rotated DM key")
	assert.Equal(t, dmAfter.Key, bobDM.Key)

	// A peer that still holds Alice's prior KEM public key can wrap both a DM secret and a group key
	// to the old key and Alice must still unwrap them via user_key_histories.
	bobUser := mustCurrentUser(bob)
	threadID := xor(beforeUser.ID, bobUser.ID)
	legacyDMSecret, legacyDMPayload, err := createDMSecretPayload(threadID, beforeUser, bobUser)
	assert.NoError(t, err)
	unwrappedDM, ok := aliceReopened.unwrapDMSecret(legacyDMPayload, threadID)
	assert.True(t, ok, "Alice must unwrap a DM secret wrapped to her prior user KEM key")
	assert.Equal(t, legacyDMSecret, unwrappedDM)

	legacyGroupSecret, _ := newGroupKeySecret()
	groupID := NewID()
	legacyGroupWraps, err := wrapGroupKeyMaterial(legacyGroupSecret, groupKeyDomainSecret, groupID, []user{beforeUser, bobUser})
	assert.NoError(t, err)
	unwrappedGroup, ok := aliceReopened.unwrapGroupKeyMaterial(legacyGroupWraps, groupKeyDomainSecret, groupID, afterUser.ID, afterUser.KEMGeneration, afterUser.PrivateKEMKey)
	assert.True(t, ok, "Alice must unwrap a group key wrapped to her prior user KEM key")
	assert.Equal(t, legacyGroupSecret, unwrappedGroup)
}
