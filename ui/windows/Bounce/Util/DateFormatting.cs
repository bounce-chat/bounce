using Bounce.I18n;
using Bounce.Models;
using System.Globalization;
using System.Text;

namespace Bounce.Util;

public enum DeliveryState
{
    None,
    OnDevice,
    Synced,
    Delivered,
    Read,
    Undeliverable,
}

public enum SystemEventKind
{
    Unknown,
    RetentionChanged,
    HistoryCleared,
    GroupCreated,
    GroupRenamed,
    UserInvited,
    UserRemoved,
    InviteRevoked,
    InviteAccepted,
    InviteRejected,
    AdminPromoted,
    AdminDemoted,
    UserMgmtRestricted,
    UserMgmtUnrestricted,
    GroupEditsRestricted,
    GroupEditsUnrestricted,
    PostingRestricted,
    PostingUnrestricted,
    UserBlockedGroup,
    GroupImageChanged,
    UserNameChanged,
    UserImageChanged,
}

public sealed record SystemEventInfo(
    SystemEventKind Kind,
    string Actor,
    string Target = "",
    string Text = "",
    string OldText = "",
    long Retention = 0);

public sealed record RetentionOption(string Label, long Seconds);

public sealed record MuteOption(string Label, Func<DateTimeOffset, long> ComputeUntil);

public static class DateFormatting
{
    private const long MaxSafeUnixTime = 4102444800L; // 2100-01-01T00:00:00Z
    public const long MergeWindowSeconds = 5 * 60;
    private const int MessageTruncRunes = 600;
    private const int MessageTruncLines = 14;

    public static DateTimeOffset SafeUnixTime(long ts)
    {
        if (ts < 0) ts = 0;
        else if (ts > MaxSafeUnixTime) ts = MaxSafeUnixTime;
        return DateTimeOffset.FromUnixTimeSeconds(ts).ToLocalTime();
    }

    public static bool SameLocalDay(DateTimeOffset a, DateTimeOffset b) =>
        a.Year == b.Year && a.Month == b.Month && a.Day == b.Day;

    public static string FormatRelativeTime(long ts, DateTimeOffset now)
    {
        if (ts <= 0) return string.Empty;
        var t = SafeUnixTime(ts);
        var diff = now - t;
        if (diff < TimeSpan.Zero) diff = TimeSpan.Zero;

        if (diff < TimeSpan.FromMinutes(1)) return Strings.TimeNow();
        if (diff < TimeSpan.FromHours(1)) return Strings.TimeMinutesShort((int)diff.TotalMinutes);
        if (diff < TimeSpan.FromHours(24) && SameLocalDay(t, now)) return Strings.TimeHoursShort((int)diff.TotalHours);
        if (diff < TimeSpan.FromDays(7)) return t.ToString("ddd", CultureInfo.CurrentCulture);
        if (t.Year == now.Year) return t.ToString("MMM d", CultureInfo.CurrentCulture);
        return t.ToString("MMM d, yyyy", CultureInfo.CurrentCulture);
    }

    public static string FormatDateSeparator(long ts, DateTimeOffset now)
    {
        var t = SafeUnixTime(ts);
        if (SameLocalDay(t, now)) return Strings.ConvToday();
        if (SameLocalDay(t, now.AddDays(-1))) return Strings.ConvYesterday();
        var diff = now - t;
        if (diff > TimeSpan.Zero && diff < TimeSpan.FromDays(7)) return t.ToString("dddd", CultureInfo.CurrentCulture);
        if (t.Year == now.Year) return t.ToString("dddd, MMM d", CultureInfo.CurrentCulture);
        return t.ToString("MMM d, yyyy", CultureInfo.CurrentCulture);
    }

    public static string FormatMessageTime(long ts) => FormatMessageTime(ts, DateTimeOffset.Now);

    public static string FormatMessageTime(long ts, DateTimeOffset now)
    {
        if (ts <= 0) return string.Empty;
        long diffSec = now.ToUnixTimeSeconds() - ts;
        if (diffSec >= 0 && diffSec < 60) return Strings.TimeNow();

        var t = SafeUnixTime(ts);
        string clock = t.ToString("h:mm tt", CultureInfo.CurrentCulture);
        if (SameLocalDay(t, now)) return clock;

        long days = Math.Abs((long)(new DateTime(now.Year, now.Month, now.Day) - new DateTime(t.Year, t.Month, t.Day)).TotalDays);
        if (days < 7) return t.ToString("ddd", CultureInfo.CurrentCulture) + " " + clock;
        if (t.Year == now.Year) return t.ToString("MMM d", CultureInfo.CurrentCulture) + ", " + clock;
        return t.ToString("MMM d, yyyy", CultureInfo.CurrentCulture) + " " + clock;
    }

