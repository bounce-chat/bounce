package chat

import "io"

type User struct {
	ID               ID
	Name             string
	Images           []ID
	State            DMState
	IntroductionTime int64
	Alias            string
	Notes            string
	Blocked          bool
}

type Settings struct {
	DefaultGroupRetention          int64
	DefaultSendReadReceipts        bool
	DefaultSendTypingIndicators    bool
	NewGroupRestrictUserManagement bool
	NewGroupRestrictGroupEdits     bool
	NewGroupRestrictPosting        bool
	AutoJoinGroups                 int
	DefaultDMRetention             int64
}

type Listener struct {
	Network   string
	Address   string
	Timestamp int64
}

type Device struct {
	ID        ID
	Name      string
	Listeners []Listener
	LastSeen  int64
	CreatedAt int64
	Local     bool
	Encrypted bool
	Online    bool
}

type DMState struct {
	Open                           bool
	Retention                      int64
	MutedUntil                     int64
	LastActivity                   int64
	OverrideReadReceiptSetting     bool
	ReadReceiptsEnabled            bool
	OverrideTypingIndicatorSetting bool
	TypingIndicatorsEnabled        bool
	LastOpened                     int64
}

type FileAttachment struct {
	ID       ID
	Name     string
	Size     int64
	Progress float64
}

type OutgoingAttachment struct {
	Name   string
	Size   int64
	Reader io.ReadCloser // Source of the file may either be a reader or a location the platform can open, set
	Source string        // either one.  Readers are closed after they are used.
	Image  *ImageInfo

	// A file too large to embed is served from its Source for as long as the message lives.  CopyIn is for a
	// source that cannot be relied on for that long, such as a file in cloud storage: the engine then copies
	// the file from the Reader into its blobs directory and serves that copy, which is deleted with the message.
	CopyIn bool
}

type ImageInfo struct {
	Width    int
	Height   int
	BlurHash string
}

type ImageAttachment struct {
	ID       ID
	Name     string
	Size     int64
	Width    int
	Height   int
	BlurHash string
}

type DirectMessage struct {
	ID               ID
	Author           ID
	Thread           ID
	WrittenAt        int64
	SavedAt          int64
	ExpiresAt        int64
	Text             string
	Seen             bool
	Undeliverable    bool
	ImageAttachments []ImageAttachment
	FileAttachments  []FileAttachment
	ReadReceipts     []ReadReceipt
	DeliveredTo      []ID
	ActionID         ID // Only in DisplaySentDirectMessage: the actionID the sender passed to SendDirectMessage
}

type UpdateDMRetention struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
	Retention int64
}

type UpdateDMClearHistory struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
	ClearTime int64
}

type Group struct {
	ID                             ID
	Name                           string
	Images                         []ID
	Users                          []User
	Admins                         []ID
	Invites                        []User
	InvitedBy                      ID
	InvitedAt                      int64
	AcceptedAt                     int64
	BlockedUsers                   []ID
	Retention                      int64
	MutedUntil                     int64
	LastActivity                   int64
	CreatedBy                      ID
	CreatedAt                      int64
	RestrictUserManagement         bool
	RestrictGroupEdits             bool
	RestrictPosting                bool
	OverrideReadReceiptSetting     bool
	ReadReceiptsEnabled            bool
	OverrideTypingIndicatorSetting bool
	TypingIndicatorsEnabled        bool
	LastOpened                     int64
}

type NewGroup struct {
	Name                   string
	Image                  []byte
	InitialInvites         []ID
	Retention              int64
	RestrictUserManagement bool
	RestrictGroupEdits     bool
	RestrictPosting        bool
}

type GroupMessage struct {
	ID               ID
	Author           ID
	Thread           ID
	WrittenAt        int64
	SavedAt          int64
	ExpiresAt        int64
	Text             string
	Seen             bool
	Undeliverable    bool
	ImageAttachments []ImageAttachment
	FileAttachments  []FileAttachment
	ReadReceipts     []ReadReceipt
	DeliveredTo      []ID
	ActionID         ID // Only in DisplaySentGroupMessage: the actionID the sender passed to SendGroupMessage
}

type UpdateGroupRetention struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
	Retention int64
}

type UpdateGroupName struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
	Name      string
}

type UpdateGroupInviteUser struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
	User      User
}

type UpdateGroupRemoveUser struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
	User      ID
}

type UpdateGroupClearHistory struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
	ClearTime int64
}

type UpdateGroupAdminPromoted struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
	UserID    ID
}

type UpdateGroupAdminDemoted struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
	UserID    ID
}

