package chat

import (
	"bytes"
	"encoding/binary"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"image"
	"image/png"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

// A content addressed frame's ID commits its author to one definition of the frame.  These tests pin the packing,
// which is what makes two nodes agree on an ID, and show that a frame carrying someone else's content under a known
// ID is refused.

func TestThePackingSeparatesTypesFieldsAndNonces(t *testing.T) {
	t.Parallel()
	n := newNonce()

	// The same bytes under two frame types are two IDs
	assert.NotEqual(t,
		newContentHasher(typeGroupCreation, n).bytes([]byte("x")).generate(),
		newContentHasher(typeUpdateGroup, n).bytes([]byte("x")).generate())

	// So are the same bytes under two nonces: identical content sent twice is two frames
	assert.NotEqual(t,
		newContentHasher(typeUpdateGroup, n).bytes([]byte("x")).generate(),
		newContentHasher(typeUpdateGroup, newNonce()).bytes([]byte("x")).generate())

	// Moving a byte across a field boundary is a different frame, so the boundary is part of the preimage
	assert.NotEqual(t,
		newContentHasher(typeUpdateGroup, n).bytes([]byte("ab")).bytes([]byte("c")).generate(),
		newContentHasher(typeUpdateGroup, n).bytes([]byte("a")).bytes([]byte("bc")).generate())

	// A nil blob and an empty one are the same content, which is where hashing an encoder's output went wrong
	assert.Equal(t,
		newContentHasher(typeUpdateGroup, n).bytes(nil).generate(),
		newContentHasher(typeUpdateGroup, n).bytes([]byte{}).generate())

	// And the packing is a pure function of its inputs
	one, two := NewID(), NewID()
	assert.Equal(t,
		newContentHasher(typeUpdateGroup, n).id(one).id(two).int64(7).uint16(3).bytes([]byte("d")).generate(),
		newContentHasher(typeUpdateGroup, n).id(one).id(two).int64(7).uint16(3).bytes([]byte("d")).generate())
}

func TestAFrameWithoutANonceIsRefused(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	bare := updateGroup{
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("No nonce"),
		Timestamp: time.Now().Unix(),
	}
	bare.ID = bare.generateID()
	assert.False(t, idMatchesContent(&bare))
	barePayload, bareSig := signedBy(t, alice, bare)
	_, accepted := deliverSigned(me, alice.localDeviceID, barePayload, bareSig, false)
	assert.False(t, accepted, "an update whose author left out the nonce")
	assert.Error(t, me.database.Create(&bare).Error)

	// The sending path supplies one, so locally authored updates never hit this
	assert.NoError(t, alice.applyAndBroadcastUpdateGroup(&bare))
	assert.NotEqual(t, noNonce, bare.Nonce)
	assert.True(t, idMatchesContent(&bare))
}

// signedBy signs an update group the way the sending engine does, with b's device signing it
func signedBy(t *testing.T, b *Bounce, ug updateGroup) ([]byte, *signature) {
	t.Helper()
	payload, err := msgpack.Marshal(ug)
	assert.NoError(t, err)
	return payload, b.signFrame(typeUpdateGroup, payload)
}

func TestAnUpdateGroupCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	rename := updateGroup{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Actor: alice.currentUserID(),
		Target:    groupID,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("Book club"),
		Timestamp: time.Now().Unix(),
	}
	rename.ID = rename.generateID()

	// Alice's real rename is accepted
	renamePayload, renameSig := signedBy(t, alice, rename)
	_, accepted := deliverSigned(me, alice.localDeviceID, renamePayload, renameSig, false)
	assert.True(t, accepted)

	// The same frame with different content under the same ID is refused, even though Alice signed it too
	other := rename
	other.Data = []byte("Fight club")
	otherPayload, otherSig := signedBy(t, alice, other)
	_, accepted = deliverSigned(me, alice.localDeviceID, otherPayload, otherSig, false)
	assert.False(t, accepted, "a second definition of the update")

	// And the one we hold is the first definition
	var stored updateGroup
	assert.NoError(t, me.database.First(&stored, "id = ?", rename.ID).Error)
	assert.Equal(t, "Book club", string(stored.Data))

	// A locally built update with an ID that is not its content cannot even be saved
	wrong := rename
	wrong.Data = []byte("Chess club")
	assert.Error(t, me.database.Create(&wrong).Error)
}

