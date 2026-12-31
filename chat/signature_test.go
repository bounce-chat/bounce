package chat

import (
	"bytes"
	"encoding/binary"
	"errors"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"net"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/encryption"
)

func TestSignatureAlgorithmRoundTripAndValidation(t *testing.T) {
	t.Parallel()
	_, unknownOK := signatureAlgorithm(99)
	assert.False(t, unknownOK)

	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)

	for _, sigGen := range encryption.SupportedSignatureGenerations() {
		algo, ok := signatureAlgorithm(sigGen)
		assert.True(t, ok)
		assert.Equal(t, sigGen, algo.Version())
		dsaAlgo, ok := encryption.SignatureAlgorithm(sigGen)
		assert.True(t, ok)
		assert.Equal(t, len(ID{})+dsaAlgo.SignatureSize(), algo.Size())

		pubKey, privKey, err := generateSigningKeyForGeneration(sigGen)
		assert.NoError(t, err)
		devID := deviceIDFromSigningKey(sigGen, pubKey)

		payload := []byte("frame-payload-bytes")
		rawSig, err := algo.Sign(privKey, typeDirectMessage, payload)
		assert.NoError(t, err)
		assert.Equal(t, dsaAlgo.SignatureSize(), len(rawSig))

		wireSig := make([]byte, algo.Size())
		copy(wireSig[:len(ID{})], devID[:])
		copy(wireSig[len(ID{}):], rawSig)

		parsedID, parsedSig, err := algo.Parse(wireSig)
		assert.NoError(t, err)
		assert.Equal(t, devID, parsedID)
		assert.Equal(t, rawSig, parsedSig)

		assert.True(t, algo.Verify(pubKey, typeDirectMessage, payload, parsedSig))
		assert.False(t, algo.Verify(pubKey, typeGroupMessage, payload, parsedSig), "wrong frame type must fail verification")
		assert.False(t, algo.Verify(pubKey, typeDirectMessage, []byte("tampered"), parsedSig), "tampered payload must fail verification")

		badSig := append([]byte(nil), parsedSig...)
		badSig[0] ^= 0xff
		assert.False(t, algo.Verify(pubKey, typeDirectMessage, payload, badSig), "tampered signature must fail verification")

		_, _, err = algo.Parse(wireSig[:len(wireSig)-1])
		assert.True(t, errors.Is(err, errInvalidSignatureLength))

		nilIDWire := make([]byte, algo.Size())
		copy(nilIDWire[len(ID{}):], rawSig)
		_, _, err = algo.Parse(nilIDWire)
		assert.True(t, errors.Is(err, errInvalidSignature))

		_, err = me.parseSignature(typeDirectMessage, 99, payload, wireSig)
		assert.True(t, errors.Is(err, errUnknownSignatureAlgorithm))
	}
}

