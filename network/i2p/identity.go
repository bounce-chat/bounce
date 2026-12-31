package i2p

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"regexp"
	"strings"
)

const (
	// networkNameI2P is the stable overlay network identifier reported by Name() and i2pAddr.Network().
	networkNameI2P = "i2p"

	// Standard I2P Destination (IdentityEx) with Key Certificate for EdDSA-SHA512-Ed25519 + ECIES-X25519:
	//   [0:256]   crypto public key (32-byte X25519 pubkey + 224 bytes random padding)
	//   [256:384] signing public key (96 bytes random padding + 32-byte Ed25519 pubkey)
	//   [384:387] certificate header: type=5 (KEY), length=4 (big-endian)
	//   [387:391] key certificate payload: signingKeyType=7 (Ed25519), cryptoKeyType=4 (ECIES-X25519)
	destinationBaseSize = 387
	destinationExtSize  = 4
	destinationSize     = destinationBaseSize + destinationExtSize // 391 bytes

	certTypeKey           = 5
	signingKeyTypeEd25519 = 7
	cryptoKeyTypeX25519   = 4

	ed25519PubKeyOffset   = 256 + (128 - ed25519.PublicKeySize) // 352
	cryptoPrivateKeySize  = 32
	signingPrivateKeySize = ed25519.SeedSize // 32

	// PrivateKeySize is the exact binary length of an Ed25519 + ECIES-X25519 i2pd PrivateKeys buffer:
	// 391-byte Destination + 32-byte X25519 private key + 32-byte Ed25519 seed.
	PrivateKeySize = destinationSize + cryptoPrivateKeySize + signingPrivateKeySize // 455 bytes

	// AddressLength is the length of a canonical lowercase unpadded base32 SHA-256 I2P destination hash.
	AddressLength = 52

	// signatureEnvelopeSize is [uint16 destLen (BE)][391-byte Destination][64-byte Ed25519 signature].
	signatureEnvelopeSize = 2 + destinationSize + ed25519.SignatureSize // 457 bytes
)

var (
	b32Encoding     = base32.StdEncoding.WithPadding(base32.NoPadding)
	b32AddressRegex = regexp.MustCompile(`^[a-z2-7]{52}$`)

	errInvalidPrivateKey  = errors.New("invalid I2P private key")
	errInvalidDestination = errors.New("invalid I2P destination")
	errInvalidAddress     = errors.New("invalid I2P b32 address")
)

// Identity holds a persistent I2P Destination identity (Ed25519 signing + ECIES-X25519 encryption).
type Identity struct {
	PrivateKeys []byte             // 455-byte i2pd PrivateKeys binary blob
	Destination []byte             // 391-byte I2P IdentityEx binary blob
	PublicKey   ed25519.PublicKey  // 32-byte Ed25519 signing public key
	PrivateKey  ed25519.PrivateKey // 64-byte Go Ed25519 private key (seed || pub)
	Address     string             // 52-char lowercase base32 SHA-256(Destination)
}

// GenerateIdentity creates a fresh Ed25519 + ECIES-X25519 I2P Destination identity.
func GenerateIdentity() (*Identity, error) {
	xKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	xPub := xKey.PublicKey().Bytes()
	xPriv := xKey.Bytes()

	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, err
	}
	edPriv := ed25519.NewKeyFromSeed(seed)
	edPub := edPriv.Public().(ed25519.PublicKey)

	// Fill padding regions with a 32-byte random block (matches i2pd's IdentityEx padding convention,
	// which is also compressible in router/destination structures).
	var padBlock [32]byte
	if _, err := rand.Read(padBlock[:]); err != nil {
		return nil, err
	}

	dest := make([]byte, destinationSize)
	copy(dest[0:32], xPub)
	for off := 32; off < 256; off += 32 {
		copy(dest[off:off+32], padBlock[:])
	}
	for off := 256; off < ed25519PubKeyOffset; off += 32 {
		copy(dest[off:off+32], padBlock[:])
	}
	copy(dest[ed25519PubKeyOffset:384], edPub)

	// Key Certificate header + payload.
	dest[384] = certTypeKey
	binary.BigEndian.PutUint16(dest[385:387], destinationExtSize)
	binary.BigEndian.PutUint16(dest[387:389], signingKeyTypeEd25519)
	binary.BigEndian.PutUint16(dest[389:391], cryptoKeyTypeX25519)

	raw := make([]byte, PrivateKeySize)
	copy(raw[0:destinationSize], dest)
	copy(raw[destinationSize:destinationSize+cryptoPrivateKeySize], xPriv)
	copy(raw[destinationSize+cryptoPrivateKeySize:PrivateKeySize], seed)

	return &Identity{
		PrivateKeys: raw,
		Destination: dest,
		PublicKey:   edPub,
		PrivateKey:  edPriv,
		Address:     AddressFromDestination(dest),
	}, nil
}

// ParseIdentity validates a 455-byte Ed25519 + ECIES-X25519 i2pd PrivateKeys blob and derives its address.
func ParseIdentity(raw []byte) (*Identity, error) {
	if len(raw) != PrivateKeySize {
		return nil, errInvalidPrivateKey
	}

	dest := make([]byte, destinationSize)
	copy(dest, raw[:destinationSize])

	pubKey, err := extractEd25519PublicKey(dest)
	if err != nil {
		return nil, err
	}
	if binary.BigEndian.Uint16(dest[389:391]) != cryptoKeyTypeX25519 {
		return nil, errInvalidPrivateKey
	}

	seed := raw[destinationSize+cryptoPrivateKeySize : PrivateKeySize]
	edPriv := ed25519.NewKeyFromSeed(seed)
	derivedPub := edPriv.Public().(ed25519.PublicKey)
	if subtle.ConstantTimeCompare(pubKey, derivedPub) != 1 {
		return nil, errInvalidPrivateKey
	}

	rawCopy := make([]byte, PrivateKeySize)
	copy(rawCopy, raw)

	return &Identity{
		PrivateKeys: rawCopy,
		Destination: dest,
		PublicKey:   derivedPub,
		PrivateKey:  edPriv,
		Address:     AddressFromDestination(dest),
	}, nil
}

