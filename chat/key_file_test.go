package chat

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat/internal/storage"
)

func randomTestBytes(size int) []byte {
	data := make([]byte, size)
	rand.Read(data)
	return data
}

// savedTestKeyFile saves a new key file wrapped by the given keystore secret and password, either of which may be
// absent, and returns the key set it holds
func savedTestKeyFile(t *testing.T, directory string, keystoreSecret []byte, password string) masterKeySet {
	t.Helper()
	keys := masterKeySet{Master: randomTestBytes(storage.MasterKeySize)}
	kf := &keyFile{Version: keyFileVersion}
	assert.NoError(t, kf.WrapWith(keystoreSecret, password))
	assert.NoError(t, kf.Save(directory, keys))
	return keys
}

func TestKeyFileRoundTripsInEveryState(t *testing.T) {
	t.Parallel()
	keystoreSecret := randomTestBytes(storage.KeystoreSecretSize)
	states := []struct {
		name           string
		keystoreSecret []byte
		password       string
	}{
		{"unwrapped", nil, ""},
		{"keystore", keystoreSecret, ""},
		{"password", nil, "correct horse"},
		{"keystore and password", keystoreSecret, "correct horse"},
	}

	for _, state := range states {
		t.Run(state.name, func(t *testing.T) {
			directory := t.TempDir()
			keys := savedTestKeyFile(t, directory, state.keystoreSecret, state.password)

			kf, err := storage.ReadKeyFile(directory)
			assert.NoError(t, err)
			assert.Equal(t, state.keystoreSecret != nil, kf.KeystoreUsed)
			assert.Equal(t, state.password != "", kf.PasswordUsed)

			opened, err := kf.OpenPrimary(state.keystoreSecret, state.password)
			assert.NoError(t, err)
			assert.True(t, opened.Equal(keys))

			// Only an unwrapped file may hold the master key in the clear
			stored, err := os.ReadFile(directory + "/" + storage.KeyFileName)
			assert.NoError(t, err)
			assert.Equal(t, !kf.Wrapped(), bytes.Contains(stored, keys.Master))

			if runtime.GOOS != "windows" {
				info, err := os.Stat(directory + "/" + storage.KeyFileName)
				assert.NoError(t, err)
				assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
			}
			_, err = os.Stat(directory + "/" + storage.KeyFileName + ".tmp")
			assert.True(t, errors.Is(err, os.ErrNotExist), "the temporary file is not left behind")
		})
	}
}

func TestKeyFileRefusesTheWrongCredentials(t *testing.T) {
	t.Parallel()
	keystoreSecret := randomTestBytes(storage.KeystoreSecretSize)
	otherSecret := randomTestBytes(storage.KeystoreSecretSize)
	directory := t.TempDir()
	savedTestKeyFile(t, directory, keystoreSecret, "correct horse")
	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)

	_, err = kf.OpenPrimary(keystoreSecret, "wrong horse")
	assert.True(t, errors.Is(err, storage.ErrSlotNotOpened), "a wrong password does not open the slot")

	_, err = kf.OpenPrimary(otherSecret, "correct horse")
	assert.True(t, errors.Is(err, storage.ErrSlotNotOpened), "a different keystore secret does not open the slot")

	// The check value is what tells those two failures apart before any unwrap is tried
	assert.Equal(t, storage.KeystoreCheckValue(keystoreSecret), kf.KeystoreCheck)
	assert.NotEqual(t, storage.KeystoreCheckValue(otherSecret), kf.KeystoreCheck)
}

