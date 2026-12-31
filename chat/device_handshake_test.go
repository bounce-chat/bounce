package chat

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

func newTestDeviceIdentity(t *testing.T) (ID, uint32, []byte, []byte) {
	t.Helper()
	sigGen, pub, priv, err := generateSigningKey()
	assert.NoError(t, err)
	return deviceIDFromSigningKey(sigGen, pub), sigGen, pub, priv
}

// newTestDeviceTunnelPair creates two connected encrypted deviceTunnels backed by an in-memory pipe
// with fresh random 64-byte directional keys.
func newTestDeviceTunnelPair(t *testing.T, leftID, rightID ID) (*deviceTunnel, *deviceTunnel) {
	t.Helper()
	leftConn, rightConn := net.Pipe()
	t.Cleanup(func() {
		_ = leftConn.Close()
		_ = rightConn.Close()
	})
	keySize := protocolSuite.Symmetric.KeySize()
	l2r := make([]byte, keySize)
	r2l := make([]byte, keySize)
	_, err := rand.Read(l2r)
	assert.NoError(t, err)
	_, err = rand.Read(r2l)
	assert.NoError(t, err)

	leftTun, err := newDeviceTunnel(leftConn, leftID, rightID, 0, nil, l2r, r2l)
	assert.NoError(t, err)
	rightTun, err := newDeviceTunnel(rightConn, rightID, leftID, 0, nil, r2l, l2r)
	assert.NoError(t, err)
	return leftTun, rightTun
}

// wireTapConn records every byte written to or read from its wrapped net.Conn.
type wireTapConn struct {
	net.Conn
	mu      sync.Mutex
	written []byte
	read    []byte
}

func (c *wireTapConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.mu.Lock()
		c.written = append(c.written, p[:n]...)
		c.mu.Unlock()
	}
	return n, err
}

func (c *wireTapConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.mu.Lock()
		c.read = append(c.read, p[:n]...)
		c.mu.Unlock()
	}
	return n, err
}

func (c *wireTapConn) snapshotWritten() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.written...)
}

func (c *wireTapConn) snapshotRead() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.read...)
}

func TestDeviceHandshakeMutualAuthenticationAndDeviceTunnel(t *testing.T) {
	t.Parallel()
	dialerID, dialerGen, dialerPub, dialerPriv := newTestDeviceIdentity(t)
	accepterID, accepterGen, accepterPub, accepterPriv := newTestDeviceIdentity(t)

	rawClient, rawServer := net.Pipe()
	clientTap := &wireTapConn{Conn: rawClient}
	t.Cleanup(func() {
		_ = rawClient.Close()
		_ = rawServer.Close()
	})

	type res struct {
		tunnel *deviceTunnel
		err    error
	}
	serverCh := make(chan res, 1)
	go func() {
		tun, err := performDeviceHandshake(rawServer, protocolGeneration, handshakeRoleAccepter, accepterID, accepterGen, accepterPub, accepterPriv, NilID, defaultProtocolHandshakeTimeout)
		serverCh <- res{tun, err}
	}()

	clientTun, err := performDeviceHandshake(clientTap, protocolGeneration, handshakeRoleDialer, dialerID, dialerGen, dialerPub, dialerPriv, accepterID, defaultProtocolHandshakeTimeout)
	assert.NoError(t, err)
	serverRes := <-serverCh
	assert.NoError(t, serverRes.err)

	assert.Equal(t, dialerID, clientTun.LocalDeviceID())
	assert.Equal(t, accepterID, clientTun.RemoteDeviceID())
	assert.Equal(t, dialerID.String(), clientTun.LocalAddr().String())
	assert.Equal(t, accepterID.String(), clientTun.RemoteAddr().String())
	assert.Equal(t, "bounce", clientTun.RemoteAddr().Network())
	assert.Equal(t, accepterPub, clientTun.peerPublicKey)

	assert.Equal(t, accepterID, serverRes.tunnel.LocalDeviceID())
	assert.Equal(t, dialerID, serverRes.tunnel.RemoteDeviceID())
	assert.Equal(t, dialerPub, serverRes.tunnel.peerPublicKey)

	// Identity-hiding check: neither peer's public signing key may appear in cleartext on the wire.
	hsWritten := clientTap.snapshotWritten()
	hsRead := clientTap.snapshotRead()
	assert.False(t, bytes.Contains(hsWritten, dialerPub[:32]), "dialer signing key must be encrypted on the wire")
	assert.False(t, bytes.Contains(hsRead, accepterPub[:32]), "accepter signing key must be encrypted on the wire")

	// Verify application data flows cleanly over the encrypted deviceTunnel in both directions.
	done := make(chan error, 1)
	go func() {
		_, wErr := clientTun.Write([]byte("ping"))
		done <- wErr
	}()
	buf := make([]byte, 4)
	_, err = io.ReadFull(serverRes.tunnel, buf)
	assert.NoError(t, err)
	assert.NoError(t, <-done)
	assert.Equal(t, "ping", string(buf))

	go func() {
		_, wErr := serverRes.tunnel.Write([]byte("pong"))
		done <- wErr
	}()
	_, err = io.ReadFull(clientTun, buf)
	assert.NoError(t, err)
	assert.NoError(t, <-done)
	assert.Equal(t, "pong", string(buf))
}

