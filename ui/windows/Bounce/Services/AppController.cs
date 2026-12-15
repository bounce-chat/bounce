using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.State;
using Microsoft.UI.Dispatching;

namespace Bounce.Services;

/// <summary>
/// Process-wide UI controller coordinating NativeEngine, coalesced UI event
/// draining, AppStore, PrefsStore, Presence heartbeats, Notifications, and Tray.
/// </summary>
public sealed class AppController : IDisposable
{
    private const int MaxEventsPerUiBurst = 256;

    private readonly DispatcherQueue _dispatcher;
    private readonly Dictionary<string, Action<ActionResultDto>> _actionCallbacks = new(StringComparer.OrdinalIgnoreCase);
    private readonly Dictionary<string, Action<string>> _addUserStringCallbacks = new(StringComparer.OrdinalIgnoreCase);
    private readonly Dictionary<string, Action<string>> _syncStringCallbacks = new(StringComparer.OrdinalIgnoreCase);
    private readonly Dictionary<string, Action<string>> _recoveryCodeCallbacks = new(StringComparer.OrdinalIgnoreCase);

    private int _drainScheduled;
    private bool _engineOpen;
    private bool _isForeground = true;
    private bool _activeThreadAtBottom = true;
    private DispatcherQueueTimer? _presenceTimer;
    private DispatcherQueueTimer? _minuteTimer;

    public AppStore Store { get; } = new();
    public string ConfigDirectory { get; }
    public UiPrefs Prefs { get; }
    public ImageCacheService Images { get; }
    public NotificationService Notifications { get; } = new();
    public TrayService Tray { get; } = new();

    public event Action<StoreChanges>? StoreUpdated;
    public event Action? ThemeOrLocaleChanged;
    public event Action? MinuteTick;

    public AppController(DispatcherQueue dispatcher)
    {
        _dispatcher = dispatcher;
        ConfigDirectory = NativeEngine.GetConfigDirectory();
        Prefs = PrefsStore.Load(ConfigDirectory);
        Strings.SetLocale(Prefs.Locale);
        Images = new ImageCacheService(dispatcher);

        Notifications.Initialize();
        Notifications.OpenThreadRequested += threadId => _dispatcher.TryEnqueue(() => OnNotificationOpenThread(threadId));
        Notifications.InlineReplyRequested += (threadId, text) => _dispatcher.TryEnqueue(() => OnNotificationInlineReply(threadId, text));
        Notifications.MarkReadRequested += threadId => _dispatcher.TryEnqueue(() => OnNotificationMarkRead(threadId));

        Tray.SetEnabled(Prefs.SystemTray);
        Strings.LocaleChanged += () => Tray.RefreshTooltip();
    }

    public event Action<string>? DeepLinkThreadRequested;

    public void SavePrefs() => PrefsStore.Save(ConfigDirectory, Prefs);

    public void SetTheme(string theme)
    {
        Prefs.Theme = theme;
        SavePrefs();
        ThemeOrLocaleChanged?.Invoke();
    }

    public void SetLocale(string tag)
    {
        Prefs.Locale = tag;
        Strings.SetLocale(tag);
        SavePrefs();
        ThemeOrLocaleChanged?.Invoke();
    }

    public void SetSystemTray(bool enabled)
    {
        Prefs.SystemTray = enabled;
        SavePrefs();
        Tray.SetEnabled(enabled);
    }

    public async Task<OpenStatus> OpenEngineAsync(string password)
    {
        NativeEngine.SetEventNotifier(ScheduleEventDrain);
        var status = await Task.Run(() => NativeEngine.Open(password));
        if (status.Ok)
        {
            _engineOpen = true;
            StartPresenceHeartbeat();
            ScheduleEventDrain();
        }
        return status;
    }

    public Task<OpenStatus> RecoverAsync(string recoveryCode, string newPassword) =>
        Task.Run(() => NativeEngine.Recover(recoveryCode, newPassword));

    public Task<OpenStatus> ResetAsync() =>
        Task.Run(() => NativeEngine.Reset());

    public void ShutdownEngine()
    {
        StopPresenceHeartbeat();
        NativeEngine.SetEventNotifier(null);
        if (_engineOpen)
        {
            _engineOpen = false;
            NativeEngine.Shutdown();
        }
    }

