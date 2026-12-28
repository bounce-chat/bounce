//go:build (linux && !android) || freebsd || openbsd

package gtk

/*
#cgo pkg-config: gtk4 gstreamer-1.0 gstreamer-app-1.0 gstreamer-video-1.0
#include "c_ui.h"
#include <stdlib.h>
*/
import "C"

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/tor"
	"github.com/bounce-chat/bounce/platform"
	"github.com/bounce-chat/bounce/ui/assets"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
)

var (
	dispatchMutex    sync.Mutex
	uiQueue          []func()
	uiDrainScheduled bool

	eventQueueMutex     sync.Mutex
	eventQueue          []chat.Event
	eventQueueScheduled bool

	actionMutex       sync.Mutex
	actionCallbacks   = map[chat.ID]func(chat.ActionResult){}
	addUserCallbacks  = map[chat.ID]func(string){}
	syncStrCallbacks  = map[chat.ID]func(string){}
	recoveryCallbacks = map[chat.ID]func(string){}

	fileBytesMutex sync.Mutex
	fileBytesCache = map[chat.ID][]byte{}
	blurHashCache  = map[string]cachedRGBA{}
	notifIconsSent = map[string]chat.ID{}

	qrScanMutex   sync.Mutex
	qrScanClaimed bool

	app *controller
)

type cachedRGBA struct {
	pix []byte
	w   int
	h   int
}

type pendingAttachment struct {
	path  string
	name  string
	size  int64
	image bool
}

type controller struct {
	platform  chat.Platform
	engine    chat.Engine
	store     *Store
	prefs     Prefs
	prefsPath string

	portalDark      bool
	portalSupported bool
	trayAvailable   bool

	// Locked navigation context
	lockedBackToUnlock bool

	// Onboarding state
	onboardingView       string // "", "welcome", "create", "link1", "link2", "link_progress"
	onboardingDeviceName string
	onboardingSyncCode   string
	onboardingAccepted   bool
	onboardingSyncDone   bool

	// Main shell state
	threadSearch        string
	contactsSearch      string
	currentSubview      string
	subviewTargetID     chat.ID
	subviewStack        []subviewEntry
	activeThread        ThreadKey
	hasActiveThread     bool
	activeShowingInvite bool
	forceScrollBottom   bool
	scrolledDown        bool
	foreground          bool
	timelineKey         ThreadKey
	timelineStamps      []timelineRowStamp
	fileEventSeq        map[chat.ID]uint64

	pendingAtts []pendingAttachment

	// Add Contact / Link Device transient state
	addUserCode      string
	addUserQR        []byte
	addUserStatus    string
	addUserBusy      bool
	addUserIsError   bool
	syncCode         string
	syncQR           []byte
	encStatus        string
	encBusy          bool
	encIsError       bool
	pendingPassWasOn bool
	pendingUnwrapped bool
}

// Main starts Bounce with the native pure-GTK4 desktop UI.
func Main() {
	runtime.LockOSThread()

	prefsPath, _ := defaultPrefsPath()
	prefs := loadPrefsFrom(prefsPath)
	if err := i18n.SetLocale(prefs.Language); err != nil {
		prefs.Language = "en"
		_ = i18n.SetLocale("en")
	}

	app = &controller{
		platform:  platform.Get(),
		store:     newStore(),
		prefs:     prefs,
		prefsPath: prefsPath,
	}

	app.portalDark, app.portalSupported = startColorSchemeMonitor(func(preferDark bool) {
		runOnUI(func() {
			app.portalDark = preferDark
			if app.prefs.ThemeMode == themeSystem {
				app.applyTheme()
			}
		})
	})

	app.trayAvailable = appTray.available()

	dark := app.effectiveDarkTheme()
	rtl := isRTLLocale(app.prefs.Language)

	C.bounce_gtk_run(
		C.int(app.prefs.WindowWidth),
		C.int(app.prefs.WindowHeight),
		boolToC(dark),
		boolToC(rtl),
		boolToC(app.prefs.SystemTray && app.trayAvailable),
	)

	appTray.stop()
	stopColorSchemeMonitor()
}

func runOnUI(fn func()) {
	dispatchMutex.Lock()
	uiQueue = append(uiQueue, fn)
	needSchedule := !uiDrainScheduled
	uiDrainScheduled = true
	dispatchMutex.Unlock()
	if needSchedule {
		C.bounce_gtk_schedule_drain()
	}
}

func drainUIQueue() {
	for {
		dispatchMutex.Lock()
		if len(uiQueue) == 0 {
			uiDrainScheduled = false
			dispatchMutex.Unlock()
			return
		}
		batch := uiQueue
		uiQueue = nil
		dispatchMutex.Unlock()

		for _, fn := range batch {
			fn()
		}
	}
}

func (c *controller) effectiveDarkTheme() bool {
	switch c.prefs.ThemeMode {
	case themeDark:
		return true
	case themeLight:
		return false
	default:
		return c.portalDark
	}
}

func (c *controller) applyTheme() {
	C.bounce_gtk_set_dark_theme(boolToC(c.effectiveDarkTheme()))
	if c.store.Profile != nil {
		c.renderThreads(false)
		if c.hasActiveThread {
			c.timelineStamps = nil
			c.renderActiveConversation(false)
		}
	}
}

func (c *controller) savePrefs() {
	if c.prefsPath != "" {
		_ = savePrefsTo(c.prefsPath, c.prefs)
	}
}