func TestWireHeaderFramingAndUnknownSignatureAlgorithm(t *testing.T) {
	t.Parallel()
	// 1. 14-byte big-endian header round-trip for unsigned and signed frames.
	t.Run("RoundTrip", func(t *testing.T) {
		server, client := net.Pipe()
		defer server.Close()
		defer client.Close()

		sigData := bytes.Repeat([]byte{0xab}, len(ID{})+signingSignatureSize)
		go func() {
			_ = writeFrame(client, typeKeepAlive, []byte{}, 0, nil)
			_ = writeFrame(client, typeDirectMessage, []byte("hello"), protocolSuite.DefaultSignatureGeneration, sigData)
		}()

		ft, payload, ver, sig, err := readFrame(server, true)
		assert.NoError(t, err)
		assert.Equal(t, uint16(typeKeepAlive), ft)
		assert.Equal(t, 0, len(payload))
		assert.Equal(t, uint32(0), ver)
		assert.Equal(t, 0, len(sig))

		ft, payload, ver, sig, err = readFrame(server, true)
		assert.NoError(t, err)
		assert.Equal(t, uint16(typeDirectMessage), ft)
		assert.Equal(t, []byte("hello"), payload)
		assert.Equal(t, protocolSuite.DefaultSignatureGeneration, ver)
		assert.Equal(t, sigData, sig)
	})

	// 2. sigVersion == 0 with non-zero sigLen is a protocol error and closes the connection.
	t.Run("ZeroVersionNonZeroSigLenRejected", func(t *testing.T) {
		server, client := net.Pipe()
		defer server.Close()
		defer client.Close()

		go func() {
			header := make([]byte, headerSize)
			binary.BigEndian.PutUint16(header[0:2], typeKeepAlive)
			binary.BigEndian.PutUint32(header[2:6], 0)
			binary.BigEndian.PutUint32(header[6:10], 0)
			binary.BigEndian.PutUint32(header[10:14], 16)
			_, _ = client.Write(header)
		}()

		_, _, _, _, err := readFrame(server, true)
		assert.True(t, errors.Is(err, errInvalidSignatureHeader))
	})

	// 3. Unknown sigVersion with sigLen > maxSignatureSize is rejected before allocation.
	t.Run("OversizedUnknownSignatureRejected", func(t *testing.T) {
		server, client := net.Pipe()
		defer server.Close()
		defer client.Close()

		go func() {
			header := make([]byte, headerSize)
			binary.BigEndian.PutUint16(header[0:2], typeDirectMessage)
			binary.BigEndian.PutUint32(header[2:6], 4)
			binary.BigEndian.PutUint32(header[6:10], 99)
			binary.BigEndian.PutUint32(header[10:14], uint32(maxSignatureSize+1))
			_, _ = client.Write(header)
		}()

		_, _, _, _, err := readFrame(server, true)
		assert.True(t, errors.Is(err, errSignatureTooLarge))
	})

	// 4. Over a real socket into Bounce, an unknown sigVersion within cap is cleanly skipped without
	// closing the connection and dropped without acking; a valid frame right behind it still succeeds.
	t.Run("UnknownSignatureSkippedWithoutClosingOrAcking", func(t *testing.T) {
		me, alice, _, _ := createUsersAndGroups(t)
		disconnectFrom(t, alice, me)

		conn := dialTestPeer(t, alice.network.(*testnet), me.network.Address())
		defer conn.Close()

		// Send a DM claiming future signature algorithm version 99.
		futureDM := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
			Nonce: newNonce()}, WrittenAt: time.Now().Unix(),
			Author: alice.currentUserID(),
			Xor:    xor(alice.currentUserID(), me.currentUserID()),
			Text:   "future algo message",
		}
		futureDM.ID = futureDM.generateID()
		futurePayload, err := msgpack.Marshal(futureDM)
		assert.NoError(t, err)
		futureSig := bytes.Repeat([]byte{0x42}, 128)
		assert.NoError(t, writeFrame(conn, typeDirectMessage, futurePayload, 99, futureSig))

		// Immediately follow on the SAME socket with a valid v1-signed DM.
		validDM := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
			Nonce: newNonce()}, WrittenAt: time.Now().Unix(),
			Author: alice.currentUserID(),
			Xor:    xor(alice.currentUserID(), me.currentUserID()),
			Text:   "valid follow-up message",
		}
		validDM.ID = validDM.generateID()
		validSig := testSignStruct(alice, typeDirectMessage, validDM)
		assert.NoError(t, writeFrame(conn, typeDirectMessage, validSig.Payload, validSig.Version, validSig.wireData()))

		// Read incoming frames from Me until we see the ack for validDM; ensure futureDM is never acked.
		sawValidAck := false
		sawFutureAck := false
		conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		for !sawValidAck {
			ft, p, _, _, rerr := readFrame(conn, true)
			if rerr != nil {
				break
			}
			if ft == typeAck {
				var a ack
				if unmarshalMsgpack(p, &a) == nil {
					for _, ref := range a.References {
						if ref.FrameID == validDM.ID {
							sawValidAck = true
						}
						if ref.FrameID == futureDM.ID {
							sawFutureAck = true
						}
					}
				}
			}
		}

		assert.True(t, sawValidAck, "connection must stay open after unknown signature version and accept subsequent valid frames")
		assert.False(t, sawFutureAck, "frame with unknown signature version must not be acked")

		var storedFuture, storedValid directMessage
		assert.Error(t, me.database.First(&storedFuture, "id = ?", futureDM.ID).Error)
		assert.NoError(t, me.database.First(&storedValid, "id = ?", validDM.ID).Error)
		assert.Equal(t, "valid follow-up message", storedValid.Text)
	})
}

