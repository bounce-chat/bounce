package chat

import (
	"bytes"
	"errors"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/encryption"
	"gorm.io/gorm"
)

// These tests describe the group key chain (group_key.go): the symmetric keys that a group's members share, that
// rotate away from anyone who is removed, and that nobody outside the group - including the encrypted devices that
// store the group's frames - can derive.

// signUpdateGroup finishes a hand built update group the way applyAndBroadcastUpdateGroup would, so a test can
// deliver the same frame to several engines in whatever order it likes
func signUpdateGroup(b *Bounce, ug *updateGroup) ([]byte, *signature) {
	ug.Signer = b.localDeviceID
	ug.Nonce = newNonce()
	ug.ID = ug.generateID()
	payload, _ := msgpack.Marshal(ug)
	sig := b.signFrame(typeUpdateGroup, payload)
	return payload, sig
}

// waitForGroupKeys waits until an engine holds at least n keys for a group, which may involve it asking another
// member for them, or waiting a reference flow retry cycle for the group creation to arrive
func waitForGroupKeys(t *testing.T, b *Bounce, groupID ID, n int) []groupKey {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		chain := b.groupKeyChain(groupID)
		if len(chain) >= n {
			return chain
		}
		time.Sleep(25 * time.Millisecond)
	}
	chain := b.groupKeyChain(groupID)
	var creations, updates int64
	b.database.Model(&groupCreation{}).Where("id = ?", groupID).Count(&creations)
	b.database.Model(&updateGroup{}).Where("target = ?", groupID).Count(&updates)
	gs, err := b.currentGroupState(groupID)
	t.Fatalf("%s holds %d group keys, wanted at least %d (creations=%d updates=%d member=%v invited=%v stateErr=%v)",
		b.network.Address()[:8], len(chain), n, creations, updates, gs.isMember(b.currentUserID()), gs.isInvited(b.currentUserID()), err)
	return chain
}

func waitForGroupInvite(t *testing.T, b *Bounce, groupID ID) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if gs, err := b.currentGroupState(groupID); err == nil && gs.isInvited(b.currentUserID()) &&
			b.database.Select("id").First(&group{}, "id = ?", groupID).Error == nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s never received invite for group %s", b.network.Address()[:8], groupID)
}

func canDeriveGroupKey(b *Bounce, groupID ID, want []byte) bool {
	for _, secret := range b.groupThreadSecrets(groupID) {
		if bytes.Equal(secret, want) {
			return true
		}
	}
	return false
}

func sameKeys(a, b []groupKey) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Epoch != b[i].Epoch || !bytes.Equal(a[i].Key, b[i].Key) {
			return false
		}
	}
	return true
}

// waitForTheNextSecond advances the test clock on each engine by one second so an update that depends on an earlier
// one gets a strictly later Unix timestamp without burning real wall-clock time or skewing parallel tests.
func waitForTheNextSecond(t *testing.T, engines ...*Bounce) {
	t.Helper()
	for _, b := range engines {
		if b != nil {
			b.lifecycle.clockOffset.Add(1)
		}
	}
}

// introduce makes two engines aware of each other as contacts and connects them
func introduce(t *testing.T, a, b *Bounce) {
	t.Helper()
	aUser, _ := a.currentUser()
	bUser, _ := b.currentUser()
	a.attachUserDeviceListeners(&aUser)
	a.attachUserUpdates(&aUser)
	b.attachUserDeviceListeners(&bUser)
	b.attachUserUpdates(&bUser)
	var aCopy, bCopy user
	ab, _ := msgpack.Marshal(aUser)
	msgpack.Unmarshal(ab, &aCopy)
	bb, _ := msgpack.Marshal(bUser)
	msgpack.Unmarshal(bb, &bCopy)
	seedCarriedUser(t, a, bCopy)
	seedCarriedUser(t, b, aCopy)
	secret, _ := newDMSecret()
	epoch := NewID()
	ts := a.nowUnix() - 4
	thread := xor(aUser.ID, bUser.ID)
	a.storeDMKey(thread, epoch, secret, ts)
	b.storeDMKey(thread, epoch, secret, ts)
	a.UserConnectionDesired(bUser.ID)
	b.UserConnectionDesired(aUser.ID)

	// Wait for the connection, so that anything sent next (an invite, and the reference offer carrying the group
	// creation that follows it) lands on a live socket rather than racing the dial
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if a.getRemoteDevice(b.localDeviceID).ConnectedSockets() > 0 && b.getRemoteDevice(a.localDeviceID).ConnectedSockets() > 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s and %s never connected", a.localDeviceID.String()[:8], b.localDeviceID.String()[:8])
}

func TestGroupCreatorHoldsTheInitialKey(t *testing.T) {
	t.Parallel()
	me, _, _, groupID := createUsersAndGroups(t)

	chain := waitForGroupKeys(t, me, groupID, 1)
	assert.Equal(t, 1, len(chain))
	assert.Equal(t, groupID, chain[0].Epoch)
	assert.Equal(t, 0, chain[0].Index)
	assert.Equal(t, groupKeySize, len(chain[0].Key))

	// The creation frame wraps the secret for the creator only, and commits to it
	var gc groupCreation
	assert.NoError(t, me.database.First(&gc, "id = ?", groupID).Error)
	assert.Equal(t, 1, len(gc.KeyWraps))
	assert.Equal(t, me.currentUserID(), gc.KeyWraps[0].UserID)
	assert.Equal(t, protocolSuite.Hash.Size(), len(gc.KeySecretHash))
}

func TestMembersWithoutTheChainRecoverItFromAnotherMember(t *testing.T) {
	t.Parallel()
	// The fixture invites Alice and Bob with hand made frames that carry no key material, so they have to ask
	me, alice, bob, groupID := createUsersAndGroups(t)

	mine := waitForGroupKeys(t, me, groupID, 1)
	alices := waitForGroupKeys(t, alice, groupID, 1)
	bobs := waitForGroupKeys(t, bob, groupID, 1)

	assert.True(t, sameKeys(mine, alices))
	assert.True(t, sameKeys(mine, bobs))
}

func TestAnInviteCarriesTheChainToTheInvitee(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, _, _, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)

	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	introduce(t, me, carol)

	assert.NoError(t, me.inviteUserToGroup(groupID, carol.currentUserID()))

	// The invite frame itself carries the chain wrapped for Carol, so she does not need to ask anyone
	var invite updateGroup
	assert.NoError(t, me.database.Where("target = ? AND type = ?", groupID, updateGroupTypeInviteUser).Order("timestamp desc").First(&invite).Error)
	assert.Equal(t, 1, len(invite.KeyWraps))
	assert.Equal(t, carol.currentUserID(), invite.KeyWraps[0].UserID)

	carols := waitForGroupKeys(t, carol, groupID, 1)
	assert.True(t, sameKeys(me.groupKeyChain(groupID), carols))
}

