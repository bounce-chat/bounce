package fyneui

import (
	"errors"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"github.com/bounce-chat/bounce/chat"
	log "github.com/sirupsen/logrus"
)

type pendingActions struct {
	mu            sync.Mutex
	actions       map[chat.ID]func(chat.ActionResult)
	recoveryCodes map[chat.ID]func(string)
	addUserStrs   map[chat.ID]func(string)
	syncStrs      map[chat.ID]func(string)
}

func newPendingActions() *pendingActions {
	return &pendingActions{
		actions:       make(map[chat.ID]func(chat.ActionResult)),
		recoveryCodes: make(map[chat.ID]func(string)),
		addUserStrs:   make(map[chat.ID]func(string)),
		syncStrs:      make(map[chat.ID]func(string)),
	}
}

// onAction allocates a new action ID and registers cb to be invoked on the Fyne
// main thread when the engine emits ActionResult for that ID.
func (ui *ui) onAction(cb func(chat.ActionResult)) chat.ID {
	id := chat.NewID()
	ui.onActionID(id, cb)
	return id
}

// onActionID registers cb for an existing caller-chosen action ID (such as a pending send handle).
func (ui *ui) onActionID(id chat.ID, cb func(chat.ActionResult)) {
	if cb == nil {
		return
	}
	ui.pendingActions.mu.Lock()
	ui.pendingActions.actions[id] = cb
	ui.pendingActions.mu.Unlock()
}

// onActionError allocates an action ID that shows a localized error dialog on failure.
func (ui *ui) onActionError(prefix string, onDismiss func()) chat.ID {
	return ui.onAction(func(res chat.ActionResult) {
		if !res.OK {
			if res.ErrorCode == chat.ErrorSyncRequestCancelled {
				return
			}
			msg := res.Error
			if res.ErrorCode != chat.ErrorNone {
				msg = formatActionError(res.ErrorCode, res.Error)
			}
			ui.showDialog(dialog.NewError(errors.New(prefix+msg), ui.window), onDismiss)
		}
	})
}

func (ui *ui) onRecoveryCode(onCode func(string), onResult func(chat.ActionResult)) chat.ID {
	id := chat.NewID()
	ui.pendingActions.mu.Lock()
	if onCode != nil {
		ui.pendingActions.recoveryCodes[id] = onCode
	}
	if onResult != nil {
		ui.pendingActions.actions[id] = onResult
	}
	ui.pendingActions.mu.Unlock()
	return id
}

func (ui *ui) onAddUserString(cb func(string)) chat.ID {
	id := chat.NewID()
	ui.pendingActions.mu.Lock()
	ui.pendingActions.addUserStrs[id] = cb
	ui.pendingActions.mu.Unlock()
	return id
}

func (ui *ui) onSyncString(cb func(string)) chat.ID {
	id := chat.NewID()
	ui.pendingActions.mu.Lock()
	ui.pendingActions.syncStrs[id] = cb
	ui.pendingActions.mu.Unlock()
	return id
}

func (ui *ui) dispatchActionResult(res chat.ActionResult) {
	ui.pendingActions.mu.Lock()
	cb := ui.pendingActions.actions[res.ActionID]
	delete(ui.pendingActions.actions, res.ActionID)
	if !res.OK {
		delete(ui.pendingActions.recoveryCodes, res.ActionID)
	}
	ui.pendingActions.mu.Unlock()
	if cb != nil {
		fyne.Do(func() { cb(res) })
	} else if !res.OK {
		log.WithFields(log.Fields{
			"action_id":  res.ActionID,
			"error_code": res.ErrorCode,
			"error":      res.Error,
		}).Warn("untracked engine action failed")
	}
}

func (ui *ui) dispatchRecoveryCode(ev chat.RecoveryCodeCreated) {
	ui.pendingActions.mu.Lock()
	cb := ui.pendingActions.recoveryCodes[ev.ActionID]
	delete(ui.pendingActions.recoveryCodes, ev.ActionID)
	ui.pendingActions.mu.Unlock()
	if cb != nil {
		fyne.Do(func() { cb(ev.Code) })
	}
}

func (ui *ui) dispatchAddUserString(ev chat.AddUserString) {
	ui.pendingActions.mu.Lock()
	cb := ui.pendingActions.addUserStrs[ev.ActionID]
	delete(ui.pendingActions.addUserStrs, ev.ActionID)
	ui.pendingActions.mu.Unlock()
	if cb != nil {
		fyne.Do(func() { cb(ev.Value) })
	}
}

