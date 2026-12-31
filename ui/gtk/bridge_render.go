//go:build (linux && !android) || freebsd || openbsd

package gtk

/*
#include "c_ui.h"
#include <stdlib.h>
*/
import "C"

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unsafe"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

// cArena allocates C-heap copies of strings, byte buffers, and struct arrays for
// the duration of a single cgo call so no Go pointers ever live inside C structs
// (required by Go's cgo pointer checker, including GODEBUG=cgocheck=2).
type cArena struct {
	ptrs []unsafe.Pointer
}

func (a *cArena) free() {
	for _, p := range a.ptrs {
		C.free(p)
	}
	a.ptrs = nil
}

func (a *cArena) str(s string) *C.char {
	p := C.CString(s)
	a.ptrs = append(a.ptrs, unsafe.Pointer(p))
	return p
}

func (a *cArena) bytes(b []byte) (*C.uint8_t, C.int) {
	if len(b) == 0 {
		return nil, 0
	}
	p := C.CBytes(b)
	a.ptrs = append(a.ptrs, p)
	return (*C.uint8_t)(p), C.int(len(b))
}

func (a *cArena) calloc(n int, elemSize uintptr) unsafe.Pointer {
	if n <= 0 {
		return nil
	}
	p := C.calloc(C.size_t(n), C.size_t(elemSize))
	a.ptrs = append(a.ptrs, p)
	return p
}

func (a *cArena) strArray(strs []string) **C.char {
	if len(strs) == 0 {
		return nil
	}
	raw := a.calloc(len(strs), unsafe.Sizeof((*C.char)(nil)))
	arr := unsafe.Slice((**C.char)(raw), len(strs))
	for i, s := range strs {
		arr[i] = a.str(s)
	}
	return (**C.char)(raw)
}

func (a *cArena) boolArray(vals []C.gboolean) *C.gboolean {
	if len(vals) == 0 {
		return nil
	}
	raw := a.calloc(len(vals), unsafe.Sizeof(C.gboolean(0)))
	dst := unsafe.Slice((*C.gboolean)(raw), len(vals))
	copy(dst, vals)
	return (*C.gboolean)(raw)
}

func localePickerArrays(current string) (labels []string, tags []string, selected int) {
	for i, loc := range i18n.AvailableLocales {
		labels = append(labels, loc.Label())
		tags = append(tags, loc.Tag)
		if loc.Tag == current {
			selected = i
		}
	}
	return labels, tags, selected
}

func retentionToIndex(seconds int64) (idx int, custom string) {
	opts := retentionOptions()
	for i, opt := range opts {
		if opt.Seconds == seconds {
			return i, ""
		}
	}
	return len(opts), formatRetentionDuration(seconds)
}

func indexToRetentionSeconds(idx int) int64 {
	opts := retentionOptions()
	if idx >= 0 && idx < len(opts) {
		return opts[idx].Seconds
	}
	return 0
}

func overrideToIndex(override, enabled bool) int {
	if !override {
		return 0
	}
	if enabled {
		return 1
	}
	return 2
}

// --- Locked Screens ---

func (c *controller) showLockedOpening(title string) {
	var a cArena
	defer a.free()
	C.bounce_locked_show_opening(a.str(title))
}

func (c *controller) showLockedUnlock(errMsg string) {
	var a cArena
	defer a.free()
	C.bounce_locked_show_unlock(
		a.str(i18n.LockUnlockTitle()),
		a.str(i18n.LockPassword()),
		a.str(i18n.LockUnlock()),
		a.str(i18n.LockForgotPassword()),
		a.str(errMsg),
	)
}

func (c *controller) showLockedRecover(expl, errMsg string, showBack bool) {
	var a cArena
	defer a.free()
	C.bounce_locked_show_recover(
		a.str(i18n.LockRecoverTitle()),
		a.str(expl),
		a.str(i18n.LockRecoveryCode()),
		a.str(i18n.LockNewPassword()),
		a.str(i18n.LockConfirmPassword()),
		a.str(i18n.LockRecover()),
		a.str(i18n.LockNoCode()),
		a.str(i18n.ActionBack()),
		a.str(errMsg),
		boolToC(showBack),
	)
}

func (c *controller) showLockedRecovered(newPassword string) {
	var a cArena
	defer a.free()
	body := i18n.LockRecoveredNoPassword()
	if newPassword != "" {
		body = i18n.LockRecoveredPassword()
	}
	C.bounce_locked_show_recovered(
		a.str(i18n.LockRecoveredTitle()),
		a.str(body),
		a.str(i18n.LockRecoveredSettings()),
		a.str(i18n.LockOpen()),
		a.str(newPassword),
	)
}

func (c *controller) showLockedDeadEnd(reason string, showBack bool) {
	var a cArena
	defer a.free()
	C.bounce_locked_show_dead_end(
		a.str(i18n.LockDeadEndTitle()),
		a.str(reason),
		a.str(i18n.LockResetExplanation()),
		a.str(i18n.LockReset()),
		a.str(i18n.LockResetConfirmTitle()),
		a.str(i18n.LockResetConfirmBody()),
		a.str(i18n.LockResetConfirm()),
		a.str(i18n.ActionCancel()),
		a.str(i18n.ActionBack()),
		boolToC(showBack),
	)
}

func (c *controller) showLockedFailed(title, message, retryPassword string) {
	var a cArena
	defer a.free()
	C.bounce_locked_show_failed(
		a.str(title),
		a.str(message),
		a.str(i18n.LockTryAgain()),
		a.str(i18n.ActionQuit()),
		a.str(retryPassword),
	)
}

// --- Onboarding Screens ---

func (c *controller) renderOnboardingWelcome() {
	c.onboardingView = "welcome"
	var a cArena
	defer a.free()
	labels, tags, sel := localePickerArrays(c.prefs.Language)
	C.bounce_onboarding_show_welcome(
		a.str(i18n.OnboardingCreateProfile()),
		a.str(i18n.OnboardingCreateProfileSubtitle()),
		a.str(i18n.OnboardingLinkDevice()),
		a.str(i18n.OnboardingLinkDeviceSubtitle()),
		a.str(i18n.SettingsLanguage()),
		a.strArray(labels),
		a.strArray(tags),
		C.int(len(labels)),
		C.int(sel),
	)
}

func (c *controller) renderOnboardingCreate(errMsg string) {
	c.onboardingView = "create"
	var a cArena
	defer a.free()
	C.bounce_onboarding_show_create(
		a.str(i18n.OnboardingCreateProfile()),
		a.str(i18n.ActionBack()),
		a.str(i18n.OnboardingAddPhoto()),
		a.str(i18n.OnboardingChangePhoto()),
		a.str(i18n.OnboardingYourName()),
		a.str(i18n.OnboardingDeviceName()),
		a.str(i18n.OnboardingDeviceNameHelp()),
		a.str(c.defaultDeviceName()),
		a.str(i18n.OnboardingCreate()),
		a.str(errMsg),
	)
}

func (c *controller) renderOnboardingLinkStep1() {
	c.onboardingView = "link1"
	var a cArena
	defer a.free()
	defDev := c.onboardingDeviceName
	if defDev == "" {
		defDev = c.defaultDeviceName()
	}
	C.bounce_onboarding_show_link_step1(
		a.str(i18n.OnboardingLinkInstructionsTitle()),
		a.str(i18n.ActionBack()),
		a.str(i18n.OnboardingLinkInstructions()),
		a.str(i18n.OnboardingDeviceName()),
		a.str(i18n.OnboardingDeviceNameHelp()),
		a.str(defDev),
		a.str(i18n.OnboardingScanCode()),
	)
}

