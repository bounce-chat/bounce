package chat

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	log "github.com/sirupsen/logrus"
)

func TestUnverifiedUpdateGroupQuotaGatedPerPeerEvictingAndUnforgeablePrune(t *testing.T) {
	origPerPeer := maximumUnverifiedUpdateGroupsPerPeer
	origTotal := maximumUnverifiedUpdateGroups
	maximumUnverifiedUpdateGroupsPerPeer = 3
	maximumUnverifiedUpdateGroups = 5
	t.Cleanup(func() {
		maximumUnverifiedUpdateGroupsPerPeer = origPerPeer
		maximumUnverifiedUpdateGroups = origTotal
	})

	me, alice, bob, _ := createUsersAndGroups(t)
	now := time.Now().Unix()

	// 1. An unknown stranger sending unverified updateGroups in an unsolicited catch-up must store 0 rows,
	// even if they forge Actor == me or InviteUser(me).
	stranger := bnc01NewOnion()
	meRecord, ok := me.currentUser()
	assert.True(t, ok)
	me.attachUserDeviceListeners(&meRecord)
	me.attachUserUpdates(&meRecord)
	meBytes, err := msgpack.Marshal(meRecord)
	assert.NoError(t, err)

	strangerForgedActor := &updateGroup{
		Nonce:     newNonce(),
		Actor:     me.currentUserID(),
		Target:    NewID(),
		Timestamp: now,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("forged-actor"),
	}
	strangerForgedActor.ID = strangerForgedActor.generateID()
	strangerForgedInvite := &updateGroup{
		Nonce:     newNonce(),
		Actor:     NewID(),
		Target:    NewID(),
		Timestamp: now,
		Type:      updateGroupTypeInviteUser,
		Data:      meBytes,
	}
	strangerForgedInvite.ID = strangerForgedInvite.generateID()

	cu := catchUp{
		Frames: []frame{
			{ID: strangerForgedActor.ID, Type: typeUpdateGroup, Payload: bnc01OnionFrame(stranger, strangerForgedActor)},
			{ID: strangerForgedInvite.ID, Type: typeUpdateGroup, Payload: bnc01OnionFrame(stranger, strangerForgedInvite)},
		},
	}
	me.handleCatchUp(stranger.id(), cu.getPayload(), false)

	var strangerStored int64
	assert.NoError(t, me.database.Model(&updateGroup{}).
		Where("id IN ?", []ID{strangerForgedActor.ID, strangerForgedInvite.ID}).
		Count(&strangerStored).Error)
	assert.Equal(t, int64(0), strangerStored)

	// 2. A known contact (alice) using 5 distinct throwaway signers is still bounded by the per-serving-peer cap (3).
	aliceIDs := make([]ID, 0, 5)
	for i := 0; i < 5; i++ {
		throwaway := bnc01NewOnion()
		ug := &updateGroup{
			Nonce:     newNonce(),
			Actor:     me.currentUserID(), // forged Actor == me by unknown signer
			Target:    NewID(),
			Timestamp: now + int64(i),
			Type:      updateGroupTypeChangeName,
			Data:      []byte(fmt.Sprintf("spam-%d", i)),
		}
		wire := bnc01OnionFrame(throwaway, ug)
		aliceIDs = append(aliceIDs, ug.ID)
		me.handleUpdateGroup(alice.currentDeviceID(), wire, true)
	}

	var aliceUnverified int64
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id IN ?", aliceIDs).Count(&aliceUnverified).Error)
	assert.Equal(t, int64(3), aliceUnverified)

	// 3. Bob sends 3 unverified updates; reaching the global cap of 5 evicts Alice's oldest unverified row
	// rather than rejecting Bob's legitimate unverified update.
	bobIDs := make([]ID, 0, 3)
	for i := 0; i < 3; i++ {
		throwaway := bnc01NewOnion()
		ug := &updateGroup{
			Nonce:     newNonce(),
			Actor:     NewID(),
			Target:    NewID(),
			Timestamp: now + int64(10+i),
			Type:      updateGroupTypeInviteUser,
			Data:      meBytes, // forged InviteUser(me) by unknown signer
		}
		wire := bnc01OnionFrame(throwaway, ug)
		bobIDs = append(bobIDs, ug.ID)
		me.handleUpdateGroup(bob.currentDeviceID(), wire, true)
	}

	var bobStored, aliceRemaining int64
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id IN ?", bobIDs).Count(&bobStored).Error)
	assert.Equal(t, int64(3), bobStored, "global cap should evict oldest unverified rows to admit new ones")
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id IN ?", aliceIDs).Count(&aliceRemaining).Error)
	assert.Equal(t, int64(2), aliceRemaining, "oldest row from alice should have been evicted")

	// 4. Add a genuine known-signer (alice) InviteUser(me) for an unknown group, age all unverified rows past
	// unverifiedUpdateGroupLifetime, and prune.  Forged unknown-signer exemptions must be pruned; known-signer invite kept.
	realInvite := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    NewID(),
		Timestamp: now + 50,
		Type:      updateGroupTypeInviteUser,
		Data:      meBytes,
	}
	realInviteWire := bnc01BounceFrame(alice, realInvite)
	me.handleUpdateGroup(alice.currentDeviceID(), realInviteWire, true)

	allTestIDs := append(append([]ID{}, aliceIDs...), bobIDs...)
	allTestIDs = append(allTestIDs, realInvite.ID)
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id IN ?", allTestIDs).Update("saved_at", int64(1)).Error)

	me.pruneUnverifiedUpdateGroups()

	var forgedRemaining int64
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id IN ?", append(aliceIDs, bobIDs...)).Count(&forgedRemaining).Error)
	assert.Equal(t, int64(0), forgedRemaining, "unknown-signer rows with forged Actor==me or InviteUser(me) must be pruned")

	var realInviteRemaining int64
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id = ?", realInvite.ID).Count(&realInviteRemaining).Error)
	assert.Equal(t, int64(1), realInviteRemaining, "known-signer invite naming us must survive pruning")
}

