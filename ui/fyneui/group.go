package fyneui

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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

type group struct {
	id                               chat.ID
	name                             string
	initial                          string
	images                           []chat.ID
	users                            *userStore
	admins                           []chat.ID
	invites                          []chat.ID
	blockedUsers                     []chat.ID
	retention                        int64
	restrictUserManagement           bool
	restrictGroupEdits               bool
	restrictPosting                  bool
	overrideReadReceiptSetting       bool
	readReceiptsEnabled              bool
	overrideTypingIndicatorSetting   bool
	typingIndicatorsEnabled          bool
	syncingControls                  bool
	pendingUsers                     *userStore
	notificationsMutedUntil          int64
	createdAt                        int64
	createdBy                        chat.ID
	editIcon                         *defaultImage
	headerUserbutton                 *userButton
	invitesLabel                     *widget.Label
	headerIcon                       *defaultImage
	editContainer                    *fyne.Container
	nameRow                          *inlineEditRow
	memberCountLabel                 *widget.Label
	editsRestrictedNotice            *widget.Label
	retentionSelection               *widget.Select
	muteButton                       *widget.Button
	muteSubtitle                     *widget.Label
	clearHistoryButton               *widget.Button
	leaveGroupButton                 *widget.Button
	deleteGroupButton                *widget.Button
	blockGroupButton                 *widget.Button
	addUsersButton                   *widget.Button
	view                             *fyne.Container
	header                           *fyne.Container
	buttonData                       *threadButtonData
	restrictUserManagementCheck      *widget.Check
	restrictGroupEditsCheck          *widget.Check
	restrictPostingCheck             *widget.Check
	readReceiptOverrideSelection     *widget.Select
	typingIndicatorOverrideSelection *widget.Select
	scroll                           *chatHistory
	membersSearchEntry               *widget.Entry
	membersHost                      *fyne.Container
	invitesSearchEntry               *widget.Entry
	invitesHost                      *fyne.Container
	invitesSection                   *fyne.Container
	newUserSearchEntry               *widget.Entry
	availableHost                    *fyne.Container
	pendingSearchEntry               *widget.Entry
	pendingHost                      *fyne.Container
	pendingSection                   *fyne.Container
	adminChecks                      map[chat.ID]*widget.Check
	adminChecksMutex                 sync.Mutex
	removeUserButtons                map[chat.ID]*widget.Button
	removeUserButtonsMutex           sync.Mutex
	editUserDialogs                  map[chat.ID]dialogWithCallback
	editUserDialogsMutex             sync.Mutex
	typingIndicator                  *typingIndicator
	pendingMessageAttachments        *pendingMessageAttachments
	entry                            *threadEntry
	composerRow                      *fyne.Container
	composerBanner                   *widget.Label
	charCountLabel                   *widget.Label
	draftTimer                       *time.Timer
	lastMessage                      int64
	lastOpened                       int64
	opened                           bool
	pendingGroupCreated              *threadItem
}

func (g *group) getID() chat.ID {
	return g.id
}

func (g *group) getName() string {
	return g.name
}

func (g *group) getView() *fyne.Container {
	return g.view
}
func (g *group) getEntry() *threadEntry {
	return g.entry
}

func (g *group) chatHistoryScroll() *chatHistory {
	return g.scroll
}

func (g *group) getButtonData() *threadButtonData {
	return g.buttonData
}

func (g *group) getTypingIndicator() *typingIndicator {
	return g.typingIndicator
}

func (g *group) getLastMessageTime() int64 {
	return g.lastMessage
}

func (g *group) setLastMessageTime(time int64) {
	g.lastMessage = time
}

func (g *group) getEditIcon() *defaultImage {
	return g.editIcon
}

func (g *group) getHeaderIcon() *defaultImage {
	return g.headerIcon
}

func (g *group) isAdmin(userID chat.ID) bool {
	for _, id := range g.admins {
		if id == userID {
			return true
		}
	}
	return false
}

func (g *group) setOpened() {
	g.opened = true
}

func (g *group) hasBeenOpened() bool {
	return g.opened
}

func (g *group) getLastOpenTime() int64 {
	return g.lastOpened
}

func (g *group) hasDraft() bool {
	return len(g.buttonData.draft) > 0
}

func (g *group) getAdminCheck(userID chat.ID) *widget.Check {
	g.adminChecksMutex.Lock()
	defer g.adminChecksMutex.Unlock()

	check, ok := g.adminChecks[userID]
	if ok {
		return check
	}

	check = widget.NewCheck(i18n.GroupInfoAdmin(), func(set bool) {})
	check.SetChecked(g.isAdmin(userID))
	g.adminChecks[userID] = check
	return check
}

func (g *group) setInitial() {
	trimmed := strings.TrimSpace(g.name)
	if trimmed == "" {
		g.initial = "?"
		return
	}
	r, n := utf8.DecodeRuneInString(trimmed)
	if r == utf8.RuneError {
		log.WithFields(log.Fields{
			"rune_error": r,
			"size":       n,
		}).Warn("error setting group initial")
		g.initial = "?"
		return
	}
	g.initial = strings.ToUpper(string(r))
}

func (g *group) refreshReadReceiptSettingSelection(options []string) {
	if g.readReceiptOverrideSelection == nil {
		return
	}
	g.syncingControls = true
	g.readReceiptOverrideSelection.Options = options
	if !g.overrideReadReceiptSetting {
		g.readReceiptOverrideSelection.Selected = options[0]
	} else {
		if g.readReceiptsEnabled {
			g.readReceiptOverrideSelection.Selected = options[1]
		} else {
			g.readReceiptOverrideSelection.Selected = options[2]
		}
	}
	g.readReceiptOverrideSelection.Refresh()
	g.syncingControls = false
}