func (c *controller) renderOnboardingLinkStep2(errMsg string) {
	c.onboardingView = "link2"
	qrScanMutex.Lock()
	qrScanClaimed = false
	qrScanMutex.Unlock()

	var a cArena
	defer a.free()
	C.bounce_onboarding_show_link_step2(
		a.str(i18n.OnboardingScanCode()),
		a.str(i18n.ActionBack()),
		a.str(i18n.QrPointAtCode()),
		a.str(i18n.QrCameraUnavailable()),
		a.str(i18n.QrPasteLabel()),
		a.str(i18n.QrPasteFromClipboard()),
		a.str(i18n.OnboardingSyncButton()),
		a.str(errMsg),
	)
}

func syncProgressFraction(completed, total int) float64 {
	if total <= 0 || completed <= 0 {
		return 0
	}
	if completed >= total {
		return 1
	}
	return float64(completed) / float64(total)
}

func formatSyncProgressText(frac float64, completed, total int) string {
	if frac < 0 {
		frac = 0
	} else if frac > 1 {
		frac = 1
	}
	if total > 0 {
		return fmt.Sprintf("%.1f%% (%d/%d)", frac*100, completed, total)
	}
	return fmt.Sprintf("%.1f%%", frac*100)
}

func (c *controller) renderOnboardingLinkProgress(status, progressText string, frac float64, determinate, cancellable, failed bool) {
	c.onboardingView = "link_progress"
	var a cArena
	defer a.free()
	C.bounce_onboarding_show_link_progress(
		a.str(i18n.OnboardingLinkDevice()),
		a.str(status),
		a.str(progressText),
		a.str(i18n.OnboardingKeepAppOpen()),
		C.double(frac),
		boolToC(determinate),
		boolToC(cancellable),
		a.str(i18n.ActionCancel()),
		boolToC(failed),
		a.str(i18n.OnboardingTryAgain()),
	)
}

// --- Shell Chrome, Banners & Thread List ---

func (c *controller) renderShellChrome() {
	var a cArena
	defer a.free()
	C.bounce_shell_update_chrome(
		a.str(i18n.ThreadsSearchHint()),
		a.str(i18n.ThreadsMore()),
		a.str(i18n.AddContact()),
		a.str(i18n.ContactsTitle()),
		a.str(i18n.NewGroup()),
		a.str(i18n.DevicesTitle()),
		a.str(i18n.SettingsTitle()),
		boolToC(c.store.DeviceRevoked),
	)
}

func (c *controller) renderBanners() {
	var a cArena
	defer a.free()
	showNet := !c.store.DeviceRevoked && !c.store.NetworkOnline
	netText := i18n.ThreadsConnecting()
	if c.store.HasBeenOnline {
		netText = i18n.ThreadsOffline()
	}
	showRec := c.store.ShouldShowRecoveryBanner(c.prefs.DismissedRecoveryBanner)
	recText := i18n.RecoveryBannerKeystore()
	if c.store.SecurityStatus.PasswordSet {
		recText = i18n.RecoveryBannerPassword()
	}

	syncLabel := i18n.ThreadsSyncing()
	syncDetail := ""
	syncProg := -1.0
	if c.store.InitialSyncing {
		if c.store.InitialSyncPreparing {
			syncLabel = i18n.OnboardingSyncPreparing()
		} else if c.store.InitialSyncTotal > 0 {
			syncDetail = formatSyncProgressText(c.store.InitialSyncProgress, c.store.InitialSyncCompleted, c.store.InitialSyncTotal)
			syncProg = c.store.InitialSyncProgress
		}
	}

	C.bounce_shell_update_banners(
		boolToC(c.store.DeviceRevoked), a.str(i18n.ThreadsDeviceRevoked()),
		boolToC(showNet), a.str(netText),
		boolToC(c.store.InitialSyncing), a.str(syncLabel), a.str(syncDetail), C.double(syncProg),
		boolToC(showRec), a.str(recText), a.str(i18n.SecurityCreateCode()), a.str(i18n.ActionDismiss()),
	)
}

func (c *controller) renderThreads(scrollToTop bool) {
	now := time.Now()
	rows := c.store.ThreadList(c.threadSearch, now)

	emptyTitle := i18n.ThreadsEmptyTitle()
	emptyBody := i18n.ThreadsEmptyBody()
	if strings.TrimSpace(c.threadSearch) != "" {
		emptyTitle = i18n.ThreadsNoResults()
		emptyBody = ""
	}
	var hdrArena cArena
	C.bounce_shell_threads_begin(hdrArena.str(emptyTitle), hdrArena.str(emptyBody), hdrArena.str(i18n.ThreadsSelectPrompt()))
	hdrArena.free()

	for _, r := range rows {
		var a cArena
		ar, ag, ab := avatarColorRGB(r.Key.ID)
		imgBytes := c.latestThreadAvatarBytes(r.Key.ID, r.Images)
		imgPtr, imgLen := a.bytes(imgBytes)

		cr := (*C.BounceThreadRowData)(a.calloc(1, unsafe.Sizeof(C.BounceThreadRowData{})))
		cr.kind = C.BounceThreadKind(r.Key.Kind)
		cr.id = a.str(r.Key.ID.String())
		cr.title = a.str(r.Title)
		cr.preview = a.str(r.Preview)
		cr.time_str = a.str(formatRelativeTime(r.Timestamp, now))
		cr.unread_badge = a.str(formatUnreadBadge(r.UnreadCount))
		cr.unread_count = C.int(r.UnreadCount)
		cr.online = boolToC(r.Online)
		cr.muted = boolToC(r.Muted)
		cr.is_note_to_self = boolToC(r.IsNoteToSelf)
		cr.is_pending_invite = boolToC(r.IsPendingInv)
		cr.blocked = boolToC(r.Blocked)
		cr.delivery = C.BounceDeliveryState(r.DeliveryStatus)
		cr.delivery_label = a.str(deliveryStatusLabel(r.DeliveryStatus))
		cr.avatar_initial = a.str(avatarInitial(r.Title))
		cr.avatar_r = C.uint8_t(ar)
		cr.avatar_g = C.uint8_t(ag)
		cr.avatar_b = C.uint8_t(ab)
		cr.avatar_bytes = imgPtr
		cr.avatar_len = imgLen

		C.bounce_shell_threads_add(cr)
		a.free()
	}

	if !scrollToTop && c.store.ScrollToTopLatch != chat.NilID && len(rows) > 0 && rows[0].Key.ID == c.store.ScrollToTopLatch {
		scrollToTop = true
		c.store.ScrollToTopLatch = chat.NilID
	}
	C.bounce_shell_threads_commit(boolToC(scrollToTop))
}

func (c *controller) clearActiveConversation() {
	c.hasActiveThread = false
	c.activeShowingInvite = false
	c.activeThread = ThreadKey{}
	c.timelineKey = ThreadKey{}
	c.timelineStamps = nil
	c.pendingAtts = nil
	if c.engine != nil {
		c.engine.SetActiveThread(chat.NilID)
	}
	var a cArena
	defer a.free()
	C.bounce_conv_clear_active(a.str(i18n.ThreadsSelectPrompt()))
}