func TestRemovedMemberUpdateGroupsValidatedCappedAndPruned(t *testing.T) {
	origMaxRows := maximumUnappliedUpdateGroupsPerActor
	origMaxBytes := maximumUnappliedUpdateGroupBytesPerActor
	maximumUnappliedUpdateGroupsPerActor = 4
	maximumUnappliedUpdateGroupBytesPerActor = 40 * 1024
	t.Cleanup(func() {
		maximumUnappliedUpdateGroupsPerActor = origMaxRows
		maximumUnappliedUpdateGroupBytesPerActor = origMaxBytes
	})

	me, alice, bob, groupID := createUsersAndGroups(t)

	// Remove Bob from the group and wait until he is no longer a member or invitee in Me's consensus state.
	assert.NoError(t, me.removeUserFromGroup(groupID, bob.currentUserID()))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gs, err := me.currentGroupState(groupID)
		if err == nil && !gs.isMember(bob.currentUserID()) && !gs.isInvited(bob.currentUserID()) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	gs, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.False(t, gs.isMember(bob.currentUserID()))

	now := time.Now().Unix()

	// 1. An InviteUser with an invalid user record (e.g. bloated name) is rejected by validPayloadFormat before saving.
	badUser := user{
		ID:   NewID(),
		Name: strings.Repeat("A", 1024),
	}
	badUserBytes, err := msgpack.Marshal(badUser)
	assert.NoError(t, err)
	badInvite := &updateGroup{
		Nonce:     newNonce(),
		Actor:     bob.currentUserID(),
		Target:    groupID,
		Timestamp: now + 100,
		Type:      updateGroupTypeInviteUser,
		Data:      badUserBytes,
	}
	badInvite.ID = badInvite.generateID()
	br, accepted := me.handleUpdateGroup(bob.currentDeviceID(), bnc01BounceFrame(bob, badInvite), false)
	assert.False(t, accepted)
	assert.True(t, br == nil)
	var badCount int64
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id = ?", badInvite.ID).Count(&badCount).Error)
	assert.Equal(t, int64(0), badCount)

	// 2. Validly formatted unapplied updates from removed member Bob are capped at maximumUnappliedUpdateGroupsPerActor (4).
	bobUpdateIDs := make([]ID, 0, 6)
	for i := 0; i < 6; i++ {
		ug := &updateGroup{
			Nonce:     newNonce(),
			Actor:     bob.currentUserID(),
			Target:    groupID,
			Timestamp: now + int64(200+i),
			Type:      updateGroupTypeChangeName,
			Data:      []byte(fmt.Sprintf("hijack-%d", i)),
		}
		wire := bnc01BounceFrame(bob, ug)
		bobUpdateIDs = append(bobUpdateIDs, ug.ID)
		me.handleUpdateGroup(bob.currentDeviceID(), wire, false)
	}

	var bobStored int64
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id IN ?", bobUpdateIDs).Count(&bobStored).Error)
	assert.Equal(t, int64(4), bobStored, "removed member's unapplied updates must be capped at the per-actor row limit")

	// 3. Also verify the byte cap on valid InviteUser records from Bob.
	assert.NoError(t, deleteEach[updateGroup](me.database, "id IN ?", bobUpdateIDs))
	validInviteTarget := bnc01SyntheticUser("ValidInvitee", bnc01NewOnion(), now)
	// Pad Images up to the valid limit (20 IDs) so 1-2 invites fit under the 40 KiB byte cap
	// while the next exceeds it before hitting the 4-row cap.
	imgList := make([]string, 20)
	for i := range imgList {
		imgList[i] = NewID().String()
	}
	validInviteTarget.Images = strings.Join(imgList, ",")
	validInviteBytes, err := msgpack.Marshal(validInviteTarget)
	assert.NoError(t, err)

	bobInviteIDs := make([]ID, 0, 4)
	for i := 0; i < 4; i++ {
		ug := &updateGroup{
			Nonce:     newNonce(),
			Actor:     bob.currentUserID(),
			Target:    groupID,
			Timestamp: now + int64(300+i),
			Type:      updateGroupTypeInviteUser,
			Data:      validInviteBytes,
		}
		wire := bnc01BounceFrame(bob, ug)
		bobInviteIDs = append(bobInviteIDs, ug.ID)
		me.handleUpdateGroup(bob.currentDeviceID(), wire, false)
	}
	var bobInviteStored int64
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id IN ?", bobInviteIDs).Count(&bobInviteStored).Error)
	assert.True(t, bobInviteStored > 0 && bobInviteStored < 4, "byte cap should stop large unapplied invites before the row cap")

	// 4. Pruning removes aged unapplied updates from removed member Bob, while keeping an aged unapplied update
	// authored by current member Alice.
	aliceUnapplied := updateGroup{
		SignedFrame: SignedFrame{
			OriginalPayload: []byte("alice-unapplied"),
			Signature:       []byte("sig"),
			Signer:          alice.currentDeviceID(),
		},
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: now + 400,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("alice-rolled-back"),
		Applied:   false,
	}
	aliceUnapplied.ID = aliceUnapplied.generateID()
	assert.NoError(t, me.database.Omit("Confirmations").Create(&aliceUnapplied).Error)

	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id IN ?", append(bobInviteIDs, aliceUnapplied.ID)).Update("saved_at", int64(1)).Error)
	me.pruneUnverifiedUpdateGroups()

	var bobAfterPrune, aliceAfterPrune int64
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id IN ?", bobInviteIDs).Count(&bobAfterPrune).Error)
	assert.Equal(t, int64(0), bobAfterPrune, "aged unapplied rows from a removed member must be pruned")
	assert.NoError(t, me.database.Model(&updateGroup{}).Where("id = ?", aliceUnapplied.ID).Count(&aliceAfterPrune).Error)
	assert.Equal(t, int64(1), aliceAfterPrune, "aged unapplied row from a current member must be preserved")
}

