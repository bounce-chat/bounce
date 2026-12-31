package encryption

import (
	"slices"

	"github.com/bounce-chat/bounce/encryption/dsa"
	"github.com/bounce-chat/bounce/encryption/hashing"
	"github.com/bounce-chat/bounce/encryption/hpke"
	"github.com/bounce-chat/bounce/encryption/kem"
	"github.com/bounce-chat/bounce/encryption/symmetric"
)

const (
	// SignatureGenerationMLDSA87 identifies FIPS 204 ML-DSA-87 device/frame signatures.
	SignatureGenerationMLDSA87 uint32 = 1
	// SignatureGenerationMLDSA87MAYO5 identifies composite ML-DSA-87 + MAYO-5 (NIST Level 5) signatures.
	SignatureGenerationMLDSA87MAYO5 uint32 = 2
	CurrentSignatureGeneration             = SignatureGenerationMLDSA87MAYO5

	// EncapsulationGenerationMLKEM1024 identifies Bounce's v1 ML-KEM-1024 + HKDF-SHA256 + AES-256-GCM HPKE scheme.
	EncapsulationGenerationMLKEM1024 uint32 = 1
	// EncapsulationGenerationMLKEM1024HQC5 identifies Bounce's v2 ML-KEM-1024-HQC-5 + HKDF-SHA256-BLAKE3 + AES-256-GCM-ChaCha20-Poly1305 HPKE scheme.
	EncapsulationGenerationMLKEM1024HQC5 uint32 = 2
	CurrentEncapsulationGeneration              = EncapsulationGenerationMLKEM1024HQC5

	// ProtocolGeneration1 identifies Bounce's v1 single-algorithm PQ ciphersuite.
	ProtocolGeneration1 uint32 = 1
	// ProtocolGeneration2 identifies Bounce's v2 hybrid PQ+PQ NIST Level 5 ciphersuite.
	ProtocolGeneration2       uint32 = 2
	CurrentProtocolGeneration        = ProtocolGeneration2
)

// CipherSuite bundles every cryptographic primitive used by a Bounce protocol generation.
// Swapping an algorithm for a future generation (or a benchmark) is a single suite definition here.
type CipherSuite struct {
	Generation                     uint32
	DefaultSignatureGeneration     uint32
	DefaultEncapsulationGeneration uint32
	DSA                            dsa.Algorithm       // Signing keys & device/user signatures
	KEM                            kem.Algorithm       // Key encapsulation
	Hash                           hashing.Algorithm   // General-purpose hashing & content IDs
	KDF                            hashing.KDF         // Fast key derivation (mailboxes, group ratchets, HPKE)
	PasswordKDF                    hashing.PasswordKDF // Memory-hard password stretching (at-rest key file)
	Symmetric                      symmetric.Algorithm // Symmetric AEAD (sealed frames, chunks, blobs, key file)
	HPKE                           hpke.Scheme         // KEM-DEM hybrid encryption (KEM + KDF + Symmetric)
}

var signatureAlgorithms = map[uint32]dsa.Algorithm{
	SignatureGenerationMLDSA87:      dsa.MLDSA87,
	SignatureGenerationMLDSA87MAYO5: dsa.MLDSA87MAYO5,
}

var encapsulationSchemes = map[uint32]hpke.Scheme{
	EncapsulationGenerationMLKEM1024: {
		KEM:       kem.MLKEM1024,
		KDF:       hashing.HKDFSHA256,
		Symmetric: symmetric.AES256GCM,
	},
	EncapsulationGenerationMLKEM1024HQC5: {
		KEM:       kem.MLKEM1024HQC5,
		KDF:       hashing.HKDFSHA256BLAKE3,
		Symmetric: symmetric.AES256GCMChaCha20Poly1305,
	},
}

