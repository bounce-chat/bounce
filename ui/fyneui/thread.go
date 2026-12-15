package fyneui

import (
	"math"
	"sort"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
)

type thread interface {
	getID() chat.ID
	getName() string
	getView() *fyne.Container
	getEntry() *threadEntry
	chatHistoryScroll() *chatHistory
	getButtonData() *threadButtonData
	getTypingIndicator() *typingIndicator
	getLastMessageTime() int64
	setLastMessageTime(int64)
	refreshReadReceiptSettingSelection([]string)
	refreshTypingIndicatorSettingSelection([]string)
	getEditIcon() *defaultImage
	getHeaderIcon() *defaultImage
	setOpened()
	hasBeenOpened() bool
	getLastOpenTime() int64
	hasDraft() bool
}

//
// Threads should be sorted by the timestamp of the last message sent or received.
// This type allows for use of the sort.Sort function by implementing sort.Interface.
//

type sortableThreads []thread

func (threads sortableThreads) Len() int {
	return len(threads)
}
func (threads sortableThreads) Swap(i, j int) {
	threads[i], threads[j] = threads[j], threads[i]
}
func (threads sortableThreads) Less(i, j int) bool {
	iTime := threads[i].getLastMessageTime()
	jTime := threads[j].getLastMessageTime()

	if threads[i].hasDraft() && threads[i].getLastOpenTime() > iTime {
		iTime = threads[i].getLastOpenTime()
	}

	if threads[j].hasDraft() && threads[j].getLastOpenTime() > jTime {
		jTime = threads[j].getLastOpenTime()
	}

	// Reverse order, highest timestamp on top; deterministic tie-breakers so equal timestamps never shuffle
	if iTime != jTime {
		return iTime > jTime
	}
	iName := strings.ToLower(threads[i].getName())
	jName := strings.ToLower(threads[j].getName())
	if iName != jName {
		return iName < jName
	}
	return threads[i].getID().String() < threads[j].getID().String()
}

func (ui *ui) populateInitialItems(t thread, items threadItems) {
	sort.Sort(items)

	widgetData := []threadable{}
	for _, item := range items {
		ui.threads.associate(t, item.id)
		widgetData = append(widgetData, item.widgetData)
	}
	t.chatHistoryScroll().setItems(widgetData, chatContainerSizeAtStartup())

	for i := len(items) - 1; i >= 0; i-- {
		lastItem := items[i]
		if lastItem.setButtonData == nil {
			continue
		} else {
			lastItem.setButtonData(t.getButtonData())
			break
		}
	}

	t.chatHistoryScroll().scrollToLastRead()
	t.chatHistoryScroll().updateUnreadCounter()
}

func (ui *ui) appendThreadItem(t thread, ti *threadItem) {
	// Determine if we are already scrolled down to the bottom of this thread before appending
	autoscroll := false
	location := t.chatHistoryScroll().GetScrollOffset()
	height := t.chatHistoryScroll().contentHeight() - t.chatHistoryScroll().Size().Height
	if height == location && ui.state.focused {
		autoscroll = true
	}

	// Determine if the thread item we are adding will be the latest item in the thread
	appendingToEnd := ti.timestamp >= t.chatHistoryScroll().headTimestamp()

	// Add this thread item to the chat history
	t.chatHistoryScroll().insertItem(ti.widgetData, appendingToEnd)

	// Keep track of which threads have which items
	ui.threads.associate(t, ti.id)

	// Update the thread button if this is the latest message
	if ti.setButtonData != nil && ti.timestamp > t.getLastMessageTime() { // TODO: same as appendingToEnd?
		ti.setButtonData(t.getButtonData())
	}

	// Keep the thread scrolled down, if it is open and was already scrolled down
	if autoscroll && ui.isActive(t) && appendingToEnd {
		t.chatHistoryScroll().ScrollToBottom()
	} else {
		t.chatHistoryScroll().displayJumpToBottomIfNeeded()
	}

	// Update the latest time of this thread and update the thread order
	if !ti.dontBumpThread && appendingToEnd {
		t.setLastMessageTime(ti.timestamp)
		ui.containers.threads.Refresh()
	}
}

