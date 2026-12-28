package gtk

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

func TestTranslateKeyCoversAllCReferences(t *testing.T) {
	t.Cleanup(func() { _ = i18n.SetLocale("en") })
	assert.NoError(t, i18n.SetLocale("en"))

	files, err := filepath.Glob("c_*.c")
	assert.NoError(t, err)
	assert.True(t, len(files) > 0)

	re := regexp.MustCompile(`bounce_tr\("([^"]+)"\)`)
	seen := map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		assert.NoError(t, err)
		for _, m := range re.FindAllSubmatch(raw, -1) {
			key := string(m[1])
			seen[key] = true
			got := translateKey(key)
			assert.NotEqual(t, "", got, "empty translation for key %q in %s", key, f)
			assert.NotEqual(t, key, got, "unmapped bounce_tr key %q in %s", key, f)
		}
	}
	assert.True(t, len(seen) >= 150)
}

func TestStoreThreadVisibilityAndReopen(t *testing.T) {
	s := newStore()
	selfID := chat.NewID()
	aliceID := chat.NewID()
	bobID := chat.NewID()

	s.ApplyInitialState(chat.InitialState{
		Profile: &chat.User{ID: selfID, Name: "Me"},
		Users: []chat.User{
			{ID: selfID, Name: "Me", State: chat.DMState{Open: true, LastActivity: 100}},
			{ID: aliceID, Name: "Alice", State: chat.DMState{Open: false, LastActivity: 200}},
			{ID: bobID, Name: "Bob", State: chat.DMState{Open: true, LastActivity: 150}},
		},
		DirectMessages: []chat.DirectMessage{
			{ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 200, Text: "cached"},
		},
	})

	// Hidden DM must NOT appear in thread list even when it has cached history.
	rows := s.ThreadList("", time.Now())
	assert.Equal(t, 2, len(rows))
	for _, r := range rows {
		assert.NotEqual(t, aliceID, r.Key.ID)
	}

	// New live message for hidden DM requests reopen.
	eff := s.ApplyEvent(chat.DisplayDirectMessage{
		DirectMessage: chat.DirectMessage{
			ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 300, Text: "hello again",
		},
	})
	assert.Equal(t, []chat.ID{aliceID}, eff.ReopenDM)

	// Non-empty catch-up for hidden DM also requests reopen.
	eff2 := s.ApplyEvent(chat.CatchUpMessages{
		Update: chat.BulkUpdate{
			DirectMessages: map[chat.ID][]chat.DirectMessage{
				aliceID: {{ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 310, Text: "catchup"}},
			},
		},
	})
	assert.Equal(t, []chat.ID{aliceID}, eff2.ReopenDM)
}

func TestStoreThreadSortingNoteToSelfAndNamespaceIsolation(t *testing.T) {
	s := newStore()
	selfID := chat.NewID()
	sharedID := chat.NewID() // Same ID used as both User and Group tests SA2-40 isolation

	s.ApplyInitialState(chat.InitialState{
		Profile: &chat.User{ID: selfID, Name: "Me"},
		Users: []chat.User{
			{ID: selfID, Name: "Me", IntroductionTime: 100, State: chat.DMState{Open: true, LastActivity: 100, LastOpened: 500}},
			{ID: sharedID, Name: "Alice", IntroductionTime: 200, State: chat.DMState{Open: true, LastActivity: 200}},
		},
		Groups: []chat.Group{
			{ID: sharedID, Name: "Team", AcceptedAt: 300, LastActivity: 300},
		},
		Drafts: []chat.Draft{
			{Thread: selfID, Text: "unfinished note"},
		},
	})

	rows := s.ThreadList("", time.Now())
	assert.Equal(t, 3, len(rows))
	// Note to self has draft + LastOpened=500 -> sorts first!
	assert.Equal(t, ThreadKey{Kind: ThreadDM, ID: selfID}, rows[0].Key)
	assert.True(t, rows[0].IsNoteToSelf)
	assert.False(t, rows[0].Online)
	assert.False(t, rows[0].Muted)

	// Group and DM with identical chat.ID coexist cleanly without overwriting each other.
	assert.Equal(t, ThreadKey{Kind: ThreadGroup, ID: sharedID}, rows[1].Key)
	assert.Equal(t, ThreadKey{Kind: ThreadDM, ID: sharedID}, rows[2].Key)
}

