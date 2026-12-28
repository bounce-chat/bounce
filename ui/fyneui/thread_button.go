package fyneui

import (
	"image/color"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

var threadButtonHeight = float32(64)

type threadButton struct {
	widget.BaseWidget
	rowBackground             *canvas.Rectangle
	selected                  bool
	threadImage               *defaultImage
	threadName                *widget.RichText
	mutedIcon                 *widget.Icon
	lastMessage               *widget.RichText
	draft                     *widget.RichText
	lastMessageHasStatus      bool
	typingIndicator           *typingIndicator
	threadNameFadeOut         *canvas.LinearGradient
	lastMessageTimeBackground *canvas.Rectangle
	lastMessageTimeFadeOut    *canvas.LinearGradient
	defaultTextFadeOut        *canvas.LinearGradient
	unreadCounterTextFadeOut  *canvas.LinearGradient
	unreadCounterBackground   *canvas.Rectangle
	unreadCounterCircle       *canvas.Circle
	unreadCounterText         *widget.RichText
	lastMessageTimeText       *widget.RichText
	lastMessageTime           time.Time
	statusIcons               *fyne.Container
	pending                   *themedImage
	synced                    *themedImage
	delivered                 *themedImage
	read                      *themedImage
	errorIcon                 *themedImage
	unreadCount               int
	clicked                   func()
	secondaryClicked          func(fyne.Position)
}

func newThreadButtonTemplate(fileGetter func(chat.ID) ([]byte, error)) *threadButton {
	pending := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/pending.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/pending.png"),
		iconSize,
		iconSize,
	)
	pending.image.Translucency = 0.4
	pending.Hide()

	synced := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/synced.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/synced.png"),
		iconSize,
		iconSize,
	)
	synced.image.Translucency = 0.4
	synced.Hide()

	delivered := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/delivered.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/delivered.png"),
		iconSize,
		iconSize,
	)
	delivered.image.Translucency = 0.4
	delivered.Hide()

	read := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/read.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/read.png"),
		iconSize,
		iconSize,
	)
	read.image.Translucency = 0.4
	read.Hide()

	errorIcon := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/error.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/error.png"),
		iconSize,
		iconSize,
	)
	errorIcon.image.Translucency = 0.4
	errorIcon.Hide()

	rowBg := canvas.NewRectangle(color.Transparent)
	rowBg.CornerRadius = theme.InputRadiusSize()
	mutedIcon := widget.NewIcon(theme.VolumeMuteIcon())
	mutedIcon.Hide()

	tb := &threadButton{
		rowBackground: rowBg,
		threadImage:   newDefaultImage(chat.NilID, []chat.ID{}, "", 64, fileGetter, nil),
		mutedIcon:     mutedIcon,
		threadName: widget.NewRichText(
			&widget.TextSegment{
				Style: widget.RichTextStyle{
					Inline:   true,
					SizeName: theme.SizeNameSubHeadingText,
				},
				Text: "",
			},
			&widget.TextSegment{
				Style: widget.RichTextStyle{
					Inline:    true,
					SizeName:  theme.SizeNameCaptionText,
					ColorName: theme.ColorNamePlaceHolder,
					TextStyle: fyne.TextStyle{Italic: true},
				},
				Text: "",
			},
		),
		lastMessage: widget.NewRichText(
			&widget.TextSegment{
				Style: widget.RichTextStyle{
					Inline: true,
					TextStyle: fyne.TextStyle{
						Bold: true,
					},
				},
				Text: "",
			},
			&widget.TextSegment{
				Text: "",
			},
		),
		draft: widget.NewRichText(
			&widget.TextSegment{
				Style: widget.RichTextStyle{
					Inline: true,
					TextStyle: fyne.TextStyle{
						Bold: true,
					},
				},
				Text: "",
			},
			&widget.TextSegment{
				Text: "",
			},
		),
		typingIndicator: newTypingIndicator(typingIndicatorModeText, fileGetter),
		threadNameFadeOut: canvas.NewLinearGradient(
			color.RGBA{},
			theme.Color(theme.ColorNameBackground),
			270,
		),
		lastMessageTimeBackground: canvas.NewRectangle(theme.Color(theme.ColorNameBackground)),
		lastMessageTimeFadeOut: canvas.NewLinearGradient(
			color.RGBA{},
			theme.Color(theme.ColorNameBackground),
			270,
		),
		defaultTextFadeOut: canvas.NewLinearGradient(
			color.RGBA{},
			theme.Color(theme.ColorNameBackground),
			270,
		),
		unreadCounterTextFadeOut: canvas.NewLinearGradient(
			color.RGBA{},
			theme.Color(theme.ColorNameBackground),
			270,
		),
		unreadCounterBackground: canvas.NewRectangle(theme.Color(theme.ColorNameBackground)),
		unreadCounterCircle: canvas.NewCircle(color.RGBA{
			R: 0x21,
			G: 0x7e,
			B: 0xff,
			A: 0xff,
		}),
		unreadCounterText: widget.NewRichText(&widget.TextSegment{
			Style: widget.RichTextStyle{
				Alignment: fyne.TextAlignCenter,
				SizeName:  theme.SizeNameCaptionText,
				ColorName: theme.ColorNameForegroundOnPrimary,
			},
			Text: "",
		}),
		lastMessageTimeText: widget.NewRichText(&widget.TextSegment{
			Style: widget.RichTextStyle{
				SizeName: theme.SizeNameCaptionText,
			},
			Text: "",
		}),
		statusIcons: container.NewStack(
			pending,
			synced,
			delivered,
			read,
			errorIcon,
		),
		pending:   pending,
		synced:    synced,
		delivered: delivered,
		read:      read,
		errorIcon: errorIcon,
		clicked:   nil,
	}
	tb.ExtendBaseWidget(tb)
	return tb
}

