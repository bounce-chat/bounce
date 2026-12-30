# Encryption

Stateless cryptographic primitives and protocol ciphersuite registry for Bounce (`encryption.CipherSuite` in `encryption.go`).

## Ciphersuite & Upgrade Paths

| CipherSuite Field | Current Implementation | Upgrade Path | Current Generation |
|---|---|---|---|
| `DSA` | `dsa.MLDSA87` | Signature generation (`SignatureGeneration`) | `1` (`CurrentSignatureGeneration`) |
| `KEM` | `kem.MLKEM1024` | Encapsulation generation (`EncapsulationGeneration`) | `1` (`CurrentEncapsulationGeneration`) |
| `HPKE` | `ML-KEM-1024` + `HKDF-SHA256` + `AES-256-GCM` | Encapsulation generation (`EncapsulationGeneration`) | `1` (`CurrentEncapsulationGeneration`) |
| `Hash` | `hashing.BLAKE3` | Protocol generation bump | `1` (`CurrentProtocolGeneration`) |
| `KDF` | `hashing.HKDFSHA256` | Protocol generation bump *(inside HPKE: `EncapsulationGeneration`)* | `1` (`CurrentProtocolGeneration`) |
| `Symmetric` | `symmetric.AES256GCM` | Protocol generation bump *(inside HPKE: `EncapsulationGeneration`)* | `1` (`CurrentProtocolGeneration`) |
| `PasswordKDF` | `hashing.Argon2ID` | Local migration (at-rest key file format version) | `1` (`keyFileVersion`) |

## Notes

- **Live-upgradable generations:**
  - `SignatureGeneration` governs device identities, wire frame signatures, and encrypted-device management keys. Old generations remain registered indefinitely; new devices use `CurrentSignatureGeneration`, and encrypted-device management keys upgrade per host once both sides support a newer generation.
  - `EncapsulationGeneration` governs user/device KEM keys and per-recipient key wraps (`groupKeyWrap`, `dmKeyWrap`, `deviceKeyWrap`). Existing profiles automatically roll their user KEM key (and DM secrets) to `CurrentEncapsulationGeneration` on startup while retaining prior private keys in history for mixed-version peers.
- **At-rest encryption:** `bounce.key`, `blobs/`, and `tor/keys/private_key` pin `hashing.BLAKE3`, `hashing.Argon2ID`, and `symmetric.AES256GCM` directly (covered by golden fixtures) and upgrade via local migration rather than `CipherSuite`.