// The key material an update carries (see group_key.go) is part of what its ID names.  Members confirm an update by
// its ID, so if the wraps or the commitment to the secret were outside it, an author could hand two members the same
// rotation with different secrets and their confirmations would hide the fork.
func TestAnUpdatesKeyMaterialIsPartOfItsContent(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	gs, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	rotation := updateGroup{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, Actor: me.currentUserID(),
		Target:    groupID,
		Type:      updateGroupTypeRotateKey,
		Timestamp: time.Now().Unix(),
	}
	assert.NoError(t, me.attachGroupKeySecret(&rotation, gs, NilID))
	assert.True(t, len(rotation.KeyWraps) > 1)
	rotation.ID = rotation.generateID()

	// Every part of the key material changes the ID
	recommitted := rotation
	_, recommitted.KeySecretHash = newGroupKeySecret()
	assert.NotEqual(t, rotation.ID, recommitted.generateID())
	rewrapped := rotation
	rewrapped.KeyWraps = append([]groupKeyWrap{}, rotation.KeyWraps...)
	rewrapped.KeyWraps[0].Ciphertext = append([]byte{}, rotation.KeyWraps[1].Ciphertext...)
	assert.NotEqual(t, rotation.ID, rewrapped.generateID())
	readdressed := rotation
	readdressed.KeyWraps = append([]groupKeyWrap{}, rotation.KeyWraps...)
	readdressed.KeyWraps[0].UserID = NewID()
	assert.NotEqual(t, rotation.ID, readdressed.generateID())
	dropped := rotation
	dropped.KeyWraps = rotation.KeyWraps[:1]
	assert.NotEqual(t, rotation.ID, dropped.generateID())
	rekeyed := rotation
	rekeyed.KeyWraps = append([]groupKeyWrap{}, rotation.KeyWraps...)
	rekeyed.KeyWraps[0].KEMCiphertext = append([]byte{}, rotation.KeyWraps[0].KEMCiphertext...)
	rekeyed.KeyWraps[0].KEMCiphertext[0] ^= 1
	assert.NotEqual(t, rotation.ID, rekeyed.generateID())

	// Alice takes the real rotation; Bob, handed another commitment under the same ID, refuses it
	rotPayload, rotSig := signedBy(t, me, rotation)
	_, accepted := deliverSigned(alice, me.localDeviceID, rotPayload, rotSig, false)
	assert.True(t, accepted)
	rePayload, reSig := signedBy(t, me, recommitted)
	_, accepted = deliverSigned(bob, me.localDeviceID, rePayload, reSig, false)
	assert.False(t, accepted, "a second definition of the rotation")

	// The stored row still generates its ID once the wraps have been through the database
	var stored updateGroup
	assert.NoError(t, alice.database.First(&stored, "id = ?", rotation.ID).Error)
	assert.Equal(t, len(rotation.KeyWraps), len(stored.KeyWraps))
	assert.True(t, idMatchesContent(&stored))
}

// Key material is stored as it arrives, so it is checked for shape and size where it arrives and again where it is
// stored, and only the updates with a use for it may carry any
func TestKeyMaterialIsValidatedBeforeItIsStored(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	gs, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	waitForTheNextSecond(t, me, alice, bob)

	rotation := func(change func(*updateGroup)) updateGroup {
		ug := updateGroup{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID, Nonce: newNonce()}, Actor: me.currentUserID(), Target: groupID, Type: updateGroupTypeRotateKey, Timestamp: me.nowUnix()}
		assert.NoError(t, me.attachGroupKeySecret(&ug, gs, NilID))
		change(&ug)
		ug.ID = ug.generateID()
		return ug
	}
	stored := func(b *Bounce, ug updateGroup) bool {
		p, s := signedBy(t, me, ug)
		deliverSigned(b, me.localDeviceID, p, s, false)
		return countWhere(t, b, &updateGroup{}, "id = ?", ug.ID) == 1
	}

	assert.True(t, stored(alice, rotation(func(ug *updateGroup) {})), "a well formed rotation is stored")
	assert.False(t, stored(alice, rotation(func(ug *updateGroup) { ug.KeyWraps[0].KEMCiphertext = []byte("short") })))
	assert.False(t, stored(alice, rotation(func(ug *updateGroup) { ug.KeySecretHash = make([]byte, 31) })))
	assert.False(t, stored(alice, rotation(func(ug *updateGroup) { ug.KeyWraps[0].Ciphertext = nil })))
	assert.False(t, stored(alice, rotation(func(ug *updateGroup) {
		ug.KeyWraps[0].Ciphertext = make([]byte, maximumGroupKeyMaterialBytes)
	})), "key material larger than any group's is refused")

	// A rename has no use for key material, so one that carries some is refused rather than stored with it
	rename := rotation(func(ug *updateGroup) {
		ug.Type = updateGroupTypeChangeName
		ug.Data = []byte("Smuggled")
	})
	assert.False(t, stored(alice, rename))

	// The same rules stand between any update and the table
	malformed := rotation(func(ug *updateGroup) { ug.KeyWraps[0].KEMCiphertext = []byte("short") })
	assert.Error(t, bob.database.Create(&malformed).Error)

	// A creation wraps its secret for its creator and for nobody else
	var original groupCreation
	assert.NoError(t, me.database.First(&original, "id = ?", groupID).Error)
	foreign := groupCreation{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID, Nonce: newNonce()}, Timestamp: original.Timestamp, Data: original.Data,
		KeySecretHash: original.KeySecretHash,
		KeyWraps:      []groupKeyWrap{{UserID: alice.currentUserID(), Generation: original.KeyWraps[0].Generation, KEMCiphertext: original.KeyWraps[0].KEMCiphertext, Ciphertext: original.KeyWraps[0].Ciphertext}}}
	foreign.ID = foreign.generateID()
	foreignPayload, foreignSig := signedFrame(t, me, typeGroupCreation, foreign)
	_, accepted := deliverSigned(bob, me.localDeviceID, foreignPayload, foreignSig, false)
	assert.False(t, accepted)
	assert.Equal(t, int64(0), countWhere(t, bob, &groupCreation{}, "id = ?", foreign.ID))
}

func TestAGroupCreationCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	var original groupCreation
	assert.NoError(t, me.database.First(&original, "id = ?", groupID).Error)

	// Re-encode the founding group with a different name but the same ID, signed by the real creator
	var g group
	assert.NoError(t, msgpack.Unmarshal(original.Data, &g))
	g.Name = "Not the group you joined"
	tampered := groupCreation{SignedContentFrame: wire.SignedContentFrame{ID: original.ID, Nonce: original.Nonce}, Timestamp: original.Timestamp}
	var err error
	tampered.Data, err = msgpack.Marshal(g)
	assert.NoError(t, err)
	tamperedPayload, tamperedSig := signedFrame(t, me, typeGroupCreation, tampered)

	_, accepted := deliverSigned(alice, me.localDeviceID, tamperedPayload, tamperedSig, false)
	assert.False(t, accepted, "a creation whose content is not what its ID names")
	assert.NotEqual(t, tampered.ID, tampered.generateID())
	assert.Equal(t, original.ID, original.generateID(), "the genuine creation does carry its content's ID")
}

// Add users and confirmations are content addressed like every other stored frame.  Confirmations additionally
// collapse by what they mean: a device confirms an update once, so repeating one under new IDs stores nothing.
func TestAnAddUserCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, _, _, _ := createUsersAndGroups(t)

	// A new contact and I introduce each other: they offered, my device requested and signed their record
	them := bnc01NewOnion()
	theirUser := bnc01SyntheticUser("New contact", them, time.Now().Unix())
	theirID := theirUser.ID
	theirBytes, err := msgpack.Marshal(theirUser)
	assert.NoError(t, err)
	myBytes := bnc01MarshalUser(me)
	au := addUser{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, Xor: xor(theirID, me.currentUserID()),
		Timestamp:       time.Now().Unix(),
		OfferUser:       theirBytes,
		RequesterUser:   myBytes,
		OfferDevice:     them.id(),
		RequesterDevice: me.localDeviceID,
	}
	digest := addUserSignatureDigest(au.Nonce, au.Timestamp, au.OfferUser, au.RequesterUser, au.OfferDevice, au.RequesterDevice, au.DMKeyData)
	au.RequesterSignature = me.signAsLocalDevice(digest, deviceAddUserContext)
	au.OfferSignature = them.signDevice(digest, deviceAddUserContext)
	au.ID = au.generateID()
	payload, err := msgpack.Marshal(&au)
	assert.NoError(t, err)
	_, accepted := me.handleAddUser(them.id(), payload, nil, false)
	assert.True(t, accepted)

	// With the introduction time moved under the same ID, it is refused
	tampered := au
	tampered.Timestamp = au.Timestamp + 3600
	payload, err = msgpack.Marshal(&tampered)
	assert.NoError(t, err)
	refused, fresh := me.handleAddUser(them.id(), payload, nil, false)
	assert.Zero(t, refused)
	assert.False(t, fresh)
	var stored addUser
	assert.NoError(t, me.database.First(&stored, "id = ?", au.ID).Error)
	assert.Equal(t, au.Timestamp, stored.Timestamp)

	// Offered again as is, it is recognised rather than refused
	payload, err = msgpack.Marshal(&au)
	assert.NoError(t, err)
	existing, fresh := me.handleAddUser(them.id(), payload, nil, false)
	assert.NotZero(t, existing)
	assert.False(t, fresh)
}

// confirmationBy builds the confirmation signer's device would send for an update
func confirmationBy(signer *Bounce, ug updateGroup, timestamp int64) (confirmation, *signature) {
	c := confirmation{SignedContentFrame: wire.SignedContentFrame{Signer: signer.localDeviceID,
		Nonce: newNonce()}, UpdateGroupID: ug.ID,
		Timestamp: timestamp,
	}
	c.ID = c.generateID()
	sig := testSignStruct(signer, typeConfirmation, &c)
	return c, sig
}

func confirmationsHeld(t *testing.T, b *Bounce, updateGroupID ID) int64 {
	t.Helper()
	var n int64
	assert.NoError(t, b.database.Model(&confirmation{}).Where("update_group_id = ?", updateGroupID).Count(&n).Error)
	return n
}

func TestAConfirmationCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	rename := updateGroup{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Actor: alice.currentUserID(),
		Target:    groupID,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("Renamed"),
		Timestamp: time.Now().Unix(),
	}
	rename.ID = rename.generateID()
	renamePayload, renameSig := signedBy(t, alice, rename)
	_, accepted := deliverSigned(me, alice.localDeviceID, renamePayload, renameSig, false)
	assert.True(t, accepted)

	// Alice's confirmation of her own rename is accepted
	c, cSig := confirmationBy(alice, rename, time.Now().Unix())
	_, accepted = deliverSigned(me, alice.localDeviceID, cSig.Payload, cSig, false)
	assert.True(t, accepted)

	// The same ID over a different timestamp is a different confirmation and is refused
	other := c
	other.Timestamp = c.Timestamp + 60
	otherPayload, otherSig := signedFrame(t, alice, typeConfirmation, &other)
	_, accepted = deliverSigned(me, alice.localDeviceID, otherPayload, otherSig, false)
	assert.False(t, accepted)
	var stored confirmation
	assert.NoError(t, me.database.First(&stored, "id = ?", c.ID).Error)
	assert.Equal(t, c.Timestamp, stored.Timestamp)
}

