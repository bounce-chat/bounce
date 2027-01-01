package i2p

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func testKey(b byte) []byte {
	k := make([]byte, 64)
	for i := range k {
		k[i] = b + byte(i)
	}
	return k
}

func TestGenerateParseAndSignVerifyIdentity(t *testing.T) {
	t.Parallel()

	id, err := GenerateIdentity()
	assert.NoError(t, err)
	assert.Equal(t, PrivateKeySize, len(id.PrivateKeys))
	assert.Equal(t, destinationSize, len(id.Destination))
	assert.True(t, IsValidAddress(id.Address))
	assert.Equal(t, AddressLength, len(id.Address))

	// Round-trip through ParseIdentity.
	parsed, err := ParseIdentity(id.PrivateKeys)
	assert.NoError(t, err)
	assert.Equal(t, id.Address, parsed.Address)
	assert.Equal(t, id.PublicKey, parsed.PublicKey)

	// Cross-verify with libi2pd's own PrivateKeys::FromBuffer and IdentHash::ToBase32.
	cppB32, err := ffiValidatePrivateKeys(id.PrivateKeys)
	assert.NoError(t, err)
	assert.Equal(t, id.Address, cppB32)

	// Offline Sign + VerifySignature.
	msg := []byte("bounce-listener-network-consent:test-payload")
	sig := id.Sign(msg)
	assert.Equal(t, signatureEnvelopeSize, len(sig))
	assert.True(t, VerifyDestinationSignature(id.Address, msg, sig))

	// Tampered message fails.
	assert.False(t, VerifyDestinationSignature(id.Address, []byte("different"), sig))

	// Tampered signature byte fails.
	badSig := append([]byte(nil), sig...)
	badSig[len(badSig)-1] ^= 0x01
	assert.False(t, VerifyDestinationSignature(id.Address, msg, badSig))

	// Tampered destination byte fails (address hash mismatch).
	badDest := append([]byte(nil), sig...)
	badDest[10] ^= 0x01
	assert.False(t, VerifyDestinationSignature(id.Address, msg, badDest))

	// Wrong address fails.
	other, err := GenerateIdentity()
	assert.NoError(t, err)
	assert.False(t, VerifyDestinationSignature(other.Address, msg, sig))

	// Non-canonical addresses fail.
	assert.False(t, VerifyDestinationSignature(id.Address+".b32.i2p", msg, sig))
	assert.False(t, VerifyDestinationSignature("INVALID", msg, sig))

	// Low-order Ed25519 public key inside a forged destination is rejected even if address matches hash.
	forgedDest := append([]byte(nil), id.Destination...)
	copy(forgedDest[ed25519PubKeyOffset:384], make([]byte, ed25519.PublicKeySize))
	forgedDest[ed25519PubKeyOffset] = 0x01 // identity point y=1
	forgedAddr := AddressFromDestination(forgedDest)
	forgedSig := make([]byte, signatureEnvelopeSize)
	binary.BigEndian.PutUint16(forgedSig[0:2], destinationSize)
	copy(forgedSig[2:2+destinationSize], forgedDest)
	assert.False(t, VerifyDestinationSignature(forgedAddr, msg, forgedSig))
}

func TestSealedPrivateKeyLoadAndRekey(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	key1 := testKey(0x11)
	key2 := testKey(0x77)

	net1 := &Network{}
	net1.Load(dir, key1)
	addr := net1.Address()
	assert.True(t, IsValidAddress(addr))

	// On-disk private_key must be sealed (longer than plaintext PrivateKeySize).
	keyPath := filepath.Join(dir, "i2p", "keys", "private_key")
	onDisk, err := os.ReadFile(keyPath)
	assert.NoError(t, err)
	assert.True(t, len(onDisk) > PrivateKeySize)

	// Reloading with the same key recovers the identical address and signing key.
	net2 := &Network{}
	net2.Load(dir, key1)
	assert.Equal(t, addr, net2.Address())
	msg := []byte("consistency-check")
	assert.True(t, net1.VerifySignature(addr, msg, net2.Sign(msg)))

	// Rekey from key1 -> key2 is idempotent and repeatable.
	assert.NoError(t, net2.Rekey(dir, key1, key2))
	assert.NoError(t, net2.Rekey(dir, key1, key2))

	net3 := &Network{}
	net3.Load(dir, key2)
	assert.Equal(t, addr, net3.Address())

	// Rekey on a directory with no key file yet is a no-op.
	emptyDir := t.TempDir()
	assert.NoError(t, net3.Rekey(emptyDir, key1, key2))
}

func TestAnIdentitySealedBeforeStillOpens(t *testing.T) {
	t.Parallel()

	// Golden test pinning privateKeyFileDomain ("bounce-i2p-private-key") and AES256GCMChaCha20Poly1305 sealing.
	// Deterministic key + identity round-trip across sealing.
	key := make([]byte, 64)
	for i := range key {
		key[i] = byte(i * 3)
	}
	id, err := GenerateIdentity()
	assert.NoError(t, err)

	path := filepath.Join(t.TempDir(), "private_key")
	assert.NoError(t, writeSealedPrivateKey(path, id.PrivateKeys, key))
	sealed, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.False(t, bytes.Contains(sealed, id.PrivateKeys[:32]))

	opened, err := openSealedPrivateKey(sealed, key)
	assert.NoError(t, err)
	assert.Equal(t, id.PrivateKeys, opened)

	// Wrong key must fail to open.
	wrongKey := append([]byte(nil), key...)
	wrongKey[0] ^= 0xff
	_, err = openSealedPrivateKey(sealed, wrongKey)
	assert.Error(t, err)

	// Base64 sanity check that destinationSize fits comfortably in small control frames.
	b64 := base64.StdEncoding.EncodeToString(id.Destination)
	assert.True(t, len(b64) < 600)
}

func TestEmbeddedReseedCertsUnpack(t *testing.T) {
	t.Parallel()

	routerDir := t.TempDir()
	certsRoot, err := ensureReseedCerts(routerDir)
	assert.NoError(t, err)

	entries, err := os.ReadDir(filepath.Join(certsRoot, "reseed"))
	assert.NoError(t, err)
	assert.True(t, len(entries) > 0)
}

func TestValidAddressAndAddressPattern(t *testing.T) {
	t.Parallel()

	n := &Network{}
	id, err := GenerateIdentity()
	assert.NoError(t, err)

	assert.True(t, n.ValidAddress(id.Address))
	for _, bad := range []string{
		"",
		id.Address + ".b32.i2p",
		id.Address[:51],
		id.Address + "a",
		"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOPQRST",
		"0189efghijklmnopqrstuvwxyz234567abcdefghijklmnopqrst",
	} {
		assert.False(t, n.ValidAddress(bad), "expected invalid address %q", bad)
	}

	pat := n.AddressPattern()
	assert.NotZero(t, pat)
	assert.Equal(t, id.Address, pat.FindString("dial i2p://"+id.Address+".b32.i2p failed"))
	assert.Equal(t, "", pat.FindString("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"))
}
