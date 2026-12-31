package chat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

func TestProtocolHandshakeEncodingBigEndian(t *testing.T) {
	t.Parallel()
	encoded := encodeProtocolHandshake(0x01020304)
	assert.Equal(t, []byte{'b', 'o', 'u', 'n', 'c', 'e', 0x01, 0x02, 0x03, 0x04}, encoded)

	gen, err := decodeProtocolHandshake(encoded)
	assert.NoError(t, err)
	assert.Equal(t, uint32(0x01020304), gen)

	// Pre-generation frame headers and truncated or wrong-magic inputs must be rejected
	legacyDMHeader := make([]byte, protocolHandshakeSize)
	binary.BigEndian.PutUint16(legacyDMHeader[:2], typeDirectMessage)
	binary.BigEndian.PutUint32(legacyDMHeader[2:6], 1)

	legacyOfferHeader := make([]byte, protocolHandshakeSize)
	binary.BigEndian.PutUint16(legacyOfferHeader[:2], typeReferenceOffer)
	binary.BigEndian.PutUint32(legacyOfferHeader[2:6], 128)

	for _, bad := range [][]byte{
		{},
		[]byte("bounce"),
		[]byte("BOUNCE\x00\x00\x00\x01"),
		legacyDMHeader,
		legacyOfferHeader,
	} {
		_, err := decodeProtocolHandshake(bad)
		assert.True(t, errors.Is(err, errInvalidHandshake))
	}
}

func TestRemoteDeviceProtocolHandshakeMatchingGeneration(t *testing.T) {
	t.Parallel()
	leftNet := newTestnet()
	rightNet := newTestnet()
	left := newRemoteDevice(rightNet.deviceID)
	right := newRemoteDevice(leftNet.deviceID)
	t.Cleanup(left.Shutdown)
	t.Cleanup(right.Shutdown)

	connectPair := func() (*socket, bool, *socket, bool) {
		c1, c2 := net.Pipe()
		t.Cleanup(func() {
			c1.Close()
			c2.Close()
		})
		type result struct {
			sock            *socket
			wasDisconnected bool
			err             error
		}
		resCh := make(chan result, 1)
		go func() {
			tun, err := performDeviceHandshake(c2, protocolGeneration, handshakeRoleAccepter, rightNet.deviceID, rightNet.sigGen, rightNet.pubSignKey, rightNet.privSignKey, NilID, defaultProtocolHandshakeTimeout)
			if err != nil {
				resCh <- result{err: err}
				return
			}
			s, wasDisc := right.AddTunnel(tun)
			resCh <- result{sock: s, wasDisconnected: wasDisc}
		}()

		tun1, err := performDeviceHandshake(c1, protocolGeneration, handshakeRoleDialer, leftNet.deviceID, leftNet.sigGen, leftNet.pubSignKey, leftNet.privSignKey, rightNet.deviceID, defaultProtocolHandshakeTimeout)
		assert.NoError(t, err)
		s1, wasDisc1 := left.AddTunnel(tun1)
		r2 := <-resCh
		assert.NoError(t, r2.err)
		return s1, wasDisc1, r2.sock, r2.wasDisconnected
	}

	s1, wasDisc1, s2, wasDisc2 := connectPair()
	assert.True(t, wasDisc1)
	assert.True(t, s1 != nil)
	assert.True(t, wasDisc2)
	assert.True(t, s2 != nil)

	assert.Equal(t, 1, left.ConnectedSockets())
	assert.Equal(t, 1, right.ConnectedSockets())

	// Frames flow cleanly once the handshake completes
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- writeFrame(s1.Underlying, typeKeepAlive, []byte("ping"), 0, nil)
	}()
	frameType, payload, _, _, err := readFrame(s2.Underlying, true)
	assert.NoError(t, err)
	assert.NoError(t, <-writeDone)
	assert.Equal(t, typeKeepAlive, frameType)
	assert.Equal(t, []byte("ping"), payload)

	// A second socket on the same remoteDevice reports wasDisconnected == false
	s3, wasDisc3, s4, wasDisc4 := connectPair()
	assert.False(t, wasDisc3)
	assert.True(t, s3 != nil)
	assert.False(t, wasDisc4)
	assert.True(t, s4 != nil)
	assert.Equal(t, 2, left.ConnectedSockets())
	assert.Equal(t, 2, right.ConnectedSockets())
}

