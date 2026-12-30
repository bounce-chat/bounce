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

	lookedUp, ok := Suite(ProtocolGeneration1)
	assert.True(t, ok)
	assert.Equal(t, suite, lookedUp)

	_, ok = Suite(999)
	assert.False(t, ok)

	sigAlgo, ok := SignatureAlgorithm(SignatureGenerationMLDSA87)
	assert.True(t, ok)
	assert.Equal(t, suite.DSA.Name(), sigAlgo.Name())

	_, ok = SignatureAlgorithm(999)
	assert.False(t, ok)

	assert.Equal(t, sigAlgo.PublicKeySize(), MaxSignaturePublicKeySize())
	assert.Equal(t, sigAlgo.SignatureSize(), MaxSignatureSize())
	assert.Equal(t, []uint32{SignatureGenerationMLDSA87}, SupportedSignatureGenerations())

	kemScheme, ok := EncapsulationScheme(EncapsulationGenerationMLKEM1024)
	assert.True(t, ok)
	assert.Equal(t, suite.KEM.Name(), kemScheme.KEM.Name())

	_, ok = EncapsulationScheme(999)
	assert.False(t, ok)

	assert.Equal(t, kemScheme.KEM.PublicKeySize(), MaxKEMPublicKeySize())
	assert.Equal(t, kemScheme.KEM.PrivateKeySize(), MaxKEMPrivateKeySize())
	assert.Equal(t, kemScheme.KEM.CiphertextSize(), MaxKEMCiphertextSize())

	// Smoke-test every primitive exposed by the current ciphersuite
	signPub, signPriv, err := suite.DSA.GenerateKey()
	assert.NoError(t, err)
	sig, err := suite.DSA.Sign(signPriv, []byte("msg"), "ctx")
	assert.NoError(t, err)
	assert.True(t, suite.DSA.Verify(signPub, []byte("msg"), sig, "ctx"))

	kemPub, kemPriv, err := suite.KEM.GenerateKey()
	assert.NoError(t, err)
	kemCT, ct, err := suite.HPKE.Seal(kemPub, []byte("secret"), []byte("aad"), "info")
	assert.NoError(t, err)
	opened, ok := suite.HPKE.Open(kemPriv, kemCT, ct, []byte("aad"), "info")
	assert.True(t, ok)
	assert.Equal(t, []byte("secret"), opened)

	digest := suite.Hash.Sum([]byte("data"))
	assert.Equal(t, suite.Hash.Size(), len(digest))

	derived, err := suite.KDF.Derive(digest, nil, "kdf-info", suite.Symmetric.KeySize())
	assert.NoError(t, err)
	symCT, err := suite.Symmetric.Seal(derived, []byte("payload"), []byte("aad"))
	assert.NoError(t, err)
	symOpened, err := suite.Symmetric.Open(derived, symCT, []byte("aad"))
	assert.NoError(t, err)
	assert.Equal(t, []byte("payload"), symOpened)

	pwKey := suite.PasswordKDF.Derive([]byte("pw"), []byte("0123456789abcdef"), 1, 64, 1, 32)
	assert.Equal(t, 32, len(pwKey))
}
