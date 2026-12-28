package fyneui

import (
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

type directMessage struct {
	user                             *user
	notificationsMutedUntil          int64
	retention                        int64
	overrideReadReceiptSetting       bool
	readReceiptsEnabled              bool
	overrideTypingIndicatorSetting   bool
	typingIndicatorsEnabled          bool
	syncingControls                  bool
	editIcon                         *defaultImage
	headerUserbutton                 *userButton
	headerIcon                       *defaultImage
	username                         *widget.Label
	realName                         *widget.RichText
	onlineStatusLabel                *widget.Label
	blockedBanner                    *widget.Label
	aliasRow                         *inlineEditRow
	notesEntry                       *customTapEntry
	notesSaveBtn                     *widget.Button
	notesDirty                       bool
	notesUpdating                    bool
	notesTimer                       *time.Timer
	groupsInCommonBox                *fyne.Container
	hideThreadButton                 *widget.Button
	showThreadButton                 *widget.Button
	hideHelpLabel                    *widget.Label
	editContainer                    *fyne.Container
	view                             *fyne.Container
	header                           *fyne.Container
	buttonData                       *threadButtonData
	typingIndicator                  *typingIndicator
	pendingMessageAttachments        *pendingMessageAttachments
	muteButton                       *widget.Button
	muteSubtitle                     *widget.Label
	blockUserButton                  *widget.Button
	unblockUserButton                *widget.Button
	readReceiptOverrideSelection     *widget.Select
	typingIndicatorOverrideSelection *widget.Select
	scroll                           *chatHistory // TODO: rename
	entry                            *threadEntry
	composerRow                      *fyne.Container
	composerBanner                   *widget.Label
	charCountLabel                   *widget.Label
	draftTimer                       *time.Timer
	retentionSelection               *widget.Select
	lastMessage                      int64
	lastOpened                       int64
	opened                           bool
	isNoteToSelf                     bool
}

func (dm *directMessage) getID() chat.ID {
	return dm.user.id
}

func (dm *directMessage) getName() string {
	if dm.isNoteToSelf {
		return i18n.ContactsNoteToSelf()
	}
	return dm.user.getDisplayName()
}

func (dm *directMessage) getView() *fyne.Container {
	return dm.view
}
func (dm *directMessage) getEntry() *threadEntry {
	return dm.entry
}

func (dm *directMessage) chatHistoryScroll() *chatHistory {
	return dm.scroll
}

func (dm *directMessage) getButtonData() *threadButtonData {
	return dm.buttonData
}

func (dm *directMessage) getTypingIndicator() *typingIndicator {
	return dm.typingIndicator
}

func (dm *directMessage) getLastMessageTime() int64 {
	return dm.lastMessage
}

func (dm *directMessage) setLastMessageTime(time int64) {
	dm.lastMessage = time
}

func (dm *directMessage) getEditIcon() *defaultImage {
	return dm.editIcon
}

func (dm *directMessage) getHeaderIcon() *defaultImage {
	return dm.headerIcon
}

func (dm *directMessage) setOpened() {
	dm.opened = true
}

func (dm *directMessage) hasBeenOpened() bool {
	return dm.opened
}

func (dm *directMessage) getLastOpenTime() int64 {
	return dm.lastOpened
}

func (dm *directMessage) hasDraft() bool {
	return len(dm.buttonData.draft) > 0
}

func (dm *directMessage) refreshReadReceiptSettingSelection(options []string) {
	if dm.readReceiptOverrideSelection == nil {
		return
	}
	dm.syncingControls = true
	dm.readReceiptOverrideSelection.Options = options
	if !dm.overrideReadReceiptSetting {
		dm.readReceiptOverrideSelection.Selected = options[0]
	} else {
		if dm.readReceiptsEnabled {
			dm.readReceiptOverrideSelection.Selected = options[1]
		} else {
			dm.readReceiptOverrideSelection.Selected = options[2]
		}
	}
	dm.readReceiptOverrideSelection.Refresh()
	dm.syncingControls = false
}

func (dm *directMessage) refreshTypingIndicatorSettingSelection(options []string) {
	if dm.typingIndicatorOverrideSelection == nil {
		return
	}
	dm.syncingControls = true
	dm.typingIndicatorOverrideSelection.Options = options
	if !dm.overrideTypingIndicatorSetting {
		dm.typingIndicatorOverrideSelection.Selected = options[0]
	} else {
		if dm.typingIndicatorsEnabled {
			dm.typingIndicatorOverrideSelection.Selected = options[1]
		} else {
			dm.typingIndicatorOverrideSelection.Selected = options[2]
		}
	}
	dm.typingIndicatorOverrideSelection.Refresh()
	dm.syncingControls = false
}

func (ui *ui) NewDirectMessage(bounceUser chat.User) {
	user, exists := ui.users.get(bounceUser.ID)
	if !exists {
		log.WithFields(log.Fields{
			"user_id": bounceUser.ID,
		}).Error("cannot create DM with user unknown to the UI")
		return
	}
	if _, exists := ui.threads.getDM(bounceUser.ID); exists {
		log.WithFields(log.Fields{
			"user_id": bounceUser.ID,
		}).Error("attempt to create a DM that already exists, ignoring")
		return
	}

	lastTimestamp := bounceUser.IntroductionTime
	if lastTimestamp == 0 {
		lastTimestamp = bounceUser.State.LastActivity
	}
	dm := &directMessage{
		user:                           user,
		notificationsMutedUntil:        bounceUser.State.MutedUntil,
		retention:                      bounceUser.State.Retention,
		lastMessage:                    lastTimestamp,
		overrideReadReceiptSetting:     bounceUser.State.OverrideReadReceiptSetting,
		readReceiptsEnabled:            bounceUser.State.ReadReceiptsEnabled,
		overrideTypingIndicatorSetting: bounceUser.State.OverrideTypingIndicatorSetting,
		typingIndicatorsEnabled:        bounceUser.State.TypingIndicatorsEnabled,
		lastOpened:                     bounceUser.State.LastOpened,
	}

	isNoteToSelf := ui.state.profile != nil && user.id == ui.state.profile.id
	dm.isNoteToSelf = isNoteToSelf

	ui.buildEditDMContainer(dm)

	var editButton *widget.Button
	editButton = widget.NewButtonWithIcon("", theme.MoreVerticalIcon(), func() {
		ui.showDMHeaderMenu(dm, editButton)
	})
	editButton.Importance = widget.LowImportance

	dm.headerIcon = newDefaultImage(user.id, bounceUser.Images, user.initials, 32, ui.bounce.GetFileData, nil) // TODO: get size from theme
	dm.headerIcon.setNoteToSelf(isNoteToSelf)

	var headerTap func()
	headerTitle := user.getDisplayName()
	if isNoteToSelf {
		headerTitle = i18n.ContactsNoteToSelf()
	} else {
		headerTap = func() { ui.showEditDMContainer(dm) }
	}
	dm.headerUserbutton = newUserButton(dm.headerIcon, headerTitle, false, headerTap)
	dm.headerUserbutton.noHover = true

	var userLabel *fyne.Container
	if fyne.CurrentDevice().IsMobile() {
		backButton := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
			ui.mobileBack()
		})
		backButton.Importance = widget.LowImportance

		leftItems := container.NewHBox(
			backButton,
		)
		userLabel = container.New(
			layout.NewBorderLayout(nil, nil, leftItems, nil),
			leftItems,
			dm.headerUserbutton,
		)
	} else {
		userLabel = container.NewStack(dm.headerUserbutton)
	}

	dm.headerUserbutton.name.Segments[0].(*widget.TextSegment).Style.TextStyle = fyne.TextStyle{Bold: true}
	dm.header = container.NewVBox(
		container.New(
			layout.NewBorderLayout(nil, nil, nil, editButton),
			editButton,
			userLabel,
		),
		widget.NewSeparator(),
	)

	//
	// Build the entry bar
	//
	dm.charCountLabel = widget.NewLabelWithStyle("", fyne.TextAlignTrailing, fyne.TextStyle{})
	dm.charCountLabel.Hide()

	entry := newThreadEntry(5, func() bool { return len(dm.pendingMessageAttachments.files) > 0 })
	dm.entry = entry
	entry.OnChanged = func(str string) {
		ui.bounce.TypingInDirectMessage(dm.user.id)
		count := utf8.RuneCountInString(str)
		if count > chat.MaximumMessageCharacters {
			str = limitRunes(str, chat.MaximumMessageCharacters)
			entry.Text = str
			count = chat.MaximumMessageCharacters
		}
		entry.Refresh()
		if count >= chat.MaximumMessageCharacters-1000 {
			dm.charCountLabel.SetText(i18n.ConvCharacterCount(count, chat.MaximumMessageCharacters))
			dm.charCountLabel.Show()
		} else {
			dm.charCountLabel.Hide()
		}
		dm.buttonData.setDraft(str)
		ui.containers.threads.Refresh()
		if dm.draftTimer != nil {
			dm.draftTimer.Stop()
		}
		draftCopy := str
		dm.draftTimer = time.AfterFunc(400*time.Millisecond, func() {
			ui.bounce.UpdateDraft(dm.user.id, draftCopy)
		})
	}
	entry.customFocusLost = func() { ui.containers.threads.Refresh() }
	sendMessage := func() {
		if dm.user.blocked {
			return
		}
		if dm.draftTimer != nil {
			dm.draftTimer.Stop()
			dm.draftTimer = nil
		}
		text := entry.Text
		outgoing, images, files := outgoingAttachments(dm.pendingMessageAttachments.extract())

		entry.Text = ""
		entry.Refresh()
		dm.charCountLabel.Hide()
		ui.bounce.UpdateDraft(dm.user.id, "")
		dm.buttonData.setDraft("")

		// Shown only if the engine takes a while, see pending_send.go
		pending := ui.beginPendingSend(dm, func(handle chat.ID) (*threadItem, error) {
			return ui.newDirectMessage(chat.DirectMessage{
				ID:               handle,
				Author:           ui.state.profile.id,
				Thread:           dm.user.id,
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
		ui.bounce.SendDirectMessage(dm.user.id, text, outgoing, pending.handle)
	}
	entry.customOnSubmitted = sendMessage

	openThread := func() {
		ui.displayThread(dm)
		ui.bounce.UserConnectionDesired(user.id)
		dm.lastOpened = time.Now().Unix()
		ui.bounce.SetDMLastOpened(dm.user.id, time.Now().Unix())
	}
	dm.buttonData = &threadButtonData{
		id:               user.id,
		images:           bounceUser.Images,
		name:             headerTitle,
		initials:         user.initials,
		online:           user.online && !isNoteToSelf,
		muted:            !isNoteToSelf && ui.isThreadMuted(dm.notificationsMutedUntil),
		isNoteToSelf:     isNoteToSelf,
		clicked:          openThread,
		secondaryClicked: func(pos fyne.Position) { ui.showDMContextMenu(dm, pos) },
	}
	if lastTimestamp > 0 {
		dm.buttonData.setLastMessageTime(safeUnixTime(lastTimestamp))
	}
	dm.headerIcon.setOnline(user.online && !isNoteToSelf)
	if dm.editIcon != nil {
		dm.editIcon.setOnline(user.online && !isNoteToSelf)
	}
	dm.scroll = ui.newChatHistory(dm)

	dm.typingIndicator = newTypingIndicator(typingIndicatorModeIcons, ui.bounce.GetFileData)
	dm.typingIndicator.Hide()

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

			err = dm.pendingMessageAttachments.add(reader, func() { ui.window.Canvas().Focus(entry) })
			if err != nil {
				ui.showDialog(dialog.NewError(err, ui.window), nil)
			}
			ui.window.Canvas().Focus(dm.entry)
		}, ui.window).Show() // We do not use showDialog here because on mobile this uses a native intent
		ui.window.Canvas().Focus(entry)
	})
	addFiles.Importance = widget.LowImportance
	dm.pendingMessageAttachments = newPendingMessageAttachments()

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

	dm.composerRow = container.New(
		layout.NewBorderLayout(nil, nil, nil, messageButtons),
		messageButtons,
		dm.entry,
	)
	dm.composerBanner = widget.NewLabelWithStyle(i18n.ConvComposerBlocked(), fyne.TextAlignCenter, fyne.TextStyle{Italic: true})
	dm.composerBanner.Wrapping = fyne.TextWrapWord
	if user.blocked {
		dm.composerRow.Hide()
		dm.composerBanner.Show()
	} else {
		dm.composerBanner.Hide()
	}

	footer := container.NewVBox(
		dm.typingIndicator,
		dm.pendingMessageAttachments,
		dm.charCountLabel,
		container.NewStack(dm.composerRow, container.NewPadded(dm.composerBanner)),
	)

	dm.view = container.New(
		layout.NewBorderLayout(dm.header, footer, nil, nil),
		dm.header,
		footer,
		container.New(&autoscrollLayout{}, dm.scroll),
	)
	ui.threads.add(bounceUser.ID, dm)
	dm.setLastMessageTime(dm.lastMessage)
	if dm.lastMessage > 0 {
		dm.buttonData.setLastMessageTime(safeUnixTime(dm.lastMessage))
	}
	ui.refreshDMHeaderSubtitle(dm)
	ui.containers.threads.Refresh()
	ui.refreshThreadListEmptyState()
}

