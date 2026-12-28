package chat

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/zeebo/blake3"
)

type handshakeRole uint8

const (
	handshakeRoleDialer   handshakeRole = 0
	handshakeRoleAccepter handshakeRole = 1
)

const (
	deviceHandshakeChallengeSize    = 32
	maxDeviceHandshakeHelloSize     = 4096
	maxDeviceHandshakeProofSize     = 8192
	deviceHandshakeTranscriptDomain = "bounce-device-handshake-transcript:"
)

var (
	errUnexpectedDeviceIdentity = errors.New("remote device presented an unexpected signing identity")
	errInvalidDeviceHandshake   = errors.New("invalid device handshake")
	errSelfConnection           = errors.New("refusing device handshake with local device identity")
)

// deviceAddr is the net.Addr reported by deviceTunnel, carrying the authenticated Bounce device ID.
type deviceAddr struct {
	id ID
}

func (a deviceAddr) Network() string { return "bounce" }
func (a deviceAddr) String() string  { return a.id.String() }
func (a deviceAddr) DeviceID() ID    { return a.id }

// deviceTunnel wraps a network connection after the bidirectional device handshake has authenticated both
// endpoints' ML-DSA-87 signing keys, presenting the local and remote Bounce device IDs as LocalAddr and RemoteAddr.
type deviceTunnel struct {
	net.Conn
	localID        ID
	remoteID       ID
	peerSigGen     uint32
	peerPublicKey  []byte
	underlyingNet  string
	underlyingAddr string
}

func (t *deviceTunnel) LocalAddr() net.Addr  { return deviceAddr{id: t.localID} }
func (t *deviceTunnel) RemoteAddr() net.Addr { return deviceAddr{id: t.remoteID} }
func (t *deviceTunnel) LocalDeviceID() ID    { return t.localID }
func (t *deviceTunnel) RemoteDeviceID() ID   { return t.remoteID }

type deviceHandshakeHello struct {
	SignatureGeneration uint32
	PublicSigningKey    []byte
	Challenge           []byte
}

type deviceHandshakeProof struct {
	Signature []byte
}

func writeHandshakeMessage(conn net.Conn, data []byte) error {
	header := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	if err := writeAll(conn, header); err != nil {
		return err
	}
	return writeAll(conn, data)
}

