//go:build (linux && !android) || freebsd || openbsd

package gtk

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	"github.com/godbus/dbus/v5"
)

type memFileReader struct {
	r *bytes.Reader
}

func (m *memFileReader) ReadAt(p []byte, off int64) (int, error) {
	return m.r.ReadAt(p, off)
}

func (m *memFileReader) Size() int64 {
	return m.r.Size()
}

func (m *memFileReader) Close() error {
	return nil
}

// TestGTKSmokeAndAccessibility exercises real GTK4 initialization, theme-safe CSS,
// RTL direction switching, accessible widget construction, and BounceBlobStream
// read/seek/close when a display (such as Xvfb) is available.
func TestGTKSmokeAndAccessibility(t *testing.T) {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		t.Skip("no DISPLAY or WAYLAND_DISPLAY set; run under xvfb-run to exercise GTK4")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	payload := []byte("BOUNCE-ENCRYPTED-STREAM-TEST")
	handle := registerVideoReader(&memFileReader{r: bytes.NewReader(payload)})
	defer closeVideoReader(handle)

	rc := runGTKSmokeTest(handle, int64(len(payload)))
	assert.Equal(t, 0, rc)
}

// TestGTKRenderAllScreensCgoSafe exercises every Go->C renderer with real
// non-empty avatar PNGs, image attachments, BlurHash, contacts, groups,
// devices, and settings to prove zero Go pointers cross inside C structs
// (run with GODEBUG=cgocheck=2 under Xvfb).
func TestGTKRenderAllScreensCgoSafe(t *testing.T) {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		t.Skip("no DISPLAY or WAYLAND_DISPLAY set; run under xvfb-run")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	assert.Equal(t, 0, smokeInitShell())
	defer smokeTeardownShell()

	src := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			src.Set(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	assert.NoError(t, png.Encode(&pngBuf, src))
	imgBytes := pngBuf.Bytes()
	imgInfo, err := computeImageInfo(imgBytes)
	assert.NoError(t, err)

	selfID := chat.NewID()
	aliceID := chat.NewID()
	groupID := chat.NewID()
	avatarID := chat.NewID()
	msgImgID := chat.NewID()
	devID := chat.NewID()

	fileBytesMutex.Lock()
	fileBytesCache[avatarID] = imgBytes
	fileBytesCache[msgImgID] = imgBytes
	fileBytesMutex.Unlock()

	c := &controller{
		store: newStore(),
		prefs: defaultPrefs(),
	}
	prevApp := app
	app = c
	defer func() { app = prevApp }()
	c.store.ApplyInitialState(chat.InitialState{
		NetworkOnline:  true,
		SecurityStatus: chat.SecurityStatus{KeystoreUsed: true},
		Profile:        &chat.User{ID: selfID, Name: "Me", Images: []chat.ID{avatarID}},
		SyncDevices: []chat.Device{
			{ID: devID, Name: "Linux", Listeners: []chat.Listener{{Network: "tor", Address: "abc.onion"}}, Local: true, Online: true, CreatedAt: 1700000000, LastSeen: 1700000100},
		},
		Users: []chat.User{
			{ID: selfID, Name: "Me", Images: []chat.ID{avatarID}, State: chat.DMState{Open: true, LastActivity: 1700000000}},
			{ID: aliceID, Name: "Alice", Alias: "Ali", Images: []chat.ID{avatarID}, State: chat.DMState{Open: true, LastActivity: 1700000100}},
		},
		Groups: []chat.Group{
			{
				ID: groupID, Name: "Team", Images: []chat.ID{avatarID}, AcceptedAt: 1700000000, LastActivity: 1700000200,
				Users:  []chat.User{{ID: selfID, Name: "Me"}, {ID: aliceID, Name: "Alice", Images: []chat.ID{avatarID}}},
				Admins: []chat.ID{selfID},
			},
		},
		DirectMessages: []chat.DirectMessage{
			{
				ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 1700000100, Text: "Hello https://bounce.chat",
				ImageAttachments: []chat.ImageAttachment{{ID: msgImgID, Name: "pic.png", Size: int64(len(imgBytes)), Width: 16, Height: 16, BlurHash: imgInfo.BlurHash}},
			},
		},
	})

	c.renderShellChrome()
	c.renderBanners()
	c.renderThreads(true)
	c.activeThread = ThreadKey{Kind: ThreadDM, ID: aliceID}
	c.hasActiveThread = true
	c.renderActiveConversation(true)
	assert.Equal(t, 1, smokeTimelineModelCount())
	smokeBindTimelineRow(0)
	c.renderActiveConversation(false)
	c.renderContacts()
	c.renderContactProfile(aliceID)
	c.renderNewGroup()
	c.renderGroupInfo(groupID)
	c.renderDevices()
	c.renderSettings()
	c.renderOnboardingWelcome()
	c.closeSubview()

	// Exercise virtualized GtkListView with a large 5,000-message history:
	// initial reset, on-demand row binding, O(1) tail append, in-place delivery update,
	// and mid-list deletion.
	bigKey := ThreadKey{Kind: ThreadDM, ID: aliceID}
	bigItems := make([]TimelineItem, 5000)
	for i := range bigItems {
		author := aliceID
		if i%2 == 0 {
			author = selfID
		}
		bigItems[i] = TimelineItem{
			ID:        chat.NewID(),
			Kind:      TimelineMessage,
			FrameType: chat.TypeDirectMessage,
			Author:    author,
			Timestamp: 1700000000 + int64(i)*30,
			Text:      "Message content in long history",
			Seen:      true,
		}
	}
	c.store.Timelines[bigKey] = bigItems
	c.activeThread = bigKey
	c.hasActiveThread = true
	c.renderActiveConversation(true)
	assert.Equal(t, 5000, smokeTimelineModelCount())
	smokeBindTimelineRow(0)
	smokeBindTimelineRow(2500)
	smokeBindTimelineRow(4999)

	// Append one new message at the tail
	c.store.Timelines[bigKey] = append(c.store.Timelines[bigKey], TimelineItem{
		ID: chat.NewID(), Kind: TimelineMessage, FrameType: chat.TypeDirectMessage,
		Author: selfID, Timestamp: 1700500000, Text: "Tail message", Seen: true,
	})
	c.renderActiveConversation(false)
	assert.Equal(t, 5001, smokeTimelineModelCount())
	smokeBindTimelineRow(5000)

	// In-place update (delivery status change)
	c.store.Timelines[bigKey][5000].DeliveredTo = []chat.ID{aliceID}
	c.renderActiveConversation(false)
	assert.Equal(t, 5001, smokeTimelineModelCount())

	// Mid-list removal
	c.store.Timelines[bigKey] = append(c.store.Timelines[bigKey][:100], c.store.Timelines[bigKey][101:]...)
	c.renderActiveConversation(false)
	assert.Equal(t, 5000, smokeTimelineModelCount())
	smokeBindTimelineRow(100)

	// Verify Android-matching merge mode across a 3-message run, a >5m gap, and a group thread
	grpKey := ThreadKey{Kind: ThreadGroup, ID: groupID}
	c.store.Timelines[grpKey] = []TimelineItem{
		{ID: chat.NewID(), Kind: TimelineMessage, FrameType: chat.TypeGroupMessage, Author: aliceID, Timestamp: 1700000000, Text: "first", Seen: true},
		{ID: chat.NewID(), Kind: TimelineMessage, FrameType: chat.TypeGroupMessage, Author: aliceID, Timestamp: 1700000060, Text: "middle", Seen: true},
		{ID: chat.NewID(), Kind: TimelineMessage, FrameType: chat.TypeGroupMessage, Author: aliceID, Timestamp: 1700000120, Text: "last", Seen: true},
		{ID: chat.NewID(), Kind: TimelineMessage, FrameType: chat.TypeGroupMessage, Author: aliceID, Timestamp: 1700000500, Text: "after 5m gap", Seen: true},
	}
	c.activeThread = grpKey
	c.hasActiveThread = true
	c.renderActiveConversation(true)
	assert.Equal(t, 4, len(c.timelineStamps))
	assert.False(t, c.timelineStamps[0].merged)
	assert.True(t, c.timelineStamps[0].mergedNext)
	assert.True(t, c.timelineStamps[1].merged)
	assert.True(t, c.timelineStamps[1].mergedNext)
	assert.True(t, c.timelineStamps[2].merged)
	assert.False(t, c.timelineStamps[2].mergedNext)
	assert.False(t, c.timelineStamps[3].merged)
	assert.False(t, c.timelineStamps[3].mergedNext)
	for i := 0; i < 4; i++ {
		smokeBindTimelineRow(i)
	}

	// Verify deferred Cairo recording-surface avatar rendering (PNG + JPEG) and
	// wide/narrow banner reparenting.
	avImg := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			avImg.Set(x, y, color.RGBA{R: 220, G: 40, B: 140, A: 255})
		}
	}
	var avPNG bytes.Buffer
	assert.NoError(t, png.Encode(&avPNG, avImg))
	assert.Equal(t, 0, smokeAvatarAndBanners(avPNG.Bytes(), 220, 40, 140))

	var avJPG bytes.Buffer
	assert.NoError(t, jpeg.Encode(&avJPG, avImg, &jpeg.Options{Quality: 95}))
	assert.Equal(t, 0, smokeAvatarAndBanners(avJPG.Bytes(), 220, 40, 140))

	// Verify pending Group Invite transitions cleanly into live Group Conversation on SetGroupState
	invGroupID := chat.NewID()
	invKey := ThreadKey{Kind: ThreadGroup, ID: invGroupID}
	c.store.Groups[invGroupID] = &chat.Group{
		ID:        invGroupID,
		Name:      "Pending Invite",
		InvitedAt: 1700000000,
		Users:     []chat.User{{ID: aliceID, Name: "Alice"}},
	}
	c.openThread(invKey)
	assert.True(t, c.activeShowingInvite)
	assert.False(t, smokeConvHasScaffold())

	c.handleEngineEvent(chat.SetGroupState{
		Group: chat.Group{
			ID:         invGroupID,
			Name:       "Pending Invite",
			InvitedAt:  1700000000,
			AcceptedAt: 1700000100,
			Users:      []chat.User{{ID: selfID, Name: "Me"}, {ID: aliceID, Name: "Alice"}},
		},
	})
	assert.False(t, c.activeShowingInvite)
	assert.True(t, smokeConvHasScaffold())

	// Verify live subview refresh preserves unsaved inline edits (alias & notes)
	c.renderContactProfile(aliceID)
	smokeSubviewSetEditable("cp-alias", "Unsaved Nickname")
	smokeSubviewSetEditable("cp-notes", "Unsaved private note draft")
	c.handleEngineEvent(chat.UserOnline{ID: aliceID})
	assert.Equal(t, "Unsaved Nickname", smokeSubviewGetEditable("cp-alias"))
	assert.Equal(t, "Unsaved private note draft", smokeSubviewGetEditable("cp-notes"))

	// Verify nested subview back-stack (group_info -> contact_profile -> Back -> group_info -> Back -> split)
	// and cycle unwinding (group_info -> contact_profile -> group_info -> Back -> split).
	c.closeSubview()
	c.navigateSubview("group_info", groupID)
	c.navigateSubview("contact_profile", aliceID)
	assert.Equal(t, "contact_profile", c.currentSubview)
	assert.Equal(t, aliceID, c.subviewTargetID)
	c.subviewBack()
	assert.Equal(t, "group_info", c.currentSubview)
	assert.Equal(t, groupID, c.subviewTargetID)
	c.navigateSubview("contact_profile", aliceID)
	c.navigateSubview("group_info", groupID)
	c.subviewBack()
	assert.Equal(t, "", c.currentSubview)

	// Verify open Member Quick Card live-updates when user alias/name changes
	smokeShowMemberCard(aliceID, "Ali")
	assert.Equal(t, "Ali", smokeMemberCardName())
	c.handleEngineEvent(chat.SetUserState{
		User: chat.User{ID: aliceID, Name: "Alice", Alias: "", State: chat.DMState{Open: true}},
	})
	assert.Equal(t, "Alice", smokeMemberCardName())
	c.handleEngineEvent(chat.UpdateUserUpdateName{
		ID: chat.NewID(), User: aliceID, OldName: "Alice", Name: "Alice New", Timestamp: 1700000200,
	})
	assert.Equal(t, "Alice New", smokeMemberCardName())

	// Exercise video thumbnail extraction and video player modal open/close if gst-launch-1.0 is available
	if gstLaunch, err := exec.LookPath("gst-launch-1.0"); err == nil {
		clipPath := filepath.Join(t.TempDir(), "sample.mkv")
		cmd := exec.Command(gstLaunch, "-q",
			"videotestsrc", "num-buffers=10", "pattern=smpte",
			"!", "video/x-raw,width=640,height=360,framerate=10/1",
			"!", "jpegenc",
			"!", "matroskamux",
			"!", "filesink", "location="+clipPath)
		if out, err := cmd.CombinedOutput(); err == nil {
			clipBytes, readErr := os.ReadFile(clipPath)
			assert.NoError(t, readErr)
			jpg, tw, th, ok := smokeExtractVideoThumb(&memFileReader{r: bytes.NewReader(clipBytes)})
			assert.True(t, ok, "expected GStreamer thumbnail extraction to succeed")
			assert.Equal(t, 480, tw)
			assert.Equal(t, 270, th)
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpg))
			assert.NoError(t, err)
			assert.Equal(t, 480, cfg.Width)
			assert.Equal(t, 270, cfg.Height)

			smokeOpenAndCloseVideoPlayer(&memFileReader{r: bytes.NewReader(clipBytes)})
		} else {
			t.Logf("skipping GStreamer sample clip generation: %v (%s)", err, string(out))
		}
	}
}