func (ui *ui) showDMHeaderMenu(dm *directMessage, anchor fyne.CanvasObject) {
	isNoteToSelf := ui.state.profile != nil && dm.user.id == ui.state.profile.id
	var items []*fyne.MenuItem

	if isNoteToSelf {
		items = append(items, fyne.NewMenuItem(i18n.ConvDisappearingMessages(), func() {
			sel := widget.NewSelect(retentionSelections, nil)
			sel.Selected = getRetentionName(dm.retention)
			d := dialog.NewCustomConfirm(
				i18n.ConvDisappearingMessages(),
				i18n.ActionSave(),
				i18n.ActionCancel(),
				container.New(newMinWidthLayout(300), container.NewVBox(
					widget.NewLabel(i18n.ContactRetentionLabel()),
					sel,
				)),
				func(confirmed bool) {
					if !confirmed {
						return
					}
					if val, ok := retentionValues[sel.Selected]; ok && val != dm.retention {
						ui.bounce.SetDMRetention(dm.user.id, val, ui.onActionError("", nil))
					}
				},
				ui.window,
			)
			ui.showDialog(d, nil)
		}))
		items = append(items, fyne.NewMenuItem(i18n.ConvClearHistory(), func() {
			ui.confirmClearDMHistory(dm)
		}))
		items = append(items, fyne.NewMenuItem(i18n.ThreadActionHide(), func() {
			confirmHide := dialog.NewConfirm(
				i18n.ConfirmHideTitle(),
				i18n.ConfirmHideNoteToSelfBody(),
				func(confirmed bool) {
					if confirmed {
						ui.hideDMThread(dm)
					}
				},
				ui.window,
			)
			ui.showDialog(confirmHide, nil)
		}))
	} else {
		items = append(items, fyne.NewMenuItem(i18n.ConvViewInfo(), func() {
			ui.showEditDMContainer(dm)
		}))
		if ui.isThreadMuted(dm.notificationsMutedUntil) {
			items = append(items, fyne.NewMenuItem(i18n.ConvUnmute(), func() {
				ui.bounce.SetDMMutedUntil(dm.user.id, 0, ui.onActionError("", nil))
			}))
		} else {
			items = append(items, fyne.NewMenuItem(i18n.ConvMute(), func() {
				ui.showMuteDurationDialog(func(until int64) {
					ui.bounce.SetDMMutedUntil(dm.user.id, until, ui.onActionError("", nil))
				})
			}))
		}
		items = append(items, fyne.NewMenuItem(i18n.ConvClearHistory(), func() {
			ui.confirmClearDMHistory(dm)
		}))
	}

	pop := widget.NewPopUpMenu(fyne.NewMenu("", items...), ui.window.Canvas())
	pos := ui.app.Driver().AbsolutePositionForObject(anchor)
	menuW := pop.MinSize().Width
	x := pos.X + anchor.Size().Width - menuW
	if x < theme.Padding() {
		x = theme.Padding()
	}
	pop.ShowAtPosition(fyne.NewPos(x, pos.Y+anchor.Size().Height))
}

