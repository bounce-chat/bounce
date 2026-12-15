package fyneui

import (
	"errors"
	"image"
	"image/color"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bbrks/go-blurhash"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
	"golang.org/x/image/draw"
)

var iconSize = float32(12)
var bufferSize = float32(30)
var imageAttachmentWidth = float32(300)
var unmergedVerticalBuffer = float32(4)

var maxRunes = 500

var mergeModeStandalone = 0
var mergeModeTop = 1
var mergeModeMiddle = 2
var mergeModeBottom = 3

var statePending = 0
var stateSynced = 1
var stateDelivered = 2
var stateRead = 3
var stateError = 4

var wordWrapRE = regexp.MustCompile(`\s*\S+`)

// Thumbnails of the image attachments shown in chat bubbles, so that scrolling back to a message neither reads its
// attachments from disk nor decodes them again
var imageAttachmentThumbnails = newThumbnailCache(64 << 20)

type chatBubble struct {
	widget.BaseWidget
	id                    chat.ID
	rawText               string
	curImages             []*chat.ImageAttachment
	curFiles              []*chat.FileAttachment
	outgoing              bool
	direct                bool
	writtenAt             int64
	mergeMode             int
	username              *widget.RichText
	message               *widget.RichText
	imageAttachments      *fyne.Container
	fileAttachments       *fyne.Container
	icon                  *defaultImage
	background            *canvas.Rectangle
	decorations           *fyne.Container
	timestamp             *canvas.Text
	disappearingIcon      *themedImage
	statusIcons           *fyne.Container
	pending               *themedImage
	synced                *themedImage
	delivered             *themedImage
	read                  *themedImage
	errorIcon             *themedImage
	tooLong               bool
	readMore              *nohoverButton
	readMoreBackground    *canvas.Rectangle
	chunks                []string
	chunkLengths          []float32
	maxTextWidth          float32
	maxMessageWidth       float32
	fileIsDownloaded      func(chat.ID) bool
	fileIsEmbedded        func(chat.ID) bool
	fileIsWanted          func(chat.ID) bool
	saveFile              func(string, chat.ID)
	cancelDownload        func(chat.ID)
	getFileData           func(chat.ID) ([]byte, error)
	window                fyne.Window
	threads               *threadStore
	users                 *userStore
	openDM                func(*user) *directMessage
	showContactProfile    func(*user)
	showDialog            func(dialog.Dialog, func())
	newChatBubbleTemplate func() *chatBubble
	openThread            func(*directMessage)
	showImageViewer       func([]*chat.ImageAttachment, int)
	mobileBack            func()
}