func (g *group) refreshTypingIndicatorSettingSelection(options []string) {
	if g.typingIndicatorOverrideSelection == nil {
		return
	}
	g.syncingControls = true
	g.typingIndicatorOverrideSelection.Options = options
	if !g.overrideTypingIndicatorSetting {
		g.typingIndicatorOverrideSelection.Selected = options[0]
	} else {
		if g.typingIndicatorsEnabled {
			g.typingIndicatorOverrideSelection.Selected = options[1]
		} else {
			g.typingIndicatorOverrideSelection.Selected = options[2]
		}
	}
	g.typingIndicatorOverrideSelection.Refresh()
	g.syncingControls = false
}

func (ui *ui) getRemoveUserButton(g *group, userID chat.ID) *widget.Button {
	g.removeUserButtonsMutex.Lock()
	defer g.removeUserButtonsMutex.Unlock()

	button, ok := g.removeUserButtons[userID]
	if ok {
		return button
	}

	targetName := i18n.ConvSysSomeone()
	if u, ok := g.users.get(userID); ok {
		targetName = u.getDisplayName()
	}
	buttonText := i18n.GroupInfoRemoveMember()
	dialogHeader := i18n.GroupInfoRemoveMemberTitle(targetName)
	dialogPrompt := i18n.GroupInfoRemoveMemberBody()
	if userID == ui.state.profile.id {
		buttonText = i18n.ThreadActionLeave()
		dialogHeader = i18n.ConfirmLeaveTitle()
		dialogPrompt = i18n.ConfirmLeaveBody()
	}

	closeEdit := false
	returnToThread := false
	confirmDialogCleanup := func() {
		if closeEdit {
			d, _ := ui.getEditUserDialog(g, userID)
			d.Hide()
		}
		if returnToThread {
			if fyne.CurrentDevice().IsMobile() {
				ui.mobileBack()
			} else {
				ui.showMainContainer()
			}
		}
	}

	confirmRemoveUser := dialog.NewConfirm(
		dialogHeader,
		dialogPrompt,
		func(confirmed bool) {
			closeEdit = confirmed
			if confirmed {
				returnToThread = ui.state.profile.id == userID
				ui.bounce.RemoveUserFromGroup(g.id, userID, ui.onActionError("", nil))
			}
		},
		ui.window,
	)

	button = widget.NewButton(buttonText, func() { ui.showDialog(confirmRemoveUser, confirmDialogCleanup) })
	g.removeUserButtons[userID] = button
	return button
}

func (ui *ui) getEditUserDialog(g *group, userID chat.ID) (dialog.Dialog, func()) {
	g.editUserDialogsMutex.Lock()
	g.editUserDialogsMutex.Unlock()

	d, ok := g.editUserDialogs[userID]
	if ok {
		return d.dialog, d.callback
	}

	u, ok := g.users.get(userID)
	if !ok {
		log.WithFields(log.Fields{
			"group_id": g.id,
			"user_id":  userID,
		}).Fatal("cannot create edit user dialog for user not in group")
	}

	var userDetailsDialog dialog.Dialog

	editUserContainer := container.NewVBox(
		container.NewCenter(newDefaultImage(u.id, u.images, u.initials, 64, ui.bounce.GetFileData, nil)), // TODO: get size from theme
		widget.NewButton(i18n.ContactMessage(), func() {
			dm, ok := ui.threads.getDM(u.id)
			if !ok {
				dm = ui.openDM(u)
				if dm == nil {
					return
				}
			}

			if fyne.CurrentDevice().IsMobile() {
				userDetailsDialog.Hide() // Close the edit user dialog
				ui.mobileBack()          // Exit the edit group page
				ui.mobileBack()          // Exit the group
				ui.state.viewStack = append(ui.state.viewStack, view{viewType: viewTypeThread, context: dm.user.id})
				ui.state.currentView = viewTypeThread
			} else {
				if userDetailsDialog == nil {
					log.Fatal("userDetailsDialog used before assignment, this should be impossible")
				}
				userDetailsDialog.Hide()
				ui.showMainContainer()
			}
			ui.displayThread(dm)
			ui.bounce.UserConnectionDesired(u.id)
		}),
		ui.getRemoveUserButton(g, u.id),
		g.getAdminCheck(u.id),
	)

	userDetailsDialog = dialog.NewCustomConfirm(u.getDisplayName(), i18n.ActionSave(), i18n.ActionCancel(), editUserContainer, func(apply bool) {
		if apply {
			if g.getAdminCheck(u.id).Checked && !g.isAdmin(u.id) {
				ui.bounce.PromoteGroupAdmin(g.id, u.id, ui.onActionError("", nil))
			} else if !g.getAdminCheck(u.id).Checked && g.isAdmin(u.id) {
				ui.bounce.DemoteGroupAdmin(g.id, u.id, ui.onActionError("", nil))
			}
		}
		g.getAdminCheck(u.id).SetChecked(g.isAdmin(u.id))
	}, ui.window)

	g.editUserDialogs[userID] = dialogWithCallback{dialog: userDetailsDialog, callback: nil}

	return userDetailsDialog, nil
}

func (ui *ui) OpenNewGroupChat(bounceGroup chat.Group) { // TODO: rename "create and open"?
	fyne.DoAndWait(func() {
		ui.buildNewGroupChat(bounceGroup)

		g, exists := ui.threads.getGroup(bounceGroup.ID)
		if exists {
			ui.displayThread(g)
		} else {
			log.Error("cannot open newly created group because the UI isn't aware of it")
		}
	})
}

