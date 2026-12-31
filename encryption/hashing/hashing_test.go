package hashing

import (
	"crypto/sha256"
	"encoding/binary"
	"io"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/zeebo/blake3"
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

func TestHKDFSHA256BLAKE3(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "HKDF-SHA256-BLAKE3", HKDFSHA256BLAKE3.Name())

	secret := []byte("0123456789abcdef0123456789abcdef")
	salt := []byte("salt-value")

	k1, err := HKDFSHA256BLAKE3.Derive(secret, salt, "info-a", 64)
	assert.NoError(t, err)
	assert.Equal(t, 64, len(k1))

	// Deterministic and matches explicit HKDF-SHA256 ^ BLAKE3-KDF
	hkdfPart, err := HKDFSHA256.Derive(secret, salt, "info-a", 64)
	assert.NoError(t, err)
	assert.NotEqual(t, hkdfPart, k1)

	h := blake3.NewDeriveKey(hybridKDFBLAKE3Context)
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(salt)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(salt)
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(secret)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(secret)
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len("info-a")))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte("info-a"))
	b3Part := make([]byte, 64)
	_, err = io.ReadFull(h.Digest(), b3Part)
	assert.NoError(t, err)
	want := make([]byte, 64)
	for i := range want {
		want[i] = hkdfPart[i] ^ b3Part[i]
	}
	assert.Equal(t, want, k1)

	// Domain separation across info, salt, secret, and boundary shifts
	k2, err := HKDFSHA256BLAKE3.Derive(secret, salt, "info-b", 64)
	assert.NoError(t, err)
	assert.NotEqual(t, k1, k2)

	k3, err := HKDFSHA256BLAKE3.Derive(secret, []byte("other-salt"), "info-a", 64)
	assert.NoError(t, err)
	assert.NotEqual(t, k1, k3)

	boundA, err := HKDFSHA256BLAKE3.Derive([]byte("c"), []byte("ab"), "x", 32)
	assert.NoError(t, err)
	boundB, err := HKDFSHA256BLAKE3.Derive([]byte("bc"), []byte("a"), "x", 32)
	assert.NoError(t, err)
	assert.NotEqual(t, boundA, boundB)

	// nil salt and empty salt behave identically (matching RFC 5869)
	nilSalt, err := HKDFSHA256BLAKE3.Derive(secret, nil, "label", 32)
	assert.NoError(t, err)
	emptySalt, err := HKDFSHA256BLAKE3.Derive(secret, []byte{}, "label", 32)
	assert.NoError(t, err)
	assert.Equal(t, nilSalt, emptySalt)

	// Supports short and extended lengths, and rejects invalid RFC 5869 lengths
	short, err := HKDFSHA256BLAKE3.Derive(secret, nil, "label", 16)
	assert.NoError(t, err)
	assert.Equal(t, 16, len(short))

	_, err = HKDFSHA256BLAKE3.Derive(secret, salt, "too-long", 255*32+1)
	assert.Error(t, err)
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

func TestArgon2IDScrypt(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "Argon2id-scrypt", Argon2IDScrypt.Name())

	salt := []byte("0123456789abcdef")
	k1 := Argon2IDScrypt.Derive([]byte("password"), salt, 2, 128, 4, 64)
	assert.Equal(t, 64, len(k1))

	// Deterministic
	k2 := Argon2IDScrypt.Derive([]byte("password"), salt, 2, 128, 4, 64)
	assert.Equal(t, k1, k2)

	// Distinct from Argon2id alone and sensitive to password, salt, and cost
	argonOnly := Argon2ID.Derive([]byte("password"), salt, 2, 128, 4, 64)
	assert.NotEqual(t, argonOnly, k1)
	assert.NotEqual(t, k1, Argon2IDScrypt.Derive([]byte("other"), salt, 2, 128, 4, 64))
	assert.NotEqual(t, k1, Argon2IDScrypt.Derive([]byte("password"), []byte("fedcba9876543210"), 2, 128, 4, 64))
	assert.NotEqual(t, k1, Argon2IDScrypt.Derive([]byte("password"), salt, 2, 256, 4, 64))

	// Verify scrypt N scaling stays a power of two <= memoryKiB/2
	assert.Equal(t, 2, scryptNForMemoryKiB(0))
	assert.Equal(t, 64, scryptNForMemoryKiB(128))
	assert.Equal(t, 32768, scryptNForMemoryKiB(64*1024))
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
