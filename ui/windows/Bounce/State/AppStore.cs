using Bounce.I18n;
using Bounce.Models;
using Bounce.Util;
using System.Text.Json;

namespace Bounce.State;

public enum ThreadKind
{
    DirectMessage = 1,
    Group = 2,
}

public readonly record struct ThreadKey(ThreadKind Kind, string Id)
{
    public bool IsEmpty => string.IsNullOrEmpty(Id);
    public override string ToString() => $"{Kind}:{Id}";
}

public enum TimelineKind
{
    Message = 1,
    System = 2,
}

public sealed class TimelineItem
{
    public string Id { get; set; } = string.Empty;
    public TimelineKind Kind { get; set; }
    public string FrameType { get; set; } = string.Empty;
    public string Author { get; set; } = string.Empty;
    public long Timestamp { get; set; }
    public long SavedAt { get; set; }
    public long ExpiresAt { get; set; }
    public string Text { get; set; } = string.Empty;
    public bool Seen { get; set; }
    public bool Undeliverable { get; set; }
    public bool Pending { get; set; }
    public string ActionId { get; set; } = string.Empty;
    public List<ImageAttachmentDto> Images { get; set; } = [];
    public List<FileAttachmentDto> Files { get; set; } = [];
    public List<ReadReceiptDto> ReadReceipts { get; set; } = [];
    public List<string> DeliveredTo { get; set; } = [];
    public SystemEventInfo? SystemEvent { get; set; }
    public int Stamp { get; set; }
}

public sealed class ThreadTimeline
{
    public List<TimelineItem> Items { get; } = [];
    public bool HasMore { get; set; }
    public HistoryCursorDto? NextCursor { get; set; }
    public bool LoadingOlder { get; set; }
    public int UnloadedUnread { get; set; }
    public int Revision { get; set; }
    public int LastPrependedCount { get; set; }
}

public sealed record ThreadRowSummary(
    ThreadKey Key,
    string Title,
    string ImageId,
    bool IsNoteToSelf,
    bool IsOnline,
    bool IsMuted,
    bool IsPendingInvite,
    string PreviewText,
    bool PreviewIsTyping,
    bool PreviewIsDraft,
    long SortTimestamp,
    long DisplayTimestamp,
    int UnreadCount,
    DeliveryState OutgoingDelivery);

public enum SubviewKind
{
    None,
    Contacts,
    AddContact,
    NewGroup,
    MyDevices,
    LinkDevice,
    Settings,
    ContactProfile,
    GroupInfo,
}

public readonly record struct SubviewDestination(SubviewKind Kind, string TargetId = "");

/// <summary>
/// Change mask returned when applying a batch of engine events so UI views
/// only re-render the surfaces actually affected.
/// </summary>
public sealed class StoreChanges
{
    public bool InitialStateLoaded { get; set; }
    public bool ProfileChanged { get; set; }
    public bool BannersChanged { get; set; }
    public bool ThreadListChanged { get; set; }
    public bool ContactsChanged { get; set; }
    public bool DevicesChanged { get; set; }
    public bool SettingsChanged { get; set; }
    public bool SecurityChanged { get; set; }
    public bool SyncProgressChanged { get; set; }
    public bool QuitRequested { get; set; }
    public HashSet<ThreadKey> DirtyThreads { get; } = [];
    public HashSet<string> CompletedFiles { get; } = new(StringComparer.OrdinalIgnoreCase);
    public HashSet<string> ProgressFiles { get; } = new(StringComparer.OrdinalIgnoreCase);
    public List<string> ReopenDMUserIds { get; } = [];
    public List<UserDto> NewlyAddedUsers { get; } = [];
    public List<GroupDto> OpenedNewGroups { get; } = [];
    public List<GroupActorEventDto> RemovedFromGroups { get; } = [];
    public List<GroupActorEventDto> DeletedGroups { get; } = [];
    public List<string> RolledBackGroups { get; } = [];
    public List<PostNotificationDto> NotificationsToPost { get; } = [];
    public List<string> NotificationsToClear { get; } = [];
    public List<ActionResultDto> ActionResults { get; } = [];
    public List<ActionValueDto> AddUserStrings { get; } = [];
    public List<ActionValueDto> SyncStrings { get; } = [];
    public List<RecoveryCodeCreatedDto> RecoveryCodes { get; } = [];
    public List<string> UnmanageableEncryptedDevices { get; } = [];
    public List<string> ManageableEncryptedDevices { get; } = [];
    public List<(string Type, string Detail)> PairingSignals { get; } = [];
}

public sealed class AppStore
{
    private readonly Dictionary<string, (ThreadKey Key, TimelineItem Item)> _itemIndex = new(StringComparer.OrdinalIgnoreCase);
    private readonly List<SubviewDestination> _backStack = [];

    public bool HasInitialState { get; private set; }
    public bool DeviceRevoked { get; private set; }
    public bool NetworkOnline { get; private set; }
    public bool HasEverBeenOnline { get; private set; }
    public bool InitialSyncActive { get; private set; }
    public bool InitialSyncPreparing { get; private set; }
    public int InitialSyncCompleted { get; private set; }
    public int InitialSyncTotal { get; private set; }

    public SecurityStatusDto SecurityStatus { get; private set; } = new();
    public UserDto? Profile { get; private set; }
    public SettingsDto Settings { get; private set; } = new();

    public Dictionary<string, DeviceDto> Devices { get; } = new(StringComparer.OrdinalIgnoreCase);
    public Dictionary<string, UserDto> Users { get; } = new(StringComparer.OrdinalIgnoreCase);
    public Dictionary<string, GroupDto> Groups { get; } = new(StringComparer.OrdinalIgnoreCase);
    public Dictionary<string, bool> OnlineUsers { get; } = new(StringComparer.OrdinalIgnoreCase);
    public Dictionary<ThreadKey, ThreadTimeline> Timelines { get; } = [];
    public Dictionary<string, string> Drafts { get; } = new(StringComparer.OrdinalIgnoreCase);
    public Dictionary<string, double> FileProgress { get; } = new(StringComparer.OrdinalIgnoreCase);
    public Dictionary<string, HashSet<string>> TypingUsers { get; } = new(StringComparer.OrdinalIgnoreCase);
    public HashSet<string> ActiveUnmanageableDevices { get; } = new(StringComparer.OrdinalIgnoreCase);

    public string SelfId => Profile?.ID ?? string.Empty;

    public ThreadKey ActiveThread { get; set; }
    public SubviewDestination ActiveSubview { get; private set; }

    public bool IsSelf(string? id) =>
        !string.IsNullOrEmpty(SelfId) && string.Equals(SelfId, id, StringComparison.OrdinalIgnoreCase);

    public bool ShouldShowRecoveryBanner(bool dismissed)
    {
        if (dismissed || DeviceRevoked) return false;
        if (!SecurityStatus.KeystoreUsed && !SecurityStatus.PasswordSet) return false;
        if (SecurityStatus.RecoveryCodeCreatedAt != 0) return false;
        return Users.Count > 1;
    }

    // --- Subview back-stack (Section 6.3) ---

    public void PushSubview(SubviewDestination dest)
    {
        if (dest.Kind == SubviewKind.None)
        {
            ClearSubviews();
            return;
        }
        if (ActiveSubview == dest) return;

        if (ActiveSubview.Kind != SubviewKind.None)
        {
            int existing = _backStack.IndexOf(dest);
            if (existing >= 0)
            {
                // Unwind cycle back to existing position.
                _backStack.RemoveRange(existing, _backStack.Count - existing);
            }
            else
            {
                _backStack.Add(ActiveSubview);
            }
        }
        ActiveSubview = dest;
    }

    public SubviewDestination PopSubview()
    {
        while (_backStack.Count > 0)
        {
            var prev = _backStack[^1];
            _backStack.RemoveAt(_backStack.Count - 1);
            if (IsDestinationValid(prev))
            {
                ActiveSubview = prev;
                return prev;
            }
        }
        ActiveSubview = default;
        return default;
    }

    public void ClearSubviews()
    {
        _backStack.Clear();
        ActiveSubview = default;
    }

    public bool CanGoBack => _backStack.Count > 0 || ActiveSubview.Kind != SubviewKind.None;

    public bool IsDestinationValid(SubviewDestination dest) => dest.Kind switch
    {
        SubviewKind.None => true,
        SubviewKind.AddContact => !DeviceRevoked,
        SubviewKind.MyDevices => !DeviceRevoked,
        SubviewKind.LinkDevice => !DeviceRevoked,
        SubviewKind.ContactProfile => !string.IsNullOrEmpty(dest.TargetId) && !IsSelf(dest.TargetId) && Users.ContainsKey(dest.TargetId),
        SubviewKind.GroupInfo => !string.IsNullOrEmpty(dest.TargetId) && Groups.ContainsKey(dest.TargetId),
        _ => true,
    };

    private void PruneInvalidNavigation()
    {
        _backStack.RemoveAll(d => !IsDestinationValid(d));
        if (!IsDestinationValid(ActiveSubview))
        {
            PopSubview();
        }
    }

