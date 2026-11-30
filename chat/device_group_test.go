package chat

import (
	"crypto/ecdh"
	"crypto/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

// A device group is validated in full whenever a whole user record arrives, but a single new device is checked only
// against the device that introduced it.  Every device we hold was accepted one of those two ways, so the stored
// group is already valid and the new device can only break the properties that involve it.  That keeps the cost of
// learning a device constant no matter how many a user has, which is what lets users have many of them.

// countingNetwork counts signature verifications so a test can say exactly how much work a check did
type countingNetwork struct {
	Network
	verifications atomic.Int64
}

func (n *countingNetwork) VerifySignature(address string, data []byte, signature []byte) bool {
	n.verifications.Add(1)
	return n.Network.VerifySignature(address, data, signature)
}

// validatorFor returns a validator over b's database whose signature verifications are counted.  The validators only
// touch the database and the network, so a bare engine with those two fields is enough and nothing running inside b
// sees the counting network.
func validatorFor(b *Bounce) (*Bounce, *countingNetwork) {
	counting := &countingNetwork{Network: b.network}
	return &Bounce{database: b.database, network: counting}, counting
}

// introducedBy builds a device for owner introduced by the device at introducer's address, with both signatures made
// by the keys given.  Passing a different key as introducerKey than the one behind the introducer address forges it.
func introducedBy(owner ID, introducer string, introducerKey *bnc01Onion, newDevice *bnc01Onion, timestamp int64) device {
	d := device{
		Nonce:     newNonce(),
		UserID:    owner,
		Address:   newDevice.addr(),
		Timestamp: timestamp,
		Signature: &introductionSignature{
			PreexistingDevice:            introducer,
			SignatureOfPreexistingDevice: newDevice.sign(deviceIntroductionRequestHash(newDevice.addr(), introducer)),
		},
	}
	d.Signature.SignatureOfNewDevice = introducerKey.sign(deviceIntroductionHash(d))
	d.ID = d.generateID()
	d.SelfSignature = newDevice.sign(deviceSelfSignatureHash(d.ID))
	return d
}

// introducedByBounce is introducedBy for an introducer that is a running engine, which signs with its real key
func introducedByBounce(owner ID, introducer *Bounce, newDevice *bnc01Onion, timestamp int64) device {
	d := device{
		Nonce:     newNonce(),
		UserID:    owner,
		Address:   newDevice.addr(),
		Timestamp: timestamp,
		Signature: &introductionSignature{
			PreexistingDevice:            introducer.network.Address(),
			SignatureOfPreexistingDevice: newDevice.sign(deviceIntroductionRequestHash(newDevice.addr(), introducer.network.Address())),
		},
	}
	d.Signature.SignatureOfNewDevice = introducer.network.Sign(deviceIntroductionHash(d))
	d.ID = d.generateID()
	d.SelfSignature = newDevice.sign(deviceSelfSignatureHash(d.ID))
	return d
}

// growDeviceGroup stores count more devices for owner in b's database, each legitimately introduced by introducer,
// as if they had been learned one at a time
func growDeviceGroup(t *testing.T, b *Bounce, owner ID, introducer *Bounce, count int) {
	t.Helper()
	added := make([]device, 0, count)
	for i := 0; i < count; i++ {
		added = append(added, introducedByBounce(owner, introducer, bnc01NewOnion(), time.Now().Unix()))
	}
	assert.NoError(t, b.database.CreateInBatches(&added, 100).Error)
}

func deviceCount(t *testing.T, b *Bounce, owner ID) int {
	t.Helper()
	var count int64
	assert.NoError(t, b.database.Model(&device{}).Where("user_id = ?", owner).Count(&count).Error)
	return int(count)
}

func TestLearningADeviceCostsTheSameHoweverManyTheUserHas(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)
	aliceID := alice.currentUserID()
	growDeviceGroup(t, me, aliceID, alice, 200)

	var aliceRecord user
	assert.NoError(t, me.database.Preload("Devices.Signature").First(&aliceRecord, "id = ?", aliceID).Error)
	assert.Equal(t, 201, len(aliceRecord.Devices))

	// One more device introduced by Alice's original: its self-signature and two introduction signatures are checked
	validator, counting := validatorFor(me)
	newest := introducedByBounce(aliceID, alice, bnc01NewOnion(), time.Now().Unix())
	assert.True(t, validator.isValidAddition(aliceRecord, newest))
	assert.Equal(t, int64(3), counting.verifications.Load())

	// Whereas taking the whole record at face value checks every uncached device and introduction in it
	// (Alice's original device was already verified during setup and memoized; the 200 new ones are checked now),
	// and a subsequent check reuses the memoized signature results.
	counting.verifications.Store(0)
	assert.True(t, validator.hasValidDeviceGroup(aliceRecord))
	assert.Equal(t, int64(3*200), counting.verifications.Load())
	counting.verifications.Store(0)
	assert.True(t, validator.hasValidDeviceGroup(aliceRecord))
	assert.Equal(t, int64(0), counting.verifications.Load())

	// And the device handler accepts it the same way
	_, accepted := me.handleDevice(alice.network.Address(), newest.getPayload(), false)
	assert.True(t, accepted)
	assert.Equal(t, 202, deviceCount(t, me, aliceID))
}

func TestANewDeviceIsOnlyAcceptedFromOneOfTheUsersDevices(t *testing.T) {
	me, alice, bob, _ := createUsersAndGroups(t)
	aliceID := alice.currentUserID()
	validator, _ := validatorFor(me)
	var aliceRecord user
	assert.NoError(t, me.database.Preload("Devices.Signature").First(&aliceRecord, "id = ?", aliceID).Error)
	now := time.Now().Unix()

	// The real thing, for contrast
	assert.True(t, validator.isValidAddition(aliceRecord, introducedByBounce(aliceID, alice, bnc01NewOnion(), now)))

	// Introduced by a device that is not Alice's, even one that signs correctly for itself
	stranger := bnc01NewOnion()
	assert.False(t, validator.isValidAddition(aliceRecord, introducedBy(aliceID, stranger.addr(), stranger, bnc01NewOnion(), now)),
		"the introducer must be one of the user's devices")
	assert.False(t, validator.isValidAddition(aliceRecord, introducedByBounce(aliceID, bob, bnc01NewOnion(), now)),
		"even a real device, when it belongs to someone else")

	// Introduced by Alice's device, but the introducer's signature is not hers
	assert.False(t, validator.isValidAddition(aliceRecord, introducedBy(aliceID, alice.network.Address(), stranger, bnc01NewOnion(), now)),
		"the introducer must have signed the new address")

	// The new device did not sign the introducer back
	forged := introducedByBounce(aliceID, alice, bnc01NewOnion(), now)
	forged.Signature.SignatureOfPreexistingDevice = stranger.sign(deviceIntroductionRequestHash(forged.Address, alice.network.Address()))
	assert.False(t, validator.isValidAddition(aliceRecord, forged), "the new device must have signed the introducer")

	// Claimed for a different user than the record it is checked against
	assert.False(t, validator.isValidAddition(aliceRecord, introducedByBounce(bob.currentUserID(), alice, bnc01NewOnion(), now)))

	// A second device with no introduction at all
	unintroducedKey := bnc01NewOnion()
	unintroduced := device{Nonce: newNonce(), UserID: aliceID, Address: unintroducedKey.addr(), Timestamp: now}
	unintroduced.ID = unintroduced.generateID()
	unintroduced.SelfSignature = unintroducedKey.sign(deviceSelfSignatureHash(unintroduced.ID))
	assert.False(t, validator.isValidAddition(aliceRecord, unintroduced),
		"only the original device has no introduction")

	// An address Alice already has
	again := introducedByBounce(aliceID, alice, bnc01NewOnion(), now)
	again.Address = alice.network.Address()
	again.Signature.SignatureOfPreexistingDevice = alice.network.Sign(deviceIntroductionRequestHash(again.Address, alice.network.Address()))
	again.Signature.SignatureOfNewDevice = alice.network.Sign(deviceIntroductionHash(again))
	again.ID = again.generateID()
	again.SelfSignature = alice.network.Sign(deviceSelfSignatureHash(again.ID))
	assert.False(t, validator.isValidAddition(aliceRecord, again))

	// An address that is Bob's device, even with Alice's own introduction of it in order
	taken := introducedByBounce(aliceID, alice, bnc01NewOnion(), now)
	taken.Address = bob.network.Address()
	taken.Signature.SignatureOfPreexistingDevice = bob.network.Sign(deviceIntroductionRequestHash(taken.Address, alice.network.Address()))
	taken.Signature.SignatureOfNewDevice = alice.network.Sign(deviceIntroductionHash(taken))
	taken.ID = taken.generateID()
	taken.SelfSignature = bob.network.Sign(deviceSelfSignatureHash(taken.ID))
	assert.False(t, validator.isValidAddition(aliceRecord, taken), "a device cannot change hands")

	// The handler path rejects the same way and stores nothing
	_, accepted := me.handleDevice(alice.network.Address(), forged.getPayload(), false)
	assert.False(t, accepted)
	assert.Equal(t, 1, deviceCount(t, me, aliceID))
}