func (ui *ui) newChatBubbleTemplate() *chatBubble {
	message := widget.NewRichText(&widget.TextSegment{
		Text: "",
		Style: widget.RichTextStyle{
			SizeName: theme.SizeNameText,
		},
	})
	message.Wrapping = fyne.TextWrapWord

	username := widget.NewRichText(
		&widget.TextSegment{
			Text: "",
			Style: widget.RichTextStyle{
				TextStyle: fyne.TextStyle{
					Bold: true,
				},
				SizeName: theme.SizeNameText,
			},
		},
	)
	username.Truncation = fyne.TextTruncateEllipsis
	username.Hide()

	timestamp := canvas.NewText("", theme.Color(theme.ColorNameForeground))
	timestamp.TextSize = theme.TextSize() * 0.6

	disappearingIcon := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/disappears.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/disappears.png"),
		iconSize,
		iconSize,
	)
	disappearingIcon.image.Translucency = 0.3
	disappearingIcon.Hide()

	pending := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/pending.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/pending.png"),
		iconSize,
		iconSize,
	)
	pending.image.Translucency = 0.3
	pending.Hide()

	synced := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/synced.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/synced.png"),
		iconSize,
		iconSize,
	)
	synced.image.Translucency = 0.3
	synced.Hide()

	delivered := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/delivered.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/delivered.png"),
		iconSize,
		iconSize,
	)
	delivered.image.Translucency = 0.3
	delivered.Hide()

	read := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/read.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/read.png"),
		iconSize,
		iconSize,
	)
	read.image.Translucency = 0.5
	read.Hide()

	errorIcon := newThemedImage(
		newEmbeddedResource("icons/chat_bubble/white/png/error.png"),
		newEmbeddedResource("icons/chat_bubble/black/png/error.png"),
		iconSize,
		iconSize,
	)
	errorIcon.image.Translucency = 0.3
	errorIcon.Hide()

	cb := &chatBubble{
		message:          message,
		username:         username,
		icon:             newDefaultImage(chat.NilID, nil, "", theme.IconInlineSize(), ui.bounce.GetFileData, nil),
		imageAttachments: container.New(layout.NewRowWrapLayout()),
		fileAttachments:  container.NewVBox(),
		background: &canvas.Rectangle{
			CornerRadius: 15,
		},
		timestamp:        timestamp,
		disappearingIcon: disappearingIcon,
		statusIcons: container.NewStack(
			pending,
			synced,
			delivered,
			read,
			errorIcon,
		),
		pending:            pending,
		synced:             synced,
		delivered:          delivered,
		read:               read,
		errorIcon:          errorIcon,
		readMore:           newNoHoverButton(i18n.ReadmoreReadMore(), func() {}, nil),
		readMoreBackground: &canvas.Rectangle{},
		fileIsDownloaded:   ui.bounce.FileDownloaded,
		fileIsEmbedded:     ui.bounce.FileEmbedded,
		fileIsWanted:       ui.bounce.FileWanted,
		saveFile: func(name string, attachmentID chat.ID) {
			d := dialog.NewFileSave(func(writer fyne.URIWriteCloser, err error) {
				if err != nil {
					return
				}

				if writer == nil {
					return
				}

				if ui.bounce.FileEmbedded(attachmentID) {
					data, err := ui.bounce.GetFileData(attachmentID)
					if err != nil {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Error("error getting data for file attachment")
						ui.showDialog(dialog.NewError(errors.New(i18n.ConvSaveFailed()), ui.window), nil)
					} else {
						writer.Write(data)
					}
					writer.Close()
				} else {
					writer.Close()
					os.Remove(writer.URI().Path())
					ui.bounce.DownloadFileToDisk(attachmentID, writer.URI().Path())
				}
			}, ui.window)
			d.SetFileName(sanitizeFilename(name))
			d.Show()
		},
		cancelDownload: func(attachmentID chat.ID) {
			ui.bounce.CancelDownload(attachmentID)

			messageID, ok := ui.messages.getMessageWithFile(attachmentID)
			if !ok {
				log.WithFields(log.Fields{
					"file_id": messageID,
				}).Warn("message not found with file while trying to cancel progress")
				return
			}

			t, ok := ui.threads.withItem(messageID)
			if !ok {
				log.WithFields(log.Fields{
					"message_id": messageID,
				}).Warn("thread not found with message")
				return
			}

			fyne.Do(func() {
				t.chatHistoryScroll().Refresh()
			})
		},
		getFileData:           ui.bounce.GetFileData,
		window:                ui.window,
		showDialog:            ui.showDialog,
		newChatBubbleTemplate: ui.newChatBubbleTemplate,
		threads:               ui.threads,
		users:                 ui.users,
		openDM:                ui.openDM,
		showContactProfile:    ui.showContactProfile,
		openThread: func(dm *directMessage) {
			ui.displayThread(dm)
			ui.bounce.UserConnectionDesired(dm.user.id)
		},
		showImageViewer: ui.showImageViewer,
		mobileBack:      ui.mobileBack,
	}
	cb.readMore.Importance = widget.LowImportance

	cb.decorations = container.NewHBox(
		cb.timestamp,
		cb.disappearingIcon,
		cb.statusIcons,
	)

	cb.ExtendBaseWidget(cb)
	return cb
}

