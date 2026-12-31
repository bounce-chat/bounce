package fyneui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/mobile"
	"github.com/bounce-chat/bounce/chat"
	log "github.com/sirupsen/logrus"
)

const (
	viewTypeAllThreads = iota
	viewTypeThread
	viewTypeDMSettings
	viewTypeGroupSettings
	viewTypeSettings
	viewTypeNewSyncDevice
	viewTypeNewInstall
	viewTypeProfileCreator
	viewTypeNewGroup
	viewTypeNewDM
	viewTypeMenu
	viewTypeDisplaySyncString
	viewTypeAddUser
	viewTypeDevices
	viewTypeNameNewDevice
	viewTypeDialog
	viewTypeImageViewer
	viewTypeDatabaseLoading
	cameraRunningForNewEncryptedDevice
)

var cameraIsRunning = false
var cameraRunningFor = 0

var hookedDialogs = make(map[dialog.Dialog]bool)

type view struct {
	viewType int
	context  chat.ID
	dialog   dialog.Dialog
}

type dialogWithCallback struct {
	dialog   dialog.Dialog
	callback func()
}

// stopScanningFor stops the camera if it is running for the given owner, once that owner's scanner is no longer
// showing: the view changed, or a tab without the scanner was selected
func stopScanningFor(owner int) {
	if cameraSupported() && cameraIsRunning && cameraRunningFor == owner {
		stopCameraPreview()
		cameraIsRunning = false
	}
}

// untilViewChanges returns a channel that is closed when the user leaves the view on screen, for work started from
// a view that should stop once the view is gone.  Call it on the UI thread, where the current view is known.
func (ui *ui) untilViewChanges() <-chan struct{} {
	return ui.state.viewLeft
}

func (ui *ui) setContent(viewType int, content fyne.CanvasObject) {
	if viewType != viewTypeAddUser {
		stopScanningFor(viewTypeAddUser)
	}
	if viewType != viewTypeNewSyncDevice {
		stopScanningFor(viewTypeNewSyncDevice)
	}
	if viewType != viewTypeDisplaySyncString {
		stopScanningFor(cameraRunningForNewEncryptedDevice)
	}

	if viewType != ui.state.currentView {
		close(ui.state.viewLeft)
		ui.state.viewLeft = make(chan struct{})
	}
	ui.state.currentView = viewType

	var focusThread thread
	// On desktop, entering any subview clears activeThread so notifications fire normally;
	// returning to the Main Shell restores activeThread to whichever conversation is open.
	if !fyne.CurrentDevice().IsMobile() && ui.bounce != nil {
		if viewType == viewTypeAllThreads {
			if ui.state.openDesktopThread != chat.NilID {
				if t, ok := ui.threads.get(ui.state.openDesktopThread); ok {
					if ui.state.activeThread != ui.state.openDesktopThread {
						ui.state.activeThread = ui.state.openDesktopThread
						ui.bounce.SetActiveThread(ui.state.openDesktopThread)
					}
					focusThread = t
				} else {
					ui.state.openDesktopThread = chat.NilID
					ui.state.activeThread = chat.NilID
					ui.bounce.SetActiveThread(chat.NilID)
				}
			}
		} else if ui.state.activeThread != chat.NilID {
			ui.state.activeThread = chat.NilID
			ui.bounce.SetActiveThread(chat.NilID)
		}
	}

	if ui.containers.rootShell != nil && ui.containers.rootBody != nil {
		ui.containers.rootBody.Objects = []fyne.CanvasObject{content}
		ui.containers.rootBody.Refresh()
		ui.updateTopBannersVisibility()
		if ui.window.Content() != ui.containers.rootShell {
			ui.window.SetContent(ui.containers.rootShell)
		}
	} else {
		ui.window.SetContent(content)
	}

	if focusThread != nil {
		if entry := focusThread.getEntry(); entry != nil && entry.Visible() && !entry.Disabled() {
			ui.window.Canvas().Focus(entry)
		}
	}
}

// pushView pushes a view onto the navigation stack (unwinding if the same viewType+context
// is already on the stack to prevent navigation cycles) and displays content.
func (ui *ui) pushView(v view, content fyne.CanvasObject) {
	if len(ui.state.viewStack) == 0 {
		ui.state.viewStack = []view{{viewType: viewTypeAllThreads}}
	}
	for i := len(ui.state.viewStack) - 1; i >= 0; i-- {
		if ui.state.viewStack[i].viewType == v.viewType && ui.state.viewStack[i].context == v.context {
			ui.state.viewStack = ui.state.viewStack[:i+1]
			ui.setContent(v.viewType, content)
			return
		}
	}
	ui.state.viewStack = append(ui.state.viewStack, v)
	ui.setContent(v.viewType, content)
}

