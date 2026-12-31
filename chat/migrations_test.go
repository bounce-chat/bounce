package chat

import (
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat/internal/storage"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMigrationRegistriesAreStrictlySequential(t *testing.T) {
	t.Parallel()
	checkStorage := func(label string, list []storageMigration) {
		for i, m := range list {
			assert.Equal(t, uint32(i+1), m.version, "%s[%d] version", label, i)
			assert.NotEqual(t, "", m.name, "%s[%d] name", label, i)
			assert.True(t, m.run != nil, "%s[%d] run", label, i)
		}
	}
	checkDatabase := func(label string, list []databaseMigration) {
		for i, m := range list {
			assert.Equal(t, uint32(i+1), m.version, "%s[%d] version", label, i)
			assert.NotEqual(t, "", m.name, "%s[%d] name", label, i)
			assert.True(t, m.run != nil, "%s[%d] run", label, i)
		}
	}
	checkEngine := func(label string, list []engineMigration) {
		for i, m := range list {
			assert.Equal(t, uint32(i+1), m.version, "%s[%d] version", label, i)
			assert.NotEqual(t, "", m.name, "%s[%d] name", label, i)
			assert.True(t, m.run != nil, "%s[%d] run", label, i)
		}
	}

	checkStorage("storageMigrations", storageMigrations)
	checkDatabase("databaseMigrations", databaseMigrations)
	checkEngine("engineMigrations", engineMigrations)
	checkStorage("encryptedStorageMigrations", encryptedStorageMigrations)
	checkDatabase("encryptedDatabaseMigrations", encryptedDatabaseMigrations)
	checkEngine("encryptedEngineMigrations", encryptedEngineMigrations)
}

func TestStorageMigrationsFreshIncrementalCrashRetryAndDowngrade(t *testing.T) {
	t.Parallel()

	// 1. Fresh install stamps latest without running any historical steps.
	freshDir := t.TempDir()
	ran := []uint32{}
	list := []storageMigration{
		{version: 1, name: "step-one", run: func(ctx *storageMigrationContext) error { ran = append(ran, 1); return nil }},
		{version: 2, name: "step-two", run: func(ctx *storageMigrationContext) error { ran = append(ran, 2); return nil }},
	}
	ctx := &storageMigrationContext{platform: Platform{ConfigDirectory: freshDir}}
	assert.NoError(t, runStorageMigrations(ctx, list, true))
	assert.Equal(t, 0, len(ran))
	ver, exists, err := readStorageVersion(freshDir)
	assert.NoError(t, err)
	assert.True(t, exists)
	assert.Equal(t, uint32(2), ver)

	// 2. Existing install with failure at step 2 leaves version at 1; retry resumes at step 2.
	existingDir := t.TempDir()
	failStep2 := true
	ran = nil
	resumable := []storageMigration{
		{version: 1, name: "step-one", run: func(ctx *storageMigrationContext) error { ran = append(ran, 1); return nil }},
		{version: 2, name: "step-two", run: func(ctx *storageMigrationContext) error {
			ran = append(ran, 2)
			if failStep2 {
				return errors.New("simulated crash")
			}
			return nil
		}},
		{version: 3, name: "step-three", run: func(ctx *storageMigrationContext) error { ran = append(ran, 3); return nil }},
	}
	ctx = &storageMigrationContext{platform: Platform{ConfigDirectory: existingDir}}
	err = runStorageMigrations(ctx, resumable, false)
	assert.Error(t, err)
	assert.Equal(t, []uint32{1, 2}, ran)
	ver, exists, err = readStorageVersion(existingDir)
	assert.NoError(t, err)
	assert.True(t, exists)
	assert.Equal(t, uint32(1), ver)

	failStep2 = false
	ran = nil
	assert.NoError(t, runStorageMigrations(ctx, resumable, false))
	assert.Equal(t, []uint32{2, 3}, ran)
	ver, _, err = readStorageVersion(existingDir)
	assert.NoError(t, err)
	assert.Equal(t, uint32(3), ver)

	// 3. Re-running at latest is a no-op.
	ran = nil
	assert.NoError(t, runStorageMigrations(ctx, resumable, false))
	assert.Equal(t, 0, len(ran))

	// 4. Downgrade (stored > latest) returns ErrInstallTooNew without touching disk.
	assert.NoError(t, writeStorageVersion(existingDir, 4))
	err = runStorageMigrations(ctx, resumable, false)
	assert.True(t, errors.Is(err, ErrInstallTooNew))
	ver, _, err = readStorageVersion(existingDir)
	assert.NoError(t, err)
	assert.Equal(t, uint32(4), ver)

	// 5. Damaged storage.version returns ErrStorageVersionDamaged.
	assert.NoError(t, os.WriteFile(existingDir+"/"+storageVersionFileName, []byte("not-a-number\n"), 0600))
	err = runStorageMigrations(ctx, resumable, false)
	assert.True(t, errors.Is(err, ErrStorageVersionDamaged))
}