func TestADeviceCannotBeReminted(t *testing.T) {
	_, alice, bob, _ := createUsersAndGroups(t)
	aliceID := alice.currentUserID()
	newKey := bnc01NewOnion()
	honest := introducedByBounce(aliceID, alice, newKey, time.Now().Unix())

	variant := honest
	variant.Nonce = newNonce()
	variant.Timestamp = honest.Timestamp + 100
	variant.ID = variant.generateID()
	assert.NotEqual(t, honest.ID, variant.ID)

	_, accepted := bob.handleDevice(bnc01NewOnion().addr(), variant.getPayload(), false)
	assert.False(t, accepted, "copied introduction signatures do not authorize a different device ID")
	_, exists := bob.getDeviceFromAddress(newKey.addr())
	assert.False(t, exists, "a re-minted device must not occupy the genuine device's address")

	_, accepted = bob.handleDevice(alice.network.Address(), honest.getPayload(), false)
	assert.True(t, accepted)
	stored, exists := bob.getDeviceFromAddress(newKey.addr())
	assert.True(t, exists)
	assert.Equal(t, honest.ID, stored.ID)
}

func TestADeviceCannotBeReboundToAnotherUser(t *testing.T) {
	me, alice, _, groupID := createUsersAndGroups(t)
	aliceUser, ok := alice.currentUser()
	assert.True(t, ok)

	forged := aliceUser.Devices[0]
	forged.UserID = NewID()
	forged.ID = forged.generateID()
	impostor := user{ID: forged.UserID, Name: "Impostor", Devices: []device{forged}}

	assert.False(t, me.createNewUserIfNeeded(impostor, groupID), "a copied device cannot approve a new user binding")
	var storedImpostor user
	assert.Error(t, me.database.Where("id = ?", impostor.ID).First(&storedImpostor).Error)
	stored, exists := me.getDeviceFromAddress(forged.Address)
	assert.True(t, exists)
	assert.Equal(t, aliceUser.ID, stored.UserID)
}

func TestIsValidAdditionUsesRevokeKeepList(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)
	aliceID := alice.currentUserID()
	validator, _ := validatorFor(me)

	second := bnc01NewOnion()
	secondDevice := introducedByBounce(aliceID, alice, second, 1000)
	assert.NoError(t, me.database.Create(&secondDevice).Error)
	listed := introducedBy(aliceID, second.addr(), second, bnc01NewOnion(), 2500)
	omitted := introducedBy(aliceID, second.addr(), second, bnc01NewOnion(), 1500)

	data, err := msgpack.Marshal([]ID{listed.ID})
	assert.NoError(t, err)
	revoke := updateDevice{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      secondDevice.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        data,
		Timestamp:   2000,
	}
	revoke.ID = revoke.generateID()
	revokePayload, err := msgpack.Marshal(&revoke)
	assert.NoError(t, err)
	revokeFrame, err := msgpack.Marshal(alice.createSignedContainer(typeUpdateDevice, revokePayload))
	assert.NoError(t, err)
	_, accepted := me.handleUpdateDevice(alice.network.Address(), revokeFrame, false)
	assert.True(t, accepted)

	var aliceRecord user
	assert.NoError(t, me.database.Preload("Devices.Signature").First(&aliceRecord, "id = ?", aliceID).Error)
	assert.True(t, validator.isValidAddition(aliceRecord, listed), "a listed device is valid regardless of its timestamp")
	assert.False(t, validator.isValidAddition(aliceRecord, omitted), "an omitted device is invalid even when backdated")

	// A record that claims the second is not revoked does not get to override what we know
	for i := range aliceRecord.Devices {
		aliceRecord.Devices[i].RevokedAt = 0
	}
	assert.False(t, validator.isValidAddition(aliceRecord, omitted))
}

func TestRevokeDeviceListsDevicesIntroducedByTheTarget(t *testing.T) {
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	aliceID := alice.currentUserID()
	aliceAddr := alice.network.Address()
	now := time.Now().Unix()

	secondKey := bnc01NewOnion()
	second := introducedByBounce(aliceID, alice, secondKey, now-300)
	_, accepted := alice.handleDevice(aliceAddr, second.getPayload(), false)
	assert.True(t, accepted)

	introducedKey := bnc01NewOnion()
	introduced := introducedBy(aliceID, secondKey.addr(), secondKey, introducedKey, now-200)
	_, accepted = alice.handleDevice(secondKey.addr(), introduced.getPayload(), false)
	assert.True(t, accepted)

	assert.NoError(t, alice.RevokeDevice(second.ID))
	var revoke updateDevice
	assert.NoError(t, alice.database.Where("target = ? AND type = ?", second.ID, updateDeviceTypeRevoke).First(&revoke).Error)
	devicesToKeep := []ID{}
	assert.NoError(t, msgpack.Unmarshal(revoke.Data, &devicesToKeep))
	assert.Equal(t, []ID{introduced.ID}, devicesToKeep)

	_, kept := alice.getDeviceFromAddress(introduced.Address)
	assert.True(t, kept)
}

func TestRevokeKeepListControlsIntroducedDevices(t *testing.T) {
	me, alice, bob, _ := createUsersAndGroups(t)
	aliceID := alice.currentUserID()
	aliceAddr := alice.network.Address()
	now := time.Now().Unix()
	revokeTime := now - 10

	secondKey := bnc01NewOnion()
	second := introducedByBounce(aliceID, alice, secondKey, now-1000)
	for _, b := range []*Bounce{me, alice, bob} {
		_, accepted := b.handleDevice(aliceAddr, second.getPayload(), false)
		assert.True(t, accepted)
	}

	keptKey := bnc01NewOnion()
	keptDevice := introducedBy(aliceID, secondKey.addr(), secondKey, keptKey, revokeTime-100)
	for _, b := range []*Bounce{me, alice} {
		_, accepted := b.handleDevice(secondKey.addr(), keptDevice.getPayload(), false)
		assert.True(t, accepted)
	}

	backdatedKey := bnc01NewOnion()
	backdated := introducedBy(aliceID, secondKey.addr(), secondKey, backdatedKey, revokeTime-50)
	later := introducedBy(aliceID, secondKey.addr(), secondKey, bnc01NewOnion(), revokeTime+50)
	grandchild := introducedBy(aliceID, backdatedKey.addr(), backdatedKey, bnc01NewOnion(), revokeTime-40)
	for _, d := range []device{backdated, later, grandchild} {
		_, accepted := me.handleDevice(d.Signature.PreexistingDevice, d.getPayload(), false)
		assert.True(t, accepted)
	}

	data, err := msgpack.Marshal([]ID{keptDevice.ID})
	assert.NoError(t, err)
	revoke := updateDevice{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      second.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        data,
		Timestamp:   revokeTime,
	}
	revoke.ID = revoke.generateID()
	revokePayload, err := msgpack.Marshal(&revoke)
	assert.NoError(t, err)
	revokeFrame, err := msgpack.Marshal(alice.createSignedContainer(typeUpdateDevice, revokePayload))
	assert.NoError(t, err)

	for _, b := range []*Bounce{alice, me, bob} {
		_, accepted := b.handleUpdateDevice(aliceAddr, revokeFrame, false)
		assert.True(t, accepted)
	}

	_, exists := me.getDeviceFromAddress(keptDevice.Address)
	assert.True(t, exists, "the revoke explicitly retains this introduced device")
	for _, d := range []device{backdated, later, grandchild} {
		_, exists = me.getDeviceFromAddress(d.Address)
		assert.False(t, exists, "an introduced device omitted from the keep list cannot survive by backdating")
	}

	// Bob learned the revoke before any of the devices it introduced. The keep list controls those arrivals too.
	_, accepted := bob.handleDevice(aliceAddr, keptDevice.getPayload(), false)
	assert.True(t, accepted, "a listed device can still arrive after the revoke")
	for _, d := range []device{backdated, later, grandchild} {
		_, accepted = bob.handleDevice(aliceAddr, d.getPayload(), false)
		assert.False(t, accepted, "an omitted device cannot arrive after the revoke")
	}
}

func TestCarriedRecordsRespectRevokeKeepList(t *testing.T) {
	me, _, bob, groupID := createUsersAndGroups(t)
	bobID := bob.currentUserID()
	bobAddr := bob.network.Address()
	now := time.Now().Unix()
	revokeTime := now - 10

	secondKey := bnc01NewOnion()
	second := introducedByBounce(bobID, bob, secondKey, now-1000)
	_, accepted := me.handleDevice(bobAddr, second.getPayload(), false)
	assert.True(t, accepted)

	listedKey := bnc01NewOnion()
	listed := introducedBy(bobID, secondKey.addr(), secondKey, listedKey, revokeTime-100)
	omittedKey := bnc01NewOnion()
	omitted := introducedBy(bobID, secondKey.addr(), secondKey, omittedKey, revokeTime-90)
	descendant := introducedBy(bobID, omittedKey.addr(), omittedKey, bnc01NewOnion(), revokeTime-80)

	data, err := msgpack.Marshal([]ID{listed.ID})
	assert.NoError(t, err)
	revoke := updateDevice{
		SignedFrame: SignedFrame{Signer: bob.network.Address()},
		Nonce:       newNonce(),
		Target:      second.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        data,
		Timestamp:   revokeTime,
	}
	revoke.ID = revoke.generateID()
	revokePayload, err := msgpack.Marshal(&revoke)
	assert.NoError(t, err)
	revokeFrame, err := msgpack.Marshal(bob.createSignedContainer(typeUpdateDevice, revokePayload))
	assert.NoError(t, err)
	_, accepted = me.handleUpdateDevice(bobAddr, revokeFrame, false)
	assert.True(t, accepted)

	var record user
	assert.NoError(t, me.database.Preload("Devices.Signature").First(&record, "id = ?", bobID).Error)
	record.Devices = append(record.Devices, descendant, omitted, listed)
	me.createNewUserIfNeeded(record, groupID)

	_, exists := me.getDeviceFromAddress(listed.Address)
	assert.True(t, exists, "a carried record can teach a device retained by the revoke")
	assertOmitted := func() {
		for _, d := range []device{omitted, descendant} {
			_, exists = me.getDeviceFromAddress(d.Address)
			assert.False(t, exists, "a carried record cannot plant an omitted device or its descendants")
		}
	}
	assertOmitted()

	projectedGroup := group{
		ID:        NewID(),
		Name:      "carried devices",
		CreatedBy: bobID,
		CreatedAt: now,
		Users:     []user{record},
		Admins:    bobID.String(),
	}
	assert.NoError(t, me.setGroupStateInDatabase(projectedGroup, []user{record}, projectedGroup.state(), nil))
	assertOmitted()
}

