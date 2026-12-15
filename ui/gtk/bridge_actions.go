//go:build (linux && !android) || freebsd || openbsd

package gtk

/*
#include "c_ui.h"
#include <stdlib.h>
*/
import "C"

import (
	"bytes"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

//export goBounceCheckImageBounds
func goBounceCheckImageBounds(data unsafe.Pointer, dataLen C.int) C.int {
	if data == nil || dataLen <= 0 {
		return -1
	}
	raw := C.GoBytes(data, dataLen)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		// Unrecognized by Go decoders (let GTK try if applicable, e.g. SVG/TIFF)
		return 0
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxImageDimension || cfg.Height > maxImageDimension ||
		int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return -1
	}
	return 1
}

//export goBounceDecodeImageRGBA
func goBounceDecodeImageRGBA(data unsafe.Pointer, dataLen C.int, outW *C.int, outH *C.int) unsafe.Pointer {
	if data == nil || dataLen <= 0 {
		return nil
	}
	raw := C.GoBytes(data, dataLen)
	img, _, err := decodeBoundedImage(raw)
	if err != nil {
		return nil
	}
	rgba := imageToRGBA(img)
	w := rgba.Bounds().Dx()
	h := rgba.Bounds().Dy()
	if w <= 0 || h <= 0 || len(rgba.Pix) == 0 {
		return nil
	}
	if outW != nil {
		*outW = C.int(w)
	}
	if outH != nil {
		*outH = C.int(h)
	}
	return C.CBytes(rgba.Pix)
}

//export goBounceTr
func goBounceTr(key *C.char) *C.char {
	return C.CString(translateKey(C.GoString(key)))
}

//export goBounceDrainUI
func goBounceDrainUI() {
	drainUIQueue()
}

//export goBounceGTKReady
func goBounceGTKReady() {
	if app != nil {
		app.onGTKReady()
	}
}

//export goBounceGTKShutdown
func goBounceGTKShutdown() {
	if app != nil {
		app.onGTKShutdown()
	}
}

//export goBounceSetForeground
func goBounceSetForeground(active C.int) {
	if app == nil {
		return
	}
	fg := active != 0
	app.foreground = fg
	if app.engine != nil {
		app.engine.SetForeground(fg)
		if fg {
			app.engine.CurrentDeviceActive()
			app.markVisibleActiveItemsRead()
		}
	}
}

//export goBounceActiveHeartbeat
func goBounceActiveHeartbeat() {
	if app != nil && app.engine != nil && app.foreground {
		app.engine.CurrentDeviceActive()
	}
}

//export goBounceMinuteTick
func goBounceMinuteTick() {
	if app == nil || app.store.Profile == nil {
		return
	}
	app.renderThreads(false)
	if app.currentSubview == "devices" {
		app.renderDevices()
	}
	app.updateOpenEditDeviceModal()
	now := time.Now()
	if app.hasActiveThread && !app.activeShowingInvite {
		ny, nm, nd := now.Date()
		todayKey := ny*10000 + int(nm)*100 + nd
		needsConvRefresh := false
		if app.activeThread.Kind == ThreadGroup {
			if g, ok := app.store.Groups[app.activeThread.ID]; ok && g.MutedUntil > 0 && !isMutedAt(g.MutedUntil, now) {
				needsConvRefresh = true
			}
		} else if u, ok := app.store.Users[app.activeThread.ID]; ok && u.State.MutedUntil > 0 && !isMutedAt(u.State.MutedUntil, now) {
			needsConvRefresh = true
		}
		if !needsConvRefresh && len(app.timelineStamps) > 0 {
			if app.timelineStamps[len(app.timelineStamps)-1].nowDay != todayKey {
				needsConvRefresh = true
			} else {
				for i := len(app.timelineStamps) - 1; i >= 0; i-- {
					if app.timelineStamps[i].isNow {
						needsConvRefresh = true
						break
					}
					if now.Unix()-app.timelineStamps[i].timestamp > 120 {
						break
					}
				}
			}
		}
		if needsConvRefresh {
			app.renderActiveConversation(false)
		}
	}
	if app.currentSubview == "contact_profile" {
		if u, ok := app.store.Users[app.subviewTargetID]; ok && u.State.MutedUntil > 0 && !isMutedAt(u.State.MutedUntil, now) {
			app.renderContactProfile(app.subviewTargetID)
		}
	} else if app.currentSubview == "group_info" {
		if g, ok := app.store.Groups[app.subviewTargetID]; ok && g.MutedUntil > 0 && !isMutedAt(g.MutedUntil, now) {
			app.renderGroupInfo(app.subviewTargetID)
		}
	}
}

//export goBounceWindowSizeChanged
func goBounceWindowSizeChanged(w, h C.int) {
	if app == nil {
		return
	}
	wi, hi := int(w), int(h)
	if wi >= 360 && hi >= 360 && (wi != app.prefs.WindowWidth || hi != app.prefs.WindowHeight) {
		app.prefs.WindowWidth = wi
		app.prefs.WindowHeight = hi
		app.savePrefs()
	}
}

//export goBounceAssetLogo
func goBounceAssetLogo(dark C.int, outLen *C.int) unsafe.Pointer {
	data := loadLogoBytes(dark != 0)
	if len(data) == 0 {
		*outLen = 0
		return nil
	}
	*outLen = C.int(len(data))
	return C.CBytes(data)
}

//export goBounceAssetStatusIcon
func goBounceAssetStatusIcon(nameC *C.char, dark C.int, outLen *C.int) unsafe.Pointer {
	data := loadStatusIconBytes(C.GoString(nameC), dark != 0)
	if len(data) == 0 {
		*outLen = 0
		return nil
	}
	*outLen = C.int(len(data))
	return C.CBytes(data)
}

//export goBounceAssetJumpToBottom
func goBounceAssetJumpToBottom(outLen *C.int) unsafe.Pointer {
	data := loadJumpToBottomBytes()
	if len(data) == 0 {
		*outLen = 0
		return nil
	}
	*outLen = C.int(len(data))
	return C.CBytes(data)
}

//export goBounceAssetAppIcon
func goBounceAssetAppIcon(outLen *C.int) unsafe.Pointer {
	data := loadAppIconBytes()
	if len(data) == 0 {
		*outLen = 0
		return nil
	}
	*outLen = C.int(len(data))
	return C.CBytes(data)
}

//export goBounceGetFileBytes
func goBounceGetFileBytes(fileID *C.char, outLen *C.int) unsafe.Pointer {
	*outLen = 0
	if app == nil {
		return nil
	}
	id, err := chat.ParseID(C.GoString(fileID))
	if err != nil {
		return nil
	}
	data := app.getFileBytesCached(id)
	if len(data) == 0 {
		return nil
	}
	*outLen = C.int(len(data))
	return C.CBytes(data)
}

