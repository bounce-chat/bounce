package goengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/i2p"
	"github.com/bounce-chat/bounce/network/tor"
	"github.com/bounce-chat/bounce/platform"
)

var errNotStarted = errors.New("engine not started")

// backgroundI2PFallbackDelay is how long a background poll waits for Tor to complete sync before
// activating the deferred I2P network and recording sticky fallback for subsequent wakes.
const backgroundI2PFallbackDelay = 10 * time.Second

func backgroundI2PFallbackMarker(configDir string) string {
	return filepath.Join(configDir, "i2p", "bg_fallback")
}

func hasBackgroundI2PFallback(configDir string) bool {
	if configDir == "" {
		return false
	}
	_, err := os.Stat(backgroundI2PFallbackMarker(configDir))
	return err == nil
}

func setBackgroundI2PFallback(configDir string, enabled bool) {
	if configDir == "" {
		return
	}
	marker := backgroundI2PFallbackMarker(configDir)
	if !enabled {
		_ = os.Remove(marker)
		return
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
		return
	}
	_ = os.WriteFile(marker, []byte("1\n"), 0600)
}

// Engine is the bound handle around chat.Engine. All fields are unexported:
// gobind generates getters and setters for exported struct fields and we want
// none of that surface.
type Engine struct {
	mu                 sync.RWMutex
	e                  chat.Engine
	net                *tor.Network
	i2pNet             *i2p.Network
	configDir          string
	deferHiddenService bool
	i2pStickyFallback  bool
	eventsDone         chan struct{}

	// syncMu guards syncCancel for the active WaitForSync call so
	// CancelWaitForSync can unblock it from another thread without taking mu.
	syncMu      sync.Mutex
	syncCancel  context.CancelFunc
	syncWaitSeq uint64

	// files opens the attachments of an outgoing message. Set by Start.
	files chat.FileStore

	// userID caches the local profile's ID. chat.Engine.CurrentUserID() calls
	// log.Fatal when no profile row exists, which would take the whole process
	// down, so this package never calls it speculatively - it is populated from
	// InitialState, ProfileSet, SyncDeviceRequestAccepted and SetProfile instead.
	userID string
}

// NewEngine allocates an unstarted handle. Named NewEngine rather than New
// because gobind renders package functions as static methods and `new` is a
// Java keyword.
func NewEngine() *Engine { return &Engine{} }

// DefaultConfigDir is where the engine keeps its database, blobs and Tor keys.
// On Android this is fixed at /data/data/chat.bounce/bounce by
// platform.GetConfigDirectory, which is why the app's applicationId must stay
// chat.bounce.
func DefaultConfigDir() string { return platform.GetConfigDirectory() }

// Start constructs the chat engine and returns once it is running.
//
// Everything the install keeps at rest is encrypted, so Start first has to
// unlock it. secrets is the device's keystore. password is empty on the first
// attempt: an install that has one fails with ErrorPasswordRequired, and Start
// is called again with what the user typed. The other Error* codes say why an
// install could not be unlocked. A Start that fails has started nothing and can
// simply be called again.
//
// files is how the engine reads what the user attaches; see FileStore.
//
// When deferHiddenService is true, Tor starts in outbound-only mode without
// publishing our hidden service or starting the liveness canary until
// PublishHiddenService is called (used by short background polls).
//
// BLOCKING: unlocks and opens the sqlite database, loads keys and starts the
// embedded Tor stack. This takes seconds, not milliseconds. Never call it on
// the main thread.
func (a *Engine) Start(configDir string, password string, secrets SecretStore, files FileStore, events EventSink, deferHiddenService bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.e != nil {
		return errors.New("engine already started")
	}
	if events == nil {
		return errors.New("an event sink is required")
	}

	// Before chat.Open, so the Tor bootstrap is visible. chat.Open only sets a
	// level and adds its file hook, so it will not undo this.
	installPlatformLogger()

	install := installPlatform(configDir, secrets)
	install.Files = boundFileStore{store: files}
	torNet := &tor.Network{DeferHiddenService: deferHiddenService}
	nets := []chat.Network{torNet}
	var i2pNet *i2p.Network
	stickyFallback := false
	if i2p.Supported() {
		if deferHiddenService {
			stickyFallback = hasBackgroundI2PFallback(configDir)
			i2pNet = &i2p.Network{DeferStart: !stickyFallback}
		} else {
			i2pNet = &i2p.Network{}
		}
		nets = append(nets, i2pNet)
	}
	engine, err := chat.Open(nets, install, password)
	if err != nil {
		return coded(err)
	}
	eventsDone := make(chan struct{})
	a.files = install.Files
	a.net = torNet
	a.i2pNet = i2pNet
	a.configDir = configDir
	a.deferHiddenService = deferHiddenService
	a.i2pStickyFallback = stickyFallback
	a.e = engine
	a.eventsDone = eventsDone
	go pumpEvents(engine.Events(), events, a.setUserID, eventsDone)
	return nil
}