func TestStorePendingSendReadSyncAndGroupLifecycle(t *testing.T) {
	s := newStore()
	selfID := chat.NewID()
	aliceID := chat.NewID()
	groupID := chat.NewID()
	encDevID := chat.NewID()

	s.ApplyInitialState(chat.InitialState{
		Profile: &chat.User{ID: selfID, Name: "Me"},
		Users: []chat.User{
			{ID: selfID, Name: "Me", State: chat.DMState{Open: true}},
			{ID: aliceID, Name: "Alice", State: chat.DMState{Open: true}},
		},
		Groups: []chat.Group{
			{ID: groupID, Name: "Project", AcceptedAt: 1, Users: []chat.User{{ID: selfID}, {ID: aliceID}}},
		},
	})

	dmKey := ThreadKey{Kind: ThreadDM, ID: aliceID}
	actionID := chat.NewID()
	s.AddPendingMessage(dmKey, actionID, "sending...", 1000)
	assert.Equal(t, 1, len(s.Timelines[dmKey]))
	assert.True(t, s.Timelines[dmKey][0].Pending)

	// DisplaySentDirectMessage replaces the matching optimistic pending bubble cleanly.
	realID := chat.NewID()
	s.ApplyEvent(chat.DisplaySentDirectMessage{
		DirectMessage: chat.DirectMessage{
			ID: realID, Thread: aliceID, Author: selfID, WrittenAt: 1001, Text: "sending...", Seen: true, ActionID: actionID,
		},
	})
	assert.Equal(t, 1, len(s.Timelines[dmKey]))
	assert.False(t, s.Timelines[dmKey][0].Pending)
	assert.Equal(t, realID, s.Timelines[dmKey][0].ID)

	// Unseen system status events (e.g. retention updates) must not inflate unread counts.
	s.ApplyEvent(chat.UpdateDMRetention{
		ID: chat.NewID(), Thread: aliceID, Actor: aliceID, Timestamp: 1001, Retention: 3600, Seen: false,
	})
	assert.Equal(t, 0, s.unreadCount(dmKey))

	// Incoming unread message updates unread counter; MarkThreadReadLocal clears it immediately.
	s.ApplyEvent(chat.DisplayDirectMessage{
		DirectMessage: chat.DirectMessage{
			ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 1002, Text: "hi", Seen: false,
		},
	})
	assert.Equal(t, 1, s.unreadCount(dmKey))
	s.MarkThreadReadLocal(dmKey)
	assert.Equal(t, 0, s.unreadCount(dmKey))

	// Unmanageable encrypted device deduplicates by ID and clears on Manageable.
	eff1 := s.ApplyEvent(chat.EncryptedDeviceUnmanageable{ID: encDevID})
	assert.Equal(t, encDevID, eff1.UnmanageableDevice)
	eff2 := s.ApplyEvent(chat.EncryptedDeviceUnmanageable{ID: encDevID})
	assert.Equal(t, chat.NilID, eff2.UnmanageableDevice)
	eff3 := s.ApplyEvent(chat.EncryptedDeviceManageable{ID: encDevID})
	assert.Equal(t, encDevID, eff3.ManageableDevice)

	// RemovedFromGroup closes group and produces notice when actor != self.
	remEff := s.ApplyEvent(chat.RemovedFromGroup{Group: groupID, Actor: aliceID})
	assert.Equal(t, groupID, remEff.CloseGroup)
	assert.True(t, remEff.GroupRemovedNotice != nil)
	assert.Equal(t, "Alice", remEff.GroupRemovedNotice.ActorName)
	_, stillExists := s.Groups[groupID]
	assert.False(t, stillExists)
}

func TestStoreRecoveryBannerAndDeviceSorting(t *testing.T) {
	s := newStore()
	localID := chat.NewID()
	onlineID := chat.NewID()
	offlineNewID := chat.NewID()
	offlineOldID := chat.NewID()

	s.ApplyInitialState(chat.InitialState{
		SecurityStatus: chat.SecurityStatus{KeystoreUsed: true, RecoveryCodeCreatedAt: 0},
		Users: []chat.User{
			{ID: chat.NewID(), Name: "Me"},
			{ID: chat.NewID(), Name: "Alice"},
		},
		SyncDevices: []chat.Device{
			{ID: offlineOldID, Name: "Old", LastSeen: 100},
			{ID: onlineID, Name: "Phone", Online: true, LastSeen: 50},
			{ID: offlineNewID, Name: "Tablet", LastSeen: 500},
			{ID: localID, Name: "Laptop", Local: true, Online: true, LastSeen: 10},
		},
	})

	assert.True(t, s.ShouldShowRecoveryBanner(false))
	assert.False(t, s.ShouldShowRecoveryBanner(true))
	s.SecurityStatus.RecoveryCodeCreatedAt = 12345
	assert.False(t, s.ShouldShowRecoveryBanner(false))

	devs := s.DevicesList()
	assert.Equal(t, 4, len(devs))
	assert.Equal(t, localID, devs[0].ID)
	assert.Equal(t, onlineID, devs[1].ID)
	assert.Equal(t, offlineNewID, devs[2].ID)
	assert.Equal(t, offlineOldID, devs[3].ID)
}