func TestWriteSideEnforcementRefusesMissingSignature(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)

	// Persist a directMessage without a signature row.
	unsignedDM := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, WrittenAt: time.Now().Unix(),
		Author: me.currentUserID(),
		Xor:    xor(me.currentUserID(), alice.currentUserID()),
		Text:   "no signature in db",
	}
	unsignedDM.ID = unsignedDM.generateID()
	assert.NoError(t, me.database.Create(&unsignedDM).Error)

	_, _, _, _, ok := me.resolveWireFrame(&unsignedDM)
	assert.False(t, ok, "resolveWireFrame must refuse a persisted signed frame missing its signature")

	// Ephemeral typingIndicator without an attached signature is also refused.
	ti := &typingIndicator{Thread: alice.currentUserID(), Author: me.currentUserID()}
	_, _, _, _, ok = me.resolveWireFrame(ti)
	assert.False(t, ok, "resolveWireFrame must refuse an ephemeral signed frame without an attached signature")

	// Sending unsignedDM followed by a valid keepAlive through writeFrames must emit ONLY the keepAlive.
	clientTunnel, serverTunnel := newTestDeviceTunnelPair(t, me.localDeviceID, alice.localDeviceID)

	sock := &socket{Underlying: clientTunnel, Closer: make(chan struct{}), LastRead: time.Now()}
	rd := &remoteDevice{
		PeerID:   alice.localDeviceID,
		Messages: make(chan sendable, 4),
		Chunks:   make(chan sendable, 1),
		Sockets:  []*socket{sock},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		me.writeFrames(rd, sock)
	}()
	defer func() {
		sock.Close()
		<-done
	}()
	rd.Messages <- &unsignedDM
	rd.Messages <- &keepAlive{}

	serverTunnel.SetReadDeadline(time.Now().Add(time.Second))
	ft, _, ver, sig, err := readFrame(serverTunnel, true)
	assert.NoError(t, err)
	assert.Equal(t, uint16(typeKeepAlive), ft, "unsigned directMessage must not have been written to the wire")
	assert.Equal(t, uint32(0), ver)
	assert.Equal(t, 0, len(sig))
}

func TestReadSideEnforcementDropsUnsignedOrTamperedSignedFrames(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)

	dm := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, WrittenAt: time.Now().Unix(),
		Author: alice.currentUserID(),
		Xor:    xor(alice.currentUserID(), me.currentUserID()),
		Text:   "tamper target",
	}
	dm.ID = dm.generateID()
	sig := testSignStruct(alice, typeDirectMessage, dm)

	// 1. Signed frame type arriving with sigVersion == 0 is dropped.
	resolved, ok, unknownAlgo := me.resolveIncomingSignature(typeDirectMessage, 0, sig.Payload, nil, false)
	assert.False(t, ok)
	assert.False(t, unknownAlgo)
	assert.True(t, resolved == nil)

	// 2. Signed frame type arriving with tampered signature bytes is dropped.
	tampered := append([]byte(nil), sig.wireData()...)
	tampered[len(ID{})] ^= 0xff
	resolved, ok, unknownAlgo = me.resolveIncomingSignature(typeDirectMessage, sig.Version, sig.Payload, tampered, false)
	assert.False(t, ok)
	assert.False(t, unknownAlgo)
	assert.True(t, resolved == nil)

	// 3. Unsigned frame type arriving with non-zero sigVersion is dropped.
	resolved, ok, unknownAlgo = me.resolveIncomingSignature(typeKeepAlive, sig.Version, []byte{}, sig.wireData(), false)
	assert.False(t, ok)
	assert.False(t, unknownAlgo)
	assert.True(t, resolved == nil)
}