// PublishHiddenService ends outbound-only mode for an engine started with
// deferHiddenService=true, publishing the hidden service and starting the
// liveness canary on the live Tor client without restarting Tor. Safe to call
// when already publishing, during bootstrap, or when stopped.
func (a *Engine) PublishHiddenService() {
	a.mu.RLock()
	torNet := a.net
	i2pNet := a.i2pNet
	a.mu.RUnlock()
	if torNet != nil {
		torNet.PublishHiddenService()
	}
	if i2pNet != nil {
		i2pNet.Activate()
	}
}

// Stop shuts the engine down and waits for the event pump to finish delivering
// any remaining buffered events to EventSink. Safe to call more than once.
func (a *Engine) Stop() {
	a.CancelWaitForSync()
	a.mu.Lock()
	e := a.e
	eventsDone := a.eventsDone
	a.e = nil
	a.net = nil
	a.i2pNet = nil
	a.configDir = ""
	a.deferHiddenService = false
	a.i2pStickyFallback = false
	a.eventsDone = nil
	a.mu.Unlock()

	if e != nil {
		e.Shutdown()
	}
	if eventsDone != nil {
		<-eventsDone
	}

	a.mu.Lock()
	a.userID = ""
	a.mu.Unlock()
}

// WaitForSync blocks until at least one sync device (regular or encrypted)
// finishes a bidirectional frame reference flow since Start, or until
// timeoutMs elapses, CancelWaitForSync is called, or Stop is called. When
// timeoutMs <= 0, chat.DefaultBackgroundSyncTimeout is used.
//
// BLOCKING: never call on the main thread.
func (a *Engine) WaitForSync(timeoutMs int64) (bool, error) {
	e, err := a.engine()
	if err != nil {
		return false, err
	}

	timeout := chat.DefaultBackgroundSyncTimeout
	if timeoutMs > 0 {
		timeout = time.Duration(timeoutMs) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)

	a.syncMu.Lock()
	if a.syncCancel != nil {
		a.syncCancel()
	}
	a.syncWaitSeq++
	seq := a.syncWaitSeq
	a.syncCancel = cancel
	a.syncMu.Unlock()

	a.mu.RLock()
	torNet := a.net
	i2pNet := a.i2pNet
	configDir := a.configDir
	deferHiddenService := a.deferHiddenService
	sticky := a.i2pStickyFallback
	a.mu.RUnlock()

	var fallbackActivated atomic.Bool
	var fallbackDone chan struct{}
	var fallbackWait sync.WaitGroup
	if deferHiddenService && i2pNet != nil && !sticky {
		delay := backgroundI2PFallbackDelay
		if delay > timeout/2 {
			delay = timeout / 2
		}
		fallbackDone = make(chan struct{})
		fallbackWait.Add(1)
		go func() {
			defer fallbackWait.Done()
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-fallbackDone:
				return
			case <-ctx.Done():
				return
			case <-timer.C:
				fallbackActivated.Store(true)
				setBackgroundI2PFallback(configDir, true)
				i2pNet.Activate()
			}
		}()
	}

	synced := e.WaitForSync(ctx)

	if fallbackDone != nil {
		close(fallbackDone)
		fallbackWait.Wait()
	}

	// Clear sticky fallback once a background poll syncs with Tor online without needing lazy I2P rescue.
	if deferHiddenService && synced && !fallbackActivated.Load() && (torNet == nil || torNet.Online()) {
		setBackgroundI2PFallback(configDir, false)
	}

	a.syncMu.Lock()
	if a.syncWaitSeq == seq {
		a.syncCancel = nil
	}
	a.syncMu.Unlock()
	cancel()

	return synced, nil
}