func (tb *threadButton) setSelected(selected bool) {
	if tb.selected != selected {
		tb.selected = selected
		tb.setTheme()
	}
}

func (tb *threadButton) setContent(tbd *threadButtonData) {
	if tbd.isNoteToSelf {
		tb.threadName.Segments[0].(*widget.TextSegment).Text = i18n.ContactsNoteToSelf()
	} else {
		tb.threadName.Segments[0].(*widget.TextSegment).Text = tbd.name
	}
	tb.threadName.Segments[1].(*widget.TextSegment).Text = ""
	tb.threadName.Refresh()

	tb.clicked = tbd.clicked
	tb.secondaryClicked = tbd.secondaryClicked

	previousID := tb.threadImage.id
	previousNote := tb.threadImage.noteToSelf
	tb.threadImage.id = tbd.id
	tb.threadImage.images = tbd.images
	if tbd.isNoteToSelf != previousNote {
		tb.threadImage.setNoteToSelf(tbd.isNoteToSelf)
	} else if !tbd.isNoteToSelf && (tbd.id != previousID || !sameImages(tbd.images, tb.threadImage.images)) {
		tb.threadImage.Refresh()
	}
	tb.threadImage.clicked = tbd.clicked
	tb.threadImage.setString(tbd.initials)
	tb.threadImage.setOnline(tbd.online && !tbd.isNoteToSelf)

	if tbd.muted {
		tb.mutedIcon.Show()
	} else {
		tb.mutedIcon.Hide()
	}

	if tbd.draft == "" {
		tb.draft.Segments[1].(*widget.TextSegment).Text = ""
		tb.draft.Hide()
		tb.lastMessageHasStatus = tbd.showLastMessageState
		tb.lastMessage.Segments[0].(*widget.TextSegment).Text = tbd.lastMessageSegmentOne
		tb.lastMessage.Segments[0].(*widget.TextSegment).Style.TextStyle.Italic = tbd.lastMessageSegmentOneItalic
		tb.lastMessage.Segments[0].(*widget.TextSegment).Style.TextStyle.Bold = tbd.lastMessageSegmentOneBold
		tb.lastMessage.Segments[1].(*widget.TextSegment).Text = tbd.lastMessageSegmentTwo
		tb.lastMessage.Refresh()
		tb.lastMessage.Show()
	} else {
		tb.draft.Segments[0].(*widget.TextSegment).Text = i18n.ThreadDraftPrefix()
		tb.draft.Segments[0].(*widget.TextSegment).Style.TextStyle.Italic = true
		tb.draft.Segments[0].(*widget.TextSegment).Style.TextStyle.Bold = true
		tb.draft.Segments[1].(*widget.TextSegment).Text = strings.ReplaceAll(tbd.draft, "\n", " ") // TODO: use non-platform-specific newlines?
		tb.draft.Segments[1].(*widget.TextSegment).Style.TextStyle.Italic = true
		tb.draft.Refresh()
		tb.lastMessage.Hide()
		tb.draft.Show()
	}

	if tbd.showLastMessageState && tbd.draft == "" {
		if tbd.unreadCount == 0 {
			switch tbd.lastMessageState {
			case statePending:
				tb.pending.Show()
				tb.synced.Hide()
				tb.delivered.Hide()
				tb.read.Hide()
				tb.errorIcon.Hide()
			case stateSynced:
				tb.pending.Hide()
				tb.synced.Show()
				tb.delivered.Hide()
				tb.read.Hide()
				tb.errorIcon.Hide()
			case stateDelivered:
				tb.pending.Hide()
				tb.synced.Hide()
				tb.delivered.Show()
				tb.read.Hide()
				tb.errorIcon.Hide()
			case stateRead:
				tb.pending.Hide()
				tb.synced.Hide()
				tb.delivered.Hide()
				tb.read.Show()
				tb.errorIcon.Hide()
			case stateError:
				tb.pending.Hide()
				tb.synced.Hide()
				tb.delivered.Hide()
				tb.read.Hide()
				tb.errorIcon.Show()
			}
			tb.statusIcons.Show()
			tb.statusIcons.Refresh()

			tb.unreadCounterTextFadeOut.Show()
			tb.unreadCounterBackground.Show()
		}
	} else {
		tb.statusIcons.Hide()
	}

	tb.typingIndicator.setUsers(tbd.typing)
	if len(tb.typingIndicator.icons) == 0 {
		tb.typingIndicator.stopAnimating()
		tb.typingIndicator.Hide()
	} else {
		tb.draft.Hide()
		tb.lastMessage.Hide()
		tb.statusIcons.Hide()
		tb.typingIndicator.startAnimating()
		tb.typingIndicator.Show()
	}
	tb.typingIndicator.updateObjects()
	tb.typingIndicator.Refresh()

	tb.lastMessageTime = tbd.lastMessageTime
	tb.updateLastMessageTimeText()

	tb.unreadCount = tbd.unreadCount
	tb.displayCorrectUnreadCount()
	tb.setTheme()
}

