package fyneui

import (
	"errors"
	"io"
	"strings"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	log "github.com/sirupsen/logrus"
)

var dontWarnAboutSharingHistory = "dontWarnAboutSharingHistory"

func (ui *ui) showEditGroupContainer(g *group) {
	ui.setGroupMutedUntilButton(g)
	ui.updateEnabledFeatures(g)
	ui.refreshUserSelections(g)
	ui.pushView(view{viewType: viewTypeGroupSettings, context: g.id}, g.editContainer)
}

func (ui *ui) buildEditGroupContainer(g *group) {
	canEdit := func() bool {
		return !g.restrictGroupEdits || g.isAdmin(ui.state.profile.id)
	}

	g.editIcon = newDefaultImage(g.id, g.images, g.initial, heroAvatarSize(), ui.bounce.GetFileData, func() {
		if !canEdit() {
			if len(g.images) > 0 {
				imageID := g.images[len(g.images)-1]
				if ui.bounce.FileDownloaded(imageID) {
					ui.showImageViewer([]*chat.ImageAttachment{{ID: imageID}}, 0)
				}
			}
			return
		}
		dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if reader == nil {
				return
			}
			if err != nil {
				log.WithFields(log.Fields{"error": err.Error()}).Debug("error selecting new group image")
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

			ui.bounce.SetGroupImage(g.id, data, ui.onActionError("", nil))
		}, ui.window).Show()
	})
	g.editIcon.setEditable(canEdit())
	g.editIcon.newBackgroundCallback = func() {
		ui.updateNotificationIcon(g.id, g.editIcon)
	}
	g.editIcon.setBackground()

	g.nameRow = newInlineEditRow(g.name, i18n.GroupInfoName(), chat.MaximumNameLength, false, canEdit(), func(newName string) {
		ui.bounce.RenameGroup(g.id, newName, ui.onActionError("", nil))
	})

	g.memberCountLabel = widget.NewLabelWithStyle(i18n.ConvMemberCount(len(g.users.alphabetized())), fyne.TextAlignCenter, fyne.TextStyle{})

	var createdText string
	var creatorName string
	if g.createdBy != chat.NilID {
		if ui.state.profile != nil && g.createdBy == ui.state.profile.id {
			creatorName = i18n.ConvSysYou()
		} else if creator, ok := ui.users.get(g.createdBy); ok {
			creatorName = creator.getDisplayName()
		}
	}
	createdDate := formatDateOnly(g.createdAt)
	switch {
	case creatorName != "" && createdDate != "":
		createdText = i18n.GroupInfoCreatedByOn(creatorName, createdDate)
	case creatorName != "":
		createdText = i18n.GroupInfoCreatedBy(creatorName)
	case createdDate != "":
		createdText = i18n.GroupInfoCreatedOn(createdDate)
	}

	g.editsRestrictedNotice = newHelpLabel(i18n.GroupInfoEditsRestricted())
	g.editsRestrictedNotice.Alignment = fyne.TextAlignCenter
	if canEdit() {
		g.editsRestrictedNotice.Hide()
	}

	// Disappearing messages (immediate write).
	g.retentionSelection = widget.NewSelect(retentionSelections, func(sel string) {
		if g.syncingControls {
			return
		}
		val, ok := retentionValues[sel]
		if !ok || val == g.retention {
			return
		}
		ui.bounce.SetGroupRetention(g.id, val, ui.onActionError("", nil))
	})
	g.syncingControls = true
	g.retentionSelection.Selected = getRetentionName(g.retention)
	g.syncingControls = false

	// Privacy overrides (immediate write).
	g.readReceiptOverrideSelection = widget.NewSelect(ui.readReceiptOverrideSelectionOptions(), func(sel string) {
		if g.syncingControls {
			return
		}
		id := ui.onActionError("", nil)
		if sel == defaultOn || sel == defaultOff {
			ui.bounce.SetGroupReadReceiptSettings(g.id, false, true, id)
		} else if sel == on {
			ui.bounce.SetGroupReadReceiptSettings(g.id, true, true, id)
		} else if sel == off {
			ui.bounce.SetGroupReadReceiptSettings(g.id, true, false, id)
		}
	})
	g.refreshReadReceiptSettingSelection(ui.readReceiptOverrideSelectionOptions())

	g.typingIndicatorOverrideSelection = widget.NewSelect(ui.typingIndicatorOverrideSelectionOptions(), func(sel string) {
		if g.syncingControls {
			return
		}
		id := ui.onActionError("", nil)
		if sel == defaultOn || sel == defaultOff {
			ui.bounce.SetGroupTypingIndicatorSettings(g.id, false, true, id)
		} else if sel == on {
			ui.bounce.SetGroupTypingIndicatorSettings(g.id, true, true, id)
		} else if sel == off {
			ui.bounce.SetGroupTypingIndicatorSettings(g.id, true, false, id)
		}
	})
	g.refreshTypingIndicatorSettingSelection(ui.typingIndicatorOverrideSelectionOptions())

	// Danger Zone buttons.
	g.clearHistoryButton = widget.NewButton(i18n.ThreadActionClearHistory(), func() {
		ui.confirmClearGroupHistory(g)
	})
	g.clearHistoryButton.Importance = widget.DangerImportance

	g.blockGroupButton = widget.NewButton(i18n.ThreadActionBlockGroup(), func() {
		d := dialog.NewConfirm(
			i18n.ConfirmBlockGroupTitle(),
			i18n.ConfirmBlockGroupBody(),
			func(confirmed bool) {
				if confirmed {
					ui.bounce.BlockGroup(g.id, ui.onActionError("", nil))
				}
			},
			ui.window,
		)
		ui.showDialog(d, nil)
	})
	g.blockGroupButton.Importance = widget.DangerImportance

	g.leaveGroupButton = widget.NewButton(i18n.ThreadActionLeave(), func() {
		ui.confirmLeaveGroup(g)
	})
	g.leaveGroupButton.Importance = widget.DangerImportance

	g.deleteGroupButton = widget.NewButton(i18n.GroupInfoDelete(), func() {
		d := dialog.NewConfirm(
			i18n.GroupInfoDeleteTitle(),
			i18n.GroupInfoDeleteBody(),
			func(confirmed bool) {
				if confirmed {
					ui.bounce.DeleteGroup(g.id, ui.onActionError("", nil))
				}
			},
			ui.window,
		)
		ui.showDialog(d, nil)
	})
	g.deleteGroupButton.Importance = widget.DangerImportance

	// Members & Pending Invites search boxes (> 7 users rule).
	g.membersSearchEntry.SetPlaceHolder(i18n.ThreadsSearchHint())
	g.membersSearchEntry.OnChanged = func(string) { ui.refreshCurrentAndPendingUsers(g) }
	g.membersSearchEntry.Hide()

	g.invitesSearchEntry.SetPlaceHolder(i18n.ThreadsSearchHint())
	g.invitesSearchEntry.OnChanged = func(string) { ui.refreshCurrentAndPendingUsers(g) }
	g.invitesSearchEntry.Hide()

	g.invitesLabel = newSectionHeader(i18n.GroupInfoInvites())
	g.invitesSection = container.NewVBox(
		widget.NewSeparator(),
		g.invitesLabel,
		g.invitesSearchEntry,
		g.invitesHost,
	)

	// Invite People picker dialog (+ / - picker with Selected above Available).
	g.pendingSearchEntry.SetPlaceHolder(i18n.ThreadsSearchHint())
	g.pendingSearchEntry.OnChanged = func(string) { ui.refreshUserSelections(g) }
	g.pendingSearchEntry.Hide()

	g.newUserSearchEntry = widget.NewEntry()
	g.newUserSearchEntry.SetPlaceHolder(i18n.ThreadsSearchHint())
	g.newUserSearchEntry.OnChanged = func(string) { ui.refreshAvailableNewUsers(g) }
	g.newUserSearchEntry.Hide()

	g.pendingSection = container.NewVBox(
		newSectionHeader(i18n.NewGroupMembersToAdd()),
		g.pendingSearchEntry,
		g.pendingHost,
		widget.NewSeparator(),
	)

	newUserSelector := container.New(
		newMinWidthLayout(securityDialogWidth),
		container.NewVBox(
			g.pendingSection,
			newSectionHeader(i18n.NewGroupAllContacts()),
			g.newUserSearchEntry,
			g.availableHost,
		),
	)

	addUsersDialogCleanup := func() {
		g.pendingUsers.empty()
		g.pendingSearchEntry.SetText("")
		g.newUserSearchEntry.SetText("")
		ui.refreshUserSelections(g)
	}
	addUsersDialog := dialog.NewCustomConfirm(
		i18n.GroupInfoInvitePeople(),
		i18n.GroupInfoInvitePeople(),
		i18n.ActionCancel(),
		newUserSelector,
		func(apply bool) {
			if apply {
				for _, thisUser := range g.pendingUsers.alphabetized() {
					ui.bounce.InviteUserToGroup(g.id, thisUser.id, ui.onActionError("", nil))
				}
			}
		},
		ui.window,
	)

	g.addUsersButton = widget.NewButtonWithIcon(i18n.GroupInfoInvitePeople(), theme.ContentAddIcon(), func() {
		openInvitePicker := func() {
			g.pendingUsers.empty()
			g.pendingSearchEntry.SetText("")
			g.newUserSearchEntry.SetText("")
			ui.refreshUserSelections(g)
			ui.showDialog(addUsersDialog, addUsersDialogCleanup)
		}
		if ui.app.Preferences().Bool(dontWarnAboutSharingHistory) {
			openInvitePicker()
			return
		}
		warningText := newHelpLabel(i18n.GroupInfoHistoryWarningBody())
		dontShowCheck := widget.NewCheck(i18n.ActionDontShowAgain(), nil)
		warnDialog := dialog.NewCustomConfirm(
			i18n.GroupInfoHistoryWarningTitle(),
			i18n.ActionContinue(),
			i18n.ActionCancel(),
			container.New(newMinWidthLayout(securityDialogWidth), container.NewVBox(warningText, dontShowCheck)),
			func(confirmed bool) {
				if !confirmed {
					return
				}
				if dontShowCheck.Checked {
					ui.app.Preferences().SetBool(dontWarnAboutSharingHistory, true)
				}
				openInvitePicker()
			},
			ui.window,
		)
		ui.showDialog(warnDialog, nil)
	})
	g.addUsersButton.Importance = widget.HighImportance

	closeBar := newScreenHeader(i18n.GroupInfoTitle(), func() {
		ui.navigateBack()
	})

	membersHeaderRow := container.NewBorder(nil, nil, newSectionHeader(i18n.GroupInfoMembers()), g.addUsersButton)

	editGroupFeatures := container.NewVBox(
		container.NewCenter(g.editIcon),
		g.nameRow.object(),
		g.memberCountLabel,
	)
	if createdText != "" {
		createdLabel := widget.NewLabel(createdText)
		createdLabel.Alignment = fyne.TextAlignCenter
		editGroupFeatures.Add(createdLabel)
	}
	editGroupFeatures.Add(g.editsRestrictedNotice)

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(newSectionHeader(i18n.GroupInfoNotifications()))
	editGroupFeatures.Add(container.NewHBox(g.muteButton))
	editGroupFeatures.Add(g.muteSubtitle)

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(newSectionHeader(i18n.SettingsDisappearing()))
	editGroupFeatures.Add(container.NewBorder(nil, nil, widget.NewLabel(i18n.ContactRetentionLabel()), g.retentionSelection))

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(newSectionHeader(i18n.GroupInfoPrivacy()))
	editGroupFeatures.Add(newHelpLabel(i18n.GroupInfoPrivacyHelp()))
	editGroupFeatures.Add(container.NewBorder(nil, nil, widget.NewLabel(i18n.SettingsReadReceipts()), g.readReceiptOverrideSelection))
	editGroupFeatures.Add(container.NewBorder(nil, nil, widget.NewLabel(i18n.SettingsTypingIndicators()), g.typingIndicatorOverrideSelection))

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(membersHeaderRow)
	editGroupFeatures.Add(g.membersSearchEntry)
	editGroupFeatures.Add(g.membersHost)
	editGroupFeatures.Add(g.invitesSection)

	editGroupFeatures.Add(widget.NewSeparator())
	editGroupFeatures.Add(newSectionHeader(i18n.GroupInfoPermissions()))
	editGroupFeatures.Add(newHelpLabel(i18n.GroupInfoPermissionsHelp()))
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
	editGroupFeatures.Add(container.NewVBox(
		g.clearHistoryButton,
		g.blockGroupButton,
		g.leaveGroupButton,
		g.deleteGroupButton,
	))

	g.editContainer = container.NewMax(
		container.New(
			layout.NewBorderLayout(closeBar, nil, nil, nil),
			closeBar,
			newCenteredColumnScroll(editGroupFeatures),
		),
	)
}