// runAccepterKEM performs Flight 0 + Flight 1 as an accepter and returns the handshake-encrypted tunnel
// and kemTranscriptHash so adversarial tests can craft malformed Flight 2a identity proofs.
func runAccepterKEM(t *testing.T, serverConn net.Conn) (*deviceTunnel, []byte, error) {
	t.Helper()
	if err := exchangeProtocolGeneration(serverConn, protocolGeneration, defaultProtocolHandshakeTimeout); err != nil {
		return nil, nil, err
	}
	initBytes, err := readHandshakeMessage(serverConn, maxDeviceHandshakeKEMInitSize)
	if err != nil {
		return nil, nil, err
	}
	var initMsg deviceHandshakeKEMInit
	if err := unmarshalMsgpack(initBytes, &initMsg); err != nil {
		return nil, nil, err
	}
	accepterChal := make([]byte, deviceHandshakeChallengeSize)
	_, _ = rand.Read(accepterChal)
	sharedSecret, kemCT, err := protocolSuite.KEM.Encapsulate(initMsg.EphemeralKEMPublicKey)
	if err != nil {
		return nil, nil, err
	}
	replyBytes, err := msgpack.Marshal(deviceHandshakeKEMReply{
		Challenge:     accepterChal,
		KEMCiphertext: kemCT,
	})
	if err != nil {
		return nil, nil, err
	}
	if err := writeHandshakeMessage(serverConn, replyBytes); err != nil {
		return nil, nil, err
	}
	kemHash := deviceHandshakeKEMTranscript(protocolGeneration, initMsg.Challenge, accepterChal, initMsg.EphemeralKEMPublicKey, kemCT)
	hsSend, hsRecv, err := deriveDirectionalTransportKeys(sharedSecret, kemHash, deviceHandshakeKeyDialerToAccepter, deviceHandshakeKeyAccepterToDialer, handshakeRoleAccepter)
	if err != nil {
		return nil, nil, err
	}
	tun, err := newDeviceTunnel(serverConn, NilID, NilID, 0, nil, hsSend, hsRecv)
	return tun, kemHash, err
}

func TestDeviceHandshakeRejectsUnexpectedIdentityBeforeSendingProof(t *testing.T) {
	t.Parallel()
	dialerID, dialerGen, dialerPub, dialerPriv := newTestDeviceIdentity(t)
	expectedID, _, _, _ := newTestDeviceIdentity(t)
	malloryID, malloryGen, malloryPub, malloryPriv := newTestDeviceIdentity(t)

	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})

	// Accepter completes KEM and sends Mallory's identity proof in Flight 2a, then waits for Flight 2b.
	// Dialer MUST close the connection before sending its identity or proof.
	serverSawDialerProof := make(chan bool, 1)
	go func() {
		tun, kemHash, err := runAccepterKEM(t, serverConn)
		if err != nil {
			serverSawDialerProof <- false
			return
		}
		tr := deviceHandshakeIdentityTranscript(protocolGeneration, handshakeRoleAccepter, kemHash, NilID, malloryID)
		sig, err := signWithDeviceKey(malloryGen, malloryPriv, tr, deviceHandshakeContext)
		if err != nil {
			serverSawDialerProof <- false
			return
		}
		proofBytes, _ := msgpack.Marshal(deviceHandshakeIdentityProof{
			SignatureGeneration: malloryGen,
			PublicSigningKey:    malloryPub,
			Signature:           sig,
		})
		if err := writeHandshakeMessage(tun, proofBytes); err != nil {
			serverSawDialerProof <- false
			return
		}
		_ = serverConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var one [1]byte
		n, err := serverConn.Read(one[:])
		serverSawDialerProof <- (n > 0 && err == nil)
	}()

	tun, err := performDeviceHandshake(clientConn, protocolGeneration, handshakeRoleDialer, dialerID, dialerGen, dialerPub, dialerPriv, expectedID, defaultProtocolHandshakeTimeout)
	assert.True(t, tun == nil)
	assert.True(t, errors.Is(err, errUnexpectedDeviceIdentity), "expected errUnexpectedDeviceIdentity, got %v", err)
	assert.False(t, <-serverSawDialerProof, "dialer must close before revealing its identity/proof when accepter identity mismatches")
	assert.NotEqual(t, expectedID, malloryID)
}

