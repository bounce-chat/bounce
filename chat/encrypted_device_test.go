package chat

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"github.com/bounce-chat/bounce/encryption"
)

// readUntil reads frames from a connection until one of the wanted type arrives, and returns its payload
func readUntil(t *testing.T, conn net.Conn, wanted uint16) []byte {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		frameType, payload, _, _, err := readFrame(conn, true)
		if err != nil {
			t.Fatalf("no frame of type %d arrived: %v", wanted, err)
		}
		if frameType == wanted {
			return payload
		}
	}
}

// Anyone can pose a reference offer challenge, choosing the challenge bytes the user signs.  The signature is bound
// to the session addresses and to the challenge ML-DSA context, so it cannot be replayed against a different host or
// reused as a management action signature, and a stranger posing a challenge is never sent mailbox labels.
func TestAChallengeIsAnsweredUnderAContextOfItsOwn(t *testing.T) {
	t.Parallel()
	me, _, _, _ := createUsersAndGroups(t)
	meUser := mustCurrentUser(me)

	stranger := newTestnet()
	conn := dialTestPeer(t, stranger, me.network.Address())

	chosen := make([]byte, 32)
	rand.Read(chosen)
	challenge := &encryptedReferenceOfferChallenge{Challenge: chosen}
	assert.NoError(t, writeFrame(conn, typeEncryptedReferenceOfferChallenge, marshalPayload(challenge), 0, nil))

	var response encryptedReferenceOfferResponse
	assert.NoError(t, msgpack.Unmarshal(readUntil(t, conn, typeEncryptedReferenceOfferResponse), &response))

	// A stranger posing a challenge learns nothing else: our mailboxes are only told to encrypted devices we know of
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for {
		frameType, _, _, _, err := readFrame(conn, true)
		if err != nil {
			break
		}
		assert.NotEqual(t, typeMailboxRequest, frameType, "a stranger was told which mailboxes we can read")
	}

	assert.Equal(t, meUser.SigningGeneration, response.SigningGeneration)
	assert.Equal(t, meUser.PublicSigningKey, response.SigningKey)
	msg := referenceOfferChallengeMessage(chosen, stranger.deviceID, me.localDeviceID)
	assert.True(t, verifyWithSigningKey(response.SigningGeneration, response.SigningKey, msg, response.Signature, referenceOfferChallengeContext))
	assert.False(t, verifyWithSigningKey(response.SigningGeneration, response.SigningKey, msg, response.Signature, manageEncryptedDeviceContext), "challenge signature must not verify under management context")
	assert.False(t, verifyWithSigningKey(response.SigningGeneration, response.SigningKey, msg, response.Signature, ""), "challenge signature must not verify with empty context")
	wrongHost := referenceOfferChallengeMessage(chosen, newTestnet().deviceID, me.localDeviceID)
	assert.False(t, verifyWithSigningKey(response.SigningGeneration, response.SigningKey, wrongHost, response.Signature, referenceOfferChallengeContext), "challenge signature must be bound to the host device ID")
}

// newEncryptedDeviceDatabase opens the database an encrypted device runs on, in a temporary directory with a blobs
// directory beside it, so the device's queries and hooks can be exercised without a network or a managing user.
func newEncryptedDeviceDatabase(t *testing.T) *Bounce {
	t.Helper()
	b := &Bounce{platform: Platform{ConfigDirectory: t.TempDir()}, encrypted: true}
	assert.NoError(t, os.MkdirAll(b.platform.ConfigDirectory+"/blobs", 0700))
	_, err := b.openEncryptedDatabase(randomTestBytes(masterKeySize))
	assert.NoError(t, err)
	t.Cleanup(func() {
		if db, err := b.database.DB(); err == nil {
			db.Close()
		}
	})
	return b
}

// storedCopy puts a copy on a host directly, in one mailbox, delivered to one peer
func storedCopy(t *testing.T, host *Bounce, peer ID, ef encryptedFrame) encryptedFrame {
	t.Helper()
	ef.ID = NewID()
	if len(ef.Slot) == 0 {
		ef.Slot = randomSlot()
	}
	if len(ef.Payload) == 0 {
		ef.Payload = []byte("sealed")
	}
	label := make([]byte, mailboxLabelSize)
	rand.Read(label)
	tag := make([]byte, mailboxTagSize)
	rand.Read(tag)
	ef.Mailboxes = []mailboxEntry{{Label: label, Tag: tag, WrappedDEK: []byte("wrapped")}}
	assert.NoError(t, host.database.Create(&ef).Error)
	host.markFrameDelivered(ef.ID, typeEncryptedFrame, peer)
	return ef
}

func rowsIn(t *testing.T, b *Bounce, table string) int64 {
	t.Helper()
	var n int64
	assert.NoError(t, b.database.Table(table).Count(&n).Error)
	return n
}

// Deleting stored copies takes their mailbox entries and delivery records with them, however many copies the delete
// matches and whichever way they go: expiry, a cleared mailbox, eviction, or a newer draft taking the slot.
func TestDeletingStoredCopiesRemovesTheirMailboxEntriesAndDeliveryRecords(t *testing.T) {
	t.Parallel()
	ed, _ := newEncryptedDevice(t)
	peer := newTestnet().deviceID

	// Expiry
	for i := 0; i < 3; i++ {
		storedCopy(t, ed, peer, encryptedFrame{DeleteAt: 1})
	}
	kept := storedCopy(t, ed, peer, encryptedFrame{Expires: true})
	assert.Equal(t, int64(4), rowsIn(t, ed, "mailbox_entries"))
	assert.Equal(t, int64(4), rowsIn(t, ed, "delivery_records"))
	assert.NoError(t, deleteEach[encryptedFrame](ed.database, "delete_at != 0 AND delete_at <= ?", 1))
	assert.Equal(t, int64(1), rowsIn(t, ed, "encrypted_frames"))
	assert.Equal(t, int64(1), rowsIn(t, ed, "mailbox_entries"))
	assert.Equal(t, int64(1), rowsIn(t, ed, "delivery_records"))

	// A cleared mailbox
	clear := encryptedClearBefore{ID: NewID(), Timestamp: time.Now().Unix() + 10, Labels: [][]byte{kept.Mailboxes[0].Label}}
	payload, _ := msgpack.Marshal(clear)
	ed.handleEncryptedClearBefore(peer, payload, nil, false)
	assert.Equal(t, int64(0), rowsIn(t, ed, "encrypted_frames"))
	assert.Equal(t, int64(0), rowsIn(t, ed, "mailbox_entries"))
	assert.Equal(t, int64(0), rowsIn(t, ed, "delivery_records"))

	// Eviction of the untrusted tier
	for i := 0; i < 3; i++ {
		storedCopy(t, ed, peer, encryptedFrame{})
	}
	assert.NoError(t, ed.database.Model(&encryptedFrame{}).Where("1 = 1").Update("saved_at", 1).Error)
	_, evicted := ed.evictUntrustedEncryptedFramesSavedBefore(2)
	assert.Equal(t, int64(3), evicted)
	assert.Equal(t, int64(0), rowsIn(t, ed, "mailbox_entries"))
	assert.Equal(t, int64(0), rowsIn(t, ed, "delivery_records"))
}

// A copy that could not be stored is not acked, so its sender keeps it on offer and a later attempt can succeed
func TestACopyThatCouldNotBeStoredIsNotAcked(t *testing.T) {
	t.Parallel()
	_, alice, bob, _ := createUsersAndGroups(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)

	ef := sealForHost(t, bob, signedDM(bob, alice.currentUserID(), "the disk is full"), host)
	payload, _ := msgpack.Marshal(ef)

	assert.NoError(t, host.database.Exec("CREATE TRIGGER refuse_copies BEFORE INSERT ON encrypted_frames BEGIN SELECT RAISE(ABORT, 'disk full'); END").Error)
	host.handleEncryptedFrame(bob.localDeviceID, payload, nil, false)
	assert.False(t, host.frameIsDeliveredTo(ef.ID, typeEncryptedFrame, bob.localDeviceID), "a copy that was never stored was recorded as held by its sender")
	assert.Equal(t, int64(0), countWhere(t, host, &mailboxEntry{}, "tag = ?", ef.Mailboxes[0].Tag))

	// Once the host can write again the same copy is taken
	assert.NoError(t, host.database.Exec("DROP TRIGGER refuse_copies").Error)
	host.handleEncryptedFrame(bob.localDeviceID, payload, nil, false)
	assert.True(t, host.frameIsDeliveredTo(ef.ID, typeEncryptedFrame, bob.localDeviceID))
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ?", ef.ID))
}

func countWhere(t *testing.T, b *Bounce, model interface{}, query string, args ...interface{}) int64 {
	t.Helper()
	var n int64
	assert.NoError(t, b.database.Model(model).Where(query, args...).Count(&n).Error)
	return n
}

// A chunk's blob is shared by every storage request for its hash.  It stays, and the storage counter stays, while
// any of them remains, and goes exactly once with the last of them.
func TestASharedChunkBlobGoesWithItsLastStorageRequest(t *testing.T) {
	t.Parallel()
	ed := newEncryptedDeviceDatabase(t)
	hash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	path := ed.platform.ConfigDirectory + "/blobs/" + hash
	data := []byte("chunk data, eight bytes long... and a bit more")
	assert.NoError(t, os.WriteFile(path, data, 0600))
	ed.encryptedHost.blobStorageMutex.Lock()
	ed.encryptedHost.blobStorageSize = int64(len(data))
	ed.encryptedHost.blobStorageMutex.Unlock()

	sourceA := NewID()
	sourceB := NewID()
	first := encryptedChunkStorageRequest{ID: NewID(), Hash: hash, Source: sourceA, Downloaded: true, FullPath: path}
	second := encryptedChunkStorageRequest{ID: NewID(), Hash: hash, Source: sourceB, Downloaded: true, FullPath: path}
	assert.NoError(t, ed.database.Create(&first).Error)
	assert.NoError(t, ed.database.Create(&second).Error)

	// One source says it no longer has the chunk: its row goes, the blob does not
	assert.NoError(t, deleteEach[encryptedChunkStorageRequest](ed.database, "hash = ? AND source = ?", hash, sourceA))
	_, err := os.Stat(path)
	assert.NoError(t, err, "the blob was removed while another storage request still needed it")
	assert.Equal(t, int64(len(data)), ed.getEncryptedBlobStorageSize())

	// The last row goes, and with it the blob and its share of the counter
	assert.NoError(t, deleteEach[encryptedChunkStorageRequest](ed.database, "hash = ?", hash))
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err), "the blob outlived its last storage request")
	assert.Equal(t, int64(0), ed.getEncryptedBlobStorageSize())
}

// Evicting the oldest chunk removes all of its storage requests in one go, and the blob and counter follow once
func TestEvictingTheOldestChunkFreesItsBlobOnce(t *testing.T) {
	t.Parallel()
	ed := newEncryptedDeviceDatabase(t)
	older := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	newer := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	total := int64(0)
	for _, hash := range []string{older, newer} {
		path := ed.platform.ConfigDirectory + "/blobs/" + hash
		assert.NoError(t, os.WriteFile(path, []byte(hash[:10]), 0600))
		total += 10
		for _, source := range []ID{NewID(), NewID()} {
			at := int64(100)
			if hash == newer {
				at = 200
			}
			assert.NoError(t, ed.database.Create(&encryptedChunkStorageRequest{ID: NewID(), Hash: hash, Source: source, Downloaded: true, DownloadedAt: at, FullPath: path}).Error)
		}
	}
	ed.encryptedHost.blobStorageMutex.Lock()
	ed.encryptedHost.blobStorageSize = total
	ed.encryptedHost.blobStorageMutex.Unlock()

	assert.NoError(t, ed.deleteOldestChunk())
	_, err := os.Stat(ed.platform.ConfigDirectory + "/blobs/" + older)
	assert.True(t, os.IsNotExist(err), "the oldest blob was not removed")
	_, err = os.Stat(ed.platform.ConfigDirectory + "/blobs/" + newer)
	assert.NoError(t, err, "the newer blob was removed")
	assert.Equal(t, int64(10), ed.getEncryptedBlobStorageSize(), "the counter dropped by other than the one blob")
	assert.Equal(t, int64(0), countWhere(t, ed, &encryptedChunkStorageRequest{}, "hash = ?", older))
}

