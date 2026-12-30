package encryption

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestSuiteAndSignatureGenerationRegistry(t *testing.T) {
	t.Parallel()

	suite := CurrentSuite()
	assert.NotZero(t, suite)
	assert.Equal(t, CurrentProtocolGeneration, suite.Generation)
	assert.Equal(t, CurrentSignatureGeneration, suite.DefaultSignatureGeneration)
	assert.Equal(t, CurrentEncapsulationGeneration, suite.DefaultEncapsulationGeneration)

	gen1, ok := Suite(ProtocolGeneration1)
	assert.True(t, ok)
	assert.Equal(t, ProtocolGeneration1, gen1.Generation)

	gen2, ok := Suite(ProtocolGeneration2)
	assert.True(t, ok)
	assert.Equal(t, suite, gen2)

	_, ok = Suite(999)
	assert.False(t, ok)

	sigAlgo1, ok := SignatureAlgorithm(SignatureGenerationMLDSA87)
	assert.True(t, ok)
	assert.Equal(t, gen1.DSA.Name(), sigAlgo1.Name())

	sigAlgo2, ok := SignatureAlgorithm(SignatureGenerationMLDSA87MAYO5)
	assert.True(t, ok)
	assert.Equal(t, gen2.DSA.Name(), sigAlgo2.Name())

	_, ok = SignatureAlgorithm(999)
	assert.False(t, ok)

	assert.Equal(t, max(sigAlgo1.PublicKeySize(), sigAlgo2.PublicKeySize()), MaxSignaturePublicKeySize())
	assert.Equal(t, max(sigAlgo1.SignatureSize(), sigAlgo2.SignatureSize()), MaxSignatureSize())
	assert.Equal(t, []uint32{SignatureGenerationMLDSA87, SignatureGenerationMLDSA87MAYO5}, SupportedSignatureGenerations())

	kemScheme1, ok := EncapsulationScheme(EncapsulationGenerationMLKEM1024)
	assert.True(t, ok)
	assert.Equal(t, gen1.KEM.Name(), kemScheme1.KEM.Name())

	kemScheme2, ok := EncapsulationScheme(EncapsulationGenerationMLKEM1024HQC5)
	assert.True(t, ok)
	assert.Equal(t, gen2.KEM.Name(), kemScheme2.KEM.Name())

	_, ok = EncapsulationScheme(999)
	assert.False(t, ok)

	assert.Equal(t, max(kemScheme1.KEM.PublicKeySize(), kemScheme2.KEM.PublicKeySize()), MaxKEMPublicKeySize())
	assert.Equal(t, max(kemScheme1.KEM.PrivateKeySize(), kemScheme2.KEM.PrivateKeySize()), MaxKEMPrivateKeySize())
	assert.Equal(t, max(kemScheme1.KEM.CiphertextSize(), kemScheme2.KEM.CiphertextSize()), MaxKEMCiphertextSize())

	// Smoke-test every primitive exposed by both registered ciphersuites
	for _, s := range []*CipherSuite{gen1, gen2} {
		signPub, signPriv, err := s.DSA.GenerateKey()
		assert.NoError(t, err)
		sig, err := s.DSA.Sign(signPriv, []byte("msg"), "ctx")
		assert.NoError(t, err)
		assert.True(t, s.DSA.Verify(signPub, []byte("msg"), sig, "ctx"))

		kemPub, kemPriv, err := s.KEM.GenerateKey()
		assert.NoError(t, err)
		kemCT, ct, err := s.HPKE.Seal(kemPub, []byte("secret"), []byte("aad"), "info")
		assert.NoError(t, err)
		opened, ok := s.HPKE.Open(kemPriv, kemCT, ct, []byte("aad"), "info")
		assert.True(t, ok)
		assert.Equal(t, []byte("secret"), opened)

		digest := s.Hash.Sum([]byte("data"))
		assert.Equal(t, s.Hash.Size(), len(digest))

		derived, err := s.KDF.Derive(digest, nil, "kdf-info", s.Symmetric.KeySize())
		assert.NoError(t, err)
		symCT, err := s.Symmetric.Seal(derived, []byte("payload"), []byte("aad"))
		assert.NoError(t, err)
		symOpened, err := s.Symmetric.Open(derived, symCT, []byte("aad"))
		assert.NoError(t, err)
		assert.Equal(t, []byte("payload"), symOpened)

		pwKey := s.PasswordKDF.Derive([]byte("pw"), []byte("0123456789abcdef"), 1, 64, 1, 32)
		assert.Equal(t, 32, len(pwKey))
	}
}
