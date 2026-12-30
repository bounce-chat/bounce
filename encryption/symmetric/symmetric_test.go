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
