package fyneui

import (
	"errors"
	"time"

	"fyne.io/fyne/v2"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
)

func deletedUserFallback() *user {
	return makeUser(chat.User{ID: chat.NilID, Name: i18n.ConvSysSomeone()})
}

func (ui *ui) targetName(userID chat.ID, fallback string) string {
	if userID == ui.state.profile.id {
		return i18n.ConvSysYouObject()
	}
	if u, ok := ui.users.get(userID); ok {
		return u.getDisplayName()
	}
	if fallback != "" {
		return fallback
	}
	return i18n.ConvSysSomeone()
}

func attachmentPreviewSummary(images, files int) string {
	switch {
	case images > 0 && files > 0:
		return i18n.NotificationAttachmentMixed()
	case images > 0:
		return i18n.NotificationAttachmentPhoto(images)
	case files > 0:
		return i18n.NotificationAttachmentFile(files)
	default:
		return ""
	}
}

var errUnknownThread = errors.New("unknown thread")
var errUnknownActor = errors.New("unknown actor")
var errUnknownUser = errors.New("unknown user")

type threadable interface {
	getID() chat.ID
	isSeen() bool
	markSeen()
	countsAsUnread() bool
	getType() string
	getState() int
	setState(int)
	getAuthor() chat.ID
	getTimestamp() int64
	getSavedAt() int64
	populateTemplate(fyne.CanvasObject)
}

type chatBubbleData struct {
	id               chat.ID
	frameType        string
	author           chat.ID
	iconImages       []chat.ID
	username         string
	initials         string
	text             string
	imageAttachments []*chat.ImageAttachment
	fileAttachments  []*chat.FileAttachment
	outgoing         bool
	direct           bool
	writtenAt        int64
	savedAt          int64
	expiresAt        int64
	seen             bool
	state            int
	mergeMode        int
	imageDisplay     func([]*chat.ImageAttachment, int)
}

func (cbd *chatBubbleData) getID() chat.ID {
	return cbd.id
}

func (cbd *chatBubbleData) isSeen() bool {
	return cbd.seen
}

func (cbd *chatBubbleData) markSeen() {
	cbd.seen = true
}

func (cbd *chatBubbleData) countsAsUnread() bool {
	return true
}

func (cbd *chatBubbleData) getType() string {
	return cbd.frameType
}

func (cbd *chatBubbleData) getState() int {
	return cbd.state
}

func (cbd *chatBubbleData) getAuthor() chat.ID {
	return cbd.author
}

func (cbd *chatBubbleData) getTimestamp() int64 {
	return cbd.writtenAt
}

func (cbd *chatBubbleData) getSavedAt() int64 {
	return cbd.savedAt
}

func (cbd *chatBubbleData) setState(state int) {
	cbd.state = state
}

func (cbd *chatBubbleData) populateTemplate(obj fyne.CanvasObject) {
	obj.(*fyne.Container).Objects[0].(*chatBubble).setData(cbd)
	obj.(*fyne.Container).Objects[0].(*chatBubble).Show()
	obj.(*fyne.Container).Objects[1].(*statusChange).Hide()
}

type statusChangeData struct {
	id           chat.ID
	frameType    string
	author       chat.ID
	timestamp    int64
	changeString string
	seen         bool
}

func (scd *statusChangeData) getID() chat.ID {
	return scd.id
}

func (scd *statusChangeData) isSeen() bool {
	return scd.seen
}

func (scd *statusChangeData) markSeen() {
	scd.seen = true
}

func (scd *statusChangeData) countsAsUnread() bool {
	return false
}

func (scd *statusChangeData) getType() string {
	return scd.frameType
}

func (scd *statusChangeData) getState() int {
	return statePending //TODO
}

func (scd *statusChangeData) setState(state int) {
	return
}

func (scd *statusChangeData) getAuthor() chat.ID {
	return scd.author
}

func (scd *statusChangeData) getTimestamp() int64 {
	return scd.timestamp
}