func TestFormatSystemUpdatesAcrossLocales(t *testing.T) {
	t.Cleanup(func() { _ = i18n.SetLocale("en") })

	selfID := chat.NewID()
	aliceID := chat.NewID()
	bobID := chat.NewID()
	resolve := func(id chat.ID) string {
		if id == aliceID {
			return "Alice"
		}
		if id == bobID {
			return "Bob"
		}
		return ""
	}

	events := []SystemEvent{
		{Kind: SysRetentionChanged, Actor: aliceID, Retention: 0},
		{Kind: SysRetentionChanged, Actor: aliceID, Retention: 3600},
		{Kind: SysHistoryCleared, Actor: selfID},
		{Kind: SysGroupCreated, Actor: aliceID},
		{Kind: SysGroupRenamed, Actor: aliceID, Text: "New Name"},
		{Kind: SysUserInvited, Actor: aliceID, Target: bobID},
		{Kind: SysUserRemoved, Actor: aliceID, Target: bobID},
		{Kind: SysUserRemoved, Actor: bobID, Target: bobID},
		{Kind: SysInviteRevoked, Actor: aliceID, Target: bobID},
		{Kind: SysInviteAccepted, Actor: bobID},
		{Kind: SysInviteRejected, Actor: bobID},
		{Kind: SysAdminPromoted, Actor: aliceID, Target: bobID},
		{Kind: SysAdminDemoted, Actor: aliceID, Target: bobID},
		{Kind: SysUserMgmtRestricted, Actor: aliceID},
		{Kind: SysUserMgmtUnrestricted, Actor: aliceID},
		{Kind: SysGroupEditsRestricted, Actor: aliceID},
		{Kind: SysGroupEditsUnrestricted, Actor: aliceID},
		{Kind: SysPostingRestricted, Actor: aliceID},
		{Kind: SysPostingUnrestricted, Actor: aliceID},
		{Kind: SysUserBlockedGroup, Actor: bobID},
		{Kind: SysGroupImageChanged, Actor: aliceID},
		{Kind: SysUserNameChanged, Actor: aliceID, OldText: "Old", Text: "Alice"},
		{Kind: SysUserNameChanged, Actor: selfID, Text: "MeNew"},
		{Kind: SysUserImageChanged, Actor: aliceID},
		{Kind: SysUserImageChanged, Actor: selfID},
	}

	for _, loc := range []string{"en", "ar", "ru"} {
		assert.NoError(t, i18n.SetLocale(loc))
		for _, ev := range events {
			out := formatSystemUpdate(ev, selfID, resolve)
			assert.True(t, strings.TrimSpace(out) != "", "locale %s kind %d produced empty string", loc, ev.Kind)
			assert.False(t, strings.Contains(out, "{"), "locale %s kind %d has unresolved placeholder: %s", loc, ev.Kind, out)
		}
	}

	assert.True(t, isRTLLocale("ar"))
	assert.True(t, isRTLLocale("fa"))
	assert.True(t, isRTLLocale("he"))
	assert.False(t, isRTLLocale("en"))
	assert.False(t, isRTLLocale("ru"))
}

