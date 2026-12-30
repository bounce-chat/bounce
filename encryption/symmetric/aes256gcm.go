package symmetric

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
)

var errInvalidKeySize = errors.New("invalid AES-256-GCM key size")

// AES256GCM implements AES-256-GCM authenticated encryption.
var AES256GCM Algorithm = aes256GCM{}

type aes256GCM struct{}

func (aes256GCM) Name() string {
	return "AES-256-GCM"
}

func (aes256GCM) KeySize() int {
	return 32
}

func (aes256GCM) NonceSize() int {
	return 12
}

func (aes256GCM) Overhead() int {
	return 16
}

func (a aes256GCM) SealOverhead() int {
	return a.NonceSize() + a.Overhead()
}

func (a aes256GCM) NewAEAD(key []byte) (AEAD, error) {
	if len(key) != a.KeySize() {
		return nil, errInvalidKeySize
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (a aes256GCM) Seal(key, plaintext, aad []byte) ([]byte, error) {
	if len(key) != a.KeySize() {
		return nil, errInvalidKeySize
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(nil, nil, plaintext, aad), nil
}

func (a aes256GCM) Open(key, ciphertext, aad []byte) ([]byte, error) {
	if len(key) != a.KeySize() {
		return nil, errInvalidKeySize
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nil, ciphertext, aad)
}
