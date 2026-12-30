package hashing

import "hash"

// Hasher aliases stdlib hash.Hash so callers can stream bytes into a digest without extra imports.
type Hasher = hash.Hash

// Algorithm is a general-purpose cryptographic hash function.
type Algorithm interface {
	Name() string
	Size() int
	New() Hasher
	Sum(data []byte) []byte
}

// KDF derives fixed-length keys from high-entropy input key material, an optional salt, and a domain info string.
type KDF interface {
	Name() string
	Derive(secret, salt []byte, info string, length int) ([]byte, error)
}

// PasswordKDF stretches a low-entropy user password into a key using caller-specified cost parameters.
type PasswordKDF interface {
	Name() string
	Derive(password, salt []byte, passes, memoryKiB uint32, lanes uint8, length int) []byte
}