func (scd *statusChangeData) getSavedAt() int64 {
	return 0
}

func (scd *statusChangeData) populateTemplate(obj fyne.CanvasObject) {
	obj.(*fyne.Container).Objects[1].(*statusChange).setData(scd.id, scd.timestamp, scd.changeString)
	obj.(*fyne.Container).Objects[1].(*statusChange).Show()
	obj.(*fyne.Container).Objects[0].(*chatBubble).Hide()
}

type threadItem struct {
	id             chat.ID
	widgetData     threadable
	setButtonData  func(*threadButtonData)
	timestamp      int64
	dontBumpThread bool
}

type threadItems []*threadItem

func (tis threadItems) Len() int {
	return len(tis)
}
func (tis threadItems) Swap(i, j int) {
	tis[i], tis[j] = tis[j], tis[i]
}
func (tis threadItems) Less(i, j int) bool {
	if tis[i].timestamp != tis[j].timestamp {
		return tis[i].timestamp < tis[j].timestamp
	}
	si, sj := int64(0), int64(0)
	if tis[i].widgetData != nil {
		si = tis[i].widgetData.getSavedAt()
	}
	if tis[j].widgetData != nil {
		sj = tis[j].widgetData.getSavedAt()
	}
	if si != sj {
		return si < sj
	}
	return tis[i].id.String() < tis[j].id.String()
}

func (ui *ui) newUpdateGroupName(ugn chat.UpdateGroupName) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugn.ID,
		ugn.Thread,
		ugn.Actor,
		chat.TypeUpdateGroup,
		func(actor string) string { return i18n.ConvSysGroupRenamed(actor, ugn.Name) },
		ugn.Timestamp,
		ugn.Seen,
	)
}

func (ui *ui) newUpdateGroupRetention(ugr chat.UpdateGroupRetention) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugr.ID,
		ugr.Thread,
		ugr.Actor,
		chat.TypeUpdateGroup,
		func(actor string) string {
			if ugr.Retention == 0 {
				return i18n.ConvSysRetentionOff(actor)
			}
			return i18n.ConvSysRetentionSet(actor, getRetentionName(ugr.Retention))
		},
		ugr.Timestamp,
		ugr.Seen,
	)
}

func (ui *ui) newUpdateGroupInviteUser(ugiu chat.UpdateGroupInviteUser) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugiu.ID,
		ugiu.Thread,
		ugiu.Actor,
		chat.TypeUpdateGroup,
		func(actor string) string {
			return i18n.ConvSysUserInvited(actor, ui.targetName(ugiu.User.ID, ugiu.User.Name))
		},
		ugiu.Timestamp,
		ugiu.Seen,
	)
}

func (ui *ui) newUpdateGroupRemoveUser(ugru chat.UpdateGroupRemoveUser) (*threadItem, error) {
	removedUser, ok := ui.users.get(ugru.User)
	if !ok {
		return &threadItem{}, errUnknownUser
	}

	if ugru.User == ugru.Actor {
		return ui.newStatusChangeThreadItem(
			ugru.ID,
			ugru.Thread,
			ugru.Actor,
			chat.TypeUpdateGroup,
			i18n.ConvSysUserLeft,
			ugru.Timestamp,
			ugru.Seen,
		)
	}

	return ui.newStatusChangeThreadItem(
		ugru.ID,
		ugru.Thread,
		ugru.Actor,
		chat.TypeUpdateGroup,
		func(actor string) string {
			return i18n.ConvSysUserRemoved(actor, ui.targetName(ugru.User, removedUser.getDisplayName()))
		},
		ugru.Timestamp,
		ugru.Seen,
	)
}

func (ui *ui) newUpdateGroupClearHistory(ugch chat.UpdateGroupClearHistory) (*threadItem, error) {
	ti, err := ui.newStatusChangeThreadItem(
		ugch.ID,
		ugch.Thread,
		ugch.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysHistoryCleared,
		ugch.Timestamp,
		ugch.Seen,
	)
	ti.timestamp = ugch.ClearTime
	return ti, err
}