// CancelWaitForSync interrupts an active WaitForSync call without stopping the
// engine, so a foreground UI can take over a live engine that was opened for a
// background poll. Safe to call when no wait is active.
func (a *Engine) CancelWaitForSync() {
	a.syncMu.Lock()
	cancel := a.syncCancel
	a.syncCancel = nil
	a.syncMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Ready reports whether Start has completed.
func (a *Engine) Ready() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.e != nil
}

// engine returns the live engine or an error. This replaces the old eval.go
// `for b == nil { sleep(500ms) }` spin, which blocked a Binder thread with no
// timeout and no way to tell "not ready" from "hung".
func (a *Engine) engine() (chat.Engine, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.e == nil {
		return nil, errNotStarted
	}
	return a.e, nil
}

func (a *Engine) setUserID(id string) {
	a.mu.Lock()
	a.userID = id
	a.mu.Unlock()
}

// CurrentUserID returns the local profile's user ID, or an error when no
// profile has been created yet.
func (a *Engine) CurrentUserID() (string, error) {
	a.mu.RLock()
	id := a.userID
	a.mu.RUnlock()
	if id == "" {
		return "", errors.New("no profile has been created on this device")
	}
	return id, nil
}

// parseID centralizes ID conversion so a malformed ID is always reported as a
// distinct, attributable error rather than being mixed in with engine errors.
func parseID(field, s string) (chat.ID, error) {
	id, err := chat.ParseID(s)
	if err != nil {
		return chat.NilID, fmt.Errorf("invalid %s %q: %w", field, s, err)
	}
	return id, nil
}

// ---------------------------------------------------------------------------
// Profile and setup
// ---------------------------------------------------------------------------