func TestAddUserCannotAdoptDeviceIntroducedByRevokedSyncDevice(t *testing.T) {
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	meID := me.currentUserID()
	meAddr := me.network.Address()
	now := time.Now().Unix()
	revokeTime := now - 10

	revokedKey := bnc01NewOnion()
	revoked := introducedByBounce(meID, me, revokedKey, now-1000)
	_, accepted := me.handleDevice(meAddr, revoked.getPayload(), false)
	assert.True(t, accepted)

	data, err := msgpack.Marshal([]ID{})
	assert.NoError(t, err)
	revoke := updateDevice{
		SignedFrame: SignedFrame{Signer: me.network.Address()},
		Nonce:       newNonce(),
		Target:      revoked.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        data,
		Timestamp:   revokeTime,
	}
	revoke.ID = revoke.generateID()
	revokePayload, err := msgpack.Marshal(&revoke)
	assert.NoError(t, err)
	revokeFrame, err := msgpack.Marshal(me.createSignedContainer(typeUpdateDevice, revokePayload))
	assert.NoError(t, err)
	_, accepted = me.handleUpdateDevice(meAddr, revokeFrame, false)
	assert.True(t, accepted)

	backdatedKey := bnc01NewOnion()
	backdated := introducedBy(meID, revokedKey.addr(), revokedKey, backdatedKey, revokeTime-100)
	myRecord, ok := me.currentUser()
	assert.True(t, ok)
	myRecord.Devices = append(myRecord.Devices, backdated)

	counterpartyKey := bnc01NewOnion()
	counterparty := bnc01SyntheticUser("Counterparty", counterpartyKey, now)
	payload := bnc01BuildAddUser(t, counterparty, myRecord, counterpartyKey, backdatedKey)
	_, accepted = me.handleAddUser(counterpartyKey.addr(), payload, false)

	_, exists := me.getDeviceFromAddress(backdated.Address)
	assert.False(t, exists, "addUser cannot adopt a backdated device introduced by a revoked sync device")
	assert.False(t, accepted, "a device omitted by its introducer's revoke cannot sign for our side of an addUser")
	assert.False(t, me.signedByUser(&signedContainer{Signer: backdated.Address}, meID))
}

func TestAddUserAcceptsVerifiableUnknownSyncDevice(t *testing.T) {
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	meID := me.currentUserID()
	now := time.Now().Unix()

	newKey := bnc01NewOnion()
	newDevice := introducedByBounce(meID, me, newKey, now)
	myRecord, ok := me.currentUser()
	assert.True(t, ok)
	myRecord.Devices = append(myRecord.Devices, newDevice)

	counterpartyKey := bnc01NewOnion()
	counterparty := bnc01SyntheticUser("Counterparty", counterpartyKey, now)
	counterpartyID := counterparty.ID
	payload := bnc01BuildAddUser(t, counterparty, myRecord, counterpartyKey, newKey)
	_, accepted := me.handleAddUser(counterpartyKey.addr(), payload, false)
	assert.True(t, accepted, "a valid mutual introduction allows a new sync device to authorize addUser")

	stored, exists := me.getDeviceFromAddress(newDevice.Address)
	assert.True(t, exists, "a verifiable sync device is retained")
	assert.Equal(t, meID, stored.UserID)
	assert.True(t, me.signedByUser(&signedContainer{Signer: newDevice.Address}, meID))
	var storedCounterparty user
	assert.NoError(t, me.database.Where("id = ?", counterpartyID).First(&storedCounterparty).Error)
	_, exists = me.getDeviceFromAddress(counterpartyKey.addr())
	assert.True(t, exists, "an accepted new user's devices are saved after the user")
}

func TestRejectedAddUserDoesNotSaveDevicesForNewCounterparty(t *testing.T) {
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	now := time.Now().Unix()
	revokeTime := now - 10

	originalKey := bnc01NewOnion()
	counterpartySeed := bnc01SyntheticUser("New counterparty", originalKey, now-1000)
	counterpartyID := counterpartySeed.ID
	original := counterpartySeed.Devices[0]
	revokedKey := bnc01NewOnion()
	revoked := introducedBy(counterpartyID, originalKey.addr(), originalKey, revokedKey, now-900)
	assert.NoError(t, me.database.Create(&original).Error)
	assert.NoError(t, me.database.Create(&revoked).Error)

	data, err := msgpack.Marshal([]ID{})
	assert.NoError(t, err)
	revoke := updateDevice{
		SignedFrame: SignedFrame{Signer: originalKey.addr()},
		Nonce:       newNonce(),
		Target:      revoked.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        data,
		Timestamp:   revokeTime,
	}
	revoke.ID = revoke.generateID()
	revokePayload, err := msgpack.Marshal(&revoke)
	assert.NoError(t, err)
	revokeFrame, err := msgpack.Marshal(signedContainer{
		Signer:    originalKey.addr(),
		Payload:   revokePayload,
		Signature: originalKey.sign(signedContainerHash(typeUpdateDevice, revokePayload)),
	})
	assert.NoError(t, err)
	_, accepted := me.handleUpdateDevice(originalKey.addr(), revokeFrame, false)
	assert.True(t, accepted)

	omittedKey := bnc01NewOnion()
	omitted := introducedBy(counterpartyID, revokedKey.addr(), revokedKey, omittedKey, revokeTime-100)
	validKey := bnc01NewOnion()
	validDevice := introducedBy(counterpartyID, originalKey.addr(), originalKey, validKey, now-800)
	counterparty := user{
		ID:      counterpartyID,
		Name:    "New counterparty",
		Devices: []device{original, revoked, validDevice, omitted},
	}
	myRecord, ok := me.currentUser()
	assert.True(t, ok)
	offerBytes, err := msgpack.Marshal(counterparty)
	assert.NoError(t, err)
	requesterBytes, err := msgpack.Marshal(myRecord)
	assert.NoError(t, err)
	au := addUser{
		Nonce:           newNonce(),
		Xor:             xor(counterpartyID, me.currentUserID()),
		Timestamp:       now,
		OfferUser:       offerBytes,
		RequesterUser:   requesterBytes,
		OfferDevice:     omitted.Address,
		RequesterDevice: me.network.Address(),
	}
	digest := addUserSignatureDigest(au.Nonce, au.Timestamp, au.OfferUser, au.RequesterUser, au.OfferDevice, au.RequesterDevice)
	au.OfferSignature = omittedKey.sign(digest)
	au.RequesterSignature = me.network.Sign(digest)
	au.ID = au.generateID()
	payload, err := msgpack.Marshal(&au)
	assert.NoError(t, err)
	_, accepted = me.handleAddUser(omitted.Address, payload, false)
	assert.False(t, accepted)

	for _, d := range []device{validDevice, omitted} {
		_, exists := me.getDeviceFromAddress(d.Address)
		assert.False(t, exists, "a rejected new counterparty's devices must not be left behind")
	}
	for _, d := range []device{original, revoked} {
		_, exists := me.getDeviceFromAddress(d.Address)
		assert.True(t, exists, "devices that predated the addUser are untouched")
	}
	var storedCounterparty user
	assert.Error(t, me.database.Where("id = ?", counterpartyID).First(&storedCounterparty).Error)
}