func (ui *ui) refreshDMHeaderSubtitle(dm *directMessage) {
	if dm == nil || dm.headerUserbutton == nil {
		return
	}
	isNoteToSelf := ui.state.profile != nil && dm.user.id == ui.state.profile.id
	if isNoteToSelf {
		dm.headerUserbutton.setSubtitle(i18n.ContactsNoteToSelfSubtitle())
		return
	}
	status := i18n.ContactOffline()
	if dm.user.online {
		status = i18n.ContactOnline()
	}
	if ui.isThreadMuted(dm.notificationsMutedUntil) {
		status += " · " + i18n.ThreadActionMute()
	}
	dm.headerUserbutton.setSubtitle(status)
}

func (ui *ui) refreshDMProfileView(dm *directMessage) {
	if dm == nil || dm.editContainer == nil {
		return
	}
	ui.setDMMutedUntilButton(dm)
	if dm.editIcon != nil {
		dm.editIcon.setOnline(dm.user.online && !dm.user.blocked)
	}
	if dm.onlineStatusLabel != nil {
		if dm.user.online {
			dm.onlineStatusLabel.SetText(i18n.ContactOnline())
		} else {
			dm.onlineStatusLabel.SetText(i18n.ContactOffline())
		}
	}
	if dm.blockedBanner != nil {
		if dm.user.blocked {
			dm.blockedBanner.Show()
		} else {
			dm.blockedBanner.Hide()
		}
	}
	if dm.blockUserButton != nil && dm.unblockUserButton != nil {
		if dm.user.blocked {
			dm.blockUserButton.Hide()
			dm.unblockUserButton.Show()
		} else {
			dm.blockUserButton.Show()
			dm.unblockUserButton.Hide()
		}
	}
	if dm.hideThreadButton != nil && dm.showThreadButton != nil {
		_, isOpen := ui.threads.getDM(dm.user.id)
		if isOpen {
			dm.hideThreadButton.Show()
			dm.showThreadButton.Hide()
			if dm.hideHelpLabel != nil {
				dm.hideHelpLabel.SetText(i18n.ContactHideHelp())
			}
		} else {
			dm.hideThreadButton.Hide()
			dm.showThreadButton.Show()
			if dm.hideHelpLabel != nil {
				dm.hideHelpLabel.SetText(i18n.ContactShowHelp())
			}
		}
	}
	if dm.groupsInCommonBox != nil {
		dm.groupsInCommonBox.Objects = nil
		shared := ui.threads.groupsContainingUser(dm.user.id)
		if len(shared) == 0 {
			dm.groupsInCommonBox.Add(newHelpLabel(i18n.ContactGroupsNone()))
		} else {
			for _, g := range shared {
				grp := g
				gIcon := newDefaultImage(grp.id, grp.images, grp.initial, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
				gBtn := newUserButton(gIcon, grp.name, false, func() {
					ui.refreshUserSelections(grp)
					ui.showEditGroupContainer(grp)
				})
				dm.groupsInCommonBox.Add(gBtn)
			}
		}
		dm.groupsInCommonBox.Refresh()
	}
}

func (ui *ui) showContactProfile(u *user) {
	if u == nil || (ui.state.profile != nil && u.id == ui.state.profile.id) {
		return
	}
	dm, ok := ui.threads.getDM(u.id)
	if !ok {
		dm, ok = ui.contactProfiles[u.id]
		if !ok {
			dm = &directMessage{
				user: u,
			}
			ui.buildEditDMContainer(dm)
			ui.contactProfiles[u.id] = dm
		}
	}
	ui.showEditDMContainer(dm)
}

func (ui *ui) confirmClearDMHistory(dm *directMessage) {
	clearDialog := dialog.NewConfirm(
		i18n.ConfirmClearHistoryTitle(),
		i18n.ConfirmClearHistoryBody(),
		func(confirmed bool) {
			if confirmed {
				ui.bounce.ClearDMChatHistory(dm.user.id, ui.onActionError("", nil))
			}
		},
		ui.window,
	)
	ui.showDialog(clearDialog, nil)
}

func (ui *ui) hideDMThread(dm *directMessage) {
	ui.bounce.SetOpenDM(dm.user.id, false, ui.onActionError("", nil))
}

func (ui *ui) confirmBlockUser(dm *directMessage) {
	d := dialog.NewConfirm(
		i18n.ThreadActionBlockUser(),
		i18n.ContactBlockHelp(),
		func(confirmed bool) {
			if confirmed {
				ui.bounce.BlockUser(dm.user.id, ui.onActionError("", nil))
			}
		},
		ui.window,
	)
	ui.showDialog(d, nil)
}

func (ui *ui) confirmUnblockUser(dm *directMessage) {
	d := dialog.NewConfirm(
		i18n.ContactConfirmUnblockTitle(),
		i18n.ContactConfirmUnblockBody(),
		func(confirmed bool) {
			if confirmed {
				ui.bounce.UnblockUser(dm.user.id, ui.onActionError("", nil))
			}
		},
		ui.window,
	)
	ui.showDialog(d, nil)
}

func (ui *ui) DisplayDirectMessage(dm chat.DirectMessage) {
	dmThread, reloaded, err := ui.getOrReloadDM(dm.Thread)
	if err != nil {
		log.Error("DM doesn't exist immediately after creation")
		return
	}
	if reloaded {
		// The DM was closed and we opened it and reloaded all of this history,
		// which would have included this message
		return
	}

	ti, err := ui.newDirectMessage(dm)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for direct message")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(dmThread, ti) })
}

func (ui *ui) DisplaySentDirectMessage(dm chat.DirectMessage) {
	dmThread, reloaded, err := ui.getOrReloadDM(dm.Thread)
	if err != nil {
		log.Fatal("DM doesn't exist immediately after creation")
	}
	if reloaded {
		// The DM was closed and we opened it and reloaded all of this history,
		// which would have included this message
		fyne.DoAndWait(func() { ui.completePendingSend(dmThread, dm.ActionID) })
		return
	}

	ti, err := ui.newDirectMessage(dm)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for direct message")
		return
	}

	fyne.DoAndWait(func() {
		ui.completePendingSend(dmThread, dm.ActionID)
		ui.appendThreadItem(dmThread, ti)
		dmThread.chatHistoryScroll().ScrollToBottom()
		ui.containers.chat.Refresh()
	})
}

