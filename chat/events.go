package chat

import "encoding/json"

// Event is an asynchronous update emitted by the chat engine.  Every concrete Event
// marshals directly to JSON using Go's default PascalCase field names.
type Event interface {
	EventType() string
	isEvent()
}

// MarshalEvent returns an event's type name and its JSON payload.
func MarshalEvent(ev Event) (string, []byte, error) {
	payload, err := json.Marshal(ev)
	if err != nil {
		return "", nil, err
	}
	return ev.EventType(), payload, nil
}

// --- App lifecycle -----------------------------------------------------------

func (InitialState) EventType() string { return "InitialState" }
func (InitialState) isEvent()          {}

type AnotherDeviceActiveEvent struct{}

func (AnotherDeviceActiveEvent) EventType() string { return "AnotherDeviceActive" }
func (AnotherDeviceActiveEvent) isEvent()          {}

type NoOtherDeviceActiveEvent struct{}

func (NoOtherDeviceActiveEvent) EventType() string { return "NoOtherDeviceActive" }
func (NoOtherDeviceActiveEvent) isEvent()          {}

type QuitEvent struct{}

func (QuitEvent) EventType() string { return "Quit" }
func (QuitEvent) isEvent()          {}

// --- Network state -----------------------------------------------------------

type NetworkOnlineEvent struct{}

func (NetworkOnlineEvent) EventType() string { return "NetworkOnline" }
func (NetworkOnlineEvent) isEvent()          {}

type NetworkOfflineEvent struct{}

func (NetworkOfflineEvent) EventType() string { return "NetworkOffline" }
func (NetworkOfflineEvent) isEvent()          {}

// --- Profile creation and device pairing -------------------------------------

type ProfileSetEvent struct {
	User   User
	Device Device
}

func (ProfileSetEvent) EventType() string { return "ProfileSet" }
func (ProfileSetEvent) isEvent()          {}

type NewSyncDeviceAddedEvent struct{}

func (NewSyncDeviceAddedEvent) EventType() string { return "NewSyncDeviceAdded" }
func (NewSyncDeviceAddedEvent) isEvent()          {}

type SyncDeviceRequestAcceptedEvent struct {
	User       User
	Devices    []Device
	References bool
}

func (SyncDeviceRequestAcceptedEvent) EventType() string { return "SyncDeviceRequestAccepted" }
func (SyncDeviceRequestAcceptedEvent) isEvent()          {}

type SyncDeviceRequestRejectedEvent struct {
	Peer string
}

func (SyncDeviceRequestRejectedEvent) EventType() string { return "SyncDeviceRequestRejected" }
func (SyncDeviceRequestRejectedEvent) isEvent()          {}

type SyncDeviceProfileRefusedEvent struct {
	Reason string
}

func (SyncDeviceProfileRefusedEvent) EventType() string { return "SyncDeviceProfileRefused" }
func (SyncDeviceProfileRefusedEvent) isEvent()          {}

type InitialSyncStartingEvent struct{}

func (InitialSyncStartingEvent) EventType() string { return "InitialSyncStarting" }
func (InitialSyncStartingEvent) isEvent()          {}

type InitialSyncProgressEvent struct {
	Progress float64
}

func (InitialSyncProgressEvent) EventType() string { return "InitialSyncProgress" }
func (InitialSyncProgressEvent) isEvent()          {}

type InitialSyncPreparingEvent struct{}

func (InitialSyncPreparingEvent) EventType() string { return "InitialSyncPreparing" }
func (InitialSyncPreparingEvent) isEvent()          {}

type InitialSyncCompleteEvent struct{}

func (InitialSyncCompleteEvent) EventType() string { return "InitialSyncComplete" }
func (InitialSyncCompleteEvent) isEvent()          {}

// --- Device management -------------------------------------------------------

type DeviceOnlineEvent struct {
	ID ID
}

func (DeviceOnlineEvent) EventType() string { return "DeviceOnline" }
func (DeviceOnlineEvent) isEvent()          {}

