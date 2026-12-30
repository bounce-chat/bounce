package dsa

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestMLDSA87RoundTripAndValidation(t *testing.T) {
	t.Parallel()

	algo := MLDSA87
	assert.Equal(t, "ML-DSA-87", algo.Name())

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

	msg := []byte("hello bounce")
	ctx := "bounce-dsa-test"
	sig, err := algo.Sign(priv, msg, ctx)
	assert.NoError(t, err)
	assert.Equal(t, algo.SignatureSize(), len(sig))
	assert.True(t, algo.Verify(pub, msg, sig, ctx))

	// Wrong message, context, signature, or key must fail verification
	assert.False(t, algo.Verify(pub, []byte("other"), sig, ctx))
	assert.False(t, algo.Verify(pub, msg, sig, "other-context"))
	assert.False(t, algo.Verify(pub, msg, sig[:len(sig)-1], ctx))

	tampered := append([]byte(nil), sig...)
	tampered[0] ^= 0xff
	assert.False(t, algo.Verify(pub, msg, tampered, ctx))

	otherPub, _, err := algo.GenerateKey()
	assert.NoError(t, err)
	assert.False(t, algo.Verify(otherPub, msg, sig, ctx))

	_, err = algo.Sign(priv[:4], msg, ctx)
	assert.Error(t, err)
}