func TestRemoteDeviceProtocolHandshakeRejectsMismatchedGeneration(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		localGen  uint32
		remoteGen uint32
	}{
		{name: "older_peer", localGen: protocolGeneration, remoteGen: protocolGeneration - 1},
		{name: "newer_peer", localGen: protocolGeneration, remoteGen: protocolGeneration + 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			leftNet := newTestnet()
			rightNet := newTestnet()
			c1, c2 := net.Pipe()
			t.Cleanup(func() {
				c1.Close()
				c2.Close()
			})

			rightErrCh := make(chan error, 1)
			go func() {
				_, err := performDeviceHandshake(c2, tc.remoteGen, handshakeRoleAccepter, rightNet.deviceID, rightNet.sigGen, rightNet.pubSignKey, rightNet.privSignKey, NilID, defaultProtocolHandshakeTimeout)
				rightErrCh <- err
			}()

			tun1, leftErr := performDeviceHandshake(c1, tc.localGen, handshakeRoleDialer, leftNet.deviceID, leftNet.sigGen, leftNet.pubSignKey, leftNet.privSignKey, rightNet.deviceID, defaultProtocolHandshakeTimeout)
			rightErr := <-rightErrCh

			assert.True(t, tun1 == nil)
			assert.True(t, errors.Is(leftErr, ErrIncompatibleProtocol))
			assert.True(t, errors.Is(rightErr, ErrIncompatibleProtocol))
		})
	}
}

func TestRemoteDeviceProtocolHandshakeRejectsInvalidAndTruncatedStreams(t *testing.T) {
	t.Parallel()
	localNet := newTestnet()

	t.Run("legacy_frame_header", func(t *testing.T) {
		server, client := net.Pipe()
		t.Cleanup(func() {
			server.Close()
			client.Close()
		})

		go func() {
			// Read server's banner while sending a raw pre-generation frame header
			go io.Copy(io.Discard, client)
			_ = writeFrame(client, typeKeepAlive, []byte("legacy"), 0, nil)
		}()

		tun, err := performDeviceHandshake(server, protocolGeneration, handshakeRoleAccepter, localNet.deviceID, localNet.sigGen, localNet.pubSignKey, localNet.privSignKey, NilID, defaultProtocolHandshakeTimeout)
		assert.True(t, tun == nil)
		assert.True(t, errors.Is(err, errInvalidHandshake))
	})

	t.Run("truncated_eof", func(t *testing.T) {
		server, client := net.Pipe()
		t.Cleanup(func() {
			server.Close()
			client.Close()
		})

		go func() {
			go io.Copy(io.Discard, client)
			_, _ = client.Write([]byte("bou"))
			client.Close()
		}()

		tun, err := performDeviceHandshake(server, protocolGeneration, handshakeRoleAccepter, localNet.deviceID, localNet.sigGen, localNet.pubSignKey, localNet.privSignKey, NilID, defaultProtocolHandshakeTimeout)
		assert.True(t, tun == nil)
		assert.True(t, err != nil)
	})
}

func TestRemoteDeviceProtocolHandshakeTimesOutSilentPeer(t *testing.T) {
	t.Parallel()
	localNet := newTestnet()
	server, client := net.Pipe()
	t.Cleanup(func() {
		server.Close()
		client.Close()
	})

	start := time.Now()
	tun, err := performDeviceHandshake(server, protocolGeneration, handshakeRoleAccepter, localNet.deviceID, localNet.sigGen, localNet.pubSignKey, localNet.privSignKey, NilID, 100*time.Millisecond)
	elapsed := time.Since(start)

	assert.True(t, tun == nil)
	assert.True(t, err != nil)
	assert.True(t, elapsed < 2*time.Second, "handshake should time out promptly")
}

