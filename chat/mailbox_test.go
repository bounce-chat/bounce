package chat

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"os"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

// These tests describe how frames are stored on encrypted devices (mailbox.go): addressed to mailboxes derived
// from secrets the host does not hold, so that the host can serve them to the right readers without learning who
// those readers are, who wrote the frame, what conversation it belongs to, what type it is, or when it was written.

type testSignedBroadcastable struct {
	broadcastable
	sig *signature
}

func (w testSignedBroadcastable) RawPayload() []byte {
	return w.sig.Payload
}

func (w testSignedBroadcastable) WireSignature() (uint32, []byte) {
	return w.sig.Version, w.sig.wireData()
}

func withTestSignature(sender *Bounce, br broadcastable) broadcastable {
	if _, ok := sender.loadSignature(br.GetID(), br.FrameType()); ok {
		return br
	}
	if sig, ok := testCachedSig(br.GetID()); ok {
		return testSignedBroadcastable{broadcastable: br, sig: sig}
	}
	return br
}

// signedDM builds a direct message from author to counterparty the way the engine would, so it can be sealed
func signedDM(author *Bounce, counterparty ID, text string) *directMessage {
	dm := &directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: author.localDeviceID, Nonce: newNonce()}, Author: author.currentUserID(), Xor: xor(author.currentUserID(), counterparty), Text: text, WrittenAt: time.Now().Unix()}
	dm.ID = dm.generateID()
	sig := testSignStruct(author, typeDirectMessage, dm)
	testCacheSig(dm.ID, sig)
	return dm
}

// signedGroupMessage builds a group message from author the way the engine would, so it can be sealed
func signedGroupMessage(author *Bounce, groupID ID, text string) *groupMessage {
	gm := &groupMessage{SignedContentFrame: wire.SignedContentFrame{Signer: author.localDeviceID, Nonce: newNonce()}, Author: author.currentUserID(), Destination: groupID, Text: text, WrittenAt: time.Now().Unix()}
	gm.ID = gm.generateID()
	sig := testSignStruct(author, typeGroupMessage, gm)
	testCacheSig(gm.ID, sig)
	return gm
}

// sealFor seals a frame the way sender would for one of its own encrypted devices: to every mailbox the frame
// belongs in
func sealFor(t *testing.T, sender *Bounce, br broadcastable) *encryptedFrame {
	t.Helper()
	secrets, err := sender.threadSecretsFor(br)
	assert.NoError(t, err)
	ef, err := sender.sealFrame(withTestSignature(sender, br), sender.secretsForOwner(secrets, sender.currentUserID()), sender.copySettingsFor(br))
	assert.NoError(t, err)
	return ef
}

// sealForHost seals a frame the way sender would for a particular encrypted device, which for another user's
// device means only the mailboxes that user can read
func sealForHost(t *testing.T, sender *Bounce, br broadcastable, host *Bounce) *encryptedFrame {
	t.Helper()
	secrets, err := sender.hostSecretsFor(br, host.localDeviceID)
	assert.NoError(t, err)
	ef, err := sender.sealFrame(withTestSignature(sender, br), secrets, sender.copySettingsFor(br))
	assert.NoError(t, err)
	return ef
}

// signedDraft builds a draft of a thread the way the engine would when the user types
func signedDraft(author *Bounce, thread ID, text string, timestamp int64) *draft {
	d := &draft{SignedBase: wire.SignedBase{ID: NewID(), Signer: author.localDeviceID}, Thread: thread, Text: text, Timestamp: timestamp}
	sig := testSignStruct(author, typeDraft, d)
	testCacheSig(d.ID, sig)
	return d
}

// receivesOf turns a stored frame into what a host would hand a reader, one per mailbox
func receivesOf(ef *encryptedFrame) []encryptedReceive {
	receives := []encryptedReceive{}
	for _, entry := range ef.Mailboxes {
		receives = append(receives, encryptedReceive{ID: ef.ID, Payload: ef.Payload, Label: entry.Label, WrappedDEK: entry.WrappedDEK})
	}
	return receives
}

// openWith tries to open a stored frame as reader, through whichever of its mailboxes the reader can read
func openWith(reader *Bounce, ef *encryptedFrame) (frame, bool) {
	index := reader.mailboxIndex()
	for _, er := range receivesOf(ef) {
		if opened, err := index.open(er); err == nil {
			return opened, true
		}
	}
	return frame{}, false
}

func TestADirectMessageSealedForAHostOpensForBothParticipantsOnly(t *testing.T) {
	t.Parallel()
	me, alice, bob, _ := createUsersAndGroups(t)

	dm := signedDM(me, alice.currentUserID(), "for alice")
	ef := sealFor(t, me, dm)

	// One mailbox, the one the two of us share; my own devices derive it as well
	assert.Equal(t, 1, len(ef.Mailboxes))

	expected := testFrameFor(me, dm)
	opened, ok := openWith(alice, ef)
	assert.True(t, ok)
	assert.Equal(t, dm.ID, opened.ID)
	assert.Equal(t, typeDirectMessage, opened.Type)
	assert.Equal(t, expected.Payload, opened.Payload)
	assert.Equal(t, expected.SignatureVersion, opened.SignatureVersion)
	assert.Equal(t, expected.SignatureData, opened.SignatureData)

	_, ok = openWith(me, ef)
	assert.True(t, ok, "the sender's other devices read it through the same DM mailbox")

	_, ok = openWith(bob, ef)
	assert.False(t, ok, "a third party has no mailbox for it")
}

func TestAGroupFrameCostsOneMailboxWhateverTheMembership(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}

	ef := sealFor(t, me, signedGroupMessage(me, groupID, "hello group"))
	assert.Equal(t, 1, len(ef.Mailboxes), "every member derives the same group key, so there is nothing per member")

	for _, member := range []*Bounce{alice, bob, me} {
		_, ok := openWith(member, ef)
		assert.True(t, ok)
	}
}

func TestARemovedMemberCannotOpenFramesSealedAfterTheirRemoval(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}

	before := sealFor(t, me, signedGroupMessage(me, groupID, "while bob was here"))
	bobsPreRemovalIndex := bob.mailboxIndex()

	assert.NoError(t, me.removeUserFromGroup(groupID, bob.currentUserID()))
	waitForGroupKeys(t, alice, groupID, 2)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(bob.groupKeyChain(groupID)) > 0 {
		time.Sleep(25 * time.Millisecond)
	}

	after := sealFor(t, me, signedGroupMessage(me, groupID, "after bob left"))

	// Even with the pre-removal key material retained, Bob can open frames from while he was a member but not after
	canOpenWith := func(idx *mailboxIndex, ef *encryptedFrame) bool {
		for _, er := range receivesOf(ef) {
			if _, err := idx.open(er); err == nil {
				return true
			}
		}
		return false
	}
	assert.True(t, canOpenWith(bobsPreRemovalIndex, before), "frames from while Bob was a member were readable under his pre-removal key")
	assert.False(t, canOpenWith(bobsPreRemovalIndex, after), "frames sealed under the rotated key are not readable even with retained pre-removal keys")

	// And once Bob applies his removal, his local group keys are cleared
	assert.Equal(t, 0, len(bob.groupKeyChain(groupID)))
	_, ok := openWith(bob, after)
	assert.False(t, ok, "frames sealed under the rotated key are not")
	_, ok = openWith(alice, after)
	assert.True(t, ok)
}

func TestANewMemberOpensFramesSealedBeforeTheyJoined(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, _, _, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)

	earlier := sealFor(t, me, signedGroupMessage(me, groupID, "before carol"))

	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	introduce(t, me, carol)
	assert.NoError(t, me.inviteUserToGroup(groupID, carol.currentUserID()))
	waitForGroupKeys(t, carol, groupID, 1)

	// The invite carried the whole chain, so the history on encrypted devices is as readable to Carol as the
	// history she receives directly from the other members
	_, ok := openWith(carol, earlier)
	assert.True(t, ok)
}

func TestFramesSealedUnderAConcurrentRotationStillOpen(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)
	waitForGroupKeys(t, alice, groupID, 1)

	// Me and Alice rotate at the same time
	meState, _ := me.currentGroupState(groupID)
	meRotates := &updateGroup{Actor: me.currentUserID(), Target: groupID, Timestamp: time.Now().Unix(), Type: updateGroupTypeRotateKey}
	assert.NoError(t, me.attachGroupKeySecret(meRotates, meState, NilID))
	meFrame, meSig := signUpdateGroup(me, meRotates)
	aliceState, _ := alice.currentGroupState(groupID)
	aliceRotates := &updateGroup{Actor: alice.currentUserID(), Target: groupID, Timestamp: time.Now().Unix() + 1, Type: updateGroupTypeRotateKey}
	assert.NoError(t, alice.attachGroupKeySecret(aliceRotates, aliceState, NilID))
	aliceFrame, aliceSig := signUpdateGroup(alice, aliceRotates)

	// Alice, knowing only her own rotation, seals a message under her intermediate key
	deliverSigned(alice, alice.localDeviceID, aliceFrame, aliceSig, false)
	sealedByAlice := sealFor(t, alice, signedGroupMessage(alice, groupID, "sealed mid-rotation"))

	// Me applies both; Alice's intermediate key is not on Me's canonical chain, but the frame still opens
	deliverSigned(me, me.localDeviceID, meFrame, meSig, false)
	deliverSigned(me, alice.localDeviceID, aliceFrame, aliceSig, false)
	_, ok := openWith(me, sealedByAlice)
	assert.True(t, ok)
}

func TestMailboxWrapKeyIsUniquePerCopyAndBoundToCopyID(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)

	first := sealFor(t, me, signedDM(me, alice.currentUserID(), "first"))
	second := sealFor(t, me, signedDM(me, alice.currentUserID(), "second"))

	assert.Equal(t, first.Mailboxes[0].Label, second.Mailboxes[0].Label, "long-lived mailbox labels stay stable across messages")
	assert.NotEqual(t, first.ID, second.ID)

	// Two copies of the same conversation use distinct wrap keys derived from the copy ID
	dk, ok := me.currentDMKey(alice.currentUserID())
	assert.True(t, ok)
	secret := dk.Key
	assert.False(t, bytes.Equal(mailboxWrapKey(secret, first.ID), mailboxWrapKey(secret, second.ID)))

	// Both open normally, but transplanting WrappedDEK onto a different copy ID fails to unwrap
	_, ok = openWith(alice, first)
	assert.True(t, ok)
	_, ok = openWith(alice, second)
	assert.True(t, ok)

	transplanted := receivesOf(first)[0]
	transplanted.ID = second.ID
	_, err := alice.mailboxIndex().open(transplanted)
	assert.Error(t, err)
}

