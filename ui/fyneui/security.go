package fyneui

import (
	"errors"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

// How the install is protected on this device, and the user's side of it: the password, the recovery code, and the
// desktop-only banner that suggests a recovery code to somebody who never opens the settings

const recoveryBannerDismissed = "recoveryBannerDismissed"

const securityDialogWidth = float32(420)

// securityErrorText is what the user is told when a change to how the install is protected was refused
func securityErrorText(res chat.ActionResult) string {
	switch res.ErrorCode {
	case chat.ErrorWrongPassword:
		return i18n.SecurityErrorWrongPassword()
	case chat.ErrorPasswordRequired:
		return i18n.SecurityErrorPasswordRequired()
	case chat.ErrorKeystoreUnavailable:
		return i18n.SecurityErrorKeystoreUnavailable()
	case chat.ErrorKeystoreSecretMissing:
		return i18n.SecurityErrorKeystoreMissing()
	case chat.ErrorRollUnfinished:
		return i18n.SecurityErrorRestartFirst()
	}
	return i18n.SecurityErrorOther(res.Error)
}

// buildSecurity makes the security section of the settings and the recovery code banner of the main view.  Both
// are filled in by refreshSecurity.
func (ui *ui) buildSecurity() {
	ui.widgets.settings.securityStatus = widget.NewLabel("")
	ui.widgets.settings.securityHelp = newHelpLabel(i18n.SecurityHelpDesktop())
	ui.widgets.settings.setPassword = widget.NewButton(i18n.SecuritySetPassword(), ui.showSetPassword)
	ui.widgets.settings.removePassword = widget.NewButton(i18n.SecurityRemovePassword(), ui.showRemovePassword)
	ui.widgets.settings.recoveryCodeStatus = widget.NewLabel("")
	ui.widgets.settings.createRecoveryCode = widget.NewButton(i18n.SecurityCreateCode(), ui.showCreateRecoveryCode)

	ui.widgets.recoveryBannerText = widget.NewLabel("")
	createButton := widget.NewButton(i18n.SecurityCreateCode(), ui.showCreateRecoveryCode)
	dismissButton := widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		ui.app.Preferences().SetBool(recoveryBannerDismissed, true)
		ui.containers.recoveryBanner.Hide()
	})
	dismissButton.Importance = widget.LowImportance
	ui.containers.recoveryBanner = container.NewVBox(
		container.NewBorder(nil, nil, nil, container.NewHBox(createButton, dismissButton), ui.widgets.recoveryBannerText),
		widget.NewSeparator(),
	)
	ui.containers.recoveryBanner.Hide()
}

// refreshSecurity brings the security section and the banner in line with the latest known security status.
func (ui *ui) refreshSecurity() {
	ui.applySecurityStatus(ui.state.security)
}

func (ui *ui) applySecurityStatus(status chat.SecurityStatus) {
	ui.state.security = status
	protected := status.KeystoreUsed || status.PasswordSet

	switch {
	case status.KeystoreUsed && status.PasswordSet:
		ui.widgets.settings.securityStatus.SetText(i18n.SecurityStatusKeystorePassword())
	case status.KeystoreUsed:
		ui.widgets.settings.securityStatus.SetText(i18n.SecurityStatusKeystore())
	case status.PasswordSet:
		ui.widgets.settings.securityStatus.SetText(i18n.SecurityStatusPassword())
	default:
		ui.widgets.settings.securityStatus.SetText(i18n.SecurityStatusNone())
	}

	switch {
	case !protected:
		ui.widgets.settings.securityHelp.SetText(i18n.SecurityHelpUnprotected())
	case fyne.CurrentDevice().IsMobile():
		ui.widgets.settings.securityHelp.SetText(i18n.SecurityHelpMobile())
	default:
		ui.widgets.settings.securityHelp.SetText(i18n.SecurityHelpDesktop())
	}

	if status.PasswordSet {
		ui.widgets.settings.setPassword.SetText(i18n.SecurityChangePassword())
		ui.widgets.settings.removePassword.Show()
	} else {
		ui.widgets.settings.setPassword.SetText(i18n.SecuritySetPassword())
		ui.widgets.settings.removePassword.Hide()
	}

	switch {
	case !protected:
		ui.widgets.settings.recoveryCodeStatus.SetText(i18n.SecurityRecoveryUnavailable())
		ui.widgets.settings.createRecoveryCode.Hide()
	case status.RecoveryCodeCreatedAt == 0:
		ui.widgets.settings.recoveryCodeStatus.SetText(i18n.SecurityRecoveryNone())
		ui.widgets.settings.createRecoveryCode.SetText(i18n.SecurityCreateCode())
		ui.widgets.settings.createRecoveryCode.Show()
	default:
		created := time.Unix(status.RecoveryCodeCreatedAt, 0).Format("2 Jan 2006")
		ui.widgets.settings.recoveryCodeStatus.SetText(i18n.SecurityRecoveryCreated(created))
		ui.widgets.settings.createRecoveryCode.SetText(i18n.SecurityCreateNewCode())
		ui.widgets.settings.createRecoveryCode.Show()
	}

	// The banner is desktop-only, for an install that has something to lose and somebody to lose it with:
	// protected, with no recovery code, and with a first contact made.
	if status.PasswordSet {
		ui.widgets.recoveryBannerText.SetText(i18n.RecoveryBannerPassword())
	} else {
		ui.widgets.recoveryBannerText.SetText(i18n.RecoveryBannerKeystore())
	}
	if !fyne.CurrentDevice().IsMobile() && protected && status.RecoveryCodeCreatedAt == 0 && len(ui.users.alphabetized()) > 1 && !ui.app.Preferences().Bool(recoveryBannerDismissed) {
		ui.containers.recoveryBanner.Show()
	} else {
		ui.containers.recoveryBanner.Hide()
	}
}

