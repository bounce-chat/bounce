package fyneui

import (
	"errors"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/tor"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
)

// The screens between a start and the main user interface, for an install that does not open with nothing asked:
// the password, the recovery code, and the ones for an install that cannot be opened at all.  They are built when
// they are shown, since most starts show none of them, and they replace each other as the window's content.

const lockedScreenWidth = float32(420)

// lockedScreen lays out one of these screens: the logo above a column narrow enough to read
func lockedScreen(title string, content ...fyne.CanvasObject) fyne.CanvasObject {
	column := container.NewVBox(widget.NewLabelWithStyle(title, fyne.TextAlignCenter, fyne.TextStyle{Bold: true}))
	for _, object := range content {
		column.Add(object)
	}
	return container.NewCenter(
		container.NewVBox(
			container.NewCenter(makeLogo(228, 167)),
			container.New(newMinWidthLayout(lockedScreenWidth), column),
		),
	)
}

func lockedText(text string) *widget.Label {
	label := widget.NewLabel(text)
	label.Wrapping = fyne.TextWrapWord
	return label
}

// lockedMessage is the line a screen uses to say what was wrong with the last attempt, hidden while there is nothing
// to say
func lockedMessage(text string) *widget.Label {
	label := lockedText(text)
	label.Importance = widget.DangerImportance
	if text == "" {
		label.Hide()
	}
	return label
}

// open tries to open the install, with the password the user typed or an empty one when none has been asked for.
// Stretching a password and moving a database to a new key both take long enough to notice, so it happens away from
// the UI thread, behind a screen that says so.
func (ui *ui) open(password string) {
	ui.window.SetContent(lockedScreen(i18n.StartupOpening(), widget.NewProgressBarInfinite()))
	go func() {
		torNet := &tor.Network{}
		engine, err := chat.Open([]chat.Network{torNet}, []string{torNet.Name()}, ui.platform, password)
		if ui.state.closing.Load() {
			if engine != nil {
				engine.Shutdown()
			}
			return
		}
		fyne.Do(func() {
			if ui.state.closing.Load() {
				if engine != nil {
					engine.Shutdown()
				}
				return
			}
			if err != nil {
				ui.showOpenError(err, password)
				return
			}
			ui.engineOpened(engine)
			if ui.state.focused {
				ui.enteredForeground()
			}
		})
	}()
}

// showOpenError shows the screen that goes with the reason the install did not open.  password is what the attempt
// was made with, for the screens that try again.
func (ui *ui) showOpenError(err error, password string) {
	switch {
	case errors.Is(err, chat.ErrPasswordRequired):
		ui.showUnlock("")
	case errors.Is(err, chat.ErrWrongPassword):
		ui.showUnlock(i18n.LockWrongPassword())
	case errors.Is(err, chat.ErrKeystoreSecretMissing):
		ui.showRecovery(i18n.LockRecoverKeystore(), nil)
	case errors.Is(err, chat.ErrKeystoreUnavailable):
		ui.showOpenFailed(
			i18n.LockKeystoreUnavailableTitle(),
			i18n.LockKeystoreUnavailable(),
			password,
		)
	case errors.Is(err, chat.ErrKeyFileMissing):
		ui.showDeadEnd(i18n.LockDeadEndKeyFileMissing(), nil)
	case errors.Is(err, chat.ErrKeyFileDamaged):
		ui.showDeadEnd(i18n.LockDeadEndKeyFileDamaged(), nil)
	default:
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("Bounce could not be opened")
		ui.showOpenFailed(i18n.LockFailedTitle(), err.Error(), password)
	}
}

func (ui *ui) showUnlock(message string) {
	passwordEntry := widget.NewPasswordEntry()
	passwordEntry.SetPlaceHolder(i18n.LockPassword())
	passwordEntry.OnSubmitted = ui.open

	unlockButton := widget.NewButton(i18n.LockUnlock(), func() {
		ui.open(passwordEntry.Text)
	})
	unlockButton.Importance = widget.HighImportance
	forgotButton := widget.NewButton(i18n.LockForgotPassword(), func() {
		ui.showRecovery(i18n.LockRecoverForgotten(), func() {
			ui.showUnlock("")
		})
	})
	forgotButton.Importance = widget.LowImportance

	ui.window.SetContent(lockedScreen(
		i18n.LockUnlockTitle(),
		lockedMessage(message),
		passwordEntry,
		unlockButton,
		forgotButton,
	))
	ui.window.Canvas().Focus(passwordEntry)
}

