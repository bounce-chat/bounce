package fyneui

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	_ "golang.org/x/image/webp"
)

const (
	maxSafeUnixTime   = int64(4102444800) // 2100-01-01T00:00:00Z
	maxImageDimension = 16384
	maxImagePixels    = 64 * 1024 * 1024
)

var errImageTooLargeToDecode = errors.New("image dimensions exceed safety limit")

// decodeBoundedImage checks image dimensions via image.DecodeConfig before decoding pixels (SA2-02).
func decodeBoundedImage(data []byte) (image.Image, image.Config, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, image.Config{}, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxImageDimension || cfg.Height > maxImageDimension ||
		int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, cfg, errImageTooLargeToDecode
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, cfg, err
	}
	return img, cfg, nil
}

// centerCropToAspect center-crops img if its aspect ratio falls outside [minRatio, maxRatio].
func centerCropToAspect(img image.Image, minRatio, maxRatio float64) image.Image {
	b := img.Bounds()
	w := b.Dx()
	h := b.Dy()
	if w <= 0 || h <= 0 {
		return img
	}
	ratio := float64(w) / float64(h)
	cropW, cropH := w, h
	if ratio > maxRatio {
		cropW = int(float64(h) * maxRatio)
		if cropW < 1 {
			cropW = 1
		}
	} else if ratio < minRatio {
		cropH = int(float64(w) / minRatio)
		if cropH < 1 {
			cropH = 1
		}
	} else {
		return img
	}
	x0 := b.Min.X + (w-cropW)/2
	y0 := b.Min.Y + (h-cropH)/2
	cropRect := image.Rect(0, 0, cropW, cropH)
	dst := image.NewRGBA(cropRect)
	for y := 0; y < cropH; y++ {
		for x := 0; x < cropW; x++ {
			dst.Set(x, y, img.At(x0+x, y0+y))
		}
	}
	return dst
}

// sanitizeFilename strips directory traversal components and control characters (SA2-03).
func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	base := path.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == ".." || base == "/" {
		return "attachment"
	}
	var b strings.Builder
	for _, r := range base {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	cleaned = strings.TrimLeft(cleaned, ".")
	if cleaned == "" {
		return "attachment"
	}
	return filepath.Base(cleaned)
}

// detectImageExtension inspects magic bytes to infer an image file extension.
func detectImageExtension(data []byte) string {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return ".png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return ".jpg"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return ".webp"
	case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
		return ".gif"
	default:
		return ".png"
	}
}

// sanitizeNotificationText strips control characters and, on Windows, neutralizes characters
// that could break Fyne's PowerShell toast invocation (SA2-01).
func sanitizeNotificationText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		if runtime.GOOS == "windows" {
			switch r {
			case '"', '\'', '`', '$', ';', '|', '&', '<', '>':
				continue
			}
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// safeUnixTime clamps peer-supplied timestamps so out-of-range values never panic or misformat (SA2-04).
func safeUnixTime(ts int64) time.Time {
	if ts < 0 {
		ts = 0
	} else if ts > maxSafeUnixTime {
		ts = maxSafeUnixTime
	}
	return time.Unix(ts, 0).Local()
}

func sameLocalDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func formatDateSeparator(ts int64, now time.Time) string {
	t := safeUnixTime(ts).In(now.Location())
	if sameLocalDay(t, now) {
		return i18n.ConvToday()
	}
	yesterday := now.AddDate(0, 0, -1)
	if sameLocalDay(t, yesterday) {
		return i18n.ConvYesterday()
	}
	if now.Sub(t) > 0 && now.Sub(t) < 7*24*time.Hour {
		return t.Format("Monday")
	}
	if t.Year() == now.Year() {
		return t.Format("Monday, Jan 2")
	}
	return t.Format("Jan 2, 2006")
}

func formatFullTimestamp(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return safeUnixTime(ts).Format("Jan 2, 2006 3:04 PM")
}

func formatDateOnly(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return safeUnixTime(ts).Format("Jan 2, 2006")
}

func formatDeviceLastSeen(lastSeen int64, now time.Time) string {
	if lastSeen <= 0 {
		return i18n.DevicesNeverSeen()
	}
	t := safeUnixTime(lastSeen)
	diff := now.Sub(t)
	if diff < 0 {
		diff = 0
	}
	var when string
	switch {
	case diff < time.Minute:
		when = i18n.DevicesSeenNow()
	case diff < time.Hour:
		when = i18n.DevicesSeenMinutes(int(diff.Minutes()))
	case diff < 24*time.Hour:
		when = i18n.DevicesSeenHours(int(diff.Hours()))
	default:
		days := int(diff.Hours() / 24)
		if days < 1 {
			days = 1
		}
		when = i18n.DevicesSeenDays(days)
	}
	return i18n.DevicesLastSeen(when)
}

func formatTypingLine(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return i18n.ConvTypingOne(names[0])
	case 2:
		return i18n.ConvTypingTwo(names[0], names[1])
	default:
		return i18n.ConvTypingMany()
	}
}

