package symmetric

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	chachaKeySize   = chacha20poly1305.KeySize
	aes256KeySize   = 32
	cascadeKeySize  = chachaKeySize + aes256KeySize
	cascadeNonceLen = 12
	cascadeTagLen   = 16 + 16
	// Random-nonce Seal embeds an independent 12-byte nonce + 16-byte tag for each layer.
	cascadeSealExpansion = 2*cascadeNonceLen + cascadeTagLen
)

var (
	errInvalidCascadeKeySize = errors.New("invalid cascaded AEAD key size")
	errCascadeCiphertext     = errors.New("invalid cascaded AEAD ciphertext")
)

// AES256GCMChaCha20Poly1305 cascades ChaCha20-Poly1305 (inner) wrapped in AES-256-GCM (outer).
// Putting AES-256-GCM on the outside gives fast hardware-accelerated rejection of tampered packets
// on modern x86-64/ARM64 CPUs, while the inner ChaCha20-Poly1305 layer provides algorithmic diversity
// with a distinct ARX construction.
//
// Keys are 64 bytes: key[:32] for the inner ChaCha20-Poly1305 layer and key[32:64] for the outer
// AES-256-GCM layer. Production callers MUST supply two cryptographically independent 32-byte keys.
var AES256GCMChaCha20Poly1305 Algorithm = aes256GCMChaCha20Poly1305{}

type aes256GCMChaCha20Poly1305 struct{}

func (aes256GCMChaCha20Poly1305) Name() string {
	return "AES-256-GCM-ChaCha20-Poly1305"
}

func (aes256GCMChaCha20Poly1305) KeySize() int {
	return cascadeKeySize
}

func (aes256GCMChaCha20Poly1305) NonceSize() int {
	return cascadeNonceLen
}

func (aes256GCMChaCha20Poly1305) Overhead() int {
	return cascadeTagLen
}

func (aes256GCMChaCha20Poly1305) SealOverhead() int {
	return cascadeSealExpansion
}

// CombineKeys packs an independent 32-byte inner (ChaCha20-Poly1305) key and 32-byte outer
// (AES-256-GCM) key into the 64-byte key expected by AES256GCMChaCha20Poly1305.
func CombineKeys(innerKey, outerKey []byte) ([]byte, error) {
	if len(innerKey) != chachaKeySize || len(outerKey) != aes256KeySize {
		return nil, errInvalidCascadeKeySize
	}
	combined := make([]byte, cascadeKeySize)
	copy(combined[:chachaKeySize], innerKey)
	copy(combined[chachaKeySize:], outerKey)
	return combined, nil
}

// SealDual encrypts plaintext with two separate 32-byte keys (inner ChaCha20-Poly1305, outer AES-256-GCM).
func SealDual(innerKey, outerKey, plaintext, aad []byte) ([]byte, error) {
	combined, err := CombineKeys(innerKey, outerKey)
	if err != nil {
		return nil, err
	}
	return AES256GCMChaCha20Poly1305.Seal(combined, plaintext, aad)
}

// OpenDual decrypts a ciphertext produced by SealDual or AES256GCMChaCha20Poly1305.Seal.
func OpenDual(innerKey, outerKey, ciphertext, aad []byte) ([]byte, error) {
	combined, err := CombineKeys(innerKey, outerKey)
	if err != nil {
		return nil, err
	}
	return AES256GCMChaCha20Poly1305.Open(combined, ciphertext, aad)
}

func newCascadeLayerAEADs(key []byte) (inner cipher.AEAD, outer cipher.AEAD, err error) {
	if len(key) != cascadeKeySize {
		return nil, nil, errInvalidCascadeKeySize
	}
	inner, err = chacha20poly1305.New(key[:chachaKeySize])
	if err != nil {
		return nil, nil, err
	}
	block, err := aes.NewCipher(key[chachaKeySize:])
	if err != nil {
		return nil, nil, err
	}
	outer, err = cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	return inner, outer, nil
}

func (aes256GCMChaCha20Poly1305) NewAEAD(key []byte) (AEAD, error) {
	inner, outer, err := newCascadeLayerAEADs(key)
	if err != nil {
		return nil, err
	}
	return &cascadedAEAD{inner: inner, outer: outer}, nil
}

func (aes256GCMChaCha20Poly1305) Seal(key, plaintext, aad []byte) ([]byte, error) {
	inner, outer, err := newCascadeLayerAEADs(key)
	if err != nil {
		return nil, err
	}

	innerBuf := make([]byte, cascadeNonceLen, cascadeNonceLen+len(plaintext)+inner.Overhead())
	if _, err := rand.Read(innerBuf[:cascadeNonceLen]); err != nil {
		return nil, err
	}
	innerSealed := inner.Seal(innerBuf, innerBuf[:cascadeNonceLen], plaintext, aad)

	outerBuf := make([]byte, cascadeNonceLen, cascadeNonceLen+len(innerSealed)+outer.Overhead())
	if _, err := rand.Read(outerBuf[:cascadeNonceLen]); err != nil {
		return nil, err
	}
	return outer.Seal(outerBuf, outerBuf[:cascadeNonceLen], innerSealed, aad), nil
}

func (aes256GCMChaCha20Poly1305) Open(key, ciphertext, aad []byte) ([]byte, error) {
	inner, outer, err := newCascadeLayerAEADs(key)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < cascadeSealExpansion {
		return nil, errCascadeCiphertext
	}

	// Authenticate and strip outer AES-256-GCM first before passing anything to inner ChaCha20-Poly1305.
	outerNonce := ciphertext[:cascadeNonceLen]
	innerSealed, err := outer.Open(nil, outerNonce, ciphertext[cascadeNonceLen:], aad)
	if err != nil {
		return nil, err
	}
	if len(innerSealed) < cascadeNonceLen+inner.Overhead() {
		return nil, errCascadeCiphertext
	}

	innerNonce := innerSealed[:cascadeNonceLen]
	return inner.Open(nil, innerNonce, innerSealed[cascadeNonceLen:], aad)
}

type cascadedAEAD struct {
	inner cipher.AEAD
	outer cipher.AEAD
}

func (c *cascadedAEAD) NonceSize() int {
	return cascadeNonceLen
}

func (c *cascadedAEAD) Overhead() int {
	return c.inner.Overhead() + c.outer.Overhead()
}

func (c *cascadedAEAD) Seal(dst, nonce, plaintext, additionalData []byte) []byte {
	innerCT := c.inner.Seal(nil, nonce, plaintext, additionalData)
	return c.outer.Seal(dst, nonce, innerCT, additionalData)
}

func (c *cascadedAEAD) Open(dst, nonce, ciphertext, additionalData []byte) ([]byte, error) {
	innerCT, err := c.outer.Open(nil, nonce, ciphertext, additionalData)
	if err != nil {
		return nil, err
	}
	return c.inner.Open(dst, nonce, innerCT, additionalData)
}
