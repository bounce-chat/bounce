package symmetric

import (
	"crypto/rand"
	"encoding/binary"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestAES256GCMRoundTripAndValidation(t *testing.T) {
	t.Parallel()

	algo := AES256GCM
	assert.Equal(t, "AES-256-GCM", algo.Name())
	assert.Equal(t, 32, algo.KeySize())
	assert.Equal(t, 12, algo.NonceSize())
	assert.Equal(t, 16, algo.Overhead())

	key := make([]byte, algo.KeySize())
	_, err := rand.Read(key)
	assert.NoError(t, err)

	plaintext := []byte("secret message")
	aad := []byte("associated-data")

	// Random-nonce Seal / Open
	ct, err := algo.Seal(key, plaintext, aad)
	assert.NoError(t, err)
	assert.Equal(t, len(plaintext)+algo.NonceSize()+algo.Overhead(), len(ct))

	opened, err := algo.Open(key, ct, aad)
	assert.NoError(t, err)
	assert.Equal(t, plaintext, opened)

	// Wrong AAD, tampered ciphertext, or wrong key must fail
	_, err = algo.Open(key, ct, []byte("wrong-aad"))
	assert.Error(t, err)

	tampered := append([]byte(nil), ct...)
	tampered[len(tampered)-1] ^= 0xff
	_, err = algo.Open(key, tampered, aad)
	assert.Error(t, err)

	otherKey := make([]byte, algo.KeySize())
	_, err = rand.Read(otherKey)
	assert.NoError(t, err)
	_, err = algo.Open(otherKey, ct, aad)
	assert.Error(t, err)

	// Non-32-byte keys (including valid AES-128/AES-192 sizes) must be rejected
	_, err = algo.Seal(make([]byte, 16), plaintext, aad)
	assert.Error(t, err)
	_, err = algo.Open(make([]byte, 24), ct, aad)
	assert.Error(t, err)
	_, err = algo.NewAEAD(make([]byte, 16))
	assert.Error(t, err)

	// Short or empty ciphertext must be rejected cleanly
	_, err = algo.Open(key, nil, aad)
	assert.Error(t, err)
	_, err = algo.Open(key, make([]byte, algo.NonceSize()+algo.Overhead()-1), aad)
	assert.Error(t, err)

	// Empty plaintext round-trips cleanly
	emptyCT, err := algo.Seal(key, nil, aad)
	assert.NoError(t, err)
	assert.Equal(t, algo.NonceSize()+algo.Overhead(), len(emptyCT))
	emptyOpened, err := algo.Open(key, emptyCT, aad)
	assert.NoError(t, err)
	assert.Equal(t, 0, len(emptyOpened))

	// Explicit-nonce AEAD
	aead, err := algo.NewAEAD(key)
	assert.NoError(t, err)
	nonce := make([]byte, aead.NonceSize())
	binary.LittleEndian.PutUint32(nonce, 7)
	explicitCT := aead.Seal(nil, nonce, plaintext, aad)
	assert.Equal(t, len(plaintext)+algo.Overhead(), len(explicitCT))
	explicitOpened, err := aead.Open(nil, nonce, explicitCT, aad)
	assert.NoError(t, err)
	assert.Equal(t, plaintext, explicitOpened)
}

func TestAES256GCMChaCha20Poly1305RoundTripAndValidation(t *testing.T) {
	t.Parallel()

	algo := AES256GCMChaCha20Poly1305
	assert.Equal(t, "AES-256-GCM-ChaCha20-Poly1305", algo.Name())
	assert.Equal(t, 64, algo.KeySize())
	assert.Equal(t, 12, algo.NonceSize())
	assert.Equal(t, 32, algo.Overhead())

	innerKey := make([]byte, 32)
	outerKey := make([]byte, 32)
	_, err := rand.Read(innerKey)
	assert.NoError(t, err)
	_, err = rand.Read(outerKey)
	assert.NoError(t, err)

	key, err := CombineKeys(innerKey, outerKey)
	assert.NoError(t, err)
	assert.Equal(t, 64, len(key))

	plaintext := []byte("cascaded secret message")
	aad := []byte("cascaded-aad")

	// Random-nonce Seal / Open
	ct, err := algo.Seal(key, plaintext, aad)
	assert.NoError(t, err)
	assert.Equal(t, len(plaintext)+cascadeSealExpansion, len(ct))

	opened, err := algo.Open(key, ct, aad)
	assert.NoError(t, err)
	assert.Equal(t, plaintext, opened)

	// Dual-key helpers match Seal / Open
	dualCT, err := SealDual(innerKey, outerKey, plaintext, aad)
	assert.NoError(t, err)
	dualOpened, err := OpenDual(innerKey, outerKey, dualCT, aad)
	assert.NoError(t, err)
	assert.Equal(t, plaintext, dualOpened)

	// Empty plaintext round-trip
	emptyCT, err := algo.Seal(key, nil, aad)
	assert.NoError(t, err)
	assert.Equal(t, cascadeSealExpansion, len(emptyCT))
	emptyOpened, err := algo.Open(key, emptyCT, aad)
	assert.NoError(t, err)
	assert.Equal(t, 0, len(emptyOpened))

	// Tampered outer ciphertext, wrong AAD, wrong inner key, or wrong outer key must fail
	tampered := append([]byte(nil), ct...)
	tampered[len(tampered)-1] ^= 0xff
	_, err = algo.Open(key, tampered, aad)
	assert.Error(t, err)

	_, err = algo.Open(key, ct, []byte("wrong-aad"))
	assert.Error(t, err)

	otherInner := make([]byte, 32)
	_, err = rand.Read(otherInner)
	assert.NoError(t, err)
	_, err = OpenDual(otherInner, outerKey, ct, aad)
	assert.Error(t, err)

	otherOuter := make([]byte, 32)
	_, err = rand.Read(otherOuter)
	assert.NoError(t, err)
	_, err = OpenDual(innerKey, otherOuter, ct, aad)
	assert.Error(t, err)

	// Short ciphertext and wrong key lengths must be rejected
	_, err = algo.Open(key, make([]byte, cascadeSealExpansion-1), aad)
	assert.Error(t, err)
	_, err = algo.Seal(make([]byte, 32), plaintext, aad)
	assert.Error(t, err)
	_, err = algo.Open(make([]byte, 32), ct, aad)
	assert.Error(t, err)
	_, err = algo.NewAEAD(make([]byte, 32))
	assert.Error(t, err)
	_, err = CombineKeys(make([]byte, 16), outerKey)
	assert.Error(t, err)
	_, err = SealDual(make([]byte, 16), outerKey, plaintext, aad)
	assert.Error(t, err)
	_, err = OpenDual(innerKey, make([]byte, 16), ct, aad)
	assert.Error(t, err)

	// Explicit-nonce AEAD
	aead, err := algo.NewAEAD(key)
	assert.NoError(t, err)
	assert.Equal(t, 12, aead.NonceSize())
	assert.Equal(t, 32, aead.Overhead())
	nonce := make([]byte, aead.NonceSize())
	binary.LittleEndian.PutUint32(nonce, 42)
	explicitCT := aead.Seal(nil, nonce, plaintext, aad)
	assert.Equal(t, len(plaintext)+32, len(explicitCT))
	explicitOpened, err := aead.Open(nil, nonce, explicitCT, aad)
	assert.NoError(t, err)
	assert.Equal(t, plaintext, explicitOpened)
	_, err = aead.Open(nil, nonce, explicitCT, []byte("wrong-aad"))
	assert.Error(t, err)
}
