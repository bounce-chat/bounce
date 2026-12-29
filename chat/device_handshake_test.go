package chat

import (
	"crypto/rand"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

func newTestDeviceIdentity(t *testing.T) (ID, uint32, []byte, []byte) {
	t.Helper()
	pub, priv, err := generateSigningKey()
	assert.NoError(t, err)
	return deviceIDFromSigningKey(signatureGenerationMLDSA87, pub), signatureGenerationMLDSA87, pub, priv
}

func TestDeviceHandshakeMutualAuthenticationAndDeviceTunnel(t *testing.T) {
	t.Parallel()
	dialerID, dialerGen, dialerPub, dialerPriv := newTestDeviceIdentity(t)
	accepterID, accepterGen, accepterPub, accepterPriv := newTestDeviceIdentity(t)

	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})

	type res struct {
		tunnel *deviceTunnel
		err    error
	}
	serverCh := make(chan res, 1)
	go func() {
		tun, err := performDeviceHandshake(serverConn, protocolGeneration, handshakeRoleAccepter, accepterID, accepterGen, accepterPub, accepterPriv, NilID, defaultProtocolHandshakeTimeout)
		serverCh <- res{tun, err}
	}()

	clientTun, err := performDeviceHandshake(clientConn, protocolGeneration, handshakeRoleDialer, dialerID, dialerGen, dialerPub, dialerPriv, accepterID, defaultProtocolHandshakeTimeout)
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

	// Verify application data flows cleanly over the authenticated deviceTunnel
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
}

func TestDeviceHandshakeRejectsUnexpectedIdentityBeforeSendingProof(t *testing.T) {
	t.Parallel()
	dialerID, dialerGen, dialerPub, dialerPriv := newTestDeviceIdentity(t)
	expectedID, _, _, _ := newTestDeviceIdentity(t)
	malloryID, malloryGen, malloryPub, _ := newTestDeviceIdentity(t)

	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})

	// Server completes Flights 1 & 2 claiming Mallory's key, then tries to read Flight 3 from dialer.
	// Dialer MUST close the connection before sending any Flight 3 bytes.
	serverSawProof := make(chan bool, 1)
	go func() {
		if err := exchangeProtocolGeneration(serverConn, protocolGeneration, defaultProtocolHandshakeTimeout); err != nil {
			serverSawProof <- false
			return
		}
		chal := make([]byte, deviceHandshakeChallengeSize)
		_, _ = rand.Read(chal)
		helloBytes, _ := msgpack.Marshal(deviceHandshakeHello{
			SignatureGeneration: malloryGen,
			PublicSigningKey:    malloryPub,
			Challenge:           chal,
		})
		if _, err := exchangeHandshakeMessage(serverConn, helloBytes, maxDeviceHandshakeHelloSize); err != nil {
			serverSawProof <- false
			return
		}
		// Now read whatever the dialer sends next; it must be closed/EOF without sending Flight 3.
		_ = serverConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var one [1]byte
		n, err := serverConn.Read(one[:])
		serverSawProof <- (n > 0 && err == nil)
	}()

	tun, err := performDeviceHandshake(clientConn, protocolGeneration, handshakeRoleDialer, dialerID, dialerGen, dialerPub, dialerPriv, expectedID, defaultProtocolHandshakeTimeout)
	assert.True(t, tun == nil)
	assert.True(t, errors.Is(err, errUnexpectedDeviceIdentity), "expected errUnexpectedDeviceIdentity, got %v", err)
	assert.False(t, <-serverSawProof, "dialer must close before sending Flight 3 proof when accepter identity mismatches")
	assert.NotEqual(t, expectedID, malloryID)
}

func TestDeviceHandshakeRejectsTamperedProofAndRoleSwap(t *testing.T) {
	t.Parallel()
	dialerID, dialerGen, dialerPub, dialerPriv := newTestDeviceIdentity(t)
	accepterID, accepterGen, accepterPub, accepterPriv := newTestDeviceIdentity(t)

	runBadAccepter := func(tamper func(dialerChal, accepterChal []byte) []byte) {
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		go func() {
			if err := exchangeProtocolGeneration(serverConn, protocolGeneration, defaultProtocolHandshakeTimeout); err != nil {
				return
			}
			accepterChal := make([]byte, deviceHandshakeChallengeSize)
			_, _ = rand.Read(accepterChal)
			helloBytes, _ := msgpack.Marshal(deviceHandshakeHello{
				SignatureGeneration: accepterGen,
				PublicSigningKey:    accepterPub,
				Challenge:           accepterChal,
			})
			peerHelloBytes, err := exchangeHandshakeMessage(serverConn, helloBytes, maxDeviceHandshakeHelloSize)
			if err != nil {
				return
			}
			var peerHello deviceHandshakeHello
			if unmarshalMsgpack(peerHelloBytes, &peerHello) != nil {
				return
			}
			badSig := tamper(peerHello.Challenge, accepterChal)
			proofBytes, _ := msgpack.Marshal(deviceHandshakeProof{Signature: badSig})
			_, _ = exchangeHandshakeMessage(serverConn, proofBytes, maxDeviceHandshakeProofSize)
		}()

		tun, err := performDeviceHandshake(clientConn, protocolGeneration, handshakeRoleDialer, dialerID, dialerGen, dialerPub, dialerPriv, accepterID, defaultProtocolHandshakeTimeout)
		assert.True(t, tun == nil)
		assert.True(t, errors.Is(err, errInvalidDeviceHandshake), "expected errInvalidDeviceHandshake, got %v", err)
	}

	// 1. Corrupted ML-DSA-87 signature bytes
	runBadAccepter(func(dialerChal, accepterChal []byte) []byte {
		tr := deviceHandshakeTranscript(protocolGeneration, handshakeRoleAccepter, dialerID, accepterID, dialerChal, accepterChal)
		sig, err := signWithDeviceKey(accepterGen, accepterPriv, tr, deviceHandshakeContext)
		assert.NoError(t, err)
		sig[0] ^= 0xff
		return sig
	})

	// 2. Role-swap reflection attack (accepter signs with handshakeRoleDialer instead of handshakeRoleAccepter)
	runBadAccepter(func(dialerChal, accepterChal []byte) []byte {
		tr := deviceHandshakeTranscript(protocolGeneration, handshakeRoleDialer, dialerID, accepterID, dialerChal, accepterChal)
		sig, err := signWithDeviceKey(accepterGen, accepterPriv, tr, deviceHandshakeContext)
		assert.NoError(t, err)
		return sig
	})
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
	assert.True(t, errors.Is(serverErr, errSelfConnection))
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
	assert.Equal(t, 0, me.getRemoteDevice(wrongID).connectedSockets())
	_, exists := me.getDeviceByID(alice.localDeviceID)
	assert.False(t, exists)
}