func TestHostRetentionExpiresOnlyMessagesAndAttachmentsWhileKeepingState(t *testing.T) {
	t.Parallel()
	_, alice, bob, _ := createUsersAndGroups(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), host.localDeviceID)
	disconnectFrom(t, bob, host)

	oldDM := sealForHost(t, alice, signedDM(alice, bob.currentUserID(), "expired"), host)
	freshDM := sealForHost(t, alice, signedDM(alice, bob.currentUserID(), "fresh"), host)
	assert.True(t, oldDM.Expires)
	assert.True(t, freshDM.Expires)

	profileUpdate := &updateUser{SignedContentFrame: wire.SignedContentFrame{ID: NewID(),
		Signer: bob.localDeviceID}, Target: bob.currentUserID(),
		Type:      updateUserTypeUpdateName,
		Data:      []byte("Persistent Name"),
		Timestamp: time.Now().Unix(),
	}
	testCacheSig(profileUpdate.ID, testSignStruct(bob, typeUpdateUser, profileUpdate))
	oldState := sealForHost(t, bob, profileUpdate, host)
	assert.False(t, oldState.Expires)

	// Attachment files expire; profile and group icon files do not
	assert.True(t, bob.copySettingsFor(&file{SignedContentFrame: wire.SignedContentFrame{ID: NewID()}, Type: fileTypeMessageAttachment}).Expires)
	assert.False(t, bob.copySettingsFor(&file{SignedContentFrame: wire.SignedContentFrame{ID: NewID()}, Type: fileTypeUserImage}).Expires)
	assert.False(t, bob.copySettingsFor(&file{SignedContentFrame: wire.SignedContentFrame{ID: NewID()}, Type: fileTypeGroupImage}).Expires)

	for _, ef := range []*encryptedFrame{oldDM, freshDM} {
		payload, _ := msgpack.Marshal(ef)
		host.handleEncryptedFrame(alice.localDeviceID, payload, nil, false)
	}
	statePayload, _ := msgpack.Marshal(oldState)
	host.handleEncryptedFrame(bob.localDeviceID, statePayload, nil, false)

	expiredAt := time.Now().Add(-defaultEncryptedHostRetention - time.Hour).Unix()
	assert.NoError(t, host.database.Model(&encryptedFrame{}).Where("id IN ?", []ID{oldDM.ID, oldState.ID}).Update("saved_at", expiredAt).Error)

	// Store an expired attachment chunk (CanBatchDelete=true), an expired icon chunk (CanBatchDelete=false), and a fresh attachment chunk
	dmLabel := oldDM.Mailboxes[0].Label
	oldAttachHash := hashString(protocolSuite.Hash.Sum([]byte("expired-attachment")))
	oldIconHash := hashString(protocolSuite.Hash.Sum([]byte("persistent-icon")))
	freshAttachHash := hashString(protocolSuite.Hash.Sum([]byte("fresh-attachment")))
	oldAttachPath := host.platform.ConfigDirectory + "/blobs/" + oldAttachHash
	oldIconPath := host.platform.ConfigDirectory + "/blobs/" + oldIconHash
	freshAttachPath := host.platform.ConfigDirectory + "/blobs/" + freshAttachHash
	assert.NoError(t, os.WriteFile(oldAttachPath, []byte("expired-attachment"), 0600))
	assert.NoError(t, os.WriteFile(oldIconPath, []byte("persistent-icon"), 0600))
	assert.NoError(t, os.WriteFile(freshAttachPath, []byte("fresh-attachment"), 0600))

	oldAttachSR := encryptedChunkStorageRequest{
		ID:             NewID(),
		Hash:           oldAttachHash,
		CanBatchDelete: true,
		Source:         bob.localDeviceID,
		Downloaded:     true,
		FullPath:       oldAttachPath,
		OwnerRequested: true,
		RecipientUsers: []encryptedChunkRecipient{{ID: NewID(), Hash: oldAttachHash, Label: dmLabel}},
	}
	oldIconSR := encryptedChunkStorageRequest{
		ID:             NewID(),
		Hash:           oldIconHash,
		CanBatchDelete: false,
		Source:         bob.localDeviceID,
		Downloaded:     true,
		FullPath:       oldIconPath,
		OwnerRequested: true,
		RecipientUsers: []encryptedChunkRecipient{{ID: NewID(), Hash: oldIconHash, Label: dmLabel}},
	}
	freshAttachSR := encryptedChunkStorageRequest{
		ID:             NewID(),
		Hash:           freshAttachHash,
		CanBatchDelete: true,
		Source:         bob.localDeviceID,
		Downloaded:     true,
		FullPath:       freshAttachPath,
		OwnerRequested: true,
		RecipientUsers: []encryptedChunkRecipient{{ID: NewID(), Hash: freshAttachHash, Label: dmLabel}},
	}
	assert.NoError(t, host.database.Create(&oldAttachSR).Error)
	assert.NoError(t, host.database.Create(&oldIconSR).Error)
	assert.NoError(t, host.database.Create(&freshAttachSR).Error)
	assert.NoError(t, host.database.Model(&encryptedChunkStorageRequest{}).Where("id IN ?", []ID{oldAttachSR.ID, oldIconSR.ID}).Update("timestamp", expiredAt).Error)
	for _, h := range []string{oldAttachHash, oldIconHash, freshAttachHash} {
		eco := &encryptedChunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
			Signer: host.localDeviceID}, Hash: h,
			Location: host.localDeviceID,
		}
		testSaveSignedFrame(t, host, eco, testSignStruct(host, typeEncryptedChunkOffer, eco))
	}

	ownerMailboxCountBefore := countWhere(t, host, &ownerMailbox{}, "1 = 1")
	assert.True(t, ownerMailboxCountBefore > 0)

	host.pruneEncryptedDevice()

	// Expired DM is gone, while fresh DM and expired persistent state frame survive
	assert.Equal(t, int64(0), countWhere(t, host, &encryptedFrame{}, "id = ?", oldDM.ID))
	assert.Equal(t, int64(0), countWhere(t, host, &mailboxEntry{}, "encrypted_frame_id = ?", oldDM.ID))
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ?", freshDM.ID))
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ?", oldState.ID))

	// Expired attachment chunk is gone, while expired icon chunk and fresh attachment chunk survive
	assert.Equal(t, int64(0), countWhere(t, host, &encryptedChunkStorageRequest{}, "id = ?", oldAttachSR.ID))
	assert.Equal(t, int64(0), countWhere(t, host, &encryptedChunkOffer{}, "hash = ?", oldAttachHash))
	_, err := os.Stat(oldAttachPath)
	assert.True(t, os.IsNotExist(err))

	assert.Equal(t, int64(1), countWhere(t, host, &encryptedChunkStorageRequest{}, "id = ?", oldIconSR.ID))
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedChunkOffer{}, "hash = ?", oldIconHash))
	_, err = os.Stat(oldIconPath)
	assert.NoError(t, err)

	assert.Equal(t, int64(1), countWhere(t, host, &encryptedChunkStorageRequest{}, "id = ?", freshAttachSR.ID))
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedChunkOffer{}, "hash = ?", freshAttachHash))
	_, err = os.Stat(freshAttachPath)
	assert.NoError(t, err)

	// Long-lived owner mailboxes are not pruned when copies expire
	assert.Equal(t, ownerMailboxCountBefore, countWhere(t, host, &ownerMailbox{}, "1 = 1"))
}

// addUser, groupCreation, and group invites addressed to us carry a sync-mailbox entry on our own encrypted devices so
// an offline sibling device that does not yet know the new contact or group can still bootstrap them from the host.
// Another user's encrypted device never receives our sync mailbox entry.
func TestOfflineSiblingDeviceBootstrapsNewContactsAndGroupsFromOwnersHost(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, alice, _, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)
	waitForGroupKeys(t, alice, groupID, 1)

	mySyncSecret := syncThreadSecret(mustCurrentUser(me).PrivateKEMKey)
	mySyncLabel := mailboxLabel(mySyncSecret)
	siblingSyncOnly := &mailboxIndex{
		byLabel: map[string]mailbox{
			string(mySyncLabel): {Label: mySyncLabel, Secret: mySyncSecret},
		},
	}

	myHost := fakeEncryptedDeviceOf(t, me, me.currentUserID()).deviceID
	alicesHost := fakeEncryptedDeviceOf(t, me, alice.currentUserID()).deviceID

	hasLabel := func(ef *encryptedFrame, want []byte) bool {
		for _, entry := range ef.Mailboxes {
			if bytes.Equal(entry.Label, want) {
				return true
			}
		}
		return false
	}
	openWithSyncOnly := func(ef *encryptedFrame) (frame, bool) {
		for _, er := range receivesOf(ef) {
			if f, err := siblingSyncOnly.open(er); err == nil {
				return f, true
			}
		}
		return frame{}, false
	}

	// 1. addUser: sync entry on our own host, absent on Alice's host
	au := &addUser{ContentFrame: wire.ContentFrame{ID: NewID()}, Xor: xor(me.currentUserID(), alice.currentUserID())}
	auOnMine := me.sealForHost(au, myHost)
	assert.True(t, auOnMine != nil)
	assert.True(t, hasLabel(auOnMine, mySyncLabel))
	opened, ok := openWithSyncOnly(auOnMine)
	assert.True(t, ok)
	assert.Equal(t, au.ID, opened.ID)

	auOnAlices := me.sealForHost(au, alicesHost)
	assert.True(t, auOnAlices != nil)
	assert.False(t, hasLabel(auOnAlices, mySyncLabel))

	// 2. groupCreation: sync entry on our own host, absent on Alice's host
	var gc groupCreation
	assert.NoError(t, me.database.First(&gc, "id = ?", groupID).Error)
	gcOnMine := me.sealForHost(&gc, myHost)
	assert.True(t, gcOnMine != nil)
	assert.True(t, hasLabel(gcOnMine, mySyncLabel))
	opened, ok = openWithSyncOnly(gcOnMine)
	assert.True(t, ok)
	assert.Equal(t, gc.ID, opened.ID)

	gcOnAlices := me.sealForHost(&gc, alicesHost)
	assert.True(t, gcOnAlices != nil)
	assert.False(t, hasLabel(gcOnAlices, mySyncLabel))

	// 3. Invite updateGroup addressed to us: sync entry on our own host, absent on Alice's host
	assert.NoError(t, alice.createGroup(NewGroup{Name: "Alice Group"}))
	var aliceGroup group
	assert.NoError(t, alice.database.First(&aliceGroup, "name = ?", "Alice Group").Error)
	waitForGroupKeys(t, alice, aliceGroup.ID, 1)
	assert.NoError(t, alice.inviteUserToGroup(aliceGroup.ID, me.currentUserID()))

	var invite updateGroup
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var agc groupCreation
		if me.database.Where("target = ? AND type = ?", aliceGroup.ID, updateGroupTypeInviteUser).First(&invite).Error == nil &&
			me.database.First(&agc, "id = ?", aliceGroup.ID).Error == nil &&
			me.database.Select("id").First(&group{}, "id = ?", aliceGroup.ID).Error == nil {
			if gs, err := me.currentGroupState(aliceGroup.ID); err == nil && gs.isInvited(me.currentUserID()) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.NotEqual(t, NilID, invite.ID)
	waitForGroupKeys(t, me, aliceGroup.ID, 1)
	waitForTheNextSecond(t, me, alice)
	assert.NoError(t, me.acceptInvite(aliceGroup.ID))

	inviteOnMine := me.sealForHost(&invite, myHost)
	assert.True(t, inviteOnMine != nil)
	assert.True(t, hasLabel(inviteOnMine, mySyncLabel))
	opened, ok = openWithSyncOnly(inviteOnMine)
	assert.True(t, ok)
	assert.Equal(t, invite.ID, opened.ID)

	inviteOnAlices := me.sealForHost(&invite, alicesHost)
	assert.True(t, inviteOnAlices != nil)
	assert.False(t, hasLabel(inviteOnAlices, mySyncLabel))
}

func TestAHostLearnsAboutNewConversationsWithoutReconnecting(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	bob := newBounceUser("Bob")
	t.Cleanup(bob.Shutdown)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)

	// With no contacts and no groups Bob can only read his sync mailbox; a new contact adds a DM mailbox, and the
	// next peer audit tells the host about it, so frames Alice leaves there are offered without Bob reconnecting
	before := len(host.peerLabels(bob.localDeviceID))
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	introduce(t, bob, alice)
	bob.refreshMailboxRequests()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(host.peerLabels(bob.localDeviceID)) <= before {
		time.Sleep(25 * time.Millisecond)
	}
	after := host.peerLabels(bob.localDeviceID)
	assert.True(t, len(after) > before)
	dk, ok := bob.currentDMKey(alice.currentUserID())
	assert.True(t, ok)
	assert.True(t, after[string(mailboxLabel(dk.Key))])

	// Nothing changed since, so another audit sends nothing
	bob.refreshMailboxRequests()
	bob.encryptedHost.mailboxRequestDigestsMutex.Lock()
	gotDigest := bob.encryptedHost.mailboxRequestDigests[host.localDeviceID]
	bob.encryptedHost.mailboxRequestDigestsMutex.Unlock()
	assert.Equal(t, bob.mailboxIndex().digest(), gotDigest)
}

func mustCurrentUser(b *Bounce) user {
	u, _ := b.currentUser()
	return u
}

func TestAHostKeepsOnlyTheNewestDraftOfAThread(t *testing.T) {
	t.Parallel()
	_, alice, bob, groupID := createUsersAndGroups(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)

	store := func(br broadcastable) *encryptedFrame {
		ef := sealForHost(t, bob, br, host)
		payload, _ := msgpack.Marshal(ef)
		host.handleEncryptedFrame(bob.localDeviceID, payload, nil, false)
		return ef
	}
	held := func(ef *encryptedFrame) bool {
		var n int64
		host.database.Model(&encryptedFrame{}).Where("id = ?", ef.ID).Count(&n)
		return n == 1
	}

	// Bob types in his thread with Alice from two devices that were not online at the same time; the host hears
	// the versions out of order and keeps the newest, whichever arrived first
	thread := alice.currentUserID()
	now := time.Now().Unix()
	second := store(signedDraft(bob, thread, "hello al", now+10))
	first := store(signedDraft(bob, thread, "hello", now))
	assert.True(t, held(second))
	assert.False(t, held(first), "an older version arriving late is dropped")
	third := store(signedDraft(bob, thread, "hello alice", now+20))
	assert.True(t, held(third))
	assert.False(t, held(second), "a newer version replaces the one held")

	// A draft in another thread has its own slot, and the two slots say nothing about which threads they are
	other := store(signedDraft(bob, groupID, "group draft", now))
	assert.True(t, held(other))
	assert.True(t, held(third))
	assert.NotEqual(t, third.Slot, other.Slot)

	// Sending the message clears the draft with an empty one, which stays until the next draft replaces it so that
	// a device offline for a long time still learns the thread was cleared
	cleared := store(signedDraft(bob, thread, "", now+30))
	assert.True(t, held(cleared))
	assert.False(t, held(third))
	var stored encryptedFrame
	assert.NoError(t, host.database.First(&stored, "id = ?", cleared.ID).Error)
	assert.Equal(t, int64(0), stored.DeleteAt)

	// Every other frame carries a random slot, so nothing marks drafts out and nothing ever replaces a message
	message := store(signedDM(bob, alice.currentUserID(), "sent"))
	again := store(signedDM(bob, alice.currentUserID(), "sent again"))
	assert.Equal(t, slotSize, len(message.Slot))
	assert.NotEqual(t, message.Slot, again.Slot)
	assert.True(t, held(message))
	assert.True(t, held(again))
}

