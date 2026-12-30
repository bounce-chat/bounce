package encryption_test

import (
	"crypto/rand"
	"encoding/binary"
	"testing"

	"github.com/bounce-chat/bounce/encryption/dsa"
	"github.com/bounce-chat/bounce/encryption/hashing"
	"github.com/bounce-chat/bounce/encryption/hpke"
	"github.com/bounce-chat/bounce/encryption/kem"
	"github.com/bounce-chat/bounce/encryption/symmetric"
)

func benchmarkDSA(b *testing.B, algo dsa.Algorithm) {
	b.Run(algo.Name()+"/KeyGen", func(b *testing.B) {
		for b.Loop() {
			_, _, err := algo.GenerateKey()
			if err != nil {
				b.Fatal(err)
			}
		}
	})

	pub, priv, err := algo.GenerateKey()
	if err != nil {
		b.Fatal(err)
	}
	msg256 := make([]byte, 256)
	_, _ = rand.Read(msg256)
	sig256, err := algo.Sign(priv, msg256, "bounce-frame-signature")
	if err != nil {
		b.Fatal(err)
	}

	b.Run(algo.Name()+"/Sign_256B", func(b *testing.B) {
		for b.Loop() {
			if _, err := algo.Sign(priv, msg256, "bounce-frame-signature"); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run(algo.Name()+"/Verify_256B", func(b *testing.B) {
		for b.Loop() {
			if !algo.Verify(pub, msg256, sig256, "bounce-frame-signature") {
				b.Fatal("verify failed")
			}
		}
	})
}

func benchmarkKEMAndHPKE(b *testing.B, algo kem.Algorithm, kdf hashing.KDF, sym symmetric.Algorithm) {
	b.Run(algo.Name()+"/KeyGen", func(b *testing.B) {
		for b.Loop() {
			_, _, err := algo.GenerateKey()
			if err != nil {
				b.Fatal(err)
			}
		}
	})

	pub, priv, err := algo.GenerateKey()
	if err != nil {
		b.Fatal(err)
	}
	_, ct, err := algo.Encapsulate(pub)
	if err != nil {
		b.Fatal(err)
	}

	b.Run(algo.Name()+"/Encapsulate", func(b *testing.B) {
		for b.Loop() {
			if _, _, err := algo.Encapsulate(pub); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run(algo.Name()+"/Decapsulate", func(b *testing.B) {
		for b.Loop() {
			if _, err := algo.Decapsulate(priv, ct); err != nil {
				b.Fatal(err)
			}
		}
	})

	scheme := hpke.Scheme{KEM: algo, KDF: kdf, Symmetric: sym}
	secret := make([]byte, sym.KeySize())
	_, _ = rand.Read(secret)
	aad := []byte("bounce-group-key-wrap-aad")
	kemCT, wrappedCT, err := scheme.Seal(pub, secret, aad, "bounce-group-key-wrap")
	if err != nil {
		b.Fatal(err)
	}

	b.Run(algo.Name()+"/HPKE_Seal", func(b *testing.B) {
		for b.Loop() {
			if _, _, err := scheme.Seal(pub, secret, aad, "bounce-group-key-wrap"); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run(algo.Name()+"/HPKE_Open", func(b *testing.B) {
		for b.Loop() {
			if _, ok := scheme.Open(priv, kemCT, wrappedCT, aad, "bounce-group-key-wrap"); !ok {
				b.Fatal("open failed")
			}
		}
	})
}

func BenchmarkDSA(b *testing.B) {
	benchmarkDSA(b, dsa.MLDSA87)
	benchmarkDSA(b, dsa.MLDSA87MAYO5)
}

func BenchmarkKEM(b *testing.B) {
	benchmarkKEMAndHPKE(b, kem.MLKEM1024, hashing.HKDFSHA256, symmetric.AES256GCM)
	benchmarkKEMAndHPKE(b, kem.MLKEM1024HQC5, hashing.HKDFSHA256BLAKE3, symmetric.AES256GCMChaCha20Poly1305)
}

func BenchmarkHashing(b *testing.B) {
	algos := []hashing.Algorithm{
		hashing.BLAKE3,
		hashing.SHA256BLAKE3,
	}
	sizes := []struct {
		label string
		bytes int
	}{
		{"64B", 64},
		{"1KB", 1024},
		{"1MB", 1024 * 1024},
	}

	for _, algo := range algos {
		for _, sz := range sizes {
			data := make([]byte, sz.bytes)
			_, _ = rand.Read(data)
			b.Run(algo.Name()+"/"+sz.label, func(b *testing.B) {
				b.SetBytes(int64(sz.bytes))
				for b.Loop() {
					_ = algo.Sum(data)
				}
			})
		}
	}
}

func BenchmarkSymmetric(b *testing.B) {
	algos := []symmetric.Algorithm{
		symmetric.AES256GCM,
		symmetric.AES256GCMChaCha20Poly1305,
	}
	sizes := []struct {
		label string
		bytes int
	}{
		{"256B", 256},
		{"4KB", 4096},
		{"1MB", 1024 * 1024},
	}
	aad := []byte("bounce-encrypted-frame-aad")

	for _, algo := range algos {
		key := make([]byte, algo.KeySize())
		_, _ = rand.Read(key)

		for _, sz := range sizes {
			pt := make([]byte, sz.bytes)
			_, _ = rand.Read(pt)
			ct, err := algo.Seal(key, pt, aad)
			if err != nil {
				b.Fatal(err)
			}

			b.Run(algo.Name()+"/Seal_"+sz.label, func(b *testing.B) {
				b.SetBytes(int64(sz.bytes))
				for b.Loop() {
					if _, err := algo.Seal(key, pt, aad); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run(algo.Name()+"/Open_"+sz.label, func(b *testing.B) {
				b.SetBytes(int64(sz.bytes))
				for b.Loop() {
					if _, err := algo.Open(key, ct, aad); err != nil {
						b.Fatal(err)
					}
				}
			})
		}

		aead, err := algo.NewAEAD(key)
		if err != nil {
			b.Fatal(err)
		}
		chunk := make([]byte, 1024*1024)
		_, _ = rand.Read(chunk)
		nonce := make([]byte, aead.NonceSize())
		binary.LittleEndian.PutUint32(nonce, 7)
		sealedChunk := aead.Seal(nil, nonce, chunk, nil)

		b.Run(algo.Name()+"/AEAD_Seal_1MB_Chunk", func(b *testing.B) {
			b.SetBytes(int64(len(chunk)))
			for b.Loop() {
				_ = aead.Seal(nil, nonce, chunk, nil)
			}
		})
		b.Run(algo.Name()+"/AEAD_Open_1MB_Chunk", func(b *testing.B) {
			b.SetBytes(int64(len(chunk)))
			for b.Loop() {
				if _, err := aead.Open(nil, nonce, sealedChunk, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