func (ui *ui) buildNewGroupChat(bounceGroup chat.Group) {
	if _, exists := ui.threads.getGroup(bounceGroup.ID); exists {
		return
	}

	invitedIDs := []chat.ID{}
	for _, u := range bounceGroup.Invites {
		if !ui.users.contains(u.ID) {
			ui.users.add(makeUser(u))
		}
		invitedIDs = append(invitedIDs, u.ID)
	}

	lastActivity := max(bounceGroup.AcceptedAt, max(bounceGroup.InvitedAt, bounceGroup.CreatedAt))
	if lastActivity == 0 {
		lastActivity = bounceGroup.LastActivity
	}

	g := &group{
		id:                             bounceGroup.ID,
		name:                           bounceGroup.Name,
		images:                         bounceGroup.Images,
		users:                          newUserStore(),
		admins:                         bounceGroup.Admins,
		invites:                        invitedIDs,
		blockedUsers:                   bounceGroup.BlockedUsers,
		retention:                      bounceGroup.Retention,
		overrideReadReceiptSetting:     bounceGroup.OverrideReadReceiptSetting,
		readReceiptsEnabled:            bounceGroup.ReadReceiptsEnabled,
		overrideTypingIndicatorSetting: bounceGroup.OverrideTypingIndicatorSetting,
		typingIndicatorsEnabled:        bounceGroup.TypingIndicatorsEnabled,
		createdAt:                      bounceGroup.CreatedAt,
		createdBy:                      bounceGroup.CreatedBy,
		restrictUserManagement:         bounceGroup.RestrictUserManagement,
		restrictGroupEdits:             bounceGroup.RestrictGroupEdits,
		restrictPosting:                bounceGroup.RestrictPosting,
		notificationsMutedUntil:        bounceGroup.MutedUntil,
		pendingUsers:                   newUserStore(),
		membersSearchEntry:             widget.NewEntry(),
		membersHost:                    container.NewVBox(),
		invitesSearchEntry:             widget.NewEntry(),
		invitesHost:                    container.NewVBox(),
		pendingSearchEntry:             widget.NewEntry(),
		pendingHost:                    container.NewVBox(),
		availableHost:                  container.NewVBox(),
		adminChecks:                    make(map[chat.ID]*widget.Check),
		removeUserButtons:              make(map[chat.ID]*widget.Button),
		editUserDialogs:                make(map[chat.ID]dialogWithCallback),
		lastMessage:                    lastActivity,
		lastOpened:                     bounceGroup.LastOpened,
	}
	g.setInitial()

	for _, bu := range bounceGroup.Users {
		u, exists := ui.users.get(bu.ID)
		if !exists {
			u := makeUser(bu)
			ui.users.add(u)
			g.users.add(u)
		} else {
			g.users.add(u)
		}
		ui.getRemoveUserButton(g, bu.ID)
		g.getAdminCheck(bu.ID)
	}

	g.muteButton = widget.NewButton(i18n.ThreadActionMute(), func() {})
	g.muteSubtitle = newHelpLabel(i18n.MuteUnmutedSubtitle())

	g.restrictUserManagementCheck = widget.NewCheck(i18n.NewGroupRestrictUserManagement(), func(checked bool) {
		if g.syncingControls || checked == g.restrictUserManagement {
			return
		}
		if checked {
			ui.bounce.RestrictUserManagement(g.id, ui.onActionError("", nil))
		} else {
			ui.bounce.UnrestrictUserManagement(g.id, ui.onActionError("", nil))
		}
	})
	g.restrictGroupEditsCheck = widget.NewCheck(i18n.NewGroupRestrictGroupEdits(), func(checked bool) {
		if g.syncingControls || checked == g.restrictGroupEdits {
			return
		}
		if checked {
			ui.bounce.RestrictGroupEdits(g.id, ui.onActionError("", nil))
		} else {
			ui.bounce.UnrestrictGroupEdits(g.id, ui.onActionError("", nil))
		}
	})
	g.restrictPostingCheck = widget.NewCheck(i18n.NewGroupRestrictPosting(), func(checked bool) {
		if g.syncingControls || checked == g.restrictPosting {
			return
		}
		if checked {
			ui.bounce.RestrictPosting(g.id, ui.onActionError("", nil))
		} else {
			ui.bounce.UnrestrictPosting(g.id, ui.onActionError("", nil))
		}
	})
	g.syncingControls = true
	g.restrictUserManagementCheck.SetChecked(g.restrictUserManagement)
	g.restrictGroupEditsCheck.SetChecked(g.restrictGroupEdits)
	g.restrictPostingCheck.SetChecked(g.restrictPosting)
	g.syncingControls = false

	ui.buildEditGroupContainer(g)
	var editButton *widget.Button
	editButton = widget.NewButtonWithIcon("", theme.MoreVerticalIcon(), func() {
		ui.showGroupHeaderMenu(g, editButton)
	})
	editButton.Importance = widget.LowImportance

	g.headerIcon = newDefaultImage(g.id, bounceGroup.Images, g.initial, 32, ui.bounce.GetFileData, nil) // TODO: get size from theme

	g.headerUserbutton = newUserButton(g.headerIcon, bounceGroup.Name, false, func() {
		ui.refreshUserSelections(g)
		ui.showEditGroupContainer(g)
	})
	g.headerUserbutton.noHover = true

	var gLabel *fyne.Container
	if fyne.CurrentDevice().IsMobile() {
		backButton := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
			ui.mobileBack()
		})
		backButton.Importance = widget.LowImportance
		leftItems := container.NewHBox(
			backButton,
		)
		gLabel = container.New(
			layout.NewBorderLayout(nil, nil, leftItems, nil),
			leftItems,
			g.headerUserbutton,
		)
	} else {
		gLabel = container.NewStack(g.headerUserbutton)
	}

	g.headerUserbutton.name.Segments[0].(*widget.TextSegment).Style.TextStyle = fyne.TextStyle{Bold: true}
	g.header = container.NewVBox(
		container.New(
			layout.NewBorderLayout(nil, nil, nil, editButton),
			editButton,
			gLabel,
		),
		widget.NewSeparator(),
	)

	g.charCountLabel = widget.NewLabelWithStyle("", fyne.TextAlignTrailing, fyne.TextStyle{})
	g.charCountLabel.Hide()

	entry := newThreadEntry(5, func() bool { return len(g.pendingMessageAttachments.files) > 0 })
	g.entry = entry
	entry.OnChanged = func(str string) {
		ui.bounce.TypingInGroup(g.id)
		count := utf8.RuneCountInString(str)
		if count > chat.MaximumMessageCharacters {
			str = limitRunes(str, chat.MaximumMessageCharacters)
			entry.Text = str
			count = chat.MaximumMessageCharacters
		}
		entry.Refresh()
		if count >= chat.MaximumMessageCharacters-1000 {
			g.charCountLabel.SetText(i18n.ConvCharacterCount(count, chat.MaximumMessageCharacters))
			g.charCountLabel.Show()
		} else {
			g.charCountLabel.Hide()
		}
		g.buttonData.setDraft(str)
		ui.containers.threads.Refresh()
		if g.draftTimer != nil {
			g.draftTimer.Stop()
		}
		draftCopy := str
		g.draftTimer = time.AfterFunc(400*time.Millisecond, func() {
			ui.bounce.UpdateDraft(g.id, draftCopy)
		})
	}
	entry.customFocusLost = func() { ui.containers.threads.Refresh() }
	sendMessage := func() {
		if g.restrictPosting && !g.isAdmin(ui.state.profile.id) {
			return
		}
		if g.draftTimer != nil {
			g.draftTimer.Stop()
			g.draftTimer = nil
		}
		text := entry.Text
		outgoing, images, files := outgoingAttachments(g.pendingMessageAttachments.extract())

		entry.Text = ""
		entry.Refresh()
		g.charCountLabel.Hide()
		ui.bounce.UpdateDraft(g.id, "")
		g.buttonData.setDraft("")

		// Shown only if the engine takes a while, see pending_send.go
		pending := ui.beginPendingSend(g, func(handle chat.ID) (*threadItem, error) {
			return ui.newGroupMessage(chat.GroupMessage{
				ID:               handle,
				Author:           ui.state.profile.id,
				Thread:           g.id,
				WrittenAt:        time.Now().Unix(),
				Text:             text,
				Seen:             true,
				ImageAttachments: images,
				FileAttachments:  files,
			})
		})
		ui.onActionID(pending.handle, func(res chat.ActionResult) {
			if !res.OK {
				log.WithFields(log.Fields{
					"error": res.Error,
				}).Error("message was not sent")
				ui.failPendingSend(pending)
			}
		})
		ui.bounce.SendGroupMessage(g.id, text, outgoing, pending.handle)
	}
	entry.customOnSubmitted = sendMessage

	openThread := func() {
		ui.displayThread(g)
		ui.bounce.GroupConnectionDesired(g.id)
		g.lastOpened = time.Now().Unix()
		ui.bounce.SetGroupLastOpened(g.id, time.Now().Unix())
	}
	g.buttonData = &threadButtonData{
		id:               g.id,
		images:           g.images,
		name:             g.name,
		initials:         g.initial,
		muted:            ui.isThreadMuted(g.notificationsMutedUntil),
		clicked:          openThread,
		secondaryClicked: func(pos fyne.Position) { ui.showGroupContextMenu(g, pos) },
	}
	g.scroll = ui.newChatHistory(g)

	g.typingIndicator = newTypingIndicator(typingIndicatorModeIcons, ui.bounce.GetFileData)
	g.typingIndicator.Hide()

	addFiles := newKeyboardPreservableButton("", theme.ContentAddIcon(), func() {
		dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if reader == nil {
				return
			}

			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Debug("error selecting file for message attachment")
				return
			}

			err = g.pendingMessageAttachments.add(reader, func() { ui.window.Canvas().Focus(entry) })
			if err != nil {
				ui.showDialog(dialog.NewError(err, ui.window), nil)
			}
			ui.window.Canvas().Focus(g.entry)
		}, ui.window).Show() // We do not use showDialog here because on mobile this uses a native intent
		ui.window.Canvas().Focus(entry)
	})
	addFiles.Importance = widget.LowImportance
	g.pendingMessageAttachments = newPendingMessageAttachments()

	var messageButtons *fyne.Container
	if fyne.CurrentDevice().IsMobile() {
		sendMessageButton := newKeyboardPreservableButton("", theme.MailSendIcon(), func() {
			ui.window.Canvas().Focus(entry)
			sendMessage()
		})
		sendMessageButton.Importance = widget.HighImportance
		buttonCollection := container.NewHBox(addFiles, sendMessageButton)
		messageButtons = container.New(
			layout.NewBorderLayout(nil, buttonCollection, nil, nil),
			buttonCollection,
		)
	} else {
		messageButtons = container.New(
			layout.NewBorderLayout(nil, addFiles, nil, nil),
			addFiles,
		)
	}

	g.composerRow = container.New(
		layout.NewBorderLayout(nil, nil, nil, messageButtons),
		messageButtons,
		g.entry,
	)
	g.composerBanner = widget.NewLabelWithStyle(i18n.ConvComposerRestricted(), fyne.TextAlignCenter, fyne.TextStyle{Italic: true})
	g.composerBanner.Wrapping = fyne.TextWrapWord
	g.composerBanner.Hide()

	footer := container.NewVBox(
		g.typingIndicator,
		g.pendingMessageAttachments,
		g.charCountLabel,
		container.NewStack(g.composerRow, container.NewPadded(g.composerBanner)),
	)
	g.view = container.New(
		layout.NewBorderLayout(g.header, footer, nil, nil),
		g.header,
		footer,
		container.New(&autoscrollLayout{}, g.scroll),
	)
	ui.threads.add(g.id, g)
	ui.containers.threads.Refresh()
	ui.refreshThreadListEmptyState()
	ui.updateEnabledFeatures(g)

	ti, err := ui.newGroupCreated(g.id, g.id, bounceGroup.CreatedBy, bounceGroup.CreatedAt)
	if err != nil {
		log.WithFields(log.Fields{
			"error":      err.Error(),
			"group":      g.id,
			"created_by": bounceGroup.CreatedBy,
		}).Warn("error creating thread item for group creation")
	} else {
		ui.appendThreadItem(g, ti)
		ti.setButtonData(g.buttonData)
	}
}