func (ui *ui) newGroupMessage(gm chat.GroupMessage) (*threadItem, error) {
	g, exists := ui.threads.getGroup(gm.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"group_id": gm.Thread,
		}).Error("group does not exist on message receive, ignoring the message")
		return &threadItem{}, errUnknownThread
	}

	u, exists := ui.users.get(gm.Author)
	if !exists {
		u = deletedUserFallback()
		// TODO: make sure to make this unique with a text color for deleted users
	}

	outgoing := gm.Author == ui.state.profile.id
	username := u.getDisplayName()
	if outgoing {
		username = i18n.ConvSysYou()
	}

	state := statePending
	if gm.Undeliverable {
		state = stateError
	}
	for _, id := range gm.DeliveredTo {
		if id == ui.state.profile.id {
			if state == statePending {
				state = stateSynced
			}
		} else {
			state = stateDelivered
		}
	}
	for _, rr := range gm.ReadReceipts {
		if rr.Actor != ui.state.profile.id {
			state = stateRead
			break
		}
	}
	imageAttachments := []*chat.ImageAttachment{}
	for i := 0; i < len(gm.ImageAttachments); i++ {
		imageAttachments = append(imageAttachments, &gm.ImageAttachments[i])
	}
	fileAttachments := []*chat.FileAttachment{}
	for i := 0; i < len(gm.FileAttachments); i++ {
		fileAttachments = append(fileAttachments, &gm.FileAttachments[i])
	}
	return &threadItem{
		id: gm.ID,
		widgetData: &chatBubbleData{
			id:               gm.ID,
			frameType:        chat.TypeGroupMessage,
			author:           gm.Author,
			iconImages:       u.images,
			username:         username,
			initials:         u.initials,
			text:             gm.Text,
			imageAttachments: imageAttachments,
			fileAttachments:  fileAttachments,
			outgoing:         outgoing,
			direct:           false,
			writtenAt:        gm.WrittenAt,
			savedAt:          gm.SavedAt,
			expiresAt:        gm.ExpiresAt,
			seen:             gm.Seen,
			state:            state,
			mergeMode:        mergeModeStandalone,
			imageDisplay:     ui.showImageViewer,
		}, // TODO: add SavedAt and show a difference if it's large
		setButtonData: func(tbd *threadButtonData) {
			displayName := u.getDisplayName()
			mine := gm.Author == ui.state.profile.id
			if mine {
				displayName = i18n.ConvSysYou()
			}
			if len(gm.Text) == 0 {
				tbd.setLastAction(i18n.NotificationGroupMessage(displayName, attachmentPreviewSummary(len(gm.ImageAttachments), len(gm.FileAttachments))), mine)
			} else {
				tbd.setLastMessage(displayName, gm.Text, mine)
			}
			tbd.setLastMessageTime(time.Unix(gm.WrittenAt, 0))
			g.setLastMessageTime(gm.WrittenAt)
			g.chatHistoryScroll().Refresh()
			if outgoing {
				tbd.setShowLastMessageState(state)
			} else {
				tbd.hideLastMessageState()
			}
		},
		timestamp: gm.WrittenAt, // TODO: SavedAt would be more consistent across restarts but causes inconsistencies when re-adding to a group, as it gets reset
	}, nil
}

