package fyneui

import (
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/tor"
	"github.com/bounce-chat/bounce/platform"
	"github.com/bounce-chat/bounce/ui/i18n"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/driver/mobile"
	"fyne.io/fyne/v2/widget"
	log "github.com/sirupsen/logrus"
)

const networkStateOnline = 1
const networkStateOffline = 2

// networkStatus is the UI's copy of the engine's online state.  Engine callbacks write it and the flows that must
// wait for the network before sending a request read it from their own goroutines, so it is atomic, and it wakes
// those waiters whenever it changes rather than having them poll.
type networkStatus struct {
	state   atomic.Int32
	mutex   sync.Mutex
	changed chan struct{} // closed and replaced on every change
}

func newNetworkStatus() *networkStatus {
	return &networkStatus{changed: make(chan struct{})}
}

func (ns *networkStatus) set(state int32) {
	ns.state.Store(state)
	ns.mutex.Lock()
	close(ns.changed)
	ns.changed = make(chan struct{})
	ns.mutex.Unlock()
}

func (ns *networkStatus) online() bool {
	return ns.state.Load() == networkStateOnline
}

// awaitOnline blocks until the network is online, or until the given channel closes because the user has left the
// view that was waiting, and reports which happened
func (ns *networkStatus) awaitOnline(left <-chan struct{}) bool {
	for !ns.online() {
		ns.mutex.Lock()
		changed := ns.changed
		ns.mutex.Unlock()
		select {
		case <-changed:
		case <-left:
			return false
		}
	}
	return true
}

const setupStepInit = 0
const setupStepProfile = 1

const defaultHeight = float32(700)
const defaultWidth = float32(900)
const defaultChatHistoryHeight = float32(585.84375)
const defaultChatHistoryWidth = float32(566)

const darkMode = "darkMode"
const themeModePref = "themeMode"
const languagePref = "language"
const sysTray = "sysTray"
const neverAskForBatteryOptimizations = "neverAskForBatteryOptimizations"

type ui struct {
	bounce   chat.Engine
	platform chat.Platform
	state    *state

	app    fyne.App
	window fyne.Window

	// What runs when the app comes to the foreground, kept for a start that had to ask for a password: its window
	// was in the foreground before there was an engine to tell
	enteredForeground func()

	views      *views
	containers *containers
	widgets    *widgets

	users          *userStore
	devices        *deviceStore
	messages       *messageStore
	threads        *threadStore
	pendingSends   *pendingSends
	pendingActions *pendingActions
}

type widgets struct {
	networkOfflineWarning *widget.Label
	recoveryBannerText    *widget.Label
	newInstall            *newInstall
	newGroup              *newGroup
	newSyncDevice         *newSyncDevice
	addSyncDevice         *addSyncDevice
	addUser               *addUser
	settings              *settings
	newDM                 *newDM
	imageViewer           *imageViewer
}

type containers struct {
	defaultContainer         *fyne.Container
	addUserContent           *fyne.Container
	scanUser                 *fyne.Container
	displayAddUserString     *fyne.Container
	addSyncDeviceContent     *fyne.Container
	syncDeviceOptions        *fyne.Container
	inputEncryptedSyncString *fyne.Container
	threads                  *widget.List
	chat                     *fyne.Container
	currentDevices           *container.Scroll
	mainMenu                 *fyne.MainMenu
	recoveryBanner           *fyne.Container
}

type views struct {
	main              *fyne.Container
	newInstall        *fyne.Container
	newSyncDevice     *fyne.Container
	addSyncDevice     *fyne.Container
	nameNewDevice     *fyne.Container
	addUser           *fyne.Container
	newProfileCreator *fyne.Container
	databaseLoading   *fyne.Container
	devices           *fyne.Container
	settings          *fyne.Container
	newGroup          *fyne.Container
	newDM             *fyne.Container
	mobileMenu        *fyne.Container
}

