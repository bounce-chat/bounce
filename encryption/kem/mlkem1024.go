package kem

import (
	"crypto/mlkem"
	"errors"
)

var errInvalidCiphertextLength = errors.New("invalid KEM ciphertext length")

// MLKEM1024 implements FIPS 203 ML-KEM-1024.
var MLKEM1024 Algorithm = mlKEM1024{}

type mlKEM1024 struct{}

func (mlKEM1024) Name() string {
	return "ML-KEM-1024"
}

func (mlKEM1024) PublicKeySize() int {
	return mlkem.EncapsulationKeySize1024
}

func (mlKEM1024) PrivateKeySize() int {
	return mlkem.SeedSize
}

func (mlKEM1024) CiphertextSize() int {
	return mlkem.CiphertextSize1024
}

func (mlKEM1024) SharedKeySize() int {
	return mlkem.SharedKeySize
}

func (mlKEM1024) GenerateKey() ([]byte, []byte, error) {
	dk, err := mlkem.GenerateKey1024()
	if err != nil {
		return nil, nil, err
	}
	return dk.EncapsulationKey().Bytes(), dk.Bytes(), nil
}

func (a mlKEM1024) ValidPublicKey(publicKey []byte) bool {
	if len(publicKey) != a.PublicKeySize() {
		return false
	}
	_, err := mlkem.NewEncapsulationKey1024(publicKey)
	return err == nil
}

func (a mlKEM1024) ValidPrivateKey(privateKey []byte) bool {
	if len(privateKey) != a.PrivateKeySize() {
		return false
	}
	_, err := mlkem.NewDecapsulationKey1024(privateKey)
	return err == nil
}

func (mlKEM1024) Encapsulate(publicKey []byte) ([]byte, []byte, error) {
	ek, err := mlkem.NewEncapsulationKey1024(publicKey)
	if err != nil {
		return nil, nil, err
	}
	shared, ct := ek.Encapsulate()
	return shared, ct, nil
}

func (a mlKEM1024) Decapsulate(privateKey, ciphertext []byte) ([]byte, error) {
	if len(ciphertext) != a.CiphertextSize() {
		return nil, errInvalidCiphertextLength
	}
	dk, err := mlkem.NewDecapsulationKey1024(privateKey)
	if err != nil {
		return nil, err
	}
	return dk.Decapsulate(ciphertext)
}