func (tb *threadButton) updateLastMessageTimeText() {
	if tb.lastMessageTime.IsZero() || tb.lastMessageTime.Unix() <= 0 {
		tb.lastMessageTimeText.Segments[0].(*widget.TextSegment).Text = ""
		tb.lastMessageTimeText.Hide()
		tb.lastMessageTimeBackground.Hide()
		tb.lastMessageTimeFadeOut.Hide()
		return
	}
	t := safeUnixTime(tb.lastMessageTime.Unix())
	now := time.Now()
	elapsed := now.Sub(t)
	if elapsed < 0 {
		elapsed = 0
	}
	displayTime := ""

	switch {
	case elapsed < time.Minute:
		displayTime = i18n.TimeNow()
	case elapsed < time.Hour:
		displayTime = i18n.TimeMinutesShort(int(elapsed.Minutes()))
	case elapsed < 24*time.Hour && sameLocalDay(t, now):
		displayTime = i18n.TimeHoursShort(int(elapsed.Hours()))
	case elapsed < 7*24*time.Hour:
		displayTime = t.Format("Mon")
	case t.Year() == now.Year():
		displayTime = t.Format("Jan 2")
	default:
		displayTime = t.Format("Jan 2, 2006")
	}

	tb.lastMessageTimeText.Segments[0].(*widget.TextSegment).Text = displayTime
	tb.lastMessageTimeBackground.Show()
	tb.lastMessageTimeFadeOut.Show()
	tb.lastMessageTimeText.Show()
	tb.lastMessageTimeText.Refresh()
}

func (tb *threadButton) displayCorrectUnreadCount() {
	if tb.unreadCount < 0 {
		tb.unreadCount = 0
	}

	if tb.unreadCount == 0 {
		tb.unreadCounterText.Hide()
		if !tb.statusIcons.Visible() {
			tb.unreadCounterTextFadeOut.Hide()
			tb.unreadCounterBackground.Hide()
		}
		tb.unreadCounterCircle.Hide()
	} else {
		tb.statusIcons.Hide()
		unreadCountDisplay := strconv.Itoa(tb.unreadCount)
		if tb.unreadCount > 999 {
			unreadCountDisplay = i18n.ThreadUnreadOverflow()
		}
		tb.unreadCounterText.Segments[0].(*widget.TextSegment).Text = unreadCountDisplay
		tb.unreadCounterText.Refresh()
		tb.unreadCounterText.Show()
		tb.unreadCounterTextFadeOut.Show()
		tb.unreadCounterBackground.Show()
		tb.unreadCounterCircle.Show()
	}
}