func (ui *ui) refreshCurrentAndPendingUsers(g *group) {
	amAdmin := g.isAdmin(ui.state.profile.id)
	canManageUsers := !g.restrictUserManagement || amAdmin

	adminMap := map[chat.ID]bool{}
	for _, adminID := range g.admins {
		adminMap[adminID] = true
	}

	// Collect members: admins first, then non-admins alphabetically.
	allMembers := g.users.alphabetized()
	adminSorted := make([]*user, 0, len(allMembers))
	for _, u := range allMembers {
		if adminMap[u.id] {
			adminSorted = append(adminSorted, u)
		}
	}
	for _, u := range allMembers {
		if !adminMap[u.id] {
			adminSorted = append(adminSorted, u)
		}
	}

	if len(adminSorted) > userBoxScrollThreshold {
		g.membersSearchEntry.Show()
	} else {
		g.membersSearchEntry.Hide()
	}
	mq := strings.ToLower(strings.TrimSpace(g.membersSearchEntry.Text))

	currentUsersList := container.NewVBox()
	for _, thisUser := range adminSorted {
		u := thisUser
		isSelf := ui.state.profile != nil && u.id == ui.state.profile.id
		if isSelf && ui.state.profile != nil {
			u = ui.state.profile
		}
		if mq != "" && !strings.Contains(strings.ToLower(u.getDisplayName()), mq) && !strings.Contains(strings.ToLower(u.name), mq) {
			continue
		}

		isAdmin := adminMap[u.id]
		icon := newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
		if !isSelf {
			icon.setOnline(u.online && !u.blocked)
		}

		var onTap func()
		if !isSelf {
			onTap = func() {
				ui.showContactProfile(u)
			}
		}
		rowBtn := newUserButton(icon, u.getDisplayName(), isAdmin, onTap)
		switch {
		case isSelf && isAdmin:
			rowBtn.setBadge(i18n.ConvSysYou() + " · " + i18n.GroupInfoAdmin())
		case isSelf:
			rowBtn.setBadge(i18n.ConvSysYou())
		case isAdmin:
			rowBtn.setBadge(i18n.GroupInfoAdmin())
		}

		// Build inline per-member ⋮ actions only when at least one action applies.
		var menuItems []*fyne.MenuItem
		if !isAdmin && (amAdmin || len(g.admins) == 0) {
			menuItems = append(menuItems, fyne.NewMenuItem(i18n.GroupInfoPromote(), func() {
				ui.bounce.PromoteGroupAdmin(g.id, u.id, ui.onActionError("", nil))
			}))
		}
		if isAdmin && amAdmin {
			menuItems = append(menuItems, fyne.NewMenuItem(i18n.GroupInfoDemote(), func() {
				ui.bounce.DemoteGroupAdmin(g.id, u.id, ui.onActionError("", nil))
			}))
		}
		if canManageUsers && !isSelf {
			menuItems = append(menuItems, fyne.NewMenuItem(i18n.GroupInfoRemoveMember(), func() {
				d := dialog.NewConfirm(
					i18n.GroupInfoRemoveMemberTitle(u.getDisplayName()),
					i18n.GroupInfoRemoveMemberBody(),
					func(confirmed bool) {
						if confirmed {
							ui.bounce.RemoveUserFromGroup(g.id, u.id, ui.onActionError("", nil))
						}
					},
					ui.window,
				)
				ui.showDialog(d, nil)
			}))
		}

		if len(menuItems) > 0 {
			var moreBtn *widget.Button
			moreBtn = widget.NewButtonWithIcon("", theme.MoreVerticalIcon(), func() {
				pop := widget.NewPopUpMenu(fyne.NewMenu("", menuItems...), ui.window.Canvas())
				pos := ui.app.Driver().AbsolutePositionForObject(moreBtn)
				pop.ShowAtPosition(fyne.NewPos(pos.X, pos.Y+moreBtn.Size().Height))
			})
			moreBtn.Importance = widget.LowImportance
			currentUsersList.Add(container.NewBorder(nil, nil, nil, moreBtn, rowBtn))
		} else {
			currentUsersList.Add(rowBtn)
		}
	}
	if len(adminSorted) > userBoxScrollThreshold {
		g.membersHost.Objects = []fyne.CanvasObject{newFixedHeightBox(userBoxScrollMaxHeight, container.NewVScroll(currentUsersList))}
	} else {
		g.membersHost.Objects = []fyne.CanvasObject{currentUsersList}
	}
	g.membersHost.Refresh()

	// Refresh Selected users in Invite People picker (with `-` button).
	allPending := g.pendingUsers.alphabetized()
	if len(allPending) == 0 {
		g.pendingSection.Hide()
	} else {
		g.pendingSection.Show()
		if len(allPending) > userBoxScrollThreshold {
			g.pendingSearchEntry.Show()
		} else {
			g.pendingSearchEntry.Hide()
		}
		pendingRows := container.NewVBox()
		for _, thisUser := range g.pendingUsers.search(g.pendingSearchEntry.Text) {
			u := thisUser
			icon := newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
			rowBtn := newUserButton(icon, u.getDisplayName(), false, nil)
			removeBtn := widget.NewButtonWithIcon("", theme.ContentRemoveIcon(), func() {
				g.pendingUsers.remove(u.id)
				ui.refreshUserSelections(g)
			})
			removeBtn.Importance = widget.LowImportance
			pendingRows.Add(container.NewBorder(nil, nil, nil, removeBtn, rowBtn))
		}
		if len(allPending) > userBoxScrollThreshold {
			g.pendingHost.Objects = []fyne.CanvasObject{newFixedHeightBox(userBoxScrollMaxHeight, container.NewVScroll(pendingRows))}
		} else {
			g.pendingHost.Objects = []fyne.CanvasObject{pendingRows}
		}
		g.pendingHost.Refresh()
	}

	// Pending Invites section on Group Info (explicit Revoke button when canManageUsers).
	if len(g.invites) == 0 {
		g.invitesSection.Hide()
		return
	}
	g.invitesSection.Show()
	if len(g.invites) > userBoxScrollThreshold {
		g.invitesSearchEntry.Show()
	} else {
		g.invitesSearchEntry.Hide()
	}
	iq := strings.ToLower(strings.TrimSpace(g.invitesSearchEntry.Text))

	invitedUserList := container.NewVBox()
	for _, inviteID := range g.invites {
		thisUser, ok := ui.users.get(inviteID)
		if !ok {
			log.WithFields(log.Fields{"user_id": inviteID}).Warn("group has unknown invited user")
			continue
		}
		u := thisUser
		if iq != "" && !strings.Contains(strings.ToLower(u.getDisplayName()), iq) && !strings.Contains(strings.ToLower(u.name), iq) {
			continue
		}
		icon := newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
		rowBtn := newUserButton(icon, u.getDisplayName(), false, func() {
			ui.showContactProfile(u)
		})
		if canManageUsers {
			revokeBtn := widget.NewButton(i18n.GroupInfoActionRevoke(), func() {
				revokeDialog := dialog.NewConfirm(
					i18n.GroupInfoRevokeTitle(u.getDisplayName()),
					i18n.GroupInfoRevokeBody(),
					func(confirmed bool) {
						if confirmed {
							ui.bounce.RevokeInvite(g.id, u.id, ui.onActionError("", nil))
						}
					},
					ui.window,
				)
				ui.showDialog(revokeDialog, nil)
			})
			revokeBtn.Importance = widget.DangerImportance
			invitedUserList.Add(container.NewBorder(nil, nil, nil, revokeBtn, rowBtn))
		} else {
			invitedUserList.Add(rowBtn)
		}
	}
	if len(g.invites) > userBoxScrollThreshold {
		g.invitesHost.Objects = []fyne.CanvasObject{newFixedHeightBox(userBoxScrollMaxHeight, container.NewVScroll(invitedUserList))}
	} else {
		g.invitesHost.Objects = []fyne.CanvasObject{invitedUserList}
	}
	g.invitesHost.Refresh()
}