//export goBounceBlobRead
func goBounceBlobRead(handle C.uint64_t, buf unsafe.Pointer, count C.int) C.int64_t {
	e := getVideoReader(uint64(handle))
	if e == nil || e.sr == nil || count <= 0 {
		return 0
	}
	slice := unsafe.Slice((*byte)(buf), int(count))
	n, err := e.sr.Read(slice)
	if err != nil && err != io.EOF && n == 0 {
		return -1
	}
	return C.int64_t(n)
}

//export goBounceBlobSeek
func goBounceBlobSeek(handle C.uint64_t, offset C.int64_t, whence C.int) C.int64_t {
	e := getVideoReader(uint64(handle))
	if e == nil || e.sr == nil {
		return -1
	}
	pos, err := e.sr.Seek(int64(offset), int(whence))
	if err != nil {
		return -1
	}
	return C.int64_t(pos)
}

//export goBounceBlobClose
func goBounceBlobClose(handle C.uint64_t) {
	closeVideoReader(uint64(handle))
}

//export goBounceCameraQRFrame
func goBounceCameraQRFrame(target C.int, rgb unsafe.Pointer, width, height C.int) {
	if app == nil || rgb == nil || width <= 0 || height <= 0 {
		return
	}
	qrScanMutex.Lock()
	if qrScanClaimed {
		qrScanMutex.Unlock()
		return
	}
	qrScanMutex.Unlock()

	raw := unsafe.Slice((*byte)(rgb), int(width)*int(height)*3)
	text, ok := decodeQRFromRGB(raw, int(width), int(height))
	if !ok {
		return
	}
	qrScanMutex.Lock()
	if qrScanClaimed {
		qrScanMutex.Unlock()
		return
	}
	qrScanClaimed = true
	qrScanMutex.Unlock()

	t := int(target)
	runOnUI(func() {
		C.bounce_camera_stop()
		switch t {
		case C.BOUNCE_CAM_ONBOARDING_SYNC:
			app.submitOnboardingSyncFromInput(text)
		case C.BOUNCE_CAM_ADD_CONTACT:
			app.submitAddContactCode(text)
		case C.BOUNCE_CAM_LINK_ENCRYPTED:
			app.submitLinkEncryptedCode(text)
		}
	})
}

// --- Locked & Recovery Callbacks ---

//export goBounceUnlockSubmit
func goBounceUnlockSubmit(pw *C.char) {
	if app != nil {
		app.openEngine(C.GoString(pw))
	}
}

//export goBounceUnlockForgot
func goBounceUnlockForgot() {
	if app != nil {
		app.lockedBackToUnlock = true
		app.showLockedRecover(i18n.LockRecoverForgotten(), "", true)
	}
}

//export goBounceRecoverSubmit
func goBounceRecoverSubmit(code, newPw *C.char) {
	if app != nil {
		app.recoverInstall(strings.TrimSpace(C.GoString(code)), C.GoString(newPw))
	}
}

//export goBounceRecoverNoCode
func goBounceRecoverNoCode() {
	if app != nil {
		app.showLockedDeadEnd(i18n.LockDeadEndNoCode(), app.lockedBackToUnlock)
	}
}

//export goBounceLockedBack
func goBounceLockedBack() {
	if app != nil && app.lockedBackToUnlock {
		app.showLockedUnlock("")
	}
}

//export goBounceResetInstall
func goBounceResetInstall() {
	if app != nil {
		app.resetInstall()
	}
}

// --- Onboarding Callbacks ---

//export goBounceSetLanguage
func goBounceSetLanguage(tag *C.char) {
	if app != nil {
		app.setLanguage(C.GoString(tag))
	}
}

//export goBounceOnboardingStartCreate
func goBounceOnboardingStartCreate() {
	if app != nil {
		app.renderOnboardingCreate("")
	}
}

//export goBounceOnboardingStartLink
func goBounceOnboardingStartLink() {
	if app != nil {
		app.renderOnboardingLinkStep1()
	}
}

//export goBounceOnboardingBackWelcome
func goBounceOnboardingBackWelcome() {
	if app != nil {
		app.renderOnboardingWelcome()
	}
}

//export goBounceValidateAvatarFile
func goBounceValidateAvatarFile(filePath *C.char) *C.char {
	p := C.GoString(filePath)
	info, err := os.Stat(p)
	if err != nil {
		return C.CString(i18n.ConvInvalidImage())
	}
	if info.Size() > chat.EmbeddedFileLimit {
		return C.CString(i18n.ConvImageTooLarge())
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return C.CString(i18n.ConvInvalidImage())
	}
	if _, _, err := decodeBoundedImage(data); err != nil {
		return C.CString(i18n.ConvInvalidImage())
	}
	return C.CString("")
}

//export goBounceOnboardingCreateProfile
func goBounceOnboardingCreateProfile(nameC, devC, avatarC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	name := strings.TrimSpace(C.GoString(nameC))
	dev := strings.TrimSpace(C.GoString(devC))
	avatarPath := strings.TrimSpace(C.GoString(avatarC))
	if name == "" {
		app.renderOnboardingCreate(i18n.OnboardingNameRequired())
		return
	}
	if utf8.RuneCountInString(name) > chat.MaximumNameLength {
		name = string([]rune(name)[:chat.MaximumNameLength])
	}
	if dev == "" {
		app.renderOnboardingCreate(i18n.OnboardingDeviceNameRequired())
		return
	}
	var imgBytes []byte
	if avatarPath != "" {
		data, err := os.ReadFile(avatarPath)
		if err != nil || int64(len(data)) > chat.EmbeddedFileLimit {
			app.renderOnboardingCreate(i18n.ConvImageTooLarge())
			return
		}
		if _, _, err := decodeBoundedImage(data); err != nil {
			app.renderOnboardingCreate(i18n.ConvInvalidImage())
			return
		}
		imgBytes = data
	}

	aid := registerAction(func(res chat.ActionResult) {
		if !res.OK {
			app.renderOnboardingCreate(i18n.OnboardingProfileFailed())
		}
	})
	app.engine.SetProfile(name, imgBytes, dev, aid)
}

//export goBounceOnboardingLinkStep1Continue
func goBounceOnboardingLinkStep1Continue(devC *C.char) {
	if app == nil {
		return
	}
	dev := strings.TrimSpace(C.GoString(devC))
	if dev == "" {
		dev = app.defaultDeviceName()
	}
	app.onboardingDeviceName = dev
	app.renderOnboardingLinkStep2("")
}

func (c *controller) submitOnboardingSyncFromInput(code string) {
	code = strings.TrimSpace(code)
	if code == "" {
		c.renderOnboardingLinkStep2(i18n.QrInvalidCode())
		return
	}
	c.onboardingSyncCode = code
	c.onboardingAccepted = false
	c.onboardingSyncDone = false
	if c.store.NetworkOnline {
		c.submitOnboardingSyncRequest()
	} else {
		c.renderOnboardingLinkProgress(i18n.OnboardingSyncWaitingNetwork(), "", 0, false, true, false)
	}
}

