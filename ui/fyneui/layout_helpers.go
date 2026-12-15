package fyneui

import (
	"strings"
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

const (
	centeredColumnMaxWidth = float32(560)
	userBoxScrollThreshold = 7
	userBoxScrollMaxHeight = float32(300)
)

func heroAvatarSize() float32 {
	if fyne.CurrentDevice().IsMobile() {
		return 128
	}
	return 180
}

// centeredColumnLayout centers a single child horizontally, clamping its width to maxWidth on desktop
// while allowing full width on mobile or narrow windows.
type centeredColumnLayout struct {
	maxWidth float32
}

func (l *centeredColumnLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	if len(objects) == 0 {
		return fyne.NewSize(0, 0)
	}
	min := objects[0].MinSize()
	pad := theme.Padding() * 2
	return fyne.NewSize(min.Width+pad*2, min.Height+pad*2)
}

func (l *centeredColumnLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	if len(objects) == 0 {
		return
	}
	pad := theme.Padding() * 2
	availW := size.Width - pad*2
	if availW < 0 {
		availW = 0
	}
	w := availW
	if !fyne.CurrentDevice().IsMobile() && w > l.maxWidth {
		w = l.maxWidth
	}
	x := (size.Width - w) / 2
	h := objects[0].MinSize().Height
	if availH := size.Height - pad*2; availH > h {
		h = availH
	}
	objects[0].Resize(fyne.NewSize(w, h))
	objects[0].Move(fyne.NewPos(x, pad))
}

func newCenteredColumn(content fyne.CanvasObject) fyne.CanvasObject {
	return container.New(&centeredColumnLayout{maxWidth: centeredColumnMaxWidth}, content)
}

func newCenteredColumnScroll(content fyne.CanvasObject) *container.Scroll {
	return container.NewVScroll(newCenteredColumn(content))
}

// fixedHeightLayout constrains a scroll container to a fixed height (used for > 7 item user lists).
type fixedHeightLayout struct {
	height float32
}

func (l *fixedHeightLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	if len(objects) == 0 {
		return fyne.NewSize(0, l.height)
	}
	return fyne.NewSize(objects[0].MinSize().Width, l.height)
}

func (l *fixedHeightLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objects {
		o.Resize(fyne.NewSize(size.Width, l.height))
		o.Move(fyne.NewPos(0, 0))
	}
}

func newFixedHeightBox(height float32, content fyne.CanvasObject) fyne.CanvasObject {
	return container.New(&fixedHeightLayout{height: height}, content)
}

// readOnlyEntry is a selectable, non-editable entry widget (for IDs, pairing codes, and recovery codes).
type readOnlyEntry struct {
	widget.Entry
}

func newReadOnlyEntry(text string, monospace, multiLine bool) *readOnlyEntry {
	e := &readOnlyEntry{}
	e.MultiLine = multiLine
	if multiLine {
		e.Wrapping = fyne.TextWrapBreak
	}
	if monospace {
		e.TextStyle = fyne.TextStyle{Monospace: true}
	}
	e.Text = text
	e.ExtendBaseWidget(e)
	return e
}

func (e *readOnlyEntry) TypedRune(rune) {}

func (e *readOnlyEntry) TypedKey(ev *fyne.KeyEvent) {
	switch ev.Name {
	case fyne.KeyLeft, fyne.KeyRight, fyne.KeyUp, fyne.KeyDown, fyne.KeyHome, fyne.KeyEnd, fyne.KeyPageUp, fyne.KeyPageDown:
		e.Entry.TypedKey(ev)
	}
}

func (e *readOnlyEntry) TypedShortcut(sc fyne.Shortcut) {
	switch sc.(type) {
	case *fyne.ShortcutCopy, *fyne.ShortcutSelectAll:
		e.Entry.TypedShortcut(sc)
	}
}

// inlineEditRow implements the canonical inline editable text row with always-visible
// Save (checkmark, left) and Cancel (cross, right) icon buttons that enable only when dirty.
type inlineEditRow struct {
	container    *fyne.Container
	entry        *widget.Entry
	readOnlyText *widget.Label
	saveBtn      *widget.Button
	cancelBtn    *widget.Button

	baseline   string
	maxLen     int
	allowEmpty bool
	editable   bool
	updating   bool
	onSave     func(string)
}

func newInlineEditRow(initialValue, placeholder string, maxLen int, allowEmpty, editable bool, onSave func(string)) *inlineEditRow {
	r := &inlineEditRow{
		baseline:   initialValue,
		maxLen:     maxLen,
		allowEmpty: allowEmpty,
		editable:   editable,
		onSave:     onSave,
	}

	r.entry = widget.NewEntry()
	r.entry.SetPlaceHolder(placeholder)
	r.entry.SetText(initialValue)

	r.readOnlyText = widget.NewLabel(initialValue)
	r.readOnlyText.Wrapping = fyne.TextWrapWord

	r.saveBtn = widget.NewButtonWithIcon("", theme.ConfirmIcon(), func() {
		r.commit()
	})
	r.saveBtn.Importance = widget.HighImportance
	r.saveBtn.Disable()

	r.cancelBtn = widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		r.revert()
	})
	r.cancelBtn.Importance = widget.LowImportance
	r.cancelBtn.Disable()

	r.entry.OnChanged = func(val string) {
		if r.updating {
			return
		}
		if r.maxLen > 0 {
			clamped := limitRunes(val, r.maxLen)
			if clamped != val {
				r.updating = true
				r.entry.SetText(clamped)
				r.updating = false
				val = clamped
			}
		}
		r.refreshButtons()
	}
	r.entry.OnSubmitted = func(string) {
		if r.canSave() {
			r.commit()
		}
	}

	r.container = container.NewStack()
	r.rebuild()
	return r
}

