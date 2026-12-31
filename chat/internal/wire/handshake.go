package wire

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/encryption"
)

type HandshakeRole uint8

const (
	HandshakeRoleDialer   HandshakeRole = 0
	HandshakeRoleAccepter HandshakeRole = 1
)

const (
	deviceHandshakeChallengeSize        = 32
	deviceHandshakeKEMTranscriptDomain  = "bounce-device-handshake-kem:"
	deviceHandshakeIdentityDomain       = "bounce-device-handshake-identity:"
	deviceHandshakeFullTranscriptDomain = "bounce-device-handshake-full:"
	deviceHandshakeKeyDialerToAccepter  = "bounce-handshake-dialer-to-accepter"
	deviceHandshakeKeyAccepterToDialer  = "bounce-handshake-accepter-to-dialer"
	deviceTransportKeyDialerToAccepter  = "bounce-transport-dialer-to-accepter"
	deviceTransportKeyAccepterToDialer  = "bounce-transport-accepter-to-dialer"
)

var (
	maxDeviceHandshakeKEMInitSize       = uint32(encryption.MaxKEMPublicKeySize() + deviceHandshakeChallengeSize + 1024)
	maxDeviceHandshakeKEMReplySize      = uint32(encryption.MaxKEMCiphertextSize() + deviceHandshakeChallengeSize + 1024)
	maxDeviceHandshakeIdentityProofSize = uint32(encryption.MaxSignaturePublicKeySize() + encryption.MaxSignatureSize() + 1024)
)

var (
	ErrUnexpectedDeviceIdentity = errors.New("remote device presented an unexpected signing identity")
	ErrInvalidDeviceHandshake   = errors.New("invalid device handshake")
	ErrSelfConnection           = errors.New("refusing device handshake with local device identity")
)

type DeviceHandshakeKEMInit struct {
	Challenge             []byte
	EphemeralKEMPublicKey []byte
}

type DeviceHandshakeKEMReply struct {
	Challenge     []byte
	KEMCiphertext []byte
}

type DeviceHandshakeIdentityProof struct {
	SignatureGeneration uint32
	PublicSigningKey    []byte
	Signature           []byte
}

func WriteHandshakeMessage(conn net.Conn, data []byte) error {
	buf := make([]byte, 4+len(data))
	binary.BigEndian.PutUint32(buf[0:4], uint32(len(data)))
	copy(buf[4:], data)
	return WriteAll(conn, buf)
}

func ReadHandshakeMessage(conn net.Conn, maxSize uint32) ([]byte, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(lenBuf[:])
	if size == 0 || size > maxSize {
		return nil, ErrInvalidDeviceHandshake
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(conn, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func deviceHandshakeKEMTranscript(generation uint32, dialerChallenge, accepterChallenge, ephKEMPub, kemCT []byte) []byte {
	hasher := NewHasher()
	hasher.Write([]byte(deviceHandshakeKEMTranscriptDomain))
	hasher.Write(binary.BigEndian.AppendUint32(nil, generation))
	hasher.Write(dialerChallenge)
	hasher.Write(accepterChallenge)
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(ephKEMPub))))
	hasher.Write(ephKEMPub)
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(kemCT))))
	hasher.Write(kemCT)
	return hasher.Sum(nil)
}

func deviceHandshakeIdentityTranscript(generation uint32, signerRole HandshakeRole, kemTranscriptHash []byte, dialerID, accepterID ID) []byte {
	hasher := NewHasher()
	hasher.Write([]byte(deviceHandshakeIdentityDomain))
	hasher.Write(binary.BigEndian.AppendUint32(nil, generation))
	hasher.Write([]byte{byte(signerRole)})
	hasher.Write(kemTranscriptHash)
	hasher.Write(dialerID[:])
	hasher.Write(accepterID[:])
	return hasher.Sum(nil)
}

func deviceHandshakeFullTranscript(kemTranscriptHash []byte, dialerID, accepterID ID) []byte {
	hasher := NewHasher()
	hasher.Write([]byte(deviceHandshakeFullTranscriptDomain))
	hasher.Write(kemTranscriptHash)
	hasher.Write(dialerID[:])
	hasher.Write(accepterID[:])
	return hasher.Sum(nil)
}

func deriveDirectionalTransportKeys(sharedSecret, salt []byte, d2aInfo, a2dInfo string, role HandshakeRole) (sendKey, recvKey []byte, err error) {
	keySize := ProtocolSuite.Symmetric.KeySize()
	d2a, err := ProtocolSuite.KDF.Derive(sharedSecret, salt, d2aInfo, keySize)
	if err != nil {
		return nil, nil, err
	}
	a2d, err := ProtocolSuite.KDF.Derive(sharedSecret, salt, a2dInfo, keySize)
	if err != nil {
		clear(d2a)
		return nil, nil, err
	}
	if role == HandshakeRoleDialer {
		return d2a, a2d, nil
	}
	return a2d, d2a, nil
}

