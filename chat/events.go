package chat

import (
	"encoding/json"
	"errors"
)

// Event is an asynchronous update emitted by the chat engine.  Every concrete Event
// marshals directly to JSON using Go's default PascalCase field names.
type Event interface {
	EventType() string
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

type AnotherDeviceActive struct{}

func (AnotherDeviceActive) EventType() string { return "AnotherDeviceActive" }

type NoOtherDeviceActive struct{}

func (NoOtherDeviceActive) EventType() string { return "NoOtherDeviceActive" }

type Quit struct{}

func (Quit) EventType() string { return "Quit" }

// --- Network state -----------------------------------------------------------

type NetworkOnline struct{}

func (NetworkOnline) EventType() string { return "NetworkOnline" }

type NetworkOffline struct{}

func (NetworkOffline) EventType() string { return "NetworkOffline" }

// --- Profile creation and device pairing -------------------------------------

type ProfileSet struct {
	User   User
	Device Device
}

func (ProfileSet) EventType() string { return "ProfileSet" }

type NewSyncDeviceAdded struct{}

func (NewSyncDeviceAdded) EventType() string { return "NewSyncDeviceAdded" }

type SyncDeviceRequestAccepted struct {
	User       User
	Devices    []Device
	References bool
}

func (SyncDeviceRequestAccepted) EventType() string { return "SyncDeviceRequestAccepted" }

type SyncDeviceRequestRejected struct {
	Peer string
}

func (SyncDeviceRequestRejected) EventType() string { return "SyncDeviceRequestRejected" }

type SyncDeviceProfileRefused struct {
	Reason string
}

func (SyncDeviceProfileRefused) EventType() string { return "SyncDeviceProfileRefused" }

type InitialSyncStarting struct{}

func (InitialSyncStarting) EventType() string { return "InitialSyncStarting" }

type InitialSyncProgress struct {
	Completed int
	Total     int
}

func (InitialSyncProgress) EventType() string { return "InitialSyncProgress" }

type InitialSyncPreparing struct{}

func (InitialSyncPreparing) EventType() string { return "InitialSyncPreparing" }

type InitialSyncComplete struct{}

func (InitialSyncComplete) EventType() string { return "InitialSyncComplete" }

// --- Device management -------------------------------------------------------

type DeviceOnline struct {
	ID ID
}

func (DeviceOnline) EventType() string { return "DeviceOnline" }

type DeviceOffline struct {
	ID ID
}

func (DeviceOffline) EventType() string { return "DeviceOffline" }

type DeviceAdded struct {
	Device
}

func (DeviceAdded) EventType() string { return "DeviceAdded" }

type DeviceRevoked struct {
	ID ID
}

func (DeviceRevoked) EventType() string { return "DeviceRevoked" }

type DeviceRenamed struct {
	ID   ID
	Name string
}

func (DeviceRenamed) EventType() string { return "DeviceRenamed" }

type DeviceLastSeen struct {
	ID       ID
	LastSeen int64
}

func (DeviceLastSeen) EventType() string { return "DeviceLastSeen" }

type DeviceListenerAdded struct {
	DeviceID ID
	Listener Listener
}

func (DeviceListenerAdded) EventType() string { return "DeviceListenerAdded" }

type EncryptedDeviceAdded struct{}

func (EncryptedDeviceAdded) EventType() string { return "EncryptedDeviceAdded" }

type EncryptedDeviceRejected struct{}

func (EncryptedDeviceRejected) EventType() string { return "EncryptedDeviceRejected" }

type EncryptedDeviceUnmanageable struct {
	ID ID
}

func (EncryptedDeviceUnmanageable) EventType() string { return "EncryptedDeviceUnmanageable" }

type EncryptedDeviceManageable struct {
	ID ID
}

func (EncryptedDeviceManageable) EventType() string { return "EncryptedDeviceManageable" }

// --- User management ---------------------------------------------------------

type AddUserRequestRejected struct {
	Peer string
}

func (AddUserRequestRejected) EventType() string { return "AddUserRequestRejected" }

type UserAdded struct {
	User
}

func (UserAdded) EventType() string { return "UserAdded" }

// --- Direct messages ---------------------------------------------------------

type DisplayDirectMessage struct {
	DirectMessage
}

func (DisplayDirectMessage) EventType() string { return "DisplayDirectMessage" }

type DisplaySentDirectMessage struct {
	DirectMessage
}

func (DisplaySentDirectMessage) EventType() string { return "DisplaySentDirectMessage" }

type SetDMState struct {
	ID    ID
	State DMState
}

func (SetDMState) EventType() string { return "SetDMState" }

func (UpdateDMRetention) EventType() string { return "DMRetentionChanged" }

func (UpdateDMClearHistory) EventType() string { return "DMChatHistoryCleared" }

// --- Group chats -------------------------------------------------------------

type OpenNewGroupChat struct {
	Group
}

func (OpenNewGroupChat) EventType() string { return "OpenNewGroupChat" }

type SetGroupState struct {
	Group
}

func (SetGroupState) EventType() string { return "SetGroupState" }

type DisplayGroupMessage struct {
	GroupMessage
}

func (DisplayGroupMessage) EventType() string { return "DisplayGroupMessage" }

type DisplaySentGroupMessage struct {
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
	ID ID
}

func (RollbackGroup) EventType() string { return "RollbackGroup" }

// --- Generic thread items ----------------------------------------------------

type DeleteItem struct {
	ID ID
}

func (DeleteItem) EventType() string { return "DeleteItem" }

type MessageDelivered struct {
	MessageID ID
	UserID    ID
}

func (MessageDelivered) EventType() string { return "MessageDelivered" }

type MarkMessageUndeliverable struct {
	ID ID
}

func (MarkMessageUndeliverable) EventType() string { return "MarkMessageUndeliverable" }

type MessageSeen struct {
	ID ID
}

func (MessageSeen) EventType() string { return "MessageSeen" }

type ReceivedReadReceipt struct {
	ReadReceipt
}

func (ReceivedReadReceipt) EventType() string { return "ReceivedReadReceipt" }

type ShowTypingIndicator struct {
	UserID   ID
	ThreadID ID
}

func (ShowTypingIndicator) EventType() string { return "ShowTypingIndicator" }

type HideTypingIndicator struct {
	UserID   ID
	ThreadID ID
}

func (HideTypingIndicator) EventType() string { return "HideTypingIndicator" }

type CatchUpMessages struct {
	Update      BulkUpdate
	InitialSync bool
}

func (CatchUpMessages) EventType() string { return "CatchUpMessages" }

type SetDraft struct {
	Draft
}

func (SetDraft) EventType() string { return "SetDraft" }

// --- User settings and status ------------------------------------------------

type SetUserState struct {
	User
}

func (SetUserState) EventType() string { return "SetUserState" }

func (UpdateUserUpdateName) EventType() string { return "UserNameUpdated" }

func (UpdateUserUpdateImage) EventType() string { return "UserImageUpdated" }

type UserOnline struct {
	ID ID
}

func (UserOnline) EventType() string { return "UserOnline" }

type UserOffline struct {
	ID ID
}

func (UserOffline) EventType() string { return "UserOffline" }

// --- Settings ----------------------------------------------------------------

type SetSettings struct {
	Settings
}

func (SetSettings) EventType() string { return "SetSettings" }

// --- File management ---------------------------------------------------------

type FileCompleted struct {
	ID ID
}

func (FileCompleted) EventType() string { return "FileCompleted" }

type FileDownloadProgress struct {
	ID       ID
	Progress float64
}

func (FileDownloadProgress) EventType() string { return "FileDownloadProgress" }

// --- Notifications -----------------------------------------------------------

// NotificationKind identifies why PostNotification was emitted so user
// interfaces can render localized notification text from their own string
// catalog rather than displaying engine-authored English.
type NotificationKind string

const (
	NotificationDirectMessage NotificationKind = "DirectMessage"
	NotificationGroupMessage  NotificationKind = "GroupMessage"
	NotificationGroupAdded    NotificationKind = "GroupAdded"
	NotificationGroupInvited  NotificationKind = "GroupInvited"
)

// PostNotification asks for an operating system notification.  ID identifies it
// for a later ClearNotification, OpenThread is the thread to open when it is
// activated, and Icon is PNG bytes that may be empty.  Kind determines which
// fields are populated:
//   - NotificationDirectMessage: AuthorID, AuthorName, Text, ImageCount, FileCount
//   - NotificationGroupMessage:  GroupName, AuthorID, AuthorName, Text, ImageCount, FileCount
//   - NotificationGroupAdded:    GroupName
//   - NotificationGroupInvited:  GroupName
type PostNotification struct {
	ID         string
	Kind       NotificationKind
	OpenThread string
	Icon       []byte
	AuthorID   ID
	AuthorName string
	GroupName  string
	Text       string
	ImageCount int
	FileCount  int
}

func (PostNotification) EventType() string { return "PostNotification" }

type ClearNotification struct {
	ID string
}

func (ClearNotification) EventType() string { return "ClearNotification" }

// --- Action results and async responses --------------------------------------

// ErrorCode is a machine-readable error classification attached to ActionResult
// when a UI needs to branch on why an action failed (for example, showing a
// specific message on ErrorWrongPassword or suppressing errors on
// ErrorSyncRequestCancelled).  Empty when an action succeeded or failed with an
// untyped error.
type ErrorCode string

const (
	ErrorNone                  ErrorCode = ""
	ErrorWrongPassword         ErrorCode = "WrongPassword"
	ErrorPasswordRequired      ErrorCode = "PasswordRequired"
	ErrorKeystoreUnavailable   ErrorCode = "KeystoreUnavailable"
	ErrorKeystoreSecretMissing ErrorCode = "KeystoreSecretMissing"
	ErrorRollUnfinished        ErrorCode = "RollUnfinished"
	ErrorInstallUnwrapped      ErrorCode = "InstallUnwrapped"
	ErrorSyncRequestCancelled  ErrorCode = "SyncRequestCancelled"
	ErrorFileTooBig            ErrorCode = "FileTooBig"
	ErrorFileEmpty             ErrorCode = "FileEmpty"
)

func errorCodeFor(err error) ErrorCode {
	switch {
	case errors.Is(err, ErrWrongPassword):
		return ErrorWrongPassword
	case errors.Is(err, ErrPasswordRequired):
		return ErrorPasswordRequired
	case errors.Is(err, ErrKeystoreUnavailable):
		return ErrorKeystoreUnavailable
	case errors.Is(err, ErrKeystoreSecretMissing):
		return ErrorKeystoreSecretMissing
	case errors.Is(err, ErrRollUnfinished):
		return ErrorRollUnfinished
	case errors.Is(err, ErrInstallUnwrapped):
		return ErrorInstallUnwrapped
	case errors.Is(err, ErrSyncRequestCancelled):
		return ErrorSyncRequestCancelled
	case errors.Is(err, ErrFileTooBig):
		return ErrorFileTooBig
	case errors.Is(err, ErrFileEmpty):
		return ErrorFileEmpty
	default:
		return ErrorNone
	}
}

// ActionResult reports the completion of a tracked asynchronous Engine action.
// ActionID echoes back the ID supplied by the caller.
type ActionResult struct {
	ActionID  ID
	OK        bool
	ErrorCode ErrorCode
	Error     string
}

func (ActionResult) EventType() string { return "ActionResult" }

type SetSecurityStatus struct {
	Status SecurityStatus
}

func (SetSecurityStatus) EventType() string { return "SetSecurityStatus" }

type RecoveryCodeCreated struct {
	ActionID ID
	Code     string
}

func (RecoveryCodeCreated) EventType() string { return "RecoveryCodeCreated" }

type AddUserString struct {
	ActionID ID
	Value    string
}

func (AddUserString) EventType() string { return "AddUserString" }

type SyncString struct {
	ActionID ID
	Value    string
}

func (SyncString) EventType() string { return "SyncString" }

// DMHistory delivers the saved conversation history for a DM thread when it
// transitions from closed to open.
type DMHistory struct {
	UserID  ID
	History InitialState
}

func (DMHistory) EventType() string { return "DMHistory" }

// ThreadHistoryPage delivers an older page of conversation history requested via
// LoadThreadHistory.  History carries only the paged messages, status updates in
// that window, and pending FileProgress for those messages.
type ThreadHistoryPage struct {
	Thread     ID
	IsGroup    bool
	HasMore    bool
	NextCursor HistoryCursor
	History    InitialState
}

func (ThreadHistoryPage) EventType() string { return "ThreadHistoryPage" }