func (c *controller) openThread(key ThreadKey) {
	if c.currentSubview != "" {
		c.closeSubview()
	}
	c.activeThread = key
	c.hasActiveThread = true
	c.scrolledDown = true
	c.pendingAtts = nil

	now := time.Now().Unix()
	if c.engine != nil {
		c.engine.SetActiveThread(key.ID)
		c.engine.SetScrolledDown(key.ID, true)
		if key.Kind == ThreadDM {
			if u, ok := c.store.Users[key.ID]; ok && !u.State.Open {
				c.engine.SetOpenDM(key.ID, true, chat.NilID)
			}
			c.engine.SetDMLastOpened(key.ID, now)
			c.engine.UserConnectionDesired(key.ID)
			c.engine.MarkAllDirectMessagesAsRead(key.ID)
			c.store.MarkThreadReadLocal(key)
		} else {
			c.engine.SetGroupLastOpened(key.ID, now)
			c.engine.GroupConnectionDesired(key.ID)
			if g, ok := c.store.Groups[key.ID]; ok && !c.store.IsGroupInvite(g) {
				c.engine.MarkAllGroupMessagesAsRead(key.ID)
				c.store.MarkThreadReadLocal(key)
			}
		}
	}

	c.renderActiveConversation(true)
	c.renderThreads(false)

	// Older threads load a small initial tail (15 items) at startup; immediately
	// prefetch the first full page in the background when opened so scroll-up is seamless.
	if c.store.ThreadHasMore[key] && len(c.store.Timelines[key]) < 100 {
		c.requestOlderHistory(key)
	}
}

func (c *controller) requestOlderHistory(key ThreadKey) {
	if c.engine == nil || !c.store.ThreadHasMore[key] || c.store.ThreadLoadingOlder[key] {
		return
	}
	cursor, ok := c.store.NextHistoryCursor(key)
	if !ok {
		return
	}
	c.store.ThreadLoadingOlder[key] = true
	c.engine.LoadThreadHistory(key.ID, key.Kind == ThreadGroup, cursor.Timestamp, cursor.SavedAt, cursor.ID, chat.DefaultThreadHistoryPageSize)
}

func (c *controller) renderActiveConversation(rebuildHeader bool) {
	if !c.hasActiveThread {
		return
	}
	now := time.Now()
	key := c.activeThread

	var activeGroup *chat.Group
	if key.Kind == ThreadGroup {
		g, ok := c.store.Groups[key.ID]
		if !ok {
			c.clearActiveConversation()
			return
		}
		if c.store.IsGroupInvite(g) {
			c.activeShowingInvite = true
			c.timelineKey = ThreadKey{}
			c.timelineStamps = nil
			c.renderGroupInvite(g)
			return
		}
		if c.activeShowingInvite {
			c.activeShowingInvite = false
			rebuildHeader = true
		}
		activeGroup = g
		var a cArena
		title := g.Name
		sub := i18n.ConvMemberCount(len(g.Users))
		muted := isMutedAt(g.MutedUntil, now)
		ar, ag, ab := avatarColorRGB(g.ID)
		avPtr, avLen := a.bytes(c.latestAvatarBytes(g.Images))
		disabled := ""
		if !c.store.CanPostInGroup(g) {
			disabled = i18n.ConvComposerRestricted()
		}
		if rebuildHeader {
			C.bounce_conv_open_header(
				C.BOUNCE_THREAD_GROUP, a.str(g.ID.String()), a.str(title), a.str(sub),
				C.FALSE, C.FALSE, boolToC(muted),
				a.str(avatarInitial(title)), C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab),
				avPtr, avLen, a.str(c.store.Drafts[g.ID]), a.str(disabled),
			)
		} else {
			C.bounce_conv_update_header(
				C.BOUNCE_THREAD_GROUP, a.str(title), a.str(sub),
				C.FALSE, C.FALSE, boolToC(muted),
				a.str(avatarInitial(title)), C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab),
				avPtr, avLen, a.str(disabled),
			)
		}
		a.free()
	} else {
		u, ok := c.store.Users[key.ID]
		if !ok && c.store.Profile != nil && key.ID == c.store.Profile.ID {
			u = c.store.Profile
			ok = true
		}
		if !ok {
			c.clearActiveConversation()
			return
		}
		if c.activeShowingInvite {
			c.activeShowingInvite = false
			rebuildHeader = true
		}
		var a cArena
		isSelf := c.store.IsNoteToSelf(key)
		title := c.store.DisplayName(u.ID)
		sub := ""
		online := false
		muted := false
		disabled := ""
		if isSelf {
			title = i18n.ContactsNoteToSelf()
		} else {
			online = c.store.OnlineUsers[u.ID]
			if online {
				sub = i18n.ConvOnline()
			} else {
				sub = i18n.ConvOffline()
			}
			muted = isMutedAt(u.State.MutedUntil, now)
			if u.Blocked {
				disabled = i18n.ConvComposerBlocked()
			}
		}
		ar, ag, ab := avatarColorRGB(u.ID)
		avPtr, avLen := a.bytes(c.latestAvatarBytes(u.Images))
		if rebuildHeader {
			C.bounce_conv_open_header(
				C.BOUNCE_THREAD_DM, a.str(u.ID.String()), a.str(title), a.str(sub),
				boolToC(isSelf), boolToC(online), boolToC(muted),
				a.str(avatarInitial(title)), C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab),
				avPtr, avLen, a.str(c.store.Drafts[u.ID]), a.str(disabled),
			)
		} else {
			C.bounce_conv_update_header(
				C.BOUNCE_THREAD_DM, a.str(title), a.str(sub),
				boolToC(isSelf), boolToC(online), boolToC(muted),
				a.str(avatarInitial(title)), C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab),
				avPtr, avLen, a.str(disabled),
			)
		}
		a.free()
	}

	var topArena cArena
	C.bounce_conv_set_typing(topArena.str(formatTypingLine(c.store.TypingNames(key.ID))))
	C.bounce_conv_timeline_set_empty(topArena.str(i18n.ConvEmptyTitle()), topArena.str(i18n.ConvEmptySubtitle()))
	topArena.free()

	items := c.store.Timelines[key]
	selfID := c.store.SelfID()
	newStamps := c.buildTimelineStamps(items, selfID, activeGroup)

	if rebuildHeader || c.timelineKey != key {
		c.timelineKey = key
		c.timelineStamps = newStamps
		C.bounce_conv_timeline_reset(C.guint(len(newStamps)))
	} else {
		old := c.timelineStamps
		c.timelineStamps = newStamps
		syncTimelineModel(old, newStamps)
	}

	scrollBottom := rebuildHeader || c.forceScrollBottom
	c.forceScrollBottom = false
	C.bounce_conv_timeline_commit(boolToC(scrollBottom), C.int(c.store.unreadCount(key)))
	c.renderPendingAttachments()
}

type timelineRowStamp struct {
	id               chat.ID
	kind             TimelineKind
	author           chat.ID
	authorName       string
	authorImgID      chat.ID
	authorImgSeq     uint64
	timestamp        int64
	textLen          int
	pending          bool
	seen             bool
	deliveredCount   int
	undeliverable    bool
	readReceiptCount int
	expiresAt        int64
	showDate         bool
	merged           bool
	mergedNext       bool
	nowDay           int
	isNow            bool
	attSig           uint64
}

func (c *controller) authorImagesFor(author, selfID chat.ID, activeGroup *chat.Group) []chat.ID {
	if author == selfID && selfID != chat.NilID && c.store.Profile != nil {
		return c.store.Profile.Images
	}
	if u, ok := c.store.Users[author]; ok {
		return u.Images
	}
	if activeGroup != nil {
		for _, gu := range activeGroup.Users {
			if gu.ID == author {
				return gu.Images
			}
		}
	}
	return nil
}