func (ui *ui) dispatchSyncString(ev chat.SyncString) {
	ui.pendingActions.mu.Lock()
	cb := ui.pendingActions.syncStrs[ev.ActionID]
	delete(ui.pendingActions.syncStrs, ev.ActionID)
	ui.pendingActions.mu.Unlock()
	if cb != nil {
		fyne.Do(func() { cb(ev.Value) })
	}
}

// consumeEvents reads the engine's ordered event stream sequentially until the
// channel closes on shutdown.  The first event is always chat.InitialState.
func (ui *ui) consumeEvents(events <-chan chat.Event) {
	for ev := range events {
		ui.handleEvent(ev)
	}
}

func (ui *ui) handleEvent(ev chat.Event) {
	switch e := ev.(type) {
	// App lifecycle
	case chat.InitialState:
		ui.loadInitialState(e)
	case chat.AnotherDeviceActive:
		ui.AnotherDeviceActive()
	case chat.NoOtherDeviceActive:
		ui.NoOtherDeviceActive()
	case chat.Quit:
		ui.Quit()

	// Network state
	case chat.NetworkOnline:
		ui.NetworkOnline()
	case chat.NetworkOffline:
		ui.NetworkOffline()

	// Profile creation and device pairing
	case chat.ProfileSet:
		ui.ProfileSet(e.User, e.Device)
	case chat.NewSyncDeviceAdded:
		ui.NewSyncDeviceAdded()
	case chat.SyncDeviceRequestAccepted:
		ui.SyncDeviceRequestAccepted(e.User, e.Devices, e.References)
	case chat.SyncDeviceRequestRejected:
		ui.SyncDeviceRequestRejected(e.Peer)
	case chat.SyncDeviceProfileRefused:
		ui.SyncDeviceProfileRefused(e.Reason)
	case chat.InitialSyncStarting:
		ui.InitialSyncStarting()
	case chat.InitialSyncProgress:
		ui.InitialSyncProgress(e.Completed, e.Total)
	case chat.InitialSyncPreparing:
		ui.InitialSyncPreparing()
	case chat.InitialSyncComplete:
		ui.InitialSyncComplete()

	// Device management
	case chat.DeviceOnline:
		ui.DeviceOnline(e.ID)
	case chat.DeviceOffline:
		ui.DeviceOffline(e.ID)
	case chat.DeviceAdded:
		ui.DeviceAdded(e.Device)
	case chat.DeviceRevoked:
		ui.DeviceRevoked(e.ID)
	case chat.DeviceRenamed:
		ui.DeviceRenamed(e.ID, e.Name)
	case chat.DeviceLastSeen:
		ui.DeviceLastSeen(e.ID, e.LastSeen)
	case chat.DeviceListenerAdded:
		ui.DeviceListenerAdded(e.DeviceID, e.Listener)
	case chat.EncryptedDeviceAdded:
		ui.EncryptedDeviceAdded()
	case chat.EncryptedDeviceRejected:
		ui.EncryptedDeviceRejected()
	case chat.EncryptedDeviceUnmanageable:
		ui.EncryptedDeviceUnmanageable(e.ID)
	case chat.EncryptedDeviceManageable:
		ui.EncryptedDeviceManageable(e.ID)

	// User management
	case chat.AddUserRequestRejected:
		ui.AddUserRequestRejected(e.Peer)
	case chat.UserAdded:
		ui.UserAdded(e.User)

	// Direct messages
	case chat.DisplayDirectMessage:
		ui.DisplayDirectMessage(e.DirectMessage)
	case chat.DisplaySentDirectMessage:
		ui.DisplaySentDirectMessage(e.DirectMessage)
	case chat.SetDMState:
		ui.SetDMState(e.ID, e.State)
	case chat.UpdateDMRetention:
		ui.DMRetentionChanged(e)
	case chat.UpdateDMClearHistory:
		ui.DMChatHistoryCleared(e)

	// Group chats
	case chat.OpenNewGroupChat:
		ui.OpenNewGroupChat(e.Group)
	case chat.SetGroupState:
		ui.SetGroupState(e.Group)
	case chat.DisplayGroupMessage:
		ui.DisplayGroupMessage(e.GroupMessage)
	case chat.DisplaySentGroupMessage:
		ui.DisplaySentGroupMessage(e.GroupMessage)
	case chat.UpdateGroupInviteUser:
		ui.InviteUser(e)
	case chat.UpdateGroupRemoveUser:
		ui.RemoveUser(e)
	case chat.RemovedFromGroup:
		ui.RemovedFromGroup(e)
	case chat.GroupDeleted:
		ui.GroupDeleted(e)
	case chat.UpdateGroupName:
		ui.RenameGroup(e)
	case chat.UpdateGroupRetention:
		ui.GroupRetentionChanged(e)
	case chat.UpdateGroupClearHistory:
		ui.GroupChatHistoryCleared(e)
	case chat.UpdateGroupAdminPromoted:
		ui.AdminPromoted(e)
	case chat.UpdateGroupAdminDemoted:
		ui.AdminDemoted(e)
	case chat.UpdateGroupUserManagementRestricted:
		ui.UserManagementRestricted(e)
	case chat.UpdateGroupUserManagementUnrestricted:
		ui.UserManagementUnrestricted(e)
	case chat.UpdateGroupEditsRestricted:
		ui.GroupEditsRestricted(e)
	case chat.UpdateGroupEditsUnrestricted:
		ui.GroupEditsUnrestricted(e)
	case chat.UpdateGroupPostingRestricted:
		ui.PostingRestricted(e)
	case chat.UpdateGroupPostingUnrestricted:
		ui.PostingUnrestricted(e)
	case chat.UserBlockedGroup:
		ui.UserBlockedGroup(e)
	case chat.UpdateGroupUserChangedGroupImage:
		ui.UserChangedGroupImage(e)
	case chat.UpdateGroupInviteRevoked:
		ui.GroupInviteRevoked(e)
	case chat.UpdateGroupInviteAccepted:
		ui.GroupInviteAccepted(e)
	case chat.UpdateGroupInviteRejected:
		ui.GroupInviteRejected(e)
	case chat.RollbackGroup:
		ui.RollbackGroup(e.ID)

	// Generic thread items
	case chat.DeleteItem:
		ui.DeleteItem(e.ID)
	case chat.MessageDelivered:
		ui.MessageDelivered(e.MessageID, e.UserID)
	case chat.MarkMessageUndeliverable:
		ui.MarkMessageUndeliverable(e.ID)
	case chat.MessageSeen:
		ui.MessageSeen(e.ID)
	case chat.ReceivedReadReceipt:
		ui.ReceivedReadReceipt(e.ReadReceipt)
	case chat.ShowTypingIndicator:
		ui.ShowTypingIndicator(e.UserID, e.ThreadID)
	case chat.HideTypingIndicator:
		ui.HideTypingIndicator(e.UserID, e.ThreadID)
	case chat.CatchUpMessages:
		ui.CatchUpMessages(e.Update, e.InitialSync)
	case chat.SetDraft:
		ui.UpdateDraft(e.Draft)

	// User settings and status
	case chat.SetUserState:
		ui.SetUserState(e.User)
	case chat.UpdateUserUpdateName:
		ui.UserNameUpdated(e)
	case chat.UpdateUserUpdateImage:
		ui.UserImageUpdated(e)
	case chat.UserOnline:
		ui.UserOnline(e.ID)
	case chat.UserOffline:
		ui.UserOffline(e.ID)

	// Settings
	case chat.SetSettings:
		ui.SetSettings(e.Settings)

	// File management
	case chat.FileCompleted:
		ui.FileCompleted(e.ID)
	case chat.FileDownloadProgress:
		ui.FileDownloadProgress(e.ID, e.Progress)

	// Notifications
	case chat.PostNotification:
		ui.PostNotification(e)
	case chat.ClearNotification:
		ui.ClearNotification(e.ID)

	// Action results and async responses
	case chat.ActionResult:
		ui.dispatchActionResult(e)
	case chat.SetSecurityStatus:
		fyne.Do(func() { ui.applySecurityStatus(e.Status) })
	case chat.RecoveryCodeCreated:
		ui.dispatchRecoveryCode(e)
	case chat.AddUserString:
		ui.dispatchAddUserString(e)
	case chat.SyncString:
		ui.dispatchSyncString(e)
	case chat.DMHistory:
		ui.applyDMHistory(e.UserID, e.History)
	case chat.ThreadHistoryPage:
		ui.applyThreadHistoryPage(e)

	default:
		log.WithFields(log.Fields{
			"event_type": ev.EventType(),
		}).Warn("ignoring unhandled engine event")
	}
}