func TestSignatureCleanupOnDeleteAndBulkDelete(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)

	sigCount := func(b *Bounce, frameID ID, frameType uint16) int64 {
		var n int64
		assert.NoError(t, b.database.Model(&signature{}).Where("frame_id = ? AND frame_type = ?", frameID, frameType).Count(&n).Error)
		return n
	}

	// 1. Individual AfterDelete hooks across signed models (including updateDevice, chunkOffer, encryptedChunkOffer).
	dm := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, WrittenAt: time.Now().Unix(),
		Author: me.currentUserID(),
		Xor:    xor(me.currentUserID(), alice.currentUserID()),
		Text:   "delete me",
	}
	dm.ID = dm.generateID()
	testSaveSignedFrame(t, me, &dm, testSignStruct(me, typeDirectMessage, &dm))
	assert.Equal(t, int64(1), sigCount(me, dm.ID, typeDirectMessage))
	assert.NoError(t, me.database.Delete(&dm).Error)
	assert.Equal(t, int64(0), sigCount(me, dm.ID, typeDirectMessage))

	ud := updateDevice{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, Author: me.currentUserID(),
		Target:    me.localDeviceID,
		Type:      updateDeviceTypeUpdateName,
		Data:      []byte("renamed"),
		Timestamp: time.Now().Unix(),
	}
	ud.ID = ud.generateID()
	testSaveSignedFrame(t, me, &ud, testSignStruct(me, typeUpdateDevice, &ud))
	assert.Equal(t, int64(1), sigCount(me, ud.ID, typeUpdateDevice))
	assert.NoError(t, me.database.Delete(&ud).Error)
	assert.Equal(t, int64(0), sigCount(me, ud.ID, typeUpdateDevice))

	// 2. file.AfterDelete cleans up signatures for the file AND its chunkOffer and encryptedChunkOffer rows.
	f, err := me.prepareEmbeddedFile([]byte("file-to-delete"), scopeGroup, fileTypeMessageAttachment)
	assert.NoError(t, err)
	f.Destination = groupID
	f.AttachedTo = NewID()
	testSaveSignedFrame(t, me, f, testSignStruct(me, typeFile, f))

	co := chunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
		Signer: me.localDeviceID}, Scope: scopeGroup,
		Destination: groupID,
		Author:      me.currentUserID(),
		FileID:      f.ID,
		Hash:        f.Chunks[0].Hash,
		Location:    me.localDeviceID,
		Timestamp:   time.Now().Unix(),
	}
	testSaveSignedFrame(t, me, &co, testSignStruct(me, typeChunkOffer, &co))

	eco := encryptedChunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
		Signer: me.localDeviceID}, FileID: f.ID,
		Hash:      f.Chunks[0].EncryptedHash,
		Location:  me.localDeviceID,
		Timestamp: time.Now().Unix(),
	}
	testSaveSignedFrame(t, me, &eco, testSignStruct(me, typeEncryptedChunkOffer, &eco))

	assert.Equal(t, int64(1), sigCount(me, f.ID, typeFile))
	assert.Equal(t, int64(1), sigCount(me, co.ID, typeChunkOffer))
	assert.Equal(t, int64(1), sigCount(me, eco.ID, typeEncryptedChunkOffer))

	assert.NoError(t, me.database.Delete(f).Error)
	assert.Equal(t, int64(0), sigCount(me, f.ID, typeFile))
	assert.Equal(t, int64(0), sigCount(me, co.ID, typeChunkOffer))
	assert.Equal(t, int64(0), sigCount(me, eco.ID, typeEncryptedChunkOffer))

	// 3. handleChunkUnavailable bulk-deletes chunkOffers and their signatures.
	co2 := chunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
		Signer: alice.localDeviceID}, Scope: scopeGroup,
		Destination: groupID,
		Author:      alice.currentUserID(),
		FileID:      NewID(),
		Hash:        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Location:    alice.localDeviceID,
		Timestamp:   time.Now().Unix(),
	}
	testSaveSignedFrame(t, me, &co2, testSignStruct(alice, typeChunkOffer, &co2))
	assert.Equal(t, int64(1), sigCount(me, co2.ID, typeChunkOffer))
	unavailPayload, err := msgpack.Marshal(chunkUnavailable{FileID: co2.FileID, Hash: co2.Hash})
	assert.NoError(t, err)
	me.handleChunkUnavailable(alice.localDeviceID, unavailPayload, nil, false)
	assert.Equal(t, int64(0), sigCount(me, co2.ID, typeChunkOffer))

	// 4. pruneEarlyConfirmations bulk-deletes confirmations and their signatures.
	earlyConf := confirmation{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, UpdateGroupID: NewID(),
		Destination: groupID,
		Author:      alice.currentUserID(),
		Timestamp:   time.Now().Unix(),
	}
	earlyConf.ID = earlyConf.generateID()
	testSaveSignedFrame(t, me, &earlyConf, testSignStruct(alice, typeConfirmation, &earlyConf))
	assert.NoError(t, me.database.Model(&confirmation{}).Where("id = ?", earlyConf.ID).Update("saved_at", int64(1)).Error)
	assert.Equal(t, int64(1), sigCount(me, earlyConf.ID, typeConfirmation))
	me.pruneEarlyConfirmations()
	assert.Equal(t, int64(0), sigCount(me, earlyConf.ID, typeConfirmation))

	// 5. encryptedChunkStorageRequest.AfterDelete on an encrypted host cleans up ECO signatures.
	host, _ := newEncryptedDevice(t)
	h := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	sr := encryptedChunkStorageRequest{
		ID:         NewID(),
		Hash:       h,
		Source:     me.localDeviceID,
		Downloaded: true,
		FullPath:   host.platform.ConfigDirectory + "/blobs/" + h,
	}
	assert.NoError(t, host.database.Create(&sr).Error)
	hostECO := encryptedChunkOffer{SignedBase: wire.SignedBase{ID: NewID(),
		Signer: host.localDeviceID}, Hash: h,
		Location:  host.localDeviceID,
		Timestamp: time.Now().Unix(),
	}
	testSaveSignedFrame(t, host, &hostECO, testSignStruct(host, typeEncryptedChunkOffer, &hostECO))
	assert.Equal(t, int64(1), sigCount(host, hostECO.ID, typeEncryptedChunkOffer))
	assert.NoError(t, deleteEach[encryptedChunkStorageRequest](host.database, "id = ?", sr.ID))
	assert.Equal(t, int64(0), sigCount(host, hostECO.ID, typeEncryptedChunkOffer))
}