func (cb *chatBubble) setData(m *chatBubbleData) {
	cb.id = m.id
	cb.rawText = m.text
	cb.curImages = m.imageAttachments
	cb.curFiles = m.fileAttachments
	cb.mergeMode = m.mergeMode
	cb.direct = m.direct
	cb.tooLong = len([]rune(m.text)) > maxRunes

	colorName := colorNameIncomingChatBubble
	if m.outgoing {
		colorName = colorNameOutgoingChatBubble
	}
	cb.background.FillColor = theme.Color(colorName)
	cb.background.Refresh()

	if cb.tooLong {
		cb.readMore.OnTapped = func() {
			var displayFull dialog.Dialog
			fullText := widget.NewRichText(linkifyMessageSegments(m.text)...)
			fullText.Wrapping = fyne.TextWrapWord

			metaLabel := widget.NewLabel(formatFullTimestamp(m.writtenAt))
			copyBtn := widget.NewButtonWithIcon(i18n.ActionCopy(), theme.ContentCopyIcon(), func() {
				if cb.window != nil {
					cb.window.Clipboard().SetContent(m.text)
				}
			})
			closeBtn := widget.NewButton(i18n.ActionClose(), func() {
				displayFull.Dismiss()
			})
			closeBtn.Importance = widget.HighImportance

			topBar := container.NewBorder(nil, nil, metaLabel, nil)
			bottomBar := container.NewBorder(nil, nil, copyBtn, closeBtn)
			content := container.NewBorder(
				container.NewVBox(topBar, widget.NewSeparator()),
				container.NewVBox(widget.NewSeparator(), bottomBar),
				nil,
				nil,
				container.NewVScroll(container.NewPadded(fullText)),
			)

			displayFull = dialog.NewCustomWithoutButtons(i18n.ReadmoreDialogTitle(), content, cb.window)
			canvasSize := cb.window.Canvas().Size()
			w := canvasSize.Width * 0.75
			if w > 640 {
				w = 640
			}
			h := canvasSize.Height * 0.75
			if fyne.CurrentDevice().IsMobile() {
				w = canvasSize.Width - 40
				h = canvasSize.Height - 120
			}
			displayFull.Resize(fyne.NewSize(w, h))
			displayFull.Refresh()
			cb.showDialog(displayFull, nil)
		}
		cb.readMore.Show()
		cb.readMoreBackground.FillColor = theme.Color(colorName)
		cb.readMoreBackground.Show()
	} else {
		cb.readMoreBackground.Hide()
		cb.readMore.Hide()
	}

	if !m.direct && !m.outgoing {
		cb.username.Segments[0].(*widget.TextSegment).Text = m.username
		cb.username.Segments[0].(*widget.TextSegment).Style.ColorName = fyne.ThemeColorName("id:" + m.author.String())
		cb.username.Refresh()
		cb.username.Show()

		cb.icon.foregroundText.Text = m.initials
		cb.icon.foregroundText.Color = color.RGBA{0xff, 0xff, 0xff, 0xff}
		cb.icon.id = m.author
		cb.icon.images = m.iconImages
		cb.icon.clicked = func() {
			var d dialog.Dialog
			viewImage := container.NewCenter(newDefaultImage(m.author, m.iconImages, m.initials, 128, cb.getFileData, func() {
				if len(m.iconImages) == 0 {
					return
				}
				imageID := m.iconImages[len(m.iconImages)-1]
				if _, err := cb.getFileData(imageID); err != nil {
					return
				}
				if fyne.CurrentDevice().IsMobile() {
					cb.mobileBack()
				} else {
					d.Dismiss()
				}
				cb.showImageViewer([]*chat.ImageAttachment{{ID: imageID}}, 0)
			}))
			name := widget.NewLabel(m.username)
			name.Truncation = fyne.TextTruncateEllipsis
			name.Alignment = fyne.TextAlignCenter
			sizedName := container.New(
				newMinWidthLayout(150),
				name,
			)
			message := widget.NewButton(i18n.UserCardMessage(), func() {
				dm, ok := cb.threads.getDM(m.author)
				if !ok {
					u, ok := cb.users.get(m.author)
					if !ok {
						log.WithFields(log.Fields{
							"user_id": m.author,
						}).Error("cannot open DM for unknown user")
						return
					}
					dm = cb.openDM(u)
					if dm == nil {
						return
					}
				}
				if fyne.CurrentDevice().IsMobile() {
					cb.mobileBack()
				} else {
					d.Dismiss()
				}
				cb.openThread(dm)
			})
			editUser := widget.NewButton(i18n.UserCardDetails(), func() {
				u, ok := cb.users.get(m.author)
				if !ok {
					log.WithFields(log.Fields{
						"user_id": m.author,
					}).Error("cannot open profile for unknown user")
					return
				}
				if fyne.CurrentDevice().IsMobile() {
					cb.mobileBack()
				} else {
					d.Dismiss()
				}
				cb.showContactProfile(u)
			})
			closeButton := widget.NewButton(i18n.ActionClose(), func() {
				if fyne.CurrentDevice().IsMobile() {
					cb.mobileBack()
				} else {
					d.Dismiss()
				}
			})
			content := container.NewVBox(
				viewImage,
				sizedName,
				message,
				editUser,
				closeButton,
			)
			d = dialog.NewCustomWithoutButtons(i18n.ContactProfileTitle(), content, cb.window)
			cb.showDialog(d, nil)
		}
		cb.icon.setBackground()
		cb.icon.Refresh()
		cb.icon.Show()
	} else {
		cb.icon.Hide()
		cb.username.Hide()
	}

	if m.text != "" {
		if cb.tooLong {
			cb.message.Segments = linkifyMessageSegments(string([]rune(m.text)[:maxRunes]) + "…")
		} else {
			cb.message.Segments = linkifyMessageSegments(m.text)
		}
		cb.message.Show()
		cb.message.Refresh()
	} else {
		cb.message.Hide()
	}

	cb.imageAttachments.Objects = []fyne.CanvasObject{}
	if len(m.imageAttachments) > 0 {
		var size float32
		if len(m.imageAttachments) == 1 {
			cb.imageAttachments.Layout = layout.NewVBoxLayout()
			size = imageAttachmentWidth
			if m.imageAttachments[0].Width > 0 && m.imageAttachments[0].Width < int(size) {
				size = float32(m.imageAttachments[0].Width)
				if size < 50 {
					size = 50
				}
			}
		} else {
			cb.imageAttachments.Layout = layout.NewGridLayout(2)
			size = (imageAttachmentWidth - theme.Padding()) / 2
		}

		for i, attachment := range m.imageAttachments {
			idx := i
			thumb, err := cb.thumbnail(attachment, size)
			if err != nil {
				log.WithFields(log.Fields{
					"error":   err.Error(),
					"file_id": attachment.ID,
				}).Error("cannot display image attachment")
				continue
			}
			cb.imageAttachments.Add(
				newClickableImage(
					"",
					canvas.NewImageFromImage(thumb),
					size,
					size,
					false,
					func() { m.imageDisplay(m.imageAttachments, idx) },
				),
			)
		}
		cb.imageAttachments.Show()
		cb.imageAttachments.Refresh()
	} else {
		cb.imageAttachments.Hide()
	}
	cb.fileAttachments.Objects = []fyne.CanvasObject{}
	if len(m.fileAttachments) > 0 {
		for _, attachment := range m.fileAttachments {
			att := attachment
			pma := newMessageAttachment(att.ID, att.Name, att.Size)

			if !cb.fileIsEmbedded(att.ID) && cb.fileIsWanted(att.ID) && !cb.fileIsDownloaded(att.ID) {
				pma.progress.Value = att.Progress
				pma.progress.Show()
				pma.action = newNoHoverButton("", func() { cb.cancelDownload(att.ID) }, theme.CancelIcon())
			} else {
				pma.action = newNoHoverButton("", func() { cb.saveFile(att.Name, att.ID) }, theme.DownloadIcon())
				pma.progress.Hide()
			}
			pma.action.Importance = widget.LowImportance

			if cb.fileIsEmbedded(att.ID) && !cb.fileIsDownloaded(att.ID) {
				pma.size.Text = i18n.ConvReceiving()
				pma.action.Disable()
			} else {
				pma.action.Enable()
			}

			cb.fileAttachments.Add(pma)
		}

		cb.fileAttachments.Show()
		cb.fileAttachments.Refresh()
	} else {
		cb.fileAttachments.Hide()
	}

	cb.maxMessageWidth = fyne.MeasureText(
		longestLine(m.text),
		theme.Size(theme.SizeNameText),
		fyne.TextStyle{},
	).Width
	usernameWidth := fyne.MeasureText(
		m.username,
		theme.Size(cb.username.Segments[0].(*widget.TextSegment).Style.SizeName),
		cb.username.Segments[0].(*widget.TextSegment).Style.TextStyle,
	).Width + theme.Padding()

	cb.outgoing = m.outgoing

	cb.writtenAt = m.writtenAt
	cb.updateDisplayTime()

	if m.expiresAt != 0 {
		cb.disappearingIcon.Show()
	} else {
		cb.disappearingIcon.Hide()
	}

	if !m.outgoing {
		cb.statusIcons.Hide()
	} else {
		switch m.state {
		case statePending:
			cb.pending.Show()
			cb.synced.Hide()
			cb.delivered.Hide()
			cb.read.Hide()
			cb.errorIcon.Hide()
		case stateSynced:
			cb.pending.Hide()
			cb.synced.Show()
			cb.delivered.Hide()
			cb.read.Hide()
			cb.errorIcon.Hide()
		case stateDelivered:
			cb.pending.Hide()
			cb.synced.Hide()
			cb.delivered.Show()
			cb.read.Hide()
			cb.errorIcon.Hide()
		case stateRead:
			cb.pending.Hide()
			cb.synced.Hide()
			cb.delivered.Hide()
			cb.read.Show()
			cb.errorIcon.Hide()
		case stateError:
			cb.pending.Hide()
			cb.synced.Hide()
			cb.delivered.Hide()
			cb.read.Hide()
			cb.errorIcon.Show()
		}
		cb.statusIcons.Show()
		cb.statusIcons.Refresh()
	}

	switch m.mergeMode {
	case mergeModeTop:
		if !m.outgoing {
			cb.icon.Hide()
		}
		cb.decorations.Hide()
	case mergeModeMiddle:
		if !m.outgoing {
			cb.icon.Hide()
			cb.username.Hide()
		}
		cb.decorations.Hide()
	case mergeModeBottom:
		if !m.outgoing {
			cb.username.Hide()
		}
		cb.decorations.Refresh()
		cb.decorations.Show()
	case mergeModeStandalone:
		cb.decorations.Refresh()
		cb.decorations.Show()
	}

	cb.maxTextWidth = cb.maxMessageWidth
	if cb.username.Visible() && usernameWidth > cb.maxMessageWidth {
		cb.maxTextWidth = usernameWidth
	}

	// Chunk out text for word wrapping calculations used to see if decorations need a new line
	lines := strings.Split(m.text, "\n")
	lastLine := lines[len(lines)-1]
	cb.chunks = wordWrapRE.FindAllString(lastLine, -1)

	cb.chunkLengths = []float32{}
	for _, c := range cb.chunks {
		cb.chunkLengths = append(
			cb.chunkLengths,
			fyne.MeasureText(
				c,
				theme.Size(theme.SizeNameText),
				fyne.TextStyle{},
			).Width,
		)
	}
}

