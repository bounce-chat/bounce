package chat

import "encoding/json"

// Event is an asynchronous update emitted by the chat engine.  Every concrete Event
// marshals directly to JSON using Go's default PascalCase field names.
type Event interface {
	EventType() string
	isEvent()
}

// baseEvent is embedded anonymously by every Event struct so the interface stays
// sealed to package chat without repeating an empty isEvent method on each type.
type baseEvent struct{}

func (baseEvent) isEvent() {}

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

type AnotherDeviceActive struct{ baseEvent }

func (AnotherDeviceActive) EventType() string { return "AnotherDeviceActive" }

type NoOtherDeviceActive struct{ baseEvent }

func (NoOtherDeviceActive) EventType() string { return "NoOtherDeviceActive" }

type Quit struct{ baseEvent }

func (Quit) EventType() string { return "Quit" }

// --- Network state -----------------------------------------------------------

type NetworkOnline struct{ baseEvent }

func (NetworkOnline) EventType() string { return "NetworkOnline" }

type NetworkOffline struct{ baseEvent }

func (NetworkOffline) EventType() string { return "NetworkOffline" }

// --- Profile creation and device pairing -------------------------------------

type ProfileSet struct {
	baseEvent
	User   User
	Device Device
}

func (ProfileSet) EventType() string { return "ProfileSet" }

type NewSyncDeviceAdded struct{ baseEvent }

func (NewSyncDeviceAdded) EventType() string { return "NewSyncDeviceAdded" }

type SyncDeviceRequestAccepted struct {
	baseEvent
	User       User
	Devices    []Device
	References bool
}

func (SyncDeviceRequestAccepted) EventType() string { return "SyncDeviceRequestAccepted" }

type SyncDeviceRequestRejected struct {
	baseEvent
	Peer string
}

func (SyncDeviceRequestRejected) EventType() string { return "SyncDeviceRequestRejected" }

type SyncDeviceProfileRefused struct {
	baseEvent
	Reason string
}

func (SyncDeviceProfileRefused) EventType() string { return "SyncDeviceProfileRefused" }

type InitialSyncStarting struct{ baseEvent }

func (InitialSyncStarting) EventType() string { return "InitialSyncStarting" }

type InitialSyncProgress struct {
	baseEvent
	Progress float64
}

func (InitialSyncProgress) EventType() string { return "InitialSyncProgress" }

type InitialSyncPreparing struct{ baseEvent }

func (InitialSyncPreparing) EventType() string { return "InitialSyncPreparing" }

type InitialSyncComplete struct{ baseEvent }

func (InitialSyncComplete) EventType() string { return "InitialSyncComplete" }

// --- Device management -------------------------------------------------------

type DeviceOnline struct {
	baseEvent
	ID ID
}

func (DeviceOnline) EventType() string { return "DeviceOnline" }

type DeviceOffline struct {
	baseEvent
	ID ID
}

func (DeviceOffline) EventType() string { return "DeviceOffline" }

type DeviceAdded struct {
	baseEvent
	Device
}

func (DeviceAdded) EventType() string { return "DeviceAdded" }

type DeviceRevoked struct {
	baseEvent
	ID ID
}

func (DeviceRevoked) EventType() string { return "DeviceRevoked" }

type DeviceRenamed struct {
	baseEvent
	ID   ID
	Name string
}

func (DeviceRenamed) EventType() string { return "DeviceRenamed" }

type DeviceLastSeen struct {
	baseEvent
	ID       ID
	LastSeen int64
}

func (DeviceLastSeen) EventType() string { return "DeviceLastSeen" }

type EncryptedDeviceAdded struct{ baseEvent }

func (EncryptedDeviceAdded) EventType() string { return "EncryptedDeviceAdded" }

type EncryptedDeviceRejected struct{ baseEvent }

func (EncryptedDeviceRejected) EventType() string { return "EncryptedDeviceRejected" }

type EncryptedDeviceUnmanageable struct {
	baseEvent
	ID ID
}

func (EncryptedDeviceUnmanageable) EventType() string { return "EncryptedDeviceUnmanageable" }

type EncryptedDeviceManageable struct {
	baseEvent
	ID ID
}

func (EncryptedDeviceManageable) EventType() string { return "EncryptedDeviceManageable" }

// --- User management ---------------------------------------------------------

type AddUserRequestRejected struct {
	baseEvent
	Peer string
}

func (AddUserRequestRejected) EventType() string { return "AddUserRequestRejected" }

type UserAdded struct {
	baseEvent
	User
}

func (UserAdded) EventType() string { return "UserAdded" }

// --- Direct messages ---------------------------------------------------------

type DisplayDirectMessage struct {
	baseEvent
	DirectMessage
}

func (DisplayDirectMessage) EventType() string { return "DisplayDirectMessage" }

type DisplaySentDirectMessage struct {
	baseEvent
	DirectMessage
}

func (DisplaySentDirectMessage) EventType() string { return "DisplaySentDirectMessage" }

type SetDMState struct {
	baseEvent
	ID    ID
	State DMState
}

func (SetDMState) EventType() string { return "SetDMState" }

func (UpdateDMRetention) EventType() string { return "DMRetentionChanged" }

func (UpdateDMClearHistory) EventType() string { return "DMChatHistoryCleared" }

// --- Group chats -------------------------------------------------------------

type OpenNewGroupChat struct {
	baseEvent
	Group
}

func (OpenNewGroupChat) EventType() string { return "OpenNewGroupChat" }

type SetGroupState struct {
	baseEvent
	Group
}

