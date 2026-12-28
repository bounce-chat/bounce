// Package goengine implements the in-process Go engine bridge for the native
// Windows WinUI 3 UI. It mirrors ui/android/goengine/ while running directly
// on top of platform.Get() (Windows DPAPI keystore.bin and %APPDATA%\bounce)
// and exposing bounded image, BlurHash, QR, and random-access blob streaming
// helpers for the C# frontend.
package goengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/tor"
	"github.com/bounce-chat/bounce/platform"
)

// BindingVersion is verified by the WinUI 3 frontend at startup so mismatched
// Bounce.exe and bounce_engine.dll binaries fail loudly instead of crashing on
// ABI drift.
const BindingVersion = 1

// FileStatus bitmask returned by FileStatus.
const (
	FileStatusDownloaded = 1 << 0
	FileStatusEmbedded   = 1 << 1
	FileStatusWanted     = 1 << 2
)

var (
	errNotStarted = errors.New("engine not started")

	defaultBridge = &Bridge{}
)

// Default returns the process-wide bridge used by the Windows DLL exports.
func Default() *Bridge {
	return defaultBridge
}

// EventHandler receives marshaled engine events sequentially from the pump goroutine.
type EventHandler func(eventType string, payload []byte)

// Bridge owns one running chat.Engine instance and its event pump.
type Bridge struct {
	mu         sync.RWMutex
	e          chat.Engine
	eventsDone chan struct{}
	userID     string
}

// Open unlocks and opens the Bounce engine on platform.Get() and starts pumping
// marshaled events to onEvent. Returns (errorCode, errorMessage); both are empty
// on success.
func (b *Bridge) Open(password string, onEvent EventHandler) (string, string) {
	b.mu.Lock()
	if b.e != nil {
		b.mu.Unlock()
		return "", "engine already started"
	}
	b.mu.Unlock()

	if onEvent == nil {
		return "", "event handler is required"
	}

	torNet := &tor.Network{}
	engine, err := chat.Open([]chat.Network{torNet}, []string{torNet.Name()}, platform.Get(), password)
	if err != nil {
		return ErrorCodeFor(err), err.Error()
	}

	eventsDone := make(chan struct{})
	b.mu.Lock()
	b.e = engine
	b.eventsDone = eventsDone
	b.mu.Unlock()

	go b.pumpEvents(engine.Events(), onEvent, eventsDone)
	return "", ""
}

func (b *Bridge) pumpEvents(events <-chan chat.Event, onEvent EventHandler, done chan struct{}) {
	defer close(done)
	for ev := range events {
		switch typed := ev.(type) {
		case chat.InitialState:
			if typed.Profile != nil {
				b.setUserID(typed.Profile.ID.String())
			}
		case chat.ProfileSet:
			b.setUserID(typed.User.ID.String())
		case chat.SyncDeviceRequestAccepted:
			b.setUserID(typed.User.ID.String())
		}
		evType, payload, err := chat.MarshalEvent(ev)
		if err != nil {
			continue
		}
		onEvent(evType, payload)
	}
}

func (b *Bridge) setUserID(id string) {
	b.mu.Lock()
	b.userID = id
	b.mu.Unlock()
}

// Recover unlocks a locked install using its recovery code and protects it with
// a fresh keystore secret and optional newPassword.
func Recover(recoveryCode string, newPassword string) (string, string) {
	if err := chat.Recover(platform.Get(), recoveryCode, newPassword); err != nil {
		return ErrorCodeFor(err), err.Error()
	}
	return "", ""
}

// Reset deletes everything in the config directory except logs.
func Reset() (string, string) {
	if err := chat.Reset(platform.Get()); err != nil {
		return ErrorCodeFor(err), err.Error()
	}
	return "", ""
}