func TestRemovingAUserRotatesTheKeyAwayFromThem(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)
	waitForGroupKeys(t, alice, groupID, 1)
	waitForGroupKeys(t, bob, groupID, 1)

	assert.NoError(t, me.removeUserFromGroup(groupID, bob.currentUserID()))

	// The removal carries a secret wrapped for the members who remain, and not for Bob
	var removal updateGroup
	assert.NoError(t, me.database.Where("target = ? AND type = ?", groupID, updateGroupTypeRemoveUser).First(&removal).Error)
	assert.True(t, removal.carriesGroupKeySecret())
	for _, wrap := range removal.KeyWraps {
		assert.NotEqual(t, bob.currentUserID(), wrap.UserID)
	}

	// Everyone who remains derives the same new key
	mine := waitForGroupKeys(t, me, groupID, 2)
	alices := waitForGroupKeys(t, alice, groupID, 2)
	assert.True(t, sameKeys(mine, alices))
	assert.Equal(t, removal.ID, mine[1].Epoch)

	// Bob cannot unwrap the rotation secret, and once he applies his removal his group keys are cleared
	bobUser, _ := bob.currentUser()
	_, ok := bob.unwrapGroupKeyMaterial(removal.KeyWraps, groupKeyDomainSecret, groupID, bobUser.ID, bobUser.KEMGeneration, bobUser.PrivateKEMKey)
	assert.False(t, ok)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(bob.groupKeyChain(groupID)) > 0 {
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, 0, len(bob.groupKeyChain(groupID)))
	assert.False(t, canDeriveGroupKey(bob, groupID, mine[1].Key))
}

func TestConcurrentRemovalsComposeUnderConsensus(t *testing.T) {
	t.Parallel()
	// Me and Alice are both admins.  Each removes a different user at the same time, each wrapping the new secret
	// for their own, stale, view of the membership: Alice still thinks Bob is a member, and Me still thinks Carol
	// is.  So Bob can unwrap Alice's secret and Carol can unwrap Me's.  Chaining means it does not matter.
	quickReferenceRetries(t)
	me, alice, bob, groupID := createUsersAndGroups(t)
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	for _, b := range []*Bounce{me, alice, bob} {
		introduce(t, b, carol)
	}
	assert.NoError(t, me.inviteUserToGroup(groupID, carol.currentUserID()))
	waitForGroupInvite(t, carol, groupID)
	waitForGroupKeys(t, carol, groupID, 1)
	waitForTheNextSecond(t, me, alice, bob, carol)
	assert.NoError(t, carol.acceptInvite(groupID))
	assert.NoError(t, me.promoteGroupAdmin(groupID, alice.currentUserID()))
	for _, b := range []*Bounce{me, alice, bob, carol} {
		waitForGroupKeys(t, b, groupID, 1)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gs, _ := alice.currentGroupState(groupID)
		if gs.isAdmin(alice.currentUserID()) && gs.isMember(carol.currentUserID()) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	base := me.groupKeyChain(groupID)

	// Build both removals from the same starting state, without broadcasting either
	waitForTheNextSecond(t, me, alice, bob, carol)
	bobID := bob.currentUserID()
	carolID := carol.currentUserID()
	meState, _ := me.currentGroupState(groupID)
	meRemovesBob := &updateGroup{Actor: me.currentUserID(), Target: groupID, Timestamp: me.nowUnix(), Type: updateGroupTypeRemoveUser, Data: bobID[:]}
	assert.NoError(t, me.attachGroupKeySecret(meRemovesBob, meState, bob.currentUserID()))
	meFrame, meSig := signUpdateGroup(me, meRemovesBob)

	aliceState, _ := alice.currentGroupState(groupID)
	aliceRemovesCarol := &updateGroup{Actor: alice.currentUserID(), Target: groupID, Timestamp: alice.nowUnix() + 1, Type: updateGroupTypeRemoveUser, Data: carolID[:]}
	assert.NoError(t, alice.attachGroupKeySecret(aliceRemovesCarol, aliceState, carol.currentUserID()))
	aliceFrame, aliceSig := signUpdateGroup(alice, aliceRemovesCarol)

	// Deliver them in opposite orders to the two remaining members
	deliverSigned(me, alice.localDeviceID, aliceFrame, aliceSig, false)
	deliverSigned(me, me.localDeviceID, meFrame, meSig, false)
	deliverSigned(alice, me.localDeviceID, meFrame, meSig, false)
	deliverSigned(alice, alice.localDeviceID, aliceFrame, aliceSig, false)

	// And both to each removed user
	for _, removed := range []*Bounce{bob, carol} {
		deliverSigned(removed, me.localDeviceID, meFrame, meSig, false)
		deliverSigned(removed, alice.localDeviceID, aliceFrame, aliceSig, false)
	}

	mine := me.groupKeyChain(groupID)
	alices := alice.groupKeyChain(groupID)
	assert.Equal(t, len(base)+2, len(mine))
	assert.True(t, sameKeys(mine, alices), "remaining members must agree on the chain regardless of delivery order")

	// Each removed user could unwrap the other admin's secret (from that admin's stale view), but is missing the
	// secret from their own removal so neither can reach the composed final key, and applying the removals clears
	// their group keys.
	final := mine[len(mine)-1].Key
	bobUser, _ := bob.currentUser()
	bobSecret, bobCanUnwrapAlice := bob.unwrapGroupKeyMaterial(aliceRemovesCarol.KeyWraps, groupKeyDomainSecret, groupID, bobUser.ID, bobUser.KEMGeneration, bobUser.PrivateKEMKey)
	assert.True(t, bobCanUnwrapAlice)
	_, bobCanUnwrapMe := bob.unwrapGroupKeyMaterial(meRemovesBob.KeyWraps, groupKeyDomainSecret, groupID, bobUser.ID, bobUser.KEMGeneration, bobUser.PrivateKEMKey)
	assert.False(t, bobCanUnwrapMe)
	assert.False(t, bytes.Equal(ratchetGroupKey(base[len(base)-1].Key, bobSecret), final))

	carolUser, _ := carol.currentUser()
	carolSecret, carolCanUnwrapMe := carol.unwrapGroupKeyMaterial(meRemovesBob.KeyWraps, groupKeyDomainSecret, groupID, carolUser.ID, carolUser.KEMGeneration, carolUser.PrivateKEMKey)
	assert.True(t, carolCanUnwrapMe)
	_, carolCanUnwrapAlice := carol.unwrapGroupKeyMaterial(aliceRemovesCarol.KeyWraps, groupKeyDomainSecret, groupID, carolUser.ID, carolUser.KEMGeneration, carolUser.PrivateKEMKey)
	assert.False(t, carolCanUnwrapAlice)
	assert.False(t, bytes.Equal(ratchetGroupKey(base[len(base)-1].Key, carolSecret), final))

	for _, removed := range []*Bounce{bob, carol} {
		assert.False(t, canDeriveGroupKey(removed, groupID, final))
		assert.Equal(t, 0, len(removed.groupKeyChain(groupID)))
	}
}

func TestLeavingMarksTheChainStaleUntilAMemberRotates(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}

	// Bob leaves on his own.  He cannot be trusted to rotate for the others, so nothing rotates yet.
	assert.NoError(t, bob.removeUserFromGroup(groupID, bob.currentUserID()))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gs, _ := me.currentGroupState(groupID)
		if !gs.isMember(bob.currentUserID()) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	gs, _ := me.currentGroupState(groupID)
	assert.True(t, gs.keyStale)
	assert.Equal(t, 1, len(me.groupKeyChain(groupID)))

	// The next member who needs the key rotates it first
	assert.NoError(t, me.ensureGroupKeyFresh(groupID))
	gs, _ = me.currentGroupState(groupID)
	assert.False(t, gs.keyStale)

	mine := waitForGroupKeys(t, me, groupID, 2)
	alices := waitForGroupKeys(t, alice, groupID, 2)
	assert.True(t, sameKeys(mine, alices))
	time.Sleep(200 * time.Millisecond)
	assert.False(t, canDeriveGroupKey(bob, groupID, mine[1].Key))

	// Rotating again when nothing is stale is a no-op
	assert.NoError(t, me.ensureGroupKeyFresh(groupID))
	assert.Equal(t, 2, len(me.groupKeyChain(groupID)))
}