func TestStrangerCanDeliverCatchUpForContactsInvite(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)

	// Carol is unknown to me; Carol creates a group, invites Alice (my contact), and Alice invites me.
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	assert.NoError(t, carol.createGroup(NewGroup{Name: "Carol Group"}))

	var gc groupCreation
	assert.NoError(t, carol.database.First(&gc).Error)
	ts := gc.Timestamp + 1

	aliceUser, ok := alice.currentUser()
	assert.True(t, ok)
	alice.attachUserDeviceListeners(&aliceUser)
	alice.attachUserUpdates(&aliceUser)
	aliceBytes, err := msgpack.Marshal(aliceUser)
	assert.NoError(t, err)
	meUser, ok := me.currentUser()
	assert.True(t, ok)
	me.attachUserDeviceListeners(&meUser)
	me.attachUserUpdates(&meUser)
	meBytes, err := msgpack.Marshal(meUser)
	assert.NoError(t, err)

	addAlice := &updateGroup{
		Nonce:     newNonce(),
		Actor:     carol.currentUserID(),
		Target:    gc.ID,
		Timestamp: ts,
		Type:      updateGroupTypeInviteUser,
		Data:      aliceBytes,
	}
	addAliceWire := bnc01BounceFrame(carol, addAlice)
	ts++

	acceptAlice := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    gc.ID,
		Timestamp: ts,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	}
	acceptAliceWire := bnc01BounceFrame(alice, acceptAlice)
	ts++

	addMe := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    gc.ID,
		Timestamp: ts,
		Type:      updateGroupTypeInviteUser,
		Data:      meBytes,
	}
	addMeWire := bnc01BounceFrame(alice, addMe)

	// Carol (still an unknown peer to me) delivers the catch-up while Alice is absent.
	history := &catchUp{
		Frames: []frame{
			{ID: gc.ID, Type: typeGroupCreation, Payload: gc.getPayload()},
			{ID: addAlice.ID, Type: typeUpdateGroup, Payload: addAliceWire},
			{ID: acceptAlice.ID, Type: typeUpdateGroup, Payload: acceptAliceWire},
			{ID: addMe.ID, Type: typeUpdateGroup, Payload: addMeWire},
		},
	}
	me.handleCatchUp(carol.currentDeviceID(), history.getPayload(), false)

	var g group
	var carolRow user
	assert.NoError(t, me.database.First(&g, "id = ?", gc.ID).Error, "stranger-delivered catch-up carrying a contact's invite must join the group")
	assert.NoError(t, me.database.First(&carolRow, "id = ?", carol.currentUserID()).Error, "group creator should be learned from the valid invite chain")
}

