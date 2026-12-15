package fyneui

import (
	"bytes"
	"errors"
	"image"
	"strings"
	"sync/atomic"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/assets"
	"github.com/bounce-chat/bounce/ui/i18n"
	go_qr "github.com/piglig/go-qr"
	"github.com/rymdport/go-qrcode"
	log "github.com/sirupsen/logrus"
)

var addUserScanner = make(chan image.Image)

// Set by the decoder once a QR code has been read from the current preview, so that the frames still arriving
// until the camera stops are not submitted again; cleared when a new preview starts feeding frames
var addUserScanned atomic.Bool

type addUser struct {
	currentStep  *widget.Label
	progressBar  *widget.ProgressBarInfinite
	scanEntry    *widget.Entry
	submitButton *widget.Button
	displayEntry *readOnlyEntry
	qrCode       *canvas.Image
	scanButton   *widget.Button
	shareButton  *widget.Button
	videoStream  *canvas.Image
}

func (ui *ui) refreshAddUserString() {
	ui.widgets.addUser.displayEntry.SetText("")
	id := ui.onAddUserString(func(newAddUserString string) {
		ui.widgets.addUser.displayEntry.SetText(newAddUserString)
		qrData, err := qrcode.Encode(newAddUserString, qrcode.Medium, 256)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error QR encoding add user string")
		} else {
			qrImg, _, err := decodeBoundedImage(qrData)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error decoding QR data as image")
			} else {
				ui.widgets.addUser.qrCode.Image = qrImg
				ui.widgets.addUser.qrCode.Refresh()
			}
		}
	})
	ui.bounce.RequestAddUserString(id)
}

func (ui *ui) showAddUser() {
	if ui.state.deviceRevoked {
		return
	}
	ui.widgets.addUser.scanEntry.SetText("")
	ui.widgets.addUser.progressBar.Hide()
	ui.widgets.addUser.currentStep.SetText("")
	ui.widgets.addUser.currentStep.Hide()

	ui.widgets.addUser.shareButton.Importance = widget.HighImportance
	ui.widgets.addUser.shareButton.Refresh()
	ui.widgets.addUser.scanButton.Importance = widget.MediumImportance
	ui.widgets.addUser.scanButton.Refresh()

	ui.containers.addUserContent.Objects = []fyne.CanvasObject{ui.containers.displayAddUserString}
	ui.containers.addUserContent.Refresh()
	ui.pushView(view{viewType: viewTypeAddUser}, ui.views.addUser)
	ui.refreshAddUserString()
}

func (ui *ui) buildAddUser() {
	ui.buildScanUser()
	ui.buildDisplayAddUserString()

	closeBar := newScreenHeader(i18n.AddContact(), func() {
		ui.navigateBack()
	})

	ui.widgets.addUser.shareButton = widget.NewButton(i18n.AddContactTabMyCode(), func() {
		stopScanningFor(viewTypeAddUser)
		ui.widgets.addUser.shareButton.Importance = widget.HighImportance
		ui.widgets.addUser.shareButton.Refresh()
		ui.widgets.addUser.scanButton.Importance = widget.MediumImportance
		ui.widgets.addUser.scanButton.Refresh()

		ui.containers.addUserContent.Objects = []fyne.CanvasObject{ui.containers.displayAddUserString}
		ui.containers.addUserContent.Refresh()
	})
	ui.widgets.addUser.shareButton.Importance = widget.HighImportance
	ui.widgets.addUser.scanButton = widget.NewButton(i18n.AddContactTabScan(), func() {
		ui.widgets.addUser.scanButton.Importance = widget.HighImportance
		ui.widgets.addUser.scanButton.Refresh()
		ui.widgets.addUser.shareButton.Importance = widget.MediumImportance
		ui.widgets.addUser.shareButton.Refresh()

		ui.containers.addUserContent.Objects = []fyne.CanvasObject{ui.containers.scanUser}
		ui.containers.addUserContent.Refresh()
		ui.scanForAddUser()
		if !cameraSupported() {
			ui.window.Canvas().Focus(ui.widgets.addUser.scanEntry)
		}
	})
	ui.widgets.addUser.scanButton.Importance = widget.MediumImportance
	header := container.NewVBox(
		closeBar,
		container.NewPadded(container.NewCenter(container.NewHBox(
			ui.widgets.addUser.shareButton,
			ui.widgets.addUser.scanButton,
		))),
	)
	ui.containers.addUserContent = container.NewStack()
	ui.views.addUser = container.New(
		layout.NewBorderLayout(header, nil, nil, nil),
		header,
		ui.containers.addUserContent,
	)
}

