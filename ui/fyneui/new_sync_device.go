package fyneui

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"os"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/assets"
	"github.com/bounce-chat/bounce/ui/i18n"
	go_qr "github.com/piglig/go-qr"
	log "github.com/sirupsen/logrus"
)

var newSyncDeviceScanner = make(chan image.Image)

// Set by the decoder once a QR code has been read from the current preview, so that the frames still arriving
// until the camera stops are not submitted again; cleared when a new preview starts feeding frames
var newSyncDeviceScanned atomic.Bool

type newSyncDevice struct {
	currentStep         *widget.Label
	progressLabel       *widget.Label
	keepOpenLabel       *widget.Label
	progressRow         *fyne.Container
	progressBars        *fyne.Container
	progressBar         *widget.ProgressBar
	infiniteProgressBar *widget.ProgressBarInfinite
	backButton          *widget.Button
	deviceNameEntry     *widget.Entry
	syncStringEntry     *widget.Entry
	syncStringInput     *fyne.Container
	videoStream         *canvas.Image
}

func (ui *ui) buildNewSyncDeviceWidgets() {
	progressBar := widget.NewProgressBar()
	progressBar.TextFormatter = func() string { return "" }
	infiniteProgressBar := widget.NewProgressBarInfinite()
	progressBars := container.NewStack(
		infiniteProgressBar,
		progressBar,
	)
	currentStep := widget.NewLabel("")
	currentStep.Alignment = fyne.TextAlignLeading
	progressLabel := widget.NewLabel("")
	progressLabel.Alignment = fyne.TextAlignTrailing
	progressRow := container.NewBorder(nil, nil, currentStep, progressLabel)
	keepOpenLabel := widget.NewLabel(i18n.OnboardingKeepAppOpen())
	keepOpenLabel.Alignment = fyne.TextAlignCenter
	keepOpenLabel.Wrapping = fyne.TextWrapWord

	ui.widgets.newSyncDevice = &newSyncDevice{
		currentStep:         currentStep,
		progressLabel:       progressLabel,
		keepOpenLabel:       keepOpenLabel,
		progressRow:         progressRow,
		progressBars:        progressBars,
		progressBar:         progressBar,
		infiniteProgressBar: infiniteProgressBar,
		backButton: widget.NewButton(i18n.ActionBack(), func() {
			// Leaving gives up a request that is waiting on its answer, so that an answer arriving later is not
			// taken.  When the answer was accepted first there is nothing to give up, and the import carries on here.
			if !ui.bounce.CancelSyncRequest() {
				return
			}
			ui.resetNewSyncDeviceRequest()
			if fyne.CurrentDevice().IsMobile() {
				ui.mobileBack()
			} else {
				ui.showNameNewDevice()
			}
		}),
		deviceNameEntry: widget.NewEntry(),
		syncStringEntry: widget.NewEntry(),
	}

	syncStringEntryLabel := widget.NewLabel(i18n.OnboardingLinkInstructions())
	syncStringEntryLabel.Alignment = fyne.TextAlignCenter
	syncStringEntryLabel.Wrapping = fyne.TextWrapWord

	syncButton := widget.NewButton(i18n.OnboardingSyncButton(), func() {
		ui.widgets.newSyncDevice.syncStringEntry.OnSubmitted(ui.widgets.newSyncDevice.syncStringEntry.Text)
	})
	syncButton.Importance = widget.HighImportance

	if cameraSupported() {
		size := float32(300)

		ui.widgets.newSyncDevice.videoStream = &canvas.Image{
			FillMode: canvas.ImageFillContain,
		}
		ui.widgets.newSyncDevice.videoStream.Resize(fyne.Size{Height: size, Width: size})
		ui.widgets.newSyncDevice.videoStream.SetMinSize(fyne.Size{Height: size, Width: size})

		guideImage, _ := assets.FS.ReadFile("qr-guide.png")
		guide := canvas.NewImageFromReader(bytes.NewReader(guideImage), "qr-guide.png")
		guide.Translucency = 0.5
		guide.Resize(fyne.Size{Height: size, Width: size})
		guide.SetMinSize(fyne.Size{Height: size, Width: size})

		go func() {
			for frame := range newSyncDeviceScanner {
				text, err := go_qr.Decode(frame)
				// The first successful decode of a preview claims it here, on the decoding goroutine, before anything is
				// queued for the UI thread: the camera keeps delivering frames until that queued closure stops it
				if err != nil || !newSyncDeviceScanned.CompareAndSwap(false, true) {
					continue
				}
				fyne.Do(func() {
					stopScanningFor(viewTypeNewSyncDevice)
					ui.widgets.newSyncDevice.syncStringEntry.SetText(text)
					ui.widgets.newSyncDevice.syncStringEntry.OnSubmitted(text)
				})
			}
		}()

		ui.widgets.newSyncDevice.syncStringInput = container.NewVBox(
			syncStringEntryLabel,
			container.NewCenter(container.NewStack(
				ui.widgets.newSyncDevice.videoStream,
				guide,
			)),
			container.New(
				layout.NewBorderLayout(nil, nil, nil, syncButton),
				syncButton,
				ui.widgets.newSyncDevice.syncStringEntry,
			),
		)
	} else {
		ui.widgets.newSyncDevice.syncStringInput = container.NewVBox(
			syncStringEntryLabel,
			container.New(
				layout.NewBorderLayout(nil, nil, nil, syncButton),
				syncButton,
				ui.widgets.newSyncDevice.syncStringEntry,
			),
		)
	}

	ui.widgets.newSyncDevice.deviceNameEntry.OnChanged = func(str string) {
		// Remove any leading whitespace
		if trimmed := strings.TrimLeftFunc(str, unicode.IsSpace); trimmed != str {
			str = trimmed
			ui.widgets.newSyncDevice.deviceNameEntry.CursorRow = 0
			ui.widgets.newSyncDevice.deviceNameEntry.CursorColumn = 0
		}
		ui.widgets.newSyncDevice.deviceNameEntry.Text = str

		// Enforce length limit
		if utf8.RuneCountInString(str) > chat.MaximumNameLength {
			runes := []rune(str)
			truncated := runes[0:chat.MaximumNameLength]
			ui.widgets.newSyncDevice.deviceNameEntry.Text = string(truncated)
		}
		ui.widgets.newSyncDevice.deviceNameEntry.Refresh()
	}
}

