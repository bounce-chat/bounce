package fyneui

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/platform"
	"github.com/bounce-chat/bounce/ui/i18n"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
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

	users           *userStore
	devices         *deviceStore
	messages        *messageStore
	threads         *threadStore
	contactProfiles map[chat.ID]*directMessage
	pendingSends    *pendingSends
	pendingActions  *pendingActions
}

type widgets struct {
	networkOfflineWarning *widget.Label
	syncBannerLabel       *widget.Label
	syncBannerProgress    *widget.ProgressBar
	syncBannerInfinite    *widget.ProgressBarInfinite
	recoveryBannerText    *widget.Label
	threadSearchEntry     *autohideEntry
	threadSearchIcon      *canvas.Image
	threadSearchClear     *widget.Button
	threadSearchBtn       *widget.Button
	threadMenuBtn         *widget.Button
	threadEmptyBox        *fyne.Container
	threadNoResultsBox    *fyne.Container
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
	threadListStack          *fyne.Container
	chat                     *fyne.Container
	currentDevices           *container.Scroll
	topBanners               *fyne.Container
	statusBanner             *fyne.Container
	syncBanner               *fyne.Container
	recoveryBanner           *fyne.Container
	rootBody                 *fyne.Container
	rootShell                *fyne.Container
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
	openDesktopThread     chat.ID
	initialStateSet       bool
	loadingInitialState   bool
	closing               atomic.Bool
	closed                chan struct{}
	closeOnce             sync.Once
	initialSyncIncomplete bool
	initialSyncActive     bool
	initialSyncPreparing  bool
	initialSyncCompleted  int
	initialSyncTotal      int
	deviceRevoked         bool
	networkKnown          bool
	focused               bool
	networkState          *networkStatus
	setupStep             int
	threadSearch          string
}

func Main() {
	ui := &ui{
		containers:      &containers{},
		views:           &views{},
		widgets:         &widgets{},
		users:           newUserStore(),
		devices:         newDeviceStore(),
		messages:        newMessageStore(),
		threads:         newThreadStore(),
		contactProfiles: make(map[chat.ID]*directMessage),
		pendingSends:    newPendingSends(),
		pendingActions:  newPendingActions(),
		state: &state{
			focused:      true,
			networkState: newNetworkStatus(),
			viewLeft:     make(chan struct{}),
			closed:       make(chan struct{}),
			viewStack:    []view{},
		},
	}

	// Build and show the window first, then open the install off the UI thread so large databases or slow
	// keystore/password unlocks keep the window responsive behind the opening screen.
	ui.platform = platform.Get()
	ui.build()
	ui.open("")
	ui.window.Show()

	ui.app.Run()
	ui.markClosing()
	if ui.bounce != nil {
		ui.bounce.Shutdown()
	}
}

func (ui *ui) markClosing() {
	ui.state.closing.Store(true)
	ui.state.closeOnce.Do(func() {
		close(ui.state.closed)
	})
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
	if !fyne.CurrentDevice().IsMobile() {
		ui.window.Canvas().AddShortcut(
			&desktop.CustomShortcut{KeyName: fyne.KeyF, Modifier: fyne.KeyModifierShortcutDefault},
			func(fyne.Shortcut) {
				if ui.state.currentView == viewTypeAllThreads {
					ui.openThreadSearch()
				}
			},
		)
	}

	ui.applySystemTraySetting()
}

// applySystemTraySetting turns the desktop system tray icon and close-to-tray behavior on or off immediately.
func (ui *ui) applySystemTraySetting() {
	if fyne.CurrentDevice().IsMobile() {
		return
	}
	desk, ok := ui.app.(desktop.App)
	if !ok {
		return
	}
	if ui.app.Preferences().Bool(sysTray) {
		showItem := fyne.NewMenuItem(i18n.TrayShow(), func() {
			ui.window.Show()
		})
		quitItem := fyne.NewMenuItem(i18n.ActionQuit(), func() {
			ui.Quit()
		})
		quitItem.IsQuit = true
		m := fyne.NewMenu(i18n.AppName(), showItem, quitItem)
		desk.SetSystemTrayMenu(m)
		ui.window.SetCloseIntercept(func() {
			ui.window.Hide()
		})
	} else {
		// Fyne's SetSystemTrayMenu(nil) panics in glfw.addMissingQuitForMenu and desktop.App has no
		// teardown API for an already-created tray icon; immediately restore quit-on-close here and
		// skip creating the tray icon on the next launch.
		ui.window.SetCloseIntercept(func() {
			ui.Quit()
		})
	}
}

