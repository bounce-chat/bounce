package hashing

import (
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/scrypt"
)

// Argon2IDScrypt is a two-family memory-hard password KDF combining RFC 9106 Argon2id
// (BLAKE2b ARX) and RFC 7914 scrypt (Salsa20/8 + PBKDF2-HMAC-SHA256) via XOR.
var Argon2IDScrypt PasswordKDF = argon2IDScrypt{}

type argon2IDScrypt struct{}

func (argon2IDScrypt) Name() string {
	return "Argon2id-scrypt"
}

const (
	hybridScryptR    = 8
	hybridScryptP    = 1
	hybridScryptMinN = 2
	hybridScryptMaxN = 1 << 19 // 512 MiB ceiling matching maximumPasswordMemoryKiB
)

// scryptNForMemoryKiB picks the largest power-of-two N <= memoryKiB/2 (with r=8, memory = N KiB),
// keeping peak memory within the caller's memoryKiB budget while matching its work scale.
func scryptNForMemoryKiB(memoryKiB uint32) int {
	target := int(memoryKiB / 2)
	if target < hybridScryptMinN {
		return hybridScryptMinN
	}
	n := hybridScryptMinN
	for n*2 <= target && n*2 <= hybridScryptMaxN {
		n *= 2
	}
	return n
}

func (argon2IDScrypt) Derive(password, salt []byte, passes, memoryKiB uint32, lanes uint8, length int) []byte {
	out1 := argon2.IDKey(password, salt, passes, memoryKiB, lanes, uint32(length))
	defer clear(out1)

	n := scryptNForMemoryKiB(memoryKiB)
	out2, err := scrypt.Key(password, salt, n, hybridScryptR, hybridScryptP, length)
	if err != nil {
		// Unreachable with valid clamped N, r=8, p=1, length>0.
		panic("hashing: scrypt failed: " + err.Error())
	}
	defer clear(out2)

	combined := make([]byte, length)
	for i := range combined {
		combined[i] = out1[i] ^ out2[i]
	}
	return combined
}
