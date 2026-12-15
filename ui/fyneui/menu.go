package fyneui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/ui/i18n"
)

// showDesktopAppMenu opens the canonical 5-item menu upward above the sidebar bottom-bar menu button.
func (ui *ui) showDesktopAppMenu(anchor fyne.CanvasObject) {
	addContactItem := fyne.NewMenuItem(i18n.AddContact(), func() {
		ui.showAddUser()
	})
	addContactItem.Disabled = ui.state.deviceRevoked

	contactsItem := fyne.NewMenuItem(i18n.ContactsTitle(), func() {
		ui.showNewDM()
	})
	newGroupItem := fyne.NewMenuItem(i18n.NewGroup(), func() {
		ui.showNewGroup()
	})

	devicesItem := fyne.NewMenuItem(i18n.DevicesTitle(), func() {
		ui.showDevices()
	})
	devicesItem.Disabled = ui.state.deviceRevoked

	settingsItem := fyne.NewMenuItem(i18n.SettingsTitle(), func() {
		ui.showSettings()
	})

	menu := fyne.NewMenu("",
		addContactItem,
		contactsItem,
		newGroupItem,
		devicesItem,
		settingsItem,
	)
	pop := widget.NewPopUpMenu(menu, ui.window.Canvas())
	menuSize := pop.MinSize()
	canvasSize := ui.window.Canvas().Size()

	btnPos := ui.app.Driver().AbsolutePositionForObject(anchor)
	btnSize := anchor.Size()
	x := btnPos.X + btnSize.Width - menuSize.Width
	if x < theme.Padding() {
		x = theme.Padding()
	}
	if x+menuSize.Width > canvasSize.Width {
		x = canvasSize.Width - menuSize.Width
	}
	y := btnPos.Y - menuSize.Height
	if y < theme.Padding() {
		y = theme.Padding()
	}
	pop.ShowAtPosition(fyne.NewPos(x, y))
}

func (ui *ui) showMobileMenu() {
	ui.pushView(view{viewType: viewTypeMenu}, ui.views.mobileMenu)
}

func (ui *ui) buildMobileMenu() {
	backButton := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
		ui.navigateBack()
	})
	backButton.Importance = widget.LowImportance
	backBar := container.New(
		layout.NewBorderLayout(nil, nil, backButton, nil),
		backButton,
	)
	header := container.NewVBox(
		backBar,
		makeLogo(247, 75),
	)

	ui.views.mobileMenu = container.New(
		layout.NewBorderLayout(header, nil, nil, nil),
		header,
		container.NewVScroll(container.NewVBox(
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/add_contact.png")), i18n.AddContact(), 75, func() {
				if !ui.state.deviceRevoked {
					ui.showAddUser()
				}
			}),
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/contacts.png")), i18n.ContactsTitle(), 75, func() { ui.showNewDM() }),
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/new_group.png")), i18n.NewGroup(), 75, func() { ui.showNewGroup() }),
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/my_profile.png")), i18n.DevicesTitle(), 75, func() {
				if !ui.state.deviceRevoked {
					ui.showDevices()
				}
			}),
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/settings.png")), i18n.SettingsTitle(), 75, func() { ui.showSettings() }),
		)),
	)
}