// buildTimelineStamps computes O(1) neighbor merge flags and lightweight in-memory
// fingerprints for all items in a single pass, caching per-author lookups and local
// day keys so even tens of thousands of messages diff in a fraction of a millisecond.
func (c *controller) buildTimelineStamps(items []TimelineItem, selfID chat.ID, activeGroup *chat.Group) []timelineRowStamp {
	n := len(items)
	if n == 0 {
		return nil
	}

	now := time.Now()
	ny, nm, nd := now.Date()
	nowDay := ny*10000 + int(nm)*100 + nd
	nowUnix := now.Unix()

	dayKeys := make([]int, n)
	for i := range items {
		y, m, d := safeUnixTime(items[i].Timestamp).Date()
		dayKeys[i] = y*10000 + int(m)*100 + d
	}

	type authorMeta struct {
		name   string
		imgID  chat.ID
		imgSeq uint64
	}
	authors := make(map[chat.ID]authorMeta, 8)
	newStamps := make([]timelineRowStamp, n)

	for i := range items {
		it := items[i]
		showDate := i == 0 || dayKeys[i-1] != dayKeys[i]
		merged := i > 0 &&
			it.Kind == TimelineMessage &&
			items[i-1].Kind == TimelineMessage &&
			items[i-1].Author == it.Author &&
			dayKeys[i-1] == dayKeys[i] &&
			it.Timestamp-items[i-1].Timestamp >= 0 &&
			it.Timestamp-items[i-1].Timestamp <= mergeWindowSecs
		mergedNext := i+1 < n &&
			it.Kind == TimelineMessage &&
			items[i+1].Kind == TimelineMessage &&
			items[i+1].Author == it.Author &&
			dayKeys[i] == dayKeys[i+1] &&
			items[i+1].Timestamp-it.Timestamp >= 0 &&
			items[i+1].Timestamp-it.Timestamp <= mergeWindowSecs

		meta, ok := authors[it.Author]
		if !ok {
			meta.name = c.store.DisplayName(it.Author)
			imgs := c.authorImagesFor(it.Author, selfID, activeGroup)
			if len(imgs) > 0 {
				meta.imgID = imgs[len(imgs)-1]
				meta.imgSeq = c.fileEventSeq[meta.imgID]
			}
			authors[it.Author] = meta
		}
		var imgID chat.ID
		var imgSeq uint64
		if it.Kind != TimelineSystem {
			imgID = meta.imgID
			imgSeq = meta.imgSeq
		}

		// Lightweight in-memory attachment state fingerprint (no DB/disk reads).
		var sig uint64 = 14695981039346656037
		const prime uint64 = 1099511628211
		for _, img := range it.Images {
			for _, b := range img.ID {
				sig ^= uint64(b)
				sig *= prime
			}
			sig ^= c.fileEventSeq[img.ID]
			sig *= prime
			sig ^= uint64(int(c.store.FileProgress[img.ID] * 100))
			sig *= prime
		}
		for _, f := range it.Files {
			for _, b := range f.ID {
				sig ^= uint64(b)
				sig *= prime
			}
			sig ^= c.fileEventSeq[f.ID]
			sig *= prime
			prog := f.Progress
			if p, ok := c.store.FileProgress[f.ID]; ok {
				prog = p
			}
			sig ^= uint64(int(prog * 100))
			sig *= prime
		}

		diff := nowUnix - it.Timestamp
		isNow := it.Timestamp > 0 && diff >= 0 && diff < 60
		newStamps[i] = timelineRowStamp{
			id:               it.ID,
			kind:             it.Kind,
			author:           it.Author,
			authorName:       meta.name,
			authorImgID:      imgID,
			authorImgSeq:     imgSeq,
			timestamp:        it.Timestamp,
			textLen:          len(it.Text),
			pending:          it.Pending,
			seen:             it.Seen,
			deliveredCount:   len(it.DeliveredTo),
			undeliverable:    it.Undeliverable,
			readReceiptCount: len(it.ReadReceipts),
			expiresAt:        it.ExpiresAt,
			showDate:         showDate,
			merged:           merged,
			mergedNext:       mergedNext,
			nowDay:           nowDay,
			isNow:            isNow,
			attSig:           sig,
		}
	}
	return newStamps
}

// syncTimelineModel emits minimal GListModel items-changed notifications so
// GtkListView only rebinds changed/appended rows and never rebuilds off-screen items.
func syncTimelineModel(old, cur []timelineRowStamp) {
	oldLen := len(old)
	curLen := len(cur)

	prefix := 0
	for prefix < oldLen && prefix < curLen && old[prefix] == cur[prefix] {
		prefix++
	}
	if prefix == oldLen && prefix == curLen {
		return
	}

	// Same length: rebind modified visible slots in place without emitting
	// items_changed(pos, 1, 1), which avoids GtkListView destroying/recreating
	// the row and flashing the scroll position on delivery/read/progress updates.
	if oldLen == curLen {
		for i := prefix; i < curLen; i++ {
			if old[i] != cur[i] {
				C.bounce_conv_timeline_rebind(C.guint(i))
			}
		}
		return
	}

	// Pure tail append: if every preexisting item kept its ID at the same index
	// (e.g. sending or receiving a new message, where only the previous tail's
	// mergedNext flag changed), rebind modified existing rows in place and emit
	// a pure tail append (removed == 0) so existing rows are never torn down.
	if curLen > oldLen {
		allKept := true
		for i := prefix; i < oldLen; i++ {
			if old[i].id != cur[i].id {
				allKept = false
				break
			}
		}
		if allKept {
			for i := prefix; i < oldLen; i++ {
				if old[i] != cur[i] {
					C.bounce_conv_timeline_rebind(C.guint(i))
				}
			}
			C.bounce_conv_timeline_splice(C.guint(oldLen), 0, C.guint(curLen-oldLen))
			return
		}
	}

	// Pure head prepend: if every preexisting item kept its ID shifted right by
	// added = curLen - oldLen (e.g. LoadThreadHistory prepending an older page),
	// emit a pure prepend (pos=0, removed=0, added) so GtkListView shifts bound
	// rows in place without losing the user's scroll position, then rebind any
	// boundary row whose date-pill or merge flags changed.
	if curLen > oldLen && oldLen > 0 {
		added := curLen - oldLen
		allShifted := true
		for i := 0; i < oldLen; i++ {
			if old[i].id != cur[i+added].id {
				allShifted = false
				break
			}
		}
		if allShifted {
			C.bounce_conv_timeline_prepend(C.guint(added))
			for i := 0; i < oldLen; i++ {
				if old[i] != cur[i+added] {
					C.bounce_conv_timeline_rebind(C.guint(i + added))
				}
			}
			return
		}
	}

	// General splice (deletions or mid-list insertions).
	suffix := 0
	for suffix < oldLen-prefix && suffix < curLen-prefix &&
		old[oldLen-1-suffix] == cur[curLen-1-suffix] {
		suffix++
	}
	removed := oldLen - prefix - suffix
	added := curLen - prefix - suffix
	C.bounce_conv_timeline_splice(C.guint(prefix), C.guint(removed), C.guint(added))
}