func (ui *ui) showNameNewDevice() {
	if fyne.CurrentDevice().IsMobile() {
		ui.state.viewStack = append(ui.state.viewStack, view{viewType: viewTypeNameNewDevice})
	}
	ui.setContent(viewTypeNameNewDevice, ui.views.nameNewDevice)
	ui.views.nameNewDevice.Show()
	ui.window.Canvas().Focus(ui.widgets.newSyncDevice.deviceNameEntry)
}

func (ui *ui) buildNameNewDevice() {
	nameLabel := widget.NewLabel(i18n.OnboardingDeviceNamePrompt())
	nameLabel.Alignment = fyne.TextAlignCenter
	header := container.NewVBox(
		container.NewCenter(makeLogo(228, 167)),
		container.New(
			newPaddedCenterLayout(nil),
			container.NewVBox(
				nameLabel,
				ui.widgets.newSyncDevice.deviceNameEntry,
			),
		),
	)

	hostname, err := os.Hostname()
	if err == nil {
		ui.widgets.newSyncDevice.deviceNameEntry.PlaceHolder = hostname
	}
	ui.widgets.newSyncDevice.deviceNameEntry.OnSubmitted = func(_ string) {
		ui.showNewSyncDevice()
	}

	backButton := widget.NewButton(i18n.ActionBack(), func() {
		if fyne.CurrentDevice().IsMobile() {
			ui.mobileBack()
		} else {
			ui.setContent(viewTypeNewInstall, ui.views.newInstall)
			ui.views.newInstall.Show()
		}
	})

	nextButton := widget.NewButton(i18n.ActionNext(), func() {
		ui.showNewSyncDevice()
	})
	nextButton.Importance = widget.HighImportance

	actionButtons := container.New(
		layout.NewBorderLayout(nil, nil, backButton, nextButton),
		backButton,
		nextButton,
	)

	ui.views.nameNewDevice = container.New(
		layout.NewBorderLayout(header, actionButtons, nil, nil),
		header,
		actionButtons,
	)
}