func (c *controller) enableTray(enable bool) {
	if enable {
		cName := C.CString("bounce")
		useThemeIcon := C.bounce_gtk_has_theme_icon(cName) != 0
		C.free(unsafe.Pointer(cName))
		ok := appTray.start(
			useThemeIcon,
			func() { runOnUI(func() { C.bounce_gtk_present_window() }) },
			func() { runOnUI(func() { C.bounce_gtk_quit() }) },
		)
		c.trayAvailable = ok || appTray.available()
		C.bounce_gtk_set_tray_state(boolToC(ok), boolToC(c.trayAvailable))
	} else {
		appTray.stop()
		C.bounce_gtk_set_tray_state(C.FALSE, boolToC(c.trayAvailable))
	}
}

func (c *controller) onGTKReady() {
	if c.prefs.SystemTray && c.trayAvailable {
		c.enableTray(true)
	} else {
		C.bounce_gtk_set_tray_state(C.FALSE, boolToC(c.trayAvailable))
	}
	c.openEngine("")
}

func (c *controller) onGTKShutdown() {
	clearVideoThumbCache()
	if c.engine != nil {
		c.engine.Shutdown()
		c.engine = nil
	}
}

func (c *controller) openEngine(password string) {
	c.showLockedOpening(i18n.StartupOpening())
	go func() {
		torNet := &tor.Network{}
		eng, err := chat.Open([]chat.Network{torNet}, []string{torNet.Name()}, c.platform, password)
		runOnUI(func() {
			if err != nil {
				c.handleOpenError(err, password)
				return
			}
			c.engine = eng
			c.showLockedOpening(i18n.StartupLoading())
			if c.foreground {
				eng.SetForeground(true)
			}
			go c.consumeEvents(eng.Events())
		})
	}()
}

func (c *controller) handleOpenError(err error, password string) {
	switch {
	case errors.Is(err, chat.ErrPasswordRequired):
		c.lockedBackToUnlock = true
		c.showLockedUnlock("")
	case errors.Is(err, chat.ErrWrongPassword):
		c.lockedBackToUnlock = true
		c.showLockedUnlock(i18n.LockWrongPassword())
	case errors.Is(err, chat.ErrKeystoreSecretMissing):
		c.lockedBackToUnlock = false
		c.showLockedRecover(i18n.LockRecoverKeystore(), "", false)
	case errors.Is(err, chat.ErrKeystoreUnavailable):
		c.showLockedFailed(i18n.LockKeystoreUnavailableTitle(), i18n.LockKeystoreUnavailable(), password)
	case errors.Is(err, chat.ErrKeyFileMissing):
		c.showLockedDeadEnd(i18n.LockDeadEndKeyFileMissing(), false)
	case errors.Is(err, chat.ErrKeyFileDamaged):
		c.showLockedDeadEnd(i18n.LockDeadEndKeyFileDamaged(), false)
	default:
		log.WithFields(log.Fields{"error": err.Error()}).Error("Bounce could not be opened")
		c.showLockedFailed(i18n.LockFailedTitle(), err.Error(), password)
	}
}

func (c *controller) recoverInstall(code, newPassword string) {
	c.showLockedOpening(i18n.StartupOpening())
	go func() {
		err := chat.Recover(c.platform, code, newPassword)
		runOnUI(func() {
			if err == nil {
				c.showLockedRecovered(newPassword)
				return
			}
			switch {
			case errors.Is(err, chat.ErrMistypedRecoveryCode):
				expl := i18n.LockRecoverKeystore()
				if c.lockedBackToUnlock {
					expl = i18n.LockRecoverForgotten()
				}
				c.showLockedRecover(expl, i18n.LockCodeMistyped(), c.lockedBackToUnlock)
			case errors.Is(err, chat.ErrWrongRecoveryCode):
				expl := i18n.LockRecoverKeystore()
				if c.lockedBackToUnlock {
					expl = i18n.LockRecoverForgotten()
				}
				c.showLockedRecover(expl, i18n.LockCodeWrong(), c.lockedBackToUnlock)
			case errors.Is(err, chat.ErrNoRecoveryCode):
				c.showLockedDeadEnd(i18n.LockDeadEndNeverHadCode(), c.lockedBackToUnlock)
			case errors.Is(err, chat.ErrKeyFileMissing):
				c.showLockedDeadEnd(i18n.LockDeadEndKeyFileMissing(), false)
			case errors.Is(err, chat.ErrKeyFileDamaged):
				c.showLockedDeadEnd(i18n.LockDeadEndKeyFileDamaged(), false)
			default:
				expl := i18n.LockRecoverKeystore()
				if c.lockedBackToUnlock {
					expl = i18n.LockRecoverForgotten()
				}
				c.showLockedRecover(expl, i18n.LockRecoverFailed(err.Error()), c.lockedBackToUnlock)
			}
		})
	}()
}

func (c *controller) resetInstall() {
	c.showLockedOpening(i18n.StartupOpening())
	go func() {
		err := chat.Reset(c.platform)
		runOnUI(func() {
			if err != nil {
				c.showLockedFailed(i18n.LockFailedTitle(), i18n.LockResetFailed(err.Error()), "")
				return
			}
			c.prefs.DismissedHistoryWarning = false
			c.prefs.DismissedRecoveryBanner = false
			c.savePrefs()
			c.openEngine("")
		})
	}()
}

// --- Async Action Tracking ---