// A request to store a chunk is taken on the same terms whether it arrives on its own or inside a storage reference
// request: from the owner, or addressed to one of the owner's mailboxes, and with everything the delete hook needs.
func TestAChunkStorageRequestIsCheckedTheSameOnBothPaths(t *testing.T) {
	t.Parallel()
	_, _, bob, _ := createUsersAndGroups(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	var owners ownerMailbox
	assert.NoError(t, host.database.First(&owners).Error)
	stranger := newTestnet().deviceID
	elsewhere := make([]byte, mailboxLabelSize)
	rand.Read(elsewhere)

	inside := func(peer ID, sr encryptedChunkStorageRequest) {
		payload, _ := msgpack.Marshal(encryptedStorageReferenceRequest{StorageRequests: []encryptedChunkStorageRequest{sr}})
		host.handleEncryptedStorageReferenceRequest(peer, payload, nil, false)
	}
	alone := func(peer ID, sr encryptedChunkStorageRequest) {
		payload, _ := msgpack.Marshal(sr)
		host.handleEncryptedChunkStorageRequest(peer, payload, nil, false)
	}
	hashHexLen := hex.EncodedLen(protocolSuite.Hash.Size())
	hashes := []string{
		strings.Repeat("1", hashHexLen),
		strings.Repeat("2", hashHexLen),
	}

	// The owner's requests come from a device of his that has proven his key to the host and is not connected now.
	// The host asks a connected source for a chunk as soon as its request is stored, and drops the request when the
	// source answers that it has no such chunk, which is what Bob's own device would answer here.
	var owner authorizedUser
	assert.NoError(t, host.database.First(&owner).Error)
	ownersDevice := newTestnet().deviceID
	host.encryptedHost.peerUserKeyMutex.Lock()
	host.encryptedHost.peerUserKeys[ownersDevice] = verifiedUserKey{
		generation: owner.SigningGeneration,
		publicKey:  owner.SigningKey,
	}
	host.encryptedHost.peerUserKeyMutex.Unlock()
	assert.True(t, host.peerIsOwner(ownersDevice))
	for i, deliver := range []func(ID, encryptedChunkStorageRequest){inside, alone} {
		hash := hashes[i]

		// A stranger may not park a chunk in a mailbox the owner cannot read
		deliver(stranger, encryptedChunkStorageRequest{Hash: hash, Labels: [][]byte{elsewhere}})
		assert.Equal(t, int64(0), countWhere(t, host, &encryptedChunkStorageRequest{}, "hash = ?", hash))

		// Nor is a hash that is not a hash ever made into a path
		deliver(ownersDevice, encryptedChunkStorageRequest{Hash: "../" + hash[3:], Labels: [][]byte{owners.Label}})
		assert.Equal(t, int64(0), countWhere(t, host, &encryptedChunkStorageRequest{}, "source = ?", ownersDevice))

		// A stranger may leave one for the owner, and it is not the owner's own
		deliver(stranger, encryptedChunkStorageRequest{Hash: hash, Labels: [][]byte{owners.Label}})
		var fromStranger encryptedChunkStorageRequest
		assert.NoError(t, host.database.First(&fromStranger, "hash = ? AND source = ?", hash, stranger).Error)
		assert.False(t, fromStranger.OwnerRequested)
		assert.Equal(t, host.platform.ConfigDirectory+"/blobs/"+hash, fromStranger.FullPath)

		// The owner's request is marked as such, which is what lets it evict other people's chunks to make room
		deliver(ownersDevice, encryptedChunkStorageRequest{Hash: hash, Labels: [][]byte{elsewhere}})
		var fromOwner encryptedChunkStorageRequest
		assert.NoError(t, host.database.First(&fromOwner, "hash = ? AND source = ?", hash, ownersDevice).Error)
		assert.True(t, fromOwner.OwnerRequested)
		assert.Equal(t, host.platform.ConfigDirectory+"/blobs/"+hash, fromOwner.FullPath)
		assert.NoError(t, deleteEach[encryptedChunkStorageRequest](host.database, "hash = ?", hash))
	}
}

// Everything a host stores about a copy is of a known size, and a peer chooses how many mailboxes it asks for or
// clears.  None of that may grow past what the host will hold in a row or bind in a query: an oversized request is
// cut down or refused, never passed to the database to fail there.
func TestAHostBoundsWhatAPeerCanMakeItStoreOrLookUp(t *testing.T) {
	t.Parallel()
	_, alice, bob, _ := createUsersAndGroups(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	stranger := newTestnet().deviceID

	manyLabels := func(n int) [][]byte {
		labels := make([][]byte, 0, n)
		for i := 0; i < n; i++ {
			label := make([]byte, mailboxLabelSize)
			rand.Read(label)
			labels = append(labels, label)
		}
		return labels
	}

	// More mailboxes than a query can bind: the request is cut down, and answering it still works
	request, _ := msgpack.Marshal(mailboxRequest{Labels: manyLabels(40000)})
	host.handleMailboxRequest(stranger, request, nil, false)
	assert.Equal(t, maximumMailboxLabelsPerPeer, len(host.peerLabels(stranger)))
	assert.Equal(t, 0, len(host.hostOfferFor(stranger).References))

	// Clearing more mailboxes than a query can bind is done a batch at a time, and still clears what it names
	good := sealForHost(t, bob, signedDM(bob, alice.currentUserID(), "to be cleared"), host)
	payload, _ := msgpack.Marshal(good)
	host.handleEncryptedFrame(bob.localDeviceID, payload, nil, false)
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ?", good.ID))
	clear, _ := msgpack.Marshal(encryptedClearBefore{ID: NewID(), Timestamp: time.Now().Unix() + 10, Labels: append(manyLabels(40000), good.Mailboxes[0].Label)})
	host.handleEncryptedClearBefore(stranger, clear, nil, false)
	assert.Equal(t, int64(0), countWhere(t, host, &encryptedFrame{}, "id = ?", good.ID))

	// A copy is refused when it is in more mailboxes than any frame belongs in, or carries a wrapped key that is
	// not the size of one
	refused := func(change func(*encryptedFrame)) bool {
		ef := sealForHost(t, bob, signedDM(bob, alice.currentUserID(), "malformed"), host)
		change(ef)
		payload, _ := msgpack.Marshal(ef)
		host.handleEncryptedFrame(bob.localDeviceID, payload, nil, false)
		return countWhere(t, host, &encryptedFrame{}, "id = ?", ef.ID) == 0
	}
	assert.False(t, refused(func(ef *encryptedFrame) {}), "an untouched copy is stored")
	assert.True(t, refused(func(ef *encryptedFrame) {
		for _, label := range manyLabels(maximumMailboxesPerCopy) {
			ef.Mailboxes = append(ef.Mailboxes, mailboxEntry{Label: label, Tag: ef.Mailboxes[0].Tag, WrappedDEK: ef.Mailboxes[0].WrappedDEK})
		}
	}))
	assert.True(t, refused(func(ef *encryptedFrame) {
		ef.Mailboxes[0].WrappedDEK = make([]byte, maximumWrappedDEKBytes+1)
	}))
	assert.True(t, refused(func(ef *encryptedFrame) { ef.Slot = []byte("short") }))
	assert.True(t, refused(func(ef *encryptedFrame) { ef.DeleteAt = -1 }))

	// And the same shape is required of a copy however it gets to the table
	direct := sealForHost(t, bob, signedDM(bob, alice.currentUserID(), "direct"), host)
	direct.Mailboxes[0].Label = []byte("not a label")
	assert.Error(t, host.database.Create(direct).Error)
}

// The keys a device is claimed with, and any it is later re-keyed to, are what every proof of ownership and every
// management action is checked against.  A key that could never check anything is refused, so a device cannot be
// left unmanageable by one, and every action is answered so the manager knows where it stands.
func TestManagementKeysAreValidatedAndEveryActionIsAnswered(t *testing.T) {
	t.Parallel()
	host, setup := newEncryptedDevice(t)
	manager := newTestnet()
	conn := dialTestPeer(t, manager, host.network.Address())

	signingGen, signingPublic, signingPrivate, err := generateSigningKey()
	assert.NoError(t, err)

	claim := func(request encryptedDeviceManagementRequest) encryptedDeviceManagementResponse {
		assert.NoError(t, writeFrame(conn, typeEncryptedDeviceManagementRequest, marshalPayload(request), 0, nil))
		var response encryptedDeviceManagementResponse
		assert.NoError(t, msgpack.Unmarshal(readUntil(t, conn, typeEncryptedDeviceManagementResponse), &response))
		return response
	}
	ownerID := NewID()
	assert.False(t, claim(encryptedDeviceManagementRequest{UserID: ownerID, Secret: setup, SigningGeneration: signingGen, SigningKey: []byte("not a key")}).Accepted)
	assert.False(t, claim(encryptedDeviceManagementRequest{UserID: ownerID, Secret: setup, SigningGeneration: 0, SigningKey: signingPublic}).Accepted)
	assert.False(t, claim(encryptedDeviceManagementRequest{UserID: ownerID, Secret: setup, SigningGeneration: 99, SigningKey: signingPublic}).Accepted)
	assert.False(t, claim(encryptedDeviceManagementRequest{UserID: NilID, Secret: setup, SigningGeneration: signingGen, SigningKey: signingPublic}).Accepted)
	assert.False(t, host.encryptedManagerProvisioned(), "a device was claimed with a key nobody could ever prove they hold")
	accepted := claim(encryptedDeviceManagementRequest{UserID: ownerID, Secret: setup, SigningGeneration: signingGen, SigningKey: signingPublic})
	assert.True(t, accepted.Accepted)
	assert.Equal(t, host.localDeviceID, deviceIDFromSigningKey(accepted.SignatureGeneration, accepted.PublicSigningKey))
	assert.True(t, verifyWithDeviceKey(accepted.SignatureGeneration, accepted.PublicSigningKey, encryptedDeviceBindingHash(host.localDeviceID, ownerID), accepted.Signature, encryptedDeviceBindContext))

	act := func(action []byte) encryptedDeviceManagementActionResponse {
		sig, err := signWithSigningKey(signingGen, signingPrivate, action, manageEncryptedDeviceContext)
		assert.NoError(t, err)
		med := manageEncryptedDevice{ID: NewID(), Action: action, Signature: sig}
		assert.NoError(t, writeFrame(conn, typeManageEncryptedDevice, marshalPayload(med), 0, nil))
		var response encryptedDeviceManagementActionResponse
		assert.NoError(t, msgpack.Unmarshal(readUntil(t, conn, typeEncryptedDeviceManagementActionResponse), &response))
		assert.Equal(t, med.ID, response.ID)
		return response
	}
	changeKeyTo := func(keys keySet) []byte {
		data, err := msgpack.Marshal(&keys)
		assert.NoError(t, err)
		action, err := msgpack.Marshal(&encryptedDeviceManagementAction{ActionType: actionTypeChangeManagementKey, Data: data})
		assert.NoError(t, err)
		return action
	}
	storedKeys := func() authorizedUser {
		var au authorizedUser
		assert.NoError(t, host.database.First(&au).Error)
		return au
	}

	// An action that is not an action at all is answered, authorized by its signature and not applied
	response := act([]byte{0xc1, 0xc1, 0xc1})
	assert.True(t, response.Authorized)
	assert.False(t, response.Applied)

	// A change to a key that could verify nothing (or carries an unsupported generation) is refused, and the device stays on the key it had
	newSigningGen, newSigningPublic, _, err := generateSigningKey()
	assert.NoError(t, err)
	for _, unusable := range []keySet{
		{SigningGeneration: newSigningGen, PublicSigningKey: []byte("short")},
		{SigningGeneration: 0, PublicSigningKey: newSigningPublic},
		{SigningGeneration: 99, PublicSigningKey: newSigningPublic},
		{},
	} {
		response = act(changeKeyTo(unusable))
		assert.True(t, response.Authorized)
		assert.False(t, response.Applied)
		assert.Equal(t, signingPublic, storedKeys().SigningKey, "the device was re-keyed to a key that cannot manage it")
	}

	// A real change is applied
	response = act(changeKeyTo(keySet{SigningGeneration: newSigningGen, PublicSigningKey: newSigningPublic}))
	assert.True(t, response.Authorized)
	assert.True(t, response.Applied)
	assert.Equal(t, newSigningGen, storedKeys().SigningGeneration)
	assert.Equal(t, newSigningPublic, storedKeys().SigningKey)
}

func TestClaimingADeviceNeedsAProfileAndARecentRequest(t *testing.T) {
	t.Parallel()
	host, setup := newEncryptedDevice(t)

	// Without a profile there are no keys to claim a device with
	nobody := newBounce()
	t.Cleanup(nobody.Shutdown)
	assert.Error(t, nobody.requestToManageEncryptedDevice(host.buildSyncString(setup)))
	assert.False(t, host.encryptedManagerProvisioned())

	// An acceptance is only taken from a device we asked recently, and must carry a valid binding signature from it
	bob := newBounceUser("Bob")
	t.Cleanup(bob.Shutdown)
	hostID := host.localDeviceID
	hostCarriedListeners := host.carriedAddListenersFor(hostID)
	validSig := host.signAsLocalDevice(encryptedDeviceBindingHash(hostID, bob.currentUserID()), encryptedDeviceBindContext)
	accepted, _ := msgpack.Marshal(encryptedDeviceManagementResponse{
		Accepted:            true,
		SignatureGeneration: host.localSigGen,
		PublicSigningKey:    host.localPublicSignKey,
		CarriedAddListeners: hostCarriedListeners,
		Signature:           validSig,
	})
	bob.encryptedHost.wantToManageMutex.Lock()
	bob.encryptedHost.wantToManage[hostID] = time.Now().Add(-wantToManageWindow - time.Second)
	bob.encryptedHost.wantToManageMutex.Unlock()
	bob.handleEncryptedDeviceManagementResponse(hostID, accepted, nil, false)
	assert.Equal(t, int64(0), rowsIn(t, bob, "encrypted_devices"), "an acceptance was taken from a device asked too long ago")

	// Even within the window, an acceptance without a valid binding signature from the device is refused
	for _, badSig := range [][]byte{
		nil,
		make([]byte, 64),
		host.signAsLocalDevice(encryptedDeviceBindingHash(hostID, NewID()), encryptedDeviceBindContext),
		bob.signAsLocalDevice(encryptedDeviceBindingHash(hostID, bob.currentUserID()), encryptedDeviceBindContext),
	} {
		bob.encryptedHost.wantToManageMutex.Lock()
		bob.encryptedHost.wantToManage[hostID] = time.Now()
		bob.encryptedHost.wantToManageMutex.Unlock()
		badAccepted, _ := msgpack.Marshal(encryptedDeviceManagementResponse{
			Accepted:            true,
			SignatureGeneration: host.localSigGen,
			PublicSigningKey:    host.localPublicSignKey,
			CarriedAddListeners: hostCarriedListeners,
			Signature:           badSig,
		})
		bob.handleEncryptedDeviceManagementResponse(hostID, badAccepted, nil, false)
		assert.Equal(t, int64(0), rowsIn(t, bob, "encrypted_devices"), "an acceptance with an invalid binding signature must be refused")
	}

	// Asking again starts a new window, and clears out requests that have run out
	stale := newTestnet().deviceID
	bob.encryptedHost.wantToManageMutex.Lock()
	bob.encryptedHost.wantToManage[stale] = time.Now().Add(-wantToManageWindow - time.Second)
	bob.encryptedHost.wantToManageMutex.Unlock()
	claimEncryptedDevice(t, bob, host, setup)
	bob.encryptedHost.wantToManageMutex.Lock()
	_, kept := bob.encryptedHost.wantToManage[stale]
	bob.encryptedHost.wantToManageMutex.Unlock()
	assert.False(t, kept)
}

// What a host keeps in memory about a peer lasts as long as the peer's connection.  When the peer comes back it is
// challenged again and says again what it can read.
func TestAHostForgetsPeersThatHaveGone(t *testing.T) {
	t.Parallel()
	bob := newBounceUser("Bob")
	t.Cleanup(bob.Shutdown)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	assert.True(t, len(host.peerLabels(bob.localDeviceID)) > 0)

	// Still connected: housekeeping leaves it alone
	host.pruneEncryptedDevice()
	assert.True(t, host.peerIsOwner(bob.localDeviceID))
	assert.True(t, len(host.peerLabels(bob.localDeviceID)) > 0)

	disconnectFrom(t, bob, host)
	host.pruneEncryptedDevice()
	assert.False(t, host.peerIsOwner(bob.localDeviceID), "a peer that left is still taken for the owner")
	assert.Equal(t, 0, len(host.peerLabels(bob.localDeviceID)))
	host.encryptedHost.referenceOfferChallengeMutex.Lock()
	_, challengeKept := host.encryptedHost.referenceOfferChallengeMap[bob.localDeviceID]
	host.encryptedHost.referenceOfferChallengeMutex.Unlock()
	assert.False(t, challengeKept, "the challenge outlived the peer it was posed to")

	// Back again, it proves itself and names its mailboxes afresh
	connectTo(t, bob, host.localDeviceID)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !(host.peerIsOwner(bob.localDeviceID) && len(host.peerLabels(bob.localDeviceID)) > 0) {
		time.Sleep(25 * time.Millisecond)
	}
	assert.True(t, host.peerIsOwner(bob.localDeviceID))
	assert.True(t, len(host.peerLabels(bob.localDeviceID)) > 0)
}

// A frame that reaches a device live through an encrypted device is treated like one that came from any other peer:
// the host is recorded as holding it, so it is not offered straight back, and it is passed on.
func TestAFramePushedByAHostIsRecordedAndPassedOn(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	alice, bob := connectUsers(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), host.localDeviceID)
	connectTo(t, alice, host.localDeviceID)

	// Bob can only be reached through his host, which pushes him what Alice leaves there
	disconnectFrom(t, bob, alice)
	assert.NoError(t, alice.sendDirectMessage(bob.currentUserID(), "pushed through the host", nil, NilID))
	var dm directMessage
	assert.NoError(t, alice.database.First(&dm, "text = ?", "pushed through the host").Error)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !(countWhere(t, bob, &directMessage{}, "id = ?", dm.ID) == 1 && bob.frameIsDeliveredTo(dm.ID, typeDirectMessage, host.localDeviceID)) {
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, int64(1), countWhere(t, bob, &directMessage{}, "id = ?", dm.ID))
	assert.True(t, bob.frameIsDeliveredTo(dm.ID, typeDirectMessage, host.localDeviceID), "the host a frame came from was not recorded as holding it")

	// So the frame is not on offer to the host it came from
	for _, reference := range bob.getReferenceOfferFor(host.localDeviceID).References {
		assert.NotEqual(t, dm.ID, reference.FrameID)
	}
}

// fileWithAnUnofferedChunk gives b a file that author sent to a group, with one chunk that no device has offered, and
// returns the file and the hash its chunk has on an encrypted device
func fileWithAnUnofferedChunk(t *testing.T, b *Bounce, author *Bounce, groupID ID) (*file, string) {
	t.Helper()
	plainHash := "1111111111111111111111111111111111111111111111111111111111111111"
	encryptedHash := "2222222222222222222222222222222222222222222222222222222222222222"
	f := &file{SignedContentFrame: wire.SignedContentFrame{Signer: author.localDeviceID,
		Nonce: newNonce()}, Name: "holiday.jpg",
		Type:               fileTypeMessageAttachment,
		Hash:               "3333333333333333333333333333333333333333333333333333333333333333",
		Size:               10,
		HashList:           plainHash,
		EncryptedHashList:  encryptedHash,
		EncryptedDeviceKey: make([]byte, 32),
		Scope:              scopeGroup,
		Destination:        groupID,
		Author:             author.currentUserID(),
		Timestamp:          time.Now().Unix(),
	}
	f.ID = f.generateID()
	f.Path = b.platform.ConfigDirectory + "/blobs/" + f.ID.String()
	f.LocalKey = newLocalKey()
	fSig := testSignStruct(author, typeFile, f)
	testSaveSignedFrame(t, b, f, fSig)
	assert.NoError(t, b.database.Create(&chunk{ID: NewID(), FileID: f.ID, Hash: plainHash, EncryptedHash: encryptedHash}).Error)
	assert.Equal(t, int64(0), countWhere(t, b, &chunkOffer{}, "hash = ?", plainHash))
	return f, encryptedHash
}

// encryptedChunkOfferFrom builds an offer signed by author's encrypted device (matching how a host signs its own ECO)
// and seeds its public signing key record on receiver so receiver can verify its ML-DSA-87 signature.
func encryptedChunkOfferFrom(t *testing.T, receiver *Bounce, author *Bounce, encryptedHash string) (*encryptedChunkOffer, frame) {
	t.Helper()
	host := fakeEncryptedDeviceOf(t, receiver, author.currentUserID())
	assert.NoError(t, receiver.database.Create(&encryptedDevice{
		ID:                  host.deviceID,
		UserID:              author.currentUserID(),
		SignatureGeneration: host.sigGen,
		PublicSigningKey:    host.pubSignKey,
	}).Error)
	eco := &encryptedChunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
		Signer: host.deviceID}, Hash: encryptedHash,
		Location:  host.deviceID,
		Timestamp: time.Now().Unix(),
	}
	payload, err := msgpack.Marshal(eco)
	assert.NoError(t, err)
	ver, sigData := bnc01SignWireData(host.sigGen, host.privSignKey, host.deviceID, typeEncryptedChunkOffer, payload)
	return eco, frame{
		ID:               eco.ID,
		Type:             typeEncryptedChunkOffer,
		Payload:          payload,
		SignatureVersion: ver,
		SignatureData:    sigData,
	}
}