func TestBlockingAGroupMarksTheChainStaleLikeLeavingIt(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}
	gs, _ := me.currentGroupState(groupID)
	assert.False(t, gs.keyStale)

	// Someone who was never in the group can block it, which changes nothing about who holds its keys
	outsider := updateGroup{Type: updateGroupTypeBlock, Actor: NewID()}
	after, err := applyUpdateGroupBlockToState(gs, outsider)
	assert.NoError(t, err)
	assert.False(t, after.keyStale, "an outsider could force the group to rotate")

	// Bob blocks the group.  He held the chain and is gone without rotating it, so the next member to seal rotates.
	waitForTheNextSecond(t, me, alice, bob)
	assert.NoError(t, bob.blockGroup(groupID))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gs, _ = me.currentGroupState(groupID)
		if !gs.isMember(bob.currentUserID()) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.False(t, gs.isMember(bob.currentUserID()))
	assert.True(t, gs.keyStale, "a member left by blocking and the chain was not marked stale")

	waitForTheNextSecond(t, me, alice, bob)
	assert.NoError(t, me.ensureGroupKeyFresh(groupID))
	mine := waitForGroupKeys(t, me, groupID, 2)
	time.Sleep(200 * time.Millisecond)
	assert.False(t, canDeriveGroupKey(bob, groupID, mine[1].Key), "the member who blocked the group can derive the key it rotated to")
}

func TestConcurrentRotationsKeepEveryIntermediateKeyReachable(t *testing.T) {
	t.Parallel()
	// Me and Alice both rotate at once.  Consensus orders the two rotations, but Alice sealed a frame under the
	// key she had after applying only her own rotation, which is not on the canonical chain.  Every member can
	// still reconstruct it, because every secret is wrapped for every member.
	me, alice, bob, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)
	waitForGroupKeys(t, alice, groupID, 1)
	// Deliver rotations manually without live reference/key-sync traffic racing intermediate assertions.
	offlineTestnet(me.network.Address())
	offlineTestnet(alice.network.Address())
	offlineTestnet(bob.network.Address())
	sever(t, me, alice)
	sever(t, me, bob)
	sever(t, alice, bob)

	meState, _ := me.currentGroupState(groupID)
	meRotates := &updateGroup{Actor: me.currentUserID(), Target: groupID, Timestamp: me.nowUnix(), Type: updateGroupTypeRotateKey}
	assert.NoError(t, me.attachGroupKeySecret(meRotates, meState, NilID))
	meFrame, meSig := signUpdateGroup(me, meRotates)

	aliceState, _ := alice.currentGroupState(groupID)
	aliceRotates := &updateGroup{Actor: alice.currentUserID(), Target: groupID, Timestamp: alice.nowUnix() + 1, Type: updateGroupTypeRotateKey}
	assert.NoError(t, alice.attachGroupKeySecret(aliceRotates, aliceState, NilID))
	aliceFrame, aliceSig := signUpdateGroup(alice, aliceRotates)

	// Alice applies only her own rotation and seals something under the result
	deliverSigned(alice, alice.localDeviceID, aliceFrame, aliceSig, false)
	aliceIntermediate, ok := alice.currentGroupKey(groupID)
	assert.True(t, ok)

	// Me learns of both; the canonical order puts Me's rotation first, so Alice's intermediate key is not on
	// Me's chain
	deliverSigned(me, me.localDeviceID, meFrame, meSig, false)
	deliverSigned(me, alice.localDeviceID, aliceFrame, aliceSig, false)
	mine := me.groupKeyChain(groupID)
	assert.Equal(t, 3, len(mine))
	for _, gk := range mine {
		assert.False(t, bytes.Equal(gk.Key, aliceIntermediate.Key), "the intermediate key must not be canonical for this test to mean anything")
	}

	// But Me can still derive it for mailbox decryption
	assert.True(t, canDeriveGroupKey(me, groupID, aliceIntermediate.Key))

	// Once Alice learns of Me's rotation, both agree on the canonical chain
	deliverSigned(alice, me.localDeviceID, meFrame, meSig, false)
	assert.True(t, sameKeys(mine, alice.groupKeyChain(groupID)))
}

func TestAMemberGivenADifferentSecretDetectsTheFork(t *testing.T) {
	t.Parallel()
	// A malicious admin wraps one secret for Me and another for Alice.  The frame commits to one hash, so
	// whoever got the other secret notices and refuses to advance their chain.
	me, alice, bob, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)
	waitForGroupKeys(t, alice, groupID, 1)
	// Isolate Alice from Me before delivering the forked rotation so Alice's automatic groupKeyRequest
	// cannot recover Me's honest epoch 2 key over the live socket before we assert Alice refused to advance.
	offlineTestnet(me.network.Address())
	offlineTestnet(alice.network.Address())
	offlineTestnet(bob.network.Address())
	sever(t, me, alice)
	sever(t, me, bob)
	sever(t, alice, bob)

	meUser, _ := me.currentUser()
	aliceUser, _ := alice.currentUser()
	var meRow, aliceRow user
	me.database.Select("id", "kem_generation", "public_kem_key").First(&meRow, "id = ?", meUser.ID)
	me.database.Select("id", "kem_generation", "public_kem_key").First(&aliceRow, "id = ?", aliceUser.ID)

	honest, hash := newGroupKeySecret()
	forged, _ := newGroupKeySecret()
	meWraps, err := wrapGroupKeyMaterial(honest, groupKeyDomainSecret, groupID, []user{meRow})
	assert.NoError(t, err)
	aliceWraps, err := wrapGroupKeyMaterial(forged, groupKeyDomainSecret, groupID, []user{aliceRow})
	assert.NoError(t, err)
	// Me's wrap opens to the committed secret; Alice's opens to a different secret that does not match hash
	rotation := &updateGroup{Actor: me.currentUserID(), Target: groupID, Timestamp: me.nowUnix(), Type: updateGroupTypeRotateKey,
		KeyWraps: append(meWraps, aliceWraps...), KeySecretHash: hash}
	framePayload, frameSig := signUpdateGroup(me, rotation)

	deliverSigned(me, me.localDeviceID, framePayload, frameSig, false)
	deliverSigned(alice, me.localDeviceID, framePayload, frameSig, false)

	assert.Equal(t, 2, len(me.groupKeyChain(groupID)))
	assert.Equal(t, 1, len(alice.groupKeyChain(groupID)))
}