type DeviceOfflineEvent struct {
	ID ID
}

func (DeviceOfflineEvent) EventType() string { return "DeviceOffline" }
func (DeviceOfflineEvent) isEvent()          {}

type DeviceAddedEvent struct {
	Device
}

func (DeviceAddedEvent) EventType() string { return "DeviceAdded" }
func (DeviceAddedEvent) isEvent()          {}

type DeviceRevokedEvent struct {
	ID ID
}

func (DeviceRevokedEvent) EventType() string { return "DeviceRevoked" }
func (DeviceRevokedEvent) isEvent()          {}

type DeviceRenamedEvent struct {
	ID   ID
	Name string
}

func (DeviceRenamedEvent) EventType() string { return "DeviceRenamed" }
func (DeviceRenamedEvent) isEvent()          {}

type DeviceLastSeenEvent struct {
	ID       ID
	LastSeen int64
}

func (DeviceLastSeenEvent) EventType() string { return "DeviceLastSeen" }
func (DeviceLastSeenEvent) isEvent()          {}

type EncryptedDeviceAddedEvent struct{}

func (EncryptedDeviceAddedEvent) EventType() string { return "EncryptedDeviceAdded" }
func (EncryptedDeviceAddedEvent) isEvent()          {}

type EncryptedDeviceRejectedEvent struct{}

func (EncryptedDeviceRejectedEvent) EventType() string { return "EncryptedDeviceRejected" }
func (EncryptedDeviceRejectedEvent) isEvent()          {}

type EncryptedDeviceUnmanageableEvent struct {
	ID ID
}

func (EncryptedDeviceUnmanageableEvent) EventType() string { return "EncryptedDeviceUnmanageable" }
func (EncryptedDeviceUnmanageableEvent) isEvent()          {}

type EncryptedDeviceManageableEvent struct {
	ID ID
}

func (EncryptedDeviceManageableEvent) EventType() string { return "EncryptedDeviceManageable" }
func (EncryptedDeviceManageableEvent) isEvent()          {}

// --- User management ---------------------------------------------------------

type AddUserRequestRejectedEvent struct {
	Peer string
}

func (AddUserRequestRejectedEvent) EventType() string { return "AddUserRequestRejected" }
func (AddUserRequestRejectedEvent) isEvent()          {}

type UserAddedEvent struct {
	User
}

func (UserAddedEvent) EventType() string { return "UserAdded" }
func (UserAddedEvent) isEvent()          {}

// --- Direct messages ---------------------------------------------------------

type DisplayDirectMessageEvent struct {
	DirectMessage
}

func (DisplayDirectMessageEvent) EventType() string { return "DisplayDirectMessage" }
func (DisplayDirectMessageEvent) isEvent()          {}

type DisplaySentDirectMessageEvent struct {
	DirectMessage
}

func (DisplaySentDirectMessageEvent) EventType() string { return "DisplaySentDirectMessage" }
func (DisplaySentDirectMessageEvent) isEvent()          {}

type SetDMStateEvent struct {
	ID    ID
	State DMState
}

func (SetDMStateEvent) EventType() string { return "SetDMState" }
func (SetDMStateEvent) isEvent()          {}

func (UpdateDMRetention) EventType() string { return "DMRetentionChanged" }
func (UpdateDMRetention) isEvent()          {}

func (UpdateDMClearHistory) EventType() string { return "DMChatHistoryCleared" }
func (UpdateDMClearHistory) isEvent()          {}

// --- Group chats -------------------------------------------------------------

type OpenNewGroupChatEvent struct {
	Group
}

func (OpenNewGroupChatEvent) EventType() string { return "OpenNewGroupChat" }
func (OpenNewGroupChatEvent) isEvent()          {}

type SetGroupStateEvent struct {
	Group
}

func (SetGroupStateEvent) EventType() string { return "SetGroupState" }
func (SetGroupStateEvent) isEvent()          {}

type DisplayGroupMessageEvent struct {
	GroupMessage
}

