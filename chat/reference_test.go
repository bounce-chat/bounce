package chat

import (
	"bytes"
	crand "crypto/rand"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"io"
	"os"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

func TestChunkOffersInReferenceFollowOverlapScope(t *testing.T) {
	t.Parallel()
	b, alice, _, _ := createUsersAndGroups(t)

	// Create a new file for my profile picture
	data := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	hash := protocolSuite.Hash.Sum(data)
	key := make([]byte, protocolSuite.Symmetric.KeySize())
	crand.Read(key)
	_, hashList, encryptedHashList := splitChunks(NilID, data, key)
	f := &file{SignedContentFrame: wire.SignedContentFrame{Signer: b.localDeviceID,
		Nonce: newNonce()}, Type: fileTypeUserImage,
		AttachedTo:         b.currentUserID(),
		Path:               os.TempDir() + "/bounce-file-" + NewID().String(),
		Hash:               hashString(hash),
		Size:               int64(len(data)),
		Wanted:             true,
		Downloaded:         true,
		Scope:              scopeGlobal,
		Destination:        b.currentUserID(),
		Timestamp:          time.Now().Unix(),
		Author:             b.currentUserID(),
		HashList:           hashList,
		EncryptedHashList:  encryptedHashList,
		EncryptedDeviceKey: key,
	}
	f.ID = f.generateID()
	chunks, _, _ := splitChunks(f.ID, data, key)
	f.Chunks = chunks
	fSig := testSignStruct(b, typeFile, f)
	testSaveSignedFrame(t, b, f, fSig)

	// Create a chunk offer from myself for this new file
	c := chunks[0]
	bco := &chunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
		Signer: b.localDeviceID}, Author: b.currentUserID(),
		FileID:      c.FileID,
		Hash:        c.Hash,
		Location:    b.localDeviceID,
		Timestamp:   time.Now().Unix(),
		Scope:       f.Scope,
		Destination: f.Destination,
	}
	bcoSig := testSignStruct(b, typeChunkOffer, bco)
	testSaveSignedFrame(t, b, bco, bcoSig)

	// Create a chunk offer from Alice, so that I know Alice has the chunk
	aco := &chunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
		Signer: alice.localDeviceID}, Author: alice.currentUserID(),
		FileID:      c.FileID,
		Hash:        c.Hash,
		Location:    alice.localDeviceID,
		Timestamp:   time.Now().Unix(),
		Scope:       f.Scope,
		Destination: f.Destination,
	}
	acoSig := testSignStruct(alice, typeChunkOffer, aco)
	testSaveSignedFrame(t, b, aco, acoSig)

	// Add a new friend for just me, whose name is Carol
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	carolUser, ok := carol.currentUser()
	assert.True(t, ok)
	carol.attachUserDeviceListeners(&carolUser)
	carol.attachUserUpdates(&carolUser)
	var cu user
	cb, _ := msgpack.Marshal(carolUser)
	msgpack.Unmarshal(cb, &cu)
	seedCarriedUser(t, b, cu)

	// Create a reference offer for Carol.  This should offer my profile picture via my chunk offers, but it should
	// not include Alice's chunk offers, since Carol and Alice do not know each other as far as I know.
	ro := b.getReferenceOfferFor(carol.localDeviceID)
	hasMyChunkOffer := false
	hasAliceChunkOffer := false
	for _, fr := range ro.References {
		if fr.Type == typeChunkOffer {
			if fr.FrameID == bco.ID {
				hasMyChunkOffer = true
			}
			if fr.FrameID == aco.ID {
				hasAliceChunkOffer = true
			}
		}
	}
	assert.True(t, hasMyChunkOffer)
	assert.False(t, hasAliceChunkOffer)
}

// Chunk offers are offered by the scope of their file.  The offer queries compare ID columns, which are blobs, so
// the IDs they are compared against have to be bound as IDs; bound as hex strings nothing matches, group attachments
// are never offered to anyone who missed the live broadcast, and nothing is ever excluded as delivered.
func TestChunkOffersAreOfferedByScopeAndExcludedOnceDelivered(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)

	// A real group attachment, with the chunk offer the engine creates for it
	data := []byte("group attachment payload")
	assert.NoError(t, me.sendGroupMessage(groupID, "group attachment", []OutgoingAttachment{{
		Name:   "f.bin",
		Size:   int64(len(data)),
		Reader: io.NopCloser(bytes.NewReader(data)),
	}}, NilID))
	var gm groupMessage
	assert.NoError(t, me.database.Preload("FileAttachments").First(&gm, "text = ?", "group attachment").Error)
	assert.Equal(t, 1, len(gm.FileAttachments))
	var co chunkOffer
	assert.NoError(t, me.database.First(&co, "file_id = ? AND location = ?", gm.FileAttachments[0].FileID, me.localDeviceID).Error)
	assert.Equal(t, scopeGroup, co.Scope)

	offered := func(peer ID, userID ID) bool {
		for _, ref := range me.getChunkOffersToOffer(peer, userID, 0) {
			if ref.FrameID == co.ID {
				return true
			}
		}
		return false
	}

	// A co-member's device that missed the live broadcast is offered it, and not once it has been delivered there.
	// Alice's connected device already has it (the live broadcast was acked), so use another device of hers.
	aliceOffline := NewID()
	assert.True(t, offered(aliceOffline, alice.currentUserID()))
	me.markDeliveredTo(&co, aliceOffline)
	assert.False(t, offered(aliceOffline, alice.currentUserID()))

	// Our own sync device is offered it too, including when nothing has been delivered to that device yet
	syncDevice := NewID()
	assert.True(t, offered(syncDevice, me.currentUserID()))
	me.markDeliveredTo(&co, syncDevice)
	assert.False(t, offered(syncDevice, me.currentUserID()))
}
