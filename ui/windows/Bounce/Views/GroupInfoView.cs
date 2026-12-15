using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.Overlays;
using Bounce.Services;
using Bounce.State;
using Bounce.Util;
using Microsoft.UI;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;
using Windows.UI;

namespace Bounce.Views;

/// <summary>
/// Section 6.6 Group Info:
/// - 180px hero avatar (clickable + pencil badge only when canEdit)
/// - Inline group name (canEdit), member count, creation attribution
/// - Notifications (unified Mute/Unmute), Disappearing Messages, Privacy 3-state overrides
/// - Members heading with Add members button opposite on same row + one-time History-Sharing Warning
/// - Sorted members (admins first, alpha, self from Profile) with inline ⋮ actions + > 7 scrollable box
/// - Pending Invites with Revoke, Permissions (admins only), collapsible Advanced raw Group ID, Danger Zone
/// </summary>
public sealed class GroupInfoView : Grid
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly nint _hwnd;
    private readonly string _groupId;
    private readonly StackPanel _content;

    public event Action? BackRequested;
    public event Action<SubviewDestination>? NavigateSubviewRequested;

    public GroupInfoView(AppController ctrl, OverlayHost overlays, nint hwnd, string groupId)
    {
        _ctrl = ctrl;
        _overlays = overlays;
        _hwnd = hwnd;
        _groupId = groupId;

        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });

        var header = new Grid
        {
            Padding = new Thickness(12, 10, 12, 10),
            BorderBrush = (Brush)Application.Current.Resources["DividerStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(0, 0, 0, 1),
            ColumnSpacing = 8,
        };
        header.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        header.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        var backBtn = UiHelpers.MakeBorderlessIconButton("\uE72B", Strings.ActionBack(), 15);
        backBtn.Click += (_, _) => BackRequested?.Invoke();
        var title = new TextBlock { Text = Strings.GroupInfoTitle(), FontSize = 18, FontWeight = FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(backBtn, 0);
        Grid.SetColumn(title, 1);
        header.Children.Add(backBtn);
        header.Children.Add(title);

        _content = new StackPanel
        {
            MaxWidth = 560,
            Padding = new Thickness(24, 20, 24, 32),
            Spacing = 10,
            HorizontalAlignment = HorizontalAlignment.Center,
        };
        var scroll = new ScrollViewer
        {
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
            Content = _content,
        };

        Grid.SetRow(header, 0);
        Grid.SetRow(scroll, 1);
        Children.Add(header);
        Children.Add(scroll);

        Refresh();
    }

    public void Refresh()
    {
        _content.Children.Clear();
        if (!_ctrl.Store.Groups.TryGetValue(_groupId, out var g))
        {
            _content.Children.Add(new TextBlock { Text = Strings.GroupInfoMissing(), Opacity = 0.7 });
            return;
        }

        bool isAdmin = _ctrl.Store.IsGroupAdmin(g, _ctrl.Store.SelfId);
        bool canEdit = _ctrl.Store.CanEditGroup(g);
        bool canManage = _ctrl.Store.CanManageGroupUsers(g);
        int adminCount = g.Admins?.Count ?? 0;

        // 180px hero avatar (editable + pencil badge only when canEdit).
        var avatar = new AvatarControl(180) { HorizontalAlignment = HorizontalAlignment.Center };
        avatar.Update(g.ID, g.Name, g.LatestImageId, _ctrl.Images, showEditBadge: canEdit);
        if (canEdit)
        {
            avatar.Tapped += async (_, _) =>
            {
                string? path = await UiHelpers.PickImageFileAsync(_hwnd);
                if (string.IsNullOrEmpty(path)) return;
                var (bytes, err) = await UiHelpers.ReadAndValidateAvatarAsync(path);
                if (!string.IsNullOrEmpty(err) || bytes is null)
                {
                    await _overlays.ShowAlertAsync(Strings.GroupInfoTitle(), err);
                    return;
                }
                NativeEngine.SetGroupImage(g.ID, bytes, string.Empty);
            };
        }
        else if (!string.IsNullOrEmpty(g.LatestImageId))
        {
            avatar.Tapped += (_, _) => _overlays.ShowImageViewer(
                [new ImageViewerItem(g.LatestImageId, g.Name, null, 0, 0)], 0, _ctrl.Images, _hwnd);
        }
        _content.Children.Add(avatar);

        if (canEdit)
        {
            var nameEdit = new InlineEditControl(Strings.GroupInfoName());
            nameEdit.SetValue(g.Name, force: true);
            nameEdit.SaveRequested += val =>
            {
                if (!string.IsNullOrWhiteSpace(val))
                {
                    NativeEngine.Command("RenameGroup", new { GroupID = g.ID, NewName = val, ActionID = string.Empty });
                }
            };
            _content.Children.Add(nameEdit);
        }
        else
        {
            var nameTb = UiHelpers.EllipsizedText(string.IsNullOrWhiteSpace(g.Name) ? Strings.ContactUnnamed() : g.Name, fontSize: 22, bold: true);
            nameTb.HorizontalAlignment = HorizontalAlignment.Center;
            _content.Children.Add(nameTb);
        }

        _content.Children.Add(new TextBlock
        {
            Text = Strings.ConvMemberCount(g.Users?.Count ?? 0),
            Opacity = 0.75,
            HorizontalAlignment = HorizontalAlignment.Center,
        });

        string creator = _ctrl.Store.ResolveUserName(g.CreatedBy);
        string createdDate = g.CreatedAt > 0 ? DateFormatting.FormatDateOnly(g.CreatedAt) : string.Empty;
        string createdLine = (!string.IsNullOrEmpty(creator), !string.IsNullOrEmpty(createdDate)) switch
        {
            (true, true) => Strings.GroupInfoCreatedByOn(creator, createdDate),
            (true, false) => Strings.GroupInfoCreatedBy(creator),
            (false, true) => Strings.GroupInfoCreatedOn(createdDate),
            _ => string.Empty,
        };
        if (!string.IsNullOrEmpty(createdLine))
        {
            _content.Children.Add(new TextBlock { Text = createdLine, FontSize = 12, Opacity = 0.7, HorizontalAlignment = HorizontalAlignment.Center, TextWrapping = TextWrapping.Wrap });
        }

        if (!canEdit)
        {
            _content.Children.Add(new TextBlock { Text = Strings.GroupInfoEditsRestricted(), FontSize = 12, Opacity = 0.7, HorizontalAlignment = HorizontalAlignment.Center, TextWrapping = TextWrapping.Wrap });
        }

        // Notifications (unified Mute/Unmute)
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.GroupInfoNotifications(), FontWeight = FontWeights.SemiBold });
        var (isMuted, muteSub) = DateFormatting.FormatMuteSubtitle(g.MutedUntil, DateTimeOffset.Now);
        var muteBtn = new Button
        {
            HorizontalAlignment = HorizontalAlignment.Stretch,
            HorizontalContentAlignment = HorizontalAlignment.Left,
            Padding = new Thickness(12, 10, 12, 10),
            Content = new StackPanel
            {
                Spacing = 2,
                Children =
                {
                    new TextBlock { Text = isMuted ? Strings.ConvUnmute() : Strings.ConvMute(), FontWeight = FontWeights.SemiBold },
                    new TextBlock { Text = muteSub, FontSize = 12, Opacity = 0.75, TextWrapping = TextWrapping.Wrap },
                },
            },
        };
        muteBtn.Click += async (_, _) =>
        {
            if (isMuted)
            {
                NativeEngine.Command("SetGroupMutedUntil", new { GroupID = g.ID, MutedUntil = 0L, ActionID = string.Empty });
            }
            else
            {
                var opts = DateFormatting.MuteOptions();
                int idx = await _overlays.ShowPickerAsync(Strings.MuteTitle(), opts.Select(o => o.Label).ToList());
                if (idx >= 0) NativeEngine.Command("SetGroupMutedUntil", new { GroupID = g.ID, MutedUntil = opts[idx].ComputeUntil(DateTimeOffset.Now), ActionID = string.Empty });
            }
        };
        _content.Children.Add(muteBtn);

        // Disappearing Messages
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.ConvDisappearingMessages(), FontWeight = FontWeights.SemiBold });
        var retBtn = new Button
        {
            Content = DateFormatting.FormatRetentionLabel(g.Retention),
            IsEnabled = canEdit,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            HorizontalContentAlignment = HorizontalAlignment.Left,
        };
        retBtn.Click += async (_, _) =>
        {
            var opts = DateFormatting.RetentionOptions();
            int idx = await _overlays.ShowPickerAsync(Strings.ConvDisappearingMessages(), opts.Select(o => o.Label).ToList(), opts.ToList().FindIndex(o => o.Seconds == g.Retention));
            if (idx >= 0) NativeEngine.Command("SetGroupRetention", new { GroupID = g.ID, Retention = opts[idx].Seconds, ActionID = string.Empty });
        };
        _content.Children.Add(retBtn);

        // Privacy 3-state overrides
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.GroupInfoPrivacy(), FontWeight = FontWeights.SemiBold });
        _content.Children.Add(ContactProfileView.BuildOverrideCombo(
            Strings.SettingsReadReceipts(), g.OverrideReadReceiptSetting, g.ReadReceiptsEnabled, _ctrl.Store.Settings.DefaultSendReadReceipts,
            (ov, en) => NativeEngine.Command("SetGroupReadReceiptSettings", new { GroupID = g.ID, Override = ov, Enabled = en, ActionID = string.Empty })));
        _content.Children.Add(ContactProfileView.BuildOverrideCombo(
            Strings.SettingsTypingIndicators(), g.OverrideTypingIndicatorSetting, g.TypingIndicatorsEnabled, _ctrl.Store.Settings.DefaultSendTypingIndicators,
            (ov, en) => NativeEngine.Command("SetGroupTypingIndicatorSettings", new { GroupID = g.ID, Override = ov, Enabled = en, ActionID = string.Empty })));

        // Members heading with Add members button opposite on the same horizontal row (Section 6.6).
        _content.Children.Add(UiHelpers.MakeDivider());
        var membersHeader = new Grid();
        membersHeader.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        membersHeader.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        var membersLabel = new TextBlock { Text = Strings.GroupInfoMembers(), FontWeight = FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(membersLabel, 0);
        membersHeader.Children.Add(membersLabel);

        if (canManage)
        {
            var inviteBtn = new Button { Content = Strings.GroupInfoInvitePeople() };
            inviteBtn.Click += async (_, _) => await HandleInvitePeopleAsync(g);
            Grid.SetColumn(inviteBtn, 1);
            membersHeader.Children.Add(inviteBtn);
        }
        _content.Children.Add(membersHeader);

        // Sorted admins-first, then alpha; resolve local self from Profile.
        var sortedMembers = (g.Users ?? [])
            .OrderByDescending(m => _ctrl.Store.IsGroupAdmin(g, m.ID))
            .ThenBy(m => ResolveMemberName(m), StringComparer.CurrentCultureIgnoreCase)
            .ToList();

        var memberList = new SearchableUserList();
        var memberEntries = new List<UserListEntry>();
        foreach (var m in sortedMembers)
        {
            bool mSelf = _ctrl.Store.IsSelf(m.ID);
            bool mAdmin = _ctrl.Store.IsGroupAdmin(g, m.ID);
            string dn = ResolveMemberName(m);
            string displayLabel = mSelf ? $"{dn} ({Strings.ConvSysYou()})" : dn;
            string imgId = _ctrl.Store.ResolveUserAvatarId(m.ID);

            var row = new Grid { ColumnSpacing = 10, Padding = new Thickness(4, 4, 4, 4) };
            row.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            row.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            row.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            row.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

            var av = new AvatarControl(34);
            av.Update(m.ID, dn, imgId, _ctrl.Images);
            var tb = UiHelpers.EllipsizedText(displayLabel, fontSize: 14);
            tb.VerticalAlignment = VerticalAlignment.Center;
            Grid.SetColumn(av, 0);
            Grid.SetColumn(tb, 1);
            row.Children.Add(av);
            row.Children.Add(tb);

            if (mAdmin)
            {
                var badge = new Border
                {
                    CornerRadius = new CornerRadius(6),
                    Padding = new Thickness(8, 2, 8, 2),
                    Background = (Brush)Application.Current.Resources["LayerFillColorDefaultBrush"],
                    VerticalAlignment = VerticalAlignment.Center,
                    Child = new TextBlock { Text = Strings.GroupInfoAdmin(), FontSize = 11 },
                };
                Grid.SetColumn(badge, 2);
                row.Children.Add(badge);
            }

            bool canPromote = !mAdmin && (isAdmin || adminCount == 0);
            bool canDemote = mAdmin && isAdmin;
            bool canRemove = canManage && !mSelf;

            if (canPromote || canDemote || canRemove)
            {
                var moreBtn = UiHelpers.MakeBorderlessIconButton("\uE712", Strings.GroupInfoMemberOptions(dn), 14);
                var flyout = new MenuFlyout();
                if (canPromote)
                {
                    var item = new MenuFlyoutItem { Text = Strings.GroupInfoPromote() };
                    item.Click += (_, _) => NativeEngine.Command("PromoteGroupAdmin", new { GroupID = g.ID, UserID = m.ID, ActionID = string.Empty });
                    flyout.Items.Add(item);
                }
                if (canDemote)
                {
                    var item = new MenuFlyoutItem { Text = Strings.GroupInfoDemote() };
                    item.Click += (_, _) => NativeEngine.Command("DemoteGroupAdmin", new { GroupID = g.ID, UserID = m.ID, ActionID = string.Empty });
                    flyout.Items.Add(item);
                }
                if (canRemove)
                {
                    var item = new MenuFlyoutItem { Text = Strings.GroupInfoRemoveMember() };
                    item.Click += async (_, _) =>
                    {
                        var (ok, _) = await _overlays.ShowConfirmAsync(Strings.GroupInfoRemoveMemberTitle(dn), Strings.GroupInfoRemoveMemberBody(), Strings.GroupInfoActionRemove(), destructive: true);
                        if (ok) NativeEngine.Command("RemoveUserFromGroup", new { GroupID = g.ID, UserID = m.ID, ActionID = string.Empty });
                    };
                    flyout.Items.Add(item);
                }
                moreBtn.Flyout = flyout;
                Grid.SetColumn(moreBtn, 3);
                row.Children.Add(moreBtn);
            }

            if (!mSelf)
            {
                tb.Tapped += (_, _) => NavigateSubviewRequested?.Invoke(new SubviewDestination(SubviewKind.ContactProfile, m.ID));
                av.Tapped += (_, _) => NavigateSubviewRequested?.Invoke(new SubviewDestination(SubviewKind.ContactProfile, m.ID));
            }
            memberEntries.Add(new UserListEntry(m.ID, dn, row));
        }
        memberList.SetEntries(memberEntries);
        _content.Children.Add(memberList);

        // Pending Invites
        var invites = g.Invites ?? [];
        if (invites.Count > 0)
        {
            _content.Children.Add(UiHelpers.MakeDivider());
            _content.Children.Add(new TextBlock { Text = Strings.GroupInfoInvites(), FontWeight = FontWeights.SemiBold });
            var invList = new SearchableUserList();
            var invEntries = new List<UserListEntry>();
            foreach (var inv in invites)
            {
                string dn = ResolveMemberName(inv);
                var row = new Grid { ColumnSpacing = 10, Padding = new Thickness(4, 4, 4, 4) };
                row.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
                row.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
                row.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
                var av = new AvatarControl(32);
                av.Update(inv.ID, dn, _ctrl.Store.ResolveUserAvatarId(inv.ID), _ctrl.Images);
                var tb = UiHelpers.EllipsizedText(dn, fontSize: 14);
                tb.VerticalAlignment = VerticalAlignment.Center;
                Grid.SetColumn(av, 0);
                Grid.SetColumn(tb, 1);
                row.Children.Add(av);
                row.Children.Add(tb);

                if (canManage)
                {
                    var revBtn = new Button { Content = Strings.GroupInfoActionRevoke(), Padding = new Thickness(10, 4, 10, 4) };
                    revBtn.Click += async (_, _) =>
                    {
                        var (ok, _) = await _overlays.ShowConfirmAsync(Strings.GroupInfoRevokeTitle(dn), Strings.GroupInfoRevokeBody(), Strings.GroupInfoActionRevoke(), destructive: true);
                        if (ok) NativeEngine.Command("RevokeInvite", new { GroupID = g.ID, UserID = inv.ID, ActionID = string.Empty });
                    };
                    Grid.SetColumn(revBtn, 2);
                    row.Children.Add(revBtn);
                }
                invEntries.Add(new UserListEntry(inv.ID, dn, row));
            }
            invList.SetEntries(invEntries);
            _content.Children.Add(invList);
        }

        // Permissions (admins only)
        if (isAdmin)
        {
            _content.Children.Add(UiHelpers.MakeDivider());
            _content.Children.Add(new TextBlock { Text = Strings.GroupInfoPermissions(), FontWeight = FontWeights.SemiBold });
            var t1 = new ToggleSwitch { Header = Strings.NewGroupRestrictUserManagement(), IsOn = g.RestrictUserManagement };
            t1.Toggled += (_, _) => NativeEngine.Command(t1.IsOn ? "RestrictUserManagement" : "UnrestrictUserManagement", new { GroupID = g.ID, ActionID = string.Empty });
            var t2 = new ToggleSwitch { Header = Strings.NewGroupRestrictGroupEdits(), IsOn = g.RestrictGroupEdits };
            t2.Toggled += (_, _) => NativeEngine.Command(t2.IsOn ? "RestrictGroupEdits" : "UnrestrictGroupEdits", new { GroupID = g.ID, ActionID = string.Empty });
            var t3 = new ToggleSwitch { Header = Strings.NewGroupRestrictPosting(), IsOn = g.RestrictPosting };
            t3.Toggled += (_, _) => NativeEngine.Command(t3.IsOn ? "RestrictPosting" : "UnrestrictPosting", new { GroupID = g.ID, ActionID = string.Empty });
            _content.Children.Add(t1);
            _content.Children.Add(t2);
            _content.Children.Add(t3);
        }

        // Collapsible Advanced (non-selectable prefix + selectable raw Group ID; Copy copies ONLY raw ID)
        _content.Children.Add(UiHelpers.MakeDivider());
        var gidRow = new Grid { ColumnSpacing = 8 };
        gidRow.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        gidRow.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        gidRow.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        var gPrefix = new TextBlock { Text = $"{Strings.GroupInfoGroupId()}:", Opacity = 0.75, VerticalAlignment = VerticalAlignment.Center };
        var gVal = new TextBlock { Text = g.ID, IsTextSelectionEnabled = true, FontFamily = new FontFamily("Consolas"), FontSize = 12, TextWrapping = TextWrapping.Wrap, VerticalAlignment = VerticalAlignment.Center };
        var copyGidBtn = new Button { Content = Strings.ActionCopy() };
        copyGidBtn.Click += (_, _) => UiHelpers.CopyToClipboard(g.ID);
        Grid.SetColumn(gPrefix, 0);
        Grid.SetColumn(gVal, 1);
        Grid.SetColumn(copyGidBtn, 2);
        gidRow.Children.Add(gPrefix);
        gidRow.Children.Add(gVal);
        gidRow.Children.Add(copyGidBtn);
        _content.Children.Add(new Expander { Header = Strings.GroupInfoAdvanced(), HorizontalAlignment = HorizontalAlignment.Stretch, Content = gidRow });

        // Danger Zone
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.GroupInfoDangerZone(), FontWeight = FontWeights.SemiBold, Foreground = new SolidColorBrush(Color.FromArgb(255, 210, 60, 50)) });

        if (canEdit)
        {
            var clearBtn = new Button { Content = Strings.ThreadActionClearHistory(), HorizontalAlignment = HorizontalAlignment.Stretch };
            clearBtn.Click += async (_, _) =>
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmClearHistoryTitle(), Strings.ConfirmClearHistoryBody(), Strings.GroupInfoActionClear(), destructive: true);
                if (ok) NativeEngine.Command("ClearGroupChatHistory", new { GroupID = g.ID, ActionID = string.Empty });
            };
            _content.Children.Add(clearBtn);
        }

        var blockBtn = new Button { Content = Strings.ThreadActionBlockGroup(), HorizontalAlignment = HorizontalAlignment.Stretch };
        blockBtn.Click += async (_, _) =>
        {
            var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmBlockGroupTitle(), Strings.ConfirmBlockGroupBody(), Strings.GroupInfoActionBlock(), destructive: true);
            if (ok) NativeEngine.Command("BlockGroup", new { GroupID = g.ID, ActionID = string.Empty });
        };

        var leaveBtn = new Button { Content = Strings.ThreadActionLeave(), HorizontalAlignment = HorizontalAlignment.Stretch };
        leaveBtn.Click += async (_, _) =>
        {
            var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmLeaveTitle(), Strings.ConfirmLeaveBody(), Strings.GroupInfoActionLeave(), destructive: true);
            if (ok) NativeEngine.Command("RemoveUserFromGroup", new { GroupID = g.ID, UserID = _ctrl.Store.SelfId, ActionID = string.Empty });
        };

        _content.Children.Add(blockBtn);
        _content.Children.Add(leaveBtn);

        if (isAdmin)
        {
            var delBtn = new Button
            {
                Content = Strings.GroupInfoDelete(),
                HorizontalAlignment = HorizontalAlignment.Stretch,
                Background = new SolidColorBrush(Color.FromArgb(255, 196, 43, 28)),
                Foreground = new SolidColorBrush(Colors.White),
            };
            delBtn.Click += async (_, _) =>
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.GroupInfoDeleteTitle(), Strings.GroupInfoDeleteBody(), Strings.GroupInfoActionDelete(), destructive: true);
                if (ok) NativeEngine.Command("DeleteGroup", new { GroupID = g.ID, ActionID = string.Empty });
            };
            _content.Children.Add(delBtn);
        }
    }

    private string ResolveMemberName(UserDto m)
    {
        if (_ctrl.Store.IsSelf(m.ID) && _ctrl.Store.Profile is not null && !string.IsNullOrWhiteSpace(_ctrl.Store.Profile.Name))
        {
            return _ctrl.Store.Profile.Name;
        }
        string n = _ctrl.Store.ResolveUserName(m.ID);
        return string.IsNullOrEmpty(n) ? (string.IsNullOrWhiteSpace(m.Name) ? Strings.ContactUnnamed() : m.Name) : n;
    }

    private async Task HandleInvitePeopleAsync(GroupDto g)
    {
        // One-time Group History-Sharing Warning persisted in local UI prefs (Section 6.6).
        if (!_ctrl.Prefs.GroupHistoryWarningDismissed)
        {
            var (confirmed, dontShowAgain) = await _overlays.ShowConfirmAsync(
                Strings.GroupInfoHistoryWarningTitle(),
                Strings.GroupInfoHistoryWarningBody(),
                Strings.ActionContinue(),
                destructive: false,
                checkboxLabel: Strings.ActionDontShowAgain());
            if (!confirmed) return;
            if (dontShowAgain)
            {
                _ctrl.Prefs.GroupHistoryWarningDismissed = true;
                _ctrl.SavePrefs();
            }
        }

        var existing = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        if (g.Users is not null) foreach (var m in g.Users) existing.Add(m.ID);
        if (g.Invites is not null) foreach (var inv in g.Invites) existing.Add(inv.ID);

        var candidates = _ctrl.Store.Users.Values
            .Where(u => !_ctrl.Store.IsSelf(u.ID) && !u.Blocked && !existing.Contains(u.ID))
            .OrderBy(u => _ctrl.Store.DisplayNameForUser(u), StringComparer.CurrentCultureIgnoreCase)
            .ToList();

        if (candidates.Count == 0)
        {
            await _overlays.ShowAlertAsync(Strings.GroupInfoInvitePeople(), Strings.GroupInfoInviteEmpty());
            return;
        }

        int pick = await _overlays.ShowPickerAsync(
            Strings.GroupInfoInvitePeople(),
            candidates.Select(u => _ctrl.Store.DisplayNameForUser(u)).ToList());
        if (pick >= 0)
        {
            NativeEngine.Command("InviteUserToGroup", new { GroupID = g.ID, UserID = candidates[pick].ID, ActionID = string.Empty });
        }
    }
}