func (DisplayGroupMessageEvent) EventType() string { return "DisplayGroupMessage" }
func (DisplayGroupMessageEvent) isEvent()          {}

type DisplaySentGroupMessageEvent struct {
	GroupMessage
}

func (DisplaySentGroupMessageEvent) EventType() string { return "DisplaySentGroupMessage" }
func (DisplaySentGroupMessageEvent) isEvent()          {}

func (UpdateGroupInviteUser) EventType() string { return "InviteUser" }
func (UpdateGroupInviteUser) isEvent()          {}

func (UpdateGroupRemoveUser) EventType() string { return "RemoveUser" }
func (UpdateGroupRemoveUser) isEvent()          {}

func (RemovedFromGroup) EventType() string { return "RemovedFromGroup" }
func (RemovedFromGroup) isEvent()          {}

func (GroupDeleted) EventType() string { return "GroupDeleted" }
func (GroupDeleted) isEvent()          {}

func (UpdateGroupName) EventType() string { return "RenameGroup" }
func (UpdateGroupName) isEvent()          {}

func (UpdateGroupRetention) EventType() string { return "GroupRetentionChanged" }
func (UpdateGroupRetention) isEvent()          {}

func (UpdateGroupClearHistory) EventType() string { return "GroupChatHistoryCleared" }
func (UpdateGroupClearHistory) isEvent()          {}

func (UpdateGroupAdminPromoted) EventType() string { return "AdminPromoted" }
func (UpdateGroupAdminPromoted) isEvent()          {}

func (UpdateGroupAdminDemoted) EventType() string { return "AdminDemoted" }
func (UpdateGroupAdminDemoted) isEvent()          {}

func (UpdateGroupUserManagementRestricted) EventType() string { return "UserManagementRestricted" }
func (UpdateGroupUserManagementRestricted) isEvent()          {}

func (UpdateGroupUserManagementUnrestricted) EventType() string { return "UserManagementUnrestricted" }
func (UpdateGroupUserManagementUnrestricted) isEvent()          {}

func (UpdateGroupEditsRestricted) EventType() string { return "GroupEditsRestricted" }
func (UpdateGroupEditsRestricted) isEvent()          {}

func (UpdateGroupEditsUnrestricted) EventType() string { return "GroupEditsUnrestricted" }
func (UpdateGroupEditsUnrestricted) isEvent()          {}

func (UpdateGroupPostingRestricted) EventType() string { return "PostingRestricted" }
func (UpdateGroupPostingRestricted) isEvent()          {}

func (UpdateGroupPostingUnrestricted) EventType() string { return "PostingUnrestricted" }
func (UpdateGroupPostingUnrestricted) isEvent()          {}

func (UserBlockedGroup) EventType() string { return "UserBlockedGroup" }
func (UserBlockedGroup) isEvent()          {}

func (UpdateGroupUserChangedGroupImage) EventType() string { return "UserChangedGroupImage" }
func (UpdateGroupUserChangedGroupImage) isEvent()          {}

func (UpdateGroupInviteRevoked) EventType() string { return "GroupInviteRevoked" }
func (UpdateGroupInviteRevoked) isEvent()          {}

func (UpdateGroupInviteAccepted) EventType() string { return "GroupInviteAccepted" }
func (UpdateGroupInviteAccepted) isEvent()          {}

func (UpdateGroupInviteRejected) EventType() string { return "GroupInviteRejected" }
func (UpdateGroupInviteRejected) isEvent()          {}

type RollbackGroupEvent struct {
	ID ID
}

func (RollbackGroupEvent) EventType() string { return "RollbackGroup" }
func (RollbackGroupEvent) isEvent()          {}

// --- Generic thread items ----------------------------------------------------

type DeleteItemEvent struct {
	ID ID
}

func (DeleteItemEvent) EventType() string { return "DeleteItem" }
func (DeleteItemEvent) isEvent()          {}

type MessageDeliveredEvent struct {
	MessageID ID
	UserID    ID
}