func (ui *ui) newDirectMessage(dm chat.DirectMessage) (*threadItem, error) {
	dmThread, exists := ui.threads.getDM(dm.Thread)
	if !exists {
		log.WithFields(log.Fields{
			"user_id": dm.Thread,
		}).Error("dm thread does not exist on message receive, ignoring the message")
		return &threadItem{}, errUnknownThread
	}

	u, exists := ui.users.get(dm.Author)
	if !exists {
		log.WithFields(log.Fields{
			"user_id": dm.Author,
		}).Error("received a direct message from user ID not known to UI")
		return &threadItem{}, errUnknownUser
	}

	outgoing := dm.Author == ui.state.profile.id
	username := u.getDisplayName()
	if outgoing {
		username = i18n.ConvSysYou()
	}

	state := statePending
	if dm.Undeliverable {
		state = stateError
	}
	for _, id := range dm.DeliveredTo {
		if id == ui.state.profile.id {
			if state == statePending {
				state = stateSynced
			}
		} else {
			state = stateDelivered
		}
	}
	for _, rr := range dm.ReadReceipts {
		if rr.Actor != ui.state.profile.id {
			state = stateRead
			break
		}
	}
	imageAttachments := []*chat.ImageAttachment{}
	for i := 0; i < len(dm.ImageAttachments); i++ {
		imageAttachments = append(imageAttachments, &dm.ImageAttachments[i])
	}
	fileAttachments := []*chat.FileAttachment{}
	for i := 0; i < len(dm.FileAttachments); i++ {
		fileAttachments = append(fileAttachments, &dm.FileAttachments[i])
	}
	return &threadItem{
		id: dm.ID,
		widgetData: &chatBubbleData{
			id:               dm.ID,
			frameType:        chat.TypeDirectMessage,
			author:           dm.Author,
			username:         username,
			initials:         u.initials,
			text:             dm.Text,
			imageAttachments: imageAttachments,
			fileAttachments:  fileAttachments,
			outgoing:         outgoing,
			direct:           true,
			writtenAt:        dm.WrittenAt,
			savedAt:          dm.SavedAt,
			expiresAt:        dm.ExpiresAt,
			seen:             dm.Seen,
			state:            state,
			mergeMode:        mergeModeStandalone,
			imageDisplay:     ui.showImageViewer,
		}, // TODO: add SavedAt and show a difference if it's large
		setButtonData: func(tbd *threadButtonData) {
			displayName := u.getDisplayName()
			mine := dm.Author == ui.state.profile.id
			if mine {
				displayName = i18n.ConvSysYou()
			}
			if len(dm.Text) == 0 {
				tbd.setLastAction(i18n.NotificationGroupMessage(displayName, attachmentPreviewSummary(len(dm.ImageAttachments), len(dm.FileAttachments))), mine)
			} else {
				tbd.setLastMessage(displayName, dm.Text, mine)
			}
			tbd.setLastMessageTime(time.Unix(dm.WrittenAt, 0))
			dmThread.setLastMessageTime(dm.WrittenAt)
			dmThread.chatHistoryScroll().Refresh()
			if outgoing {
				tbd.setShowLastMessageState(state)
			} else {
				tbd.hideLastMessageState()
			}
		},
		timestamp: dm.WrittenAt, // TODO: SavedAt would be more consistent across restarts but causes inconsistencies when re-adding to a group, as it gets reset
	}, nil
}

func (ui *ui) newUpdateDMRetention(udmr chat.UpdateDMRetention) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		udmr.ID,
		udmr.Thread,
		udmr.Actor,
		chat.TypeUpdateDM,
		func(actor string) string {
			if udmr.Retention == 0 {
				return i18n.ConvSysRetentionOff(actor)
			}
			return i18n.ConvSysRetentionSet(actor, getRetentionName(udmr.Retention))
		},
		udmr.Timestamp,
		udmr.Seen,
	)
}

func (ui *ui) newUpdateDMClearHistory(udmch chat.UpdateDMClearHistory) (*threadItem, error) {
	ti, err := ui.newStatusChangeThreadItem(
		udmch.ID,
		udmch.Thread,
		udmch.Actor,
		chat.TypeUpdateDM,
		i18n.ConvSysHistoryCleared,
		udmch.Timestamp,
		udmch.Seen,
	)
	ti.timestamp = udmch.ClearTime
	return ti, err
}