func TestADeviceConfirmsAnUpdateOnce(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	rename := updateGroup{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Actor: alice.currentUserID(),
		Target:    groupID,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("Renamed again"),
		Timestamp: time.Now().Unix(),
	}
	rename.ID = rename.generateID()
	renamePayload, renameSig := signedBy(t, alice, rename)
	_, accepted := deliverSigned(me, alice.localDeviceID, renamePayload, renameSig, false)
	assert.True(t, accepted)
	before := confirmationsHeld(t, me, rename.ID)

	// Bob's first confirmation is stored and passed on
	_, firstSig := confirmationBy(bob, rename, time.Now().Unix())
	_, accepted = deliverSigned(me, bob.localDeviceID, firstSig.Payload, firstSig, false)
	assert.True(t, accepted)
	assert.Equal(t, before+1, confirmationsHeld(t, me, rename.ID))

	// A hundred more from the same device, each a well-formed frame with its own nonce and ID, store nothing
	for i := 1; i <= 100; i++ {
		_, againSig := confirmationBy(bob, rename, time.Now().Unix()+int64(i))
		passedOn, accepted := deliverSigned(me, bob.localDeviceID, againSig.Payload, againSig, false)
		assert.False(t, accepted)
		assert.Zero(t, passedOn)
	}
	assert.Equal(t, before+1, confirmationsHeld(t, me, rename.ID))

	// Offering the one we hold again is recognised, so delivery is tracked for it
	held, fresh := deliverSigned(me, bob.localDeviceID, firstSig.Payload, firstSig, false)
	assert.NotZero(t, held)
	assert.False(t, fresh)
}

// Every frame whose content never changes once stored is content addressed.  For each one, the real thing from its
// author is accepted and a second definition of it under the same ID, from the same author, is refused with the
// first kept.  That is the whole point: an ID commits its author to one definition of the frame.

// signedFrame signs a frame the way the sending engine does, with b's device signing it
func signedFrame(t *testing.T, b *Bounce, frameType uint16, f interface{}) ([]byte, *signature) {
	t.Helper()
	payload, err := msgpack.Marshal(f)
	assert.NoError(t, err)
	return payload, b.signFrame(frameType, payload)
}

func testSignedSendable(t *testing.T, b *Bounce, frameType uint16, f interface{}) encodedSendable {
	t.Helper()
	payload, sig := signedFrame(t, b, frameType, f)
	return encodedSendable{
		frameType:  frameType,
		payload:    payload,
		sigVersion: sig.Version,
		sigData:    sig.wireData(),
	}
}

func TestADirectMessageCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	dm := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, WrittenAt: time.Now().Unix(),
		Author: alice.currentUserID(),
		Xor:    xor(alice.currentUserID(), me.currentUserID()),
		Text:   "Dinner at eight",
	}
	dm.ID = dm.generateID()
	dmPayload, dmSig := signedFrame(t, alice, typeDirectMessage, dm)
	_, accepted := deliverSigned(me, alice.localDeviceID, dmPayload, dmSig, false)
	assert.True(t, accepted)

	other := dm
	other.Text = "Dinner at nine"
	otherPayload, otherSig := signedFrame(t, alice, typeDirectMessage, other)
	_, accepted = deliverSigned(me, alice.localDeviceID, otherPayload, otherSig, false)
	assert.False(t, accepted, "a second text under the same message ID")

	var stored directMessage
	assert.NoError(t, me.database.First(&stored, "id = ?", dm.ID).Error)
	assert.Equal(t, "Dinner at eight", stored.Text)
}

func TestAMessagesAttachmentsArePartOfItsContent(t *testing.T) {
	t.Parallel()
	_, alice, _, groupID := createUsersAndGroups(t)
	gm := groupMessage{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, WrittenAt: time.Now().Unix(),
		Author:      alice.currentUserID(),
		Destination: groupID,
		Text:        "see attached",
		FileAttachments: []fileAttachment{
			{ID: NewID(), FileID: NewID(), Name: "minutes.pdf", Size: 1024},
		},
	}
	withAttachment := gm.generateID()

	// Changing the signed attachment content, or dropping it, is a different message
	renamed := gm
	renamed.FileAttachments = []fileAttachment{{ID: gm.FileAttachments[0].ID, FileID: gm.FileAttachments[0].FileID, Name: "agenda.pdf", Size: 1024}}
	assert.NotEqual(t, withAttachment, renamed.generateID())
	swapped := gm
	swapped.FileAttachments = []fileAttachment{{ID: gm.FileAttachments[0].ID, FileID: NewID(), Name: "minutes.pdf", Size: 1024}}
	assert.NotEqual(t, withAttachment, swapped.generateID())
	none := gm
	none.FileAttachments = nil
	assert.NotEqual(t, withAttachment, none.generateID())

	// Local storage IDs and parent foreign keys are not message content
	linked := gm
	linked.FileAttachments = []fileAttachment{{ID: NewID(), FileID: gm.FileAttachments[0].FileID, MessageID: withAttachment, Name: "minutes.pdf", Size: 1024}}
	assert.Equal(t, withAttachment, linked.generateID())
}

func TestASentMessageCarriesItsContentID(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	me.sendGroupMessage(groupID, "hello everyone", nil, NilID)
	var sent groupMessage
	assert.NoError(t, me.database.Preload("FileAttachments").Preload("ImageAttachments").Where("author = ? AND text = ?", me.currentUserID(), "hello everyone").First(&sent).Error)
	assert.True(t, idMatchesContent(&sent))
	awaitAck(t, me, alice, typeGroupMessage, sent.ID)

	me.sendDirectMessage(alice.currentUserID(), "just you", nil, NilID)
	var dm directMessage
	assert.NoError(t, me.database.Where("author = ? AND text = ?", me.currentUserID(), "just you").First(&dm).Error)
	assert.True(t, idMatchesContent(&dm))
}

func TestAnUpdateDMCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	ud := updateDM{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Actor: alice.currentUserID(),
		Target:    xor(alice.currentUserID(), me.currentUserID()),
		Timestamp: time.Now().Unix(),
		Type:      updateDMTypeChangeRetention,
		Data:      []byte{0, 0, 0, 0, 0, 0, 0, 1},
	}
	ud.ID = ud.generateID()
	udPayload, udSig := signedFrame(t, alice, typeUpdateDM, ud)
	_, accepted := deliverSigned(me, alice.localDeviceID, udPayload, udSig, false)
	assert.True(t, accepted)

	other := ud
	other.Data = []byte{0, 0, 0, 0, 0, 0, 0, 2}
	otherPayload, otherSig := signedFrame(t, alice, typeUpdateDM, other)
	_, accepted = deliverSigned(me, alice.localDeviceID, otherPayload, otherSig, false)
	assert.False(t, accepted)
}

func TestAnUpdateUserCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	uu := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.currentUserID(),
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeUpdateName,
		Data:      []byte("Alice B"),
	}
	uu.ID = uu.generateID()
	uuPayload, uuSig := signedFrame(t, alice, typeUpdateUser, uu)
	_, accepted := deliverSigned(me, alice.localDeviceID, uuPayload, uuSig, false)
	assert.True(t, accepted)

	other := uu
	other.Data = []byte("Alice C")
	otherPayload, otherSig := signedFrame(t, alice, typeUpdateUser, other)
	_, accepted = deliverSigned(me, alice.localDeviceID, otherPayload, otherSig, false)
	assert.False(t, accepted)
	var stored updateUser
	assert.NoError(t, me.database.First(&stored, "id = ?", uu.ID).Error)
	assert.Equal(t, "Alice B", string(stored.Data))
}

func TestAnUpdateDeviceCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	aliceDevice, ok := me.getDeviceByID(alice.localDeviceID)
	assert.True(t, ok)
	ud := updateDevice{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: aliceDevice.ID,
		Type:      updateDeviceTypeUpdateName,
		Data:      []byte("Laptop"),
		Timestamp: time.Now().Unix(),
	}
	ud.ID = ud.generateID()
	udPayload, udSig := signedFrame(t, alice, typeUpdateDevice, ud)
	_, accepted := deliverSigned(me, alice.localDeviceID, udPayload, udSig, false)
	assert.True(t, accepted)

	other := ud
	other.Data = []byte("Desktop")
	otherPayload, otherSig := signedFrame(t, alice, typeUpdateDevice, other)
	_, accepted = deliverSigned(me, alice.localDeviceID, otherPayload, otherSig, false)
	assert.False(t, accepted)
}

func TestAReadReceiptCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	me.sendGroupMessage(groupID, "read me", nil, NilID)
	var sent groupMessage
	assert.NoError(t, me.database.Where("text = ?", "read me").First(&sent).Error)
	awaitAck(t, me, alice, typeGroupMessage, sent.ID)

	rr := readReceipt{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Actor: alice.currentUserID(),
		Target:     sent.ID,
		TargetType: typeGroupMessage,
		Timestamp:  time.Now().Unix(),
	}
	rr.ID = rr.generateID()
	rrPayload, rrSig := signedFrame(t, alice, typeReadReceipt, rr)
	_, accepted := deliverSigned(me, alice.localDeviceID, rrPayload, rrSig, false)
	assert.True(t, accepted)

	other := rr
	other.Timestamp = rr.Timestamp + 60
	otherPayload, otherSig := signedFrame(t, alice, typeReadReceipt, other)
	_, accepted = deliverSigned(me, alice.localDeviceID, otherPayload, otherSig, false)
	assert.False(t, accepted)
}

func TestADeviceCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	phone := bnc01NewOnion()
	dev := introducedByBounce(alice.currentUserID(), alice, phone, time.Now().Unix())
	_, accepted := me.handleDevice(alice.localDeviceID, marshalPayload(dev), nil, false)
	assert.True(t, accepted)

	// The same device ID presented with another key and a genuine introduction of that key: refused, so a
	// later revocation of this ID cannot mean different devices on different nodes
	tablet := bnc01NewOnion()
	other := introducedByBounce(alice.currentUserID(), alice, tablet, dev.Timestamp)
	other.ID = dev.ID
	_, accepted = me.handleDevice(alice.localDeviceID, marshalPayload(other), nil, false)
	assert.False(t, accepted)
	_, known := me.getDeviceByID(tablet.id())
	assert.False(t, known)

	// A device whose introduction was altered after the ID was generated is also refused
	stranger := bnc01NewOnion()
	forged := introducedByBounce(alice.currentUserID(), alice, bnc01NewOnion(), time.Now().Unix())
	forged.Signature.PreexistingDevice = stranger.id()
	_, accepted = me.handleDevice(alice.localDeviceID, marshalPayload(forged), nil, false)
	assert.False(t, accepted)

	// And a device without a content ID inside a whole user record makes the record invalid everywhere
	var aliceRecord user
	assert.NoError(t, me.database.Preload("Devices.Signature").Preload("Devices.Listeners").First(&aliceRecord, "id = ?", alice.currentUserID()).Error)
	me.attachUserDeviceListeners(&aliceRecord)
	mislabelled := introducedByBounce(alice.currentUserID(), alice, bnc01NewOnion(), time.Now().Unix())
	mislabelled.ID = NewID()
	aliceRecord.Devices = append(aliceRecord.Devices, mislabelled)
	assert.False(t, me.hasValidDeviceGroup(aliceRecord))
}

