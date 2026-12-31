package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bounce-chat/bounce/encryption/sqlcipher"
	log "github.com/sirupsen/logrus"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type GormLogWriter struct{}

func (GormLogWriter) Printf(format string, v ...interface{}) {
	log.Warn(fmt.Sprintf(format, v...))
}

func RestrictDatabaseFiles(dsn string) {
	path := strings.SplitN(dsn, "?", 2)[0]
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		err := os.Chmod(file, 0600)
		if err != nil && !os.IsNotExist(err) {
			log.WithFields(log.Fields{
				"file":  file,
				"error": err.Error(),
			}).Warn("could not restrict database file mode")
		}
	}
}

// RequireEncryptedDatabase stops the engine unless the database it has just opened is being encrypted
// by Bounce's SQLCipher provider.
func RequireEncryptedDatabase(db *gorm.DB) {
	var cipherStatus string
	if err := db.Raw("PRAGMA cipher_status").Scan(&cipherStatus).Error; err != nil {
		log.WithError(err).Fatal("error checking that the database is encrypted")
	}
	if cipherStatus != "1" {
		log.Fatal("the database was opened without encryption")
	}
	var provider string
	if err := db.Raw("PRAGMA cipher_provider").Scan(&provider).Error; err != nil {
		log.WithError(err).Fatal("error checking the database cipher provider")
	}
	if provider != sqlcipher.ProviderName {
		log.WithFields(log.Fields{
			"provider": provider,
			"expected": sqlcipher.ProviderName,
		}).Fatal("the database was opened with an unexpected cipher provider")
	}
}

// SchemaCache caches the exact DDL produced by GORM AutoMigrate for fast replay in unit tests.
type SchemaCache struct {
	mu  sync.Mutex
	ddl []string
}

// SQLCipherConfig configures OpenSQLCipherDB for both normal (bounce.db) and encrypted-host (bounce.enc.db) databases.
type SQLCipherConfig struct {
	Path            string
	DatabaseKey     []byte
	WALMode         bool
	CreateBatchSize int
	SlowThreshold   time.Duration
	Context         context.Context
	MaxOpenConns    int
	Models          []any
	Indexes         []string
	SchemaCache     *SchemaCache
	PreMigrate      func(sqlDB *sql.DB, isNewDB bool) error
	PostNewDB       func(sqlDB *sql.DB) error
}

// OpenSQLCipherDB opens a SQLCipher-encrypted SQLite database via GORM, enforces encryption pragmas,
// runs pre-migrate hooks on a single connection, migrates schema/indexes (using SchemaCache in tests),
// and expands the connection pool to MaxOpenConns.
func OpenSQLCipherDB(cfg SQLCipherConfig) (*gorm.DB, bool, error) {
	_, statErr := os.Stat(cfg.Path)
	isNewDB := errors.Is(statErr, os.ErrNotExist)

	var dsn string
	if cfg.WALMode {
		dsn = cfg.Path + "?_journal_mode=WAL&_busy_timeout=10000&_txlock=immediate&_key=" + SQLCipherKey(cfg.DatabaseKey)
		if testing.Testing() {
			dsn += "&_synchronous=OFF"
		} else {
			dsn += "&_synchronous=FULL"
		}
	} else {
		dsn = cfg.Path + "?_key=" + SQLCipherKey(cfg.DatabaseKey)
		if testing.Testing() {
			dsn += "&_synchronous=OFF"
		}
	}

	logLevel := logger.Error
	if cfg.WALMode && os.Getenv("DEBUG") == "true" {
		logLevel = logger.Warn
	}
	gormLogger := logger.New(GormLogWriter{}, logger.Config{
		LogLevel:                  logLevel,
		SlowThreshold:             cfg.SlowThreshold,
		IgnoreRecordNotFoundError: true,
		ParameterizedQueries:      true,
	})

	gormCfg := &gorm.Config{
		TranslateError:                           true,
		Logger:                                   gormLogger,
		CreateBatchSize:                          cfg.CreateBatchSize,
		DisableForeignKeyConstraintWhenMigrating: true, // Use GORM hooks, not schema constraints
	}

	db, err := gorm.Open(sqlite.Open(dsn), gormCfg)
	if err != nil {
		log.WithFields(log.Fields{
			"file":  cfg.Path,
			"error": err.Error(),
		}).Fatal("error opening database")
	}
	RestrictDatabaseFiles(cfg.Path)
	RequireEncryptedDatabase(db)
	if cfg.Context != nil {
		db = db.WithContext(cfg.Context)
	}

	sqlDB, err := db.DB()
	if err != nil {
		log.WithError(err).Fatal("error getting underlying database interface from gorm while opening database")
	}
	sqlDB.SetMaxOpenConns(1)

	if cfg.PreMigrate != nil {
		if err := cfg.PreMigrate(sqlDB, isNewDB); err != nil {
			sqlDB.Close()
			return nil, false, err
		}
	}

	usedCachedSchema := false
	if testing.Testing() && isNewDB && cfg.SchemaCache != nil {
		cfg.SchemaCache.mu.Lock()
		cached := cfg.SchemaCache.ddl
		cfg.SchemaCache.mu.Unlock()
		if len(cached) > 0 {
			err = db.Transaction(func(tx *gorm.DB) error {
				for _, stmt := range cached {
					if err := tx.Exec(stmt).Error; err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				log.WithError(err).Fatal("error replaying cached test database schema")
			}
			usedCachedSchema = true
		}
	}

	if !usedCachedSchema {
		if err := db.AutoMigrate(cfg.Models...); err != nil {
			log.WithError(err).Fatal("error migrating the database")
		}
		for _, stmt := range cfg.Indexes {
			if err := db.Exec(stmt).Error; err != nil {
				log.WithFields(log.Fields{
					"sql":   stmt,
					"error": err.Error(),
				}).Fatal("error creating database index")
			}
		}
		if testing.Testing() && isNewDB && cfg.SchemaCache != nil {
			var ddl []string
			if err := db.Raw("SELECT sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY CASE type WHEN 'table' THEN 0 ELSE 1 END, rowid").Scan(&ddl).Error; err == nil && len(ddl) > 0 {
				cfg.SchemaCache.mu.Lock()
				if len(cfg.SchemaCache.ddl) == 0 {
					cfg.SchemaCache.ddl = ddl
				}
				cfg.SchemaCache.mu.Unlock()
			}
		}
	}

	if isNewDB && cfg.PostNewDB != nil {
		if err := cfg.PostNewDB(sqlDB); err != nil {
			sqlDB.Close()
			return nil, false, err
		}
	}

	if cfg.MaxOpenConns > 0 {
		sqlDB.SetMaxOpenConns(cfg.MaxOpenConns)
		sqlDB.SetMaxIdleConns(cfg.MaxOpenConns)
	}
	return db, isNewDB, nil
}
