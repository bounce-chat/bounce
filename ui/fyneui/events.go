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
	case chat.AnotherDeviceActiveEvent:
		ui.AnotherDeviceActive()
	case chat.NoOtherDeviceActiveEvent:
		ui.NoOtherDeviceActive()
	case chat.QuitEvent:
		ui.Quit()

	// Network state
	case chat.NetworkOnlineEvent:
		ui.NetworkOnline()
	case chat.NetworkOfflineEvent:
		ui.NetworkOffline()

	// Profile creation and device pairing
	case chat.ProfileSetEvent:
		ui.ProfileSet(e.User, e.Device)
	case chat.NewSyncDeviceAddedEvent:
		ui.NewSyncDeviceAdded()
	case chat.SyncDeviceRequestAcceptedEvent:
		ui.SyncDeviceRequestAccepted(e.User, e.Devices, e.References)
	case chat.SyncDeviceRequestRejectedEvent:
		ui.SyncDeviceRequestRejected(e.Peer)
	case chat.SyncDeviceProfileRefusedEvent:
		ui.SyncDeviceProfileRefused(e.Reason)
	case chat.InitialSyncStartingEvent:
		ui.InitialSyncStarting()
	case chat.InitialSyncProgressEvent:
		ui.InitialSyncProgress(e.Progress)
	case chat.InitialSyncPreparingEvent:
		ui.InitialSyncPreparing()
	case chat.InitialSyncCompleteEvent:
		ui.InitialSyncComplete()

	// Device management
	case chat.DeviceOnlineEvent:
		ui.DeviceOnline(e.ID)
	case chat.DeviceOfflineEvent:
		ui.DeviceOffline(e.ID)
	case chat.DeviceAddedEvent:
		ui.DeviceAdded(e.Device)
	case chat.DeviceRevokedEvent:
		ui.DeviceRevoked(e.ID)
	case chat.DeviceRenamedEvent:
		ui.DeviceRenamed(e.ID, e.Name)
	case chat.DeviceLastSeenEvent:
		ui.DeviceLastSeen(e.ID, e.LastSeen)
	case chat.EncryptedDeviceAddedEvent:
		ui.EncryptedDeviceAdded()
	case chat.EncryptedDeviceRejectedEvent:
		ui.EncryptedDeviceRejected()
	case chat.EncryptedDeviceUnmanageableEvent:
		ui.EncryptedDeviceUnmanageable(e.ID)
	case chat.EncryptedDeviceManageableEvent:
		ui.EncryptedDeviceManageable(e.ID)

	// User management
	case chat.AddUserRequestRejectedEvent:
		ui.AddUserRequestRejected(e.Peer)
	case chat.UserAddedEvent:
		ui.UserAdded(e.User)

	// Direct messages
	case chat.DisplayDirectMessageEvent:
		ui.DisplayDirectMessage(e.DirectMessage)
	case chat.DisplaySentDirectMessageEvent:
		ui.DisplaySentDirectMessage(e.DirectMessage)
	case chat.SetDMStateEvent:
		ui.SetDMState(e.ID, e.State)
	case chat.UpdateDMRetention:
		ui.DMRetentionChanged(e)
	case chat.UpdateDMClearHistory:
		ui.DMChatHistoryCleared(e)

	// Group chats
	case chat.OpenNewGroupChatEvent:
		ui.OpenNewGroupChat(e.Group)
	case chat.SetGroupStateEvent:
		ui.SetGroupState(e.Group)
	case chat.DisplayGroupMessageEvent:
		ui.DisplayGroupMessage(e.GroupMessage)
	case chat.DisplaySentGroupMessageEvent:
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
	case chat.RollbackGroupEvent:
		ui.RollbackGroup(e.ID)

	// Generic thread items
	case chat.DeleteItemEvent:
		ui.DeleteItem(e.ID)
	case chat.MessageDeliveredEvent:
		ui.MessageDelivered(e.MessageID, e.UserID)
	case chat.MarkMessageUndeliverableEvent:
		ui.MarkMessageUndeliverable(e.ID)
	case chat.MessageSeenEvent:
		ui.MessageSeen(e.ID)
	case chat.ReceivedReadReceiptEvent:
		ui.ReceivedReadReceipt(e.ReadReceipt)
	case chat.ShowTypingIndicatorEvent:
		ui.ShowTypingIndicator(e.UserID, e.ThreadID)
	case chat.HideTypingIndicatorEvent:
		ui.HideTypingIndicator(e.UserID, e.ThreadID)
	case chat.CatchUpMessagesEvent:
		ui.CatchUpMessages(e.Update, e.InitialSync)
	case chat.UpdateDraftEvent:
		ui.UpdateDraft(e.Draft)

	// User settings and status
	case chat.SetUserStateEvent:
		ui.SetUserState(e.User)
	case chat.UpdateUserUpdateName:
		ui.UserNameUpdated(e)
	case chat.UpdateUserUpdateImage:
		ui.UserImageUpdated(e)
	case chat.UserOnlineEvent:
		ui.UserOnline(e.ID)
	case chat.UserOfflineEvent:
		ui.UserOffline(e.ID)

	// Settings
	case chat.SetSettingsEvent:
		ui.SetSettings(e.Settings)

	// File management
	case chat.FileCompletedEvent:
		ui.FileCompleted(e.ID)
	case chat.FileDownloadProgressEvent:
		ui.FileDownloadProgress(e.ID, e.Progress)

	// Notifications
	case chat.PostNotificationEvent:
		ui.PostNotification(e.ID, e.Title, e.Content, e.OpenThread, e.Icon)
	case chat.ClearNotificationEvent:
		ui.ClearNotification(e.ID)

	default:
		log.WithFields(log.Fields{
			"event_type": ev.EventType(),
		}).Warn("ignoring unhandled engine event")
	}
}