    // --- Name & avatar lookup ---

    public string ResolveUserName(string? userId)
    {
        if (string.IsNullOrEmpty(userId)) return string.Empty;
        if (IsSelf(userId) && Profile is not null && !string.IsNullOrEmpty(Profile.Name))
        {
            return Profile.Name;
        }
        if (Users.TryGetValue(userId, out var u))
        {
            if (!string.IsNullOrWhiteSpace(u.Alias)) return u.Alias;
            if (!string.IsNullOrWhiteSpace(u.Name)) return u.Name;
        }
        foreach (var g in Groups.Values)
        {
            if (g.Users is not null)
            {
                foreach (var m in g.Users)
                {
                    if (string.Equals(m.ID, userId, StringComparison.OrdinalIgnoreCase) && !string.IsNullOrWhiteSpace(m.Name))
                    {
                        return m.Name;
                    }
                }
            }
            if (g.Invites is not null)
            {
                foreach (var inv in g.Invites)
                {
                    if (string.Equals(inv.ID, userId, StringComparison.OrdinalIgnoreCase) && !string.IsNullOrWhiteSpace(inv.Name))
                    {
                        return inv.Name;
                    }
                }
            }
        }
        return string.Empty;
    }

    public string ResolveUserAvatarId(string? userId)
    {
        if (string.IsNullOrEmpty(userId)) return string.Empty;
        if (IsSelf(userId) && Profile is not null)
        {
            if (!string.IsNullOrEmpty(Profile.LatestImageId)) return Profile.LatestImageId;
        }
        if (Users.TryGetValue(userId, out var u) && !string.IsNullOrEmpty(u.LatestImageId))
        {
            return u.LatestImageId;
        }
        foreach (var g in Groups.Values)
        {
            if (g.Users is null) continue;
            foreach (var m in g.Users)
            {
                if (string.Equals(m.ID, userId, StringComparison.OrdinalIgnoreCase) && !string.IsNullOrEmpty(m.LatestImageId))
                {
                    return m.LatestImageId;
                }
            }
        }
        return string.Empty;
    }

    public string DisplayNameForUser(UserDto u)
    {
        if (IsSelf(u.ID)) return Strings.ContactsNoteToSelf();
        if (!string.IsNullOrWhiteSpace(u.Alias)) return u.Alias;
        if (!string.IsNullOrWhiteSpace(u.Name)) return u.Name;
        return Strings.ContactUnnamed();
    }

    public bool IsGroupAdmin(GroupDto g, string userId)
    {
        if (g.Admins is null) return false;
        foreach (string id in g.Admins)
        {
            if (string.Equals(id, userId, StringComparison.OrdinalIgnoreCase)) return true;
        }
        return false;
    }

    public bool CanEditGroup(GroupDto g) => !g.RestrictGroupEdits || IsGroupAdmin(g, SelfId);
    public bool CanManageGroupUsers(GroupDto g) => !g.RestrictUserManagement || IsGroupAdmin(g, SelfId);
    public bool CanPostInGroup(GroupDto g) => !g.RestrictPosting || IsGroupAdmin(g, SelfId);

    // --- Event application ---

    public StoreChanges ApplyEvent(string eventType, string payloadJson)
    {
        var changes = new StoreChanges();
        ApplyEventInto(eventType, payloadJson, changes);
        return changes;
    }

