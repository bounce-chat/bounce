package fyneui

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

func newSectionHeader(title string) *widget.Label {
	l := widget.NewLabel(title)
	l.TextStyle = fyne.TextStyle{Bold: true}
	return l
}

func newHelpLabel(text string) *widget.Label {
	l := widget.NewLabel(text)
	l.Wrapping = fyne.TextWrapWord
	return l
}

func newScreenHeader(title string, onClose func()) fyne.CanvasObject {
	titleLabel := widget.NewLabel(title)
	titleLabel.TextStyle = fyne.TextStyle{Bold: true}
	titleLabel.Truncation = fyne.TextTruncateEllipsis

	var bar fyne.CanvasObject
	if fyne.CurrentDevice().IsMobile() {
		backButton := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), onClose)
		backButton.Importance = widget.LowImportance
		bar = container.New(
			layout.NewBorderLayout(nil, nil, backButton, nil),
			backButton,
			titleLabel,
		)
	} else {
		closeButton := widget.NewButtonWithIcon("", theme.CancelIcon(), onClose)
		closeButton.Importance = widget.LowImportance
		bar = container.New(
			layout.NewBorderLayout(nil, nil, nil, closeButton),
			closeButton,
			titleLabel,
		)
	}
	return container.NewVBox(bar, widget.NewSeparator())
}

func newCopyableIDRow(label, value string, window fyne.Window) fyne.CanvasObject {
	header := widget.NewLabel(label)
	idLabel := widget.NewLabel(value)
	idLabel.Wrapping = fyne.TextWrapBreak
	copyButton := widget.NewButtonWithIcon("", theme.ContentCopyIcon(), func() {
		if window != nil {
			window.Clipboard().SetContent(value)
		}
	})
	copyButton.Importance = widget.LowImportance
	return container.NewVBox(
		header,
		container.New(
			layout.NewBorderLayout(nil, nil, nil, copyButton),
			copyButton,
			idLabel,
		),
	)
}

func formatMuteUntil(until int64, now time.Time) string {
	target := time.Unix(until, 0).Local()
	localNow := now.Local()
	y1, m1, d1 := target.Date()
	y2, m2, d2 := localNow.Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return target.Format("3:04 PM")
	}
	todayStart := time.Date(y2, m2, d2, 0, 0, 0, 0, localNow.Location())
	if target.After(todayStart) && target.Before(todayStart.AddDate(0, 0, 6)) {
		return target.Format("Mon, 3:04 PM")
	}
	return target.Format("Jan 2, 2006, 3:04 PM")
}

// configureMuteControl updates a DM or group mute button and its status subtitle
// to match Android's unified mute row: unmuted opens the duration picker; muted
// displays when the mute expires and immediately unmutes on tap.
func (ui *ui) configureMuteControl(btn *widget.Button, subtitle *widget.Label, mutedUntil int64, onSet func(int64)) {
	now := time.Now()
	switch {
	case mutedUntil == chat.MutedForever:
		btn.Text = i18n.ThreadActionUnmute()
		btn.Icon = nil
		btn.OnTapped = func() { onSet(0) }
		if subtitle != nil {
			subtitle.SetText(i18n.MuteForeverTapToUnmute())
		}
	case mutedUntil > now.Unix():
		btn.Text = i18n.ThreadActionUnmute()
		btn.Icon = nil
		btn.OnTapped = func() { onSet(0) }
		if subtitle != nil {
			subtitle.SetText(i18n.MuteUntilTapToUnmute(formatMuteUntil(mutedUntil, now)))
		}
	default:
		btn.Text = i18n.ThreadActionMute()
		btn.Icon = nil
		btn.OnTapped = func() {
			var muteMenu dialog.Dialog
			dismiss := func() {
				if fyne.CurrentDevice().IsMobile() {
					ui.mobileBack()
				} else if muteMenu != nil {
					muteMenu.Dismiss()
				}
			}
			muteFor := func(until int64) {
				onSet(until)
				dismiss()
			}
			content := container.NewVBox(
				widget.NewButton(i18n.Mute5Minutes(), func() { muteFor(time.Now().Unix() + 60*5) }),
				widget.NewButton(i18n.Mute1Hour(), func() { muteFor(time.Now().Unix() + 60*60) }),
				widget.NewButton(i18n.Mute1Day(), func() { muteFor(time.Now().Unix() + 60*60*24) }),
				widget.NewButton(i18n.Mute1Week(), func() { muteFor(time.Now().Unix() + 60*60*24*7) }),
				widget.NewButton(i18n.MuteForever(), func() { muteFor(chat.MutedForever) }),
				widget.NewButton(i18n.ActionCancel(), dismiss),
			)
			muteMenu = dialog.NewCustomWithoutButtons(i18n.MuteTitle(), content, ui.window)
			ui.showDialog(muteMenu, nil)
		}
		if subtitle != nil {
			subtitle.SetText(i18n.MuteUnmutedSubtitle())
		}
	}
	btn.Refresh()
}