// A user has synced up with us after coming online and delivered the following messages
// and read receipts in bulk.  Load them all in without needing to refresh or notify, then
// update the UI all at once and send one notification per thread.
func (ui *ui) CatchUpMessages(bu chat.BulkUpdate, initialSync bool) {
	seen := map[chat.ID]bool{}
	for _, seenID := range bu.Seen {
		seen[seenID] = true
	}

	for groupID, gms := range bu.GroupMessages {
		g, ok := ui.threads.getGroup(groupID)
		if !ok {
			log.WithFields(log.Fields{
				"group_id": groupID,
			}).Error("group not found during bulk update")
			continue
		}

		items := threadItems{}
		allSeen := true
		for _, gm := range gms {
			ti, err := ui.newGroupMessage(gm)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error creating thread item for group message")
				continue
			}
			if !ui.prepareCaughtUpItem(ti, gm.ID, gm.Author, bu, seen) {
				allSeen = false
			}
			items = append(items, ti)
		}
		ui.showCaughtUpItems(g, items, allSeen, initialSync)
	}

	for userID, dms := range bu.DirectMessages {
		t, ok := ui.threads.getDM(userID)
		if !ok {
			if !initialSync {
				if u, exists := ui.users.get(userID); exists {
					fyne.DoAndWait(func() {
						t = ui.openDMView(u)
						ui.bounce.SetOpenDM(userID, true, ui.onActionError("", nil))
						ui.refreshThreadListEmptyState()
					})
					ok = t != nil
				}
			}
			if !ok {
				log.WithFields(log.Fields{
					"user_id": userID,
				}).Debug("open direct message thread not found during bulk update")
				continue
			}
		}

		items := threadItems{}
		allSeen := true
		for _, dm := range dms {
			ti, err := ui.newDirectMessage(dm)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error creating thread item for direct message")
				continue
			}
			if !ui.prepareCaughtUpItem(ti, dm.ID, dm.Author, bu, seen) {
				allSeen = false
			}
			items = append(items, ti)
		}
		ui.showCaughtUpItems(t, items, allSeen, initialSync)
	}

	for _, rrs := range bu.ReadReceipts {
		for _, rr := range rrs {
			ui.ReceivedReadReceipt(rr)
		}
	}

	fyne.Do(func() { ui.containers.threads.Refresh() })
}

// prepareCaughtUpItem marks a caught up item as seen when the sync said it was, and as read when a read receipt for
// it arrived in the same catch up, consuming that receipt.  It reports whether the item was seen.
func (ui *ui) prepareCaughtUpItem(ti *threadItem, id, author chat.ID, bu chat.BulkUpdate, seen map[chat.ID]bool) bool {
	if seen[id] {
		ti.widgetData.markSeen()
	}
	for _, rr := range bu.ReadReceipts[id] {
		if rr.Actor == ui.state.profile.id && author == ui.state.profile.id {
			continue
		}
		ti.widgetData.setState(stateRead)
		delete(bu.ReadReceipts, id)
		break
	}
	return seen[id]
}