func (ui *ui) showEditDMContainer(dm *directMessage) {
	if dm == nil || (ui.state.profile != nil && dm.user.id == ui.state.profile.id) {
		// Contact Profile is unreachable for Note to Self.
		return
	}
	ui.refreshDMProfileView(dm)
	ui.pushView(view{viewType: viewTypeDMSettings, context: dm.user.id}, dm.editContainer)
}

func (ui *ui) buildEditDMContainer(dm *directMessage) {
	if ui.state.profile != nil && dm.user.id == ui.state.profile.id {
		// Note to Self has no Contact Profile screen; keep editIcon minimal for notification icon rendering.
		dm.editIcon = newDefaultImage(dm.user.id, dm.user.images, dm.user.initials, 64, ui.bounce.GetFileData, nil)
		dm.editIcon.setBackground()
		return
	}

	viewAvatar := func() {
		if len(dm.user.images) == 0 {
			return
		}
		imageID := dm.user.images[len(dm.user.images)-1]
		if ui.bounce.FileDownloaded(imageID) {
			ui.showImageViewer([]*chat.ImageAttachment{{ID: imageID}}, 0)
		}
	}
	dm.editIcon = newDefaultImage(dm.user.id, dm.user.images, dm.user.initials, heroAvatarSize(), ui.bounce.GetFileData, viewAvatar)
	dm.editIcon.setOnline(dm.user.online && !dm.user.blocked)
	dm.editIcon.newBackgroundCallback = func() {
		ui.updateNotificationIcon(dm.user.id, dm.editIcon)
	}
	dm.editIcon.setBackground()

	dm.username = widget.NewLabelWithStyle(dm.user.getDisplayName(), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	dm.username.Truncation = fyne.TextTruncateEllipsis

	dm.realName = widget.NewRichTextWithText(i18n.ContactHeaderAliasFor(dm.user.name))
	dm.realName.Truncation = fyne.TextTruncateEllipsis
	dm.realName.Segments[0].(*widget.TextSegment).Style = widget.RichTextStyle{
		SizeName:  theme.SizeNameCaptionText,
		ColorName: theme.ColorNamePlaceHolder,
		Alignment: fyne.TextAlignCenter,
	}
	if len(dm.user.alias) > 0 && dm.user.alias != dm.user.name {
		dm.realName.Show()
	} else {
		dm.realName.Hide()
	}

	statusText := i18n.ContactOffline()
	if dm.user.online {
		statusText = i18n.ContactOnline()
	}
	dm.onlineStatusLabel = widget.NewLabelWithStyle(statusText, fyne.TextAlignCenter, fyne.TextStyle{})

	dm.blockedBanner = widget.NewLabelWithStyle(i18n.ContactBlockedBanner(), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	dm.blockedBanner.Importance = widget.DangerImportance
	dm.blockedBanner.Wrapping = fyne.TextWrapWord
	if !dm.user.blocked {
		dm.blockedBanner.Hide()
	}

	messageBtn := widget.NewButton(i18n.ContactMessage(), func() {
		openDM, ok := ui.threads.getDM(dm.user.id)
		if !ok {
			openDM = ui.openDM(dm.user)
			if openDM == nil {
				return
			}
		}
		ui.bounce.UserConnectionDesired(dm.user.id)
		ui.displayThread(openDM)
	})
	messageBtn.Importance = widget.HighImportance

	dm.aliasRow = newInlineEditRow(dm.user.alias, i18n.ContactAliasLabel(), chat.MaximumNameLength, true, true, func(alias string) {
		ui.bounce.AliasUser(dm.user.id, alias, ui.onActionError("", nil))
	})

	// Private Notes: always editable, word-wrapped, with underneath-right dirty-gated checkmark + 2s auto-save debounce.
	dm.notesEntry = newCustomTapEntry(nil)
	dm.notesEntry.SetText(dm.user.notes)
	dm.notesEntry.SetPlaceHolder(i18n.ContactNotesLabel())
	dm.notesEntry.SetMinRowsVisible(3)

	commitNotes := func() {
		if dm.notesTimer != nil {
			dm.notesTimer.Stop()
			dm.notesTimer = nil
		}
		if !dm.notesDirty {
			return
		}
		text := dm.notesEntry.Text
		dm.notesDirty = false
		dm.notesSaveBtn.Disable()
		ui.bounce.SetUserNotes(dm.user.id, text, ui.onActionError("", nil))
	}

	dm.notesSaveBtn = widget.NewButtonWithIcon("", theme.ConfirmIcon(), commitNotes)
	dm.notesSaveBtn.Importance = widget.HighImportance
	dm.notesSaveBtn.Disable()

	dm.notesEntry.OnChanged = func(val string) {
		if dm.notesUpdating {
			return
		}
		clamped := limitRunes(val, chat.MaximumNotesCharacters)
		if clamped != val {
			dm.notesUpdating = true
			dm.notesEntry.SetText(clamped)
			dm.notesUpdating = false
			val = clamped
		}
		dm.notesDirty = val != dm.user.notes
		if dm.notesDirty {
			dm.notesSaveBtn.Enable()
			if dm.notesTimer != nil {
				dm.notesTimer.Stop()
			}
			dm.notesTimer = time.AfterFunc(2*time.Second, func() {
				fyne.Do(commitNotes)
			})
		} else {
			dm.notesSaveBtn.Disable()
			if dm.notesTimer != nil {
				dm.notesTimer.Stop()
				dm.notesTimer = nil
			}
		}
	}

	notesSaveRow := container.NewBorder(nil, nil, nil, dm.notesSaveBtn)
	notesSection := container.NewVBox(
		newSectionHeader(i18n.ContactNotes()),
		dm.notesEntry,
		notesSaveRow,
		newHelpLabel(i18n.ContactNotesHelp()),
	)

	// Disappearing messages (immediate write).
	dm.retentionSelection = widget.NewSelect(retentionSelections, func(sel string) {
		if dm.syncingControls {
			return
		}
		val, ok := retentionValues[sel]
		if !ok || val == dm.retention {
			return
		}
		ui.bounce.SetDMRetention(dm.user.id, val, ui.onActionError("", nil))
	})
	dm.syncingControls = true
	dm.retentionSelection.Selected = getRetentionName(dm.retention)
	dm.syncingControls = false

	// Notifications (unified Mute/Unmute row).
	dm.muteButton = widget.NewButton(i18n.ThreadActionMute(), func() {})
	dm.muteSubtitle = newHelpLabel(i18n.MuteUnmutedSubtitle())

	// Privacy overrides (immediate write).
	dm.readReceiptOverrideSelection = widget.NewSelect(ui.readReceiptOverrideSelectionOptions(), func(sel string) {
		if dm.syncingControls {
			return
		}
		if sel == defaultOn || sel == defaultOff {
			ui.bounce.SetDMReadReceiptSettings(dm.user.id, false, true, ui.onActionError("", nil))
		} else if sel == on {
			ui.bounce.SetDMReadReceiptSettings(dm.user.id, true, true, ui.onActionError("", nil))
		} else if sel == off {
			ui.bounce.SetDMReadReceiptSettings(dm.user.id, true, false, ui.onActionError("", nil))
		}
	})
	dm.refreshReadReceiptSettingSelection(ui.readReceiptOverrideSelectionOptions())

	dm.typingIndicatorOverrideSelection = widget.NewSelect(ui.typingIndicatorOverrideSelectionOptions(), func(sel string) {
		if dm.syncingControls {
			return
		}
		if sel == defaultOn || sel == defaultOff {
			ui.bounce.SetDMTypingIndicatorSettings(dm.user.id, false, true, ui.onActionError("", nil))
		} else if sel == on {
			ui.bounce.SetDMTypingIndicatorSettings(dm.user.id, true, true, ui.onActionError("", nil))
		} else if sel == off {
			ui.bounce.SetDMTypingIndicatorSettings(dm.user.id, true, false, ui.onActionError("", nil))
		}
	})
	dm.refreshTypingIndicatorSettingSelection(ui.typingIndicatorOverrideSelectionOptions())

	// Groups in common (populated in refreshDMProfileView).
	dm.groupsInCommonBox = container.NewVBox()

	// Advanced (collapsible).
	advancedDetails := container.NewVBox(
		newCopyableIDRow(i18n.ContactUserId(), dm.user.id.String(), ui.window),
	)
	if dm.user.introductionTime > 0 {
		advancedDetails.Add(widget.NewLabel(i18n.ContactIntroducedOn(formatDateOnly(dm.user.introductionTime))))
	}

	// Danger Zone actions.
	dm.hideHelpLabel = newHelpLabel(i18n.ContactHideHelp())
	dm.hideThreadButton = widget.NewButton(i18n.ThreadActionHide(), func() {
		confirmHide := dialog.NewConfirm(
			i18n.ConfirmHideTitle(),
			i18n.ConfirmHideBody(),
			func(confirmed bool) {
				if !confirmed {
					return
				}
				ui.threads.remove(dm.user.id)
				if ui.state.openDesktopThread == dm.user.id {
					ui.state.openDesktopThread = chat.NilID
					ui.containers.chat.Objects = []fyne.CanvasObject{ui.containers.defaultContainer}
					ui.containers.chat.Refresh()
				}
				if ui.state.activeThread == dm.user.id {
					ui.state.activeThread = chat.NilID
				}
				ui.containers.threads.Refresh()
				ui.refreshThreadListEmptyState()
				dm.opened = false
				ui.bounce.SetOpenDM(dm.user.id, false, ui.onActionError("", nil))
				ui.contactProfiles[dm.user.id] = dm
				ui.refreshDMProfileView(dm)
			},
			ui.window,
		)
		ui.showDialog(confirmHide, nil)
	})

	dm.showThreadButton = widget.NewButton(i18n.ContactShowChat(), func() {
		if _, ok := ui.threads.getDM(dm.user.id); !ok {
			ui.openDM(dm.user)
		}
		ui.refreshDMProfileView(dm)
	})

	clearHistoryButton := widget.NewButton(i18n.ThreadActionClearHistory(), func() {
		ui.confirmClearDMHistory(dm)
	})
	clearHistoryButton.Importance = widget.DangerImportance

	dm.blockUserButton = widget.NewButton(i18n.ThreadActionBlockUser(), func() {
		ui.confirmBlockUser(dm)
	})
	dm.blockUserButton.Importance = widget.DangerImportance

	dm.unblockUserButton = widget.NewButton(i18n.ThreadActionUnblockUser(), func() {
		ui.confirmUnblockUser(dm)
	})

	closeBar := newScreenHeader(i18n.ContactProfileTitle(), func() {
		commitNotes()
		ui.navigateBack()
	})

	editDMFeatures := container.NewVBox(
		container.NewCenter(dm.editIcon),
		dm.username,
		dm.realName,
		dm.onlineStatusLabel,
		dm.blockedBanner,
		container.NewCenter(messageBtn),
		widget.NewLabel(i18n.ContactAliasLabel()),
		dm.aliasRow.object(),
		newHelpLabel(i18n.ContactAliasHelp()),
		widget.NewSeparator(),
		notesSection,
		widget.NewSeparator(),
		newSectionHeader(i18n.SettingsDisappearing()),
		container.NewBorder(nil, nil, widget.NewLabel(i18n.ContactRetentionLabel()), dm.retentionSelection),
		newHelpLabel(i18n.ContactRetentionHelp()),
		widget.NewSeparator(),
		newSectionHeader(i18n.ContactNotifications()),
		container.NewHBox(dm.muteButton),
		dm.muteSubtitle,
		widget.NewSeparator(),
		newSectionHeader(i18n.SettingsPrivacy()),
		container.NewBorder(nil, nil, widget.NewLabel(i18n.SettingsReadReceipts()), dm.readReceiptOverrideSelection),
		newHelpLabel(i18n.ContactReadReceiptsHelp()),
		container.NewBorder(nil, nil, widget.NewLabel(i18n.SettingsTypingIndicators()), dm.typingIndicatorOverrideSelection),
		newHelpLabel(i18n.ContactTypingIndicatorsHelp()),
		widget.NewSeparator(),
		newSectionHeader(i18n.ContactGroupsInCommon()),
		dm.groupsInCommonBox,
		widget.NewSeparator(),
		widget.NewAccordion(
			&widget.AccordionItem{
				Title:  i18n.ContactAdvanced(),
				Detail: advancedDetails,
			},
		),
		widget.NewSeparator(),
		newSectionHeader(i18n.ContactDangerZone()),
		dm.hideThreadButton,
		dm.showThreadButton,
		dm.hideHelpLabel,
		clearHistoryButton,
		newHelpLabel(i18n.ContactClearHistoryHelp()),
		dm.blockUserButton,
		dm.unblockUserButton,
	)

	dm.editContainer = container.NewMax(
		container.New(
			layout.NewBorderLayout(closeBar, nil, nil, nil),
			closeBar,
			newCenteredColumnScroll(editDMFeatures),
		),
	)
}

func (ui *ui) SetDMState(userID chat.ID, state chat.DMState) {
	// Find the user and thread if it already opened
	u, ok := ui.users.get(userID)
	if !ok {
		log.WithFields(log.Fields{
			"user_id": userID,
		}).Error("cannot set state of DM for unknown user")
		return
	}
	dm, alreadyOpen := ui.threads.getDM(userID)
	if !alreadyOpen {
		if !state.Open {
			// The DM isn't opened and we've already closed it
			return
		}
	}

	fyne.DoAndWait(func() {
		if state.Open && !alreadyOpen {
			delete(ui.contactProfiles, userID)
			dm = ui.openDMView(u)
			ui.containers.threads.Refresh()
			ui.refreshThreadListEmptyState()
		} else if !state.Open && alreadyOpen {
			ui.threads.remove(dm.user.id)
			if ui.state.openDesktopThread == dm.user.id {
				ui.state.openDesktopThread = chat.NilID
				ui.containers.chat.Objects = []fyne.CanvasObject{ui.containers.defaultContainer}
				ui.containers.chat.Refresh()
			}
			if ui.state.activeThread == dm.user.id {
				ui.state.activeThread = chat.NilID
			}
			ui.containers.threads.Refresh()
			ui.refreshThreadListEmptyState()
			return
		}

		dm.notificationsMutedUntil = state.MutedUntil
		ui.setDMMutedUntilButton(dm)

		// Update retention
		dm.retention = state.Retention
		if dm.retentionSelection != nil {
			dm.syncingControls = true
			dm.retentionSelection.Selected = getRetentionName(dm.retention)
			dm.retentionSelection.Refresh()
			dm.syncingControls = false
		}

		// Update read receipt and typing indicator selections
		dm.overrideReadReceiptSetting = state.OverrideReadReceiptSetting
		dm.readReceiptsEnabled = state.ReadReceiptsEnabled
		dm.refreshReadReceiptSettingSelection(ui.readReceiptOverrideSelectionOptions())
		dm.overrideTypingIndicatorSetting = state.OverrideTypingIndicatorSetting
		dm.typingIndicatorsEnabled = state.TypingIndicatorsEnabled
		dm.refreshTypingIndicatorSettingSelection(ui.typingIndicatorOverrideSelectionOptions())
	})
}

func (ui *ui) setDMMutedUntilButton(dm *directMessage) {
	if dm.buttonData != nil {
		isNoteToSelf := ui.state.profile != nil && dm.user.id == ui.state.profile.id
		dm.buttonData.muted = !isNoteToSelf && ui.isThreadMuted(dm.notificationsMutedUntil)
	}
	ui.refreshDMHeaderSubtitle(dm)
	if dm.muteButton != nil {
		ui.configureMuteControl(dm.muteButton, dm.muteSubtitle, dm.notificationsMutedUntil, func(until int64) {
			ui.bounce.SetDMMutedUntil(dm.user.id, until, ui.onActionError("", nil))
		})
	}
	if ui.containers.threads != nil {
		ui.containers.threads.Refresh()
	}
}

func (ui *ui) DMChatHistoryCleared(udch chat.UpdateDMClearHistory) {
	dmThread, reloaded, err := ui.getOrReloadDM(udch.Thread)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"user_id": udch.Thread,
		}).Error("cannot clear history for unknown dm thread")
		return
	}
	if reloaded {
		// The DM was closed and we opened it and reloaded all of this history,
		// which would have included this update
		return
	}

	ti, err := ui.newUpdateDMClearHistory(udch)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for clearing dm history")
		return
	}

	fyne.DoAndWait(func() {
		dmThread.chatHistoryScroll().clearUnloadedUnreadBefore(udch.ClearTime)
		ui.appendThreadItem(dmThread, ti)
	})
}

