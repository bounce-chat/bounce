package hashing

import (
	"crypto/hkdf"
	"crypto/sha256"
)

// HKDFSHA256 implements RFC 5869 HKDF over SHA-256.
var HKDFSHA256 KDF = hkdfSHA256{}

type hkdfSHA256 struct{}

func (hkdfSHA256) Name() string {
	return "HKDF-SHA256"
}

func (hkdfSHA256) Derive(secret, salt []byte, info string, length int) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, salt, info, length)
}
