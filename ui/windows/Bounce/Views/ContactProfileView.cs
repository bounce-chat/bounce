using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.Overlays;
using Bounce.Services;
using Bounce.State;
using Bounce.Util;
using Microsoft.UI;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;
using Windows.UI;

namespace Bounce.Views;

/// <summary>
/// Section 6.5 Contact Profile (unreachable for Note to Self):
/// - 180px hero avatar + capped rim-anchored online dot (tap -> Image Viewer if real photo)
/// - Ellipsized display name, alias provenance ONLY when aliased, Connected/Offline, blocked banner
/// - Message button, inline Nickname Save/Cancel icons
/// - Horizontally clamped Private Notes with dirty-gated checkmark Save + 2s auto-save debounce
/// - Disappearing Messages, unified Mute/Unmute, Privacy 3-state overrides, Groups in Common
/// - Collapsible Advanced (non-selectable prefix + selectable raw User ID + Added date)
/// - Danger Zone (Hide/Show chat, Clear history, Block/Unblock)
/// </summary>
public sealed class ContactProfileView : Grid
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly nint _hwnd;
    private readonly string _userId;
    private readonly StackPanel _content;
    private readonly DispatcherQueueTimer _notesDebounce;
    private InlineEditControl? _aliasEdit;
    private TextBox? _notesBox;
    private Button? _notesSaveBtn;
    private string _committedNotes = string.Empty;
    private bool _suppressNotes;

    public event Action? BackRequested;
    public event Action<ThreadKey>? MessageRequested;
    public event Action<SubviewDestination>? NavigateSubviewRequested;

    public ContactProfileView(AppController ctrl, OverlayHost overlays, nint hwnd, string userId)
    {
        _ctrl = ctrl;
        _overlays = overlays;
        _hwnd = hwnd;
        _userId = userId;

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
        var title = new TextBlock { Text = Strings.ContactProfileTitle(), FontSize = 18, FontWeight = FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center };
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

        _notesDebounce = DispatcherQueue.CreateTimer();
        _notesDebounce.Interval = TimeSpan.FromSeconds(2);
        _notesDebounce.IsRepeating = false;
        _notesDebounce.Tick += (_, _) => CommitNotes();

        Refresh(fullRebuild: true);
    }

    private void CommitNotes()
    {
        _notesDebounce.Stop();
        if (_notesBox is null) return;
        string val = _notesBox.Text ?? string.Empty;
        if (string.Equals(val, _committedNotes, StringComparison.Ordinal)) return;
        _committedNotes = val;
        if (_notesSaveBtn is not null) _notesSaveBtn.IsEnabled = false;
        NativeEngine.Command("SetUserNotes", new { UserID = _userId, Notes = val, ActionID = string.Empty });
    }

    public void Refresh(bool fullRebuild = true)
    {
        // Preserve in-progress notes/alias edits across live events.
        string? draftNotes = (_notesBox is not null && _notesBox.Text != _committedNotes) ? _notesBox.Text : null;
        bool notesFocused = _notesBox?.FocusState != FocusState.Unfocused;
        if (!fullRebuild && notesFocused) return;

        _content.Children.Clear();
        if (!_ctrl.Store.Users.TryGetValue(_userId, out var u))
        {
            _content.Children.Add(new TextBlock { Text = Strings.ContactNotFound(), Opacity = 0.7 });
            return;
        }

        string dn = _ctrl.Store.DisplayNameForUser(u);
        bool online = !u.Blocked && _ctrl.Store.OnlineUsers.TryGetValue(u.ID, out bool on) && on;

        // 180px hero avatar with capped rim-anchored online dot (Section 6.5).
        var avatar = new AvatarControl(180) { HorizontalAlignment = HorizontalAlignment.Center };
        avatar.Update(u.ID, dn, u.LatestImageId, _ctrl.Images, isOnline: online);
        if (!string.IsNullOrEmpty(u.LatestImageId))
        {
            avatar.Tapped += (_, _) => _overlays.ShowImageViewer(
                [new ImageViewerItem(u.LatestImageId, dn, null, 0, 0)], 0, _ctrl.Images, _hwnd);
        }
        _content.Children.Add(avatar);

        var nameTb = UiHelpers.EllipsizedText(dn, fontSize: 22, bold: true);
        nameTb.HorizontalAlignment = HorizontalAlignment.Center;
        _content.Children.Add(nameTb);

        // Provenance subtitle ONLY when a local nickname is set (omit self-named when unaliased).
        if (!string.IsNullOrWhiteSpace(u.Alias) && !string.IsNullOrWhiteSpace(u.Name))
        {
            var aliasSub = UiHelpers.EllipsizedText(Strings.ContactHeaderAliasFor(u.Name), fontSize: 13);
            aliasSub.Opacity = 0.75;
            aliasSub.HorizontalAlignment = HorizontalAlignment.Center;
            _content.Children.Add(aliasSub);
        }

        var statusTb = new TextBlock
        {
            Text = online ? Strings.ContactOnline() : Strings.ContactOffline(),
            FontSize = 13,
            Opacity = 0.7,
            HorizontalAlignment = HorizontalAlignment.Center,
        };
        _content.Children.Add(statusTb);

        if (u.Blocked)
        {
            _content.Children.Add(new Border
            {
                CornerRadius = new CornerRadius(8),
                Padding = new Thickness(12, 8, 12, 8),
                Background = new SolidColorBrush(Color.FromArgb(40, 220, 60, 50)),
                Child = new TextBlock { Text = Strings.ContactBlockedBanner(), TextWrapping = TextWrapping.Wrap, HorizontalAlignment = HorizontalAlignment.Center },
            });
        }

        var msgBtn = new Button
        {
            Content = Strings.ContactMessage(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            HorizontalAlignment = HorizontalAlignment.Center,
            MinWidth = 140,
            Margin = new Thickness(0, 6, 0, 4),
        };
        msgBtn.Click += (_, _) =>
        {
            NativeEngine.Command("SetOpenDM", new { UserID = u.ID, Open = true, ActionID = string.Empty });
            MessageRequested?.Invoke(new ThreadKey(ThreadKind.DirectMessage, u.ID));
        };
        _content.Children.Add(msgBtn);

        // Nickname (inline save/cancel icons)
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.ContactAliasLabel(), FontWeight = FontWeights.SemiBold });
        _aliasEdit = new InlineEditControl(Strings.ContactAliasLabel());
        _aliasEdit.SetValue(u.Alias, force: true);
        _aliasEdit.SaveRequested += val => NativeEngine.Command("AliasUser", new { UserID = u.ID, Alias = val, ActionID = string.Empty });
        _content.Children.Add(_aliasEdit);
        _content.Children.Add(new TextBlock { Text = Strings.ContactAliasHelp(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap });

        // Private Notes (clamped, wrapped, dirty-gated checkmark save button underneath on right + 2s debounce).
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.ContactNotes(), FontWeight = FontWeights.SemiBold });
        _committedNotes = u.Notes ?? string.Empty;
        _notesBox = new TextBox
        {
            PlaceholderText = Strings.ContactNotesLabel(),
            AcceptsReturn = true,
            TextWrapping = TextWrapping.Wrap,
            MinHeight = 84,
            MaxHeight = 200,
            MaxLength = EngineConstants.MaximumNotesCharacters,
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        ScrollViewer.SetVerticalScrollBarVisibility(_notesBox, ScrollBarVisibility.Auto);
        ScrollViewer.SetHorizontalScrollBarVisibility(_notesBox, ScrollBarVisibility.Disabled);

        _notesSaveBtn = UiHelpers.MakeBorderlessIconButton("\uE73E", Strings.ActionSave(), 15);
        _notesSaveBtn.HorizontalAlignment = HorizontalAlignment.Right;
        _notesSaveBtn.IsEnabled = draftNotes is not null;
        _notesSaveBtn.Click += (_, _) => CommitNotes();

        _suppressNotes = true;
        _notesBox.Text = draftNotes ?? _committedNotes;
        _suppressNotes = false;
        _notesBox.TextChanged += (_, _) =>
        {
            if (_suppressNotes) return;
            bool dirty = !string.Equals(_notesBox.Text, _committedNotes, StringComparison.Ordinal);
            _notesSaveBtn.IsEnabled = dirty;
            _notesDebounce.Stop();
            if (dirty) _notesDebounce.Start();
        };
        _notesBox.LostFocus += (_, _) => CommitNotes();

        _content.Children.Add(_notesBox);
        _content.Children.Add(_notesSaveBtn);
        _content.Children.Add(new TextBlock { Text = Strings.ContactNotesHelp(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap });

        // Disappearing Messages
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.ContactRetentionLabel(), FontWeight = FontWeights.SemiBold });
        long curRet = u.State?.Retention ?? 0;
        var retBtn = new Button
        {
            Content = DateFormatting.FormatRetentionLabel(curRet),
            HorizontalAlignment = HorizontalAlignment.Stretch,
            HorizontalContentAlignment = HorizontalAlignment.Left,
        };
        retBtn.Click += async (_, _) =>
        {
            var opts = DateFormatting.RetentionOptions();
            int idx = await _overlays.ShowPickerAsync(Strings.ContactRetentionLabel(), opts.Select(o => o.Label).ToList(), opts.ToList().FindIndex(o => o.Seconds == curRet));
            if (idx >= 0) NativeEngine.Command("SetDMRetention", new { UserID = u.ID, Retention = opts[idx].Seconds, ActionID = string.Empty });
        };
        _content.Children.Add(retBtn);
        _content.Children.Add(new TextBlock { Text = Strings.ContactRetentionHelp(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap });

        // Unified Mute/Unmute row
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.ContactNotifications(), FontWeight = FontWeights.SemiBold });
        var (isMuted, muteSub) = DateFormatting.FormatMuteSubtitle(u.State?.MutedUntil ?? 0, DateTimeOffset.Now);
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
                NativeEngine.Command("SetDMMutedUntil", new { UserID = u.ID, MutedUntil = 0L, ActionID = string.Empty });
            }
            else
            {
                var opts = DateFormatting.MuteOptions();
                int idx = await _overlays.ShowPickerAsync(Strings.MuteTitle(), opts.Select(o => o.Label).ToList());
                if (idx >= 0)
                {
                    NativeEngine.Command("SetDMMutedUntil", new { UserID = u.ID, MutedUntil = opts[idx].ComputeUntil(DateTimeOffset.Now), ActionID = string.Empty });
                }
            }
        };
        _content.Children.Add(muteBtn);

        // Privacy 3-state overrides
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.SettingsPrivacy(), FontWeight = FontWeights.SemiBold });
        _content.Children.Add(BuildOverrideCombo(
            Strings.SettingsReadReceipts(),
            u.State?.OverrideReadReceiptSetting == true,
            u.State?.ReadReceiptsEnabled == true,
            _ctrl.Store.Settings.DefaultSendReadReceipts,
            (ov, en) => NativeEngine.Command("SetDMReadReceiptSettings", new { UserID = u.ID, Override = ov, Enabled = en, ActionID = string.Empty })));
        _content.Children.Add(BuildOverrideCombo(
            Strings.SettingsTypingIndicators(),
            u.State?.OverrideTypingIndicatorSetting == true,
            u.State?.TypingIndicatorsEnabled == true,
            _ctrl.Store.Settings.DefaultSendTypingIndicators,
            (ov, en) => NativeEngine.Command("SetDMTypingIndicatorSettings", new { UserID = u.ID, Override = ov, Enabled = en, ActionID = string.Empty })));

        // Groups in Common
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.ContactGroupsInCommon(), FontWeight = FontWeights.SemiBold });
        var sharedGroups = _ctrl.Store.Groups.Values
            .Where(g => g.Users is not null && g.Users.Any(m => string.Equals(m.ID, u.ID, StringComparison.OrdinalIgnoreCase)))
            .ToList();
        if (sharedGroups.Count == 0)
        {
            _content.Children.Add(new TextBlock { Text = Strings.ContactGroupsNone(), Opacity = 0.7 });
        }
        else
        {
            foreach (var g in sharedGroups)
            {
                var gBtn = new Button
                {
                    Content = UiHelpers.EllipsizedText(string.IsNullOrWhiteSpace(g.Name) ? Strings.ContactUnnamed() : g.Name),
                    HorizontalAlignment = HorizontalAlignment.Stretch,
                    HorizontalContentAlignment = HorizontalAlignment.Left,
                };
                gBtn.Click += (_, _) => NavigateSubviewRequested?.Invoke(new SubviewDestination(SubviewKind.GroupInfo, g.ID));
                _content.Children.Add(gBtn);
            }
        }

        // Collapsible Advanced (non-selectable prefix ahead of selectable raw User ID; Copy copies ONLY raw ID)
        _content.Children.Add(UiHelpers.MakeDivider());
        var idRow = new Grid { ColumnSpacing = 8 };
        idRow.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        idRow.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        idRow.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        var idPrefix = new TextBlock { Text = $"{Strings.ContactUserId()}:", Opacity = 0.75, VerticalAlignment = VerticalAlignment.Center };
        var idVal = new TextBlock { Text = u.ID, IsTextSelectionEnabled = true, FontFamily = new FontFamily("Consolas"), FontSize = 12, TextWrapping = TextWrapping.Wrap, VerticalAlignment = VerticalAlignment.Center };
        var copyIdBtn = new Button { Content = Strings.ActionCopy() };
        copyIdBtn.Click += (_, _) => UiHelpers.CopyToClipboard(u.ID);
        Grid.SetColumn(idPrefix, 0);
        Grid.SetColumn(idVal, 1);
        Grid.SetColumn(copyIdBtn, 2);
        idRow.Children.Add(idPrefix);
        idRow.Children.Add(idVal);
        idRow.Children.Add(copyIdBtn);

        var advPanel = new StackPanel { Spacing = 8 };
        advPanel.Children.Add(idRow);
        if (u.IntroductionTime > 0)
        {
            advPanel.Children.Add(new TextBlock { Text = Strings.ContactIntroducedOn(DateFormatting.FormatDateOnly(u.IntroductionTime)), FontSize = 12, Opacity = 0.75 });
        }
        _content.Children.Add(new Expander { Header = Strings.ContactAdvanced(), HorizontalAlignment = HorizontalAlignment.Stretch, Content = advPanel });

        // Danger Zone
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.ContactDangerZone(), FontWeight = FontWeights.SemiBold, Foreground = new SolidColorBrush(Color.FromArgb(255, 210, 60, 50)) });

        bool isOpen = u.State?.Open == true;
        var hideBtn = new Button { Content = isOpen ? Strings.ThreadActionHide() : Strings.ContactShowChat(), HorizontalAlignment = HorizontalAlignment.Stretch };
        hideBtn.Click += async (_, _) =>
        {
            if (isOpen)
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmHideTitle(), Strings.ConfirmHideBody(), Strings.ThreadActionHide());
                if (ok) NativeEngine.Command("SetOpenDM", new { UserID = u.ID, Open = false, ActionID = string.Empty });
            }
            else
            {
                NativeEngine.Command("SetOpenDM", new { UserID = u.ID, Open = true, ActionID = string.Empty });
            }
        };

        var clearBtn = new Button { Content = Strings.ThreadActionClearHistory(), HorizontalAlignment = HorizontalAlignment.Stretch };
        clearBtn.Click += async (_, _) =>
        {
            var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmClearHistoryTitle(), Strings.ConfirmClearHistoryBody(), Strings.ConvClear(), destructive: true);
            if (ok) NativeEngine.Command("ClearDMChatHistory", new { UserID = u.ID, ActionID = string.Empty });
        };

        var blockBtn = new Button
        {
            Content = u.Blocked ? Strings.ThreadActionUnblockUser() : Strings.ThreadActionBlockUser(),
            HorizontalAlignment = HorizontalAlignment.Stretch,
            Background = u.Blocked ? null : new SolidColorBrush(Color.FromArgb(255, 196, 43, 28)),
            Foreground = u.Blocked ? null : new SolidColorBrush(Colors.White),
        };
        blockBtn.Click += async (_, _) =>
        {
            if (u.Blocked)
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ContactConfirmUnblockTitle(), Strings.ContactConfirmUnblockBody(), Strings.ThreadActionUnblockUser());
                if (ok) NativeEngine.Command("UnblockUser", new { UserID = u.ID, ActionID = string.Empty });
            }
            else
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmBlockUserTitle(), Strings.ConfirmBlockUserBody(), Strings.ThreadActionBlockUser(), destructive: true);
                if (ok) NativeEngine.Command("BlockUser", new { UserID = u.ID, ActionID = string.Empty });
            }
        };

        _content.Children.Add(hideBtn);
        _content.Children.Add(clearBtn);
        _content.Children.Add(blockBtn);
    }

    internal static ComboBox BuildOverrideCombo(string header, bool isOverride, bool enabled, bool defaultVal, Action<bool, bool> onChanged)
    {
        var combo = new ComboBox { Header = header, HorizontalAlignment = HorizontalAlignment.Stretch };
        combo.Items.Add(Strings.OverrideDefault(defaultVal ? Strings.OverrideOn() : Strings.OverrideOff()));
        combo.Items.Add(Strings.OverrideOn());
        combo.Items.Add(Strings.OverrideOff());
        combo.SelectedIndex = !isOverride ? 0 : (enabled ? 1 : 2);
        combo.SelectionChanged += (_, _) =>
        {
            if (combo.SelectedIndex == 0) onChanged(false, defaultVal);
            else if (combo.SelectedIndex == 1) onChanged(true, true);
            else if (combo.SelectedIndex == 2) onChanged(true, false);
        };
        return combo;
    }
}
