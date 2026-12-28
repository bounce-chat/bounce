package fyneui

import (
	"fmt"
	"time"

	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

func (ui *ui) showDevices() {
	if ui.state.deviceRevoked {
		return
	}
	ui.updateDeviceStatus()
	ui.pushView(view{viewType: viewTypeDevices}, ui.views.devices)
}

func (ui *ui) updateDeviceStatus() {
	if ui.containers.currentDevices == nil {
		return
	}
	now := time.Now()
	currentDevicesList := container.NewVBox()
	allDevices := ui.devices.all()

	for _, d := range allDevices {
		dev := *d
		status := deviceStatusOffline
		subtitle := formatDeviceLastSeen(dev.LastSeen, now)
		if dev.Online {
			status = deviceStatusOnline
			subtitle = i18n.DevicesOnline()
		}
		if dev.Local {
			status = deviceStatusLocal
			subtitle = i18n.DevicesThisDevice()
		}

		openDeviceDialog := func() {
			nameRow := newInlineEditRow(dev.Name, i18n.DevicesDeviceName(), chat.MaximumNameLength, false, true, func(newName string) {
				ui.bounce.RenameDevice(dev.ID, newName, ui.onActionError("", nil))
			})

			fallbackLabel := deviceFallbackLabel(&dev)

			var lastSeenString string
			if !dev.Local {
				if dev.Online {
					lastSeenString = i18n.DevicesOnline()
				} else if dev.LastSeen <= 0 {
					lastSeenString = i18n.DevicesNeverSeen()
				} else {
					lastSeenString = formatFullTimestamp(dev.LastSeen)
				}
			}
			createdAtString := formatDateOnly(dev.CreatedAt)

			var editDeviceDialog dialog.Dialog
			deviceDisplayName := dev.Name
			if deviceDisplayName == "" {
				deviceDisplayName = fallbackLabel
			}
			revokeBody := newHelpLabel(i18n.DevicesRevokeBody())
			confirmRevokeDialog := dialog.NewCustomConfirm(
				i18n.DevicesRevokeTitle(deviceDisplayName),
				i18n.DevicesRevoke(),
				i18n.ActionCancel(),
				revokeBody,
				func(confirmed bool) {
					if confirmed {
						ui.bounce.RevokeDevice(dev.ID, ui.onActionError("", nil))
						if editDeviceDialog != nil {
							editDeviceDialog.Hide()
						}
					}
				},
				ui.window,
			)
			revokeButton := widget.NewButton(i18n.DevicesRevoke(), func() {
				ui.showDialog(confirmRevokeDialog, nil)
			})
			revokeButton.Importance = widget.DangerImportance

			editDeviceContainer := container.NewVBox(
				widget.NewLabel(i18n.DevicesDeviceName()),
				nameRow.object(),
			)
			for _, l := range dev.Listeners {
				label := fmt.Sprintf("%s (%s)", i18n.DevicesAddressLabel(), l.Network)
				editDeviceContainer.Add(newCopyableIDRow(label, l.Address, ui.window))
			}
			if !dev.Local {
				editDeviceContainer.Add(container.NewBorder(nil, nil, widget.NewLabel(i18n.DevicesLastSeenLabel()), widget.NewLabel(lastSeenString)))
			}
			if createdAtString != "" {
				editDeviceContainer.Add(container.NewBorder(nil, nil, widget.NewLabel(i18n.DevicesCreatedLabel()), widget.NewLabel(createdAtString)))
			}
			if !dev.Local {
				editDeviceContainer.Add(widget.NewSeparator())
				editDeviceContainer.Add(revokeButton)
			}

			editDeviceDialog = dialog.NewCustom(
				i18n.DevicesDetailsTitle(),
				i18n.ActionClose(),
				container.New(newMinWidthLayout(securityDialogWidth), editDeviceContainer),
				ui.window,
			)
			ui.showDialog(editDeviceDialog, nil)
		}

		btn := newDeviceButton(dev.Name, deviceFallbackLabel(&dev), status, dev.Encrypted, false, openDeviceDialog)
		btn.setSubtitle(subtitle)
		currentDevicesList.Add(btn)
	}

	if len(allDevices) <= 1 {
		currentDevicesList.Add(widget.NewSeparator())
		currentDevicesList.Add(newHelpLabel(i18n.DevicesEmpty()))
	}

	addDeviceButton := widget.NewButton(i18n.LinkDevice(), func() {
		if !ui.state.deviceRevoked {
			ui.showDisplaySyncString()
		}
	})
	addDeviceButton.Importance = widget.HighImportance
	if ui.state.deviceRevoked {
		addDeviceButton.Disable()
	}

	pageContent := container.NewVBox(
		container.NewBorder(nil, nil, nil, addDeviceButton),
		widget.NewSeparator(),
		currentDevicesList,
	)

	ui.containers.currentDevices.Content = newCenteredColumn(pageContent)
	ui.containers.currentDevices.Refresh()
	if ui.views.devices != nil {
		ui.views.devices.Refresh()
	}
}

func (ui *ui) buildDevices() {
	ui.containers.currentDevices = container.NewVScroll(container.NewVBox())

	closeBar := newScreenHeader(i18n.DevicesTitle(), func() {
		ui.navigateBack()
	})

	ui.views.devices = container.New(
		layout.NewBorderLayout(closeBar, nil, nil, nil),
		closeBar,
		ui.containers.currentDevices,
	)
}
