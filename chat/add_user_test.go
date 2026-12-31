package chat

import (
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"strings"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

func makeMutuallySignedAddUser(t *testing.T, offerBounce, requesterBounce *Bounce) (addUser, []byte) {
	t.Helper()
	offerUser, ok := offerBounce.currentUser()
	assert.True(t, ok)
	offerBounce.attachUserDeviceListeners(&offerUser)
	offerBounce.attachUserUpdates(&offerUser)
	requesterUser, ok := requesterBounce.currentUser()
	assert.True(t, ok)
	requesterBounce.attachUserDeviceListeners(&requesterUser)
	requesterBounce.attachUserUpdates(&requesterUser)
	offerBytes, err := msgpack.Marshal(offerUser)
	assert.NoError(t, err)
	requesterBytes, err := msgpack.Marshal(requesterUser)
	assert.NoError(t, err)

	au := addUser{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, Xor: xor(offerUser.ID, requesterUser.ID),
		Timestamp:       time.Now().Unix(),
		OfferUser:       offerBytes,
		RequesterUser:   requesterBytes,
		OfferDevice:     offerBounce.localDeviceID,
		RequesterDevice: requesterBounce.localDeviceID,
	}
	digest := addUserSignatureDigest(au.Nonce, au.Timestamp, au.OfferUser, au.RequesterUser, au.OfferDevice, au.RequesterDevice, au.DMKeyData)
	au.OfferSignature = offerBounce.signAsLocalDevice(digest, deviceAddUserContext)
	au.RequesterSignature = requesterBounce.signAsLocalDevice(digest, deviceAddUserContext)
	au.ID = au.generateID()
	payload, err := msgpack.Marshal(&au)
	assert.NoError(t, err)
	return au, payload
}

func TestAddUserCannotBeReMintedOrDeliveredByUnauthorizedPeer(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	mallory := newBounceUser("Mallory")
	t.Cleanup(mallory.Shutdown)
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)

	// Complete a real friend-add handshake between me (offerer) and mallory (requester).
	assert.NoError(t, mallory.requestToAddUser(me.newAddUserString()))
	var origAU addUser
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := me.database.Where("xor = ?", xor(me.currentUserID(), mallory.currentUserID())).First(&origAU).Error; err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	assert.NotEqual(t, NilID, origAU.ID)

	// Mallory cannot unilaterally re-mint origAU with a new nonce (even with her own fresh signature).
	reminted := origAU
	reminted.Nonce = newNonce()
	remintedDigest := addUserSignatureDigest(reminted.Nonce, reminted.Timestamp, reminted.OfferUser, reminted.RequesterUser, reminted.OfferDevice, reminted.RequesterDevice, reminted.DMKeyData)
	reminted.RequesterSignature = mallory.signAsLocalDevice(remintedDigest, deviceAddUserContext)
	reminted.ID = reminted.generateID()
	remintedBytes, err := msgpack.Marshal(&reminted)
	assert.NoError(t, err)
	br, accepted := me.handleAddUser(mallory.localDeviceID, remintedBytes, nil, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	// Mallory cannot unilaterally re-mint origAU with a modified OfferUser record (e.g. padded Images).
	var paddedMe user
	assert.NoError(t, msgpack.Unmarshal(origAU.OfferUser, &paddedMe))
	paddedMe.Images = NewID().String()
	paddedBytes, err := msgpack.Marshal(paddedMe)
	assert.NoError(t, err)
	padded := origAU
	padded.Nonce = newNonce()
	padded.OfferUser = paddedBytes
	paddedDigest := addUserSignatureDigest(padded.Nonce, padded.Timestamp, padded.OfferUser, padded.RequesterUser, padded.OfferDevice, padded.RequesterDevice, padded.DMKeyData)
	padded.RequesterSignature = mallory.signAsLocalDevice(paddedDigest, deviceAddUserContext)
	padded.ID = padded.generateID()
	paddedBytesFrame, err := msgpack.Marshal(&padded)
	assert.NoError(t, err)
	br, accepted = me.handleAddUser(mallory.localDeviceID, paddedBytesFrame, nil, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	// A completely valid mutually-signed addUser delivered by an unrelated stranger device must be rejected.
	_, carolPayload := makeMutuallySignedAddUser(t, me, carol)
	strangerID := bnc01NewOnion().id()
	br, accepted = me.handleAddUser(strangerID, carolPayload, nil, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)
	var carolRow user
	assert.Error(t, me.database.Where("id = ?", carol.currentUserID()).First(&carolRow).Error)

	// The exact same frame delivered by Carol's own device is accepted.
	br, accepted = me.handleAddUser(carol.localDeviceID, carolPayload, nil, false)
	assert.True(t, accepted)
	assert.True(t, br != nil)
	assert.NoError(t, me.database.Where("id = ?", carol.currentUserID()).First(&carolRow).Error)
}

func TestAddUserBlockedCounterpartyAndDuplicatePairSuppression(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	mallory := newBounceUser("Mallory")
	t.Cleanup(mallory.Shutdown)

	// Pair a sync device first, then take it offline so we can test sync-delivered addUser for a blocked contact.
	meSync := newBounce()
	t.Cleanup(meSync.Shutdown)
	assert.NoError(t, meSync.requestToSync(me.newSyncString()))
	awaitEventOfType(t, meSync, "SyncDeviceRequestAccepted", 3*time.Second)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := me.getDeviceByID(meSync.localDeviceID); found {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	meSync.network.(*testnet).setOffline(true)
	sever(t, me, meSync)
	meSync.networkOffline()

	// Initial mutually-signed addUser between me and mallory.
	origAU, origPayload := makeMutuallySignedAddUser(t, me, mallory)
	br, accepted := me.handleAddUser(mallory.localDeviceID, origPayload, nil, false)
	assert.True(t, accepted)
	assert.True(t, br != nil)

	// A second distinct mutually-signed addUser for the same existing pair must not create a duplicate row.
	_, secondPayload := makeMutuallySignedAddUser(t, me, mallory)
	br, accepted = me.handleAddUser(mallory.localDeviceID, secondPayload, nil, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)

	pairXor := xor(me.currentUserID(), mallory.currentUserID())
	var auCount int64
	assert.NoError(t, me.database.Model(&addUser{}).Where("xor = ?", pairXor).Count(&auCount).Error)
	assert.Equal(t, int64(1), auCount)

	// Block Mallory, wait for the async updateDM to persist, and remove the existing add_users row
	// so the block check itself is exercised.
	assert.NoError(t, me.blockUser(mallory.currentUserID()))
	var blockUD updateDM
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := me.database.Where("target = ? AND type = ?", pairXor, updateDMTypeSetBlocked).First(&blockUD).Error; err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	assert.NotEqual(t, NilID, blockUD.ID)
	assert.True(t, me.blockedUser(mallory.currentUserID()))
	assert.NoError(t, me.database.Delete(&origAU).Error)

	// Re-delivering from Mallory's device while Mallory is blocked must be dropped without storing.
	br, accepted = me.handleAddUser(mallory.localDeviceID, origPayload, nil, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)
	assert.NoError(t, me.database.Model(&addUser{}).Where("xor = ?", pairXor).Count(&auCount).Error)
	assert.Equal(t, int64(0), auCount)

	// Delivering the historical addUser from our own sync device is allowed (initial sync) so the user row
	// exists for the block updateDM to apply, and never unblocks a blocked user.
	br, accepted = meSync.handleAddUser(me.localDeviceID, origPayload, nil, false)
	assert.True(t, accepted)
	assert.True(t, br != nil)
	_, accepted = deliverStored(meSync, me.localDeviceID, me, &blockUD, false)
	assert.True(t, accepted)
	var syncedMallory user
	assert.NoError(t, meSync.database.Where("id = ?", mallory.currentUserID()).First(&syncedMallory).Error)
	assert.True(t, syncedMallory.Blocked, "a blocked counterparty learned via sync addUser + block updateDM must be blocked")

	// Even when our own sync device re-delivers addUser for an already-blocked user, they stay blocked.
	br, accepted = me.handleAddUser(meSync.localDeviceID, origPayload, nil, false)
	assert.True(t, accepted)
	assert.True(t, br != nil)
	var meMallory user
	assert.NoError(t, me.database.Where("id = ?", mallory.currentUserID()).First(&meMallory).Error)
	assert.True(t, meMallory.Blocked, "sync-delivered addUser must never unblock an already-blocked user")

	// getAddUsersToOffer must return the addUser ID without failing under Select("add_users.id").
	refs := meSync.getAddUsersToOffer(NewID(), meSync.currentUserID(), 0)
	foundOrig := false
	for _, ref := range refs {
		if ref.Type == typeAddUser && ref.FrameID == origAU.ID {
			foundOrig = true
			break
		}
	}
	assert.True(t, foundOrig)
}

func TestValidUserRecordBoundsImagesEncryptedDevicesAndSize(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	cu, ok := me.currentUser()
	assert.True(t, ok)

	// Images history cap
	imgIDs := make([]string, maximumUserImages)
	for i := range imgIDs {
		imgIDs[i] = NewID().String()
	}
	cu.Images = strings.Join(imgIDs, ",")
	assert.NoError(t, validUserRecord(cu))
	cu.Images = strings.Join(append(imgIDs, NewID().String()), ",")
	assert.Error(t, validUserRecord(cu))
	cu.Images = ""

	// EncryptedDevices cap
	devIDs := make([]string, maximumEncryptedDevicesPerUser)
	for i := range devIDs {
		devIDs[i] = NewID().String()
	}
	cu.EncryptedDevices = strings.Join(devIDs, ",")
	assert.NoError(t, validUserRecord(cu))
	cu.EncryptedDevices = strings.Join(append(devIDs, NewID().String()), ",")
	assert.Error(t, validUserRecord(cu))
	cu.EncryptedDevices = ""

	// PublicKEMKey validation
	validGen, validPub, _, err := generateKEMKey()
	assert.NoError(t, err)
	cu.KEMGeneration = validGen
	cu.PublicKEMKey = validPub
	assert.NoError(t, validUserRecord(cu))
	cu.KEMGeneration = 0
	assert.Error(t, validUserRecord(cu))
	cu.KEMGeneration = validGen
	cu.PublicKEMKey = make([]byte, 64)
	assert.Error(t, validUserRecord(cu))
	cu.KEMGeneration = 0
	cu.PublicKEMKey = nil

	// Oversized OfferUser / RequesterUser rejected before unmarshalling in handleAddUser
	oversized := addUser{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, Xor: NewID(),
		Timestamp:       time.Now().Unix(),
		OfferUser:       make([]byte, maximumAddUserRecordSize+1),
		RequesterUser:   []byte("small"),
		OfferDevice:     me.localDeviceID,
		RequesterDevice: bnc01NewOnion().id(),
	}
	oversized.ID = oversized.generateID()
	oversizedBytes, err := msgpack.Marshal(&oversized)
	assert.NoError(t, err)
	br, accepted := me.handleAddUser(oversized.RequesterDevice, oversizedBytes, nil, false)
	assert.False(t, accepted)
	assert.True(t, br == nil)
}

func TestAddUserOffersKeepRecentSecretsUpToCap(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)

	secretOf := func(syncStr string) string {
		_, _, _, secret, err := me.parseSyncString(syncStr)
		assert.NoError(t, err)
		return secret
	}

	// Generating a second offer must not invalidate the first while within the window.
	first := secretOf(me.newAddUserString())
	second := secretOf(me.newAddUserString())
	assert.NotEqual(t, first, second)

	_, found, repeat := me.claimAddUserOffer(first)
	assert.True(t, found && !repeat, "earlier add-user offer should still be claimable after regenerating")

	// Claiming consumes only that secret: replaying it is a repeat, while the second stays valid.
	_, found, repeat = me.claimAddUserOffer(first)
	assert.True(t, found && repeat, "claimed add-user offer must not be reusable")
	_, found, repeat = me.claimAddUserOffer(second)
	assert.True(t, found && !repeat, "second add-user offer should remain valid after first is claimed")

	// Expired offers are pruned when creating a new one.
	expiredSecret := "expired-add-user-secret"
	assert.NoError(t, me.database.Create(&addUserOffer{
		Timestamp: time.Now().Unix() - defaultAddUserOfferValidForSeconds - 10,
		Secret:    expiredSecret,
	}).Error)

	// Generating more than maximumActiveAddUserOffers keeps only the newest cap.
	generated := make([]string, maximumActiveAddUserOffers+2)
	for i := range generated {
		generated[i] = secretOf(me.newAddUserString())
	}

	var count int64
	assert.NoError(t, me.database.Model(&addUserOffer{}).Where("secret = ?", expiredSecret).Count(&count).Error)
	assert.Equal(t, int64(0), count, "expired add-user offer should have been pruned")

	for i := 0; i < 2; i++ {
		_, found, _ := me.claimAddUserOffer(generated[i])
		assert.False(t, found, "oldest add-user offer beyond cap should be evicted")
	}
	for i := 2; i < len(generated); i++ {
		_, found, repeat := me.claimAddUserOffer(generated[i])
		assert.True(t, found && !repeat, "recent add-user offer within cap should remain claimable")
	}
}

func TestAddUserIgnoresCarriedUnknownGenerationKEMUpdate(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)

	// Build a signed ReplaceKEMPublicKey updateUser for an unknown future generation (99),
	// timestamped newer than Carol's valid gen-1 key.
	futurePubPayload, err := marshalKEMPublicKeyPayload(99, make([]byte, 2048))
	assert.NoError(t, err)
	futureUU := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: carol.localDeviceID,
		Nonce: newNonce()}, Target: carol.currentUserID(),
		Timestamp: time.Now().Unix() + 60,
		Type:      updateUserTypeReplaceKEMPublicKey,
		Data:      futurePubPayload,
	}
	futureUU.ID = futureUU.generateID()
	futurePayload, futureSig := signedFrame(t, carol, typeUpdateUser, futureUU)
	futureBlob, err := msgpack.Marshal(&signedFrameBlob{
		Payload:          futurePayload,
		SignatureVersion: futureSig.Version,
		SignatureData:    futureSig.wireData(),
	})
	assert.NoError(t, err)

	// 1. Direct check: a user carrying ONLY an unknown-generation ReplaceKEMPublicKey returns (0, nil).
	carolOnlyFuture := mustCurrentUser(carol)
	carolOnlyFuture.UserUpdates = [][]byte{futureBlob}
	gen, pub := me.extractAuthenticatedKEMPublicKey(carolOnlyFuture)
	assert.Equal(t, uint32(0), gen)
	assert.True(t, pub == nil)

	// 2. End-to-end addUser: Carol carries both her genuine gen-1 ReplaceKEMPublicKey and the newer
	// unknown-generation gen-99 one. Me must accept the contact add and adopt the valid gen-1 key.
	offerUser, ok := me.currentUser()
	assert.True(t, ok)
	me.attachUserDeviceListeners(&offerUser)
	me.attachUserUpdates(&offerUser)

	requesterUser, ok := carol.currentUser()
	assert.True(t, ok)
	carol.attachUserDeviceListeners(&requesterUser)
	carol.attachUserUpdates(&requesterUser)
	requesterUser.UserUpdates = append(requesterUser.UserUpdates, futureBlob)

	offerBytes, err := msgpack.Marshal(offerUser)
	assert.NoError(t, err)
	requesterBytes, err := msgpack.Marshal(requesterUser)
	assert.NoError(t, err)

	au := addUser{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, Xor: xor(offerUser.ID, requesterUser.ID),
		Timestamp:       time.Now().Unix(),
		OfferUser:       offerBytes,
		RequesterUser:   requesterBytes,
		OfferDevice:     me.localDeviceID,
		RequesterDevice: carol.localDeviceID,
	}
	digest := addUserSignatureDigest(au.Nonce, au.Timestamp, au.OfferUser, au.RequesterUser, au.OfferDevice, au.RequesterDevice, au.DMKeyData)
	au.OfferSignature = me.signAsLocalDevice(digest, deviceAddUserContext)
	au.RequesterSignature = carol.signAsLocalDevice(digest, deviceAddUserContext)
	au.ID = au.generateID()
	auPayload, err := msgpack.Marshal(&au)
	assert.NoError(t, err)

	br, accepted := me.handleAddUser(carol.localDeviceID, auPayload, nil, false)
	assert.True(t, accepted)
	assert.True(t, br != nil)

	var savedCarol user
	assert.NoError(t, me.database.Where("id = ?", carol.currentUserID()).First(&savedCarol).Error)
	assert.Equal(t, requesterUser.KEMGeneration, savedCarol.KEMGeneration)
	assert.Equal(t, requesterUser.PublicKEMKey, savedCarol.PublicKEMKey, "valid gen-1 KEM key must be adopted while unknown gen-99 carried update is skipped")
}
