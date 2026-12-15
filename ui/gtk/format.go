package gtk

import (
	"bytes"
	"fmt"
	"html"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
)

const (
	maxSafeUnixTime   = int64(4102444800) // 2100-01-01T00:00:00Z
	mergeWindowSecs   = int64(5 * 60)
	messageTruncRunes = 600
	messageTruncLines = 14
)

// DeliveryState represents the 5 canonical outgoing message delivery states.
type DeliveryState int

const (
	DeliveryNone DeliveryState = iota
	DeliveryOnDevice
	DeliverySynced
	DeliveryDelivered
	DeliveryRead
	DeliveryUndeliverable
)

// isRTLLocale returns true for bundled right-to-left locales (ar, fa, he).
func isRTLLocale(tag string) bool {
	norm := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(tag, "_", "-")))
	if base, _, ok := strings.Cut(norm, "-"); ok {
		norm = base
	}
	switch norm {
	case "ar", "fa", "he", "iw":
		return true
	default:
		return false
	}
}

// safeUnixTime clamps peer-supplied timestamps so out-of-range values never panic or misformat.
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

func formatRelativeTime(ts int64, now time.Time) string {
	if ts <= 0 {
		return ""
	}
	t := safeUnixTime(ts)
	diff := now.Sub(t)
	if diff < 0 {
		diff = 0
	}
	switch {
	case diff < time.Minute:
		return i18n.TimeNow()
	case diff < time.Hour:
		return i18n.TimeMinutesShort(int(diff.Minutes()))
	case diff < 24*time.Hour && sameLocalDay(t, now):
		return i18n.TimeHoursShort(int(diff.Hours()))
	case diff < 7*24*time.Hour:
		return t.Format("Mon")
	case t.Year() == now.Year():
		return t.Format("Jan 2")
	default:
		return t.Format("Jan 2, 2006")
	}
}

