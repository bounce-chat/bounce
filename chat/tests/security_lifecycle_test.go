package tests

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
)

func TestPasswordLifecycleAndRestart(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")

	// Set initial password.
	from := alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetPassword("", "s3cret-pass", id)
	})
	st := awaitEventFrom(t, alice, from, defaultTimeout, func(chat.SetSecurityStatus) bool { return true })
	assert.True(t, st.Status.PasswordSet)
	assert.True(t, st.Status.KeystoreUsed)

	// Opening without password or with wrong password fails with typed errors.
	err := alice.TryRestart(t, "")
	assert.IsError(t, err, chat.ErrPasswordRequired)

	err = alice.TryRestart(t, "wrong-pass")
	assert.IsError(t, err, chat.ErrWrongPassword)

	// Opening with the right password succeeds and preserves profile.
	alice.Restart(t, "s3cret-pass")
	assert.True(t, alice.InitialState().Profile != nil)
	assert.Equal(t, "Alice", alice.InitialState().Profile.Name)
	assert.True(t, alice.InitialState().SecurityStatus.PasswordSet)

	// Changing password with wrong current password fails with ErrorWrongPassword.
	res := alice.DoAction(t, func(id chat.ID) {
		alice.Engine().SetPassword("bad-current", "new-pass", id)
	})
	assert.False(t, res.OK)
	assert.Equal(t, chat.ErrorWrongPassword, res.ErrorCode)

	// Change password then remove it.
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetPassword("s3cret-pass", "new-pass", id)
	})
	alice.Restart(t, "new-pass")

	from = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetPassword("new-pass", "", id)
	})
	st = awaitEventFrom(t, alice, from, defaultTimeout, func(chat.SetSecurityStatus) bool { return true })
	assert.False(t, st.Status.PasswordSet)

	alice.Restart(t, "")
	assert.Equal(t, "Alice", alice.InitialState().Profile.Name)
}

func TestRecoveryCodeKeystoreLossAndReset(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	originalUserID := alice.UserID()

	// Create recovery code.
	from := alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().CreateRecoveryCode("", id)
	})
	rec := awaitEventFrom(t, alice, from, defaultTimeout, func(chat.RecoveryCodeCreated) bool { return true })
	assert.True(t, rec.Code != "")

	// Simulate keystore unavailability -> ErrKeystoreUnavailable (never resets or generates).
	alice.Shutdown()
	alice.secrets.SetUnavailable(errors.New("keyring locked"))
	err := alice.TryRestart(t, "")
	assert.IsError(t, err, chat.ErrKeystoreUnavailable)

	// Simulate lost keystore secret -> ErrKeystoreSecretMissing.
	alice.secrets.SetUnavailable(nil)
	alice.secrets.Clear()
	err = alice.TryRestart(t, "")
	assert.IsError(t, err, chat.ErrKeystoreSecretMissing)

	// Mistyped recovery code is rejected cleanly.
	mistyped := rec.Code[:len(rec.Code)-1] + "X"
	if mistyped == rec.Code {
		mistyped = rec.Code[:len(rec.Code)-1] + "Y"
	}
	err = chat.Recover(alice.platform, mistyped, "")
	assert.IsError(t, err, chat.ErrMistypedRecoveryCode)

	// Valid recovery code restores access and optionally sets a new password.
	assert.NoError(t, chat.Recover(alice.platform, rec.Code, "recovered-pass"))
	alice.Restart(t, "recovered-pass")
	assert.Equal(t, originalUserID, alice.UserID())
	assert.Equal(t, "Alice", alice.InitialState().Profile.Name)

	// Reset wipes install data while preserving logs, so next Open starts fresh.
	alice.Shutdown()
	logPath := filepath.Join(alice.platform.ConfigDirectory, "bounce-log.txt")
	assert.NoError(t, os.WriteFile(logPath, []byte("keep-me\n"), 0600))

	assert.NoError(t, chat.Reset(alice.platform))
	_, statErr := os.Stat(logPath)
	assert.NoError(t, statErr)

	alice.Restart(t, "")
	assert.True(t, alice.InitialState().Profile == nil)
}

func TestUnwrappedInstallFirstPasswordRollsMasterKey(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	// Open without a keystore -> unwrapped install.
	c := openTestClient(t, mesh, clientOptions{withKeystore: false})
	awaitEvent(t, c, func(chat.NetworkOnline) bool { return true })
	c.MustAction(t, func(id chat.ID) {
		c.Engine().SetProfile("Unwrapped", nil, "dev", id)
	})

	// Unwrapped install cannot create a recovery code.
	res := c.DoAction(t, func(id chat.ID) {
		c.Engine().CreateRecoveryCode("", id)
	})
	assert.False(t, res.OK)
	assert.Equal(t, chat.ErrorInstallUnwrapped, res.ErrorCode)

	// Setting a first password queues a master-key roll that finishes on next Open.
	c.MustAction(t, func(id chat.ID) {
		c.Engine().SetPassword("", "first-pass", id)
	})
	assert.Equal(t, 0, c.networks[0].RekeyCount())

	c.Restart(t, "first-pass")
	assert.Equal(t, 1, c.networks[0].RekeyCount())
	assert.Equal(t, "Unwrapped", c.InitialState().Profile.Name)
}
