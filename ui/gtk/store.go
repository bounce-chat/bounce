package gtk

import (
	"sort"
	"strings"
	"time"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

// ThreadKind distinguishes direct-message threads from group threads even if IDs ever collided (SA2-40).
type ThreadKind int

const (
	ThreadDM ThreadKind = iota + 1
	ThreadGroup
)

// ThreadKey uniquely addresses a conversation thread.
type ThreadKey struct {
	Kind ThreadKind
	ID   chat.ID
}

type TimelineKind int

const (
	TimelineMessage TimelineKind = iota + 1
	TimelineSystem
)

type SystemEventKind int

const (
	SysRetentionChanged SystemEventKind = iota + 1
	SysHistoryCleared
	SysGroupCreated
	SysGroupRenamed
	SysUserInvited
	SysUserRemoved
	SysInviteRevoked
	SysInviteAccepted
	SysInviteRejected
	SysAdminPromoted
	SysAdminDemoted
	SysUserMgmtRestricted
	SysUserMgmtUnrestricted
	SysGroupEditsRestricted
	SysGroupEditsUnrestricted
	SysPostingRestricted
	SysPostingUnrestricted
	SysUserBlockedGroup
	SysGroupImageChanged
	SysUserNameChanged
	SysUserImageChanged
)

type SystemEvent struct {
	Kind      SystemEventKind
	Actor     chat.ID
	Target    chat.ID
	Text      string
	OldText   string
	Retention int64
}

type TimelineItem struct {
	ID            chat.ID
	Kind          TimelineKind
	FrameType     string
	Author        chat.ID
	Timestamp     int64
	SavedAt       int64
	ExpiresAt     int64
	Text          string
	Seen          bool
	Undeliverable bool
	Pending       bool
	ActionID      chat.ID
	Images        []chat.ImageAttachment
	Files         []chat.FileAttachment
	ReadReceipts  []chat.ReadReceipt
	DeliveredTo   []chat.ID
	System        SystemEvent
}

// ThreadSummary is the precomputed row model for the Thread List.
type ThreadSummary struct {
	Key            ThreadKey
	Title          string
	Preview        string
	Timestamp      int64
	SortTimestamp  int64
	UnreadCount    int
	Online         bool
	Muted          bool
	IsNoteToSelf   bool
	IsPendingInv   bool
	Blocked        bool
	Images         []chat.ID
	DeliveryStatus DeliveryState
}

// EventEffect describes side effects a Store.ApplyEvent call requires from the UI controller.
type EventEffect struct {
	RefreshThreads       bool
	RefreshConversations []ThreadKey
	RefreshAllConvs      bool
	RefreshContacts      bool
	RefreshGroupsChanged bool
	RefreshDevices       bool
	RefreshSettings      bool
	RefreshBanners       bool
	RefreshUserID        chat.ID
	ReopenDM             []chat.ID
	CloseGroup           chat.ID
	GroupRemovedNotice   *GroupNotice
	GroupDeletedNotice   *GroupNotice
	NewUserAdded         *chat.User
	OpenedNewGroup       *chat.Group
	UnmanageableDevice   chat.ID
	ManageableDevice     chat.ID
	IncomingActiveMsg    string
}

func (eff *EventEffect) addConv(key ThreadKey) {
	if key.ID == chat.NilID {
		return
	}
	for _, existing := range eff.RefreshConversations {
		if existing == key {
			return
		}
	}
	eff.RefreshConversations = append(eff.RefreshConversations, key)
}

func (eff *EventEffect) affectsConv(key ThreadKey) bool {
	if key.ID == chat.NilID {
		return false
	}
	if eff.RefreshAllConvs {
		return true
	}
	for _, k := range eff.RefreshConversations {
		if k == key {
			return true
		}
	}
	return false
}

func (eff *EventEffect) affectsDM(uid chat.ID) bool {
	return eff.affectsConv(ThreadKey{Kind: ThreadDM, ID: uid})
}

func (eff *EventEffect) affectsGroup(gid chat.ID) bool {
	return eff.affectsConv(ThreadKey{Kind: ThreadGroup, ID: gid})
}

type GroupNotice struct {
	GroupID   chat.ID
	GroupName string
	ActorName string
	WasInvite bool
}

type timelineLoc struct {
	key ThreadKey
	idx int
}

// Store holds the UI's canonical in-memory state. All mutations run on a single owner thread (or under caller lock).
type Store struct {
	Initialized          bool
	DeviceRevoked        bool
	NetworkOnline        bool
	HasBeenOnline        bool
	InitialSyncing       bool
	InitialSyncProgress  float64
	InitialSyncCompleted int
	InitialSyncTotal     int
	InitialSyncPreparing bool
	SecurityStatus       chat.SecurityStatus
	Profile              *chat.User
	Settings             chat.Settings

	Users                map[chat.ID]*chat.User
	OnlineUsers          map[chat.ID]bool
	Groups               map[chat.ID]*chat.Group
	Devices              map[chat.ID]*chat.Device
	Timelines            map[ThreadKey][]TimelineItem
	ThreadHasMore        map[ThreadKey]bool
	ThreadNextCursor     map[ThreadKey]chat.HistoryCursor
	ThreadLoadingOlder   map[ThreadKey]bool
	ThreadUnloadedUnread map[ThreadKey]int
	timelineIndex        map[chat.ID]timelineLoc
	multiTimelineIndex   map[chat.ID]map[ThreadKey]int
	Drafts               map[chat.ID]string
	Typing               map[chat.ID]map[chat.ID]bool
	FileProgress         map[chat.ID]float64
	UnmanageableDevices  map[chat.ID]bool
	ScrollToTopLatch     chat.ID
}

func newStore() *Store {
	return &Store{
		Users:                make(map[chat.ID]*chat.User),
		OnlineUsers:          make(map[chat.ID]bool),
		Groups:               make(map[chat.ID]*chat.Group),
		Devices:              make(map[chat.ID]*chat.Device),
		Timelines:            make(map[ThreadKey][]TimelineItem),
		ThreadHasMore:        make(map[ThreadKey]bool),
		ThreadNextCursor:     make(map[ThreadKey]chat.HistoryCursor),
		ThreadLoadingOlder:   make(map[ThreadKey]bool),
		ThreadUnloadedUnread: make(map[ThreadKey]int),
		timelineIndex:        make(map[chat.ID]timelineLoc),
		multiTimelineIndex:   make(map[chat.ID]map[ThreadKey]int),
		Drafts:               make(map[chat.ID]string),
		Typing:               make(map[chat.ID]map[chat.ID]bool),
		FileProgress:         make(map[chat.ID]float64),
		UnmanageableDevices:  make(map[chat.ID]bool),
	}
}

func (s *Store) SelfID() chat.ID {
	if s.Profile == nil {
		return chat.NilID
	}
	return s.Profile.ID
}

func (s *Store) IsNoteToSelf(key ThreadKey) bool {
	return key.Kind == ThreadDM && s.Profile != nil && key.ID == s.Profile.ID
}

func (s *Store) DisplayName(id chat.ID) string {
	if id == chat.NilID {
		return ""
	}
	if s.Profile != nil && id == s.Profile.ID {
		if s.Profile.Name != "" {
			return s.Profile.Name
		}
		return i18n.ConvSysYou()
	}
	if u, ok := s.Users[id]; ok {
		if strings.TrimSpace(u.Alias) != "" {
			return u.Alias
		}
		if strings.TrimSpace(u.Name) != "" {
			return u.Name
		}
		return i18n.ContactUnnamed()
	}
	for _, g := range s.Groups {
		for _, u := range g.Users {
			if u.ID == id {
				if strings.TrimSpace(u.Alias) != "" {
					return u.Alias
				}
				if strings.TrimSpace(u.Name) != "" {
					return u.Name
				}
			}
		}
		for _, u := range g.Invites {
			if u.ID == id {
				if strings.TrimSpace(u.Alias) != "" {
					return u.Alias
				}
				if strings.TrimSpace(u.Name) != "" {
					return u.Name
				}
			}
		}
	}
	return ""
}

func (s *Store) UserSelfName(id chat.ID) string {
	if s.Profile != nil && id == s.Profile.ID {
		return s.Profile.Name
	}
	if u, ok := s.Users[id]; ok {
		return u.Name
	}
	return ""
}

func (s *Store) IsGroupInvite(g *chat.Group) bool {
	return g != nil && g.AcceptedAt == 0 && g.InvitedAt != 0
}

func (s *Store) IsGroupAdmin(g *chat.Group, uid chat.ID) bool {
	if g == nil || uid == chat.NilID {
		return false
	}
	for _, a := range g.Admins {
		if a == uid {
			return true
		}
	}
	return false
}

func (s *Store) CanEditGroup(g *chat.Group) bool {
	if g == nil || s.IsGroupInvite(g) {
		return false
	}
	if !g.RestrictGroupEdits {
		return true
	}
	return s.IsGroupAdmin(g, s.SelfID())
}

func (s *Store) CanManageGroupUsers(g *chat.Group) bool {
	if g == nil || s.IsGroupInvite(g) {
		return false
	}
	if !g.RestrictUserManagement {
		return true
	}
	return s.IsGroupAdmin(g, s.SelfID())
}

func (s *Store) CanPostInGroup(g *chat.Group) bool {
	if g == nil || s.IsGroupInvite(g) {
		return false
	}
	if !g.RestrictPosting {
		return true
	}
	return s.IsGroupAdmin(g, s.SelfID())
}

func (s *Store) ShouldShowRecoveryBanner(dismissed bool) bool {
	if dismissed {
		return false
	}
	if !s.SecurityStatus.KeystoreUsed && !s.SecurityStatus.PasswordSet {
		return false
	}
	if s.SecurityStatus.RecoveryCodeCreatedAt != 0 {
		return false
	}
	return len(s.Users) > 1
}

func (s *Store) ApplyInitialState(st chat.InitialState) {
	s.Initialized = true
	s.DeviceRevoked = st.DeviceRevoked
	s.NetworkOnline = st.NetworkOnline
	if st.NetworkOnline {
		s.HasBeenOnline = true
	}
	s.SecurityStatus = st.SecurityStatus
	if st.Profile != nil {
		p := *st.Profile
		s.Profile = &p
	} else {
		s.Profile = nil
	}
	s.Settings = st.Settings

	s.Users = make(map[chat.ID]*chat.User, len(st.Users)+1)
	for i := range st.Users {
		u := st.Users[i]
		s.Users[u.ID] = &u
	}
	if s.Profile != nil {
		if _, exists := s.Users[s.Profile.ID]; !exists {
			u := *s.Profile
			s.Users[u.ID] = &u
		}
	}
	s.Groups = make(map[chat.ID]*chat.Group, len(st.Groups))
	for i := range st.Groups {
		g := st.Groups[i]
		s.Groups[g.ID] = &g
	}
	s.Devices = make(map[chat.ID]*chat.Device, len(st.SyncDevices))
	for i := range st.SyncDevices {
		d := st.SyncDevices[i]
		s.Devices[d.ID] = &d
	}
	s.Timelines = make(map[ThreadKey][]TimelineItem)
	s.ThreadHasMore = make(map[ThreadKey]bool, len(st.ThreadStates))
	s.ThreadNextCursor = make(map[ThreadKey]chat.HistoryCursor, len(st.ThreadStates))
	s.ThreadLoadingOlder = make(map[ThreadKey]bool)
	s.ThreadUnloadedUnread = make(map[ThreadKey]int)
	s.timelineIndex = make(map[chat.ID]timelineLoc)
	s.multiTimelineIndex = make(map[chat.ID]map[ThreadKey]int)
	s.Drafts = make(map[chat.ID]string, len(st.Drafts))
	for _, d := range st.Drafts {
		if d.Text != "" {
			s.Drafts[d.Thread] = d.Text
		}
	}
	s.FileProgress = make(map[chat.ID]float64, len(st.FileProgress))
	for _, fp := range st.FileProgress {
		s.FileProgress[fp.ID] = fp.Progress
	}

	for _, ts := range st.ThreadStates {
		key := ThreadKey{Kind: ThreadDM, ID: ts.Thread}
		if ts.IsGroup {
			key.Kind = ThreadGroup
		}
		if ts.HasMore {
			s.ThreadHasMore[key] = true
		}
	}
	s.ingestHistoryPayload(st, nil, true)
	s.applyThreadHistoryStates(st.ThreadStates)
}

func (s *Store) applyThreadHistoryStates(states []chat.ThreadHistoryState) {
	for _, ts := range states {
		key := ThreadKey{Kind: ThreadDM, ID: ts.Thread}
		if ts.IsGroup {
			key.Kind = ThreadGroup
		}
		if ts.HasMore && ts.NextCursor.IsSet() {
			s.ThreadHasMore[key] = true
			s.ThreadNextCursor[key] = ts.NextCursor
		} else {
			delete(s.ThreadHasMore, key)
			delete(s.ThreadNextCursor, key)
		}
		loadedUnread := s.loadedUnreadCount(key)
		if ts.UnreadCount > loadedUnread {
			s.ThreadUnloadedUnread[key] = ts.UnreadCount - loadedUnread
		} else {
			delete(s.ThreadUnloadedUnread, key)
		}
	}
}

func (s *Store) ApplyDMHistory(userID chat.ID, history chat.InitialState) {
	key := ThreadKey{Kind: ThreadDM, ID: userID}
	s.deleteThreadTimeline(key)
	for _, fp := range history.FileProgress {
		s.FileProgress[fp.ID] = fp.Progress
	}
	s.ingestHistoryPayload(history, &key, false)
	s.applyThreadHistoryStates(history.ThreadStates)
}

func (s *Store) ApplyThreadHistoryPage(page chat.ThreadHistoryPage) {
	key := ThreadKey{Kind: ThreadDM, ID: page.Thread}
	if page.IsGroup {
		key.Kind = ThreadGroup
	}
	delete(s.ThreadLoadingOlder, key)
	if page.HasMore && page.NextCursor.IsSet() {
		s.ThreadHasMore[key] = true
		s.ThreadNextCursor[key] = page.NextCursor
	} else {
		delete(s.ThreadHasMore, key)
		delete(s.ThreadNextCursor, key)
	}
	for _, fp := range page.History.FileProgress {
		s.FileProgress[fp.ID] = fp.Progress
	}
	self := s.SelfID()
	newlyAddedUnread := 0
	for _, m := range page.History.DirectMessages {
		if _, _, exists := s.findTimelineItem(m.ID); !exists && !m.Seen && m.Author != self {
			newlyAddedUnread++
		}
	}
	for _, m := range page.History.GroupMessages {
		if _, _, exists := s.findTimelineItem(m.ID); !exists && !m.Seen && m.Author != self {
			newlyAddedUnread++
		}
	}
	s.ingestHistoryPayload(page.History, &key, false)
	if !page.HasMore {
		delete(s.ThreadUnloadedUnread, key)
	} else if newlyAddedUnread > 0 {
		rem := s.ThreadUnloadedUnread[key] - newlyAddedUnread
		if rem > 0 {
			s.ThreadUnloadedUnread[key] = rem
		} else {
			delete(s.ThreadUnloadedUnread, key)
		}
	}
}

func (s *Store) NextHistoryCursor(key ThreadKey) (chat.HistoryCursor, bool) {
	c, ok := s.ThreadNextCursor[key]
	if !ok || !c.IsSet() {
		return chat.HistoryCursor{}, false
	}
	return c, true
}

func (s *Store) ingestHistoryPayload(st chat.InitialState, scopedThread *ThreadKey, respectWindow bool) {
	for _, m := range st.DirectMessages {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadDM, ID: m.Thread}, dmToTimelineItem(m))
	}
	for _, u := range st.UpdateDMRetentions {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadDM, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateDM,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysRetentionChanged, Actor: u.Actor, Retention: u.Retention},
		})
	}
	for _, u := range st.UpdateDMClearHistories {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadDM, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateDM,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysHistoryCleared, Actor: u.Actor},
		})
	}
	for _, m := range st.GroupMessages {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: m.Thread}, groupMsgToTimelineItem(m))
	}
	for _, u := range st.UpdateGroupRetentions {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysRetentionChanged, Actor: u.Actor, Retention: u.Retention},
		})
	}
	for _, u := range st.UpdateGroupNames {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysGroupRenamed, Actor: u.Actor, Text: u.Name},
		})
	}
	for _, u := range st.UpdateGroupInvitedUsers {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysUserInvited, Actor: u.Actor, Target: u.User.ID, Text: u.User.Name},
		})
	}
	for _, u := range st.UpdateGroupRemoveUsers {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysUserRemoved, Actor: u.Actor, Target: u.User},
		})
	}
	for _, u := range st.UpdateGroupClearHistories {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysHistoryCleared, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupAdminPromotions {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysAdminPromoted, Actor: u.Actor, Target: u.UserID},
		})
	}
	for _, u := range st.UpdateGroupAdminDemotions {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysAdminDemoted, Actor: u.Actor, Target: u.UserID},
		})
	}
	for _, u := range st.UpdateGroupUserManagementsRestricted {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysUserMgmtRestricted, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupUserManagementsUnrestricted {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysUserMgmtUnrestricted, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupEditsRestricted {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysGroupEditsRestricted, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupEditsUnrestricted {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysGroupEditsUnrestricted, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupPostingsRestricted {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysPostingRestricted, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupPostingsUnrestricted {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysPostingUnrestricted, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupUserBlockedGroups {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysUserBlockedGroup, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupUserChangedGroupImages {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysGroupImageChanged, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupRevokedInvites {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysInviteRevoked, Actor: u.Actor, Target: u.UserID},
		})
	}
	for _, u := range st.UpdateGroupAcceptedInvites {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysInviteAccepted, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateGroupRejectedInvites {
		s.upsertTimelineItem(ThreadKey{Kind: ThreadGroup, ID: u.Thread}, TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: u.Actor, Timestamp: u.Timestamp, Seen: u.Seen,
			System: SystemEvent{Kind: SysInviteRejected, Actor: u.Actor},
		})
	}
	for _, u := range st.UpdateUserUpdateNames {
		item := TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateUser,
			Author: u.User, Timestamp: u.Timestamp, Seen: true,
			System: SystemEvent{Kind: SysUserNameChanged, Actor: u.User, OldText: u.OldName, Text: u.Name},
		}
		if scopedThread != nil {
			s.upsertTimelineItem(*scopedThread, item)
		} else {
			s.addUserUpdateToThreads(u.User, item, respectWindow)
		}
	}
	for _, u := range st.UpdateUserUpdateImages {
		item := TimelineItem{
			ID: u.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateUser,
			Author: u.User, Timestamp: u.Timestamp, Seen: true,
			System: SystemEvent{Kind: SysUserImageChanged, Actor: u.User},
		}
		if scopedThread != nil {
			s.upsertTimelineItem(*scopedThread, item)
		} else {
			s.addUserUpdateToThreads(u.User, item, respectWindow)
		}
	}
}

func (s *Store) shouldSkipWindowedUserUpdate(key ThreadKey, itemTS int64) bool {
	if !s.ThreadHasMore[key] {
		return false
	}
	list := s.Timelines[key]
	if len(list) == 0 {
		return false
	}
	return itemTS < list[0].Timestamp
}

func (s *Store) addUserUpdateToThreads(userID chat.ID, item TimelineItem, respectWindow bool) {
	if u, ok := s.Users[userID]; ok && u.State.Open {
		key := ThreadKey{Kind: ThreadDM, ID: userID}
		if !respectWindow || !s.shouldSkipWindowedUserUpdate(key, item.Timestamp) {
			s.upsertTimelineItem(key, item)
		}
	}
	for _, g := range s.Groups {
		if s.IsGroupInvite(g) {
			continue
		}
		for _, member := range g.Users {
			if member.ID == userID {
				key := ThreadKey{Kind: ThreadGroup, ID: g.ID}
				if !respectWindow || !s.shouldSkipWindowedUserUpdate(key, item.Timestamp) {
					s.upsertTimelineItem(key, item)
				}
				break
			}
		}
	}
}

func dmToTimelineItem(m chat.DirectMessage) TimelineItem {
	return TimelineItem{
		ID:            m.ID,
		Kind:          TimelineMessage,
		FrameType:     chat.TypeDirectMessage,
		Author:        m.Author,
		Timestamp:     m.WrittenAt,
		SavedAt:       m.SavedAt,
		ExpiresAt:     m.ExpiresAt,
		Text:          m.Text,
		Seen:          m.Seen,
		Undeliverable: m.Undeliverable,
		ActionID:      m.ActionID,
		Images:        append([]chat.ImageAttachment(nil), m.ImageAttachments...),
		Files:         append([]chat.FileAttachment(nil), m.FileAttachments...),
		ReadReceipts:  append([]chat.ReadReceipt(nil), m.ReadReceipts...),
		DeliveredTo:   append([]chat.ID(nil), m.DeliveredTo...),
	}
}

func groupMsgToTimelineItem(m chat.GroupMessage) TimelineItem {
	return TimelineItem{
		ID:            m.ID,
		Kind:          TimelineMessage,
		FrameType:     chat.TypeGroupMessage,
		Author:        m.Author,
		Timestamp:     m.WrittenAt,
		SavedAt:       m.SavedAt,
		ExpiresAt:     m.ExpiresAt,
		Text:          m.Text,
		Seen:          m.Seen,
		Undeliverable: m.Undeliverable,
		ActionID:      m.ActionID,
		Images:        append([]chat.ImageAttachment(nil), m.ImageAttachments...),
		Files:         append([]chat.FileAttachment(nil), m.FileAttachments...),
		ReadReceipts:  append([]chat.ReadReceipt(nil), m.ReadReceipts...),
		DeliveredTo:   append([]chat.ID(nil), m.DeliveredTo...),
	}
}

func (s *Store) setTimelineIndex(id chat.ID, key ThreadKey, idx int) {
	if id == chat.NilID {
		return
	}
	if multi, isMulti := s.multiTimelineIndex[id]; isMulti {
		multi[key] = idx
		return
	}
	if existing, ok := s.timelineIndex[id]; ok && existing.key != key {
		delete(s.timelineIndex, id)
		s.multiTimelineIndex[id] = map[ThreadKey]int{
			existing.key: existing.idx,
			key:          idx,
		}
		return
	}
	s.timelineIndex[id] = timelineLoc{key: key, idx: idx}
}

func (s *Store) removeTimelineIndex(id chat.ID, key ThreadKey) {
	if id == chat.NilID {
		return
	}
	if multi, isMulti := s.multiTimelineIndex[id]; isMulti {
		delete(multi, key)
		if len(multi) == 0 {
			delete(s.multiTimelineIndex, id)
		} else if len(multi) == 1 {
			for k, idx := range multi {
				s.timelineIndex[id] = timelineLoc{key: k, idx: idx}
			}
			delete(s.multiTimelineIndex, id)
		}
		return
	}
	if existing, ok := s.timelineIndex[id]; ok && existing.key == key {
		delete(s.timelineIndex, id)
	}
}

func (s *Store) findInThread(key ThreadKey, id chat.ID) (int, bool) {
	if id == chat.NilID {
		return -1, false
	}
	if multi, isMulti := s.multiTimelineIndex[id]; isMulti {
		idx, ok := multi[key]
		return idx, ok
	}
	if loc, ok := s.timelineIndex[id]; ok && loc.key == key {
		return loc.idx, true
	}
	return -1, false
}

func (s *Store) findTimelineItem(id chat.ID) (ThreadKey, int, bool) {
	if id == chat.NilID {
		return ThreadKey{}, -1, false
	}
	if loc, ok := s.timelineIndex[id]; ok {
		return loc.key, loc.idx, true
	}
	return ThreadKey{}, -1, false
}

func (s *Store) reindexThread(key ThreadKey) {
	list := s.Timelines[key]
	for i := range list {
		s.setTimelineIndex(list[i].ID, key, i)
	}
}

func (s *Store) deleteThreadTimeline(key ThreadKey) {
	for _, it := range s.Timelines[key] {
		s.removeTimelineIndex(it.ID, key)
	}
	delete(s.Timelines, key)
	delete(s.ThreadHasMore, key)
	delete(s.ThreadNextCursor, key)
	delete(s.ThreadLoadingOlder, key)
	delete(s.ThreadUnloadedUnread, key)
}

func timelineItemLess(a, b TimelineItem) bool {
	if a.Timestamp != b.Timestamp {
		return a.Timestamp < b.Timestamp
	}
	if a.SavedAt != b.SavedAt {
		return a.SavedAt < b.SavedAt
	}
	return a.ID.String() < b.ID.String()
}

func (s *Store) upsertTimelineItem(key ThreadKey, item TimelineItem) {
	list := s.Timelines[key]
	// Replace matching optimistic pending item by ActionID if present.
	if item.ActionID != chat.NilID {
		if idx, ok := s.findInThread(key, item.ActionID); ok && list[idx].Pending && list[idx].ActionID == item.ActionID {
			s.removeTimelineIndex(list[idx].ID, key)
			list[idx] = item
			if (idx > 0 && timelineItemLess(list[idx], list[idx-1])) ||
				(idx+1 < len(list) && timelineItemLess(list[idx+1], list[idx])) {
				sortTimeline(list)
				s.Timelines[key] = list
				s.reindexThread(key)
			} else {
				s.Timelines[key] = list
				s.setTimelineIndex(item.ID, key, idx)
			}
			return
		}
	}
	if item.ID != chat.NilID {
		if idx, ok := s.findInThread(key, item.ID); ok {
			list[idx] = item
			if (idx > 0 && timelineItemLess(list[idx], list[idx-1])) ||
				(idx+1 < len(list) && timelineItemLess(list[idx+1], list[idx])) {
				sortTimeline(list)
				s.Timelines[key] = list
				s.reindexThread(key)
			} else {
				s.Timelines[key] = list
			}
			return
		}
	}
	list = append(list, item)
	lastIdx := len(list) - 1
	if lastIdx > 0 && timelineItemLess(list[lastIdx], list[lastIdx-1]) {
		sortTimeline(list)
		s.Timelines[key] = list
		s.reindexThread(key)
		return
	}
	s.Timelines[key] = list
	s.setTimelineIndex(item.ID, key, lastIdx)
}

func sortTimeline(items []TimelineItem) {
	sort.SliceStable(items, func(i, j int) bool {
		return timelineItemLess(items[i], items[j])
	})
}

func (s *Store) AddPendingMessage(key ThreadKey, actionID chat.ID, text string, ts int64) {
	s.upsertTimelineItem(key, TimelineItem{
		ID:        actionID,
		Kind:      TimelineMessage,
		Author:    s.SelfID(),
		Timestamp: ts,
		Text:      text,
		Seen:      true,
		Pending:   true,
		ActionID:  actionID,
	})
}

func (s *Store) RemovePendingMessage(actionID chat.ID) (ThreadKey, bool) {
	key, idx, ok := s.findTimelineItem(actionID)
	if !ok {
		return ThreadKey{}, false
	}
	list := s.Timelines[key]
	if !list[idx].Pending || list[idx].ActionID != actionID {
		return ThreadKey{}, false
	}
	s.removeTimelineIndex(actionID, key)
	s.Timelines[key] = append(list[:idx], list[idx+1:]...)
	s.reindexThread(key)
	return key, true
}

func (s *Store) checkReopenDM(userID chat.ID, eff *EventEffect) {
	if u, ok := s.Users[userID]; ok && !u.State.Open {
		eff.ReopenDM = append(eff.ReopenDM, userID)
	}
}

func (s *Store) touchDM(userID chat.ID, ts int64) {
	if u, ok := s.Users[userID]; ok && ts > u.State.LastActivity {
		u.State.LastActivity = ts
	}
}

func (s *Store) touchGroup(groupID chat.ID, ts int64) {
	if g, ok := s.Groups[groupID]; ok && ts > g.LastActivity {
		g.LastActivity = ts
	}
}

func (s *Store) clearBefore(key ThreadKey, clearTime int64) {
	list := s.Timelines[key]
	if len(list) == 0 {
		delete(s.ThreadUnloadedUnread, key)
		return
	}
	if clearTime >= list[0].Timestamp {
		delete(s.ThreadUnloadedUnread, key)
	}
	kept := list[:0]
	for _, it := range list {
		if it.Kind == TimelineSystem || it.Timestamp > clearTime {
			kept = append(kept, it)
		} else {
			s.removeTimelineIndex(it.ID, key)
		}
	}
	s.Timelines[key] = kept
	s.reindexThread(key)
}

func (s *Store) addUserAndSharedGroups(eff *EventEffect, userID chat.ID) {
	eff.RefreshUserID = userID
	eff.addConv(ThreadKey{Kind: ThreadDM, ID: userID})
	isSelf := userID != chat.NilID && userID == s.SelfID()
	for _, g := range s.Groups {
		if isSelf || g.CreatedBy == userID || g.InvitedBy == userID {
			eff.addConv(ThreadKey{Kind: ThreadGroup, ID: g.ID})
			continue
		}
		matched := false
		for _, member := range g.Users {
			if member.ID == userID {
				matched = true
				break
			}
		}
		if !matched {
			for _, inv := range g.Invites {
				if inv.ID == userID {
					matched = true
					break
				}
			}
		}
		if matched {
			eff.addConv(ThreadKey{Kind: ThreadGroup, ID: g.ID})
		}
	}
}

func (s *Store) ApplyEvent(ev chat.Event) EventEffect {
	var eff EventEffect
	switch e := ev.(type) {
	case chat.InitialState:
		s.ApplyInitialState(e)
		eff.RefreshThreads = true
		eff.RefreshContacts = true
		eff.RefreshDevices = true
		eff.RefreshSettings = true
		eff.RefreshBanners = true

	case chat.NetworkOnline:
		s.NetworkOnline = true
		s.HasBeenOnline = true
		eff.RefreshBanners = true

	case chat.NetworkOffline:
		s.NetworkOnline = false
		eff.RefreshBanners = true

	case chat.ProfileSet:
		u := e.User
		s.Profile = &u
		s.Users[u.ID] = &u
		d := e.Device
		s.Devices[d.ID] = &d
		eff.RefreshThreads = true
		eff.RefreshContacts = true
		eff.RefreshDevices = true
		eff.RefreshSettings = true

	case chat.InitialSyncStarting:
		s.InitialSyncing = true
		s.InitialSyncProgress = 0
		s.InitialSyncCompleted = 0
		s.InitialSyncTotal = 0
		s.InitialSyncPreparing = false
		eff.RefreshBanners = true

	case chat.InitialSyncProgress:
		s.InitialSyncing = true
		s.InitialSyncPreparing = false
		s.InitialSyncCompleted = e.Completed
		s.InitialSyncTotal = e.Total
		s.InitialSyncProgress = syncProgressFraction(e.Completed, e.Total)
		eff.RefreshBanners = true

	case chat.InitialSyncPreparing:
		s.InitialSyncing = true
		s.InitialSyncPreparing = true
		eff.RefreshBanners = true

	case chat.InitialSyncComplete:
		s.InitialSyncing = false
		s.InitialSyncPreparing = false
		s.InitialSyncProgress = 1
		eff.RefreshBanners = true
		eff.RefreshThreads = true
		eff.RefreshContacts = true
		eff.RefreshDevices = true

	case chat.DeviceOnline:
		if d, ok := s.Devices[e.ID]; ok {
			d.Online = true
		}
		eff.RefreshDevices = true

	case chat.DeviceOffline:
		if d, ok := s.Devices[e.ID]; ok {
			d.Online = false
		}
		eff.RefreshDevices = true

	case chat.DeviceAdded:
		d := e.Device
		s.Devices[d.ID] = &d
		eff.RefreshDevices = true

	case chat.DeviceRevoked:
		if d, ok := s.Devices[e.ID]; ok && d.Local {
			s.DeviceRevoked = true
			eff.RefreshBanners = true
		}
		delete(s.Devices, e.ID)
		delete(s.UnmanageableDevices, e.ID)
		eff.RefreshDevices = true

	case chat.DeviceRenamed:
		if d, ok := s.Devices[e.ID]; ok {
			d.Name = e.Name
		}
		eff.RefreshDevices = true

	case chat.DeviceLastSeen:
		if d, ok := s.Devices[e.ID]; ok {
			d.LastSeen = e.LastSeen
		}
		eff.RefreshDevices = true

	case chat.DeviceListenerAdded:
		if d, ok := s.Devices[e.DeviceID]; ok {
			exists := false
			for _, l := range d.Listeners {
				if l.Network == e.Listener.Network {
					exists = true
					break
				}
			}
			if !exists {
				d.Listeners = append(d.Listeners, e.Listener)
			}
		}
		eff.RefreshDevices = true

	case chat.EncryptedDeviceUnmanageable:
		if !s.UnmanageableDevices[e.ID] {
			s.UnmanageableDevices[e.ID] = true
			eff.UnmanageableDevice = e.ID
		}

	case chat.EncryptedDeviceManageable:
		if s.UnmanageableDevices[e.ID] {
			delete(s.UnmanageableDevices, e.ID)
			eff.ManageableDevice = e.ID
		}

	case chat.UserAdded:
		u := e.User
		s.Users[u.ID] = &u
		eff.RefreshContacts = true
		eff.RefreshThreads = true
		eff.RefreshBanners = true
		uCopy := u
		eff.NewUserAdded = &uCopy

	case chat.SetUserState:
		u := e.User
		s.Users[u.ID] = &u
		if s.Profile != nil && u.ID == s.Profile.ID {
			p := u
			s.Profile = &p
			eff.RefreshSettings = true
		}
		eff.RefreshContacts = true
		eff.RefreshThreads = true
		s.addUserAndSharedGroups(&eff, u.ID)

	case chat.UserOnline:
		s.OnlineUsers[e.ID] = true
		eff.RefreshThreads = true
		eff.RefreshContacts = true
		eff.RefreshUserID = e.ID
		eff.addConv(ThreadKey{Kind: ThreadDM, ID: e.ID})

	case chat.UserOffline:
		delete(s.OnlineUsers, e.ID)
		eff.RefreshThreads = true
		eff.RefreshContacts = true
		eff.RefreshUserID = e.ID
		eff.addConv(ThreadKey{Kind: ThreadDM, ID: e.ID})

	case chat.UpdateUserUpdateName:
		if u, ok := s.Users[e.User]; ok {
			u.Name = e.Name
		}
		if s.Profile != nil && e.User == s.Profile.ID {
			s.Profile.Name = e.Name
			eff.RefreshSettings = true
		}
		s.addUserUpdateToThreads(e.User, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateUser,
			Author: e.User, Timestamp: e.Timestamp, Seen: true,
			System: SystemEvent{Kind: SysUserNameChanged, Actor: e.User, OldText: e.OldName, Text: e.Name},
		}, false)
		eff.RefreshThreads = true
		eff.RefreshContacts = true
		s.addUserAndSharedGroups(&eff, e.User)

	case chat.UpdateUserUpdateImage:
		s.addUserUpdateToThreads(e.User, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateUser,
			Author: e.User, Timestamp: e.Timestamp, Seen: true,
			System: SystemEvent{Kind: SysUserImageChanged, Actor: e.User},
		}, false)
		eff.RefreshThreads = true
		eff.RefreshContacts = true
		s.addUserAndSharedGroups(&eff, e.User)

	case chat.DisplayDirectMessage:
		key := ThreadKey{Kind: ThreadDM, ID: e.Thread}
		s.upsertTimelineItem(key, dmToTimelineItem(e.DirectMessage))
		s.touchDM(e.Thread, e.WrittenAt)
		s.checkReopenDM(e.Thread, &eff)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.DisplaySentDirectMessage:
		key := ThreadKey{Kind: ThreadDM, ID: e.Thread}
		s.upsertTimelineItem(key, dmToTimelineItem(e.DirectMessage))
		s.touchDM(e.Thread, e.WrittenAt)
		s.checkReopenDM(e.Thread, &eff)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.SetDMState:
		if u, ok := s.Users[e.ID]; ok {
			u.State = e.State
		}
		if s.Profile != nil && e.ID == s.Profile.ID {
			s.Profile.State = e.State
		}
		eff.RefreshThreads = true
		eff.addConv(ThreadKey{Kind: ThreadDM, ID: e.ID})

	case chat.DMHistory:
		s.ApplyDMHistory(e.UserID, e.History)
		eff.RefreshThreads = true
		eff.addConv(ThreadKey{Kind: ThreadDM, ID: e.UserID})

	case chat.ThreadHistoryPage:
		s.ApplyThreadHistoryPage(e)
		key := ThreadKey{Kind: ThreadDM, ID: e.Thread}
		if e.IsGroup {
			key.Kind = ThreadGroup
		}
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateDMRetention:
		key := ThreadKey{Kind: ThreadDM, ID: e.Thread}
		if u, ok := s.Users[e.Thread]; ok {
			u.State.Retention = e.Retention
		}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateDM,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysRetentionChanged, Actor: e.Actor, Retention: e.Retention},
		})
		s.touchDM(e.Thread, e.Timestamp)
		s.checkReopenDM(e.Thread, &eff)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateDMClearHistory:
		key := ThreadKey{Kind: ThreadDM, ID: e.Thread}
		s.clearBefore(key, e.ClearTime)
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateDM,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysHistoryCleared, Actor: e.Actor},
		})
		s.touchDM(e.Thread, e.Timestamp)
		s.checkReopenDM(e.Thread, &eff)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.OpenNewGroupChat:
		g := e.Group
		s.Groups[g.ID] = &g
		eff.RefreshThreads = true
		eff.RefreshGroupsChanged = true
		gCopy := g
		eff.OpenedNewGroup = &gCopy

	case chat.SetGroupState:
		g := e.Group
		s.Groups[g.ID] = &g
		eff.RefreshThreads = true
		eff.RefreshGroupsChanged = true
		eff.addConv(ThreadKey{Kind: ThreadGroup, ID: g.ID})

	case chat.DisplayGroupMessage:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, groupMsgToTimelineItem(e.GroupMessage))
		s.touchGroup(e.Thread, e.WrittenAt)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.DisplaySentGroupMessage:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, groupMsgToTimelineItem(e.GroupMessage))
		s.touchGroup(e.Thread, e.WrittenAt)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupInviteUser:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysUserInvited, Actor: e.Actor, Target: e.User.ID, Text: e.User.Name},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupRemoveUser:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysUserRemoved, Actor: e.Actor, Target: e.User},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.RemovedFromGroup:
		g := s.Groups[e.Group]
		wasInvite := s.IsGroupInvite(g)
		name := ""
		if g != nil {
			name = g.Name
		}
		delete(s.Groups, e.Group)
		s.deleteThreadTimeline(ThreadKey{Kind: ThreadGroup, ID: e.Group})
		delete(s.Drafts, e.Group)
		delete(s.Typing, e.Group)
		eff.CloseGroup = e.Group
		eff.RefreshThreads = true
		eff.RefreshGroupsChanged = true
		if e.Actor != s.SelfID() && !s.InitialSyncing {
			actor := s.DisplayName(e.Actor)
			if actor == "" {
				actor = i18n.ConvSysSomeone()
			}
			eff.GroupRemovedNotice = &GroupNotice{
				GroupID: e.Group, GroupName: name, ActorName: actor, WasInvite: wasInvite,
			}
		}

	case chat.GroupDeleted:
		name := ""
		if g := s.Groups[e.Group]; g != nil {
			name = g.Name
		}
		delete(s.Groups, e.Group)
		s.deleteThreadTimeline(ThreadKey{Kind: ThreadGroup, ID: e.Group})
		delete(s.Drafts, e.Group)
		delete(s.Typing, e.Group)
		eff.CloseGroup = e.Group
		eff.RefreshThreads = true
		eff.RefreshGroupsChanged = true
		if e.Actor != s.SelfID() && !s.InitialSyncing {
			actor := s.DisplayName(e.Actor)
			if actor == "" {
				actor = i18n.ConvSysSomeone()
			}
			eff.GroupDeletedNotice = &GroupNotice{
				GroupID: e.Group, GroupName: name, ActorName: actor,
			}
		}

	case chat.RollbackGroup:
		delete(s.Groups, e.ID)
		s.deleteThreadTimeline(ThreadKey{Kind: ThreadGroup, ID: e.ID})
		delete(s.Drafts, e.ID)
		delete(s.Typing, e.ID)
		eff.CloseGroup = e.ID
		eff.RefreshThreads = true
		eff.RefreshGroupsChanged = true

	case chat.UpdateGroupName:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		if g, ok := s.Groups[e.Thread]; ok {
			g.Name = e.Name
		}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysGroupRenamed, Actor: e.Actor, Text: e.Name},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.RefreshGroupsChanged = true
		eff.addConv(key)

	case chat.UpdateGroupRetention:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		if g, ok := s.Groups[e.Thread]; ok {
			g.Retention = e.Retention
		}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysRetentionChanged, Actor: e.Actor, Retention: e.Retention},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupClearHistory:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.clearBefore(key, e.ClearTime)
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysHistoryCleared, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupAdminPromoted:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysAdminPromoted, Actor: e.Actor, Target: e.UserID},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupAdminDemoted:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysAdminDemoted, Actor: e.Actor, Target: e.UserID},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupUserManagementRestricted:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysUserMgmtRestricted, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupUserManagementUnrestricted:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysUserMgmtUnrestricted, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupEditsRestricted:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysGroupEditsRestricted, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupEditsUnrestricted:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysGroupEditsUnrestricted, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupPostingRestricted:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysPostingRestricted, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupPostingUnrestricted:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysPostingUnrestricted, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UserBlockedGroup:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysUserBlockedGroup, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupUserChangedGroupImage:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysGroupImageChanged, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupInviteRevoked:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysInviteRevoked, Actor: e.Actor, Target: e.UserID},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupInviteAccepted:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysInviteAccepted, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.UpdateGroupInviteRejected:
		key := ThreadKey{Kind: ThreadGroup, ID: e.Thread}
		s.upsertTimelineItem(key, TimelineItem{
			ID: e.ID, Kind: TimelineSystem, FrameType: chat.TypeUpdateGroup,
			Author: e.Actor, Timestamp: e.Timestamp, Seen: e.Seen,
			System: SystemEvent{Kind: SysInviteRejected, Actor: e.Actor},
		})
		s.touchGroup(e.Thread, e.Timestamp)
		eff.RefreshThreads = true
		eff.addConv(key)

	case chat.DeleteItem:
		if multi, isMulti := s.multiTimelineIndex[e.ID]; isMulti {
			keys := make([]ThreadKey, 0, len(multi))
			for key := range multi {
				keys = append(keys, key)
			}
			for _, key := range keys {
				idx, ok := s.findInThread(key, e.ID)
				if !ok {
					continue
				}
				list := s.Timelines[key]
				s.removeTimelineIndex(e.ID, key)
				s.Timelines[key] = append(list[:idx], list[idx+1:]...)
				s.reindexThread(key)
				eff.RefreshThreads = true
				eff.addConv(key)
			}
		} else if key, idx, ok := s.findTimelineItem(e.ID); ok {
			list := s.Timelines[key]
			s.removeTimelineIndex(e.ID, key)
			s.Timelines[key] = append(list[:idx], list[idx+1:]...)
			s.reindexThread(key)
			eff.RefreshThreads = true
			eff.addConv(key)
		}

	case chat.MessageDelivered:
		if key, idx, ok := s.findTimelineItem(e.MessageID); ok {
			list := s.Timelines[key]
			found := false
			for _, uid := range list[idx].DeliveredTo {
				if uid == e.UserID {
					found = true
					break
				}
			}
			if !found {
				list[idx].DeliveredTo = append(list[idx].DeliveredTo, e.UserID)
				eff.addConv(key)
				if idx == len(list)-1 {
					eff.RefreshThreads = true
				}
			}
		}

	case chat.MarkMessageUndeliverable:
		if key, idx, ok := s.findTimelineItem(e.ID); ok {
			list := s.Timelines[key]
			if !list[idx].Undeliverable {
				list[idx].Undeliverable = true
				eff.addConv(key)
				if idx == len(list)-1 {
					eff.RefreshThreads = true
				}
			}
		}

	case chat.MessageSeen:
		if key, ok := s.MarkItemReadLocal(e.ID); ok {
			eff.RefreshThreads = true
			eff.addConv(key)
		}

	case chat.ReceivedReadReceipt:
		s.applyReadReceipt(e.ReadReceipt, &eff)

	case chat.ShowTypingIndicator:
		if s.Typing[e.ThreadID] == nil {
			s.Typing[e.ThreadID] = make(map[chat.ID]bool)
		}
		s.Typing[e.ThreadID][e.UserID] = true
		eff.RefreshThreads = true
		eff.addConv(s.threadKeyForID(e.ThreadID))

	case chat.HideTypingIndicator:
		if m := s.Typing[e.ThreadID]; m != nil {
			delete(m, e.UserID)
			if len(m) == 0 {
				delete(s.Typing, e.ThreadID)
			}
		}
		eff.RefreshThreads = true
		eff.addConv(s.threadKeyForID(e.ThreadID))

	case chat.CatchUpMessages:
		for uid, msgs := range e.Update.DirectMessages {
			key := ThreadKey{Kind: ThreadDM, ID: uid}
			for _, m := range msgs {
				s.upsertTimelineItem(key, dmToTimelineItem(m))
				s.touchDM(uid, m.WrittenAt)
			}
			if len(msgs) > 0 {
				if !e.InitialSync {
					s.checkReopenDM(uid, &eff)
				}
				eff.addConv(key)
			}
		}
		for gid, msgs := range e.Update.GroupMessages {
			key := ThreadKey{Kind: ThreadGroup, ID: gid}
			for _, m := range msgs {
				s.upsertTimelineItem(key, groupMsgToTimelineItem(m))
				s.touchGroup(gid, m.WrittenAt)
			}
			if len(msgs) > 0 {
				eff.addConv(key)
			}
		}
		for _, receipts := range e.Update.ReadReceipts {
			for _, rr := range receipts {
				s.applyReadReceipt(rr, &eff)
			}
		}
		for _, id := range e.Update.Seen {
			if key, ok := s.MarkItemReadLocal(id); ok {
				eff.addConv(key)
			}
		}
		eff.RefreshThreads = true

	case chat.SetDraft:
		if e.Text == "" {
			delete(s.Drafts, e.Thread)
		} else {
			s.Drafts[e.Thread] = e.Text
		}
		eff.RefreshThreads = true

	case chat.SetSettings:
		s.Settings = e.Settings
		eff.RefreshSettings = true

	case chat.SetSecurityStatus:
		s.SecurityStatus = e.Status
		eff.RefreshSettings = true
		eff.RefreshBanners = true

	case chat.FileDownloadProgress:
		s.FileProgress[e.ID] = e.Progress
		if key, ok := s.threadWithFile(e.ID); ok {
			eff.addConv(key)
		}

	case chat.FileCompleted:
		s.FileProgress[e.ID] = 1
		eff.RefreshAllConvs = true
		if s.Profile != nil {
			for _, id := range s.Profile.Images {
				if id == e.ID {
					eff.RefreshSettings = true
					break
				}
			}
		}
		eff.RefreshThreads = true
		eff.RefreshContacts = true
	}
	return eff
}

