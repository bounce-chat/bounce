package hashing

import "golang.org/x/crypto/argon2"

// Argon2ID implements RFC 9106 Argon2id password stretching.
var Argon2ID PasswordKDF = argon2ID{}

type argon2ID struct{}

func (argon2ID) Name() string {
	return "Argon2id"
}

func (argon2ID) Derive(password, salt []byte, passes, memoryKiB uint32, lanes uint8, length int) []byte {
	return argon2.IDKey(password, salt, passes, memoryKiB, lanes, uint32(length))
}
