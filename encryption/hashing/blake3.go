package hashing

import "github.com/zeebo/blake3"

// BLAKE3 implements 256-bit BLAKE3 hashing and BLAKE3 key-derivation mode.
var BLAKE3 = blake3Hash{}

var _ Algorithm = BLAKE3

type blake3Hash struct{}

func (blake3Hash) Name() string {
	return "BLAKE3-256"
}

func (blake3Hash) Size() int {
	return 32
}

func (blake3Hash) New() Hasher {
	return blake3.New()
}

func (blake3Hash) Sum(data []byte) []byte {
	sum := blake3.Sum256(data)
	return sum[:]
}

// Sum256 returns the 32-byte BLAKE3 digest as a fixed-size array.
func (blake3Hash) Sum256(data []byte) [32]byte {
	return blake3.Sum256(data)
}

// DeriveKey fills out using BLAKE3's built-in derive-key mode under context.
func (blake3Hash) DeriveKey(context string, material []byte, out []byte) {
	blake3.DeriveKey(context, material, out)
}