func TestSecurityGuards(t *testing.T) {
	// SA2-49: URL allow-list rejects non-http/https schemes and escapes HTML.
	assert.True(t, isAllowedExternalURL("https://bounce.chat/docs"))
	assert.True(t, isAllowedExternalURL("http://example.com"))
	assert.False(t, isAllowedExternalURL("javascript:alert(1)"))
	assert.False(t, isAllowedExternalURL("file:///etc/passwd"))
	assert.False(t, isAllowedExternalURL("ftp://example.com/a"))

	markup := formatMessageMarkup("Check https://bounce.chat & <script> + javascript:alert(1)")
	assert.True(t, strings.Contains(markup, `<a href="https://bounce.chat">https://bounce.chat</a>`))
	assert.True(t, strings.Contains(markup, `&lt;script&gt;`))
	assert.False(t, strings.Contains(markup, `<a href="javascript:`))

	// Bare domains, balanced parentheses (Wikipedia), query/fragment, uppercase, hyphens, and false-positive guards.
	assert.Equal(t,
		`See <a href="https://example.com">example.com</a>.`,
		formatMessageMarkup("See example.com."))
	assert.Equal(t,
		`<a href="https://Example.com/Path?a=1&amp;b=2#top">Example.com/Path?a=1&amp;b=2#top</a>`,
		formatMessageMarkup("Example.com/Path?a=1&b=2#top"))
	assert.Equal(t,
		`<a href="https://my-site.co.uk:8443/test">my-site.co.uk:8443/test</a> and <a href="https://w3.org">w3.org</a>`,
		formatMessageMarkup("my-site.co.uk:8443/test and w3.org"))
	assert.Equal(t,
		`<a href="https://en.wikipedia.org/wiki/Go_(programming_language)">https://en.wikipedia.org/wiki/Go_(programming_language)</a>`,
		formatMessageMarkup("https://en.wikipedia.org/wiki/Go_(programming_language)"))
	assert.Equal(t,
		`(see <a href="https://en.wikipedia.org/wiki/Go_(programming_language)">https://en.wikipedia.org/wiki/Go_(programming_language)</a>).`,
		formatMessageMarkup("(see https://en.wikipedia.org/wiki/Go_(programming_language))."))
	assert.Equal(t,
		`(see <a href="https://en.wikipedia.org/wiki/Go_(programming_language)">en.wikipedia.org/wiki/Go_(programming_language)</a>)!`,
		formatMessageMarkup("(see en.wikipedia.org/wiki/Go_(programming_language))!"))
	assert.Equal(t,
		`<a href="https://example.onion/chat">example.onion/chat</a>`,
		formatMessageMarkup("example.onion/chat"))
	assert.Equal(t,
		`<a href="http://127.0.0.1:8080/a//b">http://127.0.0.1:8080/a//b</a> <a href="http://localhost:3000">http://localhost:3000</a>`,
		formatMessageMarkup("http://127.0.0.1:8080/a//b http://localhost:3000"))

	// Non-URLs and disallowed schemes must remain plain text.
	for _, plain := range []string{
		"alice@example.com",
		"bob.co@company.com",
		"file:///etc/passwd",
		"javascript://alert(1)",
		"smb://server/share",
		"ftp://example.com/file",
		"ssh://git.example.com/repo",
		"error:404",
		"done.now",
		"main.go",
		"archive.zip",
		"clip.mov",
		"foo_bar.com",
		"foo.bar.baz",
		"example.com:99999",
	} {
		got := formatMessageMarkup(plain)
		assert.False(t, strings.Contains(got, "<a href="), "expected %q not to linkify, got %q", plain, got)
	}

	// SA2-03: Filename traversal & control char sanitization.
	assert.Equal(t, "passwd", sanitizeFilename("../../etc/passwd"))
	assert.Equal(t, "evil.exe", sanitizeFilename(`C:\Users\..\..\evil.exe`))
	assert.Equal(t, "attachment", sanitizeFilename("..."))
	assert.Equal(t, "hello.txt", sanitizeFilename("he\x00ll\no.txt"))

	// SA2-04: Out-of-range timestamps never panic.
	now := time.Unix(1700000000, 0)
	_ = formatRelativeTime(-999999999999, now)
	_ = formatRelativeTime(math.MaxInt64, now)
	_ = formatDateSeparator(math.MinInt64, now)
	_ = formatDateSeparator(math.MaxInt64, now)
	_ = formatMessageTime(math.MinInt64, now)
	_ = formatMessageTime(math.MaxInt64, now)
	_ = formatFullTimestamp(math.MaxInt64)

	// Bubble timestamps match Fyne's calendar-day date buckets.
	ref := time.Date(2026, time.March, 10, 15, 4, 0, 0, time.UTC)
	at := func(d time.Duration) int64 { return ref.Add(d).Unix() }
	assert.Equal(t, i18n.TimeNow(), formatMessageTime(at(-30*time.Second), ref))
	assert.Equal(t, "1:04 PM", formatMessageTime(at(-2*time.Hour), ref))
	assert.Equal(t, "Mon 4:04 PM", formatMessageTime(at(-23*time.Hour), ref))
	assert.Equal(t, "Wed 3:04 PM", formatMessageTime(at(-6*24*time.Hour), ref))
	assert.Equal(t, "Mar 2, 3:04 PM", formatMessageTime(at(-8*24*time.Hour), ref))
	assert.Equal(t, "Mar 10, 2025 3:04 PM", formatMessageTime(at(-365*24*time.Hour), ref))
	assert.Equal(t, "Wed 3:04 PM", formatMessageTime(at(24*time.Hour), ref))
	assert.Equal(t, "Mar 20, 3:04 PM", formatMessageTime(at(10*24*time.Hour), ref))
	assert.Equal(t, "Jan 5, 2027 3:04 PM", formatMessageTime(at(301*24*time.Hour), ref))

	// SA2-02: Oversized PNG header is rejected before allocating pixels.
	hugePNG := makeFakePNGHeader(20000, 20000)
	_, _, err := decodeBoundedImage(hugePNG)
	assert.Equal(t, ErrImageTooLargeToDecode, err)
}

func makeFakePNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // RGBA
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], 13)
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr)
	crc := crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr...))
	binary.BigEndian.PutUint32(lenBuf[:], crc)
	buf.Write(lenBuf[:])
	return buf.Bytes()
}