func (a *Engine) SetProfile(profileName string, image []byte, deviceName string, actionID string) error {
	e, err := a.engine()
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

func (a *Engine) UpdateProfileName(newName string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.UpdateProfileName(newName, aid)
	return nil
}

func (a *Engine) UpdateProfileImage(newImage []byte, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.UpdateProfileImage(newImage, aid)
	return nil
}

func (a *Engine) RequestAddUserString(actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RequestAddUserString(aid)
	return nil
}

func (a *Engine) RequestToAddUser(offer string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RequestToAddUser(offer, aid)
	return nil
}

// ---------------------------------------------------------------------------
// Devices and sync
// ---------------------------------------------------------------------------

func (a *Engine) RequestSyncString(actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RequestSyncString(aid)
	return nil
}

func (a *Engine) RequestToSync(data string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RequestToSync(data, aid)
	return nil
}

// CancelSyncRequest gives up on a pairing request that has not been answered. It returns at once even while
// RequestToSync is still dialling: that request carries on, sends nothing, and emits ActionResult with
// ErrorSyncRequestCancelled.
//
// False means the answer was accepted first. The profile is on this device and the import has begun, so the caller
// should carry on as it would after SyncDeviceRequestAccepted.
func (a *Engine) CancelSyncRequest() (bool, error) {
	e, err := a.engine()
	if err != nil {
		return false, err
	}
	return e.CancelSyncRequest(), nil
}

func (a *Engine) RequestToManageEncryptedDevice(data string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RequestToManageEncryptedDevice(data, aid)
	return nil
}

func (a *Engine) RenameDevice(deviceID string, name string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("deviceID", deviceID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RenameDevice(id, name, aid)
	return nil
}

func (a *Engine) RevokeDevice(deviceID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("deviceID", deviceID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RevokeDevice(id, aid)
	return nil
}

func (a *Engine) CurrentDeviceActive() {
	if e, err := a.engine(); err == nil {
		e.CurrentDeviceActive()
	}
}

// ---------------------------------------------------------------------------
// Users
// ---------------------------------------------------------------------------

func (a *Engine) AliasUser(userID string, alias string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.AliasUser(id, alias, aid)
	return nil
}

func (a *Engine) SetUserNotes(userID string, notes string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetUserNotes(id, notes, aid)
	return nil
}

func (a *Engine) BlockUser(userID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.BlockUser(id, aid)
	return nil
}

func (a *Engine) UnblockUser(userID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.UnblockUser(id, aid)
	return nil
}

func (a *Engine) UserConnectionDesired(userID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	e.UserConnectionDesired(id)
	return nil
}

func (a *Engine) GroupConnectionDesired(groupID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	e.GroupConnectionDesired(id)
	return nil
}

// ---------------------------------------------------------------------------
// Direct message threads
// ---------------------------------------------------------------------------

func (a *Engine) SetOpenDM(userID string, open bool, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetOpenDM(id, open, aid)
	return nil
}

func (a *Engine) SetDMRetention(userID string, retention int64, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetDMRetention(id, retention, aid)
	return nil
}

func (a *Engine) SetDMMutedUntil(userID string, mutedUntil int64, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetDMMutedUntil(id, mutedUntil, aid)
	return nil
}

func (a *Engine) SetDMReadReceiptSettings(userID string, override bool, enabled bool, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetDMReadReceiptSettings(id, override, enabled, aid)
	return nil
}

func (a *Engine) SetDMTypingIndicatorSettings(userID string, override bool, enabled bool, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetDMTypingIndicatorSettings(id, override, enabled, aid)
	return nil
}

func (a *Engine) SetDMLastOpened(userID string, timestamp int64) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	e.SetDMLastOpened(id, timestamp)
	return nil
}

func (a *Engine) ClearDMChatHistory(userID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.ClearDMChatHistory(id, aid)
	return nil
}

func (a *Engine) MarkAllDirectMessagesAsRead(userID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	e.MarkAllDirectMessagesAsRead(id)
	return nil
}

func (a *Engine) LoadThreadHistory(threadID string, isGroup bool, beforeTimestamp int64, beforeSavedAt int64, beforeID string, limit int) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	tid, err := parseID("threadID", threadID)
	if err != nil {
		return err
	}
	bid := chat.NilID
	if beforeID != "" {
		bid, err = parseID("beforeID", beforeID)
		if err != nil {
			return err
		}
	}
	e.LoadThreadHistory(tid, isGroup, beforeTimestamp, beforeSavedAt, bid, limit)
	return nil
}

func (a *Engine) TypingInDirectMessage(userID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	e.TypingInDirectMessage(id)
	return nil
}

// ---------------------------------------------------------------------------
// Groups
// ---------------------------------------------------------------------------

// CreateGroup takes chat.NewGroup as JSON with the avatar supplied separately,
// so image bytes never pass through a JSON string.
func (a *Engine) CreateGroup(newGroupJSON string, image []byte, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	var ng chat.NewGroup
	if err := json.Unmarshal([]byte(newGroupJSON), &ng); err != nil {
		return fmt.Errorf("createGroup: bad NewGroup JSON: %w", err)
	}
	ng.Image = image
	e.CreateGroup(ng, aid)
	return nil
}

func (a *Engine) RenameGroup(groupID string, newName string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RenameGroup(id, newName, aid)
	return nil
}

func (a *Engine) SetGroupImage(groupID string, image []byte, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetGroupImage(id, image, aid)
	return nil
}

func (a *Engine) DeleteGroup(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.DeleteGroup(id, aid)
	return nil
}

func (a *Engine) BlockGroup(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.BlockGroup(id, aid)
	return nil
}

func (a *Engine) AcceptInvite(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.AcceptInvite(id, aid)
	return nil
}

func (a *Engine) RejectInvite(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RejectInvite(id, aid)
	return nil
}

func (a *Engine) InviteUserToGroup(groupID string, userID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	gid, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	uid, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.InviteUserToGroup(gid, uid, aid)
	return nil
}

func (a *Engine) RevokeInvite(groupID string, userID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	gid, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	uid, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RevokeInvite(gid, uid, aid)
	return nil
}

func (a *Engine) RemoveUserFromGroup(groupID string, userID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	gid, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	uid, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RemoveUserFromGroup(gid, uid, aid)
	return nil
}

func (a *Engine) PromoteGroupAdmin(groupID string, userID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	gid, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	uid, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.PromoteGroupAdmin(gid, uid, aid)
	return nil
}

func (a *Engine) DemoteGroupAdmin(groupID string, userID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	gid, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	uid, err := parseID("userID", userID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.DemoteGroupAdmin(gid, uid, aid)
	return nil
}

func (a *Engine) RestrictUserManagement(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RestrictUserManagement(id, aid)
	return nil
}

func (a *Engine) UnrestrictUserManagement(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.UnrestrictUserManagement(id, aid)
	return nil
}

func (a *Engine) RestrictGroupEdits(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RestrictGroupEdits(id, aid)
	return nil
}

func (a *Engine) UnrestrictGroupEdits(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.UnrestrictGroupEdits(id, aid)
	return nil
}

func (a *Engine) RestrictPosting(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.RestrictPosting(id, aid)
	return nil
}

func (a *Engine) UnrestrictPosting(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.UnrestrictPosting(id, aid)
	return nil
}

func (a *Engine) SetGroupRetention(groupID string, retention int64, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetGroupRetention(id, retention, aid)
	return nil
}

func (a *Engine) SetGroupMutedUntil(groupID string, mutedUntil int64, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetGroupMutedUntil(id, mutedUntil, aid)
	return nil
}

func (a *Engine) SetGroupReadReceiptSettings(groupID string, override bool, enabled bool, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetGroupReadReceiptSettings(id, override, enabled, aid)
	return nil
}

func (a *Engine) SetGroupTypingIndicatorSettings(groupID string, override bool, enabled bool, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.SetGroupTypingIndicatorSettings(id, override, enabled, aid)
	return nil
}

func (a *Engine) SetGroupLastOpened(groupID string, timestamp int64) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	e.SetGroupLastOpened(id, timestamp)
	return nil
}

func (a *Engine) ClearGroupChatHistory(groupID string, actionID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	aid, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	e.ClearGroupChatHistory(id, aid)
	return nil
}

func (a *Engine) MarkAllGroupMessagesAsRead(groupID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	e.MarkAllGroupMessagesAsRead(id)
	return nil
}

func (a *Engine) TypingInGroup(groupID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("groupID", groupID)
	if err != nil {
		return err
	}
	e.TypingInGroup(id)
	return nil
}

// ---------------------------------------------------------------------------
// Reading state
// ---------------------------------------------------------------------------

func (a *Engine) NetworkOnline() bool {
	e, err := a.engine()
	if err != nil {
		return false
	}
	return e.NetworkOnline()
}

// VersionString is the engine's build identity - release version plus VCS
// revision - for display in the UI.
//
// Empty before the engine exists rather than an error: this is a label on a
// settings screen, and a screen reachable only once the engine is running has
// nothing useful to do with a failure here.
func (a *Engine) VersionString() string {
	e, err := a.engine()
	if err != nil {
		return ""
	}
	return e.VersionString()
}

// ---------------------------------------------------------------------------
// Read state, drafts, presence hints
// ---------------------------------------------------------------------------

// MarkAsRead marks one thread item read. frameType is one of the Type*
// constants in this package.
func (a *Engine) MarkAsRead(id string, frameType string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	fid, err := parseID("id", id)
	if err != nil {
		return err
	}
	e.MarkAsRead(fid, frameType)
	return nil
}

func (a *Engine) SetActiveThread(threadID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	// chat.NilID is meaningful here: it means "no thread is open".
	if threadID == "" {
		e.SetActiveThread(chat.NilID)
		return nil
	}
	id, err := parseID("threadID", threadID)
	if err != nil {
		return err
	}
	e.SetActiveThread(id)
	return nil
}

func (a *Engine) SetScrolledDown(threadID string, value bool) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("threadID", threadID)
	if err != nil {
		return err
	}
	e.SetScrolledDown(id, value)
	return nil
}