    public static string FormatFullTimestamp(long ts) =>
        ts <= 0 ? string.Empty : SafeUnixTime(ts).ToString("MMM d, yyyy h:mm tt", CultureInfo.CurrentCulture);

    public static string FormatDateOnly(long ts) =>
        ts <= 0 ? string.Empty : SafeUnixTime(ts).ToString("MMM d, yyyy", CultureInfo.CurrentCulture);

    public static string FormatDeviceLastSeen(long lastSeen, DateTimeOffset now)
    {
        if (lastSeen <= 0) return Strings.DevicesNeverSeen();
        var t = SafeUnixTime(lastSeen);
        var diff = now - t;
        if (diff < TimeSpan.Zero) diff = TimeSpan.Zero;

        string when;
        if (diff < TimeSpan.FromMinutes(1)) when = Strings.DevicesSeenNow();
        else if (diff < TimeSpan.FromHours(1)) when = Strings.DevicesSeenMinutes((int)diff.TotalMinutes);
        else if (diff < TimeSpan.FromHours(24)) when = Strings.DevicesSeenHours((int)diff.TotalHours);
        else when = Strings.DevicesSeenDays(Math.Max(1, (int)(diff.TotalHours / 24.0)));
        return Strings.DevicesLastSeen(when);
    }

    public static IReadOnlyList<RetentionOption> RetentionOptions() =>
    [
        new RetentionOption(Strings.RetentionOff(), 0),
        new RetentionOption(Strings.Retention1Hour(), 3600),
        new RetentionOption(Strings.Retention1Day(), 86400),
        new RetentionOption(Strings.Retention1Week(), 7 * 86400),
        new RetentionOption(Strings.Retention4Weeks(), 28 * 86400),
    ];

    public static string FormatRetentionLabel(long seconds)
    {
        foreach (var opt in RetentionOptions())
        {
            if (opt.Seconds == seconds) return opt.Label;
        }
        return FormatRetentionDuration(seconds);
    }

    public static string FormatRetentionDuration(long seconds)
    {
        const long minute = 60, hour = 3600, day = 86400, week = 604800;
        if (seconds <= 0) return Strings.RetentionDurationOff();
        if (seconds % week == 0) return Strings.RetentionWeeks((int)(seconds / week));
        if (seconds % day == 0) return Strings.RetentionDays((int)(seconds / day));
        if (seconds % hour == 0) return Strings.RetentionHours((int)(seconds / hour));
        if (seconds >= minute) return Strings.RetentionMinutes((int)(seconds / minute));
        return Strings.RetentionSeconds((int)seconds);
    }

    public static IReadOnlyList<MuteOption> MuteOptions() =>
    [
        new MuteOption(Strings.Mute5Minutes(), now => now.AddMinutes(5).ToUnixTimeSeconds()),
        new MuteOption(Strings.Mute1Hour(), now => now.AddHours(1).ToUnixTimeSeconds()),
        new MuteOption(Strings.Mute1Day(), now => now.AddDays(1).ToUnixTimeSeconds()),
        new MuteOption(Strings.Mute1Week(), now => now.AddDays(7).ToUnixTimeSeconds()),
        new MuteOption(Strings.MuteForever(), _ => EngineConstants.MutedForever),
    ];

    public static bool IsMutedAt(long mutedUntil, DateTimeOffset now) =>
        mutedUntil == EngineConstants.MutedForever || mutedUntil > now.ToUnixTimeSeconds();

    public static (bool Muted, string Subtitle) FormatMuteSubtitle(long mutedUntil, DateTimeOffset now)
    {
        if (mutedUntil == EngineConstants.MutedForever)
        {
            return (true, Strings.MuteForeverTapToUnmute());
        }
        if (mutedUntil > now.ToUnixTimeSeconds())
        {
            var t = SafeUnixTime(mutedUntil);
            string when = SameLocalDay(t, now)
                ? t.ToString("h:mm tt", CultureInfo.CurrentCulture)
                : t.ToString("MMM d, h:mm tt", CultureInfo.CurrentCulture);
            return (true, Strings.MuteUntilTapToUnmute(when));
        }
        return (false, Strings.MuteUnmutedSubtitle());
    }

    public static string FormatOverrideLabel(bool @override, bool enabled, bool defaultVal)
    {
        if (!@override)
        {
            return Strings.OverrideDefault(defaultVal ? Strings.OverrideOn() : Strings.OverrideOff());
        }
        return enabled ? Strings.OverrideOn() : Strings.OverrideOff();
    }

