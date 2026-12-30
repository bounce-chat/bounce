package hashing

import (
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"io"

	"github.com/zeebo/blake3"
)

const hybridKDFBLAKE3Context = "bounce.chat 2026-12-30 hybrid-kdf-blake3"

// HKDFSHA256 implements RFC 5869 HKDF over SHA-256.
var HKDFSHA256 KDF = hkdfSHA256{}

// HKDFSHA256BLAKE3 implements a dual-PRF hybrid KDF combining RFC 5869 HKDF-SHA256
// and BLAKE3 derive-key XOF via XOR: HKDF-SHA256(secret, salt, info) ^ BLAKE3-KDF(secret, salt, info).
// Output remains pseudorandom as long as either underlying PRF holds.
var HKDFSHA256BLAKE3 KDF = hkdfSHA256BLAKE3{}

type hkdfSHA256 struct{}

func (hkdfSHA256) Name() string {
	return "HKDF-SHA256"
}

func (hkdfSHA256) Derive(secret, salt []byte, info string, length int) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, salt, info, length)
}

type hkdfSHA256BLAKE3 struct{}

func (hkdfSHA256BLAKE3) Name() string {
	return "HKDF-SHA256-BLAKE3"
}

func (hkdfSHA256BLAKE3) Derive(secret, salt []byte, info string, length int) ([]byte, error) {
	out, err := hkdf.Key(sha256.New, secret, salt, info, length)
	if err != nil {
		return nil, err
	}

	h := blake3.NewDeriveKey(hybridKDFBLAKE3Context)
	var lenBuf [8]byte

	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(salt)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(salt)

	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(secret)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(secret)

	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(info)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(info))

	b3Out := make([]byte, length)
	if _, err := io.ReadFull(h.Digest(), b3Out); err != nil {
		return nil, err
	}
	for i := range out {
		out[i] ^= b3Out[i]
	}
	return out, nil
}