func (a *Engine) UpdateDraft(threadID string, text string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("threadID", threadID)
	if err != nil {
		return err
	}
	e.UpdateDraft(id, text)
	return nil
}

func (a *Engine) SetForeground(foreground bool) {
	if e, err := a.engine(); err == nil {
		e.SetForeground(foreground)
	}
}

// SetNotificationIcon caches the avatar the engine should attach to
// notifications for a thread. thread is an ID hex string.
func (a *Engine) SetNotificationIcon(thread string, icon []byte) {
	if e, err := a.engine(); err == nil {
		e.SetNotificationIcon(thread, icon)
	}
}

// ---------------------------------------------------------------------------
// Global settings
// ---------------------------------------------------------------------------

// SetAutoJoinGroups takes int32 rather than int: gobind maps Go int to Java
// long, which is a misleading signature for a small enum-like setting.
func (a *Engine) SetAutoJoinGroups(value int32) {
	if e, err := a.engine(); err == nil {
		e.SetAutoJoinGroups(int(value))
	}
}

func (a *Engine) SetNewDMRetention(value int64) {
	if e, err := a.engine(); err == nil {
		e.SetNewDMRetention(value)
	}
}

func (a *Engine) SetNewGroupRetention(value int64) {
	if e, err := a.engine(); err == nil {
		e.SetNewGroupRetention(value)
	}
}

