package fyneui

import (
	"errors"
	"io"
	"strings"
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
	log "github.com/sirupsen/logrus"
)

type newGroup struct {
	icon                          *defaultImage
	iconData                      []byte
	nameEntry                     *widget.Entry
	selectedSection               *fyne.Container
	selectedSearchEntry           *widget.Entry
	selectedListHost              *fyne.Container
	availableSection              *fyne.Container
	availableSearchEntry          *widget.Entry
	availableListHost             *fyne.Container
	pendingUsers                  *userStore
	createButton                  *widget.Button
	retentionSelection            *widget.Select
	userManagementRestrictedCheck *widget.Check
	groupEditsRestrictedCheck     *widget.Check
	postingRestrictedCheck        *widget.Check
}

func (ui *ui) buildNewGroup() {
	ng := &newGroup{
		nameEntry:            widget.NewEntry(),
		iconData:             []byte{},
		selectedSearchEntry:  widget.NewEntry(),
		selectedListHost:     container.NewVBox(),
		availableSearchEntry: widget.NewEntry(),
		availableListHost:    container.NewVBox(),
		pendingUsers:         newUserStore(),
	}
	ui.widgets.newGroup = ng

	ng.selectedSearchEntry.SetPlaceHolder(i18n.ThreadsSearchHint())
	ng.selectedSearchEntry.OnChanged = func(string) {
		ui.refreshNewGroupUserSelections()
	}
	ng.selectedSearchEntry.Hide()

	ng.availableSearchEntry.SetPlaceHolder(i18n.ThreadsSearchHint())
	ng.availableSearchEntry.OnChanged = func(string) {
		ui.refreshNewGroupUserSelections()
	}
	ng.availableSearchEntry.Hide()

	ng.retentionSelection = widget.NewSelect(retentionSelections, nil)
	ng.retentionSelection.Selected = getRetentionName(ui.state.settings.DefaultGroupRetention)
	ng.userManagementRestrictedCheck = widget.NewCheck(i18n.NewGroupRestrictUserManagement(), func(_ bool) {})
	ng.userManagementRestrictedCheck.SetChecked(ui.state.settings.NewGroupRestrictUserManagement)
	ng.groupEditsRestrictedCheck = widget.NewCheck(i18n.NewGroupRestrictGroupEdits(), func(_ bool) {})
	ng.groupEditsRestrictedCheck.SetChecked(ui.state.settings.NewGroupRestrictGroupEdits)
	ng.postingRestrictedCheck = widget.NewCheck(i18n.NewGroupRestrictPosting(), func(_ bool) {})
	ng.postingRestrictedCheck.SetChecked(ui.state.settings.NewGroupRestrictPosting)

	closeBar := newScreenHeader(i18n.NewGroup(), func() {
		ui.navigateBack()
	})

	ng.createButton = widget.NewButton(i18n.NewGroupCreate(), func() {
		trimmedName := strings.TrimSpace(ng.nameEntry.Text)
		if trimmedName == "" {
			return
		}
		ng.createButton.Disable()
		ng.nameEntry.Disable()

		selectedRetentionString := ng.retentionSelection.Selected
		selectedRetentionValue, ok := retentionValues[selectedRetentionString]
		if !ok {
			selectedRetentionValue = ui.state.settings.DefaultGroupRetention
		}

		initialInvites := []chat.ID{}
		for _, u := range ng.pendingUsers.alphabetized() {
			initialInvites = append(initialInvites, u.id)
		}

		req := chat.NewGroup{
			Name:                   trimmedName,
			Image:                  ng.iconData,
			InitialInvites:         initialInvites,
			Retention:              selectedRetentionValue,
			RestrictUserManagement: ng.userManagementRestrictedCheck.Checked,
			RestrictGroupEdits:     ng.groupEditsRestrictedCheck.Checked,
			RestrictPosting:        ng.postingRestrictedCheck.Checked,
		}

		id := ui.onAction(func(res chat.ActionResult) {
			if !res.OK {
				ui.showDialog(dialog.NewError(errors.New(i18n.NewGroupFailed()), ui.window), nil)
			}
			ng.nameEntry.Enable()
			if strings.TrimSpace(ng.nameEntry.Text) != "" {
				ng.createButton.Enable()
			}
		})
		ui.bounce.CreateGroup(req, id)
	})
	ng.createButton.Importance = widget.HighImportance
	ng.createButton.Disable()

	ng.nameEntry.SetPlaceHolder(i18n.NewGroupName())
	ng.nameEntry.OnChanged = func(str string) {
		if trimmed := strings.TrimLeftFunc(str, unicode.IsSpace); trimmed != str {
			str = trimmed
			ng.nameEntry.CursorRow = 0
			ng.nameEntry.CursorColumn = 0
		}
		str = limitRunes(str, chat.MaximumNameLength)
		if ng.nameEntry.Text != str {
			ng.nameEntry.Text = str
			ng.nameEntry.Refresh()
		}

		trimmed := strings.TrimSpace(str)
		if trimmed == "" {
			ng.icon.setString("")
			ng.createButton.Disable()
		} else {
			r, _ := utf8.DecodeRuneInString(trimmed)
			if r == utf8.RuneError {
				ng.icon.setString("")
			} else {
				ng.icon.setString(strings.ToUpper(string(r)))
			}
			ng.createButton.Enable()
		}
	}

	fileGetter := func(_ chat.ID) ([]byte, error) {
		return ng.iconData, nil
	}
	ng.icon = newDefaultImage(chat.NilID, []chat.ID{}, "", heroAvatarSize(), fileGetter, func() {
		dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if reader == nil {
				return
			}
			if err != nil {
				log.WithFields(log.Fields{"error": err.Error()}).Debug("error selecting image for new group")
				return
			}

			size, reader, err := fileSizeInReader(reader)
			if err != nil {
				log.WithFields(log.Fields{"error": err.Error()}).Error("error getting file size")
				if reader != nil {
					reader.Close()
				}
				return
			}
			if size > chat.EmbeddedFileLimit {
				ui.showDialog(dialog.NewError(errors.New(i18n.ConvImageTooLarge()), ui.window), nil)
				reader.Close()
				return
			}

			data, err := io.ReadAll(io.LimitReader(reader, chat.EmbeddedFileLimit+1))
			reader.Close()
			if err != nil {
				log.WithFields(log.Fields{"error": err.Error()}).Debug("error reading new group image")
				return
			}
			if int64(len(data)) > chat.EmbeddedFileLimit {
				ui.showDialog(dialog.NewError(errors.New(i18n.ConvImageTooLarge()), ui.window), nil)
				return
			}
			if _, _, err := decodeBoundedImage(data); err != nil {
				ui.showDialog(dialog.NewError(errors.New(i18n.ConvInvalidImage()), ui.window), nil)
				return
			}

			ng.iconData = data
			ng.icon.images = []chat.ID{chat.NewID()}
			ng.icon.setBackground()
			ng.icon.Refresh()
		}, ui.window).Show()
	})
	ng.icon.setEditable(true)

	ng.selectedSection = container.NewVBox(
		newSectionHeader(i18n.NewGroupMembersToAdd()),
		ng.selectedSearchEntry,
		ng.selectedListHost,
	)
	ng.availableSection = container.NewVBox(
		newSectionHeader(i18n.NewGroupAllContacts()),
		ng.availableSearchEntry,
		ng.availableListHost,
	)

	newGroupBody := container.NewVBox(
		container.NewCenter(ng.icon),
		widget.NewLabel(i18n.NewGroupName()),
		ng.nameEntry,
		widget.NewSeparator(),
		ng.selectedSection,
		widget.NewSeparator(),
		ng.availableSection,
		widget.NewSeparator(),
		widget.NewAccordion(
			&widget.AccordionItem{
				Title: i18n.NewGroupAdvanced(),
				Detail: container.NewVBox(
					newSectionHeader(i18n.SettingsDisappearing()),
					container.NewBorder(nil, nil, widget.NewLabel(i18n.ContactRetentionLabel()), ng.retentionSelection),
					widget.NewSeparator(),
					newSectionHeader(i18n.GroupInfoPermissions()),
					ng.userManagementRestrictedCheck,
					ng.groupEditsRestrictedCheck,
					ng.postingRestrictedCheck,
				),
			},
		),
		widget.NewSeparator(),
		container.NewBorder(nil, nil, nil, ng.createButton),
	)

	ui.views.newGroup = container.New(
		layout.NewBorderLayout(closeBar, nil, nil, nil),
		closeBar,
		newCenteredColumnScroll(newGroupBody),
	)
}

