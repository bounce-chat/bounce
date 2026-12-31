package chat

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat/internal/storage"
)

// newTestInstall makes an install the way a first run leaves it, and a Bounce that carries only what the security
// methods use, since none of them needs a running engine.  A nil store is a device with no keystore.
func newTestInstall(t *testing.T, secrets SecretStore) (*Bounce, masterKeySet) {
	t.Helper()
	platform := Platform{ConfigDirectory: t.TempDir(), Secrets: secrets}
	_, keys, err := storage.Unlock(platform, platform.ConfigDirectory+"/bounce.db", "")
	assert.NoError(t, err)
	return &Bounce{platform: platform}, keys
}

// openTestInstall is what the next start does with the key file
func openTestInstall(b *Bounce, password string) (masterKeySet, error) {
	_, keys, err := storage.Unlock(b.platform, b.platform.ConfigDirectory+"/bounce.db", password)
	return keys, err
}

func TestSetPasswordSetsChangesAndRemovesIt(t *testing.T) {
	t.Parallel()
	b, keys := newTestInstall(t, &testSecretStore{})
	status, err := b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{KeystoreUsed: true}, status)

	assert.NoError(t, b.setPassword("", "correct horse"))
	status, err = b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{KeystoreUsed: true, PasswordSet: true}, status)
	_, err = openTestInstall(b, "")
	assert.True(t, errors.Is(err, ErrPasswordRequired))
	opened, err := openTestInstall(b, "correct horse")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys), "a password changes how the master key is wrapped and not the key")

	// The password in use has to be given to change it
	before, err := os.ReadFile(b.platform.ConfigDirectory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	assert.True(t, errors.Is(b.setPassword("wrong horse", "battery staple"), ErrWrongPassword))
	assert.True(t, errors.Is(b.setPassword("", "battery staple"), ErrPasswordRequired))
	assert.True(t, errors.Is(b.setPassword("wrong horse", ""), ErrWrongPassword), "and to remove it")
	after, err := os.ReadFile(b.platform.ConfigDirectory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	assert.Equal(t, before, after)

	assert.NoError(t, b.setPassword("correct horse", "battery staple"))
	_, err = openTestInstall(b, "correct horse")
	assert.True(t, errors.Is(err, ErrWrongPassword))
	opened, err = openTestInstall(b, "battery staple")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))

	assert.NoError(t, b.setPassword("battery staple", ""))
	status, err = b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{KeystoreUsed: true}, status)
	opened, err = openTestInstall(b, "")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))

	assert.NoError(t, b.setPassword("", ""), "removing a password that is not set is nothing to do")
}

func TestSetPasswordNeedsTheKeystoreTheInstallUses(t *testing.T) {
	t.Parallel()
	store := &testSecretStore{}
	b, _ := newTestInstall(t, store)
	before, err := os.ReadFile(b.platform.ConfigDirectory + "/" + storage.KeyFileName)
	assert.NoError(t, err)

	store.unavailable = errors.New("the keyring is locked")
	assert.True(t, errors.Is(b.setPassword("", "correct horse"), ErrKeystoreUnavailable))
	_, err = b.createRecoveryCode("")
	assert.True(t, errors.Is(err, ErrKeystoreUnavailable))
	store.unavailable = nil

	after, err := os.ReadFile(b.platform.ConfigDirectory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	assert.Equal(t, before, after)
}

// An install with no keystore and no password has had its master key on disk in the clear, so its first password
// also puts a new master key beside the old one, for the next start to move everything to
func TestFirstPasswordOnAnUnprotectedInstallSchedulesANewMasterKey(t *testing.T) {
	t.Parallel()
	b, keys := newTestInstall(t, nil)
	status, err := b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{}, status)

	assert.NoError(t, b.setPassword("", "correct horse"))
	status, err = b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{PasswordSet: true}, status)
	opened, err := openTestInstall(b, "correct horse")
	assert.NoError(t, err)
	assert.Equal(t, keys.Master, opened.Previous, "the key the data is under is kept until it has been replaced")
	assert.Equal(t, storage.MasterKeySize, len(opened.Master))
	assert.NotEqual(t, keys.Master, opened.Master)

	// Changing the password after that is a rewrap like any other
	assert.NoError(t, b.setPassword("correct horse", "battery staple"))
	again, err := openTestInstall(b, "battery staple")
	assert.NoError(t, err)
	assert.True(t, again.Equal(opened))
}

