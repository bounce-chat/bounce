package chat

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat/internal/storage"
)

// keyedTestDatabase writes an encrypted database under the given key the way a running install has one: in
// write-ahead mode, with everything folded into the file.  It returns the number of rows the database holds.
func keyedTestDatabase(t *testing.T, databaseFile string, databaseKey []byte) int {
	t.Helper()
	database, err := sql.Open("sqlite3", databaseFile+"?_journal_mode=WAL&_busy_timeout=10000&_txlock=immediate&_key="+storage.SQLCipherKey(databaseKey))
	assert.NoError(t, err)
	database.SetMaxOpenConns(1)

	_, err = database.Exec("CREATE TABLE messages (id INTEGER PRIMARY KEY, text TEXT)")
	assert.NoError(t, err)
	_, err = database.Exec("CREATE INDEX messages_text ON messages (text)")
	assert.NoError(t, err)
	rows := 500
	for i := 0; i < rows; i++ {
		_, err = database.Exec("INSERT INTO messages (text) VALUES (?)", fmt.Sprintf("%s-%d", plaintextTestMarker, i))
		assert.NoError(t, err)
	}
	assert.NoError(t, database.Close())
	return rows
}

func databaseOpensUnder(databaseFile string, databaseKey []byte) bool {
	database, err := sql.Open("sqlite3", databaseFile+"?_key="+storage.SQLCipherKey(databaseKey))
	if err != nil {
		return false
	}
	defer database.Close()
	var objects int
	return database.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&objects) == nil
}

// A rekeyTestnet is the test network with a Rekey that records what it was asked for and can be made to fail
type rekeyTestnet struct {
	*testnet
	failure     error
	calls       int
	previousKey []byte
	key         []byte
}

func (n *rekeyTestnet) Rekey(_ string, previousKey []byte, key []byte) error {
	n.calls++
	n.previousKey = previousKey
	n.key = key
	return n.failure
}

// A countingSecretStore refuses every secret and counts how often it was asked to keep one
type countingSecretStore struct {
	asked int
}

func (s *countingSecretStore) Get() ([]byte, error) {
	return nil, ErrSecretNotFound
}

func (s *countingSecretStore) Store(secret []byte) error {
	s.asked++
	return errors.New("the keyring is locked")
}

// rollingTestInstall makes an install whose roll has been started and nothing more: its key file holds a new master
// key beside the previous one, and its database is still under the previous one.  The key file comes back opened.
func rollingTestInstall(t *testing.T) (Platform, *keyFile, masterKeySet, int) {
	t.Helper()
	platform := Platform{ConfigDirectory: t.TempDir(), Secrets: &testSecretStore{}}
	keys := masterKeySet{Master: randomTestBytes(storage.MasterKeySize), Previous: randomTestBytes(storage.MasterKeySize)}
	rows := keyedTestDatabase(t, platform.ConfigDirectory+"/bounce.db", masterKeySet{Master: keys.Previous}.DatabaseKey())

	keystoreSecret := storage.NewKeystoreSecret(platform.Secrets)
	kf := &keyFile{Version: keyFileVersion}
	assert.NoError(t, kf.WrapWith(keystoreSecret, ""))
	assert.NoError(t, kf.Save(platform.ConfigDirectory, keys))
	return platform, kf, keys, rows
}

// assertRollFinished checks that an install is on the new master key alone: the database opens under its key and no
// longer under the previous one, and the key file has let the previous one go
func assertRollFinished(t *testing.T, platform Platform, keys masterKeySet, rows int) {
	t.Helper()
	databaseFile := platform.ConfigDirectory + "/bounce.db"
	rolled := masterKeySet{Master: keys.Master}
	assertDatabaseEncrypted(t, platform.ConfigDirectory, databaseFile, rolled.DatabaseKey(), rows)
	assert.False(t, databaseOpensUnder(databaseFile, masterKeySet{Master: keys.Previous}.DatabaseKey()), "the previous key still opens the database")

	_, saved, err := storage.Unlock(platform, databaseFile, "")
	assert.NoError(t, err)
	assert.True(t, saved.Equal(rolled), "the key file still holds the previous master key")
}