// An encrypted device's offer of a chunk is kept on the strength of the file alone.  A plain offer for the same chunk
// would come from a device that holds the file, and an encrypted device is there for when none of those is online.
func TestAnEncryptedChunkOfferIsKeptWithoutAPlainOfferForItsChunk(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)

	// A file Alice sent to the group, with one chunk that no device has offered us, and the news from Alice's device
	// that her encrypted device holds the chunk
	f, encryptedHash := fileWithAnUnofferedChunk(t, me, alice, groupID)
	eco, ecoFrame := encryptedChunkOfferFrom(t, me, alice, encryptedHash)
	handled, firstTimeSeen := deliverFrame(me, alice.localDeviceID, ecoFrame, false)

	// It is kept, and handed back to be acked and passed on to whoever may have the file
	var kept encryptedChunkOffer
	assert.NoError(t, me.database.Take(&kept, "id = ?", eco.ID).Error, "the offer was dropped for want of a plain offer")
	assert.Equal(t, f.ID, kept.FileID)
	assert.Equal(t, f.Author, kept.Author)
	assert.Equal(t, f.Scope, kept.Scope)
	assert.Equal(t, f.Destination, kept.Destination)
	assert.True(t, handled != nil && handled.GetID() == eco.ID)
	assert.True(t, firstTimeSeen)
}

// An encrypted chunk offer is acked once each time it arrives, and whoever sent it is recorded as holding it from the
// first time, so that it is not offered back to them
func TestAnEncryptedChunkOfferIsAckedOnceAndItsSenderIsRecorded(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	_, encryptedHash := fileWithAnUnofferedChunk(t, me, alice, groupID)
	eco, ecoFrame := encryptedChunkOfferFrom(t, me, alice, encryptedHash)

	// A device relays the offer to us
	relay := newTestnet()
	conn := dialTestPeer(t, relay, me.network.Address())
	acksOfTheOffer := func() int {
		acks := 0
		conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		for {
			frameType, payload, _, _, err := readFrame(conn, true)
			if err != nil {
				return acks
			}
			if frameType != typeAck {
				continue
			}
			var a ack
			assert.NoError(t, msgpack.Unmarshal(payload, &a))
			for _, reference := range a.References {
				if reference.FrameID == eco.ID && reference.Type == typeEncryptedChunkOffer {
					acks++
				}
			}
		}
	}

	assert.NoError(t, writeFrame(conn, typeEncryptedChunkOffer, ecoFrame.Payload, ecoFrame.SignatureVersion, ecoFrame.SignatureData))
	assert.Equal(t, 1, acksOfTheOffer())
	assert.Equal(t, int64(1), countWhere(t, me, &encryptedChunkOffer{}, "id = ?", eco.ID))
	assert.True(t, me.frameIsDeliveredTo(eco.ID, typeEncryptedChunkOffer, relay.deviceID), "the device that sent the offer was not recorded as holding it")

	// The same offer again is acked again, once
	assert.NoError(t, writeFrame(conn, typeEncryptedChunkOffer, ecoFrame.Payload, ecoFrame.SignatureVersion, ecoFrame.SignatureData))
	assert.Equal(t, 1, acksOfTheOffer(), "an offer we already hold was acked more than once")
}