func TestStrangersCannotUseAHostAsADeadDrop(t *testing.T) {
	t.Parallel()
	_, _, bob, _ := createUsersAndGroups(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)

	randomLabel := make([]byte, mailboxLabelSize)
	rand.Read(randomLabel)
	randomTag := make([]byte, mailboxTagSize)
	rand.Read(randomTag)
	strangerPeer := NewID()
	stranger := encryptedFrame{ID: NewID(), Payload: []byte("junk"), Slot: randomSlot(), Mailboxes: []mailboxEntry{{Label: randomLabel, Tag: randomTag, WrappedDEK: []byte("junk")}}}
	payload, _ := msgpack.Marshal(stranger)
	host.handleEncryptedFrame(strangerPeer, payload, nil, false)
	var n int64
	host.database.Model(&encryptedFrame{}).Where("id = ?", stranger.ID).Count(&n)
	assert.Equal(t, int64(0), n, "a frame addressed to nobody the owner can read is refused")

	// The same stranger may leave a frame in one of the owner's mailboxes - that is how contacts the host has never
	// met deliver to the owner - and it lands in the untrusted tier
	var owners ownerMailbox
	assert.NoError(t, host.database.First(&owners).Error)
	rand.Read(randomTag)
	forOwner := encryptedFrame{ID: NewID(), Payload: []byte("junk"), Slot: randomSlot(), Mailboxes: []mailboxEntry{{Label: owners.Label, Tag: randomTag, WrappedDEK: []byte("junk")}}}
	payload, _ = msgpack.Marshal(forOwner)
	host.handleEncryptedFrame(strangerPeer, payload, nil, false)
	var stored encryptedFrame
	assert.NoError(t, host.database.First(&stored, "id = ?", forOwner.ID).Error)
	assert.False(t, stored.FromOwner)
}

func TestAFrameRelayedByTwoDevicesIsStoredOnce(t *testing.T) {
	t.Parallel()
	_, alice, bob, _ := createUsersAndGroups(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), host.localDeviceID)

	// Alice seals her message for Bob's host; Bob, having received it directly, relays it to his host as well.
	// The two copies have different IDs, different DEKs and different wraps, but their mailbox entries carry the
	// same tag.
	dm := signedDM(alice, bob.currentUserID(), "once is enough")
	fromAlice := sealForHost(t, alice, dm, host)
	deliverStored(bob, alice.localDeviceID, alice, dm, false)
	fromBob := sealForHost(t, bob, dm, host)
	assert.NotEqual(t, fromAlice.ID, fromBob.ID)
	assert.Equal(t, 1, len(fromAlice.Mailboxes))
	assert.Equal(t, 1, len(fromBob.Mailboxes))
	assert.Equal(t, fromAlice.Mailboxes[0].Tag, fromBob.Mailboxes[0].Tag)
	assert.NotEqual(t, fromAlice.Mailboxes[0].WrappedDEK, fromBob.Mailboxes[0].WrappedDEK)

	for _, ef := range []*encryptedFrame{fromAlice, fromBob} {
		payload, _ := msgpack.Marshal(ef)
		host.handleEncryptedFrame(bob.localDeviceID, payload, nil, false)
	}
	// The host also holds Bob's own history, so look only for this frame's tag: one entry, on Alice's copy
	var withTag []mailboxEntry
	host.database.Where("tag = ?", fromAlice.Mailboxes[0].Tag).Find(&withTag)
	assert.Equal(t, 1, len(withTag))
	assert.Equal(t, fromAlice.ID, withTag[0].EncryptedFrameID)
	var n int64
	host.database.Model(&encryptedFrame{}).Where("id = ?", fromBob.ID).Count(&n)
	assert.Equal(t, int64(0), n)

	// The host remembers that the relayer holds the copy it kept, so it will not offer it back
	var dr deliveryRecord
	assert.NoError(t, host.database.Where("destination = ? AND frame_id = ?", bob.localDeviceID, fromAlice.ID).First(&dr).Error)
}

func TestClearingHistoryDeletesCopiesSavedBeforeTimestampOnTheHost(t *testing.T) {
	t.Parallel()
	_, alice, bob, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, alice, groupID, 1)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), host.localDeviceID)
	sever(t, bob, host)

	// Alice and Bob exchange messages stored on Bob's host, alongside a group message of Alice's
	store := func(sender *Bounce, br broadcastable) ID {
		ef := sealForHost(t, sender, br, host)
		payload, _ := msgpack.Marshal(ef)
		host.handleEncryptedFrame(sender.localDeviceID, payload, nil, false)
		return ef.ID
	}
	held := func(copyID ID) bool {
		var n int64
		assert.NoError(t, host.database.Model(&encryptedFrame{}).Where("id = ?", copyID).Count(&n).Error)
		return n == 1
	}
	one := signedDM(alice, bob.currentUserID(), "one")
	two := signedDM(bob, alice.currentUserID(), "two")
	afterClear := signedDM(alice, bob.currentUserID(), "after clear")
	chatter := signedGroupMessage(alice, groupID, "group chatter")
	oneCopy := store(alice, one)
	twoCopy := store(bob, two)
	afterClearCopy := store(alice, afterClear)
	chatterCopy := store(alice, chatter)
	assert.True(t, held(oneCopy) && held(twoCopy) && held(afterClearCopy) && held(chatterCopy))

	// Place the first two DM copies before the clear timestamp and the third after it, all in the same mailbox
	clearAt := time.Now().Unix()
	assert.NoError(t, host.database.Model(&encryptedFrame{}).Where("id IN ?", []ID{oneCopy, twoCopy, chatterCopy}).Update("saved_at", clearAt-10).Error)
	assert.NoError(t, host.database.Model(&encryptedFrame{}).Where("id = ?", afterClearCopy).Update("saved_at", clearAt+10).Error)

	// Alice can open all four (the host also holds Bob's own history, some of it shared with her)
	openable := idsOf(framesOpenableBy(t, host, alice))
	for _, id := range []ID{one.ID, two.ID, afterClear.ID, chatter.ID} {
		assert.True(t, openable[id])
	}

	// Bob clears the DM conversation up to clearAt: the host is told which mailboxes to drop up to that timestamp,
	// not which conversation
	clear := encryptedClearBefore{
		ID:        NewID(),
		Timestamp: clearAt,
		Labels:    bob.clearLabelsForThread(xor(bob.currentUserID(), alice.currentUserID())),
	}
	assert.True(t, len(clear.Labels) > 0)

	payload, _ := msgpack.Marshal(clear)
	host.handleEncryptedClearBefore(bob.localDeviceID, payload, nil, false)

	assert.False(t, held(oneCopy))
	assert.False(t, held(twoCopy))
	assert.True(t, held(afterClearCopy), "a newer copy in the same mailbox survives")
	assert.True(t, held(chatterCopy), "the group conversation was not cleared")
	assert.Equal(t, int64(0), countWhere(t, host, &mailboxEntry{}, "encrypted_frame_id IN ?", []ID{oneCopy, twoCopy}))
	assert.Equal(t, int64(1), countWhere(t, host, &mailboxEntry{}, "encrypted_frame_id = ?", afterClearCopy))
}

func idsOf(frames []frame) map[ID]bool {
	ids := map[ID]bool{}
	for _, f := range frames {
		ids[f.ID] = true
	}
	return ids
}

// framesOpenableBy returns, opened, every frame on a host that reader holds a mailbox for
func framesOpenableBy(t *testing.T, host *Bounce, reader *Bounce) []frame {
	t.Helper()
	var stored []encryptedFrame
	assert.NoError(t, host.database.Preload("Mailboxes").Find(&stored).Error)
	opened := []frame{}
	for i := range stored {
		if f, ok := openWith(reader, &stored[i]); ok {
			opened = append(opened, f)
		}
	}
	return opened
}