type state struct {
	profile               *user
	settings              chat.Settings
	security              chat.SecurityStatus
	currentView           int
	viewLeft              chan struct{} // closed when the view on screen changes, then replaced
	viewStack             []view
	activeThread          chat.ID
	initialStateSet       bool
	initialSyncIncomplete bool
	focused               bool
	networkState          *networkStatus
	setupStep             int
	threadSearch          string
}

func Main() {
	ui := &ui{
		containers:   &containers{},
		views:        &views{},
		widgets:      &widgets{},
		users:          newUserStore(),
		devices:        newDeviceStore(),
		messages:       newMessageStore(),
		threads:        newThreadStore(),
		pendingSends:   newPendingSends(),
		pendingActions: newPendingActions(),
		state: &state{
			focused:      true,
			networkState: newNetworkStatus(),
			viewLeft:     make(chan struct{}),
			viewStack:    []view{},
		},
	}

	// Most installs open with nothing asked.  One that needs its password, its recovery code or a decision from the
	// user gets the window with the screen for that in it, and the main user interface is built once it is open.
	ui.platform = platform.Get()
	engine, err := chat.Open(&tor.Network{}, ui.platform, "")
	ui.build()
	if err == nil {
		ui.engineOpened(engine)
	} else {
		ui.showOpenError(err, "")
	}
	ui.window.Show()

	ui.app.Run()
	if ui.bounce != nil {
		ui.bounce.Shutdown()
	}
}

// engineOpened builds the main user interface around the engine that has opened the install, and starts consuming
// its event stream (whose first event is InitialState).
func (ui *ui) engineOpened(engine chat.Engine) {
	ui.bounce = engine
	ui.buildWidgets()
	ui.showMainContainer()
	go ui.consumeEvents(engine.Events())
}

// build makes the app and its window, which is everything that does not need the install to be open
func (ui *ui) build() {
	// Define the app
	ui.app = app.NewWithID("chat.bounce")
	ui.app.SetIcon(newEmbeddedResource("icon.png"))

	// Load saved language before creating any windows or widgets (default English).
	ui.applyLocale(ui.currentLocaleTag())

	// Keep track of the focused state and use focus to report if the device is active
	var activeTicker *time.Ticker
	var activeTickerCleanup chan bool
	firstTime := true
	ui.enteredForeground = func() {
		ui.state.focused = true
		// A locked install has no engine yet
		if ui.bounce == nil {
			return
		}
		ui.bounce.SetForeground(true)

		activeTicker = time.NewTicker(5 * time.Second)
		activeTickerCleanup = make(chan bool)
		go func() {
			for {
				select {
				case <-activeTickerCleanup:
					return
				case <-activeTicker.C:
					ui.bounce.CurrentDeviceActive()
				}
			}
		}()

		if !firstTime {
			if fyne.CurrentDevice().IsMobile() {
				go func() {
					mode := ui.currentThemeMode()
					fyne.Do(func() { ui.applyThemeMode(mode) })
					if ui.bounce.NetworkOnline() {
						ui.NetworkOnline()
					} else {
						ui.NetworkOffline()
					}
				}()
			}
		}
		firstTime = false
	}
	ui.app.Lifecycle().SetOnEnteredForeground(ui.enteredForeground)
	ui.app.Lifecycle().SetOnExitedForeground(func() {
		ui.state.focused = false
		if ui.bounce == nil {
			return
		}
		ui.bounce.SetForeground(false)

		if activeTicker != nil {
			activeTicker.Stop()
			activeTickerCleanup <- true
		}
	})

	// Set theme mode
	ui.applyThemeMode(ui.currentThemeMode())

	// For some reason, these calls don't work until after the UI is entirely up on Android
	if fyne.CurrentDevice().IsMobile() {
		go func() {
			time.Sleep(1 * time.Second)
			mode := ui.currentThemeMode()
			fyne.Do(func() { ui.applyThemeMode(mode) })
		}()
	}

	// Define the main window
	ui.window = ui.app.NewWindow(i18n.AppName())
	ui.window.SetMaster()
	ui.window.SetCloseIntercept(func() {
		// There's some bug in Fyne where the app will hang when the close button
		// is hit unless this is explicitly set https://github.com/fyne-io/fyne/issues/2314
		ui.Quit()
	})
	ui.window.Resize(fyne.Size{Height: defaultHeight, Width: defaultWidth})
	ui.window.Canvas().SetOnTypedKey(func(ev *fyne.KeyEvent) {
		if fyne.CurrentDevice().IsMobile() && ev.Name == mobile.KeyBack {
			ui.mobileBack()
		}
	})

	if ui.app.Preferences().Bool(sysTray) {
		if desk, ok := ui.app.(desktop.App); ok {
			m := fyne.NewMenu(i18n.AppName(),
				fyne.NewMenuItem(i18n.TrayShow(), func() {
					ui.window.Show()
				}),
			)
			desk.SetSystemTrayMenu(m)
			ui.window.SetCloseIntercept(func() {
				ui.window.Hide()
			})
		}
	}

}