func TestKeysAreStableAcrossAConsensusReload(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}
	assert.NoError(t, me.removeUserFromGroup(groupID, bob.currentUserID()))
	before := waitForGroupKeys(t, me, groupID, 2)

	assert.NoError(t, me.reloadGroupConsensus(groupID))
	assert.NoError(t, me.writeGroupConsensus(groupID))

	after := me.groupKeyChain(groupID)
	assert.True(t, sameKeys(before, after))
	assert.True(t, sameKeys(before, after))
}

func TestDemotingAnAdminDoesNotMarkTheGroupKeyStale(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)
	waitForGroupKeys(t, alice, groupID, 1)

	assert.NoError(t, me.promoteGroupAdmin(groupID, alice.currentUserID()))
	waitForTheNextSecond(t, me, alice)
	assert.NoError(t, me.demoteGroupAdmin(groupID, alice.currentUserID()))

	gs, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.True(t, gs.isMember(alice.currentUserID()))
	assert.False(t, gs.isAdmin(alice.currentUserID()))
	assert.False(t, gs.keyStale, "demoting an admin keeps them in the group and should not mark the key chain stale")
}

func TestAGroupKeyResponseCannotOverwriteExistingKeysOrInjectEpochs(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	before := waitForGroupKeys(t, me, groupID, 1)
	waitForGroupKeys(t, alice, groupID, 1)

	// Alice sends an unsolicited key response attempting both to overwrite our canonical initial key and to inject
	// a bogus high-index epoch.
	var meRow user
	assert.NoError(t, alice.database.Select("id", "kem_generation", "public_kem_key").First(&meRow, "id = ?", me.currentUserID()).Error)
	forgedInitial, _ := newGroupKeySecret()
	forgedExtra, _ := newGroupKeySecret()
	bogusEpoch := NewID()
	export := groupKeyChainExport{
		Keys: []groupKeyExport{
			{Epoch: groupID, Index: 0, Key: forgedInitial},
			{Epoch: bogusEpoch, Index: 9999, Key: forgedExtra},
		},
	}
	plaintext, err := msgpack.Marshal(export)
	assert.NoError(t, err)
	wraps, err := wrapGroupKeyMaterial(plaintext, groupKeyDomainResponse, groupID, []user{meRow})
	assert.NoError(t, err)
	response := groupKeyResponse{GroupID: groupID, Wrap: wraps[0]}
	me.handleGroupKeyResponse(alice.localDeviceID, marshalPayload(response), nil, false)

	after := me.groupKeyChain(groupID)
	assert.True(t, sameKeys(before, after), "a group key response must not overwrite existing keys or store non-canonical epochs")
	current, ok := me.currentGroupKey(groupID)
	assert.True(t, ok)
	assert.Equal(t, before[0].Key, current.Key)
}

func TestCurrentGroupKeyFollowsConsensusAfterARollback(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, alice, bob, groupID := createUsersAndGroups(t)
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	for _, b := range []*Bounce{me, alice, bob} {
		introduce(t, b, carol)
	}
	assert.NoError(t, me.inviteUserToGroup(groupID, carol.currentUserID()))
	waitForGroupInvite(t, carol, groupID)
	waitForGroupKeys(t, carol, groupID, 1)
	waitForTheNextSecond(t, me, alice, bob, carol)
	assert.NoError(t, carol.acceptInvite(groupID))
	for _, b := range []*Bounce{me, alice, bob, carol} {
		waitForGroupKeys(t, b, groupID, 1)
	}
	initial, ok := me.currentGroupKey(groupID)
	assert.True(t, ok)

	// Restrict user management so only admins can remove members, promote Alice, then have Alice remove Bob
	// (introducing a new key epoch) at T+1 while Me demotes Alice at T.  In a 4-member group, Alice + Me is 50%
	// (not a strict majority), so Me's earlier demotion rolls back Alice's removal when it arrives.
	assert.NoError(t, me.restrictUserManagement(groupID))
	assert.NoError(t, me.promoteGroupAdmin(groupID, alice.currentUserID()))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gs, _ := alice.currentGroupState(groupID)
		if gs.isAdmin(alice.currentUserID()) && gs.userManagementRestricted && gs.isMember(carol.currentUserID()) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Disconnect peers so Alice's removal does not gather majority confirmations before Me's earlier demotion arrives
	disconnectFrom(t, me, alice)
	disconnectFrom(t, me, bob)
	disconnectFrom(t, me, carol)

	baseTime := me.nowUnix() + 2
	aliceID := alice.currentUserID()
	bobID := bob.currentUserID()
	aliceState, _ := alice.currentGroupState(groupID)
	aliceRemovesBob := &updateGroup{Actor: aliceID, Target: groupID, Timestamp: baseTime + 1, Type: updateGroupTypeRemoveUser, Data: bobID[:]}
	assert.NoError(t, alice.attachGroupKeySecret(aliceRemovesBob, aliceState, bobID))
	removeFrame, removeSig := signUpdateGroup(alice, aliceRemovesBob)

	// Me applies Alice's removal first and advances to epoch 1
	deliverSigned(me, alice.localDeviceID, removeFrame, removeSig, false)
	rotated, ok := me.currentGroupKey(groupID)
	assert.True(t, ok)
	assert.Equal(t, aliceRemovesBob.ID, rotated.Epoch)

	// Now an earlier demotion of Alice arrives, rolling back Alice's removal
	meDemotesAlice := &updateGroup{Actor: me.currentUserID(), Target: groupID, Timestamp: baseTime, Type: updateGroupTypeDemoteAdmin, Data: aliceID[:]}
	demoteFrame, demoteSig := signUpdateGroup(me, meDemotesAlice)
	deliverSigned(me, me.localDeviceID, demoteFrame, demoteSig, false)

	gs, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.Equal(t, 0, len(gs.keyEpochs), "the rolled-back removal should no longer be on the canonical chain")

	current, ok := me.currentGroupKey(groupID)
	assert.True(t, ok)
	assert.Equal(t, initial.Epoch, current.Epoch, "currentGroupKey must return the canonical head epoch, not a rolled-back key")
	assert.Equal(t, initial.Key, current.Key)

	// The rolled-back key stays stored so frames sealed under it before the rollback remain readable
	assert.True(t, canDeriveGroupKey(me, groupID, rotated.Key))
}