// showCaughtUpItems places a thread's caught up items into its history in timestamp order, in one pass on the UI
// thread.  A catch up arrives in the order the other device saved its frames, which is not the order they were
// written when an older message reached it late, so each item is placed against the head the one before it left,
// and the thread button shows the latest message rather than the last one received.  Each item is claimed by its
// thread only once it is in the message store, so a lookup by thread never finds an item the store does not have.
func (ui *ui) showCaughtUpItems(t thread, items threadItems, allSeen, initialSync bool) {
	sort.Stable(items)
	fyne.DoAndWait(func() {
		var latest *threadItem
		for _, ti := range items {
			// An item written in the same second as the head goes after it, keeping the order they were sorted in
			appendingToEnd := ti.timestamp >= t.chatHistoryScroll().headTimestamp()
			t.chatHistoryScroll().insertItem(ti.widgetData, appendingToEnd)
			ui.threads.associate(t, ti.id)
			if ti.setButtonData != nil {
				latest = ti
			}
		}

		if latest != nil && (initialSync || latest.timestamp > t.getLastMessageTime()) {
			t.setLastMessageTime(latest.timestamp)
			latest.setButtonData(t.getButtonData())
			if latest.widgetData.getAuthor() == ui.state.profile.id {
				t.getButtonData().setShowLastMessageState(latest.widgetData.getState())
			}
		}

		if !allSeen {
			t.chatHistoryScroll().scrollToLastRead()
			t.chatHistoryScroll().displayJumpToBottomIfNeeded()
		}
		t.chatHistoryScroll().Refresh()
	})
}

func (ui *ui) MarkMessageUndeliverable(id chat.ID) {
	item, ok := ui.messages.get(id)
	if !ok {
		log.WithFields(log.Fields{
			"id": id,
		}).Warn("item not found during attempt to mark item as undeliverable")
		return
	}

	item.setState(stateError)

	t, ok := ui.threads.withItem(id)
	if !ok {
		log.WithFields(log.Fields{
			"message_id": id,
		}).Warn("attempt to mark message as undeliverable that was not found in any thread")
		return
	}

	fyne.DoAndWait(func() {
		t.chatHistoryScroll().Refresh()
		ui.containers.threads.Refresh()
	})
}

func (ui *ui) MessageSeen(id chat.ID) {
	item, ok := ui.messages.get(id)
	if !ok {
		log.WithFields(log.Fields{
			"id": id,
		}).Warn("item not found during attempt to mark item as seen")
		return
	}

	t, ok := ui.threads.withItem(id)
	if !ok {
		log.WithFields(log.Fields{
			"message_id": id,
		}).Warn("marked message as seen that was not found in any thread")
		return
	}

	if !item.isSeen() {
		item.markSeen()
		if item.countsAsUnread() && item.getAuthor() != ui.state.profile.id {
			fyne.DoAndWait(func() {
				if t.chatHistoryScroll().unread > 0 {
					t.chatHistoryScroll().unread -= 1
				}
				t.chatHistoryScroll().updateUnreadCounter()
				t.chatHistoryScroll().Refresh()
				ui.containers.threads.Refresh()
			})
		}
	}

	if !t.hasBeenOpened() {
		fyne.DoAndWait(func() { t.chatHistoryScroll().scrollToLastRead() })
	}

}

func (ui *ui) MessageDelivered(messageID, userID chat.ID) {
	item, ok := ui.messages.get(messageID)
	if !ok {
		log.WithFields(log.Fields{
			"id": messageID,
		}).Warn("item not found during attempt to mark item as delivered")
		return
	}

	t, ok := ui.threads.withItem(messageID)
	if !ok {
		log.WithFields(log.Fields{
			"message_id": messageID,
		}).Warn("attempt to mark message as delivered that was not found in any thread")
		return
	}

	currentState := item.getState()
	if currentState == stateRead || currentState == stateDelivered {
		return
	}
	if userID == ui.state.profile.id {
		if currentState == statePending {
			item.setState(stateSynced)
			if item.getAuthor() == ui.state.profile.id && t.chatHistoryScroll().isLastItem(messageID) {
				fyne.DoAndWait(func() {
					t.getButtonData().setShowLastMessageState(stateSynced)
					t.chatHistoryScroll().Refresh()
					ui.containers.threads.Refresh()
				})
			}
		}
	} else {
		item.setState(stateDelivered)
		if item.getAuthor() == ui.state.profile.id && t.chatHistoryScroll().isLastItem(messageID) {
			fyne.DoAndWait(func() {
				t.getButtonData().setShowLastMessageState(stateDelivered)
				t.chatHistoryScroll().Refresh()
				ui.containers.threads.Refresh()
			})
		}
	}
}

