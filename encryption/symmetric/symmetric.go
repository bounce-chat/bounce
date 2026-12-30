package symmetric

import "crypto/cipher"

// AEAD aliases stdlib cipher.AEAD for explicit-nonce and key-reusing callers (e.g. chunked blobs and files).
type AEAD = cipher.AEAD

// Algorithm is a symmetric authenticated encryption (AEAD) scheme.
type Algorithm interface {
	Name() string
	KeySize() int
	NonceSize() int
	Overhead() int
	SealOverhead() int
	NewAEAD(key []byte) (AEAD, error)
	Seal(key, plaintext, aad []byte) ([]byte, error)
	Open(key, ciphertext, aad []byte) ([]byte, error)
}