func registerAction(cb func(chat.ActionResult)) chat.ID {
	id := chat.NewID()
	if cb != nil {
		actionMutex.Lock()
		actionCallbacks[id] = cb
		actionMutex.Unlock()
	}
	return id
}

func registerAddUserString(cb func(string)) chat.ID {
	id := chat.NewID()
	actionMutex.Lock()
	addUserCallbacks[id] = cb
	actionMutex.Unlock()
	return id
}

func registerSyncString(cb func(string)) chat.ID {
	id := chat.NewID()
	actionMutex.Lock()
	syncStrCallbacks[id] = cb
	actionMutex.Unlock()
	return id
}

func registerRecoveryCode(onCode func(string), onRes func(chat.ActionResult)) chat.ID {
	id := chat.NewID()
	actionMutex.Lock()
	if onCode != nil {
		recoveryCallbacks[id] = onCode
	}
	if onRes != nil {
		actionCallbacks[id] = onRes
	}
	actionMutex.Unlock()
	return id
}

// --- Engine Event Loop ---

func (c *controller) consumeEvents(events <-chan chat.Event) {
	for ev := range events {
		eventQueueMutex.Lock()
		eventQueue = append(eventQueue, ev)
		needSchedule := !eventQueueScheduled
		eventQueueScheduled = true
		eventQueueMutex.Unlock()
		if needSchedule {
			runOnUI(c.drainEventQueue)
		}
	}
}

func (c *controller) drainEventQueue() {
	const maxEventsPerTick = 2048
	eventQueueMutex.Lock()
	if len(eventQueue) == 0 {
		eventQueueScheduled = false
		eventQueueMutex.Unlock()
		return
	}
	var batch []chat.Event
	var more bool
	if len(eventQueue) > maxEventsPerTick {
		batch = append([]chat.Event(nil), eventQueue[:maxEventsPerTick]...)
		remaining := len(eventQueue) - maxEventsPerTick
		copy(eventQueue, eventQueue[maxEventsPerTick:])
		clear(eventQueue[remaining:])
		eventQueue = eventQueue[:remaining]
		more = true
	} else {
		batch = eventQueue
		eventQueue = nil
		eventQueueScheduled = false
	}
	eventQueueMutex.Unlock()

	c.handleEngineEvents(batch)

	if more {
		runOnUI(c.drainEventQueue)
	}
}

func (c *controller) handleEngineEvent(ev chat.Event) {
	c.handleEngineEvents([]chat.Event{ev})
}

func (c *controller) handleEngineEvents(batch []chat.Event) {
	var merged EventEffect
	var fileDone bool
	var refreshedUsers []chat.ID

	for _, ev := range batch {
		if quit := c.applyEngineEvent(ev, &merged, &fileDone, &refreshedUsers); quit {
			return
		}
	}

	if c.store.Profile == nil {
		return
	}

	if merged.RefreshBanners {
		c.renderShellChrome()
		c.renderBanners()
	}
	if merged.RefreshThreads {
		c.renderThreads(false)
	}
	if c.hasActiveThread && merged.affectsConv(c.activeThread) {
		c.renderActiveConversation(false)
		c.markVisibleActiveItemsRead()
	}
	if merged.RefreshContacts && c.currentSubview == "contacts" {
		c.renderContacts()
	}
	if c.currentSubview == "contact_profile" {
		if fileDone || merged.RefreshGroupsChanged || merged.RefreshSettings || merged.affectsDM(c.subviewTargetID) {
			c.renderContactProfile(c.subviewTargetID)
		}
	}
	if c.currentSubview == "group_info" {
		if fileDone || merged.RefreshSettings || merged.affectsGroup(c.subviewTargetID) {
			c.renderGroupInfo(c.subviewTargetID)
		}
	}
	if merged.RefreshDevices {
		if c.currentSubview == "devices" {
			c.renderDevices()
		}
		c.updateOpenEditDeviceModal()
	}
	if merged.RefreshSettings && c.currentSubview == "settings" {
		c.renderSettings()
	}
	if fileDone {
		c.updateOpenMemberQuickCard(chat.NilID, true)
	} else {
		for _, uid := range refreshedUsers {
			c.updateOpenMemberQuickCard(uid, false)
		}
	}
}

