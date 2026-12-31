// Package sqlcipher registers Bounce's two-family hybrid cryptographic provider with SQLCipher:
//   - Page cipher (64-byte key, 16-byte IV): inner ChaCha20 (ARX) cascaded with outer AES-256-CBC (SPN)
//   - Page MAC (64-byte key, 64-byte tag): HMAC-SHA256 (Merkle-Damgard) || BLAKE3-Keyed (ARX Merkle tree)
//   - Key derivation: PBKDF2-HMAC-SHA256 XOR PBKDF2-HMAC-BLAKE3
//   - Randomness: crypto/rand
package sqlcipher

/*
extern int bounce_sqlcipher_register_hybrid_provider(void);
*/
import "C"

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"hash"
	"sync"
	"unsafe"

	_ "github.com/mattn/go-sqlite3"
	"github.com/zeebo/blake3"
	"golang.org/x/crypto/chacha20"
)

const (
	// ProviderName is the PRAGMA cipher_provider value reported by Bounce's hybrid SQLCipher provider.
	ProviderName = "bounce-hybrid"
	// CipherName is the PRAGMA cipher value reported by Bounce's hybrid SQLCipher provider.
	CipherName = "chacha20-aes-256-cbc"
	// KeySize is the raw database key size in bytes (32 B ChaCha20 + 32 B AES-256-CBC).
	KeySize = 64

	sqlcipherDecrypt = 0
	sqlcipherEncrypt = 1
	sqliteOK         = 0
	sqliteError      = 1
)

var registerOnce sync.Once

// Register installs Bounce's hybrid SQLCipher provider as SQLCipher's default provider.
// It is called automatically in init and is safe to call repeatedly.
func Register() {
	registerOnce.Do(func() {
		if rc := C.bounce_sqlcipher_register_hybrid_provider(); rc != sqliteOK {
			panic(fmt.Sprintf("sqlcipher: failed to register hybrid provider: rc=%d", int(rc)))
		}
	})
}

func init() {
	Register()
}

//export bounceSQLCipherRandom
func bounceSQLCipherRandom(buffer unsafe.Pointer, length C.int) C.int {
	if length < 0 {
		return sqliteError
	}
	if length == 0 {
		return sqliteOK
	}
	dst := unsafe.Slice((*byte)(buffer), int(length))
	if _, err := rand.Read(dst); err != nil {
		return sqliteError
	}
	return sqliteOK
}

//export bounceSQLCipherHMAC
func bounceSQLCipherHMAC(_ C.int, hmacKey *C.uchar, keySz C.int, in *C.uchar, inSz C.int, in2 *C.uchar, in2Sz C.int, out *C.uchar) C.int {
	if keySz != KeySize || inSz < 0 || in2Sz < 0 || hmacKey == nil || out == nil {
		return sqliteError
	}
	key := unsafe.Slice((*byte)(unsafe.Pointer(hmacKey)), int(keySz))
	dst := unsafe.Slice((*byte)(unsafe.Pointer(out)), 64)

	var data1, data2 []byte
	if in != nil && inSz > 0 {
		data1 = unsafe.Slice((*byte)(unsafe.Pointer(in)), int(inSz))
	}
	if in2 != nil && in2Sz > 0 {
		data2 = unsafe.Slice((*byte)(unsafe.Pointer(in2)), int(in2Sz))
	}

	// First 32 bytes: HMAC-SHA256 under hmacKey[0:32] (Merkle-Damgard family)
	mac1 := hmac.New(sha256.New, key[:32])
	mac1.Write(data1)
	mac1.Write(data2)
	mac1.Sum(dst[:0])

	// Second 32 bytes: BLAKE3-Keyed under hmacKey[32:64] (ARX Merkle tree family)
	mac2, err := blake3.NewKeyed(key[32:64])
	if err != nil {
		return sqliteError
	}
	mac2.Write(data1)
	mac2.Write(data2)
	mac2.Sum(dst[32:32])

	return sqliteOK
}

func newBLAKE3Hash() hash.Hash {
	return blake3.New()
}

//export bounceSQLCipherKDF
func bounceSQLCipherKDF(_ C.int, pass *C.uchar, passSz C.int, salt *C.uchar, saltSz C.int, workfactor C.int, keySz C.int, keyOut *C.uchar) C.int {
	if passSz < 0 || saltSz < 0 || workfactor <= 0 || keySz <= 0 || keyOut == nil {
		return sqliteError
	}
	var passBytes, saltBytes []byte
	if pass != nil && passSz > 0 {
		passBytes = unsafe.Slice((*byte)(unsafe.Pointer(pass)), int(passSz))
	}
	if salt != nil && saltSz > 0 {
		saltBytes = unsafe.Slice((*byte)(unsafe.Pointer(salt)), int(saltSz))
	}

	k1, err := pbkdf2.Key(sha256.New, string(passBytes), saltBytes, int(workfactor), int(keySz))
	if err != nil {
		return sqliteError
	}
	defer clear(k1)

	k2, err := pbkdf2.Key(newBLAKE3Hash, string(passBytes), saltBytes, int(workfactor), int(keySz))
	if err != nil {
		return sqliteError
	}
	defer clear(k2)

	dst := unsafe.Slice((*byte)(unsafe.Pointer(keyOut)), int(keySz))
	for i := range dst {
		dst[i] = k1[i] ^ k2[i]
	}
	return sqliteOK
}

//export bounceSQLCipherCipher
func bounceSQLCipherCipher(mode C.int, keyPtr *C.uchar, keySz C.int, ivPtr *C.uchar, inPtr *C.uchar, inSz C.int, outPtr *C.uchar) C.int {
	if keySz != KeySize || inSz < 0 || inSz%aes.BlockSize != 0 || keyPtr == nil || ivPtr == nil || inPtr == nil || outPtr == nil {
		return sqliteError
	}
	if inSz == 0 {
		return sqliteOK
	}

	key := unsafe.Slice((*byte)(unsafe.Pointer(keyPtr)), int(keySz))
	iv := unsafe.Slice((*byte)(unsafe.Pointer(ivPtr)), aes.BlockSize)
	in := unsafe.Slice((*byte)(unsafe.Pointer(inPtr)), int(inSz))
	out := unsafe.Slice((*byte)(unsafe.Pointer(outPtr)), int(inSz))

	block, err := aes.NewCipher(key[32:64])
	if err != nil {
		return sqliteError
	}
	stream, err := chacha20.NewUnauthenticatedCipher(key[:32], iv[:chacha20.NonceSize])
	if err != nil {
		return sqliteError
	}

	switch mode {
	case sqlcipherEncrypt:
		// Inner ChaCha20 (ARX), then outer AES-256-CBC (SPN)
		stream.XORKeyStream(out, in)
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, out)
	case sqlcipherDecrypt:
		// Outer AES-256-CBC (SPN), then inner ChaCha20 (ARX)
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, in)
		stream.XORKeyStream(out, out)
	default:
		return sqliteError
	}
	return sqliteOK
}