// An encrypted device fetches the chunks a peer asked it to store one at a time: a storage request starts it, and
// each chunk that arrives is what has it ask for the next.
func TestAHostFetchesAPeersChunksOneAfterAnother(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	_, bob := connectUsers(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	var owners ownerMailbox
	assert.NoError(t, host.database.First(&owners).Error)

	// A contact's device leaves three chunks for Bob
	source := newTestnet()
	conn := dialTestPeer(t, source, host.network.Address())
	chunks := map[string][]byte{}
	for _, data := range [][]byte{[]byte("the first chunk"), []byte("the second chunk"), []byte("the third chunk")} {
		hash := hashString(protocolSuite.Hash.Sum(data))
		chunks[hash] = data
		payload, err := msgpack.Marshal(encryptedChunkStorageRequest{Hash: hash, Labels: [][]byte{owners.Label}})
		assert.NoError(t, err)
		assert.NoError(t, writeFrame(conn, typeEncryptedChunkStorageRequest, payload, 0, nil))
	}
	nextChunkAskedFor := func() []byte {
		var asked chunkRequest
		assert.NoError(t, msgpack.Unmarshal(readUntil(t, conn, typeChunkRequest), &asked))
		data, waiting := chunks[asked.Hash]
		assert.True(t, waiting, "asked for a chunk that is not waiting to be fetched")
		delete(chunks, asked.Hash)
		return data
	}

	// With all three requests in, the device has asked for one chunk and asks for no other while it is on its way
	first := nextChunkAskedFor()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && countWhere(t, host, &encryptedChunkStorageRequest{}, "source = ?", source.deviceID) < 3 {
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, int64(3), countWhere(t, host, &encryptedChunkStorageRequest{}, "source = ?", source.deviceID))
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for {
		frameType, _, _, _, err := readFrame(conn, true)
		if err != nil {
			break
		}
		assert.NotEqual(t, typeChunkRequest, frameType, "a second chunk was asked for before the first arrived")
	}

	assert.NoError(t, writeFrame(conn, typeChunk, first, 0, nil))
	assert.NoError(t, writeFrame(conn, typeChunk, nextChunkAskedFor(), 0, nil))
	assert.NoError(t, writeFrame(conn, typeChunk, nextChunkAskedFor(), 0, nil))

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && countWhere(t, host, &encryptedChunkStorageRequest{}, "downloaded = ?", true) < 3 {
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, int64(3), countWhere(t, host, &encryptedChunkStorageRequest{}, "downloaded = ?", true))
}

// A handler does not wait on the peer it is answering.  A peer that has stopped reading has a full queue, a send to
// it waits for as long as the queue stays full, and a handler that waited with it would hold its slot, and with
// enough of them everyone else's, for the whole of that time.
func TestHandlersDoNotWaitOnAPeerThatHasStoppedReading(t *testing.T) {
	t.Parallel()
	_, bob := connectUsers(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)

	// stoppedReading gives an engine a connected peer whose queue is full and that nothing is writing to
	stoppedReading := func(b *Bounce) ID {
		peer := newTestnet().deviceID
		ours, _ := net.Pipe()
		rd := b.getRemoteDevice(peer)
		rd.Lock()
		rd.Sockets = []*socket{{Underlying: wire.NewStubTunnel(ours, b.localDeviceID, peer), Alive: true, LastRead: time.Now(), Closer: make(chan struct{})}}
		rd.Unlock()
		for len(rd.Messages) < cap(rd.Messages) {
			rd.Messages <- &keepAlive{}
		}
		t.Cleanup(func() { drain(rd.Messages) })
		return peer
	}
	hostPeer := stoppedReading(host)
	bobPeer := stoppedReading(bob)

	clear, err := msgpack.Marshal(encryptedClearBefore{ID: NewID(), Timestamp: time.Now().Unix() + 10, Labels: [][]byte{randomTestBytes(mailboxLabelSize)}})
	assert.NoError(t, err)
	// In this order: the mailbox request is what gives the device something to answer the request after it with
	handlers := []struct {
		of     string
		handle func()
	}{
		{"a clear before", func() {
			host.handleEncryptedClearBefore(hostPeer, clear, nil, false)
		}},
		{"a mailbox request", func() {
			host.handleMailboxRequest(hostPeer, marshalPayload((&mailboxRequest{Labels: [][]byte{randomTestBytes(mailboxLabelSize)}})), nil, false)
		}},
		{"a request for a storage reference offer", func() {
			host.handleRequestECRO(hostPeer, nil, nil, false)
		}},
		{"a request for the management key hash", func() {
			host.handleGetManagementKeyHash(hostPeer, nil, nil, false)
		}},
		{"a reference offer challenge", func() {
			bob.handleEncryptedReferenceOfferChallenge(bobPeer, marshalPayload((&encryptedReferenceOfferChallenge{Challenge: randomTestBytes(32)})), nil, false)
		}},
		{"an encrypted catch up", func() {
			bob.handleEncryptedCatchUp(bobPeer, marshalPayload((&encryptedCatchUp{})), nil, false)
		}},
		{"an encrypted chunk offer for a chunk we do not know", func() {
			_, unknownFrame := encryptedChunkOfferFrom(t, bob, bob, "4444444444444444444444444444444444444444444444444444444444444444")
			deliverFrame(bob, bobPeer, unknownFrame, false)
		}},
	}
	for _, handler := range handlers {
		returned := make(chan struct{})
		go func() {
			handler.handle()
			close(returned)
		}()
		select {
		case <-returned:
		case <-time.After(2 * time.Second):
			t.Errorf("the handler for %s waited on a peer that is not reading", handler.of)
		}
	}
}

// An encrypted device is renamed by an update that carries its ID and its new name with a colon between them.
// The ID ends at the first colon, so the name is free to have colons of its own.
func TestAnEncryptedDeviceIsGivenANameWithAColonInIt(t *testing.T) {
	t.Parallel()
	_, bob := connectUsers(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)

	var ed encryptedDevice
	assert.NoError(t, bob.database.Where("id = ? AND user_id = ?", host.localDeviceID, bob.currentUserID()).First(&ed).Error)
	assert.NoError(t, bob.renameDevice(ed.ID, "attic: the old laptop"))

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		assert.NoError(t, bob.database.Where("id = ? AND user_id = ?", host.localDeviceID, bob.currentUserID()).First(&ed).Error)
		if ed.Name == "attic: the old laptop" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.Equal(t, "attic: the old laptop", ed.Name)
}

// A file sent to someone who is offline reaches them through their encrypted device.  The device fetches the file's
// chunks from the sender while the sender is there, and hands them on when the recipient returns, by which time the
// sender may be gone.
func TestAFileReachesAnOfflineUserThroughTheirEncryptedDevice(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	alice, bob := connectUsers(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), host.localDeviceID)
	connectTo(t, alice, host.localDeviceID)

	// Bob goes offline, and Alice sends him a file
	disconnectFrom(t, bob, alice)
	disconnectFrom(t, bob, host)
	data := []byte("what the attachment holds " + NewID().String())
	assert.NoError(t, alice.sendDirectMessage(bob.currentUserID(), "with a file", []OutgoingAttachment{{
		Name:   "notes.txt",
		Size:   int64(len(data)),
		Reader: io.NopCloser(bytes.NewReader(data)),
	}}, NilID))
	var dm directMessage
	assert.NoError(t, alice.database.Preload("FileAttachments").First(&dm, "text = ?", "with a file").Error)
	assert.Equal(t, 1, len(dm.FileAttachments))
	fileID := dm.FileAttachments[0].FileID

	// Bob's encrypted device stores the DM, the file metadata, and the file's one chunk from Alice
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var delivered int64
		alice.database.Model(&deliveryRecord{}).
			Where("destination = ? AND ((frame_id = ? AND frame_type = ?) OR (frame_id = ? AND frame_type = ?))",
				host.localDeviceID, fileID, typeFile, dm.ID, typeDirectMessage).
			Count(&delivered)
		if delivered == 2 && countWhere(t, host, &encryptedChunkStorageRequest{}, "downloaded = ?", true) >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.True(t, countWhere(t, host, &encryptedChunkStorageRequest{}, "downloaded = ?", true) >= 1)

	// Alice goes genuinely offline so Bob's post-catch-up peer audit cannot re-dial her, and Bob comes back to his
	// encrypted device alone
	alice.network.(*testnet).setOffline(true)
	t.Cleanup(func() { alice.network.(*testnet).setOffline(false) })
	alice.networkOffline()
	disconnectFrom(t, alice, host)
	disconnectFrom(t, bob, alice)
	connectTo(t, bob, host.localDeviceID)

	// The device tells Bob which chunks it holds as soon as he connects, before the catch up that brings him the
	// file they belong to, and tells him again after it.  Chunks are asked for on a ticker, which this does not
	// wait for.
	var f file
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if bob.database.First(&f, "id = ?", fileID).Error == nil && f.Downloaded {
			break
		}
		bob.makeAnyChunkRequests()
		time.Sleep(25 * time.Millisecond)
	}
	assert.True(t, f.Downloaded, "the file never arrived from the encrypted device")
	received, err := bob.GetFileData(fileID)
	assert.NoError(t, err)
	assert.Equal(t, data, received)
	assert.Equal(t, 0, bob.getRemoteDevice(alice.localDeviceID).ConnectedSockets(), "the file has to have come from the encrypted device")
}

// A live encryptedReceive may carry only syncable frames allowed in catch ups.  A contact who shares a mailbox with us
// must not be able to seal a control frame (such as an unmanageable-device response or a forged ack) into our host and
// have our device execute it as if it came from our host.
func TestAnEncryptedReceiveRejectsNonSyncableControlFrames(t *testing.T) {
	t.Parallel()
	alice, bob := connectUsers(t)
	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, host, key)
	waitForOwnerMailboxes(t, host)

	// Prepare a fake management action response (Authorized=false) and seal it inside the (Alice, Bob) DM mailbox
	dk, ok := alice.currentDMKey(bob.currentUserID())
	assert.True(t, ok)
	secret := dk.Key
	forgedControl := &encryptedDeviceManagementActionResponse{
		ID:         NewID(),
		Type:       actionTypeChangeManagementKey,
		Authorized: false,
		Applied:    false,
	}
	sealedPayload, err := msgpack.Marshal(sealedFrame{
		Type:    typeEncryptedDeviceManagementActionResponse,
		ID:      forgedControl.ID,
		Payload: marshalPayload(forgedControl),
	})
	assert.NoError(t, err)

	hostID := NewID()
	dek := make([]byte, protocolSuite.Symmetric.KeySize())
	_, err = rand.Read(dek)
	assert.NoError(t, err)
	ciphertext, err := protocolSuite.Symmetric.Seal(dek, sealedPayload, sealedFrameAdditionalData(hostID))
	assert.NoError(t, err)

	label := mailboxLabel(secret)
	wrappedDEK, err := protocolSuite.Symmetric.Seal(mailboxWrapKey(secret, hostID), dek, mailboxEntryAdditionalData(label))
	assert.NoError(t, err)
	er := encryptedReceive{
		ID:         hostID,
		Payload:    ciphertext,
		Label:      label,
		WrappedDEK: wrappedDEK,
	}

	bob.handleEncryptedReceive(host.localDeviceID, marshalPayload(er), nil, false)
	assert.False(t, bob.frameIsDeliveredTo(hostID, typeEncryptedFrame, host.localDeviceID), "control frame in encryptedReceive must be rejected and not acked")

	// Also verify a forged ack cannot mark an undelivered DM as delivered to the host
	dm := signedDM(bob, alice.currentUserID(), "not delivered")
	dmSig, _ := testCachedSig(dm.ID)
	testSaveSignedFrame(t, bob, dm, dmSig)
	forgedAckPayload, err := msgpack.Marshal(&ack{References: []frameReference{{FrameID: dm.ID, Type: typeDirectMessage}}})
	assert.NoError(t, err)
	sealedAck, err := msgpack.Marshal(sealedFrame{Type: typeAck, ID: NewID(), Payload: forgedAckPayload})
	assert.NoError(t, err)
	ackHostID := NewID()
	ackPayloadCT, err := protocolSuite.Symmetric.Seal(dek, sealedAck, sealedFrameAdditionalData(ackHostID))
	assert.NoError(t, err)
	ackWrappedDEK, err := protocolSuite.Symmetric.Seal(mailboxWrapKey(secret, ackHostID), dek, mailboxEntryAdditionalData(label))
	assert.NoError(t, err)
	erAck := encryptedReceive{
		ID:         ackHostID,
		Payload:    ackPayloadCT,
		Label:      label,
		WrappedDEK: ackWrappedDEK,
	}
	bob.handleEncryptedReceive(host.localDeviceID, marshalPayload(erAck), nil, false)
	assert.False(t, bob.frameIsDeliveredTo(dm.ID, typeDirectMessage, host.localDeviceID), "forged ack inside encryptedReceive must never be executed")
}

