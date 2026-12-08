package fyneui

import (
	"bytes"
	"errors"
	"image/png"
	"io"
	"strings"
	"time"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/software"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	log "github.com/sirupsen/logrus"
)

var dontWarnAboutSharingHistory = "dontWarnAboutSharingHistory"

func (ui *ui) showEditGroupContainer(g *group) {
	ui.setGroupMutedUntilButton(g)
	if fyne.CurrentDevice().IsMobile() {
		ui.state.viewStack = append(ui.state.viewStack, view{viewType: viewTypeGroupSettings, context: g.id})
	}
	ui.setContent(viewTypeGroupSettings, g.editContainer)
	g.editContainer.Show()
}

func (ui *ui) buildEditGroupContainer(g *group) {
	g.editThreadNameEntry.Text = g.name

	g.editIcon = newDefaultImage(g.id, g.images, g.initial, 128, ui.bounce.GetFileData, func() {
		dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if reader == nil {
				return
			}

			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Debug("error selecting new group image")
				return
			}

			var size int64
			size, reader, err = fileSizeInReader(reader)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error getting file size")
				reader.Close()
				return
			}
			if size > chat.EmbeddedFileLimit {
				ui.showDialog(dialog.NewError(errors.New(i18n.ConvImageTooLarge()), ui.window), nil)
				reader.Close()
				return
			}

			data, err := io.ReadAll(reader)
			reader.Close()
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Debug("error reading new group image")
				return
			}

			// TODO: make sure data is a valid image, allow for editing, etc
			// TODO: don't actually set it until they hit save?

			ui.bounce.SetGroupImage(g.id, data, ui.onActionError("", nil))
		}, ui.window).Show() // We do not use showDialog here because on mobile this uses a native intent
	})
	g.editIcon.newBackgroundCallback = func() {
		img := software.Render(g.editIcon, theme.Current())
		var buf bytes.Buffer
		err := png.Encode(&buf, img)
		if err == nil {
			ui.bounce.SetNotificationIcon(g.id.String(), buf.Bytes())
		}
	}
	g.editIcon.setBackground()

	g.retentionSelection = widget.NewSelect(retentionSelections, nil)
	g.retentionSelection.Selected = getRetentionName(g.retention)

	g.readReceiptOverrideSelection = widget.NewSelect(ui.readReceiptOverrideSelectionOptions(), nil)
	g.refreshReadReceiptSettingSelection(ui.readReceiptOverrideSelectionOptions())
	g.typingIndicatorOverrideSelection = widget.NewSelect(ui.typingIndicatorOverrideSelectionOptions(), nil)
	g.refreshTypingIndicatorSettingSelection(ui.typingIndicatorOverrideSelectionOptions())

	returnToThread := false
	focusEntry := false
	confirmCleanup := func() {
		if returnToThread {
			if fyne.CurrentDevice().IsMobile() {
				ui.mobileBack()
			} else {
				ui.showMainContainer()
			}
			if focusEntry {
				ui.window.Canvas().Focus(g.getEntry())
			}
		}
	}

	confirmClearHistory := dialog.NewConfirm(
		i18n.ConfirmClearHistoryTitle(),
		i18n.ConfirmClearHistoryBody(),
		func(confirmed bool) {
			returnToThread = confirmed
			focusEntry = confirmed
			if confirmed {
				ui.bounce.ClearGroupChatHistory(g.id, ui.onActionError("", nil))
			}
		},
		ui.window,
	)
	g.clearHistoryButton = widget.NewButton(i18n.ThreadActionClearHistory(), func() {
		ui.showDialog(confirmClearHistory, confirmCleanup)
	})
	g.clearHistoryButton.Importance = widget.DangerImportance

	confirmLeaveGroup := dialog.NewConfirm(
		i18n.ConfirmLeaveTitle(),
		i18n.ConfirmLeaveBody(),
		func(confirmed bool) {
			returnToThread = confirmed
			focusEntry = false
			if confirmed {
				ui.bounce.RemoveUserFromGroup(g.id, ui.state.profile.id, ui.onActionError("", nil))
			}
		},
		ui.window,
	)

	g.leaveGroupButton = widget.NewButton(i18n.ThreadActionLeave(), func() {
		ui.showDialog(confirmLeaveGroup, confirmCleanup)
	})
	g.leaveGroupButton.Importance = widget.DangerImportance

	confirmDeleteGroup := dialog.NewConfirm(
		i18n.GroupInfoDeleteTitle(),
		i18n.GroupInfoDeleteBody(),
		func(confirmed bool) {
			returnToThread = confirmed
			focusEntry = false
			if confirmed {
				ui.bounce.DeleteGroup(g.id, ui.onActionError("", nil))
			}
		},
		ui.window,
	)
	g.deleteGroupButton = widget.NewButton(i18n.GroupInfoDelete(), func() {
		ui.showDialog(confirmDeleteGroup, confirmCleanup)
	})
	g.deleteGroupButton.Importance = widget.DangerImportance

	confirmBlockGroup := dialog.NewConfirm(
		i18n.ConfirmBlockGroupTitle(),
		i18n.ConfirmBlockGroupBody(),
		func(confirmed bool) {
			returnToThread = confirmed
			focusEntry = false
			if confirmed {
				ui.bounce.BlockGroup(g.id, ui.onActionError("", nil))
			}
		},
		ui.window,
	)
	g.blockGroupButton = widget.NewButton(i18n.ThreadActionBlockGroup(), func() {
		ui.showDialog(confirmBlockGroup, confirmCleanup)
	})
	g.blockGroupButton.Importance = widget.DangerImportance

	saveButton := widget.NewButton(i18n.ActionSave(), func() {
		// Update the group name if it was changed
		newThreadName := g.editThreadNameEntry.Text
		if g.name != newThreadName {
			ui.bounce.RenameGroup(g.id, strings.TrimSpace(newThreadName), ui.onActionError("", nil))
		}

		// Update the retention if it changed
		selectedRetentionString := g.retentionSelection.Selected
		selectedRetentionValue, ok := retentionValues[selectedRetentionString]
		if !ok {
			log.WithFields(log.Fields{
				"group_id":  g.id,
				"selection": selectedRetentionString,
			}).Error("invalid retention selection")
		} else {
			if g.retention != selectedRetentionValue {
				ui.bounce.SetGroupRetention(g.id, selectedRetentionValue, ui.onActionError("", nil))
			}
		}

		// Update the permissions if needed
		if g.restrictUserManagementCheck.Checked && !g.restrictUserManagement {
			ui.bounce.RestrictUserManagement(g.id, ui.onActionError("", nil))
		}
		if !g.restrictUserManagementCheck.Checked && g.restrictUserManagement {
			ui.bounce.UnrestrictUserManagement(g.id, ui.onActionError("", nil))
		}
		if g.restrictGroupEditsCheck.Checked && !g.restrictGroupEdits {
			ui.bounce.RestrictGroupEdits(g.id, ui.onActionError("", nil))
		}
		if !g.restrictGroupEditsCheck.Checked && g.restrictGroupEdits {
			ui.bounce.UnrestrictGroupEdits(g.id, ui.onActionError("", nil))
		}
		if g.restrictPostingCheck.Checked && !g.restrictPosting {
			ui.bounce.RestrictPosting(g.id, ui.onActionError("", nil))
		}
		if !g.restrictPostingCheck.Checked && g.restrictPosting {
			ui.bounce.UnrestrictPosting(g.id, ui.onActionError("", nil))
		}

		// Capture read receipt selection state
		readReceiptSelection := g.readReceiptOverrideSelection.Selected
		defaultReadReceiptSelected := readReceiptSelection == defaultOn || readReceiptSelection == defaultOff
		switchedReadReceiptDefault := (defaultReadReceiptSelected && g.overrideReadReceiptSetting) || (!defaultReadReceiptSelected && !g.overrideReadReceiptSetting)
		switchedReadReceiptEnabled := (readReceiptSelection == off && g.readReceiptsEnabled) || (readReceiptSelection == on && !g.readReceiptsEnabled)
		// Capture typing indicator selection state
		typingIndicatorSelection := g.typingIndicatorOverrideSelection.Selected
		defaultTypingIndicatorSelected := typingIndicatorSelection == defaultOn || typingIndicatorSelection == defaultOff
		switchedTypingIndicatorDefault := (defaultTypingIndicatorSelected && g.overrideTypingIndicatorSetting) || (!defaultTypingIndicatorSelected && !g.overrideTypingIndicatorSetting)
		switchedTypingIndicatorEnabled := (typingIndicatorSelection == off && g.typingIndicatorsEnabled) || (typingIndicatorSelection == on && !g.typingIndicatorsEnabled)
		// Set values if needed
		if switchedReadReceiptDefault || switchedReadReceiptEnabled {
			id := ui.onActionError("", nil)
			if defaultReadReceiptSelected {
				ui.bounce.SetGroupReadReceiptSettings(g.id, false, true, id)
			} else if readReceiptSelection == on {
				ui.bounce.SetGroupReadReceiptSettings(g.id, true, true, id)
			} else if readReceiptSelection == off {
				ui.bounce.SetGroupReadReceiptSettings(g.id, true, false, id)
			} else {
				log.WithFields(log.Fields{
					"group_id":  g.id,
					"selection": readReceiptSelection,
				}).Error("invalid selection for read receipt override")
			}
		}
		if switchedTypingIndicatorDefault || switchedTypingIndicatorEnabled {
			id := ui.onActionError("", nil)
			if defaultTypingIndicatorSelected {
				ui.bounce.SetGroupTypingIndicatorSettings(g.id, false, true, id)
			} else if typingIndicatorSelection == on {
				ui.bounce.SetGroupTypingIndicatorSettings(g.id, true, true, id)
			} else if typingIndicatorSelection == off {
				ui.bounce.SetGroupTypingIndicatorSettings(g.id, true, false, id)
			} else {
				log.WithFields(log.Fields{
					"group_id":  g.id,
					"selection": typingIndicatorSelection,
				}).Error("invalid selection for typing indicator override")
			}
		}

		if fyne.CurrentDevice().IsMobile() {
			ui.mobileBack()
		} else {
			ui.showMainContainer()
			ui.window.Canvas().Focus(g.getEntry())
		}
	})
	saveButton.Importance = widget.HighImportance

	cancelChanges := func() {
		// Reset name
		g.editThreadNameEntry.Text = g.name
		g.editThreadNameEntry.Refresh()

		// Reset retention
		g.retentionSelection.Selected = getRetentionName(g.retention)
		g.retentionSelection.Refresh()

		// Reset user editing
		g.pendingUsers.empty()
		ui.refreshUserSelections(g)

		// Reset permissions
		g.restrictUserManagementCheck.SetChecked(g.restrictUserManagement)
		g.restrictGroupEditsCheck.SetChecked(g.restrictGroupEdits)
		g.restrictPostingCheck.SetChecked(g.restrictPosting)

		// Reset the read receipt and typing indicator overrides
		g.refreshReadReceiptSettingSelection(ui.readReceiptOverrideSelectionOptions())
		g.refreshTypingIndicatorSettingSelection(ui.typingIndicatorOverrideSelectionOptions())

		// Show main container
		if fyne.CurrentDevice().IsMobile() {
			ui.mobileBack()
		} else {
			ui.showMainContainer()
			ui.window.Canvas().Focus(g.getEntry())
		}
	}
	cancelButton := widget.NewButton(i18n.ActionCancel(), cancelChanges)

	actionButtons := container.New(
		layout.NewBorderLayout(nil, nil, cancelButton, saveButton),
		saveButton,
		cancelButton,
	)

	usersLabel := newSectionHeader(i18n.GroupInfoMembers())
	currentUsersListView := container.New(
		layout.NewBorderLayout(usersLabel, nil, nil, nil),
		usersLabel,
		g.currentUsersContainer,
	)
	g.invitesLabel = newSectionHeader(i18n.GroupInfoInvites())
	currentInvitesListView := container.New(
		layout.NewBorderLayout(g.invitesLabel, nil, nil, nil),
		g.invitesLabel,
		g.currentInvitesContainer,
	)

	g.newUserSearchEntry = widget.NewEntry()
	g.newUserSearchEntry.SetPlaceHolder(i18n.ContactsSearchHint())
	g.newUserSearchEntry.OnChanged = func(str string) {
		ui.refreshAvailableNewUsers(g, ui.users.search(str))
	}
	newUserSelector := container.New(
		layout.NewBorderLayout(g.newUserSearchEntry, nil, nil, nil),
		g.newUserSearchEntry,
		container.NewVBox(
			widget.NewLabel(i18n.NewGroupMembersToAdd()),
			g.pendingUsersContainer,
			widget.NewLabel(i18n.NewGroupAllContacts()),
			g.availableNewUsersScroll,
		),
	)

	addUsersDialogCleanup := func() {
		g.pendingUsers.empty()
		ui.refreshUserSelections(g)
		g.newUserSearchEntry.Text = ""
		g.newUserSearchEntry.Refresh()
		ui.refreshAvailableNewUsers(g, ui.users.search(g.newUserSearchEntry.Text))
	}
	addUsersDialog := dialog.NewCustomConfirm(i18n.GroupInfoInvitePeople(), i18n.ActionSave(), i18n.ActionCancel(), newUserSelector, func(apply bool) {
		if apply {
			for _, thisUser := range g.pendingUsers.userList {
				ui.bounce.InviteUserToGroup(g.id, thisUser.id, ui.onActionError("", nil))
			}
		}
	}, ui.window)
	g.addUsersButton = widget.NewButton(i18n.GroupInfoInvitePeople(), func() {
		if ui.app.Preferences().Bool(dontWarnAboutSharingHistory) {
			ui.showDialog(
				addUsersDialog,
				addUsersDialogCleanup,
			)
		} else {
			warningText := widget.NewLabel(i18n.GroupInfoHistoryWarningBody())
			warningText.Wrapping = fyne.TextWrapWord
			ui.showDialog(dialog.NewCustomConfirm(
				i18n.GroupInfoHistoryWarningTitle(),
				i18n.ActionDontShowAgain(),
				i18n.ActionContinue(),
				warningText,
				func(hideForever bool) {
					if hideForever {
						ui.app.Preferences().SetBool(dontWarnAboutSharingHistory, true)
					}
					ui.showDialog(
						addUsersDialog,
						addUsersDialogCleanup,
					)
				},
				ui.window,
			), nil)
		}
	})

	closeBar := newScreenHeader(i18n.GroupInfoTitle(), cancelChanges)

	editGroupFeatures := container.NewVBox(
		container.NewCenter(g.editIcon),
		g.editThreadNameEntry,
	)
	if g.createdAt > 0 {
		createdLabel := widget.NewLabel(i18n.GroupInfoCreatedOn(time.Unix(g.createdAt, 0).Format(time.DateOnly)))
		createdLabel.Alignment = fyne.TextAlignCenter
		editGroupFeatures.Add(createdLabel)
	}
	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(newSectionHeader(i18n.GroupInfoNotifications()))
	editGroupFeatures.Add(container.NewHBox(g.muteButton))
	editGroupFeatures.Add(g.muteSubtitle)

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(newSectionHeader(i18n.SettingsDisappearing()))
	editGroupFeatures.Add(container.NewHBox(
		widget.NewLabel(i18n.SettingsDefaultGroupRetention()),
		g.retentionSelection,
	))

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(newSectionHeader(i18n.GroupInfoPrivacy()))
	editGroupFeatures.Add(newHelpLabel(i18n.GroupInfoPrivacyHelp()))
	editGroupFeatures.Add(container.NewHBox(
		widget.NewLabel(i18n.SettingsReadReceipts()),
		g.readReceiptOverrideSelection,
	))
	editGroupFeatures.Add(container.NewHBox(
		widget.NewLabel(i18n.SettingsTypingIndicators()),
		g.typingIndicatorOverrideSelection,
	))

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(currentUsersListView)
	editGroupFeatures.Add(currentInvitesListView)
	editGroupFeatures.Add(container.NewHBox(g.addUsersButton))

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(newSectionHeader(i18n.GroupInfoPermissions()))
	editGroupFeatures.Add(g.restrictUserManagementCheck)
	editGroupFeatures.Add(g.restrictGroupEditsCheck)
	editGroupFeatures.Add(g.restrictPostingCheck)

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(widget.NewAccordion(
		&widget.AccordionItem{
			Title:  i18n.GroupInfoAdvanced(),
			Detail: newCopyableIDRow(i18n.GroupInfoGroupId(), g.id.String(), ui.window),
		},
	))

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(newSectionHeader(i18n.GroupInfoDangerZone()))
	editGroupFeatures.Add(container.New(
		layout.NewRowWrapLayout(),
		container.NewHBox(g.clearHistoryButton),
		container.NewHBox(g.blockGroupButton),
		container.NewHBox(g.leaveGroupButton),
		container.NewHBox(g.deleteGroupButton),
	))

	g.editContainer = container.NewMax(
		container.New(
			layout.NewBorderLayout(closeBar, actionButtons, nil, nil),
			container.NewVScroll(container.NewPadded(editGroupFeatures)),
			closeBar,
			actionButtons,
		),
	)
}