    // --- Action tracking ---

    public string RegisterAction(Action<ActionResultDto> callback)
    {
        string id = NativeEngine.NewId();
        _actionCallbacks[id] = callback;
        return id;
    }

    public string RegisterAddUserString(Action<string> onValue, Action<ActionResultDto>? onResult = null)
    {
        string id = NativeEngine.NewId();
        _addUserStringCallbacks[id] = onValue;
        if (onResult is not null) _actionCallbacks[id] = onResult;
        return id;
    }

    public string RegisterSyncString(Action<string> onValue, Action<ActionResultDto>? onResult = null)
    {
        string id = NativeEngine.NewId();
        _syncStringCallbacks[id] = onValue;
        if (onResult is not null) _actionCallbacks[id] = onResult;
        return id;
    }

    public string RegisterRecoveryCode(Action<string> onCode, Action<ActionResultDto>? onResult = null)
    {
        string id = NativeEngine.NewId();
        _recoveryCodeCallbacks[id] = onCode;
        if (onResult is not null) _actionCallbacks[id] = onResult;
        return id;
    }

    // --- Presence & thread focus ---

    public void SetForeground(bool foreground)
    {
        _isForeground = foreground;
        if (_engineOpen)
        {
            NativeEngine.Command("SetForeground", new { Value = foreground });
            if (foreground) NativeEngine.Command("CurrentDeviceActive");
        }
    }

    public void SetActiveThread(ThreadKey key)
    {
        Store.ActiveThread = key;
        if (!_engineOpen) return;
        string tid = key.IsEmpty ? EngineConstants.NilId : key.Id;
        NativeEngine.Command("SetActiveThread", new { ThreadID = tid });
        if (!key.IsEmpty)
        {
            long now = DateTimeOffset.UtcNow.ToUnixTimeSeconds();
            if (key.Kind == ThreadKind.DirectMessage)
            {
                NativeEngine.Command("UserConnectionDesired", new { UserID = key.Id });
                NativeEngine.Command("SetDMLastOpened", new { UserID = key.Id, Timestamp = now });
            }
            else
            {
                NativeEngine.Command("GroupConnectionDesired", new { GroupID = key.Id });
                NativeEngine.Command("SetGroupLastOpened", new { GroupID = key.Id, Timestamp = now });
            }
        }
    }

    public void SetScrolledDown(ThreadKey key, bool atBottom)
    {
        _activeThreadAtBottom = atBottom;
        if (_engineOpen && !key.IsEmpty)
        {
            NativeEngine.Command("SetScrolledDown", new { ThreadID = key.Id, Value = atBottom });
        }
    }

    public void RequestOlderHistoryIfNeeded(ThreadKey key)
    {
        if (!_engineOpen || key.IsEmpty) return;
        if (!Store.Timelines.TryGetValue(key, out var tl)) return;
        if (!tl.HasMore || tl.LoadingOlder || tl.NextCursor is null || !tl.NextCursor.IsSet) return;

        tl.LoadingOlder = true;
        NativeEngine.Command("LoadThreadHistory", new
        {
            ThreadID = key.Id,
            IsGroup = key.Kind == ThreadKind.Group,
            BeforeTimestamp = tl.NextCursor.Timestamp,
            BeforeSavedAt = tl.NextCursor.SavedAt,
            BeforeID = tl.NextCursor.ID,
            Limit = EngineConstants.DefaultThreadHistoryPageSize,
        });
    }

    private void StartPresenceHeartbeat()
    {
        StopPresenceHeartbeat();
        _presenceTimer = _dispatcher.CreateTimer();
        _presenceTimer.Interval = TimeSpan.FromSeconds(30);
        _presenceTimer.Tick += (_, _) =>
        {
            if (_engineOpen && _isForeground)
            {
                NativeEngine.Command("CurrentDeviceActive");
            }
        };
        _presenceTimer.Start();

        _minuteTimer = _dispatcher.CreateTimer();
        _minuteTimer.Interval = TimeSpan.FromSeconds(60);
        _minuteTimer.Tick += (_, _) =>
        {
            if (_engineOpen)
            {
                MinuteTick?.Invoke();
            }
        };
        _minuteTimer.Start();

        NativeEngine.Command("SetForeground", new { Value = _isForeground });
    }