func TestAddUserCarriedRecordsRespectRevokeKeepList(t *testing.T) {
	me, _, bob, _ := createUsersAndGroups(t)
	bobID := bob.currentUserID()
	bobAddr := bob.network.Address()
	now := time.Now().Unix()
	revokeTime := now - 10

	secondKey := bnc01NewOnion()
	second := introducedByBounce(bobID, bob, secondKey, now-1000)
	_, accepted := me.handleDevice(bobAddr, second.getPayload(), false)
	assert.True(t, accepted)

	listedKey := bnc01NewOnion()
	listed := introducedBy(bobID, secondKey.addr(), secondKey, listedKey, revokeTime-100)
	omittedKey := bnc01NewOnion()
	omitted := introducedBy(bobID, secondKey.addr(), secondKey, omittedKey, revokeTime-90)
	descendant := introducedBy(bobID, omittedKey.addr(), omittedKey, bnc01NewOnion(), revokeTime-80)

	data, err := msgpack.Marshal([]ID{listed.ID})
	assert.NoError(t, err)
	revoke := updateDevice{
		SignedFrame: SignedFrame{Signer: bob.network.Address()},
		Nonce:       newNonce(),
		Target:      second.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        data,
		Timestamp:   revokeTime,
	}
	revoke.ID = revoke.generateID()
	revokePayload, err := msgpack.Marshal(&revoke)
	assert.NoError(t, err)
	revokeFrame, err := msgpack.Marshal(bob.createSignedContainer(typeUpdateDevice, revokePayload))
	assert.NoError(t, err)
	_, accepted = me.handleUpdateDevice(bobAddr, revokeFrame, false)
	assert.True(t, accepted)

	var bobRecord user
	assert.NoError(t, me.database.Preload("Devices.Signature").First(&bobRecord, "id = ?", bobID).Error)
	// The child deliberately precedes its parent in the carried record.
	bobRecord.Devices = append(bobRecord.Devices, descendant, omitted, listed)
	myRecord, ok := me.currentUser()
	assert.True(t, ok)
	offerBytes, err := msgpack.Marshal(bobRecord)
	assert.NoError(t, err)
	requesterBytes, err := msgpack.Marshal(myRecord)
	assert.NoError(t, err)
	au := addUser{
		Nonce:           newNonce(),
		Xor:             xor(bobID, me.currentUserID()),
		Timestamp:       now,
		OfferUser:       offerBytes,
		RequesterUser:   requesterBytes,
		OfferDevice:     listed.Address,
		RequesterDevice: me.network.Address(),
	}
	digest := addUserSignatureDigest(au.Nonce, au.Timestamp, au.OfferUser, au.RequesterUser, au.OfferDevice, au.RequesterDevice)
	au.OfferSignature = listedKey.sign(digest)
	au.RequesterSignature = me.network.Sign(digest)
	au.ID = au.generateID()
	payload, err := msgpack.Marshal(&au)
	assert.NoError(t, err)
	_, accepted = me.handleAddUser(listed.Address, payload, false)
	assert.True(t, accepted, "a retained device unknown to us can sign for the counterparty")

	_, exists := me.getDeviceFromAddress(listed.Address)
	assert.True(t, exists, "addUser can teach a counterparty device retained by the revoke")
	for _, d := range []device{omitted, descendant} {
		_, exists = me.getDeviceFromAddress(d.Address)
		assert.False(t, exists, "addUser cannot plant an omitted counterparty device or its descendants")
	}

	additional := introducedByBounce(bobID, bob, bnc01NewOnion(), now)
	bobRecord.Devices = append(bobRecord.Devices, additional)
	offerBytes, err = msgpack.Marshal(bobRecord)
	assert.NoError(t, err)
	au.Nonce = newNonce()
	au.OfferUser = offerBytes
	au.OfferDevice = omitted.Address
	digest = addUserSignatureDigest(au.Nonce, au.Timestamp, au.OfferUser, au.RequesterUser, au.OfferDevice, au.RequesterDevice)
	au.OfferSignature = omittedKey.sign(digest)
	au.RequesterSignature = me.network.Sign(digest)
	au.ID = au.generateID()
	payload, err = msgpack.Marshal(&au)
	assert.NoError(t, err)
	_, accepted = me.handleAddUser(bobAddr, payload, false)
	assert.False(t, accepted, "a counterparty device omitted by the revoke cannot authorize addUser")
	_, exists = me.getDeviceFromAddress(additional.Address)
	assert.True(t, exists, "a known counterparty's valid devices are kept even when addUser is rejected")
}

func TestAUserHasAtMostTheMaximumNumberOfDevices(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)
	aliceID := alice.currentUserID()
	growDeviceGroup(t, me, aliceID, alice, maximumDevicesPerUser-2)
	assert.Equal(t, maximumDevicesPerUser-1, deviceCount(t, me, aliceID))

	// The last device under the cap is learned, the one after it is not
	last := introducedByBounce(aliceID, alice, bnc01NewOnion(), time.Now().Unix())
	_, accepted := me.handleDevice(alice.network.Address(), last.getPayload(), false)
	assert.True(t, accepted)
	assert.Equal(t, maximumDevicesPerUser, deviceCount(t, me, aliceID))

	oneTooMany := introducedByBounce(aliceID, alice, bnc01NewOnion(), time.Now().Unix())
	_, accepted = me.handleDevice(alice.network.Address(), oneTooMany.getPayload(), false)
	assert.False(t, accepted)
	assert.Equal(t, maximumDevicesPerUser, deviceCount(t, me, aliceID))

	// A whole record is held to the same cap: Alice's full group is valid, with one more device it is not
	validator, counting := validatorFor(me)
	var aliceRecord user
	assert.NoError(t, me.database.Preload("Devices.Signature").First(&aliceRecord, "id = ?", aliceID).Error)
	started := time.Now()
	assert.True(t, validator.hasValidDeviceGroup(aliceRecord))
	t.Logf("validating a full device group of %d devices took %s and %d signature verifications",
		maximumDevicesPerUser, time.Since(started), counting.verifications.Load())
	aliceRecord.Devices = append(aliceRecord.Devices, oneTooMany)
	assert.False(t, validator.hasValidDeviceGroup(aliceRecord))
}

func TestWeStopPairingSyncDevicesAtTheMaximum(t *testing.T) {
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	meID := me.currentUserID()
	growDeviceGroup(t, me, meID, me, maximumDevicesPerUser-1)
	assert.Equal(t, maximumDevicesPerUser, deviceCount(t, me, meID))

	// A new device with a valid, unexpired offer and a good signature would normally be paired
	assert.NoError(t, me.database.Create(&syncDeviceOffer{Timestamp: time.Now().Unix(), Secret: "full-house"}).Error)
	newDevice := bnc01NewOnion()
	request, err := msgpack.Marshal(&syncDeviceRequest{
		Secret:    "full-house",
		Signature: newDevice.sign(deviceIntroductionRequestHash(newDevice.addr(), me.network.Address())),
	})
	assert.NoError(t, err)
	me.handleSyncDeviceRequest(newDevice.addr(), request, false)

	_, stored := me.getDeviceFromAddress(newDevice.addr())
	assert.False(t, stored, "we would have a device group peers refuse")
	assert.Equal(t, maximumDevicesPerUser, deviceCount(t, me, meID))
}

func TestAWholeRecordIsStillCheckedInFull(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)
	aliceID := alice.currentUserID()
	validator, _ := validatorFor(me)

	// Alice's original introduces a second device, which introduces a third.  As a record the chain is fine...
	second := bnc01NewOnion()
	third := bnc01NewOnion()
	secondDevice := introducedByBounce(aliceID, alice, second, 1000)
	thirdDevice := introducedBy(aliceID, second.addr(), second, third, 1100)
	var aliceRecord user
	assert.NoError(t, me.database.Preload("Devices.Signature").First(&aliceRecord, "id = ?", aliceID).Error)
	aliceRecord.Devices = append(aliceRecord.Devices, secondDevice, thirdDevice)
	assert.True(t, validator.hasValidDeviceGroup(aliceRecord))

	// ...but not when the link in the middle, which the third device's own introduction never touches, is forged
	secondDevice.Signature.SignatureOfNewDevice = bnc01NewOnion().sign(deviceIntroductionHash(secondDevice))
	aliceRecord.Devices = aliceRecord.Devices[:1]
	aliceRecord.Devices = append(aliceRecord.Devices, secondDevice, thirdDevice)
	assert.False(t, validator.hasValidDeviceGroup(aliceRecord))

	// Checked one at a time in creation order, the forgery is caught at the second device, before the third is
	// ever considered on top of it
	assert.False(t, validator.isValidAddition(aliceRecord, secondDevice))
}

// A user record's Images field is stored exactly as a peer sent it and parsed later, so a bad value has to be refused
// at every ingress and again at the database, and a bad row that is already present must not take the process down.
func TestUserRecordImagesAreValidatedBeforeTheyAreStored(t *testing.T) {
	me, _, _, groupID := createUsersAndGroups(t)

	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	carolUser, ok := carol.currentUser()
	assert.True(t, ok)
	var cu user
	cb, _ := msgpack.Marshal(carolUser)
	assert.NoError(t, msgpack.Unmarshal(cb, &cu))

	// The check every ingress runs: images, encrypted devices and name
	cu.Images = ""
	assert.NoError(t, validUserRecord(cu))
	cu.Images = NewID().String() + "," + NewID().String()
	assert.NoError(t, validUserRecord(cu))
	cu.Images = "not-an-id"
	assert.Error(t, validUserRecord(cu))
	cu.Images = NewID().String() + ",,"
	assert.Error(t, validUserRecord(cu))
	cu.Images = ""

	cu.EncryptedDevices = carol.network.Address() + "," + me.network.Address()
	assert.NoError(t, validUserRecord(cu))
	cu.EncryptedDevices = "not-an-address"
	assert.Error(t, validUserRecord(cu))
	cu.EncryptedDevices = carol.network.Address() + ","
	assert.Error(t, validUserRecord(cu))
	cu.EncryptedDevices = ""

	for _, bad := range []string{"", " padded", "two\nlines", strings.Repeat("x", MaximumNameLength+1)} {
		cu.Name = bad
		assert.Error(t, validUserRecord(cu), bad)
	}
	cu.Name = "Carol"
	assert.NoError(t, validUserRecord(cu))

	// Our own profile is held to the same rules, so a peer never rejects a record we made
	fresh := newBounce()
	t.Cleanup(fresh.Shutdown)
	assert.Error(t, fresh.SetProfile(" padded", []byte{}, "test"))
	assert.NoError(t, fresh.SetProfile("Fresh", []byte{}, "test"))

	// The invite path refuses to create the user, and nothing is written
	cu.Images = "not-an-id"
	assert.False(t, me.createNewUserIfNeeded(cu, groupID))
	var count int64
	assert.NoError(t, me.database.Model(&user{}).Where("id = ?", cu.ID).Count(&count).Error)
	assert.Equal(t, int64(0), count)

	// The database refuses the row even if a handler forgets to check
	assert.Error(t, me.database.Create(&cu).Error)

	// A corrupt row that is already present degrades to a skipped entry rather than a fatal error
	good := NewID()
	corrupt := user{ID: NewID(), Images: good.String() + ",garbage"}
	assert.Equal(t, []ID{good}, corrupt.images())
}

type carriedRevocationSyncUI struct {
	*testUI
	acceptedDevices chan []Device
}