func (ui *ui) buildTopBanners() {
	ui.widgets.networkOfflineWarning = widget.NewLabelWithStyle(i18n.ThreadsConnecting(), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	ui.containers.statusBanner = container.NewVBox(
		container.NewPadded(ui.widgets.networkOfflineWarning),
		widget.NewSeparator(),
	)

	ui.widgets.syncBannerLabel = widget.NewLabelWithStyle(i18n.OnboardingSyncImporting(), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	ui.widgets.syncBannerProgress = widget.NewProgressBar()
	ui.widgets.syncBannerProgress.Hide()
	ui.widgets.syncBannerInfinite = widget.NewProgressBarInfinite()
	ui.widgets.syncBannerInfinite.Hide()
	ui.containers.syncBanner = container.NewVBox(
		container.NewPadded(container.NewVBox(
			ui.widgets.syncBannerLabel,
			container.NewStack(ui.widgets.syncBannerProgress, ui.widgets.syncBannerInfinite),
		)),
		widget.NewSeparator(),
	)
	ui.containers.syncBanner.Hide()

	ui.containers.topBanners = container.NewVBox(
		ui.containers.statusBanner,
		ui.containers.syncBanner,
		ui.containers.recoveryBanner,
	)
	ui.containers.rootBody = container.NewStack()
	ui.containers.rootShell = container.NewBorder(ui.containers.topBanners, nil, nil, nil, ui.containers.rootBody)
}

func (ui *ui) refreshStatusBanner() {
	if ui.widgets.networkOfflineWarning == nil || ui.containers.statusBanner == nil {
		return
	}
	if ui.state.deviceRevoked {
		ui.widgets.networkOfflineWarning.SetText(i18n.ThreadsDeviceRevoked())
		ui.widgets.networkOfflineWarning.Importance = widget.DangerImportance
		ui.widgets.networkOfflineWarning.Refresh()
		ui.containers.statusBanner.Show()
		return
	}
	if ui.state.networkState.online() {
		ui.containers.statusBanner.Hide()
		return
	}
	ui.widgets.networkOfflineWarning.Importance = widget.MediumImportance
	if ui.state.networkKnown {
		ui.widgets.networkOfflineWarning.SetText(i18n.ThreadsOffline())
	} else {
		ui.widgets.networkOfflineWarning.SetText(i18n.ThreadsConnecting())
	}
	ui.widgets.networkOfflineWarning.Refresh()
	ui.containers.statusBanner.Show()
}

func (ui *ui) refreshSyncBanner() {
	if ui.containers.syncBanner == nil {
		return
	}
	if !ui.state.initialSyncActive || ui.state.currentView == viewTypeNewSyncDevice || ui.state.profile == nil {
		ui.containers.syncBanner.Hide()
		return
	}
	if ui.state.initialSyncPreparing {
		ui.widgets.syncBannerLabel.SetText(i18n.OnboardingSyncPreparing())
		ui.widgets.syncBannerProgress.Hide()
		ui.widgets.syncBannerInfinite.Show()
	} else if ui.state.initialSyncTotal > 0 {
		progress := float64(ui.state.initialSyncCompleted) / float64(ui.state.initialSyncTotal)
		if progress < 0 {
			progress = 0
		} else if progress > 1 {
			progress = 1
		}
		ui.widgets.syncBannerLabel.SetText(fmt.Sprintf("%s  %.1f%% (%d/%d)", i18n.OnboardingSyncImporting(), progress*100, ui.state.initialSyncCompleted, ui.state.initialSyncTotal))
		ui.widgets.syncBannerInfinite.Hide()
		ui.widgets.syncBannerProgress.SetValue(progress)
		ui.widgets.syncBannerProgress.Show()
	} else {
		ui.widgets.syncBannerLabel.SetText(i18n.OnboardingSyncImporting())
		ui.widgets.syncBannerProgress.Hide()
		ui.widgets.syncBannerInfinite.Show()
	}
	ui.containers.syncBanner.Show()
}

func (ui *ui) updateTopBannersVisibility() {
	if ui.containers.topBanners == nil {
		return
	}
	switch ui.state.currentView {
	case viewTypeDatabaseLoading, viewTypeNewInstall, viewTypeProfileCreator, viewTypeNameNewDevice, viewTypeNewSyncDevice:
		ui.containers.topBanners.Hide()
	default:
		ui.containers.topBanners.Show()
		ui.refreshStatusBanner()
		ui.refreshSyncBanner()
	}
}

func (ui *ui) buildWidgets() {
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
	ui.buildTopBanners()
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
	ui.markClosing()
	fyne.Do(ui.app.Quit)
}

func (ui *ui) updateNotificationIcon(id chat.ID, di *defaultImage) {
	if di == nil || ui.state.loadingInitialState || ui.bounce == nil || ui.state.closing.Load() {
		return
	}
	img := di.renderNotificationImage()
	bounce := ui.bounce
	key := id.String()
	go func() {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err == nil {
			bounce.SetNotificationIcon(key, buf.Bytes())
		}
	}()
}

func (ui *ui) populateNotificationIcons() {
	type iconTarget struct {
		id chat.ID
		di *defaultImage
	}
	var targets []iconTarget
	ui.threads.rangeFunc(func(t thread) {
		if _, isInvite := t.(*invite); isInvite {
			return
		}
		if di := t.getEditIcon(); di != nil {
			targets = append(targets, iconTarget{id: t.getID(), di: di})
		}
	})
	for _, target := range targets {
		if ui.state.closing.Load() {
			return
		}
		imgCh := make(chan image.Image, 1)
		fyne.Do(func() {
			if ui.state.closing.Load() {
				imgCh <- nil
				return
			}
			imgCh <- target.di.renderNotificationImage()
		})
		var img image.Image
		select {
		case img = <-imgCh:
		case <-ui.state.closed:
			return
		}
		if img == nil || ui.bounce == nil {
			continue
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err == nil {
			ui.bounce.SetNotificationIcon(target.id.String(), buf.Bytes())
		}
	}
}

func (ui *ui) loadInitialState(state chat.InitialState) {
	type threadStateKey struct {
		id      chat.ID
		isGroup bool
	}
	threadStates := make(map[threadStateKey]chat.ThreadHistoryState, len(state.ThreadStates))
	for _, ts := range state.ThreadStates {
		threadStates[threadStateKey{id: ts.Thread, isGroup: ts.IsGroup}] = ts
	}

	var openDMs []chat.User
	var newInstall bool

	fyne.DoAndWait(func() {
		if ui.state.initialStateSet {
			log.Fatal("the initial state of the UI can only be loaded once")
		}
		if state.Profile == nil {
			// Brand new installation: user must create a profile or link this device.
			ui.state.initialStateSet = true
			newInstall = true
			ui.showMainContainer()
			return
		}

		ui.state.loadingInitialState = true
		ui.state.profile = makeUser(*state.Profile)
		ui.users.add(ui.state.profile)
		ui.state.settings = state.Settings
		ui.askToIgnoreBatteryOptimizations()
		if state.Profile.State.Open {
			ui.NewDirectMessage(*state.Profile)
		}

		for i := range state.SyncDevices {
			dev := state.SyncDevices[i]
			ui.devices.add(&dev)
		}
		ui.updateDeviceStatus()

		for _, u := range state.Users {
			uiUser := makeUser(u)
			ui.users.add(uiUser)
			if u.State.Open {
				openDMs = append(openDMs, u)
			}
		}
	})
	if newInstall || ui.state.closing.Load() {
		return
	}

	// Build open DMs and groups in small UI-thread batches so the loading animation and window stay responsive.
	const threadBuildBatch = 5
	for start := 0; start < len(openDMs); start += threadBuildBatch {
		if ui.state.closing.Load() {
			return
		}
		end := start + threadBuildBatch
		if end > len(openDMs) {
			end = len(openDMs)
		}
		batch := openDMs[start:end]
		fyne.DoAndWait(func() {
			for _, u := range batch {
				ui.NewDirectMessage(u)
			}
		})
	}

	threadItems := make(map[chat.ID]threadItems)

	for start := 0; start < len(state.Groups); start += threadBuildBatch {
		if ui.state.closing.Load() {
			return
		}
		end := start + threadBuildBatch
		if end > len(state.Groups) {
			end = len(state.Groups)
		}
		batch := state.Groups[start:end]
		fyne.DoAndWait(func() {
			for _, g := range batch {
				member := false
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
				if (invited || (g.InvitedAt != 0 && g.AcceptedAt == 0)) && !member {
					ui.buildNewGroupChatInvite(g)
				} else if !invited && member {
					ui.buildNewGroupChat(g)
					t, ok := ui.threads.getGroup(g.ID)
					if !ok {
						log.Fatal("group thread doesn't exist immediately after creation")
					}
					lastActivity := max(g.AcceptedAt, max(g.InvitedAt, g.CreatedAt))
					if lastActivity == 0 {
						lastActivity = g.LastActivity
					}
					if lastActivity > 0 {
						t.buttonData.setLastMessageTime(safeUnixTime(lastActivity))
					}
					t.setLastMessageTime(lastActivity)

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
		})
	}
	if ui.state.closing.Load() {
		return
	}

	// Build and sort pure-data thread items off the UI thread.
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

	// Pre-sort each thread's items off the UI thread.
	for id, items := range threadItems {
		sort.Sort(items)
		threadItems[id] = items
	}

	var allThreads []thread
	ui.threads.rangeFunc(func(t thread) {
		if _, ok := t.(*invite); ok {
			return
		}
		allThreads = append(allThreads, t)
	})

	const threadPopulateBatch = 10
	for start := 0; start < len(allThreads); start += threadPopulateBatch {
		if ui.state.closing.Load() {
			return
		}
		end := start + threadPopulateBatch
		if end > len(allThreads) {
			end = len(allThreads)
		}
		batch := allThreads[start:end]
		fyne.DoAndWait(func() {
			for _, t := range batch {
				if items, ok := threadItems[t.getID()]; ok {
					ui.populateInitialItems(t, items)
				}
				_, isGroup := t.(*group)
				if ts, ok := threadStates[threadStateKey{id: t.getID(), isGroup: isGroup}]; ok {
					t.chatHistoryScroll().applyThreadState(ts)
				}
			}
		})
	}
	if ui.state.closing.Load() {
		return
	}

	for _, fp := range state.FileProgress {
		go ui.FileDownloadProgress(fp.ID, fp.Progress)
	}

	fyne.DoAndWait(func() {
		for _, d := range state.Drafts {
			t, ok := ui.threads.get(d.Thread)
			if _, isInvite := t.(*invite); ok && !isInvite {
				t.getEntry().Text = d.Text
				t.getEntry().Refresh()

				t.getButtonData().setDraft(d.Text)
			}
		}

		ui.state.loadingInitialState = false
		ui.state.initialStateSet = true

		ui.containers.threads.Refresh()
		ui.refreshThreadListEmptyState()

		ui.applySecurityStatus(state.SecurityStatus)

		if state.DeviceRevoked {
			ui.state.deviceRevoked = true
		}
		ui.refreshStatusBanner()

		if state.NetworkOnline {
			ui.NetworkOnline()
		}
		ui.showMainContainer()
	})
	go ui.populateNotificationIcons()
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
	title = sanitizeNotificationText(title)
	content = sanitizeNotificationText(content)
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
	ui.state.networkState.set(networkStateOnline)
	fyne.Do(func() {
		ui.state.networkKnown = true
		ui.refreshStatusBanner()
	})
}

func (ui *ui) NetworkOffline() {
	ui.state.networkState.set(networkStateOffline)
	fyne.DoAndWait(func() {
		ui.state.networkKnown = true
		ui.refreshStatusBanner()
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

	// Refresh all avatar surfaces (threads, invites, profile, contact profiles, contacts, and group sender bubbles).
	ui.threads.rangeFunc(func(t thread) {
		fyne.Do(func() {
			if ei := t.getEditIcon(); ei != nil {
				ei.setBackground()
				ei.Refresh()
			}
			if hi := t.getHeaderIcon(); hi != nil {
				hi.setBackground()
				hi.Refresh()
			}
			if g, ok := t.(*group); ok && g.chatHistoryScroll() != nil {
				g.chatHistoryScroll().Refresh()
			}
		})
	})
	fyne.Do(func() {
		if ui.widgets.settings != nil && ui.widgets.settings.profileIcon != nil {
			ui.widgets.settings.profileIcon.setBackground()
			ui.widgets.settings.profileIcon.Refresh()
		}
		for _, dm := range ui.contactProfiles {
			if dm.editIcon != nil {
				dm.editIcon.setBackground()
				dm.editIcon.Refresh()
			}
		}
		if ui.state.currentView == viewTypeNewDM && ui.widgets.newDM != nil {
			ui.refreshAllUsersDMLinks()
		}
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