func (ui *ui) SetGroupState(bounceGroup chat.Group) {
	member := false
	for _, bu := range bounceGroup.Users {
		if ui.state.profile.id == bu.ID {
			member = true
			break
		}
	}
	invited := false
	for _, invitedUser := range bounceGroup.Invites {
		if ui.state.profile.id == invitedUser.ID {
			invited = true
			break
		}
	}
	if !member && !invited {
		log.WithFields(log.Fields{
			"group_id": bounceGroup.ID,
		}).Warn("cannot display group that we are neither in nor invited to")
		return
	}

	if member && invited {
		log.WithFields(log.Fields{
			"group_id": bounceGroup.ID,
		}).Warn("cannot display group that we are both in and invited to")
		return
	}

	if !member && invited {
		// If the thread is already being displayed as a real thread, remove it before
		// creating the invite
		t, exists := ui.threads.get(bounceGroup.ID)
		if exists {
			if _, ok := t.(*invite); !ok {
				ui.threads.remove(bounceGroup.ID)
			}
		}

		fyne.DoAndWait(func() {
			t, exists := ui.threads.get(bounceGroup.ID)
			if !exists {
				ui.buildNewGroupChatInvite(bounceGroup)
				t, exists = ui.threads.get(bounceGroup.ID)
				if !exists {
					log.WithFields(log.Fields{
						"group_id": bounceGroup.ID,
					}).Warn("cannot set state on group that could not be created")
					return
				}
			}

			i, ok := t.(*invite)
			if !ok {
				log.Error("cannot cast recently created invite thread to invite")
				return
			}

			i.invitedBy = bounceGroup.InvitedBy
			i.timestamp = bounceGroup.InvitedAt
			ui.refreshInvitedBy(i)

			i.images = bounceGroup.Images
			i.icon.images = bounceGroup.Images
			i.icon.setBackground()
			i.icon.Refresh()
			ui.containers.threads.Refresh()

			i.name = bounceGroup.Name
			i.nameLabel.Segments[0].(*widget.TextSegment).Text = bounceGroup.Name
			i.nameLabel.Refresh()

			members := []chat.ID{}
			for _, bu := range bounceGroup.Users {
				u, ok := ui.users.get(bu.ID)
				if !ok {
					u = makeUser(bu)
				}
				ui.users.add(u)
				members = append(members, bu.ID)
			}
			i.members = members
			i.admins = bounceGroup.Admins

			invites := []chat.ID{}
			for _, bu := range bounceGroup.Invites {
				u, ok := ui.users.get(bu.ID)
				if !ok {
					u = makeUser(bu)
				}
				ui.users.add(u)
				invites = append(invites, bu.ID)
			}
			i.invited = invites
			ui.refreshInviteUsers(i)

			i.setInitial()
			i.buttonData.setName(bounceGroup.Name, i.initial)
			i.buttonData.images = bounceGroup.Images
		})

		return
	}

	// If we are displaying an invite, and we are now a member of this group, remove the invite from the list of threads
	// before creating the actual thread
	wasAnInvite := false
	if member && !invited {
		g, exists := ui.threads.get(bounceGroup.ID)
		if exists {
			if _, ok := g.(*invite); ok {
				ui.threads.remove(bounceGroup.ID)
				wasAnInvite = true
			}
		}
	}

	fyne.DoAndWait(func() {
		g, exists := ui.threads.getGroup(bounceGroup.ID)
		if !exists {
			ui.buildNewGroupChat(bounceGroup)
			g, exists = ui.threads.getGroup(bounceGroup.ID)
			if !exists {
				log.WithFields(log.Fields{
					"group_id": bounceGroup.ID,
				}).Warn("cannot set state on group that could not be created")
				return
			}
		}

		reindex := g.name != bounceGroup.Name
		g.name = bounceGroup.Name
		// Regenerate ngrams for thread search
		if reindex {
			items := ui.threads.associatedItems(bounceGroup.ID)
			ui.threads.remove(bounceGroup.ID)
			ui.threads.add(bounceGroup.ID, g)
			ui.threads.bulkAssociate(g, items)
		}
		g.headerUserbutton.name.Segments[0].(*widget.TextSegment).Text = bounceGroup.Name
		g.headerUserbutton.Refresh()
		g.setInitial()
		g.headerIcon.setString(g.initial)
		g.editIcon.setString(g.initial)
		g.images = bounceGroup.Images
		g.editIcon.images = bounceGroup.Images
		g.editIcon.setBackground()
		g.editIcon.Refresh()
		g.headerIcon.images = bounceGroup.Images
		g.headerIcon.setBackground()
		g.headerIcon.Refresh()
		g.buttonData.setName(bounceGroup.Name, g.initial)
		g.buttonData.images = bounceGroup.Images
		ui.containers.threads.Refresh()

		g.users.empty()
		for _, bu := range bounceGroup.Users {
			u, ok := ui.users.get(bu.ID)
			if !ok {
				u = makeUser(bu)
			}
			ui.users.add(u)
			g.users.add(u)
			g.pendingUsers.remove(u.id)
		}

		g.admins = bounceGroup.Admins

		for _, u := range g.users.userList {
			g.getAdminCheck(u.id).SetChecked(g.isAdmin(u.id))
			g.getAdminCheck(u.id).Refresh()
		}

		invites := []chat.ID{}
		for _, bu := range bounceGroup.Invites {
			u, ok := ui.users.get(bu.ID)
			if !ok {
				u = makeUser(bu)
			}
			ui.users.add(u)
			invites = append(invites, bu.ID)
		}
		g.invites = invites

		g.blockedUsers = bounceGroup.BlockedUsers

		g.retention = bounceGroup.Retention
		g.syncingControls = true
		g.retentionSelection.Selected = getRetentionName(bounceGroup.Retention)
		g.retentionSelection.Refresh()

		g.notificationsMutedUntil = bounceGroup.MutedUntil
		ui.setGroupMutedUntilButton(g)

		g.restrictUserManagement = bounceGroup.RestrictUserManagement
		g.restrictUserManagementCheck.SetChecked(bounceGroup.RestrictUserManagement)

		g.restrictGroupEdits = bounceGroup.RestrictGroupEdits
		g.restrictGroupEditsCheck.SetChecked(bounceGroup.RestrictGroupEdits)

		g.restrictPosting = bounceGroup.RestrictPosting
		g.restrictPostingCheck.SetChecked(bounceGroup.RestrictPosting)
		g.syncingControls = false

		ui.updateEnabledFeatures(g)
		ui.refreshUserSelections(g)

		g.overrideReadReceiptSetting = bounceGroup.OverrideReadReceiptSetting
		g.readReceiptsEnabled = bounceGroup.ReadReceiptsEnabled
		g.refreshReadReceiptSettingSelection(ui.readReceiptOverrideSelectionOptions())
		g.overrideTypingIndicatorSetting = bounceGroup.OverrideTypingIndicatorSetting
		g.typingIndicatorsEnabled = bounceGroup.TypingIndicatorsEnabled
		g.refreshTypingIndicatorSettingSelection(ui.typingIndicatorOverrideSelectionOptions())

		if g.nameRow != nil {
			g.nameRow.setValue(bounceGroup.Name)
		}

		if wasAnInvite {
			if ui.state.activeThread == g.id {
				ui.displayThread(g)
			}
		}
	})
}