func (ui *ui) buildScanUser() {
	ui.widgets.addUser = &addUser{
		currentStep: widget.NewLabel(""),
		progressBar: widget.NewProgressBarInfinite(),
		scanEntry:   widget.NewEntry(),
	}
	ui.widgets.addUser.scanEntry.SetPlaceHolder(i18n.QrPasteLabel())

	submitCode := func(str string) {
		trimmed := strings.TrimSpace(str)
		if trimmed == "" {
			return
		}
		ui.widgets.addUser.submitButton.Disable()
		ui.widgets.addUser.progressBar.Start()
		ui.widgets.addUser.progressBar.Show()
		left := ui.untilViewChanges()
		go func() {
			if !ui.state.networkState.online() {
				fyne.Do(func() {
					ui.widgets.addUser.currentStep.SetText(i18n.OnboardingSyncWaitingNetwork())
					ui.widgets.addUser.currentStep.Show()
				})
				if !ui.state.networkState.awaitOnline(left) {
					fyne.Do(ui.resetAddUserRequest)
					return
				}
			}

			fyne.Do(func() {
				ui.widgets.addUser.currentStep.SetText(i18n.AddContactSending())
				ui.widgets.addUser.currentStep.Show()
			})
			id := ui.onAction(func(res chat.ActionResult) {
				if res.OK {
					ui.widgets.addUser.currentStep.SetText(i18n.AddContactWaitingResponse())
					ui.views.addUser.Refresh()
				} else {
					ui.resetAddUserRequest()
					msg := res.Error
					if res.ErrorCode != chat.ErrorNone {
						msg = formatActionError(res.ErrorCode, res.Error)
					}
					ui.showDialog(dialog.NewError(errors.New(i18n.AddContactFailed(msg)), ui.window), ui.scanForAddUser)
				}
			})
			ui.bounce.RequestToAddUser(trimmed, id)
		}()
	}

	ui.widgets.addUser.submitButton = widget.NewButton(i18n.AddContact(), func() {
		submitCode(ui.widgets.addUser.scanEntry.Text)
	})
	ui.widgets.addUser.submitButton.Importance = widget.HighImportance
	ui.widgets.addUser.submitButton.Disable()

	ui.widgets.addUser.scanEntry.OnChanged = func(s string) {
		if strings.TrimSpace(s) != "" {
			ui.widgets.addUser.submitButton.Enable()
		} else {
			ui.widgets.addUser.submitButton.Disable()
		}
	}
	ui.widgets.addUser.scanEntry.OnSubmitted = submitCode

	inputRow := container.NewBorder(nil, nil, nil, ui.widgets.addUser.submitButton, ui.widgets.addUser.scanEntry)

	if cameraSupported() {
		size := float32(300)

		ui.widgets.addUser.videoStream = &canvas.Image{
			FillMode: canvas.ImageFillContain,
		}
		ui.widgets.addUser.videoStream.Resize(fyne.Size{Height: size, Width: size})
		ui.widgets.addUser.videoStream.SetMinSize(fyne.Size{Height: size, Width: size})

		guideImage, _ := assets.FS.ReadFile("qr-guide.png")
		guide := canvas.NewImageFromReader(bytes.NewReader(guideImage), "qr-guide.png")
		guide.Translucency = 0.5
		guide.Resize(fyne.Size{Height: size, Width: size})
		guide.SetMinSize(fyne.Size{Height: size, Width: size})

		go func() {
			for frame := range addUserScanner {
				text, err := go_qr.Decode(frame)
				if err != nil || !addUserScanned.CompareAndSwap(false, true) {
					continue
				}
				fyne.Do(func() {
					stopScanningFor(viewTypeAddUser)
					ui.widgets.addUser.scanEntry.SetText(text)
					submitCode(text)
				})
			}
		}()

		scanLabel := newHelpLabel(i18n.AddContactScanInstructions())
		ui.containers.scanUser = container.NewStack(newCenteredColumnScroll(container.NewVBox(
			scanLabel,
			container.NewCenter(container.NewStack(
				ui.widgets.addUser.videoStream,
				guide,
			)),
			inputRow,
			ui.widgets.addUser.currentStep,
			ui.widgets.addUser.progressBar,
		)))
	} else {
		scanLabel := newHelpLabel(i18n.AddContactScanInstructions())
		ui.containers.scanUser = container.NewStack(newCenteredColumnScroll(container.NewVBox(
			scanLabel,
			inputRow,
			ui.widgets.addUser.currentStep,
			ui.widgets.addUser.progressBar,
		)))
	}
}