    public void ApplyEventInto(string eventType, string payloadJson, StoreChanges changes)
    {
        var opts = EngineConstants.JsonOptions;
        switch (eventType)
        {
            case "InitialState":
                var init = JsonSerializer.Deserialize<InitialStateDto>(payloadJson, opts);
                if (init is not null) ApplyInitialState(init, changes);
                break;

            case "NetworkOnline":
                NetworkOnline = true;
                HasEverBeenOnline = true;
                changes.BannersChanged = true;
                break;

            case "NetworkOffline":
                NetworkOnline = false;
                changes.BannersChanged = true;
                break;

            case "Quit":
                changes.QuitRequested = true;
                break;

            case "ProfileSet":
                var ps = JsonSerializer.Deserialize<ProfileSetDto>(payloadJson, opts);
                if (ps?.User is not null)
                {
                    Profile = ps.User;
                    Users[ps.User.ID] = ps.User;
                }
                if (ps?.Device is not null) Devices[ps.Device.ID] = ps.Device;
                changes.PairingSignals.Add(("ProfileSet", ""));
                changes.ProfileChanged = true;
                changes.DevicesChanged = true;
                changes.ThreadListChanged = true;
                changes.ContactsChanged = true;
                break;

            case "SyncDeviceRequestAccepted":
                var acc = JsonSerializer.Deserialize<SyncDeviceRequestAcceptedDto>(payloadJson, opts);
                if (acc?.User is not null)
                {
                    Profile = acc.User;
                    Users[acc.User.ID] = acc.User;
                }
                if (acc?.Devices is not null)
                {
                    foreach (var d in acc.Devices) Devices[d.ID] = d;
                }
                if (acc?.References == true)
                {
                    InitialSyncActive = true;
                    InitialSyncPreparing = false;
                    InitialSyncCompleted = 0;
                    InitialSyncTotal = 0;
                    changes.SyncProgressChanged = true;
                    changes.BannersChanged = true;
                }
                changes.PairingSignals.Add(("SyncDeviceRequestAccepted", acc?.References == true ? "refs" : ""));
                changes.ProfileChanged = true;
                changes.DevicesChanged = true;
                break;

            case "NewSyncDeviceAdded":
                changes.PairingSignals.Add(("NewSyncDeviceAdded", ""));
                changes.DevicesChanged = true;
                break;

            case "SyncDeviceRequestRejected":
                var rej = JsonSerializer.Deserialize<PeerEventDto>(payloadJson, opts);
                changes.PairingSignals.Add(("SyncDeviceRequestRejected", rej?.Peer ?? ""));
                break;

            case "SyncDeviceProfileRefused":
                var refu = JsonSerializer.Deserialize<SyncRefusedDto>(payloadJson, opts);
                changes.PairingSignals.Add(("SyncDeviceProfileRefused", refu?.Reason ?? ""));
                break;

            case "InitialSyncStarting":
                InitialSyncActive = true;
                InitialSyncPreparing = false;
                InitialSyncCompleted = 0;
                InitialSyncTotal = 0;
                changes.SyncProgressChanged = true;
                changes.BannersChanged = true;
                break;

            case "InitialSyncProgress":
                var prog = JsonSerializer.Deserialize<InitialSyncProgressDto>(payloadJson, opts);
                if (prog is not null)
                {
                    InitialSyncActive = true;
                    InitialSyncPreparing = false;
                    InitialSyncCompleted = prog.Completed;
                    InitialSyncTotal = prog.Total;
                    changes.SyncProgressChanged = true;
                    changes.BannersChanged = true;
                }
                break;

            case "InitialSyncPreparing":
                InitialSyncActive = true;
                InitialSyncPreparing = true;
                changes.SyncProgressChanged = true;
                changes.BannersChanged = true;
                break;

            case "InitialSyncComplete":
                InitialSyncActive = false;
                InitialSyncPreparing = false;
                changes.SyncProgressChanged = true;
                changes.BannersChanged = true;
                changes.ThreadListChanged = true;
                changes.ContactsChanged = true;
                changes.DevicesChanged = true;
                changes.PairingSignals.Add(("InitialSyncComplete", ""));
                break;

            case "DeviceOnline":
                if (DeserializeId(payloadJson) is string dOn && Devices.TryGetValue(dOn, out var devOn))
                {
                    devOn.Online = true;
                    changes.DevicesChanged = true;
                }
                break;

            case "DeviceOffline":
                if (DeserializeId(payloadJson) is string dOff && Devices.TryGetValue(dOff, out var devOff))
                {
                    devOff.Online = false;
                    changes.DevicesChanged = true;
                }
                break;

            case "DeviceAdded":
                var dAdd = JsonSerializer.Deserialize<DeviceDto>(payloadJson, opts);
                if (dAdd is not null && !string.IsNullOrEmpty(dAdd.ID))
                {
                    Devices[dAdd.ID] = dAdd;
                    changes.DevicesChanged = true;
                }
                break;

            case "DeviceRevoked":
                if (DeserializeId(payloadJson) is string dRev)
                {
                    if (Devices.TryGetValue(dRev, out var revokedDev) && revokedDev.Local)
                    {
                        DeviceRevoked = true;
                        changes.BannersChanged = true;
                        PruneInvalidNavigation();
                    }
                    Devices.Remove(dRev);
                    ActiveUnmanageableDevices.Remove(dRev);
                    changes.DevicesChanged = true;
                }
                break;

            case "DeviceRenamed":
                var dRen = JsonSerializer.Deserialize<DeviceRenamedDto>(payloadJson, opts);
                if (dRen is not null && Devices.TryGetValue(dRen.ID, out var devRen))
                {
                    devRen.Name = dRen.Name;
                    changes.DevicesChanged = true;
                }
                break;

            case "DeviceLastSeen":
                var dSeen = JsonSerializer.Deserialize<DeviceLastSeenDto>(payloadJson, opts);
                if (dSeen is not null && Devices.TryGetValue(dSeen.ID, out var devSeen))
                {
                    devSeen.LastSeen = dSeen.LastSeen;
                    changes.DevicesChanged = true;
                }
                break;

            case "DeviceListenerAdded":
                var dLis = JsonSerializer.Deserialize<DeviceListenerAddedDto>(payloadJson, opts);
                if (dLis is not null && dLis.Listener is not null && Devices.TryGetValue(dLis.DeviceID, out var devLis))
                {
                    devLis.Listeners ??= new List<ListenerDto>();
                    if (!devLis.Listeners.Any(l => string.Equals(l.Network, dLis.Listener.Network, StringComparison.Ordinal)))
                    {
                        devLis.Listeners.Add(dLis.Listener);
                        changes.DevicesChanged = true;
                    }
                }
                break;

            case "EncryptedDeviceAdded":
                changes.PairingSignals.Add(("EncryptedDeviceAdded", ""));
                changes.DevicesChanged = true;
                break;

            case "EncryptedDeviceRejected":
                changes.PairingSignals.Add(("EncryptedDeviceRejected", ""));
                break;

            case "EncryptedDeviceUnmanageable":
                if (DeserializeId(payloadJson) is string unm && ActiveUnmanageableDevices.Add(unm))
                {
                    changes.UnmanageableEncryptedDevices.Add(unm);
                }
                break;

            case "EncryptedDeviceManageable":
                if (DeserializeId(payloadJson) is string mg)
                {
                    ActiveUnmanageableDevices.Remove(mg);
                    changes.ManageableEncryptedDevices.Add(mg);
                }
                break;

            case "AddUserRequestRejected":
                var aur = JsonSerializer.Deserialize<PeerEventDto>(payloadJson, opts);
                changes.PairingSignals.Add(("AddUserRequestRejected", aur?.Peer ?? ""));
                break;

            case "UserAdded":
                var ua = JsonSerializer.Deserialize<UserDto>(payloadJson, opts);
                if (ua is not null && !string.IsNullOrEmpty(ua.ID))
                {
                    Users[ua.ID] = ua;
                    changes.ContactsChanged = true;
                    changes.ThreadListChanged = true;
                    changes.BannersChanged = true;
                    changes.NewlyAddedUsers.Add(ua);
                }
                break;

            case "SetUserState":
                var sus = JsonSerializer.Deserialize<UserDto>(payloadJson, opts);
                if (sus is not null && !string.IsNullOrEmpty(sus.ID))
                {
                    Users[sus.ID] = sus;
                    if (IsSelf(sus.ID))
                    {
                        Profile = sus;
                        changes.ProfileChanged = true;
                    }
                    changes.ContactsChanged = true;
                    changes.ThreadListChanged = true;
                    changes.DirtyThreads.Add(new ThreadKey(ThreadKind.DirectMessage, sus.ID));
                }
                break;

            case "UserOnline":
                if (DeserializeId(payloadJson) is string uOn)
                {
                    OnlineUsers[uOn] = true;
                    changes.ContactsChanged = true;
                    changes.ThreadListChanged = true;
                    changes.DirtyThreads.Add(new ThreadKey(ThreadKind.DirectMessage, uOn));
                }
                break;

            case "UserOffline":
                if (DeserializeId(payloadJson) is string uOff)
                {
                    OnlineUsers[uOff] = false;
                    changes.ContactsChanged = true;
                    changes.ThreadListChanged = true;
                    changes.DirtyThreads.Add(new ThreadKey(ThreadKind.DirectMessage, uOff));
                }
                break;

            case "UserNameUpdated":
                var uName = JsonSerializer.Deserialize<UpdateUserUpdateNameDto>(payloadJson, opts);
                if (uName is not null)
                {
                    if (Users.TryGetValue(uName.User, out var u)) u.Name = uName.Name;
                    if (IsSelf(uName.User) && Profile is not null)
                    {
                        Profile.Name = uName.Name;
                        changes.ProfileChanged = true;
                    }
                    AddUserUpdateToRelevantThreads(uName.ID, uName.User, uName.Timestamp,
                        new SystemEventInfo(SystemEventKind.UserNameChanged, uName.User, Text: uName.Name, OldText: uName.OldName),
                        isInitialWindowFilter: false, changes);
                    changes.ContactsChanged = true;
                    changes.ThreadListChanged = true;
                }
                break;

            case "UserImageUpdated":
                var uImg = JsonSerializer.Deserialize<UpdateUserUpdateImageDto>(payloadJson, opts);
                if (uImg is not null)
                {
                    AddUserUpdateToRelevantThreads(uImg.ID, uImg.User, uImg.Timestamp,
                        new SystemEventInfo(SystemEventKind.UserImageChanged, uImg.User),
                        isInitialWindowFilter: false, changes);
                    changes.ContactsChanged = true;
                    changes.ThreadListChanged = true;
                }
                break;

            case "DisplayDirectMessage":
                var dm = JsonSerializer.Deserialize<MessageDto>(payloadJson, opts);
                if (dm is not null)
                {
                    var key = new ThreadKey(ThreadKind.DirectMessage, dm.Thread);
                    UpsertMessage(key, dm, EngineConstants.TypeDirectMessage, changes);
                    MaybeRequestReopenDM(dm.Thread, changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "DisplaySentDirectMessage":
                var sdm = JsonSerializer.Deserialize<MessageDto>(payloadJson, opts);
                if (sdm is not null)
                {
                    var key = new ThreadKey(ThreadKind.DirectMessage, sdm.Thread);
                    RemovePendingByActionId(key, sdm.ActionID);
                    UpsertMessage(key, sdm, EngineConstants.TypeDirectMessage, changes);
                    MaybeRequestReopenDM(sdm.Thread, changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "SetDMState":
                var sdms = JsonSerializer.Deserialize<SetDMStateDto>(payloadJson, opts);
                if (sdms is not null && sdms.State is not null && Users.TryGetValue(sdms.ID, out var dmUser))
                {
                    dmUser.State = sdms.State;
                    if (IsSelf(sdms.ID) && Profile is not null) Profile.State = sdms.State;
                    changes.ThreadListChanged = true;
                    changes.DirtyThreads.Add(new ThreadKey(ThreadKind.DirectMessage, sdms.ID));
                }
                break;

            case "DMHistory":
                var dmh = JsonSerializer.Deserialize<DMHistoryDto>(payloadJson, opts);
                if (dmh?.History is not null)
                {
                    IngestHistorySnapshot(dmh.History, isInitialState: false, changes);
                    changes.ThreadListChanged = true;
                    changes.DirtyThreads.Add(new ThreadKey(ThreadKind.DirectMessage, dmh.UserID));
                }
                break;

            case "DMRetentionChanged":
                var dmr = JsonSerializer.Deserialize<UpdateDMRetentionDto>(payloadJson, opts);
                if (dmr is not null)
                {
                    var key = new ThreadKey(ThreadKind.DirectMessage, dmr.Thread);
                    UpsertSystemItem(key, dmr.ID, EngineConstants.TypeUpdateDM, dmr.Timestamp, dmr.Seen,
                        new SystemEventInfo(SystemEventKind.RetentionChanged, dmr.Actor, Retention: dmr.Retention), changes);
                    MaybeRequestReopenDM(dmr.Thread, changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "DMChatHistoryCleared":
                var dmc = JsonSerializer.Deserialize<UpdateDMClearHistoryDto>(payloadJson, opts);
                if (dmc is not null)
                {
                    var key = new ThreadKey(ThreadKind.DirectMessage, dmc.Thread);
                    ClearTimelineBefore(key, dmc.ClearTime, changes);
                    UpsertSystemItem(key, dmc.ID, EngineConstants.TypeUpdateDM, dmc.Timestamp, dmc.Seen,
                        new SystemEventInfo(SystemEventKind.HistoryCleared, dmc.Actor), changes);
                    MaybeRequestReopenDM(dmc.Thread, changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "OpenNewGroupChat":
                var ng = JsonSerializer.Deserialize<GroupDto>(payloadJson, opts);
                if (ng is not null && !string.IsNullOrEmpty(ng.ID))
                {
                    Groups[ng.ID] = ng;
                    changes.OpenedNewGroups.Add(ng);
                    changes.ThreadListChanged = true;
                    changes.DirtyThreads.Add(new ThreadKey(ThreadKind.Group, ng.ID));
                }
                break;

            case "SetGroupState":
                var sgs = JsonSerializer.Deserialize<GroupDto>(payloadJson, opts);
                if (sgs is not null && !string.IsNullOrEmpty(sgs.ID))
                {
                    Groups[sgs.ID] = sgs;
                    changes.ThreadListChanged = true;
                    changes.DirtyThreads.Add(new ThreadKey(ThreadKind.Group, sgs.ID));
                }
                break;

            case "DisplayGroupMessage":
                var gm = JsonSerializer.Deserialize<MessageDto>(payloadJson, opts);
                if (gm is not null)
                {
                    var key = new ThreadKey(ThreadKind.Group, gm.Thread);
                    UpsertMessage(key, gm, EngineConstants.TypeGroupMessage, changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "DisplaySentGroupMessage":
                var sgm = JsonSerializer.Deserialize<MessageDto>(payloadJson, opts);
                if (sgm is not null)
                {
                    var key = new ThreadKey(ThreadKind.Group, sgm.Thread);
                    RemovePendingByActionId(key, sgm.ActionID);
                    UpsertMessage(key, sgm, EngineConstants.TypeGroupMessage, changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "InviteUser":
                var gi = JsonSerializer.Deserialize<UpdateGroupInviteUserDto>(payloadJson, opts);
                if (gi is not null)
                {
                    UpsertSystemItem(new ThreadKey(ThreadKind.Group, gi.Thread), gi.ID, EngineConstants.TypeUpdateGroup, gi.Timestamp, gi.Seen,
                        new SystemEventInfo(SystemEventKind.UserInvited, gi.Actor, Target: gi.User?.ID ?? "", Text: gi.User?.Name ?? ""), changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "RemoveUser":
                var gr = JsonSerializer.Deserialize<UpdateGroupRemoveUserDto>(payloadJson, opts);
                if (gr is not null)
                {
                    UpsertSystemItem(new ThreadKey(ThreadKind.Group, gr.Thread), gr.ID, EngineConstants.TypeUpdateGroup, gr.Timestamp, gr.Seen,
                        new SystemEventInfo(SystemEventKind.UserRemoved, gr.Actor, Target: gr.User), changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "RemovedFromGroup":
                var rfg = JsonSerializer.Deserialize<GroupActorEventDto>(payloadJson, opts);
                if (rfg is not null)
                {
                    RemoveGroupLocal(rfg.Group, changes);
                    changes.RemovedFromGroups.Add(rfg);
                }
                break;

            case "GroupDeleted":
                var gd = JsonSerializer.Deserialize<GroupActorEventDto>(payloadJson, opts);
                if (gd is not null)
                {
                    RemoveGroupLocal(gd.Group, changes);
                    changes.DeletedGroups.Add(gd);
                }
                break;

            case "RollbackGroup":
                if (DeserializeId(payloadJson) is string rbg)
                {
                    RemoveGroupLocal(rbg, changes);
                    changes.RolledBackGroups.Add(rbg);
                }
                break;

            case "RenameGroup":
                var rng = JsonSerializer.Deserialize<UpdateGroupNameDto>(payloadJson, opts);
                if (rng is not null)
                {
                    UpsertSystemItem(new ThreadKey(ThreadKind.Group, rng.Thread), rng.ID, EngineConstants.TypeUpdateGroup, rng.Timestamp, rng.Seen,
                        new SystemEventInfo(SystemEventKind.GroupRenamed, rng.Actor, Text: rng.Name), changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "GroupRetentionChanged":
                var grt = JsonSerializer.Deserialize<UpdateGroupRetentionDto>(payloadJson, opts);
                if (grt is not null)
                {
                    UpsertSystemItem(new ThreadKey(ThreadKind.Group, grt.Thread), grt.ID, EngineConstants.TypeUpdateGroup, grt.Timestamp, grt.Seen,
                        new SystemEventInfo(SystemEventKind.RetentionChanged, grt.Actor, Retention: grt.Retention), changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "GroupChatHistoryCleared":
                var gch = JsonSerializer.Deserialize<UpdateGroupClearHistoryDto>(payloadJson, opts);
                if (gch is not null)
                {
                    var key = new ThreadKey(ThreadKind.Group, gch.Thread);
                    ClearTimelineBefore(key, gch.ClearTime, changes);
                    UpsertSystemItem(key, gch.ID, EngineConstants.TypeUpdateGroup, gch.Timestamp, gch.Seen,
                        new SystemEventInfo(SystemEventKind.HistoryCleared, gch.Actor), changes);
                    changes.ThreadListChanged = true;
                }
                break;

            case "AdminPromoted":
                ApplyGroupTargetUpdate(payloadJson, SystemEventKind.AdminPromoted, changes);
                break;
            case "AdminDemoted":
                ApplyGroupTargetUpdate(payloadJson, SystemEventKind.AdminDemoted, changes);
                break;
            case "GroupInviteRevoked":
                ApplyGroupTargetUpdate(payloadJson, SystemEventKind.InviteRevoked, changes);
                break;
            case "UserManagementRestricted":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.UserMgmtRestricted, changes);
                break;
            case "UserManagementUnrestricted":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.UserMgmtUnrestricted, changes);
                break;
            case "GroupEditsRestricted":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.GroupEditsRestricted, changes);
                break;
            case "GroupEditsUnrestricted":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.GroupEditsUnrestricted, changes);
                break;
            case "PostingRestricted":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.PostingRestricted, changes);
                break;
            case "PostingUnrestricted":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.PostingUnrestricted, changes);
                break;
            case "UserBlockedGroup":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.UserBlockedGroup, changes);
                break;
            case "UserChangedGroupImage":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.GroupImageChanged, changes);
                break;
            case "GroupInviteAccepted":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.InviteAccepted, changes);
                break;
            case "GroupInviteRejected":
                ApplyGroupActorUpdate(payloadJson, SystemEventKind.InviteRejected, changes);
                break;

            case "DeleteItem":
                if (DeserializeId(payloadJson) is string delId && _itemIndex.TryGetValue(delId, out var delEntry))
                {
                    _itemIndex.Remove(delId);
                    if (Timelines.TryGetValue(delEntry.Key, out var tl))
                    {
                        tl.Items.Remove(delEntry.Item);
                        tl.Revision++;
                        changes.DirtyThreads.Add(delEntry.Key);
                        changes.ThreadListChanged = true;
                    }
                }
                break;

            case "MessageDelivered":
                var md = JsonSerializer.Deserialize<MessageDeliveredDto>(payloadJson, opts);
                if (md is not null && _itemIndex.TryGetValue(md.MessageID, out var mdEntry))
                {
                    if (!ContainsId(mdEntry.Item.DeliveredTo, md.UserID))
                    {
                        mdEntry.Item.DeliveredTo.Add(md.UserID);
                        mdEntry.Item.Stamp++;
                        if (Timelines.TryGetValue(mdEntry.Key, out var tl))
                        {
                            tl.Revision++;
                            changes.DirtyThreads.Add(mdEntry.Key);
                            if (tl.Items.Count > 0 && ReferenceEquals(tl.Items[^1], mdEntry.Item))
                            {
                                changes.ThreadListChanged = true;
                            }
                        }
                    }
                }
                break;

            case "MarkMessageUndeliverable":
                if (DeserializeId(payloadJson) is string undelId && _itemIndex.TryGetValue(undelId, out var uEntry))
                {
                    uEntry.Item.Undeliverable = true;
                    uEntry.Item.Stamp++;
                    if (Timelines.TryGetValue(uEntry.Key, out var tl))
                    {
                        tl.Revision++;
                        changes.DirtyThreads.Add(uEntry.Key);
                        if (tl.Items.Count > 0 && ReferenceEquals(tl.Items[^1], uEntry.Item))
                        {
                            changes.ThreadListChanged = true;
                        }
                    }
                }
                break;

            case "MessageSeen":
                if (DeserializeId(payloadJson) is string seenId && _itemIndex.TryGetValue(seenId, out var sEntry))
                {
                    if (!sEntry.Item.Seen)
                    {
                        sEntry.Item.Seen = true;
                        sEntry.Item.Stamp++;
                        if (Timelines.TryGetValue(sEntry.Key, out var tl)) tl.Revision++;
                        changes.DirtyThreads.Add(sEntry.Key);
                        changes.ThreadListChanged = true;
                    }
                }
                break;

            case "ReceivedReadReceipt":
                var rr = JsonSerializer.Deserialize<ReadReceiptDto>(payloadJson, opts);
                if (rr is not null && _itemIndex.TryGetValue(rr.Target, out var rrEntry))
                {
                    if (!rrEntry.Item.ReadReceipts.Any(x => string.Equals(x.Actor, rr.Actor, StringComparison.OrdinalIgnoreCase)))
                    {
                        rrEntry.Item.ReadReceipts.Add(rr);
                        rrEntry.Item.Stamp++;
                        if (Timelines.TryGetValue(rrEntry.Key, out var tl))
                        {
                            tl.Revision++;
                            changes.DirtyThreads.Add(rrEntry.Key);
                            if (tl.Items.Count > 0 && ReferenceEquals(tl.Items[^1], rrEntry.Item))
                            {
                                changes.ThreadListChanged = true;
                            }
                        }
                    }
                }
                break;

            case "ShowTypingIndicator":
                var st = JsonSerializer.Deserialize<TypingEventDto>(payloadJson, opts);
                if (st is not null && !string.IsNullOrEmpty(st.ThreadID) && !IsSelf(st.UserID))
                {
                    if (!TypingUsers.TryGetValue(st.ThreadID, out var set))
                    {
                        set = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
                        TypingUsers[st.ThreadID] = set;
                    }
                    if (set.Add(st.UserID))
                    {
                        changes.ThreadListChanged = true;
                        MarkTypingThreadDirty(st.ThreadID, changes);
                    }
                }
                break;

            case "HideTypingIndicator":
                var ht = JsonSerializer.Deserialize<TypingEventDto>(payloadJson, opts);
                if (ht is not null && TypingUsers.TryGetValue(ht.ThreadID, out var hset) && hset.Remove(ht.UserID))
                {
                    changes.ThreadListChanged = true;
                    MarkTypingThreadDirty(ht.ThreadID, changes);
                }
                break;

            case "CatchUpMessages":
                var cu = JsonSerializer.Deserialize<CatchUpMessagesDto>(payloadJson, opts);
                if (cu?.Update is not null) ApplyCatchUp(cu.Update, cu.InitialSync, changes);
                break;

            case "SetDraft":
                var dr = JsonSerializer.Deserialize<DraftDto>(payloadJson, opts);
                if (dr is not null)
                {
                    if (string.IsNullOrEmpty(dr.Text)) Drafts.Remove(dr.Thread);
                    else Drafts[dr.Thread] = dr.Text;
                    changes.ThreadListChanged = true;
                }
                break;

            case "ThreadHistoryPage":
                var page = JsonSerializer.Deserialize<ThreadHistoryPageDto>(payloadJson, opts);
                if (page is not null) ApplyThreadHistoryPage(page, changes);
                break;

            case "SetSettings":
                var setDto = JsonSerializer.Deserialize<SettingsDto>(payloadJson, opts);
                if (setDto is not null)
                {
                    Settings = setDto;
                    changes.SettingsChanged = true;
                }
                break;

            case "SetSecurityStatus":
                var secDto = JsonSerializer.Deserialize<SetSecurityStatusDto>(payloadJson, opts);
                if (secDto?.Status is not null)
                {
                    SecurityStatus = secDto.Status;
                    changes.SecurityChanged = true;
                    changes.BannersChanged = true;
                }
                break;

            case "FileCompleted":
                if (DeserializeId(payloadJson) is string fcId)
                {
                    FileProgress[fcId] = 1.0;
                    changes.CompletedFiles.Add(fcId);
                    changes.ThreadListChanged = true;
                }
                break;

            case "FileDownloadProgress":
                var fdp = JsonSerializer.Deserialize<FileProgressDto>(payloadJson, opts);
                if (fdp is not null && !string.IsNullOrEmpty(fdp.ID))
                {
                    FileProgress[fdp.ID] = fdp.Progress;
                    changes.ProgressFiles.Add(fdp.ID);
                }
                break;

            case "PostNotification":
                var pn = JsonSerializer.Deserialize<PostNotificationDto>(payloadJson, opts);
                if (pn is not null) changes.NotificationsToPost.Add(pn);
                break;

            case "ClearNotification":
                if (DeserializeId(payloadJson) is string cnId) changes.NotificationsToClear.Add(cnId);
                break;

            case "ActionResult":
                var ar = JsonSerializer.Deserialize<ActionResultDto>(payloadJson, opts);
                if (ar is not null) changes.ActionResults.Add(ar);
                break;

            case "AddUserString":
                var aus = JsonSerializer.Deserialize<ActionValueDto>(payloadJson, opts);
                if (aus is not null) changes.AddUserStrings.Add(aus);
                break;

            case "SyncString":
                var ss = JsonSerializer.Deserialize<ActionValueDto>(payloadJson, opts);
                if (ss is not null) changes.SyncStrings.Add(ss);
                break;

            case "RecoveryCodeCreated":
                var rcc = JsonSerializer.Deserialize<RecoveryCodeCreatedDto>(payloadJson, opts);
                if (rcc is not null) changes.RecoveryCodes.Add(rcc);
                break;
        }
    }

    private void ApplyInitialState(InitialStateDto init, StoreChanges changes)
    {
        _itemIndex.Clear();
        Devices.Clear();
        Users.Clear();
        Groups.Clear();
        Timelines.Clear();
        Drafts.Clear();
        FileProgress.Clear();
        TypingUsers.Clear();

        DeviceRevoked = init.DeviceRevoked;
        NetworkOnline = init.NetworkOnline;
        if (NetworkOnline) HasEverBeenOnline = true;
        SecurityStatus = init.SecurityStatus ?? new SecurityStatusDto();
        Profile = init.Profile;
        Settings = init.Settings ?? new SettingsDto();

        if (init.SyncDevices is not null)
        {
            foreach (var d in init.SyncDevices) Devices[d.ID] = d;
        }
        if (init.Users is not null)
        {
            foreach (var u in init.Users) Users[u.ID] = u;
        }
        if (Profile is not null && !Users.ContainsKey(Profile.ID))
        {
            Users[Profile.ID] = Profile;
        }
        if (init.Groups is not null)
        {
            foreach (var g in init.Groups) Groups[g.ID] = g;
        }

        IngestHistorySnapshot(init, isInitialState: true, changes);

        HasInitialState = true;
        changes.InitialStateLoaded = true;
        changes.ProfileChanged = true;
        changes.BannersChanged = true;
        changes.ThreadListChanged = true;
        changes.ContactsChanged = true;
        changes.DevicesChanged = true;
        changes.SettingsChanged = true;
        changes.SecurityChanged = true;
        PruneInvalidNavigation();
    }

    private void IngestHistorySnapshot(InitialStateDto snap, bool isInitialState, StoreChanges changes)
    {
        if (snap.FileProgress is not null)
        {
            foreach (var fp in snap.FileProgress) FileProgress[fp.ID] = fp.Progress;
        }
        if (snap.Drafts is not null)
        {
            foreach (var d in snap.Drafts)
            {
                if (!string.IsNullOrEmpty(d.Text)) Drafts[d.Thread] = d.Text;
            }
        }

        // Apply ThreadStates first so HasMore / NextCursor are known before filtering UpdateUser rows.
        if (snap.ThreadStates is not null)
        {
            foreach (var ts in snap.ThreadStates)
            {
                var key = new ThreadKey(ts.IsGroup ? ThreadKind.Group : ThreadKind.DirectMessage, ts.Thread);
                var tl = GetOrCreateTimeline(key);
                tl.HasMore = ts.HasMore;
                tl.NextCursor = ts.NextCursor;
                tl.LoadingOlder = false;
            }
        }

        if (snap.DirectMessages is not null)
        {
            foreach (var m in snap.DirectMessages)
            {
                UpsertMessage(new ThreadKey(ThreadKind.DirectMessage, m.Thread), m, EngineConstants.TypeDirectMessage, changes, sortNow: false);
            }
        }
        if (snap.UpdateDMRetentions is not null)
        {
            foreach (var u in snap.UpdateDMRetentions)
            {
                UpsertSystemItem(new ThreadKey(ThreadKind.DirectMessage, u.Thread), u.ID, EngineConstants.TypeUpdateDM, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.RetentionChanged, u.Actor, Retention: u.Retention), changes, sortNow: false);
            }
        }
        if (snap.UpdateDMClearHistories is not null)
        {
            foreach (var u in snap.UpdateDMClearHistories)
            {
                UpsertSystemItem(new ThreadKey(ThreadKind.DirectMessage, u.Thread), u.ID, EngineConstants.TypeUpdateDM, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.HistoryCleared, u.Actor), changes, sortNow: false);
            }
        }
        if (snap.GroupMessages is not null)
        {
            foreach (var m in snap.GroupMessages)
            {
                UpsertMessage(new ThreadKey(ThreadKind.Group, m.Thread), m, EngineConstants.TypeGroupMessage, changes, sortNow: false);
            }
        }
        IngestGroupUpdates(snap, changes, sortNow: false);

        // Sort timelines before filtering pre-window UpdateUser rows.
        foreach (var tl in Timelines.Values)
        {
            SortTimeline(tl);
        }

        if (snap.UpdateUserUpdateNames is not null)
        {
            foreach (var u in snap.UpdateUserUpdateNames)
            {
                AddUserUpdateToRelevantThreads(u.ID, u.User, u.Timestamp,
                    new SystemEventInfo(SystemEventKind.UserNameChanged, u.User, Text: u.Name, OldText: u.OldName),
                    isInitialWindowFilter: isInitialState, changes);
            }
        }
        if (snap.UpdateUserUpdateImages is not null)
        {
            foreach (var u in snap.UpdateUserUpdateImages)
            {
                AddUserUpdateToRelevantThreads(u.ID, u.User, u.Timestamp,
                    new SystemEventInfo(SystemEventKind.UserImageChanged, u.User),
                    isInitialWindowFilter: isInitialState, changes);
            }
        }

        // Compute UnloadedUnread from authoritative ThreadStates after loaded items are installed.
        if (snap.ThreadStates is not null)
        {
            foreach (var ts in snap.ThreadStates)
            {
                var key = new ThreadKey(ts.IsGroup ? ThreadKind.Group : ThreadKind.DirectMessage, ts.Thread);
                var tl = GetOrCreateTimeline(key);
                int loadedUnread = CountLoadedUnread(tl);
                tl.UnloadedUnread = ts.HasMore ? Math.Max(0, ts.UnreadCount - loadedUnread) : 0;
                tl.Revision++;
            }
        }
    }

    private void IngestGroupUpdates(InitialStateDto snap, StoreChanges changes, bool sortNow)
    {
        if (snap.UpdateGroupRetentions is not null)
            foreach (var u in snap.UpdateGroupRetentions)
                UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.RetentionChanged, u.Actor, Retention: u.Retention), changes, sortNow);

        if (snap.UpdateGroupNames is not null)
            foreach (var u in snap.UpdateGroupNames)
                UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.GroupRenamed, u.Actor, Text: u.Name), changes, sortNow);

        if (snap.UpdateGroupInvitedUsers is not null)
            foreach (var u in snap.UpdateGroupInvitedUsers)
                UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.UserInvited, u.Actor, Target: u.User?.ID ?? "", Text: u.User?.Name ?? ""), changes, sortNow);

        if (snap.UpdateGroupRemoveUsers is not null)
            foreach (var u in snap.UpdateGroupRemoveUsers)
                UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.UserRemoved, u.Actor, Target: u.User), changes, sortNow);

        if (snap.UpdateGroupClearHistories is not null)
            foreach (var u in snap.UpdateGroupClearHistories)
                UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.HistoryCleared, u.Actor), changes, sortNow);