func (ui *ui) buildWidgets() {
	ui.widgets.networkOfflineWarning = widget.NewLabelWithStyle(i18n.ThreadsConnecting(), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})

	ui.buildMenu()
	ui.buildNewSyncDeviceWidgets()
	ui.buildNewInstall()
	ui.buildNewSyncDevice()
	ui.buildNameNewDevice()
	ui.buildAddUser()
	ui.buildNewProfileCreator()
	ui.buildDatabaseLoading()
	ui.buildDevices()
	ui.buildDisplaySyncString()
	ui.buildSettings()
	ui.buildNewGroup()
	ui.buildNewDM()
	ui.buildMainContainer()
	ui.buildMobileMenu()
	ui.buildImageViewer()
}

func (ui *ui) askToIgnoreBatteryOptimizations() {
	if ui.app.Preferences().Bool(neverAskForBatteryOptimizations) {
		return
	}

	if runtime.GOOS == "android" {
		if !batteryOptimizationsIgnored() {
			var batteryDialog dialog.Dialog

			batteryText := widget.NewRichTextWithText(i18n.BatteryOptBody())
			batteryText.Wrapping = fyne.TextWrapWord
			batteryAllow := widget.NewButton(i18n.ActionAllow(), func() {
				batteryDialog.Hide()
				requestIgnoreBatteryOptimizations()
			})
			batteryAllow.Importance = widget.HighImportance
			batteryLater := widget.NewButton(i18n.ActionLater(), func() {
				batteryDialog.Hide()
			})
			batteryLater.Importance = widget.LowImportance
			batteryNever := widget.NewButton(i18n.ActionNever(), func() {
				batteryDialog.Hide()
				ui.app.Preferences().SetBool(neverAskForBatteryOptimizations, true)
			})
			batteryNever.Importance = widget.LowImportance

			batteryContent := container.NewVBox(
				batteryText,
				batteryAllow,
				batteryLater,
				batteryNever,
			)

			batteryDialog = dialog.NewCustomWithoutButtons(
				i18n.BatteryOptTitle(),
				batteryContent,
				ui.window,
			)
			ui.showDialog(batteryDialog, nil)
		}
	}
}

// Quit is called by the engine from whichever goroutine a fatal error or an interrupt arrived on, and closing the
// windows is work for the UI thread.  It is queued rather than waited for: a fatal error can be raised on the UI
// thread itself, where waiting would never return.
func (ui *ui) Quit() {
	fyne.Do(ui.app.Quit)
}