func TestRemovingTheOnlyProtectionDropsTheRecoveryCode(t *testing.T) {
	t.Parallel()
	b, _ := newTestInstall(t, nil)
	assert.NoError(t, b.setPassword("", "correct horse"))
	code, err := b.createRecoveryCode("correct horse")
	assert.NoError(t, err)
	status, err := b.securityStatus()
	assert.NoError(t, err)
	assert.True(t, status.RecoveryCodeCreatedAt > 0)

	assert.NoError(t, b.setPassword("correct horse", ""))
	status, err = b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{}, status)
	assert.True(t, errors.Is(Recover(b.platform, code, ""), ErrNoRecoveryCode))

	// On a device with a keystore the install is still protected without the password, and the code stays
	b, _ = newTestInstall(t, &testSecretStore{})
	assert.NoError(t, b.setPassword("", "correct horse"))
	_, err = b.createRecoveryCode("correct horse")
	assert.NoError(t, err)
	assert.NoError(t, b.setPassword("correct horse", ""))
	status, err = b.securityStatus()
	assert.NoError(t, err)
	assert.True(t, status.KeystoreUsed)
	assert.True(t, status.RecoveryCodeCreatedAt > 0)
}

func TestCreateRecoveryCodeReplacesTheCodeBefore(t *testing.T) {
	t.Parallel()
	b, keys := newTestInstall(t, &testSecretStore{})
	started := time.Now().Unix()
	first, err := b.createRecoveryCode("")
	assert.NoError(t, err)
	status, err := b.securityStatus()
	assert.NoError(t, err)
	assert.True(t, status.RecoveryCodeCreatedAt >= started && status.RecoveryCodeCreatedAt <= time.Now().Unix())

	second, err := b.createRecoveryCode("")
	assert.NoError(t, err)
	assert.NotEqual(t, first, second)
	assert.True(t, errors.Is(Recover(b.platform, first, ""), ErrWrongRecoveryCode), "only the latest code works")

	// With a password set it is asked for again, because the code opens everything the password does
	assert.NoError(t, b.setPassword("", "correct horse"))
	_, err = b.createRecoveryCode("")
	assert.True(t, errors.Is(err, ErrPasswordRequired))
	_, err = b.createRecoveryCode("wrong horse")
	assert.True(t, errors.Is(err, ErrWrongPassword))
	third, err := b.createRecoveryCode("correct horse")
	assert.NoError(t, err)
	assert.True(t, errors.Is(Recover(b.platform, second, ""), ErrWrongRecoveryCode))

	// Making a code changes nothing about how the install opens
	opened, err := openTestInstall(b, "correct horse")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))
	assert.NoError(t, Recover(b.platform, third, ""))
}

func TestAnUnprotectedInstallHasNoRecoveryCode(t *testing.T) {
	t.Parallel()
	b, _ := newTestInstall(t, nil)
	_, err := b.createRecoveryCode("")
	assert.True(t, errors.Is(err, ErrInstallUnwrapped))
	status, err := b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{}, status)
}