type countingVerifyNetwork struct {
	*testnet
	verifyCalls atomic.Int64
	quiesced    atomic.Bool
}

func (c *countingVerifyNetwork) Accept() (net.Conn, error, bool) {
	conn, err, fatal := c.testnet.Accept()
	if err == nil && c.quiesced.Load() {
		conn.Close()
		return nil, errors.New("network quiesced for test"), false
	}
	return conn, err, fatal
}

func (c *countingVerifyNetwork) Dial(address string) (net.Conn, error) {
	if c.quiesced.Load() {
		return nil, errors.New("network quiesced for test")
	}
	return c.testnet.Dial(address)
}

func (c *countingVerifyNetwork) VerifySignature(address string, message []byte, signature []byte) bool {
	c.verifyCalls.Add(1)
	return c.testnet.VerifySignature(address, message, signature)
}

func TestConsensusReplayDoesNotReVerifyCanonicalInviteDeviceGroups(t *testing.T) {
	net := &countingVerifyNetwork{testnet: newTestnet()}
	me := newBounceOnNetwork(net)
	me.setProfile("Me", []byte{}, "test")

	_, alice, bob, groupID := createUsersAndGroupsFor(t, me)
	// Quiesce the network and disconnect live peers so background peer traffic cannot invoke
	// net.VerifySignature concurrently while we assert exact verification counts below.
	net.quiesced.Store(true)
	offlineTestnet(me.network.Address())
	offlineTestnet(alice.network.Address())
	offlineTestnet(bob.network.Address())
	sever(t, me, alice)
	sever(t, me, bob)
	me.runningHandlers.Wait()
	now := time.Now().Unix()

	// Build a large valid 150-device sockpuppet user record (1 original + 149 introduced).
	rootKey := bnc01NewOnion()
	sock := bnc01SyntheticUser("Sock", rootKey, now-1000)
	for i := 0; i < 149; i++ {
		childKey := bnc01NewOnion()
		child := introducedBy(sock.ID, rootKey.id(), rootKey, childKey, now-900+int64(i))
		sock.Devices = append(sock.Devices, child)
	}
	sockBytes, err := msgpack.Marshal(sock)
	assert.NoError(t, err)

	// Alice invites the 150-device sockpuppet into the group so it sits on canonical history.
	inviteSock := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: now + 10,
		Type:      updateGroupTypeInviteUser,
		Data:      sockBytes,
	}
	inviteSock.ID = inviteSock.generateID()
	_, accepted := me.handleUpdateGroup(alice.currentDeviceID(), bnc01BounceFrame(alice, inviteSock), false)
	assert.True(t, accepted)

	// Reset signature verification counter and send 20 tiny group renames from Alice.
	// Without caching/avoiding redundant recomputeDeviceMaps, each rename re-verifies every device and listener.
	net.verifyCalls.Store(0)
	for i := 0; i < 20; i++ {
		rename := &updateGroup{
			Nonce:     newNonce(),
			Actor:     alice.currentUserID(),
			Target:    groupID,
			Timestamp: now + int64(20+i),
			Type:      updateGroupTypeChangeName,
			Data:      []byte(fmt.Sprintf("Renamed-%d", i)),
		}
		rename.ID = rename.generateID()
		_, accepted = me.handleUpdateGroup(alice.currentDeviceID(), bnc01BounceFrame(alice, rename), false)
		assert.True(t, accepted)
	}
	liveCalls := net.verifyCalls.Load()
	assert.True(t, liveCalls <= 40, "expected <= 40 VerifySignature calls across 20 renames, got %d", liveCalls)

	// A full cold reload (dropping the in-memory stack and inviteCache) must also avoid re-running
	// listener/device verification on already-verified signatures.
	net.verifyCalls.Store(0)
	assert.NoError(t, me.reloadGroupConsensus(groupID))
	coldReloadCalls := net.verifyCalls.Load()
	assert.Equal(t, int64(0), coldReloadCalls, "cold reload should hit the verified signature caches")

	// Dynamic checks still apply: adding a new device for Sock in DB is picked up on reload, and revoking a
	// device of Sock still causes updates signed after revocation to be rejected.
	newSockKey := bnc01NewOnion()
	newSockDev := introducedBy(sock.ID, rootKey.id(), rootKey, newSockKey, now+50)
	_, accepted = me.handleDevice(alice.currentDeviceID(), newSockDev.getPayload(), false)
	assert.True(t, accepted)

	sockAccept := &updateGroup{
		Nonce:     newNonce(),
		Actor:     sock.ID,
		Target:    groupID,
		Timestamp: now + 60,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	}
	sockAccept.ID = sockAccept.generateID()
	_, accepted = me.handleUpdateGroup(newSockKey.id(), bnc01OnionFrame(newSockKey, sockAccept), false)
	assert.True(t, accepted, "a newly added device for an invited user must still be recognized via live DB refresh")

	// Revoke newSockDev and ensure a post-revocation rename by it is rejected by consensus.
	assert.NoError(t, me.database.Model(&device{}).Where("id = ?", newSockDev.ID).Update("revoked_at", now+65).Error)
	postRevokeRename := &updateGroup{
		Nonce:     newNonce(),
		Actor:     sock.ID,
		Target:    groupID,
		Timestamp: now + 70,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("AfterRevoke"),
	}
	postRevokeRename.ID = postRevokeRename.generateID()
	_, accepted = me.handleUpdateGroup(newSockKey.id(), bnc01OnionFrame(newSockKey, postRevokeRename), false)
	assert.False(t, accepted, "revoking a device must still reject post-revocation updates")
}