func (ui *ui) refreshAvailableNewUsers(g *group) {
	blockedUsersMap := map[chat.ID]bool{}
	for _, id := range g.blockedUsers {
		blockedUsersMap[id] = true
	}
	invitedUsersMap := map[chat.ID]bool{}
	for _, id := range g.invites {
		invitedUsersMap[id] = true
	}

	eligible := func(u *user) bool {
		if ui.state.profile != nil && u.id == ui.state.profile.id {
			return false
		}
		if g.users.contains(u.id) || g.pendingUsers.contains(u.id) || invitedUsersMap[u.id] || blockedUsersMap[u.id] || u.blocked {
			return false
		}
		return true
	}

	totalAvailable := 0
	for _, u := range ui.users.alphabetized() {
		if eligible(u) {
			totalAvailable++
		}
	}
	if totalAvailable > userBoxScrollThreshold {
		g.newUserSearchEntry.Show()
	} else {
		g.newUserSearchEntry.Hide()
	}

	allUsersListBox := container.NewVBox()
	for _, thisUser := range ui.users.search(g.newUserSearchEntry.Text) {
		u := thisUser
		if !eligible(u) {
			continue
		}
		icon := newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
		rowBtn := newUserButton(icon, u.getDisplayName(), false, nil)
		addBtn := widget.NewButtonWithIcon("", theme.ContentAddIcon(), func() {
			g.pendingUsers.add(u)
			ui.refreshUserSelections(g)
		})
		addBtn.Importance = widget.LowImportance
		allUsersListBox.Add(container.NewBorder(nil, nil, nil, addBtn, rowBtn))
	}
	if len(allUsersListBox.Objects) == 0 {
		allUsersListBox.Add(newHelpLabel(i18n.GroupInfoInviteEmpty()))
	}
	if totalAvailable > userBoxScrollThreshold {
		g.availableHost.Objects = []fyne.CanvasObject{newFixedHeightBox(userBoxScrollMaxHeight, container.NewVScroll(allUsersListBox))}
	} else {
		g.availableHost.Objects = []fyne.CanvasObject{allUsersListBox}
	}
	g.availableHost.Refresh()
}

func (ui *ui) refreshUserSelections(g *group) {
	ui.refreshCurrentAndPendingUsers(g)
	ui.refreshAvailableNewUsers(g)
}
