package fyneui

import (
	"github.com/bounce-chat/bounce/chat"
	log "github.com/sirupsen/logrus"
)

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
		ui.InitialSyncProgress(e.Progress)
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
		ui.PostNotification(e.ID, e.Title, e.Content, e.OpenThread, e.Icon)
	case chat.ClearNotification:
		ui.ClearNotification(e.ID)

	default:
		log.WithFields(log.Fields{
			"event_type": ev.EventType(),
		}).Warn("ignoring unhandled engine event")
	}
}