type catchUpWarnCaptureHook struct {
	active atomic.Bool
	count  atomic.Int64
}

func (h *catchUpWarnCaptureHook) Levels() []log.Level {
	return []log.Level{log.WarnLevel}
}

func (h *catchUpWarnCaptureHook) Fire(entry *log.Entry) error {
	if h.active.Load() && strings.Contains(entry.Message, "rejecting update group that was not signed by the actor") {
		h.count.Add(1)
	}
	return nil
}

func TestCatchUpOrdersAndDefersGroupConsensusReplay(t *testing.T) {
	me, alice, _, existingGroupID := createUsersAndGroups(t)

	// Build a two-hop stranger invite chain: Carol (stranger) creates a group, invites Dave (stranger),
	// Dave accepts, renames the group, and invites Alice (me's contact), who accepts and invites me.
	// Deliver every updateGroup in reverse chronological order and before the groupCreation itself,
	// reproducing the same-second saved_at tie ordering seen during initial sync.
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	dave := newBounceUser("Dave")
	t.Cleanup(dave.Shutdown)

	assert.NoError(t, carol.createGroup(NewGroup{Name: "Initial Name"}))
	var gc groupCreation
	assert.NoError(t, carol.database.First(&gc).Error)
	ts := gc.Timestamp + 1

	daveUser, ok := dave.currentUser()
	assert.True(t, ok)
	dave.attachUserDeviceListeners(&daveUser)
	dave.attachUserUpdates(&daveUser)
	daveBytes, err := msgpack.Marshal(daveUser)
	assert.NoError(t, err)

	aliceUser, ok := alice.currentUser()
	assert.True(t, ok)
	alice.attachUserDeviceListeners(&aliceUser)
	alice.attachUserUpdates(&aliceUser)
	aliceBytes, err := msgpack.Marshal(aliceUser)
	assert.NoError(t, err)

	meUser, ok := me.currentUser()
	assert.True(t, ok)
	me.attachUserDeviceListeners(&meUser)
	me.attachUserUpdates(&meUser)
	meBytes, err := msgpack.Marshal(meUser)
	assert.NoError(t, err)

	makeUG := func(signer *Bounce, actor ID, typ uint16, data []byte) (*updateGroup, []byte) {
		ug := &updateGroup{
			Nonce:     newNonce(),
			Actor:     actor,
			Target:    gc.ID,
			Timestamp: ts,
			Type:      typ,
			Data:      data,
		}
		ts++
		wire := bnc01BounceFrame(signer, ug)
		return ug, wire
	}

	inviteDave, inviteDaveWire := makeUG(carol, carol.currentUserID(), updateGroupTypeInviteUser, daveBytes)
	acceptDave, acceptDaveWire := makeUG(dave, dave.currentUserID(), updateGroupTypeRespondToInvite, []byte{acceptInvite})
	renameByDave, renameByDaveWire := makeUG(dave, dave.currentUserID(), updateGroupTypeChangeName, []byte("Dave Renamed"))
	inviteAlice, inviteAliceWire := makeUG(dave, dave.currentUserID(), updateGroupTypeInviteUser, aliceBytes)
	acceptAlice, acceptAliceWire := makeUG(alice, alice.currentUserID(), updateGroupTypeRespondToInvite, []byte{acceptInvite})
	inviteMe, inviteMeWire := makeUG(alice, alice.currentUserID(), updateGroupTypeInviteUser, meBytes)

	// Reverse order: inviteMe -> acceptAlice -> inviteAlice -> renameByDave -> acceptDave -> inviteDave -> groupCreation.
	history := &catchUp{
		Frames: []frame{
			{ID: inviteMe.ID, Type: typeUpdateGroup, Payload: inviteMeWire},
			{ID: acceptAlice.ID, Type: typeUpdateGroup, Payload: acceptAliceWire},
			{ID: inviteAlice.ID, Type: typeUpdateGroup, Payload: inviteAliceWire},
			{ID: renameByDave.ID, Type: typeUpdateGroup, Payload: renameByDaveWire},
			{ID: acceptDave.ID, Type: typeUpdateGroup, Payload: acceptDaveWire},
			{ID: inviteDave.ID, Type: typeUpdateGroup, Payload: inviteDaveWire},
			{ID: gc.ID, Type: typeGroupCreation, Payload: gc.getPayload()},
		},
	}

	hook := &catchUpWarnCaptureHook{}
	hook.active.Store(true)
	log.AddHook(hook)
	t.Cleanup(func() { hook.active.Store(false) })

	me.handleCatchUp(carol.currentDeviceID(), history.getPayload(), false)
	hook.active.Store(false)

	assert.Equal(t, int64(0), hook.count.Load(), "catch-up should not log premature actor-mismatch warnings before invites settle")

	var g group
	assert.NoError(t, me.database.First(&g, "id = ?", gc.ID).Error, "group must be joined even when catch-up delivers frames in reverse order")
	assert.Equal(t, "Dave Renamed", g.Name)

	var carolRow, daveRow user
	assert.NoError(t, me.database.First(&carolRow, "id = ?", carol.currentUserID()).Error)
	assert.NoError(t, me.database.First(&daveRow, "id = ?", dave.currentUserID()).Error)

	// Also verify the known-peer initial-sync case: groupCreation arrives first, followed by
	// out-of-order updates where an invitee's accept/rename arrive before their inviteUser.
	eve := newBounceUser("Eve")
	t.Cleanup(eve.Shutdown)
	assert.NoError(t, alice.createGroup(NewGroup{Name: "Sync Group"}))
	var gc2 groupCreation
	assert.NoError(t, alice.database.Where("id != ?", existingGroupID).First(&gc2).Error)
	ts2 := gc2.Timestamp + 1
	eveUser, ok := eve.currentUser()
	assert.True(t, ok)
	eve.attachUserDeviceListeners(&eveUser)
	eve.attachUserUpdates(&eveUser)
	eveBytes, err := msgpack.Marshal(eveUser)
	assert.NoError(t, err)
	makeUG2 := func(signer *Bounce, actor ID, typ uint16, data []byte) (*updateGroup, []byte) {
		ug := &updateGroup{
			Nonce:     newNonce(),
			Actor:     actor,
			Target:    gc2.ID,
			Timestamp: ts2,
			Type:      typ,
			Data:      data,
		}
		ts2++
		wire := bnc01BounceFrame(signer, ug)
		return ug, wire
	}
	inviteEve, inviteEveWire := makeUG2(alice, alice.currentUserID(), updateGroupTypeInviteUser, eveBytes)
	acceptEve, acceptEveWire := makeUG2(eve, eve.currentUserID(), updateGroupTypeRespondToInvite, []byte{acceptInvite})
	renameByEve, renameByEveWire := makeUG2(eve, eve.currentUserID(), updateGroupTypeChangeName, []byte("Eve Renamed"))
	inviteMe2, inviteMe2Wire := makeUG2(alice, alice.currentUserID(), updateGroupTypeInviteUser, meBytes)

	syncHistory := &catchUp{
		Frames: []frame{
			{ID: gc2.ID, Type: typeGroupCreation, Payload: gc2.getPayload()},
			{ID: renameByEve.ID, Type: typeUpdateGroup, Payload: renameByEveWire},
			{ID: acceptEve.ID, Type: typeUpdateGroup, Payload: acceptEveWire},
			{ID: inviteMe2.ID, Type: typeUpdateGroup, Payload: inviteMe2Wire},
			{ID: inviteEve.ID, Type: typeUpdateGroup, Payload: inviteEveWire},
		},
	}
	hook.count.Store(0)
	hook.active.Store(true)
	me.handleCatchUp(alice.currentDeviceID(), syncHistory.getPayload(), false)
	hook.active.Store(false)
	assert.Equal(t, int64(0), hook.count.Load(), "out-of-order updates from a known peer must not emit premature actor-mismatch warnings")

	var g2 group
	assert.NoError(t, me.database.First(&g2, "id = ?", gc2.ID).Error)
	assert.Equal(t, "Eve Renamed", g2.Name)

	// Verify an orphan updateGroup with no groupCreation in DB or catch-up is still refused (not applied or delivered).
	orphanGroupID := NewID()
	orphanUG := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    orphanGroupID,
		Timestamp: ts + 10,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("Orphan"),
	}
	orphanWire := bnc01BounceFrame(alice, orphanUG)
	orphanCatchUp := &catchUp{
		Frames: []frame{
			{ID: orphanUG.ID, Type: typeUpdateGroup, Payload: orphanWire},
		},
	}
	me.handleCatchUp(alice.currentDeviceID(), orphanCatchUp.getPayload(), false)

	var savedOrphan updateGroup
	assert.NoError(t, me.database.First(&savedOrphan, "id = ?", orphanUG.ID).Error)
	assert.False(t, savedOrphan.Applied)
	var deliveryCount int64
	assert.NoError(t, me.database.Model(&deliveryRecord{}).Where("frame_id = ? AND destination = ?", orphanUG.ID, alice.currentDeviceID()).Count(&deliveryCount).Error)
	assert.Equal(t, int64(0), deliveryCount, "orphan updateGroup without groupCreation must not be marked delivered")
}