func TestKeyFileHeaderIsBoundToThePrimarySlot(t *testing.T) {
	t.Parallel()
	keystoreSecret := randomTestBytes(storage.KeystoreSecretSize)
	directory := t.TempDir()
	savedTestKeyFile(t, directory, keystoreSecret, "correct horse")

	changes := map[string]func(kf *keyFile){
		"version":         func(kf *keyFile) { kf.Version++ },
		"password passes": func(kf *keyFile) { kf.PasswordPasses-- },
		"password memory": func(kf *keyFile) { kf.PasswordMemoryKiB /= 2 },
		"password lanes":  func(kf *keyFile) { kf.PasswordLanes-- },
		"keystore check":  func(kf *keyFile) { kf.KeystoreCheck[0] ^= 1 },
		"password salt":   func(kf *keyFile) { kf.PasswordSalt[0] ^= 1 },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			kf, err := storage.ReadKeyFile(directory)
			assert.NoError(t, err)
			wrappingKey := kf.PrimaryWrappingKey(keystoreSecret, "correct horse")
			_, err = storage.OpenMasterKeySet(kf.Primary, wrappingKey, kf.PrimaryAssociatedData())
			assert.NoError(t, err)

			// The key is the one derived from the untouched header, so only the binding can refuse it
			change(kf)
			_, err = storage.OpenMasterKeySet(kf.Primary, wrappingKey, kf.PrimaryAssociatedData())
			assert.True(t, errors.Is(err, storage.ErrSlotNotOpened))
		})
	}

	// A header claiming less protection than the slot was sealed with cannot be used to skip a credential
	for name, change := range map[string]func(kf *keyFile){
		"password dropped": func(kf *keyFile) { kf.PasswordUsed = false },
		"keystore dropped": func(kf *keyFile) { kf.KeystoreUsed = false },
	} {
		t.Run(name, func(t *testing.T) {
			kf, err := storage.ReadKeyFile(directory)
			assert.NoError(t, err)
			change(kf)
			_, err = kf.OpenPrimary(keystoreSecret, "correct horse")
			assert.True(t, errors.Is(err, storage.ErrSlotNotOpened))
		})
	}
}

func TestKeyFileKeepsThePreviousKeyDuringARoll(t *testing.T) {
	t.Parallel()
	keystoreSecret := randomTestBytes(storage.KeystoreSecretSize)
	directory := t.TempDir()
	keys := masterKeySet{Master: randomTestBytes(storage.MasterKeySize), Previous: randomTestBytes(storage.MasterKeySize)}
	kf := &keyFile{Version: keyFileVersion}
	assert.NoError(t, kf.WrapWith(keystoreSecret, ""))
	assert.NoError(t, kf.Save(directory, keys))

	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	opened, err := kf.OpenPrimary(keystoreSecret, "")
	assert.NoError(t, err)
	assert.Equal(t, keys.Master, opened.Master)
	assert.Equal(t, keys.Previous, opened.Previous)
}

func TestKeyFileThatCannotBeReadIsDamaged(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	_, err := storage.ReadKeyFile(directory)
	assert.True(t, errors.Is(err, os.ErrNotExist), "a missing key file is not a damaged one")

	savedTestKeyFile(t, directory, randomTestBytes(storage.KeystoreSecretSize), "correct horse")
	good, err := os.ReadFile(directory + "/" + storage.KeyFileName)
	assert.NoError(t, err)

	reencoded := func(change func(kf *keyFile)) []byte {
		kf := &keyFile{}
		assert.NoError(t, msgpack.Unmarshal(good, kf))
		change(kf)
		encoded, err := msgpack.Marshal(kf)
		assert.NoError(t, err)
		return encoded
	}
	damaged := map[string][]byte{
		"empty":             {},
		"truncated":         good[:len(good)/2],
		"not a key file":    []byte("SQLite format 3\x00"),
		"an empty map":      {0x80},
		"a later version":   reencoded(func(kf *keyFile) { kf.Version = keyFileVersion + 1 }),
		"no primary slot":   reencoded(func(kf *keyFile) { kf.Primary = nil }),
		"no salt":           reencoded(func(kf *keyFile) { kf.PasswordSalt = nil }),
		"no keystore check": reencoded(func(kf *keyFile) { kf.KeystoreCheck = nil }),
		// The cost is read before anything authenticates the file, so it is bounded rather than obeyed
		"all the memory": reencoded(func(kf *keyFile) { kf.PasswordMemoryKiB = 1 << 31 }),
		"endless passes": reencoded(func(kf *keyFile) { kf.PasswordPasses = 1 << 20 }),
		"no lanes":       reencoded(func(kf *keyFile) { kf.PasswordLanes = 0 }),
	}
	for name, content := range damaged {
		t.Run(name, func(t *testing.T) {
			assert.NoError(t, os.WriteFile(directory+"/"+storage.KeyFileName, content, 0600))
			_, err := storage.ReadKeyFile(directory)
			assert.True(t, errors.Is(err, ErrKeyFileDamaged), "got %v", err)
		})
	}

	// An unwrapped file whose slot is not a key set is found when the slot is opened
	assert.NoError(t, os.WriteFile(directory+"/"+storage.KeyFileName, reencoded(func(kf *keyFile) {
		kf.KeystoreUsed = false
		kf.PasswordUsed = false
	}), 0600))
	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	_, err = kf.OpenPrimary(nil, "")
	assert.True(t, errors.Is(err, ErrKeyFileDamaged))
}

