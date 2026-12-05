package goengine

import (
	"errors"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/platform"
)

// ---------------------------------------------------------------------------
// At-rest protection: the keystore, the password and the recovery code
// ---------------------------------------------------------------------------

// The errors a user interface has to act on. For pre-engine calls (Start and
// Recover), gobind carries only an error's text, so each crosses to Kotlin as
// an exception whose whole message is the code. For running-engine async
// actions, ActionResult.ErrorCode carries the exact same string values so
// Kotlin compares against one set of constants everywhere.
const (
	ErrorPasswordRequired      = string(chat.ErrorPasswordRequired)
	ErrorWrongPassword         = string(chat.ErrorWrongPassword)
	ErrorKeystoreSecretMissing = string(chat.ErrorKeystoreSecretMissing)
	ErrorKeystoreUnavailable   = string(chat.ErrorKeystoreUnavailable)
	ErrorKeyFileMissing        = "KeyFileMissing"
	ErrorKeyFileDamaged        = "KeyFileDamaged"
	ErrorWrongRecoveryCode     = "WrongRecoveryCode"
	ErrorMistypedRecoveryCode  = "MistypedRecoveryCode"
	ErrorNoRecoveryCode        = "NoRecoveryCode"
	ErrorInstallUnwrapped      = string(chat.ErrorInstallUnwrapped)
	ErrorRollUnfinished        = string(chat.ErrorRollUnfinished)
	ErrorSyncRequestCancelled  = string(chat.ErrorSyncRequestCancelled)
	ErrorFileTooBig            = string(chat.ErrorFileTooBig)
	ErrorFileEmpty             = string(chat.ErrorFileEmpty)
)

var errorCodes = []struct {
	err  error
	code string
}{
	{chat.ErrPasswordRequired, ErrorPasswordRequired},
	{chat.ErrWrongPassword, ErrorWrongPassword},
	{chat.ErrKeystoreSecretMissing, ErrorKeystoreSecretMissing},
	{chat.ErrKeystoreUnavailable, ErrorKeystoreUnavailable},
	{chat.ErrKeyFileMissing, ErrorKeyFileMissing},
	{chat.ErrKeyFileDamaged, ErrorKeyFileDamaged},
	{chat.ErrWrongRecoveryCode, ErrorWrongRecoveryCode},
	{chat.ErrMistypedRecoveryCode, ErrorMistypedRecoveryCode},
	{chat.ErrNoRecoveryCode, ErrorNoRecoveryCode},
	{chat.ErrInstallUnwrapped, ErrorInstallUnwrapped},
	{chat.ErrRollUnfinished, ErrorRollUnfinished},
}

// coded replaces an error the user interface acts on by one whose text is its
// code, and returns every other error as it is.
func coded(err error) error {
	for _, known := range errorCodes {
		if errors.Is(err, known.err) {
			return errors.New(known.code)
		}
	}
	return err
}

// SecretStore keeps the install's one keystore secret. It is implemented in
// Kotlin over the Android Keystore and handed to Start and Recover.
//
// The engine tells three answers apart when it asks for the secret, and a
// Kotlin exception cannot carry the Go value that marks one of them, so they
// are told apart here like this:
//
//   - Get returns the secret.
//   - Get returns nothing and does not throw: the keystore holds no secret for
//     this install. The engine then sends the user to the recovery code.
//   - Get throws: the keystore could not be asked just now. The engine reports
//     that and the user tries again; it never falls back to doing without.
//
// Both methods are called on a Go-owned thread, during Start or Recover, and
// may block.
type SecretStore interface {
	Get() ([]byte, error)
	Store(secret []byte) error
}

// boundSecretStore is the Kotlin store as the engine wants to see it
type boundSecretStore struct {
	store SecretStore
}

func (s boundSecretStore) Get() ([]byte, error) {
	secret, err := s.store.Get()
	if err != nil {
		return nil, err
	}
	if len(secret) == 0 {
		return nil, chat.ErrSecretNotFound
	}
	return secret, nil
}

func (s boundSecretStore) Store(secret []byte) error {
	return s.store.Store(secret)
}

// installPlatform is the platform of the install in configDir. A nil store is
// a device with no keystore, which the engine handles by doing without one.
func installPlatform(configDir string, secrets SecretStore) chat.Platform {
	if configDir == "" {
		configDir = platform.GetConfigDirectory()
	}
	install := chat.Platform{ConfigDirectory: configDir}
	if secrets != nil {
		install.Secrets = boundSecretStore{store: secrets}
	}
	return install
}

// Recover opens an install with its recovery code and protects it afresh, with
// a new keystore secret and with newPassword, which may be empty for none. It
// is for an install that Start has refused to open, and Start is called again
// afterwards with newPassword.
//
// BLOCKING: stretches the new password, which takes about a second.
func Recover(configDir string, secrets SecretStore, recoveryCode string, newPassword string) error {
	return coded(chat.Recover(installPlatform(configDir, secrets), recoveryCode, newPassword))
}

// Reset deletes everything the install keeps in configDir, for an install that
// nothing can open any more. The next Start is a first run. Files the app keeps
// elsewhere are Kotlin's to delete.
func Reset(configDir string) error {
	return chat.Reset(installPlatform(configDir, nil))
}

// SetPassword sets, changes or removes the password Start asks for
// asynchronously. currentPassword is empty when none is set, and an empty
// newPassword removes it. The result arrives as an ActionResult (and on
// success a SetSecurityStatus event) carrying actionID.
func (a *Engine) SetPassword(currentPassword string, newPassword string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetPassword(currentPassword, newPassword, aid)
	return nil
}

// CreateRecoveryCode asynchronously creates a new recovery code, which replaces
// the one before it. On success the engine emits SetSecurityStatus,
// RecoveryCodeCreated (carrying actionID and the one-time code), and
// ActionResult{OK: true}; on failure it emits ActionResult with ErrorCode.
func (a *Engine) CreateRecoveryCode(password string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.CreateRecoveryCode(password, aid)
	return nil
}