// bindTimelineRow populates a single visible GtkListView row on demand.
func (c *controller) bindTimelineRow(pos int, slot *C.GtkWidget) {
	if !c.hasActiveThread || slot == nil {
		return
	}
	key := c.activeThread
	items := c.store.Timelines[key]
	if pos < 0 || pos >= len(items) {
		return
	}

	var activeGroup *chat.Group
	if key.Kind == ThreadGroup {
		activeGroup = c.store.Groups[key.ID]
	}

	now := time.Now()
	selfID := c.store.SelfID()
	isSelf := c.store.IsNoteToSelf(key)
	it := items[pos]

	var a cArena
	defer a.free()

	showDate := pos == 0 || !sameLocalDay(safeUnixTime(items[pos-1].Timestamp), safeUnixTime(it.Timestamp))
	datePill := ""
	if showDate {
		datePill = formatDateSeparator(it.Timestamp, now)
	}
	merged := pos > 0 && canMergeTimelineItems(items[pos-1], it)
	mergedNext := pos+1 < len(items) && canMergeTimelineItems(it, items[pos+1])

	row := (*C.BounceTimelineRowData)(a.calloc(1, unsafe.Sizeof(C.BounceTimelineRowData{})))
	row.id = a.str(it.ID.String())
	row.show_date_pill = boolToC(showDate)
	row.date_pill_text = a.str(datePill)
	row.time_str = a.str(formatMessageTime(it.Timestamp, now))
	row.full_time_str = a.str(formatFullTimestamp(it.Timestamp))

	if it.Kind == TimelineSystem {
		txt := formatSystemUpdate(it.System, selfID, c.store.DisplayName)
		row.is_system = C.TRUE
		row.text_raw = a.str(txt)
		C.bounce_conv_populate_timeline_slot(slot, row)
		return
	}

	isOut := it.Author == selfID && selfID != chat.NilID
	aname := c.store.DisplayName(it.Author)
	if aname == "" {
		aname = i18n.ReadmoreUnknownSender()
	}
	previewText, truncated := truncateMessageText(it.Text)
	markup := formatMessageMarkup(previewText)
	deliv := computeDeliveryState(it, selfID, isSelf)
	delivLbl := deliveryStatusLabel(deliv)
	ar, ag, ab := avatarColorRGB(it.Author)
	aimg := c.latestAvatarBytes(c.authorImagesFor(it.Author, selfID, activeGroup))
	aimgPtr, aimgLen := a.bytes(aimg)

	totalAtt := len(it.Images) + len(it.Files)
	if totalAtt > 0 {
		rawAtts := a.calloc(totalAtt, unsafe.Sizeof(C.BounceAttachmentData{}))
		cAtts := unsafe.Slice((*C.BounceAttachmentData)(rawAtts), totalAtt)
		idx := 0
		for _, img := range it.Images {
			att := &cAtts[idx]
			idx++
			att.id = a.str(img.ID.String())
			att.name = a.str(img.Name)
			att.size_str = a.str(formatFileSize(img.Size))
			att.width = C.int(img.Width)
			att.height = C.int(img.Height)
			att.is_image = C.TRUE
			att.embedded = C.TRUE
			tb := c.getFileBytesCached(img.ID)
			if len(tb) > 0 {
				att.thumb_bytes, att.thumb_len = a.bytes(tb)
				att.downloaded = C.TRUE
			} else if pix, bw, bh := c.getBlurHashCached(img.BlurHash); len(pix) > 0 {
				att.blurhash_rgba, _ = a.bytes(pix)
				att.bh_w = C.int(bw)
				att.bh_h = C.int(bh)
			}
		}
		for _, f := range it.Files {
			att := &cAtts[idx]
			idx++
			att.id = a.str(f.ID.String())
			att.name = a.str(f.Name)
			att.size_str = a.str(formatFileSize(f.Size))
			isVid := isVideoFilename(f.Name)
			att.is_video = boolToC(isVid)
			downloaded := false
			if c.engine != nil {
				att.embedded = boolToC(c.engine.FileEmbedded(f.ID))
				downloaded = c.engine.FileDownloaded(f.ID)
				att.downloaded = boolToC(downloaded)
				att.wanted = boolToC(c.engine.FileWanted(f.ID))
			}
			if isVid && downloaded {
				if tb, tw, th := c.getVideoThumbOrStart(f.ID, f.Size); len(tb) > 0 {
					att.thumb_bytes, att.thumb_len = a.bytes(tb)
					att.width = C.int(tw)
					att.height = C.int(th)
				}
			}
			prog := f.Progress
			if p, ok := c.store.FileProgress[f.ID]; ok {
				prog = p
			}
			att.progress = C.double(prog)
		}
		row.attachments = (*C.BounceAttachmentData)(rawAtts)
		row.attachment_count = C.int(totalAtt)
	}

	row.is_system = C.FALSE
	row.is_outgoing = boolToC(isOut)
	row.merged_with_prev = boolToC(merged)
	row.merged_with_next = boolToC(mergedNext)
	row.author_id = a.str(it.Author.String())
	row.author_name = a.str(aname)
	row.author_initial = a.str(avatarInitial(aname))
	row.author_r = C.uint8_t(ar)
	row.author_g = C.uint8_t(ag)
	row.author_b = C.uint8_t(ab)
	row.author_img = aimgPtr
	row.author_img_len = aimgLen
	row.text_raw = a.str(it.Text)
	row.text_markup = a.str(markup)
	row.truncated = boolToC(truncated)
	row.expires = boolToC(it.ExpiresAt != 0)
	row.delivery = C.BounceDeliveryState(deliv)
	row.delivery_label = a.str(delivLbl)
	row.pending = boolToC(it.Pending)

	C.bounce_conv_populate_timeline_slot(slot, row)
}

func (c *controller) renderPendingAttachments() {
	if len(c.pendingAtts) == 0 {
		C.bounce_conv_set_pending_attachments(nil, nil, 0)
		return
	}
	var a cArena
	defer a.free()
	names := make([]string, len(c.pendingAtts))
	sizes := make([]string, len(c.pendingAtts))
	for i, att := range c.pendingAtts {
		names[i] = att.name
		sizes[i] = formatFileSize(att.size)
	}
	C.bounce_conv_set_pending_attachments(a.strArray(names), a.strArray(sizes), C.int(len(names)))
}

func (c *controller) renderGroupInvite(g *chat.Group) {
	var a cArena
	defer a.free()

	invBy := i18n.GroupInviteGeneric()
	if g.InvitedBy != chat.NilID {
		if name := c.store.DisplayName(g.InvitedBy); name != "" {
			invBy = i18n.GroupInviteBy(name)
		}
	}
	mNames := make([]string, len(g.Users))
	mAdmins := make([]C.gboolean, len(g.Users))
	for i, u := range g.Users {
		name := c.store.DisplayName(u.ID)
		if name == "" {
			name = u.Name
		}
		mNames[i] = name
		mAdmins[i] = boolToC(c.store.IsGroupAdmin(g, u.ID))
	}
	iNames := make([]string, len(g.Invites))
	for i, u := range g.Invites {
		name := c.store.DisplayName(u.ID)
		if name == "" {
			name = u.Name
		}
		iNames[i] = name
	}

	ar, ag, ab := avatarColorRGB(g.ID)
	avPtr, avLen := a.bytes(c.latestAvatarBytes(g.Images))

	C.bounce_conv_show_group_invite(
		a.str(g.ID.String()), a.str(g.Name), a.str(invBy), a.str(avatarInitial(g.Name)),
		C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab), avPtr, avLen,
		a.strArray(mNames), a.boolArray(mAdmins), C.int(len(mNames)),
		a.strArray(iNames), C.int(len(iNames)),
	)
}

// --- Subviews: Contacts, Add Contact, Contact Profile ---

func (c *controller) buildContactRowArray(a *cArena, users []*chat.User, now time.Time) *C.BounceContactRowData {
	if len(users) == 0 {
		return nil
	}
	raw := a.calloc(len(users), unsafe.Sizeof(C.BounceContactRowData{}))
	rows := unsafe.Slice((*C.BounceContactRowData)(raw), len(users))
	for i, u := range users {
		disp := c.store.DisplayName(u.ID)
		ar, ag, ab := avatarColorRGB(u.ID)
		avPtr, avLen := a.bytes(c.latestAvatarBytes(u.Images))
		rows[i] = C.BounceContactRowData{
			id:           a.str(u.ID.String()),
			display_name: a.str(disp),
			self_name:    a.str(u.Name),
			initial:      a.str(avatarInitial(disp)),
			r:            C.uint8_t(ar),
			g:            C.uint8_t(ag),
			b:            C.uint8_t(ab),
			avatar_bytes: avPtr,
			avatar_len:   avLen,
			online:       boolToC(c.store.OnlineUsers[u.ID]),
			muted:        boolToC(isMutedAt(u.State.MutedUntil, now)),
			blocked:      boolToC(u.Blocked),
		}
	}
	return (*C.BounceContactRowData)(raw)
}