// waitForStoredCopyOf waits until a host holds a copy of a frame that reader can open, and returns the host's row
func waitForStoredCopyOf(t *testing.T, host *Bounce, reader *Bounce, id ID) encryptedFrame {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var stored []encryptedFrame
		host.database.Preload("Mailboxes").Find(&stored)
		for i := range stored {
			if f, ok := openWith(reader, &stored[i]); ok && f.ID == id {
				return stored[i]
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("host never stored a copy of %s", id)
	return encryptedFrame{}
}

// connectUsers sets up two users as contacts on the test network and returns them
func connectUsers(t *testing.T) (*Bounce, *Bounce) {
	t.Helper()
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	bob := newBounceUser("Bob")
	t.Cleanup(bob.Shutdown)
	introduce(t, alice, bob)
	return alice, bob
}

func TestTheHostStoresNothingThatNamesAnyone(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	alice, bob := connectUsers(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), host.localDeviceID)
	connectTo(t, alice, host.localDeviceID)

	// Bob stays connected to his host but not to Alice, so the only copy on the host is the one Alice sealed.
	disconnectFrom(t, bob, alice)
	assert.NoError(t, alice.sendDirectMessage(bob.currentUserID(), "stored on bob's host", nil, NilID))
	var dm directMessage
	assert.NoError(t, alice.database.First(&dm, "text = ?", "stored on bob's host").Error)
	stored := waitForStoredCopyOf(t, host, bob, dm.ID)
	aliceUser, _ := alice.currentUser()
	bobUser, _ := bob.currentUser()
	threadID := xor(aliceUser.ID, bobUser.ID)

	// The host's row: a random ID, ciphertext, and one mailbox, the DM's; Alice's sync copy only goes to her own
	// hosts
	assert.NotEqual(t, dm.ID, stored.ID)
	assert.Equal(t, 1, len(stored.Mailboxes))
	everything := append([]byte{}, stored.Payload...)
	for _, entry := range stored.Mailboxes {
		everything = append(everything, entry.Label...)
		everything = append(everything, entry.Tag...)
		everything = append(everything, entry.WrappedDEK...)
	}
	for name, secret := range map[string][]byte{
		"alice's public key": aliceUser.PublicKEMKey,
		"bob's public key":   bobUser.PublicKEMKey,
		"the frame's id":     dm.ID[:],
		"the conversation":   threadID[:],
		"the text":           []byte("stored on bob's host"),
	} {
		assert.False(t, bytes.Contains(everything, secret), "host row must not contain %s", name)
	}

	// Nor does the schema have anywhere to put a type, a timestamp, a conversation, or a recipient key
	var columns []struct{ Name string }
	host.database.Raw("SELECT name FROM pragma_table_info('encrypted_frames')").Scan(&columns)
	for _, c := range columns {
		assert.NotEqual(t, "type", c.Name)
		assert.NotEqual(t, "timestamp", c.Name)
		assert.NotEqual(t, "batch_delete_key", c.Name)
	}
	host.database.Raw("SELECT name FROM pragma_table_info('mailbox_entries')").Scan(&columns)
	for _, c := range columns {
		assert.NotEqual(t, "public_key", c.Name)
		assert.NotEqual(t, "encrypter_key", c.Name)
	}
	for _, table := range []string{"encrypted_chunk_storage_requests", "encrypted_chunk_recipients"} {
		host.database.Raw("SELECT name FROM pragma_table_info(?)", table).Scan(&columns)
		assert.True(t, len(columns) > 0)
		for _, c := range columns {
			assert.NotEqual(t, "batch_delete_key", c.Name, "a stored chunk must not name its conversation")
			assert.NotEqual(t, "public_key", c.Name)
		}
	}

	// Bob is connected and asked for his mailboxes, so the host pushed the copy to him; he opened it, acked the
	// host's ID for it, and the host recorded the delivery
	deadline := time.Now().Add(5 * time.Second)
	delivered := false
	for time.Now().Before(deadline) {
		var dr deliveryRecord
		if host.database.Where("destination = ? AND frame_id = ? AND frame_type = ?", bob.localDeviceID, stored.ID, typeEncryptedFrame).First(&dr).Error == nil {
			delivered = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !delivered {
		var stillThere, bobHasDM int64
		host.database.Model(&encryptedFrame{}).Where("id = ?", stored.ID).Count(&stillThere)
		bob.database.Model(&directMessage{}).Where("id = ?", dm.ID).Count(&bobHasDM)
		t.Fatalf("host never recorded delivery of %s to bob (storedStillExists=%d bobHasDM=%d hostSockets=%d bobSockets=%d)",
			stored.ID.String()[:8], stillThere, bobHasDM,
			host.getRemoteDevice(bob.localDeviceID).ConnectedSockets(),
			bob.getRemoteDevice(host.localDeviceID).ConnectedSockets())
	}
}

func TestAnOfflineOwnerReceivesThroughTheHostAfterReconnecting(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	alice, bob := connectUsers(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), host.localDeviceID)
	connectTo(t, alice, host.localDeviceID)

	// Bob drops off the network: no connection to Alice, none to his host
	disconnectFrom(t, bob, alice)
	disconnectFrom(t, bob, host)

	// Alice writes to him; only the host can take it
	assert.NoError(t, alice.sendDirectMessage(bob.currentUserID(), "read this later", nil, NilID))
	var dm directMessage
	assert.NoError(t, alice.database.First(&dm, "text = ?", "read this later").Error)
	stored := waitForStoredCopyOf(t, host, alice, dm.ID)
	var n int64
	bob.database.Model(&directMessage{}).Where("text = ?", "read this later").Count(&n)
	assert.Equal(t, int64(0), n, "bob has not received it yet")

	// Bob comes back and connects to his host only.  The host challenges him, he answers with his mailboxes, the
	// host offers the copy by its opaque ID, he requests it, opens it, and acks the host's ID.
	connectTo(t, bob, host.localDeviceID)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		bob.database.Model(&directMessage{}).Where("text = ?", "read this later").Count(&n)
		if n == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, int64(1), n, "bob received the message through his host")

	var dr deliveryRecord
	var drErr error
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		drErr = host.database.Where("destination = ? AND frame_id = ? AND frame_type = ?", bob.localDeviceID, stored.ID, typeEncryptedFrame).First(&dr).Error
		if drErr == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.NoError(t, drErr)
}

// opaque hides a frame's concrete type, the way a frame known only by its type and payload would arrive
type opaque struct{ broadcastable }

func (o opaque) RawPayload() []byte { return marshalPayload(o.broadcastable) }

// The update that replaces a user's keys must not be readable with the key it replaces, so it is sealed to the
// A re-key frame carries the new user keySet ML-KEM-wrapped individually for each unrevoked sibling device, and is
// sealed into our sync mailboxes (including prior keys' sync mailboxes so offline siblings can pull it) on our own
// hosts only.  A revoked device reading the old sync mailbox still cannot decapsulate the new user keys.
func TestAReKeyFrameIsWrappedPerDeviceAndSealedToSyncMailboxes(t *testing.T) {
	t.Parallel()
	me, _, _, _ := createUsersAndGroups(t)

	// Give me a legitimate sibling device and a revoked device, each with its own KEM keypair
	siblingGen, siblingPub, siblingPriv, err := generateKEMKey()
	assert.NoError(t, err)
	sibling := introducedByBounce(me.currentUserID(), me, bnc01NewOnion(), time.Now().Unix())
	sibling.KEMGeneration = siblingGen
	sibling.PublicKEMKey = siblingPub
	assert.NoError(t, me.database.Create(&sibling).Error)

	revokedGen, revokedPub, revokedPriv, err := generateKEMKey()
	assert.NoError(t, err)
	revoked := introducedByBounce(me.currentUserID(), me, bnc01NewOnion(), time.Now().Unix())
	revoked.KEMGeneration = revokedGen
	revoked.PublicKEMKey = revokedPub
	assert.NoError(t, me.database.Create(&revoked).Error)
	assert.NoError(t, me.database.Model(&revoked).Update("revoked_at", time.Now().Unix()).Error)

	myDevice, ok := me.getDeviceByID(me.localDeviceID)
	assert.True(t, ok)
	assert.True(t, len(myDevice.PrivateKEMKey) > 0)

	// Roll the keys in a later second than the profile got its first ones
	waitForTheNextSecond(t, me)
	before := mustCurrentUser(me)
	assert.NoError(t, me.rollKeys())
	var reKey updateUser
	assert.NoError(t, me.database.Where("target = ? AND type = ?", me.currentUserID(), updateUserTypeReplaceKeys).Order("timestamp desc").First(&reKey).Error)
	after := mustCurrentUser(me)
	assert.NotEqual(t, before.PrivateKEMKey, after.PrivateKEMKey)

	// It is recognised as a re-key whether we hold the update itself or only its signed payload
	isReKey, err := me.replacesUserKeys(&reKey)
	assert.NoError(t, err)
	assert.True(t, isReKey)
	isReKey, err = me.replacesUserKeys(opaque{&reKey})
	assert.NoError(t, err)
	assert.True(t, isReKey, "the payload of an update user is a signed container, which has to be unpacked to see its type")

	// Sealed for one of our own hosts, it sits in our sync mailboxes (including the old user key's sync mailbox so
	// an offline sibling holding only the old user key can fetch it).
	oldSync := syncThreadSecret(before.PrivateKEMKey)
	myHostOne := fakeEncryptedDeviceOf(t, me, me.currentUserID()).deviceID
	myHostTwo := fakeEncryptedDeviceOf(t, me, me.currentUserID()).deviceID
	for _, frame := range []broadcastable{&reKey, opaque{&reKey}} {
		ef := me.sealForHost(frame, myHostOne)
		assert.True(t, ef != nil)
		mb := mailbox{Label: mailboxLabel(oldSync), Secret: oldSync}
		index := &mailboxIndex{byLabel: map[string]mailbox{string(mb.Label): mb}}
		var opened frameResult
		found := false
		for _, er := range receivesOf(ef) {
			if fr, err := index.open(er); err == nil {
				opened = frameResult{id: fr.ID, frameType: fr.Type}
				found = true
				break
			}
		}
		assert.True(t, found, "an offline sibling holding the old sync mailbox must be able to pull the re-key frame")
		assert.Equal(t, reKey.ID, opened.id)
		assert.Equal(t, typeUpdateUser, opened.frameType)
	}

	// The legitimate sibling decapsulates the new user keys; the revoked device cannot
	unwrapped, ok := unwrapKeySetForDevice(reKey.Data, sibling.ID, siblingGen, siblingPriv)
	assert.True(t, ok, "unrevoked sibling device must decapsulate the new user keySet")
	assert.Equal(t, after.KEMGeneration, unwrapped.KEMGeneration)
	assert.Equal(t, after.PrivateKEMKey, unwrapped.PrivateKEMKey)
	assert.Equal(t, after.PrivateSigningKey, unwrapped.PrivateSigningKey)

	_, revokedOK := unwrapKeySetForDevice(reKey.Data, revoked.ID, revokedGen, revokedPriv)
	assert.False(t, revokedOK, "revoked device must not be able to decapsulate the new user keySet")

	// Every host gets a copy of its own, so two hosts cannot tell they hold the same frame
	one := me.sealForHost(&reKey, myHostOne)
	other := me.sealForHost(&reKey, myHostTwo)
	assert.NotEqual(t, one.ID, other.ID)
	assert.NotEqual(t, one.Payload, other.Payload)
}

type frameResult struct {
	id        ID
	frameType uint16
}

// Frames scoped to a user's own devices never leave for anyone else's host, and a host hands a copy only to a peer
// that named a mailbox it is in.  Together these are what the sync scope guard is to a plain reference request.
func TestSyncFramesStayOnTheirOwnersHostsAndCopiesGoOnlyToTheirReaders(t *testing.T) {
	t.Parallel()
	_, alice, bob, _ := createUsersAndGroups(t)
	bobsHost, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, bobsHost, key)
	waitForOwnerMailboxes(t, bobsHost)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), bobsHost.localDeviceID)

	// A draft is sync scoped.  Alice has nothing to seal it to on Bob's host, and seals it for one of her own.
	draftOfAlices := signedDraft(alice, bob.currentUserID(), "not for bob's host", time.Now().Unix())
	assert.Equal(t, scopeSync, draftOfAlices.getScope(alice.currentUserID()))
	_, err := alice.hostSecretsFor(draftOfAlices, bobsHost.localDeviceID)
	assert.Equal(t, errNothingToSealTo, err)
	assert.True(t, alice.sealForHost(withTestSignature(alice, draftOfAlices), bobsHost.localDeviceID) == nil)
	alicesHost := fakeEncryptedDeviceOf(t, alice, alice.currentUserID())
	assert.True(t, alice.sealForHost(withTestSignature(alice, draftOfAlices), alicesHost.deviceID) != nil)

	// Bob's own draft, on his host, is in his sync mailbox.  Alice has asked that host for every mailbox she can
	// read, and is neither offered the copy nor served it if she asks for it by ID.
	draftOfBobs := signedDraft(bob, alice.currentUserID(), "bob's own", time.Now().Unix())
	ef := sealForHost(t, bob, draftOfBobs, bobsHost)
	payload, _ := msgpack.Marshal(ef)
	bobsHost.handleEncryptedFrame(bob.localDeviceID, payload, nil, false)
	assert.Equal(t, int64(1), countWhere(t, bobsHost, &encryptedFrame{}, "id = ?", ef.ID))

	request, _ := msgpack.Marshal(mailboxRequest{Labels: alice.mailboxIndex().labels()})
	bobsHost.handleMailboxRequest(alice.localDeviceID, request, nil, false)
	for _, reference := range bobsHost.hostOfferFor(alice.localDeviceID).References {
		assert.NotEqual(t, ef.ID, reference.FrameID)
	}
	served := bobsHost.generateEncryptedCatchUpFor(alice.localDeviceID, referenceRequest{References: []frameReference{{FrameID: ef.ID, Type: typeEncryptedFrame}}})
	assert.Equal(t, 0, len(served.Frames))

	// Bob's own device is offered it and served it
	offered := false
	for _, reference := range bobsHost.hostOfferFor(bob.localDeviceID).References {
		offered = offered || reference.FrameID == ef.ID
	}
	assert.True(t, offered || bobsHost.frameIsDeliveredTo(ef.ID, typeEncryptedFrame, bob.localDeviceID))
	served = bobsHost.generateEncryptedCatchUpFor(bob.localDeviceID, referenceRequest{References: []frameReference{{FrameID: ef.ID, Type: typeEncryptedFrame}}})
	assert.Equal(t, 1, len(served.Frames))
}

// A frame of ours for everyone we know, such as a new profile name, is sealed to every group we are in and to the DM
// of each user we know who is in none of them.  A group's key reaches all of its members through one mailbox, so
// everyone is reached however many there are, and in the same mailboxes every time the frame is sealed.
func TestAFrameForEveryoneWeKnowIsSealedToOurGroupsAndToTheUsersOutsideThem(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, member := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, member, groupID, 1)
	}

	// Sixteen users who know me and share no group with me.  With the two in the group that is more than the
	// fifteen users a frame was sealed to before, who were drawn at random each time.
	outsiders := []*Bounce{}
	for i := 0; i < 16; i++ {
		outsider := newBounceUser(fmt.Sprintf("Outsider %02d", i))
		t.Cleanup(outsider.Shutdown)
		meUser := mustCurrentUser(me)
		outsiderUser := mustCurrentUser(outsider)
		me.attachUserUpdates(&meUser)
		me.attachUserDeviceListeners(&meUser)
		outsider.attachUserUpdates(&outsiderUser)
		outsider.attachUserDeviceListeners(&outsiderUser)
		var mine, theirs user
		encoded, _ := msgpack.Marshal(meUser)
		assert.NoError(t, msgpack.Unmarshal(encoded, &mine))
		encoded, _ = msgpack.Marshal(outsiderUser)
		assert.NoError(t, msgpack.Unmarshal(encoded, &theirs))
		seedCarriedUser(t, outsider, mine)
		seedCarriedUser(t, me, theirs)
		outsider.applyCarriedUserUpdates(NilID, mine)
		me.applyCarriedUserUpdates(NilID, theirs)
		secret, _ := newDMSecret()
		epoch := NewID()
		ts := me.nowUnix() - 4
		thread := xor(meUser.ID, outsiderUser.ID)
		me.storeDMKey(thread, epoch, secret, ts)
		outsider.storeDMKey(thread, epoch, secret, ts)
		outsiders = append(outsiders, outsider)
	}
	assert.Equal(t, 3+len(outsiders), len(me.getUsersInGlobalScope(me.currentUserID())), "nobody I know is left out of scope")

	assert.NoError(t, me.updateProfileName("A New Name"))
	var renamed updateUser
	assert.NoError(t, me.database.Where("target = ? AND type = ?", me.currentUserID(), updateUserTypeUpdateName).First(&renamed).Error)
	labelsOf := func(ef *encryptedFrame) []string {
		labels := []string{}
		for _, entry := range ef.Mailboxes {
			labels = append(labels, string(entry.Label))
		}
		sort.Strings(labels)
		return labels
	}
	group, ok := me.currentGroupKey(groupID)
	assert.True(t, ok)
	groupLabel := string(mailboxLabel(group.Key))

	// On an encrypted device of my own it is in the group's mailbox and in one for each user outside the group,
	// and every one of them can open it
	myHostOne := fakeEncryptedDeviceOf(t, me, me.currentUserID()).deviceID
	myHostTwo := fakeEncryptedDeviceOf(t, me, me.currentUserID()).deviceID
	onMine := me.sealForHost(&renamed, myHostOne)
	assert.True(t, onMine != nil)
	assert.Equal(t, 1+len(outsiders), len(onMine.Mailboxes))
	assert.True(t, slices.Contains(labelsOf(onMine), groupLabel), "the group's mailbox is one of them")
	for _, reader := range append([]*Bounce{alice, bob}, outsiders...) {
		opened, ok := openWith(reader, onMine)
		assert.True(t, ok, "everyone I know can open it")
		assert.Equal(t, renamed.ID, opened.ID)
	}

	// Sealed again it is in the same mailboxes: nobody is drawn
	again := me.sealForHost(&renamed, myHostTwo)
	assert.True(t, again != nil)
	assert.Equal(t, labelsOf(onMine), labelsOf(again))

	// On the device of someone in the group it is in the group's mailbox and no other, and on the device of someone
	// outside it, in the DM we share and no other
	onAlices := me.sealForHost(&renamed, fakeEncryptedDeviceOf(t, me, alice.currentUserID()).deviceID)
	assert.True(t, onAlices != nil)
	assert.Equal(t, []string{groupLabel}, labelsOf(onAlices))
	onAnOutsiders := me.sealForHost(&renamed, fakeEncryptedDeviceOf(t, me, outsiders[0].currentUserID()).deviceID)
	assert.True(t, onAnOutsiders != nil)
	assert.Equal(t, 1, len(onAnOutsiders.Mailboxes))
	_, ok = openWith(outsiders[0], onAnOutsiders)
	assert.True(t, ok)
	_, ok = openWith(alice, onAnOutsiders)
	assert.False(t, ok, "the DM with an outsider is not a mailbox anyone in the group can read")
	_, ok = openWith(outsiders[1], onAnOutsiders)
	assert.False(t, ok)
}