func TestAnUnprotectedInstallMovesOntoTheKeystoreWithANewMasterKey(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	databaseFile := directory + "/bounce.db"
	_, unprotected, err := storage.Unlock(Platform{ConfigDirectory: directory}, databaseFile, "")
	assert.NoError(t, err)
	rows := keyedTestDatabase(t, databaseFile, unprotected.DatabaseKey())

	// The next start finds a keystore that works
	store := &testSecretStore{}
	platform := Platform{ConfigDirectory: directory, Secrets: store}
	kf, keys, err := storage.Unlock(platform, databaseFile, "")
	assert.NoError(t, err)
	assert.False(t, kf.Wrapped())
	kf, keys = storage.AddKeystore(kf, platform, "", keys)
	assert.True(t, kf.KeystoreUsed)
	assert.False(t, kf.PasswordUsed)
	assert.Equal(t, unprotected.Master, keys.Previous, "the key the data is under is kept until it has been replaced")
	assert.Equal(t, storage.MasterKeySize, len(keys.Master))
	assert.NotEqual(t, unprotected.Master, keys.Master)

	// What was saved is what was returned, and the old master key is no longer readable in the file
	stored, err := os.ReadFile(directory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	assert.False(t, bytes.Contains(stored, unprotected.Master))
	_, saved, err := storage.Unlock(platform, databaseFile, "")
	assert.NoError(t, err)
	assert.True(t, saved.Equal(keys))
	assert.Equal(t, storage.KeystoreCheckValue(store.secret), kf.KeystoreCheck)

	network := &rekeyTestnet{testnet: newTestnet()}
	databaseKey, networkKey := rollMasterKey(kf, platform, []Network{network}, databaseFile, keys)
	rolled := masterKeySet{Master: keys.Master}
	assert.Equal(t, rolled.DatabaseKey(), databaseKey)
	assert.Equal(t, rolled.NetworkKey(), networkKey)
	assert.Equal(t, 1, network.calls)
	assert.Equal(t, unprotected.NetworkKey(), network.previousKey)
	assert.Equal(t, rolled.NetworkKey(), network.key)
	assertRollFinished(t, platform, keys, rows)
}

func TestAPasswordProtectedInstallGainsTheKeystoreAndKeepsItsMasterKey(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	databaseFile := directory + "/bounce.db"
	keys := savedTestKeyFile(t, directory, nil, "correct horse")
	noKeystore := &Bounce{platform: Platform{ConfigDirectory: directory}}
	code, err := noKeystore.createRecoveryCode("correct horse")
	assert.NoError(t, err)

	store := &testSecretStore{}
	platform := Platform{ConfigDirectory: directory, Secrets: store}
	kf, opened, err := storage.Unlock(platform, databaseFile, "correct horse")
	assert.NoError(t, err)
	kf, upgraded := storage.AddKeystore(kf, platform, "correct horse", opened)
	assert.True(t, kf.KeystoreUsed)
	assert.True(t, kf.PasswordUsed)
	assert.True(t, upgraded.Equal(keys), "a key file that needed a password was never readable alone, so its master key stays")

	// Both are needed from now on
	_, _, err = storage.Unlock(platform, databaseFile, "")
	assert.True(t, errors.Is(err, ErrPasswordRequired))
	_, again, err := storage.Unlock(platform, databaseFile, "correct horse")
	assert.NoError(t, err)
	assert.True(t, again.Equal(keys))
	_, _, err = storage.Unlock(Platform{ConfigDirectory: directory}, databaseFile, "correct horse")
	assert.True(t, errors.Is(err, ErrKeystoreSecretMissing))

	// The recovery code made before still opens it
	recoverySecret, err := storage.ParseRecoveryCode(code)
	assert.NoError(t, err)
	recovered, err := kf.OpenRecovery(recoverySecret)
	assert.NoError(t, err)
	assert.True(t, recovered.Equal(keys))
}

func TestAnInstallIsLeftAsItIsWhenTheKeystoreCannotBeAdded(t *testing.T) {
	t.Parallel()
	stores := map[string]SecretStore{
		"no keystore":           nil,
		"an unreachable one":    &testSecretStore{unavailable: errors.New("the keyring is locked")},
		"one that loses things": &forgetfulSecretStore{},
	}
	for name, store := range stores {
		t.Run(name, func(t *testing.T) {
			platform := Platform{ConfigDirectory: t.TempDir(), Secrets: store}
			_, _, err := storage.Unlock(platform, platform.ConfigDirectory+"/bounce.db", "")
			assert.NoError(t, err)
			before, err := os.ReadFile(platform.ConfigDirectory + "/" + storage.KeyFileName)
			assert.NoError(t, err)

			// A later start, which is when the keystore is tried again
			kf, keys, err := storage.Unlock(platform, platform.ConfigDirectory+"/bounce.db", "")
			assert.NoError(t, err)
			after, afterKeys := storage.AddKeystore(kf, platform, "", keys)
			assert.True(t, after == kf)
			assert.True(t, afterKeys.Equal(keys))
			assert.False(t, after.Wrapped())
			stored, err := os.ReadFile(platform.ConfigDirectory + "/" + storage.KeyFileName)
			assert.NoError(t, err)
			assert.Equal(t, before, stored)
		})
	}

	t.Run("a first run, which has just asked", func(t *testing.T) {
		store := &countingSecretStore{}
		platform := Platform{ConfigDirectory: t.TempDir(), Secrets: store}
		kf, keys, err := storage.Unlock(platform, platform.ConfigDirectory+"/bounce.db", "")
		assert.NoError(t, err)
		assert.Equal(t, 1, store.asked)
		storage.AddKeystore(kf, platform, "", keys)
		assert.Equal(t, 1, store.asked, "a keystore that has just refused is not asked again in the same start")

		kf, keys, err = storage.Unlock(platform, platform.ConfigDirectory+"/bounce.db", "")
		assert.NoError(t, err)
		storage.AddKeystore(kf, platform, "", keys)
		assert.Equal(t, 2, store.asked, "the next start asks again")
	})

	t.Run("an install that already uses it", func(t *testing.T) {
		store := &testSecretStore{}
		platform := Platform{ConfigDirectory: t.TempDir(), Secrets: store}
		kf, keys, err := storage.Unlock(platform, platform.ConfigDirectory+"/bounce.db", "")
		assert.NoError(t, err)
		secret := append([]byte{}, store.secret...)

		after, afterKeys := storage.AddKeystore(kf, platform, "", keys)
		assert.True(t, after == kf)
		assert.True(t, afterKeys.Equal(keys))
		assert.Equal(t, secret, store.secret, "the secret the key file depends on is not replaced")
	})

	t.Run("a key file that cannot be saved", func(t *testing.T) {
		directory := t.TempDir()
		_, _, err := storage.Unlock(Platform{ConfigDirectory: directory}, directory+"/bounce.db", "")
		assert.NoError(t, err)
		before, err := os.ReadFile(directory + "/" + storage.KeyFileName)
		assert.NoError(t, err)
		assert.NoError(t, os.Mkdir(directory+"/"+storage.KeyFileName+".tmp", 0700))
		assert.NoError(t, os.WriteFile(directory+"/"+storage.KeyFileName+".tmp/occupied", []byte{}, 0600))

		store := &testSecretStore{}
		platform := Platform{ConfigDirectory: directory, Secrets: store}
		kf, keys, err := storage.Unlock(platform, directory+"/bounce.db", "")
		assert.NoError(t, err)
		after, afterKeys := storage.AddKeystore(kf, platform, "", keys)
		assert.Equal(t, storage.KeystoreSecretSize, len(store.secret), "the keystore worked, and it was the save that failed")
		assert.True(t, after == kf)
		assert.False(t, after.Wrapped(), "the opened key file still describes what is on disk")
		assert.True(t, afterKeys.Equal(keys), "no roll is started for a key file that was not saved")
		stored, err := os.ReadFile(directory + "/" + storage.KeyFileName)
		assert.NoError(t, err)
		assert.Equal(t, before, stored)
	})

	t.Run("an unprotected install whose last roll is unfinished", func(t *testing.T) {
		directory := t.TempDir()
		keys := masterKeySet{Master: randomTestBytes(storage.MasterKeySize), Previous: randomTestBytes(storage.MasterKeySize)}
		kf := &keyFile{Version: keyFileVersion}
		assert.NoError(t, kf.WrapWith(nil, ""))
		assert.NoError(t, kf.Save(directory, keys))

		store := &testSecretStore{}
		after, afterKeys := storage.AddKeystore(kf, Platform{ConfigDirectory: directory, Secrets: store}, "", keys)
		assert.True(t, after == kf)
		assert.True(t, afterKeys.Equal(keys))
		assert.Equal(t, 0, len(store.secret), "the keystore is not touched until the roll in progress is done")
	})
}

// A roll can be interrupted after any of its steps, and the key file holds both master keys until the last one.  The
// next start has to finish it from wherever it stopped, without redoing what would now fail.
func TestRollIsPickedUpFromWhereverItStopped(t *testing.T) {
	t.Parallel()
	t.Run("before anything was done", func(t *testing.T) {
		platform, kf, keys, rows := rollingTestInstall(t)
		network := &rekeyTestnet{testnet: newTestnet()}
		rollMasterKey(kf, platform, []Network{network}, platform.ConfigDirectory+"/bounce.db", keys)
		assert.Equal(t, 1, network.calls)
		assertRollFinished(t, platform, keys, rows)
	})

	t.Run("after the database", func(t *testing.T) {
		platform, kf, keys, rows := rollingTestInstall(t)
		databaseFile := platform.ConfigDirectory + "/bounce.db"
		assert.NoError(t, storage.RekeyDatabase(databaseFile, masterKeySet{Master: keys.Previous}.DatabaseKey(), masterKeySet{Master: keys.Master}.DatabaseKey()))

		network := &rekeyTestnet{testnet: newTestnet()}
		databaseKey, _ := rollMasterKey(kf, platform, []Network{network}, databaseFile, keys)
		assert.Equal(t, masterKeySet{Master: keys.Master}.DatabaseKey(), databaseKey)
		assert.Equal(t, 1, network.calls)
		assertRollFinished(t, platform, keys, rows)
	})

	// The rekey commits into the write-ahead log, and until the log is folded in the database file alone is still
	// under the previous key
	t.Run("after the rekey, before its log was folded in", func(t *testing.T) {
		platform, kf, keys, rows := rollingTestInstall(t)
		databaseFile := platform.ConfigDirectory + "/bounce.db"
		previousKey := masterKeySet{Master: keys.Previous}.DatabaseKey()
		key := masterKeySet{Master: keys.Master}.DatabaseKey()

		database, err := sql.Open("sqlite3", databaseFile+"?_busy_timeout=10000&_key="+storage.SQLCipherKey(previousKey))
		assert.NoError(t, err)
		database.SetMaxOpenConns(1)
		var answer string
		assert.NoError(t, database.QueryRow(`PRAGMA rekey = "`+storage.SQLCipherKey(key)+`"`).Scan(&answer))
		assert.Equal(t, "ok", answer)

		// Copied while the connection is open, as a process that was killed here leaves the files
		interrupted := Platform{ConfigDirectory: t.TempDir(), Secrets: platform.Secrets}
		for _, name := range []string{"bounce.db", "bounce.db-wal", "bounce.db-shm", storage.KeyFileName} {
			content, err := os.ReadFile(platform.ConfigDirectory + "/" + name)
			assert.NoError(t, err)
			assert.NoError(t, os.WriteFile(interrupted.ConfigDirectory+"/"+name, content, 0600))
		}
		assert.NoError(t, database.Close())
		wal, err := os.Stat(interrupted.ConfigDirectory + "/bounce.db-wal")
		assert.NoError(t, err)
		assert.True(t, wal.Size() > 0, "the interrupted install has its rekeyed pages in the log only")

		network := &rekeyTestnet{testnet: newTestnet()}
		rollMasterKey(kf, interrupted, []Network{network}, interrupted.ConfigDirectory+"/bounce.db", keys)
		assertRollFinished(t, interrupted, keys, rows)
	})

	t.Run("after the network identity", func(t *testing.T) {
		platform, kf, keys, rows := rollingTestInstall(t)
		databaseFile := platform.ConfigDirectory + "/bounce.db"
		assert.NoError(t, storage.RekeyDatabase(databaseFile, masterKeySet{Master: keys.Previous}.DatabaseKey(), masterKeySet{Master: keys.Master}.DatabaseKey()))

		// The transport is asked again, which it has to put up with, and nothing is redone to the database
		network := &rekeyTestnet{testnet: newTestnet()}
		rollMasterKey(kf, platform, []Network{network}, databaseFile, keys)
		assert.Equal(t, 1, network.calls)
		assertRollFinished(t, platform, keys, rows)
	})

	t.Run("with no database yet", func(t *testing.T) {
		platform := Platform{ConfigDirectory: t.TempDir()}
		keys := masterKeySet{Master: randomTestBytes(storage.MasterKeySize), Previous: randomTestBytes(storage.MasterKeySize)}
		kf := &keyFile{Version: keyFileVersion}
		assert.NoError(t, kf.WrapWith(nil, "correct horse"))
		assert.NoError(t, kf.Save(platform.ConfigDirectory, keys))

		databaseKey, _ := rollMasterKey(kf, platform, []Network{&rekeyTestnet{testnet: newTestnet()}}, platform.ConfigDirectory+"/bounce.db", keys)
		assert.Equal(t, masterKeySet{Master: keys.Master}.DatabaseKey(), databaseKey)
		_, saved, err := storage.Unlock(platform, platform.ConfigDirectory+"/bounce.db", "correct horse")
		assert.NoError(t, err)
		assert.True(t, saved.Equal(masterKeySet{Master: keys.Master}))
	})
}

// A step that fails must leave the install running on whatever its files are really under, and the roll to be tried
// again
func TestRollThatFailsIsLeftUnfinished(t *testing.T) {
	t.Parallel()
	t.Run("the database", func(t *testing.T) {
		platform, kf, keys, _ := rollingTestInstall(t)
		databaseFile := platform.ConfigDirectory + "/bounce.db"
		previous := masterKeySet{Master: keys.Previous}

		// A database under neither key cannot be moved, which stands in for a rekey that failed
		good, err := os.ReadFile(databaseFile)
		assert.NoError(t, err)
		assert.NoError(t, os.Remove(databaseFile))
		keyedTestDatabase(t, databaseFile, randomTestBytes(storage.MasterKeySize))
		unusable, err := os.ReadFile(databaseFile)
		assert.NoError(t, err)

		network := &rekeyTestnet{testnet: newTestnet()}
		databaseKey, networkKey := rollMasterKey(kf, platform, []Network{network}, databaseFile, keys)
		assert.Equal(t, previous.DatabaseKey(), databaseKey)
		assert.Equal(t, previous.NetworkKey(), networkKey)
		assert.Equal(t, 0, network.calls, "the network identity is not moved ahead of the database")
		after, err := os.ReadFile(databaseFile)
		assert.NoError(t, err)
		assert.Equal(t, unusable, after)
		_, saved, err := storage.Unlock(platform, databaseFile, "")
		assert.NoError(t, err)
		assert.True(t, saved.Equal(keys), "the key file keeps both master keys")

		// With the database it expects back in place, the next start finishes
		assert.NoError(t, os.WriteFile(databaseFile, good, 0600))
		kf, saved, err = storage.Unlock(platform, databaseFile, "")
		assert.NoError(t, err)
		rollMasterKey(kf, platform, []Network{network}, databaseFile, saved)
		assert.True(t, databaseOpensUnder(databaseFile, masterKeySet{Master: keys.Master}.DatabaseKey()))
	})

	t.Run("the network identity", func(t *testing.T) {
		platform, kf, keys, rows := rollingTestInstall(t)
		databaseFile := platform.ConfigDirectory + "/bounce.db"
		rolled := masterKeySet{Master: keys.Master}
		previous := masterKeySet{Master: keys.Previous}

		network := &rekeyTestnet{testnet: newTestnet(), failure: errors.New("the disk is full")}
		databaseKey, networkKey := rollMasterKey(kf, platform, []Network{network}, databaseFile, keys)
		assert.Equal(t, rolled.DatabaseKey(), databaseKey, "the database was moved and is opened under its new key")
		assert.Equal(t, previous.NetworkKey(), networkKey, "the identity was not and is loaded under its old one")
		kf, saved, err := storage.Unlock(platform, databaseFile, "")
		assert.NoError(t, err)
		assert.True(t, saved.Equal(keys), "the key file keeps both master keys")

		network.failure = nil
		databaseKey, networkKey = rollMasterKey(kf, platform, []Network{network}, databaseFile, saved)
		assert.Equal(t, rolled.DatabaseKey(), databaseKey)
		assert.Equal(t, rolled.NetworkKey(), networkKey)
		assertRollFinished(t, platform, keys, rows)
	})

	t.Run("the key file", func(t *testing.T) {
		platform, kf, keys, rows := rollingTestInstall(t)
		databaseFile := platform.ConfigDirectory + "/bounce.db"
		rolled := masterKeySet{Master: keys.Master}
		occupied := platform.ConfigDirectory + "/" + storage.KeyFileName + ".tmp"
		assert.NoError(t, os.Mkdir(occupied, 0700))
		assert.NoError(t, os.WriteFile(occupied+"/occupied", []byte{}, 0600))

		// Everything is under the new key by then, so those are the keys to run on
		network := &rekeyTestnet{testnet: newTestnet()}
		databaseKey, networkKey := rollMasterKey(kf, platform, []Network{network}, databaseFile, keys)
		assert.Equal(t, rolled.DatabaseKey(), databaseKey)
		assert.Equal(t, rolled.NetworkKey(), networkKey)
		kf, saved, err := storage.Unlock(platform, databaseFile, "")
		assert.NoError(t, err)
		assert.True(t, saved.Equal(keys), "the key file on disk still holds both")

		assert.NoError(t, os.RemoveAll(occupied))
		rollMasterKey(kf, platform, []Network{network}, databaseFile, saved)
		assertRollFinished(t, platform, keys, rows)
	})
}

func TestRekeyDatabaseLeavesAloneWhatIsNotItsToMove(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	databaseFile := directory + "/bounce.db"
	previousKey := randomTestBytes(storage.MasterKeySize)
	key := randomTestBytes(storage.MasterKeySize)

	assert.NoError(t, storage.RekeyDatabase(databaseFile, previousKey, key), "a database that does not exist yet")
	_, err := os.Stat(databaseFile)
	assert.True(t, errors.Is(err, os.ErrNotExist), "and it is not created")

	rows := keyedTestDatabase(t, databaseFile, previousKey)
	assert.NoError(t, storage.RekeyDatabase(databaseFile, previousKey, key))
	assertDatabaseEncrypted(t, directory, databaseFile, key, rows)
	assert.False(t, databaseOpensUnder(databaseFile, previousKey))

	// Asked again, with the database already where it should be
	before, err := os.ReadFile(databaseFile)
	assert.NoError(t, err)
	assert.NoError(t, storage.RekeyDatabase(databaseFile, previousKey, key))
	after, err := os.ReadFile(databaseFile)
	assert.NoError(t, err)
	assert.Equal(t, before, after)

	assert.Error(t, storage.RekeyDatabase(databaseFile, randomTestBytes(storage.MasterKeySize), randomTestBytes(storage.MasterKeySize)), "a database under neither key")
	after, err = os.ReadFile(databaseFile)
	assert.NoError(t, err)
	assert.Equal(t, before, after)
}

// The first password on an unprotected install is set while the engine has the database open, so the master key it
// schedules is only put to use at the next start
func TestAFirstPasswordReplacesTheMasterKeyAtTheNextStart(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	databaseFile := directory + "/bounce.db"
	platform := Platform{ConfigDirectory: directory}
	_, unprotected, err := storage.Unlock(platform, databaseFile, "")
	assert.NoError(t, err)
	rows := keyedTestDatabase(t, databaseFile, unprotected.DatabaseKey())
	b := &Bounce{platform: platform}
	assert.NoError(t, b.setPassword("", "correct horse"))
	assert.True(t, databaseOpensUnder(databaseFile, unprotected.DatabaseKey()), "nothing is encrypted again while the engine runs")

	// The next start
	kf, keys, err := storage.Unlock(platform, databaseFile, "correct horse")
	assert.NoError(t, err)
	assert.Equal(t, unprotected.Master, keys.Previous)
	kf, keys = storage.AddKeystore(kf, platform, "correct horse", keys)
	rollMasterKey(kf, platform, []Network{&rekeyTestnet{testnet: newTestnet()}}, databaseFile, keys)

	rolled := masterKeySet{Master: keys.Master}
	assertDatabaseEncrypted(t, directory, databaseFile, rolled.DatabaseKey(), rows)
	assert.False(t, databaseOpensUnder(databaseFile, unprotected.DatabaseKey()), "the key that was on disk in the clear opens nothing now")
	_, saved, err := storage.Unlock(platform, databaseFile, "correct horse")
	assert.NoError(t, err)
	assert.True(t, saved.Equal(rolled))
}

// An install that is unprotected again while its roll is unfinished has nowhere to keep a third master key, so a
// password has to wait for the next start
func TestASecondRollWaitsForTheFirst(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	databaseFile := directory + "/bounce.db"
	platform := Platform{ConfigDirectory: directory}
	_, _, err := storage.Unlock(platform, databaseFile, "")
	assert.NoError(t, err)
	b := &Bounce{platform: platform}

	assert.NoError(t, b.setPassword("", "correct horse"))
	assert.NoError(t, b.setPassword("correct horse", ""))
	before, err := os.ReadFile(directory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	assert.True(t, errors.Is(b.setPassword("", "battery staple"), ErrRollUnfinished))
	after, err := os.ReadFile(directory + "/" + storage.KeyFileName)
	assert.NoError(t, err)
	assert.Equal(t, before, after)

	// The next start finishes the roll, and then the password can be set
	kf, keys, err := storage.Unlock(platform, databaseFile, "")
	assert.NoError(t, err)
	rollMasterKey(kf, platform, []Network{&rekeyTestnet{testnet: newTestnet()}}, databaseFile, keys)
	assert.NoError(t, b.setPassword("", "battery staple"))
	_, keys, err = storage.Unlock(platform, databaseFile, "battery staple")
	assert.NoError(t, err)
	assert.Equal(t, storage.MasterKeySize, len(keys.Previous))
}

func TestOpenReplacesTheMasterKeyBeforeItOpensTheDatabase(t *testing.T) {
	t.Parallel()
	// Not t.TempDir(): the shared log file stays open in a test binary, and Windows
	// cannot remove a directory that holds open files
	directory := os.TempDir() + "/bounce-test-" + NewID().String()
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	assert.NoError(t, os.MkdirAll(directory+"/blobs", 0700))
	databaseFile := directory + "/bounce.db"
	_, unprotected, err := storage.Unlock(Platform{ConfigDirectory: directory}, databaseFile, "")
	assert.NoError(t, err)
	rows := keyedTestDatabase(t, databaseFile, unprotected.DatabaseKey())

	// This start finds a keystore that works
	store := &testSecretStore{}
	network := &rekeyTestnet{testnet: newTestnet()}
	engine, err := Open([]Network{network}, Platform{ConfigDirectory: directory, Secrets: store}, "")
	assert.NoError(t, err)
	t.Cleanup(engine.Shutdown)
	b := engine.(*Bounce)

	status, err := b.securityStatus()
	assert.NoError(t, err)
	assert.Equal(t, SecurityStatus{KeystoreUsed: true}, status)
	kf, err := storage.ReadKeyFile(directory)
	assert.NoError(t, err)
	keys, err := kf.OpenPrimary(store.secret, "")
	assert.NoError(t, err)
	assert.Equal(t, 0, len(keys.Previous), "the roll was finished in the same start")
	assert.NotEqual(t, unprotected.Master, keys.Master)
	assert.Equal(t, 1, network.calls)
	assert.Equal(t, unprotected.NetworkKey(), network.previousKey)
	assert.Equal(t, keys.NetworkKey(), network.key)

	// The engine is running on the database it had, under the new key
	var count int
	assert.NoError(t, b.database.Raw("SELECT count(*) FROM messages WHERE text LIKE ?", plaintextTestMarker+"%").Scan(&count).Error)
	assert.Equal(t, rows, count)
	assert.False(t, databaseOpensUnder(databaseFile, unprotected.DatabaseKey()))
}