func (c *controller) renderContacts() {
	c.currentSubview = "contacts"
	c.subviewTargetID = chat.NilID
	var a cArena
	defer a.free()

	now := time.Now()
	selfUser, active, blocked := c.store.ContactsList(c.contactsSearch)
	aPtr := c.buildContactRowArray(&a, active, now)
	bPtr := c.buildContactRowArray(&a, blocked, now)

	selfID := ""
	if selfUser != nil {
		selfID = selfUser.ID.String()
	}
	C.bounce_contacts_show(
		a.str(c.contactsSearch), boolToC(c.store.DeviceRevoked),
		boolToC(selfUser != nil), a.str(selfID),
		aPtr, C.int(len(active)), bPtr, C.int(len(blocked)),
	)
}

func (c *controller) renderAddContact() {
	if c.store.DeviceRevoked {
		return
	}
	c.currentSubview = "add_contact"
	c.subviewTargetID = chat.NilID
	qrScanMutex.Lock()
	qrScanClaimed = false
	qrScanMutex.Unlock()

	var a cArena
	qrPtr, qrLen := a.bytes(c.addUserQR)
	C.bounce_add_contact_show(a.str(c.addUserCode), qrPtr, qrLen, a.str(c.addUserStatus),
		boolToC(c.addUserBusy), boolToC(c.addUserIsError))
	a.free()

	if c.engine != nil {
		aid := registerAddUserString(func(val string) {
			c.addUserCode = val
			pngBytes, _ := encodeQRPNG(val)
			c.addUserQR = pngBytes
			var ua cArena
			qp, ql := ua.bytes(pngBytes)
			C.bounce_add_contact_update_code(ua.str(val), qp, ql)
			ua.free()
		})
		c.engine.RequestAddUserString(aid)
	}
}

func (c *controller) updateAddContactScanUI() {
	var a cArena
	defer a.free()
	C.bounce_add_contact_update_scan_status(a.str(c.addUserStatus), boolToC(c.addUserBusy), boolToC(c.addUserIsError))
}

func (c *controller) renderContactProfile(userID chat.ID) {
	if c.store.Profile != nil && userID == c.store.Profile.ID {
		return // Unreachable for Note to Self
	}
	u, ok := c.store.Users[userID]
	if !ok {
		c.closeSubview()
		return
	}
	c.currentSubview = "contact_profile"
	c.subviewTargetID = userID
	var a cArena
	defer a.free()
	now := time.Now()

	disp := c.store.DisplayName(u.ID)
	prov := ""
	if strings.TrimSpace(u.Alias) != "" {
		prov = i18n.ContactHeaderAliasFor(u.Name)
	}
	online := c.store.OnlineUsers[u.ID]
	statusText := i18n.ContactOffline()
	if online {
		statusText = i18n.ContactOnline()
	}
	retIdx, customRet := retentionToIndex(u.State.Retention)
	muted, muteSub := formatMuteSubtitle(u.State.MutedUntil, now)
	rrIdx := overrideToIndex(u.State.OverrideReadReceiptSetting, u.State.ReadReceiptsEnabled)
	tiIdx := overrideToIndex(u.State.OverrideTypingIndicatorSetting, u.State.TypingIndicatorsEnabled)
	rrDef := formatOverrideLabel(false, false, c.store.Settings.DefaultSendReadReceipts)
	tiDef := formatOverrideLabel(false, false, c.store.Settings.DefaultSendTypingIndicators)

	common := c.store.GroupsInCommon(u.ID)
	cgIDs := make([]string, len(common))
	cgNames := make([]string, len(common))
	for i, g := range common {
		cgIDs[i] = g.ID.String()
		cgNames[i] = g.Name
	}

	intro := ""
	if u.IntroductionTime > 0 {
		intro = i18n.ContactIntroducedOn(formatDateOnly(u.IntroductionTime))
	}
	ar, ag, ab := avatarColorRGB(u.ID)
	avBytes := c.latestAvatarBytes(u.Images)
	avPtr, avLen := a.bytes(avBytes)

	C.bounce_contact_profile_show(
		a.str(u.ID.String()), a.str(disp), a.str(u.Name), a.str(u.Alias),
		a.str(prov), a.str(statusText),
		boolToC(online), boolToC(u.Blocked), boolToC(u.State.Open),
		a.str(u.Notes), C.int(retIdx), a.str(customRet), boolToC(muted), a.str(muteSub),
		C.int(rrIdx), a.str(rrDef), C.int(tiIdx), a.str(tiDef),
		a.strArray(cgIDs), a.strArray(cgNames), C.int(len(common)), a.str(intro),
		a.str(avatarInitial(disp)), C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab),
		avPtr, avLen, boolToC(len(avBytes) > 0),
	)
}

// --- Subviews: New Group & Group Info ---

func (c *controller) renderNewGroup() {
	c.currentSubview = "new_group"
	c.subviewTargetID = chat.NilID
	var a cArena
	defer a.free()

	now := time.Now()
	_, active, _ := c.store.ContactsList("")
	ptr := c.buildContactRowArray(&a, active, now)
	retIdx, _ := retentionToIndex(c.store.Settings.DefaultGroupRetention)
	if retIdx >= 5 {
		retIdx = 0
	}
	ar, ag, ab := avatarColorRGB(chat.NilID)
	C.bounce_new_group_show(ptr, C.int(len(active)), C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab), C.int(retIdx),
		boolToC(c.store.Settings.NewGroupRestrictUserManagement),
		boolToC(c.store.Settings.NewGroupRestrictGroupEdits),
		boolToC(c.store.Settings.NewGroupRestrictPosting))
}

