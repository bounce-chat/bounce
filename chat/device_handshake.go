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
	"github.com/bounce-chat/bounce/encryption"
)

type handshakeRole uint8

const (
	handshakeRoleDialer   handshakeRole = 0
	handshakeRoleAccepter handshakeRole = 1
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
	errUnexpectedDeviceIdentity = errors.New("remote device presented an unexpected signing identity")
	errInvalidDeviceHandshake   = errors.New("invalid device handshake")
	errSelfConnection           = errors.New("refusing device handshake with local device identity")
)

type deviceHandshakeKEMInit struct {
	Challenge             []byte
	EphemeralKEMPublicKey []byte
}

type deviceHandshakeKEMReply struct {
	Challenge     []byte
	KEMCiphertext []byte
}

type deviceHandshakeIdentityProof struct {
	SignatureGeneration uint32
	PublicSigningKey    []byte
	Signature           []byte
}

func writeHandshakeMessage(conn net.Conn, data []byte) error {
	buf := make([]byte, 4+len(data))
	binary.BigEndian.PutUint32(buf[0:4], uint32(len(data)))
	copy(buf[4:], data)
	return writeAll(conn, buf)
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

func deviceHandshakeKEMTranscript(generation uint32, dialerChallenge, accepterChallenge, ephKEMPub, kemCT []byte) []byte {
	hasher := newHasher()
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

func deviceHandshakeIdentityTranscript(generation uint32, signerRole handshakeRole, kemTranscriptHash []byte, dialerID, accepterID ID) []byte {
	hasher := newHasher()
	hasher.Write([]byte(deviceHandshakeIdentityDomain))
	hasher.Write(binary.BigEndian.AppendUint32(nil, generation))
	hasher.Write([]byte{byte(signerRole)})
	hasher.Write(kemTranscriptHash)
	hasher.Write(dialerID[:])
	hasher.Write(accepterID[:])
	return hasher.Sum(nil)
}

func deviceHandshakeFullTranscript(kemTranscriptHash []byte, dialerID, accepterID ID) []byte {
	hasher := newHasher()
	hasher.Write([]byte(deviceHandshakeFullTranscriptDomain))
	hasher.Write(kemTranscriptHash)
	hasher.Write(dialerID[:])
	hasher.Write(accepterID[:])
	return hasher.Sum(nil)
}

func deriveDirectionalTransportKeys(sharedSecret, salt []byte, d2aInfo, a2dInfo string, role handshakeRole) (sendKey, recvKey []byte, err error) {
	keySize := protocolSuite.Symmetric.KeySize()
	d2a, err := protocolSuite.KDF.Derive(sharedSecret, salt, d2aInfo, keySize)
	if err != nil {
		return nil, nil, err
	}
	a2d, err := protocolSuite.KDF.Derive(sharedSecret, salt, a2dInfo, keySize)
	if err != nil {
		clear(d2a)
		return nil, nil, err
	}
	if role == handshakeRoleDialer {
		return d2a, a2d, nil
	}
	return a2d, d2a, nil
}

// performDeviceHandshake runs an identity-hiding, post-quantum hybrid mutual handshake over conn:
//  1. Protocol generation banner ("bounce" || uint32BE(generation))
//  2. Ephemeral ML-KEM-1024-HQC-5 key exchange + 32-byte challenges (no device identities in cleartext)
//  3. Handshake-encrypted (8 KiB fixed-cell AES-256-GCM-ChaCha20-Poly1305) identity & signature proofs:
//     - Accepter reveals its signing key & proves ownership of the KEM transcript first.
//     - Dialer verifies Accepter's proof and expectedPeerID BEFORE revealing its own identity/proof.
//     - Dialer reveals its signing key & proves ownership bound to both identities + KEM transcript.
//  4. Rekey the tunnel onto final directional 64-byte application keys bound to the full transcript.
//
// Any failure closes conn.
func performDeviceHandshake(
	conn net.Conn,
	expectedGeneration uint32,
	role handshakeRole,
	localID ID,
	localSigGen uint32,
	localPubKey []byte,
	localPrivKey []byte,
	expectedPeerID ID,
	timeout time.Duration,
) (*deviceTunnel, error) {
	if timeout <= 0 {
		timeout = defaultProtocolHandshakeTimeout
	}
	if err := exchangeProtocolGeneration(conn, expectedGeneration, timeout); err != nil {
		return nil, err
	}

	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		conn.Close()
		return nil, err
	}

	// Flight 1: Ephemeral ML-KEM-1024-HQC-5 exchange (zero identity bytes on the wire).
	var dialerChallenge, accepterChallenge, ephKEMPub, kemCT, sharedSecret []byte
	if role == handshakeRoleDialer {
		dialerChallenge = make([]byte, deviceHandshakeChallengeSize)
		if _, err := rand.Read(dialerChallenge); err != nil {
			conn.Close()
			return nil, err
		}
		var ephKEMPriv []byte
		var err error
		ephKEMPub, ephKEMPriv, err = protocolSuite.KEM.GenerateKey()
		if err != nil {
			conn.Close()
			return nil, err
		}
		defer clear(ephKEMPriv)

		initBytes, err := msgpack.Marshal(deviceHandshakeKEMInit{
			Challenge:             dialerChallenge,
			EphemeralKEMPublicKey: ephKEMPub,
		})
		if err != nil {
			conn.Close()
			return nil, err
		}
		if err := writeHandshakeMessage(conn, initBytes); err != nil {
			conn.Close()
			return nil, err
		}

		replyBytes, err := readHandshakeMessage(conn, maxDeviceHandshakeKEMReplySize)
		if err != nil {
			conn.Close()
			return nil, err
		}
		var reply deviceHandshakeKEMReply
		if err := unmarshalMsgpack(replyBytes, &reply); err != nil {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		if len(reply.Challenge) != deviceHandshakeChallengeSize || len(reply.KEMCiphertext) != protocolSuite.KEM.CiphertextSize() {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		accepterChallenge = reply.Challenge
		kemCT = reply.KEMCiphertext

		sharedSecret, err = protocolSuite.KEM.Decapsulate(ephKEMPriv, kemCT)
		if err != nil {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
	} else {
		initBytes, err := readHandshakeMessage(conn, maxDeviceHandshakeKEMInitSize)
		if err != nil {
			conn.Close()
			return nil, err
		}
		var initMsg deviceHandshakeKEMInit
		if err := unmarshalMsgpack(initBytes, &initMsg); err != nil {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		if len(initMsg.Challenge) != deviceHandshakeChallengeSize || !protocolSuite.KEM.ValidPublicKey(initMsg.EphemeralKEMPublicKey) {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		dialerChallenge = initMsg.Challenge
		ephKEMPub = initMsg.EphemeralKEMPublicKey

		accepterChallenge = make([]byte, deviceHandshakeChallengeSize)
		if _, err := rand.Read(accepterChallenge); err != nil {
			conn.Close()
			return nil, err
		}
		sharedSecret, kemCT, err = protocolSuite.KEM.Encapsulate(ephKEMPub)
		if err != nil {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}

		replyBytes, err := msgpack.Marshal(deviceHandshakeKEMReply{
			Challenge:     accepterChallenge,
			KEMCiphertext: kemCT,
		})
		if err != nil {
			clear(sharedSecret)
			conn.Close()
			return nil, err
		}
		if err := writeHandshakeMessage(conn, replyBytes); err != nil {
			clear(sharedSecret)
			conn.Close()
			return nil, err
		}
	}
	defer clear(sharedSecret)

	// Switch to encrypted fixed-size 8 KiB cells immediately so both identities and proofs stay hidden.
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

	tunnel, err := newDeviceTunnel(conn, localID, NilID, 0, nil, hsSendKey, hsRecvKey)
	if err != nil {
		conn.Close()
		return nil, err
	}

	// Flight 2 (encrypted over tunnel): Accepter proves its identity first; Dialer verifies Accepter
	// (including expectedPeerID pinning) before revealing its own identity and proof.
	var peerID ID
	var peerSigGen uint32
	var peerPubKey []byte
	var dialerID, accepterID ID

	if role == handshakeRoleAccepter {
		accepterID = localID
		accepterTranscript := deviceHandshakeIdentityTranscript(expectedGeneration, handshakeRoleAccepter, kemTranscriptHash, NilID, accepterID)
		localSig, err := signWithDeviceKey(localSigGen, localPrivKey, accepterTranscript, deviceHandshakeContext)
		if err != nil {
			conn.Close()
			return nil, err
		}
		proofBytes, err := msgpack.Marshal(deviceHandshakeIdentityProof{
			SignatureGeneration: localSigGen,
			PublicSigningKey:    localPubKey,
			Signature:           localSig,
		})
		if err != nil {
			conn.Close()
			return nil, err
		}
		if err := writeHandshakeMessage(tunnel, proofBytes); err != nil {
			conn.Close()
			return nil, err
		}

		peerProofBytes, err := readHandshakeMessage(tunnel, maxDeviceHandshakeIdentityProofSize)
		if err != nil {
			conn.Close()
			return nil, err
		}
		var peerProof deviceHandshakeIdentityProof
		if err := unmarshalMsgpack(peerProofBytes, &peerProof); err != nil {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		if !validDeviceSigningPublicKey(peerProof.SignatureGeneration, peerProof.PublicSigningKey) {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		peerID = deviceIDFromSigningKey(peerProof.SignatureGeneration, peerProof.PublicSigningKey)
		if peerID == NilID {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		if peerID == localID {
			conn.Close()
			return nil, errSelfConnection
		}
		dialerID = peerID
		dialerTranscript := deviceHandshakeIdentityTranscript(expectedGeneration, handshakeRoleDialer, kemTranscriptHash, dialerID, accepterID)
		if !verifyWithDeviceKey(peerProof.SignatureGeneration, peerProof.PublicSigningKey, dialerTranscript, peerProof.Signature, deviceHandshakeContext) {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		peerSigGen = peerProof.SignatureGeneration
		peerPubKey = peerProof.PublicSigningKey
	} else {
		dialerID = localID
		peerProofBytes, err := readHandshakeMessage(tunnel, maxDeviceHandshakeIdentityProofSize)
		if err != nil {
			conn.Close()
			return nil, err
		}
		var peerProof deviceHandshakeIdentityProof
		if err := unmarshalMsgpack(peerProofBytes, &peerProof); err != nil {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		if !validDeviceSigningPublicKey(peerProof.SignatureGeneration, peerProof.PublicSigningKey) {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		peerID = deviceIDFromSigningKey(peerProof.SignatureGeneration, peerProof.PublicSigningKey)
		if peerID == NilID {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		if peerID == localID {
			conn.Close()
			return nil, errSelfConnection
		}
		if expectedPeerID != NilID && peerID != expectedPeerID {
			conn.Close()
			return nil, fmt.Errorf("%w: expected %s, got %s", errUnexpectedDeviceIdentity, expectedPeerID, peerID)
		}
		accepterID = peerID
		accepterTranscript := deviceHandshakeIdentityTranscript(expectedGeneration, handshakeRoleAccepter, kemTranscriptHash, NilID, accepterID)
		if !verifyWithDeviceKey(peerProof.SignatureGeneration, peerProof.PublicSigningKey, accepterTranscript, peerProof.Signature, deviceHandshakeContext) {
			conn.Close()
			return nil, errInvalidDeviceHandshake
		}
		peerSigGen = peerProof.SignatureGeneration
		peerPubKey = peerProof.PublicSigningKey

		dialerTranscript := deviceHandshakeIdentityTranscript(expectedGeneration, handshakeRoleDialer, kemTranscriptHash, dialerID, accepterID)
		localSig, err := signWithDeviceKey(localSigGen, localPrivKey, dialerTranscript, deviceHandshakeContext)
		if err != nil {
			conn.Close()
			return nil, err
		}
		proofBytes, err := msgpack.Marshal(deviceHandshakeIdentityProof{
			SignatureGeneration: localSigGen,
			PublicSigningKey:    localPubKey,
			Signature:           localSig,
		})
		if err != nil {
			conn.Close()
			return nil, err
		}
		if err := writeHandshakeMessage(tunnel, proofBytes); err != nil {
			conn.Close()
			return nil, err
		}
	}

	// Transition onto final directional application keys bound to the full identity transcript.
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

	if err := tunnel.rekey(appSendKey, appRecvKey); err != nil {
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
