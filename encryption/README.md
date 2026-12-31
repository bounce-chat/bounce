# Encryption

Crypto agility is important in Bounce, as is post-quantum cryptography.  The encryption package provides ciphersuites to Bounce, and Bounce will upgrade to newer generations of encryption when available.  Bumping the protocol generation causes clients to only connect with other clients who have also upgraded, but signature and encapsulation generation increments are backwards compatible.

## Ciphersuite Fields & Upgrade Paths

| Field | Current Implementation | Upgrade Path | Current Generation |
|---|---|---|---|
| `DSA` | `dsa.MLDSA87MAYO5` (`ML-DSA-87` + `MAYO-5`) | bumping signature generation | 2 |
| `KEM` | `kem.MLKEM1024HQC5` (`ML-KEM-1024` + `HQC-5` v5.1) | bumping encapsulation generation | 2 |
| `HPKE` | `ML-KEM-1024-HQC-5` + `HKDF-SHA256-BLAKE3` + `AES-256-GCM-ChaCha20-Poly1305` | bumping encapsulation generation | 2 |
| `Hash` | `hashing.SHA256BLAKE3` (`SHA-256 ‖ BLAKE3-256`, 64 B) | bumping protocol generation | 2 |
| `KDF` | `hashing.HKDFSHA256BLAKE3` (`HKDF-SHA256 ⊕ BLAKE3-KDF`) | bumping protocol generation | 2 |
| `Symmetric` | `symmetric.AES256GCMChaCha20Poly1305` (64 B dual key) | bumping protocol generation | 2 |
| `PasswordKDF` | `hashing.Argon2IDScrypt` (`Argon2id` ⊕ `scrypt`) | local migration (at-rest key file format version) | 2 |
| `SQLCipher` (at-rest DB) | `encryption/sqlcipher` (`ChaCha20` + `AES-256-CBC` cipher, `HMAC-SHA256 ‖ BLAKE3-Keyed` MAC, `PBKDF2-HMAC-SHA256 ⊕ PBKDF2-HMAC-BLAKE3` KDF; 64 B key) | local migration (database export) | 2 |

## Hybrid Security Assumptions

Bounce attempts to use hybrid encryption algorithms for all primitives, with the goal of having each component based on separate security assumptions, to prevent a break in any one cryptosystem from compromising the security of Bounce.

| Hybrid Primitive | Component 1 & Hard Problem | Component 2 & Hard Problem | Combiner |
|---|---|---|---|
| `ML-DSA-87-MAYO-5` (DSA) | **ML-DSA-87** (FIPS 204): **Structured lattices** — Module Learning With Errors (M-LWE) and Module Short Integer Solution (M-SIS) | **MAYO-5**: **Multivariate quadratic equations** — solving systems of multivariate quadratic polynomials over a finite field (Whipped MQ / UOV / MinRank) | Domain-separated pre-hash AND combiner (both signatures must verify) |
| `ML-KEM-1024-HQC-5` (KEM) | **ML-KEM-1024** (FIPS 203): **Structured lattices** — Module Learning With Errors (M-LWE) | **HQC-5** (v5.1): **Error-correcting codes** — Quasi-Cyclic Syndrome Decoding (QCSD) in the Hamming metric | NIST SP 800-227 `SHA3-256` combiner binding both shared secrets, ciphertexts, and public keys |
| `AES-256-GCM-ChaCha20-Poly1305` (Symmetric) | **AES-256-GCM**: **Substitution-Permutation Network (SPN)** block cipher over `GF(2^8)` + GHASH over `GF(2^128)` | **ChaCha20-Poly1305**: **Add-Rotate-XOR (ARX)** stream cipher + Poly1305 polynomial MAC over `GF(2^130 - 5)` | Cascaded AEAD under two independent 32-byte keys (inner ChaCha20-Poly1305 wrapped in outer AES-256-GCM) |
| `ChaCha20-AES-256-CBC` + `HMAC-SHA256 ‖ BLAKE3-Keyed` (SQLCipher) | **AES-256-CBC** (SPN) + **HMAC-SHA256** (Merkle–Damgård) | **ChaCha20** (ARX stream cipher) + **BLAKE3-Keyed** (ARX Merkle tree) | Cascaded page cipher (inner ChaCha20, outer AES-256-CBC) + concatenated 64-byte Encrypt-then-MAC page tag under independent 32-byte key halves |
| `SHA-256-BLAKE3-256` (Hash) | **SHA-256** (FIPS 180-4): **Merkle–Damgård** construction over a Davies–Meyer compression function | **BLAKE3**: **Merkle tree** construction over a ChaCha-derived ARX permutation | Concatenation (`SHA-256(m) ‖ BLAKE3(m)`, 64 bytes) |
| `HKDF-SHA256-BLAKE3` (KDF) | **HKDF-SHA256** (RFC 5869): HMAC over **Merkle–Damgård** / Davies–Meyer | **BLAKE3-KDF**: keyed **Merkle tree** / ChaCha-derived ARX XOF | Dual-PRF XOR combiner (`HKDF-SHA256 ⊕ BLAKE3-KDF`) |
| `Argon2id-scrypt` (PasswordKDF) | **Argon2id** (RFC 9106): memory-hard KDF over **BLAKE2b** (ARX) | **scrypt** (RFC 7914): memory-hard KDF over **Salsa20/8** + **PBKDF2-HMAC-SHA256** | Dual-KDF XOR combiner (`Argon2id ⊕ scrypt`) |
