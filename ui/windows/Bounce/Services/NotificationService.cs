using Bounce.I18n;
using Bounce.Models;
using Bounce.Util;
using Microsoft.Windows.AppNotifications;
using System.Security;

namespace Bounce.Services;

/// <summary>
/// Native Windows 11/10 Toast notifications via Microsoft.Windows.AppNotifications.
/// Completely replaces the legacy Fyne PowerShell notifier (eliminating SA2-01).
/// </summary>
public sealed class NotificationService : IDisposable
{
    private bool _registered;
    private readonly HashSet<string> _activeTags = new(StringComparer.Ordinal);

    public event Action<string>? OpenThreadRequested;
    public event Action<string, string>? InlineReplyRequested;
    public event Action<string>? MarkReadRequested;

    public void Initialize()
    {
        if (_registered) return;
        try
        {
            var mgr = AppNotificationManager.Default;
            mgr.NotificationInvoked += OnNotificationInvoked;
            mgr.Register();
            _registered = true;
        }
        catch
        {
            // Non-fatal in headless / restricted environments.
        }
    }

    public void Post(PostNotificationDto dto, Func<string, string>? resolveName)
    {
        if (!_registered) return;
        try
        {
            var (title, body) = DateFormatting.FormatNotification(dto, resolveName);
            string safeTitle = SecurityElement.Escape(title) ?? string.Empty;
            string safeBody = SecurityElement.Escape(body) ?? string.Empty;
            string safeThread = SecurityElement.Escape(dto.OpenThread) ?? string.Empty;
            string safeReplyPlaceholder = SecurityElement.Escape(Strings.NotificationReplyHint()) ?? string.Empty;
            string safeSend = SecurityElement.Escape(Strings.NotificationReply()) ?? "Reply";
            string safeMarkRead = SecurityElement.Escape(Strings.NotificationMarkRead()) ?? "Mark read";

            bool canReply = dto.Kind is EngineConstants.NotificationDirectMessage or EngineConstants.NotificationGroupMessage;
            string actionsXml = canReply
                ? $"""
                   <actions>
                     <input id="replyText" type="text" placeHolderContent="{safeReplyPlaceholder}" />
                     <action content="{safeSend}" arguments="action=reply&amp;thread={safeThread}" activationType="foreground" hint-inputId="replyText" />
                     <action content="{safeMarkRead}" arguments="action=markread&amp;thread={safeThread}" activationType="foreground" />
                   </actions>
                   """
                : string.Empty;

            string xml = $"""
                <toast launch="action=open&amp;thread={safeThread}">
                  <visual>
                    <binding template="ToastGeneric">
                      <text>{safeTitle}</text>
                      <text>{safeBody}</text>
                    </binding>
                  </visual>
                  {actionsXml}
                </toast>
                """;

            var notif = new AppNotification(xml);
            string tag = MakeSafeTag(dto.ID);
            notif.Tag = tag;
            notif.Group = "bounce";
            AppNotificationManager.Default.Show(notif);
            _activeTags.Add(tag);
        }
        catch
        {
            // Ignore notification delivery errors.
        }
    }

    public void Clear(string notificationId)
    {
        if (!_registered || string.IsNullOrEmpty(notificationId)) return;
        try
        {
            string tag = MakeSafeTag(notificationId);
            _ = AppNotificationManager.Default.RemoveByTagAndGroupAsync(tag, "bounce");
            _activeTags.Remove(tag);
        }
        catch
        {
        }
    }

    public void ClearAll()
    {
        if (!_registered) return;
        try
        {
            _ = AppNotificationManager.Default.RemoveAllAsync();
            _activeTags.Clear();
        }
        catch
        {
        }
    }

    private void OnNotificationInvoked(AppNotificationManager sender, AppNotificationActivatedEventArgs args)
    {
        try
        {
            string raw = args.Argument ?? string.Empty;
            var parts = ParseQuery(raw);
            parts.TryGetValue("action", out string? action);
            parts.TryGetValue("thread", out string? thread);
            if (string.IsNullOrEmpty(thread)) return;

            if (action == "reply" && args.UserInput.TryGetValue("replyText", out string? reply) && !string.IsNullOrWhiteSpace(reply))
            {
                InlineReplyRequested?.Invoke(thread, reply);
            }
            else if (action == "markread")
            {
                MarkReadRequested?.Invoke(thread);
            }
            else
            {
                OpenThreadRequested?.Invoke(thread);
            }
        }
        catch
        {
        }
    }

    private static string MakeSafeTag(string id)
    {
        // Windows Toast Tag is limited to 64 characters.
        return id.Length <= 60 ? id : id[..60];
    }

    private static Dictionary<string, string> ParseQuery(string s)
    {
        var map = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
        foreach (string pair in s.Split('&', StringSplitOptions.RemoveEmptyEntries))
        {
            int eq = pair.IndexOf('=');
            if (eq > 0)
            {
                map[Uri.UnescapeDataString(pair[..eq])] = Uri.UnescapeDataString(pair[(eq + 1)..]);
            }
        }
        return map;
    }

    public void Dispose()
    {
        if (!_registered) return;
        _registered = false;
        try
        {
            AppNotificationManager.Default.NotificationInvoked -= OnNotificationInvoked;
            AppNotificationManager.Default.Unregister();
        }
        catch
        {
        }
    }
}