func (r *inlineEditRow) rebuild() {
	if r.editable {
		actions := container.NewHBox(r.saveBtn, r.cancelBtn)
		r.container.Objects = []fyne.CanvasObject{
			container.NewBorder(nil, nil, nil, actions, r.entry),
		}
	} else {
		r.readOnlyText.SetText(r.baseline)
		r.container.Objects = []fyne.CanvasObject{r.readOnlyText}
	}
	r.container.Refresh()
}

func (r *inlineEditRow) isDirty() bool {
	return r.entry.Text != r.baseline
}

func (r *inlineEditRow) canSave() bool {
	if !r.isDirty() {
		return false
	}
	if !r.allowEmpty && strings.TrimSpace(r.entry.Text) == "" {
		return false
	}
	return true
}

func (r *inlineEditRow) refreshButtons() {
	if r.canSave() {
		r.saveBtn.Enable()
	} else {
		r.saveBtn.Disable()
	}
	if r.isDirty() {
		r.cancelBtn.Enable()
	} else {
		r.cancelBtn.Disable()
	}
}

func (r *inlineEditRow) commit() {
	if !r.canSave() {
		return
	}
	val := strings.TrimSpace(r.entry.Text)
	if r.allowEmpty && r.entry.Text == "" {
		val = ""
	}
	r.baseline = val
	r.updating = true
	r.entry.SetText(val)
	r.updating = false
	r.readOnlyText.SetText(val)
	r.refreshButtons()
	if r.onSave != nil {
		r.onSave(val)
	}
}

func (r *inlineEditRow) revert() {
	r.updating = true
	r.entry.SetText(r.baseline)
	r.updating = false
	r.refreshButtons()
}

// setValue updates the baseline value from external engine updates without clobbering active user edits.
func (r *inlineEditRow) setValue(val string) {
	dirty := r.isDirty()
	r.baseline = val
	r.readOnlyText.SetText(val)
	if !dirty {
		r.updating = true
		r.entry.SetText(val)
		r.updating = false
	}
	r.refreshButtons()
}

// resetValue forces both baseline and entry text to val.
func (r *inlineEditRow) resetValue(val string) {
	r.baseline = val
	r.readOnlyText.SetText(val)
	r.updating = true
	r.entry.SetText(val)
	r.updating = false
	r.refreshButtons()
}

func (r *inlineEditRow) setEditable(editable bool) {
	if r.editable == editable {
		return
	}
	r.editable = editable
	r.rebuild()
}

func (r *inlineEditRow) object() fyne.CanvasObject {
	return r.container
}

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

	backButton := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), onClose)
	backButton.Importance = widget.LowImportance
	bar := container.New(
		layout.NewBorderLayout(nil, nil, backButton, nil),
		backButton,
		titleLabel,
	)
	return container.NewVBox(bar, widget.NewSeparator())
}

func newCopyableIDRow(label, value string, window fyne.Window) fyne.CanvasObject {
	prefix := label
	if prefix != "" && !strings.HasSuffix(prefix, ":") {
		prefix += ":"
	}
	header := widget.NewLabel(prefix)
	idEntry := newReadOnlyEntry(value, true, false)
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
			idEntry,
		),
	)
}

func formatMuteUntil(until int64, now time.Time) string {
	target := safeUnixTime(until)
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
