package oqs

import (
	"sync"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestHQC5RoundTripAndConcurrency(t *testing.T) {
	t.Parallel()

	assert.NotEqual(t, "", Fingerprint())
	assert.NotEqual(t, "", Version())

	pk, sk, err := HQC5KeyGen()
	assert.NoError(t, err)
	assert.Equal(t, HQC5PublicKeySize, len(pk))
	assert.Equal(t, HQC5SecretKeySize, len(sk))

	skSnap := append([]byte(nil), sk...)
	ss1, ct, err := HQC5Encapsulate(pk)
	assert.NoError(t, err)
	assert.Equal(t, HQC5SharedSecretSize, len(ss1))
	assert.Equal(t, HQC5CiphertextSize, len(ct))

	ss2, err := HQC5Decapsulate(sk, ct)
	assert.NoError(t, err)
	assert.Equal(t, ss1, ss2)
	assert.Equal(t, skSnap, sk, "HQC5Decapsulate must not mutate caller secret key")

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, c, err := HQC5Encapsulate(pk)
			assert.NoError(t, err)
			b, err := HQC5Decapsulate(sk, c)
			assert.NoError(t, err)
			assert.Equal(t, a, b)
		}()
	}
	wg.Wait()
}

func TestMAYO5RoundTripAndConcurrency(t *testing.T) {
	t.Parallel()

	pk, sk, err := MAYO5KeyGen()
	assert.NoError(t, err)
	assert.Equal(t, MAYO5PublicKeySize, len(pk))
	assert.Equal(t, MAYO5SecretKeySize, len(sk))

	skSnap := append([]byte(nil), sk...)
	msg := []byte("bounce liboqs mayo-5 wrapper test")
	sig, err := MAYO5Sign(sk, msg)
	assert.NoError(t, err)
	assert.Equal(t, MAYO5SignatureSize, len(sig))
	assert.Equal(t, skSnap, sk, "MAYO5Sign must not mutate caller secret key")
	assert.True(t, MAYO5Verify(pk, msg, sig))
	assert.False(t, MAYO5Verify(pk, []byte("other"), sig))

	bad := append([]byte(nil), sig...)
	bad[0] ^= 0xff
	assert.False(t, MAYO5Verify(pk, msg, bad))

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := MAYO5Sign(sk, msg)
			assert.NoError(t, err)
			assert.True(t, MAYO5Verify(pk, msg, s))
		}()
	}
	wg.Wait()
}