func TestKeyFileSaveKeepsTheOldFileWhenTheNewOneFails(t *testing.T) {
	t.Parallel()
	keystoreSecret := randomTestBytes(storage.KeystoreSecretSize)
	directory := t.TempDir()
	keys := savedTestKeyFile(t, directory, keystoreSecret, "")
	before, err := os.ReadFile(directory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	replacement := masterKeySet{Master: randomTestBytes(storage.MasterKeySize)}

	// A wrapped file that was only read has no wrapping key to be saved under
	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	assert.Error(t, kf.Save(directory, replacement))

	// A header that would not be readable again is refused before anything is written
	kf, err = storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	_, err = kf.OpenPrimary(keystoreSecret, "")
	assert.NoError(t, err)
	kf.Version = keyFileVersion + 1
	assert.Error(t, kf.Save(directory, replacement))

	// The temporary file cannot be written
	assert.NoError(t, os.Mkdir(directory+"/"+storage.KeyFileName+".tmp", 0700))
	assert.NoError(t, os.WriteFile(directory+"/"+storage.KeyFileName+".tmp/occupied", []byte{}, 0600))
	kf, err = storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	_, err = kf.OpenPrimary(keystoreSecret, "")
	assert.NoError(t, err)
	assert.Error(t, kf.Save(directory, replacement))

	after, err := os.ReadFile(directory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	assert.Equal(t, before, after)
	kf, err = storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	opened, err := kf.OpenPrimary(keystoreSecret, "")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))
}

// The wrapping key always follows the header, so changing how a file is wrapped and saving it cannot leave a slot
// sealed under the key of the old header
func TestKeyFileIsSavedUnderTheKeyItsHeaderDerives(t *testing.T) {
	t.Parallel()
	keystoreSecret := randomTestBytes(storage.KeystoreSecretSize)
	directory := t.TempDir()
	keys := savedTestKeyFile(t, directory, keystoreSecret, "")

	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	_, err = kf.OpenPrimary(keystoreSecret, "")
	assert.NoError(t, err)
	assert.NoError(t, kf.WrapWith(keystoreSecret, "correct horse"))
	assert.NoError(t, kf.Save(directory, keys))

	kf, err = storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	_, err = kf.OpenPrimary(keystoreSecret, "")
	assert.True(t, errors.Is(err, storage.ErrSlotNotOpened), "the password is now needed")
	opened, err := kf.OpenPrimary(keystoreSecret, "correct horse")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))

	// A file that was opened can be saved again as it is, which is how a recovery slot is added
	assert.NoError(t, kf.Save(directory, keys))
	kf, err = storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	opened, err = kf.OpenPrimary(keystoreSecret, "correct horse")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))
}

func TestKeyFileSaveReplacesALeftoverTemporaryFile(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	assert.NoError(t, os.WriteFile(directory+"/"+storage.KeyFileName+".tmp", []byte("left by an interrupted save"), 0644))

	keys := savedTestKeyFile(t, directory, nil, "")
	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	opened, err := kf.OpenPrimary(nil, "")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(directory + "/" + storage.KeyFileName)
		assert.NoError(t, err)
		assert.Equal(t, os.FileMode(0600), info.Mode().Perm(), "the leftover file's mode is not inherited")
	}
}

func TestRecoverySlotOpensWithItsCodeOnly(t *testing.T) {
	t.Parallel()
	keystoreSecret := randomTestBytes(storage.KeystoreSecretSize)
	directory := t.TempDir()
	keys := savedTestKeyFile(t, directory, keystoreSecret, "correct horse")

	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	_, err = kf.OpenPrimary(keystoreSecret, "correct horse")
	assert.NoError(t, err)
	_, err = kf.OpenRecovery(randomTestBytes(storage.RecoveryCodeSecretSize))
	assert.True(t, errors.Is(err, ErrNoRecoveryCode))

	code, recoverySecret, err := storage.NewRecoveryCode()
	assert.NoError(t, err)
	assert.NoError(t, kf.SealRecovery(keys, recoverySecret, 1795000000))
	assert.NoError(t, kf.Save(directory, keys))

	kf, err = storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	assert.Equal(t, int64(1795000000), kf.RecoveryCreatedAt)
	parsed, err := storage.ParseRecoveryCode(code)
	assert.NoError(t, err)
	recovered, err := kf.OpenRecovery(parsed)
	assert.NoError(t, err)
	assert.True(t, recovered.Equal(keys))

	_, otherSecret, err := storage.NewRecoveryCode()
	assert.NoError(t, err)
	_, err = kf.OpenRecovery(otherSecret)
	assert.True(t, errors.Is(err, ErrWrongRecoveryCode))

	// The slot is bound to its own creation time
	kf.RecoveryCreatedAt++
	_, err = kf.OpenRecovery(parsed)
	assert.True(t, errors.Is(err, ErrWrongRecoveryCode))
}