func TestEmbeddedSignatureEnvelopesCatchUpSealedAndCarried(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)

	// 1. catchUp with an unknown signature version alongside a valid signed frame:
	//    - unknown-version frame is dropped without acking AND without refusing its reference
	//    - valid frame is applied and its signature is persisted
	unknownDM := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, WrittenAt: time.Now().Unix(),
		Author: alice.currentUserID(),
		Xor:    xor(alice.currentUserID(), me.currentUserID()),
		Text:   "future sig in catchup",
	}
	unknownDM.ID = unknownDM.generateID()
	unknownPayload, err := msgpack.Marshal(unknownDM)
	assert.NoError(t, err)

	validDM := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: alice.localDeviceID,
		Nonce: newNonce()}, WrittenAt: time.Now().Unix(),
		Author: alice.currentUserID(),
		Xor:    xor(alice.currentUserID(), me.currentUserID()),
		Text:   "valid sig in catchup",
	}
	validDM.ID = validDM.generateID()
	validSig := testSignStruct(alice, typeDirectMessage, validDM)

	me.locks.referenceRequest.Lock()
	assert.NoError(t, me.referenceDatabase.Create(&frameReference{
		FrameID:    unknownDM.ID,
		Type:       typeDirectMessage,
		Peer:       alice.localDeviceID,
		KnownPeer:  true,
		State:      referenceStateRequested,
		LastAction: me.nowUnix(),
	}).Error)
	me.locks.referenceRequest.Unlock()

	cu := catchUp{
		Frames: []frame{
			{
				ID:               unknownDM.ID,
				Type:             typeDirectMessage,
				Payload:          unknownPayload,
				SignatureVersion: 99,
				SignatureData:    bytes.Repeat([]byte{0x77}, 64),
			},
			testFrameFromSig(validDM.ID, validSig),
		},
	}
	me.applyCatchUp(alice.localDeviceID, cu, nil)

	var storedValid directMessage
	assert.NoError(t, me.database.First(&storedValid, "id = ?", validDM.ID).Error)
	_, hasValidSig := me.loadSignature(validDM.ID, typeDirectMessage)
	assert.True(t, hasValidSig)

	var storedUnknown directMessage
	assert.Error(t, me.database.First(&storedUnknown, "id = ?", unknownDM.ID).Error)
	var ref frameReference
	assert.NoError(t, me.referenceDatabase.Where("peer = ? AND frame_id = ?", alice.localDeviceID, unknownDM.ID).First(&ref).Error)
	assert.NotEqual(t, referenceStateRefused, ref.State, "unknown signature version in catchUp must not refuse the reference")

	// 2. sealedFrame round-trip preserves SignatureVersion and SignatureData.
	dmForHost := signedDM(alice, me.currentUserID(), "sealed with header sig")
	ef := sealFor(t, alice, dmForHost)
	opened, openedOK := openWith(me, ef)
	assert.True(t, openedOK)
	assert.Equal(t, protocolSuite.DefaultSignatureGeneration, opened.SignatureVersion)
	assert.Equal(t, len(ID{})+signingSignatureSize, len(opened.SignatureData))
	br, first := deliverFrame(me, alice.localDeviceID, opened, false)
	assert.True(t, br != nil && first)

	// 3. Carried signedFrameBlob round-trip and tamper rejection.
	carried := alice.carriedAddListenersFor(alice.localDeviceID)
	assert.True(t, len(carried) > 0)
	parsedSig, err := me.parseSignedFrameBlob(typeUpdateDevice, carried[0])
	assert.NoError(t, err)
	assert.True(t, parsedSig.Verified)
	assert.Equal(t, alice.localDeviceID, parsedSig.DeviceID)

	var blob signedFrameBlob
	assert.NoError(t, unmarshalMsgpack(carried[0], &blob))
	blob.SignatureData[len(ID{})] ^= 0xff
	tamperedBlob, err := msgpack.Marshal(blob)
	assert.NoError(t, err)
	_, err = me.parseSignedFrameBlob(typeUpdateDevice, tamperedBlob)
	assert.True(t, errors.Is(err, errInvalidSignature))
}