func TestDeviceHandshakeRejectsTamperedProofRoleSwapAndKEMTamper(t *testing.T) {
	t.Parallel()
	dialerID, dialerGen, dialerPub, dialerPriv := newTestDeviceIdentity(t)
	accepterID, accepterGen, accepterPub, accepterPriv := newTestDeviceIdentity(t)

	runBadAccepter := func(tamper func(kemHash []byte) []byte) {
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		go func() {
			tun, kemHash, err := runAccepterKEM(t, serverConn)
			if err != nil {
				return
			}
			badSig := tamper(kemHash)
			proofBytes, _ := msgpack.Marshal(deviceHandshakeIdentityProof{
				SignatureGeneration: accepterGen,
				PublicSigningKey:    accepterPub,
				Signature:           badSig,
			})
			_ = writeHandshakeMessage(tun, proofBytes)
		}()

		tun, err := performDeviceHandshake(clientConn, protocolGeneration, handshakeRoleDialer, dialerID, dialerGen, dialerPub, dialerPriv, accepterID, defaultProtocolHandshakeTimeout)
		assert.True(t, tun == nil)
		assert.True(t, errors.Is(err, errInvalidDeviceHandshake), "expected errInvalidDeviceHandshake, got %v", err)
	}

	// 1. Corrupted signature bytes
	runBadAccepter(func(kemHash []byte) []byte {
		tr := deviceHandshakeIdentityTranscript(protocolGeneration, handshakeRoleAccepter, kemHash, NilID, accepterID)
		sig, err := signWithDeviceKey(accepterGen, accepterPriv, tr, deviceHandshakeContext)
		assert.NoError(t, err)
		sig[0] ^= 0xff
		return sig
	})

	// 2. Role-swap reflection attack (accepter signs with handshakeRoleDialer instead of handshakeRoleAccepter)
	runBadAccepter(func(kemHash []byte) []byte {
		tr := deviceHandshakeIdentityTranscript(protocolGeneration, handshakeRoleDialer, kemHash, NilID, accepterID)
		sig, err := signWithDeviceKey(accepterGen, accepterPriv, tr, deviceHandshakeContext)
		assert.NoError(t, err)
		return sig
	})

	// 3. MITM tampering with KEMCiphertext in Flight 1 breaks key agreement and fails Flight 2 decryption.
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	go func() {
		if err := exchangeProtocolGeneration(serverConn, protocolGeneration, defaultProtocolHandshakeTimeout); err != nil {
			return
		}
		initBytes, err := readHandshakeMessage(serverConn, maxDeviceHandshakeKEMInitSize)
		if err != nil {
			return
		}
		var initMsg deviceHandshakeKEMInit
		if unmarshalMsgpack(initBytes, &initMsg) != nil {
			return
		}
		accepterChal := make([]byte, deviceHandshakeChallengeSize)
		_, _ = rand.Read(accepterChal)
		sharedSecret, kemCT, err := protocolSuite.KEM.Encapsulate(initMsg.EphemeralKEMPublicKey)
		if err != nil {
			return
		}
		// Corrupt a byte of kemCT on the wire while encrypting Flight 2a with the uncorrupted sharedSecret.
		tamperedCT := append([]byte(nil), kemCT...)
		tamperedCT[0] ^= 0xff
		replyBytes, _ := msgpack.Marshal(deviceHandshakeKEMReply{
			Challenge:     accepterChal,
			KEMCiphertext: tamperedCT,
		})
		if writeHandshakeMessage(serverConn, replyBytes) != nil {
			return
		}
		kemHash := deviceHandshakeKEMTranscript(protocolGeneration, initMsg.Challenge, accepterChal, initMsg.EphemeralKEMPublicKey, kemCT)
		hsSend, hsRecv, err := deriveDirectionalTransportKeys(sharedSecret, kemHash, deviceHandshakeKeyDialerToAccepter, deviceHandshakeKeyAccepterToDialer, handshakeRoleAccepter)
		if err != nil {
			return
		}
		tun, err := newDeviceTunnel(serverConn, accepterID, NilID, 0, nil, hsSend, hsRecv)
		if err != nil {
			return
		}
		tr := deviceHandshakeIdentityTranscript(protocolGeneration, handshakeRoleAccepter, kemHash, NilID, accepterID)
		sig, _ := signWithDeviceKey(accepterGen, accepterPriv, tr, deviceHandshakeContext)
		proofBytes, _ := msgpack.Marshal(deviceHandshakeIdentityProof{
			SignatureGeneration: accepterGen,
			PublicSigningKey:    accepterPub,
			Signature:           sig,
		})
		_ = writeHandshakeMessage(tun, proofBytes)
	}()

	tun, err := performDeviceHandshake(clientConn, protocolGeneration, handshakeRoleDialer, dialerID, dialerGen, dialerPub, dialerPriv, accepterID, defaultProtocolHandshakeTimeout)
	assert.True(t, tun == nil)
	assert.Error(t, err, "tampered KEMCiphertext must fail the handshake")
}

