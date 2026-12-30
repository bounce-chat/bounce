package hashing

import (
	"crypto/sha256"

	"github.com/zeebo/blake3"
)

// SHA256BLAKE3 combines SHA-256 and BLAKE3-256 via concatenation (H1(x) || H2(x)), yielding a 64-byte digest.
// Concatenation preserves collision resistance as long as at least one underlying hash remains collision-resistant.
var SHA256BLAKE3 Algorithm = concatHash{
	name: "SHA-256-BLAKE3-256",
	h1:   func() Hasher { return sha256.New() },
	h2:   func() Hasher { return blake3.New() },
	sum: func(data []byte) []byte {
		s1 := sha256.Sum256(data)
		s2 := blake3.Sum256(data)
		out := make([]byte, 64)
		copy(out[:32], s1[:])
		copy(out[32:], s2[:])
		return out
	},
	size: 64,
}

type concatHash struct {
	name string
	h1   func() Hasher
	h2   func() Hasher
	sum  func([]byte) []byte
	size int
}

func (c concatHash) Name() string {
	return c.name
}

func (c concatHash) Size() int {
	return c.size
}

func (c concatHash) New() Hasher {
	return &multiHasher{
		h1: c.h1(),
		h2: c.h2(),
	}
}

func (c concatHash) Sum(data []byte) []byte {
	return c.sum(data)
}

type multiHasher struct {
	h1 Hasher
	h2 Hasher
}

func (m *multiHasher) Write(p []byte) (int, error) {
	n, err := m.h1.Write(p)
	if err != nil {
		return n, err
	}
	return m.h2.Write(p)
}

func (m *multiHasher) Sum(b []byte) []byte {
	out := m.h1.Sum(b)
	return m.h2.Sum(out)
}

func (m *multiHasher) Reset() {
	m.h1.Reset()
	m.h2.Reset()
}

func (m *multiHasher) Size() int {
	return m.h1.Size() + m.h2.Size()
}

func (m *multiHasher) BlockSize() int {
	return max(m.h1.BlockSize(), m.h2.BlockSize())
}
