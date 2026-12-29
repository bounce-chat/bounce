package fyneui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
)

func (ui *ui) DeviceOnline(id chat.ID) {
	ui.devices.online(id)
	fyne.DoAndWait(func() { ui.updateDeviceStatus() })
}

func (ui *ui) DeviceOffline(id chat.ID) {
	ui.devices.offline(id)
	fyne.DoAndWait(func() { ui.updateDeviceStatus() })
}

func (ui *ui) DeviceAdded(d chat.Device) {
	ui.devices.add(&d)
	fyne.DoAndWait(func() { ui.updateDeviceStatus() })
}

func (ui *ui) DeviceRevoked(id chat.ID) {
	if ui.devices.isLocal(id) {
		fyne.DoAndWait(func() {
			ui.state.deviceRevoked = true
			ui.refreshStatusBanner()
			if ui.widgets.newDM != nil {
				ui.refreshAllUsersDMLinks()
			}
			switch ui.state.currentView {
			case viewTypeAddUser, viewTypeDevices, viewTypeDisplaySyncString:
				ui.showMainContainer()
			}
		})
	} else {
		ui.devices.remove(id)
		fyne.DoAndWait(func() { ui.updateDeviceStatus() })
	}
}

func (ui *ui) DeviceRenamed(id chat.ID, name string) {
	ui.devices.rename(id, name)
	fyne.DoAndWait(func() { ui.updateDeviceStatus() })
}

func (ui *ui) DeviceLastSeen(id chat.ID, timestamp int64) {
	ui.devices.updateLastSeen(id, timestamp)
	fyne.DoAndWait(func() { ui.updateDeviceStatus() })
}

func (ui *ui) DeviceListenerAdded(id chat.ID, l chat.Listener) {
	ui.devices.addListener(id, l)
	fyne.DoAndWait(func() { ui.updateDeviceStatus() })
}

func deviceFallbackLabel(d *chat.Device) string {
	if len(d.Listeners) > 0 && d.Listeners[0].Address != "" {
		return d.Listeners[0].Address
	}
	return d.ID.String()
}

// The warning showing for each encrypted device we cannot manage.  The engine reports such a device every time it
// asks the device for its key and gets one we do not hold, so the warning is shown once and left up until it is
// answered or the device can be managed again.  Only touched on the UI thread.
var unmanageableWarnings = make(map[chat.ID]dialog.Dialog)

func (ui *ui) EncryptedDeviceUnmanageable(id chat.ID) {
	ui.devices.Lock()
	d, ok := ui.devices.devices[id]
	ui.devices.Unlock()
	if !ok {
		log.WithFields(log.Fields{
			"device_id": id,
		}).Warn("unknown device is not manageable")
		return
	}

	fyne.Do(func() {
		if _, showing := unmanageableWarnings[id]; showing {
			return
		}

		label := d.Name
		if label == "" {
			label = deviceFallbackLabel(d)
		}
		body := widget.NewLabel(i18n.DevicesUnmanageableBody(label))
		body.Wrapping = fyne.TextWrapWord
		warning := dialog.NewCustomConfirm(
			i18n.DevicesUnmanageableTitle(),
			i18n.DevicesUnmanageableRemove(),
			i18n.DevicesUnmanageableKeep(),
			container.NewVBox(body),
			func(remove bool) {
				if remove {
					ui.bounce.RevokeDevice(id, chat.NilID)
				}
			},
			ui.window,
		)
		unmanageableWarnings[id] = warning
		ui.showDialog(warning, func() {
			delete(unmanageableWarnings, id)
		})
	})
}

func (ui *ui) EncryptedDeviceManageable(id chat.ID) {
	fyne.Do(func() {
		warning, showing := unmanageableWarnings[id]
		if showing {
			// Hiding it answers it with "Keep Device"
			warning.Hide()
		}
	})
}