func (tb *threadButton) Tapped(*fyne.PointEvent) {
	if tb.clicked != nil {
		tb.clicked()
	}
}

func (tb *threadButton) TappedSecondary(pe *fyne.PointEvent) {
	if tb.secondaryClicked != nil {
		tb.secondaryClicked(pe.AbsolutePosition)
	}
}

func (tb *threadButton) MouseIn(*desktop.MouseEvent) {
}

func (tb *threadButton) MouseMoved(*desktop.MouseEvent) {
}

func (tb *threadButton) MouseOut() {
}

func (tb *threadButton) rowBgColor() color.Color {
	bg := theme.Color(theme.ColorNameBackground)
	if tb.selected {
		return blendColor(bg, theme.Color(theme.ColorNameHover))
	}
	return bg
}

func (tb *threadButton) setTheme() {
	if tb.selected {
		tb.rowBackground.FillColor = tb.rowBgColor()
	} else {
		tb.rowBackground.FillColor = color.Transparent
	}
	tb.rowBackground.CornerRadius = theme.InputRadiusSize()
	tb.rowBackground.Refresh()

	fadeBg := tb.rowBgColor()
	tb.threadNameFadeOut.EndColor = fadeBg
	tb.threadNameFadeOut.Refresh()

	tb.lastMessageTimeBackground.FillColor = fadeBg
	tb.lastMessageTimeBackground.Refresh()

	tb.lastMessageTimeFadeOut.EndColor = fadeBg
	tb.lastMessageTimeFadeOut.Refresh()

	tb.defaultTextFadeOut.EndColor = fadeBg
	tb.defaultTextFadeOut.Refresh()

	tb.unreadCounterTextFadeOut.EndColor = fadeBg
	tb.unreadCounterTextFadeOut.Refresh()

	tb.unreadCounterBackground.FillColor = fadeBg
	tb.unreadCounterBackground.Refresh()
}

func (tb *threadButton) CreateRenderer() fyne.WidgetRenderer {
	tb.ExtendBaseWidget(tb)

	tbr := &threadButtonRenderer{
		threadButton: tb,
		objects: []fyne.CanvasObject{
			tb.rowBackground,
			tb.threadImage,
			tb.threadName,
			tb.lastMessage,
			tb.draft,
			tb.typingIndicator,
			tb.threadNameFadeOut,
			tb.lastMessageTimeBackground,
			tb.lastMessageTimeFadeOut,
			tb.defaultTextFadeOut,
			tb.unreadCounterTextFadeOut,
			tb.unreadCounterBackground,
			tb.unreadCounterCircle,
			tb.unreadCounterText,
			tb.mutedIcon,
			tb.lastMessageTimeText,
			tb.statusIcons,
		},
	}

	return tbr
}

type threadButtonRenderer struct {
	threadButton *threadButton
	objects      []fyne.CanvasObject
}

func (tbr *threadButtonRenderer) Destroy() {}

