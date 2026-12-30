package oqs

// Static cgo bindings for liboqs (minimal build: HQC-5 and MAYO-5 only).
//
// Run `cd encryption/oqs && make lib` to build lib/<goos>_<goarch>/liboqs.a for
// the host, `make lib GOOS=windows GOARCH=amd64` for Windows, or `make android`
// for Android ABIs.
//
// The `!android` and `!ios` exclusions are load-bearing: Go sets the `linux`
// build tag for GOOS=android and `darwin` for GOOS=ios.

/*
#cgo linux,amd64,!android  CFLAGS:  -I${SRCDIR}/lib/linux_amd64/include
#cgo linux,arm64,!android  CFLAGS:  -I${SRCDIR}/lib/linux_arm64/include
#cgo darwin,amd64,!ios     CFLAGS:  -I${SRCDIR}/lib/darwin_amd64/include
#cgo darwin,arm64,!ios     CFLAGS:  -I${SRCDIR}/lib/darwin_arm64/include
#cgo windows,amd64         CFLAGS:  -I${SRCDIR}/lib/windows_amd64/include
#cgo windows,arm64         CFLAGS:  -I${SRCDIR}/lib/windows_arm64/include
#cgo openbsd,amd64         CFLAGS:  -I${SRCDIR}/lib/openbsd_amd64/include
#cgo freebsd,amd64         CFLAGS:  -I${SRCDIR}/lib/freebsd_amd64/include
#cgo android,arm64         CFLAGS:  -I${SRCDIR}/lib/android_arm64/include
#cgo android,arm           CFLAGS:  -I${SRCDIR}/lib/android_arm/include
#cgo android,amd64         CFLAGS:  -I${SRCDIR}/lib/android_amd64/include
#cgo android,386           CFLAGS:  -I${SRCDIR}/lib/android_386/include
#cgo ios,arm64             CFLAGS:  -I${SRCDIR}/lib/ios_arm64/include

#cgo linux,amd64,!android  LDFLAGS: -L${SRCDIR}/lib/linux_amd64
#cgo linux,arm64,!android  LDFLAGS: -L${SRCDIR}/lib/linux_arm64
#cgo darwin,amd64,!ios     LDFLAGS: -L${SRCDIR}/lib/darwin_amd64
#cgo darwin,arm64,!ios     LDFLAGS: -L${SRCDIR}/lib/darwin_arm64
#cgo windows,amd64         LDFLAGS: -L${SRCDIR}/lib/windows_amd64
#cgo windows,arm64         LDFLAGS: -L${SRCDIR}/lib/windows_arm64
#cgo openbsd,amd64         LDFLAGS: -L${SRCDIR}/lib/openbsd_amd64
#cgo freebsd,amd64         LDFLAGS: -L${SRCDIR}/lib/freebsd_amd64
#cgo android,arm64         LDFLAGS: -L${SRCDIR}/lib/android_arm64
#cgo android,arm           LDFLAGS: -L${SRCDIR}/lib/android_arm
#cgo android,amd64         LDFLAGS: -L${SRCDIR}/lib/android_amd64
#cgo android,386           LDFLAGS: -L${SRCDIR}/lib/android_386
#cgo ios,arm64             LDFLAGS: -L${SRCDIR}/lib/ios_arm64

#cgo linux,!android LDFLAGS: -loqs -lm
#cgo android        LDFLAGS: -loqs -lm
#cgo openbsd        LDFLAGS: -loqs -lm
#cgo freebsd        LDFLAGS: -loqs -lm
#cgo darwin         LDFLAGS: -loqs
#cgo ios            LDFLAGS: -loqs
#cgo windows        LDFLAGS: -loqs -lbcrypt -ladvapi32

#include <oqs/oqs.h>
#include "oqs_stack.h"
*/
import "C"

import (
	"errors"
	"sync"
	"unsafe"
)

const (
	HQC5PublicKeySize    = C.OQS_KEM_hqc_5_length_public_key
	HQC5SecretKeySize    = C.OQS_KEM_hqc_5_length_secret_key
	HQC5CiphertextSize   = C.OQS_KEM_hqc_5_length_ciphertext
	HQC5SharedSecretSize = C.OQS_KEM_hqc_5_length_shared_secret

	MAYO5PublicKeySize = C.OQS_SIG_mayo_5_length_public_key
	MAYO5SecretKeySize = C.OQS_SIG_mayo_5_length_secret_key
	MAYO5SignatureSize = C.OQS_SIG_mayo_5_length_signature
)

var (
	errHQC5KeyGen     = errors.New("oqs: HQC-5 key generation failed")
	errHQC5Encap      = errors.New("oqs: HQC-5 encapsulation failed")
	errHQC5Decap      = errors.New("oqs: HQC-5 decapsulation failed")
	errHQC5KeyLen     = errors.New("oqs: invalid HQC-5 key length")
	errHQC5CTLen      = errors.New("oqs: invalid HQC-5 ciphertext length")
	errMAYO5KeyGen    = errors.New("oqs: MAYO-5 key generation failed")
	errMAYO5Sign      = errors.New("oqs: MAYO-5 signing failed")
	errMAYO5KeyLen    = errors.New("oqs: invalid MAYO-5 key length")
	errMAYO5SigLength = errors.New("oqs: unexpected MAYO-5 signature length")
)