func (ui *ui) setGroupMutedUntilButton(g *group) {
	if g.buttonData != nil {
		g.buttonData.muted = ui.isThreadMuted(g.notificationsMutedUntil)
	}
	ui.refreshGroupHeaderSubtitle(g)
	ui.configureMuteControl(g.muteButton, g.muteSubtitle, g.notificationsMutedUntil, func(until int64) {
		ui.bounce.SetGroupMutedUntil(g.id, until, ui.onActionError("", nil))
	})
	if ui.containers.threads != nil {
		ui.containers.threads.Refresh()
	}
}

func (ui *ui) showGroupHeaderMenu(g *group, anchor fyne.CanvasObject) {
	var items []*fyne.MenuItem
	items = append(items, fyne.NewMenuItem(i18n.ConvViewInfo(), func() {
		ui.refreshUserSelections(g)
		ui.showEditGroupContainer(g)
	}))
	if ui.isThreadMuted(g.notificationsMutedUntil) {
		items = append(items, fyne.NewMenuItem(i18n.ConvUnmute(), func() {
			ui.bounce.SetGroupMutedUntil(g.id, 0, ui.onActionError("", nil))
		}))
	} else {
		items = append(items, fyne.NewMenuItem(i18n.ConvMute(), func() {
			ui.showMuteDurationDialog(func(until int64) {
				ui.bounce.SetGroupMutedUntil(g.id, until, ui.onActionError("", nil))
			})
		}))
	}
	clearItem := fyne.NewMenuItem(i18n.ConvClearHistory(), func() {
		ui.confirmClearGroupHistory(g)
	})
	if g.restrictGroupEdits && !g.isAdmin(ui.state.profile.id) {
		clearItem.Disabled = true
	}
	items = append(items, clearItem)

	pop := widget.NewPopUpMenu(fyne.NewMenu("", items...), ui.window.Canvas())
	pos := ui.app.Driver().AbsolutePositionForObject(anchor)
	menuW := pop.MinSize().Width
	x := pos.X + anchor.Size().Width - menuW
	if x < theme.Padding() {
		x = theme.Padding()
	}
	pop.ShowAtPosition(fyne.NewPos(x, pos.Y+anchor.Size().Height))
}