func (MessageDeliveredEvent) EventType() string { return "MessageDelivered" }
func (MessageDeliveredEvent) isEvent()          {}

type MarkMessageUndeliverableEvent struct {
	ID ID
}

func (MarkMessageUndeliverableEvent) EventType() string { return "MarkMessageUndeliverable" }
func (MarkMessageUndeliverableEvent) isEvent()          {}

type MessageSeenEvent struct {
	ID ID
}

func (MessageSeenEvent) EventType() string { return "MessageSeen" }
func (MessageSeenEvent) isEvent()          {}

type ReceivedReadReceiptEvent struct {
	ReadReceipt
}

func (ReceivedReadReceiptEvent) EventType() string { return "ReceivedReadReceipt" }
func (ReceivedReadReceiptEvent) isEvent()          {}

type ShowTypingIndicatorEvent struct {
	UserID   ID
	ThreadID ID
}

func (ShowTypingIndicatorEvent) EventType() string { return "ShowTypingIndicator" }
func (ShowTypingIndicatorEvent) isEvent()          {}

type HideTypingIndicatorEvent struct {
	UserID   ID
	ThreadID ID
}

func (HideTypingIndicatorEvent) EventType() string { return "HideTypingIndicator" }
func (HideTypingIndicatorEvent) isEvent()          {}

type CatchUpMessagesEvent struct {
	Update      BulkUpdate
	InitialSync bool
}

func (CatchUpMessagesEvent) EventType() string { return "CatchUpMessages" }
func (CatchUpMessagesEvent) isEvent()          {}

type UpdateDraftEvent struct {
	Draft
}

func (UpdateDraftEvent) EventType() string { return "UpdateDraft" }
func (UpdateDraftEvent) isEvent()          {}

// --- User settings and status ------------------------------------------------

type SetUserStateEvent struct {
	User
}

func (SetUserStateEvent) EventType() string { return "SetUserState" }
func (SetUserStateEvent) isEvent()          {}

func (UpdateUserUpdateName) EventType() string { return "UserNameUpdated" }
func (UpdateUserUpdateName) isEvent()          {}

func (UpdateUserUpdateImage) EventType() string { return "UserImageUpdated" }
func (UpdateUserUpdateImage) isEvent()          {}

type UserOnlineEvent struct {
	ID ID
}

func (UserOnlineEvent) EventType() string { return "UserOnline" }
func (UserOnlineEvent) isEvent()          {}

type UserOfflineEvent struct {
	ID ID
}

func (UserOfflineEvent) EventType() string { return "UserOffline" }
func (UserOfflineEvent) isEvent()          {}

// --- Settings ----------------------------------------------------------------

type SetSettingsEvent struct {
	Settings
}

func (SetSettingsEvent) EventType() string { return "SetSettings" }
func (SetSettingsEvent) isEvent()          {}

// --- File management ---------------------------------------------------------

type FileCompletedEvent struct {
	ID ID
}

func (FileCompletedEvent) EventType() string { return "FileCompleted" }
func (FileCompletedEvent) isEvent()          {}

type FileDownloadProgressEvent struct {
	ID       ID
	Progress float64
}

func (FileDownloadProgressEvent) EventType() string { return "FileDownloadProgress" }
func (FileDownloadProgressEvent) isEvent()          {}

// --- Notifications -----------------------------------------------------------

// PostNotificationEvent asks for an operating system notification: ID identifies it
// for a later ClearNotificationEvent, OpenThread is the thread to open when it is
// activated, and Icon is PNG bytes that may be empty.
type PostNotificationEvent struct {
	ID         string
	Title      string
	Content    string
	OpenThread string
	Icon       []byte
}

func (PostNotificationEvent) EventType() string { return "PostNotification" }
func (PostNotificationEvent) isEvent()          {}

type ClearNotificationEvent struct {
	ID string
}

func (ClearNotificationEvent) EventType() string { return "ClearNotification" }
func (ClearNotificationEvent) isEvent()          {}
