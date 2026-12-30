package dsa

import (
	"strings"
	"sync"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestMLDSA87MAYO5RoundTripAndValidation(t *testing.T) {
	t.Parallel()

	algo := MLDSA87MAYO5
	assert.Equal(t, "ML-DSA-87-MAYO-5", algo.Name())
	assert.Equal(t, 2592+5554, algo.PublicKeySize())
	assert.Equal(t, 32+40, algo.PrivateKeySize())
	assert.Equal(t, 4627+964, algo.SignatureSize())

	pub, priv, err := algo.GenerateKey()
	assert.NoError(t, err)
	assert.Equal(t, algo.PublicKeySize(), len(pub))
	assert.Equal(t, algo.PrivateKeySize(), len(priv))
	assert.True(t, algo.ValidPublicKey(pub))
	assert.True(t, algo.ValidPrivateKey(priv))

	privSnapshot := append([]byte(nil), priv...)
	msg := []byte("bounce composite post-quantum signature test")
	ctx := "bounce-frame-signature"

	sig, err := algo.Sign(priv, msg, ctx)
	assert.NoError(t, err)
	assert.Equal(t, algo.SignatureSize(), len(sig))
	assert.Equal(t, privSnapshot, priv, "Sign must not mutate caller's private key slice")
	assert.True(t, algo.Verify(pub, msg, sig, ctx))

	// Wrong message or context must fail
	assert.False(t, algo.Verify(pub, []byte("other message"), sig, ctx))
	assert.False(t, algo.Verify(pub, msg, sig, "other-context"))

	// Tampering with ML-DSA half or MAYO half must fail (strict AND combiner)
	badFirst := append([]byte(nil), sig...)
	badFirst[0] ^= 0xff
	assert.False(t, algo.Verify(pub, msg, badFirst, ctx))

	badSecond := append([]byte(nil), sig...)
	badSecond[len(badSecond)-1] ^= 0xff
	assert.False(t, algo.Verify(pub, msg, badSecond, ctx))

	// Invalid lengths & overlong context (>255 bytes) must fail
	assert.False(t, algo.ValidPublicKey(pub[:16]))
	assert.False(t, algo.ValidPrivateKey(priv[:16]))
	assert.False(t, algo.Verify(pub, msg, sig[:16], ctx))
	_, err = algo.Sign(priv[:16], msg, ctx)
	assert.Error(t, err)
	_, err = algo.Sign(priv, msg, strings.Repeat("a", 256))
	assert.Error(t, err)
	assert.False(t, algo.Verify(pub, msg, sig, strings.Repeat("a", 256)))

	// Concurrent Sign + Verify under -race
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := algo.Sign(priv, msg, ctx)
			assert.NoError(t, err)
			assert.True(t, algo.Verify(pub, msg, s, ctx))
		}()
	}
	wg.Wait()
}