func formatDateSeparator(ts int64, now time.Time) string {
	t := safeUnixTime(ts)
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

func formatMessageTime(ts int64, now time.Time) string {
	if ts <= 0 {
		return ""
	}
	if diff := now.Unix() - ts; diff >= 0 && diff < 60 {
		return i18n.TimeNow()
	}
	t := safeUnixTime(ts).In(now.Location())
	clock := t.Format("3:04 PM")
	if sameLocalDay(t, now) {
		return clock
	}
	nowDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400
	tDay := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400
	days := nowDay - tDay
	if days < 0 {
		days = -days
	}
	if days < 7 {
		return t.Format("Mon") + " " + clock
	}
	if t.Year() == now.Year() {
		return t.Format("Jan 2") + ", " + clock
	}
	return t.Format("Jan 2, 2006") + " " + clock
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

type retentionOption struct {
	Label   string
	Seconds int64
}

func retentionOptions() []retentionOption {
	return []retentionOption{
		{Label: i18n.RetentionOff(), Seconds: 0},
		{Label: i18n.Retention1Hour(), Seconds: 3600},
		{Label: i18n.Retention1Day(), Seconds: 86400},
		{Label: i18n.Retention1Week(), Seconds: 7 * 86400},
		{Label: i18n.Retention4Weeks(), Seconds: 28 * 86400},
	}
}

func formatRetentionLabel(seconds int64) string {
	for _, opt := range retentionOptions() {
		if opt.Seconds == seconds {
			return opt.Label
		}
	}
	return formatRetentionDuration(seconds)
}

func formatRetentionDuration(seconds int64) string {
	const (
		minute = 60
		hour   = 3600
		day    = 86400
		week   = 604800
	)
	switch {
	case seconds <= 0:
		return i18n.RetentionDurationOff()
	case seconds%week == 0:
		return i18n.RetentionWeeks(int(seconds / week))
	case seconds%day == 0:
		return i18n.RetentionDays(int(seconds / day))
	case seconds%hour == 0:
		return i18n.RetentionHours(int(seconds / hour))
	case seconds >= minute:
		return i18n.RetentionMinutes(int(seconds / minute))
	default:
		return i18n.RetentionSeconds(int(seconds))
	}
}

type muteOption struct {
	Label string
	Until func(now time.Time) int64
}

func muteOptions() []muteOption {
	return []muteOption{
		{Label: i18n.Mute5Minutes(), Until: func(now time.Time) int64 { return now.Add(5 * time.Minute).Unix() }},
		{Label: i18n.Mute1Hour(), Until: func(now time.Time) int64 { return now.Add(time.Hour).Unix() }},
		{Label: i18n.Mute1Day(), Until: func(now time.Time) int64 { return now.Add(24 * time.Hour).Unix() }},
		{Label: i18n.Mute1Week(), Until: func(now time.Time) int64 { return now.Add(7 * 24 * time.Hour).Unix() }},
		{Label: i18n.MuteForever(), Until: func(now time.Time) int64 { return chat.MutedForever }},
	}
}

func isMutedAt(mutedUntil int64, now time.Time) bool {
	if mutedUntil == chat.MutedForever {
		return true
	}
	return mutedUntil > now.Unix()
}

func formatMuteSubtitle(mutedUntil int64, now time.Time) (muted bool, subtitle string) {
	if mutedUntil == chat.MutedForever {
		return true, i18n.MuteForeverTapToUnmute()
	}
	if mutedUntil > now.Unix() {
		t := safeUnixTime(mutedUntil)
		var when string
		if sameLocalDay(t, now) {
			when = t.Format("3:04 PM")
		} else {
			when = t.Format("Jan 2, 3:04 PM")
		}
		return true, i18n.MuteUntilTapToUnmute(when)
	}
	return false, i18n.MuteUnmutedSubtitle()
}

func formatOverrideLabel(override, enabled, defaultVal bool) string {
	if !override {
		val := i18n.OverrideOff()
		if defaultVal {
			val = i18n.OverrideOn()
		}
		return i18n.OverrideDefault(val)
	}
	if enabled {
		return i18n.OverrideOn()
	}
	return i18n.OverrideOff()
}

// formatSystemUpdate produces whole-sentence localized copy for every engine system update.
func formatSystemUpdate(sys SystemEvent, selfID chat.ID, resolveName func(chat.ID) string) string {
	actorName := func(id chat.ID) string {
		if id == selfID && selfID != chat.NilID {
			return i18n.ConvSysYou()
		}
		if name := resolveName(id); name != "" {
			return name
		}
		return i18n.ConvSysSomeone()
	}
	targetName := func(id chat.ID, fallback string) string {
		if id == selfID && selfID != chat.NilID {
			return i18n.ConvSysYouObject()
		}
		if name := resolveName(id); name != "" {
			return name
		}
		if fallback != "" {
			return fallback
		}
		return i18n.ConvSysSomeone()
	}

	actor := actorName(sys.Actor)
	switch sys.Kind {
	case SysRetentionChanged:
		if sys.Retention <= 0 {
			return i18n.ConvSysRetentionOff(actor)
		}
		return i18n.ConvSysRetentionSet(actor, formatRetentionDuration(sys.Retention))
	case SysHistoryCleared:
		return i18n.ConvSysHistoryCleared(actor)
	case SysGroupCreated:
		return i18n.ConvSysGroupCreated(actor)
	case SysGroupRenamed:
		return i18n.ConvSysGroupRenamed(actor, sys.Text)
	case SysUserInvited:
		return i18n.ConvSysUserInvited(actor, targetName(sys.Target, sys.Text))
	case SysUserRemoved:
		if sys.Actor == sys.Target {
			return i18n.ConvSysUserLeft(actor)
		}
		return i18n.ConvSysUserRemoved(actor, targetName(sys.Target, sys.Text))
	case SysInviteRevoked:
		return i18n.ConvSysInviteRevoked(actor, targetName(sys.Target, sys.Text))
	case SysInviteAccepted:
		return i18n.ConvSysInviteAccepted(actor)
	case SysInviteRejected:
		return i18n.ConvSysInviteRejected(actor)
	case SysAdminPromoted:
		return i18n.ConvSysAdminPromoted(actor, targetName(sys.Target, sys.Text))
	case SysAdminDemoted:
		return i18n.ConvSysAdminDemoted(actor, targetName(sys.Target, sys.Text))
	case SysUserMgmtRestricted:
		return i18n.ConvSysUserManagementRestricted(actor)
	case SysUserMgmtUnrestricted:
		return i18n.ConvSysUserManagementUnrestricted(actor)
	case SysGroupEditsRestricted:
		return i18n.ConvSysGroupEditsRestricted(actor)
	case SysGroupEditsUnrestricted:
		return i18n.ConvSysGroupEditsUnrestricted(actor)
	case SysPostingRestricted:
		return i18n.ConvSysPostingRestricted(actor)
	case SysPostingUnrestricted:
		return i18n.ConvSysPostingUnrestricted(actor)
	case SysUserBlockedGroup:
		return i18n.ConvSysUserBlockedGroup(actor)
	case SysGroupImageChanged:
		return i18n.ConvSysGroupImageChanged(actor)
	case SysUserNameChanged:
		if sys.Actor == selfID && selfID != chat.NilID {
			return i18n.ConvSysUserRenamedSelf(sys.Text)
		}
		oldName := sys.OldText
		if oldName == "" {
			oldName = i18n.ConvSysSomeone()
		}
		return i18n.ConvSysUserRenamed(oldName, sys.Text)
	case SysUserImageChanged:
		if sys.Actor == selfID && selfID != chat.NilID {
			return i18n.ConvSysUserImageChangedSelf()
		}
		return i18n.ConvSysUserImageChanged(actor)
	default:
		return i18n.ConvSysUnknown()
	}
}

func computeDeliveryState(item TimelineItem, selfID chat.ID, isNoteToSelf bool) DeliveryState {
	if item.Kind != TimelineMessage || item.Author != selfID || selfID == chat.NilID {
		return DeliveryNone
	}
	if item.Undeliverable {
		return DeliveryUndeliverable
	}
	if item.Pending {
		return DeliveryOnDevice
	}
	if !isNoteToSelf {
		for _, rr := range item.ReadReceipts {
			if rr.Actor != selfID {
				return DeliveryRead
			}
		}
		for _, uid := range item.DeliveredTo {
			if uid != selfID {
				return DeliveryDelivered
			}
		}
	}
	for _, uid := range item.DeliveredTo {
		if uid == selfID {
			return DeliverySynced
		}
	}
	return DeliveryOnDevice
}

func deliveryStatusLabel(state DeliveryState) string {
	switch state {
	case DeliveryOnDevice:
		return i18n.ConvStatusOnDevice()
	case DeliverySynced:
		return i18n.ConvStatusSynced()
	case DeliveryDelivered:
		return i18n.ConvStatusDelivered()
	case DeliveryRead:
		return i18n.ConvStatusRead()
	case DeliveryUndeliverable:
		return i18n.ConvStatusUndeliverable()
	default:
		return ""
	}
}

func canMergeTimelineItems(prev, curr TimelineItem) bool {
	if prev.Kind != TimelineMessage || curr.Kind != TimelineMessage {
		return false
	}
	if prev.Author != curr.Author {
		return false
	}
	dt := curr.Timestamp - prev.Timestamp
	if dt < 0 || dt > mergeWindowSecs {
		return false
	}
	return sameLocalDay(safeUnixTime(prev.Timestamp), safeUnixTime(curr.Timestamp))
}

func truncateMessageText(text string) (preview string, truncated bool) {
	lines := strings.Split(text, "\n")
	if len(lines) > messageTruncLines {
		text = strings.Join(lines[:messageTruncLines], "\n")
		truncated = true
	}
	if utf8.RuneCountInString(text) > messageTruncRunes {
		var b strings.Builder
		count := 0
		for _, r := range text {
			if count >= messageTruncRunes {
				break
			}
			b.WriteRune(r)
			count++
		}
		text = strings.TrimRightFunc(b.String(), unicode.IsSpace)
		truncated = true
	}
	if truncated {
		return text + "…", true
	}
	return text, false
}

var urlCandidatePattern = regexp.MustCompile(
	`(?i)(?:https?://[^\s<>"'` + "`" + `]+|(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:[a-z]{2,24}|xn--[a-z0-9-]{2,59})(?::\d{1,5})?(?:[/?#][^\s<>"'` + "`" + `]*)?)`,
)

// knownTLDs lists active country-code TLDs, common generic TLDs, and .onion
// allowed for bare-domain auto-linking (without an explicit http(s):// scheme).
// File-extension-like gTLDs such as .zip and .mov are intentionally omitted so
// plain filenames stay unlinked unless given an explicit scheme.
var knownTLDs = func() map[string]struct{} {
	list := []string{
		// Common generic & tech TLDs + .onion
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
		// ISO 3166-1 alpha-2 country-code TLDs (+ eu, uk, su)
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

// isAllowedExternalURL enforces strict http/https URL allow-listing (SA2-49).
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
		// Reject scheme-prefixed URLs embedded immediately after scheme/word chars
		// (e.g., foohttps://..., ftp://http://..., user@http://...).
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

// trimTrailingURLPunctuation strips trailing sentence punctuation while keeping
// balanced parentheses/brackets intact (e.g. Wikipedia URLs ending in ")").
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

// formatMessageMarkup escapes message text for Pango markup and turns valid
// http/https URLs and known-TLD bare domains into clickable https/http links.
func formatMessageMarkup(text string) string {
	matches := urlCandidatePattern.FindAllStringIndex(text, -1)
	if len(matches) == 0 {
		return html.EscapeString(text)
	}
	var b strings.Builder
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
		// Reject bare-domain prefixes inside email addresses (e.g. bob.co@company.com).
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
			b.WriteString(html.EscapeString(text[last:start]))
		}
		b.WriteString(`<a href="`)
		b.WriteString(html.EscapeString(href))
		b.WriteString(`">`)
		b.WriteString(html.EscapeString(trimmed))
		b.WriteString(`</a>`)
		last = trimmedEnd
	}
	if last < len(text) {
		b.WriteString(html.EscapeString(text[last:]))
	}
	return b.String()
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

// detectImageExtension inspects magic bytes to infer an extension when none is recorded.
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

func isVideoFilename(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".mp4", ".m4v", ".mov", ".webm", ".mkv", ".ogv", ".avi":
		return true
	default:
		return false
	}
}

func formatFileSize(size int64) string {
	if size < 0 {
		size = 0
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case size >= gb:
		return fmt.Sprintf("%.1f GiB", float64(size)/float64(gb))
	case size >= mb:
		return fmt.Sprintf("%.1f MiB", float64(size)/float64(mb))
	case size >= kb:
		return fmt.Sprintf("%.1f KiB", float64(size)/float64(kb))
	default:
		return fmt.Sprintf("%d B", size)
	}
}

func formatNotification(n chat.PostNotification, resolveName func(chat.ID) string) (title, body string) {
	author := n.AuthorName
	if resolveName != nil {
		if resolved := resolveName(n.AuthorID); resolved != "" {
			author = resolved
		}
	}
	if author == "" {
		author = i18n.ConvSysSomeone()
	}

	content := n.Text
	if content == "" {
		switch {
		case n.ImageCount > 0 && n.FileCount > 0:
			content = i18n.NotificationAttachmentMixed()
		case n.ImageCount > 0:
			content = i18n.NotificationAttachmentPhoto(n.ImageCount)
		case n.FileCount > 0:
			content = i18n.NotificationAttachmentFile(n.FileCount)
		}
	}

	switch n.Kind {
	case chat.NotificationGroupAdded:
		title = n.GroupName
		body = i18n.NotificationGroupAdded()
	case chat.NotificationGroupInvited:
		title = n.GroupName
		body = i18n.NotificationGroupInvited()
	case chat.NotificationGroupMessage:
		title = n.GroupName
		body = i18n.NotificationGroupMessage(author, content)
	default:
		title = author
		body = content
	}
	if title == "" {
		title = i18n.AppName()
	}
	return title, body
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