func (tbr *threadButtonRenderer) Layout(size fyne.Size) {
	tbr.threadButton.rowBackground.Resize(size)
	tbr.threadButton.rowBackground.Move(fyne.Position{})
	tbr.threadButton.threadImage.Resize(fyne.Size{Width: threadButtonHeight, Height: threadButtonHeight})
	tbr.threadButton.threadImage.Move(fyne.Position{
		X: 0,
		Y: 0,
	})
	tbr.threadButton.threadName.Move(fyne.Position{
		X: threadButtonHeight,
		Y: 0 - theme.Padding()*2,
	})

	tbr.threadButton.typingIndicator.Resize(tbr.threadButton.typingIndicator.MinSize())
	tbr.threadButton.typingIndicator.Move(fyne.Position{
		X: threadButtonHeight,
		Y: threadButtonHeight - tbr.threadButton.typingIndicator.MinSize().Height + theme.Padding(),
	})
	tbr.threadButton.lastMessage.Move(fyne.Position{
		X: threadButtonHeight,
		Y: threadButtonHeight - tbr.threadButton.lastMessage.MinSize().Height + theme.Padding(),
	})
	tbr.threadButton.draft.Move(fyne.Position{
		X: threadButtonHeight,
		Y: threadButtonHeight - tbr.threadButton.draft.MinSize().Height + theme.Padding(),
	})
	tbr.threadButton.threadNameFadeOut.Resize(fyne.Size{Width: (threadButtonHeight / 4) + theme.Padding(), Height: threadButtonHeight / 2})
	tbr.threadButton.threadNameFadeOut.Move(fyne.Position{
		X: size.Width - threadButtonHeight/4,
		Y: 0,
	})
	tbr.threadButton.defaultTextFadeOut.Resize(fyne.Size{Width: (threadButtonHeight / 4) + theme.Padding(), Height: threadButtonHeight / 2})
	tbr.threadButton.defaultTextFadeOut.Move(fyne.Position{
		X: size.Width - threadButtonHeight/4,
		Y: threadButtonHeight / 2,
	})

	if tbr.threadButton.unreadCounterText.Visible() {
		tbr.threadButton.unreadCounterCircle.Resize(fyne.Size{Width: threadButtonHeight / 2, Height: threadButtonHeight / 2})
		tbr.threadButton.unreadCounterCircle.Move(fyne.Position{
			X: size.Width - threadButtonHeight/2,
			Y: threadButtonHeight / 2,
		})
		tbr.threadButton.unreadCounterText.Move(fyne.Position{
			X: size.Width - threadButtonHeight/4,
			Y: threadButtonHeight / 2,
		})
		tbr.threadButton.unreadCounterTextFadeOut.Resize(fyne.Size{Width: threadButtonHeight / 4, Height: threadButtonHeight / 2})
		tbr.threadButton.unreadCounterTextFadeOut.Move(fyne.Position{
			X: size.Width - threadButtonHeight/2 - threadButtonHeight/4,
			Y: threadButtonHeight / 2,
		})
		tbr.threadButton.unreadCounterBackground.Resize(fyne.Size{Width: (threadButtonHeight / 2) + theme.Padding(), Height: threadButtonHeight / 2})
		tbr.threadButton.unreadCounterBackground.Move(fyne.Position{
			X: size.Width - threadButtonHeight/2,
			Y: threadButtonHeight / 2,
		})

		tbr.threadButton.statusIcons.Hide()
	}

	if tbr.threadButton.statusIcons.Visible() {
		tbr.threadButton.statusIcons.Resize(fyne.Size{Width: theme.IconInlineSize(), Height: theme.IconInlineSize()})
		tbr.threadButton.statusIcons.Move(fyne.Position{
			X: size.Width - theme.IconInlineSize() - theme.Padding(),
			Y: size.Height - theme.IconInlineSize() - theme.Padding(),
		})

		tbr.threadButton.unreadCounterTextFadeOut.Resize(fyne.Size{Width: theme.IconInlineSize(), Height: theme.IconInlineSize()})
		tbr.threadButton.unreadCounterTextFadeOut.Move(fyne.Position{
			X: size.Width - theme.IconInlineSize() - theme.IconInlineSize(),
			Y: size.Height - theme.IconInlineSize() - theme.Padding(),
		})
		tbr.threadButton.unreadCounterBackground.Resize(fyne.Size{Width: theme.IconInlineSize(), Height: theme.IconInlineSize()})
		tbr.threadButton.unreadCounterBackground.Move(fyne.Position{
			X: size.Width - theme.IconInlineSize(),
			Y: size.Height - theme.IconInlineSize() - theme.Padding(),
		})
	}

	timeMin := tbr.threadButton.lastMessageTimeText.MinSize()
	timeX := size.Width - timeMin.Width + theme.Padding()
	tbr.threadButton.lastMessageTimeText.Move(fyne.Position{
		X: timeX,
		Y: 0,
	})
	rightBlockX := timeX
	rightBlockW := timeMin.Width
	if tbr.threadButton.mutedIcon.Visible() {
		muteSz := theme.IconInlineSize() * 0.8
		muteX := timeX - muteSz
		if !tbr.threadButton.lastMessageTimeText.Visible() {
			muteX = size.Width - muteSz - theme.Padding()
		}
		tbr.threadButton.mutedIcon.Resize(fyne.NewSize(muteSz, muteSz))
		tbr.threadButton.mutedIcon.Move(fyne.NewPos(muteX, theme.Padding()))
		rightBlockX = muteX
		rightBlockW = size.Width - muteX
	}
	tbr.threadButton.lastMessageTimeBackground.Resize(fyne.NewSize(rightBlockW, timeMin.Height))
	tbr.threadButton.lastMessageTimeBackground.Move(fyne.Position{
		X: rightBlockX,
		Y: 0,
	})
	tbr.threadButton.lastMessageTimeFadeOut.Resize(fyne.Size{Width: threadButtonHeight / 4, Height: threadButtonHeight / 2})
	tbr.threadButton.lastMessageTimeFadeOut.Move(fyne.Position{
		X: rightBlockX - threadButtonHeight/4,
		Y: 0,
	})
}