func (s *Store) applyReadReceipt(rr chat.ReadReceipt, eff *EventEffect) {
	key, idx, ok := s.findTimelineItem(rr.Target)
	if !ok {
		return
	}
	list := s.Timelines[key]
	for _, existing := range list[idx].ReadReceipts {
		if existing.Actor == rr.Actor {
			return
		}
	}
	list[idx].ReadReceipts = append(list[idx].ReadReceipts, rr)
	eff.addConv(key)
	if idx == len(list)-1 {
		eff.RefreshThreads = true
	}
}

func (s *Store) threadKeyForID(id chat.ID) ThreadKey {
	if _, ok := s.Groups[id]; ok {
		return ThreadKey{Kind: ThreadGroup, ID: id}
	}
	return ThreadKey{Kind: ThreadDM, ID: id}
}

func (s *Store) threadWithFile(fileID chat.ID) (ThreadKey, bool) {
	for key, list := range s.Timelines {
		for _, it := range list {
			for _, f := range it.Files {
				if f.ID == fileID {
					return key, true
				}
			}
			for _, img := range it.Images {
				if img.ID == fileID {
					return key, true
				}
			}
		}
	}
	for _, u := range s.Users {
		for _, id := range u.Images {
			if id == fileID {
				return ThreadKey{Kind: ThreadDM, ID: u.ID}, true
			}
		}
	}
	for _, g := range s.Groups {
		for _, id := range g.Images {
			if id == fileID {
				return ThreadKey{Kind: ThreadGroup, ID: g.ID}, true
			}
		}
	}
	return ThreadKey{}, false
}