// A recovery slot cannot be sealed again without its code, so nothing done to the primary slot may disturb it
func TestRecoverySlotSurvivesRewrappingThePrimarySlot(t *testing.T) {
	t.Parallel()
	keystoreSecret := randomTestBytes(storage.KeystoreSecretSize)
	directory := t.TempDir()
	keys := savedTestKeyFile(t, directory, keystoreSecret, "")

	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	_, err = kf.OpenPrimary(keystoreSecret, "")
	assert.NoError(t, err)
	_, recoverySecret, err := storage.NewRecoveryCode()
	assert.NoError(t, err)
	assert.NoError(t, kf.SealRecovery(keys, recoverySecret, 1795000000))
	assert.NoError(t, kf.Save(directory, keys))

	rewraps := []struct {
		keystoreSecret []byte
		password       string
	}{
		{keystoreSecret, "correct horse"},
		{keystoreSecret, "battery staple"},
		{randomTestBytes(storage.KeystoreSecretSize), "battery staple"},
		{nil, "battery staple"},
		{keystoreSecret, ""},
	}
	for _, rewrap := range rewraps {
		kf, err = storage.ReadKeyFile(directory)
		assert.NoError(t, err)
		assert.NoError(t, kf.WrapWith(rewrap.keystoreSecret, rewrap.password))
		assert.NoError(t, kf.Save(directory, keys))

		kf, err = storage.ReadKeyFile(directory)
		assert.NoError(t, err)
		opened, err := kf.OpenPrimary(rewrap.keystoreSecret, rewrap.password)
		assert.NoError(t, err)
		assert.True(t, opened.Equal(keys))
		recovered, err := kf.OpenRecovery(recoverySecret)
		assert.NoError(t, err)
		assert.True(t, recovered.Equal(keys))
	}

	kf.DropRecovery()
	assert.NoError(t, kf.Save(directory, keys))
	kf, err = storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	_, err = kf.OpenRecovery(recoverySecret)
	assert.True(t, errors.Is(err, ErrNoRecoveryCode))
}

func TestRecoveryCodeShape(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		code, recoverySecret, err := storage.NewRecoveryCode()
		assert.NoError(t, err)
		assert.Equal(t, storage.RecoveryCodeSecretSize, len(recoverySecret))
		assert.False(t, seen[code])
		seen[code] = true

		groups := strings.Split(code, "-")
		assert.Equal(t, 14, len(groups))
		for _, group := range groups {
			assert.Equal(t, 4, len(group))
			for _, character := range group {
				assert.True(t, strings.ContainsRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", character), "%q in %s", character, code)
			}
		}

		parsed, err := storage.ParseRecoveryCode(code)
		assert.NoError(t, err)
		assert.Equal(t, recoverySecret, parsed)
	}
}

func TestRecoveryCodeForgivesHowItWasCopied(t *testing.T) {
	t.Parallel()
	code, recoverySecret, err := storage.NewRecoveryCode()
	assert.NoError(t, err)

	lookalikes := strings.NewReplacer("0", "O", "1", "l").Replace(code)
	copies := map[string]string{
		"lower case":           strings.ToLower(code),
		"no separators":        strings.ReplaceAll(code, "-", ""),
		"spaces":               strings.ReplaceAll(code, "-", " "),
		"two rows":             "  " + code[:19] + "\n" + code[20:] + "\r\n",
		"letters for digits":   lookalikes,
		"capital I for a one":  strings.ReplaceAll(code, "1", "I"),
		"mixed case and space": strings.ToLower(strings.ReplaceAll(code, "-", "  ")),
	}
	for name, copied := range copies {
		t.Run(name, func(t *testing.T) {
			parsed, err := storage.ParseRecoveryCode(copied)
			assert.NoError(t, err, "%q", copied)
			assert.Equal(t, recoverySecret, parsed)
		})
	}
}

