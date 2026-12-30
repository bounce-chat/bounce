package hashing

import (
	"crypto/sha256"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestBLAKE3(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "BLAKE3-256", BLAKE3.Name())
	assert.Equal(t, 32, BLAKE3.Size())

	data := []byte("bounce hashing test")
	sum := BLAKE3.Sum(data)
	assert.Equal(t, 32, len(sum))

	arr := BLAKE3.Sum256(data)
	assert.Equal(t, arr[:], sum)

	h := BLAKE3.New()
	_, err := h.Write(data[:6])
	assert.NoError(t, err)
	_, err = h.Write(data[6:])
	assert.NoError(t, err)
	assert.Equal(t, sum, h.Sum(nil))

	k1 := make([]byte, 32)
	k2 := make([]byte, 32)
	BLAKE3.DeriveKey("ctx-a", data, k1)
	BLAKE3.DeriveKey("ctx-b", data, k2)
	assert.NotEqual(t, k1, k2)
}

func TestHKDFSHA256(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "HKDF-SHA256", HKDFSHA256.Name())

	secret := []byte("0123456789abcdef0123456789abcdef")
	salt := []byte("salt-value")

	k1, err := HKDFSHA256.Derive(secret, salt, "info-a", 32)
	assert.NoError(t, err)
	assert.Equal(t, 32, len(k1))

	k1Again, err := HKDFSHA256.Derive(secret, salt, "info-a", 32)
	assert.NoError(t, err)
	assert.Equal(t, k1, k1Again)

	k2, err := HKDFSHA256.Derive(secret, salt, "info-b", 32)
	assert.NoError(t, err)
	assert.NotEqual(t, k1, k2)

	k3, err := HKDFSHA256.Derive(secret, []byte("other-salt"), "info-a", 32)
	assert.NoError(t, err)
	assert.NotEqual(t, k1, k3)

	short, err := HKDFSHA256.Derive(secret, nil, "label", 16)
	assert.NoError(t, err)
	assert.Equal(t, 16, len(short))
}

func TestArgon2ID(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "Argon2id", Argon2ID.Name())

	salt := []byte("0123456789abcdef")
	k1 := Argon2ID.Derive([]byte("password"), salt, 1, 64, 1, 32)
	assert.Equal(t, 32, len(k1))

	k2 := Argon2ID.Derive([]byte("password"), salt, 1, 64, 1, 32)
	assert.Equal(t, k1, k2)

	k3 := Argon2ID.Derive([]byte("other"), salt, 1, 64, 1, 32)
	assert.NotEqual(t, k1, k3)
}

func TestHybridHashes(t *testing.T) {
	t.Parallel()

	data := []byte("hybrid post-quantum hash combiner test payload")

	// SHA-256 || BLAKE3-256 (64 bytes)
	assert.Equal(t, "SHA-256-BLAKE3-256", SHA256BLAKE3.Name())
	assert.Equal(t, 64, SHA256BLAKE3.Size())
	sum1 := SHA256BLAKE3.Sum(data)
	assert.Equal(t, 64, len(sum1))
	wantSHA256 := sha256.Sum256(data)
	wantBLAKE3 := BLAKE3.Sum256(data)
	assert.Equal(t, append(wantSHA256[:], wantBLAKE3[:]...), sum1)

	h1 := SHA256BLAKE3.New()
	assert.Equal(t, 64, h1.Size())
	assert.True(t, h1.BlockSize() > 0)
	_, err := h1.Write(data[:10])
	assert.NoError(t, err)
	_, err = h1.Write(data[10:])
	assert.NoError(t, err)
	assert.Equal(t, sum1, h1.Sum(nil))
	h1.Reset()
	_, err = h1.Write(data)
	assert.NoError(t, err)
	assert.Equal(t, sum1, h1.Sum(nil))
}
