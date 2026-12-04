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

type AnotherDeviceActive struct{}

func (AnotherDeviceActive) EventType() string { return "AnotherDeviceActive" }
func (AnotherDeviceActive) isEvent()          {}

type NoOtherDeviceActive struct{}

func (NoOtherDeviceActive) EventType() string { return "NoOtherDeviceActive" }
func (NoOtherDeviceActive) isEvent()          {}

type Quit struct{}

func (Quit) EventType() string { return "Quit" }
func (Quit) isEvent()          {}

// --- Network state -----------------------------------------------------------

type NetworkOnline struct{}

func (NetworkOnline) EventType() string { return "NetworkOnline" }
func (NetworkOnline) isEvent()          {}

type NetworkOffline struct{}

func (NetworkOffline) EventType() string { return "NetworkOffline" }
func (NetworkOffline) isEvent()          {}

// --- Profile creation and device pairing -------------------------------------

type ProfileSet struct {
	User   User
	Device Device
}

func (ProfileSet) EventType() string { return "ProfileSet" }
func (ProfileSet) isEvent()          {}

type NewSyncDeviceAdded struct{}

func (NewSyncDeviceAdded) EventType() string { return "NewSyncDeviceAdded" }
func (NewSyncDeviceAdded) isEvent()          {}

type SyncDeviceRequestAccepted struct {
	User       User
	Devices    []Device
	References bool
}

func (SyncDeviceRequestAccepted) EventType() string { return "SyncDeviceRequestAccepted" }
func (SyncDeviceRequestAccepted) isEvent()          {}

type SyncDeviceRequestRejected struct {
	Peer string
}

func (SyncDeviceRequestRejected) EventType() string { return "SyncDeviceRequestRejected" }
func (SyncDeviceRequestRejected) isEvent()          {}

type SyncDeviceProfileRefused struct {
	Reason string
}

func (SyncDeviceProfileRefused) EventType() string { return "SyncDeviceProfileRefused" }
func (SyncDeviceProfileRefused) isEvent()          {}

type InitialSyncStarting struct{}

func (InitialSyncStarting) EventType() string { return "InitialSyncStarting" }
func (InitialSyncStarting) isEvent()          {}

type InitialSyncProgress struct {
	Progress float64
}

func (InitialSyncProgress) EventType() string { return "InitialSyncProgress" }
func (InitialSyncProgress) isEvent()          {}

type InitialSyncPreparing struct{}

func (InitialSyncPreparing) EventType() string { return "InitialSyncPreparing" }
func (InitialSyncPreparing) isEvent()          {}

type InitialSyncComplete struct{}

func (InitialSyncComplete) EventType() string { return "InitialSyncComplete" }
func (InitialSyncComplete) isEvent()          {}

// --- Device management -------------------------------------------------------

type DeviceOnline struct {
	ID ID
}

func (DeviceOnline) EventType() string { return "DeviceOnline" }
func (DeviceOnline) isEvent()          {}

type DeviceOffline struct {
	ID ID
}

func (DeviceOffline) EventType() string { return "DeviceOffline" }
func (DeviceOffline) isEvent()          {}

type DeviceAdded struct {
	Device
}

func (DeviceAdded) EventType() string { return "DeviceAdded" }
func (DeviceAdded) isEvent()          {}

type DeviceRevoked struct {
	ID ID
}

func (DeviceRevoked) EventType() string { return "DeviceRevoked" }
func (DeviceRevoked) isEvent()          {}

type DeviceRenamed struct {
	ID   ID
	Name string
}

func (DeviceRenamed) EventType() string { return "DeviceRenamed" }
func (DeviceRenamed) isEvent()          {}

type DeviceLastSeen struct {
	ID       ID
	LastSeen int64
}

func (DeviceLastSeen) EventType() string { return "DeviceLastSeen" }
func (DeviceLastSeen) isEvent()          {}

type EncryptedDeviceAdded struct{}

func (EncryptedDeviceAdded) EventType() string { return "EncryptedDeviceAdded" }
func (EncryptedDeviceAdded) isEvent()          {}

type EncryptedDeviceRejected struct{}

func (EncryptedDeviceRejected) EventType() string { return "EncryptedDeviceRejected" }
func (EncryptedDeviceRejected) isEvent()          {}

type EncryptedDeviceUnmanageable struct {
	ID ID
}

func (EncryptedDeviceUnmanageable) EventType() string { return "EncryptedDeviceUnmanageable" }
func (EncryptedDeviceUnmanageable) isEvent()          {}

type EncryptedDeviceManageable struct {
	ID ID
}

func (EncryptedDeviceManageable) EventType() string { return "EncryptedDeviceManageable" }
func (EncryptedDeviceManageable) isEvent()          {}

// --- User management ---------------------------------------------------------

type AddUserRequestRejected struct {
	Peer string
}

func (AddUserRequestRejected) EventType() string { return "AddUserRequestRejected" }
func (AddUserRequestRejected) isEvent()          {}

type UserAdded struct {
	User
}

func (UserAdded) EventType() string { return "UserAdded" }
func (UserAdded) isEvent()          {}

// --- Direct messages ---------------------------------------------------------

type DisplayDirectMessage struct {
	DirectMessage
}

func (DisplayDirectMessage) EventType() string { return "DisplayDirectMessage" }
func (DisplayDirectMessage) isEvent()          {}

type DisplaySentDirectMessage struct {
	DirectMessage
}