func readHandshakeMessage(conn net.Conn, maxSize uint32) ([]byte, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(lenBuf[:])
	if size == 0 || size > maxSize {
		return nil, errInvalidDeviceHandshake
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(conn, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// exchangeHandshakeMessage sends outgoing and reads incoming concurrently so the flight completes without
// deadlocking on unbuffered net.Pipe connections.
func exchangeHandshakeMessage(conn net.Conn, outgoing []byte, maxIncoming uint32) ([]byte, error) {
	writeErrCh := make(chan error, 1)
	go func() {
		err := writeHandshakeMessage(conn, outgoing)
		if err != nil {
			conn.Close()
		}
		writeErrCh <- err
	}()

	incoming, readErr := readHandshakeMessage(conn, maxIncoming)
	if readErr != nil {
		conn.Close()
		<-writeErrCh
		return nil, readErr
	}
	if writeErr := <-writeErrCh; writeErr != nil {
		conn.Close()
		return nil, writeErr
	}
	return incoming, nil
}

func deviceHandshakeTranscript(generation uint32, signerRole handshakeRole, dialerID, accepterID ID, dialerChallenge, accepterChallenge []byte) []byte {
	hasher := blake3.New()
	hasher.Write([]byte(deviceHandshakeTranscriptDomain))
	hasher.Write(binary.BigEndian.AppendUint32(nil, generation))
	hasher.Write([]byte{byte(signerRole)})
	hasher.Write(dialerID[:])
	hasher.Write(accepterID[:])
	hasher.Write(dialerChallenge)
	hasher.Write(accepterChallenge)
	return hasher.Sum(nil)
}

// performDeviceHandshake runs the full bidirectional device handshake over conn:
//  1. Protocol generation banner ("bounce" || uint32BE(generation))
//  2. Identity & challenge exchange (SignatureGeneration, PublicSigningKey, 32-byte random challenge)
//  3. Transcript-bound ML-DSA-87 ownership proof from both sides
//
// If role == handshakeRoleDialer and expectedPeerID != NilID, the dialer verifies the accepter's declared key
// matches expectedPeerID before sending its own proof.  Any failure closes conn.
func performDeviceHandshake(
	conn net.Conn,
	expectedGeneration uint32,
	role handshakeRole,
	localID ID,
	localSigGen uint32,
	localPubKey []byte,
	localPrivKey []byte,
	expectedPeerID ID,
) (*deviceTunnel, error) {
	if err := exchangeProtocolGeneration(conn, expectedGeneration); err != nil {
		return nil, err
	}

	if err := conn.SetDeadline(time.Now().Add(protocolHandshakeTimeout)); err != nil {
		conn.Close()
		return nil, err
	}

	localChallenge := make([]byte, deviceHandshakeChallengeSize)
	if _, err := rand.Read(localChallenge); err != nil {
		conn.Close()
		return nil, err
	}

	outgoingHello, err := msgpack.Marshal(deviceHandshakeHello{
		SignatureGeneration: localSigGen,
		PublicSigningKey:    localPubKey,
		Challenge:           localChallenge,
	})
	if err != nil {
		conn.Close()
		return nil, err
	}

	incomingHelloBytes, err := exchangeHandshakeMessage(conn, outgoingHello, maxDeviceHandshakeHelloSize)
	if err != nil {
		return nil, err
	}

	var peerHello deviceHandshakeHello
	if err := unmarshalMsgpack(incomingHelloBytes, &peerHello); err != nil {
		conn.Close()
		return nil, errInvalidDeviceHandshake
	}
	if len(peerHello.Challenge) != deviceHandshakeChallengeSize || !validDeviceSigningPublicKey(peerHello.SignatureGeneration, peerHello.PublicSigningKey) {
		conn.Close()
		return nil, errInvalidDeviceHandshake
	}

	peerID := deviceIDFromSigningKey(peerHello.SignatureGeneration, peerHello.PublicSigningKey)
	if peerID == NilID {
		conn.Close()
		return nil, errInvalidDeviceHandshake
	}
	if peerID == localID {
		conn.Close()
		return nil, errSelfConnection
	}
	if role == handshakeRoleDialer && expectedPeerID != NilID && peerID != expectedPeerID {
		conn.Close()
		return nil, fmt.Errorf("%w: expected %s, got %s", errUnexpectedDeviceIdentity, expectedPeerID, peerID)
	}

	var dialerID, accepterID ID
	var dialerChallenge, accepterChallenge []byte
	var peerRole handshakeRole
	if role == handshakeRoleDialer {
		dialerID = localID
		accepterID = peerID
		dialerChallenge = localChallenge
		accepterChallenge = peerHello.Challenge
		peerRole = handshakeRoleAccepter
	} else {
		dialerID = peerID
		accepterID = localID
		dialerChallenge = peerHello.Challenge
		accepterChallenge = localChallenge
		peerRole = handshakeRoleDialer
	}

	localTranscript := deviceHandshakeTranscript(expectedGeneration, role, dialerID, accepterID, dialerChallenge, accepterChallenge)
	localSig, err := signWithDeviceKey(localSigGen, localPrivKey, localTranscript, deviceHandshakeContext)
	if err != nil {
		conn.Close()
		return nil, err
	}

	outgoingProof, err := msgpack.Marshal(deviceHandshakeProof{Signature: localSig})
	if err != nil {
		conn.Close()
		return nil, err
	}

	incomingProofBytes, err := exchangeHandshakeMessage(conn, outgoingProof, maxDeviceHandshakeProofSize)
	if err != nil {
		return nil, err
	}

	var peerProof deviceHandshakeProof
	if err := unmarshalMsgpack(incomingProofBytes, &peerProof); err != nil {
		conn.Close()
		return nil, errInvalidDeviceHandshake
	}

	peerTranscript := deviceHandshakeTranscript(expectedGeneration, peerRole, dialerID, accepterID, dialerChallenge, accepterChallenge)
	if !verifyWithDeviceKey(peerHello.SignatureGeneration, peerHello.PublicSigningKey, peerTranscript, peerProof.Signature, deviceHandshakeContext) {
		conn.Close()
		return nil, errInvalidDeviceHandshake
	}

	if err := conn.SetDeadline(time.Time{}); err != nil {
		conn.Close()
		return nil, err
	}

	var underlyingNet, underlyingAddr string
	if addr := conn.RemoteAddr(); addr != nil {
		underlyingNet = addr.Network()
		underlyingAddr = addr.String()
	}

	return &deviceTunnel{
		Conn:           conn,
		localID:        localID,
		remoteID:       peerID,
		peerSigGen:     peerHello.SignatureGeneration,
		peerPublicKey:  peerHello.PublicSigningKey,
		underlyingNet:  underlyingNet,
		underlyingAddr: underlyingAddr,
	}, nil
}