func TestUnverifiedUpdateGroupSignatureVerificationAndReplacement(t *testing.T) {
	me, alice, _, groupID := createUsersAndGroups(t)
	now := time.Now().Unix()

	// Carol and Dave are unknown to Me (neither in Me's devices table nor in the group yet).
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	dave := newBounceUser("Dave")
	t.Cleanup(dave.Shutdown)

	carolRec, ok := carol.currentUser()
	assert.True(t, ok)
	carol.attachUserDeviceListeners(&carolRec)
	carol.attachUserUpdates(&carolRec)
	carolBytes, err := msgpack.Marshal(carolRec)
	assert.NoError(t, err)

	daveRec, ok := dave.currentUser()
	assert.True(t, ok)
	dave.attachUserDeviceListeners(&daveRec)
	dave.attachUserUpdates(&daveRec)
	daveBytes, err := msgpack.Marshal(daveRec)
	assert.NoError(t, err)

	makeUG := func(signer *Bounce, actor ID, ts int64, typ uint16, data []byte) (*updateGroup, []byte) {
		ug := &updateGroup{
			Nonce:     newNonce(),
			Actor:     actor,
			Target:    groupID,
			Timestamp: ts,
			Type:      typ,
			Data:      data,
		}
		wire := bnc01BounceFrame(signer, ug)
		return ug, wire
	}

	// 1. Valid promotion: Carol's legitimately signed rename arrives via catch-up BEFORE InviteUser(Carol).
	_, inviteCarolWire := makeUG(alice, alice.currentUserID(), now+10, updateGroupTypeInviteUser, carolBytes)
	_, acceptCarolWire := makeUG(carol, carol.currentUserID(), now+11, updateGroupTypeRespondToInvite, []byte{acceptInvite})
	renameByCarol, renameByCarolWire := makeUG(carol, carol.currentUserID(), now+12, updateGroupTypeChangeName, []byte("Carol Valid Rename"))

	me.handleUpdateGroup(alice.currentDeviceID(), renameByCarolWire, true)

	var storedCarol updateGroup
	assert.NoError(t, me.database.First(&storedCarol, "id = ?", renameByCarol.ID).Error)
	assert.True(t, storedCarol.UnverifiedSignature, "unknown-signer catch-up update must be stored as UnverifiedSignature=true")
	assert.False(t, storedCarol.Applied)

	// Once Carol is invited and accepts, consensus replay verifies Carol's signature, applies the rename,
	// and flips UnverifiedSignature to false.
	me.handleUpdateGroup(alice.currentDeviceID(), inviteCarolWire, false)
	me.handleUpdateGroup(alice.currentDeviceID(), acceptCarolWire, false)

	assert.NoError(t, me.database.First(&storedCarol, "id = ?", renameByCarol.ID).Error)
	assert.False(t, storedCarol.UnverifiedSignature, "verified update must be promoted to UnverifiedSignature=false")
	assert.True(t, storedCarol.Applied)
	state, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.Equal(t, "Carol Valid Rename", state.name)

	// 2. Forged rejection + 3. ID-squat replacement:
	// Build two updates targeting Dave BEFORE Me learns Dave's public key:
	//   - forgedByDave: bogus signature claiming Dave's Signer and Actor (must never apply).
	//   - squattedByDave: same content & ID as realByDave, but with a corrupted signature (must never apply,
	//     and must later be replaced when realByDave arrives after Dave's key is known).
	_, inviteDaveWire := makeUG(alice, alice.currentUserID(), now+20, updateGroupTypeInviteUser, daveBytes)
	_, acceptDaveWire := makeUG(dave, dave.currentUserID(), now+21, updateGroupTypeRespondToInvite, []byte{acceptInvite})

	forgedByDave, forgedValidWire := makeUG(dave, dave.currentUserID(), now+22, updateGroupTypeChangeName, []byte("Dave Forged Rename"))
	var forgedSC signedContainer
	assert.NoError(t, msgpack.Unmarshal(forgedValidWire, &forgedSC))
	forgedSC.Signature[0] ^= 0xff
	forgedWire, err := msgpack.Marshal(forgedSC)
	assert.NoError(t, err)

	realByDave, realByDaveWire := makeUG(dave, dave.currentUserID(), now+23, updateGroupTypeChangeName, []byte("Dave Real Rename"))
	var squattedSC signedContainer
	assert.NoError(t, msgpack.Unmarshal(realByDaveWire, &squattedSC))
	squattedSC.Signature[0] ^= 0xff
	squattedWire, err := msgpack.Marshal(squattedSC)
	assert.NoError(t, err)

	// Deliver both forged frames via catch-up before Dave's key is known
	me.handleUpdateGroup(alice.currentDeviceID(), forgedWire, true)
	me.handleUpdateGroup(alice.currentDeviceID(), squattedWire, true)

	var storedForged, storedSquatted updateGroup
	assert.NoError(t, me.database.First(&storedForged, "id = ?", forgedByDave.ID).Error)
	assert.NoError(t, me.database.First(&storedSquatted, "id = ?", realByDave.ID).Error)
	assert.True(t, storedForged.UnverifiedSignature)
	assert.True(t, storedSquatted.UnverifiedSignature)

	// Now invite Dave and have Dave accept -> consensus replays with Dave's real key known.
	// Neither forged frame may apply or be promoted.
	me.handleUpdateGroup(alice.currentDeviceID(), inviteDaveWire, false)
	me.handleUpdateGroup(alice.currentDeviceID(), acceptDaveWire, false)

	assert.NoError(t, me.database.First(&storedForged, "id = ?", forgedByDave.ID).Error)
	assert.NoError(t, me.database.First(&storedSquatted, "id = ?", realByDave.ID).Error)
	assert.True(t, storedForged.UnverifiedSignature, "forged unverified update must never be promoted")
	assert.False(t, storedForged.Applied, "forged unverified update must never enter canonical history")
	assert.True(t, storedSquatted.UnverifiedSignature, "squatted unverified update must never be promoted")
	assert.False(t, storedSquatted.Applied, "squatted unverified update must never enter canonical history")

	state, err = me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.Equal(t, "Carol Valid Rename", state.name)

	// 3. Delivering the genuine Dave-signed frame with the same ID replaces the squatted unverified row and applies.
	br, first := me.handleUpdateGroup(alice.currentDeviceID(), realByDaveWire, false)
	assert.True(t, br != nil && first, "genuine verified update must replace invalid unverified row occupying its ID")

	var storedReal updateGroup
	assert.NoError(t, me.database.First(&storedReal, "id = ?", realByDave.ID).Error)
	assert.False(t, storedReal.UnverifiedSignature)
	assert.True(t, storedReal.Applied)

	state, err = me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.Equal(t, "Dave Real Rename", state.name)
}