func (ui *ui) showNewSyncDevice() {
	ui.widgets.newSyncDevice.syncStringInput.Show()
	if fyne.CurrentDevice().IsMobile() {
		ui.state.viewStack = append(ui.state.viewStack, view{viewType: viewTypeNewSyncDevice})
	}
	ui.setContent(viewTypeNewSyncDevice, ui.views.newSyncDevice)
	ui.window.Canvas().Focus(ui.widgets.newSyncDevice.syncStringEntry)

	ui.widgets.newSyncDevice.syncStringInput.Show()
	ui.widgets.newSyncDevice.infiniteProgressBar.Hide()
	ui.widgets.newSyncDevice.progressBar.Hide()
	ui.widgets.newSyncDevice.progressRow.Hide()
	ui.widgets.newSyncDevice.keepOpenLabel.Hide()
	ui.widgets.newSyncDevice.currentStep.Text = ""
	ui.widgets.newSyncDevice.currentStep.Refresh()
	ui.widgets.newSyncDevice.progressLabel.Text = ""
	ui.widgets.newSyncDevice.progressLabel.Refresh()
	ui.widgets.newSyncDevice.backButton.Enable()
	ui.widgets.newSyncDevice.backButton.Show()

	ui.scanForNewSyncDevice()
}

// resetNewSyncDeviceRequest returns the new sync device view to how it was before a sync string was submitted
func (ui *ui) resetNewSyncDeviceRequest() {
	ui.state.initialSyncIncomplete = false
	ui.widgets.newSyncDevice.infiniteProgressBar.Hide()
	ui.widgets.newSyncDevice.progressBar.Hide()
	ui.widgets.newSyncDevice.currentStep.Text = ""
	ui.widgets.newSyncDevice.currentStep.Refresh()
	ui.widgets.newSyncDevice.progressLabel.Text = ""
	ui.widgets.newSyncDevice.progressLabel.Refresh()
	ui.widgets.newSyncDevice.progressRow.Hide()
	ui.widgets.newSyncDevice.keepOpenLabel.Hide()
	ui.widgets.newSyncDevice.backButton.Enable()
	ui.widgets.newSyncDevice.backButton.Show()
	ui.widgets.newSyncDevice.syncStringEntry.Text = ""
	ui.widgets.newSyncDevice.syncStringEntry.Refresh()
	ui.widgets.newSyncDevice.syncStringInput.Show()
}

// scanForNewSyncDevice starts the camera for the new sync device view, but only while it is on screen and waiting
// for a sync string: a dialog dismissed after the user has moved on must not turn the camera on somewhere else
func (ui *ui) scanForNewSyncDevice() {
	if !cameraSupported() || cameraIsRunning || ui.state.currentView != viewTypeNewSyncDevice {
		return
	}
	if !ui.widgets.newSyncDevice.syncStringInput.Visible() {
		return
	}
	go ui.processCameraFramesForNewSyncDevice(startCameraPreview())
	cameraIsRunning = true
	cameraRunningFor = viewTypeNewSyncDevice
}