// AddressFromDestination computes the canonical 52-char lowercase base32 SHA-256 hash of a Destination.
func AddressFromDestination(dest []byte) string {
	sum := sha256.Sum256(dest)
	return strings.ToLower(b32Encoding.EncodeToString(sum[:]))
}

// IsValidAddress reports whether address is a canonical 52-char lowercase base32 I2P hash (no .b32.i2p suffix).
func IsValidAddress(address string) bool {
	return b32AddressRegex.MatchString(address)
}

// extractEd25519PublicKey validates a 391-byte I2P Destination's Key Certificate and extracts its Ed25519 key.
func extractEd25519PublicKey(dest []byte) (ed25519.PublicKey, error) {
	if len(dest) != destinationSize {
		return nil, errInvalidDestination
	}
	if dest[384] != certTypeKey {
		return nil, errInvalidDestination
	}
	if binary.BigEndian.Uint16(dest[385:387]) != destinationExtSize {
		return nil, errInvalidDestination
	}
	if binary.BigEndian.Uint16(dest[387:389]) != signingKeyTypeEd25519 {
		return nil, errInvalidDestination
	}
	pub := make(ed25519.PublicKey, ed25519.PublicKeySize)
	copy(pub, dest[ed25519PubKeyOffset:384])
	if isLowOrderKey(pub) {
		return nil, errInvalidDestination
	}
	return pub, nil
}

// Sign builds a self-contained signature envelope carrying this Destination so peers can verify offline
// from the 52-char .b32 address alone: [uint16 destLen (BE)][391-byte Destination][64-byte Ed25519 sig].
func (id *Identity) Sign(data []byte) []byte {
	if id == nil || len(id.Destination) != destinationSize || len(id.PrivateKey) != ed25519.PrivateKeySize {
		return nil
	}
	sig := ed25519.Sign(id.PrivateKey, data)
	out := make([]byte, signatureEnvelopeSize)
	binary.BigEndian.PutUint16(out[0:2], destinationSize)
	copy(out[2:2+destinationSize], id.Destination)
	copy(out[2+destinationSize:], sig)
	return out
}

// VerifyDestinationSignature verifies an offline signature envelope against a canonical 52-char .b32 address.
func VerifyDestinationSignature(address string, data []byte, signature []byte) bool {
	if !IsValidAddress(address) {
		return false
	}
	if len(signature) != signatureEnvelopeSize {
		return false
	}
	if binary.BigEndian.Uint16(signature[0:2]) != destinationSize {
		return false
	}
	dest := signature[2 : 2+destinationSize]
	rawSig := signature[2+destinationSize:]

	pubKey, err := extractEd25519PublicKey(dest)
	if err != nil {
		return false
	}
	if AddressFromDestination(dest) != address {
		return false
	}
	return ed25519.Verify(pubKey, data, rawSig)
}

// p = 2^255 - 19, little-endian.
var fieldModulus = [32]byte{
	0xed, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f,
}

// The five canonical y-coordinates of the ed25519 8-torsion subgroup, little endian, sign bit cleared, mod p.
var lowOrderYValues = [5][32]byte{
	{},
	{0x01},
	{
		0xec, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f,
	},
	{
		0xc7, 0x17, 0x6a, 0x70, 0x3d, 0x4d, 0xd8, 0x4f,
		0xba, 0x3c, 0x0b, 0x76, 0x0d, 0x10, 0x67, 0x0f,
		0x2a, 0x20, 0x53, 0xfa, 0x2c, 0x39, 0xcc, 0xc6,
		0x4e, 0xc7, 0xfd, 0x77, 0x92, 0xac, 0x03, 0x7a,
	},
	{
		0x26, 0xe8, 0x95, 0x8f, 0xc2, 0xb2, 0x27, 0xb0,
		0x45, 0xc3, 0xf4, 0x89, 0xf2, 0xef, 0x98, 0xf0,
		0xd5, 0xdf, 0xac, 0x05, 0xd3, 0xc6, 0x33, 0x39,
		0xb1, 0x38, 0x02, 0x88, 0x6d, 0x53, 0xfc, 0x05,
	},
}

// isLowOrderKey reports whether key encodes a point in the ed25519 8-torsion subgroup.
func isLowOrderKey(key ed25519.PublicKey) bool {
	if len(key) != ed25519.PublicKeySize {
		return true
	}

	var y [32]byte
	copy(y[:], key)
	y[31] &= 0x7f

	var reduced [32]byte
	var borrow int
	for i := 0; i < 32; i++ {
		d := int(y[i]) - int(fieldModulus[i]) - borrow
		borrow = (d >> 8) & 1
		reduced[i] = byte(d)
	}
	subtle.ConstantTimeCopy(1-borrow, y[:], reduced[:])

	blocked := 0
	for i := range lowOrderYValues {
		blocked |= subtle.ConstantTimeCompare(y[:], lowOrderYValues[i][:])
	}
	return blocked == 1
}