// A compromised encrypted device must not be able to probe which inner frames we hold by placing non-copy frame
// references in a referenceOffer.
func TestAnEncryptedDeviceCannotProbeInnerFramesViaReferenceOffer(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)
	host := fakeEncryptedDeviceOf(t, me, me.currentUserID())
	conn := dialTestPeer(t, host, me.network.Address())

	dm := signedDM(me, alice.currentUserID(), "secret dm")
	dmSig, _ := testCachedSig(dm.ID)
	testSaveSignedFrame(t, me, dm, dmSig)

	// Malicious host offers the real DM ID/type directly in a referenceOffer
	offer := &referenceOffer{
		ID:         NewID(),
		References: []frameReference{{FrameID: dm.ID, Type: typeDirectMessage}},
	}
	assert.NoError(t, writeFrame(conn, typeReferenceOffer, marshalPayload(offer), 0, nil))

	conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	for {
		frameType, payload, _, _, err := readFrame(conn, true)
		if err != nil {
			break
		}
		if frameType == typeAck {
			var a ack
			assert.NoError(t, msgpack.Unmarshal(payload, &a))
			for _, ref := range a.References {
				assert.NotEqual(t, dm.ID, ref.FrameID, "encrypted device must never receive an ack for a probed inner frame ID")
				assert.NotEqual(t, typeDirectMessage, ref.Type, "encrypted device must never receive an ack naming an inner frame type")
			}
		}
	}
}

// Admission runs before duplicate checks so strangers cannot probe copy IDs or tags.  And an owner copy with a
// matching tag replaces an untrusted (or narrower) copy so a contact cannot poison or narrow the owner's copy.
func TestAnOwnerCopyReplacesAnUntrustedCopyWithTheSameTagAndStrangersCannotProbe(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	assert.NoError(t, me.createGroup(NewGroup{Name: "Tag Group"}))
	var g group
	assert.NoError(t, me.database.First(&g, "name = ?", "Tag Group").Error)
	waitForGroupKeys(t, me, g.ID, 1)

	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	carolUser := mustCurrentUser(carol)
	carol.attachUserUpdates(&carolUser)
	carol.attachUserDeviceListeners(&carolUser)
	var carolCopy user
	cb, _ := msgpack.Marshal(carolUser)
	assert.NoError(t, msgpack.Unmarshal(cb, &carolCopy))
	seedCarriedUser(t, me, carolCopy)
	me.applyCarriedUserUpdates(NilID, carolCopy)

	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, me, host, key)
	waitForOwnerMailboxes(t, host)

	// Disconnect Me so UpdateProfileName does not live-broadcast to host before we stage the contact-first race
	// (host still remembers Me as owner until housekeeping runs).
	disconnectFrom(t, me, host)
	assert.NoError(t, me.updateProfileName("Upgraded Name"))
	var profileUpdate updateUser
	assert.NoError(t, me.database.Where("target = ? AND type = ?", me.currentUserID(), updateUserTypeUpdateName).First(&profileUpdate).Error)
	ownerCopy := sealForHost(t, me, &profileUpdate, host)
	assert.Equal(t, 2, len(ownerCopy.Mailboxes))

	untrustedCopy := &encryptedFrame{
		ID:        NewID(),
		Payload:   []byte("corrupted untrusted payload"),
		Slot:      randomSlot(),
		Mailboxes: []mailboxEntry{ownerCopy.Mailboxes[0]},
	}
	untrustedPayload, _ := msgpack.Marshal(untrustedCopy)
	contact := newTestnet().deviceID
	host.handleEncryptedFrame(contact, untrustedPayload, nil, false)
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ?", untrustedCopy.ID))
	untrustedBytes, untrustedCount := host.untrustedEncryptedFrameStorage()
	assert.Equal(t, int64(1), untrustedCount)
	assert.Equal(t, int64(len(untrustedCopy.Payload)), untrustedBytes)

	// A stranger who does not know any owner label probes with the exact existing copy ID and tag, and gets no ack
	stranger := newTestnet()
	conn := dialTestPeer(t, stranger, host.network.Address())
	probe := &encryptedFrame{
		ID:      untrustedCopy.ID,
		Payload: []byte("probe"),
		Slot:    randomSlot(),
		Mailboxes: []mailboxEntry{{
			Label:      make([]byte, mailboxLabelSize),
			Tag:        untrustedCopy.Mailboxes[0].Tag,
			WrappedDEK: []byte("dek"),
		}},
	}
	probePayload, _ := msgpack.Marshal(probe)
	assert.NoError(t, writeFrame(conn, typeEncryptedFrame, probePayload, 0, nil))
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for {
		frameType, payload, _, _, err := readFrame(conn, true)
		if err != nil {
			break
		}
		if frameType == typeAck {
			var a ack
			assert.NoError(t, msgpack.Unmarshal(payload, &a))
			for _, ref := range a.References {
				assert.NotEqual(t, probe.ID, ref.FrameID, "stranger must not get an existence-oracle ack")
			}
		}
	}

	// Now Me (the owner) sends the real, full-mailbox copy: it replaces the untrusted copy and frees untrusted quota
	ownerPayload, _ := msgpack.Marshal(ownerCopy)
	host.handleEncryptedFrame(me.localDeviceID, ownerPayload, nil, false)
	assert.Equal(t, int64(0), countWhere(t, host, &encryptedFrame{}, "id = ?", untrustedCopy.ID))
	assert.Equal(t, int64(1), countWhere(t, host, &encryptedFrame{}, "id = ? AND from_owner = ?", ownerCopy.ID, true))
	assert.Equal(t, int64(2), countWhere(t, host, &mailboxEntry{}, "encrypted_frame_id = ?", ownerCopy.ID))
	untrustedBytes, untrustedCount = host.untrustedEncryptedFrameStorage()
	assert.Equal(t, int64(0), untrustedCount)
	assert.Equal(t, int64(0), untrustedBytes)
}

// A host serves an encryptedChunkOffer only to peers that asked for one of the chunk's mailboxes, and deleting the
// last storage request for a hash removes the chunk's offer and its delivery records along with the blob.
func TestAHostRequiresMailboxAccessForChunkOffersAndRemovesOffersWithTheLastRequest(t *testing.T) {
	t.Parallel()
	host, _ := newEncryptedDevice(t)
	label := mailboxLabel([]byte("secret-for-chunk-auth"))
	hash := hashString(protocolSuite.Hash.Sum([]byte("chunk-auth-payload")))
	assert.NoError(t, os.WriteFile(host.platform.ConfigDirectory+"/blobs/"+hash, []byte("chunk-auth-payload"), 0600))

	sr := encryptedChunkStorageRequest{
		ID:             NewID(),
		Hash:           hash,
		Source:         NewID(),
		Downloaded:     true,
		FullPath:       host.platform.ConfigDirectory + "/blobs/" + hash,
		OwnerRequested: true,
		RecipientUsers: []encryptedChunkRecipient{{ID: NewID(), Hash: hash, Label: label}},
	}
	assert.NoError(t, host.database.Create(&sr).Error)
	eco := encryptedChunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
		Signer: host.localDeviceID}, Hash: hash,
		Location: host.localDeviceID,
	}
	testSaveSignedFrame(t, host, &eco, testSignStruct(host, typeEncryptedChunkOffer, &eco))
	host.markFrameDelivered(eco.ID, typeEncryptedChunkOffer, NewID())

	// Unauthorized peer (did not present label) asks for eco.ID directly -> must not receive it
	unauthorized := newTestnet()
	conn := dialTestPeer(t, unauthorized, host.network.Address())
	req := encryptedStorageReferenceRequest{ECORequests: []ID{eco.ID}}
	assert.NoError(t, writeFrame(conn, typeEncryptedStorageReferenceRequest, marshalPayload(req), 0, nil))
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for {
		frameType, _, _, _, err := readFrame(conn, true)
		if err != nil {
			break
		}
		assert.NotEqual(t, typeEncryptedChunkOffer, frameType, "unauthorized peer must not receive encryptedChunkOffer")
	}

	// Deleting the last storage request removes the blob, the offer, and its delivery records
	assert.NoError(t, deleteEach[encryptedChunkStorageRequest](host.database, "id = ?", sr.ID))
	_, statErr := os.Stat(sr.FullPath)
	assert.True(t, os.IsNotExist(statErr))
	assert.Equal(t, int64(0), countWhere(t, host, &encryptedChunkOffer{}, "id = ?", eco.ID))
	assert.Equal(t, int64(0), countWhere(t, host, &deliveryRecord{}, "frame_id = ? AND frame_type = ?", eco.ID, typeEncryptedChunkOffer))
}

// Rotating a host's management key must revoke owner privileges from any connected device that only holds the old key,
// while allowing a device holding the new key to re-prove ownership.
func TestReKeyingAHostRevokesOwnerPrivilegesOfConnectedDevicesHoldingTheOldKey(t *testing.T) {
	t.Parallel()
	host, setup := newEncryptedDevice(t)
	legit := newBounceUser("Alice")
	t.Cleanup(legit.Shutdown)
	claimEncryptedDevice(t, legit, host, setup)
	assert.True(t, host.peerIsOwner(legit.localDeviceID))

	// Simulate a second connected device (e.g. a stolen phone) that previously proved ownership with Alice's old key
	oldUser := mustCurrentUser(legit)
	revokedPeer := newTestnet()
	_ = dialTestPeer(t, revokedPeer, host.network.Address())
	host.encryptedHost.peerUserKeyMutex.Lock()
	host.encryptedHost.peerUserKeys[revokedPeer.deviceID] = verifiedUserKey{
		generation: oldUser.SigningGeneration,
		publicKey:  oldUser.PublicSigningKey,
	}
	host.encryptedHost.peerUserKeyMutex.Unlock()
	assert.True(t, host.peerIsOwner(revokedPeer.deviceID))

	// Legit rolls keys, which sends actionTypeChangeManagementKey to host
	waitForTheNextSecond(t, legit, host)
	assert.NoError(t, legit.rollKeys())

	// Wait until host switches authorized_users to the new key and legit re-proves ownership with it
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var au authorizedUser
		if host.database.First(&au).Error == nil && !bytes.Equal(au.SigningKey, oldUser.PublicSigningKey) && host.peerIsOwner(legit.localDeviceID) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	var au authorizedUser
	assert.NoError(t, host.database.First(&au).Error)
	assert.NotEqual(t, oldUser.PublicSigningKey, au.SigningKey)
	assert.True(t, host.peerIsOwner(legit.localDeviceID), "legitimate device with new key must re-prove ownership")
	assert.False(t, host.peerIsOwner(revokedPeer.deviceID), "connected device holding only the old key must lose owner privileges immediately")
}