func (tbr *threadButtonRenderer) MinSize() fyne.Size {
	return fyne.Size{Width: threadButtonHeight * 5, Height: threadButtonHeight}
}

func (tbr *threadButtonRenderer) Objects() []fyne.CanvasObject {
	return tbr.objects
}

func (tbr *threadButtonRenderer) Refresh() {
	for _, obj := range tbr.Objects() {
		obj.Refresh()
	}

	if tbr.threadButton.typingIndicator.Visible() {
		tbr.threadButton.lastMessage.Hide()
		tbr.threadButton.draft.Hide()
		tbr.threadButton.statusIcons.Hide()
	} else {
		if len(tbr.threadButton.draft.Segments[1].(*widget.TextSegment).Text) > 0 {
			tbr.threadButton.draft.Show()
		} else {
			tbr.threadButton.lastMessage.Show()
		}
		if tbr.threadButton.lastMessageHasStatus {
			tbr.threadButton.unreadCounterTextFadeOut.Show()
			tbr.threadButton.unreadCounterBackground.Show()
			tbr.threadButton.statusIcons.Show()
		}
	}
}

type threadButtonData struct {
	id                          chat.ID
	name                        string
	initials                    string
	images                      []chat.ID
	clicked                     func()
	secondaryClicked            func(fyne.Position)
	online                      bool
	muted                       bool
	isNoteToSelf                bool
	lastMessageSegmentOne       string
	lastMessageSegmentOneItalic bool
	lastMessageSegmentOneBold   bool
	lastMessageSegmentTwo       string
	draft                       string
	lastMessageState            int
	showLastMessageState        bool
	unreadCount                 int
	lastMessageTime             time.Time
	typing                      []*user
}

func (tbd *threadButtonData) setName(name, initials string) {
	tbd.name = name
	tbd.initials = initials
}

func (tbd *threadButtonData) setLastMessage(name, text string, status bool) { // TODO: will need to detect when a user's name changes and they are the last message and update it here, or reference by ID
	text = previewOf(text)
	tbd.showLastMessageState = status
	tbd.lastMessageSegmentOne = name + ": "
	tbd.lastMessageSegmentOneItalic = false
	tbd.lastMessageSegmentOneBold = true
	tbd.lastMessageSegmentTwo = strings.ReplaceAll(text, "\n", " ") // TODO: use non-platform-specific newlines?
}

func (tbd *threadButtonData) setLastAction(text string, status bool) {
	tbd.showLastMessageState = status
	tbd.lastMessageSegmentOne = text
	tbd.lastMessageSegmentOneItalic = true
	tbd.lastMessageSegmentOneBold = false
	tbd.lastMessageSegmentTwo = ""
}

func (tbd *threadButtonData) setDraft(text string) {
	tbd.draft = previewOf(text)
}

// The thread button shows at most this many characters of a message or draft
const previewRunes = 200

// previewOf shortens text for a thread button, cutting between characters rather than inside one
func previewOf(text string) string {
	if utf8.RuneCountInString(text) <= previewRunes {
		return text
	}
	return string([]rune(text)[:previewRunes])
}

func (tbd *threadButtonData) setShowLastMessageState(state int) {
	tbd.lastMessageState = state
	tbd.showLastMessageState = true
}

func (tbd *threadButtonData) hideLastMessageState() {
	tbd.showLastMessageState = false
}

func (tbd *threadButtonData) setLastMessageTime(timestamp time.Time) {
	tbd.lastMessageTime = timestamp
}

func (tbd *threadButtonData) setUnreadCount(n int) {
	tbd.unreadCount = n
}

func (tbd *threadButtonData) showTypingUser(u *user) {
	for _, di := range tbd.typing {
		if di.id == u.id {
			return
		}
	}

	tbd.typing = append(tbd.typing, u)
}

func (tbd *threadButtonData) hideTypingUser(userID chat.ID) {
	usersWithoutUser := []*user{}

	for _, u := range tbd.typing {
		if u.id != userID {
			usersWithoutUser = append(usersWithoutUser, u)
		}
	}

	tbd.typing = usersWithoutUser
}

func sameImages(old, updated []chat.ID) bool {
	if len(old) != len(updated) {
		return false
	}
	for i, val := range old {
		if updated[i] != val {
			return false
		}
	}
	return true
}