func TestDeviceHandshakeRejectsSelfConnection(t *testing.T) {
	t.Parallel()
	devID, gen, pub, priv := newTestDeviceIdentity(t)

	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})

	errCh := make(chan error, 1)
	go func() {
		_, err := performDeviceHandshake(serverConn, protocolGeneration, handshakeRoleAccepter, devID, gen, pub, priv, NilID, defaultProtocolHandshakeTimeout)
		errCh <- err
	}()

	_, clientErr := performDeviceHandshake(clientConn, protocolGeneration, handshakeRoleDialer, devID, gen, pub, priv, NilID, defaultProtocolHandshakeTimeout)
	serverErr := <-errCh
	assert.True(t, errors.Is(clientErr, errSelfConnection))
	assert.Error(t, serverErr)
}

func TestDeviceHandshakeProtocolGenerationMismatchFailsFast(t *testing.T) {
	t.Parallel()
	dialerID, dialerGen, dialerPub, dialerPriv := newTestDeviceIdentity(t)
	accepterID, accepterGen, accepterPub, accepterPriv := newTestDeviceIdentity(t)

	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})

	errCh := make(chan error, 1)
	go func() {
		_, err := performDeviceHandshake(serverConn, protocolGeneration+1, handshakeRoleAccepter, accepterID, accepterGen, accepterPub, accepterPriv, NilID, defaultProtocolHandshakeTimeout)
		errCh <- err
	}()

	_, clientErr := performDeviceHandshake(clientConn, protocolGeneration, handshakeRoleDialer, dialerID, dialerGen, dialerPub, dialerPriv, accepterID, defaultProtocolHandshakeTimeout)
	serverErr := <-errCh
	assert.True(t, errors.Is(clientErr, ErrIncompatibleProtocol))
	assert.True(t, errors.Is(serverErr, ErrIncompatibleProtocol))
}

func TestSyncStringIncludesDeviceIDAndPinsHandshake(t *testing.T) {
	t.Parallel()
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)

	// 4-part sync string round-trip
	raw := alice.newSyncString()
	endpoints, devID, secret, err := me.parseSyncString(raw)
	assert.NoError(t, err)
	assert.Equal(t, 1, len(endpoints))
	assert.Equal(t, alice.network.Name(), endpoints[0].Network)
	assert.Equal(t, alice.network.Address(), endpoints[0].Address)
	assert.Equal(t, alice.localDeviceID, devID)
	assert.True(t, len(secret) > 0)

	// Legacy 3-part sync string without device ID is rejected
	_, _, _, err = me.parseSyncString(alice.network.Name() + "://" + alice.network.Address() + ":deadbeef")
	assert.Error(t, err)

	// A sync string pointing at Alice's network address but pinning a DIFFERENT device ID must fail
	// the device handshake and never add Alice as a contact.
	wrongID := NewID()
	mismatched := alice.network.Name() + "://" + alice.network.Address() + ":" + wrongID.String() + ":" + secret
	err = me.requestToAddUser(mismatched)
	assert.Error(t, err)

	// Confirm Me did NOT connect to wrongID or add Alice
	assert.Equal(t, 0, me.getRemoteDevice(wrongID).connectedSockets())
	_, exists := me.getDeviceByID(alice.localDeviceID)
	assert.False(t, exists)
}