func (ui *ui) newUpdateGroupAdminPromoted(ugap chat.UpdateGroupAdminPromoted) (*threadItem, error) {
	newAdmin, ok := ui.users.get(ugap.UserID)
	if !ok {
		return &threadItem{}, errUnknownUser
	}

	return ui.newStatusChangeThreadItem(
		ugap.ID,
		ugap.Thread,
		ugap.Actor,
		chat.TypeUpdateGroup,
		func(actor string) string {
			return i18n.ConvSysAdminPromoted(actor, ui.targetName(ugap.UserID, newAdmin.getDisplayName()))
		},
		ugap.Timestamp,
		ugap.Seen,
	)
}

func (ui *ui) newUpdateGroupAdminDemoted(ugad chat.UpdateGroupAdminDemoted) (*threadItem, error) {
	oldAdmin, ok := ui.users.get(ugad.UserID)
	if !ok {
		return &threadItem{}, errUnknownUser
	}

	return ui.newStatusChangeThreadItem(
		ugad.ID,
		ugad.Thread,
		ugad.Actor,
		chat.TypeUpdateGroup,
		func(actor string) string {
			return i18n.ConvSysAdminDemoted(actor, ui.targetName(ugad.UserID, oldAdmin.getDisplayName()))
		},
		ugad.Timestamp,
		ugad.Seen,
	)
}

func (ui *ui) newUpdateGroupUserManagementRestricted(ugumr chat.UpdateGroupUserManagementRestricted) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugumr.ID,
		ugumr.Thread,
		ugumr.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysUserManagementRestricted,
		ugumr.Timestamp,
		ugumr.Seen,
	)
}

func (ui *ui) newUpdateGroupUserManagementUnrestricted(ugumu chat.UpdateGroupUserManagementUnrestricted) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugumu.ID,
		ugumu.Thread,
		ugumu.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysUserManagementUnrestricted,
		ugumu.Timestamp,
		ugumu.Seen,
	)
}

func (ui *ui) newUpdateGroupEditsRestricted(uger chat.UpdateGroupEditsRestricted) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		uger.ID,
		uger.Thread,
		uger.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysGroupEditsRestricted,
		uger.Timestamp,
		uger.Seen,
	)
}

func (ui *ui) newUpdateGroupEditsUnrestricted(ugeu chat.UpdateGroupEditsUnrestricted) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugeu.ID,
		ugeu.Thread,
		ugeu.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysGroupEditsUnrestricted,
		ugeu.Timestamp,
		ugeu.Seen,
	)
}

func (ui *ui) newUpdateGroupPostingRestricted(ugpr chat.UpdateGroupPostingRestricted) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugpr.ID,
		ugpr.Thread,
		ugpr.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysPostingRestricted,
		ugpr.Timestamp,
		ugpr.Seen,
	)
}

func (ui *ui) newUpdateGroupPostingUnrestricted(ugpu chat.UpdateGroupPostingUnrestricted) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugpu.ID,
		ugpu.Thread,
		ugpu.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysPostingUnrestricted,
		ugpu.Timestamp,
		ugpu.Seen,
	)
}

func (ui *ui) newUpdateGroupUserBlocked(ubg chat.UserBlockedGroup) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ubg.ID,
		ubg.Thread,
		ubg.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysUserBlockedGroup,
		ubg.Timestamp,
		ubg.Seen,
	)
}

func (ui *ui) newUpdateGroupUserChangedGroupImage(ugci chat.UpdateGroupUserChangedGroupImage) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugci.ID,
		ugci.Thread,
		ugci.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysGroupImageChanged,
		ugci.Timestamp,
		ugci.Seen,
	)
}

func (ui *ui) newGroupCreated(id, groupID, actorID chat.ID, timestamp int64) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		id,
		groupID,
		actorID,
		chat.TypeGroupCreation,
		i18n.ConvSysGroupCreated,
		timestamp,
		true,
	)
}

