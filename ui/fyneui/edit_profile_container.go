package fyneui

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

func (ui *ui) showDevices() {
	if fyne.CurrentDevice().IsMobile() {
		ui.state.viewStack = append(ui.state.viewStack, view{viewType: viewTypeDevices})
	}
	ui.updateDeviceStatus()
	ui.setContent(viewTypeDevices, ui.views.devices)
}

func (ui *ui) updateDeviceStatus() {
	currentDevicesList := container.NewVBox()
	allDevices := ui.devices.all()
	if len(allDevices) <= 1 {
		emptyLabel := widget.NewLabel(i18n.DevicesEmpty())
		emptyLabel.Wrapping = fyne.TextWrapWord
		currentDevicesList.Add(emptyLabel)
	}

	for _, dev := range allDevices {
		editDeviceDialog, editDeviceCleanup, state := func(dev chat.Device) (dialog.Dialog, func(), int) {
			state := deviceStatusOffline
			if dev.Online {
				state = deviceStatusOnline
			}
			if dev.Local {
				state = deviceStatusLocal
			}

			nameLabel := widget.NewLabel(i18n.DevicesDeviceName())
			nameEntry := widget.NewEntry()
			nameEntry.OnChanged = func(str string) {
				if trimmed := strings.TrimLeftFunc(str, unicode.IsSpace); trimmed != str {
					str = trimmed
					nameEntry.CursorRow = 0
					nameEntry.CursorColumn = 0
				}
				nameEntry.Text = str

				if utf8.RuneCountInString(str) > chat.MaximumNameLength {
					runes := []rune(str)
					nameEntry.Text = string(runes[0:chat.MaximumNameLength])
				}
				nameEntry.Refresh()
			}
			if dev.Name != "" {
				nameEntry.SetText(dev.Name)
			}

			addressLabel := widget.NewLabel(i18n.DevicesAddressLabel())
			addressEntry := widget.NewEntry()
			addressEntry.SetText(dev.Address)
			addressEntry.Disable()

			lastSeenLabel := widget.NewLabel(i18n.DevicesLastSeenLabel())
			var lastSeenString string
			if !dev.Local {
				if dev.Online {
					lastSeenString = i18n.DevicesOnline()
				} else if dev.LastSeen == 0 {
					lastSeenString = i18n.DevicesNeverSeen()
				} else {
					lastSeenString = time.Unix(dev.LastSeen, 0).Format("1/2 2006 3:04PM")
				}
			}

			createdAtLabel := widget.NewLabel(i18n.DevicesCreatedLabel())
			createdAtString := time.Unix(dev.CreatedAt, 0).Format("1/2 2006")

			var editDeviceDialog dialog.Dialog
			var hideEditDialog bool
			confirmRevokeCleanup := func() {
				if hideEditDialog {
					editDeviceDialog.Hide()
				}
			}
			deviceDisplayName := dev.Name
			if deviceDisplayName == "" {
				deviceDisplayName = dev.Address
			}
			revokeBody := widget.NewLabel(i18n.DevicesRevokeBody())
			revokeBody.Wrapping = fyne.TextWrapWord
			confirmRevokeDialog := dialog.NewCustomConfirm(
				i18n.DevicesRevokeTitle(deviceDisplayName),
				i18n.DevicesRevoke(),
				i18n.ActionCancel(),
				revokeBody,
				func(confirmed bool) {
					hideEditDialog = confirmed
					if confirmed {
						ui.bounce.RevokeDevice(dev.ID, ui.onActionError("", nil))
					}
				},
				ui.window,
			)
			revokeButton := widget.NewButton(i18n.DevicesRevoke(), func() {
				ui.showDialog(confirmRevokeDialog, confirmRevokeCleanup)
			})
			revokeButton.Importance = widget.DangerImportance

			editDeviceContainer := container.NewVBox(
				container.New(
					layout.NewBorderLayout(nil, nil, nameLabel, nil),
					nameLabel,
					nameEntry,
				),
				container.New(
					layout.NewBorderLayout(nil, nil, addressLabel, nil),
					addressLabel,
					addressEntry,
				),
			)
			if !dev.Local {
				editDeviceContainer.Add(
					container.New(
						layout.NewBorderLayout(nil, nil, lastSeenLabel, nil),
						lastSeenLabel,
						widget.NewLabel(lastSeenString),
					),
				)
			}
			editDeviceContainer.Add(
				container.New(
					layout.NewBorderLayout(nil, nil, createdAtLabel, nil),
					createdAtLabel,
					widget.NewLabel(createdAtString),
				),
			)
			if !dev.Local {
				editDeviceContainer.Add(revokeButton)
			}

			var applied bool
			editDeviceCleanup := func() {
				if !applied {
					nameEntry.Text = dev.Name
				}
			}
			editDeviceDialog = dialog.NewCustomConfirm(i18n.DevicesDetailsTitle(), i18n.ActionSave(), i18n.ActionCancel(), editDeviceContainer, func(apply bool) {
				applied = apply
				if apply {
					if dev.Name != nameEntry.Text {
						ui.bounce.RenameDevice(dev.ID, strings.TrimSpace(nameEntry.Text), ui.onActionError("", nil))
					}
				}
			}, ui.window)

			return editDeviceDialog, editDeviceCleanup, state
		}(*dev)

		currentDevicesList.Objects = append(
			currentDevicesList.Objects,
			newDeviceButton(
				dev.Name,
				dev.Address,
				state,
				dev.Encrypted,
				false,
				func() {
					ui.showDialog(editDeviceDialog, editDeviceCleanup)
				},
			),
		)
	}
	ui.containers.currentDevices.Content = currentDevicesList

	currentDevicesHeight := float32(0)
	for i, obj := range currentDevicesList.Objects {
		if i == 8 {
			break
		}
		currentDevicesHeight += obj.MinSize().Height
	}
	currentDevicesHeight += theme.Padding() * float32(len(currentDevicesList.Objects)+1)
	ui.containers.currentDevices.SetMinSize(fyne.Size{Height: currentDevicesHeight})

	ui.containers.currentDevices.Refresh()
	if ui.views.devices != nil {
		ui.views.devices.Refresh()
	}
}

func (ui *ui) buildDevices() {
	devicesLabel := widget.NewLabel(i18n.DevicesTitle())
	devicesLabel.TextStyle = fyne.TextStyle{Bold: true}

	ui.containers.currentDevices = container.NewVScroll(container.NewVBox())

	addDeviceButton := widget.NewButton(i18n.LinkDevice(), func() {
		ui.showDisplaySyncString()
	})
	addDeviceButton.Importance = widget.HighImportance
	addDeviceButtonBar := container.New(
		layout.NewBorderLayout(nil, nil, nil, addDeviceButton),
		addDeviceButton,
	)

	devicesContainer := container.NewVBox(
		devicesLabel,
		ui.containers.currentDevices,
		addDeviceButtonBar,
	)

	var closeBar fyne.CanvasObject
	if fyne.CurrentDevice().IsMobile() {
		closeButton := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
			ui.mobileBack()
		})
		closeButton.Importance = widget.LowImportance

		closeBar = container.New(
			layout.NewBorderLayout(nil, nil, closeButton, nil),
			closeButton,
		)
	} else {
		closeButton := widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
			ui.showMainContainer()
		})
		closeButton.Importance = widget.LowImportance

		closeBar = container.New(
			layout.NewBorderLayout(nil, nil, nil, closeButton),
			closeButton,
		)
	}

	ui.views.devices = container.New(
		layout.NewBorderLayout(closeBar, nil, nil, nil),
		closeBar,
		devicesContainer,
	)
}