func (a *Engine) SetNewGroupRestrictUserManagement(value bool) {
	if e, err := a.engine(); err == nil {
		e.SetNewGroupRestrictUserManagement(value)
	}
}

func (a *Engine) SetNewGroupRestrictGroupEdits(value bool) {
	if e, err := a.engine(); err == nil {
		e.SetNewGroupRestrictGroupEdits(value)
	}
}

func (a *Engine) SetNewGroupRestrictPosting(value bool) {
	if e, err := a.engine(); err == nil {
		e.SetNewGroupRestrictPosting(value)
	}
}

func (a *Engine) SetReadReceiptsByDefault(value bool) {
	if e, err := a.engine(); err == nil {
		e.SetReadReceiptsByDefault(value)
	}
}

func (a *Engine) SetTypingIndicatorsByDefault(value bool) {
	if e, err := a.engine(); err == nil {
		e.SetTypingIndicatorsByDefault(value)
	}
}

// ---------------------------------------------------------------------------
// Files
// ---------------------------------------------------------------------------

// GetFilePath is where the user keeps a downloaded file that is too large to
// embed: the content URI it was attached from or downloaded to, which Kotlin
// can open for itself.
//
// A file the engine keeps in its own storage has no such place. It is encrypted
// there, so it is read with GetFileData or OpenFile, and this returns an empty
// string for it. Returns an error until the download finishes. BLOCKING: one
// database read.
func (a *Engine) GetFilePath(fileID string) (string, error) {
	e, err := a.engine()
	if err != nil {
		return "", err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return "", err
	}
	location, err := e.GetFilePath(id)
	if errors.Is(err, chat.ErrFileInBlobs) {
		return "", nil
	}
	return location, err
}