func formatUnreadBadge(count int) string {
	if count <= 0 {
		return ""
	}
	if count > 999 {
		return i18n.ThreadUnreadOverflow()
	}
	return fmt.Sprintf("%d", count)
}

func formatActionError(code chat.ErrorCode, fallback string) string {
	switch code {
	case chat.ErrorWrongPassword:
		return i18n.SecurityErrorWrongPassword()
	case chat.ErrorPasswordRequired:
		return i18n.SecurityErrorPasswordRequired()
	case chat.ErrorKeystoreUnavailable:
		return i18n.SecurityErrorKeystoreUnavailable()
	case chat.ErrorKeystoreSecretMissing:
		return i18n.SecurityErrorKeystoreMissing()
	case chat.ErrorRollUnfinished:
		return i18n.SecurityErrorRestartFirst()
	case chat.ErrorInstallUnwrapped:
		return i18n.SecurityRecoveryUnavailable()
	case chat.ErrorSyncRequestCancelled:
		return ""
	case chat.ErrorFileTooBig:
		return i18n.ConvImageTooLarge()
	case chat.ErrorFileEmpty:
		return i18n.ConvInvalidImage()
	default:
		if fallback != "" {
			return i18n.SecurityErrorOther(fallback)
		}
		return i18n.SecurityErrorOther("")
	}
}

func limitRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= max {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

var urlCandidatePattern = regexp.MustCompile(
	`(?i)(?:https?://[^\s<>"'` + "`" + `]+|(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:[a-z]{2,24}|xn--[a-z0-9-]{2,59})(?::\d{1,5})?(?:[/?#][^\s<>"'` + "`" + `]*)?)`,
)

var knownTLDs = func() map[string]struct{} {
	list := []string{
		"com", "org", "net", "edu", "gov", "mil", "int", "info", "biz", "name", "pro",
		"museum", "coop", "aero", "jobs", "mobi", "travel", "tel", "asia", "cat", "post",
		"app", "dev", "chat", "xyz", "top", "site", "online", "store", "shop", "blog",
		"news", "tech", "cloud", "page", "link", "live", "world", "today", "life", "media",
		"studio", "design", "art", "music", "video", "games", "game", "fun", "club", "social",
		"network", "systems", "software", "tools", "codes", "code", "digital", "space", "zone",
		"guide", "help", "wiki", "docs", "lol", "wtf", "fyi", "run", "pub", "one", "email",
		"support", "team", "work", "agency", "company", "center", "group", "foundation",
		"charity", "community", "forum", "directory", "download", "stream", "watch", "show",
		"press", "report", "review", "science", "health", "care", "finance", "money", "bank",
		"pay", "market", "deals", "sale", "plus", "vip", "win", "bet", "bio", "eco", "earth",
		"green", "blue", "red", "black", "pink", "gold", "city", "town", "house", "home",
		"land", "farm", "food", "cafe", "bar", "pizza", "beer", "wine", "coffee", "dog",
		"pet", "vet", "law", "legal", "tax", "nyc", "london", "berlin", "tokyo", "paris",
		"sydney", "melbourne", "vegas", "miami", "boston", "kiwi", "scot", "wales", "cymru",
		"quebec", "gal", "eus", "bzh", "ovh", "moe", "gay", "box", "bot", "ing", "meme",
		"nexus", "phd", "prof", "rsvp", "foo", "dad", "esq", "day", "new", "how", "soy",
		"boo", "xxx", "onion",
		"ac", "ad", "ae", "af", "ag", "ai", "al", "am", "ao", "aq", "ar", "as", "at", "au",
		"aw", "ax", "az", "ba", "bb", "bd", "be", "bf", "bg", "bh", "bi", "bj", "bm", "bn",
		"bo", "br", "bs", "bt", "bw", "by", "bz", "ca", "cc", "cd", "cf", "cg", "ch", "ci",
		"ck", "cl", "cm", "cn", "co", "cr", "cu", "cv", "cw", "cx", "cy", "cz", "de", "dj",
		"dk", "dm", "do", "dz", "ec", "ee", "eg", "er", "es", "et", "eu", "fi", "fj", "fk",
		"fm", "fo", "fr", "ga", "gb", "gd", "ge", "gf", "gg", "gh", "gi", "gl", "gm", "gn",
		"gp", "gq", "gr", "gs", "gt", "gu", "gw", "gy", "hk", "hm", "hn", "hr", "ht", "hu",
		"id", "ie", "il", "im", "in", "io", "iq", "ir", "is", "it", "je", "jm", "jo", "jp",
		"ke", "kg", "kh", "ki", "km", "kn", "kp", "kr", "kw", "ky", "kz", "la", "lb", "lc",
		"li", "lk", "lr", "ls", "lt", "lu", "lv", "ly", "ma", "mc", "md", "me", "mg", "mh",
		"mk", "ml", "mm", "mn", "mo", "mp", "mq", "mr", "ms", "mt", "mu", "mv", "mw", "mx",
		"my", "mz", "na", "nc", "ne", "nf", "ng", "ni", "nl", "no", "np", "nr", "nu", "nz",
		"om", "pa", "pe", "pf", "pg", "ph", "pk", "pl", "pm", "pn", "pr", "ps", "pt", "pw",
		"py", "qa", "re", "ro", "rs", "ru", "rw", "sa", "sb", "sc", "sd", "se", "sg", "sh",
		"si", "sk", "sl", "sm", "sn", "so", "sr", "ss", "st", "su", "sv", "sx", "sy", "sz",
		"tc", "td", "tf", "tg", "th", "tj", "tk", "tl", "tm", "tn", "to", "tr", "tt", "tv",
		"tw", "tz", "ua", "ug", "uk", "us", "uy", "uz", "va", "vc", "ve", "vg", "vi", "vn",
		"vu", "wf", "ws", "ye", "yt", "za", "zm", "zw",
	}
	m := make(map[string]struct{}, len(list))
	for _, tld := range list {
		m[tld] = struct{}{}
	}
	return m
}()

func isAllowedExternalURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Host != ""
}