//export goBounceOnboardingSubmitSyncCode
func goBounceOnboardingSubmitSyncCode(codeC *C.char) {
	if app != nil {
		app.submitOnboardingSyncFromInput(C.GoString(codeC))
	}
}

//export goBounceOnboardingCancelSync
func goBounceOnboardingCancelSync() {
	if app == nil {
		return
	}
	if app.engine != nil {
		app.engine.CancelSyncRequest()
	}
	app.onboardingSyncCode = ""
	app.renderOnboardingLinkStep2("")
}

//export goBounceOnboardingRetrySync
func goBounceOnboardingRetrySync() {
	if app != nil {
		app.onboardingSyncCode = ""
		app.renderOnboardingLinkStep2("")
	}
}

// --- Shell & Navigation Callbacks ---

//export goBounceThreadSearchChanged
func goBounceThreadSearchChanged(q *C.char) {
	if app == nil {
		return
	}
	app.threadSearch = C.GoString(q)
	app.renderThreads(false)
}

//export goBounceOpenDestination
func goBounceOpenDestination(dest *C.char) {
	if app != nil {
		app.navigateSubview(C.GoString(dest), chat.NilID)
	}
}

//export goBounceCloseSubview
func goBounceCloseSubview() {
	if app != nil {
		app.subviewBack()
	}
}

//export goBounceNarrowBack
func goBounceNarrowBack() {
	if app == nil {
		return
	}
	scrollTop := app.store.ScrollToTopLatch != chat.NilID
	app.clearActiveConversation()
	app.renderThreads(scrollTop)
}

//export goBounceOpenThread
func goBounceOpenThread(kind C.int, idC *C.char) {
	if app == nil {
		return
	}
	id, err := chat.ParseID(C.GoString(idC))
	if err != nil {
		return
	}
	app.openThread(ThreadKey{Kind: ThreadKind(kind), ID: id})
}

//export goBounceOpenNotificationThread
func goBounceOpenNotificationThread(idC *C.char) {
	if app == nil || app.store.Profile == nil {
		return
	}
	if key, ok := app.store.ResolveThreadKeyFromString(C.GoString(idC)); ok {
		app.openThread(key)
	}
}

//export goBounceNotificationMarkRead
func goBounceNotificationMarkRead(idC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	if key, ok := app.store.ResolveThreadKeyFromString(C.GoString(idC)); ok {
		if key.Kind == ThreadGroup {
			app.engine.MarkAllGroupMessagesAsRead(key.ID)
		} else {
			app.engine.MarkAllDirectMessagesAsRead(key.ID)
		}
		app.store.MarkThreadReadLocal(key)
		app.renderThreads(false)
	}
}

//export goBounceOpenSecurityRecovery
func goBounceOpenSecurityRecovery() {
	if app != nil {
		app.navigateSubview("settings", chat.NilID)
	}
}

//export goBounceDismissRecoveryBanner
func goBounceDismissRecoveryBanner() {
	if app == nil {
		return
	}
	app.prefs.DismissedRecoveryBanner = true
	app.savePrefs()
	app.renderBanners()
}

//export goBounceThreadContextAction
func goBounceThreadContextAction(kind C.int, idC, actC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	id, err := chat.ParseID(C.GoString(idC))
	if err != nil {
		return
	}
	k := ThreadKind(kind)
	act := C.GoString(actC)
	switch act {
	case "mute":
		cid := C.CString(id.String())
		C.bounce_show_mute_picker(C.BounceThreadKind(k), cid)
		C.free(unsafe.Pointer(cid))
	case "unmute":
		if k == ThreadDM {
			app.engine.SetDMMutedUntil(id, 0, chat.NilID)
		} else {
			app.engine.SetGroupMutedUntil(id, 0, chat.NilID)
		}
	case "clear":
		tag := "clear_dm"
		if k == ThreadGroup {
			tag = "clear_group"
		}
		app.showConfirm(i18n.ConfirmClearHistoryTitle(), i18n.ConfirmClearHistoryBody(),
			i18n.ConvClear(), tag, id.String(), "", true)
	case "hide":
		body := i18n.ConfirmHideBody()
		if app.store.IsNoteToSelf(ThreadKey{Kind: ThreadDM, ID: id}) {
			body = i18n.ConfirmHideNoteToSelfBody()
		}
		app.showConfirm(i18n.ConfirmHideTitle(), body, i18n.ThreadActionHide(), "hide_dm", id.String(), "", false)
	case "block":
		if k == ThreadDM {
			app.showConfirm(i18n.ConfirmBlockUserTitle(), i18n.ConfirmBlockUserBody(),
				i18n.ThreadActionBlockUser(), "block_user", id.String(), "", true)
		} else {
			app.showConfirm(i18n.ConfirmBlockGroupTitle(), i18n.ConfirmBlockGroupBody(),
				i18n.GroupInfoActionBlock(), "block_group", id.String(), "", true)
		}
	case "unblock":
		app.showConfirm(i18n.ContactConfirmUnblockTitle(), i18n.ContactConfirmUnblockBody(),
			i18n.ThreadActionUnblockUser(), "unblock_user", id.String(), "", false)
	case "leave":
		app.showConfirm(i18n.ConfirmLeaveTitle(), i18n.ConfirmLeaveBody(),
			i18n.GroupInfoActionLeave(), "leave_group", id.String(), "", true)
	}
}

//export goBounceApplyMutePreset
func goBounceApplyMutePreset(kind C.int, idC *C.char, presetIdx C.int) {
	if app == nil || app.engine == nil {
		return
	}
	id, err := chat.ParseID(C.GoString(idC))
	if err != nil {
		return
	}
	opts := muteOptions()
	idx := int(presetIdx)
	if idx < 0 || idx >= len(opts) {
		return
	}
	until := opts[idx].Until(time.Now())
	if ThreadKind(kind) == ThreadDM {
		app.engine.SetDMMutedUntil(id, until, chat.NilID)
	} else {
		app.engine.SetGroupMutedUntil(id, until, chat.NilID)
	}
}

//export goBounceToggleOrPickMute
func goBounceToggleOrPickMute(kind C.int, idC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	id, err := chat.ParseID(C.GoString(idC))
	if err != nil {
		return
	}
	now := time.Now()
	if ThreadKind(kind) == ThreadDM {
		if u, ok := app.store.Users[id]; ok && isMutedAt(u.State.MutedUntil, now) {
			app.engine.SetDMMutedUntil(id, 0, chat.NilID)
			return
		}
	} else {
		if g, ok := app.store.Groups[id]; ok && isMutedAt(g.MutedUntil, now) {
			app.engine.SetGroupMutedUntil(id, 0, chat.NilID)
			return
		}
	}
	cid := C.CString(id.String())
	C.bounce_show_mute_picker(C.BounceThreadKind(kind), cid)
	C.free(unsafe.Pointer(cid))
}