// Adding an encrypted device to a user's profile requires a mutual signature: the user signs the updateUser and the
// encrypted device signs a binding over its own device ID and the user's ID.  Another user cannot squat on someone
// else's encrypted device ID with an unsigned update, a replayed signature, or a forged signature.
func TestAddEncryptedDeviceRequiresValidHostBindingSignature(t *testing.T) {
	t.Parallel()
	bob := newBounceUser("Bob")
	alice := newBounceUser("Alice")
	mallory := newBounceUser("Mallory")
	t.Cleanup(bob.Shutdown)
	t.Cleanup(alice.Shutdown)
	t.Cleanup(mallory.Shutdown)
	introduce(t, bob, alice)
	introduce(t, bob, mallory)

	// Disconnect Alice from Bob so Mallory can race to claim Alice's host on Bob before Alice's legitimate update lands
	disconnectFrom(t, alice, bob)

	host, setup := newEncryptedDevice(t)
	claimEncryptedDevice(t, alice, host, setup)
	hostID := host.localDeviceID

	var alicesUpdate updateUser
	assert.NoError(t, alice.database.Where("target = ? AND type = ?", alice.currentUserID(), updateUserTypeAddEncryptedDevice).First(&alicesUpdate).Error)
	alicesBinding, parsedHostID, err := parseAddEncryptedDevicePayload(alicesUpdate.Data)
	assert.NoError(t, err)
	assert.Equal(t, hostID, parsedHostID)

	signUpdateFor := func(author *Bounce, data []byte) ([]byte, *signature) {
		uu := updateUser{SignedContentFrame: wire.SignedContentFrame{Signer: author.localDeviceID,
			Nonce: newNonce()}, Target: author.currentUserID(),
			Timestamp: time.Now().Unix(),
			Type:      updateUserTypeAddEncryptedDevice,
			Data:      data,
		}
		uu.ID = uu.generateID()
		sig := testSignStruct(author, typeUpdateUser, &uu)
		return sig.Payload, sig
	}

	replayedPayload, _ := msgpack.Marshal(addEncryptedDevicePayload{
		SignatureGeneration: alicesBinding.SignatureGeneration,
		PublicSigningKey:    alicesBinding.PublicSigningKey,
		CarriedAddListeners: alicesBinding.CarriedAddListeners,
		Signature:           alicesBinding.Signature,
	})
	forgedPayload, _ := msgpack.Marshal(addEncryptedDevicePayload{
		SignatureGeneration: alicesBinding.SignatureGeneration,
		PublicSigningKey:    alicesBinding.PublicSigningKey,
		CarriedAddListeners: alicesBinding.CarriedAddListeners,
		Signature:           mallory.signAsLocalDevice(encryptedDeviceBindingHash(hostID, mallory.currentUserID()), encryptedDeviceBindContext),
	})

	// Mallory attempts to claim Alice's host on Bob using raw ID bytes, Alice's replayed signature, or Mallory's own signature
	for _, attempt := range [][]byte{
		hostID[:],
		replayedPayload,
		forgedPayload,
	} {
		p, s := signUpdateFor(mallory, attempt)
		br, _ := deliverSigned(bob, mallory.localDeviceID, p, s, false)
		assert.True(t, br == nil, "forged or replayed addEncryptedDevice update must be rejected")
	}

	squatted := bob.isEncryptedDevice(hostID)
	assert.False(t, squatted, "Mallory must not be able to squat on Alice's encrypted device ID")

	// Alice's real update, carrying the host's signature for Alice's user ID, is accepted by Bob
	br, _ := deliverStored(bob, alice.localDeviceID, alice, &alicesUpdate, false)
	assert.True(t, br != nil)
	bob.contacts.encryptedDeviceCacheMutex.Lock()
	owner, ok := bob.contacts.encryptedDeviceCache[hostID]
	bob.contacts.encryptedDeviceCacheMutex.Unlock()
	assert.True(t, ok)
	assert.Equal(t, alice.currentUserID(), owner)
}

// Plaintext devices must never send a referenceOffer (which contains real frame IDs and types) to an encrypted
// device; instead they push sealed catchUp batches directly, and ignore any referenceRequest from a host.
func TestNoReferenceOfferIsSentToAnEncryptedDevice(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)
	me, alice, _, _ := createUsersAndGroups(t)
	dm := signedDM(me, alice.currentUserID(), "must never leak id or type")
	dmSig, _ := testCachedSig(dm.ID)
	testSaveSignedFrame(t, me, dm, dmSig)

	host := fakeEncryptedDeviceOf(t, me, me.currentUserID())
	conn := dialTestPeer(t, host, me.network.Address())

	// On connect, Me sends a mailboxRequest first and waits for the host's offer before uploading.
	// Answer with an empty offer (as a real host with nothing queued does) and verify Me uploads a sealed catchUp
	// without ever sending a plaintext referenceOffer.
	sawMailboxReq := false
	sawCatchUp := false
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		frameType, payload, _, _, err := readFrame(conn, true)
		if err != nil {
			break
		}
		assert.NotEqual(t, typeReferenceOffer, frameType, "encrypted device must never receive a plaintext referenceOffer")
		if frameType == typeMailboxRequest && !sawMailboxReq {
			sawMailboxReq = true
			emptyOffer := &referenceOffer{ID: NewID(), References: []frameReference{}}
			assert.NoError(t, writeFrame(conn, typeReferenceOffer, marshalPayload(emptyOffer), 0, nil))
			continue
		}
		if frameType == typeCatchUp {
			assert.True(t, sawMailboxReq, "upload catch-up must wait until after mailboxRequest + host offer")
			var cu catchUp
			assert.NoError(t, msgpack.Unmarshal(payload, &cu))
			assert.True(t, len(cu.Frames) > 0)
			ackRefs := make([]frameReference, 0, len(cu.Frames))
			for _, fr := range cu.Frames {
				assert.Equal(t, typeEncryptedFrame, fr.Type, "upload catch-up to host must only carry sealed encryptedFrames")
				assert.NotEqual(t, dm.ID, fr.ID, "upload catch-up must use random host copy IDs, not real frame IDs")
				ackRefs = append(ackRefs, frameReference{FrameID: fr.ID, Type: typeEncryptedFrame})
			}
			// Ack the upload batch so sendEncryptedUploadCatchUp finishes cleanly before testing forged referenceRequest
			a := &ack{References: ackRefs}
			assert.NoError(t, writeFrame(conn, typeAck, marshalPayload(a), 0, nil))
			sawCatchUp = true
			break
		}
	}
	assert.True(t, sawMailboxReq, "expected mailboxRequest on connect")
	assert.True(t, sawCatchUp, "expected sealed upload catch-up to be pushed after host offer")

	// A compromised host sending a referenceRequest with a real frame ID must be ignored
	req := &referenceRequest{References: []frameReference{{FrameID: dm.ID, Type: typeDirectMessage}}}
	assert.NoError(t, writeFrame(conn, typeReferenceRequest, marshalPayload(req), 0, nil))
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for {
		frameType, _, _, _, err := readFrame(conn, true)
		if err != nil {
			break
		}
		assert.NotEqual(t, typeCatchUp, frameType, "plaintext device must ignore referenceRequest from an encrypted device")
	}
}

// handleEncryptedChunkOffer rejects offers whose signer does not match Location; sendEncryptedStorageReferenceOffer
// batches large label sets across mailboxLabelQueryBatch; and handleEncryptedChunk reuses an existing offer ID for a
// chunk already stored on the host.
func TestEncryptedChunkOfferLocationBindingBatchingAndReuse(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	_, encryptedHash := fileWithAnUnofferedChunk(t, me, alice, groupID)

	// 1. A forged encryptedChunkOffer signed by Alice but claiming another device as Location must be rejected
	forged := &encryptedChunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
		Signer: alice.localDeviceID}, Hash: encryptedHash,
		Location:  fakeEncryptedDeviceOf(t, me, alice.currentUserID()).deviceID,
		Timestamp: time.Now().Unix(),
	}
	forgedSig := testSignStruct(alice, typeEncryptedChunkOffer, forged)
	handled, _ := deliverSigned(me, alice.localDeviceID, forgedSig.Payload, forgedSig, false)
	assert.True(t, handled == nil, "encrypted chunk offer not signed by its Location must be rejected")
	assert.Equal(t, int64(0), countWhere(t, me, &encryptedChunkOffer{}, "id = ?", forged.ID))

	// 2. sendEncryptedStorageReferenceOffer batches > mailboxLabelQueryBatch labels and deduplicates ECOs
	host, _ := newEncryptedDevice(t)
	totalLabels := mailboxLabelQueryBatch*2 + 25
	labels := make([][]byte, totalLabels)
	for i := range labels {
		labels[i] = randomTestBytes(mailboxLabelSize)
	}
	chunkData := []byte("encrypted chunk payload for reuse and batching")
	chunkHash := hashString(protocolSuite.Hash.Sum(chunkData))
	peerA := newTestnet().deviceID
	peerB := newTestnet().deviceID
	assert.NoError(t, host.database.Create(&encryptedChunkStorageRequest{
		ID:       NewID(),
		Hash:     chunkHash,
		Source:   peerA,
		FullPath: host.platform.ConfigDirectory + "/blobs/" + chunkHash,
		RecipientUsers: []encryptedChunkRecipient{
			{ID: NewID(), Hash: chunkHash, Label: labels[0]},
			{ID: NewID(), Hash: chunkHash, Label: labels[totalLabels-1]},
		},
	}).Error)
	host.handleEncryptedChunk(peerA, chunkData, nil, false)

	var firstECO encryptedChunkOffer
	assert.NoError(t, host.database.Where("hash = ? AND location = ?", chunkHash, host.localDeviceID).Take(&firstECO).Error)

	// 3. Second upload of the same chunk hash from peerB reuses the persisted ECO (no orphan ECO ID)
	assert.NoError(t, host.database.Create(&encryptedChunkStorageRequest{
		ID:       NewID(),
		Hash:     chunkHash,
		Source:   peerB,
		FullPath: host.platform.ConfigDirectory + "/blobs/" + chunkHash,
		RecipientUsers: []encryptedChunkRecipient{
			{ID: NewID(), Hash: chunkHash, Label: labels[totalLabels-1]},
		},
	}).Error)
	host.handleEncryptedChunk(peerB, chunkData, nil, false)
	var afterECO encryptedChunkOffer
	assert.NoError(t, host.database.Where("hash = ? AND location = ?", chunkHash, host.localDeviceID).Take(&afterECO).Error)
	assert.Equal(t, firstECO.ID, afterECO.ID)

	// Reader requesting all labels across 3 batches gets the ECO exactly once
	reader := newTestnet().deviceID
	req, _ := msgpack.Marshal(mailboxRequest{Labels: labels})
	host.handleMailboxRequest(reader, req, nil, false)
	esro := host.sendEncryptedStorageReferenceOffer(reader)
	assert.Equal(t, []ID{firstECO.ID}, esro.ECOs)
}