func TestDatabaseMigrationsAtomicRollbackResumeAndDowngrade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := dir + "/mig.db"
	dbKey := randomTestBytes(masterKeySize)
	db, err := sql.Open("sqlite3", dbPath+"?_key="+storage.SQLCipherKey(dbKey))
	assert.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })

	failStep2 := true
	list := []databaseMigration{
		{
			version: 1,
			name:    "create-items",
			run: func(tx *sql.Tx) error {
				_, err := tx.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT)")
				return err
			},
		},
		{
			version: 2,
			name:    "insert-and-fail-once",
			run: func(tx *sql.Tx) error {
				if _, err := tx.Exec("INSERT INTO items (id, name) VALUES (1, 'rolled-back')"); err != nil {
					return err
				}
				if failStep2 {
					return errors.New("boom")
				}
				return nil
			},
		},
	}

	// Step 1 commits; step 2 fails and rolls back both the INSERT and PRAGMA user_version.
	err = runDatabaseMigrations(db, list)
	assert.Error(t, err)
	ver, err := readDatabaseUserVersion(db)
	assert.NoError(t, err)
	assert.Equal(t, uint32(1), ver)
	var count int
	assert.NoError(t, db.QueryRow("SELECT count(*) FROM items").Scan(&count))
	assert.Equal(t, 0, count, "failed step 2 must roll back its SQL changes")

	// Retry succeeds and bumps user_version to 2.
	failStep2 = false
	assert.NoError(t, runDatabaseMigrations(db, list))
	ver, err = readDatabaseUserVersion(db)
	assert.NoError(t, err)
	assert.Equal(t, uint32(2), ver)
	assert.NoError(t, db.QueryRow("SELECT count(*) FROM items").Scan(&count))
	assert.Equal(t, 1, count)

	// Downgrade check catches user_version > latest.
	assert.NoError(t, stampDatabaseMigrationVersion(db, 3))
	err = checkDowngradeBeforeMigrate(db, list, nil)
	assert.True(t, errors.Is(err, ErrInstallTooNew))

	// Downgrade check also catches engine_migrations > latest before AutoMigrate runs.
	assert.NoError(t, stampDatabaseMigrationVersion(db, 2))
	assert.NoError(t, writeEngineMigrationVersion(db, 5))
	err = checkDowngradeBeforeMigrate(db, list, nil)
	assert.True(t, errors.Is(err, ErrInstallTooNew))
}

func TestEngineMigrationsFreshIncrementalFailureRetryAndDowngrade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := dir + "/eng.db"
	dbKey := randomTestBytes(masterKeySize)
	gormDB, err := gorm.Open(sqlite.Open(dbPath+"?_key="+storage.SQLCipherKey(dbKey)), &gorm.Config{})
	assert.NoError(t, err)
	sqlDB, err := gormDB.DB()
	assert.NoError(t, err)
	t.Cleanup(func() { sqlDB.Close() })
	b := &Bounce{database: gormDB}

	// Fresh DB stamps latest without running steps.
	ran := []uint32{}
	list := []engineMigration{
		{version: 1, name: "eng-one", run: func(b *Bounce, networkKey []byte) error { ran = append(ran, 1); return nil }},
		{version: 2, name: "eng-two", run: func(b *Bounce, networkKey []byte) error { ran = append(ran, 2); return nil }},
	}
	assert.NoError(t, runEngineMigrations(b, nil, list, true))
	assert.Equal(t, 0, len(ran))
	ver, exists, err := readEngineMigrationVersionIfTableExists(sqlDB)
	assert.NoError(t, err)
	assert.True(t, exists)
	assert.Equal(t, uint32(2), ver)

	// Existing DB starting at 0 runs incrementally, stops on failure, and resumes.
	assert.NoError(t, writeEngineMigrationVersion(sqlDB, 0))
	failStep2 := true
	ran = nil
	resumable := []engineMigration{
		{version: 1, name: "eng-one", run: func(b *Bounce, networkKey []byte) error { ran = append(ran, 1); return nil }},
		{version: 2, name: "eng-two", run: func(b *Bounce, networkKey []byte) error {
			ran = append(ran, 2)
			if failStep2 {
				return errors.New("interrupted")
			}
			return nil
		}},
	}
	err = runEngineMigrations(b, nil, resumable, false)
	assert.Error(t, err)
	assert.Equal(t, []uint32{1, 2}, ran)
	ver, _, err = readEngineMigrationVersionIfTableExists(sqlDB)
	assert.NoError(t, err)
	assert.Equal(t, uint32(1), ver)

	failStep2 = false
	ran = nil
	assert.NoError(t, runEngineMigrations(b, nil, resumable, false))
	assert.Equal(t, []uint32{2}, ran)
	ver, _, err = readEngineMigrationVersionIfTableExists(sqlDB)
	assert.NoError(t, err)
	assert.Equal(t, uint32(2), ver)

	// Downgrade returns ErrInstallTooNew.
	assert.NoError(t, writeEngineMigrationVersion(sqlDB, 3))
	err = runEngineMigrations(b, nil, resumable, false)
	assert.True(t, errors.Is(err, ErrInstallTooNew))
}