func (cb *chatBubble) updateDisplayTime() {
	cb.timestamp.Text = timestampString(cb.writtenAt, time.Now())
}

func (cb *chatBubble) Tapped(e *fyne.PointEvent) {
	if cb.icon.Visible() {
		if e.Position.X > theme.Padding() && e.Position.X < cb.icon.MinSize().Width+theme.Padding() {
			if e.Position.Y > cb.Size().Height-cb.icon.MinSize().Height && e.Position.Y < cb.Size().Height {
				if cb.icon.clicked != nil {
					cb.icon.clicked()
				}
			}
		}
	}
}

func (cb *chatBubble) TappedSecondary(pe *fyne.PointEvent) {
	if cb.window == nil {
		return
	}
	var items []*fyne.MenuItem
	if ts := formatFullTimestamp(cb.writtenAt); ts != "" {
		tsItem := fyne.NewMenuItem(ts, nil)
		tsItem.Disabled = true
		items = append(items, tsItem, fyne.NewMenuItemSeparator())
	}
	if cb.rawText != "" {
		text := cb.rawText
		items = append(items, fyne.NewMenuItem(i18n.ConvCopyText(), func() {
			cb.window.Clipboard().SetContent(text)
		}))
	}
	for _, img := range cb.curImages {
		att := img
		if cb.fileIsDownloaded(att.ID) {
			label := i18n.ConvSaveAttachment()
			if len(cb.curImages)+len(cb.curFiles) > 1 && att.Name != "" {
				label = i18n.ConvSaveAttachment() + ": " + sanitizeFilename(att.Name)
			}
			items = append(items, fyne.NewMenuItem(label, func() {
				name := att.Name
				if name == "" {
					if data, err := cb.getFileData(att.ID); err == nil {
						name = "photo" + detectImageExtension(data)
					} else {
						name = "photo.png"
					}
				}
				cb.saveFile(name, att.ID)
			}))
		}
	}
	for _, f := range cb.curFiles {
		att := f
		if !cb.fileIsEmbedded(att.ID) || cb.fileIsDownloaded(att.ID) {
			label := i18n.ConvSaveAttachment()
			if len(cb.curImages)+len(cb.curFiles) > 1 && att.Name != "" {
				label = i18n.ConvSaveAttachment() + ": " + sanitizeFilename(att.Name)
			}
			items = append(items, fyne.NewMenuItem(label, func() {
				cb.saveFile(att.Name, att.ID)
			}))
		}
	}
	if len(items) == 0 {
		return
	}
	pop := widget.NewPopUpMenu(fyne.NewMenu("", items...), cb.window.Canvas())
	pop.ShowAtPosition(pe.AbsolutePosition)
}