func (c *controller) applyEngineEvent(ev chat.Event, merged *EventEffect, fileDone *bool, refreshedUsers *[]chat.ID) bool {
	switch e := ev.(type) {
	case chat.Quit:
		C.bounce_gtk_quit()
		return true

	case chat.ActionResult:
		actionMutex.Lock()
		cb := actionCallbacks[e.ActionID]
		delete(actionCallbacks, e.ActionID)
		if !e.OK {
			delete(recoveryCallbacks, e.ActionID)
		}
		actionMutex.Unlock()
		if cb != nil {
			cb(e)
		}
		return false

	case chat.AddUserString:
		actionMutex.Lock()
		cb := addUserCallbacks[e.ActionID]
		delete(addUserCallbacks, e.ActionID)
		actionMutex.Unlock()
		if cb != nil {
			cb(e.Value)
		}
		return false

	case chat.SyncString:
		actionMutex.Lock()
		cb := syncStrCallbacks[e.ActionID]
		delete(syncStrCallbacks, e.ActionID)
		actionMutex.Unlock()
		if cb != nil {
			cb(e.Value)
		}
		return false

	case chat.RecoveryCodeCreated:
		actionMutex.Lock()
		cb := recoveryCallbacks[e.ActionID]
		delete(recoveryCallbacks, e.ActionID)
		actionMutex.Unlock()
		if cb != nil {
			cb(e.Code)
		}
		return false

	case chat.PostNotification:
		c.handlePostNotification(e)
		return false

	case chat.ClearNotification:
		cid := C.CString(e.ID)
		C.bounce_gtk_clear_notification(cid)
		C.free(unsafe.Pointer(cid))
		return false

	case chat.AddUserRequestRejected:
		c.addUserBusy = false
		c.addUserIsError = true
		c.addUserStatus = i18n.AddContactRejected()
		c.updateAddContactScanUI()
		return false

	case chat.NewSyncDeviceAdded:
		c.showToast(i18n.DevicesAdded(), false)
		if c.currentSubview == "link_device" {
			c.subviewBack()
		}
		return false

	case chat.EncryptedDeviceAdded:
		c.encBusy = false
		c.encIsError = false
		c.encStatus = i18n.DevicesAdded()
		c.updateLinkEncUI()
		c.showToast(i18n.DevicesAdded(), false)
		return false

	case chat.EncryptedDeviceRejected:
		c.encBusy = false
		c.encIsError = true
		c.encStatus = i18n.DevicesEncryptedFailed()
		c.updateLinkEncUI()
		return false

	case chat.SyncDeviceRequestAccepted:
		c.onboardingAccepted = true
		for i := range e.Devices {
			d := e.Devices[i]
			c.store.Devices[d.ID] = &d
		}
		u := e.User
		c.store.Profile = &u
		if e.References {
			c.store.InitialSyncing = true
			c.store.InitialSyncProgress = 0
			c.store.InitialSyncCompleted = 0
			c.store.InitialSyncTotal = 0
			c.store.InitialSyncPreparing = false
		}
		if c.onboardingView == "link_progress" {
			c.renderOnboardingLinkProgress(i18n.OnboardingSyncImporting(), "", 0, false, false, false)
		}
		if !e.References {
			c.finishOnboardingSync()
		}
		return false

	case chat.SyncDeviceRequestRejected:
		if c.onboardingView == "link_progress" {
			c.renderOnboardingLinkProgress(i18n.OnboardingSyncRejected(), "", 0, false, false, true)
		}
		return false

	case chat.SyncDeviceProfileRefused:
		if c.onboardingView == "link_progress" {
			msg := i18n.OnboardingSyncRefused()
			if e.Reason != "" {
				msg = msg + "\n" + e.Reason
			}
			c.renderOnboardingLinkProgress(msg, "", 0, false, false, true)
		}
		return false
	}

	eff := c.store.ApplyEvent(ev)

	// Transition from Loading -> Onboarding or Main Shell on InitialState
	if _, isInit := ev.(chat.InitialState); isInit {
		if c.store.Profile == nil {
			c.onboardingView = "welcome"
			c.renderOnboardingWelcome()
		} else {
			c.enterMainShell()
		}
		return false
	}

	// Onboarding sync progress events
	switch e := ev.(type) {
	case chat.ProfileSet:
		if c.onboardingView != "" {
			c.onboardingView = ""
			c.enterMainShell()
		}
	case chat.NetworkOnline:
		if c.onboardingView == "link_progress" && c.onboardingSyncCode != "" && !c.onboardingAccepted {
			c.submitOnboardingSyncRequest()
		}
		if c.hasActiveThread && c.engine != nil {
			if c.activeThread.Kind == ThreadGroup {
				c.engine.GroupConnectionDesired(c.activeThread.ID)
			} else {
				c.engine.UserConnectionDesired(c.activeThread.ID)
			}
		}
	case chat.InitialSyncStarting:
		if c.onboardingView == "link_progress" {
			c.renderOnboardingLinkProgress(i18n.OnboardingSyncImporting(), "", 0, false, false, false)
		}
	case chat.InitialSyncProgress:
		if c.onboardingView == "link_progress" {
			frac := syncProgressFraction(e.Completed, e.Total)
			c.renderOnboardingLinkProgress(
				i18n.OnboardingSyncImporting(),
				formatSyncProgressText(frac, e.Completed, e.Total),
				frac, true, false, false,
			)
		}
	case chat.InitialSyncPreparing:
		if c.onboardingView == "link_progress" {
			c.renderOnboardingLinkProgress(i18n.OnboardingSyncPreparing(), "", 1, false, false, false)
		}
	case chat.InitialSyncComplete:
		if c.onboardingView == "link_progress" {
			c.finishOnboardingSync()
		}
	}

	// Reopen hidden DMs on activity (app-level scope, never cancelled on nav)
	for _, uid := range eff.ReopenDM {
		if c.engine != nil {
			c.engine.SetOpenDM(uid, true, chat.NilID)
		}
	}

	// Handle UserAdded routing
	if eff.NewUserAdded != nil {
		c.addUserBusy = false
		c.addUserIsError = false
		c.addUserStatus = ""
		if c.currentSubview == "add_contact" {
			c.closeSubview()
			c.openThread(ThreadKey{Kind: ThreadDM, ID: eff.NewUserAdded.ID})
		} else if !c.store.InitialSyncing {
			name := c.store.DisplayName(eff.NewUserAdded.ID)
			c.showToast(i18n.AddContactAdded(name), false)
		}
	}

	// Handle OpenNewGroupChat
	if eff.OpenedNewGroup != nil {
		if c.currentSubview == "new_group" {
			c.closeSubview()
		}
		c.openThread(ThreadKey{Kind: ThreadGroup, ID: eff.OpenedNewGroup.ID})
	}

	// Handle group removal / deletion / rollback uniformly
	if eff.CloseGroup != chat.NilID {
		if c.hasActiveThread && c.activeThread.Kind == ThreadGroup && c.activeThread.ID == eff.CloseGroup {
			c.clearActiveConversation()
		}
		if c.currentSubview == "group_info" && c.subviewTargetID == eff.CloseGroup {
			c.closeSubview()
		}
	}
	if eff.GroupRemovedNotice != nil {
		n := eff.GroupRemovedNotice
		body := i18n.GroupRemovedBody(n.ActorName, n.GroupName)
		if n.WasInvite {
			body = i18n.GroupInviteRemovedBody(n.ActorName, n.GroupName)
		}
		c.showInfoDialog(i18n.GroupRemovedTitle(), body)
	}
	if eff.GroupDeletedNotice != nil {
		n := eff.GroupDeletedNotice
		c.showInfoDialog(i18n.GroupDeletedTitle(), i18n.GroupDeletedBody(n.ActorName, n.GroupName))
	}

	// Handle Unmanageable / Manageable encrypted device modal
	if eff.UnmanageableDevice != chat.NilID {
		dname := eff.UnmanageableDevice.String()
		if d, ok := c.store.Devices[eff.UnmanageableDevice]; ok && d.Name != "" {
			dname = d.Name
		}
		cid := C.CString(eff.UnmanageableDevice.String())
		cnm := C.CString(dname)
		C.bounce_show_unmanageable_device_modal(cid, cnm)
		C.free(unsafe.Pointer(cid))
		C.free(unsafe.Pointer(cnm))
	}
	if eff.ManageableDevice != chat.NilID {
		cid := C.CString(eff.ManageableDevice.String())
		C.bounce_dismiss_unmanageable_device_modal(cid)
		C.free(unsafe.Pointer(cid))
	}

	if fc, isFileDone := ev.(chat.FileCompleted); isFileDone {
		invalidateFailedVideoThumb(fc.ID)
		c.bumpFileSeq(fc.ID)
		*fileDone = true
	}
	switch ev.(type) {
	case chat.DisplaySentDirectMessage, chat.DisplaySentGroupMessage:
		if c.hasActiveThread && eff.affectsConv(c.activeThread) {
			c.forceScrollBottom = true
		}
	}

	// Merge render-dirty flags so bursts of events render once per tick.
	merged.RefreshBanners = merged.RefreshBanners || eff.RefreshBanners
	merged.RefreshThreads = merged.RefreshThreads || eff.RefreshThreads
	merged.RefreshAllConvs = merged.RefreshAllConvs || eff.RefreshAllConvs
	for _, key := range eff.RefreshConversations {
		merged.addConv(key)
	}
	merged.RefreshContacts = merged.RefreshContacts || eff.RefreshContacts
	merged.RefreshGroupsChanged = merged.RefreshGroupsChanged || eff.RefreshGroupsChanged
	merged.RefreshDevices = merged.RefreshDevices || eff.RefreshDevices
	merged.RefreshSettings = merged.RefreshSettings || eff.RefreshSettings
	if eff.RefreshUserID != chat.NilID {
		*refreshedUsers = append(*refreshedUsers, eff.RefreshUserID)
	}

	return false
}