func (ui *ui) buildNewSyncDevice() {
	logo := makeLogo(228, 167) // TODO: choose reasonable values here, https://github.com/fyne-io/fyne/blob/v2.0.3/cmd/fyne_demo/tutorials/welcome.go#L25
	header := container.NewVBox(
		container.NewCenter(logo),
		container.New(
			newPaddedCenterLayout(nil),
			ui.widgets.newSyncDevice.syncStringInput,
		),
	)

	actionButtons := container.New(
		layout.NewBorderLayout(nil, nil, ui.widgets.newSyncDevice.backButton, nil),
		ui.widgets.newSyncDevice.backButton,
	)

	ui.widgets.newSyncDevice.progressRow.Hide()
	ui.widgets.newSyncDevice.keepOpenLabel.Hide()
	ui.widgets.newSyncDevice.infiniteProgressBar.Hide()
	ui.widgets.newSyncDevice.progressBar.Hide()

	ui.widgets.newSyncDevice.syncStringEntry.OnSubmitted = func(str string) {
		ui.widgets.newSyncDevice.syncStringInput.Hide()
		ui.state.initialSyncIncomplete = true
		// TODO: change logo to loading version
		ui.widgets.newSyncDevice.progressLabel.Text = ""
		ui.widgets.newSyncDevice.progressLabel.Refresh()
		ui.widgets.newSyncDevice.progressRow.Show()
		ui.widgets.newSyncDevice.keepOpenLabel.Show()
		left := ui.untilViewChanges()
		go func() {
			if !ui.state.networkState.online() {
				fyne.Do(func() {
					ui.widgets.newSyncDevice.currentStep.Text = i18n.OnboardingSyncWaitingNetwork()
					ui.widgets.newSyncDevice.currentStep.Refresh()
					ui.widgets.newSyncDevice.infiniteProgressBar.Show()
				})
				if !ui.state.networkState.awaitOnline(left) {
					// The user left before the network came up, so nothing is sent
					fyne.Do(ui.resetNewSyncDeviceRequest)
					return
				}
			}

			fyne.Do(func() {
				ui.widgets.newSyncDevice.currentStep.Text = i18n.OnboardingSyncSending()
				ui.widgets.newSyncDevice.currentStep.Refresh()
				ui.widgets.newSyncDevice.infiniteProgressBar.Show()
			})

			id := ui.onAction(func(res chat.ActionResult) {
				if res.ErrorCode == chat.ErrorSyncRequestCancelled {
					// The user backed out while the request was dialling, which is not an error to show them
					return
				}
				if res.OK {
					ui.widgets.newSyncDevice.currentStep.Text = i18n.OnboardingSyncWaitingResponse()
					ui.widgets.newSyncDevice.currentStep.Refresh()
				} else {
					ui.resetNewSyncDeviceRequest()
					ui.showDialog(dialog.NewError(errors.New(i18n.OnboardingSyncFailed()), ui.window), ui.scanForNewSyncDevice)
				}
			})
			ui.bounce.RequestToSync(strings.TrimSpace(str), id)
		}()
	}

	ui.views.newSyncDevice = container.New(
		layout.NewBorderLayout(header, actionButtons, nil, nil),
		header,
		actionButtons,
		container.New(
			newPaddedCenterLayout(logo),
			container.NewVBox(
				ui.widgets.newSyncDevice.progressRow,
				ui.widgets.newSyncDevice.progressBars,
				ui.widgets.newSyncDevice.keepOpenLabel,
			),
		),
	)
}

func (ui *ui) SyncDeviceRequestAccepted(profile chat.User, devices []chat.Device, references bool) {
	u := makeUser(profile)
	ui.state.profile = u
	ui.users.add(u)

	for i, _ := range devices {
		dev := devices[i]
		ui.devices.add(&dev)
	}
	ui.state.initialStateSet = true
	fyne.DoAndWait(func() {
		// Both devices have each other from here, so there is no request left to back out of
		ui.widgets.newSyncDevice.backButton.Disable()
		ui.widgets.newSyncDevice.backButton.Hide()
		if references {
			ui.widgets.newSyncDevice.currentStep.Text = i18n.OnboardingSyncImporting()
			ui.widgets.newSyncDevice.currentStep.Refresh()
			ui.widgets.newSyncDevice.progressLabel.Text = ""
			ui.widgets.newSyncDevice.progressLabel.Refresh()
			ui.widgets.newSyncDevice.progressRow.Show()
			ui.widgets.newSyncDevice.keepOpenLabel.Show()
			ui.widgets.newSyncDevice.progressBar.Hide()
			ui.widgets.newSyncDevice.infiniteProgressBar.Show()
		}
		ui.updateDeviceStatus()
	})

	if !references {
		ui.InitialSyncComplete()
	}
}

func (ui *ui) SyncDeviceRequestRejected(peer string) {
	fyne.DoAndWait(func() {
		ui.resetNewSyncDeviceRequest()
		ui.showDialog(dialog.NewError(errors.New(i18n.OnboardingSyncRejected()), ui.window), ui.scanForNewSyncDevice)
	})
}

// SyncDeviceProfileRefused is the other device answering with a profile this one cannot use, which is what a device
// on another version of Bounce, or a profile made by one, looks like from here
func (ui *ui) SyncDeviceProfileRefused(reason string) {
	fyne.DoAndWait(func() {
		ui.resetNewSyncDeviceRequest()
		msg := i18n.OnboardingSyncRefused()
		if reason != "" {
			msg += "\n\n" + reason
		}
		ui.showDialog(dialog.NewError(errors.New(msg), ui.window), ui.scanForNewSyncDevice)
	})
}