// An encrypted device is acked by the IDs of the copies it serves.  A handler that turns away the frame inside a
// copy acks the peer that handed it over, so that the peer stops offering it, and when that peer is an encrypted
// device there is nothing to say: the ID and type of the frame are what it must not learn.
func TestAFrameFromAnEncryptedDeviceIsNeverAckedByItsOwnID(t *testing.T) {
	t.Parallel()
	me, _, _, _ := createUsersAndGroups(t)
	host := fakeEncryptedDeviceOf(t, me, me.currentUserID())
	conn := dialTestPeer(t, host, me.network.Address())

	// I am typing in a thread, and my encrypted device serves me an older draft of it, which the draft handler turns
	// away with an ack to whoever sent it
	thread := NewID()
	me.UpdateDraft(thread, "what I am typing now")
	drainActions(t, me)
	older := signedDraft(me, thread, "what I typed a minute ago", time.Now().Unix()-60)
	served := receivesOf(sealFor(t, me, older))
	assert.Equal(t, 1, len(served))
	assert.NoError(t, writeFrame(conn, typeEncryptedCatchUp, marshalPayload((&encryptedCatchUp{Frames: served})), 0, nil))

	namesTheDraft := func(frameType uint16, payload []byte) bool {
		if frameType != typeAck {
			return false
		}
		var a ack
		assert.NoError(t, msgpack.Unmarshal(payload, &a))
		for _, reference := range a.References {
			if reference.FrameID == older.ID || reference.Type == typeDraft {
				return true
			}
		}
		return false
	}

	// Nothing I say names the draft: not before I ask the device what else it has, which is the last thing the catch
	// up has me send, and not in the moments after
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		frameType, payload, _, _, err := readFrame(conn, true)
		assert.NoError(t, err, "the catch up was never answered")
		assert.False(t, namesTheDraft(frameType, payload), "the encrypted device was told the ID or type of a frame it stored")
		if frameType == typeRequestECRO {
			break
		}
	}
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for {
		frameType, payload, _, _, err := readFrame(conn, true)
		if err != nil {
			break
		}
		assert.False(t, namesTheDraft(frameType, payload), "the encrypted device was told the ID or type of a frame it stored")
	}
}

// A key-rotating group update must be sealed under the key active just before it, so an offline member holding K_0
// can open the update that introduces K_1, derive K_1, refresh their mailboxes, and open subsequent messages sealed
// under K_1 — while the removed member learns they were removed via K_0 and cannot open anything sealed under K_1.
func TestAnOfflineMemberReceivesAGroupRotationAndFollowUpMessageThroughAHost(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, alice, bob, groupID := createUsersAndGroups(t)
	for _, b := range []*Bounce{me, alice, bob} {
		waitForGroupKeys(t, b, groupID, 1)
	}

	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, me, host, key)
	waitForOwnerMailboxes(t, host)
	waitForUserToKnowEncryptedDevice(t, alice, me.currentUserID(), host.localDeviceID)
	waitForUserToKnowEncryptedDevice(t, bob, me.currentUserID(), host.localDeviceID)

	// Alice and Bob go completely offline while Me removes Bob (rotating K_0 -> K_1) and sends a follow-up message
	disconnectFrom(t, me, alice)
	disconnectFrom(t, me, bob)
	disconnectFrom(t, alice, bob)
	disconnectFrom(t, alice, host)
	disconnectFrom(t, bob, host)

	assert.NoError(t, me.removeUserFromGroup(groupID, bob.currentUserID()))
	waitForGroupKeys(t, me, groupID, 2)
	assert.NoError(t, me.sendGroupMessage(groupID, "after bob was removed", nil, NilID))

	// Wait until both the removal update and the follow-up message have been stored on Me's host
	var removal updateGroup
	assert.NoError(t, me.database.Where("target = ? AND type = ?", groupID, updateGroupTypeRemoveUser).First(&removal).Error)
	var gm groupMessage
	assert.NoError(t, me.database.First(&gm, "text = ?", "after bob was removed").Error)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if me.frameIsDeliveredTo(removal.ID, typeUpdateGroup, host.localDeviceID) &&
			me.frameIsDeliveredTo(gm.ID, typeGroupMessage, host.localDeviceID) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.True(t, me.frameIsDeliveredTo(removal.ID, typeUpdateGroup, host.localDeviceID))
	assert.True(t, me.frameIsDeliveredTo(gm.ID, typeGroupMessage, host.localDeviceID))

	// Me goes offline; Alice connects ONLY to Me's host
	disconnectFrom(t, me, host)
	connectTo(t, alice, host.localDeviceID)

	// Alice must receive the removal under K_0, derive K_1, refresh her mailboxes, and receive the follow-up message
	alicesKeys := waitForGroupKeys(t, alice, groupID, 2)
	assert.True(t, sameKeys(me.groupKeyChain(groupID), alicesKeys))
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && countWhere(t, alice, &groupMessage{}, "id = ?", gm.ID) == 0 {
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, int64(1), countWhere(t, alice, &groupMessage{}, "id = ?", gm.ID), "offline member must receive follow-up message after rotation through host")

	// Bob connects ONLY to Me's host: he receives the removal under K_0, cannot derive K_1, and never gets the message
	connectTo(t, bob, host.localDeviceID)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if countWhere(t, bob, &updateGroup{}, "id = ?", removal.ID) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, int64(1), countWhere(t, bob, &updateGroup{}, "id = ?", removal.ID), "removed member must receive removal through host")
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(bob.groupKeyChain(groupID)) > 0 {
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, 0, len(bob.groupKeyChain(groupID)), "removed member's group keys must be cleared upon applying removal")
	assert.Equal(t, int64(0), countWhere(t, bob, &groupMessage{}, "id = ?", gm.ID), "removed member must not receive messages sealed under K_1")
}

// An offline user invited to a group does not yet hold the group's key chain.  They must still receive the invite
// and group creation through an encrypted device — both through their own encrypted device and through the inviter's
// encrypted device (where the group creation was already stored under the group key before the invite existed).
func TestAnOfflineUserReceivesAGroupInviteThroughAnEncryptedDevice(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)

	t.Run("via invitees own encrypted device", func(t *testing.T) {
		alice, carol := connectUsers(t)
		hostC, key := newEncryptedDevice(t)
		claimEncryptedDevice(t, carol, hostC, key)
		waitForOwnerMailboxes(t, hostC)
		waitForUserToKnowEncryptedDevice(t, alice, carol.currentUserID(), hostC.localDeviceID)
		connectTo(t, alice, hostC.localDeviceID)

		// Carol goes completely offline while Alice creates a group and invites her
		disconnectFrom(t, alice, carol)
		disconnectFrom(t, carol, hostC)

		assert.NoError(t, alice.createGroup(NewGroup{Name: "Offline Invite Group"}))
		var g group
		assert.NoError(t, alice.database.First(&g, "name = ?", "Offline Invite Group").Error)
		waitForGroupKeys(t, alice, g.ID, 1)
		assert.NoError(t, alice.inviteUserToGroup(g.ID, carol.currentUserID()))

		var invite updateGroup
		assert.NoError(t, alice.database.Where("target = ? AND type = ?", g.ID, updateGroupTypeInviteUser).First(&invite).Error)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if alice.frameIsDeliveredTo(g.ID, typeGroupCreation, hostC.localDeviceID) &&
				alice.frameIsDeliveredTo(invite.ID, typeUpdateGroup, hostC.localDeviceID) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		assert.True(t, alice.frameIsDeliveredTo(g.ID, typeGroupCreation, hostC.localDeviceID), "hostC must accept groupCreation via Carol's DM mailbox")
		assert.True(t, alice.frameIsDeliveredTo(invite.ID, typeUpdateGroup, hostC.localDeviceID), "hostC must accept invite via Carol's DM mailbox")

		// Alice goes offline; Carol connects ONLY to hostC
		disconnectFrom(t, alice, hostC)
		connectTo(t, carol, hostC.localDeviceID)

		carolsKeys := waitForGroupKeys(t, carol, g.ID, 1)
		assert.True(t, sameKeys(alice.groupKeyChain(g.ID), carolsKeys))
		deadline = time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if gs, err := carol.currentGroupState(g.ID); err == nil && gs.isInvited(carol.currentUserID()) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		gs, err := carol.currentGroupState(g.ID)
		assert.NoError(t, err)
		assert.True(t, gs.isInvited(carol.currentUserID()))
	})

	t.Run("via inviters encrypted device", func(t *testing.T) {
		alice, dave := connectUsers(t)
		hostA, key := newEncryptedDevice(t)
		claimEncryptedDevice(t, alice, hostA, key)
		waitForOwnerMailboxes(t, hostA)
		waitForUserToKnowEncryptedDevice(t, dave, alice.currentUserID(), hostA.localDeviceID)

		// Alice creates the group BEFORE inviting Dave, so groupCreation is stored on hostA under K_0 alone
		assert.NoError(t, alice.createGroup(NewGroup{Name: "Preexisting Group"}))
		var g group
		assert.NoError(t, alice.database.First(&g, "name = ?", "Preexisting Group").Error)
		waitForGroupKeys(t, alice, g.ID, 1)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && !alice.frameIsDeliveredTo(g.ID, typeGroupCreation, hostA.localDeviceID) {
			time.Sleep(25 * time.Millisecond)
		}
		assert.True(t, alice.frameIsDeliveredTo(g.ID, typeGroupCreation, hostA.localDeviceID))

		// Dave goes offline; Alice invites Dave, the invite reaches hostA, then Alice goes offline
		disconnectFrom(t, alice, dave)
		disconnectFrom(t, dave, hostA)
		assert.NoError(t, alice.inviteUserToGroup(g.ID, dave.currentUserID()))
		var invite updateGroup
		assert.NoError(t, alice.database.Where("target = ? AND type = ?", g.ID, updateGroupTypeInviteUser).First(&invite).Error)
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && !alice.frameIsDeliveredTo(invite.ID, typeUpdateGroup, hostA.localDeviceID) {
			time.Sleep(25 * time.Millisecond)
		}
		assert.True(t, alice.frameIsDeliveredTo(invite.ID, typeUpdateGroup, hostA.localDeviceID))

		// Dave connects ONLY to hostA: he gets the invite via DM, bootstraps K_0, refreshes mailboxes, and gets groupCreation
		disconnectFrom(t, alice, hostA)
		connectTo(t, dave, hostA.localDeviceID)

		deadline = time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if gs, err := dave.currentGroupState(g.ID); err == nil && gs.isInvited(dave.currentUserID()) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		gs, err := dave.currentGroupState(g.ID)
		assert.NoError(t, err)
		assert.True(t, gs.isInvited(dave.currentUserID()))
		assert.True(t, sameKeys(alice.groupKeyChain(g.ID), dave.groupKeyChain(g.ID)))
	})
}