func (ui *ui) userChangedName(id, userID chat.ID, oldName, newName string, timestamp int64) (*threadItem, error) {
	user, ok := ui.users.get(userID)
	if !ok {
		return &threadItem{}, errUnknownActor
	}

	changeString := i18n.ConvSysUserRenamed(oldName, newName)
	if user.id == ui.state.profile.id {
		changeString = i18n.ConvSysUserRenamedSelf(newName)
	}

	return &threadItem{
		id: id,
		widgetData: &statusChangeData{
			id:           id,
			frameType:    chat.TypeUpdateUser,
			author:       userID,
			timestamp:    timestamp,
			changeString: changeString,
			seen:         true,
		},
		setButtonData:  nil,
		timestamp:      timestamp,
		dontBumpThread: true,
	}, nil
}

func (ui *ui) userChangedImage(id, userID chat.ID, timestamp int64) (*threadItem, error) {
	user, ok := ui.users.get(userID)
	if !ok {
		return &threadItem{}, errUnknownActor
	}

	changeString := i18n.ConvSysUserImageChanged(user.getDisplayName())
	if user.id == ui.state.profile.id {
		changeString = i18n.ConvSysUserImageChangedSelf()
	}

	return &threadItem{
		id: id,
		widgetData: &statusChangeData{
			id:           id,
			frameType:    chat.TypeUpdateUser,
			author:       userID,
			timestamp:    timestamp,
			changeString: changeString,
			seen:         true,
		},
		setButtonData:  nil,
		timestamp:      timestamp,
		dontBumpThread: true,
	}, nil
}

func (ui *ui) newUpdateGroupInviteRevoked(ugir chat.UpdateGroupInviteRevoked) (*threadItem, error) {
	oldInvite, ok := ui.users.get(ugir.UserID)
	if !ok {
		return &threadItem{}, errUnknownUser
	}

	return ui.newStatusChangeThreadItem(
		ugir.ID,
		ugir.Thread,
		ugir.Actor,
		chat.TypeUpdateGroup,
		func(actor string) string {
			return i18n.ConvSysInviteRevoked(actor, ui.targetName(ugir.UserID, oldInvite.getDisplayName()))
		},
		ugir.Timestamp,
		ugir.Seen,
	)
}

func (ui *ui) newUpdateGroupInviteAccepted(ugia chat.UpdateGroupInviteAccepted) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugia.ID,
		ugia.Thread,
		ugia.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysInviteAccepted,
		ugia.Timestamp,
		ugia.Seen,
	)
}

func (ui *ui) newUpdateGroupInviteRejected(ugir chat.UpdateGroupInviteRejected) (*threadItem, error) {
	return ui.newStatusChangeThreadItem(
		ugir.ID,
		ugir.Thread,
		ugir.Actor,
		chat.TypeUpdateGroup,
		i18n.ConvSysInviteRejected,
		ugir.Timestamp,
		ugir.Seen,
	)
}

func (ui *ui) newStatusChangeThreadItem(id, threadID, actorID chat.ID, frameType string, format func(actor string) string, timestamp int64, seen bool) (*threadItem, error) {
	t, ok := ui.threads.get(threadID)
	if !ok {
		log.WithFields(log.Fields{
			"thread_id": threadID,
		}).Error("thread not found for status change thread item")
		return &threadItem{}, errUnknownThread
	}

	actor, ok := ui.users.get(actorID)
	if !ok {
		return &threadItem{}, errUnknownActor
	}
	actorName := actor.getDisplayName()
	if actorID == ui.state.profile.id {
		actorName = i18n.ConvSysYou()
	}

	changeString := format(actorName)

	return &threadItem{
		id: id,
		widgetData: &statusChangeData{
			id:           id,
			frameType:    frameType,
			author:       actorID,
			timestamp:    timestamp,
			changeString: changeString,
			seen:         seen,
		},
		setButtonData: func(tbd *threadButtonData) {
			tbd.setLastAction(changeString, false)
			tbd.setLastMessageTime(time.Unix(timestamp, 0))
			t.setLastMessageTime(timestamp)
			t.chatHistoryScroll().Refresh()
		},
		timestamp: timestamp,
	}, nil
}