func (ui *ui) refreshGroupHeaderSubtitle(g *group) {
	if g == nil || g.headerUserbutton == nil {
		return
	}
	sub := i18n.ConvMemberCount(len(g.users.alphabetized()))
	if ui.isThreadMuted(g.notificationsMutedUntil) {
		sub += " · " + i18n.ThreadActionMute()
	}
	g.headerUserbutton.setSubtitle(sub)
}

func (ui *ui) closeGroupViewsIfOpen(groupID chat.ID) {
	if ui.state.openDesktopThread == groupID {
		ui.state.openDesktopThread = chat.NilID
		ui.containers.chat.Objects = []fyne.CanvasObject{ui.containers.defaultContainer}
		ui.containers.chat.Refresh()
	}
	if ui.state.activeThread == groupID {
		ui.state.activeThread = chat.NilID
		if fyne.CurrentDevice().IsMobile() {
			ui.showMainContainer()
		}
	}
	if ui.state.currentView == viewTypeGroupSettings && len(ui.state.viewStack) > 0 {
		top := ui.state.viewStack[len(ui.state.viewStack)-1]
		if top.viewType == viewTypeGroupSettings && top.context == groupID {
			ui.navigateBack()
		}
	}
}

func (ui *ui) confirmClearGroupHistory(g *group) {
	d := dialog.NewConfirm(
		i18n.ConfirmClearHistoryTitle(),
		i18n.ConfirmClearHistoryBody(),
		func(confirmed bool) {
			if confirmed {
				ui.bounce.ClearGroupChatHistory(g.id, ui.onActionError("", nil))
			}
		},
		ui.window,
	)
	ui.showDialog(d, nil)
}

func (ui *ui) confirmLeaveGroup(g *group) {
	d := dialog.NewConfirm(
		i18n.ConfirmLeaveTitle(),
		i18n.ConfirmLeaveBody(),
		func(confirmed bool) {
			if confirmed {
				ui.bounce.RemoveUserFromGroup(g.id, ui.state.profile.id, ui.onActionError("", nil))
			}
		},
		ui.window,
	)
	ui.showDialog(d, nil)
}

func (ui *ui) DisplayGroupMessage(gm chat.GroupMessage) {
	g, exists := ui.threads.getGroup(gm.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": gm.Thread,
		}).Error("group not found for group message")
		return
	}

	ti, err := ui.newGroupMessage(gm)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for group message")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) DisplaySentGroupMessage(gm chat.GroupMessage) {
	g, exists := ui.threads.getGroup(gm.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": gm.Thread,
		}).Error("group not found for group message")
		return
	}

	ti, err := ui.newGroupMessage(gm)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for group message")
		return
	}

	fyne.DoAndWait(func() {
		ui.completePendingSend(g, gm.ActionID)
		ui.appendThreadItem(g, ti)
		g.chatHistoryScroll().ScrollToBottom()
		ui.containers.chat.Refresh()
	})
}