func sendIdentityProof(tunnel *DeviceTunnel, generation uint32, role HandshakeRole, kemTranscriptHash []byte, dialerID, accepterID ID, localSigGen uint32, localPubKey, localPrivKey []byte) error {
	transcript := deviceHandshakeIdentityTranscript(generation, role, kemTranscriptHash, dialerID, accepterID)
	localSig, err := SignWithDeviceKey(localSigGen, localPrivKey, transcript, DeviceHandshakeContext)
	if err != nil {
		return err
	}
	proofBytes, err := msgpack.Marshal(DeviceHandshakeIdentityProof{
		SignatureGeneration: localSigGen,
		PublicSigningKey:    localPubKey,
		Signature:           localSig,
	})
	if err != nil {
		return err
	}
	return WriteHandshakeMessage(tunnel, proofBytes)
}

func readAndVerifyIdentityProof(tunnel *DeviceTunnel, generation uint32, peerRole HandshakeRole, kemTranscriptHash []byte, localID, expectedPeerID ID) (peerID ID, peerSigGen uint32, peerPubKey []byte, err error) {
	peerProofBytes, err := ReadHandshakeMessage(tunnel, maxDeviceHandshakeIdentityProofSize)
	if err != nil {
		return NilID, 0, nil, err
	}
	var peerProof DeviceHandshakeIdentityProof
	if err := UnmarshalMsgpack(peerProofBytes, &peerProof); err != nil {
		return NilID, 0, nil, ErrInvalidDeviceHandshake
	}
	if !ValidDeviceSigningPublicKey(peerProof.SignatureGeneration, peerProof.PublicSigningKey) {
		return NilID, 0, nil, ErrInvalidDeviceHandshake
	}
	peerID = DeviceIDFromSigningKey(peerProof.SignatureGeneration, peerProof.PublicSigningKey)
	if peerID == NilID {
		return NilID, 0, nil, ErrInvalidDeviceHandshake
	}
	if peerID == localID {
		return NilID, 0, nil, ErrSelfConnection
	}
	if expectedPeerID != NilID && peerID != expectedPeerID {
		return NilID, 0, nil, fmt.Errorf("%w: expected %s, got %s", ErrUnexpectedDeviceIdentity, expectedPeerID, peerID)
	}
	var dialerID, accepterID ID
	if peerRole == HandshakeRoleAccepter {
		accepterID = peerID
	} else {
		dialerID = peerID
		accepterID = localID
	}
	transcript := deviceHandshakeIdentityTranscript(generation, peerRole, kemTranscriptHash, dialerID, accepterID)
	if !VerifyWithDeviceKey(peerProof.SignatureGeneration, peerProof.PublicSigningKey, transcript, peerProof.Signature, DeviceHandshakeContext) {
		return NilID, 0, nil, ErrInvalidDeviceHandshake
	}
	return peerID, peerProof.SignatureGeneration, peerProof.PublicSigningKey, nil
}