func (DisplaySentDirectMessage) EventType() string { return "DisplaySentDirectMessage" }
func (DisplaySentDirectMessage) isEvent()          {}

type SetDMState struct {
	ID    ID
	State DMState
}

func (SetDMState) EventType() string { return "SetDMState" }
func (SetDMState) isEvent()          {}

func (UpdateDMRetention) EventType() string { return "DMRetentionChanged" }
func (UpdateDMRetention) isEvent()          {}

func (UpdateDMClearHistory) EventType() string { return "DMChatHistoryCleared" }
func (UpdateDMClearHistory) isEvent()          {}

// --- Group chats -------------------------------------------------------------

type OpenNewGroupChat struct {
	Group
}

func (OpenNewGroupChat) EventType() string { return "OpenNewGroupChat" }
func (OpenNewGroupChat) isEvent()          {}

type SetGroupState struct {
	Group
}

func (SetGroupState) EventType() string { return "SetGroupState" }
func (SetGroupState) isEvent()          {}

type DisplayGroupMessage struct {
	GroupMessage
}

func (DisplayGroupMessage) EventType() string { return "DisplayGroupMessage" }
func (DisplayGroupMessage) isEvent()          {}

type DisplaySentGroupMessage struct {
	GroupMessage
}

func (DisplaySentGroupMessage) EventType() string { return "DisplaySentGroupMessage" }
func (DisplaySentGroupMessage) isEvent()          {}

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

type RollbackGroup struct {
	ID ID
}

func (RollbackGroup) EventType() string { return "RollbackGroup" }
func (RollbackGroup) isEvent()          {}

// --- Generic thread items ----------------------------------------------------

type DeleteItem struct {
	ID ID
}

func (DeleteItem) EventType() string { return "DeleteItem" }
func (DeleteItem) isEvent()          {}

type MessageDelivered struct {
	MessageID ID
	UserID    ID
}

func (MessageDelivered) EventType() string { return "MessageDelivered" }
func (MessageDelivered) isEvent()          {}

type MarkMessageUndeliverable struct {
	ID ID
}

func (MarkMessageUndeliverable) EventType() string { return "MarkMessageUndeliverable" }
func (MarkMessageUndeliverable) isEvent()          {}

type MessageSeen struct {
	ID ID
}

func (MessageSeen) EventType() string { return "MessageSeen" }
func (MessageSeen) isEvent()          {}

type ReceivedReadReceipt struct {
	ReadReceipt
}

func (ReceivedReadReceipt) EventType() string { return "ReceivedReadReceipt" }
func (ReceivedReadReceipt) isEvent()          {}

type ShowTypingIndicator struct {
	UserID   ID
	ThreadID ID
}

func (ShowTypingIndicator) EventType() string { return "ShowTypingIndicator" }
func (ShowTypingIndicator) isEvent()          {}

type HideTypingIndicator struct {
	UserID   ID
	ThreadID ID
}

func (HideTypingIndicator) EventType() string { return "HideTypingIndicator" }
func (HideTypingIndicator) isEvent()          {}

type CatchUpMessages struct {
	Update      BulkUpdate
	InitialSync bool
}

func (CatchUpMessages) EventType() string { return "CatchUpMessages" }
func (CatchUpMessages) isEvent()          {}

type SetDraft struct {
	Draft
}

func (SetDraft) EventType() string { return "SetDraft" }
func (SetDraft) isEvent()          {}

// --- User settings and status ------------------------------------------------

type SetUserState struct {
	User
}

func (SetUserState) EventType() string { return "SetUserState" }
func (SetUserState) isEvent()          {}

func (UpdateUserUpdateName) EventType() string { return "UserNameUpdated" }
func (UpdateUserUpdateName) isEvent()          {}

func (UpdateUserUpdateImage) EventType() string { return "UserImageUpdated" }
func (UpdateUserUpdateImage) isEvent()          {}

type UserOnline struct {
	ID ID
}

func (UserOnline) EventType() string { return "UserOnline" }
func (UserOnline) isEvent()          {}

type UserOffline struct {
	ID ID
}

func (UserOffline) EventType() string { return "UserOffline" }
func (UserOffline) isEvent()          {}

// --- Settings ----------------------------------------------------------------

type SetSettings struct {
	Settings
}

func (SetSettings) EventType() string { return "SetSettings" }
func (SetSettings) isEvent()          {}

// --- File management ---------------------------------------------------------

type FileCompleted struct {
	ID ID
}

func (FileCompleted) EventType() string { return "FileCompleted" }
func (FileCompleted) isEvent()          {}

type FileDownloadProgress struct {
	ID       ID
	Progress float64
}

func (FileDownloadProgress) EventType() string { return "FileDownloadProgress" }
func (FileDownloadProgress) isEvent()          {}

// --- Notifications -----------------------------------------------------------

// PostNotification asks for an operating system notification: ID identifies it
// for a later ClearNotification, OpenThread is the thread to open when it is
// activated, and Icon is PNG bytes that may be empty.
type PostNotification struct {
	ID         string
	Title      string
	Content    string
	OpenThread string
	Icon       []byte
}

func (PostNotification) EventType() string { return "PostNotification" }
func (PostNotification) isEvent()          {}

type ClearNotification struct {
	ID string
}

func (ClearNotification) EventType() string { return "ClearNotification" }
func (ClearNotification) isEvent()          {}