func (ui *ui) DMRetentionChanged(udr chat.UpdateDMRetention) {
	dmThread, reloaded, err := ui.getOrReloadDM(udr.Thread)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"user_id": udr.Thread,
		}).Error("cannot update retention for unknown dm thread")
		return
	}
	if reloaded {
		// The DM was closed and we opened it and reloaded all of this history,
		// which would have included this update
		return
	}

	ti, err := ui.newUpdateDMRetention(udr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error creating thread item for update dm retention")
		return
	}

	fyne.DoAndWait(func() { ui.appendThreadItem(dmThread, ti) })
}

func (ui *ui) getOrReloadDM(id chat.ID) (*directMessage, bool, error) {
	dm, ok := ui.threads.getDM(id)
	if !ok {
		u, ok := ui.users.get(id)
		if !ok {
			return nil, false, errUnknownUser
		}
		fyne.DoAndWait(func() { ui.openDM(u) })
		dm, ok = ui.threads.getDM(id)
		if !ok {
			return nil, false, errUnknownUser
		}
	}

	return dm, false, nil
}

// openDM opens the DM view immediately so clicks feel responsive, then tells the engine to mark it open
// (which emits DMHistory to populate the thread in place).
func (ui *ui) openDM(u *user) *directMessage {
	dm := ui.openDMView(u)
	ui.bounce.SetOpenDM(u.id, true, chat.NilID)
	return dm
}