func TestDeviceTunnelFixedSizeWireEncryptionAndChaff(t *testing.T) {
	t.Parallel()
	rawClient, rawServer := net.Pipe()
	clientTap := &wireTapConn{Conn: rawClient}
	t.Cleanup(func() {
		_ = rawClient.Close()
		_ = rawServer.Close()
	})

	keySize := protocolSuite.Symmetric.KeySize()
	c2s := make([]byte, keySize)
	s2c := make([]byte, keySize)
	_, err := rand.Read(c2s)
	assert.NoError(t, err)
	_, err = rand.Read(s2c)
	assert.NoError(t, err)

	clientTun, err := newDeviceTunnel(clientTap, NewID(), NewID(), 0, nil, c2s, s2c)
	assert.NoError(t, err)
	serverTun, err := newDeviceTunnel(rawServer, NewID(), NewID(), 0, nil, s2c, c2s)
	assert.NoError(t, err)

	// Empty Write(nil) must emit 0 wire bytes.
	n, err := clientTun.Write(nil)
	assert.NoError(t, err)
	assert.Equal(t, 0, n)
	assert.Equal(t, 0, len(clientTap.snapshotWritten()))

	// Build payloads covering small, exact boundary, and multi-cell writes.
	secretMarker := []byte("UNIQUE-BOUNCE-TRANSPORT-PLAINTEXT-MARKER-987654321")
	multiCell := make([]byte, clientTun.maxDataSize*3+777)
	for i := range multiCell {
		multiCell[i] = byte(i*31 + 7)
	}
	copy(multiCell[100:], secretMarker)
	exactBoundary := bytes.Repeat([]byte{0x42}, clientTun.maxDataSize)
	overBoundary := bytes.Repeat([]byte{0x5a}, clientTun.maxDataSize+1)

	writes := [][]byte{
		secretMarker,
		exactBoundary,
		overBoundary,
		multiCell,
	}

	var expected []byte
	for _, w := range writes {
		expected = append(expected, w...)
	}

	writeErrCh := make(chan error, 1)
	go func() {
		// Interleave pure chaff cells before, between, and after real writes.
		if err := clientTun.SendChaff(); err != nil {
			writeErrCh <- err
			return
		}
		for _, w := range writes {
			if _, err := clientTun.Write(w); err != nil {
				writeErrCh <- err
				return
			}
			if err := clientTun.SendChaff(); err != nil {
				writeErrCh <- err
				return
			}
		}
		writeErrCh <- nil
	}()

	// Read with tiny (1-byte) reads first, then regular reads, verifying transparent buffering & chaff skipping.
	got := make([]byte, len(expected))
	for i := 0; i < 16; i++ {
		readN, readErr := serverTun.Read(got[i : i+1])
		assert.NoError(t, readErr)
		assert.Equal(t, 1, readN)
	}
	_, err = io.ReadFull(serverTun, got[16:])
	assert.NoError(t, err)
	assert.Equal(t, expected, got)

	// Drain the trailing chaff cell by sending a final 1-byte sentinel and reading it.
	go func() {
		_, _ = clientTun.Write([]byte{'!'})
	}()
	var sentinel [1]byte
	_, err = io.ReadFull(serverTun, sentinel[:])
	assert.NoError(t, err)
	assert.Equal(t, byte('!'), sentinel[0])
	assert.NoError(t, <-writeErrCh)

	// Raw wire inspection: total bytes must be an exact multiple of 8 KiB, and plaintext must never appear.
	rawWire := clientTap.snapshotWritten()
	assert.True(t, len(rawWire) > 0)
	assert.Equal(t, 0, len(rawWire)%transportWireFrameSize, "wire bytes must always be exact 8 KiB cells")
	assert.False(t, bytes.Contains(rawWire, secretMarker), "plaintext marker must never appear on the wire")
}

