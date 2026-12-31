package storage

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/bounce-chat/bounce/encryption/sqlcipher"
	log "github.com/sirupsen/logrus"
)

var (
	ErrPasswordRequired      = errors.New("this install is protected by a password")
	ErrWrongPassword         = errors.New("the password is wrong")
	ErrKeystoreSecretMissing = errors.New("the keystore does not hold this install's secret")
	ErrKeystoreUnavailable   = errors.New("the keystore could not be reached")
	ErrKeyFileMissing        = errors.New("the database is encrypted and its key file is missing")
)

// SQLCipherKey formats a raw database key for SQLCipher. The result holds key material and must never be logged.
func SQLCipherKey(databaseKey []byte) string {
	return "x'" + hex.EncodeToString(databaseKey) + "'"
}

type DatabaseState int

const (
	DatabaseMissing DatabaseState = iota
	DatabasePlaintext
	DatabaseEncrypted
)

const plaintextDatabaseHeader = "SQLite format 3\x00"

func ReadDatabaseState(databaseFile string) (DatabaseState, error) {
	file, err := os.Open(databaseFile)
	if errors.Is(err, os.ErrNotExist) {
		return DatabaseMissing, nil
	}
	if err != nil {
		return DatabaseMissing, err
	}
	defer file.Close()

	header := make([]byte, len(plaintextDatabaseHeader))
	read, err := io.ReadFull(file, header)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return DatabaseMissing, err
	}
	if read == 0 {
		return DatabaseMissing, nil
	}
	if err == nil && string(header) == plaintextDatabaseHeader {
		return DatabasePlaintext, nil
	}
	return DatabaseEncrypted, nil
}

// Unlock returns the master keys of the install on platform, encrypting any legacy plaintext database in place.
func Unlock(platform Platform, databaseFile string, password string) (*KeyFile, MasterKeySet, error) {
	state, err := ReadDatabaseState(databaseFile)
	if err != nil {
		return nil, MasterKeySet{}, err
	}

	var keys MasterKeySet
	kf, err := ReadKeyFile(platform.ConfigDirectory)
	if errors.Is(err, os.ErrNotExist) {
		if state == DatabaseEncrypted {
			return nil, MasterKeySet{}, ErrKeyFileMissing
		}
		kf, keys, err = CreateKeyFile(platform)
	} else if err == nil {
		keys, err = OpenKeyFile(kf, platform, password)
	}
	if err != nil {
		return nil, MasterKeySet{}, err
	}

	if state == DatabasePlaintext {
		if err = encryptDatabase(databaseFile, keys.DatabaseKey()); err != nil {
			return nil, MasterKeySet{}, fmt.Errorf("the database could not be encrypted: %w", err)
		}
	}
	return kf, keys, nil
}

func NewKeystoreSecret(secrets SecretStore) []byte {
	if secrets == nil {
		return nil
	}
	keystoreSecret := make([]byte, KeystoreSecretSize)
	if _, err := rand.Read(keystoreSecret); err != nil {
		log.WithError(err).Error("error generating a keystore secret")
		return nil
	}
	if err := secrets.Store(keystoreSecret); err != nil {
		log.WithError(err).Warn("the keystore did not accept a secret")
		return nil
	}
	stored, err := secrets.Get()
	if err != nil {
		log.WithError(err).Warn("the keystore did not return the secret it was just given")
		return nil
	}
	if !bytes.Equal(stored, keystoreSecret) {
		log.Warn("the keystore returned a different secret from the one it was just given")
		return nil
	}
	return keystoreSecret
}

func CreateKeyFile(platform Platform) (*KeyFile, MasterKeySet, error) {
	keys := MasterKeySet{Master: make([]byte, MasterKeySize)}
	if _, err := rand.Read(keys.Master); err != nil {
		return nil, MasterKeySet{}, err
	}

	keystoreSecret := NewKeystoreSecret(platform.Secrets)
	kf := &KeyFile{Version: KeyFileVersion, keystoreTried: true}
	if err := kf.WrapWith(keystoreSecret, ""); err != nil {
		return nil, MasterKeySet{}, err
	}
	if err := kf.Save(platform.ConfigDirectory, keys); err != nil {
		return nil, MasterKeySet{}, err
	}
	return kf, keys, nil
}

func keystoreSecretFor(kf *KeyFile, secrets SecretStore) ([]byte, error) {
	if secrets == nil {
		return nil, ErrKeystoreSecretMissing
	}
	keystoreSecret, err := secrets.Get()
	if errors.Is(err, ErrSecretNotFound) {
		return nil, ErrKeystoreSecretMissing
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrKeystoreUnavailable, err)
	}
	if !bytes.Equal(KeystoreCheckValue(keystoreSecret), kf.KeystoreCheck) {
		return nil, ErrKeystoreSecretMissing
	}
	return keystoreSecret, nil
}