func (ui *ui) loadInitialState(state chat.InitialState) {
	fyne.DoAndWait(func() {
		if ui.state.initialStateSet {
			log.Fatal("the initial state of the UI can only be loaded once")
		}
		// Refresh the state of the main view after the state is loaded
		ui.state.initialStateSet = true
		defer ui.showMainContainer()

		if state.Profile == nil {
			// This is a brand new installation.  Tell the user interface it must have the
			// user create a profile or sync this device to an existing device group before
			// the app can be used.
			// TODO: log fatal if anything else is set
			return
		}

		ui.state.profile = makeUser(*state.Profile)
		ui.users.add(ui.state.profile)
		ui.state.settings = state.Settings
		ui.askToIgnoreBatteryOptimizations()
		if state.Profile.State.Open {
			ui.NewDirectMessage(*state.Profile)
		}

		for i, _ := range state.SyncDevices {
			dev := state.SyncDevices[i]
			ui.devices.add(&dev)
		}
		ui.updateDeviceStatus()

		type threadStateKey struct {
			id      chat.ID
			isGroup bool
		}
		threadStates := make(map[threadStateKey]chat.ThreadHistoryState, len(state.ThreadStates))
		for _, ts := range state.ThreadStates {
			threadStates[threadStateKey{id: ts.Thread, isGroup: ts.IsGroup}] = ts
		}

		threadItems := make(map[chat.ID]threadItems)

		for _, u := range state.Users {
			uiUser := makeUser(u)
			ui.users.add(uiUser)

			if u.State.Open {
				ui.NewDirectMessage(u)
			}
		}

		for _, g := range state.Groups {
			member := false // TODO: just use SetGroupState for this?
			for _, bu := range g.Users {
				if ui.state.profile.id == bu.ID {
					member = true
					break
				}
			}
			invited := false
			for _, inviteUser := range g.Invites {
				if ui.state.profile.id == inviteUser.ID {
					invited = true
					break
				}
			}
			if invited && !member {
				ui.buildNewGroupChatInvite(g)
			} else if !invited && member {
				ui.buildNewGroupChat(g)
				t, ok := ui.threads.getGroup(g.ID)
				if !ok {
					log.Fatal("group thread doesn't exist immediately after creation")
				}
				t.buttonData.setLastMessageTime(time.Unix(g.LastActivity, 0))
				t.setLastMessageTime(g.LastActivity)

				gcTi, err := ui.newGroupCreated(g.ID, g.ID, g.CreatedBy, g.CreatedAt)
				if err != nil {
					log.WithFields(log.Fields{
						"error":      err.Error(),
						"group":      g.ID,
						"created_by": g.CreatedBy,
					}).Warn("error creating thread item for group creation while loading initial state")
				} else if threadStates[threadStateKey{id: g.ID, isGroup: true}].HasMore {
					t.pendingGroupCreated = gcTi
				} else {
					threadItems[g.ID] = append(threadItems[g.ID], gcTi)
				}
			} else {
				log.WithFields(log.Fields{
					"group_id": g.ID,
				}).Error("group is neither invited nor member")
			}
		}

		for _, dm := range state.DirectMessages {
			_, ok := ui.threads.getDM(dm.Thread)
			if !ok {
				continue
			}
			dmti, err := ui.newDirectMessage(dm)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[dm.Thread] = append(threadItems[dm.Thread], dmti)
		}

		for _, udmr := range state.UpdateDMRetentions {
			if _, ok := ui.threads.getDM(udmr.Thread); !ok {
				continue
			}
			udmrItem, err := ui.newUpdateDMRetention(udmr)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[udmr.Thread] = append(threadItems[udmr.Thread], udmrItem)
		}

		for _, udmch := range state.UpdateDMClearHistories {
			if _, ok := ui.threads.getDM(udmch.Thread); !ok {
				continue
			}
			udmchItem, err := ui.newUpdateDMClearHistory(udmch)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[udmch.Thread] = append(threadItems[udmch.Thread], udmchItem)
		}

		for _, gm := range state.GroupMessages {
			mti, err := ui.newGroupMessage(gm)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[gm.Thread] = append(threadItems[gm.Thread], mti)
		}

		for _, ugr := range state.UpdateGroupRetentions {
			ugrItem, err := ui.newUpdateGroupRetention(ugr)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugr.Thread] = append(threadItems[ugr.Thread], ugrItem)
		}

		for _, ugn := range state.UpdateGroupNames {
			ugnItem, err := ui.newUpdateGroupName(ugn)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugn.Thread] = append(threadItems[ugn.Thread], ugnItem)
		}

		for _, ugiu := range state.UpdateGroupInvitedUsers {
			ugiuItem, err := ui.newUpdateGroupInviteUser(ugiu)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugiu.Thread] = append(threadItems[ugiu.Thread], ugiuItem)
		}

		for _, ugru := range state.UpdateGroupRemoveUsers {
			ugruItem, err := ui.newUpdateGroupRemoveUser(ugru)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugru.Thread] = append(threadItems[ugru.Thread], ugruItem)
		}

		for _, ugch := range state.UpdateGroupClearHistories {
			ugchItem, err := ui.newUpdateGroupClearHistory(ugch)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugch.Thread] = append(threadItems[ugch.Thread], ugchItem)
		}

		for _, ugap := range state.UpdateGroupAdminPromotions {
			ugapItem, err := ui.newUpdateGroupAdminPromoted(ugap)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugap.Thread] = append(threadItems[ugap.Thread], ugapItem)
		}

		for _, ugad := range state.UpdateGroupAdminDemotions {
			ugadItem, err := ui.newUpdateGroupAdminDemoted(ugad)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugad.Thread] = append(threadItems[ugad.Thread], ugadItem)
		}

		for _, ugumr := range state.UpdateGroupUserManagementsRestricted {
			ugumrItem, err := ui.newUpdateGroupUserManagementRestricted(ugumr)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugumr.Thread] = append(threadItems[ugumr.Thread], ugumrItem)
		}

		for _, ugumu := range state.UpdateGroupUserManagementsUnrestricted {
			ugumuItem, err := ui.newUpdateGroupUserManagementUnrestricted(ugumu)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugumu.Thread] = append(threadItems[ugumu.Thread], ugumuItem)
		}

		for _, uger := range state.UpdateGroupEditsRestricted {
			ugerItem, err := ui.newUpdateGroupEditsRestricted(uger)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[uger.Thread] = append(threadItems[uger.Thread], ugerItem)
		}

		for _, ugeu := range state.UpdateGroupEditsUnrestricted {
			ugeuItem, err := ui.newUpdateGroupEditsUnrestricted(ugeu)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugeu.Thread] = append(threadItems[ugeu.Thread], ugeuItem)
		}

		for _, ugpr := range state.UpdateGroupPostingsRestricted {
			ugprItem, err := ui.newUpdateGroupPostingRestricted(ugpr)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugpr.Thread] = append(threadItems[ugpr.Thread], ugprItem)
		}

		for _, ugpu := range state.UpdateGroupPostingsUnrestricted {
			ugpuItem, err := ui.newUpdateGroupPostingUnrestricted(ugpu)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugpu.Thread] = append(threadItems[ugpu.Thread], ugpuItem)
		}

		for _, ubg := range state.UpdateGroupUserBlockedGroups {
			ubgItem, err := ui.newUpdateGroupUserBlocked(ubg)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ubg.Thread] = append(threadItems[ubg.Thread], ubgItem)
		}

		for _, ugci := range state.UpdateGroupUserChangedGroupImages {
			ugciItem, err := ui.newUpdateGroupUserChangedGroupImage(ugci)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugci.Thread] = append(threadItems[ugci.Thread], ugciItem)
		}

		for _, ugir := range state.UpdateGroupRevokedInvites {
			ugirItem, err := ui.newUpdateGroupInviteRevoked(ugir)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugir.Thread] = append(threadItems[ugir.Thread], ugirItem)
		}

		for _, ugia := range state.UpdateGroupAcceptedInvites {
			ugiaItem, err := ui.newUpdateGroupInviteAccepted(ugia)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugia.Thread] = append(threadItems[ugia.Thread], ugiaItem)
		}

		for _, ugir := range state.UpdateGroupRejectedInvites {
			ugirItem, err := ui.newUpdateGroupInviteRejected(ugir)
			if err != nil {
				log.Error(err.Error())
			}
			threadItems[ugir.Thread] = append(threadItems[ugir.Thread], ugirItem)
		}

		threadMinTS := make(map[threadStateKey]int64)
		ui.threads.rangeFunc(func(t thread) {
			if _, ok := t.(*invite); ok {
				return
			}
			_, isGroup := t.(*group)
			key := threadStateKey{id: t.getID(), isGroup: isGroup}
			if !threadStates[key].HasMore {
				return
			}
			first := true
			var minTS int64
			for _, item := range threadItems[t.getID()] {
				if item == nil || item.widgetData == nil || item.widgetData.getType() == chat.TypeGroupCreation {
					continue
				}
				if first || item.timestamp < minTS {
					minTS = item.timestamp
					first = false
				}
			}
			if !first {
				threadMinTS[key] = minTS
			}
		})
		includeUserUpdate := func(threadID chat.ID, isGroup bool, ts int64) bool {
			key := threadStateKey{id: threadID, isGroup: isGroup}
			if !threadStates[key].HasMore {
				return true
			}
			minTS, ok := threadMinTS[key]
			return !ok || ts >= minTS
		}

		for _, uuun := range state.UpdateUserUpdateNames {
			if uuun.User == ui.state.profile.id {
				ui.threads.rangeFunc(func(th thread) {
					switch t := th.(type) {
					case *group:
						if uuun.Timestamp < t.createdAt || !includeUserUpdate(t.id, true, uuun.Timestamp) {
							return
						}
						uuunItem, err := ui.userChangedName(uuun.ID, uuun.User, uuun.OldName, uuun.Name, uuun.Timestamp)
						if err != nil {
							log.Error(err.Error())
						} else {
							threadItems[t.id] = append(threadItems[t.id], uuunItem)
						}
					case *directMessage:
						if uuun.Timestamp < t.user.introductionTime || !includeUserUpdate(t.user.id, false, uuun.Timestamp) {
							return
						}
						uuunItem, err := ui.userChangedName(uuun.ID, uuun.User, uuun.OldName, uuun.Name, uuun.Timestamp)
						if err != nil {
							log.Error(err.Error())
						} else {
							threadItems[t.user.id] = append(threadItems[t.user.id], uuunItem)
						}
					}
				})
			} else {
				if dm, ok := ui.threads.getDM(uuun.User); ok && uuun.Timestamp >= dm.user.introductionTime && includeUserUpdate(uuun.User, false, uuun.Timestamp) {
					uuunItem, err := ui.userChangedName(uuun.ID, uuun.User, uuun.OldName, uuun.Name, uuun.Timestamp)
					if err != nil {
						log.Error(err.Error())
					} else {
						threadItems[uuun.User] = append(threadItems[uuun.User], uuunItem)
					}
				}

				ui.threads.rangeFunc(func(t thread) {
					if g, ok := t.(*group); ok {
						if uuun.Timestamp < g.createdAt || !includeUserUpdate(g.id, true, uuun.Timestamp) {
							return
						}
						if g.users.contains(uuun.User) {
							uuunGroupItem, err := ui.userChangedName(uuun.ID, uuun.User, uuun.OldName, uuun.Name, uuun.Timestamp)
							if err != nil {
								log.Error(err.Error())
							} else {
								threadItems[g.id] = append(threadItems[g.id], uuunGroupItem)
							}
						}
					}
				})
			}
		}
		for _, uuui := range state.UpdateUserUpdateImages {
			if uuui.User == ui.state.profile.id {
				ui.threads.rangeFunc(func(th thread) {
					switch t := th.(type) {
					case *group:
						if uuui.Timestamp < t.createdAt || !includeUserUpdate(t.id, true, uuui.Timestamp) {
							return
						}
						uuuiItem, err := ui.userChangedImage(uuui.ID, uuui.User, uuui.Timestamp)
						if err != nil {
							log.Error(err.Error())
						} else {
							threadItems[t.id] = append(threadItems[t.id], uuuiItem)
						}
					case *directMessage:
						if uuui.Timestamp < t.user.introductionTime || !includeUserUpdate(t.user.id, false, uuui.Timestamp) {
							return
						}
						uuuiItem, err := ui.userChangedImage(uuui.ID, uuui.User, uuui.Timestamp)
						if err != nil {
							log.Error(err.Error())
						} else {
							threadItems[t.user.id] = append(threadItems[t.user.id], uuuiItem)
						}
					}
				})
			} else {
				if dm, ok := ui.threads.getDM(uuui.User); ok && uuui.Timestamp >= dm.user.introductionTime && includeUserUpdate(uuui.User, false, uuui.Timestamp) {
					uuuiItem, err := ui.userChangedImage(uuui.ID, uuui.User, uuui.Timestamp)
					if err != nil {
						log.Error(err.Error())
					} else {
						threadItems[uuui.User] = append(threadItems[uuui.User], uuuiItem)
					}
				}

				ui.threads.rangeFunc(func(t thread) {
					if g, ok := t.(*group); ok {
						if uuui.Timestamp < g.createdAt || !includeUserUpdate(g.id, true, uuui.Timestamp) {
							return
						}
						if g.users.contains(uuui.User) {
							uuuiGroupItem, err := ui.userChangedImage(uuui.ID, uuui.User, uuui.Timestamp)
							if err != nil {
								log.Error(err.Error())
							} else {
								threadItems[g.id] = append(threadItems[g.id], uuuiGroupItem)
							}
						}
					}
				})
			}
		}

		// Create widgets for all the thread items we added
		ui.threads.rangeFunc(func(t thread) {
			if _, ok := t.(*invite); ok {
				return
			}
			if items, ok := threadItems[t.getID()]; ok {
				ui.populateInitialItems(t, items)
			}
			_, isGroup := t.(*group)
			if ts, ok := threadStates[threadStateKey{id: t.getID(), isGroup: isGroup}]; ok {
				t.chatHistoryScroll().applyThreadState(ts)
			}
		})

		for _, fp := range state.FileProgress {
			go ui.FileDownloadProgress(fp.ID, fp.Progress)
		}

		for _, d := range state.Drafts {
			t, ok := ui.threads.get(d.Thread)
			if _, isInvite := t.(*invite); ok && !isInvite {
				t.getEntry().Text = d.Text
				t.getEntry().Refresh()

				t.getButtonData().setDraft(d.Text)
			}
		}

		ui.containers.threads.Refresh()

		ui.applySecurityStatus(state.SecurityStatus)

		if state.DeviceRevoked {
			ui.widgets.networkOfflineWarning.SetText(i18n.ThreadsDeviceRevoked())
			ui.widgets.networkOfflineWarning.Importance = widget.DangerImportance
			ui.widgets.networkOfflineWarning.Refresh()
		}

		if state.NetworkOnline {
			ui.NetworkOnline()
		}
	})
	go ui.messages.writeCache()
}