func (cb *chatBubble) CreateRenderer() fyne.WidgetRenderer {
	cb.ExtendBaseWidget(cb)

	return &chatBubbleRenderer{
		cb: cb,
		objects: []fyne.CanvasObject{
			cb.background,
			cb.decorations,
			cb.username,
			cb.message,
			cb.icon,
			cb.imageAttachments,
			cb.fileAttachments,
			cb.readMoreBackground,
			cb.readMore,
		},
	}
}

type chatBubbleRenderer struct {
	cb                   *chatBubble
	objects              []fyne.CanvasObject
	decorationsOnNewLine bool
}

func (cbr *chatBubbleRenderer) shiftForIcon() bool {
	if cbr.cb.icon.Visible() {
		return true
	}

	if !cbr.cb.outgoing && !cbr.cb.direct && (cbr.cb.mergeMode == mergeModeTop || cbr.cb.mergeMode == mergeModeMiddle) {
		return true
	}
	return false
}

func (cbr *chatBubbleRenderer) iconSize() float32 {
	return theme.IconInlineSize()
}

func (cbr *chatBubbleRenderer) Refresh() {
	cbr.cb.timestamp.Color = theme.Color(theme.ColorNameForeground)
	cbr.cb.updateDisplayTime()
	cbr.Layout(cbr.cb.Size())

	for _, obj := range cbr.Objects() {
		obj.Refresh()
	}
}

