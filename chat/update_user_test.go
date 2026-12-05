package chat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

func makeValidWrappedKeySet(t *testing.T, owner *Bounce, kek []byte) []byte {
	t.Helper()
	pubSign, privSign, err := generateSigningKey()
	assert.NoError(t, err)
	pubKEM, privKEM, err := generateKEMKey()
	assert.NoError(t, err)
	ks := keySet{
		PrivateSigningKey: privSign,
		PublicSigningKey:  pubSign,
		PrivateKEMKey:     privKEM,
		PublicKEMKey:      pubKEM,
		Kek:               kek,
	}
	data, err := owner.wrapKeySetForOwnDevices(ks)
	assert.NoError(t, err)
	return data
}

func TestRemoteSyncScopedAndOversizedReplaceKeysAreRejected(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)

	// A contact must not be able to push sync-scoped updateUser types (ReplaceKeys, SetEncryptedDeviceName).
	replaceKeys := updateUser{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      alice.currentUserID(),
		Timestamp:   time.Now().Unix(),
		Type:        updateUserTypeReplaceKeys,
		Data:        makeValidWrappedKeySet(t, alice, make([]byte, 32)),
	}
	replaceKeys.ID = replaceKeys.generateID()
	br, accepted := me.handleUpdateUser(alice.network.Address(), signedFrame(t, alice, typeUpdateUser, replaceKeys), false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	setDeviceName := updateUser{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      alice.currentUserID(),
		Timestamp:   time.Now().Unix(),
		Type:        updateUserTypeSetEncryptedDeviceName,
		Data:        []byte(alice.network.Address() + ":phone"),
	}
	setDeviceName.ID = setDeviceName.generateID()
	br, accepted = me.handleUpdateUser(alice.network.Address(), signedFrame(t, alice, typeUpdateUser, setDeviceName), false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	var syncCount int64
	assert.NoError(t, me.database.Model(&updateUser{}).
		Where("target = ? AND type IN ?", alice.currentUserID(), []uint16{updateUserTypeReplaceKeys, updateUserTypeSetEncryptedDeviceName}).
		Count(&syncCount).Error)
	assert.Equal(t, int64(0), syncCount)

	// ReplaceKeys with a bad inner Kek must not be applied when unwrapped, and bloated Data must fail validation.
	badKekData := makeValidWrappedKeySet(t, me, make([]byte, 64))
	_, unwrappedOK := me.unwrapKeySet(badKekData)
	assert.False(t, unwrappedOK)

	bloatedPayload, err := msgpack.Marshal(wrappedKeySet{
		Payload: make([]byte, 32*1024),
		Wraps:   []deviceKeyWrap{{DeviceID: NewID(), KEMCiphertext: make([]byte, kemCiphertextSize), Ciphertext: make([]byte, 60)}},
	})
	assert.NoError(t, err)
	hugeKek := updateUser{
		SignedFrame: SignedFrame{Signer: me.network.Address()},
		Nonce:       newNonce(),
		Target:      me.currentUserID(),
		Timestamp:   time.Now().Unix(),
		Type:        updateUserTypeReplaceKeys,
		Data:        bloatedPayload,
	}
	hugeKek.ID = hugeKek.generateID()
	assert.True(t, errors.Is(hugeKek.validPayload(), errInvalidKeyMaterial))
	br, accepted = me.handleUpdateUser(me.network.Address(), signedFrame(t, me, typeUpdateUser, hugeKek), false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	// The wire reader itself must reject an oversized updateUser header before allocating/reading it.
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	go func() {
		header := make([]byte, headerSize)
		binary.BigEndian.PutUint16(header[:typeSize], typeUpdateUser)
		binary.BigEndian.PutUint32(header[typeSize:], maximumUpdateUserFramePayload+1)
		_, _ = client.Write(header)
	}()
	_, _, err = readFrame(server, true)
	assert.True(t, errors.Is(err, errFrameTypePayloadTooLarge))
}

func TestUpdateUserHistoryIsPrunedAndStaleFramesSkipped(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)

	extra := 25
	sent := make([]ID, 0, maximumUpdateUserHistoryPerType+extra)
	for i := 0; i < maximumUpdateUserHistoryPerType+extra; i++ {
		uu := updateUser{
			SignedFrame: SignedFrame{Signer: alice.network.Address()},
			Nonce:       newNonce(),
			Target:      alice.currentUserID(),
			Timestamp:   int64(1_000_000 + i),
			Type:        updateUserTypeUpdateName,
			Data:        []byte(fmt.Sprintf("Alice-%d", i)),
		}
		uu.ID = uu.generateID()
		sent = append(sent, uu.ID)
		_, accepted := me.handleUpdateUser(alice.network.Address(), signedFrame(t, alice, typeUpdateUser, uu), true)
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
	stale := updateUser{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      alice.currentUserID(),
		Timestamp:   999_999,
		Type:        updateUserTypeUpdateName,
		Data:        []byte("OldAlice"),
	}
	stale.ID = stale.generateID()
	br, accepted := me.handleUpdateUser(alice.network.Address(), signedFrame(t, alice, typeUpdateUser, stale), true)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	// Pruning a row cascades to its delivery records via AfterDelete.
	oldestKeptID := kept[0].ID
	assert.NoError(t, me.database.Create(&deliveryRecord{
		FrameID:     oldestKeptID,
		FrameType:   typeUpdateUser,
		Destination: "peer-delivery-check",
	}).Error)
	newest := updateUser{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      alice.currentUserID(),
		Timestamp:   int64(1_000_000 + maximumUpdateUserHistoryPerType + extra),
		Type:        updateUserTypeUpdateName,
		Data:        []byte("Alice-newest"),
	}
	newest.ID = newest.generateID()
	_, accepted = me.handleUpdateUser(alice.network.Address(), signedFrame(t, alice, typeUpdateUser, newest), true)
	assert.True(t, accepted)

	var remainingDRs int64
	assert.NoError(t, me.database.Model(&deliveryRecord{}).
		Where("frame_id = ? AND frame_type = ?", oldestKeptID, typeUpdateUser).
		Count(&remainingDRs).Error)
	assert.Equal(t, int64(0), remainingDRs)

	// Another update type (UpdateImage) has its own independent 100-row budget.
	imgID := NewID()
	imgUpdate := updateUser{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      alice.currentUserID(),
		Timestamp:   time.Now().Unix(),
		Type:        updateUserTypeUpdateImage,
		Data:        imgID[:],
	}
	imgUpdate.ID = imgUpdate.generateID()
	_, accepted = me.handleUpdateUser(alice.network.Address(), signedFrame(t, alice, typeUpdateUser, imgUpdate), true)
	assert.True(t, accepted)
}

func TestLiveUpdateUserRateLimitSkipsCatchUp(t *testing.T) {
	origCount := updateUserRateLimitCount
	origWindow := updateUserRateLimitWindow
	updateUserRateLimitCount = 5
	updateUserRateLimitWindow = 100 * time.Millisecond
	t.Cleanup(func() {
		updateUserRateLimitCount = origCount
		updateUserRateLimitWindow = origWindow
	})

	me, alice, _, _ := createUsersAndGroups(t)

	// First 5 live updates succeed; subsequent live updates within the window are rate-limited.
	for i := 0; i < 8; i++ {
		uu := updateUser{
			SignedFrame: SignedFrame{Signer: alice.network.Address()},
			Nonce:       newNonce(),
			Target:      alice.currentUserID(),
			Timestamp:   int64(2_000_000 + i),
			Type:        updateUserTypeUpdateName,
			Data:        []byte(fmt.Sprintf("Live-%d", i)),
		}
		uu.ID = uu.generateID()
		br, accepted := me.handleUpdateUser(alice.network.Address(), signedFrame(t, alice, typeUpdateUser, uu), false)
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
		uu := updateUser{
			SignedFrame: SignedFrame{Signer: alice.network.Address()},
			Nonce:       newNonce(),
			Target:      alice.currentUserID(),
			Timestamp:   int64(2_000_100 + i),
			Type:        updateUserTypeUpdateName,
			Data:        []byte(fmt.Sprintf("CatchUp-%d", i)),
		}
		uu.ID = uu.generateID()
		br, accepted := me.handleUpdateUser(alice.network.Address(), signedFrame(t, alice, typeUpdateUser, uu), true)
		assert.True(t, accepted)
		assert.True(t, br != nil)
	}

	// Once the rate-limit window elapses, live updates are accepted again.
	time.Sleep(150 * time.Millisecond)
	after := updateUser{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      alice.currentUserID(),
		Timestamp:   2_000_200,
		Type:        updateUserTypeUpdateName,
		Data:        []byte("Live-After"),
	}
	after.ID = after.generateID()
	br, accepted := me.handleUpdateUser(alice.network.Address(), signedFrame(t, alice, typeUpdateUser, after), false)
	assert.True(t, accepted)
	assert.True(t, br != nil)
}

func TestCarriedUserCannotPoisonKEMKeyOrSquatEncryptedDevice(t *testing.T) {
	me, alice, _, groupID := createUsersAndGroups(t)

	// Allow Alice to invite users so her invite is accepted by consensus.
	assert.NoError(t, me.PromoteGroupAdmin(groupID, alice.currentUserID()))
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

	// Alice (malicious group inviter) crafts a carried user record for Carol with an attacker KEM public key
	// and a squatted encrypted device address, without any signed updateUser from Carol.
	attackerPub, _, err := generateKEMKey()
	assert.NoError(t, err)
	squattedHost := bnc01NewOnion().addr()

	tamperedBytes, err := msgpack.Marshal(map[string]interface{}{
		"ID":               carolUser.ID,
		"Name":             carolUser.Name,
		"Images":           carolUser.Images,
		"EncryptedDevices": squattedHost,
		"PublicKEMKey":     attackerPub,
		"Devices":          carolUser.Devices,
	})
	assert.NoError(t, err)

	waitForTheNextSecond(t)
	invite := bnc01BuildUG(alice, alice.currentUserID(), groupID, nowUnix(), updateGroupTypeInviteUser, tamperedBytes)
	me.handleUpdateGroup(alice.network.Address(), invite.getPayload(), false)

	var storedCarol user
	assert.NoError(t, me.database.First(&storedCarol, "id = ?", carolUser.ID).Error)
	assert.Equal(t, 0, len(storedCarol.PublicKEMKey), "unsigned PublicKEMKey in a carried user record must not be stored")
	assert.Equal(t, "", storedCarol.EncryptedDevices, "unsigned EncryptedDevices in a carried user record must not be stored")

	// Control: when Carol herself adds Me via the real addUser handshake, her signed carried update populates
	// her genuine PublicKEMKey even though Me already had a user row for Carol from the group invite.
	assert.NoError(t, carol.RequestToAddUser(me.GetNewAddUserString()))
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
	quickReferenceRetries(t)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})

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
	alice2UI := &syncDeviceTestUI{testUI: newTestUI()}
	e2, err := Open(alice2UI, alice2Net, alice2Platform, "")
	assert.NoError(t, err)
	alice2 := e2.(*Bounce)
	assert.NoError(t, alice2.RequestToSync(alice1.GetNewSyncString()))
	awaitSyncDeviceCall(t, alice2UI, "SyncDeviceRequestAccepted")

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a2Dev, a1KnowsA2 := alice1.getDeviceFromAddress(alice2.network.Address())
		var esd encryptedSyncDevice
		a2KnowsHost := alice2.database.First(&esd, "address = ?", alicesHost.network.Address()).Error == nil
		if a1KnowsA2 && validKEMPublicKey(a2Dev.KEMPublicKey) && a2KnowsHost && waitingForInitialSyncFrom() == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	a2Dev, ok := alice1.getDeviceFromAddress(alice2.network.Address())
	assert.True(t, ok)
	assert.True(t, validKEMPublicKey(a2Dev.KEMPublicKey), "alice1 must hold alice2's device ML-KEM public key before revoking alice3")

	// Pair alice3 (to be revoked)
	alice3UI := &syncDeviceTestUI{testUI: newTestUI()}
	alice3 := newBounceWithUI(alice3UI)
	t.Cleanup(alice3.Shutdown)
	assert.NoError(t, alice3.RequestToSync(alice1.GetNewSyncString()))
	awaitSyncDeviceCall(t, alice3UI, "SyncDeviceRequestAccepted")

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, a1KnowsA3 := alice1.getDeviceFromAddress(alice3.network.Address())
		if a1KnowsA3 && waitingForInitialSyncFrom() == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	a3Dev, ok := alice1.getDeviceFromAddress(alice3.network.Address())
	assert.True(t, ok)

	// Take honest alice2 offline and disconnect alice3
	alice2.Shutdown()
	offlineTestnet(alice2Net.Address())
	disconnectFrom(t, alice3, alice1)
	disconnectFrom(t, alice3, alicesHost)

	// Revoke alice3 -> triggers rollKeys()
	waitForTheNextSecond(t)
	assert.NoError(t, alice1.RevokeDevice(a3Dev.ID))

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
		if alice1.frameIsDeliveredTo(replaceUpdate.ID, typeUpdateUser, alicesHost.network.Address()) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.True(t, alice1.frameIsDeliveredTo(replaceUpdate.ID, typeUpdateUser, alicesHost.network.Address()), "ReplaceKeys must be uploaded to Alice's encrypted sync device")

	// Take alice1 offline and bring alice2 back online: alice2 can only pull ReplaceKeys from alicesHost
	alice1Down = true
	alice1.Shutdown()
	offlineTestnet(alice1.network.Address())

	alice2Reopened, err := Open(newTestUI(), reopenTestnet(t, alice2Net), alice2Platform, "")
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