func (c *controller) renderGroupInfo(groupID chat.ID) {
	g, ok := c.store.Groups[groupID]
	if !ok {
		c.closeSubview()
		return
	}
	c.currentSubview = "group_info"
	c.subviewTargetID = groupID
	var a cArena
	defer a.free()
	now := time.Now()

	selfID := c.store.SelfID()
	isAdmin := c.store.IsGroupAdmin(g, selfID)
	canEdit := c.store.CanEditGroup(g)
	canManage := c.store.CanManageGroupUsers(g)
	noAdmins := len(g.Admins) == 0

	sortedUsers := append([]chat.User(nil), g.Users...)
	sort.SliceStable(sortedUsers, func(i, j int) bool {
		ai := c.store.IsGroupAdmin(g, sortedUsers[i].ID)
		aj := c.store.IsGroupAdmin(g, sortedUsers[j].ID)
		if ai != aj {
			return ai
		}
		return strings.ToLower(c.store.DisplayName(sortedUsers[i].ID)) < strings.ToLower(c.store.DisplayName(sortedUsers[j].ID))
	})

	var mPtr *C.BounceGroupMemberData
	if len(sortedUsers) > 0 {
		raw := a.calloc(len(sortedUsers), unsafe.Sizeof(C.BounceGroupMemberData{}))
		members := unsafe.Slice((*C.BounceGroupMemberData)(raw), len(sortedUsers))
		for i, u := range sortedUsers {
			disp := c.store.DisplayName(u.ID)
			if disp == "" {
				disp = u.Name
			}
			mAdmin := c.store.IsGroupAdmin(g, u.ID)
			mSelf := u.ID == selfID
			ar, ag, ab := avatarColorRGB(u.ID)
			var avBytes []byte
			if mSelf && c.store.Profile != nil {
				avBytes = c.latestAvatarBytes(c.store.Profile.Images)
			} else if full, ok := c.store.Users[u.ID]; ok {
				avBytes = c.latestAvatarBytes(full.Images)
			} else {
				avBytes = c.latestAvatarBytes(u.Images)
			}
			avPtr, avLen := a.bytes(avBytes)
			members[i] = C.BounceGroupMemberData{
				user_id:      a.str(u.ID.String()),
				display_name: a.str(disp),
				initial:      a.str(avatarInitial(disp)),
				r:            C.uint8_t(ar),
				g:            C.uint8_t(ag),
				b:            C.uint8_t(ab),
				avatar_bytes: avPtr,
				avatar_len:   avLen,
				is_admin:     boolToC(mAdmin),
				is_self:      boolToC(mSelf),
				can_promote:  boolToC(!mAdmin && (isAdmin || noAdmins)),
				can_demote:   boolToC(mAdmin && isAdmin),
				can_remove:   boolToC(canManage && !mSelf),
			}
		}
		mPtr = (*C.BounceGroupMemberData)(raw)
	}

	invIDs := make([]string, len(g.Invites))
	invNames := make([]string, len(g.Invites))
	for i, u := range g.Invites {
		invIDs[i] = u.ID.String()
		name := c.store.DisplayName(u.ID)
		if name == "" {
			name = u.Name
		}
		invNames[i] = name
	}

	createdText := ""
	creator := c.store.DisplayName(g.CreatedBy)
	if creator != "" && g.CreatedAt > 0 {
		createdText = i18n.GroupInfoCreatedByOn(creator, formatDateOnly(g.CreatedAt))
	} else if creator != "" {
		createdText = i18n.GroupInfoCreatedBy(creator)
	} else if g.CreatedAt > 0 {
		createdText = i18n.GroupInfoCreatedOn(formatDateOnly(g.CreatedAt))
	}

	muted, muteSub := formatMuteSubtitle(g.MutedUntil, now)
	retIdx, customRet := retentionToIndex(g.Retention)
	rrIdx := overrideToIndex(g.OverrideReadReceiptSetting, g.ReadReceiptsEnabled)
	tiIdx := overrideToIndex(g.OverrideTypingIndicatorSetting, g.TypingIndicatorsEnabled)
	rrDef := formatOverrideLabel(false, false, c.store.Settings.DefaultSendReadReceipts)
	tiDef := formatOverrideLabel(false, false, c.store.Settings.DefaultSendTypingIndicators)

	ar, ag, ab := avatarColorRGB(g.ID)
	avBytes := c.latestAvatarBytes(g.Images)
	avPtr, avLen := a.bytes(avBytes)

	C.bounce_group_info_show(
		a.str(g.ID.String()), a.str(g.Name), a.str(i18n.ConvMemberCount(len(g.Users))), a.str(createdText),
		boolToC(canEdit), boolToC(canManage), boolToC(isAdmin),
		boolToC(muted), a.str(muteSub), C.int(retIdx), a.str(customRet),
		C.int(rrIdx), a.str(rrDef), C.int(tiIdx), a.str(tiDef),
		boolToC(g.RestrictUserManagement), boolToC(g.RestrictGroupEdits), boolToC(g.RestrictPosting),
		mPtr, C.int(len(sortedUsers)),
		a.strArray(invIDs), a.strArray(invNames), C.int(len(invIDs)),
		a.str(avatarInitial(g.Name)), C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab),
		avPtr, avLen, boolToC(len(avBytes) > 0),
	)
}

// --- Subviews: Devices & Link a Device ---

func deviceListenerColumns(a *cArena, d *chat.Device) (fallback string, labels **C.char, addrs **C.char, count C.int) {
	if len(d.Listeners) > 0 && d.Listeners[0].Address != "" {
		fallback = d.Listeners[0].Address
	} else {
		fallback = d.ID.String()
	}
	if len(d.Listeners) == 0 {
		return fallback, nil, nil, 0
	}
	lbls := make([]string, len(d.Listeners))
	vals := make([]string, len(d.Listeners))
	addrLabel := i18n.DevicesAddressLabel()
	for i, l := range d.Listeners {
		lbls[i] = fmt.Sprintf("%s (%s)", addrLabel, l.Network)
		vals[i] = l.Address
	}
	return fallback, a.strArray(lbls), a.strArray(vals), C.int(len(d.Listeners))
}

func (c *controller) renderDevices() {
	if c.store.DeviceRevoked {
		return
	}
	c.currentSubview = "devices"
	c.subviewTargetID = chat.NilID
	var a cArena
	defer a.free()

	now := time.Now()
	devs := c.store.DevicesList()
	var ptr *C.BounceDeviceRowData
	if len(devs) > 0 {
		raw := a.calloc(len(devs), unsafe.Sizeof(C.BounceDeviceRowData{}))
		rows := unsafe.Slice((*C.BounceDeviceRowData)(raw), len(devs))
		for i, d := range devs {
			sub := formatDeviceLastSeen(d.LastSeen, now)
			if d.Local {
				sub = i18n.DevicesThisDevice()
			} else if d.Online {
				sub = i18n.DevicesOnline()
			}
			fallback, lLabels, lAddrs, lCount := deviceListenerColumns(&a, d)
			rows[i] = C.BounceDeviceRowData{
				id:                 a.str(d.ID.String()),
				name:               a.str(d.Name),
				fallback_label:     a.str(fallback),
				listener_labels:    lLabels,
				listener_addresses: lAddrs,
				listener_count:     lCount,
				subtitle:           a.str(sub),
				last_seen_str:      a.str(formatDeviceLastSeen(d.LastSeen, now)),
				created_str:        a.str(formatDateOnly(d.CreatedAt)),
				is_local:           boolToC(d.Local),
				online:             boolToC(d.Online),
				encrypted:          boolToC(d.Encrypted),
			}
		}
		ptr = (*C.BounceDeviceRowData)(raw)
	}
	C.bounce_devices_show(ptr, C.int(len(devs)))
}

func (c *controller) updateOpenEditDeviceModal() {
	rawID := C.bounce_devices_get_edit_id()
	if rawID == nil {
		return
	}
	id, err := chat.ParseID(C.GoString(rawID))
	if err != nil {
		return
	}
	d, ok := c.store.Devices[id]
	if !ok {
		C.bounce_devices_update_edit_modal(C.FALSE, nil, nil, nil, 0, nil, nil)
		return
	}
	var a cArena
	defer a.free()
	now := time.Now()
	_, lLabels, lAddrs, lCount := deviceListenerColumns(&a, d)
	C.bounce_devices_update_edit_modal(
		C.TRUE,
		a.str(d.Name),
		lLabels,
		lAddrs,
		lCount,
		a.str(formatDeviceLastSeen(d.LastSeen, now)),
		a.str(formatDateOnly(d.CreatedAt)),
	)
}