func (c *controller) enterMainShell() {
	c.onboardingView = ""
	C.bounce_gtk_set_root_view(C.BOUNCE_ROOT_MAIN)
	c.renderShellChrome()
	c.renderBanners()
	c.renderThreads(false)
	if !c.hasActiveThread {
		c.clearActiveConversation()
	}
}

func (c *controller) finishOnboardingSync() {
	if c.onboardingSyncDone {
		return
	}
	c.onboardingSyncDone = true
	if c.onboardingDeviceName != "" && c.engine != nil {
		for _, d := range c.store.Devices {
			if d.Local {
				c.engine.RenameDevice(d.ID, c.onboardingDeviceName, chat.NilID)
				break
			}
		}
	}
	c.enterMainShell()
}

func (c *controller) submitOnboardingSyncRequest() {
	if c.engine == nil || c.onboardingSyncCode == "" {
		return
	}
	c.renderOnboardingLinkProgress(i18n.OnboardingSyncSending(), "", 0, false, true, false)
	aid := registerAction(func(res chat.ActionResult) {
		if !res.OK {
			if res.ErrorCode == chat.ErrorSyncRequestCancelled {
				return
			}
			c.renderOnboardingLinkProgress(i18n.OnboardingSyncFailed(), "", 0, false, false, true)
			return
		}
		if c.onboardingView == "link_progress" && !c.onboardingAccepted {
			c.renderOnboardingLinkProgress(i18n.OnboardingSyncWaitingResponse(), "", 0, false, true, false)
		}
	})
	c.engine.RequestToSync(c.onboardingSyncCode, aid)
}

func (c *controller) handlePostNotification(n chat.PostNotification) {
	var a cArena
	defer a.free()
	title, body := formatNotification(n, c.store.DisplayName)
	showMR := n.Kind == chat.NotificationDirectMessage || n.Kind == chat.NotificationGroupMessage
	iconPtr, iconLen := a.bytes(n.Icon)
	C.bounce_gtk_post_notification(a.str(n.ID), a.str(title), a.str(body), a.str(n.OpenThread), boolToC(showMR), iconPtr, iconLen)
}