func (u *carriedRevocationSyncUI) SyncDeviceRequestAccepted(_ User, devices []Device, _ bool) {
	copied := make([]Device, len(devices))
	copy(copied, devices)
	u.acceptedDevices <- copied
}

func TestAddUserCarriesAndAppliesDeviceRevocations(t *testing.T) {
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	bob := newBounceUser("Bob")
	t.Cleanup(bob.Shutdown)
	bobSyncUI := &syncDeviceTestUI{testUI: newTestUI()}
	bobSync := newBounceWithUI(bobSyncUI)
	t.Cleanup(bobSync.Shutdown)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})

	// Pair bobSync with bob first, then take bobSync offline so it cannot receive later revokes via reference flow.
	assert.NoError(t, bobSync.RequestToSync(bob.GetNewSyncString()))
	awaitSyncDeviceCall(t, bobSyncUI, "SyncDeviceRequestAccepted")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := bob.getDeviceFromAddress(bobSync.network.Address()); found {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	hostsMutex.Lock()
	delete(hosts, bobSync.network.Address())
	hostsMutex.Unlock()
	sever(t, bob, bobSync)
	bobSync.networkOffline()

	now := time.Now().Unix()

	// Alice introduces and revokes a device.
	aliceRevokedKey := bnc01NewOnion()
	aliceRevoked := introducedByBounce(alice.currentUserID(), alice, aliceRevokedKey, now-200)
	_, accepted := alice.handleDevice(alice.network.Address(), aliceRevoked.getPayload(), false)
	assert.True(t, accepted)
	assert.NoError(t, alice.RevokeDevice(aliceRevoked.ID))

	// Bob introduces and revokes a device while bobSync is offline.
	bobRevokedKey := bnc01NewOnion()
	bobRevoked := introducedByBounce(bob.currentUserID(), bob, bobRevokedKey, now-150)
	_, accepted = bob.handleDevice(bob.network.Address(), bobRevoked.getPayload(), false)
	assert.True(t, accepted)
	assert.NoError(t, bob.RevokeDevice(bobRevoked.ID))

	// Real add-user handshake between bob and alice; both sides carry revocations, and bob's re-marshalled
	// requester user must still match alice's OfferSignature.
	assert.NoError(t, bob.RequestToAddUser(alice.GetNewAddUserString()))
	var au addUser
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := bob.database.First(&au).Error; err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	assert.NotEqual(t, NilID, au.ID, "addUser handshake should complete when both users carry device revocations")

	// Feed only the addUser frame offline into bobSync (no sockets, no catch-up, no separate updateDevice frames).
	_, accepted = bobSync.handleAddUser(bob.network.Address(), au.getPayload(), false)
	assert.True(t, accepted)

	storedAliceRevoked, found := bobSync.getDeviceFromAddress(aliceRevoked.Address)
	assert.True(t, found)
	assert.True(t, storedAliceRevoked.RevokedAt != 0, "counterparty device revoked before addUser must be marked revoked immediately")

	storedBobRevoked, found := bobSync.getDeviceFromAddress(bobRevoked.Address)
	assert.True(t, found)
	assert.True(t, storedBobRevoked.RevokedAt != 0, "sync device revoked before addUser must be marked revoked immediately")

	bobSync.devicePool.revokedMutex.Lock()
	aliceInPool := bobSync.devicePool.revokedDevices[aliceRevoked.Address]
	bobInPool := bobSync.devicePool.revokedDevices[bobRevoked.Address]
	bobSync.devicePool.revokedMutex.Unlock()
	assert.True(t, aliceInPool)
	assert.True(t, bobInPool)

	// A rogue counter-revoke from alice's already-revoked device must be refused by bobSync right away.
	aliceHonest, found := bobSync.getDeviceFromAddress(alice.network.Address())
	assert.True(t, found)
	emptyKeep, err := msgpack.Marshal([]ID{})
	assert.NoError(t, err)
	rogue := updateDevice{
		SignedFrame: SignedFrame{Signer: aliceRevokedKey.addr()},
		Nonce:       newNonce(),
		Target:      aliceHonest.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        emptyKeep,
		Timestamp:   now,
	}
	rogue.ID = rogue.generateID()
	roguePayload, err := msgpack.Marshal(&rogue)
	assert.NoError(t, err)
	rogueFrame, err := msgpack.Marshal(signedContainer{
		Signer:    aliceRevokedKey.addr(),
		Payload:   roguePayload,
		Signature: aliceRevokedKey.sign(signedContainerHash(typeUpdateDevice, roguePayload)),
	})
	assert.NoError(t, err)
	_, accepted = bobSync.handleUpdateDevice(aliceRevoked.Address, rogueFrame, false)
	assert.False(t, accepted)

	aliceHonest, found = bobSync.getDeviceFromAddress(alice.network.Address())
	assert.True(t, found)
	assert.Equal(t, int64(0), aliceHonest.RevokedAt)
}

func TestGroupCreationAndInviteCarryDeviceRevocations(t *testing.T) {
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	bob := newBounceUser("Bob")
	t.Cleanup(bob.Shutdown)
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)

	// Bob adds Alice and Alice adds Carol before any revocations exist, then sever all sockets so no reference flow
	// can deliver updateDevice frames behind the scenes.
	assert.NoError(t, bob.RequestToAddUser(alice.GetNewAddUserString()))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, aHasB := alice.getDeviceFromAddress(bob.network.Address())
		_, bHasA := bob.getDeviceFromAddress(alice.network.Address())
		if aHasB && bHasA {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	assert.NoError(t, alice.RequestToAddUser(carol.GetNewAddUserString()))
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, aHasC := alice.getDeviceFromAddress(carol.network.Address())
		_, cHasA := carol.getDeviceFromAddress(alice.network.Address())
		if aHasC && cHasA {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	hostsMutex.Lock()
	delete(hosts, bob.network.Address())
	hostsMutex.Unlock()
	alice.networkOffline()
	bob.networkOffline()
	carol.networkOffline()

	now := time.Now().Unix()

	// Alice introduces and revokes a device after disconnecting from Bob.
	aliceRevokedKey := bnc01NewOnion()
	aliceRevoked := introducedByBounce(alice.currentUserID(), alice, aliceRevokedKey, now-300)
	_, accepted := alice.handleDevice(alice.network.Address(), aliceRevoked.getPayload(), false)
	assert.True(t, accepted)
	assert.NoError(t, alice.RevokeDevice(aliceRevoked.ID))

	// Carol introduces and revokes a device, and Alice learns of both (Bob has never met Carol).
	carolRevokedKey := bnc01NewOnion()
	carolRevoked := introducedByBounce(carol.currentUserID(), carol, carolRevokedKey, now-250)
	_, accepted = carol.handleDevice(carol.network.Address(), carolRevoked.getPayload(), false)
	assert.True(t, accepted)
	assert.NoError(t, carol.RevokeDevice(carolRevoked.ID))
	var carolRevokeUD updateDevice
	assert.NoError(t, carol.database.Where("target = ? AND type = ?", carolRevoked.ID, updateDeviceTypeRevoke).First(&carolRevokeUD).Error)
	_, accepted = alice.handleDevice(carol.network.Address(), carolRevoked.getPayload(), false)
	assert.True(t, accepted)
	_, accepted = alice.handleUpdateDevice(carol.network.Address(), carolRevokeUD.getPayload(), false)
	assert.True(t, accepted)

	// Alice creates a group and invites Bob and Carol.
	assert.NoError(t, alice.CreateGroup(NewGroup{Name: "Carried Revocations"}))
	var gc groupCreation
	assert.NoError(t, alice.database.First(&gc).Error)
	assert.NoError(t, alice.InviteUserToGroup(gc.ID, bob.currentUserID()))
	assert.NoError(t, alice.InviteUserToGroup(gc.ID, carol.currentUserID()))

	var invites []updateGroup
	assert.NoError(t, alice.database.Where("target = ? AND type = ?", gc.ID, updateGroupTypeInviteUser).Order("timestamp asc, id asc").Find(&invites).Error)
	assert.Equal(t, 2, len(invites))

	// Deliver only the invite frames and group creation to Bob offline (no updateDevice frames).
	for _, inv := range invites {
		bob.handleUpdateGroup(alice.network.Address(), inv.getPayload(), false)
	}
	_, accepted = bob.handleGroupCreation(alice.network.Address(), gc.getPayload(), false)
	assert.True(t, accepted)

	// Both Alice's revoked device (from groupCreation) and Carol's revoked device (from inviteUser) must be revoked
	// immediately on Bob.
	storedAliceRevoked, found := bob.getDeviceFromAddress(aliceRevoked.Address)
	assert.True(t, found)
	assert.True(t, storedAliceRevoked.RevokedAt != 0, "group creation must carry creator device revocations")

	storedCarolRevoked, found := bob.getDeviceFromAddress(carolRevoked.Address)
	assert.True(t, found)
	assert.True(t, storedCarolRevoked.RevokedAt != 0, "group invite must carry invitee device revocations")

	// Carol's revoked device cannot counter-revoke Carol's honest device on Bob.
	carolHonest, found := bob.getDeviceFromAddress(carol.network.Address())
	assert.True(t, found)
	emptyKeep, err := msgpack.Marshal([]ID{})
	assert.NoError(t, err)
	rogue := updateDevice{
		SignedFrame: SignedFrame{Signer: carolRevokedKey.addr()},
		Nonce:       newNonce(),
		Target:      carolHonest.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        emptyKeep,
		Timestamp:   now,
	}
	rogue.ID = rogue.generateID()
	roguePayload, err := msgpack.Marshal(&rogue)
	assert.NoError(t, err)
	rogueFrame, err := msgpack.Marshal(signedContainer{
		Signer:    carolRevokedKey.addr(),
		Payload:   roguePayload,
		Signature: carolRevokedKey.sign(signedContainerHash(typeUpdateDevice, roguePayload)),
	})
	assert.NoError(t, err)
	_, accepted = bob.handleUpdateDevice(carolRevoked.Address, rogueFrame, false)
	assert.False(t, accepted)

	carolHonest, found = bob.getDeviceFromAddress(carol.network.Address())
	assert.True(t, found)
	assert.Equal(t, int64(0), carolHonest.RevokedAt)
}

func TestSyncDevicePairingCarriesDeviceRevocations(t *testing.T) {
	offer := newBounceUser("Offer")
	t.Cleanup(offer.Shutdown)
	offerID := offer.currentUserID()
	now := time.Now().Unix()

	// Build a chained revocation: offer -> mid -> leaf; mid revokes leaf at t1, then offer revokes mid at t2 > t1.
	midKey := bnc01NewOnion()
	leafKey := bnc01NewOnion()
	mid := introducedByBounce(offerID, offer, midKey, now-300)
	leaf := introducedBy(offerID, mid.Address, midKey, leafKey, now-250)
	_, accepted := offer.handleDevice(offer.network.Address(), mid.getPayload(), false)
	assert.True(t, accepted)
	_, accepted = offer.handleDevice(mid.Address, leaf.getPayload(), false)
	assert.True(t, accepted)

	emptyKeep, err := msgpack.Marshal([]ID{})
	assert.NoError(t, err)
	revokeLeaf := updateDevice{
		SignedFrame: SignedFrame{Signer: midKey.addr()},
		Nonce:       newNonce(),
		Target:      leaf.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        emptyKeep,
		Timestamp:   now - 100,
	}
	revokeLeaf.ID = revokeLeaf.generateID()
	revokeLeafPayload, err := msgpack.Marshal(&revokeLeaf)
	assert.NoError(t, err)
	revokeLeafFrame, err := msgpack.Marshal(signedContainer{
		Signer:    midKey.addr(),
		Payload:   revokeLeafPayload,
		Signature: midKey.sign(signedContainerHash(typeUpdateDevice, revokeLeafPayload)),
	})
	assert.NoError(t, err)
	_, accepted = offer.handleUpdateDevice(mid.Address, revokeLeafFrame, false)
	assert.True(t, accepted)

	assert.NoError(t, offer.RevokeDevice(mid.ID))

	ui := &carriedRevocationSyncUI{
		testUI:          newTestUI(),
		acceptedDevices: make(chan []Device, 1),
	}
	requester := newBounceWithUI(ui)
	t.Cleanup(requester.Shutdown)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})

	assert.NoError(t, requester.RequestToSync(offer.GetNewSyncString()))
	var uiDevices []Device
	select {
	case uiDevices = <-ui.acceptedDevices:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for SyncDeviceRequestAccepted")
	}

	// SyncDeviceRequestAccepted fires before any initial catch-up completes, so both revoked devices must already be
	// excluded from the UI list and marked revoked in the database and device pool.
	for _, d := range uiDevices {
		assert.NotEqual(t, mid.Address, d.Address, "revoked sync device must not be reported as active to UI")
		assert.NotEqual(t, leaf.Address, d.Address, "chained revoked sync device must not be reported as active to UI")
	}
	storedMid, found := requester.getDeviceFromAddress(mid.Address)
	assert.True(t, found)
	assert.True(t, storedMid.RevokedAt != 0)
	storedLeaf, found := requester.getDeviceFromAddress(leaf.Address)
	assert.True(t, found)
	assert.True(t, storedLeaf.RevokedAt != 0)

	requester.devicePool.revokedMutex.Lock()
	midInPool := requester.devicePool.revokedDevices[mid.Address]
	leafInPool := requester.devicePool.revokedDevices[leaf.Address]
	requester.devicePool.revokedMutex.Unlock()
	assert.True(t, midInPool)
	assert.True(t, leafInPool)
}