func TestMediaAndPrefs(t *testing.T) {
	// QR encode -> decode round-trip
	const payload = "tor://abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuv:secret123"
	qrPNG, err := encodeQRPNG(payload)
	assert.NoError(t, err)
	assert.Equal(t, ".png", detectImageExtension(qrPNG))

	img, _, err := decodeBoundedImage(qrPNG)
	assert.NoError(t, err)
	rgba := imageToRGBA(img)
	w, h := rgba.Bounds().Dx(), rgba.Bounds().Dy()
	rgb := make([]byte, w*h*3)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			si := y*rgba.Stride + x*4
			di := (y*w + x) * 3
			rgb[di+0] = rgba.Pix[si+0]
			rgb[di+1] = rgba.Pix[si+1]
			rgb[di+2] = rgba.Pix[si+2]
		}
	}
	decoded, ok := decodeQRFromRGB(rgb, w, h)
	assert.True(t, ok)
	assert.Equal(t, payload, decoded)

	// BlurHash + circular avatar PNG
	src := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			src.Set(x, y, color.RGBA{R: 50, G: 130, B: 210, A: 255})
		}
	}
	var pbuf bytes.Buffer
	assert.NoError(t, png.Encode(&pbuf, src))
	info, err := computeImageInfo(pbuf.Bytes())
	assert.NoError(t, err)
	assert.Equal(t, 16, info.Width)
	assert.True(t, info.BlurHash != "")

	pix, bw, bh, err := decodeBlurHashRGBA(info.BlurHash, 16, 16)
	assert.NoError(t, err)
	assert.Equal(t, bw*bh*4, len(pix))

	circ, err := renderCircularAvatarPNG(pbuf.Bytes(), 48)
	assert.NoError(t, err)
	assert.Equal(t, ".png", detectImageExtension(circ))

	// Prefs round-trip
	tmp := filepath.Join(t.TempDir(), "gtk-prefs.json")
	in := Prefs{
		ThemeMode:               themeDark,
		Language:                "fr",
		SystemTray:              true,
		WindowWidth:             1100,
		WindowHeight:            800,
		DismissedHistoryWarning: true,
		DismissedRecoveryBanner: true,
	}
	assert.NoError(t, savePrefsTo(tmp, in))
	got := loadPrefsFrom(tmp)
	assert.Equal(t, in, got)
}

func TestStoreLiveUpdateRouting(t *testing.T) {
	s := newStore()
	selfID := chat.NewID()
	aliceID := chat.NewID()
	bobID := chat.NewID()
	groupID := chat.NewID()

	s.ApplyEvent(chat.InitialState{
		Profile: &chat.User{ID: selfID, Name: "Me"},
		Users: []chat.User{
			{ID: selfID, Name: "Me", State: chat.DMState{Open: true}},
			{ID: aliceID, Name: "Alice", State: chat.DMState{Open: true}},
			{ID: bobID, Name: "Bob", State: chat.DMState{Open: true}},
		},
		Groups: []chat.Group{
			{
				ID:         groupID,
				Name:       "Team",
				AcceptedAt: 100,
				Users:      []chat.User{{ID: selfID, Name: "Me"}, {ID: aliceID, Name: "Alice"}},
			},
		},
	})

	// 1. CatchUpMessages affecting multiple DMs and a Group marks EVERY affected thread.
	eff := s.ApplyEvent(chat.CatchUpMessages{
		Update: chat.BulkUpdate{
			DirectMessages: map[chat.ID][]chat.DirectMessage{
				aliceID: {{ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 200, Text: "hi"}},
				bobID:   {{ID: chat.NewID(), Thread: bobID, Author: bobID, WrittenAt: 201, Text: "yo"}},
			},
			GroupMessages: map[chat.ID][]chat.GroupMessage{
				groupID: {{ID: chat.NewID(), Thread: groupID, Author: aliceID, WrittenAt: 202, Text: "group catchup"}},
			},
		},
	})
	assert.True(t, eff.RefreshThreads)
	assert.True(t, eff.affectsDM(aliceID))
	assert.True(t, eff.affectsDM(bobID))
	assert.True(t, eff.affectsGroup(groupID))

	// 2. Member name/state update targets both their DM and shared groups (and RefreshUserID).
	eff = s.ApplyEvent(chat.UpdateUserUpdateName{
		ID: chat.NewID(), User: aliceID, OldName: "Alice", Name: "Alicia", Timestamp: 300,
	})
	assert.Equal(t, aliceID, eff.RefreshUserID)
	assert.True(t, eff.affectsDM(aliceID))
	assert.True(t, eff.affectsGroup(groupID))
	assert.False(t, eff.affectsDM(bobID))

	// 3. Group state changes set RefreshGroupsChanged so Contact Profile "Groups in Common" refreshes.
	eff = s.ApplyEvent(chat.SetGroupState{
		Group: chat.Group{ID: groupID, Name: "Team Renamed", AcceptedAt: 100, Users: []chat.User{{ID: selfID}, {ID: aliceID}}},
	})
	assert.True(t, eff.RefreshGroupsChanged)
	assert.True(t, eff.affectsGroup(groupID))
}