func (ui *ui) InviteUser(ugiu chat.UpdateGroupInviteUser) {
	g, exists := ui.threads.getGroup(ugiu.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugiu.Thread,
		}).Error("group not found for update group add user")
		return
	}

	ti, err := ui.newUpdateGroupInviteUser(ugiu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for adding user to group")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) RemoveUser(ugru chat.UpdateGroupRemoveUser) {
	g, exists := ui.threads.getGroup(ugru.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugru.Thread,
		}).Error("cannot remove user from unknown group")
		return
	}

	ti, err := ui.newUpdateGroupRemoveUser(ugru)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for removing user from group")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) RemovedFromGroup(rfg chat.RemovedFromGroup) {
	fyne.DoAndWait(func() {
		if rfg.Actor != ui.state.profile.id {
			var actorName string
			actor, ok := ui.users.get(rfg.Actor)
			if ok {
				actorName = actor.getDisplayName()
			} else {
				log.WithFields(log.Fields{
					"actor": rfg.Actor,
					"group": rfg.Group,
				}).Error("unknown user removed us from a group")
				actorName = i18n.ConvSysSomeone()
			}
			t, ok := ui.threads.get(rfg.Group)
			if !ok {
				log.WithFields(log.Fields{
					"group": rfg.Group,
				}).Error("removed from unknown group")
				return
			}
			g, ok := t.(*group)
			if ok {
				if !ui.state.initialSyncIncomplete {
					ui.showDialog(dialog.NewInformation(i18n.GroupRemovedTitle(), i18n.GroupRemovedBody(actorName, g.name), ui.window), nil)
				}
			} else {
				i, ok := t.(*invite)
				if ok {
					if !ui.state.initialSyncIncomplete {
						ui.showDialog(dialog.NewInformation(i18n.GroupRemovedTitle(), i18n.GroupInviteRemovedBody(actorName, i.name), ui.window), nil)
					}
				} else {
					log.WithFields(log.Fields{
						"group": rfg.Group,
					}).Error("removed from group applied to thread that is not group or invite")
				}
			}
		}
		ui.threads.remove(rfg.Group)
		ui.closeGroupViewsIfOpen(rfg.Group)
		ui.containers.threads.Refresh()
		ui.refreshThreadListEmptyState()
	})
}

func (ui *ui) GroupDeleted(gd chat.GroupDeleted) {
	fyne.DoAndWait(func() {
		if gd.Actor != ui.state.profile.id {
			var actorName string
			actor, ok := ui.users.get(gd.Actor)
			if ok {
				actorName = actor.getDisplayName()
			} else {
				log.WithFields(log.Fields{
					"actor": gd.Actor,
					"group": gd.Group,
				}).Warn("unknown user deleted group")
				actorName = i18n.ConvSysSomeone()
			}

			t, ok := ui.threads.get(gd.Group)
			if !ok {
				log.WithFields(log.Fields{
					"group": gd.Group,
				}).Error("unknown group deleted")
				return
			}
			g, ok := t.(*group)
			if !ok {
				log.WithFields(log.Fields{
					"group": gd.Group,
				}).Error("delete group applied to thread that is not group")
				return
			}
			if !ui.state.initialSyncIncomplete {
				ui.showDialog(dialog.NewInformation(i18n.GroupDeletedTitle(), i18n.GroupDeletedBody(actorName, g.name), ui.window), nil)
			}
		}

		ui.threads.remove(gd.Group)
		ui.closeGroupViewsIfOpen(gd.Group)
		ui.containers.threads.Refresh()
		ui.refreshThreadListEmptyState()
	})
}

func (ui *ui) RenameGroup(ugn chat.UpdateGroupName) {
	g, exists := ui.threads.getGroup(ugn.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugn.Thread,
		}).Error("cannot update name for unknown group")
		return
	}

	ti, err := ui.newUpdateGroupName(ugn)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for updating group name")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) GroupRetentionChanged(ugr chat.UpdateGroupRetention) {
	g, exists := ui.threads.getGroup(ugr.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugr.Thread,
		}).Error("cannot update retention for unknown group")
		return
	}

	ti, err := ui.newUpdateGroupRetention(ugr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for updating group retention")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) GroupChatHistoryCleared(ugch chat.UpdateGroupClearHistory) {
	g, exists := ui.threads.getGroup(ugch.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugch.Thread,
		}).Error("cannot clear history for unknown group")
		return
	}

	ti, err := ui.newUpdateGroupClearHistory(ugch)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for clearing group history")
		return
	}

	fyne.DoAndWait(func() {
		g.chatHistoryScroll().clearUnloadedUnreadBefore(ugch.ClearTime)
		ui.appendThreadItem(g, ti)
	})

	// TODO: it's possible we cleared messages and there are messages newer than the clear time
	// that we want to preserve.  In that case, these messages will not have been removed from the
	// history scroll, and we should insert the message about the clearing above them, so it makes
	// sense.  This will require we know the timestamp of the clearing update in the frontend,
	// in fact everything that goes into a thread should follow an interface that has timestamps.
	// once that's done we can insertion sort these in.
}