func TestCarriedDeviceRevocationsIgnoreNonRevokesAndForeignTargets(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)
	now := time.Now().Unix()

	// Build a valid rename for Alice's device and a valid revoke for Bob's second device, then bundle both inside
	// a user record for Alice.
	bobSecondKey := bnc01NewOnion()
	bobSecond := introducedByBounce(bob.currentUserID(), bob, bobSecondKey, now-200)
	_, accepted := me.handleDevice(bob.network.Address(), bobSecond.getPayload(), false)
	assert.True(t, accepted)

	emptyKeep, err := msgpack.Marshal([]ID{})
	assert.NoError(t, err)
	bobRevoke := updateDevice{
		SignedFrame: SignedFrame{Signer: bob.network.Address()},
		Nonce:       newNonce(),
		Target:      bobSecond.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        emptyKeep,
		Timestamp:   now - 50,
	}
	bobRevoke.ID = bobRevoke.generateID()
	bobRevokePayload, err := msgpack.Marshal(&bobRevoke)
	assert.NoError(t, err)
	bobRevokeFrame, err := msgpack.Marshal(bob.createSignedContainer(typeUpdateDevice, bobRevokePayload))
	assert.NoError(t, err)

	aliceDev, found := me.getDeviceFromAddress(alice.network.Address())
	assert.True(t, found)
	originalAliceName := aliceDev.Name
	aliceRename := updateDevice{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      aliceDev.ID,
		Type:        updateDeviceTypeUpdateName,
		Data:        []byte("smuggled rename"),
		Timestamp:   now - 40,
	}
	aliceRename.ID = aliceRename.generateID()
	aliceRenamePayload, err := msgpack.Marshal(&aliceRename)
	assert.NoError(t, err)
	aliceRenameFrame, err := msgpack.Marshal(alice.createSignedContainer(typeUpdateDevice, aliceRenamePayload))
	assert.NoError(t, err)

	var aliceRecord user
	assert.NoError(t, me.database.Preload("Devices.Signature").First(&aliceRecord, "id = ?", alice.currentUserID()).Error)
	aliceRecord.DeviceRevocations = [][]byte{aliceRenameFrame, bobRevokeFrame}
	me.createNewUserIfNeeded(aliceRecord, groupID)

	aliceDevAfter, found := me.getDeviceFromAddress(alice.network.Address())
	assert.True(t, found)
	assert.Equal(t, originalAliceName, aliceDevAfter.Name, "non-revoke updateDevice frames must not apply via DeviceRevocations")

	bobSecondAfter, found := me.getDeviceFromAddress(bobSecond.Address)
	assert.True(t, found)
	assert.Equal(t, int64(0), bobSecondAfter.RevokedAt, "revocations targeting another user must not apply via DeviceRevocations")

	// Exceeding the cap is rejected by validUserRecord.
	aliceRecord.DeviceRevocations = make([][]byte, maximumDevicesPerUser+1)
	assert.Error(t, validUserRecord(aliceRecord))
}

func TestUserIDSquattingViaBaitGroupIsRefused(t *testing.T) {
	victim := newBounceUser("Victim")
	t.Cleanup(victim.Shutdown)
	mallory := newBounceUser("Mallory")
	t.Cleanup(mallory.Shutdown)
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)

	// Mallory is a contact of Victim; Victim has never met Carol.
	assert.NoError(t, victim.RequestToAddUser(mallory.GetNewAddUserString()))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, mHasV := mallory.getDeviceFromAddress(victim.network.Address())
		_, vHasM := victim.getDeviceFromAddress(mallory.network.Address())
		if mHasV && vHasM {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Mallory creates a bait group, invites Victim, and sends a forged invite claiming Carol's user ID with
	// Mallory's own freshly self-signed root device.
	assert.NoError(t, mallory.CreateGroup(NewGroup{Name: "Bait"}))
	var gc groupCreation
	assert.NoError(t, mallory.database.First(&gc).Error)
	assert.NoError(t, mallory.InviteUserToGroup(gc.ID, victim.currentUserID()))

	var victimInvite updateGroup
	assert.NoError(t, mallory.database.Where("target = ? AND type = ?", gc.ID, updateGroupTypeInviteUser).First(&victimInvite).Error)

	carolID := carol.currentUserID()
	squatKey := bnc01NewOnion()
	squatUser := user{
		ID:      carolID,
		Name:    "Carol",
		Devices: []device{bnc01Original(carolID, squatKey.addr(), time.Now().Unix(), squatKey.sign)},
	}
	squatBytes, err := msgpack.Marshal(squatUser)
	assert.NoError(t, err)
	squatInvite := bnc01BuildUG(mallory, mallory.currentUserID(), gc.ID, time.Now().Unix()+1, updateGroupTypeInviteUser, squatBytes)

	victim.handleUpdateGroup(mallory.network.Address(), victimInvite.getPayload(), false)
	victim.handleUpdateGroup(mallory.network.Address(), squatInvite.getPayload(), false)
	victim.handleGroupCreation(mallory.network.Address(), gc.getPayload(), false)

	// Victim must not have persisted Mallory's onion or a squatted user row under Carol's ID.
	_, planted := victim.getDeviceFromAddress(squatKey.addr())
	assert.False(t, planted, "squatting device under another user's ID must be rejected")
	var carolCount int64
	assert.NoError(t, victim.database.Model(&user{}).Where("id = ?", carolID).Count(&carolCount).Error)
	assert.Equal(t, int64(0), carolCount, "squatted user row must not be stored")

	// Victim can still legitimately add the real Carol.
	assert.NoError(t, victim.RequestToAddUser(carol.GetNewAddUserString()))
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := victim.getDeviceFromAddress(carol.network.Address()); found {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	storedCarolDev, found := victim.getDeviceFromAddress(carol.network.Address())
	assert.True(t, found, "victim must still be able to add the real Carol after a squatting attempt")
	assert.Equal(t, carolID, storedCarolDev.UserID)
}

func TestUserIDDerivationAndBeforeCreateBackstop(t *testing.T) {
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)

	profile, ok := me.currentUser()
	assert.True(t, ok)
	assert.Equal(t, 1, len(profile.Devices))
	assert.True(t, userIDMatchesOriginalDevice(profile.ID, profile.Devices[0]))

	// A user whose ID does not match its original device is refused by both hasValidDeviceGroup and BeforeCreate.
	key := bnc01NewOnion()
	wrongID := NewID()
	badUser := user{
		ID:      wrongID,
		Name:    "Unbound",
		Devices: []device{bnc01Original(wrongID, key.addr(), time.Now().Unix(), key.sign)},
	}
	assert.False(t, me.hasValidDeviceGroup(badUser))
	assert.Error(t, me.database.Create(&badUser).Error)

	// A user with no original device is refused by both hasValidDeviceGroup and BeforeCreate.
	noOrig := user{
		ID:      NewID(),
		Name:    "NoRoot",
		Devices: []device{},
	}
	assert.False(t, me.hasValidDeviceGroup(noOrig))
	assert.Error(t, me.database.Create(&noOrig).Error)
}