func (s *Store) MarkItemReadLocal(id chat.ID) (ThreadKey, bool) {
	if key, idx, ok := s.findTimelineItem(id); ok {
		list := s.Timelines[key]
		if list[idx].Seen {
			return key, false
		}
		list[idx].Seen = true
		return key, true
	}
	return ThreadKey{}, false
}

func (s *Store) MarkThreadReadLocal(key ThreadKey) {
	list := s.Timelines[key]
	for i := range list {
		list[i].Seen = true
	}
	delete(s.ThreadUnloadedUnread, key)
}

func (s *Store) TypingNames(threadID chat.ID) []string {
	m := s.Typing[threadID]
	if len(m) == 0 {
		return nil
	}
	names := make([]string, 0, len(m))
	for uid := range m {
		if uid == s.SelfID() {
			continue
		}
		name := s.DisplayName(uid)
		if name == "" {
			name = i18n.ConvSysSomeone()
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (s *Store) loadedUnreadCount(key ThreadKey) int {
	self := s.SelfID()
	count := 0
	for _, it := range s.Timelines[key] {
		if it.Kind == TimelineMessage && !it.Seen && it.Author != self {
			count++
		}
	}
	return count
}

func (s *Store) unreadCount(key ThreadKey) int {
	return s.ThreadUnloadedUnread[key] + s.loadedUnreadCount(key)
}

func (s *Store) previewFor(key ThreadKey, isInvite bool, invitedBy chat.ID) (preview string, delivery DeliveryState, lastTS int64) {
	list := s.Timelines[key]
	if len(list) > 0 {
		lastTS = list[len(list)-1].Timestamp
	}
	if names := s.TypingNames(key.ID); len(names) > 0 {
		return i18n.ThreadTyping(), DeliveryNone, lastTS
	}
	if draft := strings.TrimSpace(s.Drafts[key.ID]); draft != "" {
		return i18n.ThreadDraftPrefix() + " " + firstLine(draft), DeliveryNone, lastTS
	}
	if isInvite {
		if invitedBy != chat.NilID {
			if name := s.DisplayName(invitedBy); name != "" {
				return i18n.GroupInviteBy(name), DeliveryNone, lastTS
			}
		}
		return i18n.GroupInviteGeneric(), DeliveryNone, lastTS
	}
	if len(list) == 0 {
		return "", DeliveryNone, 0
	}
	last := list[len(list)-1]
	if last.Kind == TimelineSystem {
		return formatSystemUpdate(last.System, s.SelfID(), s.DisplayName), DeliveryNone, lastTS
	}
	delivery = computeDeliveryState(last, s.SelfID(), s.IsNoteToSelf(key))
	if text := strings.TrimSpace(last.Text); text != "" {
		return firstLine(text), delivery, lastTS
	}
	switch {
	case len(last.Images) > 0 && len(last.Files) > 0:
		return i18n.NotificationAttachmentMixed(), delivery, lastTS
	case len(last.Images) > 0:
		return i18n.NotificationAttachmentPhoto(len(last.Images)), delivery, lastTS
	case len(last.Files) > 0:
		return i18n.NotificationAttachmentFile(len(last.Files)), delivery, lastTS
	default:
		return "", delivery, lastTS
	}
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func (s *Store) ThreadList(search string, now time.Time) []ThreadSummary {
	q := strings.ToLower(strings.TrimSpace(search))
	out := make([]ThreadSummary, 0, len(s.Users)+len(s.Groups))

	for _, u := range s.Users {
		if !u.State.Open {
			continue
		}
		key := ThreadKey{Kind: ThreadDM, ID: u.ID}
		isSelf := s.IsNoteToSelf(key)
		title := s.DisplayName(u.ID)
		if isSelf {
			title = i18n.ContactsNoteToSelf()
		}
		if q != "" && !strings.Contains(strings.ToLower(title), q) && !strings.Contains(strings.ToLower(u.Name), q) {
			continue
		}
		preview, delivery, lastTS := s.previewFor(key, false, chat.NilID)
		ts := lastTS
		if ts == 0 {
			if u.IntroductionTime > 0 {
				ts = u.IntroductionTime
			} else {
				ts = u.State.LastActivity
			}
		}
		sortTS := ts
		if strings.TrimSpace(s.Drafts[u.ID]) != "" && u.State.LastOpened > sortTS {
			sortTS = u.State.LastOpened
		}
		out = append(out, ThreadSummary{
			Key:            key,
			Title:          title,
			Preview:        preview,
			Timestamp:      ts,
			SortTimestamp:  sortTS,
			UnreadCount:    s.unreadCount(key),
			Online:         !isSelf && s.OnlineUsers[u.ID],
			Muted:          !isSelf && isMutedAt(u.State.MutedUntil, now),
			IsNoteToSelf:   isSelf,
			Blocked:        u.Blocked,
			Images:         u.Images,
			DeliveryStatus: delivery,
		})
	}

	for _, g := range s.Groups {
		key := ThreadKey{Kind: ThreadGroup, ID: g.ID}
		title := g.Name
		if title == "" {
			title = i18n.NewGroup()
		}
		if q != "" && !strings.Contains(strings.ToLower(title), q) {
			continue
		}
		isInv := s.IsGroupInvite(g)
		preview, delivery, lastTS := s.previewFor(key, isInv, g.InvitedBy)
		ts := lastTS
		if ts == 0 {
			ts = max(g.AcceptedAt, max(g.InvitedAt, g.CreatedAt))
			if ts == 0 {
				ts = g.LastActivity
			}
		}
		if isInv && g.InvitedAt > ts {
			ts = g.InvitedAt
		}
		sortTS := ts
		if !isInv && strings.TrimSpace(s.Drafts[g.ID]) != "" && g.LastOpened > sortTS {
			sortTS = g.LastOpened
		}
		unread := s.unreadCount(key)
		if isInv {
			unread = 1
		}
		out = append(out, ThreadSummary{
			Key:            key,
			Title:          title,
			Preview:        preview,
			Timestamp:      ts,
			SortTimestamp:  sortTS,
			UnreadCount:    unread,
			Muted:          isMutedAt(g.MutedUntil, now),
			IsPendingInv:   isInv,
			Images:         g.Images,
			DeliveryStatus: delivery,
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].SortTimestamp != out[j].SortTimestamp {
			return out[i].SortTimestamp > out[j].SortTimestamp
		}
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	return out
}

func (s *Store) ContactsList(search string) (noteToSelf *chat.User, active []*chat.User, blocked []*chat.User) {
	q := strings.ToLower(strings.TrimSpace(search))
	selfID := s.SelfID()

	if selfID != chat.NilID {
		if u, ok := s.Users[selfID]; ok {
			noteToSelf = u
		} else if s.Profile != nil {
			noteToSelf = s.Profile
		}
	}

	for _, u := range s.Users {
		if u.ID == selfID {
			continue
		}
		display := s.DisplayName(u.ID)
		if q != "" &&
			!strings.Contains(strings.ToLower(display), q) &&
			!strings.Contains(strings.ToLower(u.Name), q) &&
			!strings.Contains(strings.ToLower(u.Alias), q) {
			continue
		}
		if u.Blocked {
			blocked = append(blocked, u)
		} else {
			active = append(active, u)
		}
	}

	sortUsers := func(list []*chat.User) {
		sort.SliceStable(list, func(i, j int) bool {
			return strings.ToLower(s.DisplayName(list[i].ID)) < strings.ToLower(s.DisplayName(list[j].ID))
		})
	}
	sortUsers(active)
	sortUsers(blocked)
	return noteToSelf, active, blocked
}

func (s *Store) DevicesList() []*chat.Device {
	list := make([]*chat.Device, 0, len(s.Devices))
	for _, d := range s.Devices {
		list = append(list, d)
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Local != list[j].Local {
			return list[i].Local
		}
		if list[i].Online != list[j].Online {
			return list[i].Online
		}
		if list[i].LastSeen != list[j].LastSeen {
			return list[i].LastSeen > list[j].LastSeen
		}
		return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
	})
	return list
}

func (s *Store) GroupsInCommon(userID chat.ID) []*chat.Group {
	var out []*chat.Group
	for _, g := range s.Groups {
		if s.IsGroupInvite(g) {
			continue
		}
		for _, member := range g.Users {
			if member.ID == userID {
				out = append(out, g)
				break
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (s *Store) ResolveThreadKeyFromString(raw string) (ThreadKey, bool) {
	id, err := chat.ParseID(raw)
	if err != nil || id == chat.NilID {
		return ThreadKey{}, false
	}
	if _, ok := s.Groups[id]; ok {
		return ThreadKey{Kind: ThreadGroup, ID: id}, true
	}
	if _, ok := s.Users[id]; ok {
		return ThreadKey{Kind: ThreadDM, ID: id}, true
	}
	return ThreadKey{}, false
}
