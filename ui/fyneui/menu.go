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

func (ui *ui) buildMenu() {
	ui.containers.mainMenu = fyne.NewMainMenu(
		fyne.NewMenu(
			i18n.AppName(),
			fyne.NewMenuItem(i18n.DevicesTitle(), func() {
				ui.showDevices()
			}),
			fyne.NewMenuItem(i18n.SettingsTitle(), func() {
				ui.showSettings()
			}),
		),
		fyne.NewMenu(
			i18n.MenuChat(),
			fyne.NewMenuItem(i18n.AddContact(), func() {
				ui.showAddUser()
			}),
			fyne.NewMenuItem(i18n.ContactsTitle(), func() {
				ui.showNewDM()
			}),
			fyne.NewMenuItem(i18n.NewGroup(), func() {
				ui.showNewGroup()
			}),
		),
	)
}

func (ui *ui) showMobileMenu() {
	ui.state.viewStack = append(ui.state.viewStack, view{viewType: viewTypeMenu})
	ui.setContent(viewTypeMenu, ui.views.mobileMenu)
}

func (ui *ui) buildMobileMenu() {
	backButton := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
		if fyne.CurrentDevice().IsMobile() {
			ui.mobileBack()
		} else {
			ui.showMainContainer()
		}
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
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/add_contact.png")), i18n.AddContact(), 75, func() { ui.showAddUser() }),
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/contacts.png")), i18n.ContactsTitle(), 75, func() { ui.showNewDM() }),
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/new_group.png")), i18n.NewGroup(), 75, func() { ui.showNewGroup() }),
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/my_profile.png")), i18n.DevicesTitle(), 75, func() { ui.showDevices() }),
			newSettingsButton(canvas.NewImageFromResource(newEmbeddedResource("icons/menu/settings.png")), i18n.SettingsTitle(), 75, func() { ui.showSettings() }),
		)),
	)
}