func (ui *ui) AdminPromoted(ugap chat.UpdateGroupAdminPromoted) {
	g, exists := ui.threads.getGroup(ugap.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugap.Thread,
		}).Error("cannot promote admin for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupAdminPromoted(ugap)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group admin promoted")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) AdminDemoted(ugad chat.UpdateGroupAdminDemoted) {
	g, exists := ui.threads.getGroup(ugad.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugad.Thread,
		}).Error("cannot demote admin for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupAdminDemoted(ugad)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group admin demoted")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) UserManagementRestricted(ugumr chat.UpdateGroupUserManagementRestricted) {
	g, exists := ui.threads.getGroup(ugumr.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugumr.Thread,
		}).Error("cannot restrict user management for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupUserManagementRestricted(ugumr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group user management restricted")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) UserManagementUnrestricted(ugumu chat.UpdateGroupUserManagementUnrestricted) {
	g, exists := ui.threads.getGroup(ugumu.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugumu.Thread,
		}).Error("cannot unrestrict user management for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupUserManagementUnrestricted(ugumu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group user management unrestricted")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) GroupEditsRestricted(uger chat.UpdateGroupEditsRestricted) {
	g, exists := ui.threads.getGroup(uger.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": uger.Thread,
		}).Error("cannot restrict edits for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupEditsRestricted(uger)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group edits restricted")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) GroupEditsUnrestricted(ugeu chat.UpdateGroupEditsUnrestricted) {
	g, exists := ui.threads.getGroup(ugeu.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugeu.Thread,
		}).Error("cannot unrestrict edits for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupEditsUnrestricted(ugeu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group edits unrestricted")
		return

	}
	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) PostingRestricted(ugpr chat.UpdateGroupPostingRestricted) {
	g, exists := ui.threads.getGroup(ugpr.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugpr.Thread,
		}).Error("cannot restrict posting for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupPostingRestricted(ugpr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group posting restricted")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) PostingUnrestricted(ugpu chat.UpdateGroupPostingUnrestricted) {
	g, exists := ui.threads.getGroup(ugpu.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugpu.Thread,
		}).Error("cannot unrestrict posting for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupPostingUnrestricted(ugpu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group posting unrestricted")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) UserBlockedGroup(ubg chat.UserBlockedGroup) {
	g, exists := ui.threads.getGroup(ubg.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ubg.Thread,
		}).Error("cannot display block for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupUserBlocked(ubg)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for user blocked group")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) UserChangedGroupImage(ugci chat.UpdateGroupUserChangedGroupImage) {
	g, exists := ui.threads.getGroup(ugci.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugci.Thread,
		}).Error("cannot display image change for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupUserChangedGroupImage(ugci)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for user changed group image")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) GroupInviteRevoked(ugri chat.UpdateGroupInviteRevoked) {
	g, exists := ui.threads.getGroup(ugri.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugri.Thread,
		}).Error("cannot revoke invite for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupInviteRevoked(ugri)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group revoke invite")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) GroupInviteAccepted(ugia chat.UpdateGroupInviteAccepted) {
	g, exists := ui.threads.getGroup(ugia.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugia.Thread,
		}).Error("cannot accept invite for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupInviteAccepted(ugia)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group invite accepted")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) GroupInviteRejected(ugir chat.UpdateGroupInviteRejected) {
	g, exists := ui.threads.getGroup(ugir.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": ugir.Thread,
		}).Error("cannot reject invite for group that doesn't exist")
		return
	}

	ti, err := ui.newUpdateGroupInviteRejected(ugir)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update group invite rejected")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
}

func (ui *ui) RollbackGroup(groupID chat.ID) {
	fyne.DoAndWait(func() {
		ui.threads.remove(groupID)
		ui.closeGroupViewsIfOpen(groupID)
		ui.containers.threads.Refresh()
		ui.refreshThreadListEmptyState()
	})
}

func (ui *ui) updateEnabledFeatures(g *group) {
	amAdmin := g.isAdmin(ui.state.profile.id)
	canEdit := !g.restrictGroupEdits || amAdmin
	canManageUsers := !g.restrictUserManagement || amAdmin

	if g.memberCountLabel != nil {
		g.memberCountLabel.SetText(i18n.ConvMemberCount(len(g.users.alphabetized())))
	}
	ui.refreshGroupHeaderSubtitle(g)

	if amAdmin {
		g.restrictUserManagementCheck.Enable()
		g.restrictGroupEditsCheck.Enable()
		g.restrictPostingCheck.Enable()
		g.deleteGroupButton.Enable()

		g.adminChecksMutex.Lock()
		for _, check := range g.adminChecks {
			check.Enable()
		}
		g.adminChecksMutex.Unlock()
	} else {
		g.restrictUserManagementCheck.Disable()
		g.restrictGroupEditsCheck.Disable()
		g.restrictPostingCheck.Disable()
		g.deleteGroupButton.Disable()

		if len(g.admins) > 0 {
			g.adminChecksMutex.Lock()
			for _, check := range g.adminChecks {
				check.Disable()
			}
			g.adminChecksMutex.Unlock()
		} else {
			g.adminChecksMutex.Lock()
			for _, check := range g.adminChecks {
				check.Enable()
			}
			g.adminChecksMutex.Unlock()
		}
	}

	if !canManageUsers {
		g.addUsersButton.Disable()
		g.addUsersButton.Hide()

		g.removeUserButtonsMutex.Lock()
		for _, button := range g.removeUserButtons {
			button.Disable()
		}
		g.removeUserButtonsMutex.Unlock()
	} else {
		g.addUsersButton.Enable()
		g.addUsersButton.Show()

		g.removeUserButtonsMutex.Lock()
		for _, button := range g.removeUserButtons {
			button.Enable()
		}
		g.removeUserButtonsMutex.Unlock()
	}

	if g.editIcon != nil {
		g.editIcon.setEditable(canEdit)
	}
	if g.nameRow != nil {
		g.nameRow.setEditable(canEdit)
	}
	if g.editsRestrictedNotice != nil {
		if canEdit {
			g.editsRestrictedNotice.Hide()
		} else {
			g.editsRestrictedNotice.Show()
		}
	}
	if !canEdit {
		g.retentionSelection.Disable()
		g.clearHistoryButton.Disable()
	} else {
		g.retentionSelection.Enable()
		g.clearHistoryButton.Enable()
	}

	if g.composerRow != nil && g.composerBanner != nil {
		if g.restrictPosting && !amAdmin {
			g.composerRow.Hide()
			g.composerBanner.Show()
		} else {
			g.composerBanner.Hide()
			g.composerRow.Show()
		}
	} else if g.entry != nil {
		if g.restrictPosting && !amAdmin {
			g.entry.Disable()
		} else {
			g.entry.Enable()
		}
	}
}