// securityDialog lays out the content of one of the dialogs below, in a column wide enough for a sentence to wrap in
func securityDialog(content ...fyne.CanvasObject) fyne.CanvasObject {
	return container.New(newMinWidthLayout(securityDialogWidth), container.NewVBox(content...))
}

func (ui *ui) showSetPassword() {
	before := ui.state.security
	var setPasswordDialog dialog.Dialog

	message := lockedMessage("")
	currentEntry := widget.NewPasswordEntry()
	currentEntry.SetPlaceHolder(i18n.SecurityCurrentPassword())
	if !before.PasswordSet {
		currentEntry.Hide()
	}
	passwordEntry := widget.NewPasswordEntry()
	passwordEntry.SetPlaceHolder(i18n.SecurityNewPassword())
	confirmEntry := widget.NewPasswordEntry()
	confirmEntry.SetPlaceHolder(i18n.SecurityConfirmPassword())

	var saveButton *widget.Button
	saveButton = widget.NewButton(i18n.SecuritySetPassword(), func() {
		if passwordEntry.Text == "" {
			message.SetText(i18n.SecurityEnterNewPassword())
			message.Show()
			return
		}
		if passwordEntry.Text != confirmEntry.Text {
			message.SetText(i18n.SecurityPasswordsDiffer())
			message.Show()
			return
		}
		current := currentEntry.Text
		password := passwordEntry.Text
		message.Hide()
		saveButton.Disable()
		id := ui.onAction(func(res chat.ActionResult) {
			if !res.OK {
				message.SetText(securityErrorText(res))
				message.Show()
				saveButton.Enable()
				return
			}
			setPasswordDialog.Hide()
			ui.showPasswordSet(before, password)
		})
		ui.bounce.SetPassword(current, password, id)
	})
	saveButton.Importance = widget.HighImportance
	cancelButton := widget.NewButton(i18n.ActionCancel(), func() {
		setPasswordDialog.Hide()
	})

	title := i18n.SecuritySetPassword()
	if before.PasswordSet {
		title = i18n.SecurityChangePassword()
	}
	consequences := i18n.SecurityPasswordConsequencesDesktop()
	if fyne.CurrentDevice().IsMobile() {
		consequences = i18n.SecurityPasswordConsequencesMobile()
	}
	setPasswordDialog = dialog.NewCustomWithoutButtons(
		title,
		securityDialog(
			lockedText(consequences),
			message,
			currentEntry,
			passwordEntry,
			confirmEntry,
			container.NewGridWithColumns(2, cancelButton, saveButton),
		),
		ui.window,
	)
	ui.showDialog(setPasswordDialog, nil)
}

// showPasswordSet confirms a new password, and offers a recovery code to an install that has none.  before is how
// the install was protected until now.
func (ui *ui) showPasswordSet(before chat.SecurityStatus, password string) {
	title := i18n.SecurityPasswordSetTitle()
	text := i18n.SecurityPasswordSet()
	if before.PasswordSet {
		title = i18n.SecurityPasswordChangedTitle()
		text = i18n.SecurityPasswordChanged()
	}
	if !before.KeystoreUsed && !before.PasswordSet {
		text = i18n.SecurityPasswordSetRestart()
	}
	if ui.state.security.RecoveryCodeCreatedAt != 0 {
		ui.showDialog(dialog.NewCustom(title, i18n.ActionOk(), securityDialog(lockedText(text)), ui.window), nil)
		return
	}

	ui.showDialog(
		dialog.NewCustomConfirm(
			title,
			i18n.SecurityCreateCode(),
			i18n.SecurityNotNow(),
			securityDialog(lockedText(text), lockedText(i18n.SecurityCodeExplanation())),
			func(create bool) {
				if !create {
					return
				}
				id := ui.onRecoveryCode(
					func(code string) {
						ui.showRecoveryCode(code)
					},
					func(res chat.ActionResult) {
						if !res.OK {
							ui.showDialog(dialog.NewError(errors.New(securityErrorText(res)), ui.window), nil)
						}
					},
				)
				ui.bounce.CreateRecoveryCode(password, id)
			},
			ui.window,
		),
		nil,
	)
}