func (ui *ui) PostNotification(n chat.PostNotification) {
	author := n.AuthorName
	if u, ok := ui.users.get(n.AuthorID); ok && u.getDisplayName() != "" {
		author = u.getDisplayName()
	}
	if author == "" {
		author = i18n.ConvSysSomeone()
	}

	formatBody := func() string {
		if n.Text != "" {
			return n.Text
		}
		switch {
		case n.ImageCount > 0 && n.FileCount > 0:
			return i18n.NotificationAttachmentMixed()
		case n.ImageCount > 0:
			return i18n.NotificationAttachmentPhoto(n.ImageCount)
		case n.FileCount > 0:
			return i18n.NotificationAttachmentFile(n.FileCount)
		default:
			return ""
		}
	}

	var title, content string
	switch n.Kind {
	case chat.NotificationGroupAdded:
		title = n.GroupName
		content = i18n.NotificationGroupAdded()
	case chat.NotificationGroupInvited:
		title = n.GroupName
		content = i18n.NotificationGroupInvited()
	case chat.NotificationGroupMessage:
		title = n.GroupName
		content = i18n.NotificationGroupMessage(author, formatBody())
	default:
		title = author
		content = formatBody()
	}
	if title == "" {
		title = i18n.AppName()
	}
	ui.app.SendNotification(fyne.NewNotification(title, content))
}

