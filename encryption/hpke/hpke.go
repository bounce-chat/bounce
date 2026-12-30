package hpke

import (
	"errors"

	"github.com/bounce-chat/bounce/encryption/hashing"
	"github.com/bounce-chat/bounce/encryption/kem"
	"github.com/bounce-chat/bounce/encryption/symmetric"
)

var errIncompleteScheme = errors.New("incomplete HPKE scheme configuration")

// Scheme composes a KEM, a fast KDF, and a symmetric AEAD into Bounce's KEM-DEM hybrid public-key
// encryption construction:
//
//  1. Encapsulate a fresh shared secret to recipientPublicKey -> (shared, kemCT).
//  2. Derive a one-time KEK via KDF(secret=shared, salt=kemCT, info=info, length=Symmetric.KeySize()).
//  3. Seal plaintext with Symmetric.Seal(kek, plaintext, aad).
//
// Note: this is Bounce's KEM-DEM wire format, not RFC 9180 HPKE wire framing.
type Scheme struct {
	KEM       kem.Algorithm
	KDF       hashing.KDF
	Symmetric symmetric.Algorithm
}

// Seal encapsulates a fresh shared secret to recipientPublicKey and seals plaintext with aad under
// a KEK bound to kemCT and info.
func (s Scheme) Seal(recipientPublicKey, plaintext, aad []byte, info string) (kemCT, ciphertext []byte, err error) {
	if s.KEM == nil || s.KDF == nil || s.Symmetric == nil {
		return nil, nil, errIncompleteScheme
	}
	shared, kemCT, err := s.KEM.Encapsulate(recipientPublicKey)
	if err != nil {
		return nil, nil, err
	}
	kek, err := s.KDF.Derive(shared, kemCT, info, s.Symmetric.KeySize())
	if err != nil {
		return nil, nil, err
	}
	ciphertext, err = s.Symmetric.Seal(kek, plaintext, aad)
	if err != nil {
		return nil, nil, err
	}
	return kemCT, ciphertext, nil
}

// Open decapsulates kemCT with privateKey and opens ciphertext under the KEK bound to kemCT and info.
func (s Scheme) Open(privateKey, kemCT, ciphertext, aad []byte, info string) ([]byte, bool) {
	if s.KEM == nil || s.KDF == nil || s.Symmetric == nil {
		return nil, false
	}
	if len(kemCT) != s.KEM.CiphertextSize() || len(ciphertext) == 0 {
		return nil, false
	}
	shared, err := s.KEM.Decapsulate(privateKey, kemCT)
	if err != nil {
		return nil, false
	}
	kek, err := s.KDF.Derive(shared, kemCT, info, s.Symmetric.KeySize())
	if err != nil {
		return nil, false
	}
	plaintext, err := s.Symmetric.Open(kek, ciphertext, aad)
	if err != nil {
		return nil, false
	}
	return plaintext, true
}