func (c *controller) getFileBytesCached(id chat.ID) []byte {
	if id == chat.NilID || c.engine == nil {
		return nil
	}
	fileBytesMutex.Lock()
	if b, ok := fileBytesCache[id]; ok {
		fileBytesMutex.Unlock()
		return b
	}
	fileBytesMutex.Unlock()

	data, err := c.engine.GetFileData(id)
	if err != nil || len(data) == 0 {
		return nil
	}
	fileBytesMutex.Lock()
	if len(fileBytesCache) > 256 {
		fileBytesCache = make(map[chat.ID][]byte)
	}
	fileBytesCache[id] = data
	fileBytesMutex.Unlock()
	return data
}

func (c *controller) latestAvatarBytes(images []chat.ID) []byte {
	for i := len(images) - 1; i >= 0; i-- {
		if b := c.getFileBytesCached(images[i]); len(b) > 0 {
			return b
		}
	}
	return nil
}

func (c *controller) latestThreadAvatarBytes(threadID chat.ID, images []chat.ID) []byte {
	for i := len(images) - 1; i >= 0; i-- {
		fid := images[i]
		if b := c.getFileBytesCached(fid); len(b) > 0 {
			if c.engine != nil && threadID != chat.NilID {
				key := threadID.String()
				fileBytesMutex.Lock()
				already := notifIconsSent[key] == fid
				if !already {
					notifIconsSent[key] = fid
				}
				fileBytesMutex.Unlock()
				if !already {
					eng := c.engine
					go func() {
						if pngBytes, err := renderCircularAvatarPNG(b, 96); err == nil {
							eng.SetNotificationIcon(key, pngBytes)
						}
					}()
				}
			}
			return b
		}
	}
	return nil
}

func (c *controller) getBlurHashCached(hash string) ([]byte, int, int) {
	if hash == "" {
		return nil, 0, 0
	}
	fileBytesMutex.Lock()
	if v, ok := blurHashCache[hash]; ok {
		fileBytesMutex.Unlock()
		return v.pix, v.w, v.h
	}
	fileBytesMutex.Unlock()

	pix, w, h, err := decodeBlurHashRGBA(hash, 32, 32)
	if err != nil {
		return nil, 0, 0
	}
	fileBytesMutex.Lock()
	if len(blurHashCache) > 256 {
		blurHashCache = make(map[string]cachedRGBA)
	}
	blurHashCache[hash] = cachedRGBA{pix: pix, w: w, h: h}
	fileBytesMutex.Unlock()
	return pix, w, h
}

func (c *controller) getVideoThumbOrStart(id chat.ID, fileSize int64) ([]byte, int, int) {
	if id == chat.NilID || c.engine == nil {
		return nil, 0, 0
	}
	videoThumbMutex.Lock()
	if e, ok := videoThumbCache[id]; ok {
		videoThumbMutex.Unlock()
		return e.jpeg, e.w, e.h
	}
	if len(videoThumbCache) > 128 {
		videoThumbCache = make(map[chat.ID]videoThumbEntry)
	}
	videoThumbCache[id] = videoThumbEntry{pending: true}
	videoThumbMutex.Unlock()

	eng := c.engine
	go func() {
		videoThumbSem <- struct{}{}
		defer func() { <-videoThumbSem }()

		r, err := eng.OpenFile(id)
		if err != nil {
			videoThumbMutex.Lock()
			videoThumbCache[id] = videoThumbEntry{failed: true}
			videoThumbMutex.Unlock()
			return
		}
		sz := fileSize
		if r.Size() > 0 {
			sz = r.Size()
		}
		handle := registerVideoReader(r)
		defer closeVideoReader(handle)

		var outRGBA *C.uint8_t
		var outW, outH C.int
		ok := C.bounce_extract_video_thumb(C.uint64_t(handle), C.int64_t(sz), &outRGBA, &outW, &outH)
		if ok == C.FALSE || outRGBA == nil || outW <= 0 || outH <= 0 {
			if outRGBA != nil {
				C.bounce_g_free(unsafe.Pointer(outRGBA))
			}
			videoThumbMutex.Lock()
			videoThumbCache[id] = videoThumbEntry{failed: true}
			videoThumbMutex.Unlock()
			return
		}
		w, h := int(outW), int(outH)
		rgba := unsafe.Slice((*byte)(unsafe.Pointer(outRGBA)), w*h*4)
		jpg, tw, th, encErr := encodeVideoThumbJPEG(rgba, w, h, 480)
		C.bounce_g_free(unsafe.Pointer(outRGBA))
		if encErr != nil || len(jpg) == 0 {
			videoThumbMutex.Lock()
			videoThumbCache[id] = videoThumbEntry{failed: true}
			videoThumbMutex.Unlock()
			return
		}

		videoThumbMutex.Lock()
		videoThumbCache[id] = videoThumbEntry{jpeg: jpg, w: tw, h: th}
		videoThumbMutex.Unlock()

		runOnUI(func() {
			if app == nil {
				return
			}
			app.bumpFileSeq(id)
			if app.hasActiveThread {
				app.renderActiveConversation(false)
			}
		})
	}()
	return nil, 0, 0
}

func (c *controller) bumpFileSeq(id chat.ID) {
	if id == chat.NilID {
		return
	}
	if c.fileEventSeq == nil {
		c.fileEventSeq = make(map[chat.ID]uint64)
	}
	c.fileEventSeq[id]++
}