// Clearing a conversation on an encrypted device deletes only ephemeral message/attachment history (Expires == true)
// in that conversation's mailboxes, leaving persistent state frames (profile updates, group creations/updates,
// confirmations, icons) intact; and if an expiring copy sits in multiple mailboxes, clearing one mailbox removes only
// that mailbox's entry while keeping the copy in its other mailboxes.
func TestClearingHistoryPreservesPersistentStateAndOtherMailboxes(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, groupID, 1)
	waitForGroupKeys(t, alice, groupID, 1)
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	introduce(t, me, carol)

	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, me, host, key)
	waitForOwnerMailboxes(t, host)

	// Persistent state frames: profile update (in Group G and DM(me, carol)), group icon file, and confirmation
	profileUpdate := &updateUser{SignedContentFrame: wire.SignedContentFrame{ID: NewID(),
		Signer: me.localDeviceID}, Target: me.currentUserID(),
		Type:      updateUserTypeUpdateName,
		Data:      []byte("New Name"),
		Timestamp: time.Now().Unix(),
	}
	testCacheSig(profileUpdate.ID, testSignStruct(me, typeUpdateUser, profileUpdate))
	efGlobal := sealForHost(t, me, profileUpdate, host)
	assert.False(t, efGlobal.Expires)
	assert.Equal(t, 2, len(efGlobal.Mailboxes))
	efGlobalPayload, _ := msgpack.Marshal(efGlobal)
	host.handleEncryptedFrame(me.localDeviceID, efGlobalPayload, nil, false)

	iconFile := &file{SignedContentFrame: wire.SignedContentFrame{ID: NewID(),
		Signer: me.localDeviceID}, Type: fileTypeUserImage,
		Scope:       scopeGlobal,
		Destination: me.currentUserID(),
		Author:      me.currentUserID(),
		Size:        10,
	}
	testCacheSig(iconFile.ID, testSignStruct(me, typeFile, iconFile))
	efIcon := sealForHost(t, me, iconFile, host)
	assert.False(t, efIcon.Expires)
	efIconPayload, _ := msgpack.Marshal(efIcon)
	host.handleEncryptedFrame(me.localDeviceID, efIconPayload, nil, false)

	conf := &confirmation{SignedContentFrame: wire.SignedContentFrame{ID: NewID(),
		Signer: me.localDeviceID}, Author: me.currentUserID(),
		UpdateGroupID: NewID(),
		Destination:   groupID,
	}
	testCacheSig(conf.ID, testSignStruct(me, typeConfirmation, conf))
	efConf := sealForHost(t, me, conf, host)
	assert.False(t, efConf.Expires)
	efConfPayload, _ := msgpack.Marshal(efConf)
	host.handleEncryptedFrame(me.localDeviceID, efConfPayload, nil, false)

	// Ephemeral history frames: DM with Carol, message attachment file in DM with Carol, and a multi-mailbox expiring copy
	dmWithCarol := signedDM(me, carol.currentUserID(), "just between us")
	efDM := sealForHost(t, me, dmWithCarol, host)
	assert.True(t, efDM.Expires)
	efDMPayload, _ := msgpack.Marshal(efDM)
	host.handleEncryptedFrame(me.localDeviceID, efDMPayload, nil, false)

	attachmentFile := &file{SignedContentFrame: wire.SignedContentFrame{ID: NewID(),
		Signer: me.localDeviceID}, Type: fileTypeMessageAttachment,
		Scope:       scopeUser,
		Destination: xor(me.currentUserID(), carol.currentUserID()),
		Author:      me.currentUserID(),
		Size:        10,
	}
	testCacheSig(attachmentFile.ID, testSignStruct(me, typeFile, attachmentFile))
	efAttachment := sealForHost(t, me, attachmentFile, host)
	assert.True(t, efAttachment.Expires)
	efAttachmentPayload, _ := msgpack.Marshal(efAttachment)
	host.handleEncryptedFrame(me.localDeviceID, efAttachmentPayload, nil, false)

	// An expiring copy placed in both Group G and DM(me, carol) to verify per-mailbox entry removal
	dmKeyCarol, ok := me.currentDMKey(carol.currentUserID())
	assert.True(t, ok)
	dmSecret := dmKeyCarol.Key
	groupKey, ok := me.currentGroupKey(groupID)
	assert.True(t, ok)
	efMultiExpiring, err := me.sealFrame(withTestSignature(me, signedDM(me, carol.currentUserID(), "multi")), [][]byte{dmSecret, groupKey.Key}, copySettings{Expires: true, Slot: randomSlot()})
	assert.NoError(t, err)
	efMultiPayload, _ := msgpack.Marshal(efMultiExpiring)
	host.handleEncryptedFrame(me.localDeviceID, efMultiPayload, nil, false)

	// Clear ONLY the DM with Carol up to after all copies were stored
	clearLabels := me.clearLabelsForThread(xor(me.currentUserID(), carol.currentUserID()))
	clearFrame := encryptedClearBefore{ID: NewID(), Timestamp: time.Now().Unix() + 10, Labels: clearLabels}
	host.handleEncryptedClearBefore(carol.localDeviceID, marshalPayload(clearFrame), nil, false)

	// Ephemeral DM message and attachment file are gone; persistent state survives completely in all mailboxes
	assert.Equal(t, int64(0), countWhere(t, host, &encryptedFrame{}, "id = ?", efDM.ID))
	assert.Equal(t, int64(0), countWhere(t, host, &encryptedFrame{}, "id = ?", efAttachment.ID))
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ?", efGlobal.ID))
	assert.Equal(t, int64(2), countWhere(t, host, &mailboxEntry{}, "encrypted_frame_id = ?", efGlobal.ID), "persistent state keeps its entry even in the cleared DM mailbox")
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ?", efIcon.ID))
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ?", efConf.ID))

	// The multi-mailbox expiring copy dropped Carol's DM entry but survives in Group G's mailbox
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ?", efMultiExpiring.ID))
	assert.Equal(t, int64(1), countWhere(t, host, &mailboxEntry{}, "encrypted_frame_id = ?", efMultiExpiring.ID))

	// Offline Alice (Group G) is offered both the profile update and the multi-mailbox copy;
	// offline Carol (cleared DM) is STILL offered the persistent profile update, but NOT the cleared DM/expiring copies.
	aliceCatchUpPeer := NewID()
	carolCatchUpPeer := NewID()
	aliceReq, _ := msgpack.Marshal(mailboxRequest{Labels: alice.mailboxIndex().labels()})
	host.handleMailboxRequest(aliceCatchUpPeer, aliceReq, nil, false)
	carolReq, _ := msgpack.Marshal(mailboxRequest{Labels: carol.mailboxIndex().labels()})
	host.handleMailboxRequest(carolCatchUpPeer, carolReq, nil, false)

	aliceRefs := map[ID]bool{}
	for _, ref := range host.hostOfferFor(aliceCatchUpPeer).References {
		aliceRefs[ref.FrameID] = true
	}
	assert.True(t, aliceRefs[efGlobal.ID])
	assert.True(t, aliceRefs[efMultiExpiring.ID])

	carolRefs := map[ID]bool{}
	for _, ref := range host.hostOfferFor(carolCatchUpPeer).References {
		carolRefs[ref.FrameID] = true
	}
	assert.True(t, carolRefs[efGlobal.ID], "persistent profile update must still be offered to Carol after DM history clear")
	assert.False(t, carolRefs[efDM.ID])
	assert.False(t, carolRefs[efAttachment.ID])
	assert.False(t, carolRefs[efMultiExpiring.ID], "cleared DM mailbox must no longer offer the multi-mailbox expiring frame")
}

func TestASealedCopyAckOnlyCountsFromTheHostItWasSealedFor(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	hostA := fakeEncryptedDeviceOf(t, me, alice.currentUserID()).deviceID
	hostB := fakeEncryptedDeviceOf(t, me, alice.currentUserID()).deviceID

	dm := signedDM(me, alice.currentUserID(), "bound to hostA")
	ef := me.sealForHost(withTestSignature(me, dm), hostA)
	assert.True(t, ef != nil)

	// hostB trying to ack hostA's copy ID must be ignored and must not consume hostA's record
	badAck, _ := msgpack.Marshal(&ack{References: []frameReference{{FrameID: ef.ID, Type: typeEncryptedFrame}}})
	me.handleAck(hostB, badAck, nil, false)
	assert.False(t, me.frameIsDeliveredTo(dm.ID, typeDirectMessage, hostB))

	// hostA's real ack still succeeds
	me.handleAck(hostA, badAck, nil, false)
	assert.True(t, me.frameIsDeliveredTo(dm.ID, typeDirectMessage, hostA))
}

// An encrypted device whose owner is unknown (NilID) must fail closed on both sealing and mailbox requests,
// never falling back to treating the host as our own.
func TestUnknownHostIsRefusedBySealForHostAndMailboxRequest(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	unknownHost := newTestnet().deviceID

	dm := signedDM(me, alice.currentUserID(), "must not seal to unknown host")
	secrets, err := me.threadSecretsFor(dm)
	assert.NoError(t, err)
	assert.Equal(t, 0, len(me.secretsForOwner(secrets, NilID)))
	_, err = me.hostSecretsFor(dm, unknownHost)
	assert.Equal(t, errNothingToSealTo, err)
	assert.True(t, me.sealForHost(dm, unknownHost) == nil)

	draft := signedDraft(me, alice.currentUserID(), "sync frame", time.Now().Unix())
	assert.True(t, me.sealForHost(draft, unknownHost) == nil)

	// Re-key frames also fail closed on an unknown host
	waitForTheNextSecond(t, me)
	assert.NoError(t, me.rollKeys())
	var reKey updateUser
	assert.NoError(t, me.database.First(&reKey, "type = ?", updateUserTypeReplaceKeys).Error)
	assert.True(t, me.sealForHost(&reKey, unknownHost) == nil)

	assert.Equal(t, 0, len(me.mailboxIndexForOwner(NilID).all))
}

// A mailboxRequest sent to another user's encrypted device only discloses mailboxes relevant to that host's owner:
// the DM with them and groups they are a member of or invited to — never our sync mailbox, unrelated DMs,
// unrelated groups, or sibling device mailboxes — and unrelated conversation changes do not refresh it.
func TestMailboxRequestToAnotherUsersHostIsScopedToSharedConversations(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, alice, bob, sharedGroupID := createUsersAndGroups(t)
	waitForGroupKeys(t, me, sharedGroupID, 1)
	waitForGroupKeys(t, alice, sharedGroupID, 1)

	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	introduce(t, me, carol)

	// A group with Carol only (Alice is not in it)
	assert.NoError(t, me.createGroup(NewGroup{Name: "Me and Carol", InitialInvites: []ID{carol.currentUserID()}}))
	var privateGroup group
	assert.NoError(t, me.database.First(&privateGroup, "name = ?", "Me and Carol").Error)
	privateGroupID := privateGroup.ID
	waitForGroupKeys(t, me, privateGroupID, 1)
	waitForGroupKeys(t, carol, privateGroupID, 1)

	// Claim one host for Alice and one host for Me
	aliceHost, aliceKey := newEncryptedDevice(t)
	claimEncryptedDevice(t, alice, aliceHost, aliceKey)
	waitForOwnerMailboxes(t, aliceHost)
	waitForUserToKnowEncryptedDevice(t, me, alice.currentUserID(), aliceHost.localDeviceID)
	connectTo(t, me, aliceHost.localDeviceID)

	meHost, meKey := newEncryptedDevice(t)
	claimEncryptedDevice(t, me, meHost, meKey)
	waitForOwnerMailboxes(t, meHost)

	// Compute the labels we expect to see vs. stay hidden on Alice's host
	myUser := mustCurrentUser(me)
	syncLabel := mailboxLabel(syncThreadSecret(myUser.PrivateKEMKey))
	dmAliceKey, ok := me.currentDMKey(alice.currentUserID())
	assert.True(t, ok)
	dmAliceLabel := mailboxLabel(dmAliceKey.Key)
	dmBobKey, ok := me.currentDMKey(bob.currentUserID())
	assert.True(t, ok)
	dmBobLabel := mailboxLabel(dmBobKey.Key)
	dmCarolKey, ok := me.currentDMKey(carol.currentUserID())
	assert.True(t, ok)
	dmCarolLabel := mailboxLabel(dmCarolKey.Key)
	sharedGroupKey, ok := me.currentGroupKey(sharedGroupID)
	assert.True(t, ok)
	sharedGroupLabel := mailboxLabel(sharedGroupKey.Key)
	privateGroupKey, ok := me.currentGroupKey(privateGroupID)
	assert.True(t, ok)
	privateGroupLabel := mailboxLabel(privateGroupKey.Key)

	// Wait until Alice's host has received Me's mailboxRequest
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(aliceHost.peerLabels(me.localDeviceID)) == 0 {
		time.Sleep(25 * time.Millisecond)
	}
	onAliceHost := aliceHost.peerLabels(me.localDeviceID)
	assert.True(t, onAliceHost[string(dmAliceLabel)], "Alice's host should get our DM label with Alice")
	assert.True(t, onAliceHost[string(sharedGroupLabel)], "Alice's host should get the shared group label")
	assert.False(t, onAliceHost[string(syncLabel)], "Alice's host must not get our sync mailbox label")
	assert.False(t, onAliceHost[string(dmBobLabel)], "Alice's host must not get our DM label with Bob")
	assert.False(t, onAliceHost[string(dmCarolLabel)], "Alice's host must not get our DM label with Carol")
	assert.False(t, onAliceHost[string(privateGroupLabel)], "Alice's host must not get labels for groups Alice is not in")

	// Our own host receives all of them
	onMeHost := meHost.peerLabels(me.localDeviceID)
	assert.True(t, onMeHost[string(syncLabel)])
	assert.True(t, onMeHost[string(dmAliceLabel)])
	assert.True(t, onMeHost[string(dmCarolLabel)])
	assert.True(t, onMeHost[string(sharedGroupLabel)])
	assert.True(t, onMeHost[string(privateGroupLabel)])

	// Adding an unrelated contact updates our own host's digest, without changing Alice's host's digest
	me.encryptedHost.mailboxRequestDigestsMutex.Lock()
	aliceDigestBefore := me.encryptedHost.mailboxRequestDigests[aliceHost.localDeviceID]
	meDigestBefore := me.encryptedHost.mailboxRequestDigests[meHost.localDeviceID]
	me.encryptedHost.mailboxRequestDigestsMutex.Unlock()

	dave := newBounceUser("Dave")
	t.Cleanup(dave.Shutdown)
	introduce(t, me, dave)
	me.refreshMailboxRequests()

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		me.encryptedHost.mailboxRequestDigestsMutex.Lock()
		changed := me.encryptedHost.mailboxRequestDigests[meHost.localDeviceID] != meDigestBefore
		me.encryptedHost.mailboxRequestDigestsMutex.Unlock()
		if changed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	me.encryptedHost.mailboxRequestDigestsMutex.Lock()
	aliceDigestAfter := me.encryptedHost.mailboxRequestDigests[aliceHost.localDeviceID]
	meDigestAfter := me.encryptedHost.mailboxRequestDigests[meHost.localDeviceID]
	me.encryptedHost.mailboxRequestDigestsMutex.Unlock()
	assert.Equal(t, aliceDigestBefore, aliceDigestAfter, "unrelated contact must not change Alice's host's mailbox digest")
	assert.NotEqual(t, meDigestBefore, meDigestAfter, "our own host's mailbox digest should update for the new contact")
}