func TestOpenStampsMigrationCountersAndRejectsDowngradesEndToEnd(t *testing.T) {
	t.Parallel()
	dir := scratchDirectory(t)
	secrets := &testSecretStore{}
	platform := Platform{ConfigDirectory: dir, Secrets: secrets}

	// Fresh Open stamps all three baseline counters.
	eng, err := Open([]Network{newTestnet()}, platform, "")
	assert.NoError(t, err)
	b := eng.(*Bounce)
	storageVer, exists, err := readStorageVersion(dir)
	assert.NoError(t, err)
	assert.True(t, exists)
	assert.Equal(t, latestStorageMigrationVersion(storageMigrations), storageVer)

	sqlDB, err := b.database.DB()
	assert.NoError(t, err)
	dbVer, err := readDatabaseUserVersion(sqlDB)
	assert.NoError(t, err)
	assert.Equal(t, latestDatabaseMigrationVersion(databaseMigrations), dbVer)
	engVer, engExists, err := readEngineMigrationVersionIfTableExists(sqlDB)
	assert.NoError(t, err)
	assert.True(t, engExists)
	assert.Equal(t, latestEngineMigrationVersion(engineMigrations), engVer)
	b.Shutdown()

	// Stage 1 downgrade: storage.version > latest fails Open cleanly and releases the instance lock.
	assert.NoError(t, writeStorageVersion(dir, latestStorageMigrationVersion(storageMigrations)+1))
	_, err = Open([]Network{newTestnet()}, platform, "")
	assert.True(t, errors.Is(err, ErrInstallTooNew))
	assert.NoError(t, writeStorageVersion(dir, latestStorageMigrationVersion(storageMigrations)))

	// Stage 2 downgrade: PRAGMA user_version > latest fails Open cleanly before AutoMigrate.
	kf, err := storage.ReadKeyFile(dir)
	assert.NoError(t, err)
	keys, err := storage.OpenKeyFile(kf, platform, "")
	assert.NoError(t, err)
	rawDB, err := sql.Open("sqlite3", dir+"/bounce.db?_key="+storage.SQLCipherKey(keys.DatabaseKey()))
	assert.NoError(t, err)
	assert.NoError(t, stampDatabaseMigrationVersion(rawDB, latestDatabaseMigrationVersion(databaseMigrations)+1))
	assert.NoError(t, rawDB.Close())

	_, err = Open([]Network{newTestnet()}, platform, "")
	assert.True(t, errors.Is(err, ErrInstallTooNew))

	// Stage 3 downgrade: engine_migrations > latest fails Open cleanly before AutoMigrate.
	rawDB, err = sql.Open("sqlite3", dir+"/bounce.db?_key="+storage.SQLCipherKey(keys.DatabaseKey()))
	assert.NoError(t, err)
	assert.NoError(t, stampDatabaseMigrationVersion(rawDB, latestDatabaseMigrationVersion(databaseMigrations)))
	assert.NoError(t, writeEngineMigrationVersion(rawDB, latestEngineMigrationVersion(engineMigrations)+1))
	assert.NoError(t, rawDB.Close())

	_, err = Open([]Network{newTestnet()}, platform, "")
	assert.True(t, errors.Is(err, ErrInstallTooNew))

	// Reset clears storage.version and bounce.db, allowing a clean fresh Open.
	assert.NoError(t, Reset(platform))
	_, exists, err = readStorageVersion(dir)
	assert.NoError(t, err)
	assert.False(t, exists)
	b2, err := Open([]Network{newTestnet()}, platform, "")
	assert.NoError(t, err)
	b2.Shutdown()
}

func TestEncryptedDeviceStampsMigrationCountersAndRejectsDowngrades(t *testing.T) {
	t.Parallel()
	dir := scratchDirectory(t)
	assert.NoError(t, os.MkdirAll(dir+"/blobs", 0700))
	platform := Platform{ConfigDirectory: dir}

	host, err := OpenEncryptedDevice([]Network{newTestnet()}, platform)
	assert.NoError(t, err)
	storageVer, exists, err := readStorageVersion(dir)
	assert.NoError(t, err)
	assert.True(t, exists)
	assert.Equal(t, latestStorageMigrationVersion(encryptedStorageMigrations), storageVer)
	host.Shutdown()

	assert.NoError(t, writeStorageVersion(dir, latestStorageMigrationVersion(encryptedStorageMigrations)+1))
	_, err = OpenEncryptedDevice([]Network{newTestnet()}, platform)
	assert.True(t, errors.Is(err, ErrInstallTooNew))
}