// Fyne can send a notification but has no way to withdraw one that was delivered.
func (ui *ui) ClearNotification(string) {}

func chatContainerSizeAtStartup() fyne.Size {
	if fyne.CurrentDevice().IsMobile() {
		return fyne.CurrentApp().Driver().AllWindows()[0].Canvas().Size()
	}

	return fyne.Size{
		Width:  defaultChatHistoryWidth,
		Height: defaultChatHistoryHeight,
	}
}

func (ui *ui) NetworkOnline() {
	if ui.state.activeThread != chat.NilID {
		t, ok := ui.threads.get(ui.state.activeThread)
		if !ok {
			log.WithFields(log.Fields{
				"thread": ui.state.activeThread,
			}).Error("active thread is not a known user or group")
			return
		}
		_, isGroup := t.(*group)
		_, isInvite := t.(*invite)
		if isGroup || isInvite {
			ui.bounce.GroupConnectionDesired(ui.state.activeThread)
		} else {
			ui.bounce.UserConnectionDesired(ui.state.activeThread)
		}
	}
	fyne.Do(func() { ui.widgets.networkOfflineWarning.Hide() })
	ui.state.networkState.set(networkStateOnline)
}

func (ui *ui) NetworkOffline() {
	ui.state.networkState.set(networkStateOffline)
	fyne.DoAndWait(func() {
		ui.widgets.networkOfflineWarning.SetText(i18n.ThreadsOffline())
		ui.widgets.networkOfflineWarning.Show()
	})
}