func TestDeviceFrameDoesNotLeakKnownAddresses(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)

	// Add Carol as a DM-only contact of Me (not sharing any group with Alice)
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	carolUser, ok := carol.currentUser()
	assert.True(t, ok)
	var carolCopy user
	cb, err := msgpack.Marshal(carolUser)
	assert.NoError(t, err)
	assert.NoError(t, msgpack.Unmarshal(cb, &carolCopy))
	assert.NoError(t, me.database.Create(&carolCopy).Error)

	// Stranger is an unknown peer with its own onion identity, connected directly to Me
	stranger := newBounceUser("Stranger")
	t.Cleanup(stranger.Shutdown)
	strangerConn, err := stranger.network.Dial(me.network.Address())
	assert.NoError(t, err)
	t.Cleanup(func() { strangerConn.Close() })
	go func() {
		for {
			if _, _, err := readFrame(strangerConn, true); err != nil {
				return
			}
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if me.getRemoteDevice(stranger.network.Address()).connectedSockets() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	assert.True(t, me.getRemoteDevice(stranger.network.Address()).connectedSockets() > 0)

	wasAcked := func(from, to *Bounce, frameID ID) bool {
		flow := from.network.Address() + to.network.Address()
		networkTracking.Lock()
		defer networkTracking.Unlock()
		for _, ref := range acked[flow] {
			if ref.Type == typeDevice && ref.FrameID == frameID {
				return true
			}
		}
		return false
	}

	// 1. Stranger sends an unsigned device frame naming Alice's known address, Alice's real device frame,
	// and a self-signed variant of Alice's device: none may be acked.
	now := time.Now().Unix()
	unsignedProbe := &device{
		Nonce:     newNonce(),
		UserID:    NewID(),
		Address:   alice.network.Address(),
		Network:   alice.network.Name(),
		Timestamp: now,
	}
	unsignedProbe.ID = unsignedProbe.generateID()

	aliceReal, found := me.getDeviceFromAddress(alice.network.Address())
	assert.True(t, found)

	// Variant of Alice's device with a different ID, genuinely self-signed by Alice's key
	aliceVariant := &device{
		Nonce:     newNonce(),
		UserID:    alice.currentUserID(),
		Address:   alice.network.Address(),
		Network:   alice.network.Name(),
		Timestamp: now,
	}
	aliceVariant.ID = aliceVariant.generateID()
	alice.signDevice(aliceVariant)

	assert.NoError(t, writeFrame(strangerConn, typeDevice, unsignedProbe.getPayload()))
	assert.NoError(t, writeFrame(strangerConn, typeDevice, aliceReal.getPayload()))
	assert.NoError(t, writeFrame(strangerConn, typeDevice, aliceVariant.getPayload()))

	// 2. Unrelated DM contact Alice probes Carol's address (unsigned and real self-signed): neither may be acked.
	carolReal, found := me.getDeviceFromAddress(carol.network.Address())
	assert.True(t, found)
	carolUnsignedProbe := &device{
		Nonce:     newNonce(),
		UserID:    NewID(),
		Address:   carol.network.Address(),
		Network:   carol.network.Name(),
		Timestamp: now,
	}
	carolUnsignedProbe.ID = carolUnsignedProbe.generateID()

	alice.sendDirect(me.network.Address(), carolUnsignedProbe)
	alice.sendDirect(me.network.Address(), &carolReal)

	// 3. Control (BUG-91 re-sync): Alice sends a self-signed variant of her OWN device (different ID,
	// same address) -> Alice IS entitled to know about her own device, so Me MUST ack it.
	aliceOwnVariant := &device{
		Nonce:     newNonce(),
		UserID:    alice.currentUserID(),
		Address:   alice.network.Address(),
		Network:   alice.network.Name(),
		Timestamp: now,
	}
	aliceOwnVariant.ID = aliceOwnVariant.generateID()
	alice.signDevice(aliceOwnVariant)
	alice.sendDirect(me.network.Address(), aliceOwnVariant)
	awaitAck(t, alice, me, typeDevice, aliceOwnVariant.ID)

	// Give any stray goroutine acks a brief chance to arrive, then assert silence on all probes
	time.Sleep(50 * time.Millisecond)
	assert.False(t, wasAcked(me, stranger, unsignedProbe.ID), "stranger unsigned address probe must not be acked")
	assert.False(t, wasAcked(me, stranger, aliceReal.ID), "stranger probe with real device frame must not be acked")
	assert.False(t, wasAcked(me, stranger, aliceVariant.ID), "stranger probe with self-signed variant must not be acked")
	assert.False(t, wasAcked(me, alice, carolUnsignedProbe.ID), "unrelated contact unsigned probe for Carol must not be acked")
	assert.False(t, wasAcked(me, alice, carolReal.ID), "unrelated contact probe with Carol's device frame must not be acked")
}

func TestRevokingDeviceWithGroupUpdatesAndCarriedRevocationsDoesNotDeadlock(t *testing.T) {
	_, alice, bob := bnc01ContactsNoGroup(t)

	now := time.Now().Unix()

	// Alice introduces and revokes a disposable device so her groupCreation carries a non-empty DeviceRevocations list.
	disposableKey := bnc01NewOnion()
	disposableDev := introducedByBounce(alice.currentUserID(), alice, disposableKey, now-300)
	_, accepted := alice.handleDevice(alice.network.Address(), disposableDev.getPayload(), false)
	assert.True(t, accepted)
	assert.NoError(t, alice.RevokeDevice(disposableDev.ID))

	// Alice introduces a second active device that will author a group update before being revoked.
	secondKey := bnc01NewOnion()
	secondDev := introducedByBounce(alice.currentUserID(), alice, secondKey, now-200)
	_, accepted = alice.handleDevice(alice.network.Address(), secondDev.getPayload(), false)
	assert.True(t, accepted)
	_, accepted = bob.handleDevice(alice.network.Address(), secondDev.getPayload(), false)
	assert.True(t, accepted)

	// Alice creates a group via the real CreateGroup path (which attaches disposableDev's revocation to the
	// creator's carried user record) and invites Bob.
	assert.NoError(t, alice.CreateGroup(NewGroup{Name: "Original Name"}))
	var gc groupCreation
	assert.NoError(t, alice.database.First(&gc).Error)
	groupID := gc.ID
	assert.NoError(t, alice.InviteUserToGroup(groupID, bob.currentUserID()))
	var inviteUG updateGroup
	assert.NoError(t, alice.database.Where("target = ? AND type = ?", groupID, updateGroupTypeInviteUser).First(&inviteUG).Error)
	bob.handleUpdateGroup(alice.network.Address(), inviteUG.getPayload(), false)
	bob.handleGroupCreation(alice.network.Address(), gc.getPayload(), false)
	waitForTheNextSecond(t)
	assert.NoError(t, bob.AcceptInvite(groupID))

	// Alice's second device renames the group on Bob after the invite/accept.
	renameTime := time.Now().Unix() + 2
	rename := &updateGroup{
		SignedFrame: SignedFrame{Signer: secondDev.Address},
		Nonce:       newNonce(),
		Actor:       alice.currentUserID(),
		Target:      groupID,
		Type:        updateGroupTypeChangeName,
		Data:        []byte("Renamed By Second"),
		Timestamp:   renameTime,
	}
	rename.ID = rename.generateID()
	_, accepted = bob.handleUpdateGroup(alice.network.Address(), bnc01OnionFrame(secondKey, rename), false)
	assert.True(t, accepted)
	gs, err := bob.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.Equal(t, "Renamed By Second", gs.name)

	// Alice signs a backdated revoke of secondDev (renameTime-1) so Bob's revokeUnauthorizedDeviceActions
	// must reload and write group consensus while the group's carried creator carries DeviceRevocations.
	keepData, err := msgpack.Marshal([]ID{})
	assert.NoError(t, err)
	revoke := updateDevice{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      secondDev.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        keepData,
		Timestamp:   renameTime - 1,
	}
	revoke.ID = revoke.generateID()
	rawRevoke, err := msgpack.Marshal(&revoke)
	assert.NoError(t, err)
	revokeFrame, err := msgpack.Marshal(alice.createSignedContainer(typeUpdateDevice, rawRevoke))
	assert.NoError(t, err)

	done := make(chan bool, 1)
	go func() {
		_, ok := bob.handleUpdateDevice(alice.network.Address(), revokeFrame, false)
		done <- ok
	}()

	select {
	case ok := <-done:
		assert.True(t, ok, "backdated revoke should be accepted without deadlocking")
	case <-time.After(5 * time.Second):
		t.Fatal("handleUpdateDevice deadlocked while reloading consensus with carried device revocations")
	}

	// Verify the second device is revoked and the carried revocation path completed without wedging updateDeviceMutex.
	storedSecond, found := bob.getDeviceFromAddress(secondDev.Address)
	assert.True(t, found)
	assert.True(t, storedSecond.RevokedAt != 0)
	assert.True(t, updateDeviceMutex.TryLock(), "updateDeviceMutex must not remain locked after handleUpdateDevice")
	updateDeviceMutex.Unlock()
}

func TestCompromisedIntroducedDeviceCannotRemintID(t *testing.T) {
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	bob := newBounceUser("Bob")
	t.Cleanup(bob.Shutdown)

	// Give Bob Alice's original 1-device record while Alice does not know Bob, so Alice does not auto-broadcast
	// the new sync device to Bob before the forged variant arrives.
	aliceOrig, ok := alice.currentUser()
	assert.True(t, ok)
	aliceForBob := aliceOrig
	aliceForBob.Profile = false
	aliceForBob.ProfileSettings = nil
	assert.NoError(t, bob.database.Create(&aliceForBob).Error)

	// Pair a real second device with Alice so the introducer signs using the engine's real introduction format.
	ui := &syncDeviceTestUI{testUI: newTestUI()}
	second := newBounceWithUI(ui)
	t.Cleanup(second.Shutdown)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})
	assert.NoError(t, second.RequestToSync(alice.GetNewSyncString()))
	awaitSyncDeviceCall(t, ui, "SyncDeviceRequestAccepted")

	var honest device
	assert.NoError(t, second.database.Preload("Signature").Where("address = ?", second.network.Address()).First(&honest).Error)
	assert.True(t, honest.Signature != nil)
	assert.Equal(t, alice.network.Address(), honest.Signature.PreexistingDevice)

	// Compromised second device mutates Nonce and re-signs SelfSignature with its own key, reusing Alice's introduction.
	nonceVariant := honest
	nonceVariant.Nonce = newNonce()
	nonceVariant.ID = nonceVariant.generateID()
	second.signDevice(&nonceVariant)
	assert.NotEqual(t, honest.ID, nonceVariant.ID)
	assert.True(t, bob.hasValidSelfSignature(nonceVariant))

	_, accepted := bob.handleDevice(second.network.Address(), nonceVariant.getPayload(), false)
	assert.False(t, accepted, "an introduced device must not be able to re-mint a new ID by changing Nonce")
	_, exists := bob.getDeviceFromAddress(honest.Address)
	assert.False(t, exists, "a re-minted device must not occupy the address on peers")

	var aliceRecord user
	assert.NoError(t, bob.database.Preload("Devices.Signature").First(&aliceRecord, "id = ?", aliceOrig.ID).Error)
	aliceWithVariant := aliceRecord
	aliceWithVariant.Devices = append(append([]device{}, aliceRecord.Devices...), nonceVariant)
	assert.False(t, bob.hasValidDeviceGroup(aliceWithVariant), "device group validation must reject a re-minted device")

	// Compromised second device mutates Timestamp and re-signs SelfSignature with its own key.
	timestampVariant := honest
	timestampVariant.Timestamp = honest.Timestamp + 60
	timestampVariant.ID = timestampVariant.generateID()
	second.signDevice(&timestampVariant)
	assert.NotEqual(t, honest.ID, timestampVariant.ID)
	assert.True(t, bob.hasValidSelfSignature(timestampVariant))

	_, accepted = bob.handleDevice(second.network.Address(), timestampVariant.getPayload(), false)
	assert.False(t, accepted, "an introduced device must not be able to re-mint a new ID by changing Timestamp")
	_, exists = bob.getDeviceFromAddress(honest.Address)
	assert.False(t, exists)

	// The genuine introduced device is still accepted under its original ID and remains revocable by Alice.
	_, accepted = bob.handleDevice(alice.network.Address(), honest.getPayload(), false)
	assert.True(t, accepted)
	stored, exists := bob.getDeviceFromAddress(honest.Address)
	assert.True(t, exists)
	assert.Equal(t, honest.ID, stored.ID)

	keepData, err := msgpack.Marshal([]ID{})
	assert.NoError(t, err)
	revoke := updateDevice{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Target:      honest.ID,
		Type:        updateDeviceTypeRevoke,
		Data:        keepData,
		Timestamp:   time.Now().Unix(),
	}
	revoke.ID = revoke.generateID()
	rawRevoke, err := msgpack.Marshal(&revoke)
	assert.NoError(t, err)
	revokeFrame, err := msgpack.Marshal(alice.createSignedContainer(typeUpdateDevice, rawRevoke))
	assert.NoError(t, err)
	_, accepted = bob.handleUpdateDevice(alice.network.Address(), revokeFrame, false)
	assert.True(t, accepted)
	revoked, exists := bob.getDeviceFromAddress(honest.Address)
	assert.True(t, exists)
	assert.True(t, revoked.RevokedAt != 0)
}

