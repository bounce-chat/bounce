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
	t.Cleanup(left.shutdown)
	t.Cleanup(right.shutdown)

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
			s, wasDisc := right.addTunnel(tun)
			resCh <- result{sock: s, wasDisconnected: wasDisc}
		}()

		tun1, err := performDeviceHandshake(c1, protocolGeneration, handshakeRoleDialer, leftNet.deviceID, leftNet.sigGen, leftNet.pubSignKey, leftNet.privSignKey, rightNet.deviceID, defaultProtocolHandshakeTimeout)
		assert.NoError(t, err)
		s1, wasDisc1 := left.addTunnel(tun1)
		r2 := <-resCh
		assert.NoError(t, r2.err)
		return s1, wasDisc1, r2.sock, r2.wasDisconnected
	}

	s1, wasDisc1, s2, wasDisc2 := connectPair()
	assert.True(t, wasDisc1)
	assert.True(t, s1 != nil)
	assert.True(t, wasDisc2)
	assert.True(t, s2 != nil)

	assert.Equal(t, 1, left.connectedSockets())
	assert.Equal(t, 1, right.connectedSockets())

	// Frames flow cleanly once the handshake completes
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- writeFrame(s1.underlying, typeKeepAlive, []byte("ping"), 0, nil)
	}()
	frameType, payload, _, _, err := readFrame(s2.underlying, true)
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
	assert.Equal(t, 2, left.connectedSockets())
	assert.Equal(t, 2, right.connectedSockets())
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
		me.devicePool.pendingMutex.Lock()
		pending := len(me.devicePool.pendingHandshakes)
		me.devicePool.pendingMutex.Unlock()
		if pending > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	me.devicePool.closePendingHandshakes()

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
		assert.Equal(t, 0, me.getRemoteDevice(peer.deviceID).connectedSockets())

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
		assert.Equal(t, 0, me.getRemoteDevice(incompatible.deviceID).connectedSockets())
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

func newMockTunnelForNet(t *testing.T, networkName string) *deviceTunnel {
	t.Helper()
	c1, c2 := net.Pipe()
	t.Cleanup(func() {
		c1.Close()
		c2.Close()
	})
	return &deviceTunnel{
		conn:          c1,
		underlyingNet: networkName,
	}
}

func TestRemoteDevicePerNetworkPruningAndChunkDutyHysteresis(t *testing.T) {
	t.Parallel()
	rd := newRemoteDevice(NewID())
	t.Cleanup(rd.shutdown)

	// Start with 1 tor socket (200ms RTT) and 1 i2p socket (300ms RTT): tor becomes chunkNetwork.
	tor1, wasDisc := rd.addTunnelWithRTT(newMockTunnelForNet(t, "tor"), 200*time.Millisecond)
	assert.True(t, wasDisc)
	assert.Equal(t, "tor", rd.chunkDutyNetwork())

	i2p1, wasDisc := rd.addTunnelWithRTT(newMockTunnelForNet(t, "i2p"), 300*time.Millisecond)
	assert.False(t, wasDisc)
	assert.Equal(t, "tor", rd.chunkDutyNetwork())
	assert.Equal(t, 1, rd.socketCountOnNetwork("tor"))
	assert.Equal(t, 1, rd.socketCountOnNetwork("i2p"))

	// Adding a 2nd and 3rd tor socket keeps 2 tor sockets and NEVER evicts i2p1.
	tor2, _ := rd.addTunnelWithRTT(newMockTunnelForNet(t, "tor"), 180*time.Millisecond)
	tor3, _ := rd.addTunnelWithRTT(newMockTunnelForNet(t, "tor"), 220*time.Millisecond)
	assert.Equal(t, 2, rd.socketCountOnNetwork("tor"))
	assert.Equal(t, 1, rd.socketCountOnNetwork("i2p"))
	assert.Equal(t, 3, rd.connectedSockets())

	tor3.Lock()
	tor3Alive := tor3.alive
	tor3.Unlock()
	assert.False(t, tor3Alive, "excess 3rd tor socket must be pruned")

	i2p1.Lock()
	i2p1Alive := i2p1.alive
	i2p1.Unlock()
	assert.True(t, i2p1Alive, "i2p socket must not be evicted by excess tor sockets")

	// Lowest-RTT socket on chunkNetwork (tor2 at 180ms vs tor1 at 200ms) holds chunkDuty.
	tor1.Lock()
	assert.False(t, tor1.chunkDuty)
	tor1.Unlock()
	tor2.Lock()
	assert.True(t, tor2.chunkDuty)
	tor2.Unlock()

	// Hysteresis: a single fast RTT sample on i2p must NOT immediately switch chunkNetwork.
	i2p1.Lock()
	i2p1.rtt = 50 * time.Millisecond
	i2p1.Unlock()
	rd.onSocketRTTUpdated()
	assert.Equal(t, "tor", rd.chunkDutyNetwork(), "single fast sample must not flap chunkDuty")

	// A second consecutive fast sample confirms the switch to i2p, trimming tor back to 1 socket.
	rd.onSocketRTTUpdated()
	assert.Equal(t, "i2p", rd.chunkDutyNetwork(), "second consecutive fast sample should switch chunkDuty to i2p")
	assert.Equal(t, 1, rd.socketCountOnNetwork("i2p"))
	assert.Equal(t, 1, rd.socketCountOnNetwork("tor"))
	i2p1.Lock()
	assert.True(t, i2p1.chunkDuty)
	i2p1.Unlock()

	// Closing i2p1 immediately promotes the surviving tor socket back to chunkDuty.
	i2p1.close()
	rd.pruneSockets()
	assert.Equal(t, "tor", rd.chunkDutyNetwork())
	assert.Equal(t, 1, rd.socketCountOnNetwork("tor"))
}

func TestKeepAlivePingPongUpdatesSocketRTT(t *testing.T) {
	t.Parallel()
	ping, nonce := newKeepAlivePing()
	kind, decoded, ok := decodeKeepAlivePingPong(ping.getPayload())
	assert.True(t, ok)
	assert.Equal(t, keepAliveKindPing, kind)
	assert.Equal(t, nonce, decoded)

	pong := newKeepAlivePong(nonce)
	kind, decoded, ok = decodeKeepAlivePingPong(pong.getPayload())
	assert.True(t, ok)
	assert.Equal(t, keepAliveKindPong, kind)
	assert.Equal(t, nonce, decoded)

	// Legacy payloads are cleanly ignored by ping/pong decoder.
	_, _, ok = decodeKeepAlivePingPong([]byte("keep-alive"))
	assert.False(t, ok)

	s := &socket{pongs: make(chan [8]byte, 4)}
	sent := s.nextKeepAlivePing()
	_, sentNonce, ok := decodeKeepAlivePingPong(sent.getPayload())
	assert.True(t, ok)
	time.Sleep(5 * time.Millisecond)

	// Mismatched nonce is ignored; matching nonce updates EWMA RTT.
	var wrongNonce [8]byte
	wrongNonce[0] = sentNonce[0] ^ 0xff
	assert.False(t, s.recordKeepAlivePong(wrongNonce))
	assert.True(t, s.recordKeepAlivePong(sentNonce))
	s.Lock()
	rtt := s.rtt
	s.Unlock()
	assert.True(t, rtt >= time.Millisecond)
}