// Shutdown cleanly stops the engine and waits for the event pump to exit.
func (b *Bridge) Shutdown() {
	b.mu.Lock()
	e := b.e
	done := b.eventsDone
	b.e = nil
	b.eventsDone = nil
	b.userID = ""
	b.mu.Unlock()

	if e != nil {
		e.Shutdown()
	}
	if done != nil {
		<-done
	}
	CloseAllFileReaders()
}

// StartEncryptedDevice runs the headless encrypted device loop on the Windows
// encrypted config directory.
func StartEncryptedDevice() {
	torNet := &tor.Network{}
	chat.StartEncryptedDevice([]chat.Network{torNet}, []string{torNet.Name()}, platform.GetEncrypted())
}

// ConfigDirectory returns the active main install config directory.
func ConfigDirectory() string {
	return platform.GetConfigDirectory()
}

// NewID generates a fresh random 64-char hex chat.ID for action tracking.
func NewID() string {
	return chat.NewID().String()
}

func (b *Bridge) engine() (chat.Engine, error) {
	b.mu.RLock()
	e := b.e
	b.mu.RUnlock()
	if e == nil {
		return nil, errNotStarted
	}
	return e, nil
}

// CurrentUserID returns the cached local user ID hex string, or "" before profile setup.
func (b *Bridge) CurrentUserID() string {
	b.mu.RLock()
	id := b.userID
	b.mu.RUnlock()
	return id
}

// VersionString returns the engine's version + VCS build revision string.
func (b *Bridge) VersionString() string {
	e, err := b.engine()
	if err != nil {
		return ""
	}
	return e.VersionString()
}

// NetworkOnline reports whether the Tor client currently considers itself online.
func (b *Bridge) NetworkOnline() bool {
	e, err := b.engine()
	if err != nil {
		return false
	}
	return e.NetworkOnline()
}

// CancelSyncRequest cancels an in-flight pairing request if not yet accepted.
func (b *Bridge) CancelSyncRequest() bool {
	e, err := b.engine()
	if err != nil {
		return false
	}
	return e.CancelSyncRequest()
}

// FileStatus returns a bitmask of FileStatusDownloaded | FileStatusEmbedded | FileStatusWanted.
func (b *Bridge) FileStatus(fileID string) (int32, error) {
	e, err := b.engine()
	if err != nil {
		return 0, err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return 0, err
	}
	var mask int32
	if e.FileDownloaded(id) {
		mask |= FileStatusDownloaded
	}
	if e.FileEmbedded(id) {
		mask |= FileStatusEmbedded
	}
	if e.FileWanted(id) {
		mask |= FileStatusWanted
	}
	return mask, nil
}

// GetFileData returns the decrypted bytes of an embedded file.
func (b *Bridge) GetFileData(fileID string) ([]byte, error) {
	e, err := b.engine()
	if err != nil {
		return nil, err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return nil, err
	}
	return e.GetFileData(id)
}

// GetFilePath returns the plain on-disk path of a non-embedded file.
func (b *Bridge) GetFilePath(fileID string) (string, error) {
	e, err := b.engine()
	if err != nil {
		return "", err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return "", err
	}
	return e.GetFilePath(id)
}

// OpenFileHandle opens a file via engine.OpenFile and registers a random-access handle.
func (b *Bridge) OpenFileHandle(fileID string) (uint64, int64, error) {
	e, err := b.engine()
	if err != nil {
		return 0, 0, err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return 0, 0, err
	}
	r, err := e.OpenFile(id)
	if err != nil {
		return 0, 0, err
	}
	handle := RegisterFileReader(r)
	return handle, r.Size(), nil
}

// Binary-payload engine methods (raw byte slices, never base64 JSON).

func (b *Bridge) SetProfile(profileName string, image []byte, deviceName string, actionID string) error {
	e, err := b.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetProfile(profileName, image, deviceName, aid)
	return nil
}

func (b *Bridge) UpdateProfileImage(image []byte, actionID string) error {
	e, err := b.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.UpdateProfileImage(image, aid)
	return nil
}