func hasHTTPPrefix(s string) bool {
	if len(s) >= 7 && strings.EqualFold(s[:7], "http://") {
		return true
	}
	return len(s) >= 8 && strings.EqualFold(s[:8], "https://")
}

func isAllowedBeforeURL(text string, start int, hasScheme bool) bool {
	if start == 0 {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(text[:start])
	if hasScheme {
		if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') ||
			(prev >= '0' && prev <= '9') || prev == '+' || prev == '.' ||
			prev == ':' || prev == '/' || prev == '@' {
			return false
		}
		return true
	}
	if unicode.IsSpace(prev) {
		return true
	}
	switch prev {
	case '(', '[', '{', '<', '"', '\'', '*', '~', '—', '–', '（', '「', '『', '【':
		return true
	}
	return false
}

func trimTrailingURLPunctuation(raw string) string {
	for len(raw) > 0 {
		last := raw[len(raw)-1]
		switch last {
		case '.', ',', ';', ':', '!', '?', '*', '~':
			raw = raw[:len(raw)-1]
		case ')':
			if strings.Count(raw, "(") < strings.Count(raw, ")") {
				raw = raw[:len(raw)-1]
			} else {
				return raw
			}
		case ']':
			if strings.Count(raw, "[") < strings.Count(raw, "]") {
				raw = raw[:len(raw)-1]
			} else {
				return raw
			}
		case '}':
			if strings.Count(raw, "{") < strings.Count(raw, "}") {
				raw = raw[:len(raw)-1]
			} else {
				return raw
			}
		default:
			return raw
		}
	}
	return raw
}

func isValidBareDomainTarget(u *url.URL) bool {
	host := u.Hostname()
	if host == "" {
		return false
	}
	if portStr := u.Port(); portStr != "" {
		p, err := strconv.Atoi(portStr)
		if err != nil || p < 1 || p > 65535 {
			return false
		}
	}
	dot := strings.LastIndexByte(host, '.')
	if dot <= 0 || dot == len(host)-1 {
		return false
	}
	tld := strings.ToLower(host[dot+1:])
	if strings.HasPrefix(tld, "xn--") {
		return len(tld) > 4
	}
	_, ok := knownTLDs[tld]
	return ok
}

// linkifyMessageSegments splits text into Fyne RichTextSegments with strict http/https link detection (SA2-49).
func linkifyMessageSegments(text string) []widget.RichTextSegment {
	matches := urlCandidatePattern.FindAllStringIndex(text, -1)
	if len(matches) == 0 {
		return []widget.RichTextSegment{
			&widget.TextSegment{
				Text:  text,
				Style: widget.RichTextStyleInline,
			},
		}
	}

	var segments []widget.RichTextSegment
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		if start < last {
			continue
		}
		raw := text[start:end]
		hasScheme := hasHTTPPrefix(raw)
		if !isAllowedBeforeURL(text, start, hasScheme) {
			continue
		}
		trimmed := trimTrailingURLPunctuation(raw)
		if trimmed == "" {
			continue
		}
		trimmedEnd := start + len(trimmed)
		if !hasScheme && trimmedEnd < len(text) && text[trimmedEnd] == '@' {
			continue
		}

		href := trimmed
		if !hasScheme {
			href = "https://" + trimmed
		}
		u, err := url.Parse(href)
		if err != nil || !isAllowedExternalURL(href) {
			continue
		}
		if !hasScheme && !isValidBareDomainTarget(u) {
			continue
		}

		if start > last {
			segments = append(segments, &widget.TextSegment{
				Text:  text[last:start],
				Style: widget.RichTextStyleInline,
			})
		}
		segments = append(segments, &widget.HyperlinkSegment{
			Text:      trimmed,
			URL:       u,
			Alignment: fyne.TextAlignLeading,
		})
		last = trimmedEnd
	}
	if last < len(text) {
		segments = append(segments, &widget.TextSegment{
			Text:  text[last:],
			Style: widget.RichTextStyleInline,
		})
	}
	if len(segments) == 0 {
		return []widget.RichTextSegment{
			&widget.TextSegment{
				Text:  text,
				Style: widget.RichTextStyleInline,
			},
		}
	}
	return segments
}