func (SetGroupState) EventType() string { return "SetGroupState" }

type DisplayGroupMessage struct {
	baseEvent
	GroupMessage
}

func (DisplayGroupMessage) EventType() string { return "DisplayGroupMessage" }

type DisplaySentGroupMessage struct {
	baseEvent
	GroupMessage
}

func (DisplaySentGroupMessage) EventType() string { return "DisplaySentGroupMessage" }

func (UpdateGroupInviteUser) EventType() string { return "InviteUser" }

func (UpdateGroupRemoveUser) EventType() string { return "RemoveUser" }

func (RemovedFromGroup) EventType() string { return "RemovedFromGroup" }

func (GroupDeleted) EventType() string { return "GroupDeleted" }

func (UpdateGroupName) EventType() string { return "RenameGroup" }

func (UpdateGroupRetention) EventType() string { return "GroupRetentionChanged" }

func (UpdateGroupClearHistory) EventType() string { return "GroupChatHistoryCleared" }

func (UpdateGroupAdminPromoted) EventType() string { return "AdminPromoted" }

func (UpdateGroupAdminDemoted) EventType() string { return "AdminDemoted" }

func (UpdateGroupUserManagementRestricted) EventType() string { return "UserManagementRestricted" }

func (UpdateGroupUserManagementUnrestricted) EventType() string { return "UserManagementUnrestricted" }

func (UpdateGroupEditsRestricted) EventType() string { return "GroupEditsRestricted" }

func (UpdateGroupEditsUnrestricted) EventType() string { return "GroupEditsUnrestricted" }

func (UpdateGroupPostingRestricted) EventType() string { return "PostingRestricted" }

func (UpdateGroupPostingUnrestricted) EventType() string { return "PostingUnrestricted" }

func (UserBlockedGroup) EventType() string { return "UserBlockedGroup" }

func (UpdateGroupUserChangedGroupImage) EventType() string { return "UserChangedGroupImage" }

func (UpdateGroupInviteRevoked) EventType() string { return "GroupInviteRevoked" }

func (UpdateGroupInviteAccepted) EventType() string { return "GroupInviteAccepted" }

func (UpdateGroupInviteRejected) EventType() string { return "GroupInviteRejected" }

type RollbackGroup struct {
	baseEvent
	ID ID
}

func (RollbackGroup) EventType() string { return "RollbackGroup" }

// --- Generic thread items ----------------------------------------------------

type DeleteItem struct {
	baseEvent
	ID ID
}

func (DeleteItem) EventType() string { return "DeleteItem" }

type MessageDelivered struct {
	baseEvent
	MessageID ID
	UserID    ID
}

func (MessageDelivered) EventType() string { return "MessageDelivered" }

type MarkMessageUndeliverable struct {
	baseEvent
	ID ID
}

func (MarkMessageUndeliverable) EventType() string { return "MarkMessageUndeliverable" }

type MessageSeen struct {
	baseEvent
	ID ID
}

func (MessageSeen) EventType() string { return "MessageSeen" }

type ReceivedReadReceipt struct {
	baseEvent
	ReadReceipt
}

func (ReceivedReadReceipt) EventType() string { return "ReceivedReadReceipt" }

type ShowTypingIndicator struct {
	baseEvent
	UserID   ID
	ThreadID ID
}

func (ShowTypingIndicator) EventType() string { return "ShowTypingIndicator" }

type HideTypingIndicator struct {
	baseEvent
	UserID   ID
	ThreadID ID
}

func (HideTypingIndicator) EventType() string { return "HideTypingIndicator" }

type CatchUpMessages struct {
	baseEvent
	Update      BulkUpdate
	InitialSync bool
}

func (CatchUpMessages) EventType() string { return "CatchUpMessages" }

type SetDraft struct {
	baseEvent
	Draft
}

func (SetDraft) EventType() string { return "SetDraft" }

// --- User settings and status ------------------------------------------------

type SetUserState struct {
	baseEvent
	User
}

func (SetUserState) EventType() string { return "SetUserState" }

func (UpdateUserUpdateName) EventType() string { return "UserNameUpdated" }

func (UpdateUserUpdateImage) EventType() string { return "UserImageUpdated" }

type UserOnline struct {
	baseEvent
	ID ID
}

func (UserOnline) EventType() string { return "UserOnline" }

type UserOffline struct {
	baseEvent
	ID ID
}

func (UserOffline) EventType() string { return "UserOffline" }

// --- Settings ----------------------------------------------------------------

type SetSettings struct {
	baseEvent
	Settings
}

func (SetSettings) EventType() string { return "SetSettings" }

// --- File management ---------------------------------------------------------

type FileCompleted struct {
	baseEvent
	ID ID
}

func (FileCompleted) EventType() string { return "FileCompleted" }

type FileDownloadProgress struct {
	baseEvent
	ID       ID
	Progress float64
}

func (FileDownloadProgress) EventType() string { return "FileDownloadProgress" }

// --- Notifications -----------------------------------------------------------

// PostNotification asks for an operating system notification: ID identifies it
// for a later ClearNotification, OpenThread is the thread to open when it is
// activated, and Icon is PNG bytes that may be empty.
type PostNotification struct {
	baseEvent
	ID         string
	Title      string
	Content    string
	OpenThread string
	Icon       []byte
}

func (PostNotification) EventType() string { return "PostNotification" }

type ClearNotification struct {
	baseEvent
	ID string
}

func (ClearNotification) EventType() string { return "ClearNotification" }