func TestEncryptedDevicesAreDialedAlongsideOnlineRegularDevices(t *testing.T) {
	t.Parallel()
	quickReferenceRetries(t)

	// 1. Contact peering: Alice already has an active connection to Bob's regular device, yet auditing
	// still dials Bob's encrypted device to fill the user pool.
	alice, bob := connectUsers(t)
	bobHost, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, bob, bobHost, key)
	waitForUserToKnowEncryptedDevice(t, alice, bob.currentUserID(), bobHost.localDeviceID)

	// Make sure Bob's regular device is connected and in Alice's user pool before dialing
	assert.True(t, alice.getRemoteDevice(bob.localDeviceID).ConnectedSockets() > 0)
	alice.connectToUsers(connectionsPerThread)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if alice.getRemoteDevice(bobHost.localDeviceID).ConnectedSockets() > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.True(t, alice.getRemoteDevice(bobHost.localDeviceID).ConnectedSockets() > 0,
		"encrypted device of a contact must be dialed alongside their online regular device")

	// 2. Group peering: Me already has active connections to Alice and Bob's regular devices, yet group
	// peering still dials a member's encrypted device and associates it with the group pool.
	me, memberA, memberB, groupID := createUsersAndGroups(t)
	memberBHost, key2 := newEncryptedDevice(t)
	claimEncryptedDevice(t, memberB, memberBHost, key2)
	waitForUserToKnowEncryptedDevice(t, me, memberB.currentUserID(), memberBHost.localDeviceID)

	// Ensure Me has active connections to both regular co-members before auditing group peers
	connectTo(t, me, memberA.localDeviceID)
	connectTo(t, me, memberB.localDeviceID)
	me.insertRemoteDeviceIntoPool(memberA.localDeviceID, poolTypeGroup, groupID)
	me.insertRemoteDeviceIntoPool(memberB.localDeviceID, poolTypeGroup, groupID)

	me.connectToGroups(connectionsPerThread)

	memberBHostRD := me.getRemoteDevice(memberBHost.localDeviceID)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if memberBHostRD.ConnectedSockets() > 0 {
			me.devicePool.PoolMutex.Lock()
			inGroup := false
			for _, rd := range me.devicePool.GroupPools[groupID] {
				if rd == memberBHostRD {
					inGroup = true
					break
				}
			}
			me.devicePool.PoolMutex.Unlock()
			if inGroup {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	assert.True(t, memberBHostRD.ConnectedSockets() > 0,
		"encrypted device of a group member must be dialed alongside online regular members")
	me.devicePool.PoolMutex.Lock()
	inGroup := false
	for _, rd := range me.devicePool.GroupPools[groupID] {
		if rd == memberBHostRD {
			inGroup = true
			break
		}
	}
	me.devicePool.PoolMutex.Unlock()
	assert.True(t, inGroup, "dialed encrypted device should be associated with the group pool")
}

// ML-DSA-87 ownership challenges and management actions use distinct signature contexts so a signature
// produced for one purpose cannot be replayed for the other, and tampered or unauthorized signatures fail.
func TestEncryptedDeviceRejectsWrongMLDSAContextOrBadSignature(t *testing.T) {
	t.Parallel()
	owner := newBounceUser("Owner")
	t.Cleanup(owner.Shutdown)
	ownerUser, ok := owner.currentUser()
	assert.True(t, ok)

	host, key := newEncryptedDevice(t)
	claimEncryptedDevice(t, owner, host, key)
	waitForOwnerMailboxes(t, host)

	peer := newTestnet().deviceID
	seedChallenge := func() ([]byte, []byte) {
		challenge := make([]byte, 32)
		_, err := rand.Read(challenge)
		assert.NoError(t, err)
		host.encryptedHost.referenceOfferChallengeMutex.Lock()
		host.encryptedHost.referenceOfferChallengeMap[peer] = challenge
		host.encryptedHost.referenceOfferChallengeTime[peer] = time.Now().Unix()
		host.encryptedHost.referenceOfferChallengeMutex.Unlock()
		return challenge, referenceOfferChallengeMessage(challenge, host.localDeviceID, peer)
	}

	// 1. Valid ML-DSA signature over the challenge message using the WRONG context (management context instead of challenge context)
	_, msg := seedChallenge()
	wrongContextSig, err := signWithSigningKey(ownerUser.SigningGeneration, ownerUser.PrivateSigningKey, msg, manageEncryptedDeviceContext)
	assert.NoError(t, err)
	respBytes, err := msgpack.Marshal(&encryptedReferenceOfferResponse{
		SigningGeneration: ownerUser.SigningGeneration,
		SigningKey:        ownerUser.PublicSigningKey,
		Signature:         wrongContextSig,
	})
	assert.NoError(t, err)
	host.handleEncryptedReferenceOfferResponse(peer, respBytes, nil, false)
	assert.False(t, host.peerIsOwner(peer), "challenge response signed with management context must be rejected")

	// 2. Signature bound to a different peer device ID must be rejected
	challenge, _ := seedChallenge()
	wrongPeerMsg := referenceOfferChallengeMessage(challenge, host.localDeviceID, newTestnet().deviceID)
	wrongPeerSig, err := signWithSigningKey(ownerUser.SigningGeneration, ownerUser.PrivateSigningKey, wrongPeerMsg, referenceOfferChallengeContext)
	assert.NoError(t, err)
	respBytes, err = msgpack.Marshal(&encryptedReferenceOfferResponse{
		SigningGeneration: ownerUser.SigningGeneration,
		SigningKey:        ownerUser.PublicSigningKey,
		Signature:         wrongPeerSig,
	})
	assert.NoError(t, err)
	host.handleEncryptedReferenceOfferResponse(peer, respBytes, nil, false)
	assert.False(t, host.peerIsOwner(peer), "challenge response bound to a different peer device ID must be rejected")

	// 3. Signature from a non-owner ML-DSA key under the right context does not grant ownership
	_, msg = seedChallenge()
	strangerGen, strangerPub, strangerPriv, err := generateSigningKey()
	assert.NoError(t, err)
	strangerSig, err := signWithSigningKey(strangerGen, strangerPriv, msg, referenceOfferChallengeContext)
	assert.NoError(t, err)
	respBytes, err = msgpack.Marshal(&encryptedReferenceOfferResponse{
		SigningGeneration: strangerGen,
		SigningKey:        strangerPub,
		Signature:         strangerSig,
	})
	assert.NoError(t, err)
	host.handleEncryptedReferenceOfferResponse(peer, respBytes, nil, false)
	assert.False(t, host.peerIsOwner(peer), "challenge response from an unauthorized signing key must not grant ownership")

	// 4. Control: valid ML-DSA signature from the owner under the challenge context succeeds
	_, msg = seedChallenge()
	validSig, err := signWithSigningKey(ownerUser.SigningGeneration, ownerUser.PrivateSigningKey, msg, referenceOfferChallengeContext)
	assert.NoError(t, err)
	respBytes, err = msgpack.Marshal(&encryptedReferenceOfferResponse{
		SigningGeneration: ownerUser.SigningGeneration,
		SigningKey:        ownerUser.PublicSigningKey,
		Signature:         validSig,
	})
	assert.NoError(t, err)
	host.handleEncryptedReferenceOfferResponse(peer, respBytes, nil, false)
	assert.True(t, host.peerIsOwner(peer), "valid ML-DSA challenge response from owner must succeed")

	// 5. Management action signed with the challenge context instead of the management context must be rejected
	keyPayload, err := msgpack.Marshal(keySet{SigningGeneration: strangerGen, PublicSigningKey: strangerPub})
	assert.NoError(t, err)
	actionBytes, err := msgpack.Marshal(encryptedDeviceManagementAction{
		ActionType: actionTypeChangeManagementKey,
		Data:       keyPayload,
	})
	assert.NoError(t, err)
	med := manageEncryptedDevice{
		ID:     NewID(),
		Action: actionBytes,
	}
	med.Signature, err = signWithSigningKey(ownerUser.SigningGeneration, ownerUser.PrivateSigningKey, med.Action, referenceOfferChallengeContext)
	assert.NoError(t, err)
	medBytes, err := msgpack.Marshal(&med)
	assert.NoError(t, err)
	host.handleManageEncryptedDevice(owner.localDeviceID, medBytes, nil, false)

	var au authorizedUser
	assert.NoError(t, host.database.First(&au).Error)
	assert.Equal(t, ownerUser.PublicSigningKey, au.SigningKey, "management action signed with challenge context must not rotate the owner signing key")
}

func TestManagementKeyOnlyRollAndOlderHostFallbackAndUpgrade(t *testing.T) {
	t.Parallel()
	owner := newBounceUser("Owner")
	t.Cleanup(owner.Shutdown)
	rec := attachTestRecorder(owner)

	host, setup := newEncryptedDevice(t)
	claimEncryptedDevice(t, owner, host, setup)
	waitForOwnerMailboxes(t, host)

	beforeUser := mustCurrentUser(owner)
	oldKeyHash := hashString(protocolSuite.Hash.Sum(beforeUser.PublicSigningKey))
	var beforeKEMUpdates int64
	assert.NoError(t, owner.database.Model(&updateUser{}).
		Where("target = ? AND type = ?", owner.currentUserID(), updateUserTypeReplaceKEMPublicKey).
		Count(&beforeKEMUpdates).Error)

	// 1. Verify highestCommonSignatureGeneration picks only mutually supported generations
	assert.Equal(t, protocolSuite.DefaultSignatureGeneration, highestCommonSignatureGeneration([]uint32{1, 2, 99}))
	assert.Equal(t, uint32(signatureGenerationMLDSA87), highestCommonSignatureGeneration([]uint32{1, 99}))
	assert.Equal(t, uint32(0), highestCommonSignatureGeneration([]uint32{99}))
	assert.Equal(t, uint32(0), highestCommonSignatureGeneration(nil))

	// 2. Disconnect while simulating a legacy host so the real host does not answer getManagementKeyHash
	// with gen-2 support behind our back, then upgrade only the management signing key (keeping KEM keys untouched).
	disconnectFrom(t, owner, host)
	assert.NoError(t, owner.database.Table("users").Where("id = ?", owner.currentUserID()).Update("signing_generation", 1).Error)
	assert.NoError(t, owner.rollManagementKeyTo(protocolSuite.DefaultSignatureGeneration))

	afterUser := mustCurrentUser(owner)
	assert.Equal(t, protocolSuite.DefaultSignatureGeneration, afterUser.SigningGeneration)
	assert.NotEqual(t, beforeUser.PublicSigningKey, afterUser.PublicSigningKey, "management signing key must rotate")
	assert.Equal(t, beforeUser.KEMGeneration, afterUser.KEMGeneration, "KEM generation must stay unchanged")
	assert.Equal(t, beforeUser.PublicKEMKey, afterUser.PublicKEMKey, "KEM public key must stay unchanged")
	assert.Equal(t, beforeUser.PrivateKEMKey, afterUser.PrivateKEMKey, "KEM private key must stay unchanged")

	var afterKEMUpdates int64
	assert.NoError(t, owner.database.Model(&updateUser{}).
		Where("target = ? AND type = ?", owner.currentUserID(), updateUserTypeReplaceKEMPublicKey).
		Count(&afterKEMUpdates).Error)
	assert.Equal(t, beforeKEMUpdates, afterKEMUpdates, "management-key-only roll must not emit ReplaceKEMPublicKey")

	// Both the old and new management signing keys must remain in history despite sharing the same PublicKEMHash
	history := owner.managementKeyHistory()
	_, hasOld := history[oldKeyHash]
	_, hasNew := history[hashString(protocolSuite.Hash.Sum(afterUser.PublicSigningKey))]
	assert.True(t, hasOld, "prior management key must remain in managementKeyHistory")
	assert.True(t, hasNew, "new management key must be present in managementKeyHistory")

	// 3. Simulate a second encrypted host still running an older release that does NOT advertise our new
	// signing generation yet: owner must NOT rotate it, must record ManagementKeyHash, must keep it manageable,
	// and must answer challenges from it using the prior management key so owner access keeps working.
	legacyHost := fakeEncryptedDeviceOf(t, owner, owner.currentUserID())
	assert.NoError(t, owner.database.Create(&encryptedDevice{
		ID:                  legacyHost.deviceID,
		UserID:              owner.currentUserID(),
		SignatureGeneration: legacyHost.sigGen,
		PublicSigningKey:    legacyHost.pubSignKey,
	}).Error)
	rec.reset()
	legacyResp, err := msgpack.Marshal(&managementKeyHashResponse{
		Hash:                          oldKeyHash,
		SigningGeneration:             beforeUser.SigningGeneration,
		SupportedSignatureGenerations: []uint32{99}, // simulates not supporting afterUser.SigningGeneration
	})
	assert.NoError(t, err)
	owner.handleManagementKeyHashResponse(legacyHost.deviceID, legacyResp, nil, false)
	owner.handleManagementKeyHashResponse(host.localDeviceID, legacyResp, nil, false)

	var ed encryptedDevice
	assert.NoError(t, owner.database.Where("id = ? AND user_id = ?", legacyHost.deviceID, owner.currentUserID()).First(&ed).Error)
	assert.Equal(t, oldKeyHash, ed.ManagementKeyHash, "owner must remember the legacy host's active management key hash")

	var au authorizedUser
	assert.NoError(t, host.database.First(&au).Error)
	assert.Equal(t, beforeUser.PublicSigningKey, au.SigningKey, "legacy host must stay on its prior management key until upgraded")

	for _, ev := range rec.snapshot() {
		_, isUnmanageable := ev.(EncryptedDeviceUnmanageable)
		assert.False(t, isUnmanageable, "a legacy host still manageable with a prior key must not emit EncryptedDeviceUnmanageable")
	}

	// Verify owner signs a reference offer challenge from the legacy host with its historical key (K1)
	// rather than the newer user key (K2), so the legacy host still accepts owner proof.
	legacyConn := dialTestPeer(t, legacyHost, owner.network.Address())
	chosenChallenge := randomTestBytes(32)
	assert.NoError(t, writeFrame(legacyConn, typeEncryptedReferenceOfferChallenge, marshalPayload((&encryptedReferenceOfferChallenge{Challenge: chosenChallenge})), 0, nil))
	erorPayload := readUntil(t, legacyConn, typeEncryptedReferenceOfferResponse)
	var eror encryptedReferenceOfferResponse
	assert.NoError(t, msgpack.Unmarshal(erorPayload, &eror))
	assert.Equal(t, beforeUser.SigningGeneration, eror.SigningGeneration)
	assert.Equal(t, beforeUser.PublicSigningKey, eror.SigningKey, "owner must answer legacy host challenge with its prior management key")
	legacyMsg := referenceOfferChallengeMessage(chosenChallenge, legacyHost.deviceID, owner.localDeviceID)
	assert.True(t, verifyWithSigningKey(eror.SigningGeneration, eror.SigningKey, legacyMsg, eror.Signature, referenceOfferChallengeContext))

	// 4. Now reconnect to the real (upgraded) host: when it answers getManagementKeyHash advertising
	// support for afterUser.SigningGeneration, owner automatically pushes the new key signed by the old key,
	// host applies it, and ManagementKeyHash clears.
	connectTo(t, owner, host.localDeviceID)
	owner.getManagementKeyHash(host.localDeviceID)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var curAU authorizedUser
		var curED encryptedDevice
		if host.database.First(&curAU).Error == nil &&
			owner.database.Where("id = ? AND user_id = ?", host.localDeviceID, owner.currentUserID()).First(&curED).Error == nil &&
			bytes.Equal(curAU.SigningKey, afterUser.PublicSigningKey) &&
			curED.ManagementKeyHash == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	assert.NoError(t, host.database.First(&au).Error)
	assert.Equal(t, afterUser.SigningGeneration, au.SigningGeneration)
	assert.Equal(t, afterUser.PublicSigningKey, au.SigningKey, "upgraded host must receive and apply the new management key")
	var hostED encryptedDevice
	assert.NoError(t, owner.database.Where("id = ? AND user_id = ?", host.localDeviceID, owner.currentUserID()).First(&hostED).Error)
	assert.Equal(t, "", hostED.ManagementKeyHash, "ManagementKeyHash must clear once the host applies the current key")
}

func TestManagementKeyHashResponseAutoUpgradesManagementKey(t *testing.T) {
	t.Parallel()
	owner := newBounceUser("Owner")
	t.Cleanup(owner.Shutdown)

	host, setup := newEncryptedDevice(t)
	claimEncryptedDevice(t, owner, host, setup)
	waitForOwnerMailboxes(t, host)

	beforeUser := mustCurrentUser(owner)
	// Simulate an older persisted SigningGeneration (1) while the host already holds our current
	// PublicSigningKey (and user_key_histories holds the key under that hash).
	// When the host answers getManagementKeyHash advertising support for gen 2, handleManagementKeyHashResponse
	// must automatically roll the management key to gen 2 and push it to the host.
	assert.NoError(t, owner.database.Table("users").Where("id = ?", owner.currentUserID()).Update("signing_generation", 1).Error)

	owner.getManagementKeyHash(host.localDeviceID)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		u, exists := owner.currentUser()
		var curAU authorizedUser
		if exists && u.SigningGeneration == protocolSuite.DefaultSignatureGeneration &&
			!bytes.Equal(u.PublicSigningKey, beforeUser.PublicSigningKey) &&
			host.database.First(&curAU).Error == nil &&
			bytes.Equal(curAU.SigningKey, u.PublicSigningKey) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	afterUser := mustCurrentUser(owner)
	assert.Equal(t, protocolSuite.DefaultSignatureGeneration, afterUser.SigningGeneration)
	assert.NotEqual(t, beforeUser.PublicSigningKey, afterUser.PublicSigningKey, "management signing key must auto-roll on matching host capability")
	assert.Equal(t, beforeUser.KEMGeneration, afterUser.KEMGeneration, "auto management key upgrade must preserve user KEM generation")
	assert.Equal(t, beforeUser.PublicKEMKey, afterUser.PublicKEMKey, "auto management key upgrade must preserve user KEM public key")

	var au authorizedUser
	assert.NoError(t, host.database.First(&au).Error)
	assert.Equal(t, afterUser.SigningGeneration, au.SigningGeneration)
	assert.Equal(t, afterUser.PublicSigningKey, au.SigningKey, "host must receive and apply the auto-upgraded management key")
}

func TestRealGen1ToGen2ManagementKeyUpgradeAcrossHosts(t *testing.T) {
	t.Parallel()
	owner := newBounceUser("Owner")
	t.Cleanup(owner.Shutdown)

	// Downgrade owner to a real Gen-1 (ML-DSA-87) management signing keypair before claiming hosts.
	gen1Algo, ok := encryption.SignatureAlgorithm(signatureGenerationMLDSA87)
	assert.True(t, ok)
	gen2Algo, ok := encryption.SignatureAlgorithm(protocolSuite.DefaultSignatureGeneration)
	assert.True(t, ok)

	gen1Pub, gen1Priv, err := generateSigningKeyForGeneration(signatureGenerationMLDSA87)
	assert.NoError(t, err)
	gen1Hash := hashString(protocolSuite.Hash.Sum(gen1Pub))
	initialUser := mustCurrentUser(owner)
	assert.NoError(t, deleteEach[updateUser](owner.database, "target = ? AND type = ?", initialUser.ID, updateUserTypeReplaceKeys))
	assert.NoError(t, owner.database.Table("users").Where("id = ?", initialUser.ID).Updates(map[string]interface{}{
		"signing_generation":  uint32(signatureGenerationMLDSA87),
		"public_signing_key":  gen1Pub,
		"private_signing_key": gen1Priv,
	}).Error)
	owner.storeUserKeyHistory(keySet{
		SigningGeneration: signatureGenerationMLDSA87,
		PublicSigningKey:  gen1Pub,
		PrivateSigningKey: gen1Priv,
		KEMGeneration:     initialUser.KEMGeneration,
		PublicKEMKey:      initialUser.PublicKEMKey,
		PrivateKEMKey:     initialUser.PrivateKEMKey,
	})

	// Claim a real upgraded host: owner pairs with its real Gen-1 ML-DSA-87 management key; on
	// getManagementKeyHash (where the host advertises [1, 2]) owner automatically rolls to a real
	// Gen-2 ML-DSA-87-MAYO-5 key and pushes actionTypeChangeManagementKey signed by the old Gen-1 key.
	upgradedHost, setup := newEncryptedDevice(t)
	claimEncryptedDevice(t, owner, upgradedHost, setup)
	waitForOwnerMailboxes(t, upgradedHost)
	owner.getManagementKeyHash(upgradedHost.localDeviceID)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		u, exists := owner.currentUser()
		var curAU authorizedUser
		if exists && u.SigningGeneration == protocolSuite.DefaultSignatureGeneration &&
			len(u.PublicSigningKey) == gen2Algo.PublicKeySize() &&
			upgradedHost.database.First(&curAU).Error == nil &&
			curAU.SigningGeneration == protocolSuite.DefaultSignatureGeneration &&
			bytes.Equal(curAU.SigningKey, u.PublicSigningKey) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	afterUser := mustCurrentUser(owner)
	assert.Equal(t, protocolSuite.DefaultSignatureGeneration, afterUser.SigningGeneration)
	assert.Equal(t, gen2Algo.PublicKeySize(), len(afterUser.PublicSigningKey))
	assert.Equal(t, initialUser.KEMGeneration, afterUser.KEMGeneration)
	assert.Equal(t, initialUser.PublicKEMKey, afterUser.PublicKEMKey)

	var au authorizedUser
	assert.NoError(t, upgradedHost.database.First(&au).Error)
	assert.Equal(t, protocolSuite.DefaultSignatureGeneration, au.SigningGeneration)
	assert.Equal(t, afterUser.PublicSigningKey, au.SigningKey)

	// Legacy host reports holding the Gen-1 key hash and only supporting [1]: owner keeps it on Gen-1
	// and answers its challenges with a genuine Gen-1 ML-DSA-87 signature from key history.
	legacyHost := fakeEncryptedDeviceOf(t, owner, owner.currentUserID())
	assert.NoError(t, owner.database.Create(&encryptedDevice{
		ID:                  legacyHost.deviceID,
		UserID:              owner.currentUserID(),
		SignatureGeneration: legacyHost.sigGen,
		PublicSigningKey:    legacyHost.pubSignKey,
	}).Error)
	legacyResp, err := msgpack.Marshal(&managementKeyHashResponse{
		Hash:                          gen1Hash,
		SigningGeneration:             signatureGenerationMLDSA87,
		SupportedSignatureGenerations: []uint32{signatureGenerationMLDSA87},
	})
	assert.NoError(t, err)
	owner.handleManagementKeyHashResponse(legacyHost.deviceID, legacyResp, nil, false)

	legacyConn := dialTestPeer(t, legacyHost, owner.network.Address())
	legacyChallenge := randomTestBytes(32)
	assert.NoError(t, writeFrame(legacyConn, typeEncryptedReferenceOfferChallenge, marshalPayload((&encryptedReferenceOfferChallenge{Challenge: legacyChallenge})), 0, nil))
	legacyAnswerBytes := readUntil(t, legacyConn, typeEncryptedReferenceOfferResponse)
	var legacyAnswer encryptedReferenceOfferResponse
	assert.NoError(t, msgpack.Unmarshal(legacyAnswerBytes, &legacyAnswer))
	assert.Equal(t, uint32(signatureGenerationMLDSA87), legacyAnswer.SigningGeneration)
	assert.Equal(t, gen1Algo.PublicKeySize(), len(legacyAnswer.SigningKey))
	assert.Equal(t, gen1Algo.SignatureSize(), len(legacyAnswer.Signature))
	assert.Equal(t, gen1Pub, legacyAnswer.SigningKey)
	assert.True(t, verifyWithSigningKey(
		legacyAnswer.SigningGeneration,
		legacyAnswer.SigningKey,
		referenceOfferChallengeMessage(legacyChallenge, legacyHost.deviceID, owner.localDeviceID),
		legacyAnswer.Signature,
		referenceOfferChallengeContext,
	))

	// Meanwhile a fresh host-side challenge from upgradedHost must be answered with the new Gen-2 ML-DSA-87-MAYO-5 signature.
	upgradedPeer := fakeEncryptedDeviceOf(t, owner, owner.currentUserID())
	upgradedConn := dialTestPeer(t, upgradedPeer, owner.network.Address())
	upgradedChallenge := randomTestBytes(32)
	assert.NoError(t, writeFrame(upgradedConn, typeEncryptedReferenceOfferChallenge, marshalPayload((&encryptedReferenceOfferChallenge{Challenge: upgradedChallenge})), 0, nil))
	upgradedAnswerBytes := readUntil(t, upgradedConn, typeEncryptedReferenceOfferResponse)
	var upgradedAnswer encryptedReferenceOfferResponse
	assert.NoError(t, msgpack.Unmarshal(upgradedAnswerBytes, &upgradedAnswer))
	assert.Equal(t, protocolSuite.DefaultSignatureGeneration, upgradedAnswer.SigningGeneration)
	assert.Equal(t, gen2Algo.PublicKeySize(), len(upgradedAnswer.SigningKey))
	assert.Equal(t, gen2Algo.SignatureSize(), len(upgradedAnswer.Signature))
	assert.Equal(t, afterUser.PublicSigningKey, upgradedAnswer.SigningKey)
	assert.True(t, verifyWithSigningKey(
		upgradedAnswer.SigningGeneration,
		upgradedAnswer.SigningKey,
		referenceOfferChallengeMessage(upgradedChallenge, upgradedPeer.deviceID, owner.localDeviceID),
		upgradedAnswer.Signature,
		referenceOfferChallengeContext,
	))

	// Regression check: if an owner device proves a newly rolled Gen-2 key and sends its mailboxRequest
	// while the host still holds Gen-1, applying actionTypeChangeManagementKey(Gen-2) must immediately
	// register those pending mailboxes for the newly-authorized owner session without waiting for reconnect.
	preProvedHost, preSetup := newEncryptedDevice(t)
	assert.NoError(t, preProvedHost.database.Exec("DELETE FROM authorized_users").Error)
	_ = preSetup
	assert.NoError(t, preProvedHost.database.Create(&authorizedUser{
		ID:                NewID(),
		SigningGeneration: signatureGenerationMLDSA87,
		SigningKey:        gen1Pub,
	}).Error)
	prePeer := owner.localDeviceID
	pendingLabel := randomTestBytes(mailboxLabelSize)
	preProvedHost.encryptedHost.peerUserKeyMutex.Lock()
	preProvedHost.encryptedHost.peerUserKeys = map[ID]verifiedUserKey{
		prePeer: {
			generation: afterUser.SigningGeneration,
			publicKey:  afterUser.PublicSigningKey,
		},
	}
	preProvedHost.encryptedHost.peerUserKeyMutex.Unlock()
	preProvedHost.encryptedHost.peerMailboxLabelsMutex.Lock()
	preProvedHost.encryptedHost.peerMailboxLabels = map[ID]map[string]bool{
		prePeer: {string(pendingLabel): true},
	}
	preProvedHost.encryptedHost.peerMailboxLabelsMutex.Unlock()

	ksBytes, err := msgpack.Marshal(&keySet{
		SigningGeneration: afterUser.SigningGeneration,
		PublicSigningKey:  afterUser.PublicSigningKey,
	})
	assert.NoError(t, err)
	actionBytes, err := msgpack.Marshal(&encryptedDeviceManagementAction{
		ActionType: actionTypeChangeManagementKey,
		Data:       ksBytes,
	})
	assert.NoError(t, err)
	actionSig, err := signWithSigningKey(signatureGenerationMLDSA87, gen1Priv, actionBytes, manageEncryptedDeviceContext)
	assert.NoError(t, err)
	medBytes, err := msgpack.Marshal(&manageEncryptedDevice{
		ID:        NewID(),
		Action:    actionBytes,
		Signature: actionSig,
	})
	assert.NoError(t, err)
	preProvedHost.handleManageEncryptedDevice(prePeer, medBytes, nil, false)
	assert.True(t, ownerMailboxesRecorded(preProvedHost), "host must register pending mailboxes for peers that already proved the new management key")
}