func (ui *ui) showNewGroup() {
	ui.clearNewGroupSelectors()
	ui.pushView(view{viewType: viewTypeNewGroup}, ui.views.newGroup)
	if !fyne.CurrentDevice().IsMobile() {
		ui.window.Canvas().Focus(ui.widgets.newGroup.nameEntry)
	}
}

func (ui *ui) clearNewGroupSelectors() {
	ng := ui.widgets.newGroup
	ng.nameEntry.Enable()
	ng.nameEntry.SetText("")
	ng.createButton.Disable()

	ng.icon.setString("")
	ng.iconData = []byte{}
	ng.icon.images = []chat.ID{}
	ng.icon.setBackground()
	ng.icon.Refresh()

	ng.selectedSearchEntry.SetText("")
	ng.availableSearchEntry.SetText("")
	ng.pendingUsers.empty()
	ui.refreshNewGroupUserSelections()

	ng.retentionSelection.Selected = getRetentionName(ui.state.settings.DefaultGroupRetention)
	ng.retentionSelection.Refresh()
	ng.userManagementRestrictedCheck.SetChecked(ui.state.settings.NewGroupRestrictUserManagement)
	ng.groupEditsRestrictedCheck.SetChecked(ui.state.settings.NewGroupRestrictGroupEdits)
	ng.postingRestrictedCheck.SetChecked(ui.state.settings.NewGroupRestrictPosting)
}