func (ui *ui) ReceivedReadReceipt(rr chat.ReadReceipt) {
	if rr.Actor == ui.state.profile.id {
		return
	}

	item, ok := ui.messages.get(rr.Target)
	if !ok {
		log.WithFields(log.Fields{
			"id": rr.Target,
		}).Warn("item not found during attempt to mark item as read")
		return
	}

	t, ok := ui.threads.withItem(rr.Target)
	if !ok {
		log.WithFields(log.Fields{
			"message_id": rr.Target,
		}).Warn("attempt to mark message as read that was not found in any thread")
		return
	}

	item.setState(stateRead)

	if item.getAuthor() == ui.state.profile.id && t.chatHistoryScroll().isLastItem(rr.Target) {
		fyne.DoAndWait(func() { t.getButtonData().setShowLastMessageState(stateRead) })
	}

	fyne.DoAndWait(func() {
		t.chatHistoryScroll().Refresh()
		ui.containers.threads.Refresh()
	})
}

func (ui *ui) DeleteItem(id chat.ID) {
	threads := ui.threads.withItems(id)
	if len(threads) == 0 {
		log.WithFields(log.Fields{
			"message_id": id,
		}).Warn("attempt to expire message that was not found in any thread")
		ui.messages.remove(id)
		return
	}

	fyne.DoAndWait(func() {
		for _, t := range threads {
			if _, isInvite := t.(*invite); isInvite {
				continue
			}
			ch := t.chatHistoryScroll()
			if ch == nil {
				continue
			}
			if !ch.deleteItem(id) {
				log.WithFields(log.Fields{
					"message_id": id,
					"thread_id":  t.getID(),
				}).Warn("attempt to delete thread item that was not in chat history widget but was in thread store map")
			}
		}
		ui.threads.removeItem(id)
	})

	ui.messages.remove(id)
}

func (ui *ui) displayThread(t thread) {
	_, isInvite := t.(*invite)

	opened := t.hasBeenOpened()
	t.setOpened()

	// Don't mark things seen while we find where to scroll to the last read
	if !opened && !isInvite {
		t.chatHistoryScroll().disableSeenTracking = true
	}

	ui.state.activeThread = t.getID()
	ui.bounce.SetActiveThread(t.getID())
	ui.containers.chat.Objects = []fyne.CanvasObject{t.getView()}
	ui.containers.chat.Refresh()

	if fyne.CurrentDevice().IsMobile() {
		ui.pushView(view{viewType: viewTypeThread, context: t.getID()}, ui.containers.chat)
		ui.containers.chat.Show()
	} else {
		ui.state.openDesktopThread = t.getID()
		ui.state.viewStack = []view{{viewType: viewTypeAllThreads}}
		if ui.state.currentView != viewTypeAllThreads {
			ui.setContent(viewTypeAllThreads, ui.views.main)
		}
		ui.containers.threads.Refresh()
		if !isInvite {
			ui.window.Canvas().Focus(t.getEntry())
		}
	}

	if !opened && !isInvite {
		t.chatHistoryScroll().scrollToLastRead()
		t.chatHistoryScroll().disableSeenTracking = false
		t.chatHistoryScroll().Refresh()
	}

	if !isInvite {
		t.getEntry().TypedKey(&fyne.KeyEvent{Name: fyne.KeyEnd})
		t.chatHistoryScroll().maybePrefetchOnOpen()
	}
}

func (ui *ui) isThreadMuted(mutedUntil int64) bool {
	if mutedUntil == chat.MutedForever {
		return true
	}
	return mutedUntil > time.Now().Unix()
}