func OpenKeyFile(kf *KeyFile, platform Platform, password string) (MasterKeySet, error) {
	var keystoreSecret []byte
	if kf.KeystoreUsed {
		var err error
		keystoreSecret, err = keystoreSecretFor(kf, platform.Secrets)
		if err != nil {
			return MasterKeySet{}, err
		}
	}
	if kf.PasswordUsed && password == "" {
		return MasterKeySet{}, ErrPasswordRequired
	}

	keys, err := kf.OpenPrimary(keystoreSecret, password)
	if errors.Is(err, ErrSlotNotOpened) {
		if kf.PasswordUsed {
			return MasterKeySet{}, ErrWrongPassword
		}
		return MasterKeySet{}, fmt.Errorf("%w: the primary slot does not open", ErrKeyFileDamaged)
	}
	if err != nil {
		return MasterKeySet{}, err
	}
	return keys, nil
}

func encryptDatabase(databaseFile string, databaseKey []byte) error {
	log.Info("encrypting the database, which is done once and can take a moment")

	encryptedFile := databaseFile + ".encrypting"
	for _, leftover := range []string{encryptedFile, encryptedFile + "-journal", encryptedFile + "-wal", encryptedFile + "-shm"} {
		if err := os.Remove(leftover); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	plaintext, err := sql.Open("sqlite3", databaseFile+"?_busy_timeout=10000")
	if err != nil {
		return err
	}
	plaintext.SetMaxOpenConns(1)

	var objects int
	if err = plaintext.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&objects); err != nil {
		plaintext.Close()
		return err
	}
	if _, err = plaintext.Exec("ATTACH DATABASE ? AS encrypted KEY ?", encryptedFile, SQLCipherKey(databaseKey)); err != nil {
		plaintext.Close()
		return err
	}
	if _, err = plaintext.Exec("SELECT sqlcipher_export('encrypted')"); err != nil {
		plaintext.Close()
		return err
	}
	if _, err = plaintext.Exec("DETACH DATABASE encrypted"); err != nil {
		plaintext.Close()
		return err
	}
	if _, err = plaintext.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		plaintext.Close()
		return err
	}
	if err = plaintext.Close(); err != nil {
		return err
	}

	if err = CheckEncryptedCopy(encryptedFile, databaseKey, objects); err != nil {
		os.Remove(encryptedFile)
		return err
	}

	for _, leftover := range []string{databaseFile + "-wal", databaseFile + "-shm"} {
		if err = os.Remove(leftover); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err = os.Rename(encryptedFile, databaseFile); err != nil {
		return err
	}
	log.Info("the database is now encrypted")
	return nil
}

func CheckEncryptedCopy(encryptedFile string, databaseKey []byte, objects int) error {
	encrypted, err := sql.Open("sqlite3", encryptedFile+"?_busy_timeout=10000&_key="+SQLCipherKey(databaseKey))
	if err != nil {
		return err
	}
	encrypted.SetMaxOpenConns(1)

	var cipherStatus string
	if err = encrypted.QueryRow("PRAGMA cipher_status").Scan(&cipherStatus); err != nil {
		encrypted.Close()
		return err
	}
	if cipherStatus != "1" {
		encrypted.Close()
		return errors.New("the encrypted copy of the database is not encrypted")
	}
	var provider string
	if err = encrypted.QueryRow("PRAGMA cipher_provider").Scan(&provider); err != nil {
		encrypted.Close()
		return err
	}
	if provider != sqlcipher.ProviderName {
		encrypted.Close()
		return fmt.Errorf("the encrypted copy of the database used provider %q instead of %q", provider, sqlcipher.ProviderName)
	}

	failures, err := encrypted.Query("PRAGMA cipher_integrity_check")
	if err != nil {
		encrypted.Close()
		return err
	}
	damaged := failures.Next()
	err = failures.Err()
	failures.Close()
	if err != nil {
		encrypted.Close()
		return err
	}
	if damaged {
		encrypted.Close()
		return errors.New("the encrypted copy of the database is damaged")
	}

	var copied int
	if err = encrypted.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&copied); err != nil {
		encrypted.Close()
		return err
	}
	if copied != objects {
		encrypted.Close()
		return fmt.Errorf("the encrypted copy of the database holds %d tables and indexes, not %d", copied, objects)
	}
	return encrypted.Close()
}