func TestAReinvitedMemberDerivesTheChainFromTheirReinvite(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}

	// Remove Bob (rotating K_0 -> K_1 away from him)
	assert.NoError(t, me.removeUserFromGroup(groupID, bob.currentUserID()))
	rotated := waitForGroupKeys(t, me, groupID, 2)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gs, _ := bob.currentGroupState(groupID)
		var gcCheck groupCreation
		gcGone := errors.Is(bob.database.First(&gcCheck, "id = ?", groupID).Error, gorm.ErrRecordNotFound)
		if !gs.isMember(bob.currentUserID()) && gcGone {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Disconnect Alice and Me from Bob and drain any in-flight handlers on Bob before delivering the group
	// creation, removal, and re-invite manually, so Bob cannot rely on groupKeyRequest (and no late removal
	// handler can race with the manual catch-up): he still holds K_0 in group_keys and must extract K_1 from
	// the re-invite.
	disconnectFrom(t, me, bob)
	disconnectFrom(t, alice, bob)
	bob.networkOffline()
	bob.stopHandlers()
	bob.lifecycle.runningHandlers.Wait()

	waitForTheNextSecond(t, me, alice, bob)
	var gc groupCreation
	assert.NoError(t, me.database.First(&gc, "id = ?", groupID).Error)
	var removal updateGroup
	assert.NoError(t, me.database.Where("target = ? AND type = ?", groupID, updateGroupTypeRemoveUser).First(&removal).Error)
	var bobUser user
	assert.NoError(t, me.database.Preload("Devices").First(&bobUser, "id = ?", bob.currentUserID()).Error)
	me.attachUserDeviceListeners(&bobUser)
	me.attachDeviceRevocations(&bobUser)
	me.attachUserUpdates(&bobUser)
	bobBytes, err := msgpack.Marshal(bobUser)
	assert.NoError(t, err)
	reinvite := &updateGroup{
		Actor:     me.currentUserID(),
		Target:    groupID,
		Timestamp: me.nowUnix(),
		Type:      updateGroupTypeInviteUser,
		Data:      bobBytes,
	}
	assert.NoError(t, me.attachGroupKeyChain(reinvite, bobUser))
	reinviteFrame, reinviteSig := signUpdateGroup(me, reinvite)

	// Deliver all consensus frames as a catch up (removal wiped Bob's groupCreation while leaving K_0 in
	// group_keys, so the re-invite must be stored before consensus runs on the creation).
	var priorUpdates []updateGroup
	assert.NoError(t, me.database.Where("target = ?", groupID).Order("timestamp asc, id asc").Find(&priorUpdates).Error)
	deliverStored(bob, me.localDeviceID, me, &gc, true)
	for i := range priorUpdates {
		deliverStored(bob, me.localDeviceID, me, &priorUpdates[i], true)
	}
	deliverSigned(bob, me.localDeviceID, reinviteFrame, reinviteSig, true)
	assert.NoError(t, bob.reloadGroupConsensus(groupID))
	assert.NoError(t, bob.writeGroupConsensus(groupID))

	bobs := bob.groupKeyChain(groupID)
	assert.True(t, sameKeys(rotated, bobs), "a re-invited member who still holds K_0 must extract K_1 from their re-invite")
}

func TestGroupKeysStillUnwrapAfterRollingUserKEMKey(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)
	waitForGroupKeys(t, alice, groupID, 1)

	// Alice prepares a rotation wrapped for Me's current (soon to be old) KEM key before learning Me rolled keys
	aliceState, err := alice.currentGroupState(groupID)
	assert.NoError(t, err)
	rotation := &updateGroup{
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: alice.nowUnix() + 2,
		Type:      updateGroupTypeRotateKey,
	}
	assert.NoError(t, alice.attachGroupKeySecret(rotation, aliceState, NilID))
	rotationFrame, rotationSig := signUpdateGroup(alice, rotation)

	// Me rolls user keys before receiving Alice's rotation
	waitForTheNextSecond(t, me, alice)
	beforeKey := mustCurrentUser(me).PrivateKEMKey
	assert.NoError(t, me.rollKeys())
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && bytes.Equal(beforeKey, mustCurrentUser(me).PrivateKEMKey) {
		time.Sleep(25 * time.Millisecond)
	}
	assert.NotEqual(t, beforeKey, mustCurrentUser(me).PrivateKEMKey)

	// Applying the rotation wrapped for Me's previous key still derives the new epoch
	deliverSigned(me, alice.localDeviceID, rotationFrame, rotationSig, false)
	deliverSigned(alice, alice.localDeviceID, rotationFrame, rotationSig, false)
	assert.Equal(t, 2, len(me.groupKeyChain(groupID)))
	assert.True(t, sameKeys(alice.groupKeyChain(groupID), me.groupKeyChain(groupID)))
}

// Deleting a group clears its group_keys rows (so the device stops asking encrypted devices for the deleted group's
// mailboxes), and if a delete is later rolled back by consensus and the group is revived, updateGroupKeys recreates
// the full chain from the restored history.
func TestGroupKeysAreClearedOnDeletionAndRecreatedOnDeleteRollback(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	quickReferenceRetries(t, me, alice, bob)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}

	assert.NoError(t, me.promoteGroupAdmin(groupID, alice.currentUserID()))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gsA, errA := alice.currentGroupState(groupID)
		gsB, errB := bob.currentGroupState(groupID)
		if errA == nil && errB == nil && gsA.isAdmin(alice.currentUserID()) && gsB.isAdmin(alice.currentUserID()) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Rotate once so the chain has two epochs (K_0 from creation, K_1 from rotation)
	waitForTheNextSecond(t, me, alice, bob)
	assert.NoError(t, me.rotateGroupKey(groupID))
	mine := waitForGroupKeys(t, me, groupID, 2)
	waitForGroupKeys(t, alice, groupID, 2)
	waitForGroupKeys(t, bob, groupID, 2)
	// Wait for Bob's ack of the rotation to land on Me before disconnecting, so an in-flight ack cannot
	// re-create Me's delivery record for Bob after clearDeliveryRecordsForFailedDelete wipes it.
	ackDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(ackDeadline) && !me.frameIsDeliveredTo(mine[1].Epoch, typeUpdateGroup, bob.localDeviceID) {
		time.Sleep(25 * time.Millisecond)
	}
	assert.True(t, me.frameIsDeliveredTo(mine[1].Epoch, typeUpdateGroup, bob.localDeviceID))

	// Partition Me from Bob and Alice so Bob applies Alice's deletion before seeing Me's earlier demotion of Alice
	disconnectFrom(t, me, bob)
	disconnectFrom(t, me, alice)

	demoteTime := me.nowUnix() + 1
	deleteTime := demoteTime + 2

	aliceID := alice.currentUserID()
	meDemotesAlice := &updateGroup{
		Actor:     me.currentUserID(),
		Target:    groupID,
		Timestamp: demoteTime,
		Type:      updateGroupTypeDemoteAdmin,
		Data:      aliceID[:],
	}
	demoteFrame, demoteSig := signUpdateGroup(me, meDemotesAlice)

	aliceDeletes := &updateGroup{
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: deleteTime,
		Type:      updateGroupTypeDelete,
	}
	deleteFrame, deleteSig := signUpdateGroup(alice, aliceDeletes)

	// Bob applies Alice's delete: group_keys must be cleared and its mailboxes dropped
	deliverSigned(bob, alice.localDeviceID, deleteFrame, deleteSig, false)
	assert.Equal(t, 0, len(bob.groupKeyChain(groupID)), "deleting a group must clear its group_keys rows")
	bobIndex := bob.mailboxIndex()
	for _, gk := range mine {
		_, present := bobIndex.lookup(mailboxLabel(gk.Key))
		assert.False(t, present, "deleted group's mailbox labels must no longer be in mailboxIndex")
	}

	// Me applies her earlier demotion first (so Alice's later delete is invalid on Me) and reconnects to Bob
	deliverSigned(me, me.localDeviceID, demoteFrame, demoteSig, false)
	deliverSigned(me, alice.localDeviceID, deleteFrame, deleteSig, false)
	assert.True(t, me.haveGroupCreation(groupID))

	// Deliver Me's earlier demotion to Bob (triggering tombstone revival) and reconnect Me and Bob so Me restores the group
	deliverSigned(bob, me.localDeviceID, demoteFrame, demoteSig, false)
	conn, err := me.network.Dial(bob.network.Address())
	assert.NoError(t, err)
	_, err = me.insertConnectionIntoDevicePool(conn, handshakeRoleDialer, bob.localDeviceID)
	assert.NoError(t, err)
	me.scheduleSendReferences(bob.localDeviceID)

	// Bob revives the group and recreates the exact same 2-key chain
	bobs := waitForGroupKeys(t, bob, groupID, 2)
	assert.True(t, sameKeys(mine, bobs), "rolling back a group deletion must recreate the full group key chain")
	bobIndex = bob.mailboxIndex()
	for _, gk := range mine {
		_, present := bobIndex.lookup(mailboxLabel(gk.Key))
		assert.True(t, present, "revived group's mailbox labels must be back in mailboxIndex")
	}
}

