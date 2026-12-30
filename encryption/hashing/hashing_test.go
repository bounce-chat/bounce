package hashing

import (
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
