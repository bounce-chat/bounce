package storage

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"

	log "github.com/sirupsen/logrus"
)

// Rekeyer is the subset of chat.Network required by RollMasterKey.
type Rekeyer interface {
	Rekey(configDirectory string, previousKey []byte, key []byte) error
}

// AddKeystore upgrades a key file without keystore wrapping onto the OS keystore when available.
func AddKeystore(kf *KeyFile, platform Platform, password string, keys MasterKeySet) (*KeyFile, MasterKeySet) {
	if kf.KeystoreUsed || platform.Secrets == nil || kf.keystoreTried {
		return kf, keys
	}
	if !kf.Wrapped() && keys.Previous != nil {
		return kf, keys
	}

	keystoreSecret := NewKeystoreSecret(platform.Secrets)
	if keystoreSecret == nil {
		return kf, keys
	}

	upgradedKeys := keys
	if !kf.Wrapped() {
		upgradedKeys = MasterKeySet{Master: make([]byte, MasterKeySize), Previous: keys.Master}
		if _, err := rand.Read(upgradedKeys.Master); err != nil {
			log.WithError(err).Error("error generating a master key")
			return kf, keys
		}
	}
	if !kf.PasswordUsed {
		password = ""
	}

	upgraded := *kf
	err := upgraded.WrapWith(keystoreSecret, password)
	if err == nil {
		err = upgraded.Save(platform.ConfigDirectory, upgradedKeys)
	}
	if err != nil {
		log.WithError(err).Error("the key file could not be wrapped by the keystore, which will be tried again at the next start")
		return kf, keys
	}
	log.Info("this install is now protected by this device's keystore")
	return &upgraded, upgradedKeys
}

// RollMasterKey finishes replacing the master key across the SQLCipher database, all network providers, and bounce.key.
func RollMasterKey(kf *KeyFile, platform Platform, rekeyers []Rekeyer, databaseFile string, keys MasterKeySet) ([]byte, []byte) {
	rolled := MasterKeySet{Master: keys.Master}
	previous := MasterKeySet{Master: keys.Previous}

	if err := RekeyDatabase(databaseFile, previous.DatabaseKey(), rolled.DatabaseKey()); err != nil {
		log.WithError(err).Error("the database could not be moved to the new master key, which will be tried again at the next start")
		return previous.DatabaseKey(), previous.NetworkKey()
	}

	for _, r := range rekeyers {
		if err := r.Rekey(platform.ConfigDirectory, previous.NetworkKey(), rolled.NetworkKey()); err != nil {
			log.WithError(err).Error("the network identity could not be moved to the new master key, which will be tried again at the next start")
			return rolled.DatabaseKey(), previous.NetworkKey()
		}
	}

	if err := kf.Save(platform.ConfigDirectory, rolled); err != nil {
		log.WithError(err).Error("the key file could not be saved without the previous master key, which will be tried again at the next start")
	}
	return rolled.DatabaseKey(), rolled.NetworkKey()
}

// RekeyDatabase moves a database from previousKey to key, and is safe to repeat across crashes.
func RekeyDatabase(databaseFile string, previousKey []byte, key []byte) error {
	state, err := ReadDatabaseState(databaseFile)
	if err != nil {
		return err
	}
	if state == DatabaseMissing {
		return nil
	}

	var objects int
	rekeyed, err := sql.Open("sqlite3", databaseFile+"?_busy_timeout=10000&_key="+SQLCipherKey(key))
	if err != nil {
		return err
	}
	rekeyed.SetMaxOpenConns(1)
	if err = rekeyed.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&objects); err == nil {
		if _, err = rekeyed.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			rekeyed.Close()
			return err
		}
		return rekeyed.Close()
	}
	rekeyed.Close()

	database, err := sql.Open("sqlite3", databaseFile+"?_busy_timeout=10000&_key="+SQLCipherKey(previousKey))
	if err != nil {
		return err
	}
	database.SetMaxOpenConns(1)
	if err = database.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&objects); err != nil {
		database.Close()
		return fmt.Errorf("the database opens under neither master key: %w", err)
	}

	var answer string
	if err = database.QueryRow(`PRAGMA rekey = "` + SQLCipherKey(key) + `"`).Scan(&answer); err != nil {
		database.Close()
		return err
	}
	if answer != "ok" {
		database.Close()
		return errors.New("the database did not confirm its new key")
	}
	if _, err = database.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		database.Close()
		return err
	}
	return database.Close()
}