func TestRecoverAfterAForgottenPassword(t *testing.T) {
	t.Parallel()
	store := &testSecretStore{}
	b, keys := newTestInstall(t, store)
	assert.NoError(t, b.setPassword("", "correct horse"))
	code, err := b.createRecoveryCode("correct horse")
	assert.NoError(t, err)
	created, err := b.securityStatus()
	assert.NoError(t, err)

	assert.NoError(t, Recover(b.platform, code, "battery staple"))
	_, err = openTestInstall(b, "correct horse")
	assert.True(t, errors.Is(err, ErrWrongPassword))
	opened, err := openTestInstall(b, "battery staple")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys), "recovering wraps the same master key again, so nothing is lost")
	_, err = os.Stat(b.platform.ConfigDirectory + "/.pid")
	assert.True(t, errors.Is(err, os.ErrNotExist), "the instance lock is given back")

	// The code is the same one afterwards, and can be used again, this time for no password at all
	status, err := b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, created.RecoveryCodeCreatedAt, status.RecoveryCodeCreatedAt)
	assert.NoError(t, Recover(b.platform, code, ""))
	status, err = b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{KeystoreUsed: true, RecoveryCodeCreatedAt: created.RecoveryCodeCreatedAt}, status)
	opened, err = openTestInstall(b, "")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))
}

func TestRecoverAfterTheKeystoreLostItsSecret(t *testing.T) {
	t.Parallel()
	store := &testSecretStore{}
	b, keys := newTestInstall(t, store)
	code, err := b.createRecoveryCode("")
	assert.NoError(t, err)

	lost := store.secret
	store.secret = nil
	_, err = openTestInstall(b, "")
	assert.True(t, errors.Is(err, ErrKeystoreSecretMissing))

	assert.NoError(t, Recover(b.platform, code, ""))
	assert.Equal(t, storage.KeystoreSecretSize, len(store.secret))
	assert.NotEqual(t, lost, store.secret, "the keystore is given a new secret, as on a first run")
	opened, err := openTestInstall(b, "")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))
}

// A data folder moved to a device with no keystore opens with the recovery code and a password, or with the code
// alone, which leaves it unprotected
func TestRecoverOnADeviceWithNoKeystore(t *testing.T) {
	t.Parallel()
	b, keys := newTestInstall(t, &testSecretStore{})
	code, err := b.createRecoveryCode("")
	assert.NoError(t, err)
	b.platform.Secrets = nil
	_, err = openTestInstall(b, "")
	assert.True(t, errors.Is(err, ErrKeystoreSecretMissing))

	assert.NoError(t, Recover(b.platform, code, "correct horse"))
	status, err := b.securityStatus()
	assert.NoError(t, err)
	assert.False(t, status.KeystoreUsed)
	assert.True(t, status.PasswordSet)
	assert.True(t, status.RecoveryCodeCreatedAt > 0)
	opened, err := openTestInstall(b, "correct horse")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))

	assert.NoError(t, Recover(b.platform, code, ""))
	status, err = b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{}, status, "with nothing protecting the install the code is dropped")
	opened, err = openTestInstall(b, "")
	assert.NoError(t, err)
	assert.True(t, opened.Equal(keys))
	assert.True(t, errors.Is(Recover(b.platform, code, ""), ErrNoRecoveryCode))
}

