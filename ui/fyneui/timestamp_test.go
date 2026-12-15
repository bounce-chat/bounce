package fyneui

import (
	"bytes"
	"image"
	"image/png"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"fyne.io/fyne/v2/widget"
	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

func TestTimestampsAreRelativeToTheCalendarDay(t *testing.T) {
	now := time.Date(2026, time.March, 10, 15, 4, 0, 0, time.UTC) // a fixed zone, so a day is always 24 hours here
	at := func(d time.Duration) int64 { return now.Add(d).Unix() }

	assert.Equal(t, i18n.TimeNow(), timestampString(at(-30*time.Second), now))
	assert.Equal(t, "1:04 PM", timestampString(at(-2*time.Hour), now), "earlier today is just the clock")
	assert.Equal(t, "Mon 4:04 PM", timestampString(at(-23*time.Hour), now), "yesterday within 24 hours is still yesterday")
	assert.Equal(t, "Wed 3:04 PM", timestampString(at(-6*24*time.Hour), now), "within a week the weekday is enough")
	assert.Equal(t, "Mar 2, 3:04 PM", timestampString(at(-8*24*time.Hour), now), "beyond a week the date")
	assert.Equal(t, "Mar 10, 2025 3:04 PM", timestampString(at(-365*24*time.Hour), now), "the same month and day a year ago is not today")

	// Muted-until times run the other way
	assert.Equal(t, "Wed 3:04 PM", timestampString(at(24*time.Hour), now), "tomorrow is a weekday")
	assert.Equal(t, "Mar 20, 3:04 PM", timestampString(at(10*24*time.Hour), now))
	assert.Equal(t, "Jan 5, 2027 3:04 PM", timestampString(at(301*24*time.Hour), now))

	// SA2-04: extreme out-of-range timestamps must clamp safely without panicking.
	assert.NotEqual(t, "", timestampString(math.MaxInt64, now))
	assert.NotEqual(t, "", timestampString(math.MinInt64, now))
}

func TestPreviewsAreCutBetweenCharacters(t *testing.T) {
	short := "héllo"
	assert.Equal(t, short, previewOf(short))

	long := strings.Repeat("é", 250)
	preview := previewOf(long)
	assert.True(t, utf8.ValidString(preview), "a preview was cut inside a character")
	assert.Equal(t, previewRunes, utf8.RuneCountInString(preview))

	tbd := &threadButtonData{}
	tbd.setLastMessage("Ann", long, false)
	assert.True(t, utf8.ValidString(tbd.lastMessageSegmentTwo))
	tbd.setDraft(long)
	assert.Equal(t, previewRunes, utf8.RuneCountInString(tbd.draft))
}

func TestSanitizeFilename(t *testing.T) {
	assert.Equal(t, "evil.exe", sanitizeFilename("../../../../evil.exe"))
	assert.Equal(t, "secret.txt", sanitizeFilename(`C:\Windows\..\secret.txt`))
	assert.Equal(t, "attachment", sanitizeFilename(".."))
	assert.Equal(t, "attachment", sanitizeFilename("   "))
	assert.Equal(t, "hidden.txt", sanitizeFilename("...hidden.txt"))
	assert.Equal(t, "report.pdf", sanitizeFilename("report\x00\n.pdf"))
}

func TestLinkifyMessageSegments(t *testing.T) {
	hasLink := func(segs []widget.RichTextSegment) (string, bool) {
		for _, s := range segs {
			if hs, ok := s.(*widget.HyperlinkSegment); ok {
				return hs.URL.String(), true
			}
		}
		return "", false
	}

	// Valid links (http/https and known-TLD bare domains default to https://)
	u, ok := hasLink(linkifyMessageSegments("visit bounce.chat!"))
	assert.True(t, ok)
	assert.Equal(t, "https://bounce.chat", u)

	u, ok = hasLink(linkifyMessageSegments("(https://en.wikipedia.org/wiki/Tor_(network))"))
	assert.True(t, ok)
	assert.Equal(t, "https://en.wikipedia.org/wiki/Tor_(network)", u)

	// Disallowed schemes, file extensions, and emails must not linkify (SA2-49)
	for _, plain := range []string{
		"javascript:alert(1)",
		"file:///etc/passwd",
		"archive.zip",
		"video.mov",
		"alice@example.com",
		"foohttps://example.com",
	} {
		_, ok := hasLink(linkifyMessageSegments(plain))
		assert.False(t, ok, "expected %q not to linkify", plain)
	}
}

func TestDecodeBoundedImage(t *testing.T) {
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	assert.NoError(t, png.Encode(&buf, img))
	decoded, cfg, err := decodeBoundedImage(buf.Bytes())
	assert.NoError(t, err)
	assert.Equal(t, 16, cfg.Width)
	assert.Equal(t, 16, decoded.Bounds().Dy())

	_, _, err = decodeBoundedImage([]byte("not an image"))
	assert.Error(t, err)
}

func TestThreadStoreMultiThreadAssociation(t *testing.T) {
	ts := newThreadStore()
	g1 := &group{id: chat.NewID(), name: "Alpha"}
	g2 := &group{id: chat.NewID(), name: "Beta"}
	ts.add(g1.id, g1)
	ts.add(g2.id, g2)

	sharedItem := chat.NewID()
	ts.associate(g1, sharedItem)
	ts.associate(g2, sharedItem)

	owners := ts.withItems(sharedItem)
	assert.Equal(t, 2, len(owners))

	ts.removeItem(sharedItem)
	assert.Equal(t, 0, len(ts.withItems(sharedItem)))
}

func TestDeviceStoreSortsOfflineByLastSeenDescending(t *testing.T) {
	ds := newDeviceStore()
	local := &chat.Device{ID: chat.NewID(), Local: true, CreatedAt: 100}
	online := &chat.Device{ID: chat.NewID(), Online: true, CreatedAt: 200, LastSeen: 500}
	olderSeen := &chat.Device{ID: chat.NewID(), Online: false, CreatedAt: 400, LastSeen: 1000}
	newerSeen := &chat.Device{ID: chat.NewID(), Online: false, CreatedAt: 300, LastSeen: 2000}

	ds.add(olderSeen)
	ds.add(online)
	ds.add(newerSeen)
	ds.add(local)

	got := ds.all()
	assert.Equal(t, 4, len(got))
	assert.Equal(t, local.ID, got[0].ID)
	assert.Equal(t, online.ID, got[1].ID)
	assert.Equal(t, newerSeen.ID, got[2].ID)
	assert.Equal(t, olderSeen.ID, got[3].ID)
}

func TestSetInitialsEmptyAndWhitespaceSafe(t *testing.T) {
	for _, name := range []string{"", "   ", "\t"} {
		u := &user{name: name}
		u.setInitials()
		assert.Equal(t, "?", u.initials)
	}
	u := &user{name: "alice smith"}
	u.setInitials()
	assert.Equal(t, "AS", u.initials)
}

func TestThreadStoreSortedOrderIsDeterministicOnTies(t *testing.T) {
	ts := newThreadStore()
	names := []string{"Charlie", "alice", "Bob", "Alice", "Delta"}
	for _, name := range names {
		id := chat.NewID()
		dm := &directMessage{
			user:        &user{id: id, name: name},
			buttonData:  &threadButtonData{id: id, name: name},
			lastMessage: 0,
		}
		ts.add(id, dm)
	}

	first := ts.sorted()
	wantIDs := make([]chat.ID, len(first))
	for i, th := range first {
		wantIDs[i] = th.getID()
	}
	assert.Equal(t, "alice", strings.ToLower(first[0].getName()))

	for range 50 {
		got := ts.sorted()
		gotIDs := make([]chat.ID, len(got))
		for i, th := range got {
			gotIDs[i] = th.getID()
		}
		assert.Equal(t, wantIDs, gotIDs)
	}
}