func (ui *ui) refreshNewGroupUserSelections() {
	ng := ui.widgets.newGroup
	if ng == nil {
		return
	}

	// Selected members list (rendered above Available contacts), with `-` button on the right.
	allSelected := ng.pendingUsers.alphabetized()
	if len(allSelected) > userBoxScrollThreshold {
		ng.selectedSearchEntry.Show()
	} else {
		ng.selectedSearchEntry.Hide()
		if ng.selectedSearchEntry.Text != "" {
			ng.selectedSearchEntry.SetText("")
		}
	}
	selectedMatches := ng.pendingUsers.search(ng.selectedSearchEntry.Text)
	selectedRows := container.NewVBox()
	for _, thisUser := range selectedMatches {
		u := thisUser
		icon := newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
		rowBtn := newUserButton(icon, u.getDisplayName(), false, nil)
		removeBtn := widget.NewButtonWithIcon("", theme.ContentRemoveIcon(), func() {
			ng.pendingUsers.remove(u.id)
			ui.refreshNewGroupUserSelections()
		})
		removeBtn.Importance = widget.LowImportance
		selectedRows.Add(container.NewBorder(nil, nil, nil, removeBtn, rowBtn))
	}
	if len(allSelected) == 0 {
		ng.selectedSection.Hide()
	} else {
		ng.selectedSection.Show()
		if len(allSelected) > userBoxScrollThreshold {
			ng.selectedListHost.Objects = []fyne.CanvasObject{newFixedHeightBox(userBoxScrollMaxHeight, container.NewVScroll(selectedRows))}
		} else {
			ng.selectedListHost.Objects = []fyne.CanvasObject{selectedRows}
		}
		ng.selectedListHost.Refresh()
	}

	// Available contacts (non-blocked, non-self, not yet selected), with `+` button on the right.
	var totalAvailable int
	for _, u := range ui.users.alphabetized() {
		if u.blocked || (ui.state.profile != nil && u.id == ui.state.profile.id) || ng.pendingUsers.contains(u.id) {
			continue
		}
		totalAvailable++
	}
	if totalAvailable > userBoxScrollThreshold {
		ng.availableSearchEntry.Show()
	} else {
		ng.availableSearchEntry.Hide()
		if ng.availableSearchEntry.Text != "" {
			ng.availableSearchEntry.SetText("")
		}
	}

	availableRows := container.NewVBox()
	for _, thisUser := range ui.users.search(ng.availableSearchEntry.Text) {
		u := thisUser
		if u.blocked || (ui.state.profile != nil && u.id == ui.state.profile.id) || ng.pendingUsers.contains(u.id) {
			continue
		}
		icon := newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
		rowBtn := newUserButton(icon, u.getDisplayName(), false, nil)
		addBtn := widget.NewButtonWithIcon("", theme.ContentAddIcon(), func() {
			ng.pendingUsers.add(u)
			ui.refreshNewGroupUserSelections()
		})
		addBtn.Importance = widget.LowImportance
		availableRows.Add(container.NewBorder(nil, nil, nil, addBtn, rowBtn))
	}
	if len(availableRows.Objects) == 0 {
		availableRows.Add(newHelpLabel(i18n.GroupInfoInviteEmpty()))
	}
	if totalAvailable > userBoxScrollThreshold {
		ng.availableListHost.Objects = []fyne.CanvasObject{newFixedHeightBox(userBoxScrollMaxHeight, container.NewVScroll(availableRows))}
	} else {
		ng.availableListHost.Objects = []fyne.CanvasObject{availableRows}
	}
	ng.availableListHost.Refresh()
}