func (cbr *chatBubbleRenderer) Layout(size fyne.Size) {
	// Define the largest possible bounds of the chat bubble within this size
	top := float32(0)
	bottom := size.Height
	left := float32(0) + theme.Padding()
	right := size.Width - theme.Padding()

	switch cbr.cb.mergeMode {
	case mergeModeStandalone:
		top += unmergedVerticalBuffer
		bottom -= unmergedVerticalBuffer
	case mergeModeTop:
		top += unmergedVerticalBuffer
	case mergeModeBottom:
		bottom -= unmergedVerticalBuffer
	}

	if cbr.cb.outgoing {
		left += bufferSize
	} else {
		right -= bufferSize
		if cbr.shiftForIcon() {
			left += cbr.iconSize() + theme.Padding()
		}
	}

	// Figure out the widest we would want to make this chat bubble
	maximumDesiredWidth := cbr.cb.maxTextWidth + theme.Padding()*4

	decorationsWidth := cbr.cb.decorations.MinSize().Width + theme.Padding()
	if cbr.cb.decorations.Visible() {
		cbr.decorationsOnNewLine = cbr.cb.decoratorNeedsNewLine(
			right-left-theme.Padding()*4,
			cbr.cb.decorations.MinSize().Width,
		)
		if cbr.decorationsOnNewLine {
			if decorationsWidth > maximumDesiredWidth {
				maximumDesiredWidth = decorationsWidth + theme.Padding()*2
			}
		} else {
			messageAndDecorations := cbr.cb.maxMessageWidth + decorationsWidth + theme.Padding()*4
			if messageAndDecorations > maximumDesiredWidth {
				maximumDesiredWidth = messageAndDecorations
			}
		}
	}

	if cbr.cb.fileAttachments.Visible() {
		max := float32(0)
		for _, attachment := range cbr.cb.fileAttachments.Objects {
			ideal := attachment.(*messageAttachment).idealWidth() + theme.Padding()*4
			if ideal > max {
				max = ideal
			}
		}
		if max > maximumDesiredWidth {
			if max > imageAttachmentWidth {
				maximumDesiredWidth = imageAttachmentWidth + theme.Padding()*4
			} else {
				maximumDesiredWidth = max
			}
		}
	}

	if cbr.cb.imageAttachments.Visible() {
		maximumDesiredWidth = imageAttachmentWidth + theme.Padding()*4
	}

	width := right - left
	height := bottom - top
	if maximumDesiredWidth < width {
		width = maximumDesiredWidth
	}
	if cbr.cb.outgoing {
		left = size.Width - width
		// Make room for scroll bar
		left -= theme.Padding()
		right -= theme.Padding()
	} else {
		right = left + width
	}

	// Place the background and icon
	cbr.cb.background.Resize(fyne.Size{Height: height, Width: width})
	cbr.cb.background.Move(fyne.Position{X: left, Y: top})

	if cbr.cb.icon.Visible() {
		cbr.cb.icon.Move(fyne.Position{X: theme.Padding(), Y: bottom - cbr.iconSize()})
	}

	// Place each widget from top to bottom
	topEdge := top
	if cbr.cb.username.Visible() {
		cbr.cb.username.Resize(fyne.Size{Height: height, Width: width})
		cbr.cb.username.Move(fyne.Position{X: left, Y: top})
		topEdge += cbr.cb.username.MinSize().Height
	}

	if cbr.cb.imageAttachments.Visible() {
		if !cbr.cb.username.Visible() {
			topEdge += theme.Padding()
		}
		cbr.cb.imageAttachments.Resize(fyne.Size{Height: height, Width: width})
		cbr.cb.imageAttachments.Move(fyne.Position{X: left + theme.Padding()*2, Y: topEdge})
		topEdge += cbr.cb.imageAttachments.MinSize().Height
	}

	if cbr.cb.fileAttachments.Visible() {
		if cbr.cb.imageAttachments.Visible() || (!cbr.cb.imageAttachments.Visible() && !cbr.cb.username.Visible() && (cbr.cb.decorations.Visible() || cbr.cb.message.Visible())) {
			topEdge += theme.Padding()
		}
		cbr.cb.fileAttachments.Resize(fyne.Size{Height: height, Width: width})
		cbr.cb.fileAttachments.Move(fyne.Position{X: left + theme.Padding()*2, Y: topEdge})
		topEdge += cbr.cb.fileAttachments.MinSize().Height
	}

	if cbr.cb.message.Visible() {
		cbr.cb.message.Resize(fyne.Size{Height: height, Width: width})
		cbr.cb.message.Move(fyne.Position{X: left, Y: topEdge})
	}

	if cbr.cb.decorations.Visible() {
		cbr.cb.decorations.Resize(cbr.cb.decorations.MinSize())
		cbr.cb.decorations.Move(fyne.Position{X: right - decorationsWidth + theme.Padding(), Y: bottom - cbr.cb.decorations.MinSize().Height - theme.Padding()})
	}
	if cbr.cb.readMore.Visible() {
		cbr.cb.readMore.Resize(cbr.cb.readMore.MinSize())
		readMoreX := right - cbr.cb.readMore.MinSize().Width + theme.Padding()
		if cbr.cb.decorations.Visible() {
			readMoreX = left + theme.Padding()
		}
		cbr.cb.readMore.Move(fyne.Position{X: readMoreX, Y: bottom - cbr.cb.readMore.MinSize().Height})
		cbr.cb.readMoreBackground.Resize(fyne.Size{Width: cbr.cb.readMore.Size().Width - theme.Padding()*2, Height: cbr.cb.readMore.Size().Height - theme.Padding()*5})
		cbr.cb.readMoreBackground.Move(fyne.Position{X: readMoreX, Y: bottom - cbr.cb.readMore.MinSize().Height + theme.Padding()*3})
	}
}