//export goBounceConfirmedAction
func goBounceConfirmedAction(tagC, arg1C, arg2C *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	tag := C.GoString(tagC)
	a1 := C.GoString(arg1C)
	a2 := C.GoString(arg2C)
	id1, _ := chat.ParseID(a1)
	id2, _ := chat.ParseID(a2)

	switch tag {
	case "clear_dm":
		app.engine.ClearDMChatHistory(id1, chat.NilID)
	case "clear_group":
		app.engine.ClearGroupChatHistory(id1, chat.NilID)
	case "hide_dm":
		// App-level scope: never cancelled on navigation
		app.engine.SetOpenDM(id1, false, chat.NilID)
		if u, ok := app.store.Users[id1]; ok {
			u.State.Open = false
		}
		if app.hasActiveThread && app.activeThread.Kind == ThreadDM && app.activeThread.ID == id1 {
			app.clearActiveConversation()
		}
		app.renderThreads(false)
	case "block_user":
		app.engine.BlockUser(id1, chat.NilID)
	case "unblock_user":
		app.engine.UnblockUser(id1, chat.NilID)
	case "block_group":
		app.engine.BlockGroup(id1, chat.NilID)
	case "leave_group":
		app.engine.RemoveUserFromGroup(id1, app.store.SelfID(), chat.NilID)
	case "delete_group":
		app.engine.DeleteGroup(id1, chat.NilID)
	case "remove_member":
		app.engine.RemoveUserFromGroup(id1, id2, chat.NilID)
	case "revoke_invite":
		app.engine.RevokeInvite(id1, id2, chat.NilID)
	}
}

// --- Conversation Callbacks ---

//export goBounceOpenActiveThreadInfo
func goBounceOpenActiveThreadInfo() {
	if app == nil || !app.hasActiveThread {
		return
	}
	if app.activeThread.Kind == ThreadDM {
		if app.store.IsNoteToSelf(app.activeThread) {
			return
		}
		app.navigateSubview("contact_profile", app.activeThread.ID)
	} else {
		app.navigateSubview("group_info", app.activeThread.ID)
	}
}

//export goBounceConvHeaderAction
func goBounceConvHeaderAction(actC *C.char) {
	if app == nil || !app.hasActiveThread {
		return
	}
	act := C.GoString(actC)
	if act == "view_info" {
		goBounceOpenActiveThreadInfo()
		return
	}
	if act == "disappearing" && app.activeThread.Kind == ThreadDM {
		curIdx := 0
		if u, ok := app.store.Users[app.activeThread.ID]; ok {
			curIdx, _ = retentionToIndex(u.State.Retention)
		}
		cuid := C.CString(app.activeThread.ID.String())
		C.bounce_show_retention_picker(cuid, C.int(curIdx))
		C.free(unsafe.Pointer(cuid))
		return
	}
	cid := C.CString(app.activeThread.ID.String())
	cact := C.CString(act)
	goBounceThreadContextAction(C.int(app.activeThread.Kind), cid, cact)
	C.free(unsafe.Pointer(cid))
	C.free(unsafe.Pointer(cact))
}

//export goBounceIsAllowedURL
func goBounceIsAllowedURL(uri *C.char) C.int {
	if isAllowedExternalURL(C.GoString(uri)) {
		return 1
	}
	return 0
}

//export goBounceSetScrolledDown
func goBounceSetScrolledDown(atBottom C.int) {
	if app == nil || !app.hasActiveThread {
		return
	}
	app.scrolledDown = atBottom != 0
	if app.engine != nil {
		app.engine.SetScrolledDown(app.activeThread.ID, app.scrolledDown)
	}
	if app.scrolledDown {
		app.markVisibleActiveItemsRead()
	}
}

//export goBounceConvCheckLoadOlder
func goBounceConvCheckLoadOlder(topPos C.guint) {
	if app == nil || !app.hasActiveThread || app.engine == nil {
		return
	}
	if int(topPos) <= chat.DefaultThreadHistoryPageSize {
		app.requestOlderHistory(app.activeThread)
	}
}

//export goBounceFormatCharCount
func goBounceFormatCharCount(current C.int) *C.char {
	return C.CString(i18n.ConvCharacterCount(int(current), chat.MaximumMessageCharacters))
}

//export goBounceFormatRemoveAttachment
func goBounceFormatRemoveAttachment(name *C.char) *C.char {
	return C.CString(i18n.ConvRemoveAttachment(C.GoString(name)))
}

//export goBounceUpdateDraft
func goBounceUpdateDraft(threadID, text *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	id, err := chat.ParseID(C.GoString(threadID))
	if err != nil {
		return
	}
	t := C.GoString(text)
	if strings.TrimSpace(t) != "" {
		app.store.Drafts[id] = t
		app.store.ScrollToTopLatch = id
	} else {
		delete(app.store.Drafts, id)
	}
	app.engine.UpdateDraft(id, t)
	app.renderThreads(false)
}

//export goBounceSendTyping
func goBounceSendTyping() {
	if app == nil || app.engine == nil || !app.hasActiveThread {
		return
	}
	if app.store.IsNoteToSelf(app.activeThread) {
		return
	}
	if app.activeThread.Kind == ThreadGroup {
		app.engine.TypingInGroup(app.activeThread.ID)
	} else {
		app.engine.TypingInDirectMessage(app.activeThread.ID)
	}
}

//export goBounceAddPendingAttachment
func goBounceAddPendingAttachment(pathC *C.char, isPhoto C.int) {
	if app == nil {
		return
	}
	p := C.GoString(pathC)
	info, err := os.Stat(p)
	if err != nil || info.Size() == 0 {
		app.showToast(i18n.ConvAttachmentUnreadableOne(filepath.Base(p)), true)
		return
	}
	if isPhoto != 0 && info.Size() > chat.EmbeddedFileLimit {
		app.showToast(i18n.ConvShareTooLargeOne(filepath.Base(p), chat.EmbeddedFileLimit/(1024*1024)), true)
		return
	}
	app.pendingAtts = append(app.pendingAtts, pendingAttachment{
		path:  p,
		name:  sanitizeFilename(filepath.Base(p)),
		size:  info.Size(),
		image: isPhoto != 0,
	})
	app.renderPendingAttachments()
}

//export goBounceRemovePendingAttachment
func goBounceRemovePendingAttachment(idx C.int) {
	if app == nil {
		return
	}
	i := int(idx)
	if i >= 0 && i < len(app.pendingAtts) {
		app.pendingAtts = append(app.pendingAtts[:i], app.pendingAtts[i+1:]...)
		app.renderPendingAttachments()
	}
}

