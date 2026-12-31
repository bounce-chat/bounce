package chat

import (
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/storage"
	log "github.com/sirupsen/logrus"
)

// Exported storage error sentinels, aliased from chat/internal/storage so errors.Is matches identically.
var (
	ErrPasswordRequired      = storage.ErrPasswordRequired
	ErrWrongPassword         = storage.ErrWrongPassword
	ErrKeystoreSecretMissing = storage.ErrKeystoreSecretMissing
	ErrKeystoreUnavailable   = storage.ErrKeystoreUnavailable
	ErrKeyFileMissing        = storage.ErrKeyFileMissing
	ErrKeyFileDamaged        = storage.ErrKeyFileDamaged
	ErrNoRecoveryCode        = storage.ErrNoRecoveryCode
	ErrWrongRecoveryCode     = storage.ErrWrongRecoveryCode
	ErrMistypedRecoveryCode  = storage.ErrMistypedRecoveryCode

	// ErrInstallUnwrapped is returned when a recovery code is asked for on an install that has no keystore and no password.
	ErrInstallUnwrapped = errors.New("this install has no keystore and no password, so it has no use for a recovery code")

	// ErrRollUnfinished is returned when a first password is set on an unprotected install whose master key is still rolling.
	ErrRollUnfinished = errors.New("the master key is still being replaced, which finishes the next time Bounce starts")
)

type (
	keyFile      = storage.KeyFile
	masterKeySet = storage.MasterKeySet
)

const (
	keyFileName        = storage.KeyFileName
	keyFileVersion     = storage.KeyFileVersion
	masterKeySize      = storage.MasterKeySize
	keystoreSecretSize = storage.KeystoreSecretSize
)

func toRekeyers(networks []Network) []storage.Rekeyer {
	rekeyers := make([]storage.Rekeyer, len(networks))
	for i, n := range networks {
		rekeyers[i] = n
	}
	return rekeyers
}

func rollMasterKey(kf *keyFile, platform Platform, networks []Network, databaseFile string, keys masterKeySet) ([]byte, []byte) {
	return storage.RollMasterKey(kf, platform, toRekeyers(networks), databaseFile, keys)
}

// SecurityStatus says how an install is protected, for a user interface's security settings.
type SecurityStatus struct {
	KeystoreUsed          bool
	PasswordSet           bool
	RecoveryCodeCreatedAt int64
}

func (b *Bounce) securityStatus() (SecurityStatus, error) {
	b.locks.keyFile.Lock()
	defer b.locks.keyFile.Unlock()

	kf, err := storage.ReadKeyFile(b.platform.ConfigDirectory)
	if err != nil {
		return SecurityStatus{}, err
	}
	return securityStatusFromKeyFile(kf), nil
}

func securityStatusFromKeyFile(kf *storage.KeyFile) SecurityStatus {
	return SecurityStatus{
		KeystoreUsed:          kf.KeystoreUsed,
		PasswordSet:           kf.PasswordUsed,
		RecoveryCodeCreatedAt: kf.RecoveryCreatedAt,
	}
}

func (b *Bounce) SetPassword(currentPassword string, newPassword string, actionID ID) {
	b.enqueueAction(func() {
		status, err := b.setPasswordWithStatus(currentPassword, newPassword)
		if err != nil {
			b.emitActionResult(actionID, err)
			return
		}
		b.emit(
			SetSecurityStatus{Status: status},
			ActionResult{ActionID: actionID, OK: true},
		)
	})
}

func (b *Bounce) setPassword(currentPassword string, newPassword string) error {
	_, err := b.setPasswordWithStatus(currentPassword, newPassword)
	return err
}