func TestTrayMenuAndSignatures(t *testing.T) {
	assert.Equal(t, "(ia{sv}av)", dbus.SignatureOf(dbusMenuLayout{}).String())
	assert.Equal(t, "a(ia{sv})", dbus.SignatureOf([]dbusMenuItemProps{}).String())
	assert.Equal(t, "a(isvu)", dbus.SignatureOf([]dbusMenuEvent{}).String())
	assert.Equal(t, "(sa(iiay)ss)", dbus.SignatureOf(sniToolTip{}).String())

	pixmaps := loadTrayIconPixmaps()
	assert.True(t, len(pixmaps) >= 1)
	for _, p := range pixmaps {
		assert.True(t, p.Width > 0 && p.Height > 0)
		assert.Equal(t, int(p.Width*p.Height*4), len(p.Data))
	}

	shows := 0
	quits := 0
	tm := &trayManager{
		revision: 1,
		onShow:   func() { shows++ },
		onQuit:   func() { quits++ },
	}
	item := &sniItem{tm: tm}
	menu := &sniMenu{tm: tm}

	assert.Equal(t, (*dbus.Error)(nil), item.Activate(0, 0))
	assert.Equal(t, 1, shows)

	rev, layout, derr := menu.GetLayout(0, -1, nil)
	assert.Equal(t, (*dbus.Error)(nil), derr)
	assert.Equal(t, uint32(1), rev)
	assert.Equal(t, 2, len(layout.Children))
	showChild, ok := layout.Children[0].Value().(dbusMenuLayout)
	assert.True(t, ok)
	assert.Equal(t, menuItemShow, showChild.ID)
	assert.Equal(t, i18n.TrayShow(), showChild.Properties["label"].Value().(string))
	quitChild, ok := layout.Children[1].Value().(dbusMenuLayout)
	assert.True(t, ok)
	assert.Equal(t, menuItemQuit, quitChild.ID)
	assert.Equal(t, i18n.ActionQuit(), quitChild.Properties["label"].Value().(string))

	assert.Equal(t, (*dbus.Error)(nil), menu.Event(menuItemShow, "clicked", dbus.MakeVariant(""), 0))
	assert.Equal(t, 2, shows)
	assert.Equal(t, (*dbus.Error)(nil), menu.Event(menuItemQuit, "clicked", dbus.MakeVariant(""), 0))
	assert.Equal(t, 1, quits)

	errs, derr := menu.EventGroup([]dbusMenuEvent{
		{ID: menuItemShow, EventID: "clicked", Data: dbus.MakeVariant(""), Timestamp: 1},
		{ID: menuItemQuit, EventID: "clicked", Data: dbus.MakeVariant(""), Timestamp: 2},
	})
	assert.Equal(t, (*dbus.Error)(nil), derr)
	assert.Equal(t, 0, len(errs))
	assert.Equal(t, 3, shows)
	assert.Equal(t, 2, quits)
}