type UpdateGroupUserManagementRestricted struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type UpdateGroupUserManagementUnrestricted struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type UpdateGroupEditsRestricted struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type UpdateGroupEditsUnrestricted struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type UpdateGroupPostingRestricted struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type UpdateGroupPostingUnrestricted struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type RemovedFromGroup struct {
	Group ID
	Actor ID
}

type GroupDeleted struct {
	Group ID
	Actor ID
}

type UserBlockedGroup struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type UpdateGroupUserChangedGroupImage struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type UpdateGroupInviteRevoked struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	UserID    ID
	Seen      bool
}

type UpdateGroupInviteAccepted struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type UpdateGroupInviteRejected struct {
	ID        ID
	Thread    ID
	Actor     ID
	Timestamp int64
	Seen      bool
}

type UpdateUserUpdateName struct {
	ID        ID
	User      ID
	OldName   string
	Name      string
	Timestamp int64
}

type UpdateUserUpdateImage struct {
	ID        ID
	User      ID
	Timestamp int64
}

type ReadReceipt struct {
	ID     ID
	Actor  ID
	Target ID
}

type FileProgress struct {
	ID       ID
	Progress float64
}

type Draft struct {
	Thread ID
	Text   string
}

// HistoryCursor identifies the exclusive upper boundary to pass back to
// LoadThreadHistory when fetching the next older page of a thread.
type HistoryCursor struct {
	Timestamp int64
	SavedAt   int64
	ID        ID
}

func (c HistoryCursor) IsSet() bool {
	return c.Timestamp != 0 || c.SavedAt != 0 || c.ID != NilID
}

// ThreadHistoryState reports the total unread message count for an open thread,
// whether older timeline items remain in the database beyond those included in
// InitialState or DMHistory, and the cursor to fetch the next older page.
type ThreadHistoryState struct {
	Thread      ID
	IsGroup     bool
	UnreadCount int
	HasMore     bool
	NextCursor  HistoryCursor
}

type BulkUpdate struct {
	Source         ID
	Seen           []ID
	GroupMessages  map[ID][]GroupMessage
	DirectMessages map[ID][]DirectMessage
	ReadReceipts   map[ID][]ReadReceipt
}

type InitialState struct {
	DeviceRevoked                          bool
	NetworkOnline                          bool
	SecurityStatus                         SecurityStatus
	Profile                                *User
	Settings                               Settings
	SyncDevices                            []Device
	Users                                  []User
	Groups                                 []Group
	DirectMessages                         []DirectMessage
	UpdateDMRetentions                     []UpdateDMRetention
	UpdateDMClearHistories                 []UpdateDMClearHistory
	GroupMessages                          []GroupMessage
	UpdateGroupRetentions                  []UpdateGroupRetention
	UpdateGroupNames                       []UpdateGroupName
	UpdateGroupInvitedUsers                []UpdateGroupInviteUser
	UpdateGroupRemoveUsers                 []UpdateGroupRemoveUser
	UpdateGroupClearHistories              []UpdateGroupClearHistory
	UpdateGroupAdminPromotions             []UpdateGroupAdminPromoted
	UpdateGroupAdminDemotions              []UpdateGroupAdminDemoted
	UpdateGroupUserManagementsRestricted   []UpdateGroupUserManagementRestricted
	UpdateGroupUserManagementsUnrestricted []UpdateGroupUserManagementUnrestricted
	UpdateGroupEditsRestricted             []UpdateGroupEditsRestricted
	UpdateGroupEditsUnrestricted           []UpdateGroupEditsUnrestricted
	UpdateGroupPostingsRestricted          []UpdateGroupPostingRestricted
	UpdateGroupPostingsUnrestricted        []UpdateGroupPostingUnrestricted
	UpdateGroupUserBlockedGroups           []UserBlockedGroup // TODO: make name consistent?
	UpdateGroupUserChangedGroupImages      []UpdateGroupUserChangedGroupImage
	UpdateGroupRevokedInvites              []UpdateGroupInviteRevoked
	UpdateGroupAcceptedInvites             []UpdateGroupInviteAccepted
	UpdateGroupRejectedInvites             []UpdateGroupInviteRejected
	UpdateUserUpdateNames                  []UpdateUserUpdateName
	UpdateUserUpdateImages                 []UpdateUserUpdateImage
	FileProgress                           []FileProgress
	Drafts                                 []Draft
	ThreadStates                           []ThreadHistoryState
}

// Frames that support being marked as read
const TypeDirectMessage = "DirectMessage"
const TypeUpdateDM = "UpdateDM"
const TypeGroupMessage = "GroupMessage"
const TypeUpdateGroup = "UpdateGroup"
const TypeGroupCreation = "GroupCreation" // TODO: include this?
const TypeUpdateUser = "UpdateUser"