// Files are content addressed too, with one exception made for what refers to them: the message, group or user that
// carries a file names the file's ID in its own content, so the file's ID is generated before they exist and cannot
// include what it is attached to or sent towards.

func TestAFileCannotBeRedefinedUnderItsID(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	data := []byte("the minutes of the meeting")
	assert.NoError(t, me.sendGroupMessage(groupID, "minutes attached", []OutgoingAttachment{{
		Name: "minutes.txt", Size: int64(len(data)), Reader: io.NopCloser(bytes.NewReader(data)),
	}}, NilID))
	var sent groupMessage
	assert.NoError(t, me.database.Preload("FileAttachments").First(&sent, "text = ?", "minutes attached").Error)
	var f file
	assert.NoError(t, me.database.First(&f, "id = ?", sent.FileAttachments[0].FileID).Error)
	assert.True(t, idMatchesContent(&f))
	assert.Equal(t, sent.ID, f.AttachedTo, "the file names the message that carries it")
	awaitAck(t, me, alice, typeFile, f.ID)

	// The same file ID claiming different data is refused, even signed by the real author
	other := f
	other.Hash = hashString(protocolSuite.Hash.Sum([]byte("different minutes")))
	otherPayload, otherSig := signedFrame(t, me, typeFile, other)
	_, accepted := deliverSigned(alice, me.localDeviceID, otherPayload, otherSig, false)
	assert.False(t, accepted)

	// Whereas where it is attached is not content, so the author may attach one file to two things under one ID
	elsewhere := f
	elsewhere.AttachedTo = NewID()
	assert.Equal(t, f.ID, elsewhere.generateID())
}

// onePixelPNG is the smallest real image the engine accepts as an icon, now that creations validate theirs
func onePixelPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	assert.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))))
	return buf.Bytes()
}

func TestAnIconIsPreparedBeforeWhatCarriesIt(t *testing.T) {
	t.Parallel()
	me, _, _, _ := createUsersAndGroups(t)
	image := onePixelPNG(t)

	// A new group names its icon in the creation, and the icon's file carries the content ID and is attached to the group
	assert.NoError(t, me.createGroup(NewGroup{Name: "Iconic", Image: image, Retention: 3600}))
	var g group
	assert.NoError(t, me.database.First(&g, "name = ?", "Iconic").Error)
	iconID, err := ParseID(g.Images)
	assert.NoError(t, err)
	var icon file
	assert.NoError(t, me.database.First(&icon, "id = ?", iconID).Error)
	assert.True(t, idMatchesContent(&icon))
	assert.Equal(t, g.ID, icon.AttachedTo)
	assert.Equal(t, g.ID, icon.Destination)
}

func TestAGroupCreationIsBoundedLikeAnInvite(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)

	// A creation whose group blob is over the invite cap is refused before anything looks inside it
	oversized := groupCreation{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID, Nonce: newNonce()}, Timestamp: time.Now().Unix(), Data: make([]byte, maximumUserRecordBytes+1)}
	oversized.ID = oversized.generateID()
	oversizedPayload, oversizedSig := signedFrame(t, alice, typeGroupCreation, oversized)
	_, accepted := deliverSigned(me, alice.localDeviceID, oversizedPayload, oversizedSig, false)
	assert.False(t, accepted)
	var stored int64
	assert.NoError(t, me.database.Model(&groupCreation{}).Where("id = ?", oversized.ID).Count(&stored).Error)
	assert.Equal(t, int64(0), stored)

	// The largest legitimate creation, a creator with the maximum devices and the longest names, is well under it.
	// Clone a realistic introduced device template to measure exact wire headroom without generating 1,023 ML-DSA keys.
	creator, _ := alice.currentUser()
	alice.attachUserDeviceListeners(&creator)
	sample := introducedByBounce(creator.ID, alice, bnc01NewOnion(), time.Now().Unix())
	for i := 1; i < defaultMaximumDevicesPerUser; i++ {
		d := sample
		d.ID = NewID()
		creator.Devices = append(creator.Devices, d)
	}
	creator.Name = strings.Repeat("名", MaximumNameLength)
	largest, err := msgpack.Marshal(group{
		Name: strings.Repeat("名", MaximumNameLength), Images: NewID().String(), CreatedBy: creator.ID,
		CreatedAt: time.Now().Unix(), Users: []user{creator}, Admins: creator.ID.String(),
	})
	assert.NoError(t, err)
	assert.True(t, len(largest) < maximumUserRecordBytes*2/3, "headroom under the cap")
}