func (ui *ui) showRemovePassword() {
	var removePasswordDialog dialog.Dialog

	text := i18n.SecurityRemoveKeepsKeystore()
	if !ui.state.security.KeystoreUsed {
		text = i18n.SecurityRemoveUnprotected()
	}
	message := lockedMessage("")
	currentEntry := widget.NewPasswordEntry()
	currentEntry.SetPlaceHolder(i18n.SecurityCurrentPassword())

	var removeButton *widget.Button
	removeButton = widget.NewButton(i18n.SecurityRemovePassword(), func() {
		current := currentEntry.Text
		message.Hide()
		removeButton.Disable()
		id := ui.onAction(func(res chat.ActionResult) {
			if !res.OK {
				message.SetText(securityErrorText(res))
				message.Show()
				removeButton.Enable()
				return
			}
			removePasswordDialog.Hide()
		})
		ui.bounce.SetPassword(current, "", id)
	})
	removeButton.Importance = widget.DangerImportance
	cancelButton := widget.NewButton(i18n.ActionCancel(), func() {
		removePasswordDialog.Hide()
	})

	removePasswordDialog = dialog.NewCustomWithoutButtons(
		i18n.SecurityRemovePassword(),
		securityDialog(
			lockedText(text),
			message,
			currentEntry,
			container.NewGridWithColumns(2, cancelButton, removeButton),
		),
		ui.window,
	)
	ui.showDialog(removePasswordDialog, nil)
}

func (ui *ui) showCreateRecoveryCode() {
	status := ui.state.security
	var createDialog dialog.Dialog

	text := i18n.SecurityCodeExplanation()
	if status.RecoveryCodeCreatedAt != 0 {
		text = i18n.SecurityCodeExplanation() + "\n\n" + i18n.SecurityCodeReplaces()
	}
	message := lockedMessage("")
	passwordEntry := widget.NewPasswordEntry()
	passwordEntry.SetPlaceHolder(i18n.SecurityPassword())
	if !status.PasswordSet {
		passwordEntry.Hide()
	}

	var createButton *widget.Button
	createButton = widget.NewButton(i18n.SecurityCreateCode(), func() {
		password := passwordEntry.Text
		message.Hide()
		createButton.Disable()
		id := ui.onRecoveryCode(
			func(code string) {
				createDialog.Hide()
				ui.showRecoveryCode(code)
			},
			func(res chat.ActionResult) {
				if !res.OK {
					message.SetText(securityErrorText(res))
					message.Show()
					createButton.Enable()
				}
			},
		)
		ui.bounce.CreateRecoveryCode(password, id)
	})
	createButton.Importance = widget.HighImportance
	cancelButton := widget.NewButton(i18n.ActionCancel(), func() {
		createDialog.Hide()
	})

	createDialog = dialog.NewCustomWithoutButtons(
		i18n.SecurityCodeDialogTitle(),
		securityDialog(
			lockedText(text),
			message,
			passwordEntry,
			container.NewGridWithColumns(2, cancelButton, createButton),
		),
		ui.window,
	)
	ui.showDialog(createDialog, nil)
}

// showRecoveryCode shows a recovery code the one time it can be shown, as two rows of four groups
func (ui *ui) showRecoveryCode(code string) {
	var codeDialog dialog.Dialog

	rows := container.NewVBox()
	groups := strings.Split(code, "-")
	for len(groups) > 0 {
		row := groups[:min(4, len(groups))]
		groups = groups[len(row):]
		rows.Add(widget.NewRichText(&widget.TextSegment{
			Text: strings.Join(row, "-"),
			Style: widget.RichTextStyle{
				Alignment: fyne.TextAlignCenter,
				SizeName:  theme.SizeNameSubHeadingText,
				TextStyle: fyne.TextStyle{Monospace: true},
			},
		}))
	}
	copyButton := widget.NewButtonWithIcon(i18n.ActionCopy(), theme.ContentCopyIcon(), func() {
		ui.app.Clipboard().SetContent(code)
	})
	doneButton := widget.NewButton(i18n.SecurityCodeDone(), func() {
		codeDialog.Hide()
	})
	doneButton.Importance = widget.HighImportance

	codeDialog = dialog.NewCustomWithoutButtons(
		i18n.SecurityCodeTitle(),
		securityDialog(
			lockedText(i18n.SecurityCodeInstructions()),
			rows,
			container.NewGridWithColumns(2, copyButton, doneButton),
		),
		ui.window,
	)
	ui.showDialog(codeDialog, nil)
}