func TestRecoverChangesNothingWithoutTheRightCode(t *testing.T) {
	t.Parallel()
	store := &testSecretStore{}
	b, _ := newTestInstall(t, store)
	assert.True(t, errors.Is(Recover(b.platform, "0000-0000-0000-0000-0000-0000-0000-0000", ""), ErrMistypedRecoveryCode))

	other, _, err := storage.NewRecoveryCode()
	assert.NoError(t, err)
	assert.True(t, errors.Is(Recover(b.platform, other, ""), ErrNoRecoveryCode), "an install that never had a code")

	code, err := b.createRecoveryCode("")
	assert.NoError(t, err)
	before, err := os.ReadFile(b.platform.ConfigDirectory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	secret := append([]byte{}, store.secret...)

	assert.True(t, errors.Is(Recover(b.platform, other, "correct horse"), ErrWrongRecoveryCode))
	mistyped := []byte(code)
	if mistyped[0] == '0' {
		mistyped[0] = '1'
	} else {
		mistyped[0] = '0'
	}
	assert.True(t, errors.Is(Recover(b.platform, string(mistyped), "correct horse"), ErrMistypedRecoveryCode))

	after, err := os.ReadFile(b.platform.ConfigDirectory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Equal(t, secret, store.secret, "the keystore secret the key file depends on is left alone")
	_, err = os.Stat(b.platform.ConfigDirectory + "/.pid")
	assert.True(t, errors.Is(err, os.ErrNotExist), "the instance lock is given back")

	assert.NoError(t, os.Remove(b.platform.ConfigDirectory+"/"+storage.KeyFileName))
	assert.True(t, errors.Is(Recover(b.platform, code, ""), ErrKeyFileMissing))
}

// A recovery code made while a roll is unfinished holds both master keys, and it keeps them after the roll is done,
// because nothing can seal its slot again.  Recovering with it brings the previous key back, and the next start
// finds nothing left to move.
func TestRecoverWithACodeFromBeforeTheRollFinished(t *testing.T) {
	t.Parallel()
	platform, kf, keys, rows := rollingTestInstall(t)
	databaseFile := platform.ConfigDirectory + "/bounce.db"
	b := &Bounce{platform: platform}
	code, err := b.createRecoveryCode("")
	assert.NoError(t, err)

	kf, keys, err = storage.Unlock(platform, databaseFile, "")
	assert.NoError(t, err)
	network := &rekeyTestnet{testnet: newTestnet()}
	rollMasterKey(kf, platform, []Network{network}, databaseFile, keys)
	assertRollFinished(t, platform, keys, rows)

	assert.NoError(t, Recover(platform, code, ""))
	kf, recovered, err := storage.Unlock(platform, databaseFile, "")
	assert.NoError(t, err)
	assert.True(t, recovered.Equal(keys))
	databaseKey, networkKey := rollMasterKey(kf, platform, []Network{network}, databaseFile, recovered)
	assert.Equal(t, masterKeySet{Master: keys.Master}.DatabaseKey(), databaseKey)
	assert.Equal(t, masterKeySet{Master: keys.Master}.NetworkKey(), networkKey)
	assertRollFinished(t, platform, keys, rows)
}

// A reset leaves nothing of the install behind but its log, and the start after it is a first run
func TestResetDeletesTheInstallAndTheNextStartIsAFirstRun(t *testing.T) {
	t.Parallel()
	b, keys := newTestInstall(t, &testSecretStore{})
	assert.NoError(t, b.setPassword("", "long forgotten"))
	directory := b.platform.ConfigDirectory
	assert.NoError(t, os.MkdirAll(directory+"/blobs", 0700))
	assert.NoError(t, os.MkdirAll(directory+"/tor/keys", 0700))
	kept := []string{"bounce-log-2026-11-24T10-00-00.000.txt", "bounce-log.txt"}
	deleted := []string{"bounce.db", "bounce.db-wal", "keystore.bin", "messageStore.cache", "blobs/attachment", "tor/keys/private_key"}
	for _, name := range append(kept, deleted...) {
		assert.NoError(t, os.WriteFile(directory+"/"+name, []byte("kept on this device"), 0600))
	}

	assert.NoError(t, Reset(b.platform))

	entries, err := os.ReadDir(directory)
	assert.NoError(t, err)
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.Equal(t, append([]string{"blobs"}, kept...), names, "the lock is released as well")
	blobs, err := os.ReadDir(directory + "/blobs")
	assert.NoError(t, err)
	assert.Equal(t, 0, len(blobs))

	fresh, err := openTestInstall(b, "")
	assert.NoError(t, err)
	assert.False(t, fresh.Equal(keys), "the new install has a master key of its own")
	status, err := b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{KeystoreUsed: true}, status)
}

// The install a reset is for may have lost its key file, which is one of the ways it comes to need one
func TestResetWorksOnAnInstallWithNoKeyFile(t *testing.T) {
	t.Parallel()
	platform := Platform{ConfigDirectory: t.TempDir()}
	databaseFile := platform.ConfigDirectory + "/bounce.db"
	keyedTestDatabase(t, databaseFile, make([]byte, 64))
	_, _, err := storage.Unlock(platform, databaseFile, "")
	assert.True(t, errors.Is(err, ErrKeyFileMissing))

	assert.NoError(t, Reset(platform))
	_, _, err = storage.Unlock(platform, databaseFile, "")
	assert.NoError(t, err)
}