func TestDeferredVerificationGroupCreationAndCatchUpUpdateGroup(t *testing.T) {
	t.Parallel()
	me, alice, _, _ := createUsersAndGroups(t)

	// 1. Stranger groupCreation: Carol is completely unknown to Me.
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	gc, gcSig := carol.createGroupCreation(NewGroup{Name: "Stranger Group"})

	// A tampered signature on Carol's groupCreation is rejected by handleGroupCreation.
	tamperedSig := *gcSig
	tamperedSig.Data = append([]byte(nil), gcSig.Data...)
	tamperedSig.Data[0] ^= 0xff
	br, accepted := deliverSigned(me, carol.localDeviceID, gcSig.Payload, &tamperedSig, true)
	assert.False(t, accepted)
	assert.True(t, br == nil)
	var storedGC groupCreation
	assert.Error(t, me.database.First(&storedGC, "id = ?", gc.ID).Error)

	// The genuine stranger groupCreation passes resolveIncomingSignature unverified, verifies against
	// Carol's embedded device key inside gc.Data, and persists both groupCreation and its signature.
	br, accepted = deliverSigned(me, carol.localDeviceID, gcSig.Payload, gcSig, true)
	assert.True(t, br != nil && accepted)
	assert.NoError(t, me.database.First(&storedGC, "id = ?", gc.ID).Error)
	storedSig, hasSig := me.loadSignature(gc.ID, typeGroupCreation)
	assert.True(t, hasSig)
	assert.Equal(t, carol.localDeviceID, storedSig.DeviceID)

	// 2. Catch-up updateGroup from unknown device Dave: squatted copy is replaced once Dave's genuine
	//    update arrives after Me learns Dave's key via Alice's invite.
	dave := newBounceUser("Dave")
	t.Cleanup(dave.Shutdown)
	daveBytes := bnc01MarshalUser(dave)
	now := time.Now().Unix()

	// Seed Carol's group with Alice so Alice can invite Dave.
	aliceBytes := bnc01MarshalUser(alice)
	inviteAlice := bnc01BuildUG(carol, carol.currentUserID(), gc.ID, now+1, updateGroupTypeInviteUser, aliceBytes)
	acceptAlice := bnc01BuildUG(alice, alice.currentUserID(), gc.ID, now+2, updateGroupTypeRespondToInvite, []byte{acceptInvite})
	aliceID := alice.currentUserID()
	promoteAlice := bnc01BuildUG(carol, carol.currentUserID(), gc.ID, now+3, updateGroupTypePromoteAdmin, aliceID[:])
	inviteMe := bnc01BuildUG(alice, alice.currentUserID(), gc.ID, now+4, updateGroupTypeInviteUser, bnc01MarshalUser(me))
	acceptMe := bnc01BuildUG(me, me.currentUserID(), gc.ID, now+5, updateGroupTypeRespondToInvite, []byte{acceptInvite})

	setupCU := catchUp{
		Frames: []frame{
			testFrameFor(carol, inviteAlice),
			testFrameFor(alice, acceptAlice),
			testFrameFor(carol, promoteAlice),
			testFrameFor(alice, inviteMe),
			testFrameFor(me, acceptMe),
		},
	}
	me.applyCatchUp(alice.localDeviceID, setupCU, nil)

	// Dave authors a rename before Me has ever seen Dave's device key.
	daveRename := bnc01BuildUG(dave, dave.currentUserID(), gc.ID, now+12, updateGroupTypeChangeName, []byte("Dave Verified Name"))
	realDaveFrame := testFrameFor(dave, daveRename)
	squattedDaveFrame := realDaveFrame
	squattedDaveFrame.SignatureData = append([]byte(nil), realDaveFrame.SignatureData...)
	squattedDaveFrame.SignatureData[len(ID{})] ^= 0xff

	// Deliver squatted frame in catch-up before Dave's key is known -> stored unverified.
	deliverFrame(me, alice.localDeviceID, squattedDaveFrame, true)
	var storedUG updateGroup
	assert.NoError(t, me.database.First(&storedUG, "id = ?", daveRename.ID).Error)
	assert.True(t, storedUG.UnverifiedSignature)

	// An honest member's confirmation for daveRename.ID arriving while the squatted row sits in DB
	// must survive when the genuine verified update replaces the squatted signature in place.
	aliceConf := bnc01Confirmation(alice, daveRename.ID, gc.ID)
	deliverStored(me, alice.localDeviceID, alice, aliceConf, false)
	var confCount int64
	assert.NoError(t, me.database.Model(&confirmation{}).Where("id = ?", aliceConf.ID).Count(&confCount).Error)
	assert.Equal(t, int64(1), confCount)

	// Now Alice invites Dave and Dave accepts; replay must reject the squatted signature.
	inviteDave := bnc01BuildUG(alice, alice.currentUserID(), gc.ID, now+10, updateGroupTypeInviteUser, daveBytes)
	acceptDave := bnc01BuildUG(dave, dave.currentUserID(), gc.ID, now+11, updateGroupTypeRespondToInvite, []byte{acceptInvite})
	me.applyCatchUp(alice.localDeviceID, catchUp{Frames: []frame{
		testFrameFor(alice, inviteDave),
		testFrameFor(dave, acceptDave),
	}}, nil)
	state, err := me.currentGroupState(gc.ID)
	assert.NoError(t, err)
	assert.NotEqual(t, "Dave Verified Name", state.name, "squatted updateGroup with bad signature must not apply")

	// When Dave's genuine update arrives, it updates the row + signature in place, keeps Alice's confirmation, and applies cleanly.
	br, accepted = deliverFrame(me, alice.localDeviceID, realDaveFrame, false)
	assert.True(t, br != nil && accepted)
	assert.NoError(t, me.database.First(&storedUG, "id = ?", daveRename.ID).Error)
	assert.False(t, storedUG.UnverifiedSignature)
	assert.NoError(t, me.database.Model(&confirmation{}).Where("id = ?", aliceConf.ID).Count(&confCount).Error)
	assert.Equal(t, int64(1), confCount, "valid confirmation must not be deleted when replacing a squatted unverified signature")
	state, err = me.currentGroupState(gc.ID)
	assert.NoError(t, err)
	assert.Equal(t, "Dave Verified Name", state.name)
}