//export goBounceSendMessage
func goBounceSendMessage(textC *C.char) C.int {
	if app == nil || app.engine == nil || !app.hasActiveThread {
		return 0
	}
	text := strings.TrimSpace(C.GoString(textC))
	atts := append([]pendingAttachment(nil), app.pendingAtts...)
	if text == "" && len(atts) == 0 {
		return 0
	}
	key := app.activeThread
	app.pendingAtts = nil
	delete(app.store.Drafts, key.ID)
	app.store.ScrollToTopLatch = key.ID
	app.renderPendingAttachments()
	app.engine.UpdateDraft(key.ID, "")
	app.forceScrollBottom = true
	C.bounce_conv_scroll_to_bottom()

	actionID := chat.NewID()
	sentDone := make(chan struct{})
	// Show optimistic pending bubble if send takes > 300ms
	go func() {
		select {
		case <-sentDone:
		case <-time.After(300 * time.Millisecond):
			runOnUI(func() {
				select {
				case <-sentDone:
					return
				default:
				}
				for _, it := range app.store.Timelines[key] {
					if it.ActionID == actionID {
						return
					}
				}
				app.store.AddPendingMessage(key, actionID, text, time.Now().Unix())
				if app.hasActiveThread && app.activeThread == key {
					app.forceScrollBottom = true
					app.renderActiveConversation(false)
				}
			})
		}
	}()

	actionMutex.Lock()
	actionCallbacks[actionID] = func(res chat.ActionResult) {
		select {
		case <-sentDone:
		default:
			close(sentDone)
		}
		if !res.OK {
			if k, ok := app.store.RemovePendingMessage(actionID); ok && app.hasActiveThread && app.activeThread == k {
				app.renderActiveConversation(false)
			}
			app.showToast(formatActionError(res.ErrorCode, res.Error), true)
		}
	}
	actionMutex.Unlock()

	go func() {
		var outgoing []chat.OutgoingAttachment
		for _, a := range atts {
			oa, err := prepareOutgoingAttachment(a.path, a.image)
			if err != nil {
				runOnUI(func() {
					app.showToast(i18n.ConvAttachmentUnreadableOne(a.name), true)
				})
				return
			}
			outgoing = append(outgoing, oa)
		}
		if key.Kind == ThreadGroup {
			app.engine.SendGroupMessage(key.ID, text, outgoing, actionID)
		} else {
			app.engine.SendDirectMessage(key.ID, text, outgoing, actionID)
		}
	}()
	return 1
}

//export goBounceOpenExpandedMessage
func goBounceOpenExpandedMessage(msgIDC *C.char) {
	if app == nil || !app.hasActiveThread {
		return
	}
	mid, err := chat.ParseID(C.GoString(msgIDC))
	if err != nil {
		return
	}
	for _, it := range app.store.Timelines[app.activeThread] {
		if it.ID == mid {
			sender := app.store.DisplayName(it.Author)
			if sender == "" {
				sender = i18n.ReadmoreUnknownSender()
			}
			cs := C.CString(sender)
			ct := C.CString(formatFullTimestamp(it.Timestamp))
			cr := C.CString(it.Text)
			cm := C.CString(formatMessageMarkup(it.Text))
			C.bounce_show_expanded_message(cs, ct, cr, cm)
			C.free(unsafe.Pointer(cs))
			C.free(unsafe.Pointer(ct))
			C.free(unsafe.Pointer(cr))
			C.free(unsafe.Pointer(cm))
			return
		}
	}
}

//export goBounceOpenImageViewer
func goBounceOpenImageViewer(msgIDC *C.char, index C.int) {
	if app == nil || !app.hasActiveThread {
		return
	}
	mid, err := chat.ParseID(C.GoString(msgIDC))
	if err != nil {
		return
	}
	for _, it := range app.store.Timelines[app.activeThread] {
		if it.ID == mid && len(it.Images) > 0 {
			var a cArena
			defer a.free()
			ids := make([]string, len(it.Images))
			names := make([]string, len(it.Images))
			for i, img := range it.Images {
				ids[i] = img.ID.String()
				names[i] = img.Name
			}
			C.bounce_show_image_viewer(a.str(i18n.ConvPhoto()), a.strArray(ids), a.strArray(names), C.int(len(ids)), index)
			return
		}
	}
}

//export goBounceOpenUserAvatarViewer
func goBounceOpenUserAvatarViewer(uidC *C.char) {
	if app == nil {
		return
	}
	uid, err := chat.ParseID(C.GoString(uidC))
	if err != nil {
		return
	}
	u, ok := app.store.Users[uid]
	if !ok || len(u.Images) == 0 {
		return
	}
	var a cArena
	defer a.free()
	latest := u.Images[len(u.Images)-1]
	ids := []string{latest.String()}
	names := []string{sanitizeFilename(app.store.DisplayName(uid))}
	C.bounce_show_image_viewer(a.str(app.store.DisplayName(uid)), a.strArray(ids), a.strArray(names), 1, 0)
}

//export goBounceFormatPhotoCount
func goBounceFormatPhotoCount(idx, total C.int) *C.char {
	return C.CString(i18n.ConvPhotoCount(int(idx), int(total)))
}

//export goBounceSuggestedImageName
func goBounceSuggestedImageName(fidC, nameC *C.char) *C.char {
	name := sanitizeFilename(C.GoString(nameC))
	if filepath.Ext(name) != "" {
		return C.CString(name)
	}
	ext := ".png"
	if app != nil {
		if id, err := chat.ParseID(C.GoString(fidC)); err == nil {
			if data := app.getFileBytesCached(id); len(data) > 0 {
				ext = detectImageExtension(data)
			}
		}
	}
	return C.CString(name + ext)
}

//export goBounceOpenVideoPlayer
func goBounceOpenVideoPlayer(fidC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	fid, err := chat.ParseID(C.GoString(fidC))
	if err != nil {
		return
	}
	reader, err := app.engine.OpenFile(fid)
	if err != nil {
		app.showToast(i18n.VideoPlaybackFailed(), true)
		return
	}
	fname := i18n.VideoUntitled()
	var fsize int64
	if app.hasActiveThread {
		for _, it := range app.store.Timelines[app.activeThread] {
			for _, f := range it.Files {
				if f.ID == fid {
					fname = f.Name
					fsize = f.Size
				}
			}
		}
	}
	handle := registerVideoReader(reader)
	cfid := C.CString(fid.String())
	cnm := C.CString(fname)
	C.bounce_show_video_player(cfid, cnm, C.uint64_t(handle), C.int64_t(fsize))
	C.free(unsafe.Pointer(cfid))
	C.free(unsafe.Pointer(cnm))
}

//export goBounceDownloadOrSaveFile
func goBounceDownloadOrSaveFile(fidC, destC *C.char) {
	if app == nil {
		return
	}
	fid, err := chat.ParseID(C.GoString(fidC))
	if err != nil {
		return
	}
	app.saveFileToPath(fid, C.GoString(destC))
}

//export goBounceBindTimelineRow
func goBounceBindTimelineRow(pos C.guint, slot unsafe.Pointer) {
	if app == nil || slot == nil {
		return
	}
	app.bindTimelineRow(int(pos), (*C.GtkWidget)(slot))
}