// hostOfferFor and ownerCanReadAnyLabel must batch label queries across mailboxLabelQueryBatch while preserving
// global (saved_at, rowid) order and deduplicating frames that appear in multiple batches.
func TestHostOfferForAndOwnerCanReadAnyLabelBatchLargeLabelSets(t *testing.T) {
	t.Parallel()
	host, _ := newEncryptedDevice(t)

	// Build more than two batches of random labels
	totalLabels := mailboxLabelQueryBatch*2 + 50
	labels := make([][]byte, totalLabels)
	for i := range labels {
		labels[i] = randomTestBytes(mailboxLabelSize)
	}
	firstLabel := labels[0]
	lastLabel := labels[totalLabels-1]

	// Put only the last label (third batch) in owner_mailboxes and verify ownerCanReadAnyLabel finds it
	assert.NoError(t, host.database.Create(&ownerMailbox{ID: NewID(), Label: lastLabel, SavedAt: time.Now().Unix()}).Error)
	assert.True(t, host.ownerCanReadAnyLabel(labels))
	assert.False(t, host.ownerCanReadAnyLabel(labels[:totalLabels-1]))

	// Store three frames across different batches with controlled saved_at ordering, including one in both batches
	f1 := encryptedFrame{ID: NewID(), Payload: []byte("1"), SavedAt: 100, Slot: randomSlot(), Mailboxes: []mailboxEntry{{ID: NewID(), Label: lastLabel, Tag: randomTestBytes(mailboxTagSize), WrappedDEK: []byte("k")}}}
	f2 := encryptedFrame{ID: NewID(), Payload: []byte("2"), SavedAt: 200, Slot: randomSlot(), Mailboxes: []mailboxEntry{
		{ID: NewID(), Label: firstLabel, Tag: randomTestBytes(mailboxTagSize), WrappedDEK: []byte("k")},
		{ID: NewID(), Label: lastLabel, Tag: randomTestBytes(mailboxTagSize), WrappedDEK: []byte("k")},
	}}
	f3 := encryptedFrame{ID: NewID(), Payload: []byte("3"), SavedAt: 300, Slot: randomSlot(), Mailboxes: []mailboxEntry{{ID: NewID(), Label: firstLabel, Tag: randomTestBytes(mailboxTagSize), WrappedDEK: []byte("k")}}}
	for _, ef := range []encryptedFrame{f3, f1, f2} {
		savedAt := ef.SavedAt
		assert.NoError(t, host.database.Create(&ef).Error)
		assert.NoError(t, host.database.Model(&encryptedFrame{}).Where("id = ?", ef.ID).Update("saved_at", savedAt).Error)
	}

	peer := newTestnet().deviceID
	req, _ := msgpack.Marshal(mailboxRequest{Labels: labels})
	host.handleMailboxRequest(peer, req, nil, false)

	offer := host.hostOfferFor(peer)
	assert.False(t, offer.Incomplete)
	assert.Equal(t, 3, len(offer.References))
	assert.Equal(t, f1.ID, offer.References[0].FrameID)
	assert.Equal(t, f2.ID, offer.References[1].FrameID)
	assert.Equal(t, f3.ID, offer.References[2].FrameID)
}

// owner_mailboxes refreshes saved_at when the owner re-requests a label and evicts the least recently requested
// labels if the table exceeds maximumOwnerMailboxes.
func TestOwnerMailboxesEvictLeastRecentlyRequestedAtCap(t *testing.T) {
	t.Parallel()
	owner := newBounceUser("Owner")
	t.Cleanup(owner.Shutdown)
	host, key := newEncryptedDevice(t)
	host.limits.maximumOwnerMailboxes.Store(3)
	claimEncryptedDevice(t, owner, host, key)
	waitForOwnerMailboxes(t, host)

	// Disconnect owner so a live mailboxRequest over a second socket cannot race with the synthetic labels below.
	var au authorizedUser
	assert.NoError(t, host.database.First(&au).Error)
	disconnectFrom(t, owner, host)
	host.encryptedHost.peerUserKeyMutex.Lock()
	host.encryptedHost.peerUserKeys[owner.localDeviceID] = verifiedUserKey{
		generation: au.SigningGeneration,
		publicKey:  au.SigningKey,
	}
	host.encryptedHost.peerUserKeyMutex.Unlock()

	// Clear any initial rows from claiming so we control the exact 4 labels
	assert.NoError(t, host.database.Where("1 = 1").Delete(&ownerMailbox{}).Error)

	l1 := randomTestBytes(mailboxLabelSize)
	l2 := randomTestBytes(mailboxLabelSize)
	l3 := randomTestBytes(mailboxLabelSize)
	l4 := randomTestBytes(mailboxLabelSize)

	// Seed l1 (oldest, will be refreshed), l2 (abandoned), l3 (still active)
	assert.NoError(t, host.database.Create(&ownerMailbox{ID: NewID(), Label: l1, SavedAt: 100}).Error)
	assert.NoError(t, host.database.Create(&ownerMailbox{ID: NewID(), Label: l2, SavedAt: 200}).Error)
	assert.NoError(t, host.database.Create(&ownerMailbox{ID: NewID(), Label: l3, SavedAt: 300}).Error)

	// Owner requests l1, l3, and new l4 (dropping l2). l1's saved_at is bumped to now, so l2 is the oldest and evicted.
	req, _ := msgpack.Marshal(mailboxRequest{Labels: [][]byte{l1, l3, l4}})
	host.handleMailboxRequest(owner.localDeviceID, req, nil, false)

	assert.Equal(t, int64(3), countWhere(t, host, &ownerMailbox{}, "1 = 1"))
	assert.True(t, host.ownerCanReadAnyLabel([][]byte{l1}), "refreshed label must survive LRU eviction")
	assert.False(t, host.ownerCanReadAnyLabel([][]byte{l2}), "least recently requested label must be evicted at cap")
	assert.True(t, host.ownerCanReadAnyLabel([][]byte{l3}))
	assert.True(t, host.ownerCanReadAnyLabel([][]byte{l4}))
}

// Adding a user via RequestToAddUser atomically establishes an ML-KEM-wrapped shared DM key inside the
// mutually signed addUser frame, so asynchronous DMs through an encrypted host work immediately.
func TestAddUserEstablishesSharedDMKeyForEncryptedHost(t *testing.T) {
	t.Parallel()
	alice := newBounceUser("Alice")
	aliceDown := false
	t.Cleanup(func() {
		if !aliceDown {
			alice.Shutdown()
		}
	})

	bobPlatform, bobNet := newPersistentTestInstall(t)
	bobEngine, err := Open([]Network{bobNet}, bobPlatform, "")
	assert.NoError(t, err)
	bob := bobEngine.(*Bounce)
	bobDown := false
	t.Cleanup(func() {
		if !bobDown {
			bob.Shutdown()
		}
	})
	assert.NoError(t, bob.setProfile("Bob", []byte{}, "bob-device"))
	quickReferenceRetries(t, alice, bob)

	assert.NoError(t, alice.requestToAddUser(bob.newAddUserString()))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ak, aOK := alice.currentDMKey(bob.currentUserID())
		bk, bOK := bob.currentDMKey(alice.currentUserID())
		if aOK && bOK && ak.Epoch == bk.Epoch {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	aliceKey, aOK := alice.currentDMKey(bob.currentUserID())
	bobKey, bOK := bob.currentDMKey(alice.currentUserID())
	assert.True(t, aOK, "Alice must derive the DM key from addUser")
	assert.True(t, bOK, "Bob must derive the DM key from addUser")
	assert.Equal(t, aliceKey.Epoch, bobKey.Epoch)
	assert.Equal(t, aliceKey.Key, bobKey.Key)
	assert.Equal(t, dmKeySize, len(aliceKey.Key))

	bobsHost, setupKey := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, bobsHost, setupKey)
	dmLabel := mailboxLabel(aliceKey.Key)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !bobsHost.ownerCanReadAnyLabel([][]byte{dmLabel}) {
		time.Sleep(15 * time.Millisecond)
	}
	assert.True(t, bobsHost.ownerCanReadAnyLabel([][]byte{dmLabel}), "Bob's host must register the addUser DM mailbox")
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), bobsHost.localDeviceID)
	connectTo(t, alice, bobsHost.localDeviceID)

	// Take Bob offline and have Alice send a DM that lands on Bob's encrypted host
	bobDown = true
	bob.Shutdown()
	offlineTestnet(bobNet.Address())

	assert.NoError(t, alice.sendDirectMessage(bob.currentUserID(), "pq hello via addUser dm key", nil, NewID()))
	var sentDM directMessage
	assert.NoError(t, alice.database.First(&sentDM, "text = ?", "pq hello via addUser dm key").Error)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if alice.frameIsDeliveredTo(sentDM.ID, typeDirectMessage, bobsHost.localDeviceID) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.True(t, alice.frameIsDeliveredTo(sentDM.ID, typeDirectMessage, bobsHost.localDeviceID), "DM must reach Bob's encrypted host")

	// Take Alice offline and bring Bob back online so Bob can only pull from his encrypted host
	aliceDown = true
	alice.Shutdown()
	offlineTestnet(alice.network.Address())

	bobReopened, err := Open([]Network{reopenTestnet(t, bobNet)}, bobPlatform, "")
	assert.NoError(t, err)
	t.Cleanup(bobReopened.Shutdown)
	bob2 := bobReopened.(*Bounce)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var got directMessage
		if bob2.database.First(&got, "id = ?", sentDM.ID).Error == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	var got directMessage
	assert.NoError(t, bob2.database.First(&got, "id = ?", sentDM.ID).Error, "Bob must receive the offline DM using the addUser DM key")
	assert.Equal(t, "pq hello via addUser dm key", got.Text)
}

