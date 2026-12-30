package kem

import (
	"crypto/mlkem"
	"crypto/sha3"
	"errors"

	"github.com/bounce-chat/bounce/encryption/oqs"
)

const mlkem1024HQC5DomainTag = "bounce-hybrid-kem-mlkem1024-hqc5-v1"

var (
	errInvalidHybridPublicKey  = errors.New("invalid hybrid KEM public key")
	errInvalidHybridPrivateKey = errors.New("invalid hybrid KEM private key")
)

// MLKEM1024HQC5 combines FIPS 203 ML-KEM-1024 (module-lattice, NIST Level 5) with HQC-5
// (code-based, v5.1, NIST Level 5) using a NIST SP 800-227 hybrid combiner:
//
//	ss = SHA3-256(domain || ss_mlkem || ss_hqc || ct_mlkem || ct_hqc || pk_mlkem || pk_hqc)
//
// Because HQC-5 uses a 32-byte seed secret key, the hybrid private key stores
// (sk_mlkem || sk_hqc || pk_hqc) so Decapsulate binds both public keys without changing kem.Algorithm.
var MLKEM1024HQC5 Algorithm = mlKEM1024HQC5{}

type mlKEM1024HQC5 struct{}

func (mlKEM1024HQC5) Name() string {
	return "ML-KEM-1024-HQC-5"
}

func (mlKEM1024HQC5) PublicKeySize() int {
	return mlkem.EncapsulationKeySize1024 + oqs.HQC5PublicKeySize
}

func (mlKEM1024HQC5) PrivateKeySize() int {
	return mlkem.SeedSize + oqs.HQC5SecretKeySize + oqs.HQC5PublicKeySize
}

func (mlKEM1024HQC5) CiphertextSize() int {
	return mlkem.CiphertextSize1024 + oqs.HQC5CiphertextSize
}

func (mlKEM1024HQC5) SharedKeySize() int {
	return 32
}

func combineMLKEM1024HQC5Secret(ssMLKEM, ssHQC, ctMLKEM, ctHQC, pkMLKEM, pkHQC []byte) []byte {
	h := sha3.New256()
	h.Write([]byte(mlkem1024HQC5DomainTag))
	h.Write(ssMLKEM)
	h.Write(ssHQC)
	h.Write(ctMLKEM)
	h.Write(ctHQC)
	h.Write(pkMLKEM)
	h.Write(pkHQC)
	return h.Sum(nil)
}

func (mlKEM1024HQC5) GenerateKey() ([]byte, []byte, error) {
	pkMLKEM, skMLKEM, err := MLKEM1024.GenerateKey()
	if err != nil {
		return nil, nil, err
	}

	pkHQC, skHQC, err := oqs.HQC5KeyGen()
	if err != nil {
		return nil, nil, err
	}

	pk := make([]byte, 0, len(pkMLKEM)+len(pkHQC))
	pk = append(pk, pkMLKEM...)
	pk = append(pk, pkHQC...)

	sk := make([]byte, 0, len(skMLKEM)+len(skHQC)+len(pkHQC))
	sk = append(sk, skMLKEM...)
	sk = append(sk, skHQC...)
	sk = append(sk, pkHQC...)

	return pk, sk, nil
}

func (a mlKEM1024HQC5) ValidPublicKey(publicKey []byte) bool {
	if len(publicKey) != a.PublicKeySize() {
		return false
	}
	return MLKEM1024.ValidPublicKey(publicKey[:mlkem.EncapsulationKeySize1024])
}

func (a mlKEM1024HQC5) ValidPrivateKey(privateKey []byte) bool {
	if len(privateKey) != a.PrivateKeySize() {
		return false
	}
	return MLKEM1024.ValidPrivateKey(privateKey[:mlkem.SeedSize])
}

func (a mlKEM1024HQC5) Encapsulate(publicKey []byte) ([]byte, []byte, error) {
	if !a.ValidPublicKey(publicKey) {
		return nil, nil, errInvalidHybridPublicKey
	}
	pkMLKEM := publicKey[:mlkem.EncapsulationKeySize1024]
	pkHQC := publicKey[mlkem.EncapsulationKeySize1024:]

	ssMLKEM, ctMLKEM, err := MLKEM1024.Encapsulate(pkMLKEM)
	if err != nil {
		return nil, nil, err
	}

	ssHQC, ctHQC, err := oqs.HQC5Encapsulate(pkHQC)
	if err != nil {
		return nil, nil, err
	}

	ct := make([]byte, 0, len(ctMLKEM)+len(ctHQC))
	ct = append(ct, ctMLKEM...)
	ct = append(ct, ctHQC...)

	ss := combineMLKEM1024HQC5Secret(ssMLKEM, ssHQC, ctMLKEM, ctHQC, pkMLKEM, pkHQC)
	return ss, ct, nil
}

func (a mlKEM1024HQC5) Decapsulate(privateKey, ciphertext []byte) ([]byte, error) {
	if !a.ValidPrivateKey(privateKey) {
		return nil, errInvalidHybridPrivateKey
	}
	if len(ciphertext) != a.CiphertextSize() {
		return nil, errInvalidCiphertextLength
	}

	skMLKEM := privateKey[:mlkem.SeedSize]
	skHQC := privateKey[mlkem.SeedSize : mlkem.SeedSize+oqs.HQC5SecretKeySize]
	pkHQC := privateKey[mlkem.SeedSize+oqs.HQC5SecretKeySize:]

	ctMLKEM := ciphertext[:mlkem.CiphertextSize1024]
	ctHQC := ciphertext[mlkem.CiphertextSize1024:]

	dkMLKEM, err := mlkem.NewDecapsulationKey1024(skMLKEM)
	if err != nil {
		return nil, err
	}
	ssMLKEM, err := dkMLKEM.Decapsulate(ctMLKEM)
	if err != nil {
		return nil, err
	}
	pkMLKEM := dkMLKEM.EncapsulationKey().Bytes()

	ssHQC, err := oqs.HQC5Decapsulate(skHQC, ctHQC)
	if err != nil {
		return nil, err
	}

	return combineMLKEM1024HQC5Secret(ssMLKEM, ssHQC, ctMLKEM, ctHQC, pkMLKEM, pkHQC), nil
}