func TestStoreTimelineIndexAndDirtyFlags(t *testing.T) {
	s := newStore()
	selfID := chat.NewID()
	aliceID := chat.NewID()
	groupID := chat.NewID()
	msg1ID := chat.NewID()
	msg2ID := chat.NewID()
	msgEarlyID := chat.NewID()
	nameUpdID := chat.NewID()

	s.ApplyEvent(chat.InitialState{
		Profile: &chat.User{ID: selfID, Name: "Me"},
		Users: []chat.User{
			{ID: selfID, Name: "Me", State: chat.DMState{Open: true}},
			{ID: aliceID, Name: "Alice", State: chat.DMState{Open: true}},
		},
		Groups: []chat.Group{
			{
				ID:         groupID,
				Name:       "Team",
				AcceptedAt: 100,
				Users:      []chat.User{{ID: selfID, Name: "Me"}, {ID: aliceID, Name: "Alice"}},
			},
		},
		DirectMessages: []chat.DirectMessage{
			{ID: msg1ID, Thread: aliceID, Author: selfID, WrittenAt: 200, Text: "first"},
			{ID: msg2ID, Thread: aliceID, Author: selfID, WrittenAt: 300, Text: "second"},
		},
	})

	// Out-of-order insert keeps timeline sorted and index accurate.
	s.ApplyEvent(chat.DisplayDirectMessage{
		DirectMessage: chat.DirectMessage{ID: msgEarlyID, Thread: aliceID, Author: aliceID, WrittenAt: 150, Text: "earliest"},
	})
	dmKey := ThreadKey{Kind: ThreadDM, ID: aliceID}
	assert.Equal(t, 3, len(s.Timelines[dmKey]))
	assert.Equal(t, msgEarlyID, s.Timelines[dmKey][0].ID)
	assert.Equal(t, msg1ID, s.Timelines[dmKey][1].ID)
	assert.Equal(t, msg2ID, s.Timelines[dmKey][2].ID)

	// Non-latest MessageDelivered marks conversation dirty but NOT RefreshThreads.
	eff := s.ApplyEvent(chat.MessageDelivered{MessageID: msg1ID, UserID: aliceID})
	assert.True(t, eff.affectsDM(aliceID))
	assert.False(t, eff.RefreshThreads)

	// Duplicate MessageDelivered is a complete no-op (no dirty flags).
	eff = s.ApplyEvent(chat.MessageDelivered{MessageID: msg1ID, UserID: aliceID})
	assert.False(t, eff.affectsDM(aliceID))
	assert.False(t, eff.RefreshThreads)

	// Latest-message MessageDelivered marks BOTH conversation and RefreshThreads dirty.
	eff = s.ApplyEvent(chat.MessageDelivered{MessageID: msg2ID, UserID: aliceID})
	assert.True(t, eff.affectsDM(aliceID))
	assert.True(t, eff.RefreshThreads)

	// Non-latest ReadReceipt does not dirty threads; latest does; duplicate is a no-op.
	eff = s.ApplyEvent(chat.ReceivedReadReceipt{ReadReceipt: chat.ReadReceipt{Target: msg1ID, Actor: aliceID}})
	assert.True(t, eff.affectsDM(aliceID))
	assert.False(t, eff.RefreshThreads)
	eff = s.ApplyEvent(chat.ReceivedReadReceipt{ReadReceipt: chat.ReadReceipt{Target: msg1ID, Actor: aliceID}})
	assert.False(t, eff.affectsDM(aliceID))
	assert.False(t, eff.RefreshThreads)
	eff = s.ApplyEvent(chat.ReceivedReadReceipt{ReadReceipt: chat.ReadReceipt{Target: msg2ID, Actor: aliceID}})
	assert.True(t, eff.affectsDM(aliceID))
	assert.True(t, eff.RefreshThreads)

	// Pending message replacement and removal stay indexed properly.
	actID := chat.NewID()
	s.AddPendingMessage(dmKey, actID, "optimistic", 350)
	realID := chat.NewID()
	s.ApplyEvent(chat.DisplaySentDirectMessage{
		DirectMessage: chat.DirectMessage{ID: realID, Thread: aliceID, Author: selfID, WrittenAt: 350, Text: "optimistic", ActionID: actID},
	})
	eff = s.ApplyEvent(chat.MessageDelivered{MessageID: realID, UserID: selfID})
	assert.True(t, eff.affectsDM(aliceID))
	assert.True(t, eff.RefreshThreads)

	// Multi-thread UpdateUser item deleted from both DM and Group via DeleteItem.
	s.ApplyEvent(chat.UpdateUserUpdateName{
		ID: nameUpdID, User: aliceID, OldName: "Alice", Name: "Alicia", Timestamp: 400,
	})
	eff = s.ApplyEvent(chat.DeleteItem{ID: nameUpdID})
	assert.True(t, eff.affectsDM(aliceID))
	assert.True(t, eff.affectsGroup(groupID))
	assert.True(t, eff.RefreshThreads)

	// Single-thread DeleteItem reindexes remaining items so subsequent MessageDelivered still hits O(1).
	eff = s.ApplyEvent(chat.DeleteItem{ID: msgEarlyID})
	assert.True(t, eff.affectsDM(aliceID))
	eff = s.ApplyEvent(chat.MessageDelivered{MessageID: msg2ID, UserID: selfID})
	assert.True(t, eff.affectsDM(aliceID))
	assert.False(t, eff.RefreshThreads)

	// Thread row timestamp comes from the newest timeline item rather than a bumped LastActivity,
	// empty DMs prefer IntroductionTime over LastActivity, empty groups prefer AcceptedAt/InvitedAt/CreatedAt,
	// and CatchUpMessages during InitialSync must not reopen closed DMs.
	bobID := chat.NewID()
	carolID := chat.NewID()
	emptyGroupID := chat.NewID()
	s.Users[bobID] = &chat.User{ID: bobID, Name: "Bob", State: chat.DMState{Open: false, LastActivity: 9999}}
	s.Users[carolID] = &chat.User{ID: carolID, Name: "Carol", IntroductionTime: 123, State: chat.DMState{Open: true, LastActivity: 9999}}
	s.Groups[emptyGroupID] = &chat.Group{ID: emptyGroupID, Name: "EmptyGroup", CreatedAt: 200, AcceptedAt: 250, LastActivity: 9999}
	s.Users[aliceID].State.LastActivity = 9999
	rows := s.ThreadList("", time.Unix(10000, 0))
	for _, r := range rows {
		switch r.Key {
		case dmKey:
			assert.Equal(t, int64(350), r.Timestamp)
		case ThreadKey{Kind: ThreadDM, ID: carolID}:
			assert.Equal(t, int64(123), r.Timestamp)
		case ThreadKey{Kind: ThreadGroup, ID: emptyGroupID}:
			assert.Equal(t, int64(250), r.Timestamp)
		}
	}
	eff = s.ApplyEvent(chat.CatchUpMessages{
		InitialSync: true,
		Update: chat.BulkUpdate{
			DirectMessages: map[chat.ID][]chat.DirectMessage{
				bobID: {{ID: chat.NewID(), Thread: bobID, Author: bobID, WrittenAt: 100, Text: "old"}},
			},
		},
	})
	assert.Equal(t, 0, len(eff.ReopenDM))
}