var initOnce sync.Once
var zeroByte C.uint8_t

func ensureInit() {
	initOnce.Do(func() {
		C.OQS_init()
	})
}

func bytePtr(b []byte) *C.uint8_t {
	if len(b) == 0 {
		return &zeroByte
	}
	return (*C.uint8_t)(unsafe.Pointer(&b[0]))
}

// Fingerprint returns the hash of the liboqs sources recorded by `make stamp`.
// Referencing the constant keeps it in the package object so Go relinks when liboqs.a is rebuilt.
func Fingerprint() string {
	return liboqsFingerprint
}

// Version returns the linked liboqs library version string.
func Version() string {
	ensureInit()
	return C.GoString(C.OQS_version())
}

// HQC5KeyGen generates an HQC-5 (v5.1) public key (7,237 B) and secret seed (32 B).
func HQC5KeyGen() (publicKey, secretKey []byte, err error) {
	ensureInit()
	publicKey = make([]byte, HQC5PublicKeySize)
	secretKey = make([]byte, HQC5SecretKeySize)
	if C.bounce_oqs_hqc5_keypair(bytePtr(publicKey), bytePtr(secretKey)) != C.OQS_SUCCESS {
		return nil, nil, errHQC5KeyGen
	}
	return publicKey, secretKey, nil
}

// HQC5Encapsulate encapsulates a fresh 32-byte shared secret to publicKey.
func HQC5Encapsulate(publicKey []byte) (sharedSecret, ciphertext []byte, err error) {
	ensureInit()
	if len(publicKey) != HQC5PublicKeySize {
		return nil, nil, errHQC5KeyLen
	}
	ciphertext = make([]byte, HQC5CiphertextSize)
	sharedSecret = make([]byte, HQC5SharedSecretSize)
	if C.bounce_oqs_hqc5_encaps(bytePtr(ciphertext), bytePtr(sharedSecret), bytePtr(publicKey)) != C.OQS_SUCCESS {
		return nil, nil, errHQC5Encap
	}
	return sharedSecret, ciphertext, nil
}

// HQC5Decapsulate decapsulates ciphertext using secretKey and returns the 32-byte shared secret.
func HQC5Decapsulate(secretKey, ciphertext []byte) ([]byte, error) {
	ensureInit()
	if len(secretKey) != HQC5SecretKeySize {
		return nil, errHQC5KeyLen
	}
	if len(ciphertext) != HQC5CiphertextSize {
		return nil, errHQC5CTLen
	}
	sharedSecret := make([]byte, HQC5SharedSecretSize)
	if C.bounce_oqs_hqc5_decaps(bytePtr(sharedSecret), bytePtr(ciphertext), bytePtr(secretKey)) != C.OQS_SUCCESS {
		return nil, errHQC5Decap
	}
	return sharedSecret, nil
}

// MAYO5KeyGen generates a MAYO-5 public key (5,554 B) and secret seed (40 B).
func MAYO5KeyGen() (publicKey, secretKey []byte, err error) {
	ensureInit()
	publicKey = make([]byte, MAYO5PublicKeySize)
	secretKey = make([]byte, MAYO5SecretKeySize)
	if C.bounce_oqs_mayo5_keypair(bytePtr(publicKey), bytePtr(secretKey)) != C.OQS_SUCCESS {
		return nil, nil, errMAYO5KeyGen
	}
	return publicKey, secretKey, nil
}

// MAYO5Sign signs message using secretKey and returns the 964-byte MAYO-5 signature.
func MAYO5Sign(secretKey, message []byte) ([]byte, error) {
	ensureInit()
	if len(secretKey) != MAYO5SecretKeySize {
		return nil, errMAYO5KeyLen
	}
	sig := make([]byte, MAYO5SignatureSize)
	var sigLen C.size_t
	if C.bounce_oqs_mayo5_sign(bytePtr(sig), &sigLen, bytePtr(message), C.size_t(len(message)), bytePtr(secretKey)) != C.OQS_SUCCESS {
		return nil, errMAYO5Sign
	}
	if int(sigLen) != MAYO5SignatureSize {
		return nil, errMAYO5SigLength
	}
	return sig, nil
}

// MAYO5Verify verifies a MAYO-5 signature over message under publicKey.
func MAYO5Verify(publicKey, message, signature []byte) bool {
	ensureInit()
	if len(publicKey) != MAYO5PublicKeySize || len(signature) != MAYO5SignatureSize {
		return false
	}
	return C.bounce_oqs_mayo5_verify(
		bytePtr(message), C.size_t(len(message)),
		bytePtr(signature), C.size_t(len(signature)),
		bytePtr(publicKey),
	) == C.OQS_SUCCESS
}