func (ui *ui) showMuteDurationDialog(onSet func(int64)) {
	var muteMenu dialog.Dialog
	dismiss := func() {
		if fyne.CurrentDevice().IsMobile() {
			ui.mobileBack()
		} else if muteMenu != nil {
			muteMenu.Dismiss()
		}
	}
	muteFor := func(until int64) {
		onSet(until)
		dismiss()
	}
	content := container.NewVBox(
		widget.NewButton(i18n.Mute5Minutes(), func() { muteFor(time.Now().Unix() + 60*5) }),
		widget.NewButton(i18n.Mute1Hour(), func() { muteFor(time.Now().Unix() + 60*60) }),
		widget.NewButton(i18n.Mute1Day(), func() { muteFor(time.Now().Unix() + 60*60*24) }),
		widget.NewButton(i18n.Mute1Week(), func() { muteFor(time.Now().Unix() + 60*60*24*7) }),
		widget.NewButton(i18n.MuteForever(), func() { muteFor(chat.MutedForever) }),
		widget.NewButton(i18n.ActionCancel(), dismiss),
	)
	muteMenu = dialog.NewCustomWithoutButtons(i18n.MuteTitle(), content, ui.window)
	ui.showDialog(muteMenu, nil)
}

func (ui *ui) showDMContextMenu(dm *directMessage, pos fyne.Position) {
	isNoteToSelf := ui.state.profile != nil && dm.user.id == ui.state.profile.id
	var items []*fyne.MenuItem

	if !isNoteToSelf {
		if ui.isThreadMuted(dm.notificationsMutedUntil) {
			items = append(items, fyne.NewMenuItem(i18n.ThreadActionUnmute(), func() {
				ui.bounce.SetDMMutedUntil(dm.user.id, 0, ui.onActionError("", nil))
			}))
		} else {
			items = append(items, fyne.NewMenuItem(i18n.ThreadActionMute(), func() {
				ui.showMuteDurationDialog(func(until int64) {
					ui.bounce.SetDMMutedUntil(dm.user.id, until, ui.onActionError("", nil))
				})
			}))
		}
	}

	items = append(items, fyne.NewMenuItem(i18n.ThreadActionClearHistory(), func() {
		ui.confirmClearDMHistory(dm)
	}))

	items = append(items, fyne.NewMenuItem(i18n.ThreadActionHide(), func() {
		ui.hideDMThread(dm)
	}))

	if !isNoteToSelf {
		if dm.user.blocked {
			items = append(items, fyne.NewMenuItem(i18n.ThreadActionUnblockUser(), func() {
				ui.confirmUnblockUser(dm)
			}))
		} else {
			items = append(items, fyne.NewMenuItem(i18n.ThreadActionBlockUser(), func() {
				ui.confirmBlockUser(dm)
			}))
		}
	}

	pop := widget.NewPopUpMenu(fyne.NewMenu("", items...), ui.window.Canvas())
	pop.ShowAtPosition(pos)
}

func (ui *ui) showGroupContextMenu(g *group, pos fyne.Position) {
	var items []*fyne.MenuItem

	if ui.isThreadMuted(g.notificationsMutedUntil) {
		items = append(items, fyne.NewMenuItem(i18n.ThreadActionUnmute(), func() {
			ui.bounce.SetGroupMutedUntil(g.id, 0, ui.onActionError("", nil))
		}))
	} else {
		items = append(items, fyne.NewMenuItem(i18n.ThreadActionMute(), func() {
			ui.showMuteDurationDialog(func(until int64) {
				ui.bounce.SetGroupMutedUntil(g.id, until, ui.onActionError("", nil))
			})
		}))
	}

	clearItem := fyne.NewMenuItem(i18n.ThreadActionClearHistory(), func() {
		ui.confirmClearGroupHistory(g)
	})
	if g.restrictGroupEdits && !g.isAdmin(ui.state.profile.id) {
		clearItem.Disabled = true
	}
	items = append(items, clearItem)

	items = append(items, fyne.NewMenuItem(i18n.ThreadActionLeave(), func() {
		ui.confirmLeaveGroup(g)
	}))

	pop := widget.NewPopUpMenu(fyne.NewMenu("", items...), ui.window.Canvas())
	pop.ShowAtPosition(pos)
}