func TestStoreWindowedHistoryAndUnloadedUnread(t *testing.T) {
	s := newStore()
	selfID := chat.NewID()
	aliceID := chat.NewID()
	dmKey := ThreadKey{Kind: ThreadDM, ID: aliceID}

	msgRecent := chat.DirectMessage{
		ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 1000, SavedAt: 1000, Text: "recent", Seen: false,
	}
	oldUserUpdate := chat.UpdateUserUpdateName{
		ID: chat.NewID(), User: aliceID, OldName: "A0", Name: "Alice", Timestamp: 500,
	}
	newUserUpdate := chat.UpdateUserUpdateName{
		ID: chat.NewID(), User: aliceID, OldName: "Alice", Name: "Alice2", Timestamp: 1100,
	}

	s.ApplyInitialState(chat.InitialState{
		Profile: &chat.User{ID: selfID, Name: "Me"},
		Users: []chat.User{
			{ID: aliceID, Name: "Alice2", State: chat.DMState{Open: true, LastActivity: 1100}},
		},
		DirectMessages:        []chat.DirectMessage{msgRecent},
		UpdateUserUpdateNames: []chat.UpdateUserUpdateName{oldUserUpdate, newUserUpdate},
		ThreadStates: []chat.ThreadHistoryState{
			{
				Thread:      aliceID,
				IsGroup:     false,
				UnreadCount: 5,
				HasMore:     true,
				NextCursor:  chat.HistoryCursor{Timestamp: msgRecent.WrittenAt, SavedAt: msgRecent.SavedAt, ID: msgRecent.ID},
			},
		},
	})

	// Unread count includes both the 1 loaded unread message and the 4 unloaded unread messages.
	assert.Equal(t, 5, s.unreadCount(dmKey))
	assert.Equal(t, 4, s.ThreadUnloadedUnread[dmKey])
	assert.True(t, s.ThreadHasMore[dmKey])
	// Older user update before loaded window (500 < 1000) is skipped until paged, while newer update (1100) is kept.
	assert.Equal(t, 2, len(s.Timelines[dmKey]))
	assert.Equal(t, msgRecent.ID, s.Timelines[dmKey][0].ID)
	assert.Equal(t, newUserUpdate.ID, s.Timelines[dmKey][1].ID)

	// An out-of-order message arriving earlier than the loaded window inserts in timestamp order
	// without disturbing the engine-provided pagination cursor.
	outOfOrder := chat.DirectMessage{ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 250, SavedAt: 1050, Text: "delayed", Seen: true}
	s.ApplyEvent(chat.DisplayDirectMessage{DirectMessage: outOfOrder})
	assert.Equal(t, outOfOrder.ID, s.Timelines[dmKey][0].ID)
	cur, ok := s.NextHistoryCursor(dmKey)
	assert.True(t, ok)
	assert.Equal(t, msgRecent.ID, cur.ID)
	assert.Equal(t, msgRecent.SavedAt, cur.SavedAt)

	// Load an older page containing 2 unread messages (still HasMore == true).
	older1 := chat.DirectMessage{ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 600, SavedAt: 600, Text: "older1", Seen: false}
	older2 := chat.DirectMessage{ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 700, SavedAt: 700, Text: "older2", Seen: false}
	s.ThreadLoadingOlder[dmKey] = true
	s.ApplyEvent(chat.ThreadHistoryPage{
		Thread:     aliceID,
		IsGroup:    false,
		HasMore:    true,
		NextCursor: chat.HistoryCursor{Timestamp: older1.WrittenAt, SavedAt: older1.SavedAt, ID: older1.ID},
		History: chat.InitialState{
			DirectMessages: []chat.DirectMessage{older1, older2},
		},
	})
	assert.False(t, s.ThreadLoadingOlder[dmKey])
	assert.True(t, s.ThreadHasMore[dmKey])
	assert.Equal(t, 5, s.unreadCount(dmKey))
	assert.Equal(t, 2, s.ThreadUnloadedUnread[dmKey])
	assert.Equal(t, outOfOrder.ID, s.Timelines[dmKey][0].ID)
	assert.Equal(t, older1.ID, s.Timelines[dmKey][1].ID)
	cur, ok = s.NextHistoryCursor(dmKey)
	assert.True(t, ok)
	assert.Equal(t, older1.ID, cur.ID)

	// Final page delivers the remaining messages + older user update and clears HasMore + UnloadedUnread.
	oldest := chat.DirectMessage{ID: chat.NewID(), Thread: aliceID, Author: aliceID, WrittenAt: 400, SavedAt: 400, Text: "oldest", Seen: false}
	s.ApplyEvent(chat.ThreadHistoryPage{
		Thread:  aliceID,
		IsGroup: false,
		HasMore: false,
		History: chat.InitialState{
			DirectMessages:        []chat.DirectMessage{outOfOrder, oldest},
			UpdateUserUpdateNames: []chat.UpdateUserUpdateName{oldUserUpdate},
		},
	})
	assert.False(t, s.ThreadHasMore[dmKey])
	_, ok = s.NextHistoryCursor(dmKey)
	assert.False(t, ok)
	assert.Equal(t, 0, s.ThreadUnloadedUnread[dmKey])
	assert.Equal(t, 4, s.unreadCount(dmKey))
	assert.Equal(t, outOfOrder.ID, s.Timelines[dmKey][0].ID)
	assert.Equal(t, oldest.ID, s.Timelines[dmKey][1].ID)
	assert.Equal(t, oldUserUpdate.ID, s.Timelines[dmKey][2].ID)

	// MarkThreadReadLocal clears both loaded and unloaded unread counts.
	s.ThreadUnloadedUnread[dmKey] = 3
	s.MarkThreadReadLocal(dmKey)
	assert.Equal(t, 0, s.unreadCount(dmKey))
	assert.Equal(t, 0, s.ThreadUnloadedUnread[dmKey])
}