//export goBounceCancelDownload
func goBounceCancelDownload(fidC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	fid, err := chat.ParseID(C.GoString(fidC))
	if err != nil {
		return
	}
	app.engine.CancelDownload(fid)
	app.bumpFileSeq(fid)
	if app.hasActiveThread {
		app.renderActiveConversation(false)
	}
}

//export goBounceSaveMessageAttachments
func goBounceSaveMessageAttachments(msgIDC, dirC *C.char) {
	if app == nil {
		return
	}
	mid, err := chat.ParseID(C.GoString(msgIDC))
	if err != nil {
		return
	}
	app.saveAllMessageAttachments(mid, C.GoString(dirC))
}

//export goBounceOpenMemberQuickCard
func goBounceOpenMemberQuickCard(uidC *C.char) {
	if app == nil {
		return
	}
	uid, err := chat.ParseID(C.GoString(uidC))
	if err != nil || uid == app.store.SelfID() {
		return
	}
	var a cArena
	defer a.free()
	disp := app.store.DisplayName(uid)
	if disp == "" {
		disp = i18n.ContactUnnamed()
	}
	ar, ag, ab := avatarColorRGB(uid)
	var avBytes []byte
	if u, ok := app.store.Users[uid]; ok {
		avBytes = app.latestAvatarBytes(u.Images)
	}
	avPtr, avLen := a.bytes(avBytes)
	C.bounce_show_member_quick_card(a.str(uid.String()), a.str(disp), a.str(avatarInitial(disp)),
		C.uint8_t(ar), C.uint8_t(ag), C.uint8_t(ab), avPtr, avLen, boolToC(len(avBytes) > 0))
}

//export goBounceAcceptGroupInvite
func goBounceAcceptGroupInvite(gidC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	app.engine.AcceptInvite(gid, chat.NilID)
}

