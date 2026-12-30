package dsa

import (
	"crypto/mldsa"
	"crypto/sha512"
	"errors"

	"github.com/bounce-chat/bounce/encryption/oqs"
)

const (
	compositeSignaturePrefix = "CompositeAlgorithmSignatures2025"
	mldsa87MAYO5Domain       = "bounce-composite-mldsa87-mayo5-v1"
)

var (
	errInvalidCompositePrivateKey = errors.New("invalid composite DSA private key")
	errCompositeContextTooLong    = errors.New("composite DSA context exceeds 255 bytes")
)

// MLDSA87MAYO5 combines FIPS 204 ML-DSA-87 (lattice, NIST Level 5) with MAYO-5 (multivariate,
// NIST Level 5) using an RFC 10073-style pre-hash, domain-separated AND combiner:
//
//	M' = "CompositeAlgorithmSignatures2025" || domain || uint8(len(ctx)) || ctx || SHA-512(message)
//
// Both component signatures are computed over M' and both MUST verify for Verify to return true.
var MLDSA87MAYO5 Algorithm = mlDSA87MAYO5{}

type mlDSA87MAYO5 struct{}

func (mlDSA87MAYO5) Name() string {
	return "ML-DSA-87-MAYO-5"
}

func (mlDSA87MAYO5) PublicKeySize() int {
	return mldsa.MLDSA87PublicKeySize + oqs.MAYO5PublicKeySize
}

func (mlDSA87MAYO5) PrivateKeySize() int {
	return mldsa.PrivateKeySize + oqs.MAYO5SecretKeySize
}

func (mlDSA87MAYO5) SignatureSize() int {
	return mldsa.MLDSA87SignatureSize + oqs.MAYO5SignatureSize
}

func mldsa87MAYO5Representative(message []byte, context string) ([]byte, error) {
	if len(context) > 255 {
		return nil, errCompositeContextTooLong
	}
	digest := sha512.Sum512(message)
	rep := make([]byte, 0, len(compositeSignaturePrefix)+len(mldsa87MAYO5Domain)+1+len(context)+len(digest))
	rep = append(rep, compositeSignaturePrefix...)
	rep = append(rep, mldsa87MAYO5Domain...)
	rep = append(rep, byte(len(context)))
	rep = append(rep, context...)
	rep = append(rep, digest[:]...)
	return rep, nil
}

func (mlDSA87MAYO5) GenerateKey() ([]byte, []byte, error) {
	pkMLDSA, skMLDSA, err := MLDSA87.GenerateKey()
	if err != nil {
		return nil, nil, err
	}

	pkMAYO, skMAYO, err := oqs.MAYO5KeyGen()
	if err != nil {
		return nil, nil, err
	}

	pk := make([]byte, 0, len(pkMLDSA)+len(pkMAYO))
	pk = append(pk, pkMLDSA...)
	pk = append(pk, pkMAYO...)

	sk := make([]byte, 0, len(skMLDSA)+len(skMAYO))
	sk = append(sk, skMLDSA...)
	sk = append(sk, skMAYO...)

	return pk, sk, nil
}

func (a mlDSA87MAYO5) ValidPublicKey(publicKey []byte) bool {
	if len(publicKey) != a.PublicKeySize() {
		return false
	}
	return MLDSA87.ValidPublicKey(publicKey[:mldsa.MLDSA87PublicKeySize])
}

func (a mlDSA87MAYO5) ValidPrivateKey(privateKey []byte) bool {
	if len(privateKey) != a.PrivateKeySize() {
		return false
	}
	return MLDSA87.ValidPrivateKey(privateKey[:mldsa.PrivateKeySize])
}

func (a mlDSA87MAYO5) Sign(privateKey, message []byte, context string) ([]byte, error) {
	if !a.ValidPrivateKey(privateKey) {
		return nil, errInvalidCompositePrivateKey
	}
	rep, err := mldsa87MAYO5Representative(message, context)
	if err != nil {
		return nil, err
	}

	skMLDSA := privateKey[:mldsa.PrivateKeySize]
	skMAYO := privateKey[mldsa.PrivateKeySize:]

	sigMLDSA, err := MLDSA87.Sign(skMLDSA, rep, mldsa87MAYO5Domain)
	if err != nil {
		return nil, err
	}
	sigMAYO, err := oqs.MAYO5Sign(skMAYO, rep)
	if err != nil {
		return nil, err
	}

	out := make([]byte, 0, len(sigMLDSA)+len(sigMAYO))
	out = append(out, sigMLDSA...)
	out = append(out, sigMAYO...)
	return out, nil
}

func (a mlDSA87MAYO5) Verify(publicKey, message, signature []byte, context string) bool {
	if !a.ValidPublicKey(publicKey) || len(signature) != a.SignatureSize() {
		return false
	}
	rep, err := mldsa87MAYO5Representative(message, context)
	if err != nil {
		return false
	}

	pkMLDSA := publicKey[:mldsa.MLDSA87PublicKeySize]
	pkMAYO := publicKey[mldsa.MLDSA87PublicKeySize:]
	sigMLDSA := signature[:mldsa.MLDSA87SignatureSize]
	sigMAYO := signature[mldsa.MLDSA87SignatureSize:]

	if !MLDSA87.Verify(pkMLDSA, rep, sigMLDSA, mldsa87MAYO5Domain) {
		return false
	}
	return oqs.MAYO5Verify(pkMAYO, rep, sigMAYO)
}