func (cbr *chatBubbleRenderer) MinSize() fyne.Size {
	minSize := fyne.Size{}

	if cbr.cb.imageAttachments.Visible() {
		minSize.Width = imageAttachmentWidth + theme.Padding()*4
	} else {
		minSize.Width = cbr.cb.maxTextWidth + theme.Padding()*4
	}

	if cbr.cb.fileAttachments.Visible() {
		max := float32(0)
		for _, attachment := range cbr.cb.fileAttachments.Objects {
			ideal := attachment.(*messageAttachment).idealWidth() + theme.Padding()*4
			if ideal > max {
				max = ideal
			}
		}
		if max > minSize.Width {
			if max > imageAttachmentWidth {
				minSize.Width = imageAttachmentWidth + theme.Padding()*4
			} else {
				minSize.Width = max
			}
		}
	}

	decorationsWidth := cbr.cb.decorations.MinSize().Width + theme.Padding()
	if cbr.cb.decorations.Visible() {
		if cbr.decorationsOnNewLine {
			if decorationsWidth > minSize.Width {
				minSize.Width = decorationsWidth + theme.Padding()*2
			}
		} else {
			messageAndDecorations := cbr.cb.maxMessageWidth + decorationsWidth + theme.Padding()*3
			if messageAndDecorations > minSize.Width {
				minSize.Width = messageAndDecorations
			}
		}
	}
	minSize.Width += bufferSize

	switch cbr.cb.mergeMode {
	case mergeModeStandalone:
		minSize.Height += unmergedVerticalBuffer * 2
	case mergeModeTop:
		minSize.Height += unmergedVerticalBuffer
	case mergeModeBottom:
		minSize.Height += unmergedVerticalBuffer
	}

	if cbr.cb.username.Visible() {
		minSize.Height += cbr.cb.username.MinSize().Height
	}

	if cbr.cb.imageAttachments.Visible() {
		if !cbr.cb.username.Visible() {
			minSize.Height += theme.Padding()
		}
		minSize.Height += cbr.cb.imageAttachments.MinSize().Height
		if !cbr.cb.fileAttachments.Visible() && !cbr.cb.message.Visible() && !cbr.cb.decorations.Visible() {
			minSize.Height += theme.Padding()
		}
	}

	if cbr.cb.fileAttachments.Visible() {
		if cbr.cb.imageAttachments.Visible() || (!cbr.cb.imageAttachments.Visible() && !cbr.cb.username.Visible() && (cbr.cb.decorations.Visible() || cbr.cb.message.Visible())) {
			minSize.Height += theme.Padding()
		}
		minSize.Height += cbr.cb.fileAttachments.MinSize().Height
	}

	if cbr.cb.message.Visible() {
		minSize.Height += cbr.cb.message.MinSize().Height
	}
	if cbr.cb.decorations.Visible() {
		if cbr.cb.message.Visible() {
			if !cbr.decorationsOnNewLine {
				minSize.Width += cbr.cb.decorations.MinSize().Width + theme.Padding()
			} else {
				minSize.Height += cbr.cb.decorations.MinSize().Height
			}
		} else {
			minSize.Height += cbr.cb.decorations.MinSize().Height + theme.Padding()
		}
	}

	if minSize.Width > 50 {
		minSize.Width = 50
	}
	return minSize

}