func TestContentIDsBindSignerAcrossSignedFrames(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	now := time.Now().Unix()

	// Introduce a second sibling device for Alice so both devices are valid unrevoked signers of Alice.
	siblingKey := bnc01NewOnion()
	siblingDev := introducedByBounce(alice.currentUserID(), alice, siblingKey, now-60)
	_, accepted := me.handleDevice(alice.localDeviceID, marshalPayload(siblingDev), nil, false)
	assert.True(t, accepted)

	rewrapUnderSibling := func(frameType uint16, payload []byte) *signature {
		t.Helper()
		return &signature{
			FrameType: frameType,
			Version:   siblingKey.sigGen,
			DeviceID:  siblingKey.id(),
			Data:      siblingKey.signDevice(signedFrameHash(frameType, payload), deviceSignedContainerContext),
			Payload:   payload,
		}
	}

	// Build a genuine group message signed by Alice's honest device.
	honestGM := groupMessage{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, WrittenAt: now,
		Author:      alice.currentUserID(),
		Destination: groupID,
		Text:        "honest group message",
	}
	honestGM.ID = honestGM.generateID()
	gmPayload, honestGMSig := signedFrame(t, alice, typeGroupMessage, honestGM)

	// Sibling re-wrapping the exact honest payload under its own key must be rejected because the ID binds Signer.
	br, accepted := deliverSigned(me, siblingKey.id(), gmPayload, rewrapUnderSibling(typeGroupMessage, gmPayload), false)
	assert.False(t, accepted, "sibling-resigned groupMessage must be rejected")
	assert.True(t, br == nil)

	// Honest copy is then accepted and stored under Alice's honest signer.
	br, accepted = deliverSigned(me, alice.localDeviceID, gmPayload, honestGMSig, false)
	assert.True(t, accepted)
	assert.True(t, br != nil)
	var storedGM groupMessage
	assert.NoError(t, me.database.First(&storedGM, "id = ?", honestGM.ID).Error)
	assert.Equal(t, alice.localDeviceID, storedGM.Signer)

	// Verify Signer binding on every other signed frame content-ID type as well.
	honestDM := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, WrittenAt: now,
		Author: alice.currentUserID(),
		Xor:    xor(alice.currentUserID(), me.currentUserID()),
		Text:   "honest dm",
	}
	honestDM.ID = honestDM.generateID()
	dmPayload, err := msgpack.Marshal(honestDM)
	assert.NoError(t, err)
	_, accepted = deliverSigned(me, siblingKey.id(), dmPayload, rewrapUnderSibling(typeDirectMessage, dmPayload), false)
	assert.False(t, accepted, "sibling-resigned directMessage must be rejected")

	honestUU := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: alice.currentUserID(),
		Timestamp: now,
		Type:      updateUserTypeUpdateName,
		Data:      []byte("Alice Signed"),
	}
	honestUU.ID = honestUU.generateID()
	uuPayload, err := msgpack.Marshal(honestUU)
	assert.NoError(t, err)
	_, accepted = deliverSigned(me, siblingKey.id(), uuPayload, rewrapUnderSibling(typeUpdateUser, uuPayload), false)
	assert.False(t, accepted, "sibling-resigned updateUser must be rejected")

	honestUDM := updateDM{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Actor: alice.currentUserID(),
		Target:    xor(alice.currentUserID(), me.currentUserID()),
		Timestamp: now,
		Type:      updateDMTypeChangeRetention,
		Data:      []byte{0, 0, 0, 0, 0, 0, 0, 1},
	}
	honestUDM.ID = honestUDM.generateID()
	udmPayload, err := msgpack.Marshal(honestUDM)
	assert.NoError(t, err)
	_, accepted = deliverSigned(me, siblingKey.id(), udmPayload, rewrapUnderSibling(typeUpdateDM, udmPayload), false)
	assert.False(t, accepted, "sibling-resigned updateDM must be rejected")

	aliceDev, ok := me.getDeviceByID(alice.localDeviceID)
	assert.True(t, ok)
	honestUDev := updateDevice{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Target: aliceDev.ID,
		Type:      updateDeviceTypeUpdateName,
		Data:      []byte("Alice Laptop"),
		Timestamp: now,
	}
	honestUDev.ID = honestUDev.generateID()
	udevPayload, err := msgpack.Marshal(honestUDev)
	assert.NoError(t, err)
	_, accepted = deliverSigned(me, siblingKey.id(), udevPayload, rewrapUnderSibling(typeUpdateDevice, udevPayload), false)
	assert.False(t, accepted, "sibling-resigned updateDevice must be rejected")

	honestRR := readReceipt{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, Actor: alice.currentUserID(),
		Target:     honestGM.ID,
		TargetType: typeGroupMessage,
		Timestamp:  now,
	}
	honestRR.ID = honestRR.generateID()
	rrPayload, err := msgpack.Marshal(honestRR)
	assert.NoError(t, err)
	_, accepted = deliverSigned(me, siblingKey.id(), rrPayload, rewrapUnderSibling(typeReadReceipt, rrPayload), false)
	assert.False(t, accepted, "sibling-resigned readReceipt must be rejected")

	// Direct content-ID check for the remaining types (groupCreation, updateSettings, file).
	gc := groupCreation{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID, Nonce: newNonce()}, Timestamp: now, Data: []byte("g")}
	gcSibling := gc
	gcSibling.Signer = siblingKey.id()
	assert.NotEqual(t, gc.generateID(), gcSibling.generateID(), "groupCreation ID must bind Signer")

	us := updateSettings{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID, Nonce: newNonce()}, Timestamp: now, Type: updateSettingsTypeSetDefaultReadReceipts, Data: []byte{0}}
	usSibling := us
	usSibling.Signer = siblingKey.id()
	assert.NotEqual(t, us.generateID(), usSibling.generateID(), "updateSettings ID must bind Signer")

	f := file{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID, Nonce: newNonce()}, Type: fileTypeMessageAttachment, Hash: "h", Size: 1, HashList: "h", Scope: scopeGroup, Author: alice.currentUserID(), Timestamp: now}
	fSibling := f
	fSibling.Signer = siblingKey.id()
	assert.NotEqual(t, f.generateID(), fSibling.generateID(), "file ID must bind Signer")
}

