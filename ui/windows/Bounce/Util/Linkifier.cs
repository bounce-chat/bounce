using System.Text.RegularExpressions;

namespace Bounce.Util;

public sealed record TextSegment(string Text, string? Href);

/// <summary>
/// Strict http/https linkifier (SA2-49) matching ui/gtk/format.go:
/// supports explicit http:// and https:// URLs plus known-TLD bare domains
/// (excluding .zip/.mov filename extensions), preserving balanced (), [], {}.
/// </summary>
public static partial class Linkifier
{
    [GeneratedRegex(
        @"(?:https?://[^\s<>""'`]+|(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:[a-z]{2,24}|xn--[a-z0-9-]{2,59})(?::\d{1,5})?(?:[/?#][^\s<>""'`]*)?)",
        RegexOptions.IgnoreCase | RegexOptions.CultureInvariant)]
    private static partial Regex UrlCandidateRegex();

    private static readonly HashSet<string> KnownTlds = new(StringComparer.OrdinalIgnoreCase)
    {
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
        // ISO 3166-1 alpha-2 ccTLDs (+ eu, uk, su)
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
    };

    public static bool IsAllowedExternalUrl(string? raw)
    {
        if (string.IsNullOrWhiteSpace(raw)) return false;
        if (!Uri.TryCreate(raw.Trim(), UriKind.Absolute, out Uri? uri)) return false;
        return (string.Equals(uri.Scheme, Uri.UriSchemeHttp, StringComparison.OrdinalIgnoreCase) ||
                string.Equals(uri.Scheme, Uri.UriSchemeHttps, StringComparison.OrdinalIgnoreCase)) &&
               !string.IsNullOrEmpty(uri.Host);
    }

    public static List<TextSegment> Parse(string text)
    {
        var result = new List<TextSegment>();
        if (string.IsNullOrEmpty(text)) return result;

        var matches = UrlCandidateRegex().Matches(text);
        if (matches.Count == 0)
        {
            result.Add(new TextSegment(text, null));
            return result;
        }

        int last = 0;
        foreach (Match m in matches)
        {
            int start = m.Index;
            if (start < last) continue;

            string raw = m.Value;
            bool hasScheme = HasHttpPrefix(raw);
            if (!IsAllowedBeforeUrl(text, start, hasScheme)) continue;

            string trimmed = TrimTrailingPunctuation(raw);
            if (string.IsNullOrEmpty(trimmed)) continue;

            int trimmedEnd = start + trimmed.Length;
            if (!hasScheme && trimmedEnd < text.Length && text[trimmedEnd] == '@') continue;

            string href = hasScheme ? trimmed : "https://" + trimmed;
            if (!Uri.TryCreate(href, UriKind.Absolute, out Uri? uri) || !IsAllowedExternalUrl(href)) continue;
            if (!hasScheme && !IsValidBareDomainTarget(uri, trimmed)) continue;

            if (start > last)
            {
                result.Add(new TextSegment(text[last..start], null));
            }
            result.Add(new TextSegment(trimmed, href));
            last = trimmedEnd;
        }

        if (last < text.Length)
        {
            result.Add(new TextSegment(text[last..], null));
        }
        return result;
    }

    private static bool HasHttpPrefix(string s) =>
        s.StartsWith("http://", StringComparison.OrdinalIgnoreCase) ||
        s.StartsWith("https://", StringComparison.OrdinalIgnoreCase);

    private static bool IsAllowedBeforeUrl(string text, int start, bool hasScheme)
    {
        if (start == 0) return true;
        char prev = text[start - 1];
        if (hasScheme)
        {
            if (prev is (>= 'a' and <= 'z') or (>= 'A' and <= 'Z') or (>= '0' and <= '9')
                or '+' or '.' or ':' or '/' or '@')
            {
                return false;
            }
            return true;
        }
        if (char.IsWhiteSpace(prev)) return true;
        return prev is '(' or '[' or '{' or '<' or '"' or '\'' or '*' or '~'
            or '—' or '–' or '（' or '「' or '『' or '【';
    }

    private static string TrimTrailingPunctuation(string raw)
    {
        while (raw.Length > 0)
        {
            char last = raw[^1];
            switch (last)
            {
                case '.':
                case ',':
                case ';':
                case ':':
                case '!':
                case '?':
                case '*':
                case '~':
                    raw = raw[..^1];
                    break;
                case ')':
                    if (CountChar(raw, '(') < CountChar(raw, ')')) raw = raw[..^1];
                    else return raw;
                    break;
                case ']':
                    if (CountChar(raw, '[') < CountChar(raw, ']')) raw = raw[..^1];
                    else return raw;
                    break;
                case '}':
                    if (CountChar(raw, '{') < CountChar(raw, '}')) raw = raw[..^1];
                    else return raw;
                    break;
                default:
                    return raw;
            }
        }
        return raw;
    }

    private static int CountChar(string s, char ch)
    {
        int n = 0;
        foreach (char c in s)
        {
            if (c == ch) n++;
        }
        return n;
    }

    private static bool IsValidBareDomainTarget(Uri uri, string rawCandidate)
    {
        string host = uri.Host;
        if (string.IsNullOrEmpty(host)) return false;

        // Validate explicit port bounds (1..65535) if present in candidate authority.
        int slashIdx = rawCandidate.IndexOfAny(['/', '?', '#']);
        string authority = slashIdx >= 0 ? rawCandidate[..slashIdx] : rawCandidate;
        int colonIdx = authority.LastIndexOf(':');
        if (colonIdx >= 0)
        {
            string portStr = authority[(colonIdx + 1)..];
            if (!int.TryParse(portStr, out int port) || port < 1 || port > 65535)
            {
                return false;
            }
        }

        int dot = host.LastIndexOf('.');
        if (dot <= 0 || dot == host.Length - 1) return false;
        string tld = host[(dot + 1)..];
        if (tld.StartsWith("xn--", StringComparison.OrdinalIgnoreCase))
        {
            return tld.Length > 4;
        }
        return KnownTlds.Contains(tld);
    }
}