// navigateBack pops the top view from the navigation stack and restores the previous valid screen,
// skipping stale or revoked targets. Works identically on desktop and mobile.
func (ui *ui) navigateBack() {
	if cameraIsRunning {
		if cameraSupported() {
			stopCameraPreview()
			cameraIsRunning = false
		}
	}

	if len(ui.state.viewStack) <= 1 {
		if fyne.CurrentDevice().IsMobile() {
			if drv, ok := ui.app.Driver().(mobile.Driver); ok {
				drv.GoBack()
			}
			return
		}
		ui.showMainContainer()
		return
	}

	currentView := ui.state.viewStack[len(ui.state.viewStack)-1]
	if currentView.viewType == viewTypeDialog {
		if currentView.dialog != nil {
			currentView.dialog.Hide()
			return
		}
		log.Warn("view type dialog in view stack is missing dialog")
		ui.state.viewStack = ui.state.viewStack[:len(ui.state.viewStack)-1]
		ui.navigateBack()
		return
	}

	// Pop current view and display the previous valid entry.
	ui.state.viewStack = ui.state.viewStack[:len(ui.state.viewStack)-1]
	displayView := ui.state.viewStack[len(ui.state.viewStack)-1]

	// Skip screens disabled by local device revocation.
	if ui.state.deviceRevoked {
		switch displayView.viewType {
		case viewTypeAddUser, viewTypeDevices, viewTypeDisplaySyncString:
			ui.navigateBack()
			return
		}
	}

	switch displayView.viewType {
	case viewTypeAllThreads:
		ui.refreshSecurity()
		ui.setContent(displayView.viewType, ui.views.main)
		ui.containers.threads.Refresh()
		ui.refreshThreadListEmptyState()
	case viewTypeThread:
		t, ok := ui.threads.get(displayView.context)
		if !ok {
			log.WithFields(log.Fields{
				"type": displayView.viewType,
			}).Warn("cannot display unknown thread when navigating back")
			ui.showMainContainer()
		} else {
			ui.displayThread(t)
		}
	case viewTypeDMSettings:
		dm, ok := ui.threads.getDM(displayView.context)
		if !ok {
			dm, ok = ui.contactProfiles[displayView.context]
		}
		if ok && (ui.state.profile == nil || dm.user.id != ui.state.profile.id) {
			ui.refreshDMProfileView(dm)
			ui.setContent(displayView.viewType, dm.editContainer)
		} else {
			ui.navigateBack()
			return
		}
	case viewTypeGroupSettings:
		g, ok := ui.threads.getGroup(displayView.context)
		if ok {
			ui.setGroupMutedUntilButton(g)
			ui.setContent(displayView.viewType, g.editContainer)
		} else {
			ui.navigateBack()
			return
		}
	case viewTypeSettings:
		ui.setContent(displayView.viewType, ui.views.settings)
	case viewTypeNewSyncDevice:
		ui.widgets.newSyncDevice.syncStringInput.Show()
		ui.setContent(displayView.viewType, ui.views.newSyncDevice)
	case viewTypeNewInstall:
		ui.setContent(displayView.viewType, ui.views.newInstall)
	case viewTypeProfileCreator:
		ui.setContent(displayView.viewType, ui.views.newProfileCreator)
	case viewTypeNewGroup:
		ui.clearNewGroupSelectors()
		ui.setContent(displayView.viewType, ui.views.newGroup)
	case viewTypeNewDM:
		ui.widgets.newDM.searchEntry.SetText("")
		ui.refreshAllUsersDMLinks()
		ui.setContent(displayView.viewType, ui.views.newDM)
	case viewTypeMenu:
		ui.setContent(displayView.viewType, ui.views.mobileMenu)
	case viewTypeDisplaySyncString:
		ui.refreshSyncString()
		ui.setContent(displayView.viewType, ui.views.addSyncDevice)
	case viewTypeAddUser:
		ui.setContent(displayView.viewType, ui.views.addUser)
		ui.refreshAddUserString()
	case viewTypeDevices:
		ui.updateDeviceStatus()
		ui.setContent(displayView.viewType, ui.views.devices)
	case viewTypeNameNewDevice:
		ui.setContent(displayView.viewType, ui.views.nameNewDevice)
	case viewTypeImageViewer:
		ui.setContent(displayView.viewType, ui.widgets.imageViewer.viewer)
	default:
		log.WithFields(log.Fields{
			"type": displayView.viewType,
		}).Warn("cannot display unknown view type when navigating back")
		ui.navigateBack()
		return
	}

	if fyne.CurrentDevice().IsMobile() && displayView.viewType != viewTypeThread {
		ui.state.activeThread = chat.NilID
		ui.bounce.SetActiveThread(chat.NilID)
	}
}

func (ui *ui) mobileBack() {
	ui.navigateBack()
}

func (ui *ui) showDialog(d dialog.Dialog, cleanup func()) {
	if _, hooked := hookedDialogs[d]; !hooked {
		d.SetOnClosed(func() {
			if fyne.CurrentDevice().IsMobile() {
				if len(ui.state.viewStack) == 1 {
					log.Warn("view stack has one member when hiding dialog")
					return
				}
				ui.state.viewStack = ui.state.viewStack[0 : len(ui.state.viewStack)-1]
			}
			if cleanup != nil {
				cleanup()
			}
			delete(hookedDialogs, d)
		})
		hookedDialogs[d] = true
	}
	d.Show()
	if fyne.CurrentDevice().IsMobile() {
		ui.state.viewStack = append(
			ui.state.viewStack,
			view{
				viewType: viewTypeDialog,
				dialog:   d,
			},
		)
	}
}