// showRecovery asks for the recovery code and the password to use from now on.  back returns to the screen the
// user came from, and is nil when recovery is the only way on.
func (ui *ui) showRecovery(explanation string, back func()) {
	message := lockedMessage("")
	codeEntry := widget.NewEntry()
	codeEntry.SetPlaceHolder(i18n.LockRecoveryCode())
	passwordEntry := widget.NewPasswordEntry()
	passwordEntry.SetPlaceHolder(i18n.LockNewPassword())
	confirmEntry := widget.NewPasswordEntry()
	confirmEntry.SetPlaceHolder(i18n.LockConfirmPassword())

	var recoverButton *widget.Button
	recoverButton = widget.NewButton(i18n.LockRecover(), func() {
		if passwordEntry.Text != confirmEntry.Text {
			message.SetText(i18n.LockPasswordsDiffer())
			message.Show()
			return
		}
		code := codeEntry.Text
		password := passwordEntry.Text
		message.Hide()
		recoverButton.Disable()
		go func() {
			err := chat.Recover(ui.platform, code, password)
			fyne.Do(func() {
				switch {
				case err == nil:
					ui.showRecovered(password)
				case errors.Is(err, chat.ErrNoRecoveryCode):
					ui.showDeadEnd(i18n.LockDeadEndNeverHadCode(), nil)
				case errors.Is(err, chat.ErrMistypedRecoveryCode):
					message.SetText(i18n.LockCodeMistyped())
					message.Show()
					recoverButton.Enable()
				case errors.Is(err, chat.ErrWrongRecoveryCode):
					message.SetText(i18n.LockCodeWrong())
					message.Show()
					recoverButton.Enable()
				default:
					ui.showOpenError(err, "")
				}
			})
		}()
	})
	recoverButton.Importance = widget.HighImportance
	noCodeButton := widget.NewButton(i18n.LockNoCode(), func() {
		ui.showDeadEnd(i18n.LockDeadEndNoCode(), func() {
			ui.showRecovery(explanation, back)
		})
	})
	noCodeButton.Importance = widget.LowImportance

	content := []fyne.CanvasObject{
		lockedText(explanation),
		message,
		codeEntry,
		passwordEntry,
		confirmEntry,
		recoverButton,
		noCodeButton,
	}
	if back != nil {
		backButton := widget.NewButton(i18n.ActionBack(), back)
		backButton.Importance = widget.LowImportance
		content = append(content, backButton)
	}
	ui.window.SetContent(lockedScreen(i18n.LockRecoverTitle(), content...))
	ui.window.Canvas().Focus(codeEntry)
}

// showRecovered confirms a recovery and opens the install with the password it was given
func (ui *ui) showRecovered(password string) {
	text := i18n.LockRecoveredNoPassword()
	if password != "" {
		text = i18n.LockRecoveredPassword()
	}
	okButton := widget.NewButton(i18n.LockOpen(), func() {
		ui.open(password)
	})
	okButton.Importance = widget.HighImportance

	ui.window.SetContent(lockedScreen(
		i18n.LockRecoveredTitle(),
		lockedText(text),
		lockedText(i18n.LockRecoveredSettings()),
		okButton,
	))
}

// showDeadEnd is for an install whose data cannot be opened by anything the user has.  What is left is to start
// over on this device.  back returns to the screen the user came from, and is nil when there is none.
func (ui *ui) showDeadEnd(reason string, back func()) {
	resetButton := widget.NewButton(i18n.LockReset(), func() {
		confirmReset := dialog.NewConfirm(
			i18n.LockResetConfirmTitle(),
			i18n.LockResetConfirmBody(),
			func(reset bool) {
				if !reset {
					return
				}
				err := chat.Reset(ui.platform)
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Error("error resetting the install")
					ui.showOpenFailed(i18n.LockFailedTitle(), i18n.LockResetFailed(err.Error()), "")
					return
				}
				ui.open("")
			},
			ui.window,
		)
		confirmReset.SetConfirmText(i18n.LockResetConfirm())
		confirmReset.SetDismissText(i18n.ActionCancel())
		confirmReset.SetConfirmImportance(widget.DangerImportance)
		confirmReset.Show()
	})
	resetButton.Importance = widget.DangerImportance

	content := []fyne.CanvasObject{
		lockedText(reason),
		lockedText(i18n.LockResetExplanation()),
		resetButton,
	}
	if back != nil {
		backButton := widget.NewButton(i18n.ActionBack(), back)
		backButton.Importance = widget.LowImportance
		content = append(content, backButton)
	} else {
		quitButton := widget.NewButton(i18n.ActionQuit(), ui.Quit)
		quitButton.Importance = widget.LowImportance
		content = append(content, quitButton)
	}
	ui.window.SetContent(lockedScreen(i18n.LockDeadEndTitle(), content...))
}

// showOpenFailed is for a failure the user may be able to clear, such as a keystore that is locked, with the same
// attempt behind its button
func (ui *ui) showOpenFailed(title string, reason string, password string) {
	retryButton := widget.NewButton(i18n.LockTryAgain(), func() {
		ui.open(password)
	})
	retryButton.Importance = widget.HighImportance
	quitButton := widget.NewButton(i18n.ActionQuit(), ui.Quit)
	quitButton.Importance = widget.LowImportance

	ui.window.SetContent(lockedScreen(
		title,
		lockedText(reason),
		retryButton,
		quitButton,
	))
}