func (c *controller) saveFileToPath(fileID chat.ID, dest string) {
	if c.engine == nil {
		return
	}
	if !c.engine.FileDownloaded(fileID) && !c.engine.FileEmbedded(fileID) {
		c.engine.DownloadFileToDisk(fileID, dest)
		c.bumpFileSeq(fileID)
		if c.hasActiveThread {
			c.renderActiveConversation(false)
		}
		return
	}
	go func() {
		r, err := c.engine.OpenFile(fileID)
		if err != nil {
			runOnUI(func() { c.showToast(i18n.ConvSaveFailed(), true) })
			return
		}
		out, err := os.Create(dest)
		if err != nil {
			_ = r.Close()
			runOnUI(func() { c.showToast(i18n.ConvSaveFailed(), true) })
			return
		}
		_, err = io.Copy(out, io.NewSectionReader(r, 0, r.Size()))
		closeErr := out.Close()
		_ = r.Close()
		if err != nil || closeErr != nil {
			runOnUI(func() { c.showToast(i18n.ConvSaveFailed(), true) })
			return
		}
		runOnUI(func() { c.showToast(i18n.ConvSaveSucceeded(), false) })
	}()
}

func (c *controller) saveAllMessageAttachments(msgID chat.ID, dir string) {
	if c.engine == nil || !c.hasActiveThread {
		return
	}
	var item *TimelineItem
	for i := range c.store.Timelines[c.activeThread] {
		if c.store.Timelines[c.activeThread][i].ID == msgID {
			cp := c.store.Timelines[c.activeThread][i]
			item = &cp
			break
		}
	}
	if item == nil {
		return
	}
	go func() {
		savedAny := false
		failed := false
		for _, img := range item.Images {
			data, err := c.engine.GetFileData(img.ID)
			if err != nil {
				failed = true
				continue
			}
			name := sanitizeFilename(img.Name)
			if filepath.Ext(name) == "" {
				name = name + detectImageExtension(data)
			}
			if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
				failed = true
				continue
			}
			savedAny = true
		}
		for _, f := range item.Files {
			if !c.engine.FileDownloaded(f.ID) {
				continue
			}
			r, err := c.engine.OpenFile(f.ID)
			if err != nil {
				failed = true
				continue
			}
			name := sanitizeFilename(f.Name)
			out, err := os.Create(filepath.Join(dir, name))
			if err != nil {
				_ = r.Close()
				failed = true
				continue
			}
			_, err = io.Copy(out, io.NewSectionReader(r, 0, r.Size()))
			cerr := out.Close()
			_ = r.Close()
			if err != nil || cerr != nil {
				failed = true
				continue
			}
			savedAny = true
		}
		runOnUI(func() {
			if failed && !savedAny {
				c.showToast(i18n.ConvSaveFailed(), true)
			} else if savedAny {
				c.showToast(i18n.ConvSaveSucceeded(), false)
			}
		})
	}()
}

func (c *controller) showToast(msg string, high bool) {
	if msg == "" {
		return
	}
	cm := C.CString(msg)
	C.bounce_gtk_show_toast(cm, boolToC(high))
	C.free(unsafe.Pointer(cm))
}

func (c *controller) showInfoDialog(title, body string) {
	ct := C.CString(title)
	cb := C.CString(body)
	co := C.CString(i18n.ActionOk())
	C.bounce_show_info_dialog(ct, cb, co)
	C.free(unsafe.Pointer(ct))
	C.free(unsafe.Pointer(cb))
	C.free(unsafe.Pointer(co))
}

func (c *controller) showConfirm(title, body, confirmLbl, tag, arg1, arg2 string, destructive bool) {
	ct := C.CString(title)
	cb := C.CString(body)
	cc := C.CString(confirmLbl)
	cn := C.CString(i18n.ActionCancel())
	cg := C.CString(tag)
	ca1 := C.CString(arg1)
	ca2 := C.CString(arg2)
	C.bounce_show_go_confirm(ct, cb, cc, cn, boolToC(destructive), cg, ca1, ca2)
	C.free(unsafe.Pointer(ct))
	C.free(unsafe.Pointer(cb))
	C.free(unsafe.Pointer(cc))
	C.free(unsafe.Pointer(cn))
	C.free(unsafe.Pointer(cg))
	C.free(unsafe.Pointer(ca1))
	C.free(unsafe.Pointer(ca2))
}

func (c *controller) markVisibleActiveItemsRead() {
	if c.engine == nil || !c.hasActiveThread || !c.foreground || !c.scrolledDown {
		return
	}
	self := c.store.SelfID()
	list := c.store.Timelines[c.activeThread]
	changed := false
	for i := range list {
		if !list[i].Seen && list[i].Author != self && list[i].FrameType != "" && !list[i].Pending {
			c.engine.MarkAsRead(list[i].ID, list[i].FrameType)
			list[i].Seen = true
			changed = true
		}
	}
	if changed {
		c.renderThreads(false)
	}
}

func (c *controller) setLanguage(tag string) {
	if tag == "" || tag == c.prefs.Language {
		return
	}
	if err := i18n.SetLocale(tag); err != nil {
		return
	}
	c.prefs.Language = tag
	c.savePrefs()
	C.bounce_gtk_set_rtl(boolToC(isRTLLocale(tag)))
	appTray.refreshLabels()

	if c.onboardingView == "welcome" {
		c.renderOnboardingWelcome()
		return
	}
	if c.store.Profile != nil {
		c.renderShellChrome()
		c.renderBanners()
		c.renderThreads(false)
		if c.hasActiveThread {
			c.renderActiveConversation(false)
		} else {
			c.clearActiveConversation()
		}
		if c.currentSubview != "" {
			c.renderSubview(c.currentSubview, c.subviewTargetID)
		}
	}
}