func TestDeviceTunnelRejectsTamperReplayReorderAndTruncation(t *testing.T) {
	t.Parallel()
	keySize := protocolSuite.Symmetric.KeySize()
	c2s := make([]byte, keySize)
	s2c := make([]byte, keySize)
	_, err := rand.Read(c2s)
	assert.NoError(t, err)
	_, err = rand.Read(s2c)
	assert.NoError(t, err)

	// Helper to capture two genuine encrypted wire cells from a fresh tunnel.
	captureCells := func() ([]byte, []byte) {
		cConn, sConn := net.Pipe()
		defer cConn.Close()
		defer sConn.Close()
		tun, err := newDeviceTunnel(cConn, NewID(), NewID(), 0, nil, c2s, s2c)
		assert.NoError(t, err)
		go func() {
			_, _ = tun.Write([]byte("cell-zero"))
			_, _ = tun.Write([]byte("cell-one"))
		}()
		cell0 := make([]byte, transportWireFrameSize)
		cell1 := make([]byte, transportWireFrameSize)
		_, err = io.ReadFull(sConn, cell0)
		assert.NoError(t, err)
		_, err = io.ReadFull(sConn, cell1)
		assert.NoError(t, err)
		return cell0, cell1
	}

	feedAndExpectFail := func(name string, wireBytes []byte, readBytes int) {
		t.Helper()
		cConn, sConn := net.Pipe()
		defer cConn.Close()
		defer sConn.Close()
		recvTun, err := newDeviceTunnel(sConn, NewID(), NewID(), 0, nil, s2c, c2s)
		assert.NoError(t, err)
		go func() {
			_, _ = cConn.Write(wireBytes)
			_ = cConn.Close()
		}()
		buf := make([]byte, readBytes)
		_, readErr := io.ReadFull(recvTun, buf)
		assert.Error(t, readErr, "%s must fail Read", name)
	}

	// 1. Single bit flip in ciphertext
	cell0, _ := captureCells()
	tampered := append([]byte(nil), cell0...)
	tampered[123] ^= 0x01
	feedAndExpectFail("tampered ciphertext", tampered, 9)

	// 2. Single bit flip in outer AES-GCM tag (last byte)
	tamperedTag := append([]byte(nil), cell0...)
	tamperedTag[len(tamperedTag)-1] ^= 0x80
	feedAndExpectFail("tampered tag", tamperedTag, 9)

	// 3. Replay cell 0 as cell 1
	cell0, _ = captureCells()
	replayed := append(append([]byte(nil), cell0...), cell0...)
	feedAndExpectFail("replayed cell", replayed, len("cell-zero")+len("cell-zero"))

	// 4. Reorder cell 1 before cell 0
	cell0, cell1 := captureCells()
	reordered := append(append([]byte(nil), cell1...), cell0...)
	feedAndExpectFail("reordered cells", reordered, len("cell-one"))

	// 5. Truncated cell
	feedAndExpectFail("truncated cell", cell0[:transportWireFrameSize/2], 9)
}

func TestDeviceTunnelSilentRekeyAcrossInterval(t *testing.T) {
	t.Parallel()
	leftTun, rightTun := newTestDeviceTunnelPair(t, NewID(), NewID())
	leftTun.rekeyEvery = 3
	rightTun.rekeyEvery = 3

	const messages = 20
	errCh := make(chan error, 2)
	go func() {
		for i := 0; i < messages; i++ {
			if i%4 == 0 {
				if err := leftTun.SendChaff(); err != nil {
					errCh <- err
					return
				}
			}
			msg := bytes.Repeat([]byte{byte(i + 1)}, 64)
			if _, err := leftTun.Write(msg); err != nil {
				errCh <- err
				return
			}
		}
		errCh <- nil
	}()
	go func() {
		for i := 0; i < messages; i++ {
			msg := bytes.Repeat([]byte{byte(0x80 + i)}, 64)
			if _, err := rightTun.Write(msg); err != nil {
				errCh <- err
				return
			}
		}
		errCh <- nil
	}()

	buf := make([]byte, 64)
	for i := 0; i < messages; i++ {
		_, err := io.ReadFull(rightTun, buf)
		assert.NoError(t, err)
		assert.Equal(t, bytes.Repeat([]byte{byte(i + 1)}, 64), buf)

		_, err = io.ReadFull(leftTun, buf)
		assert.NoError(t, err)
		assert.Equal(t, bytes.Repeat([]byte{byte(0x80 + i)}, 64), buf)
	}
	assert.NoError(t, <-errCh)
	assert.NoError(t, <-errCh)

	leftTun.writeMu.Lock()
	leftSendEpoch := leftTun.sendEpoch
	leftTun.writeMu.Unlock()
	rightTun.readMu.Lock()
	rightRecvEpoch := rightTun.recvEpoch
	rightTun.readMu.Unlock()
	assert.True(t, leftSendEpoch >= 8, "expected multiple silent rekeys, got epoch %d", leftSendEpoch)
	assert.Equal(t, leftSendEpoch, rightRecvEpoch)
}