func (ui *ui) openDMView(u *user) *directMessage {
	if dm, ok := ui.threads.getDM(u.id); ok {
		return dm
	}
	ui.NewDirectMessage(chat.User{
		ID:               u.id,
		Name:             u.name,
		Images:           u.images,
		IntroductionTime: u.introductionTime,
		Alias:            u.alias,
		Notes:            u.notes,
		Blocked:          u.blocked,
	})
	dm, ok := ui.threads.getDM(u.id)
	if !ok {
		log.Fatal("DM doesn't exist immediately after creation")
	}
	ui.containers.threads.Refresh()
	return dm
}

func (ui *ui) applyDMHistory(userID chat.ID, state chat.InitialState) {
	fyne.DoAndWait(func() {
		dm, ok := ui.threads.getDM(userID)
		if !ok {
			if len(state.Users) == 1 {
				ui.NewDirectMessage(state.Users[0])
				dm, ok = ui.threads.getDM(userID)
			}
			if !ok {
				if u, exists := ui.users.get(userID); exists {
					dm = ui.openDMView(u)
				} else {
					log.WithFields(log.Fields{"user_id": userID}).Error("DMHistory received for unknown user")
					return
				}
			}
		}

		tis := []*threadItem{}
		for _, m := range state.DirectMessages {
			dmti, err := ui.newDirectMessage(m)
			if err != nil {
				log.Error(err.Error())
			} else {
				tis = append(tis, dmti)
			}
		}
		for _, udmr := range state.UpdateDMRetentions {
			udmrItem, err := ui.newUpdateDMRetention(udmr)
			if err != nil {
				log.Error(err.Error())
			} else {
				tis = append(tis, udmrItem)
			}
		}
		for _, udmch := range state.UpdateDMClearHistories {
			udmchItem, err := ui.newUpdateDMClearHistory(udmch)
			if err != nil {
				log.Error(err.Error())
			} else {
				tis = append(tis, udmchItem)
			}
		}
		for _, uuun := range state.UpdateUserUpdateNames {
			uuunItem, err := ui.userChangedName(uuun.ID, uuun.User, uuun.OldName, uuun.Name, uuun.Timestamp)
			if err != nil {
				log.Error(err.Error())
			} else {
				tis = append(tis, uuunItem)
			}
		}
		for _, uuui := range state.UpdateUserUpdateImages {
			uuuiItem, err := ui.userChangedImage(uuui.ID, uuui.User, uuui.Timestamp)
			if err != nil {
				log.Error(err.Error())
			} else {
				tis = append(tis, uuuiItem)
			}
		}
		ui.populateInitialItems(dm, tis)
		for _, ts := range state.ThreadStates {
			if ts.Thread == userID && !ts.IsGroup {
				dm.chatHistoryScroll().applyThreadState(ts)
				break
			}
		}
		if ui.isActive(dm) {
			dm.chatHistoryScroll().maybePrefetchOnOpen()
		}
		ui.containers.threads.Refresh()
		for _, fp := range state.FileProgress {
			ui.FileDownloadProgress(fp.ID, fp.Progress)
		}
		for _, d := range state.Drafts {
			ui.UpdateDraft(d)
		}
	})
}