func (ui *ui) buildDisplayAddUserString() {
	title := newHelpLabel(i18n.AddContactShareInstructions())
	bothOnline := newHelpLabel(i18n.AddContactBothOnline())

	ui.widgets.addUser.qrCode = &canvas.Image{
		FillMode: canvas.ImageFillContain,
	}
	ui.widgets.addUser.qrCode.SetMinSize(fyne.Size{Height: 280, Width: 280})

	ui.widgets.addUser.displayEntry = newReadOnlyEntry("", true, false)
	copyBtn := widget.NewButtonWithIcon("", theme.ContentCopyIcon(), func() {
		ui.window.Clipboard().SetContent(ui.widgets.addUser.displayEntry.Text)
	})
	copyBtn.Importance = widget.LowImportance
	codeRow := container.NewBorder(nil, nil, nil, copyBtn, ui.widgets.addUser.displayEntry)

	ui.containers.displayAddUserString = container.NewStack(newCenteredColumnScroll(container.NewVBox(
		title,
		container.NewCenter(ui.widgets.addUser.qrCode),
		codeRow,
		bothOnline,
	)))
}

func (ui *ui) UserAdded(u chat.User) {
	fyne.DoAndWait(func() {
		ui.widgets.addUser.currentStep.Text = i18n.ActionDone()
		ui.widgets.addUser.currentStep.Refresh()
		ui.widgets.addUser.progressBar.Stop()
		ui.widgets.addUser.progressBar.Hide()
		newUser := makeUser(u)
		ui.users.add(newUser)
		ui.refreshSecurity()
		wasOnAddUser := ui.state.currentView == viewTypeAddUser
		if wasOnAddUser {
			if fyne.CurrentDevice().IsMobile() {
				ui.mobileBack() // Exit to menu
				ui.mobileBack() // Exit menu to home
			} else {
				ui.showMainContainer()
			}
		}
		if !ui.state.initialSyncIncomplete {
			ui.NewDirectMessage(u)
			if wasOnAddUser {
				if dm, ok := ui.threads.getDM(u.ID); ok {
					ui.bounce.UserConnectionDesired(u.ID)
					ui.displayThread(dm)
				}
			} else {
				ui.showDialog(dialog.NewInformation(i18n.AddContactAddedTitle(), i18n.AddContactAdded(u.Name), ui.window), nil)
			}
		}
	})
}

func (ui *ui) AddUserRequestRejected(peer string) {
	fyne.DoAndWait(func() {
		// Back to where the request started: clear the progress, and scan again once the error has been read
		ui.resetAddUserRequest()
		ui.showDialog(dialog.NewError(errors.New(i18n.AddContactRejected()), ui.window), ui.scanForAddUser)
	})
}

// resetAddUserRequest returns the add user view to how it was before a request was submitted
func (ui *ui) resetAddUserRequest() {
	ui.widgets.addUser.scanEntry.SetText("")
	ui.widgets.addUser.submitButton.Disable()
	ui.widgets.addUser.progressBar.Hide()
	ui.widgets.addUser.currentStep.Hide()
	ui.containers.scanUser.Refresh()
}

// scanForAddUser starts the camera for the add user view, but only while that view is on screen with its scan tab
// showing: a dialog dismissed after the user has moved on must not turn the camera on somewhere else
func (ui *ui) scanForAddUser() {
	if !cameraSupported() || cameraIsRunning || ui.state.currentView != viewTypeAddUser {
		return
	}
	showing := ui.containers.addUserContent.Objects
	if len(showing) != 1 || showing[0] != ui.containers.scanUser {
		return
	}
	go ui.processCameraFramesForAddUser(startCameraPreview())
	cameraIsRunning = true
	cameraRunningFor = viewTypeAddUser
}

// processCameraFramesForAddUser shows each preview frame and offers it to the QR scanner, until the camera stops
func (ui *ui) processCameraFramesForAddUser(preview <-chan image.Image) {
	addUserScanned.Store(false)
	for img := range preview {
		fyne.Do(func() {
			if ui.widgets.addUser.videoStream == nil {
				return
			}
			ui.widgets.addUser.videoStream.Image = img
			ui.widgets.addUser.videoStream.Refresh()
		})
		select {
		case addUserScanner <- img:
		default:
		}
	}
}