// PerformDeviceHandshake runs the identity-hiding, post-quantum hybrid mutual handshake over conn.
// Any failure closes conn.
func PerformDeviceHandshake(
	conn net.Conn,
	expectedGeneration uint32,
	role HandshakeRole,
	localID ID,
	localSigGen uint32,
	localPubKey []byte,
	localPrivKey []byte,
	expectedPeerID ID,
	timeout time.Duration,
) (*DeviceTunnel, error) {
	if timeout <= 0 {
		timeout = DefaultHandshakeTimeout
	}
	if err := ExchangeProtocolGeneration(conn, expectedGeneration, timeout); err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		conn.Close()
		return nil, err
	}

	var dialerChallenge, accepterChallenge, ephKEMPub, kemCT, sharedSecret []byte
	if role == HandshakeRoleDialer {
		dialerChallenge = make([]byte, deviceHandshakeChallengeSize)
		if _, err := rand.Read(dialerChallenge); err != nil {
			conn.Close()
			return nil, err
		}
		var ephKEMPriv []byte
		var err error
		ephKEMPub, ephKEMPriv, err = ProtocolSuite.KEM.GenerateKey()
		if err != nil {
			conn.Close()
			return nil, err
		}
		defer clear(ephKEMPriv)

		initBytes, err := msgpack.Marshal(DeviceHandshakeKEMInit{
			Challenge:             dialerChallenge,
			EphemeralKEMPublicKey: ephKEMPub,
		})
		if err != nil {
			conn.Close()
			return nil, err
		}
		if err := WriteHandshakeMessage(conn, initBytes); err != nil {
			conn.Close()
			return nil, err
		}

		replyBytes, err := ReadHandshakeMessage(conn, maxDeviceHandshakeKEMReplySize)
		if err != nil {
			conn.Close()
			return nil, err
		}
		var reply DeviceHandshakeKEMReply
		if err := UnmarshalMsgpack(replyBytes, &reply); err != nil {
			conn.Close()
			return nil, ErrInvalidDeviceHandshake
		}
		if len(reply.Challenge) != deviceHandshakeChallengeSize || len(reply.KEMCiphertext) != ProtocolSuite.KEM.CiphertextSize() {
			conn.Close()
			return nil, ErrInvalidDeviceHandshake
		}
		accepterChallenge = reply.Challenge
		kemCT = reply.KEMCiphertext

		sharedSecret, err = ProtocolSuite.KEM.Decapsulate(ephKEMPriv, kemCT)
		if err != nil {
			conn.Close()
			return nil, ErrInvalidDeviceHandshake
		}
	} else {
		initBytes, err := ReadHandshakeMessage(conn, maxDeviceHandshakeKEMInitSize)
		if err != nil {
			conn.Close()
			return nil, err
		}
		var initMsg DeviceHandshakeKEMInit
		if err := UnmarshalMsgpack(initBytes, &initMsg); err != nil {
			conn.Close()
			return nil, ErrInvalidDeviceHandshake
		}
		if len(initMsg.Challenge) != deviceHandshakeChallengeSize || !ProtocolSuite.KEM.ValidPublicKey(initMsg.EphemeralKEMPublicKey) {
			conn.Close()
			return nil, ErrInvalidDeviceHandshake
		}
		dialerChallenge = initMsg.Challenge
		ephKEMPub = initMsg.EphemeralKEMPublicKey

		accepterChallenge = make([]byte, deviceHandshakeChallengeSize)
		if _, err := rand.Read(accepterChallenge); err != nil {
			conn.Close()
			return nil, err
		}
		sharedSecret, kemCT, err = ProtocolSuite.KEM.Encapsulate(ephKEMPub)
		if err != nil {
			conn.Close()
			return nil, ErrInvalidDeviceHandshake
		}

		replyBytes, err := msgpack.Marshal(DeviceHandshakeKEMReply{
			Challenge:     accepterChallenge,
			KEMCiphertext: kemCT,
		})
		if err != nil {
			clear(sharedSecret)
			conn.Close()
			return nil, err
		}
		if err := WriteHandshakeMessage(conn, replyBytes); err != nil {
			clear(sharedSecret)
			conn.Close()
			return nil, err
		}
	}
	defer clear(sharedSecret)

	kemTranscriptHash := deviceHandshakeKEMTranscript(expectedGeneration, dialerChallenge, accepterChallenge, ephKEMPub, kemCT)
	hsSendKey, hsRecvKey, err := deriveDirectionalTransportKeys(
		sharedSecret,
		kemTranscriptHash,
		deviceHandshakeKeyDialerToAccepter,
		deviceHandshakeKeyAccepterToDialer,
		role,
	)
	if err != nil {
		conn.Close()
		return nil, err
	}
	defer clear(hsSendKey)
	defer clear(hsRecvKey)

	tunnel, err := NewDeviceTunnel(conn, localID, NilID, 0, nil, hsSendKey, hsRecvKey)
	if err != nil {
		conn.Close()
		return nil, err
	}

	var peerID, dialerID, accepterID ID
	var peerSigGen uint32
	var peerPubKey []byte

	if role == HandshakeRoleAccepter {
		accepterID = localID
		if err := sendIdentityProof(tunnel, expectedGeneration, HandshakeRoleAccepter, kemTranscriptHash, NilID, accepterID, localSigGen, localPubKey, localPrivKey); err != nil {
			conn.Close()
			return nil, err
		}
		peerID, peerSigGen, peerPubKey, err = readAndVerifyIdentityProof(tunnel, expectedGeneration, HandshakeRoleDialer, kemTranscriptHash, localID, NilID)
		if err != nil {
			conn.Close()
			return nil, err
		}
		dialerID = peerID
	} else {
		dialerID = localID
		peerID, peerSigGen, peerPubKey, err = readAndVerifyIdentityProof(tunnel, expectedGeneration, HandshakeRoleAccepter, kemTranscriptHash, localID, expectedPeerID)
		if err != nil {
			conn.Close()
			return nil, err
		}
		accepterID = peerID
		if err := sendIdentityProof(tunnel, expectedGeneration, HandshakeRoleDialer, kemTranscriptHash, dialerID, accepterID, localSigGen, localPubKey, localPrivKey); err != nil {
			conn.Close()
			return nil, err
		}
	}

	fullTranscriptHash := deviceHandshakeFullTranscript(kemTranscriptHash, dialerID, accepterID)
	appSendKey, appRecvKey, err := deriveDirectionalTransportKeys(
		sharedSecret,
		fullTranscriptHash,
		deviceTransportKeyDialerToAccepter,
		deviceTransportKeyAccepterToDialer,
		role,
	)
	if err != nil {
		conn.Close()
		return nil, err
	}
	defer clear(appSendKey)
	defer clear(appRecvKey)

	if err := tunnel.Rekey(appSendKey, appRecvKey); err != nil {
		conn.Close()
		return nil, err
	}

	tunnel.remoteID = peerID
	tunnel.peerSigGen = peerSigGen
	tunnel.peerPublicKey = peerPubKey

	if err := conn.SetDeadline(time.Time{}); err != nil {
		conn.Close()
		return nil, err
	}
	return tunnel, nil
}