func (c *controller) updateOpenMemberQuickCard(changedUID chat.ID, anyFile bool) {
	rawUID := C.bounce_member_card_get_uid()
	if rawUID == nil {
		return
	}
	uid, err := chat.ParseID(C.GoString(rawUID))
	if err != nil {
		return
	}
	if !anyFile && changedUID != chat.NilID && changedUID != uid {
		return
	}
	name := c.store.DisplayName(uid)
	var imgs []chat.ID
	if u, ok := c.store.Users[uid]; ok {
		imgs = u.Images
	} else if c.store.Profile != nil && c.store.Profile.ID == uid {
		imgs = c.store.Profile.Images
	} else {
		for _, g := range c.store.Groups {
			for _, m := range g.Users {
				if m.ID == uid {
					imgs = m.Images
					break
				}
			}
			if len(imgs) > 0 {
				break
			}
		}
	}
	ar, ag, ab := avatarColorRGB(uid)
	var a cArena
	defer a.free()
	avBytes := c.latestAvatarBytes(imgs)
	avPtr, avLen := a.bytes(avBytes)
	C.bounce_member_card_update(
		a.str(uid.String()), a.str(name), a.str(avatarInitial(name)),
		C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab),
		avPtr, avLen, boolToC(len(avBytes) > 0),
	)
}

func (c *controller) renderLinkDevice() {
	if c.store.DeviceRevoked {
		return
	}
	c.currentSubview = "link_device"
	c.subviewTargetID = chat.NilID
	qrScanMutex.Lock()
	qrScanClaimed = false
	qrScanMutex.Unlock()

	var a cArena
	qrPtr, qrLen := a.bytes(c.syncQR)
	C.bounce_link_device_show(a.str(c.syncCode), qrPtr, qrLen, a.str(c.encStatus),
		boolToC(c.encBusy), boolToC(c.encIsError))
	a.free()

	if c.engine != nil {
		aid := registerSyncString(func(val string) {
			c.syncCode = val
			pngBytes, _ := encodeQRPNG(val)
			c.syncQR = pngBytes
			var ua cArena
			qp, ql := ua.bytes(pngBytes)
			C.bounce_link_device_update_code(ua.str(val), qp, ql)
			ua.free()
		})
		c.engine.RequestSyncString(aid)
	}
}

func (c *controller) updateLinkEncUI() {
	var a cArena
	defer a.free()
	C.bounce_link_device_update_enc_status(a.str(c.encStatus), boolToC(c.encBusy), boolToC(c.encIsError))
}

// --- Subview: Settings ---

func (c *controller) renderSettings() {
	c.currentSubview = "settings"
	c.subviewTargetID = chat.NilID
	var a cArena
	defer a.free()

	profName := ""
	var profID chat.ID
	var avBytes []byte
	if c.store.Profile != nil {
		profName = c.store.Profile.Name
		profID = c.store.Profile.ID
		avBytes = c.latestAvatarBytes(c.store.Profile.Images)
	}
	ar, ag, ab := avatarColorRGB(profID)
	avPtr, avLen := a.bytes(avBytes)

	dmRet, _ := retentionToIndex(c.store.Settings.DefaultDMRetention)
	if dmRet >= 5 {
		dmRet = 0
	}
	grpRet, _ := retentionToIndex(c.store.Settings.DefaultGroupRetention)
	if grpRet >= 5 {
		grpRet = 0
	}

	sec := c.store.SecurityStatus
	secStatus := i18n.SecurityStatusNone()
	switch {
	case sec.KeystoreUsed && sec.PasswordSet:
		secStatus = i18n.SecurityStatusKeystorePassword()
	case sec.KeystoreUsed:
		secStatus = i18n.SecurityStatusKeystore()
	case sec.PasswordSet:
		secStatus = i18n.SecurityStatusPassword()
	}
	canRec := sec.KeystoreUsed || sec.PasswordSet
	secHelp := i18n.SecurityHelpDesktop()
	if !canRec {
		secHelp = i18n.SecurityHelpUnprotected()
	}
	hasRec := sec.RecoveryCodeCreatedAt != 0
	recStatus := i18n.SecurityRecoveryUnavailable()
	if canRec {
		if hasRec {
			recStatus = i18n.SecurityRecoveryCreated(formatDateOnly(sec.RecoveryCodeCreatedAt))
		} else {
			recStatus = i18n.SecurityRecoveryNone()
		}
	}

	themeIdx := 0
	switch c.prefs.ThemeMode {
	case themeLight:
		themeIdx = 1
	case themeDark:
		themeIdx = 2
	}

	labels, tags, selLang := localePickerArrays(c.prefs.Language)
	ver := ""
	if c.engine != nil {
		ver = c.engine.VersionString()
	}

	C.bounce_settings_show(
		a.str(profName), a.str(avatarInitial(profName)),
		C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab), avPtr, avLen,
		C.int(dmRet), C.int(grpRet),
		boolToC(c.store.Settings.DefaultSendReadReceipts),
		boolToC(c.store.Settings.DefaultSendTypingIndicators),
		C.int(c.store.Settings.AutoJoinGroups),
		boolToC(c.store.Settings.NewGroupRestrictUserManagement),
		boolToC(c.store.Settings.NewGroupRestrictGroupEdits),
		boolToC(c.store.Settings.NewGroupRestrictPosting),
		a.str(secStatus), a.str(secHelp),
		boolToC(sec.PasswordSet), boolToC(canRec), a.str(recStatus), boolToC(hasRec),
		C.int(themeIdx),
		a.strArray(labels), a.strArray(tags), C.int(len(labels)), C.int(selLang),
		boolToC(c.prefs.SystemTray && appTray.isActive()), boolToC(c.trayAvailable),
		a.str(ver),
	)
}

type subviewEntry struct {
	name     string
	targetID chat.ID
}

func (c *controller) renderSubview(dest string, targetID chat.ID) {
	if c.store.Profile == nil {
		return
	}
	switch dest {
	case "add_contact":
		c.renderAddContact()
	case "contacts":
		c.renderContacts()
	case "contact_profile":
		c.renderContactProfile(targetID)
	case "new_group":
		c.renderNewGroup()
	case "group_info":
		c.renderGroupInfo(targetID)
	case "devices":
		c.renderDevices()
	case "link_device":
		c.renderLinkDevice()
	case "settings":
		c.renderSettings()
	}
}

func (c *controller) navigateSubview(dest string, targetID chat.ID) {
	if c.store.Profile == nil {
		return
	}
	if c.currentSubview == dest && c.subviewTargetID == targetID {
		c.renderSubview(dest, targetID)
		return
	}
	if c.currentSubview != "" {
		// If navigating back to an entry already on the stack (e.g. group -> contact -> same group),
		// unwind to that entry instead of building a cycle.
		found := -1
		for i, e := range c.subviewStack {
			if e.name == dest && e.targetID == targetID {
				found = i
				break
			}
		}
		if found >= 0 {
			c.subviewStack = c.subviewStack[:found]
		} else {
			c.subviewStack = append(c.subviewStack, subviewEntry{
				name:     c.currentSubview,
				targetID: c.subviewTargetID,
			})
		}
	}
	c.renderSubview(dest, targetID)
}

func (c *controller) subviewBack() {
	for len(c.subviewStack) > 0 {
		prev := c.subviewStack[len(c.subviewStack)-1]
		c.subviewStack = c.subviewStack[:len(c.subviewStack)-1]
		if prev.name == "contact_profile" && c.store.Users[prev.targetID] == nil {
			continue
		}
		if prev.name == "group_info" && c.store.Groups[prev.targetID] == nil {
			continue
		}
		if c.store.DeviceRevoked && (prev.name == "add_contact" || prev.name == "devices" || prev.name == "link_device") {
			continue
		}
		c.renderSubview(prev.name, prev.targetID)
		return
	}
	c.closeSubview()
}

func (c *controller) closeSubview() {
	c.currentSubview = ""
	c.subviewTargetID = chat.NilID
	c.subviewStack = nil
	C.bounce_shell_show_split()
	if c.hasActiveThread && !c.activeShowingInvite {
		C.bounce_conv_focus_composer()
	}
}