var protocolSuites = map[uint32]*CipherSuite{
	ProtocolGeneration1: {
		Generation:                     ProtocolGeneration1,
		DefaultSignatureGeneration:     SignatureGenerationMLDSA87,
		DefaultEncapsulationGeneration: EncapsulationGenerationMLKEM1024,
		DSA:                            dsa.MLDSA87,
		KEM:                            kem.MLKEM1024,
		Hash:                           hashing.BLAKE3,
		KDF:                            hashing.HKDFSHA256,
		PasswordKDF:                    hashing.Argon2ID,
		Symmetric:                      symmetric.AES256GCM,
		HPKE:                           encapsulationSchemes[EncapsulationGenerationMLKEM1024],
	},
	ProtocolGeneration2: {
		Generation:                     ProtocolGeneration2,
		DefaultSignatureGeneration:     SignatureGenerationMLDSA87MAYO5,
		DefaultEncapsulationGeneration: EncapsulationGenerationMLKEM1024HQC5,
		DSA:                            dsa.MLDSA87MAYO5,
		KEM:                            kem.MLKEM1024HQC5,
		Hash:                           hashing.SHA256BLAKE3,
		KDF:                            hashing.HKDFSHA256BLAKE3,
		PasswordKDF:                    hashing.Argon2IDScrypt,
		Symmetric:                      symmetric.AES256GCMChaCha20Poly1305,
		HPKE:                           encapsulationSchemes[EncapsulationGenerationMLKEM1024HQC5],
	},
}

// Suite returns the CipherSuite registered for protocolGen.
func Suite(protocolGen uint32) (*CipherSuite, bool) {
	suite, ok := protocolSuites[protocolGen]
	return suite, ok
}

// CurrentSuite returns the CipherSuite for CurrentProtocolGeneration.
func CurrentSuite() *CipherSuite {
	return protocolSuites[CurrentProtocolGeneration]
}

// SignatureAlgorithm returns the DSA algorithm registered for sigGen.
func SignatureAlgorithm(sigGen uint32) (dsa.Algorithm, bool) {
	algo, ok := signatureAlgorithms[sigGen]
	return algo, ok
}

// SupportedSignatureGenerations returns all registered signature generations in ascending order.
func SupportedSignatureGenerations() []uint32 {
	gens := make([]uint32, 0, len(signatureAlgorithms))
	for gen := range signatureAlgorithms {
		gens = append(gens, gen)
	}
	slices.Sort(gens)
	return gens
}

// MaxSignaturePublicKeySize returns the largest public key size across all registered signature algorithms.
func MaxSignaturePublicKeySize() int {
	best := 0
	for _, algo := range signatureAlgorithms {
		if size := algo.PublicKeySize(); size > best {
			best = size
		}
	}
	return best
}

// MaxSignatureSize returns the largest signature size across all registered signature algorithms.
func MaxSignatureSize() int {
	best := 0
	for _, algo := range signatureAlgorithms {
		if size := algo.SignatureSize(); size > best {
			best = size
		}
	}
	return best
}

// EncapsulationScheme returns the HPKE scheme registered for kemGen.
func EncapsulationScheme(kemGen uint32) (hpke.Scheme, bool) {
	scheme, ok := encapsulationSchemes[kemGen]
	return scheme, ok
}

// MaxKEMPublicKeySize returns the largest KEM public key size across all registered encapsulation schemes.
func MaxKEMPublicKeySize() int {
	best := 0
	for _, scheme := range encapsulationSchemes {
		if size := scheme.KEM.PublicKeySize(); size > best {
			best = size
		}
	}
	return best
}

// MaxKEMPrivateKeySize returns the largest KEM private key size across all registered encapsulation schemes.
func MaxKEMPrivateKeySize() int {
	best := 0
	for _, scheme := range encapsulationSchemes {
		if size := scheme.KEM.PrivateKeySize(); size > best {
			best = size
		}
	}
	return best
}

// MaxKEMCiphertextSize returns the largest KEM ciphertext size across all registered encapsulation schemes.
func MaxKEMCiphertextSize() int {
	best := 0
	for _, scheme := range encapsulationSchemes {
		if size := scheme.KEM.CiphertextSize(); size > best {
			best = size
		}
	}
	return best
}