        if (snap.UpdateGroupAdminPromotions is not null)
            foreach (var u in snap.UpdateGroupAdminPromotions)
                UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.AdminPromoted, u.Actor, Target: u.UserID), changes, sortNow);

        if (snap.UpdateGroupAdminDemotions is not null)
            foreach (var u in snap.UpdateGroupAdminDemotions)
                UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.AdminDemoted, u.Actor, Target: u.UserID), changes, sortNow);

        if (snap.UpdateGroupRevokedInvites is not null)
            foreach (var u in snap.UpdateGroupRevokedInvites)
                UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
                    new SystemEventInfo(SystemEventKind.InviteRevoked, u.Actor, Target: u.UserID), changes, sortNow);

        void AddActorList(List<UpdateGroupActorOnlyDto>? list, SystemEventKind kind)
        {
            if (list is null) return;
            foreach (var u in list)
                UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
                    new SystemEventInfo(kind, u.Actor), changes, sortNow);
        }

        AddActorList(snap.UpdateGroupUserManagementsRestricted, SystemEventKind.UserMgmtRestricted);
        AddActorList(snap.UpdateGroupUserManagementsUnrestricted, SystemEventKind.UserMgmtUnrestricted);
        AddActorList(snap.UpdateGroupEditsRestricted, SystemEventKind.GroupEditsRestricted);
        AddActorList(snap.UpdateGroupEditsUnrestricted, SystemEventKind.GroupEditsUnrestricted);
        AddActorList(snap.UpdateGroupPostingsRestricted, SystemEventKind.PostingRestricted);
        AddActorList(snap.UpdateGroupPostingsUnrestricted, SystemEventKind.PostingUnrestricted);
        AddActorList(snap.UpdateGroupUserBlockedGroups, SystemEventKind.UserBlockedGroup);
        AddActorList(snap.UpdateGroupUserChangedGroupImages, SystemEventKind.GroupImageChanged);
        AddActorList(snap.UpdateGroupAcceptedInvites, SystemEventKind.InviteAccepted);
        AddActorList(snap.UpdateGroupRejectedInvites, SystemEventKind.InviteRejected);
    }

    private void ApplyThreadHistoryPage(ThreadHistoryPageDto page, StoreChanges changes)
    {
        var key = new ThreadKey(page.IsGroup ? ThreadKind.Group : ThreadKind.DirectMessage, page.Thread);
        var tl = GetOrCreateTimeline(key);
        int beforeCount = tl.Items.Count;
        int beforeLoadedUnread = CountLoadedUnread(tl);

        tl.HasMore = page.HasMore;
        tl.NextCursor = page.NextCursor;
        tl.LoadingOlder = false;

        if (page.History is not null)
        {
            if (page.History.FileProgress is not null)
                foreach (var fp in page.History.FileProgress) FileProgress[fp.ID] = fp.Progress;

            if (page.History.DirectMessages is not null)
                foreach (var m in page.History.DirectMessages)
                    UpsertMessage(key, m, EngineConstants.TypeDirectMessage, changes, sortNow: false);

            if (page.History.UpdateDMRetentions is not null)
                foreach (var u in page.History.UpdateDMRetentions)
                    UpsertSystemItem(key, u.ID, EngineConstants.TypeUpdateDM, u.Timestamp, u.Seen,
                        new SystemEventInfo(SystemEventKind.RetentionChanged, u.Actor, Retention: u.Retention), changes, sortNow: false);

            if (page.History.UpdateDMClearHistories is not null)
                foreach (var u in page.History.UpdateDMClearHistories)
                    UpsertSystemItem(key, u.ID, EngineConstants.TypeUpdateDM, u.Timestamp, u.Seen,
                        new SystemEventInfo(SystemEventKind.HistoryCleared, u.Actor), changes, sortNow: false);

            if (page.History.GroupMessages is not null)
                foreach (var m in page.History.GroupMessages)
                    UpsertMessage(key, m, EngineConstants.TypeGroupMessage, changes, sortNow: false);

            IngestGroupUpdates(page.History, changes, sortNow: false);

            if (page.History.UpdateUserUpdateNames is not null)
                foreach (var u in page.History.UpdateUserUpdateNames)
                    UpsertSystemItem(key, u.ID, EngineConstants.TypeUpdateUser, u.Timestamp, true,
                        new SystemEventInfo(SystemEventKind.UserNameChanged, u.User, Text: u.Name, OldText: u.OldName), changes, sortNow: false);

            if (page.History.UpdateUserUpdateImages is not null)
                foreach (var u in page.History.UpdateUserUpdateImages)
                    UpsertSystemItem(key, u.ID, EngineConstants.TypeUpdateUser, u.Timestamp, true,
                        new SystemEventInfo(SystemEventKind.UserImageChanged, u.User), changes, sortNow: false);

            SortTimeline(tl);
        }

        int addedUnread = Math.Max(0, CountLoadedUnread(tl) - beforeLoadedUnread);
        tl.UnloadedUnread = tl.HasMore ? Math.Max(0, tl.UnloadedUnread - addedUnread) : 0;
        tl.LastPrependedCount = Math.Max(0, tl.Items.Count - beforeCount);
        tl.Revision++;
        changes.DirtyThreads.Add(key);
        changes.ThreadListChanged = true;
    }

    private void ApplyCatchUp(BulkUpdateDto update, bool initialSync, StoreChanges changes)
    {
        if (update.DirectMessages is not null)
        {
            foreach (var (threadId, list) in update.DirectMessages)
            {
                if (list is null || list.Count == 0) continue;
                var key = new ThreadKey(ThreadKind.DirectMessage, threadId);
                foreach (var m in list)
                {
                    UpsertMessage(key, m, EngineConstants.TypeDirectMessage, changes, sortNow: false);
                }
                SortTimeline(GetOrCreateTimeline(key));
                if (!initialSync) MaybeRequestReopenDM(threadId, changes);
                changes.ThreadListChanged = true;
            }
        }
        if (update.GroupMessages is not null)
        {
            foreach (var (threadId, list) in update.GroupMessages)
            {
                if (list is null || list.Count == 0) continue;
                var key = new ThreadKey(ThreadKind.Group, threadId);
                foreach (var m in list)
                {
                    UpsertMessage(key, m, EngineConstants.TypeGroupMessage, changes, sortNow: false);
                }
                SortTimeline(GetOrCreateTimeline(key));
                changes.ThreadListChanged = true;
            }
        }
        if (update.ReadReceipts is not null)
        {
            foreach (var (_, list) in update.ReadReceipts)
            {
                if (list is null) continue;
                foreach (var rr in list)
                {
                    if (_itemIndex.TryGetValue(rr.Target, out var entry) &&
                        !entry.Item.ReadReceipts.Any(x => string.Equals(x.Actor, rr.Actor, StringComparison.OrdinalIgnoreCase)))
                    {
                        entry.Item.ReadReceipts.Add(rr);
                        entry.Item.Stamp++;
                        changes.DirtyThreads.Add(entry.Key);
                    }
                }
            }
        }
        if (update.Seen is not null)
        {
            foreach (string id in update.Seen)
            {
                if (_itemIndex.TryGetValue(id, out var entry) && !entry.Item.Seen)
                {
                    entry.Item.Seen = true;
                    entry.Item.Stamp++;
                    changes.DirtyThreads.Add(entry.Key);
                    changes.ThreadListChanged = true;
                }
            }
        }
    }

    public void AddOptimisticPendingMessage(ThreadKey key, string actionId, string text)
    {
        var tl = GetOrCreateTimeline(key);
        long now = DateTimeOffset.UtcNow.ToUnixTimeSeconds();
        var item = new TimelineItem
        {
            Id = "pending:" + actionId,
            Kind = TimelineKind.Message,
            Author = SelfId,
            Timestamp = now,
            SavedAt = now,
            Text = text,
            Seen = true,
            Pending = true,
            ActionId = actionId,
        };
        tl.Items.Add(item);
        tl.Revision++;
    }

    public void RemovePendingByActionId(ThreadKey key, string? actionId)
    {
        if (string.IsNullOrEmpty(actionId) || !Timelines.TryGetValue(key, out var tl)) return;
        if (tl.Items.RemoveAll(x => x.Pending && string.Equals(x.ActionId, actionId, StringComparison.OrdinalIgnoreCase)) > 0)
        {
            tl.Revision++;
        }
    }

    public void MarkAllReadLocal(ThreadKey key)
    {
        if (!Timelines.TryGetValue(key, out var tl)) return;
        bool changed = tl.UnloadedUnread > 0;
        tl.UnloadedUnread = 0;
        foreach (var item in tl.Items)
        {
            if (item.Kind == TimelineKind.Message && !IsSelf(item.Author) && !item.Seen)
            {
                item.Seen = true;
                item.Stamp++;
                changed = true;
            }
        }
        if (changed) tl.Revision++;
    }

    // --- Thread list query & sorting (Section 6.3) ---

    public List<ThreadRowSummary> GetThreadList(string? filterQuery, DateTimeOffset now)
    {
        string q = filterQuery?.Trim() ?? string.Empty;
        var rows = new List<ThreadRowSummary>();

        foreach (var u in Users.Values)
        {
            if (u.State?.Open != true) continue;
            string title = DisplayNameForUser(u);
            if (!string.IsNullOrEmpty(q) &&
                !title.Contains(q, StringComparison.OrdinalIgnoreCase) &&
                !u.Name.Contains(q, StringComparison.OrdinalIgnoreCase))
            {
                continue;
            }
            var key = new ThreadKey(ThreadKind.DirectMessage, u.ID);
            bool isNoteToSelf = IsSelf(u.ID);
            bool isOnline = !isNoteToSelf && OnlineUsers.TryGetValue(u.ID, out bool on) && on;
            bool isMuted = !isNoteToSelf && DateFormatting.IsMutedAt(u.State.MutedUntil, now);
            rows.Add(BuildThreadRow(key, title, u.LatestImageId, isNoteToSelf, isOnline, isMuted, false,
                fallbackTs: u.IntroductionTime > 0 ? u.IntroductionTime : u.State.LastActivity,
                lastOpened: u.State.LastOpened));
        }

        foreach (var g in Groups.Values)
        {
            string title = string.IsNullOrWhiteSpace(g.Name) ? Strings.ContactUnnamed() : g.Name;
            if (!string.IsNullOrEmpty(q) && !title.Contains(q, StringComparison.OrdinalIgnoreCase))
            {
                continue;
            }
            var key = new ThreadKey(ThreadKind.Group, g.ID);
            bool isMuted = !g.IsPendingInvite && DateFormatting.IsMutedAt(g.MutedUntil, now);
            long detTs = Math.Max(g.AcceptedAt, Math.Max(g.InvitedAt, g.CreatedAt));
            rows.Add(BuildThreadRow(key, title, g.LatestImageId, false, false, isMuted, g.IsPendingInvite,
                fallbackTs: detTs > 0 ? detTs : g.LastActivity,
                lastOpened: g.LastOpened));
        }

        rows.Sort((a, b) =>
        {
            int cmp = b.SortTimestamp.CompareTo(a.SortTimestamp);
            if (cmp != 0) return cmp;
            return string.Compare(a.Key.Id, b.Key.Id, StringComparison.OrdinalIgnoreCase);
        });
        return rows;
    }

    private ThreadRowSummary BuildThreadRow(
        ThreadKey key, string title, string imageId, bool isNoteToSelf, bool isOnline, bool isMuted,
        bool isPendingInvite, long fallbackTs, long lastOpened)
    {
        Timelines.TryGetValue(key, out var tl);
        TimelineItem? latest = tl is { Items.Count: > 0 } ? tl.Items[^1] : null;
        long displayTs = latest is not null ? latest.Timestamp : fallbackTs;
        bool hasDraft = Drafts.TryGetValue(key.Id, out string? draft) && !string.IsNullOrWhiteSpace(draft);
        long sortTs = Math.Max(displayTs, hasDraft ? lastOpened : 0);

        int unread = isPendingInvite ? 1 : (tl is not null ? CountLoadedUnread(tl) + tl.UnloadedUnread : 0);
        DeliveryState delivery = latest is not null && unread == 0
            ? ComputeDeliveryState(latest, isNoteToSelf)
            : DeliveryState.None;

        // Preview priority: live typing > draft > latest system > latest message / pending invite.
        bool previewTyping = false;
        bool previewDraft = false;
        string preview = string.Empty;

        if (TypingUsers.TryGetValue(key.Id, out var typers) && typers.Count > 0)
        {
            previewTyping = true;
            var names = typers.Select(id => ResolveUserName(id)).Where(n => !string.IsNullOrEmpty(n)).ToList();
            preview = DateFormatting.FormatTypingLine(names);
        }
        else if (hasDraft)
        {
            previewDraft = true;
            preview = Strings.ThreadDraftPrefix() + SingleLine(draft!);
        }
        else if (isPendingInvite)
        {
            string inviter = Groups.TryGetValue(key.Id, out var invGroup) ? ResolveUserName(invGroup.InvitedBy) : string.Empty;
            preview = string.IsNullOrEmpty(inviter) ? Strings.GroupInviteGeneric() : Strings.GroupInviteBy(inviter);
        }
        else if (latest is not null)
        {
            if (latest.Kind == TimelineKind.System && latest.SystemEvent is not null)
            {
                preview = DateFormatting.FormatSystemUpdate(latest.SystemEvent, SelfId, ResolveUserName);
            }
            else
            {
                string body = !string.IsNullOrWhiteSpace(latest.Text)
                    ? SingleLine(latest.Text)
                    : FormatAttachmentSummary(latest.Images.Count, latest.Files.Count);
                if (key.Kind == ThreadKind.Group && !IsSelf(latest.Author))
                {
                    string sender = ResolveUserName(latest.Author);
                    if (!string.IsNullOrEmpty(sender)) body = $"{sender}: {body}";
                }
                preview = body;
            }
        }

        return new ThreadRowSummary(key, title, imageId, isNoteToSelf, isOnline, isMuted, isPendingInvite,
            preview, previewTyping, previewDraft, sortTs, displayTs, unread, delivery);
    }

    public DeliveryState ComputeDeliveryState(TimelineItem item, bool isNoteToSelf)
    {
        if (item.Kind != TimelineKind.Message || !IsSelf(item.Author)) return DeliveryState.None;
        if (item.Undeliverable) return DeliveryState.Undeliverable;
        if (item.Pending) return DeliveryState.OnDevice;
        if (!isNoteToSelf)
        {
            foreach (var rr in item.ReadReceipts)
            {
                if (!IsSelf(rr.Actor)) return DeliveryState.Read;
            }
            foreach (var uid in item.DeliveredTo)
            {
                if (!IsSelf(uid)) return DeliveryState.Delivered;
            }
        }
        foreach (var uid in item.DeliveredTo)
        {
            if (IsSelf(uid)) return DeliveryState.Synced;
        }
        return DeliveryState.OnDevice;
    }

    public static bool CanMerge(TimelineItem prev, TimelineItem curr)
    {
        if (prev.Kind != TimelineKind.Message || curr.Kind != TimelineKind.Message) return false;
        if (!string.Equals(prev.Author, curr.Author, StringComparison.OrdinalIgnoreCase)) return false;
        long dt = curr.Timestamp - prev.Timestamp;
        if (dt < 0 || dt > DateFormatting.MergeWindowSeconds) return false;
        return DateFormatting.SameLocalDay(DateFormatting.SafeUnixTime(prev.Timestamp), DateFormatting.SafeUnixTime(curr.Timestamp));
    }

    public List<DeviceDto> GetSortedDevices()
    {
        var list = Devices.Values.ToList();
        list.Sort((a, b) =>
        {
            if (a.Local != b.Local) return a.Local ? -1 : 1;
            if (a.Online != b.Online) return a.Online ? -1 : 1;
            int cmp = b.LastSeen.CompareTo(a.LastSeen);
            if (cmp != 0) return cmp;
            return string.Compare(a.ID, b.ID, StringComparison.OrdinalIgnoreCase);
        });
        return list;
    }

    // --- Internal timeline helpers ---

    private ThreadTimeline GetOrCreateTimeline(ThreadKey key)
    {
        if (!Timelines.TryGetValue(key, out var tl))
        {
            tl = new ThreadTimeline();
            Timelines[key] = tl;
        }
        return tl;
    }

    private int CountLoadedUnread(ThreadTimeline tl)
    {
        int count = 0;
        foreach (var item in tl.Items)
        {
            if (item.Kind == TimelineKind.Message && !IsSelf(item.Author) && !item.Seen) count++;
        }
        return count;
    }

    private void UpsertMessage(ThreadKey key, MessageDto m, string frameType, StoreChanges changes, bool sortNow = true)
    {
        var tl = GetOrCreateTimeline(key);
        if (_itemIndex.TryGetValue(m.ID, out var existing))
        {
            existing.Item.Text = m.Text;
            existing.Item.Seen = m.Seen || existing.Item.Seen;
            existing.Item.Undeliverable = m.Undeliverable;
            existing.Item.ExpiresAt = m.ExpiresAt;
            if (m.ReadReceipts is not null) existing.Item.ReadReceipts = [.. m.ReadReceipts];
            if (m.DeliveredTo is not null) existing.Item.DeliveredTo = [.. m.DeliveredTo];
            existing.Item.Stamp++;
            tl.Revision++;
            changes.DirtyThreads.Add(key);
            return;
        }

        var item = new TimelineItem
        {
            Id = m.ID,
            Kind = TimelineKind.Message,
            FrameType = frameType,
            Author = m.Author,
            Timestamp = m.WrittenAt,
            SavedAt = m.SavedAt,
            ExpiresAt = m.ExpiresAt,
            Text = m.Text,
            Seen = m.Seen,
            Undeliverable = m.Undeliverable,
            ActionId = m.ActionID ?? string.Empty,
            Images = m.ImageAttachments is not null ? [.. m.ImageAttachments] : [],
            Files = m.FileAttachments is not null ? [.. m.FileAttachments] : [],
            ReadReceipts = m.ReadReceipts is not null ? [.. m.ReadReceipts] : [],
            DeliveredTo = m.DeliveredTo is not null ? [.. m.DeliveredTo] : [],
        };
        InsertItem(key, tl, item, sortNow);
        changes.DirtyThreads.Add(key);
    }

    private void UpsertSystemItem(
        ThreadKey key, string id, string frameType, long timestamp, bool seen,
        SystemEventInfo sys, StoreChanges changes, bool sortNow = true)
    {
        if (string.IsNullOrEmpty(id)) return;
        string indexKey = $"{key.Kind}:{key.Id}:{id}";
        var tl = GetOrCreateTimeline(key);
        if (_itemIndex.ContainsKey(id) && key.Kind == ThreadKind.DirectMessage && frameType != EngineConstants.TypeUpdateUser)
        {
            return;
        }
        if (frameType == EngineConstants.TypeUpdateUser && _itemIndex.ContainsKey(indexKey))
        {
            return;
        }

        var item = new TimelineItem
        {
            Id = id,
            Kind = TimelineKind.System,
            FrameType = frameType,
            Author = sys.Actor,
            Timestamp = timestamp,
            SavedAt = 0,
            Seen = seen,
            SystemEvent = sys,
        };
        InsertItem(key, tl, item, sortNow, customIndexKey: frameType == EngineConstants.TypeUpdateUser ? indexKey : null);
        changes.DirtyThreads.Add(key);
    }

    private void InsertItem(ThreadKey key, ThreadTimeline tl, TimelineItem item, bool sortNow, string? customIndexKey = null)
    {
        _itemIndex[customIndexKey ?? item.Id] = (key, item);
        if (!sortNow || tl.Items.Count == 0 || CompareTimelineItems(tl.Items[^1], item) <= 0)
        {
            tl.Items.Add(item);
        }
        else
        {
            int idx = tl.Items.BinarySearch(item, Comparer<TimelineItem>.Create(CompareTimelineItems));
            if (idx < 0) idx = ~idx;
            tl.Items.Insert(idx, item);
        }
        tl.Revision++;
    }

    private void AddUserUpdateToRelevantThreads(
        string id, string userId, long timestamp, SystemEventInfo sys, bool isInitialWindowFilter, StoreChanges changes)
    {
        void TryInsert(ThreadKey key)
        {
            if (isInitialWindowFilter && Timelines.TryGetValue(key, out var existingTl) && existingTl.HasMore && existingTl.Items.Count > 0)
            {
                if (timestamp < existingTl.Items[0].Timestamp) return;
            }
            UpsertSystemItem(key, id, EngineConstants.TypeUpdateUser, timestamp, true, sys, changes);
        }

        if (Users.TryGetValue(userId, out var u) && u.State?.Open == true)
        {
            TryInsert(new ThreadKey(ThreadKind.DirectMessage, userId));
        }
        foreach (var g in Groups.Values)
        {
            if (g.Users is not null && g.Users.Any(m => string.Equals(m.ID, userId, StringComparison.OrdinalIgnoreCase)))
            {
                TryInsert(new ThreadKey(ThreadKind.Group, g.ID));
            }
        }
    }

    private void ClearTimelineBefore(ThreadKey key, long clearTime, StoreChanges changes)
    {
        if (!Timelines.TryGetValue(key, out var tl)) return;
        for (int i = tl.Items.Count - 1; i >= 0; i--)
        {
            if (clearTime == 0 || tl.Items[i].Timestamp <= clearTime)
            {
                _itemIndex.Remove(tl.Items[i].Id);
                tl.Items.RemoveAt(i);
            }
        }
        tl.UnloadedUnread = 0;
        tl.Revision++;
        changes.DirtyThreads.Add(key);
    }

    private void RemoveGroupLocal(string groupId, StoreChanges changes)
    {
        Groups.Remove(groupId);
        var key = new ThreadKey(ThreadKind.Group, groupId);
        if (Timelines.Remove(key, out var tl))
        {
            foreach (var item in tl.Items) _itemIndex.Remove(item.Id);
        }
        Drafts.Remove(groupId);
        TypingUsers.Remove(groupId);
        if (ActiveThread == key) ActiveThread = default;
        PruneInvalidNavigation();
        changes.ThreadListChanged = true;
        changes.DirtyThreads.Add(key);
    }

    private void MaybeRequestReopenDM(string userId, StoreChanges changes)
    {
        if (Users.TryGetValue(userId, out var u) && u.State?.Open != true)
        {
            if (!changes.ReopenDMUserIds.Contains(userId, StringComparer.OrdinalIgnoreCase))
            {
                changes.ReopenDMUserIds.Add(userId);
            }
        }
    }

    private void ApplyGroupTargetUpdate(string payloadJson, SystemEventKind kind, StoreChanges changes)
    {
        var u = JsonSerializer.Deserialize<UpdateGroupUserTargetDto>(payloadJson, EngineConstants.JsonOptions);
        if (u is null) return;
        UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
            new SystemEventInfo(kind, u.Actor, Target: u.UserID), changes);
        changes.ThreadListChanged = true;
    }

    private void ApplyGroupActorUpdate(string payloadJson, SystemEventKind kind, StoreChanges changes)
    {
        var u = JsonSerializer.Deserialize<UpdateGroupActorOnlyDto>(payloadJson, EngineConstants.JsonOptions);
        if (u is null) return;
        UpsertSystemItem(new ThreadKey(ThreadKind.Group, u.Thread), u.ID, EngineConstants.TypeUpdateGroup, u.Timestamp, u.Seen,
            new SystemEventInfo(kind, u.Actor), changes);
        changes.ThreadListChanged = true;
    }

    private void MarkTypingThreadDirty(string threadId, StoreChanges changes)
    {
        if (Users.ContainsKey(threadId)) changes.DirtyThreads.Add(new ThreadKey(ThreadKind.DirectMessage, threadId));
        if (Groups.ContainsKey(threadId)) changes.DirtyThreads.Add(new ThreadKey(ThreadKind.Group, threadId));
    }

    private static void SortTimeline(ThreadTimeline tl) => tl.Items.Sort(CompareTimelineItems);

    public static int CompareTimelineItems(TimelineItem a, TimelineItem b)
    {
        int cmp = a.Timestamp.CompareTo(b.Timestamp);
        if (cmp != 0) return cmp;
        cmp = a.SavedAt.CompareTo(b.SavedAt);
        if (cmp != 0) return cmp;
        return string.Compare(a.Id, b.Id, StringComparison.OrdinalIgnoreCase);
    }

    private static string? DeserializeId(string payloadJson) =>
        JsonSerializer.Deserialize<IdEventDto>(payloadJson, EngineConstants.JsonOptions)?.ID;

    private static bool ContainsId(List<string> list, string id) =>
        list.Any(x => string.Equals(x, id, StringComparison.OrdinalIgnoreCase));

    private static string SingleLine(string text) =>
        text.Replace("\r\n", " ").Replace('\n', ' ').Replace('\r', ' ').Trim();

    private static string FormatAttachmentSummary(int images, int files)
    {
        if (images > 0 && files > 0) return Strings.NotificationAttachmentMixed();
        if (images > 0) return Strings.NotificationAttachmentPhoto(images);
        if (files > 0) return Strings.NotificationAttachmentFile(files);
        return string.Empty;
    }
}
