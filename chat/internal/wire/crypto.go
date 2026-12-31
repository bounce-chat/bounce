package wire

import (
	"encoding/binary"
	"errors"
	"sync"

	"github.com/bounce-chat/bounce/encryption"
	"github.com/bounce-chat/bounce/encryption/dsa"
	"github.com/bounce-chat/bounce/encryption/hashing"
)

var ProtocolSuite = encryption.CurrentSuite()

const (
	SignatureGenerationMLDSA87 uint32 = encryption.SignatureGenerationMLDSA87

	DeviceIDDomain               = "bounce-device-id:"
	DeviceSelfSignatureDomain    = "bounce-device-self-signature:"
	DeviceSignedContainerContext = "bounce-frame-signature"
	DeviceHandshakeContext       = "bounce-device-handshake"
	DeviceSelfSignatureContext   = "bounce-device-self-signature"
	DeviceIntroductionContext    = "bounce-device-introduction"
	DeviceAddUserContext         = "bounce-add-user"
	EncryptedDeviceBindContext   = "bounce-encrypted-device-binding"

	SignedFrameHashDomain = "bounce-signed-container:"
)

// MaxSignatureSize bounds the signature bytes read and discarded when a peer sends a
// frame carrying an unknown signature algorithm version.
var MaxSignatureSize = max(64*1024, len(ID{})+encryption.MaxSignatureSize())

var (
	ErrUnsupportedSignatureGeneration = errors.New("unsupported device signature generation")
	ErrInvalidDeviceSigningKey        = errors.New("invalid device signing key")
	ErrUnknownSignatureAlgorithm      = errors.New("unknown signature algorithm version")
	ErrInvalidSignatureLength         = errors.New("invalid signature data length")
	ErrInvalidSignature               = errors.New("invalid frame signature")
	ErrMissingSignature               = errors.New("signed frame type is missing a signature")
	ErrUnexpectedSignature            = errors.New("unsigned frame type carried a signature")
)

const maxVerifiedDeviceSignatureCacheEntries = 65536

var (
	verifiedDeviceSignaturesMutex sync.RWMutex
	verifiedDeviceSignatures      = map[[32]byte]struct{}{}
)

func NewHasher() hashing.Hasher {
	return ProtocolSuite.Hash.New()
}

func HashID(data []byte) ID {
	var id ID
	copy(id[:], ProtocolSuite.Hash.Sum(data))
	return id
}

func ValidDeviceSigningPublicKey(sigGen uint32, key []byte) bool {
	algo, ok := encryption.SignatureAlgorithm(sigGen)
	if !ok {
		return false
	}
	return algo.ValidPublicKey(key)
}

func ValidDeviceSigningPrivateKey(sigGen uint32, seed []byte) bool {
	algo, ok := encryption.SignatureAlgorithm(sigGen)
	if !ok {
		return false
	}
	return algo.ValidPrivateKey(seed)
}

// DeviceIDFromSigningKey derives the canonical device ID directly from its signature generation and
// public signing key.
func DeviceIDFromSigningKey(sigGen uint32, publicKey []byte) ID {
	if len(publicKey) == 0 {
		return NilID
	}
	hasher := NewHasher()
	hasher.Write([]byte(DeviceIDDomain))
	hasher.Write(binary.BigEndian.AppendUint32(nil, sigGen))
	hasher.Write(publicKey)
	var id ID
	copy(id[:], hasher.Sum(nil))
	return id
}

func SignWithDeviceKey(sigGen uint32, privateSeed, message []byte, context string) ([]byte, error) {
	algo, ok := encryption.SignatureAlgorithm(sigGen)
	if !ok {
		return nil, ErrUnsupportedSignatureGeneration
	}
	return algo.Sign(privateSeed, message, context)
}

// VerifyWithDeviceKey verifies a device signature and memoizes valid results.
func VerifyWithDeviceKey(sigGen uint32, publicKey, message, signature []byte, context string) bool {
	if len(publicKey) == 0 || len(signature) == 0 {
		return false
	}
	algo, ok := encryption.SignatureAlgorithm(sigGen)
	if !ok {
		return false
	}

	hasher := NewHasher()
	hasher.Write(binary.BigEndian.AppendUint32(nil, sigGen))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(publicKey))))
	hasher.Write(publicKey)
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(context))))
	hasher.Write([]byte(context))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(message))))
	hasher.Write(message)
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(signature))))
	hasher.Write(signature)
	var key [32]byte
	copy(key[:], hasher.Sum(nil))

	verifiedDeviceSignaturesMutex.RLock()
	_, cached := verifiedDeviceSignatures[key]
	verifiedDeviceSignaturesMutex.RUnlock()
	if cached {
		return true
	}

	if !algo.Verify(publicKey, message, signature, context) {
		return false
	}

	verifiedDeviceSignaturesMutex.Lock()
	if len(verifiedDeviceSignatures) >= maxVerifiedDeviceSignatureCacheEntries {
		verifiedDeviceSignatures = make(map[[32]byte]struct{}, maxVerifiedDeviceSignatureCacheEntries/2)
	}
	verifiedDeviceSignatures[key] = struct{}{}
	verifiedDeviceSignaturesMutex.Unlock()
	return true
}

// SignatureAlgorithm defines how a protocol frame signature version is parsed, created, and verified.
type SignatureAlgorithm interface {
	Version() uint32
	Size() int // wire size of DeviceID + raw signature bytes
	Parse(data []byte) (deviceID ID, sig []byte, err error)
	Sign(privateKey []byte, frameType uint16, payload []byte) ([]byte, error)
	Verify(publicKey []byte, frameType uint16, payload []byte, sig []byte) bool
}

func SignedFrameHash(frameType uint16, payload []byte) []byte {
	hasher := NewHasher()
	hasher.Write([]byte(SignedFrameHashDomain))
	hasher.Write(binary.BigEndian.AppendUint16(nil, frameType))
	hasher.Write(payload)
	return hasher.Sum(nil)
}

type frameSignatureAlgorithm struct {
	version uint32
	algo    dsa.Algorithm
}

func (a frameSignatureAlgorithm) Version() uint32 { return a.version }
func (a frameSignatureAlgorithm) Size() int       { return len(ID{}) + a.algo.SignatureSize() }

func (a frameSignatureAlgorithm) Parse(data []byte) (ID, []byte, error) {
	if len(data) != a.Size() {
		return NilID, nil, ErrInvalidSignatureLength
	}
	var deviceID ID
	copy(deviceID[:], data[:len(ID{})])
	if deviceID == NilID {
		return NilID, nil, ErrInvalidSignature
	}
	rawSig := make([]byte, a.algo.SignatureSize())
	copy(rawSig, data[len(ID{}):])
	return deviceID, rawSig, nil
}

func (a frameSignatureAlgorithm) Sign(privateKey []byte, frameType uint16, payload []byte) ([]byte, error) {
	return SignWithDeviceKey(a.version, privateKey, SignedFrameHash(frameType, payload), DeviceSignedContainerContext)
}

func (a frameSignatureAlgorithm) Verify(publicKey []byte, frameType uint16, payload []byte, sig []byte) bool {
	return VerifyWithDeviceKey(a.version, publicKey, SignedFrameHash(frameType, payload), sig, DeviceSignedContainerContext)
}

func LookupSignatureAlgorithm(version uint32) (SignatureAlgorithm, bool) {
	algo, ok := encryption.SignatureAlgorithm(version)
	if !ok {
		return nil, false
	}
	return frameSignatureAlgorithm{version: version, algo: algo}, true
}