func (c *controller) defaultDeviceName() string {
	h, err := os.Hostname()
	if err != nil || strings.TrimSpace(h) == "" {
		return "Desktop"
	}
	return h
}

func boolToC(b bool) C.gboolean {
	if b {
		return C.TRUE
	}
	return C.FALSE
}

func loadLogoBytes(dark bool) []byte {
	name := "logo.png"
	if dark {
		name = "logo_dark.png"
	}
	data, err := assets.FS.ReadFile(name)
	if err != nil {
		return nil
	}
	return data
}

func loadStatusIconBytes(name string, dark bool) []byte {
	switch name {
	case "pending", "synced", "delivered", "read", "error", "disappears":
	default:
		return nil
	}
	variant := "black"
	if dark {
		variant = "white"
	}
	data, err := assets.FS.ReadFile("icons/chat_bubble/" + variant + "/png/" + name + ".png")
	if err != nil {
		return nil
	}
	return data
}

func loadJumpToBottomBytes() []byte {
	data, err := assets.FS.ReadFile("icons/thread/jump_to_bottom.png")
	if err != nil {
		return nil
	}
	return data
}

func loadAppIconBytes() []byte {
	data, err := assets.FS.ReadFile("icon.png")
	if err != nil {
		return nil
	}
	return data
}

func runGTKSmokeTest(readerHandle uint64, fileSize int64) int {
	return int(C.bounce_gtk_smoke_test(C.uint64_t(readerHandle), C.int64_t(fileSize)))
}

func smokeInitShell() int {
	return int(C.bounce_gtk_smoke_init_shell())
}

func smokeTeardownShell() {
	C.bounce_gtk_smoke_teardown_shell()
}

func smokeAvatarAndBanners(imgBytes []byte, er, eg, eb uint8) int {
	var a cArena
	defer a.free()
	ptr, n := a.bytes(imgBytes)
	return int(C.bounce_gtk_smoke_avatar_and_banners(ptr, n, C.uint8_t(er), C.uint8_t(eg), C.uint8_t(eb)))
}

func smokeTimelineModelCount() int {
	return int(C.bounce_conv_timeline_get_n_items())
}

func smokeBindTimelineRow(pos int) {
	slot := C.gtk_box_new(C.GTK_ORIENTATION_VERTICAL, 0)
	C.g_object_ref_sink(C.gpointer(slot))
	if app != nil {
		app.bindTimelineRow(pos, slot)
	}
	C.g_object_unref(C.gpointer(slot))
}

func smokeConvHasScaffold() bool {
	return C.bounce_smoke_conv_has_scaffold() != C.FALSE
}

func smokeSubviewSetEditable(key, text string) {
	var a cArena
	defer a.free()
	C.bounce_smoke_subview_set_editable(a.str(key), a.str(text))
}

func smokeSubviewGetEditable(key string) string {
	var a cArena
	defer a.free()
	raw := C.bounce_smoke_subview_get_editable(a.str(key))
	if raw == nil {
		return ""
	}
	defer C.g_free(C.gpointer(raw))
	return C.GoString(raw)
}

func smokeMemberCardName() string {
	raw := C.bounce_smoke_member_card_name()
	if raw == nil {
		return ""
	}
	defer C.g_free(C.gpointer(raw))
	return C.GoString(raw)
}

func smokeShowMemberCard(uid chat.ID, name string) {
	var a cArena
	defer a.free()
	r, g, b := avatarColorRGB(uid)
	C.bounce_show_member_quick_card(
		a.str(uid.String()), a.str(name), a.str(avatarInitial(name)),
		C.uint8_t(r), C.uint8_t(g), C.uint8_t(b),
		nil, 0, C.FALSE,
	)
}

func smokeExtractVideoThumb(r chat.FileReader) ([]byte, int, int, bool) {
	handle := registerVideoReader(r)
	defer closeVideoReader(handle)
	var outRGBA *C.uint8_t
	var outW, outH C.int
	ok := C.bounce_extract_video_thumb(C.uint64_t(handle), C.int64_t(r.Size()), &outRGBA, &outW, &outH)
	if ok == C.FALSE || outRGBA == nil || outW <= 0 || outH <= 0 {
		if outRGBA != nil {
			C.bounce_g_free(unsafe.Pointer(outRGBA))
		}
		return nil, 0, 0, false
	}
	w, h := int(outW), int(outH)
	rgba := unsafe.Slice((*byte)(unsafe.Pointer(outRGBA)), w*h*4)
	jpg, tw, th, err := encodeVideoThumbJPEG(rgba, w, h, 480)
	C.bounce_g_free(unsafe.Pointer(outRGBA))
	if err != nil {
		return nil, 0, 0, false
	}
	return jpg, tw, th, true
}

func smokeOpenAndCloseVideoPlayer(r chat.FileReader) {
	var a cArena
	defer a.free()
	handle := registerVideoReader(r)
	C.bounce_show_video_player(a.str(chat.NewID().String()), a.str("clip.mkv"), C.uint64_t(handle), C.int64_t(r.Size()))
	C.bounce_modal_handle_escape()
}