func (ui *ui) FileCompleted(fileID chat.ID) {
	messageID, ok := ui.messages.getMessageWithFile(fileID)
	if ok {
		t, ok := ui.threads.withItem(messageID)
		if ok {
			// TODO hide any progress bars?
			fyne.DoAndWait(func() { t.chatHistoryScroll().Refresh() })
		}
		return
	}

	// TODO: check if anything is waiting for this file and refresh it
	ui.threads.rangeFunc(func(t thread) {
		fyne.Do(func() {
			ei := t.getEditIcon()
			if ei != nil {
				ei.setBackground()
				ei.Refresh()
			}
			hi := t.getHeaderIcon()
			if hi != nil {
				hi.setBackground()
				hi.Refresh()
			}
		})
	})
	fyne.Do(func() {
		ui.containers.threads.Refresh()
	})
}

func (ui *ui) FileDownloadProgress(fileID chat.ID, progress float64) {
	messageID, ok := ui.messages.getMessageWithFile(fileID)
	if !ok {
		log.WithFields(log.Fields{
			"file_id": fileID,
		}).Warn("message not found with file while trying to update progress")
		return
	}
	m, ok := ui.messages.get(messageID)
	if !ok {
		log.WithFields(log.Fields{
			"message_id": messageID,
		}).Warn("message not found in the message store")
		return
	}

	t, ok := ui.threads.withItem(messageID)
	if !ok {
		log.WithFields(log.Fields{
			"message_id": messageID,
		}).Warn("thread not found with message")
		return
	}

	fyne.Do(func() {
		cbd, ok := m.(*chatBubbleData)
		if !ok {
			log.WithFields(log.Fields{
				"message_id": messageID,
			}).Warn("message with file attachment is not a chat bubble")
			return
		}
		for _, attachment := range cbd.fileAttachments {
			if attachment.ID == fileID {
				attachment.Progress = progress
			}
		}
		t.chatHistoryScroll().Refresh()
	})
}

// The desktop UI does not change anything when another of the user's devices is active; the events exist for clients
// that suppress notifications while the user is reading elsewhere.
func (ui *ui) AnotherDeviceActive() {}

func (ui *ui) NoOtherDeviceActive() {}