func TestRecoveryCodeCatchesTypingMistakes(t *testing.T) {
	t.Parallel()
	code, _, err := storage.NewRecoveryCode()
	assert.NoError(t, err)

	mistakes := []string{
		"",
		"not a recovery code",
		code[:len(code)-1],
		code + "0",
		strings.Replace(code, "-", "U", 1),
		code[:10] + string(code[11]) + string(code[10]) + code[12:],
	}
	// Every single character replaced by its neighbour in the alphabet
	alphabet := "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	for i, character := range code {
		if character == '-' {
			continue
		}
		replacement := alphabet[(strings.IndexRune(alphabet, character)+1)%len(alphabet)]
		mistakes = append(mistakes, code[:i]+string(replacement)+code[i+1:])
	}

	for _, mistake := range mistakes {
		if mistake == code {
			continue
		}
		_, err := storage.ParseRecoveryCode(mistake)
		assert.True(t, errors.Is(err, ErrMistypedRecoveryCode), "%q was accepted", mistake)
	}
}

func hexTestBytes(t *testing.T, encoded string) []byte {
	t.Helper()
	decoded, err := hex.DecodeString(encoded)
	assert.NoError(t, err)
	return decoded
}

// Every other test here writes and reads with the same code, so a change to how keys are stored or derived passes
// them all.  This one opens v2 key files as they were written on 2026-12-30, which is how every install since has them
// on disk: a change that fails it leaves those installs unable to open.
func TestStoredKeysStillOpenAsTheyWereWritten(t *testing.T) {
	t.Parallel()
	master := hexTestBytes(t, "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f")
	keystoreSecret := hexTestBytes(t, "404142434445464748494a4b4c4d4e4f505152535455565758595a5b5c5d5e5f606162636465666768696a6b6c6d6e6f707172737475767778797a7b7c7d7e7f")

	// Wrapped by the keystore and a password, with a recovery slot
	directory := t.TempDir()
	assert.NoError(t, os.WriteFile(directory+"/"+storage.KeyFileName, hexTestBytes(t, ""+
		"8ba756657273696f6ecc02ac4b657973746f726555736564c3ac50617373776f726455736564c3ac50617373776f726453616c74c410"+
		"626f756e63652d746573742d73616c74ae50617373776f7264506173736573ce00000003b150617373776f72644d656d6f72794b6942"+
		"ce00010000ad50617373776f72644c616e6573cc04ad4b657973746f7265436865636bc42068f8835956a656ff804768d5b7e94f5e0f"+
		"d9408f2a0a79a0bf6698baf9b9f058a75072696d617279c47809a03fc53d0492da24d3d8fcf516992a4259a9ae21fea77ff4a842e95d"+
		"5bd5a42a23dab31573718e01d7b940dfe77f1af67630460bc48d7c8a0562418c47aa242d6489f3abb2c8235f1ace9cc4da97e22fbb24"+
		"be641893b921bb2b285dac7af78b55649205afd26e589ea5788139a4d54522aa9822bf8eeba85265636f76657279c478e902f1cf8c30"+
		"924221f37d08482e7736e2f24e5927f280d83bc11b349a5625bb25fbf822f89e5494df8b92642595def7e9117c42c94f8681d3c30869"+
		"0897d9c3d5294283c81f0c7236c1e8319a96af2e821bfc7d4aa0d9e59b7156b64d6913e0114fb8a6730e39a95b2000c131b7f22b662e"+
		"a418b07a0512b15265636f76657279437265617465644174d3000000006afd86c0"), 0600))
	platform := Platform{ConfigDirectory: directory, Secrets: &testSecretStore{secret: keystoreSecret}}
	_, keys, err := storage.Unlock(platform, directory+"/bounce.db", "correct horse battery staple")
	assert.NoError(t, err)
	assert.Equal(t, master, keys.Master)
	assert.Equal(t, 0, len(keys.Previous))

	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	recoverySecret, err := storage.ParseRecoveryCode("G20R-50W4-GP38-F249-HA5R-S3CE-HY89-34MK-JJAS-D5WR-K6D9-Q74X-KTFR-2DS5")
	assert.NoError(t, err)
	recovered, err := kf.OpenRecovery(recoverySecret)
	assert.NoError(t, err)
	assert.Equal(t, master, recovered.Master)
	assert.Equal(t, int64(1795000000), kf.RecoveryCreatedAt)

	// Unwrapped, as a device with no keystore has it
	directory = t.TempDir()
	assert.NoError(t, os.WriteFile(directory+"/"+storage.KeyFileName, hexTestBytes(t, ""+
		"8ba756657273696f6ecc02ac4b657973746f726555736564c2ac50617373776f726455736564c2ac50617373776f726453616c74c0ae"+
		"50617373776f7264506173736573ce00000000b150617373776f72644d656d6f72794b6942ce00000000ad50617373776f72644c616e"+
		"6573cc00ad4b657973746f7265436865636bc0a75072696d617279c440000102030405060708090a0b0c0d0e0f101112131415161718"+
		"191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3fa85265636f76657279c0b15265636f"+
		"76657279437265617465644174d30000000000000000"), 0600))
	_, keys, err = storage.Unlock(Platform{ConfigDirectory: directory}, directory+"/bounce.db", "")
	assert.NoError(t, err)
	assert.Equal(t, master, keys.Master)

	// Wrapped by a password alone.  The password was stretched as "caf\u00e9 1", and is typed here with a combining
	// accent and a full-width digit, so this also holds the normalization form in place.
	directory = t.TempDir()
	assert.NoError(t, os.WriteFile(directory+"/"+storage.KeyFileName, hexTestBytes(t, ""+
		"8ba756657273696f6ecc02ac4b657973746f726555736564c2ac50617373776f726455736564c3ac50617373776f726453616c74c410"+
		"626f756e63652d746573742d73616c74ae50617373776f7264506173736573ce00000003b150617373776f72644d656d6f72794b6942"+
		"ce00010000ad50617373776f72644c616e6573cc04ad4b657973746f7265436865636bc0a75072696d617279c4781e4c3cca2ce26272"+
		"0a39280756a2ca2dd5a21d115f3963e0d528dfa79ba2b0ba71606691d173785823a470230f53bbf36822dea205eebed7591b1a89516a"+
		"799f7294d50b3409cd7a127410378200e2154c83286a362180e357ba1aa7e193aba27283ff898e919972eaf7af12cc6b0601a2ce512c"+
		"9645ab8da85265636f76657279c0b15265636f76657279437265617465644174d30000000000000000"), 0600))
	_, keys, err = storage.Unlock(Platform{ConfigDirectory: directory}, directory+"/bounce.db", "cafe\u0301 \uff11")
	assert.NoError(t, err)
	assert.Equal(t, master, keys.Master)

	// The keys the database and the network identity are encrypted under
	assert.Equal(t, "23dc65e325ab6248f6e775b0660328a1a83c8b89608dcc6337c68b88f94205e712e80ac62bc7f222342e2da4b18278652e8c2b42163594ac55e3da7af74fecef", hex.EncodeToString(keys.DatabaseKey()))
	assert.Equal(t, "5f6b5adcb0fe176b065a9be809fc8191e09b798333057ed68187a4f32e4e0c9c6b8d367751593661403a1caac5687ee31d11d973602328cd36bc974fa0f7ab52", hex.EncodeToString(keys.NetworkKey()))
}