func TestDeviceTunnelConcurrentWriteAndChaff(t *testing.T) {
	t.Parallel()
	leftTun, rightTun := newTestDeviceTunnelPair(t, NewID(), NewID())

	const totalChunks = 40
	const chunkSize = 128

	var expected bytes.Buffer
	for i := 0; i < totalChunks; i++ {
		expected.Write(bytes.Repeat([]byte{byte(i)}, chunkSize))
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < totalChunks; i++ {
			assert.NoError(t, leftTun.SendChaff())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < totalChunks; i++ {
			payload := bytes.Repeat([]byte{byte(i)}, chunkSize)
			n, err := leftTun.Write(payload)
			assert.NoError(t, err)
			assert.Equal(t, chunkSize, n)
		}
	}()
	// Close leftTun only after both writers finish so trailing chaff cells are also drained.
	go func() {
		wg.Wait()
		_ = leftTun.Close()
	}()

	got, err := io.ReadAll(rightTun)
	assert.NoError(t, err)
	assert.Equal(t, expected.Bytes(), got)
}

func TestDeviceTunnelReadTimeoutPreservesConnectionAndPartialCell(t *testing.T) {
	t.Parallel()
	// 1. Timeout when idle must not close the tunnel; subsequent writes and reads still work.
	leftTun, rightTun := newTestDeviceTunnelPair(t, NewID(), NewID())
	assert.NoError(t, rightTun.SetReadDeadline(time.Now().Add(20*time.Millisecond)))
	buf := make([]byte, 16)
	_, err := rightTun.Read(buf)
	var ne net.Error
	assert.True(t, errors.As(err, &ne))
	assert.True(t, ne.Timeout())

	assert.NoError(t, rightTun.SetReadDeadline(time.Time{}))
	go func() {
		_, _ = leftTun.Write([]byte("after-idle-timeout"))
	}()
	got := make([]byte, len("after-idle-timeout"))
	_, err = io.ReadFull(rightTun, got)
	assert.NoError(t, err)
	assert.Equal(t, []byte("after-idle-timeout"), got)

	// 2. Timeout mid-cell must preserve already-read wire bytes so the next Read completes decryption.
	keySize := protocolSuite.Symmetric.KeySize()
	c2s := randomTestBytes(keySize)
	s2c := randomTestBytes(keySize)
	capClient, capServer := net.Pipe()
	defer capClient.Close()
	defer capServer.Close()
	sender, err := newDeviceTunnel(capClient, NewID(), NewID(), 0, nil, c2s, s2c)
	assert.NoError(t, err)
	go func() {
		_, _ = sender.Write([]byte("split-cell-payload"))
	}()
	cell := make([]byte, transportWireFrameSize)
	_, err = io.ReadFull(capServer, cell)
	assert.NoError(t, err)

	wireLeft, wireRight := net.Pipe()
	defer wireLeft.Close()
	defer wireRight.Close()
	receiver, err := newDeviceTunnel(wireRight, NewID(), NewID(), 0, nil, s2c, c2s)
	assert.NoError(t, err)

	halfDone := make(chan struct{})
	sendRest := make(chan struct{})
	assert.NoError(t, receiver.SetReadDeadline(time.Now().Add(40*time.Millisecond)))
	go func() {
		_, _ = wireLeft.Write(cell[:1000])
		close(halfDone)
		<-sendRest
		_, _ = wireLeft.Write(cell[1000:])
	}()
	_, err = receiver.Read(make([]byte, 32))
	<-halfDone
	assert.True(t, errors.As(err, &ne))
	assert.True(t, ne.Timeout())

	assert.NoError(t, receiver.SetReadDeadline(time.Time{}))
	close(sendRest)
	got = make([]byte, len("split-cell-payload"))
	_, err = io.ReadFull(receiver, got)
	assert.NoError(t, err)
	assert.Equal(t, []byte("split-cell-payload"), got)
}