func (b *Bounce) setPasswordWithStatus(currentPassword string, newPassword string) (SecurityStatus, error) {
	b.locks.keyFile.Lock()
	defer b.locks.keyFile.Unlock()

	kf, err := storage.ReadKeyFile(b.platform.ConfigDirectory)
	if err != nil {
		return SecurityStatus{}, err
	}
	keys, err := storage.OpenKeyFile(kf, b.platform, currentPassword)
	if err != nil {
		return SecurityStatus{}, err
	}
	if newPassword == "" && !kf.PasswordUsed {
		return securityStatusFromKeyFile(kf), nil
	}

	if !kf.Wrapped() {
		if keys.Previous != nil {
			return SecurityStatus{}, ErrRollUnfinished
		}
		keys = storage.MasterKeySet{Master: make([]byte, storage.MasterKeySize), Previous: keys.Master}
		if _, err = rand.Read(keys.Master); err != nil {
			return SecurityStatus{}, err
		}
	}

	if err = kf.WrapWith(kf.KeystoreSecret(), newPassword); err != nil {
		return SecurityStatus{}, err
	}
	if !kf.Wrapped() {
		kf.DropRecovery()
	}
	if err := kf.Save(b.platform.ConfigDirectory, keys); err != nil {
		return SecurityStatus{}, err
	}
	return securityStatusFromKeyFile(kf), nil
}

func (b *Bounce) CreateRecoveryCode(password string, actionID ID) {
	b.enqueueAction(func() {
		code, status, err := b.createRecoveryCodeWithStatus(password)
		if err != nil {
			b.emitActionResult(actionID, err)
			return
		}
		b.emit(
			SetSecurityStatus{Status: status},
			RecoveryCodeCreated{ActionID: actionID, Code: code},
			ActionResult{ActionID: actionID, OK: true},
		)
	})
}

func (b *Bounce) createRecoveryCode(password string) (string, error) {
	code, _, err := b.createRecoveryCodeWithStatus(password)
	return code, err
}

func (b *Bounce) createRecoveryCodeWithStatus(password string) (string, SecurityStatus, error) {
	b.locks.keyFile.Lock()
	defer b.locks.keyFile.Unlock()

	kf, err := storage.ReadKeyFile(b.platform.ConfigDirectory)
	if err != nil {
		return "", SecurityStatus{}, err
	}
	if !kf.Wrapped() {
		return "", SecurityStatus{}, ErrInstallUnwrapped
	}
	keys, err := storage.OpenKeyFile(kf, b.platform, password)
	if err != nil {
		return "", SecurityStatus{}, err
	}

	code, recoverySecret, err := storage.NewRecoveryCode()
	if err != nil {
		return "", SecurityStatus{}, err
	}
	if err = kf.SealRecovery(keys, recoverySecret, time.Now().Unix()); err != nil {
		return "", SecurityStatus{}, err
	}
	if err = kf.Save(b.platform.ConfigDirectory, keys); err != nil {
		return "", SecurityStatus{}, err
	}
	return code, securityStatusFromKeyFile(kf), nil
}

func Recover(platform Platform, recoveryCode string, newPassword string) error {
	recoverySecret, err := storage.ParseRecoveryCode(recoveryCode)
	if err != nil {
		return err
	}

	b := &Bounce{platform: platform}
	b.ensureOnlyOneInstance()
	defer b.releaseInstance()

	kf, err := storage.ReadKeyFile(platform.ConfigDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return ErrKeyFileMissing
	}
	if err != nil {
		return err
	}
	keys, err := kf.OpenRecovery(recoverySecret)
	if err != nil {
		return err
	}

	var keystoreSecret []byte
	if platform.Secrets != nil {
		existing, getErr := platform.Secrets.Get()
		if getErr == nil && len(existing) > 0 {
			keystoreSecret = existing
		} else {
			keystoreSecret = storage.NewKeystoreSecret(platform.Secrets)
		}
		if len(keystoreSecret) == 0 && newPassword == "" {
			return ErrKeystoreUnavailable
		}
	}

	if err = kf.WrapWith(keystoreSecret, newPassword); err != nil {
		return err
	}
	if !kf.Wrapped() {
		kf.DropRecovery()
	}
	return kf.Save(platform.ConfigDirectory, keys)
}

func Reset(platform Platform) error {
	b := &Bounce{platform: platform}
	b.ensureOnlyOneInstance()
	defer b.releaseInstance()

	err := os.Remove(platform.ConfigDirectory + "/" + storage.KeyFileName)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(platform.ConfigDirectory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == ".pid" || strings.HasPrefix(entry.Name(), "bounce-log") {
			continue
		}
		if err = os.RemoveAll(platform.ConfigDirectory + "/" + entry.Name()); err != nil {
			return err
		}
	}
	log.Warn("this install was reset, and everything it kept on this device was deleted")
	return os.MkdirAll(platform.ConfigDirectory+"/blobs/", 0700)
}