// The same password reaches us as different bytes depending on the keyboard and input method it was typed with, and
// it has to open the install either way
func TestPasswordOpensHoweverItsCharactersWereTyped(t *testing.T) {
	t.Parallel()
	spellings := map[string][2]string{
		"an accent as one character or as a combining mark": {"café au lait", "café au lait"},
		"full-width letters from an input method":           {"ｐａｓｓｗｏｒｄ", "password"},
		"a ligature for two letters":                        {"ﬁsh", "fish"},
	}
	for name, spelling := range spellings {
		t.Run(name, func(t *testing.T) {
			for _, order := range [][2]string{{spelling[0], spelling[1]}, {spelling[1], spelling[0]}} {
				directory := t.TempDir()
				keys := savedTestKeyFile(t, directory, nil, order[0])
				kf, err := storage.ReadKeyFile(directory)
				assert.NoError(t, err)
				opened, err := kf.OpenPrimary(nil, order[1])
				assert.NoError(t, err, "set as %q, typed as %q", order[0], order[1])
				assert.True(t, opened.Equal(keys))
			}
		})
	}

	// What is a different password stays one
	directory := t.TempDir()
	savedTestKeyFile(t, directory, nil, "password")
	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	for _, different := range []string{"Password", "password ", " password", "pass word", "passwörd"} {
		_, err = kf.OpenPrimary(nil, different)
		assert.True(t, errors.Is(err, storage.ErrSlotNotOpened), "%q opened a file whose password is %q", different, "password")
	}
}