// GetFileData is the whole of a downloaded file, decrypted if the engine keeps
// it in its own storage. It is for what has to be in memory anyway, an image or
// an avatar about to be decoded: everything crosses JNI as one byte[]. Use
// OpenFile to read a part of a file, or one too large to hold. BLOCKING: reads
// from disk.
func (a *Engine) GetFileData(fileID string) ([]byte, error) {
	e, err := a.engine()
	if err != nil {
		return nil, err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return nil, err
	}
	return e.GetFileData(id)
}

// OpenFile opens a downloaded file to be read from any offset, wherever it is
// kept. A file in the engine's own storage is decrypted as it is read, which is
// what lets a video kept there be played and seeked without ever being written
// out as it is. The caller must Close the reader. BLOCKING: one database read
// and one open.
func (a *Engine) OpenFile(fileID string) (*FileReader, error) {
	e, err := a.engine()
	if err != nil {
		return nil, err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return nil, err
	}
	reader, err := e.OpenFile(id)
	if err != nil {
		return nil, err
	}
	return &FileReader{reader: reader}, nil
}

// FileReader reads one open file. Its methods may be called from any thread,
// several at once.
type FileReader struct {
	reader chat.FileReader
}

// Size is the length of the file in bytes.
func (r *FileReader) Size() int64 {
	return r.reader.Size()
}

// ReadAt returns up to length bytes of the file starting at offset. It returns
// fewer where the file ends, and none at or past the end, which is not an
// error. BLOCKING: reads from disk, and decrypts.
func (r *FileReader) ReadAt(offset int64, length int) ([]byte, error) {
	if offset < 0 || length < 0 {
		return nil, errors.New("offset and length must not be negative")
	}
	if offset >= r.reader.Size() {
		return []byte{}, nil
	}
	data := make([]byte, min(int64(length), r.reader.Size()-offset))
	read, err := r.reader.ReadAt(data, offset)
	if err != nil && err != io.EOF {
		return nil, err
	}
	return data[:read], nil
}

// Close releases the file. The reader must not be used afterwards.
func (r *FileReader) Close() error {
	return r.reader.Close()
}

func (a *Engine) FileDownloaded(fileID string) (bool, error) {
	e, err := a.engine()
	if err != nil {
		return false, err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return false, err
	}
	return e.FileDownloaded(id), nil
}

func (a *Engine) FileEmbedded(fileID string) (bool, error) {
	e, err := a.engine()
	if err != nil {
		return false, err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return false, err
	}
	return e.FileEmbedded(id), nil
}

func (a *Engine) FileWanted(fileID string) (bool, error) {
	e, err := a.engine()
	if err != nil {
		return false, err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return false, err
	}
	return e.FileWanted(id), nil
}

// DownloadFileToDisk starts downloading a file too large to embed into the
// place the user picked for it, and returns at once: progress and completion
// arrive as events.
//
// The destination is the content URI of a document the user created, which the
// engine writes into through the FileStore for as long as the download takes.
// The caller must hold the persistable permission to read and write it before
// calling. The file stays there when its message is deleted.
func (a *Engine) DownloadFileToDisk(fileID string, destination string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return err
	}
	e.DownloadFileToDisk(id, destination)
	return nil
}

func (a *Engine) CancelDownload(fileID string) error {
	e, err := a.engine()
	if err != nil {
		return err
	}
	id, err := parseID("fileID", fileID)
	if err != nil {
		return err
	}
	e.CancelDownload(id)
	return nil
}