func (ui *ui) refreshCurrentAndPendingUsers(g *group) {
	currentUsersList := container.NewVBox()
	adminMap := map[chat.ID]bool{}
	for _, adminID := range g.admins {
		adminMap[adminID] = true
	}
	adminSorted := []*user{}
	for _, thisUser := range g.users.alphabetized() {
		func(u *user) {
			if _, present := adminMap[u.id]; present {
				adminSorted = append(adminSorted, u)
			}
		}(thisUser)
	}
	for _, thisUser := range g.users.alphabetized() {
		func(u *user) {
			if _, present := adminMap[u.id]; !present {
				adminSorted = append(adminSorted, u)
			}
		}(thisUser)
	}

	for _, thisUser := range adminSorted {
		func(u *user) {
			// TODO: setup listener to update the button text below
			userDetailsButton := newUserButton(
				newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil),
				u.getDisplayName(),
				g.isAdmin(u.id),
				func() {
					d, callback := ui.getEditUserDialog(g, u.id)
					ui.showDialog(d, callback)
				},
			)

			currentUsersList.Objects = append(
				currentUsersList.Objects,
				userDetailsButton,
			)
		}(thisUser)
	}
	g.currentUsersContainer.Content = currentUsersList
	currentUserHeight := float32(0)
	for i, obj := range currentUsersList.Objects {
		if i == 6 {
			break
		}
		currentUserHeight += obj.MinSize().Height
	}
	currentUserHeight += theme.Padding() * float32(len(currentUsersList.Objects)+1) // TODO: only count objects we're displaying without scroll?
	g.currentUsersContainer.SetMinSize(fyne.Size{Height: currentUserHeight})
	g.currentUsersContainer.Refresh()

	pendingUsersList := container.NewVBox()
	for _, thisUser := range g.pendingUsers.alphabetized() {
		func(u *user) {
			// TODO: setup listener to update the button text below
			removePendingUserButton := newUserButton(
				newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize(), ui.bounce.GetFileData, nil),
				u.getDisplayName(),
				false,
				func() {
					g.pendingUsers.remove(u.id)
					ui.refreshUserSelections(g)
				},
			)
			pendingUsersList.Objects = append(
				pendingUsersList.Objects,
				removePendingUserButton,
			)
		}(thisUser)
	}
	g.pendingUsersContainer.Content = pendingUsersList
	pendingUserHeight := float32(0)
	for i, obj := range pendingUsersList.Objects {
		if i == 3 {
			break
		}
		pendingUserHeight += obj.MinSize().Height
	}
	pendingUserHeight += theme.Padding() * float32(len(pendingUsersList.Objects)+1) // TODO: only count objects we're displaying without scroll?
	g.pendingUsersContainer.SetMinSize(fyne.Size{Height: pendingUserHeight})
	g.pendingUsersContainer.Refresh()

	if len(g.invites) == 0 {
		g.currentInvitesContainer.Hide()
		g.invitesLabel.Hide()
		return
	} else {
		g.currentInvitesContainer.Show()
		g.invitesLabel.Show()
	}
	invitedUserList := container.NewVBox()
	for _, inviteID := range g.invites {
		thisUser, ok := ui.users.get(inviteID)
		if !ok {
			log.WithFields(log.Fields{
				"user_id": inviteID,
			}).Warn("group has unknown invited user")
			continue
		}
		func(u *user) {
			revokeDialog := dialog.NewConfirm(
				i18n.GroupInfoRevokeTitle(u.getDisplayName()),
				i18n.GroupInfoRevokeBody(),
				func(confirmed bool) {
					if confirmed {
						ui.bounce.RevokeInvite(g.id, u.id, chat.NilID)
					}
				},
				ui.window,
			)

			manageInviteButton := newUserButton(
				newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil),
				u.getDisplayName(),
				false,
				func() {
					amAdmin := g.isAdmin(ui.state.profile.id)
					if !g.restrictUserManagement || amAdmin {
						ui.showDialog(revokeDialog, nil)
					}
				},
			)
			invitedUserList.Objects = append(
				invitedUserList.Objects,
				manageInviteButton,
			)

		}(thisUser)
	}
	g.currentInvitesContainer.Content = invitedUserList
	currentInvitesHeight := float32(0)
	for i, obj := range invitedUserList.Objects {
		if i == 3 {
			break
		}
		currentInvitesHeight += obj.MinSize().Height
	}
	currentInvitesHeight += theme.Padding() * float32(len(invitedUserList.Objects)+1) // TODO: only count objects we're displaying without scroll?
	g.currentInvitesContainer.SetMinSize(fyne.Size{Height: currentInvitesHeight})
	g.currentInvitesContainer.Refresh()
}