func (cbr *chatBubbleRenderer) Objects() []fyne.CanvasObject {
	return cbr.objects
}

func (cbr *chatBubbleRenderer) Destroy() {}

func longestLine(message string) string {
	lines := strings.Split(message, "\n") // TODO: is '\n' too OS specific?  Maybe do this https://stackoverflow.com/a/49963413
	longest := ""
	for _, line := range lines {
		if len(line) > len(longest) {
			longest = line
		}
	}
	return longest
}

func (cb *chatBubble) decoratorNeedsNewLine(availableWidth, decoratorWidth float32) bool {
	currentWrap := float32(0)
	for i, l := range cb.chunkLengths {
		if currentWrap+l > availableWidth {
			if len(cb.chunks) <= i { // TODO: locking issue with chatHistory replacing the widget?
				return true
			}
			firstWord := strings.TrimLeftFunc(cb.chunks[i], unicode.IsSpace)
			currentWrap = fyne.MeasureText(
				firstWord,
				theme.Size(theme.SizeNameText),
				fyne.TextStyle{},
			).Width
		} else {
			currentWrap += l
		}
	}

	return currentWrap+decoratorWidth > availableWidth
}

// The width a blurhash is decoded at before being scaled up to a thumbnail; its gradients survive the scaling
var blurhashDecodeWidth = float32(32)

// A thumbnail is clamped to [1:3, 3:1] aspect ratio via center-crop so extreme panoramic/tall images don't break bubbles.
var maximumThumbnailAspect = float32(3)

// thumbnail returns the attachment scaled to the given width, from the cache when it was shown before.  The file
// is only read and decoded on a miss, and the full size decode is dropped as soon as it has been scaled.  Until the
// file has been downloaded its blurhash stands in.
func (cb *chatBubble) thumbnail(attachment *chat.ImageAttachment, width float32) (image.Image, error) {
	key := attachment.ID.String()
	placeholderKey := "blurhash-" + key
	if thumb, ok := imageAttachmentThumbnails.get(key); ok {
		return thumb, nil
	}

	data, err := cb.icon.fileGetter(attachment.ID)
	downloaded := err == nil && len(data) > 0
	if downloaded {
		decoded, _, err := decodeBoundedImage(data)
		if err == nil {
			thumb := fitThumbnail(decoded, width)
			imageAttachmentThumbnails.put(key, thumb)
			imageAttachmentThumbnails.remove(placeholderKey)
			return thumb, nil
		}
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"file_id": attachment.ID,
		}).Warn("invalid image data on image attachment, showing its blurhash instead")
	}

	placeholder, ok := imageAttachmentThumbnails.get(placeholderKey)
	if !ok {
		decoded, err := blurhash.Decode(attachment.BlurHash, int(blurhashDecodeWidth), scaledHeight(blurhashDecodeWidth, attachment.Width, attachment.Height), 1)
		if err != nil {
			return nil, errors.New("invalid blurhash: " + err.Error())
		}
		placeholder = fitThumbnail(decoded, width)
		imageAttachmentThumbnails.put(placeholderKey, placeholder)
	}
	if downloaded {
		// The file will not decode any better next time, so remember the blurhash as this attachment's thumbnail
		// rather than reading the file again on every refresh
		imageAttachmentThumbnails.put(key, placeholder)
	}
	return placeholder, nil
}

// fitThumbnail center-crops extreme aspect ratios to [1/3, 3.0] and scales to width cleanly.
func fitThumbnail(img image.Image, width float32) *image.RGBA {
	cropped := centerCropToAspect(img, 1.0/float64(maximumThumbnailAspect), float64(maximumThumbnailAspect))
	bounds := cropped.Bounds()
	height := scaledHeight(width, bounds.Dx(), bounds.Dy())
	canvas := image.NewRGBA(image.Rect(0, 0, int(width), height))
	draw.ApproxBiLinear.Scale(canvas, canvas.Rect, cropped, bounds, draw.Over, nil)
	return canvas
}

// scaledHeight is the height that keeps an image of the given source dimensions in proportion at the given width,
// never more than maximumThumbnailAspect times the width.  Missing dimensions give a square.
func scaledHeight(width float32, sourceWidth, sourceHeight int) int {
	if sourceWidth <= 0 || sourceHeight <= 0 {
		return int(width)
	}
	aspect := float32(sourceHeight) / float32(sourceWidth)
	if aspect > maximumThumbnailAspect {
		aspect = maximumThumbnailAspect
	}
	height := int(aspect * width)
	if height < 1 {
		return 1
	}
	return height
}