// Two users who only share a group (never ran addUser) bootstrap their first DM key asynchronously via
// a setDMSecret updateDM sealed into their shared group mailbox. Third-party group members cannot unwrap
// the DM secret and do not adopt any dm_keys row from it.
func TestDMKeyBootstrapsThroughSharedGroupMailbox(t *testing.T) {
	t.Parallel()
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	carol := newBounceUser("Carol")
	carolDown := false
	t.Cleanup(func() {
		if !carolDown {
			carol.Shutdown()
		}
	})

	bobPlatform, bobNet := newPersistentTestInstall(t)
	bobEngine, err := Open([]Network{bobNet}, bobPlatform, "")
	assert.NoError(t, err)
	bob := bobEngine.(*Bounce)
	bobDown := false
	t.Cleanup(func() {
		if !bobDown {
			bob.Shutdown()
		}
	})
	assert.NoError(t, bob.setProfile("Bob", []byte{}, "bob-device"))
	quickReferenceRetries(t, alice, bob, carol)

	// Alice adds Bob and Carol separately; Bob and Carol never add each other directly.
	assert.NoError(t, alice.requestToAddUser(bob.newAddUserString()))
	assert.NoError(t, alice.requestToAddUser(carol.newAddUserString()))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, aKnowsBob := alice.currentDMKey(bob.currentUserID())
		_, aKnowsCarol := alice.currentDMKey(carol.currentUserID())
		_, bKnowsAlice := bob.currentDMKey(alice.currentUserID())
		_, cKnowsAlice := carol.currentDMKey(alice.currentUserID())
		if aKnowsBob && aKnowsCarol && bKnowsAlice && cKnowsAlice {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Alice creates a shared group with Bob and Carol; both accept while no encrypted hosts exist yet.
	assert.NoError(t, alice.createGroup(NewGroup{
		Name:           "Bootstrap Group",
		InitialInvites: []ID{bob.currentUserID(), carol.currentUserID()},
	}))
	var grp group
	assert.NoError(t, alice.database.First(&grp, "name = ?", "Bootstrap Group").Error)

	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		bGS, bErr := bob.currentGroupState(grp.ID)
		cGS, cErr := carol.currentGroupState(grp.ID)
		bRow := bob.database.Select("id").First(&group{}, "id = ?", grp.ID).Error == nil
		cRow := carol.database.Select("id").First(&group{}, "id = ?", grp.ID).Error == nil
		if bErr == nil && cErr == nil && bRow && cRow && bGS.isInvited(bob.currentUserID()) && cGS.isInvited(carol.currentUserID()) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	waitForTheNextSecond(t, alice, bob, carol)
	waitForTheNextSecond(t, alice, bob, carol)
	assert.NoError(t, bob.acceptInvite(grp.ID))
	assert.NoError(t, carol.acceptInvite(grp.ID))

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		bGS, bErr := bob.currentGroupState(grp.ID)
		cGS, cErr := carol.currentGroupState(grp.ID)
		_, bHasGK := bob.currentGroupKey(grp.ID)
		_, cHasGK := carol.currentGroupKey(grp.ID)
		var bobOnCarol user
		hasBob := carol.database.First(&bobOnCarol, "id = ?", bob.currentUserID()).Error == nil && validKEMPublicKey(bobOnCarol.KEMGeneration, bobOnCarol.PublicKEMKey)
		if bErr == nil && cErr == nil && hasBob && bHasGK && cHasGK &&
			bGS.isMember(bob.currentUserID()) && bGS.isMember(carol.currentUserID()) &&
			cGS.isMember(bob.currentUserID()) && cGS.isMember(carol.currentUserID()) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Confirm Bob and Carol have no pre-existing DM key with each other before Bob goes offline
	_, bHasDMKey := bob.currentDMKey(carol.currentUserID())
	_, cHasDMKey := carol.currentDMKey(bob.currentUserID())
	assert.False(t, bHasDMKey, "Bob must not have a DM key with Carol before first DM")
	assert.False(t, cHasDMKey, "Carol must not have a DM key with Bob before first DM")

	// Take Bob offline BEFORE Carol claims her encrypted host and sends her first DM, so the setDMSecret
	// bootstrap and the DM itself can only reach Bob asynchronously through Carol's encrypted host.
	bobDown = true
	bob.Shutdown()
	offlineTestnet(bobNet.Address())

	carolsHost, setupKey := newEncryptedDevice(t)
	claimEncryptedDevice(t, carol, carolsHost, setupKey)
	waitForOwnerMailboxes(t, carolsHost)
	waitForUserToKnowEncryptedDevice(t, alice, carol.currentUserID(), carolsHost.localDeviceID)

	assert.NoError(t, carol.sendDirectMessage(bob.currentUserID(), "first dm via group bootstrap", nil, NewID()))
	threadID := xor(carol.currentUserID(), bob.currentUserID())
	var sentDM directMessage
	assert.NoError(t, carol.database.First(&sentDM, "text = ?", "first dm via group bootstrap").Error)

	// Wait until Carol creates setDMSecret and delivers both setDMSecret (in the shared group mailbox) and
	// the DM (in the new DM mailbox) to Carol's encrypted host.
	var setDM updateDM
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if carol.database.Order("timestamp desc").First(&setDM, "type = ? AND target = ?", updateDMTypeSetDMSecret, threadID).Error == nil &&
			carol.frameIsDeliveredTo(setDM.ID, typeUpdateDM, carolsHost.localDeviceID) &&
			carol.frameIsDeliveredTo(sentDM.ID, typeDirectMessage, carolsHost.localDeviceID) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.NotEqual(t, NilID, setDM.ID, "sending a DM to a group co-member must create a setDMSecret updateDM")
	assert.True(t, carol.frameIsDeliveredTo(setDM.ID, typeUpdateDM, carolsHost.localDeviceID))
	assert.True(t, carol.frameIsDeliveredTo(sentDM.ID, typeDirectMessage, carolsHost.localDeviceID))

	// Alice (third member of the same group) cannot unwrap Carol/Bob's setDMSecret payload and ignores it if delivered
	_, unwrapped := alice.unwrapDMSecret(setDM.Data, threadID)
	assert.False(t, unwrapped, "third-party group member must not be able to decapsulate another pair's DM secret")
	br, accepted := deliverStored(alice, carol.localDeviceID, carol, &setDM, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	// Take Carol offline; Bob comes back online, learns Carol's host via Alice (who holds neither setDM nor sentDM),
	// pulls setDMSecret from the shared group mailbox on Carol's host, refreshes mailboxes, and receives Carol's DM.
	carolDown = true
	carol.Shutdown()
	offlineTestnet(carol.network.Address())

	bobReopened, err := Open([]Network{reopenTestnet(t, bobNet)}, bobPlatform, "")
	assert.NoError(t, err)
	t.Cleanup(bobReopened.Shutdown)
	bob2 := bobReopened.(*Bounce)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var got directMessage
		if bob2.database.First(&got, "id = ?", sentDM.ID).Error == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	var got directMessage
	assert.NoError(t, bob2.database.First(&got, "id = ?", sentDM.ID).Error, "Bob must unwrap setDMSecret from the group mailbox, refresh mailboxes, and receive Carol's DM")
	assert.Equal(t, "first dm via group bootstrap", got.Text)

	bobKey, ok := bob2.currentDMKey(carol.currentUserID())
	assert.True(t, ok)
	assert.Equal(t, setDM.ID, bobKey.Epoch)
}

// Revoking a device rolls the user's ML-KEM key and rotates all DM keys via setDMSecret sealed into the
// predecessor DM mailbox. An offline contact unwraps the new DM secret and receives post-revocation DMs,
// while the revoked device (holding only the old user KEM key and old DM secret) cannot unwrap the new
// DM secret or read post-revocation DMs.
func TestDMKeyRotatesOnDeviceRevocationAndLocksOutRevokedDevice(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)

	alice1 := newBounceUser("Alice")
	alice1Down := false
	t.Cleanup(func() {
		if !alice1Down {
			alice1.Shutdown()
		}
	})

	bobPlatform, bobNet := newPersistentTestInstall(t)
	bobEngine, err := Open([]Network{bobNet}, bobPlatform, "")
	assert.NoError(t, err)
	bob := bobEngine.(*Bounce)
	bobDown := false
	t.Cleanup(func() {
		if !bobDown {
			bob.Shutdown()
		}
	})
	assert.NoError(t, bob.setProfile("Bob", []byte{}, "bob-device"))
	quickReferenceRetries(t, alice1, bob)

	assert.NoError(t, alice1.requestToAddUser(bob.newAddUserString()))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ak, aOK := alice1.currentDMKey(bob.currentUserID())
		bk, bOK := bob.currentDMKey(alice1.currentUserID())
		if aOK && bOK && ak.Epoch == bk.Epoch {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	initialKey, ok := alice1.currentDMKey(bob.currentUserID())
	assert.True(t, ok)

	alicesHost, setupKey := newEncryptedDevice(t)
	claimEncryptedDevice(t, alice1, alicesHost, setupKey)
	waitForOwnerMailboxes(t, alicesHost)
	waitForUserToKnowEncryptedDevice(t, bob, alice1.currentUserID(), alicesHost.localDeviceID)

	// Sync a second device alice2 that will be revoked
	alice2 := newBounce()
	t.Cleanup(alice2.Shutdown)
	assert.NoError(t, alice2.requestToSync(alice1.newSyncString()))
	awaitEventOfType(t, alice2, "SyncDeviceRequestAccepted", 3*time.Second)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, a1KnowsA2 := alice1.getDeviceByID(alice2.localDeviceID)
		_, a2HasDMKey := alice2.currentDMKey(bob.currentUserID())
		if a1KnowsA2 && a2HasDMKey && alice2.waitingForInitialSyncFrom() == NilID {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	a2Dev, found := alice1.getDeviceByID(alice2.localDeviceID)
	assert.True(t, found)

	// Take Bob offline and disconnect alice2 so alice2 only retains the pre-revocation keys
	bobDown = true
	bob.Shutdown()
	offlineTestnet(bobNet.Address())
	disconnectFrom(t, alice2, alice1)
	disconnectFrom(t, alice2, alicesHost)

	// Revoke alice2: rolls Alice's ML-KEM/ML-DSA keys and rotates the DM key with Bob
	waitForTheNextSecond(t, alice1, alice2, bob)
	assert.NoError(t, alice1.revokeDevice(a2Dev.ID))

	rotatedKey, ok := alice1.currentDMKey(bob.currentUserID())
	assert.True(t, ok)
	assert.NotEqual(t, initialKey.Epoch, rotatedKey.Epoch, "revoking a device must rotate the DM key epoch")
	assert.NotEqual(t, initialKey.Key, rotatedKey.Key, "revoking a device must produce a fresh DM secret")

	var setDM updateDM
	assert.NoError(t, alice1.database.First(&setDM, "id = ?", rotatedKey.Epoch).Error)
	assert.Equal(t, updateDMTypeSetDMSecret, setDM.Type)

	// Revoked alice2 (holding only Alice's old PrivateKEMKey) cannot decapsulate the rotated DM secret
	_, unwrapped := alice2.unwrapDMSecret(setDM.Data, xor(alice1.currentUserID(), bob.currentUserID()))
	assert.False(t, unwrapped, "revoked device must not be able to decapsulate the post-revocation DM secret")

	// Alice sends a post-revocation DM and waits for both setDMSecret and the DM to land on her encrypted host
	assert.NoError(t, alice1.sendDirectMessage(bob.currentUserID(), "dm after revocation", nil, NewID()))
	var postDM directMessage
	assert.NoError(t, alice1.database.First(&postDM, "text = ?", "dm after revocation").Error)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if alice1.frameIsDeliveredTo(setDM.ID, typeUpdateDM, alicesHost.localDeviceID) &&
			alice1.frameIsDeliveredTo(postDM.ID, typeDirectMessage, alicesHost.localDeviceID) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.True(t, alice1.frameIsDeliveredTo(setDM.ID, typeUpdateDM, alicesHost.localDeviceID))
	assert.True(t, alice1.frameIsDeliveredTo(postDM.ID, typeDirectMessage, alicesHost.localDeviceID))

	// Verify alice2's stale mailbox index cannot open the post-revocation DM stored on the host
	var storedFrames []encryptedFrame
	assert.NoError(t, alicesHost.database.Preload("Mailboxes").Find(&storedFrames).Error)
	alice2Index := alice2.mailboxIndex()
	for _, ef := range storedFrames {
		for _, entry := range ef.Mailboxes {
			fr, openErr := alice2Index.open(encryptedReceive{
				ID:         ef.ID,
				Payload:    ef.Payload,
				Label:      entry.Label,
				WrappedDEK: entry.WrappedDEK,
			})
			if openErr == nil && fr.Type == typeDirectMessage {
				assert.NotEqual(t, postDM.ID, fr.ID, "revoked device must not be able to open the post-revocation DM")
			}
		}
	}

	// Take alice1 offline and bring Bob back online: Bob must pull setDMSecret from the predecessor DM
	// mailbox on alicesHost, unwrap the new DM secret, refresh mailboxes, and receive the post-revocation DM.
	alice1Down = true
	alice1.Shutdown()
	offlineTestnet(alice1.network.Address())

	bobReopened, err := Open([]Network{reopenTestnet(t, bobNet)}, bobPlatform, "")
	assert.NoError(t, err)
	t.Cleanup(bobReopened.Shutdown)
	bob2 := bobReopened.(*Bounce)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var got directMessage
		if bob2.database.First(&got, "id = ?", postDM.ID).Error == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	var got directMessage
	assert.NoError(t, bob2.database.First(&got, "id = ?", postDM.ID).Error, "offline Bob must receive the post-revocation DM after pulling setDMSecret")
	assert.Equal(t, "dm after revocation", got.Text)
	bobNewKey, ok := bob2.currentDMKey(alice1.currentUserID())
	assert.True(t, ok)
	assert.Equal(t, rotatedKey.Epoch, bobNewKey.Epoch)
	assert.Equal(t, rotatedKey.Key, bobNewKey.Key)
}