func TestCrossGenerationSignatureAndWrapMismatchRejected(t *testing.T) {
	t.Parallel()
	const gen1 = uint32(signatureGenerationMLDSA87)
	gen2 := protocolSuite.DefaultSignatureGeneration
	assert.NotEqual(t, gen1, gen2)

	// 1. Real Gen-1 and Gen-2 signing keys and signatures must fail verification under the opposite generation.
	gen1Pub, gen1Priv, err := generateSigningKeyForGeneration(gen1)
	assert.NoError(t, err)
	gen2Pub, gen2Priv, err := generateSigningKeyForGeneration(gen2)
	assert.NoError(t, err)

	msg := []byte("cross-generation mismatch test")
	gen1Sig, err := signWithSigningKey(gen1, gen1Priv, msg, "ctx")
	assert.NoError(t, err)
	gen2Sig, err := signWithSigningKey(gen2, gen2Priv, msg, "ctx")
	assert.NoError(t, err)

	assert.True(t, verifyWithSigningKey(gen1, gen1Pub, msg, gen1Sig, "ctx"))
	assert.True(t, verifyWithSigningKey(gen2, gen2Pub, msg, gen2Sig, "ctx"))
	assert.False(t, verifyWithSigningKey(gen2, gen1Pub, msg, gen1Sig, "ctx"))
	assert.False(t, verifyWithSigningKey(gen1, gen2Pub, msg, gen2Sig, "ctx"))
	assert.False(t, verifyWithSigningKey(gen2, gen2Pub, msg, gen1Sig, "ctx"))
	assert.False(t, verifyWithSigningKey(gen1, gen1Pub, msg, gen2Sig, "ctx"))

	// Device-key verification helper must reject mismatched generations as well.
	assert.False(t, verifyWithDeviceKey(gen2, gen1Pub, msg, gen1Sig, "ctx"))
	assert.False(t, verifyWithDeviceKey(gen1, gen2Pub, msg, gen2Sig, "ctx"))

	// 2. Wire signed-frame verification: claiming Gen 1 for a Gen-2 signed frame (or Gen 2 for Gen 1) must fail.
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	dm := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: me.localDeviceID,
		Nonce: newNonce()}, Author: me.currentUserID(),
		Xor:       xor(me.currentUserID(), NewID()),
		WrittenAt: time.Now().Unix(),
		Text:      "mismatch",
	}
	dm.ID = dm.generateID()
	payload, err := msgpack.Marshal(dm)
	assert.NoError(t, err)
	validSig := me.signFrame(typeDirectMessage, payload)
	assert.Equal(t, gen2, validSig.Version)

	_, err = me.parseSignature(typeDirectMessage, gen1, payload, validSig.wireData())
	assert.Error(t, err, "parsing a Gen-2 wire signature under Gen-1 version must fail")

	downgradedSig := *validSig
	downgradedSig.Version = gen1
	assert.False(t, verifySignatureWithKey(&downgradedSig, gen2, me.localPublicSignKey))
	assert.False(t, verifySignatureWithKey(&downgradedSig, gen1, gen1Pub))

	// 3. Real Gen-1 and Gen-2 KEM wraps must reject mismatched generation tags in both validation and unwrap.
	k1Pub, k1Priv, err := generateKEMKeyForGeneration(1)
	assert.NoError(t, err)
	k2Pub, k2Priv, err := generateKEMKeyForGeneration(protocolSuite.DefaultEncapsulationGeneration)
	assert.NoError(t, err)

	secret := make([]byte, protocolSuite.Symmetric.KeySize())
	aad := []byte("wrap-aad")
	k1CT, k1Sealed, err := kemSeal(1, k1Pub, secret, aad, groupKeyWrapInfo)
	assert.NoError(t, err)
	k2CT, k2Sealed, err := kemSeal(protocolSuite.DefaultEncapsulationGeneration, k2Pub, secret, aad, groupKeyWrapInfo)
	assert.NoError(t, err)

	// Swapped generation tags fail validGroupKeyMaterial (wrong ciphertext size for claimed generation)
	assert.Error(t, validGroupKeyMaterial([]groupKeyWrap{{
		UserID:        me.currentUserID(),
		Generation:    protocolSuite.DefaultEncapsulationGeneration,
		KEMCiphertext: k1CT,
		Ciphertext:    k1Sealed,
	}}, nil))
	assert.Error(t, validGroupKeyMaterial([]groupKeyWrap{{
		UserID:        me.currentUserID(),
		Generation:    1,
		KEMCiphertext: k2CT,
		Ciphertext:    k2Sealed,
	}}, nil))

	// Swapped generation tags also fail kemOpen
	_, ok := kemOpen(protocolSuite.DefaultEncapsulationGeneration, k2Priv, k1CT, k1Sealed, aad, groupKeyWrapInfo)
	assert.False(t, ok)
	_, ok = kemOpen(1, k1Priv, k2CT, k2Sealed, aad, groupKeyWrapInfo)
	assert.False(t, ok)
}
