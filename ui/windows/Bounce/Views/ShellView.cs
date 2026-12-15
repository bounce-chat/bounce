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
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Markup;
using Microsoft.UI.Xaml.Media;
using System.Collections.ObjectModel;
using Windows.System;
using Windows.UI;

namespace Bounce.Views;

/// <summary>
/// Adaptive Desktop Split-View Main Shell (Section 6.3):
/// - Wide (>= 720px): 310px Thread List sidebar + Detail Pane side by side.
/// - Narrow (< 720px): single-pane mode showing either Thread List (with narrow banners above it)
///   or active Conversation / Group Invite full-width.
/// - True WinUI ListView container recycling (ObservableCollection&lt;ThreadRowSummary&gt; +
///   ContainerContentChanging) so thousands of threads allocate only ~20 visible containers.
/// </summary>
public sealed class ShellView : Grid
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly nint _hwnd;

    private readonly ColumnDefinition _sidebarCol;
    private readonly ColumnDefinition _detailCol;
    private readonly Grid _sidebarGrid;
    private readonly StackPanel _narrowBannerSlot;
    private readonly ListView _threadListView;
    private readonly ObservableCollection<ThreadRowSummary> _threadItems = [];
    private readonly Dictionary<string, List<Action>> _avatarRefreshers = new(StringComparer.OrdinalIgnoreCase);
    private readonly StackPanel _emptyThreadsPanel;
    private readonly TextBlock _emptyTitle;
    private readonly TextBlock _emptyBody;
    private readonly Image _brandIcon;
    private readonly TextBox _searchBox;
    private readonly Button _searchBtn;
    private readonly Button _menuBtn;
    private readonly Border _detailHost;

    private bool _searchOpen;
    private bool _isNarrow;
    private bool _hasDetailOpen;
    private bool _suppressSelection;

    public event Action<ThreadKey>? ThreadSelected;
    public event Action<SubviewDestination>? SubviewRequested;

    public bool IsNarrow => _isNarrow;

    public ShellView(AppController ctrl, OverlayHost overlays, nint hwnd)
    {
        _ctrl = ctrl;
        _overlays = overlays;
        _hwnd = hwnd;

        _sidebarCol = new ColumnDefinition { Width = new GridLength(310) };
        _detailCol = new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) };
        ColumnDefinitions.Add(_sidebarCol);
        ColumnDefinitions.Add(_detailCol);

        // --- Left Sidebar ---
        _sidebarGrid = new Grid
        {
            BorderBrush = (Brush)Application.Current.Resources["DividerStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(0, 0, 1, 0),
        };
        _sidebarGrid.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        _sidebarGrid.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        _sidebarGrid.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });

        _narrowBannerSlot = new StackPanel();

        var itemTemplate = (DataTemplate)XamlReader.Load(
            """<DataTemplate xmlns="http://schemas.microsoft.com/winfx/2006/xaml/presentation"><Border HorizontalAlignment="Stretch" /></DataTemplate>""");
        var itemContainerStyle = new Style(typeof(ListViewItem));
        itemContainerStyle.Setters.Add(new Setter(Control.HorizontalContentAlignmentProperty, HorizontalAlignment.Stretch));
        itemContainerStyle.Setters.Add(new Setter(Control.PaddingProperty, new Thickness(0)));
        itemContainerStyle.Setters.Add(new Setter(FrameworkElement.MarginProperty, new Thickness(0, 1, 0, 1)));
        itemContainerStyle.Setters.Add(new Setter(FrameworkElement.MinHeightProperty, 0.0));

        _threadListView = new ListView
        {
            SelectionMode = ListViewSelectionMode.Single,
            Padding = new Thickness(6, 6, 6, 6),
            ItemsSource = _threadItems,
            ItemTemplate = itemTemplate,
            ItemContainerStyle = itemContainerStyle,
        };
        _threadListView.ContainerContentChanging += OnThreadContainerContentChanging;
        _threadListView.SelectionChanged += (_, _) =>
        {
            if (_suppressSelection) return;
            if (_threadListView.SelectedIndex >= 0 && _threadListView.SelectedIndex < _threadItems.Count)
            {
                ThreadSelected?.Invoke(_threadItems[_threadListView.SelectedIndex].Key);
            }
        };

        _emptyTitle = new TextBlock { FontSize = 15, FontWeight = FontWeights.SemiBold, HorizontalAlignment = HorizontalAlignment.Center, TextWrapping = TextWrapping.Wrap };
        _emptyBody = new TextBlock { FontSize = 13, Opacity = 0.7, HorizontalAlignment = HorizontalAlignment.Center, TextAlignment = TextAlignment.Center, TextWrapping = TextWrapping.Wrap };
        _emptyThreadsPanel = new StackPanel
        {
            Spacing = 6,
            Padding = new Thickness(20),
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
            Visibility = Visibility.Collapsed,
            Children = { _emptyTitle, _emptyBody },
        };

        var listArea = new Grid();
        listArea.Children.Add(_threadListView);
        listArea.Children.Add(_emptyThreadsPanel);

        // Pinned bottom bar (Section 6.3): Bounce icon far left, borderless search + upward menu far right.
        var bottomBar = new Grid
        {
            Padding = new Thickness(10, 8, 8, 8),
            BorderBrush = (Brush)Application.Current.Resources["DividerStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(0, 1, 0, 0),
            ColumnSpacing = 6,
        };
        bottomBar.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        bottomBar.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        bottomBar.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        _brandIcon = new Image
        {
            Source = UiHelpers.LoadBundledIcon("icon.png"),
            Width = 24,
            Height = 24,
            HorizontalAlignment = HorizontalAlignment.Left,
            VerticalAlignment = VerticalAlignment.Center,
        };

        _searchBox = new TextBox
        {
            PlaceholderText = Strings.ThreadsSearchHint(),
            Visibility = Visibility.Collapsed,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            VerticalAlignment = VerticalAlignment.Center,
        };
        _searchBox.TextChanged += (_, _) => RefreshThreadList();
        _searchBox.LostFocus += (_, _) =>
        {
            if (string.IsNullOrEmpty(_searchBox.Text)) CollapseSearch();
        };
        _searchBox.KeyDown += (_, e) =>
        {
            if (e.Key == VirtualKey.Escape)
            {
                e.Handled = true;
                ClearAndCollapseSearch();
            }
        };

        var leftSlot = new Grid();
        leftSlot.Children.Add(_brandIcon);
        leftSlot.Children.Add(_searchBox);

        _searchBtn = UiHelpers.MakeBorderlessIconButton("\uE721", Strings.ThreadsSearch(), 15);
        _searchBtn.Click += (_, _) =>
        {
            if (_searchOpen && string.IsNullOrEmpty(_searchBox.Text)) CollapseSearch();
            else OpenSearch();
        };

        _menuBtn = UiHelpers.MakeBorderlessIconButton("\uE700", Strings.ThreadsMore(), 15);
        _menuBtn.Click += (_, _) => ShowMainMenu();

        Grid.SetColumn(leftSlot, 0);
        Grid.SetColumn(_searchBtn, 1);
        Grid.SetColumn(_menuBtn, 2);
        bottomBar.Children.Add(leftSlot);
        bottomBar.Children.Add(_searchBtn);
        bottomBar.Children.Add(_menuBtn);

        Grid.SetRow(_narrowBannerSlot, 0);
        Grid.SetRow(listArea, 1);
        Grid.SetRow(bottomBar, 2);
        _sidebarGrid.Children.Add(_narrowBannerSlot);
        _sidebarGrid.Children.Add(listArea);
        _sidebarGrid.Children.Add(bottomBar);

        // --- Right Detail Pane ---
        _detailHost = new Border
        {
            HorizontalAlignment = HorizontalAlignment.Stretch,
            VerticalAlignment = VerticalAlignment.Stretch,
        };

        SetColumn(_sidebarGrid, 0);
        SetColumn(_detailHost, 1);
        Children.Add(_sidebarGrid);
        Children.Add(_detailHost);

        _ctrl.Images.ImageReady += OnAvatarImageReady;

        ShowEmptyDetail();
    }

    public StackPanel NarrowBannerSlot => _narrowBannerSlot;

    public void SetNarrowMode(bool narrow)
    {
        if (_isNarrow == narrow) return;
        _isNarrow = narrow;
        UpdateAdaptiveLayout();
    }

    private void UpdateAdaptiveLayout()
    {
        if (!_isNarrow)
        {
            _sidebarCol.Width = new GridLength(310);
            _detailCol.Width = new GridLength(1, GridUnitType.Star);
            _sidebarGrid.Visibility = Visibility.Visible;
            _sidebarGrid.BorderThickness = new Thickness(0, 0, 1, 0);
            _detailHost.Visibility = Visibility.Visible;
            return;
        }

        _sidebarGrid.BorderThickness = new Thickness(0);
        if (_hasDetailOpen)
        {
            _sidebarCol.Width = new GridLength(0);
            _detailCol.Width = new GridLength(1, GridUnitType.Star);
            _sidebarGrid.Visibility = Visibility.Collapsed;
            _detailHost.Visibility = Visibility.Visible;
        }
        else
        {
            _sidebarCol.Width = new GridLength(1, GridUnitType.Star);
            _detailCol.Width = new GridLength(0);
            _sidebarGrid.Visibility = Visibility.Visible;
            _detailHost.Visibility = Visibility.Collapsed;
        }
    }

    public void SetDetailContent(UIElement content)
    {
        _hasDetailOpen = true;
        _detailHost.Child = content;
        UpdateAdaptiveLayout();
    }

    public void ShowEmptyDetail()
    {
        _hasDetailOpen = false;
        _detailHost.Child = new TextBlock
        {
            Text = Strings.ThreadsSelectPrompt(),
            Opacity = 0.6,
            FontSize = 15,
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
        };
        UpdateAdaptiveLayout();
    }

    public void OpenSearch()
    {
        _searchOpen = true;
        _brandIcon.Visibility = Visibility.Collapsed;
        _searchBox.Visibility = Visibility.Visible;
        _searchBox.PlaceholderText = Strings.ThreadsSearchHint();
        _searchBox.Focus(FocusState.Programmatic);
    }

    public void CollapseSearchIfEmpty()
    {
        if (_searchOpen && string.IsNullOrEmpty(_searchBox.Text)) CollapseSearch();
    }

    public bool HandleEscape()
    {
        if (_searchOpen)
        {
            ClearAndCollapseSearch();
            return true;
        }
        return false;
    }

    private void CollapseSearch()
    {
        _searchOpen = false;
        _searchBox.Visibility = Visibility.Collapsed;
        _brandIcon.Visibility = Visibility.Visible;
    }

    private void ClearAndCollapseSearch()
    {
        _searchBox.Text = string.Empty;
        CollapseSearch();
        RefreshThreadList();
    }

    private void ShowMainMenu()
    {
        var flyout = new MenuFlyout { Placement = FlyoutPlacementMode.TopEdgeAlignedRight };
        bool revoked = _ctrl.Store.DeviceRevoked;

        var addContact = new MenuFlyoutItem { Text = Strings.AddContact(), IsEnabled = !revoked };
        addContact.Click += (_, _) => SubviewRequested?.Invoke(new SubviewDestination(SubviewKind.AddContact));

        var contacts = new MenuFlyoutItem { Text = Strings.ContactsTitle() };
        contacts.Click += (_, _) => SubviewRequested?.Invoke(new SubviewDestination(SubviewKind.Contacts));

        var newGroup = new MenuFlyoutItem { Text = Strings.NewGroup() };
        newGroup.Click += (_, _) => SubviewRequested?.Invoke(new SubviewDestination(SubviewKind.NewGroup));

        var devices = new MenuFlyoutItem { Text = Strings.DevicesTitle(), IsEnabled = !revoked };
        devices.Click += (_, _) => SubviewRequested?.Invoke(new SubviewDestination(SubviewKind.MyDevices));

        var settings = new MenuFlyoutItem { Text = Strings.SettingsTitle() };
        settings.Click += (_, _) => SubviewRequested?.Invoke(new SubviewDestination(SubviewKind.Settings));

        flyout.Items.Add(addContact);
        flyout.Items.Add(contacts);
        flyout.Items.Add(newGroup);
        flyout.Items.Add(devices);
        flyout.Items.Add(settings);
        flyout.ShowAt(_menuBtn);
    }

    private void OnAvatarImageReady(string fileId)
    {
        if (_avatarRefreshers.TryGetValue(fileId, out var list))
        {
            foreach (var cb in list.ToList())
            {
                try { cb(); } catch { }
            }
        }
    }

    public void RefreshThreadList()
    {
        string q = _searchBox.Text?.Trim() ?? string.Empty;
        var now = DateTimeOffset.Now;
        var nextRows = _ctrl.Store.GetThreadList(q, now);

        _suppressSelection = true;

        if (nextRows.Count == 0)
        {
            _threadItems.Clear();
            _emptyThreadsPanel.Visibility = Visibility.Visible;
            if (string.IsNullOrEmpty(q))
            {
                _emptyTitle.Text = Strings.ThreadsEmptyTitle();
                _emptyBody.Text = Strings.ThreadsEmptyBody();
                _emptyBody.Visibility = Visibility.Visible;
            }
            else
            {
                _emptyTitle.Text = Strings.ThreadsNoResults();
                _emptyBody.Visibility = Visibility.Collapsed;
            }
            _suppressSelection = false;
            return;
        }

        _emptyThreadsPanel.Visibility = Visibility.Collapsed;

        // Incremental diff on lightweight ThreadRowSummary collection (no eager UIElement rebuilds!).
        int minLen = Math.Min(_threadItems.Count, nextRows.Count);
        for (int i = 0; i < minLen; i++)
        {
            var cur = _threadItems[i];
            var nxt = nextRows[i];
            if (cur != nxt)
            {
                _threadItems[i] = nxt;
            }
            else if (_threadListView.ContainerFromIndex(i) is ListViewItem lvi && lvi.ContentTemplateRoot is Border b)
            {
                // Keep active-selection tint synced even when row summary fields didn't change.
                BindThreadContainer(b, nxt, now);
            }
        }
        while (_threadItems.Count > nextRows.Count)
        {
            _threadItems.RemoveAt(_threadItems.Count - 1);
        }
        for (int i = minLen; i < nextRows.Count; i++)
        {
            _threadItems.Add(nextRows[i]);
        }

        int selectedIdx = -1;
        if (_ctrl.Store.ActiveSubview.Kind == SubviewKind.None && !_ctrl.Store.ActiveThread.IsEmpty)
        {
            for (int i = 0; i < _threadItems.Count; i++)
            {
                if (_threadItems[i].Key == _ctrl.Store.ActiveThread)
                {
                    selectedIdx = i;
                    break;
                }
            }
        }
        _threadListView.SelectedIndex = selectedIdx;
        _suppressSelection = false;
    }

    private void OnThreadContainerContentChanging(ListViewBase sender, ContainerContentChangingEventArgs args)
    {
        args.Handled = true;
        if (args.ItemContainer?.ContentTemplateRoot is not Border root) return;

        UnregisterContainerRefreshers(root);
        if (args.InRecycleQueue)
        {
            root.Child = null;
            root.ContextFlyout = null;
            return;
        }

        if (args.Item is ThreadRowSummary row)
        {
            BindThreadContainer(root, row, DateTimeOffset.Now);
        }
    }

    private void BindThreadContainer(Border container, ThreadRowSummary row, DateTimeOffset now)
    {
        UnregisterContainerRefreshers(container);

        bool isDark = UiHelpers.IsDarkTheme(this);
        bool isSelected = _ctrl.Store.ActiveSubview.Kind == SubviewKind.None && _ctrl.Store.ActiveThread == row.Key;
        byte tint = isDark ? (byte)255 : (byte)0;

        container.CornerRadius = new CornerRadius(8);
        container.Padding = new Thickness(8, 8, 10, 8);
        container.Background = isSelected
            ? new SolidColorBrush(Color.FromArgb(23, tint, tint, tint))
            : new SolidColorBrush(Colors.Transparent);

        var grid = new Grid { ColumnSpacing = 10 };
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        var avatar = new AvatarControl(42);
        avatar.Update(row.Key.Id, row.Title, row.ImageId, _ctrl.Images, row.IsNoteToSelf, row.IsOnline);
        if (!string.IsNullOrEmpty(row.ImageId))
        {
            Action cb = () => avatar.Update(row.Key.Id, row.Title, row.ImageId, _ctrl.Images, row.IsNoteToSelf, row.IsOnline);
            RegisterContainerRefresher(container, row.ImageId, cb);
        }

        var textCol = new StackPanel { Spacing = 2, VerticalAlignment = VerticalAlignment.Center };
        var titleRow = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 5 };
        titleRow.Children.Add(UiHelpers.EllipsizedText(row.Title, fontSize: 14, bold: row.UnreadCount > 0));
        if (row.IsMuted)
        {
            titleRow.Children.Add(new FontIcon { Glyph = "\uE74F", FontSize = 11, Opacity = 0.6, VerticalAlignment = VerticalAlignment.Center });
        }

        var previewTb = UiHelpers.EllipsizedText(row.PreviewText, fontSize: 12);
        previewTb.Opacity = row.PreviewIsTyping || row.PreviewIsDraft ? 0.95 : 0.7;
        if (row.PreviewIsTyping) previewTb.FontStyle = Windows.UI.Text.FontStyle.Italic;
        textCol.Children.Add(titleRow);
        textCol.Children.Add(previewTb);

        var rightCol = new StackPanel { Spacing = 4, VerticalAlignment = VerticalAlignment.Center, HorizontalAlignment = HorizontalAlignment.Right };
        rightCol.Children.Add(new TextBlock
        {
            Text = DateFormatting.FormatRelativeTime(row.DisplayTimestamp, now),
            FontSize = 11,
            Opacity = 0.65,
            HorizontalAlignment = HorizontalAlignment.Right,
        });

        if (row.UnreadCount > 0)
        {
            rightCol.Children.Add(new Border
            {
                CornerRadius = new CornerRadius(10),
                Padding = new Thickness(6, 1, 6, 1),
                Background = (Brush)Application.Current.Resources["AccentFillColorDefaultBrush"],
                HorizontalAlignment = HorizontalAlignment.Right,
                Child = new TextBlock
                {
                    Text = DateFormatting.FormatUnreadBadge(row.UnreadCount),
                    FontSize = 11,
                    FontWeight = FontWeights.SemiBold,
                    Foreground = new SolidColorBrush(Colors.White),
                },
            });
        }
        else if (row.OutgoingDelivery != DeliveryState.None)
        {
            string iconName = row.OutgoingDelivery switch
            {
                DeliveryState.OnDevice => "pending.png",
                DeliveryState.Synced => "synced.png",
                DeliveryState.Delivered => "delivered.png",
                DeliveryState.Read => "read.png",
                DeliveryState.Undeliverable => "error.png",
                _ => string.Empty,
            };
            if (!string.IsNullOrEmpty(iconName))
            {
                string folder = isDark ? "white" : "black";
                rightCol.Children.Add(new Image
                {
                    Source = UiHelpers.LoadBundledIcon($"chat_bubble/{folder}/{iconName}"),
                    Width = 14,
                    Height = 14,
                    Opacity = 0.75,
                    HorizontalAlignment = HorizontalAlignment.Right,
                });
            }
        }

        Grid.SetColumn(avatar, 0);
        Grid.SetColumn(textCol, 1);
        Grid.SetColumn(rightCol, 2);
        grid.Children.Add(avatar);
        grid.Children.Add(textCol);
        grid.Children.Add(rightCol);
        container.Child = grid;
        container.ContextFlyout = row.IsPendingInvite ? null : BuildRowContextMenu(row);
    }

    private void RegisterContainerRefresher(Border container, string fileId, Action cb)
    {
        if (!_avatarRefreshers.TryGetValue(fileId, out var list))
        {
            list = [];
            _avatarRefreshers[fileId] = list;
        }
        list.Add(cb);
        container.Tag = (fileId, cb);
    }

    private void UnregisterContainerRefreshers(Border container)
    {
        if (container.Tag is ValueTuple<string, Action> reg)
        {
            if (_avatarRefreshers.TryGetValue(reg.Item1, out var list))
            {
                list.Remove(reg.Item2);
                if (list.Count == 0) _avatarRefreshers.Remove(reg.Item1);
            }
            container.Tag = null;
        }
    }

    private MenuFlyout BuildRowContextMenu(ThreadRowSummary row)
    {
        var menu = new MenuFlyout();

        if (row.Key.Kind == ThreadKind.DirectMessage)
        {
            string uid = row.Key.Id;
            if (!row.IsNoteToSelf)
            {
                var muteItem = new MenuFlyoutItem { Text = row.IsMuted ? Strings.ThreadActionUnmute() : Strings.ThreadActionMute() };
                muteItem.Click += async (_, _) => await HandleMuteToggleAsync(row.Key, row.IsMuted);
                menu.Items.Add(muteItem);
            }

            var clearItem = new MenuFlyoutItem { Text = Strings.ThreadActionClearHistory() };
            clearItem.Click += async (_, _) =>
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmClearHistoryTitle(), Strings.ConfirmClearHistoryBody(), Strings.ConvClear(), destructive: true);
                if (ok) NativeEngine.Command("ClearDMChatHistory", new { UserID = uid, ActionID = string.Empty });
            };
            menu.Items.Add(clearItem);

            var hideItem = new MenuFlyoutItem { Text = Strings.ThreadActionHide() };
            hideItem.Click += async (_, _) =>
            {
                string body = row.IsNoteToSelf ? Strings.ConfirmHideNoteToSelfBody() : Strings.ConfirmHideBody();
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmHideTitle(), body, Strings.ThreadActionHide());
                if (ok) NativeEngine.Command("SetOpenDM", new { UserID = uid, Open = false, ActionID = string.Empty });
            };
            menu.Items.Add(hideItem);

            if (!row.IsNoteToSelf && _ctrl.Store.Users.TryGetValue(uid, out var user))
            {
                var blockItem = new MenuFlyoutItem { Text = user.Blocked ? Strings.ThreadActionUnblockUser() : Strings.ThreadActionBlockUser() };
                blockItem.Click += async (_, _) =>
                {
                    if (user.Blocked)
                    {
                        var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ContactConfirmUnblockTitle(), Strings.ContactConfirmUnblockBody(), Strings.ThreadActionUnblockUser());
                        if (ok) NativeEngine.Command("UnblockUser", new { UserID = uid, ActionID = string.Empty });
                    }
                    else
                    {
                        var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmBlockUserTitle(), Strings.ConfirmBlockUserBody(), Strings.ThreadActionBlockUser(), destructive: true);
                        if (ok) NativeEngine.Command("BlockUser", new { UserID = uid, ActionID = string.Empty });
                    }
                };
                menu.Items.Add(blockItem);
            }
        }
        else
        {
            string gid = row.Key.Id;
            var muteItem = new MenuFlyoutItem { Text = row.IsMuted ? Strings.ThreadActionUnmute() : Strings.ThreadActionMute() };
            muteItem.Click += async (_, _) => await HandleMuteToggleAsync(row.Key, row.IsMuted);
            menu.Items.Add(muteItem);

            var clearItem = new MenuFlyoutItem { Text = Strings.ThreadActionClearHistory() };
            clearItem.Click += async (_, _) =>
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmClearHistoryTitle(), Strings.ConfirmClearHistoryBody(), Strings.ConvClear(), destructive: true);
                if (ok) NativeEngine.Command("ClearGroupChatHistory", new { GroupID = gid, ActionID = string.Empty });
            };
            menu.Items.Add(clearItem);

            var leaveItem = new MenuFlyoutItem { Text = Strings.ThreadActionLeave() };
            leaveItem.Click += async (_, _) =>
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmLeaveTitle(), Strings.ConfirmLeaveBody(), Strings.GroupInfoActionLeave(), destructive: true);
                if (ok) NativeEngine.Command("RemoveUserFromGroup", new { GroupID = gid, UserID = _ctrl.Store.SelfId, ActionID = string.Empty });
            };
            menu.Items.Add(leaveItem);

            var blockItem = new MenuFlyoutItem { Text = Strings.ThreadActionBlockGroup() };
            blockItem.Click += async (_, _) =>
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmBlockGroupTitle(), Strings.ConfirmBlockGroupBody(), Strings.GroupInfoActionBlock(), destructive: true);
                if (ok) NativeEngine.Command("BlockGroup", new { GroupID = gid, ActionID = string.Empty });
            };
            menu.Items.Add(blockItem);
        }

        return menu;
    }

    private async Task HandleMuteToggleAsync(ThreadKey key, bool currentlyMuted)
    {
        long mutedUntil = 0;
        if (!currentlyMuted)
        {
            var opts = DateFormatting.MuteOptions();
            int choice = await _overlays.ShowPickerAsync(Strings.MuteTitle(), opts.Select(o => o.Label).ToList());
            if (choice < 0) return;
            mutedUntil = opts[choice].ComputeUntil(DateTimeOffset.Now);
        }
        if (key.Kind == ThreadKind.DirectMessage)
            NativeEngine.Command("SetDMMutedUntil", new { UserID = key.Id, MutedUntil = mutedUntil, ActionID = string.Empty });
        else
            NativeEngine.Command("SetGroupMutedUntil", new { GroupID = key.Id, MutedUntil = mutedUntil, ActionID = string.Empty });
    }
}