func TestPoisonedKeyRotationCannotBrickRatchetOrPreserveRemovedMemberAccess(t *testing.T) {
	t.Parallel()
	t.Run("remove_after_poisoned_rotation_recovers_ratchet", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		for _, b := range []*Bounce{me, alice, bob} {
			waitForGroupKeys(t, b, groupID, 1)
		}
		initialKey, ok := me.currentGroupKey(groupID)
		assert.True(t, ok)

		// Bob (a regular non-admin member) broadcasts a poisoned RotateKey wrapped ONLY for himself.
		bobUser, ok := bob.currentUser()
		assert.True(t, ok)
		poisonSecret, poisonHash := newGroupKeySecret()
		bobOnlyWraps, err := wrapGroupKeyMaterial(poisonSecret, groupKeyDomainSecret, groupID, []user{{ID: bobUser.ID, KEMGeneration: bobUser.KEMGeneration, PublicKEMKey: bobUser.PublicKEMKey}})
		assert.NoError(t, err)

		waitForTheNextSecond(t, me, alice, bob)
		poison := &updateGroup{
			Actor:         bob.currentUserID(),
			Target:        groupID,
			Timestamp:     bob.nowUnix(),
			Type:          updateGroupTypeRotateKey,
			KeyWraps:      bobOnlyWraps,
			KeySecretHash: poisonHash,
		}
		poisonFrame, poisonSig := signUpdateGroup(bob, poison)
		// Disconnect the attacker so Bob's honest engine does not answer Me/Alice's groupKeyRequest
		// with the key Bob intentionally withheld from them.
		disconnectFrom(t, me, bob)
		disconnectFrom(t, alice, bob)
		deliverSigned(me, bob.localDeviceID, poisonFrame, poisonSig, false)
		deliverSigned(alice, bob.localDeviceID, poisonFrame, poisonSig, false)
		deliverSigned(bob, bob.localDeviceID, poisonFrame, poisonSig, false)

		// Honest members must NOT confirm an un-unwrappable rotation.
		var meConfCount, aliceConfCount int64
		assert.NoError(t, me.database.Model(&confirmation{}).Where("update_group_id = ? AND author = ?", poison.ID, me.currentUserID()).Count(&meConfCount).Error)
		assert.NoError(t, alice.database.Model(&confirmation{}).Where("update_group_id = ? AND author = ?", poison.ID, alice.currentUserID()).Count(&aliceConfCount).Error)
		assert.Equal(t, int64(0), meConfCount, "honest member must not confirm a key rotation it cannot unwrap")
		assert.Equal(t, int64(0), aliceConfCount, "honest member must not confirm a key rotation it cannot unwrap")

		// Before recovery, currentGroupKey must not silently fall back to the pre-poison key.
		_, hasHeadBefore := me.currentGroupKey(groupID)
		assert.False(t, hasHeadBefore, "currentGroupKey must not silently fall back past an un-unwrappable head epoch")

		// Removing Bob must recover the ratchet for Me and Alice and exclude Bob from the new key.
		waitForTheNextSecond(t, me, alice, bob)
		assert.NoError(t, me.removeUserFromGroup(groupID, bob.currentUserID()))

		var meHead, aliceHead groupKey
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mk, mok := me.currentGroupKey(groupID)
			ak, aok := alice.currentGroupKey(groupID)
			if mok && aok && mk.Epoch == ak.Epoch && mk.Epoch != initialKey.Epoch {
				meHead = mk
				aliceHead = ak
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		assert.True(t, len(meHead.Key) == groupKeySize, "Me must derive a fresh head key after removing Bob")
		assert.Equal(t, meHead.Key, aliceHead.Key, "Me and Alice must converge on the same recovered group key")
		assert.NotEqual(t, initialKey.Key, meHead.Key, "recovered group key must differ from the pre-poison key")
		assert.False(t, canDeriveGroupKey(bob, groupID, meHead.Key), "removed Bob must not be able to derive the recovered key")
	})

	t.Run("backdated_poison_before_removal_recovers_via_ensureGroupKeyFresh", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		for _, b := range []*Bounce{me, alice, bob} {
			waitForGroupKeys(t, b, groupID, 1)
		}
		initialKey, ok := me.currentGroupKey(groupID)
		assert.True(t, ok)

		// Bob prepares a poisoned rotation at t_poison, while Me removes Bob at t_poison+1 without seeing it yet.
		bobUser, ok := bob.currentUser()
		assert.True(t, ok)
		poisonSecret, poisonHash := newGroupKeySecret()
		bobOnlyWraps, err := wrapGroupKeyMaterial(poisonSecret, groupKeyDomainSecret, groupID, []user{{ID: bobUser.ID, KEMGeneration: bobUser.KEMGeneration, PublicKEMKey: bobUser.PublicKEMKey}})
		assert.NoError(t, err)

		waitForTheNextSecond(t, me, alice, bob)
		poisonTime := bob.nowUnix()
		poison := &updateGroup{
			Actor:         bob.currentUserID(),
			Target:        groupID,
			Timestamp:     poisonTime,
			Type:          updateGroupTypeRotateKey,
			KeyWraps:      bobOnlyWraps,
			KeySecretHash: poisonHash,
		}
		poisonFrame, poisonSig := signUpdateGroup(bob, poison)

		waitForTheNextSecond(t, me, alice, bob)
		assert.NoError(t, me.removeUserFromGroup(groupID, bob.currentUserID()))
		waitForGroupKeys(t, me, groupID, 2)
		waitForGroupKeys(t, alice, groupID, 2)

		// Now Bob's backdated poisoned rotation arrives before the removal epoch.
		deliverSigned(me, bob.localDeviceID, poisonFrame, poisonSig, false)
		deliverSigned(alice, bob.localDeviceID, poisonFrame, poisonSig, false)

		// Neither Me nor Alice may treat the invalidated pre-poison derivation as the current head key,
		// nor silently fall back to K_0 (which Bob holds); ensureGroupKeyFresh must recover.
		_, hasHeadAfterPoison := me.currentGroupKey(groupID)
		assert.False(t, hasHeadAfterPoison, "currentGroupKey must not return an invalidated or pre-removal key after backdated poison")
		assert.NoError(t, me.ensureGroupKeyFresh(groupID))
		var meHead, aliceHead groupKey
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mk, mok := me.currentGroupKey(groupID)
			ak, aok := alice.currentGroupKey(groupID)
			if mok && aok && mk.Epoch == ak.Epoch && mk.Epoch != initialKey.Epoch {
				meHead = mk
				aliceHead = ak
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		assert.True(t, len(meHead.Key) == groupKeySize, "ensureGroupKeyFresh must recover from a backdated poisoned rotation")
		assert.Equal(t, meHead.Key, aliceHead.Key, "Me and Alice must converge on the same recovered key")
		assert.False(t, canDeriveGroupKey(bob, groupID, meHead.Key), "removed Bob must not be able to derive the recovered key")
	})
}