    public static string FormatSystemUpdate(SystemEventInfo sys, string selfId, Func<string, string> resolveName)
    {
        string ActorName(string id)
        {
            if (!EngineConstants.IsEmptyId(selfId) && string.Equals(id, selfId, StringComparison.OrdinalIgnoreCase))
            {
                return Strings.ConvSysYou();
            }
            string n = resolveName(id);
            return string.IsNullOrEmpty(n) ? Strings.ConvSysSomeone() : n;
        }

        string TargetName(string id, string fallback)
        {
            if (!EngineConstants.IsEmptyId(selfId) && string.Equals(id, selfId, StringComparison.OrdinalIgnoreCase))
            {
                return Strings.ConvSysYouObject();
            }
            string n = resolveName(id);
            if (!string.IsNullOrEmpty(n)) return n;
            return string.IsNullOrEmpty(fallback) ? Strings.ConvSysSomeone() : fallback;
        }

        string actor = ActorName(sys.Actor);
        return sys.Kind switch
        {
            SystemEventKind.RetentionChanged => sys.Retention <= 0
                ? Strings.ConvSysRetentionOff(actor)
                : Strings.ConvSysRetentionSet(actor, FormatRetentionDuration(sys.Retention)),
            SystemEventKind.HistoryCleared => Strings.ConvSysHistoryCleared(actor),
            SystemEventKind.GroupCreated => Strings.ConvSysGroupCreated(actor),
            SystemEventKind.GroupRenamed => Strings.ConvSysGroupRenamed(actor, sys.Text),
            SystemEventKind.UserInvited => Strings.ConvSysUserInvited(actor, TargetName(sys.Target, sys.Text)),
            SystemEventKind.UserRemoved => string.Equals(sys.Actor, sys.Target, StringComparison.OrdinalIgnoreCase)
                ? Strings.ConvSysUserLeft(actor)
                : Strings.ConvSysUserRemoved(actor, TargetName(sys.Target, sys.Text)),
            SystemEventKind.InviteRevoked => Strings.ConvSysInviteRevoked(actor, TargetName(sys.Target, sys.Text)),
            SystemEventKind.InviteAccepted => Strings.ConvSysInviteAccepted(actor),
            SystemEventKind.InviteRejected => Strings.ConvSysInviteRejected(actor),
            SystemEventKind.AdminPromoted => Strings.ConvSysAdminPromoted(actor, TargetName(sys.Target, sys.Text)),
            SystemEventKind.AdminDemoted => Strings.ConvSysAdminDemoted(actor, TargetName(sys.Target, sys.Text)),
            SystemEventKind.UserMgmtRestricted => Strings.ConvSysUserManagementRestricted(actor),
            SystemEventKind.UserMgmtUnrestricted => Strings.ConvSysUserManagementUnrestricted(actor),
            SystemEventKind.GroupEditsRestricted => Strings.ConvSysGroupEditsRestricted(actor),
            SystemEventKind.GroupEditsUnrestricted => Strings.ConvSysGroupEditsUnrestricted(actor),
            SystemEventKind.PostingRestricted => Strings.ConvSysPostingRestricted(actor),
            SystemEventKind.PostingUnrestricted => Strings.ConvSysPostingUnrestricted(actor),
            SystemEventKind.UserBlockedGroup => Strings.ConvSysUserBlockedGroup(actor),
            SystemEventKind.GroupImageChanged => Strings.ConvSysGroupImageChanged(actor),
            SystemEventKind.UserNameChanged => (!EngineConstants.IsEmptyId(selfId) && string.Equals(sys.Actor, selfId, StringComparison.OrdinalIgnoreCase))
                ? Strings.ConvSysUserRenamedSelf(sys.Text)
                : Strings.ConvSysUserRenamed(string.IsNullOrEmpty(sys.OldText) ? Strings.ConvSysSomeone() : sys.OldText, sys.Text),
            SystemEventKind.UserImageChanged => (!EngineConstants.IsEmptyId(selfId) && string.Equals(sys.Actor, selfId, StringComparison.OrdinalIgnoreCase))
                ? Strings.ConvSysUserImageChangedSelf()
                : Strings.ConvSysUserImageChanged(actor),
            _ => Strings.ConvSysUnknown(),
        };
    }

    public static string DeliveryStatusLabel(DeliveryState state) => state switch
    {
        DeliveryState.OnDevice => Strings.ConvStatusOnDevice(),
        DeliveryState.Synced => Strings.ConvStatusSynced(),
        DeliveryState.Delivered => Strings.ConvStatusDelivered(),
        DeliveryState.Read => Strings.ConvStatusRead(),
        DeliveryState.Undeliverable => Strings.ConvStatusUndeliverable(),
        _ => string.Empty,
    };

    public static (string Preview, bool Truncated) TruncateMessageText(string text)
    {
        if (string.IsNullOrEmpty(text)) return (string.Empty, false);
        bool truncated = false;
        string[] lines = text.Split('\n');
        if (lines.Length > MessageTruncLines)
        {
            text = string.Join('\n', lines[..MessageTruncLines]);
            truncated = true;
        }
        var runes = text.EnumerateRunes();
        int count = 0;
        var sb = new StringBuilder();
        foreach (Rune r in runes)
        {
            if (count >= MessageTruncRunes)
            {
                truncated = true;
                break;
            }
            sb.Append(r.ToString());
            count++;
        }
        if (truncated)
        {
            return (sb.ToString().TrimEnd() + "…", true);
        }
        return (text, false);
    }