func (ui *ui) applyThreadHistoryPage(page chat.ThreadHistoryPage) {
	fyne.DoAndWait(func() {
		var t thread
		var tis threadItems
		var floorTS int64

		if page.IsGroup {
			g, ok := ui.threads.getGroup(page.Thread)
			if !ok {
				return
			}
			t = g
			floorTS = g.createdAt

			for _, gm := range page.History.GroupMessages {
				if ti, err := ui.newGroupMessage(gm); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugr := range page.History.UpdateGroupRetentions {
				if ti, err := ui.newUpdateGroupRetention(ugr); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugn := range page.History.UpdateGroupNames {
				if ti, err := ui.newUpdateGroupName(ugn); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugiu := range page.History.UpdateGroupInvitedUsers {
				if ti, err := ui.newUpdateGroupInviteUser(ugiu); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugru := range page.History.UpdateGroupRemoveUsers {
				if ti, err := ui.newUpdateGroupRemoveUser(ugru); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugch := range page.History.UpdateGroupClearHistories {
				if ti, err := ui.newUpdateGroupClearHistory(ugch); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugap := range page.History.UpdateGroupAdminPromotions {
				if ti, err := ui.newUpdateGroupAdminPromoted(ugap); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugad := range page.History.UpdateGroupAdminDemotions {
				if ti, err := ui.newUpdateGroupAdminDemoted(ugad); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugumr := range page.History.UpdateGroupUserManagementsRestricted {
				if ti, err := ui.newUpdateGroupUserManagementRestricted(ugumr); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugumu := range page.History.UpdateGroupUserManagementsUnrestricted {
				if ti, err := ui.newUpdateGroupUserManagementUnrestricted(ugumu); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, uger := range page.History.UpdateGroupEditsRestricted {
				if ti, err := ui.newUpdateGroupEditsRestricted(uger); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugeu := range page.History.UpdateGroupEditsUnrestricted {
				if ti, err := ui.newUpdateGroupEditsUnrestricted(ugeu); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugpr := range page.History.UpdateGroupPostingsRestricted {
				if ti, err := ui.newUpdateGroupPostingRestricted(ugpr); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugpu := range page.History.UpdateGroupPostingsUnrestricted {
				if ti, err := ui.newUpdateGroupPostingUnrestricted(ugpu); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ubg := range page.History.UpdateGroupUserBlockedGroups {
				if ti, err := ui.newUpdateGroupUserBlocked(ubg); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugci := range page.History.UpdateGroupUserChangedGroupImages {
				if ti, err := ui.newUpdateGroupUserChangedGroupImage(ugci); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugir := range page.History.UpdateGroupRevokedInvites {
				if ti, err := ui.newUpdateGroupInviteRevoked(ugir); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugia := range page.History.UpdateGroupAcceptedInvites {
				if ti, err := ui.newUpdateGroupInviteAccepted(ugia); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, ugir := range page.History.UpdateGroupRejectedInvites {
				if ti, err := ui.newUpdateGroupInviteRejected(ugir); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			if !page.HasMore && g.pendingGroupCreated != nil {
				tis = append(tis, g.pendingGroupCreated)
				g.pendingGroupCreated = nil
			}
		} else {
			dm, ok := ui.threads.getDM(page.Thread)
			if !ok {
				return
			}
			t = dm
			floorTS = dm.user.introductionTime

			for _, dmMsg := range page.History.DirectMessages {
				if ti, err := ui.newDirectMessage(dmMsg); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, udmr := range page.History.UpdateDMRetentions {
				if ti, err := ui.newUpdateDMRetention(udmr); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
			for _, udmch := range page.History.UpdateDMClearHistories {
				if ti, err := ui.newUpdateDMClearHistory(udmch); err != nil {
					log.Error(err.Error())
				} else {
					tis = append(tis, ti)
				}
			}
		}

		for _, uuun := range page.History.UpdateUserUpdateNames {
			if uuun.Timestamp < floorTS {
				continue
			}
			if ti, err := ui.userChangedName(uuun.ID, uuun.User, uuun.OldName, uuun.Name, uuun.Timestamp); err != nil {
				log.Error(err.Error())
			} else {
				tis = append(tis, ti)
			}
		}
		for _, uuui := range page.History.UpdateUserUpdateImages {
			if uuui.Timestamp < floorTS {
				continue
			}
			if ti, err := ui.userChangedImage(uuui.ID, uuui.User, uuui.Timestamp); err != nil {
				log.Error(err.Error())
			} else {
				tis = append(tis, ti)
			}
		}

		sort.Sort(tis)
		widgetData := make([]threadable, 0, len(tis))
		for _, item := range tis {
			if item == nil || item.widgetData == nil {
				continue
			}
			ui.threads.associate(t, item.id)
			widgetData = append(widgetData, item.widgetData)
		}

		t.chatHistoryScroll().prependItems(widgetData, page.HasMore, page.NextCursor)
		ui.containers.threads.Refresh()

		for _, fp := range page.History.FileProgress {
			ui.FileDownloadProgress(fp.ID, fp.Progress)
		}
	})
}

func (ui *ui) isActive(t thread) bool {
	return ui.state.activeThread == t.getID()
}

func (ui *ui) ShowTypingIndicator(userID, threadID chat.ID) {
	t, ok := ui.threads.get(threadID)
	if !ok {
		log.WithFields(log.Fields{
			"thread_id": threadID,
		}).Warn("thread not found showing typing indicators")
		return
	}
	if _, isInvite := t.(*invite); isInvite {
		return
	}

	u, ok := ui.users.get(userID)
	if !ok {
		log.WithFields(log.Fields{
			"thread_id": threadID,
			"userID":    userID,
		}).Warn("user not found showing typing indicators")
		return
	}

	fyne.DoAndWait(func() {
		t.getTypingIndicator().showUser(u)
		t.getView().Refresh()

		t.getButtonData().showTypingUser(u)
		ui.containers.threads.Refresh()
	})
}

func (ui *ui) HideTypingIndicator(userID, threadID chat.ID) {
	t, ok := ui.threads.get(threadID)
	if !ok {
		log.WithFields(log.Fields{
			"thread_id": threadID,
		}).Warn("thread not found hiding typing indicators")
		return
	}
	if _, isInvite := t.(*invite); isInvite {
		return
	}

	fyne.DoAndWait(func() {
		t.getTypingIndicator().hideUser(userID)
		t.getView().Refresh()

		t.getButtonData().hideTypingUser(userID)
		ui.containers.threads.Refresh()
	})
}

func (ui *ui) UpdateDraft(d chat.Draft) {
	t, ok := ui.threads.get(d.Thread)
	if !ok {
		return
	}
	if _, isInvite := t.(*invite); isInvite {
		return
	}

	fyne.Do(func() {
		t.getEntry().Text = d.Text
		t.getEntry().Refresh()

		t.getButtonData().setDraft(d.Text)
	})
}

// timestampString renders a time relative to now, for message timestamps: the clock
// alone on the same calendar day, the weekday within a week in either direction, the date beyond that, and the year
// only when it differs.  Days are compared as calendar days, so yesterday evening is never shown as a bare clock
// and a date a year ago is never mistaken for today.
func timestampString(timestamp int64, now time.Time) string {
	if diff := now.Unix() - timestamp; diff >= 0 && diff < 60 {
		return i18n.TimeNow()
	}

	t := safeUnixTime(timestamp).In(now.Location())
	clock := t.Format("3:04 PM")
	if sameLocalDay(t, now) {
		return clock
	}

	startOfDay := func(x time.Time) time.Time {
		return time.Date(x.Year(), x.Month(), x.Day(), 0, 0, 0, 0, x.Location())
	}
	days := math.Abs(math.Round(startOfDay(now).Sub(startOfDay(t)).Hours() / 24))
	if days < 7 {
		return t.Format("Mon") + " " + clock
	}
	if t.Year() == now.Year() {
		return t.Format("Jan 2") + ", " + clock
	}
	return t.Format("Jan 2, 2006") + " " + clock
}