func (b *Bridge) SetGroupImage(groupID string, image []byte, actionID string) error {
	e, err := b.engine()
	if err != nil {
		return err
	}
	gid, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetGroupImage(gid, image, aid)
	return nil
}

type createGroupArgs struct {
	Name                   string   `json:"name"`
	InitialInvites         []string `json:"initialInvites"`
	Retention              int64    `json:"retention"`
	RestrictUserManagement bool     `json:"restrictUserManagement"`
	RestrictGroupEdits     bool     `json:"restrictGroupEdits"`
	RestrictPosting        bool     `json:"restrictPosting"`
}

func (b *Bridge) CreateGroup(argsJSON string, image []byte, actionID string) error {
	e, err := b.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	var args createGroupArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return fmt.Errorf("invalid CreateGroup args: %w", err)
	}
	invites := make([]chat.ID, 0, len(args.InitialInvites))
	for _, raw := range args.InitialInvites {
		uid, err := parseID("invite", raw)
		if err != nil {
			return err
		}
		invites = append(invites, uid)
	}
	e.CreateGroup(chat.NewGroup{
		Name:                   args.Name,
		Image:                  image,
		InitialInvites:         invites,
		Retention:              args.Retention,
		RestrictUserManagement: args.RestrictUserManagement,
		RestrictGroupEdits:     args.RestrictGroupEdits,
		RestrictPosting:        args.RestrictPosting,
	}, aid)
	return nil
}

func (b *Bridge) SetNotificationIcon(thread string, icon []byte) error {
	e, err := b.engine()
	if err != nil {
		return err
	}
	e.SetNotificationIcon(thread, icon)
	return nil
}

// Command dispatches any non-binary async chat.Engine command from JSON args.
func (b *Bridge) Command(cmd string, argsJSON string) error {
	e, err := b.engine()
	if err != nil {
		return err
	}
	return dispatchCommand(e, cmd, argsJSON)
}