    public static string SanitizeFilename(string? name)
    {
        if (string.IsNullOrWhiteSpace(name)) return "attachment";
        string norm = name.Replace('\\', '/');
        int idx = norm.LastIndexOf('/');
        string baseName = idx >= 0 ? norm[(idx + 1)..] : norm;
        var sb = new StringBuilder(baseName.Length);
        foreach (char c in baseName)
        {
            if (c < 0x20 || c == 0x7f || c is '/' or '\\' or ':' or '*' or '?' or '"' or '<' or '>' or '|')
            {
                continue;
            }
            sb.Append(c);
        }
        string cleaned = sb.ToString().Trim().TrimStart('.');
        return string.IsNullOrEmpty(cleaned) ? "attachment" : cleaned;
    }

    public static bool IsVideoFilename(string? name)
    {
        if (string.IsNullOrEmpty(name)) return false;
        string ext = Path.GetExtension(name).ToLowerInvariant();
        return ext is ".mp4" or ".m4v" or ".mov" or ".webm" or ".mkv" or ".ogv" or ".avi";
    }

    public static string FormatFileSize(long size)
    {
        if (size < 0) size = 0;
        const double kb = 1024, mb = 1024 * kb, gb = 1024 * mb;
        if (size >= gb) return $"{size / gb:0.0} GiB";
        if (size >= mb) return $"{size / mb:0.0} MiB";
        if (size >= kb) return $"{size / kb:0.0} KiB";
        return $"{size} B";
    }

    public static (string Title, string Body) FormatNotification(PostNotificationDto n, Func<string, string>? resolveName)
    {
        string author = n.AuthorName;
        if (resolveName is not null)
        {
            string resolved = resolveName(n.AuthorID);
            if (!string.IsNullOrEmpty(resolved)) author = resolved;
        }
        if (string.IsNullOrEmpty(author)) author = Strings.ConvSysSomeone();

        string content = n.Text;
        if (string.IsNullOrEmpty(content))
        {
            if (n.ImageCount > 0 && n.FileCount > 0) content = Strings.NotificationAttachmentMixed();
            else if (n.ImageCount > 0) content = Strings.NotificationAttachmentPhoto(n.ImageCount);
            else if (n.FileCount > 0) content = Strings.NotificationAttachmentFile(n.FileCount);
        }

        string title, body;
        switch (n.Kind)
        {
            case EngineConstants.NotificationGroupAdded:
                title = n.GroupName;
                body = Strings.NotificationGroupAdded();
                break;
            case EngineConstants.NotificationGroupInvited:
                title = n.GroupName;
                body = Strings.NotificationGroupInvited();
                break;
            case EngineConstants.NotificationGroupMessage:
                title = n.GroupName;
                body = Strings.NotificationGroupMessage(author, content);
                break;
            default:
                title = author;
                body = content;
                break;
        }
        if (string.IsNullOrEmpty(title)) title = Strings.AppName();
        return (title, body);
    }

    public static string FormatActionError(string? code, string? fallback) => code switch
    {
        EngineConstants.ErrorWrongPassword => Strings.SecurityErrorWrongPassword(),
        EngineConstants.ErrorPasswordRequired => Strings.SecurityErrorPasswordRequired(),
        EngineConstants.ErrorKeystoreUnavailable => Strings.SecurityErrorKeystoreUnavailable(),
        EngineConstants.ErrorKeystoreSecretMissing => Strings.SecurityErrorKeystoreMissing(),
        EngineConstants.ErrorRollUnfinished => Strings.SecurityErrorRestartFirst(),
        EngineConstants.ErrorInstallUnwrapped => Strings.SecurityRecoveryUnavailable(),
        EngineConstants.ErrorSyncRequestCancelled => string.Empty,
        EngineConstants.ErrorFileTooBig => Strings.ConvImageTooLarge(),
        EngineConstants.ErrorFileEmpty => Strings.ConvInvalidImage(),
        _ => Strings.SecurityErrorOther(fallback ?? string.Empty),
    };

    public static string FormatTypingLine(IReadOnlyList<string> names) => names.Count switch
    {
        0 => string.Empty,
        1 => Strings.ConvTypingOne(names[0]),
        2 => Strings.ConvTypingTwo(names[0], names[1]),
        _ => Strings.ConvTypingMany(),
    };

    public static string FormatUnreadBadge(int count) =>
        count <= 0 ? string.Empty : (count > 999 ? Strings.ThreadUnreadOverflow() : count.ToString(CultureInfo.InvariantCulture));
}