func (ui *ui) refreshAvailableNewUsers(g *group, allAvailableUsers []*user) {
	blockedUsersMap := map[chat.ID]bool{}
	for _, id := range g.blockedUsers {
		blockedUsersMap[id] = true
	}
	invitedUsersMap := map[chat.ID]bool{}
	for _, id := range g.invites {
		invitedUsersMap[id] = true
	}

	allUsersListBox := container.NewVBox()
	for _, thisUser := range allAvailableUsers {
		// Exclude users already in the group
		if _, exists := g.users.get(thisUser.id); exists {
			continue
		}
		// Exclude users that are pending addition to the group
		if _, exists := g.pendingUsers.get(thisUser.id); exists {
			continue
		}
		// Exclude users who are already invited
		if _, exists := invitedUsersMap[thisUser.id]; exists {
			continue
		}

		// Exclude users who have blocked this group
		if _, exists := blockedUsersMap[thisUser.id]; exists {
			continue
		}
		// Exclude users we blocked
		if thisUser.blocked {
			continue
		}

		func(u *user) {
			// TODO: setup listener to update the button text below
			addUserButton := newUserButton(
				newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize(), ui.bounce.GetFileData, nil),
				u.getDisplayName(),
				false,
				func() {
					g.pendingUsers.add(u)
					ui.refreshUserSelections(g)
				},
			)
			allUsersListBox.Objects = append(
				allUsersListBox.Objects,
				addUserButton,
			)
		}(thisUser)
	}
	g.availableNewUsersScroll.Content = allUsersListBox
	availableUserHeight := float32(0)
	for i, obj := range allUsersListBox.Objects {
		if i == 3 {
			break
		}
		availableUserHeight += obj.MinSize().Height
	}
	availableUserHeight += theme.Padding() * float32(len(allUsersListBox.Objects)+1)
	g.availableNewUsersScroll.SetMinSize(fyne.Size{Height: availableUserHeight})
	g.availableNewUsersScroll.Refresh()
}

func (ui *ui) refreshUserSelections(g *group) {
	ui.refreshCurrentAndPendingUsers(g)
	ui.refreshAvailableNewUsers(g, ui.users.search(g.newUserSearchEntry.Text))
}
