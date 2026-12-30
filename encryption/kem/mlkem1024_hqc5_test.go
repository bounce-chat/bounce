package kem

import (
	"sync"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestMLKEM1024HQC5RoundTripAndValidation(t *testing.T) {
	t.Parallel()

	algo := MLKEM1024HQC5
	assert.Equal(t, "ML-KEM-1024-HQC-5", algo.Name())
	assert.Equal(t, 1568+7237, algo.PublicKeySize())
	assert.Equal(t, 64+32+7237, algo.PrivateKeySize())
	assert.Equal(t, 1568+14421, algo.CiphertextSize())
	assert.Equal(t, 32, algo.SharedKeySize())

	pub, priv, err := algo.GenerateKey()
	assert.NoError(t, err)
	assert.Equal(t, algo.PublicKeySize(), len(pub))
	assert.Equal(t, algo.PrivateKeySize(), len(priv))
	assert.True(t, algo.ValidPublicKey(pub))
	assert.True(t, algo.ValidPrivateKey(priv))

	privSnapshot := append([]byte(nil), priv...)

	shared1, ct, err := algo.Encapsulate(pub)
	assert.NoError(t, err)
	assert.Equal(t, algo.SharedKeySize(), len(shared1))
	assert.Equal(t, algo.CiphertextSize(), len(ct))

	shared2, err := algo.Decapsulate(priv, ct)
	assert.NoError(t, err)
	assert.Equal(t, shared1, shared2)
	assert.Equal(t, privSnapshot, priv, "Decapsulate must not mutate caller's private key slice")

	// Tampering with ML-KEM half or HQC half yields a different combined secret (implicit rejection)
	badMLKEMCT := append([]byte(nil), ct...)
	badMLKEMCT[0] ^= 0xff
	badShared1, err := algo.Decapsulate(priv, badMLKEMCT)
	assert.NoError(t, err)
	assert.NotEqual(t, shared1, badShared1)

	badHQCCT := append([]byte(nil), ct...)
	badHQCCT[len(badHQCCT)-1] ^= 0xff
	badShared2, err := algo.Decapsulate(priv, badHQCCT)
	assert.NoError(t, err)
	assert.NotEqual(t, shared1, badShared2)

	// Invalid lengths must fail
	assert.False(t, algo.ValidPublicKey(pub[:16]))
	assert.False(t, algo.ValidPrivateKey(priv[:16]))
	_, _, err = algo.Encapsulate(pub[:16])
	assert.Error(t, err)
	_, err = algo.Decapsulate(priv[:16], ct)
	assert.Error(t, err)
	_, err = algo.Decapsulate(priv, ct[:16])
	assert.Error(t, err)

	// Concurrent safety under -race
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ssA, c, err := algo.Encapsulate(pub)
			assert.NoError(t, err)
			ssB, err := algo.Decapsulate(priv, c)
			assert.NoError(t, err)
			assert.Equal(t, ssA, ssB)
		}()
	}
	wg.Wait()
}
