package hpke

import (
	"errors"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/encryption/hashing"
	"github.com/bounce-chat/bounce/encryption/kem"
	"github.com/bounce-chat/bounce/encryption/symmetric"
)

type failingKDF struct{ err error }

func (f failingKDF) Name() string { return "failing-kdf" }
func (f failingKDF) Derive(_, _ []byte, _ string, _ int) ([]byte, error) {
	return nil, f.err
}

type failingSymmetric struct {
	symmetric.Algorithm
	err error
}

func (f failingSymmetric) Seal(_, _, _ []byte) ([]byte, error) { return nil, f.err }
func (f failingSymmetric) Open(_, _, _ []byte) ([]byte, error) { return nil, f.err }

func TestSchemeSealAndOpen(t *testing.T) {
	t.Parallel()

	scheme := Scheme{
		KEM:       kem.MLKEM1024,
		KDF:       hashing.HKDFSHA256,
		Symmetric: symmetric.AES256GCM,
	}

	pub, priv, err := scheme.KEM.GenerateKey()
	assert.NoError(t, err)

	plaintext := []byte("wrapped group key secret")
	aad := []byte("aad-recipient-and-context")
	info := "bounce-hpke-test"

	kemCT, ct, err := scheme.Seal(pub, plaintext, aad, info)
	assert.NoError(t, err)
	assert.Equal(t, scheme.KEM.CiphertextSize(), len(kemCT))
	assert.True(t, len(ct) > len(plaintext))

	opened, ok := scheme.Open(priv, kemCT, ct, aad, info)
	assert.True(t, ok)
	assert.Equal(t, plaintext, opened)

	// Wrong private key, AAD, info, or tampered ciphertext/kemCT must fail
	_, otherPriv, err := scheme.KEM.GenerateKey()
	assert.NoError(t, err)
	_, ok = scheme.Open(otherPriv, kemCT, ct, aad, info)
	assert.False(t, ok)

	_, ok = scheme.Open(priv, kemCT, ct, []byte("wrong-aad"), info)
	assert.False(t, ok)

	_, ok = scheme.Open(priv, kemCT, ct, aad, "wrong-info")
	assert.False(t, ok)

	badCT := append([]byte(nil), ct...)
	badCT[len(badCT)-1] ^= 0xff
	_, ok = scheme.Open(priv, kemCT, badCT, aad, info)
	assert.False(t, ok)

	badKemCT := append([]byte(nil), kemCT...)
	badKemCT[0] ^= 0xff
	_, ok = scheme.Open(priv, badKemCT, ct, aad, info)
	assert.False(t, ok)

	// Malformed inputs and unconfigured scheme must fail cleanly
	_, ok = scheme.Open(priv, kemCT[:4], ct, aad, info)
	assert.False(t, ok)
	_, ok = scheme.Open(priv, kemCT, nil, aad, info)
	assert.False(t, ok)

	var empty Scheme
	_, _, err = empty.Seal(pub, plaintext, aad, info)
	assert.Error(t, err)
	_, ok = empty.Open(priv, kemCT, ct, aad, info)
	assert.False(t, ok)

	// Invalid KEM keys and downstream KDF/symmetric errors must fail cleanly
	_, _, err = scheme.Seal([]byte("bad-pub"), plaintext, aad, info)
	assert.Error(t, err)
	_, ok = scheme.Open([]byte("bad-priv"), kemCT, ct, aad, info)
	assert.False(t, ok)

	badKDF := Scheme{KEM: kem.MLKEM1024, KDF: failingKDF{err: errors.New("kdf failed")}, Symmetric: symmetric.AES256GCM}
	_, _, err = badKDF.Seal(pub, plaintext, aad, info)
	assert.Error(t, err)
	_, ok = badKDF.Open(priv, kemCT, ct, aad, info)
	assert.False(t, ok)

	badSym := Scheme{KEM: kem.MLKEM1024, KDF: hashing.HKDFSHA256, Symmetric: failingSymmetric{Algorithm: symmetric.AES256GCM, err: errors.New("sym failed")}}
	_, _, err = badSym.Seal(pub, plaintext, aad, info)
	assert.Error(t, err)
	_, ok = badSym.Open(priv, kemCT, ct, aad, info)
	assert.False(t, ok)
}