func TestGroupKeyWrapCannotBeReplayedAcrossGroups(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupA := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupA, 1)
	waitForGroupKeys(t, alice, groupA, 1)

	// Create a second group B containing Me and Alice.
	assert.NoError(t, me.createGroup(NewGroup{Name: "Group B"}))
	var gB group
	assert.NoError(t, me.database.First(&gB, "name = ?", "Group B").Error)
	groupB := gB.ID
	assert.NotEqual(t, groupA, groupB)
	waitForGroupKeys(t, me, groupB, 1)
	assert.NoError(t, me.inviteUserToGroup(groupB, alice.currentUserID()))
	waitForGroupInvite(t, alice, groupB)
	waitForGroupKeys(t, alice, groupB, 1)
	waitForTheNextSecond(t, me, alice, bob)
	assert.NoError(t, alice.acceptInvite(groupB))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gs, err := me.currentGroupState(groupB)
		if err == nil && gs.isMember(alice.currentUserID()) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Produce a genuine key-carrying update in Group A (removing Bob).
	waitForTheNextSecond(t, me, alice, bob)
	assert.NoError(t, me.removeUserFromGroup(groupA, bob.currentUserID()))
	waitForGroupKeys(t, me, groupA, 2)

	var rotA updateGroup
	assert.NoError(t, me.database.Where("target = ? AND type = ?", groupA, updateGroupTypeRemoveUser).First(&rotA).Error)
	assert.True(t, rotA.carriesGroupKeySecret())

	// Replay Group A's exact key wraps verbatim inside a RotateKey targeting Group B.
	waitForTheNextSecond(t, me, alice, bob)
	replayed := &updateGroup{
		Actor:         alice.currentUserID(),
		Target:        groupB,
		Timestamp:     alice.nowUnix(),
		Type:          updateGroupTypeRotateKey,
		KeyWraps:      rotA.KeyWraps,
		KeySecretHash: rotA.KeySecretHash,
	}
	replayedPayload, replayedSig := signUpdateGroup(alice, replayed)
	deliverSigned(me, alice.localDeviceID, replayedPayload, replayedSig, false)

	// Group A's wrap AAD is bound to Group A, so Me must fail to unwrap it in Group B and refuse to advance Group B's chain.
	assert.Equal(t, 1, len(me.groupKeyChain(groupB)), "key wraps from Group A must not decrypt when replayed into Group B")
}

func TestMixedAndUnknownEncapsulationGenerationsInGroupAndDMWraps(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}

	// Build a genuine group rotation, then replace Alice's wrap with an unknown future generation (99).
	// Bob (only knowing gen 1) must still accept the consensus frame, unwrap his own gen-1 wrap,
	// and advance his group key chain.
	waitForTheNextSecond(t, me, alice, bob)
	gs, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	rot := &updateGroup{
		Actor:     me.currentUserID(),
		Target:    groupID,
		Timestamp: me.nowUnix(),
		Type:      updateGroupTypeRotateKey,
	}
	assert.NoError(t, me.attachGroupKeySecret(rot, gs, NilID))

	// Generation is bound into the content ID
	rot.Nonce = newNonce()
	idBefore := rot.generateID()
	replacedAlice := false
	for i := range rot.KeyWraps {
		if rot.KeyWraps[i].UserID == alice.currentUserID() {
			rot.KeyWraps[i].Generation = 99
			rot.KeyWraps[i].KEMCiphertext = make([]byte, 2048)
			replacedAlice = true
		}
	}
	assert.True(t, replacedAlice)
	assert.NotEqual(t, idBefore, rot.generateID(), "mutating a wrap generation must change the frame content ID")

	rotPayload, rotSig := signUpdateGroup(me, rot)
	_, accepted := deliverSigned(bob, me.localDeviceID, rotPayload, rotSig, false)
	assert.True(t, accepted, "an older client must accept a consensus rotation carrying an unknown wrap generation for another member")
	waitForGroupKeys(t, bob, groupID, 2)

	// Generation 0 and oversized unknown-generation ciphertexts are still rejected
	assert.Error(t, validGroupKeyMaterial([]groupKeyWrap{{
		UserID:        alice.currentUserID(),
		Generation:    0,
		KEMCiphertext: make([]byte, kemCiphertextSize),
		Ciphertext:    make([]byte, sealedSymmetricKeySize),
	}}, nil))
	assert.Error(t, validGroupKeyMaterial([]groupKeyWrap{{
		UserID:        alice.currentUserID(),
		Generation:    99,
		KEMCiphertext: make([]byte, maximumUnknownKEMCiphertextBytes+1),
		Ciphertext:    make([]byte, sealedSymmetricKeySize),
	}}, nil))

	// DM secret payload with a gen-1 wrap for Bob and an unknown gen-99 wrap for Alice:
	// Bob must validate the payload and unwrap his own gen-1 secret cleanly.
	bobUser, ok := bob.currentUser()
	assert.True(t, ok)
	thread := xor(alice.currentUserID(), bobUser.ID)
	secret, hash := newDMSecret()
	bobKEMCT, bobCT, err := kemSeal(bobUser.KEMGeneration, bobUser.PublicKEMKey, secret, dmKeyWrapAdditionalData(thread, bobUser.ID), dmKeyWrapInfo)
	assert.NoError(t, err)
	mixedDMBytes, err := msgpack.Marshal(dmSecretPayload{
		SecretHash: hash,
		Wraps: []dmKeyWrap{
			{UserID: alice.currentUserID(), Generation: 99, KEMCiphertext: make([]byte, 2048), Ciphertext: make([]byte, 80)},
			{UserID: bobUser.ID, Generation: bobUser.KEMGeneration, KEMCiphertext: bobKEMCT, Ciphertext: bobCT},
		},
	})
	assert.NoError(t, err)
	unwrapped, ok := bob.unwrapDMSecret(mixedDMBytes, thread)
	assert.True(t, ok, "Bob must unwrap his own gen-1 DM wrap alongside Alice's unknown gen-99 wrap")
	assert.Equal(t, secret, unwrapped)

	// DM wrap with generation 0 or oversized unknown ciphertext must be rejected
	zeroGenDM, err := msgpack.Marshal(dmSecretPayload{
		SecretHash: hash,
		Wraps: []dmKeyWrap{
			{UserID: alice.currentUserID(), Generation: 0, KEMCiphertext: make([]byte, kemCiphertextSize), Ciphertext: make([]byte, sealedSymmetricKeySize)},
			{UserID: bobUser.ID, Generation: bobUser.KEMGeneration, KEMCiphertext: bobKEMCT, Ciphertext: bobCT},
		},
	})
	assert.NoError(t, err)
	_, err = validDMSecretPayload(zeroGenDM)
	assert.Error(t, err)

	oversizedUnknownDM, err := msgpack.Marshal(dmSecretPayload{
		SecretHash: hash,
		Wraps: []dmKeyWrap{
			{UserID: alice.currentUserID(), Generation: 99, KEMCiphertext: make([]byte, maximumUnknownKEMCiphertextBytes+1), Ciphertext: make([]byte, 80)},
			{UserID: bobUser.ID, Generation: bobUser.KEMGeneration, KEMCiphertext: bobKEMCT, Ciphertext: bobCT},
		},
	})
	assert.NoError(t, err)
	_, err = validDMSecretPayload(oversizedUnknownDM)
	assert.Error(t, err)
}

