package dsa

import (
	"crypto/mldsa"
	"crypto/rand"
)

// MLDSA87 implements FIPS 204 ML-DSA-87.
var MLDSA87 Algorithm = mlDSA87{}

type mlDSA87 struct{}

func (mlDSA87) Name() string {
	return "ML-DSA-87"
}

func (mlDSA87) PublicKeySize() int {
	return mldsa.MLDSA87PublicKeySize
}

func (mlDSA87) PrivateKeySize() int {
	return mldsa.PrivateKeySize
}

func (mlDSA87) SignatureSize() int {
	return mldsa.MLDSA87SignatureSize
}

func (mlDSA87) GenerateKey() ([]byte, []byte, error) {
	sk, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		return nil, nil, err
	}
	return sk.PublicKey().Bytes(), sk.Bytes(), nil
}

func (a mlDSA87) ValidPublicKey(publicKey []byte) bool {
	if len(publicKey) != a.PublicKeySize() {
		return false
	}
	_, err := mldsa.NewPublicKey(mldsa.MLDSA87(), publicKey)
	return err == nil
}

func (a mlDSA87) ValidPrivateKey(privateKey []byte) bool {
	if len(privateKey) != a.PrivateKeySize() {
		return false
	}
	_, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), privateKey)
	return err == nil
}

func (mlDSA87) Sign(privateKey, message []byte, context string) ([]byte, error) {
	sk, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), privateKey)
	if err != nil {
		return nil, err
	}
	return sk.Sign(rand.Reader, message, &mldsa.Options{Context: context})
}

func (a mlDSA87) Verify(publicKey, message, signature []byte, context string) bool {
	if len(signature) != a.SignatureSize() {
		return false
	}
	pk, err := mldsa.NewPublicKey(mldsa.MLDSA87(), publicKey)
	if err != nil {
		return false
	}
	return mldsa.Verify(pk, message, signature, &mldsa.Options{Context: context}) == nil
}