func TestRemoteDeviceShutdownCancelsInFlightHandshake(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	server, client := net.Pipe()
	t.Cleanup(func() {
		server.Close()
		client.Close()
	})

	errCh := make(chan error, 1)
	go func() {
		_, err := me.insertConnectionIntoDevicePool(server, handshakeRoleAccepter, NilID)
		errCh <- err
	}()

	// Wait until the connection is registered as a pending handshake
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if me.devicePool.PendingHandshakeCount() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	me.devicePool.ClosePendingHandshakes()

	select {
	case err := <-errCh:
		assert.True(t, err != nil)
	case <-time.After(2 * time.Second):
		t.Fatal("closePendingHandshakes did not cancel in-flight device handshake")
	}
}

func startIncompatibleTestPeer(t *testing.T, remoteGen uint32) *testnet {
	t.Helper()
	peer := newTestnet()
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
	})
	go func() {
		for {
			select {
			case <-done:
				return
			case conn := <-peer.incoming:
				go func(c net.Conn) {
					_ = exchangeProtocolGeneration(c, remoteGen, defaultProtocolHandshakeTimeout)
					c.Close()
				}(conn)
			}
		}
	}()
	return peer
}

func TestBounceRejectsIncompatibleProtocolPeers(t *testing.T) {
	t.Parallel()
	t.Run("inbound_mismatch_closes_without_sending_frames", func(t *testing.T) {
		me := newBounceUser("Me")
		t.Cleanup(me.Shutdown)

		peer := newTestnet()
		conn, err := peer.Dial(me.network.Address())
		assert.NoError(t, err)
		t.Cleanup(func() { conn.Close() })

		// Send newer protocol generation and read server's response
		err = exchangeProtocolGeneration(conn, protocolGeneration+1, defaultProtocolHandshakeTimeout)
		assert.True(t, err != nil)

		// Give the accept goroutine a moment to settle and confirm no socket was admitted
		time.Sleep(50 * time.Millisecond)
		assert.Equal(t, 0, me.getRemoteDevice(peer.deviceID).ConnectedSockets())

		// No frames should follow on the closed connection
		buf := make([]byte, 16)
		_, readErr := conn.Read(buf)
		assert.True(t, readErr != nil)
	})

	t.Run("outbound_tryDialing_mismatch_records_failed_dial_cooldown", func(t *testing.T) {
		me := newBounceUser("Me")
		t.Cleanup(me.Shutdown)

		incompatible := startIncompatibleTestPeer(t, protocolGeneration+1)
		assert.NoError(t, me.database.Create(&listener{
			ID:        NewID(),
			DeviceID:  incompatible.deviceID,
			Timestamp: time.Now().Unix(),
			Network:   incompatible.Name(),
			Address:   incompatible.Address(),
		}).Error)
		ok := me.tryDialing(incompatible.deviceID, me.defaultNetworkPreference())
		assert.False(t, ok)
		assert.Equal(t, 0, me.getRemoteDevice(incompatible.deviceID).ConnectedSockets())
		assert.True(t, me.shouldCooldownDial(incompatible.deviceID), "incompatible peer must enter failed dial cooldown")
	})

	t.Run("pairing_and_add_user_requests_surface_incompatible_protocol", func(t *testing.T) {
		me := newBounceUser("Me")
		t.Cleanup(me.Shutdown)
		noProfile := newBounce()
		t.Cleanup(noProfile.Shutdown)

		incompatible := startIncompatibleTestPeer(t, protocolGeneration+1)
		syncString := fmt.Sprintf("%s://%s:%s:secret", incompatible.Name(), incompatible.Address(), incompatible.deviceID.String())

		err := me.requestToAddUser(syncString)
		assert.True(t, errors.Is(err, ErrIncompatibleProtocol))

		err = me.requestToManageEncryptedDevice(syncString)
		assert.True(t, errors.Is(err, ErrIncompatibleProtocol))

		err = noProfile.requestToSync(syncString)
		assert.True(t, errors.Is(err, ErrIncompatibleProtocol))
	})
}