func TestHeterogeneousGen1AndGen2GroupKeyWraps(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}

	// Give Bob a real Gen-1 (ML-KEM-1024) user KEM keypair and propagate it via a signed ReplaceKEMPublicKey update,
	// while Me and Alice stay on Gen-2 (ML-KEM-1024-HQC-5).
	gen1Scheme, ok := encryption.EncapsulationScheme(1)
	assert.True(t, ok)
	gen2Scheme, ok := encryption.EncapsulationScheme(protocolSuite.DefaultEncapsulationGeneration)
	assert.True(t, ok)
	gen1KEM := gen1Scheme.KEM
	gen2KEM := gen2Scheme.KEM

	gen1Pub, gen1Priv, err := generateKEMKeyForGeneration(1)
	assert.NoError(t, err)
	bobBefore := mustCurrentUser(bob)
	assert.NoError(t, bob.database.Table("users").Where("id = ?", bobBefore.ID).Updates(map[string]interface{}{
		"kem_generation":  uint32(1),
		"public_kem_key":  gen1Pub,
		"private_kem_key": gen1Priv,
	}).Error)
	bob.storeUserKeyHistory(keySet{
		SigningGeneration: bobBefore.SigningGeneration,
		PublicSigningKey:  bobBefore.PublicSigningKey,
		PrivateSigningKey: bobBefore.PrivateSigningKey,
		KEMGeneration:     1,
		PublicKEMKey:      gen1Pub,
		PrivateKEMKey:     gen1Priv,
	})

	waitForTheNextSecond(t, me, alice, bob)
	kemPayload, err := marshalKEMPublicKeyPayload(1, gen1Pub)
	assert.NoError(t, err)
	uu := &updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: bob.localDeviceID,
		Nonce: newNonce()}, Target: bob.currentUserID(),
		Timestamp: bob.nowUnix(),
		Type:      updateUserTypeReplaceKEMPublicKey,
		Data:      kemPayload,
	}
	uu.ID = uu.generateID()
	uuPayload, uuSig := signedFrame(t, bob, typeUpdateUser, uu)
	for _, peer := range []*Bounce{me, alice} {
		_, accepted := deliverSigned(peer, bob.localDeviceID, uuPayload, uuSig, false)
		assert.True(t, accepted, "peers must accept a valid Gen-1 ReplaceKEMPublicKey update")
		var u user
		assert.NoError(t, peer.database.First(&u, "id = ?", bob.currentUserID()).Error)
		assert.Equal(t, uint32(1), u.KEMGeneration)
		assert.Equal(t, gen1Pub, u.PublicKEMKey)
	}

	// Me rotates the group key: the single updateGroup frame must wrap to Gen-1 (ML-KEM-1024) for Bob
	// and Gen-2 (ML-KEM-1024-HQC-5) for Me and Alice.
	waitForTheNextSecond(t, me, alice, bob)
	assert.NoError(t, me.rotateGroupKey(groupID))

	meChain := waitForGroupKeys(t, me, groupID, 2)
	aliceChain := waitForGroupKeys(t, alice, groupID, 2)
	bobChain := waitForGroupKeys(t, bob, groupID, 2)

	assert.Equal(t, groupKeySize, len(meChain[1].Key))
	assert.True(t, sameKeys(meChain, aliceChain), "Gen-2 Alice must derive the same rotated 64-byte group key")
	assert.True(t, sameKeys(meChain, bobChain), "Gen-1 Bob must derive the same rotated 64-byte group key")

	var rot updateGroup
	assert.NoError(t, me.database.Where("target = ? AND type = ?", groupID, updateGroupTypeRotateKey).Order("timestamp DESC").First(&rot).Error)
	wrapByUser := map[ID]groupKeyWrap{}
	for _, w := range rot.KeyWraps {
		wrapByUser[w.UserID] = w
	}
	assert.Equal(t, uint32(1), wrapByUser[bob.currentUserID()].Generation)
	assert.Equal(t, gen1KEM.CiphertextSize(), len(wrapByUser[bob.currentUserID()].KEMCiphertext))
	assert.Equal(t, protocolSuite.DefaultEncapsulationGeneration, wrapByUser[alice.currentUserID()].Generation)
	assert.Equal(t, gen2KEM.CiphertextSize(), len(wrapByUser[alice.currentUserID()].KEMCiphertext))
	assert.Equal(t, protocolSuite.DefaultEncapsulationGeneration, wrapByUser[me.currentUserID()].Generation)
	assert.Equal(t, gen2KEM.CiphertextSize(), len(wrapByUser[me.currentUserID()].KEMCiphertext))

	// Cross-generation group key recovery: Bob (Gen 1) and Alice (Gen 2) can each unwrap chains wrapped by the other.
	aliceUser := mustCurrentUser(alice)
	bobUser := mustCurrentUser(bob)
	testSecret, _ := newGroupKeySecret()
	wrapsFromBob, err := wrapGroupKeyMaterial(testSecret, groupKeyDomainSecret, groupID, []user{aliceUser, bobUser})
	assert.NoError(t, err)
	unwrappedByAlice, ok := alice.unwrapGroupKeyMaterial(wrapsFromBob, groupKeyDomainSecret, groupID, aliceUser.ID, aliceUser.KEMGeneration, aliceUser.PrivateKEMKey)
	assert.True(t, ok)
	assert.Equal(t, testSecret, unwrappedByAlice)
	unwrappedByBob, ok := bob.unwrapGroupKeyMaterial(wrapsFromBob, groupKeyDomainSecret, groupID, bobUser.ID, bobUser.KEMGeneration, bobUser.PrivateKEMKey)
	assert.True(t, ok)
	assert.Equal(t, testSecret, unwrappedByBob)
}