func dispatchCommand(e chat.Engine, cmd string, argsJSON string) error {
	switch cmd {
	case "AcceptInvite":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.AcceptInvite(gid, aid)
		return nil

	case "AliasUser":
		var a struct{ UserID, Alias, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.AliasUser(uid, a.Alias, aid)
		return nil

	case "BlockGroup":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.BlockGroup(gid, aid)
		return nil

	case "BlockUser":
		var a struct{ UserID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.BlockUser(uid, aid)
		return nil

	case "CancelDownload":
		var a struct{ FileID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		fid, err := parseID("fileID", a.FileID)
		if err != nil {
			return err
		}
		e.CancelDownload(fid)
		return nil

	case "ClearDMChatHistory":
		var a struct{ UserID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.ClearDMChatHistory(uid, aid)
		return nil

	case "ClearGroupChatHistory":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.ClearGroupChatHistory(gid, aid)
		return nil

	case "CreateRecoveryCode":
		var a struct{ Password, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.CreateRecoveryCode(a.Password, aid)
		return nil

	case "CurrentDeviceActive":
		e.CurrentDeviceActive()
		return nil

	case "DeleteGroup":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.DeleteGroup(gid, aid)
		return nil

	case "DemoteGroupAdmin":
		var a struct{ GroupID, UserID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.DemoteGroupAdmin(gid, uid, aid)
		return nil

	case "DownloadFileToDisk":
		var a struct{ FileID, Destination string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		fid, err := parseID("fileID", a.FileID)
		if err != nil {
			return err
		}
		e.DownloadFileToDisk(fid, a.Destination)
		return nil

	case "GroupConnectionDesired":
		var a struct{ GroupID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		e.GroupConnectionDesired(gid)
		return nil

	case "InviteUserToGroup":
		var a struct{ GroupID, UserID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.InviteUserToGroup(gid, uid, aid)
		return nil

	case "LoadThreadHistory":
		var a struct {
			ThreadID        string
			IsGroup         bool
			BeforeTimestamp int64
			BeforeSavedAt   int64
			BeforeID        string
			Limit           int
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		tid, err := parseID("threadID", a.ThreadID)
		if err != nil {
			return err
		}
		bid, err := parseActionID(a.BeforeID)
		if err != nil {
			return err
		}
		limit := a.Limit
		if limit <= 0 {
			limit = chat.DefaultThreadHistoryPageSize
		}
		e.LoadThreadHistory(tid, a.IsGroup, a.BeforeTimestamp, a.BeforeSavedAt, bid, limit)
		return nil

	case "MarkAllDirectMessagesAsRead":
		var a struct{ UserID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		e.MarkAllDirectMessagesAsRead(uid)
		return nil

	case "MarkAllGroupMessagesAsRead":
		var a struct{ GroupID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		e.MarkAllGroupMessagesAsRead(gid)
		return nil

	case "MarkAsRead":
		var a struct{ ID, FrameType string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		id, err := parseID("id", a.ID)
		if err != nil {
			return err
		}
		e.MarkAsRead(id, a.FrameType)
		return nil

	case "PromoteGroupAdmin":
		var a struct{ GroupID, UserID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.PromoteGroupAdmin(gid, uid, aid)
		return nil

	case "RejectInvite":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RejectInvite(gid, aid)
		return nil

	case "RemoveUserFromGroup":
		var a struct{ GroupID, UserID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RemoveUserFromGroup(gid, uid, aid)
		return nil

	case "RenameDevice":
		var a struct{ DeviceID, Name, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		did, err := parseID("deviceID", a.DeviceID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RenameDevice(did, a.Name, aid)
		return nil

	case "RenameGroup":
		var a struct{ GroupID, NewName, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RenameGroup(gid, a.NewName, aid)
		return nil

	case "RequestAddUserString":
		var a struct{ ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RequestAddUserString(aid)
		return nil

	case "RequestSyncString":
		var a struct{ ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RequestSyncString(aid)
		return nil

	case "RequestToAddUser":
		var a struct{ Offer, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RequestToAddUser(a.Offer, aid)
		return nil

	case "RequestToManageEncryptedDevice":
		var a struct{ Data, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RequestToManageEncryptedDevice(a.Data, aid)
		return nil

	case "RequestToSync":
		var a struct{ Data, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RequestToSync(a.Data, aid)
		return nil

	case "RestrictGroupEdits":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RestrictGroupEdits(gid, aid)
		return nil

	case "RestrictPosting":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RestrictPosting(gid, aid)
		return nil

	case "RestrictUserManagement":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RestrictUserManagement(gid, aid)
		return nil

	case "RevokeDevice":
		var a struct{ DeviceID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		did, err := parseID("deviceID", a.DeviceID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RevokeDevice(did, aid)
		return nil

	case "RevokeInvite":
		var a struct{ GroupID, UserID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.RevokeInvite(gid, uid, aid)
		return nil

	case "SendDirectMessage":
		var a struct {
			ThreadID    string
			Text        string
			Attachments []AttachmentInput
			ActionID    string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		tid, err := parseID("threadID", a.ThreadID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		atts, err := PrepareOutgoingAttachments(a.Attachments)
		if err != nil {
			return err
		}
		e.SendDirectMessage(tid, a.Text, atts, aid)
		return nil

	case "SendGroupMessage":
		var a struct {
			ThreadID    string
			Text        string
			Attachments []AttachmentInput
			ActionID    string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		tid, err := parseID("threadID", a.ThreadID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		atts, err := PrepareOutgoingAttachments(a.Attachments)
		if err != nil {
			return err
		}
		e.SendGroupMessage(tid, a.Text, atts, aid)
		return nil

	case "SetActiveThread":
		var a struct{ ThreadID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		tid, err := parseActionID(a.ThreadID)
		if err != nil {
			return err
		}
		e.SetActiveThread(tid)
		return nil

	case "SetAutoJoinGroups":
		var a struct{ Value int }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		e.SetAutoJoinGroups(a.Value)
		return nil

	case "SetDMLastOpened":
		var a struct {
			UserID    string
			Timestamp int64
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		e.SetDMLastOpened(uid, a.Timestamp)
		return nil

	case "SetDMMutedUntil":
		var a struct {
			UserID     string
			MutedUntil int64
			ActionID   string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetDMMutedUntil(uid, a.MutedUntil, aid)
		return nil

	case "SetDMReadReceiptSettings":
		var a struct {
			UserID   string
			Override bool
			Enabled  bool
			ActionID string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetDMReadReceiptSettings(uid, a.Override, a.Enabled, aid)
		return nil

	case "SetDMRetention":
		var a struct {
			UserID    string
			Retention int64
			ActionID  string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetDMRetention(uid, a.Retention, aid)
		return nil

	case "SetDMTypingIndicatorSettings":
		var a struct {
			UserID   string
			Override bool
			Enabled  bool
			ActionID string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetDMTypingIndicatorSettings(uid, a.Override, a.Enabled, aid)
		return nil

	case "SetForeground":
		var a struct{ Value bool }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		e.SetForeground(a.Value)
		return nil

	case "SetGroupLastOpened":
		var a struct {
			GroupID   string
			Timestamp int64
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		e.SetGroupLastOpened(gid, a.Timestamp)
		return nil

	case "SetGroupMutedUntil":
		var a struct {
			GroupID    string
			MutedUntil int64
			ActionID   string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetGroupMutedUntil(gid, a.MutedUntil, aid)
		return nil

	case "SetGroupReadReceiptSettings":
		var a struct {
			GroupID  string
			Override bool
			Enabled  bool
			ActionID string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetGroupReadReceiptSettings(gid, a.Override, a.Enabled, aid)
		return nil

	case "SetGroupRetention":
		var a struct {
			GroupID   string
			Retention int64
			ActionID  string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetGroupRetention(gid, a.Retention, aid)
		return nil

	case "SetGroupTypingIndicatorSettings":
		var a struct {
			GroupID  string
			Override bool
			Enabled  bool
			ActionID string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetGroupTypingIndicatorSettings(gid, a.Override, a.Enabled, aid)
		return nil

	case "SetNewDMRetention":
		var a struct{ Value int64 }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		e.SetNewDMRetention(a.Value)
		return nil

	case "SetNewGroupRestrictGroupEdits":
		var a struct{ Value bool }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		e.SetNewGroupRestrictGroupEdits(a.Value)
		return nil

	case "SetNewGroupRestrictPosting":
		var a struct{ Value bool }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		e.SetNewGroupRestrictPosting(a.Value)
		return nil

	case "SetNewGroupRestrictUserManagement":
		var a struct{ Value bool }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		e.SetNewGroupRestrictUserManagement(a.Value)
		return nil

	case "SetNewGroupRetention":
		var a struct{ Value int64 }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		e.SetNewGroupRetention(a.Value)
		return nil

	case "SetOpenDM":
		var a struct {
			UserID   string
			Open     bool
			ActionID string
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetOpenDM(uid, a.Open, aid)
		return nil

	case "SetPassword":
		var a struct{ CurrentPassword, NewPassword, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetPassword(a.CurrentPassword, a.NewPassword, aid)
		return nil

	case "SetReadReceiptsByDefault":
		var a struct{ Value bool }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		e.SetReadReceiptsByDefault(a.Value)
		return nil

	case "SetScrolledDown":
		var a struct {
			ThreadID string
			Value    bool
		}
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		tid, err := parseActionID(a.ThreadID)
		if err != nil {
			return err
		}
		e.SetScrolledDown(tid, a.Value)
		return nil

	case "SetTypingIndicatorsByDefault":
		var a struct{ Value bool }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		e.SetTypingIndicatorsByDefault(a.Value)
		return nil

	case "SetUserNotes":
		var a struct{ UserID, Notes, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.SetUserNotes(uid, a.Notes, aid)
		return nil

	case "TypingInDirectMessage":
		var a struct{ UserID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		e.TypingInDirectMessage(uid)
		return nil

	case "TypingInGroup":
		var a struct{ GroupID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		e.TypingInGroup(gid)
		return nil

	case "UnblockUser":
		var a struct{ UserID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.UnblockUser(uid, aid)
		return nil

	case "UnrestrictGroupEdits":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.UnrestrictGroupEdits(gid, aid)
		return nil

	case "UnrestrictPosting":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.UnrestrictPosting(gid, aid)
		return nil

	case "UnrestrictUserManagement":
		var a struct{ GroupID, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		gid, err := parseID("groupID", a.GroupID)
		if err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.UnrestrictUserManagement(gid, aid)
		return nil

	case "UpdateDraft":
		var a struct{ ThreadID, Text string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		tid, err := parseID("threadID", a.ThreadID)
		if err != nil {
			return err
		}
		e.UpdateDraft(tid, a.Text)
		return nil

	case "UpdateProfileName":
		var a struct{ NewName, ActionID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		aid, err := parseActionID(a.ActionID)
		if err != nil {
			return err
		}
		e.UpdateProfileName(a.NewName, aid)
		return nil

	case "UserConnectionDesired":
		var a struct{ UserID string }
		if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
			return err
		}
		uid, err := parseID("userID", a.UserID)
		if err != nil {
			return err
		}
		e.UserConnectionDesired(uid)
		return nil

	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func parseID(field, s string) (chat.ID, error) {
	id, err := chat.ParseID(s)
	if err != nil {
		return chat.NilID, fmt.Errorf("invalid %s %q: %w", field, s, err)
	}
	return id, nil
}

func parseActionID(s string) (chat.ID, error) {
	if s == "" {
		return chat.NilID, nil
	}
	return parseID("actionID", s)
}

// ErrorCodeFor maps typed engine startup/recovery errors to machine-readable
// codes shared with the C# frontend.
func ErrorCodeFor(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, chat.ErrPasswordRequired):
		return string(chat.ErrorPasswordRequired)
	case errors.Is(err, chat.ErrWrongPassword):
		return string(chat.ErrorWrongPassword)
	case errors.Is(err, chat.ErrKeystoreSecretMissing):
		return string(chat.ErrorKeystoreSecretMissing)
	case errors.Is(err, chat.ErrKeystoreUnavailable):
		return string(chat.ErrorKeystoreUnavailable)
	case errors.Is(err, chat.ErrKeyFileMissing):
		return "KeyFileMissing"
	case errors.Is(err, chat.ErrKeyFileDamaged):
		return "KeyFileDamaged"
	case errors.Is(err, chat.ErrWrongRecoveryCode):
		return "WrongRecoveryCode"
	case errors.Is(err, chat.ErrMistypedRecoveryCode):
		return "MistypedRecoveryCode"
	case errors.Is(err, chat.ErrNoRecoveryCode):
		return "NoRecoveryCode"
	case errors.Is(err, chat.ErrInstallUnwrapped):
		return string(chat.ErrorInstallUnwrapped)
	case errors.Is(err, chat.ErrRollUnfinished):
		return string(chat.ErrorRollUnfinished)
	case errors.Is(err, chat.ErrSyncRequestCancelled):
		return string(chat.ErrorSyncRequestCancelled)
	case errors.Is(err, chat.ErrFileTooBig):
		return string(chat.ErrorFileTooBig)
	case errors.Is(err, chat.ErrFileEmpty):
		return string(chat.ErrorFileEmpty)
	default:
		return ""
	}
}
