package chat

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/bounce-chat/bounce/chat/internal/storage"
	log "github.com/sirupsen/logrus"
)

const storageVersionFileName = "storage.version"

// ErrInstallTooNew is returned by Open when on-disk data was written by a newer version of Bounce than this binary
// understands. Refusing to open prevents an older binary from corrupting newer key files, storage layouts, or schemas.
var ErrInstallTooNew = errors.New("this install was written by a newer version of Bounce")

// ErrStorageVersionDamaged is returned when storage.version exists on disk but cannot be parsed as a valid version.
var ErrStorageVersionDamaged = errors.New("the storage migration version file cannot be read")

// storageMigrationContext holds the unlocked install state available to Stage 1 (pre-DB) storage migrations.
// While Stage 1 runs, bounce.db is closed and networks have not loaded their keys yet.
type storageMigrationContext struct {
	platform     Platform
	keyFile      *keyFile
	keys         masterKeySet
	databaseFile string
	networks     []Network
	databaseKey  []byte
	networkKey   []byte
}

// storageMigration is a Stage 1 (pre-DB, post-unlock) migration tracked by storage.version in ConfigDirectory.
// Because filesystem changes cannot share a transaction with storage.version, every run function must be
// idempotent/resumable across crashes (check-before-act + temp file + verify + atomic rename).
type storageMigration struct {
	version uint32
	name    string
	run     func(ctx *storageMigrationContext) error
}

// databaseMigration is a Stage 2 (in-DB, pre-AutoMigrate) schema/data migration tracked atomically by SQLite's
// PRAGMA user_version inside the same transaction. Run functions must use raw SQL only and never reference live
// GORM model structs, which may change in later releases.
type databaseMigration struct {
	version uint32
	name    string
	run     func(tx *sql.Tx) error
}

// engineMigration is a Stage 3 (post-DB, post-AutoMigrate, pre-Network.Start) migration tracked by the single-row
// engine_migrations table in the database. Run functions have full *Bounce access (e.g. device key rollover or
// blob re-encryption). Any step that touches files outside the database must be idempotent across crashes.
type engineMigration struct {
	version uint32
	name    string
	run     func(b *Bounce, networkKey []byte) error
}

// Ordered, append-only migration registries. Versions must be strictly sequential (1, 2, 3, ...).
// Fresh installs stamp all three counters to their latest version without running historical migrations.
var (
	storageMigrations  = []storageMigration{}
	databaseMigrations = []databaseMigration{}
	engineMigrations   = []engineMigration{}

	encryptedStorageMigrations  = []storageMigration{}
	encryptedDatabaseMigrations = []databaseMigration{}
	encryptedEngineMigrations   = []engineMigration{}
)

func latestStorageMigrationVersion(migrations []storageMigration) uint32 {
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].version
}

func latestDatabaseMigrationVersion(migrations []databaseMigration) uint32 {
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].version
}

func latestEngineMigrationVersion(migrations []engineMigration) uint32 {
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].version
}

func readStorageVersion(configDirectory string) (version uint32, exists bool, err error) {
	path := configDirectory + "/" + storageVersionFileName
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("%w: %v", ErrStorageVersionDamaged, err)
	}
	parsed, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 32)
	if err != nil {
		return 0, true, fmt.Errorf("%w: %v", ErrStorageVersionDamaged, err)
	}
	return uint32(parsed), true, nil
}

func writeStorageVersion(configDirectory string, version uint32) error {
	targetPath := configDirectory + "/" + storageVersionFileName
	tmpPath := targetPath + ".tmp"

	err := os.Remove(tmpPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(strconv.FormatUint(uint64(version), 10) + "\n")
	if err != nil {
		file.Close()
		os.Remove(tmpPath)
		return err
	}
	err = file.Sync()
	if err != nil {
		file.Close()
		os.Remove(tmpPath)
		return err
	}
	err = file.Close()
	if err != nil {
		os.Remove(tmpPath)
		return err
	}
	err = os.Rename(tmpPath, targetPath)
	if err != nil {
		os.Remove(tmpPath)
		return err
	}

	directory, err := os.Open(configDirectory)
	if err == nil {
		directory.Sync()
		directory.Close()
	}
	return nil
}

func isFreshInstallForMigrations(configDirectory string, databaseFile string) (bool, error) {
	dbState, err := storage.ReadDatabaseState(databaseFile)
	if err != nil {
		return false, err
	}
	_, verExists, err := readStorageVersion(configDirectory)
	if err != nil {
		return false, err
	}
	return dbState == storage.DatabaseMissing && !verExists, nil
}

// runStorageMigrations executes Stage 1 (pre-DB, post-unlock) migrations in order.
// On a fresh install, it stamps storage.version directly to latest without executing historical migrations.
func runStorageMigrations(ctx *storageMigrationContext, migrations []storageMigration, isFreshInstall bool) error {
	latest := latestStorageMigrationVersion(migrations)
	if isFreshInstall {
		return writeStorageVersion(ctx.platform.ConfigDirectory, latest)
	}

	current, exists, err := readStorageVersion(ctx.platform.ConfigDirectory)
	if err != nil {
		return err
	}
	if current > latest {
		return fmt.Errorf("%w: storage version %d exceeds supported version %d", ErrInstallTooNew, current, latest)
	}
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		log.WithFields(log.Fields{
			"stage":     "storage",
			"version":   m.version,
			"migration": m.name,
		}).Info("running migration")
		if err := m.run(ctx); err != nil {
			return fmt.Errorf("storage migration %d (%s) failed: %w", m.version, m.name, err)
		}
		if err := writeStorageVersion(ctx.platform.ConfigDirectory, m.version); err != nil {
			return fmt.Errorf("saving storage migration version %d failed: %w", m.version, err)
		}
		current = m.version
	}
	if !exists {
		return writeStorageVersion(ctx.platform.ConfigDirectory, current)
	}
	return nil
}

