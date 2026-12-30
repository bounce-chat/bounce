# Encryption

Crypto agility is important in Bounce, as is post-quantum cryptography.  The encryption package provides ciphersuites to Bounce, which will upgrade to newer generations of encryption when available.  Bumping the protocol generation causes clients to only connect with other clients who have also upgraded, but other generation increments are backwards compatible.

## Ciphersuite & Upgrade Paths

| CipherSuite Field | Current Implementation | Upgrade Path | Current Generation |
|---|---|---|---|
| `DSA` | `dsa.MLDSA87` | bumping `SignatureGeneration` | `1`|
| `KEM` | `kem.MLKEM1024` | bumping `EncapsulationGeneration` | `1`|
| `HPKE` | `ML-KEM-1024` + `HKDF-SHA256` + `AES-256-GCM` | bumping `EncapsulationGeneration` | `1`|
| `Hash` | `hashing.BLAKE3` | bumping protocol generation | `1`|
| `KDF` | `hashing.HKDFSHA256` | bumping protocol generation| `1`|
| `Symmetric` | `symmetric.AES256GCM` | bumping protocol generation| `1`|
| `PasswordKDF` | `hashing.Argon2ID` | local migration (at-rest key file format version) | `1`|
