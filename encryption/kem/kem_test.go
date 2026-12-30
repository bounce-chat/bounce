package kem

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestMLKEM1024RoundTripAndValidation(t *testing.T) {
	t.Parallel()

	algo := MLKEM1024
	assert.Equal(t, "ML-KEM-1024", algo.Name())

	pub, priv, err := algo.GenerateKey()
	assert.NoError(t, err)
	assert.Equal(t, algo.PublicKeySize(), len(pub))
	assert.Equal(t, algo.PrivateKeySize(), len(priv))
	assert.True(t, algo.ValidPublicKey(pub))
	assert.True(t, algo.ValidPrivateKey(priv))
	assert.False(t, algo.ValidPublicKey(nil))
	assert.False(t, algo.ValidPublicKey(pub[:len(pub)-1]))
	assert.False(t, algo.ValidPrivateKey(nil))
	assert.False(t, algo.ValidPrivateKey(priv[:len(priv)-1]))

	shared1, ct, err := algo.Encapsulate(pub)
	assert.NoError(t, err)
	assert.Equal(t, algo.SharedKeySize(), len(shared1))
	assert.Equal(t, algo.CiphertextSize(), len(ct))

	shared2, err := algo.Decapsulate(priv, ct)
	assert.NoError(t, err)
	assert.Equal(t, shared1, shared2)

	// Different private key implicitly rejects with a distinct shared secret
	_, otherPriv, err := algo.GenerateKey()
	assert.NoError(t, err)
	otherShared, err := algo.Decapsulate(otherPriv, ct)
	assert.NoError(t, err)
	assert.NotEqual(t, shared1, otherShared)

	// Invalid key / ciphertext lengths return errors
	_, _, err = algo.Encapsulate(pub[:8])
	assert.Error(t, err)
	_, err = algo.Decapsulate(priv[:8], ct)
	assert.Error(t, err)
	_, err = algo.Decapsulate(priv, ct[:8])
	assert.Error(t, err)
}