func TestSiblingDeviceCannotOverwriteAnotherDevicesECDHPublicKey(t *testing.T) {
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})

	secondUI := &syncDeviceTestUI{testUI: newTestUI()}
	second := newBounceWithUI(secondUI)
	t.Cleanup(second.Shutdown)
	assert.NoError(t, second.RequestToSync(alice.GetNewSyncString()))
	awaitSyncDeviceCall(t, secondUI, "SyncDeviceRequestAccepted")

	thirdUI := &syncDeviceTestUI{testUI: newTestUI()}
	third := newBounceWithUI(thirdUI)
	t.Cleanup(third.Shutdown)
	assert.NoError(t, third.RequestToSync(alice.GetNewSyncString()))
	awaitSyncDeviceCall(t, thirdUI, "SyncDeviceRequestAccepted")

	// Wait for Alice to record both sync devices and Third's initial ECDH public key.
	var thirdDev device
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, hasSecond := alice.getDeviceFromAddress(second.network.Address())
		td, hasThird := alice.getDeviceFromAddress(third.network.Address())
		if hasSecond && hasThird && len(td.ECDHPublicKey) > 0 {
			thirdDev = td
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.True(t, len(thirdDev.ECDHPublicKey) > 0, "expected Alice to have Third's initial ECDH public key")
	origPubKey := append([]byte(nil), thirdDev.ECDHPublicKey...)

	// Second (a compromised sibling device of the same user) tries to overwrite Third's ECDH public key.
	attackerKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	assert.NoError(t, err)
	attackerPub := attackerKey.PublicKey().Bytes()

	forged := updateDevice{
		SignedFrame: SignedFrame{Signer: second.network.Address()},
		Nonce:       newNonce(),
		Target:      thirdDev.ID,
		Type:        updateDeviceTypeSetPublicKey,
		Data:        attackerPub,
		Timestamp:   time.Now().Unix() + 10,
		Author:      alice.currentUserID(),
	}
	forged.ID = forged.generateID()
	rawForged, err := msgpack.Marshal(&forged)
	assert.NoError(t, err)
	forgedSC := second.createSignedContainer(typeUpdateDevice, rawForged)
	forged.OriginalPayload = forgedSC.Payload
	forged.Signature = forgedSC.Signature
	forgedFrame, err := msgpack.Marshal(forgedSC)
	assert.NoError(t, err)

	_, accepted := alice.handleUpdateDevice(second.network.Address(), forgedFrame, false)
	assert.False(t, accepted, "a sibling sync device must not be allowed to overwrite another device's ECDH public key")

	var storedCount int64
	assert.NoError(t, alice.database.Model(&updateDevice{}).Where("id = ?", forged.ID).Count(&storedCount).Error)
	assert.Equal(t, int64(0), storedCount)

	afterReject, ok := alice.getDeviceFromAddress(third.network.Address())
	assert.True(t, ok)
	assert.Equal(t, origPubKey, afterReject.ECDHPublicKey)

	// Defense-in-depth: even if such a row existed in update_devices, updateDeviceState must ignore it.
	assert.NoError(t, alice.database.Create(&forged).Error)
	alice.updateDeviceState(thirdDev.ID)
	afterReplay, ok := alice.getDeviceFromAddress(third.network.Address())
	assert.True(t, ok)
	assert.Equal(t, origPubKey, afterReplay.ECDHPublicKey)

	// Control: Third itself can still rotate its own ECDH public key.
	rotatedKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	assert.NoError(t, err)
	rotatedPub := rotatedKey.PublicKey().Bytes()

	valid := updateDevice{
		SignedFrame: SignedFrame{Signer: third.network.Address()},
		Nonce:       newNonce(),
		Target:      thirdDev.ID,
		Type:        updateDeviceTypeSetPublicKey,
		Data:        rotatedPub,
		Timestamp:   time.Now().Unix() + 20,
		Author:      alice.currentUserID(),
	}
	valid.ID = valid.generateID()
	rawValid, err := msgpack.Marshal(&valid)
	assert.NoError(t, err)
	validFrame, err := msgpack.Marshal(third.createSignedContainer(typeUpdateDevice, rawValid))
	assert.NoError(t, err)

	_, accepted = alice.handleUpdateDevice(third.network.Address(), validFrame, false)
	assert.True(t, accepted, "the target device must be able to update its own ECDH public key")
	afterRotate, ok := alice.getDeviceFromAddress(third.network.Address())
	assert.True(t, ok)
	assert.Equal(t, rotatedPub, afterRotate.ECDHPublicKey)
}