func TestNoteToSelfStaysOpenWhenProfileAbsentFromInitialStateUsers(t *testing.T) {
	s := newStore()
	selfID := chat.NewID()
	aliceID := chat.NewID()

	// The engine queries InitialState.Users with "profile = false", so Profile is never in InitialState.Users.
	s.ApplyInitialState(chat.InitialState{
		Profile: &chat.User{
			ID:    selfID,
			Name:  "Me",
			State: chat.DMState{Open: true, LastActivity: 200},
		},
		Users: []chat.User{
			{ID: aliceID, Name: "Alice", IntroductionTime: 100, State: chat.DMState{Open: true, LastActivity: 100}},
		},
	})

	rows := s.ThreadList("", time.Now())
	assert.Equal(t, 2, len(rows))
	assert.Equal(t, ThreadKey{Kind: ThreadDM, ID: selfID}, rows[0].Key)
	assert.True(t, rows[0].IsNoteToSelf)

	// Self must appear as noteToSelf only, not duplicated in active contacts.
	noteToSelf, active, blocked := s.ContactsList("")
	assert.True(t, noteToSelf != nil && noteToSelf.ID == selfID)
	assert.Equal(t, 1, len(active))
	assert.Equal(t, aliceID, active[0].ID)
	assert.Equal(t, 0, len(blocked))

	// Hiding and reopening via SetDMState updates both Users[self] and Profile.State.
	s.ApplyEvent(chat.SetDMState{ID: selfID, State: chat.DMState{Open: false, LastActivity: 200}})
	assert.False(t, s.Profile.State.Open)
	assert.Equal(t, 1, len(s.ThreadList("", time.Now())))

	// Sending a note while hidden requests reopening Note to Self.
	eff := s.ApplyEvent(chat.DisplaySentDirectMessage{
		DirectMessage: chat.DirectMessage{
			ID:        chat.NewID(),
			Thread:    selfID,
			Author:    selfID,
			WrittenAt: 300,
			Text:      "remember this",
			Seen:      true,
		},
	})
	assert.Equal(t, []chat.ID{selfID}, eff.ReopenDM)

	s.ApplyEvent(chat.SetDMState{ID: selfID, State: chat.DMState{Open: true, LastActivity: 300}})
	assert.True(t, s.Profile.State.Open)
	rows = s.ThreadList("", time.Now())
	assert.Equal(t, 2, len(rows))
	assert.Equal(t, ThreadKey{Kind: ThreadDM, ID: selfID}, rows[0].Key)
}