//export goBounceRejectGroupInvite
func goBounceRejectGroupInvite(gidC *C.char, block C.int) {
	if app == nil || app.engine == nil {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	if block != 0 {
		app.engine.BlockGroup(gid, chat.NilID)
	} else {
		app.engine.RejectInvite(gid, chat.NilID)
	}
}

// --- Contacts & Contact Profile Callbacks ---

//export goBounceContactsSearch
func goBounceContactsSearch(qC *C.char) {
	if app == nil {
		return
	}
	app.contactsSearch = C.GoString(qC)
	app.renderContacts()
}

//export goBounceFormatContactDetails
func goBounceFormatContactDetails(name *C.char) *C.char {
	return C.CString(i18n.ContactsDetails(C.GoString(name)))
}

//export goBounceOpenContactProfile
func goBounceOpenContactProfile(uidC *C.char) {
	if app == nil {
		return
	}
	uid, err := chat.ParseID(C.GoString(uidC))
	if err != nil {
		return
	}
	app.navigateSubview("contact_profile", uid)
}

func (c *controller) submitAddContactCode(code string) {
	code = strings.TrimSpace(code)
	if code == "" {
		c.addUserBusy = false
		c.addUserIsError = true
		c.addUserStatus = i18n.QrInvalidCode()
		c.updateAddContactScanUI()
		return
	}
	if c.engine == nil {
		return
	}
	c.addUserBusy = true
	c.addUserIsError = false
	c.addUserStatus = i18n.AddContactSending()
	c.updateAddContactScanUI()
	aid := registerAction(func(res chat.ActionResult) {
		if !res.OK {
			c.addUserBusy = false
			c.addUserIsError = true
			c.addUserStatus = i18n.AddContactFailed(res.Error)
			c.updateAddContactScanUI()
			return
		}
		c.addUserStatus = i18n.AddContactWaitingResponse()
		c.updateAddContactScanUI()
	})
	c.engine.RequestToAddUser(code, aid)
}

//export goBounceAddContactSubmit
func goBounceAddContactSubmit(codeC *C.char) {
	if app != nil {
		app.submitAddContactCode(C.GoString(codeC))
	}
}

//export goBounceAliasUser
func goBounceAliasUser(uidC, aliasC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	uid, err := chat.ParseID(C.GoString(uidC))
	if err != nil {
		return
	}
	app.engine.AliasUser(uid, strings.TrimSpace(C.GoString(aliasC)), chat.NilID)
}

//export goBounceSetUserNotes
func goBounceSetUserNotes(uidC, notesC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	uid, err := chat.ParseID(C.GoString(uidC))
	if err != nil {
		return
	}
	app.engine.SetUserNotes(uid, C.GoString(notesC), chat.NilID)
}

//export goBounceSetDMRetention
func goBounceSetDMRetention(uidC *C.char, idx C.int) {
	if app == nil || app.engine == nil {
		return
	}
	uid, err := chat.ParseID(C.GoString(uidC))
	if err != nil {
		return
	}
	if int(idx) >= 5 {
		return
	}
	app.engine.SetDMRetention(uid, indexToRetentionSeconds(int(idx)), chat.NilID)
}

//export goBounceSetDMPrivacyOverride
func goBounceSetDMPrivacyOverride(uidC *C.char, kind, idx C.int) {
	if app == nil || app.engine == nil {
		return
	}
	uid, err := chat.ParseID(C.GoString(uidC))
	if err != nil {
		return
	}
	override := idx != 0
	enabled := idx == 1
	if kind == 0 {
		app.engine.SetDMReadReceiptSettings(uid, override, enabled, chat.NilID)
	} else {
		app.engine.SetDMTypingIndicatorSettings(uid, override, enabled, chat.NilID)
	}
}

//export goBounceContactDangerAction
func goBounceContactDangerAction(uidC, actC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	uid, err := chat.ParseID(C.GoString(uidC))
	if err != nil {
		return
	}
	act := C.GoString(actC)
	if act == "show" {
		app.engine.SetOpenDM(uid, true, chat.NilID)
		return
	}
	cid := C.CString(uid.String())
	cact := C.CString(act)
	goBounceThreadContextAction(C.BOUNCE_THREAD_DM, cid, cact)
	C.free(unsafe.Pointer(cid))
	C.free(unsafe.Pointer(cact))
}

// --- Groups Callbacks ---

//export goBounceFormatNewGroupSelected
func goBounceFormatNewGroupSelected(count C.int) *C.char {
	return C.CString(i18n.NewGroupSelected(int(count)))
}

//export goBounceCreateGroup
func goBounceCreateGroup(nameC, avatarC, memberIDsC *C.char, retIdx, ru, re, rp C.int) {
	if app == nil || app.engine == nil {
		return
	}
	name := strings.TrimSpace(C.GoString(nameC))
	if name == "" {
		app.showToast(i18n.NewGroupNameRequired(), true)
		return
	}
	var invites []chat.ID
	for _, raw := range strings.Split(C.GoString(memberIDsC), ",") {
		if id, err := chat.ParseID(strings.TrimSpace(raw)); err == nil && id != chat.NilID {
			invites = append(invites, id)
		}
	}
	var imgBytes []byte
	if ap := strings.TrimSpace(C.GoString(avatarC)); ap != "" {
		if data, err := os.ReadFile(ap); err == nil && int64(len(data)) <= chat.EmbeddedFileLimit {
			if _, _, err := decodeBoundedImage(data); err == nil {
				imgBytes = data
			}
		}
	}
	ng := chat.NewGroup{
		Name:                   name,
		Image:                  imgBytes,
		InitialInvites:         invites,
		Retention:              indexToRetentionSeconds(int(retIdx)),
		RestrictUserManagement: ru != 0,
		RestrictGroupEdits:     re != 0,
		RestrictPosting:        rp != 0,
	}
	aid := registerAction(func(res chat.ActionResult) {
		if !res.OK {
			app.showToast(i18n.NewGroupFailed(), true)
		}
	})
	app.engine.CreateGroup(ng, aid)
}

//export goBounceOpenGroupInfo
func goBounceOpenGroupInfo(gidC *C.char) {
	if app == nil {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	app.navigateSubview("group_info", gid)
}

//export goBounceRenameGroup
func goBounceRenameGroup(gidC, nameC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	name := strings.TrimSpace(C.GoString(nameC))
	if name != "" {
		app.engine.RenameGroup(gid, name, chat.NilID)
	}
}

//export goBounceSetGroupImage
func goBounceSetGroupImage(gidC, pathC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	data, err := os.ReadFile(C.GoString(pathC))
	if err != nil || int64(len(data)) > chat.EmbeddedFileLimit {
		app.showToast(i18n.ConvImageTooLarge(), true)
		return
	}
	if _, _, err := decodeBoundedImage(data); err != nil {
		app.showToast(i18n.ConvInvalidImage(), true)
		return
	}
	app.engine.SetGroupImage(gid, data, chat.NilID)
}

//export goBounceSetGroupRetention
func goBounceSetGroupRetention(gidC *C.char, idx C.int) {
	if app == nil || app.engine == nil || int(idx) >= 5 {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	app.engine.SetGroupRetention(gid, indexToRetentionSeconds(int(idx)), chat.NilID)
}

//export goBounceSetGroupPrivacyOverride
func goBounceSetGroupPrivacyOverride(gidC *C.char, kind, idx C.int) {
	if app == nil || app.engine == nil {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	override := idx != 0
	enabled := idx == 1
	if kind == 0 {
		app.engine.SetGroupReadReceiptSettings(gid, override, enabled, chat.NilID)
	} else {
		app.engine.SetGroupTypingIndicatorSettings(gid, override, enabled, chat.NilID)
	}
}

//export goBounceSetGroupPermission
func goBounceSetGroupPermission(gidC *C.char, perm, restricted C.int) {
	if app == nil || app.engine == nil {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	switch int(perm) {
	case 0:
		if restricted != 0 {
			app.engine.RestrictUserManagement(gid, chat.NilID)
		} else {
			app.engine.UnrestrictUserManagement(gid, chat.NilID)
		}
	case 1:
		if restricted != 0 {
			app.engine.RestrictGroupEdits(gid, chat.NilID)
		} else {
			app.engine.UnrestrictGroupEdits(gid, chat.NilID)
		}
	case 2:
		if restricted != 0 {
			app.engine.RestrictPosting(gid, chat.NilID)
		} else {
			app.engine.UnrestrictPosting(gid, chat.NilID)
		}
	}
}

func (c *controller) openGroupInvitePicker(gid chat.ID) {
	g, ok := c.store.Groups[gid]
	if !ok {
		return
	}
	existing := map[chat.ID]bool{}
	for _, u := range g.Users {
		existing[u.ID] = true
	}
	for _, u := range g.Invites {
		existing[u.ID] = true
	}
	_, active, _ := c.store.ContactsList("")
	var candidates []*chat.User
	for _, u := range active {
		if !existing[u.ID] {
			candidates = append(candidates, u)
		}
	}
	var a cArena
	defer a.free()
	ptr := c.buildContactRowArray(&a, candidates, time.Now())
	C.bounce_group_show_invite_picker(a.str(gid.String()), ptr, C.int(len(candidates)))
}

//export goBounceGroupInviteClicked
func goBounceGroupInviteClicked(gidC *C.char) {
	if app == nil {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	if !app.prefs.DismissedHistoryWarning {
		cgid := C.CString(gid.String())
		C.bounce_show_history_warning_dialog(cgid)
		C.free(unsafe.Pointer(cgid))
		return
	}
	app.openGroupInvitePicker(gid)
}

//export goBounceGroupHistoryWarningAccepted
func goBounceGroupHistoryWarningAccepted(gidC *C.char, dontShow C.int) {
	if app == nil {
		return
	}
	if dontShow != 0 {
		app.prefs.DismissedHistoryWarning = true
		app.savePrefs()
	}
	if gid, err := chat.ParseID(C.GoString(gidC)); err == nil {
		app.openGroupInvitePicker(gid)
	}
}

//export goBounceInviteUserToGroup
func goBounceInviteUserToGroup(gidC, uidC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	gid, err1 := chat.ParseID(C.GoString(gidC))
	uid, err2 := chat.ParseID(C.GoString(uidC))
	if err1 != nil || err2 != nil {
		return
	}
	app.engine.InviteUserToGroup(gid, uid, chat.NilID)
}

//export goBounceGroupMemberAction
func goBounceGroupMemberAction(gidC, uidC, actC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	gid, err1 := chat.ParseID(C.GoString(gidC))
	uid, err2 := chat.ParseID(C.GoString(uidC))
	if err1 != nil || err2 != nil {
		return
	}
	act := C.GoString(actC)
	switch act {
	case "promote":
		app.engine.PromoteGroupAdmin(gid, uid, chat.NilID)
	case "demote":
		app.engine.DemoteGroupAdmin(gid, uid, chat.NilID)
	case "remove":
		name := app.store.DisplayName(uid)
		app.showConfirm(i18n.GroupInfoRemoveMemberTitle(name), i18n.GroupInfoRemoveMemberBody(),
			i18n.GroupInfoActionRemove(), "remove_member", gid.String(), uid.String(), true)
	case "revoke":
		name := app.store.DisplayName(uid)
		app.showConfirm(i18n.GroupInfoRevokeTitle(name), i18n.GroupInfoRevokeBody(),
			i18n.GroupInfoActionRevoke(), "revoke_invite", gid.String(), uid.String(), true)
	}
}

//export goBounceGroupDangerAction
func goBounceGroupDangerAction(gidC, actC *C.char) {
	if app == nil {
		return
	}
	gid, err := chat.ParseID(C.GoString(gidC))
	if err != nil {
		return
	}
	act := C.GoString(actC)
	if act == "delete" {
		app.showConfirm(i18n.GroupInfoDeleteTitle(), i18n.GroupInfoDeleteBody(),
			i18n.GroupInfoActionDelete(), "delete_group", gid.String(), "", true)
		return
	}
	cid := C.CString(gid.String())
	cact := C.CString(act)
	goBounceThreadContextAction(C.BOUNCE_THREAD_GROUP, cid, cact)
	C.free(unsafe.Pointer(cid))
	C.free(unsafe.Pointer(cact))
}

// --- Devices Callbacks ---

//export goBounceFormatRevokeDeviceTitle
func goBounceFormatRevokeDeviceTitle(name *C.char) *C.char {
	return C.CString(i18n.DevicesRevokeTitle(C.GoString(name)))
}

//export goBounceFormatUnmanageableBody
func goBounceFormatUnmanageableBody(name *C.char) *C.char {
	return C.CString(i18n.DevicesUnmanageableBody(C.GoString(name)))
}

//export goBounceRenameDevice
func goBounceRenameDevice(idC, nameC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	id, err := chat.ParseID(C.GoString(idC))
	if err != nil {
		return
	}
	name := strings.TrimSpace(C.GoString(nameC))
	if name != "" {
		app.engine.RenameDevice(id, name, chat.NilID)
	}
}

//export goBounceRevokeDevice
func goBounceRevokeDevice(idC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	id, err := chat.ParseID(C.GoString(idC))
	if err != nil {
		return
	}
	app.engine.RevokeDevice(id, chat.NilID)
}

func (c *controller) submitLinkEncryptedCode(code string) {
	code = strings.TrimSpace(code)
	if code == "" {
		c.encBusy = false
		c.encIsError = true
		c.encStatus = i18n.QrInvalidCode()
		c.updateLinkEncUI()
		return
	}
	if c.engine == nil {
		return
	}
	c.encBusy = true
	c.encIsError = false
	c.encStatus = i18n.DevicesEncryptedSending()
	c.updateLinkEncUI()
	aid := registerAction(func(res chat.ActionResult) {
		if !res.OK {
			c.encBusy = false
			c.encIsError = true
			c.encStatus = i18n.DevicesEncryptedFailed()
			c.updateLinkEncUI()
		}
	})
	c.engine.RequestToManageEncryptedDevice(code, aid)
}

//export goBounceLinkEncryptedSubmit
func goBounceLinkEncryptedSubmit(codeC *C.char) {
	if app != nil {
		app.submitLinkEncryptedCode(C.GoString(codeC))
	}
}

// --- Settings & Security Callbacks ---

//export goBounceUpdateProfileName
func goBounceUpdateProfileName(nameC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	name := strings.TrimSpace(C.GoString(nameC))
	if name != "" {
		app.engine.UpdateProfileName(name, chat.NilID)
	}
}

//export goBounceUpdateProfileImage
func goBounceUpdateProfileImage(pathC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	data, err := os.ReadFile(C.GoString(pathC))
	if err != nil || int64(len(data)) > chat.EmbeddedFileLimit {
		app.showToast(i18n.ConvImageTooLarge(), true)
		return
	}
	if _, _, err := decodeBoundedImage(data); err != nil {
		app.showToast(i18n.ConvInvalidImage(), true)
		return
	}
	app.engine.UpdateProfileImage(data, chat.NilID)
}

//export goBounceSetDefaultRetention
func goBounceSetDefaultRetention(kind, idx C.int) {
	if app == nil || app.engine == nil {
		return
	}
	secs := indexToRetentionSeconds(int(idx))
	if kind == 0 {
		app.engine.SetNewDMRetention(secs)
	} else {
		app.engine.SetNewGroupRetention(secs)
	}
}

//export goBounceSetGlobalBoolSetting
func goBounceSetGlobalBoolSetting(which, val C.int) {
	if app == nil || app.engine == nil {
		return
	}
	v := val != 0
	switch int(which) {
	case 0:
		app.engine.SetReadReceiptsByDefault(v)
	case 1:
		app.engine.SetTypingIndicatorsByDefault(v)
	case 2:
		app.engine.SetNewGroupRestrictUserManagement(v)
	case 3:
		app.engine.SetNewGroupRestrictGroupEdits(v)
	case 4:
		app.engine.SetNewGroupRestrictPosting(v)
	}
}

//export goBounceSetAutoJoinGroups
func goBounceSetAutoJoinGroups(val C.int) {
	if app != nil && app.engine != nil {
		app.engine.SetAutoJoinGroups(int(val))
	}
}

//export goBounceSetThemeMode
func goBounceSetThemeMode(idx C.int) {
	if app == nil {
		return
	}
	switch int(idx) {
	case 1:
		app.prefs.ThemeMode = themeLight
	case 2:
		app.prefs.ThemeMode = themeDark
	default:
		app.prefs.ThemeMode = themeSystem
	}
	app.savePrefs()
	app.applyTheme()
}

//export goBounceSetSystemTray
func goBounceSetSystemTray(enabled C.int) {
	if app == nil {
		return
	}
	en := enabled != 0
	app.prefs.SystemTray = en
	app.savePrefs()
	app.enableTray(en)
}

//export goBounceSetPassword
func goBounceSetPassword(curC, newC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	cur := C.GoString(curC)
	nw := C.GoString(newC)
	wasSet := app.store.SecurityStatus.PasswordSet
	wasUnwrapped := !app.store.SecurityStatus.KeystoreUsed && !app.store.SecurityStatus.PasswordSet
	hasRec := app.store.SecurityStatus.RecoveryCodeCreatedAt != 0

	aid := registerAction(func(res chat.ActionResult) {
		if !res.OK {
			msg := formatActionError(res.ErrorCode, res.Error)
			cm := C.CString(msg)
			C.bounce_security_show_action_error(cm)
			C.free(unsafe.Pointer(cm))
			return
		}
		if nw != "" {
			C.bounce_security_show_password_set_dialog(
				boolToC(wasSet),
				boolToC(wasUnwrapped),
				boolToC(!wasSet && !hasRec),
			)
		}
	})
	app.engine.SetPassword(cur, nw, aid)
}

//export goBounceCreateRecoveryCode
func goBounceCreateRecoveryCode(pwC *C.char) {
	if app == nil || app.engine == nil {
		return
	}
	pw := C.GoString(pwC)
	aid := registerRecoveryCode(
		func(code string) {
			cc := C.CString(code)
			C.bounce_security_show_recovery_code_dialog(cc)
			C.free(unsafe.Pointer(cc))
		},
		func(res chat.ActionResult) {
			if !res.OK {
				msg := formatActionError(res.ErrorCode, res.Error)
				cm := C.CString(msg)
				C.bounce_security_show_action_error(cm)
				C.free(unsafe.Pointer(cm))
			}
		},
	)
	app.engine.CreateRecoveryCode(pw, aid)
}