    private void StopPresenceHeartbeat()
    {
        if (_presenceTimer is not null)
        {
            _presenceTimer.Stop();
            _presenceTimer = null;
        }
        if (_minuteTimer is not null)
        {
            _minuteTimer.Stop();
            _minuteTimer = null;
        }
    }

    // --- Coalesced event burst drain ---

    private void ScheduleEventDrain()
    {
        if (Interlocked.Exchange(ref _drainScheduled, 1) == 0)
        {
            _dispatcher.TryEnqueue(DispatcherQueuePriority.Normal, DrainEventBurst);
        }
    }

    private void DrainEventBurst()
    {
        Interlocked.Exchange(ref _drainScheduled, 0);
        var changes = new StoreChanges();
        int count = 0;
        while (count < MaxEventsPerUiBurst && NativeEngine.TryDequeueEvent(out var pkt) && pkt is not null)
        {
            Store.ApplyEventInto(pkt.EventType, pkt.PayloadJson, changes);
            count++;
        }

        // Re-schedule if more events remain so UI paint/input stay responsive.
        if (count >= MaxEventsPerUiBurst)
        {
            ScheduleEventDrain();
        }
        if (count == 0) return;

        // Reopen hidden DMs automatically on new live/non-initial-sync activity.
        foreach (string uid in changes.ReopenDMUserIds)
        {
            NativeEngine.Command("SetOpenDM", new { UserID = uid, Open = true, ActionID = string.Empty });
        }

        // Invalidate decoded image cache for newly completed files.
        foreach (string fid in changes.CompletedFiles)
        {
            Images.InvalidateFile(fid);
        }

        // Dispatch notifications.
        foreach (var n in changes.NotificationsToPost)
        {
            Notifications.Post(n, Store.ResolveUserName);
        }
        foreach (string id in changes.NotificationsToClear)
        {
            Notifications.Clear(id);
        }

        // Dispatch action payload callbacks before ActionResult.
        foreach (var aus in changes.AddUserStrings)
        {
            if (_addUserStringCallbacks.Remove(aus.ActionID, out var cb)) cb(aus.Value);
        }
        foreach (var ss in changes.SyncStrings)
        {
            if (_syncStringCallbacks.Remove(ss.ActionID, out var cb)) cb(ss.Value);
        }
        foreach (var rc in changes.RecoveryCodes)
        {
            if (_recoveryCodeCallbacks.Remove(rc.ActionID, out var cb)) cb(rc.Code);
        }
        foreach (var res in changes.ActionResults)
        {
            if (_actionCallbacks.Remove(res.ActionID, out var cb)) cb(res);
        }

        StoreUpdated?.Invoke(changes);
    }

    private void OnNotificationOpenThread(string threadId) => DeepLinkThreadRequested?.Invoke(threadId);

    private void OnNotificationInlineReply(string threadId, string text)
    {
        if (!_engineOpen) return;
        string aid = NativeEngine.NewId();
        if (Store.Groups.ContainsKey(threadId))
        {
            NativeEngine.Command("SendGroupMessage", new { ThreadID = threadId, Text = text, ActionID = aid });
        }
        else if (Store.Users.ContainsKey(threadId))
        {
            NativeEngine.Command("SendDirectMessage", new { ThreadID = threadId, Text = text, ActionID = aid });
        }
    }

    private void OnNotificationMarkRead(string threadId)
    {
        if (!_engineOpen) return;
        if (Store.Groups.ContainsKey(threadId))
        {
            Store.MarkAllReadLocal(new ThreadKey(ThreadKind.Group, threadId));
            NativeEngine.Command("MarkAllGroupMessagesAsRead", new { GroupID = threadId });
        }
        else if (Store.Users.ContainsKey(threadId))
        {
            Store.MarkAllReadLocal(new ThreadKey(ThreadKind.DirectMessage, threadId));
            NativeEngine.Command("MarkAllDirectMessagesAsRead", new { UserID = threadId });
        }
    }

    public void Dispose()
    {
        ShutdownEngine();
        Notifications.Dispose();
        Tray.Dispose();
        Images.Clear();
    }
}