func readDatabaseUserVersion(db *sql.DB) (uint32, error) {
	var version uint32
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, err
	}
	return version, nil
}

func stampDatabaseMigrationVersion(db *sql.DB, version uint32) error {
	_, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", version))
	return err
}

func readEngineMigrationVersionIfTableExists(db *sql.DB) (uint32, bool, error) {
	var name string
	err := db.QueryRow("SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'engine_migrations'").Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	var version uint32
	err = db.QueryRow("SELECT version FROM engine_migrations WHERE id = 1").Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, true, nil
	}
	if err != nil {
		return 0, true, err
	}
	return version, true, nil
}

// checkDowngradeBeforeMigrate refuses to run AutoMigrate or any migrations against a database written by a newer
// version of Bounce (checking both PRAGMA user_version and engine_migrations before schema changes can occur).
func checkDowngradeBeforeMigrate(db *sql.DB, dbMigrations []databaseMigration, engMigrations []engineMigration) error {
	dbVer, err := readDatabaseUserVersion(db)
	if err != nil {
		return err
	}
	latestDB := latestDatabaseMigrationVersion(dbMigrations)
	if dbVer > latestDB {
		return fmt.Errorf("%w: database version %d exceeds supported version %d", ErrInstallTooNew, dbVer, latestDB)
	}
	engVer, _, err := readEngineMigrationVersionIfTableExists(db)
	if err != nil {
		return err
	}
	latestEng := latestEngineMigrationVersion(engMigrations)
	if engVer > latestEng {
		return fmt.Errorf("%w: engine migration version %d exceeds supported version %d", ErrInstallTooNew, engVer, latestEng)
	}
	return nil
}

// runDatabaseMigrations executes Stage 2 (pre-AutoMigrate) raw-SQL migrations on a single connection.
// Each migration runs inside a SQLite transaction alongside PRAGMA user_version = m.version so a failure or crash
// rolls back both the schema/data changes and the version bump together.
func runDatabaseMigrations(db *sql.DB, migrations []databaseMigration) error {
	current, err := readDatabaseUserVersion(db)
	if err != nil {
		return err
	}
	latest := latestDatabaseMigrationVersion(migrations)
	if current > latest {
		return fmt.Errorf("%w: database version %d exceeds supported version %d", ErrInstallTooNew, current, latest)
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		log.WithFields(log.Fields{
			"stage":     "database",
			"version":   m.version,
			"migration": m.name,
		}).Info("running migration")
		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("starting database migration %d (%s): %w", m.version, m.name, err)
		}
		if err := m.run(tx); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("database migration %d (%s) failed: %w", m.version, m.name, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("bumping user_version to %d failed: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("committing database migration %d (%s): %w", m.version, m.name, err)
		}
		current = m.version
	}
	return nil
}

func ensureEngineMigrationsTable(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS engine_migrations (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		version INTEGER NOT NULL
	)`)
	return err
}

func writeEngineMigrationVersion(db *sql.DB, version uint32) error {
	if err := ensureEngineMigrationsTable(db); err != nil {
		return err
	}
	_, err := db.Exec(`INSERT INTO engine_migrations (id, version) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET version = excluded.version`, version)
	return err
}

// runEngineMigrations executes Stage 3 (post-AutoMigrate, pre-Network.Start) engine migrations in order.
// On a brand-new database, it stamps engine_migrations directly to latest without running historical steps.
func runEngineMigrations(b *Bounce, networkKey []byte, migrations []engineMigration, isNewDB bool) error {
	sqliteDB, err := b.database.DB()
	if err != nil {
		return err
	}
	latest := latestEngineMigrationVersion(migrations)
	if isNewDB {
		return writeEngineMigrationVersion(sqliteDB, latest)
	}

	current, exists, err := readEngineMigrationVersionIfTableExists(sqliteDB)
	if err != nil {
		return err
	}
	if current > latest {
		return fmt.Errorf("%w: engine migration version %d exceeds supported version %d", ErrInstallTooNew, current, latest)
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		log.WithFields(log.Fields{
			"stage":     "engine",
			"version":   m.version,
			"migration": m.name,
		}).Info("running migration")
		if err := m.run(b, networkKey); err != nil {
			return fmt.Errorf("engine migration %d (%s) failed: %w", m.version, m.name, err)
		}
		if err := writeEngineMigrationVersion(sqliteDB, m.version); err != nil {
			return fmt.Errorf("saving engine migration version %d failed: %w", m.version, err)
		}
		current = m.version
	}
	if !exists {
		return writeEngineMigrationVersion(sqliteDB, current)
	}
	return nil
}