func (ui *ui) InitialSyncStarting() {
	fyne.DoAndWait(func() {
		ui.state.initialSyncActive = true
		ui.state.initialSyncPreparing = false
		ui.state.initialSyncCompleted = 0
		ui.state.initialSyncTotal = 0
		ui.widgets.newSyncDevice.currentStep.Text = i18n.OnboardingSyncImporting()
		ui.widgets.newSyncDevice.currentStep.Refresh()
		ui.widgets.newSyncDevice.progressLabel.Text = ""
		ui.widgets.newSyncDevice.progressLabel.Refresh()
		ui.widgets.newSyncDevice.progressRow.Show()
		ui.widgets.newSyncDevice.keepOpenLabel.Show()
		ui.widgets.newSyncDevice.progressBar.Hide()
		ui.widgets.newSyncDevice.infiniteProgressBar.Show()
		ui.refreshSyncBanner()
	})
}

func (ui *ui) InitialSyncProgress(completed, total int) {
	progress := 0.0
	if total > 0 {
		progress = float64(completed) / float64(total)
		if progress < 0 {
			progress = 0
		} else if progress > 1 {
			progress = 1
		}
	}
	fyne.DoAndWait(func() {
		ui.state.initialSyncActive = true
		ui.state.initialSyncPreparing = false
		ui.state.initialSyncCompleted = completed
		ui.state.initialSyncTotal = total
		ui.widgets.newSyncDevice.currentStep.Text = i18n.OnboardingSyncImporting()
		ui.widgets.newSyncDevice.currentStep.Refresh()
		if total > 0 {
			ui.widgets.newSyncDevice.progressLabel.Text = fmt.Sprintf("%.1f%% (%d/%d)", progress*100, completed, total)
			ui.widgets.newSyncDevice.progressLabel.Refresh()
			ui.widgets.newSyncDevice.infiniteProgressBar.Hide()
			ui.widgets.newSyncDevice.progressBar.Show()
			ui.widgets.newSyncDevice.progressBar.SetValue(progress)
		} else {
			ui.widgets.newSyncDevice.progressLabel.Text = ""
			ui.widgets.newSyncDevice.progressLabel.Refresh()
			ui.widgets.newSyncDevice.progressBar.Hide()
			ui.widgets.newSyncDevice.infiniteProgressBar.Show()
		}
		ui.refreshSyncBanner()
	})
}

func (ui *ui) InitialSyncPreparing() {
	fyne.DoAndWait(func() {
		ui.state.initialSyncActive = true
		ui.state.initialSyncPreparing = true
		ui.widgets.newSyncDevice.currentStep.Text = i18n.OnboardingSyncPreparing()
		ui.widgets.newSyncDevice.currentStep.Refresh()
		ui.widgets.newSyncDevice.progressLabel.Text = ""
		ui.widgets.newSyncDevice.progressLabel.Refresh()
		ui.widgets.newSyncDevice.infiniteProgressBar.Show()
		ui.widgets.newSyncDevice.progressBar.Hide()
		ui.refreshSyncBanner()
	})
}

func (ui *ui) InitialSyncComplete() {
	var newDeviceName string
	fyne.DoAndWait(func() {
		ui.state.initialSyncIncomplete = false // Allow notifications and dialogs
		ui.state.initialSyncActive = false
		ui.state.initialSyncPreparing = false
		ui.refreshSyncBanner()
		ui.showMainContainer()

		newDeviceName = strings.TrimSpace(ui.widgets.newSyncDevice.deviceNameEntry.Text)
		if newDeviceName == "" {
			newDeviceName = strings.TrimSpace(ui.widgets.newSyncDevice.deviceNameEntry.PlaceHolder)
		}
	})

	if newDeviceName != "" {
		if ui.devices.local == nil {
			log.Error("local device is nil after initial sync")
		} else {
			id := ui.onActionError("", nil)
			ui.bounce.RenameDevice(ui.devices.local.ID, strings.TrimSpace(newDeviceName), id)
		}
	}
}

// processCameraFramesForNewSyncDevice shows each preview frame and offers it to the QR scanner, until the camera
// stops
func (ui *ui) processCameraFramesForNewSyncDevice(preview <-chan image.Image) {
	newSyncDeviceScanned.Store(false)
	for img := range preview {
		fyne.Do(func() {
			if ui.widgets.newSyncDevice.videoStream == nil {
				return
			}
			ui.widgets.newSyncDevice.videoStream.Image = img
			ui.widgets.newSyncDevice.videoStream.Refresh()
		})
		select {
		case newSyncDeviceScanner <- img:
		default:
		}
	}
}