func TestWireIntegersAreBigEndian(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)

	// DM retention & mute payloads
	assert.NoError(t, me.setDMRetention(alice.currentUserID(), 0x0102030405060708))
	assert.NoError(t, me.setDMMutedUntil(alice.currentUserID(), 0x0807060504030201))

	var dmRet updateDM
	assert.NoError(t, me.database.Where("type = ? AND actor = ?", updateDMTypeChangeRetention, me.currentUserID()).Order("timestamp DESC").First(&dmRet).Error)
	assert.Equal(t, []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}, dmRet.Data)

	var dmMute updateDM
	assert.NoError(t, me.database.Where("type = ? AND actor = ?", updateDMTypeChangeMutedUntil, me.currentUserID()).Order("timestamp DESC").First(&dmMute).Error)
	assert.Equal(t, []byte{0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01}, dmMute.Data)

	// Group retention & mute payloads
	assert.NoError(t, me.setGroupRetention(groupID, 0x1122334455667788))
	assert.NoError(t, me.setGroupMutedUntil(groupID, 0x2233445566778899))

	var grpRet updateGroup
	assert.NoError(t, me.database.Where("type = ? AND target = ?", updateGroupTypeChangeRetention, groupID).Order("timestamp DESC").First(&grpRet).Error)
	assert.Equal(t, []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88}, grpRet.Data)

	var grpMute updateGroup
	assert.NoError(t, me.database.Where("type = ? AND target = ?", updateGroupTypeChangeMutedUntil, groupID).Order("timestamp DESC").First(&grpMute).Error)
	assert.Equal(t, []byte{0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99}, grpMute.Data)

	// Settings default retention payloads
	me.SetNewGroupRetention(0x01020304)
	me.SetNewDMRetention(0x05060708)
	drainActions(t, me)

	var setGrpRet updateSettings
	assert.NoError(t, me.database.Where("type = ?", updateSettingsTypeSetDefaultGroupRetention).Order("timestamp DESC").First(&setGrpRet).Error)
	assert.Equal(t, []byte{0x00, 0x00, 0x00, 0x00, 0x01, 0x02, 0x03, 0x04}, setGrpRet.Data)

	var setDMRet updateSettings
	assert.NoError(t, me.database.Where("type = ?", updateSettingsTypeSetDefaultDMRetention).Order("timestamp DESC").First(&setDMRet).Error)
	assert.Equal(t, []byte{0x00, 0x00, 0x00, 0x00, 0x05, 0x06, 0x07, 0x08}, setDMRet.Data)

	// Encrypted chunk AES-GCM nonce encodes chunk index in big-endian
	nonce := encryptedChunkNonce(12, 0x01020304)
	assert.Equal(t, []byte{0, 0, 0, 0, 0, 0, 0, 0, 0x01, 0x02, 0x03, 0x04}, nonce)
}

func TestSyncStringIncludesDeviceIDAndPinsHandshake(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)

	// 4-part sync string round-trip
	raw := alice.newSyncString()
	netName, addr, devID, secret, err := me.parseSyncString(raw)
	assert.NoError(t, err)
	assert.Equal(t, alice.network.Name(), netName)
	assert.Equal(t, alice.network.Address(), addr)
	assert.Equal(t, alice.localDeviceID, devID)
	assert.True(t, len(secret) > 0)

	// Legacy 3-part sync string without device ID is rejected
	_, _, _, _, err = me.parseSyncString(alice.network.Name() + "://" + alice.network.Address() + ":deadbeef")
	assert.Error(t, err)

	// A sync string pointing at Alice's network address but pinning a DIFFERENT device ID must fail
	// the device handshake and never add Alice as a contact.
	wrongID := NewID()
	mismatched := alice.network.Name() + "://" + alice.network.Address() + ":" + wrongID.String() + ":" + secret
	err = me.requestToAddUser(mismatched)
	assert.Error(t, err)

	// Confirm Me did NOT connect to wrongID or add Alice
	assert.Equal(t, 0, me.getRemoteDevice(wrongID).ConnectedSockets())
	_, exists := me.getDeviceByID(alice.localDeviceID)
	assert.False(t, exists)
}