func TestMalformedMsgpackCannotTriggerUnboundedAllocationsOrDeepNesting(t *testing.T) {
	// Not t.Parallel(): asserts process-wide runtime.ReadMemStats allocation delta.
	b := newBounceUser("Alice")
	t.Cleanup(b.Shutdown)

	// 1. A tiny signedFrameBlob whose Payload field declares Bin32(128 MiB) must be rejected without
	// allocating 128 MiB before hitting EOF.
	bin32Frame := []byte{
		0x81,                                    // fixmap(1)
		0xa7, 'P', 'a', 'y', 'l', 'o', 'a', 'd', // fixstr("Payload")
		0xc6, 0x08, 0x00, 0x00, 0x00, // bin32(128 MiB), 0 data bytes follow
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := b.parseSignedFrameBlob(typeDirectMessage, bin32Frame)
	runtime.ReadMemStats(&after)
	assert.Error(t, err, "truncated Bin32 signedFrameBlob must be rejected")
	assert.True(t, after.TotalAlloc-before.TotalAlloc < 1024*1024,
		"tiny Bin32 frame allocated %d bytes (expected < 1 MiB)", after.TotalAlloc-before.TotalAlloc)

	// 2. A tiny ack whose References field declares Array32(1,000,000) must be rejected without
	// preallocating tens of megabytes of frameReference structs.
	array32Ack := []byte{
		0x81,                                                   // fixmap(1)
		0xaa, 'R', 'e', 'f', 'e', 'r', 'e', 'n', 'c', 'e', 's', // fixstr("References")
		0xdd, 0x00, 0x0f, 0x42, 0x40, // array32(1,000,000), 0 elements follow
	}
	runtime.ReadMemStats(&before)
	b.handleAck(b.localDeviceID, array32Ack, nil, false)
	runtime.ReadMemStats(&after)
	assert.True(t, after.TotalAlloc-before.TotalAlloc < 1024*1024,
		"tiny Array32 frame allocated %d bytes (expected < 1 MiB)", after.TotalAlloc-before.TotalAlloc)

	// 3. A deeply nested unknown field inside an otherwise valid ack must be rejected before msgpack's
	// recursive Skip() traverses it (without validation, msgpack.Unmarshal silently skips it and records delivery).
	myDev, ok := b.getDeviceByID(b.localDeviceID)
	assert.True(t, ok)
	targetID := myDev.ID
	deepAck := []byte{
		0x82,      // fixmap(2)
		0xa1, 'X', // unknown key "X"
	}
	deepAck = append(deepAck, bytes.Repeat([]byte{0x91}, 256)...) // 256 nested fixarray(1)
	deepAck = append(deepAck, 0xc0)                               // nil leaf
	deepAck = append(deepAck, 0xaa)
	deepAck = append(deepAck, []byte("References")...)
	deepAck = append(deepAck, 0x91, 0x82) // 1-element array of 2-field map
	deepAck = append(deepAck, 0xa7)
	deepAck = append(deepAck, []byte("FrameID")...)
	deepAck = append(deepAck, 0xc4, 32)
	deepAck = append(deepAck, targetID[:]...)
	deepAck = append(deepAck, 0xa4)
	deepAck = append(deepAck, []byte("Type")...)
	deepAck = append(deepAck, 0xcd)
	deepAck = binary.BigEndian.AppendUint16(deepAck, typeDevice)

	b.handleAck(b.localDeviceID, deepAck, nil, false)

	var delivered int64
	assert.NoError(t, b.database.Model(&deliveryRecord{}).
		Where("frame_id = ? AND frame_type = ? AND destination = ?", targetID, typeDevice, b.localDeviceID).
		Count(&delivered).Error)
	assert.Equal(t, int64(0), delivered, "deeply nested msgpack ack must be rejected before decoding")
}

func TestWireTypeCapsAndUpdateGroupConfirmationsStripped(t *testing.T) {
	t.Parallel()
	// Control and metadata frame types must be rejected at readFrame before allocating a multi-MiB buffer,
	// even when received from a known device that holds allowLargeFrames.
	cappedTypes := []uint16{
		typeDevice,
		typeDraft,
		typeChunkOffer,
		typeGroupCreation,
		typeGroupKeyRequest,
		typeSyncDeviceRequest,
		typeSyncDeviceRequestAccepted,
	}
	for _, ft := range cappedTypes {
		client, server := net.Pipe()
		header := make([]byte, headerSize)
		binary.BigEndian.PutUint16(header[0:2], ft)
		binary.BigEndian.PutUint32(header[2:6], maximumPayloadByFrameType[ft]+1)
		go func() {
			_, _ = client.Write(header)
			_ = client.Close()
		}()
		_, _, _, _, err := readFrame(server, true)
		_ = server.Close()
		assert.Equal(t, errFrameTypePayloadTooLarge, err, "frame type %d must be rejected by per-type wire cap", ft)
	}

	// updateGroup.Confirmations must not cross the wire in msgpack.
	ug := updateGroup{SignedContentFrame: wire.SignedContentFrame{ID: NewID(),
		Nonce: newNonce()}, Actor: NewID(),
		Target:        NewID(),
		Timestamp:     time.Now().Unix(),
		Type:          updateGroupTypeChangeName,
		Data:          []byte("Name"),
		Confirmations: []confirmation{{ID: NewID(), UpdateGroupID: NewID()}},
	}
	encoded, err := msgpack.Marshal(&ug)
	assert.NoError(t, err)
	var decoded updateGroup
	assert.NoError(t, msgpack.Unmarshal(encoded, &decoded))
	assert.Equal(t, 0, len(decoded.Confirmations), "updateGroup.Confirmations must be stripped from wire msgpack")
}
