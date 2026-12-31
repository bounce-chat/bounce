using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.Overlays;
using Bounce.Services;
using Bounce.State;
using Bounce.Util;
using Microsoft.UI;
using Microsoft.UI.Input;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Markup;
using Microsoft.UI.Xaml.Media;
using System.Collections.ObjectModel;
using Windows.System;
using Windows.UI;
using Windows.UI.Core;

namespace Bounce.Views;

/// <summary>
/// Implements Section 6.4 Conversation Screen (DM, Group, Note to Self) with TRUE WinUI 3
/// ListView container recycling (ObservableCollection&lt;TimelineRowVm&gt; + ContainerContentChanging):
/// - Only ~20-30 visible ListViewItem containers ever exist in memory even at 100k+ messages.
/// - Avatars, images, and video thumbnails decode ONLY when rows enter the viewport and
///   release references immediately when recycled (InRecycleQueue).
/// - True incremental head-prepend (Insert(0, vm)) with ItemsStackPanel anchor preservation,
///   tail append, and in-place realized-container rebinding.
/// - Adaptive narrow-mode Back button in header when window width &lt; 720px.
/// </summary>
public sealed class ConversationView : Grid
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly VideoThumbnailService _videoThumbs;
    private readonly nint _hwnd;
    private readonly Action<bool> _onToggleWindowFullscreen;

    public ThreadKey CurrentThread { get; private set; }
    public event Action<SubviewDestination>? NavigateSubviewRequested;
    public event Action<ThreadKey>? OpenThreadRequested;
    public event Action? NarrowBackRequested;

    // Header
    private readonly Grid _headerGrid;
    private readonly Button _narrowBackBtn;
    private readonly StackPanel _headerClickArea;
    private readonly AvatarControl _headerAvatar;
    private readonly TextBlock _headerTitle;
    private readonly TextBlock _headerSubtitle;
    private readonly Button _headerOverflowBtn;

    // Virtualized Timeline
    private readonly ListView _listView;
    private readonly ObservableCollection<TimelineRowVm> _rows = [];
    private readonly Dictionary<string, List<Action>> _assetRefreshers = new(StringComparer.OrdinalIgnoreCase);
    private readonly StackPanel _emptyStatePanel;
    private readonly Button _jumpToBottomBtn;
    private readonly Border _jumpUnreadBadge;
    private readonly TextBlock _jumpUnreadText;

    private ScrollViewer? _scrollViewer;
    private ItemsStackPanel? _itemsPanel;
    private bool _pinnedToBottom = true;
    private bool _suppressScrollTracking;
    private long _pinLockUntilMs;
    private double _lastObservedScrollableHeight = -1;
    private int _renderedRevision = -1;

    private sealed class TimelineRowVm
    {
        public bool IsDateSeparator { get; init; }
        public DateTimeOffset DateDay { get; init; }
        public string ItemId { get; init; } = string.Empty;
        public TimelineItem? Item { get; set; }
        public int Stamp { get; set; }
        public bool FirstInRun { get; set; }
        public bool LastInRun { get; set; }
        public string RenderedTimeLabel { get; set; } = string.Empty;
    }

    // Composer
    private readonly TextBlock _typingLabel;
    private readonly Border _disabledBanner;
    private readonly TextBlock _disabledBannerText;
    private readonly StackPanel _composerArea;
    private readonly StackPanel _attachmentStrip;
    private readonly TextBlock _charCountText;
    private readonly TextBox _composerInput;
    private readonly Button _attachBtn;
    private readonly List<AttachmentSendInput> _pendingAttachments = [];
    private readonly Microsoft.UI.Dispatching.DispatcherQueueTimer _draftTimer;
    private long _lastTypingSentMs;
    private bool _suppressDraft;
    private string _lastAppliedDraftThread = string.Empty;

    public ConversationView(
        AppController ctrl,
        OverlayHost overlays,
        VideoThumbnailService videoThumbs,
        nint hwnd,
        Action<bool> onToggleWindowFullscreen)
    {
        _ctrl = ctrl;
        _overlays = overlays;
        _videoThumbs = videoThumbs;
        _hwnd = hwnd;
        _onToggleWindowFullscreen = onToggleWindowFullscreen;

        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });

        // --- Header ---
        _narrowBackBtn = UiHelpers.MakeBorderlessIconButton("\uE72B", Strings.ConvBack(), 15);
        _narrowBackBtn.Visibility = Visibility.Collapsed;
        _narrowBackBtn.Click += (_, _) => NarrowBackRequested?.Invoke();

        _headerAvatar = new AvatarControl(38);
        _headerTitle = UiHelpers.EllipsizedText(string.Empty, fontSize: 15, bold: true);
        _headerSubtitle = UiHelpers.EllipsizedText(string.Empty, fontSize: 12);
        _headerSubtitle.Opacity = 0.7;

        var titleStack = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 1 };
        titleStack.Children.Add(_headerTitle);
        titleStack.Children.Add(_headerSubtitle);

        _headerClickArea = new StackPanel
        {
            Orientation = Orientation.Horizontal,
            Spacing = 10,
            VerticalAlignment = VerticalAlignment.Center,
            Children = { _headerAvatar, titleStack },
        };
        _headerClickArea.Tapped += (_, _) => OnHeaderClicked();

        _headerOverflowBtn = UiHelpers.MakeBorderlessIconButton("\uE712", Strings.ConvMoreOptions(), 16);
        _headerOverflowBtn.Click += (_, _) => ShowHeaderMenu();

        _headerGrid = new Grid
        {
            Padding = new Thickness(12, 10, 12, 10),
            BorderBrush = (Brush)Application.Current.Resources["DividerStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(0, 0, 0, 1),
            ColumnSpacing = 8,
        };
        _headerGrid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        _headerGrid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        _headerGrid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        Grid.SetColumn(_narrowBackBtn, 0);
        Grid.SetColumn(_headerClickArea, 1);
        Grid.SetColumn(_headerOverflowBtn, 2);
        _headerGrid.Children.Add(_narrowBackBtn);
        _headerGrid.Children.Add(_headerClickArea);
        _headerGrid.Children.Add(_headerOverflowBtn);

        // --- Virtualized Timeline with Container Recycling ---
        var itemTemplate = (DataTemplate)XamlReader.Load(
            """<DataTemplate xmlns="http://schemas.microsoft.com/winfx/2006/xaml/presentation"><Border HorizontalAlignment="Stretch" /></DataTemplate>""");
        var containerStyle = new Style(typeof(ListViewItem));
        containerStyle.Setters.Add(new Setter(Control.HorizontalContentAlignmentProperty, HorizontalAlignment.Stretch));
        containerStyle.Setters.Add(new Setter(Control.PaddingProperty, new Thickness(0)));
        containerStyle.Setters.Add(new Setter(FrameworkElement.MarginProperty, new Thickness(0)));
        containerStyle.Setters.Add(new Setter(FrameworkElement.MinHeightProperty, 0.0));

        _listView = new ListView
        {
            SelectionMode = ListViewSelectionMode.None,
            IsItemClickEnabled = false,
            Padding = new Thickness(8, 10, 8, 12),
            ItemsSource = _rows,
            ItemTemplate = itemTemplate,
            ItemContainerStyle = containerStyle,
        };
        _listView.ContainerContentChanging += OnContainerContentChanging;
        _listView.Loaded += (_, _) => HookTimelineScrollControls();
        _listView.LayoutUpdated += OnListViewLayoutUpdated;

        _emptyStatePanel = new StackPanel
        {
            Spacing = 6,
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
            Visibility = Visibility.Collapsed,
            Children =
            {
                new TextBlock { Text = Strings.ConvEmptyTitle(), FontSize = 16, FontWeight = FontWeights.SemiBold, HorizontalAlignment = HorizontalAlignment.Center },
                new TextBlock { Text = Strings.ConvEmptySubtitle(), FontSize = 13, Opacity = 0.7, HorizontalAlignment = HorizontalAlignment.Center },
            },
        };

        // Floating Jump-to-bottom button using bundled jump_to_bottom.png directly (no extra circle chrome).
        _jumpUnreadText = new TextBlock { FontSize = 11, FontWeight = FontWeights.SemiBold, Foreground = new SolidColorBrush(Colors.White) };
        _jumpUnreadBadge = new Border
        {
            CornerRadius = new CornerRadius(10),
            Padding = new Thickness(6, 1, 6, 1),
            Background = (Brush)Application.Current.Resources["AccentFillColorDefaultBrush"],
            HorizontalAlignment = HorizontalAlignment.Right,
            VerticalAlignment = VerticalAlignment.Top,
            Visibility = Visibility.Collapsed,
            IsHitTestVisible = false,
            Child = _jumpUnreadText,
        };

        var jumpIcon = new Image
        {
            Source = UiHelpers.LoadBundledIcon("thread/jump_to_bottom.png"),
            Width = 46,
            Height = 46,
            Stretch = Stretch.Uniform,
        };
        var jumpContent = new Grid { Width = 48, Height = 48 };
        jumpContent.Children.Add(jumpIcon);
        jumpContent.Children.Add(_jumpUnreadBadge);

        _jumpToBottomBtn = new Button
        {
            Background = new SolidColorBrush(Colors.Transparent),
            BorderBrush = new SolidColorBrush(Colors.Transparent),
            BorderThickness = new Thickness(0),
            Padding = new Thickness(0),
            CornerRadius = new CornerRadius(24),
            HorizontalAlignment = HorizontalAlignment.Right,
            VerticalAlignment = VerticalAlignment.Bottom,
            Margin = new Thickness(0, 0, 18, 14),
            Visibility = Visibility.Collapsed,
            Content = jumpContent,
        };
        ToolTipService.SetToolTip(_jumpToBottomBtn, Strings.ConvJumpToBottom());
        _jumpToBottomBtn.Click += (_, _) => ScrollToBottom(force: true);
        _jumpToBottomBtn.PointerWheelChanged += (_, e) =>
        {
            if (_scrollViewer is not null)
            {
                int delta = e.GetCurrentPoint(_jumpToBottomBtn).Properties.MouseWheelDelta;
                _scrollViewer.ChangeView(null, Math.Max(0, _scrollViewer.VerticalOffset - delta), null, disableAnimation: true);
                e.Handled = true;
            }
        };

        var timelineGrid = new Grid();
        timelineGrid.Children.Add(_listView);
        timelineGrid.Children.Add(_emptyStatePanel);
        timelineGrid.Children.Add(_jumpToBottomBtn);

        // --- Desktop Composer ---
        _typingLabel = new TextBlock
        {
            FontSize = 12,
            Opacity = 0.75,
            FontStyle = Windows.UI.Text.FontStyle.Italic,
            Margin = new Thickness(16, 2, 16, 4),
            Visibility = Visibility.Collapsed,
        };

        _disabledBannerText = new TextBlock
        {
            HorizontalAlignment = HorizontalAlignment.Center,
            Opacity = 0.8,
            TextWrapping = TextWrapping.Wrap,
        };
        _disabledBanner = new Border
        {
            Padding = new Thickness(16, 12, 16, 12),
            Background = (Brush)Application.Current.Resources["LayerFillColorDefaultBrush"],
            BorderBrush = (Brush)Application.Current.Resources["DividerStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(0, 1, 0, 0),
            Visibility = Visibility.Collapsed,
            Child = _disabledBannerText,
        };

        _attachmentStrip = new StackPanel
        {
            Orientation = Orientation.Horizontal,
            Spacing = 6,
            Margin = new Thickness(12, 6, 12, 0),
            Visibility = Visibility.Collapsed,
        };

        _charCountText = new TextBlock
        {
            FontSize = 11,
            Opacity = 0.7,
            HorizontalAlignment = HorizontalAlignment.Right,
            Margin = new Thickness(0, 2, 16, 0),
            Visibility = Visibility.Collapsed,
        };

        _composerInput = new TextBox
        {
            PlaceholderText = Strings.ConvMessageHint(),
            AcceptsReturn = true,
            TextWrapping = TextWrapping.Wrap,
            MinHeight = 36,
            MaxHeight = 126,
            MaxLength = EngineConstants.MaximumMessageCharacters,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            VerticalAlignment = VerticalAlignment.Center,
        };
        ScrollViewer.SetVerticalScrollBarVisibility(_composerInput, ScrollBarVisibility.Auto);
        _composerInput.PreviewKeyDown += OnComposerPreviewKeyDown;
        _composerInput.TextChanged += OnComposerTextChanged;

        _attachBtn = UiHelpers.MakeBorderlessIconButton("\uE710", Strings.ConvAttach(), 16);
        _attachBtn.VerticalAlignment = VerticalAlignment.Bottom;
        _attachBtn.Click += async (_, _) => await PickAttachmentsAsync();

        var inputRow = new Grid { Padding = new Thickness(12, 8, 12, 12), ColumnSpacing = 8 };
        inputRow.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        inputRow.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        Grid.SetColumn(_composerInput, 0);
        Grid.SetColumn(_attachBtn, 1);
        inputRow.Children.Add(_composerInput);
        inputRow.Children.Add(_attachBtn);

        _composerArea = new StackPanel
        {
            BorderBrush = (Brush)Application.Current.Resources["DividerStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(0, 1, 0, 0),
            Children = { _attachmentStrip, _charCountText, inputRow },
        };

        var bottomStack = new StackPanel();
        bottomStack.Children.Add(_typingLabel);
        bottomStack.Children.Add(_disabledBanner);
        bottomStack.Children.Add(_composerArea);

        Grid.SetRow(_headerGrid, 0);
        Grid.SetRow(timelineGrid, 1);
        Grid.SetRow(bottomStack, 2);
        Children.Add(_headerGrid);
        Children.Add(timelineGrid);
        Children.Add(bottomStack);

        _draftTimer = DispatcherQueue.CreateTimer();
        _draftTimer.Interval = TimeSpan.FromMilliseconds(400);
        _draftTimer.IsRepeating = false;
        _draftTimer.Tick += (_, _) => FlushDraft();

        _ctrl.Images.ImageReady += OnAssetReady;
        _videoThumbs.ThumbnailReady += OnAssetReady;
    }

    public void SetNarrowMode(bool narrow)
    {
        _narrowBackBtn.Visibility = narrow ? Visibility.Visible : Visibility.Collapsed;
    }

    public void FocusComposer()
    {
        if (_composerArea.Visibility == Visibility.Visible && _composerInput.IsEnabled)
        {
            _composerInput.Focus(FocusState.Programmatic);
        }
    }

    public void OpenThread(ThreadKey key)
    {
        bool switched = CurrentThread != key;
        if (switched)
        {
            FlushDraft();
            CurrentThread = key;
            _pendingAttachments.Clear();
            RebuildAttachmentStrip();
            _renderedRevision = -1;
            _lastAppliedDraftThread = string.Empty;
        }

        _pinnedToBottom = true;
        _pinLockUntilMs = Environment.TickCount64 + 1200;
        _lastObservedScrollableHeight = -1;
        UpdateItemsUpdatingScrollMode();

        _ctrl.SetActiveThread(key);
        _ctrl.SetScrolledDown(key, true);

        if (_lastAppliedDraftThread != key.Id)
        {
            _lastAppliedDraftThread = key.Id;
            _suppressDraft = true;
            _composerInput.Text = _ctrl.Store.Drafts.TryGetValue(key.Id, out string? d) ? d : string.Empty;
            _composerInput.SelectionStart = _composerInput.Text.Length;
            _suppressDraft = false;
            UpdateCharCounter();
        }

        if (_ctrl.Store.Timelines.TryGetValue(key, out var tl) && tl.HasMore && tl.Items.Count < 100)
        {
            _ctrl.RequestOlderHistoryIfNeeded(key);
        }

        RefreshHeaderAndComposerState();
        SyncTimeline(forceRebuild: switched);
        ScrollToBottom(force: true);
        MarkVisibleUnreadAsRead();
    }

    public void OnStoreUpdated(StoreChanges changes)
    {
        if (CurrentThread.IsEmpty) return;

        bool fileEvent = changes.CompletedFiles.Count > 0 || changes.ProgressFiles.Count > 0;
        bool threadDirty = changes.DirtyThreads.Contains(CurrentThread) || fileEvent;
        if (threadDirty || changes.ThreadListChanged)
        {
            RefreshHeaderAndComposerState();
        }
        if (threadDirty)
        {
            SyncTimeline(forceRebuild: false, dirtyFileIds: fileEvent ? UnionFiles(changes) : null);
            if (_pinnedToBottom) MarkVisibleUnreadAsRead();
        }
    }

    private static HashSet<string> UnionFiles(StoreChanges changes)
    {
        var set = new HashSet<string>(changes.CompletedFiles, StringComparer.OrdinalIgnoreCase);
        foreach (string id in changes.ProgressFiles) set.Add(id);
        return set;
    }

    private void OnAssetReady(string fileId)
    {
        if (CurrentThread.IsEmpty) return;
        RefreshHeaderAndComposerState();
        if (_assetRefreshers.TryGetValue(fileId, out var callbacks))
        {
            foreach (var cb in callbacks.ToList())
            {
                try { cb(); } catch { }
            }
        }
    }

    private void RegisterContainerAssetRefresher(Border container, string? fileId, Action cb)
    {
        if (string.IsNullOrEmpty(fileId)) return;
        if (!_assetRefreshers.TryGetValue(fileId, out var list))
        {
            list = [];
            _assetRefreshers[fileId] = list;
        }
        list.Add(cb);

        if (container.Tag is not List<(string FileId, Action Cb)> regs)
        {
            regs = [];
            container.Tag = regs;
        }
        regs.Add((fileId, cb));
    }

    private void UnregisterContainerRefreshers(Border container)
    {
        if (container.Tag is List<(string FileId, Action Cb)> regs)
        {
            foreach (var (fid, cb) in regs)
            {
                if (_assetRefreshers.TryGetValue(fid, out var list))
                {
                    list.Remove(cb);
                    if (list.Count == 0) _assetRefreshers.Remove(fid);
                }
            }
            regs.Clear();
        }
    }

    private bool IsNoteToSelf => CurrentThread.Kind == ThreadKind.DirectMessage && _ctrl.Store.IsSelf(CurrentThread.Id);

    private void RefreshHeaderAndComposerState()
    {
        if (CurrentThread.IsEmpty) return;

        if (CurrentThread.Kind == ThreadKind.DirectMessage)
        {
            _ctrl.Store.Users.TryGetValue(CurrentThread.Id, out var user);
            string title = user is not null ? _ctrl.Store.DisplayNameForUser(user) : Strings.ContactUnnamed();
            string imgId = user?.LatestImageId ?? string.Empty;
            bool online = !IsNoteToSelf && _ctrl.Store.OnlineUsers.TryGetValue(CurrentThread.Id, out bool on) && on;

            _headerAvatar.Update(CurrentThread.Id, title, imgId, _ctrl.Images, IsNoteToSelf, online);
            _headerTitle.Text = title;

            if (IsNoteToSelf) _headerSubtitle.Visibility = Visibility.Collapsed;
            else
            {
                _headerSubtitle.Visibility = Visibility.Visible;
                _headerSubtitle.Text = online ? Strings.ConvOnline() : Strings.ConvOffline();
            }

            bool blocked = !IsNoteToSelf && user?.Blocked == true;
            SetComposerDisabled(blocked ? Strings.ConvComposerBlocked() : null);
        }
        else
        {
            _ctrl.Store.Groups.TryGetValue(CurrentThread.Id, out var group);
            string title = group is not null && !string.IsNullOrWhiteSpace(group.Name) ? group.Name : Strings.ContactUnnamed();
            _headerAvatar.Update(CurrentThread.Id, title, group?.LatestImageId, _ctrl.Images);
            _headerTitle.Text = title;
            _headerSubtitle.Visibility = Visibility.Visible;
            _headerSubtitle.Text = Strings.ConvMemberCount(group?.Users?.Count ?? 0);

            if (group is null) SetComposerDisabled(Strings.ConvComposerRemoved());
            else if (group.IsPendingInvite) SetComposerDisabled(Strings.ConvComposerInvitePending());
            else if (!_ctrl.Store.CanPostInGroup(group)) SetComposerDisabled(Strings.ConvComposerRestricted());
            else SetComposerDisabled(null);
        }

        if (_ctrl.Store.TypingUsers.TryGetValue(CurrentThread.Id, out var typers) && typers.Count > 0)
        {
            var names = typers.Select(id => _ctrl.Store.ResolveUserName(id)).Where(n => !string.IsNullOrEmpty(n)).ToList();
            _typingLabel.Text = DateFormatting.FormatTypingLine(names);
            _typingLabel.Visibility = string.IsNullOrEmpty(_typingLabel.Text) ? Visibility.Collapsed : Visibility.Visible;
        }
        else
        {
            _typingLabel.Visibility = Visibility.Collapsed;
        }
    }

    private void SetComposerDisabled(string? reason)
    {
        if (string.IsNullOrEmpty(reason))
        {
            _disabledBanner.Visibility = Visibility.Collapsed;
            _composerArea.Visibility = Visibility.Visible;
        }
        else
        {
            _disabledBannerText.Text = reason;
            _disabledBanner.Visibility = Visibility.Visible;
            _composerArea.Visibility = Visibility.Collapsed;
        }
    }

    private void OnHeaderClicked()
    {
        if (CurrentThread.IsEmpty || IsNoteToSelf) return;
        if (CurrentThread.Kind == ThreadKind.DirectMessage)
            NavigateSubviewRequested?.Invoke(new SubviewDestination(SubviewKind.ContactProfile, CurrentThread.Id));
        else
            NavigateSubviewRequested?.Invoke(new SubviewDestination(SubviewKind.GroupInfo, CurrentThread.Id));
    }

    private void ShowHeaderMenu()
    {
        if (CurrentThread.IsEmpty) return;
        var menu = new MenuFlyout { Placement = FlyoutPlacementMode.BottomEdgeAlignedRight };

        if (IsNoteToSelf)
        {
            var retItem = new MenuFlyoutItem { Text = Strings.ConvDisappearingMessages() };
            retItem.Click += async (_, _) => await PickNoteToSelfRetentionAsync();
            menu.Items.Add(retItem);

            var clearItem = new MenuFlyoutItem { Text = Strings.ConvClearHistory() };
            clearItem.Click += async (_, _) => await ConfirmClearHistoryAsync();
            menu.Items.Add(clearItem);

            var hideItem = new MenuFlyoutItem { Text = Strings.ThreadActionHide() };
            hideItem.Click += async (_, _) =>
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmHideTitle(), Strings.ConfirmHideNoteToSelfBody(), Strings.ThreadActionHide());
                if (ok) NativeEngine.Command("SetOpenDM", new { UserID = CurrentThread.Id, Open = false, ActionID = string.Empty });
            };
            menu.Items.Add(hideItem);
        }
        else
        {
            var infoItem = new MenuFlyoutItem { Text = Strings.ConvViewInfo() };
            infoItem.Click += (_, _) => OnHeaderClicked();
            menu.Items.Add(infoItem);

            bool muted = IsCurrentThreadMuted();
            var muteItem = new MenuFlyoutItem { Text = muted ? Strings.ConvUnmute() : Strings.ConvMute() };
            muteItem.Click += async (_, _) => await ToggleMuteAsync(muted);
            menu.Items.Add(muteItem);

            var clearItem = new MenuFlyoutItem { Text = Strings.ConvClearHistory() };
            clearItem.Click += async (_, _) => await ConfirmClearHistoryAsync();
            menu.Items.Add(clearItem);
        }

        menu.ShowAt(_headerOverflowBtn);
    }

    private bool IsCurrentThreadMuted()
    {
        var now = DateTimeOffset.Now;
        if (CurrentThread.Kind == ThreadKind.DirectMessage && _ctrl.Store.Users.TryGetValue(CurrentThread.Id, out var u) && u.State is not null)
            return DateFormatting.IsMutedAt(u.State.MutedUntil, now);
        if (CurrentThread.Kind == ThreadKind.Group && _ctrl.Store.Groups.TryGetValue(CurrentThread.Id, out var g))
            return DateFormatting.IsMutedAt(g.MutedUntil, now);
        return false;
    }

    private async Task ToggleMuteAsync(bool currentlyMuted)
    {
        long mutedUntil = 0;
        if (!currentlyMuted)
        {
            var opts = DateFormatting.MuteOptions();
            int idx = await _overlays.ShowPickerAsync(Strings.MuteTitle(), opts.Select(o => o.Label).ToList());
            if (idx < 0) return;
            mutedUntil = opts[idx].ComputeUntil(DateTimeOffset.Now);
        }
        if (CurrentThread.Kind == ThreadKind.DirectMessage)
            NativeEngine.Command("SetDMMutedUntil", new { UserID = CurrentThread.Id, MutedUntil = mutedUntil, ActionID = string.Empty });
        else
            NativeEngine.Command("SetGroupMutedUntil", new { GroupID = CurrentThread.Id, MutedUntil = mutedUntil, ActionID = string.Empty });
    }

    private async Task PickNoteToSelfRetentionAsync()
    {
        var opts = DateFormatting.RetentionOptions();
        long cur = _ctrl.Store.Profile?.State?.Retention ?? 0;
        int curIdx = opts.ToList().FindIndex(o => o.Seconds == cur);
        int idx = await _overlays.ShowPickerAsync(Strings.ConvDisappearingMessages(), opts.Select(o => o.Label).ToList(), curIdx);
        if (idx >= 0)
            NativeEngine.Command("SetDMRetention", new { UserID = CurrentThread.Id, Retention = opts[idx].Seconds, ActionID = string.Empty });
    }

    private async Task ConfirmClearHistoryAsync()
    {
        var (ok, _) = await _overlays.ShowConfirmAsync(Strings.ConfirmClearHistoryTitle(), Strings.ConfirmClearHistoryBody(), Strings.ConvClear(), destructive: true);
        if (!ok) return;
        if (CurrentThread.Kind == ThreadKind.DirectMessage)
            NativeEngine.Command("ClearDMChatHistory", new { UserID = CurrentThread.Id, ActionID = string.Empty });
        else
            NativeEngine.Command("ClearGroupChatHistory", new { GroupID = CurrentThread.Id, ActionID = string.Empty });
    }

    // --- Virtualized data-only timeline sync ---

    private void SyncTimeline(bool forceRebuild, HashSet<string>? dirtyFileIds = null)
    {
        if (CurrentThread.IsEmpty) return;
        _ctrl.Store.Timelines.TryGetValue(CurrentThread, out var tl);
        if (tl is null || tl.Items.Count == 0)
        {
            _assetRefreshers.Clear();
            _rows.Clear();
            _emptyStatePanel.Visibility = Visibility.Visible;
            _renderedRevision = tl?.Revision ?? 0;
            UpdateJumpButton();
            return;
        }

        if (!forceRebuild && tl.Revision == _renderedRevision && dirtyFileIds is null) return;
        _emptyStatePanel.Visibility = Visibility.Collapsed;
        tl.LastPrependedCount = 0;

        // Build pure-data VM list (zero UIElement allocations!).
        var desired = new List<TimelineRowVm>(tl.Items.Count + 16);
        DateTimeOffset? prevDay = null;
        for (int i = 0; i < tl.Items.Count; i++)
        {
            var item = tl.Items[i];
            var day = DateFormatting.SafeUnixTime(item.Timestamp);
            if (prevDay is null || !DateFormatting.SameLocalDay(prevDay.Value, day))
            {
                desired.Add(new TimelineRowVm { IsDateSeparator = true, DateDay = day });
                prevDay = day;
            }
            bool firstInRun = i == 0 || !AppStore.CanMerge(tl.Items[i - 1], item);
            bool lastInRun = i + 1 >= tl.Items.Count || !AppStore.CanMerge(item, tl.Items[i + 1]);
            desired.Add(new TimelineRowVm
            {
                IsDateSeparator = false,
                DateDay = day,
                ItemId = item.Id,
                Item = item,
                Stamp = item.Stamp,
                FirstInRun = firstInRun,
                LastInRun = lastInRun,
            });
        }

        UpdateItemsUpdatingScrollMode();

        if (forceRebuild || _rows.Count == 0)
        {
            _suppressScrollTracking = true;
            _assetRefreshers.Clear();
            _rows.Clear();
            foreach (var vm in desired) _rows.Add(vm);
            _renderedRevision = tl.Revision;
            _suppressScrollTracking = false;
            if (_pinnedToBottom)
            {
                _pinLockUntilMs = Math.Max(_pinLockUntilMs, Environment.TickCount64 + 800);
                ScrollToBottom(force: false);
            }
            UpdateJumpButton();
            return;
        }

        if (TryApplyHeadPrepend(desired))
        {
            _renderedRevision = tl.Revision;
            if (_pinnedToBottom)
            {
                _pinLockUntilMs = Math.Max(_pinLockUntilMs, Environment.TickCount64 + 500);
                ScrollToBottom(force: false);
            }
            UpdateJumpButton();
            return;
        }

        if (TryApplyTailAndInPlaceUpdates(desired, dirtyFileIds))
        {
            _renderedRevision = tl.Revision;
            if (_pinnedToBottom)
            {
                _pinLockUntilMs = Math.Max(_pinLockUntilMs, Environment.TickCount64 + 400);
                ScrollToBottom(force: false);
            }
            UpdateJumpButton();
            return;
        }

        // Fallback (history cleared or mid-list item deleted).
        _suppressScrollTracking = true;
        _assetRefreshers.Clear();
        _rows.Clear();
        foreach (var vm in desired) _rows.Add(vm);
        _renderedRevision = tl.Revision;
        _suppressScrollTracking = false;
        if (_pinnedToBottom) ScrollToBottom(force: false);
        UpdateJumpButton();
    }

    private bool TryApplyHeadPrepend(List<TimelineRowVm> desired)
    {
        if (desired.Count <= _rows.Count || _rows.Count == 0) return false;

        int oldFirstMsgIdx = -1;
        for (int i = 0; i < _rows.Count; i++)
        {
            if (!_rows[i].IsDateSeparator) { oldFirstMsgIdx = i; break; }
        }
        if (oldFirstMsgIdx < 0) return false;

        string anchorId = _rows[oldFirstMsgIdx].ItemId;
        int newAnchorIdx = desired.FindIndex(d => !d.IsDateSeparator && string.Equals(d.ItemId, anchorId, StringComparison.OrdinalIgnoreCase));
        if (newAnchorIdx <= oldFirstMsgIdx) return false;

        int remainingOld = _rows.Count - oldFirstMsgIdx;
        if (desired.Count - newAnchorIdx != remainingOld) return false;
        for (int k = 0; k < remainingOld; k++)
        {
            var oldE = _rows[oldFirstMsgIdx + k];
            var newE = desired[newAnchorIdx + k];
            if (oldE.IsDateSeparator != newE.IsDateSeparator) return false;
            if (!oldE.IsDateSeparator && !string.Equals(oldE.ItemId, newE.ItemId, StringComparison.OrdinalIgnoreCase)) return false;
        }

        _suppressScrollTracking = true;
        bool oldHadLeadingSep = oldFirstMsgIdx == 1 && _rows[0].IsDateSeparator;
        bool newHasSepBeforeAnchor = newAnchorIdx > 0 && desired[newAnchorIdx - 1].IsDateSeparator;
        int insertUpTo = newAnchorIdx;
        if (oldHadLeadingSep && !newHasSepBeforeAnchor)
        {
            _rows.RemoveAt(0);
        }
        else if (oldHadLeadingSep && newHasSepBeforeAnchor)
        {
            insertUpTo = newAnchorIdx - 1;
        }

        for (int i = insertUpTo - 1; i >= 0; i--)
        {
            _rows.Insert(0, desired[i]);
        }

        if (newAnchorIdx < _rows.Count)
        {
            var cur = _rows[newAnchorIdx];
            var nxt = desired[newAnchorIdx];
            if (cur.FirstInRun != nxt.FirstInRun || cur.Stamp != nxt.Stamp)
            {
                _rows[newAnchorIdx] = nxt;
                RebindRealizedContainer(newAnchorIdx, nxt);
            }
        }
        _suppressScrollTracking = false;
        return true;
    }

    private bool TryApplyTailAndInPlaceUpdates(List<TimelineRowVm> desired, HashSet<string>? dirtyFileIds)
    {
        if (desired.Count < _rows.Count) return false;

        for (int i = 0; i < _rows.Count; i++)
        {
            var oldE = _rows[i];
            var newE = desired[i];
            if (oldE.IsDateSeparator != newE.IsDateSeparator) return false;
            if (!oldE.IsDateSeparator && !string.Equals(oldE.ItemId, newE.ItemId, StringComparison.OrdinalIgnoreCase)) return false;
        }

        for (int i = 0; i < _rows.Count; i++)
        {
            var oldE = _rows[i];
            var newE = desired[i];
            if (oldE.IsDateSeparator) continue;

            bool fileMatch = dirtyFileIds is not null && newE.Item is not null &&
                (newE.Item.Files.Any(f => dirtyFileIds.Contains(f.ID)) || newE.Item.Images.Any(im => dirtyFileIds.Contains(im.ID)));

            if (oldE.Stamp != newE.Stamp || oldE.FirstInRun != newE.FirstInRun || oldE.LastInRun != newE.LastInRun || fileMatch)
            {
                oldE.Item = newE.Item;
                oldE.Stamp = newE.Stamp;
                oldE.FirstInRun = newE.FirstInRun;
                oldE.LastInRun = newE.LastInRun;
                // Only rebind if this row is currently realized near the viewport (O(1), zero work for off-screen rows!).
                RebindRealizedContainer(i, oldE);
            }
        }

        for (int i = _rows.Count; i < desired.Count; i++)
        {
            _rows.Add(desired[i]);
        }
        return true;
    }

    private void RebindRealizedContainer(int index, TimelineRowVm vm)
    {
        if (_listView.ContainerFromIndex(index) is ListViewItem lvi && lvi.ContentTemplateRoot is Border root)
        {
            BindTimelineContainer(root, vm);
        }
    }

    public void RefreshVisibleTimestamps()
    {
        if (_rows.Count == 0) return;
        var now = DateTimeOffset.Now;
        int first = _itemsPanel is not null && _itemsPanel.FirstCacheIndex >= 0 ? _itemsPanel.FirstCacheIndex : 0;
        int last = _itemsPanel is not null && _itemsPanel.LastCacheIndex >= 0 ? Math.Min(_itemsPanel.LastCacheIndex, _rows.Count - 1) : _rows.Count - 1;
        for (int i = first; i <= last; i++)
        {
            var vm = _rows[i];
            if (_listView.ContainerFromIndex(i) is not ListViewItem lvi || lvi.ContentTemplateRoot is not Border root)
            {
                continue;
            }
            if (vm.IsDateSeparator)
            {
                string nextSep = DateFormatting.FormatDateSeparator(vm.DateDay.ToUnixTimeSeconds(), now);
                if (!string.Equals(vm.RenderedTimeLabel, nextSep, StringComparison.Ordinal))
                {
                    BindTimelineContainer(root, vm);
                }
            }
            else if (vm.Item is not null && vm.Item.Kind == TimelineKind.Message && vm.LastInRun)
            {
                string nextTime = DateFormatting.FormatMessageTime(vm.Item.Timestamp, now);
                if (!string.Equals(vm.RenderedTimeLabel, nextTime, StringComparison.Ordinal))
                {
                    BindTimelineContainer(root, vm);
                }
            }
        }
    }

    private void OnContainerContentChanging(ListViewBase sender, ContainerContentChangingEventArgs args)
    {
        args.Handled = true;
        if (args.ItemContainer?.ContentTemplateRoot is not Border root) return;

        UnregisterContainerRefreshers(root);
        if (args.InRecycleQueue)
        {
            // Release off-screen visual tree & image references immediately on recycle.
            root.Child = null;
            return;
        }

        if (args.Item is TimelineRowVm vm)
        {
            BindTimelineContainer(root, vm);
        }
    }

    private void BindTimelineContainer(Border root, TimelineRowVm vm)
    {
        UnregisterContainerRefreshers(root);
        var now = DateTimeOffset.Now;
        bool isDark = UiHelpers.IsDarkTheme(this);
        bool isGroup = CurrentThread.Kind == ThreadKind.Group;

        if (vm.IsDateSeparator || vm.Item is null)
        {
            string sep = DateFormatting.FormatDateSeparator(vm.DateDay.ToUnixTimeSeconds(), now);
            vm.RenderedTimeLabel = sep;
            root.Child = BuildDateSeparator(sep);
        }
        else if (vm.Item.Kind == TimelineKind.System)
        {
            vm.RenderedTimeLabel = string.Empty;
            root.Child = BuildSystemRow(vm.Item);
        }
        else
        {
            vm.RenderedTimeLabel = vm.LastInRun ? DateFormatting.FormatMessageTime(vm.Item.Timestamp, now) : string.Empty;
            root.Child = BuildMessageRow(root, vm.Item, vm.FirstInRun, vm.LastInRun, isGroup, isDark, vm.RenderedTimeLabel);
        }
    }

    private UIElement BuildDateSeparator(string label)
    {
        return new Border
        {
            CornerRadius = new CornerRadius(12),
            Padding = new Thickness(12, 4, 12, 4),
            Margin = new Thickness(0, 10, 0, 8),
            HorizontalAlignment = HorizontalAlignment.Center,
            Background = (Brush)Application.Current.Resources["LayerFillColorDefaultBrush"],
            Child = new TextBlock
            {
                Text = label,
                FontSize = 12,
                Opacity = 0.75,
            },
        };
    }

    private UIElement BuildSystemRow(TimelineItem item)
    {
        string text = item.SystemEvent is not null
            ? DateFormatting.FormatSystemUpdate(item.SystemEvent, _ctrl.Store.SelfId, _ctrl.Store.ResolveUserName)
            : Strings.ConvSysUnknown();
        return new TextBlock
        {
            Text = text,
            FontSize = 12,
            Opacity = 0.7,
            TextWrapping = TextWrapping.Wrap,
            TextAlignment = TextAlignment.Center,
            HorizontalAlignment = HorizontalAlignment.Center,
            MaxWidth = 520,
            Margin = new Thickness(16, 6, 16, 6),
        };
    }

    private UIElement BuildMessageRow(Border container, TimelineItem item, bool firstInRun, bool lastInRun, bool isGroup, bool isDark, string timeLabel)
    {
        bool outgoing = _ctrl.Store.IsSelf(item.Author);
        bool hasImages = item.Images.Count > 0;
        double topMargin = firstInRun ? 8 : 1;
        double bottomMargin = lastInRun ? 4 : 1;

        CornerRadius radius = outgoing
            ? new CornerRadius(16, firstInRun ? 16 : 4, lastInRun ? 16 : 4, 16)
            : new CornerRadius(firstInRun ? 16 : 4, 16, 16, lastInRun ? 16 : 4);

        Brush bubbleBg = outgoing
            ? (Brush)Application.Current.Resources["AccentFillColorDefaultBrush"]
            : (Brush)Application.Current.Resources["CardBackgroundFillColorDefaultBrush"];
        Brush fgBrush = outgoing
            ? new SolidColorBrush(Colors.White)
            : (Brush)Application.Current.Resources["TextFillColorPrimaryBrush"];

        var bubbleContent = new StackPanel { Spacing = 6 };

        if (isGroup && !outgoing && firstInRun)
        {
            var (r, g, b) = AvatarColor.FromId(item.Author);
            bubbleContent.Children.Add(UiHelpers.EllipsizedText(
                _ctrl.Store.ResolveUserName(item.Author), fontSize: 12, bold: true, foreground: UiHelpers.BrushFromRgb(r, g, b)));
        }

        if (hasImages)
        {
            bubbleContent.Children.Add(BuildImagesGrid(container, item.Images));
        }

        if (item.Files.Count > 0)
        {
            foreach (var f in item.Files)
            {
                bubbleContent.Children.Add(BuildFileOrVideoElement(container, f, outgoing));
            }
        }

        if (!string.IsNullOrWhiteSpace(item.Text))
        {
            var (preview, truncated) = DateFormatting.TruncateMessageText(item.Text);
            var rtb = UiHelpers.BuildLinkifiedTextBlock(preview, fontSize: 14, foreground: fgBrush);
            bubbleContent.Children.Add(rtb);

            if (truncated)
            {
                var readMore = new HyperlinkButton
                {
                    Content = Strings.ReadmoreReadMore(),
                    Padding = new Thickness(0),
                    Foreground = outgoing ? new SolidColorBrush(Colors.White) : null,
                };
                readMore.Click += (_, _) => _overlays.ShowExpandedMessage(
                    _ctrl.Store.ResolveUserName(item.Author),
                    item.Timestamp,
                    item.Text);
                bubbleContent.Children.Add(readMore);
            }
        }

        if (lastInRun)
        {
            var metaRow = new StackPanel
            {
                Orientation = Orientation.Horizontal,
                Spacing = 5,
                HorizontalAlignment = HorizontalAlignment.Right,
            };
            string iconFolder = (outgoing || isDark) ? "white" : "black";

            if (item.ExpiresAt != 0)
            {
                var dispImg = new Image
                {
                    Source = UiHelpers.LoadBundledIcon($"chat_bubble/{iconFolder}/disappears.png"),
                    Width = 12,
                    Height = 12,
                    Opacity = 0.8,
                };
                ToolTipService.SetToolTip(dispImg, Strings.ConvDisappearing());
                metaRow.Children.Add(dispImg);
            }

            var timeBlock = new TextBlock
            {
                Text = timeLabel,
                FontSize = 11,
                Opacity = 0.78,
                Foreground = fgBrush,
            };
            string fullTs = DateFormatting.FormatFullTimestamp(item.Timestamp);
            if (!string.IsNullOrEmpty(fullTs))
            {
                ToolTipService.SetToolTip(timeBlock, fullTs);
            }
            metaRow.Children.Add(timeBlock);

            if (outgoing)
            {
                var state = _ctrl.Store.ComputeDeliveryState(item, IsNoteToSelf);
                string iconFile = state switch
                {
                    DeliveryState.OnDevice => "pending.png",
                    DeliveryState.Synced => "synced.png",
                    DeliveryState.Delivered => "delivered.png",
                    DeliveryState.Read => "read.png",
                    DeliveryState.Undeliverable => "error.png",
                    _ => string.Empty,
                };
                if (!string.IsNullOrEmpty(iconFile))
                {
                    var stImg = new Image
                    {
                        Source = UiHelpers.LoadBundledIcon($"chat_bubble/{iconFolder}/{iconFile}"),
                        Width = 14,
                        Height = 14,
                        Opacity = 0.9,
                    };
                    ToolTipService.SetToolTip(stImg, DateFormatting.DeliveryStatusLabel(state));
                    metaRow.Children.Add(stImg);
                }
            }
            bubbleContent.Children.Add(metaRow);
        }

        var bubble = new Border
        {
            CornerRadius = radius,
            Padding = new Thickness(12, 8, 12, 8),
            Background = bubbleBg,
            MaxWidth = hasImages ? 280 : 540,
            Child = bubbleContent,
            ContextFlyout = BuildBubbleContextMenu(item),
        };

        var rowGrid = new Grid
        {
            Margin = outgoing
                ? new Thickness(72, topMargin, 8, bottomMargin)
                : new Thickness(6, topMargin, 72, bottomMargin),
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };

        if (outgoing)
        {
            bubble.HorizontalAlignment = HorizontalAlignment.Right;
            rowGrid.Children.Add(bubble);
        }
        else if (isGroup)
        {
            rowGrid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(36) });
            rowGrid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            rowGrid.ColumnSpacing = 6;

            if (lastInRun)
            {
                var senderAvatar = new AvatarControl(30) { VerticalAlignment = VerticalAlignment.Bottom };
                string senderId = item.Author;
                string senderName = _ctrl.Store.ResolveUserName(senderId);
                string senderImg = _ctrl.Store.ResolveUserAvatarId(senderId);
                senderAvatar.Update(senderId, senderName, senderImg, _ctrl.Images);
                RegisterContainerAssetRefresher(container, senderImg, () => senderAvatar.Update(senderId, senderName, senderImg, _ctrl.Images));
                senderAvatar.Tapped += (_, _) =>
                {
                    _overlays.ShowGroupMemberCard(
                        senderId,
                        senderName,
                        senderImg,
                        _ctrl.Images,
                        onMessage: () =>
                        {
                            NativeEngine.Command("SetOpenDM", new { UserID = senderId, Open = true, ActionID = string.Empty });
                            OpenThreadRequested?.Invoke(new ThreadKey(ThreadKind.DirectMessage, senderId));
                        },
                        onViewDetails: () => NavigateSubviewRequested?.Invoke(new SubviewDestination(SubviewKind.ContactProfile, senderId)),
                        onViewPhoto: string.IsNullOrEmpty(senderImg) ? null : () =>
                            _overlays.ShowImageViewer([new ImageViewerItem(senderImg, senderName, null, 0, 0)], 0, _ctrl.Images, _hwnd));
                };
                Grid.SetColumn(senderAvatar, 0);
                rowGrid.Children.Add(senderAvatar);
            }
            bubble.HorizontalAlignment = HorizontalAlignment.Left;
            Grid.SetColumn(bubble, 1);
            rowGrid.Children.Add(bubble);
        }
        else
        {
            bubble.HorizontalAlignment = HorizontalAlignment.Left;
            rowGrid.Children.Add(bubble);
        }

        return rowGrid;
    }

    private UIElement BuildImagesGrid(Border container, List<ImageAttachmentDto> images)
    {
        var viewerItems = images.Select(im => new ImageViewerItem(im.ID, im.Name, im.BlurHash, im.Width, im.Height)).ToList();

        if (images.Count == 1)
        {
            var im = images[0];
            var (w, h, cropSquare) = ComputeMediaBoxSize(im.Width, im.Height, 250);
            return BuildSingleImageTile(container, im, w, h, cropSquare, () => _overlays.ShowImageViewer(viewerItems, 0, _ctrl.Images, _hwnd));
        }

        var grid = new Grid { ColumnSpacing = 4, RowSpacing = 4 };
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(122) });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(122) });
        int rows = (images.Count + 1) / 2;
        for (int r = 0; r < rows; r++) grid.RowDefinitions.Add(new RowDefinition { Height = new GridLength(122) });

        for (int i = 0; i < images.Count; i++)
        {
            int idx = i;
            var tile = BuildSingleImageTile(container, images[i], 122, 122, true, () => _overlays.ShowImageViewer(viewerItems, idx, _ctrl.Images, _hwnd));
            Grid.SetRow(tile, i / 2);
            Grid.SetColumn(tile, i % 2);
            grid.Children.Add(tile);
        }
        return grid;
    }

    private Border BuildSingleImageTile(Border container, ImageAttachmentDto im, double w, double h, bool crop, Action onClick)
    {
        var img = new Image
        {
            Source = _ctrl.Images.GetOrRequestFileImage(im.ID, 640) ?? _ctrl.Images.GetOrCreateBlurHash(im.BlurHash, 32, 32),
            Stretch = crop ? Stretch.UniformToFill : Stretch.Uniform,
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
        };
        RegisterContainerAssetRefresher(container, im.ID, () =>
        {
            var loaded = _ctrl.Images.GetOrRequestFileImage(im.ID, 640);
            if (loaded is not null) img.Source = loaded;
        });

        var border = new Border
        {
            Width = w,
            Height = h,
            CornerRadius = new CornerRadius(10),
            Background = new SolidColorBrush(Color.FromArgb(40, 128, 128, 128)),
            Child = img,
        };
        border.Tapped += (_, _) => onClick();
        return border;
    }

    private UIElement BuildFileOrVideoElement(Border container, FileAttachmentDto f, bool outgoing)
    {
        bool downloaded = NativeEngine.FileDownloaded(f.ID);
        bool embedded = NativeEngine.FileEmbedded(f.ID);
        bool wanted = NativeEngine.FileWanted(f.ID);
        bool isVideo = DateFormatting.IsVideoFilename(f.Name);
        double progress = _ctrl.Store.FileProgress.TryGetValue(f.ID, out double p) ? p : f.Progress;

        if (isVideo && downloaded)
        {
            _videoThumbs.Request(f.ID, f.Name);
            bool hasThumb = _videoThumbs.TryGet(f.ID, out var thumbBmp, out int tw, out int th);
            var (boxW, boxH, crop) = hasThumb ? ComputeMediaBoxSize(tw, th, 250) : (250.0, 150.0, false);

            var thumbImg = new Image
            {
                Source = thumbBmp,
                Stretch = crop ? Stretch.UniformToFill : Stretch.Uniform,
            };
            var playBadge = new Border
            {
                Width = 48,
                Height = 48,
                CornerRadius = new CornerRadius(24),
                Background = new SolidColorBrush(Color.FromArgb(180, 0, 0, 0)),
                HorizontalAlignment = HorizontalAlignment.Center,
                VerticalAlignment = VerticalAlignment.Center,
                Child = new FontIcon { Glyph = "\uE768", FontSize = 20, Foreground = new SolidColorBrush(Colors.White) },
            };
            var thumbGrid = new Grid();
            thumbGrid.Children.Add(thumbImg);
            thumbGrid.Children.Add(playBadge);

            var card = new Border
            {
                Width = boxW,
                Height = boxH,
                CornerRadius = new CornerRadius(10),
                Background = new SolidColorBrush(Color.FromArgb(255, 24, 24, 24)),
                Child = thumbGrid,
            };
            RegisterContainerAssetRefresher(container, f.ID, () =>
            {
                if (_videoThumbs.TryGet(f.ID, out var readyBmp, out int rw, out int rh) && readyBmp is not null)
                {
                    var (nw, nh, ncrop) = ComputeMediaBoxSize(rw, rh, 250);
                    card.Width = nw;
                    card.Height = nh;
                    thumbImg.Stretch = ncrop ? Stretch.UniformToFill : Stretch.Uniform;
                    thumbImg.Source = readyBmp;
                }
            });

            ToolTipService.SetToolTip(card, Strings.ConvPlayVideo());
            card.Tapped += (_, _) => _overlays.ShowVideoPlayer(f.ID, f.Name, _hwnd, _onToggleWindowFullscreen);
            return card;
        }

        var fg = outgoing ? new SolidColorBrush(Colors.White) : (Brush)Application.Current.Resources["TextFillColorPrimaryBrush"];
        var cardStack = new StackPanel { Spacing = 6, MinWidth = 220 };
        var topRow = new Grid { ColumnSpacing = 8 };
        topRow.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        topRow.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });

        var fileIcon = new FontIcon { Glyph = "\uE8A5", FontSize = 20, Foreground = fg, VerticalAlignment = VerticalAlignment.Center };
        var infoStack = new StackPanel { Spacing = 1 };
        infoStack.Children.Add(UiHelpers.EllipsizedText(f.Name, fontSize: 13, bold: true, foreground: fg));
        infoStack.Children.Add(new TextBlock { Text = DateFormatting.FormatFileSize(f.Size), FontSize = 11, Opacity = 0.75, Foreground = fg });
        Grid.SetColumn(fileIcon, 0);
        Grid.SetColumn(infoStack, 1);
        topRow.Children.Add(fileIcon);
        topRow.Children.Add(infoStack);
        cardStack.Children.Add(topRow);

        if (downloaded)
        {
            var saveBtn = new Button { Content = Strings.ActionSave(), Padding = new Thickness(10, 4, 10, 4) };
            saveBtn.Click += async (_, _) => await SaveAttachmentAsync(f.ID, f.Name, isImage: false);
            cardStack.Children.Add(saveBtn);
        }
        else if (embedded || wanted)
        {
            cardStack.Children.Add(new TextBlock { Text = Strings.ConvReceiving(), FontSize = 11, Opacity = 0.8, Foreground = fg });
            cardStack.Children.Add(new ProgressBar { Minimum = 0, Maximum = 1, Value = Math.Clamp(progress, 0, 1), IsIndeterminate = progress <= 0 });
            if (!embedded)
            {
                var cancelBtn = new Button { Content = Strings.ConvCancelDownload(), Padding = new Thickness(10, 4, 10, 4) };
                cancelBtn.Click += (_, _) => NativeEngine.Command("CancelDownload", new { FileID = f.ID });
                cardStack.Children.Add(cancelBtn);
            }
        }
        else
        {
            var dlBtn = new Button { Content = Strings.ConvDownload(), Padding = new Thickness(10, 4, 10, 4) };
            dlBtn.Click += async (_, _) =>
            {
                string? dest = await UiHelpers.PickSaveFileAsync(_hwnd, f.Name);
                if (string.IsNullOrEmpty(dest)) return;
                NativeEngine.Command("DownloadFileToDisk", new { FileID = f.ID, Destination = dest });
            };
            cardStack.Children.Add(dlBtn);
        }

        return new Border
        {
            Padding = new Thickness(10, 8, 10, 8),
            CornerRadius = new CornerRadius(8),
            Background = new SolidColorBrush(outgoing ? Color.FromArgb(40, 255, 255, 255) : Color.FromArgb(20, 128, 128, 128)),
            Child = cardStack,
        };
    }

    private MenuFlyout BuildBubbleContextMenu(TimelineItem item)
    {
        var menu = new MenuFlyout();
        if (!string.IsNullOrWhiteSpace(item.Text))
        {
            var copy = new MenuFlyoutItem { Text = Strings.ConvCopyText() };
            copy.Click += (_, _) => UiHelpers.CopyToClipboard(item.Text);
            menu.Items.Add(copy);
        }

        int totalAttachments = item.Images.Count + item.Files.Count(f => NativeEngine.FileDownloaded(f.ID));
        if (totalAttachments > 0)
        {
            var save = new MenuFlyoutItem
            {
                Text = totalAttachments == 1 ? Strings.ConvSaveAttachment() : Strings.ConvSaveAttachments(),
            };
            save.Click += async (_, _) =>
            {
                foreach (var im in item.Images) await SaveAttachmentAsync(im.ID, im.Name, isImage: true);
                foreach (var f in item.Files.Where(x => NativeEngine.FileDownloaded(x.ID))) await SaveAttachmentAsync(f.ID, f.Name, isImage: false);
            };
            menu.Items.Add(save);
        }
        return menu;
    }

    private async Task SaveAttachmentAsync(string fileId, string? fileName, bool isImage)
    {
        if (isImage)
        {
            var (data, err) = await Task.Run(() => NativeEngine.GetFileData(fileId));
            if (!string.IsNullOrEmpty(err) || data is null || data.Length == 0)
            {
                await _overlays.ShowAlertAsync(Strings.ConvSaveFailed(), err);
                return;
            }
            string suggested = !string.IsNullOrWhiteSpace(fileName) ? fileName : "photo" + NativeEngine.DetectImageExt(data);
            if (string.IsNullOrEmpty(Path.GetExtension(suggested))) suggested += NativeEngine.DetectImageExt(data);
            string? dest = await UiHelpers.PickSaveFileAsync(_hwnd, suggested);
            if (string.IsNullOrEmpty(dest)) return;
            try { await File.WriteAllBytesAsync(dest, data); }
            catch (Exception ex) { await _overlays.ShowAlertAsync(Strings.ConvSaveFailed(), ex.Message); }
        }
        else
        {
            string? dest = await UiHelpers.PickSaveFileAsync(_hwnd, string.IsNullOrWhiteSpace(fileName) ? "attachment" : fileName);
            if (string.IsNullOrEmpty(dest)) return;
            string err = await BounceBlobStream.CopyBlobToDestinationAsync(fileId, dest);
            if (!string.IsNullOrEmpty(err)) await _overlays.ShowAlertAsync(Strings.ConvSaveFailed(), err);
        }
    }

    private static (double W, double H, bool CropSquare) ComputeMediaBoxSize(int origW, int origH, double maxDim)
    {
        if (origW <= 0 || origH <= 0) return (maxDim, maxDim * 0.75, false);
        double ratio = (double)origW / origH;
        if (ratio > 3.0 || ratio < 1.0 / 3.0) return (maxDim, maxDim, true);
        if (ratio >= 1.0) return (maxDim, Math.Max(80, maxDim / ratio), false);
        return (Math.Max(80, maxDim * ratio), maxDim, false);
    }

    // --- Scroll handling, bottom-pinning across layout settling, & scroll-ahead prefetch ---

    private void HookTimelineScrollControls()
    {
        if (_scrollViewer is null)
        {
            _scrollViewer = FindDescendant<ScrollViewer>(_listView);
            if (_scrollViewer is not null)
            {
                _scrollViewer.ViewChanged += OnScrollViewChanged;
            }
        }
        if (_itemsPanel is null)
        {
            _itemsPanel = FindDescendant<ItemsStackPanel>(_listView);
            UpdateItemsUpdatingScrollMode();
        }
        if (_pinnedToBottom)
        {
            ScrollToBottom(force: false);
        }
    }

    private void UpdateItemsUpdatingScrollMode()
    {
        if (_itemsPanel is null) return;
        _itemsPanel.ItemsUpdatingScrollMode = _pinnedToBottom
            ? ItemsUpdatingScrollMode.KeepLastItemInView
            : ItemsUpdatingScrollMode.KeepItemsInView;
    }

    private void OnListViewLayoutUpdated(object? sender, object e)
    {
        if (!_pinnedToBottom || _scrollViewer is null || _rows.Count == 0) return;

        double scrollable = _scrollViewer.ScrollableHeight;
        bool inPinWindow = Environment.TickCount64 <= _pinLockUntilMs;
        if ((inPinWindow || scrollable != _lastObservedScrollableHeight) && scrollable > 0)
        {
            _lastObservedScrollableHeight = scrollable;
            if (scrollable - _scrollViewer.VerticalOffset > 2)
            {
                _suppressScrollTracking = true;
                _scrollViewer.ChangeView(null, scrollable, null, disableAnimation: true);
                _suppressScrollTracking = false;
            }
        }
    }

    private void OnScrollViewChanged(object? sender, ScrollViewerViewChangedEventArgs e)
    {
        if (_scrollViewer is null || CurrentThread.IsEmpty || _suppressScrollTracking) return;

        double distFromBottom = _scrollViewer.ScrollableHeight - _scrollViewer.VerticalOffset;
        bool atBottom = distFromBottom <= 28;

        if (Environment.TickCount64 <= _pinLockUntilMs && _pinnedToBottom && !e.IsIntermediate && !atBottom)
        {
            _suppressScrollTracking = true;
            _scrollViewer.ChangeView(null, _scrollViewer.ScrollableHeight, null, disableAnimation: true);
            _suppressScrollTracking = false;
            UpdateJumpButton();
            return;
        }

        if (atBottom != _pinnedToBottom)
        {
            _pinnedToBottom = atBottom;
            UpdateItemsUpdatingScrollMode();
            _ctrl.SetScrolledDown(CurrentThread, atBottom);
            if (atBottom) MarkVisibleUnreadAsRead();
        }

        if (!_pinnedToBottom && _scrollViewer.VerticalOffset < Math.Max(400, _scrollViewer.ViewportHeight * 2))
        {
            _ctrl.RequestOlderHistoryIfNeeded(CurrentThread);
        }
        UpdateJumpButton();
    }

    private void UpdateJumpButton()
    {
        if (_scrollViewer is null || CurrentThread.IsEmpty || _pinnedToBottom)
        {
            _jumpToBottomBtn.Visibility = Visibility.Collapsed;
            return;
        }
        double distFromBottom = _scrollViewer.ScrollableHeight - _scrollViewer.VerticalOffset;
        bool show = _scrollViewer.ViewportHeight > 0 && distFromBottom > _scrollViewer.ViewportHeight;
        _jumpToBottomBtn.Visibility = show ? Visibility.Visible : Visibility.Collapsed;

        if (show && _ctrl.Store.Timelines.TryGetValue(CurrentThread, out var tl))
        {
            int unread = tl.Items.Count(x => x.Kind == TimelineKind.Message && !_ctrl.Store.IsSelf(x.Author) && !x.Seen) + tl.UnloadedUnread;
            if (unread > 0)
            {
                _jumpUnreadText.Text = DateFormatting.FormatUnreadBadge(unread);
                _jumpUnreadBadge.Visibility = Visibility.Visible;
            }
            else
            {
                _jumpUnreadBadge.Visibility = Visibility.Collapsed;
            }
        }
    }

    private void ScrollToBottom(bool force)
    {
        if (force)
        {
            _pinnedToBottom = true;
            _pinLockUntilMs = Environment.TickCount64 + 800;
            UpdateItemsUpdatingScrollMode();
        }
        DispatcherQueue.TryEnqueue(Microsoft.UI.Dispatching.DispatcherQueuePriority.Low, () =>
        {
            HookTimelineScrollControls();
            if (_rows.Count == 0) return;
            _suppressScrollTracking = true;
            _listView.ScrollIntoView(_rows[^1], ScrollIntoViewAlignment.Leading);
            if (_scrollViewer is not null)
            {
                _scrollViewer.UpdateLayout();
                _scrollViewer.ChangeView(null, _scrollViewer.ScrollableHeight, null, disableAnimation: true);
                _lastObservedScrollableHeight = _scrollViewer.ScrollableHeight;
            }
            _suppressScrollTracking = false;
            UpdateJumpButton();
        });
    }

    private void MarkVisibleUnreadAsRead()
    {
        if (CurrentThread.IsEmpty) return;
        if (!_ctrl.Store.Timelines.TryGetValue(CurrentThread, out var tl)) return;

        bool markedAny = false;
        foreach (var item in tl.Items)
        {
            if (item.Kind == TimelineKind.Message && !_ctrl.Store.IsSelf(item.Author) && !item.Seen && !string.IsNullOrEmpty(item.FrameType))
            {
                item.Seen = true;
                item.Stamp++;
                NativeEngine.Command("MarkAsRead", new { ID = item.Id, FrameType = item.FrameType });
                markedAny = true;
            }
        }
        if (markedAny) tl.Revision++;
    }

    // --- Composer input & sending ---

    private void OnComposerPreviewKeyDown(object sender, KeyRoutedEventArgs e)
    {
        if (e.Key == VirtualKey.Enter)
        {
            var shift = InputKeyboardSource.GetKeyStateForCurrentThread(VirtualKey.Shift);
            bool shiftDown = (shift & CoreVirtualKeyStates.Down) == CoreVirtualKeyStates.Down;
            if (!shiftDown)
            {
                e.Handled = true;
                SendMessage();
            }
        }
    }

    private void OnComposerTextChanged(object sender, TextChangedEventArgs e)
    {
        if (_suppressDraft || CurrentThread.IsEmpty) return;
        UpdateCharCounter();
        _draftTimer.Stop();
        _draftTimer.Start();

        long nowMs = Environment.TickCount64;
        if (!string.IsNullOrWhiteSpace(_composerInput.Text) && nowMs - _lastTypingSentMs >= 3000)
        {
            _lastTypingSentMs = nowMs;
            if (CurrentThread.Kind == ThreadKind.DirectMessage && !IsNoteToSelf)
                NativeEngine.Command("TypingInDirectMessage", new { UserID = CurrentThread.Id });
            else if (CurrentThread.Kind == ThreadKind.Group)
                NativeEngine.Command("TypingInGroup", new { GroupID = CurrentThread.Id });
        }
    }

    private void UpdateCharCounter()
    {
        int len = _composerInput.Text?.Length ?? 0;
        if (len >= EngineConstants.MaximumMessageCharacters - 3000)
        {
            _charCountText.Text = Strings.ConvCharacterCount(len, EngineConstants.MaximumMessageCharacters);
            _charCountText.Visibility = Visibility.Visible;
        }
        else
        {
            _charCountText.Visibility = Visibility.Collapsed;
        }
    }

    private void FlushDraft()
    {
        _draftTimer.Stop();
        if (CurrentThread.IsEmpty) return;
        string text = _composerInput.Text ?? string.Empty;
        if (string.IsNullOrEmpty(text)) _ctrl.Store.Drafts.Remove(CurrentThread.Id);
        else _ctrl.Store.Drafts[CurrentThread.Id] = text;
        NativeEngine.Command("UpdateDraft", new { ThreadID = CurrentThread.Id, Text = text });
    }

    private async Task PickAttachmentsAsync()
    {
        var paths = await UiHelpers.PickMultipleFilesAsync(_hwnd);
        if (paths.Count == 0) return;
        foreach (string p in paths) _pendingAttachments.Add(new AttachmentSendInput(p, Path.GetFileName(p)));
        RebuildAttachmentStrip();
        _composerInput.Focus(FocusState.Programmatic);
    }

    private void RebuildAttachmentStrip()
    {
        _attachmentStrip.Children.Clear();
        if (_pendingAttachments.Count == 0)
        {
            _attachmentStrip.Visibility = Visibility.Collapsed;
            return;
        }
        _attachmentStrip.Visibility = Visibility.Visible;
        for (int i = 0; i < _pendingAttachments.Count; i++)
        {
            int idx = i;
            var att = _pendingAttachments[i];
            var removeBtn = UiHelpers.MakeBorderlessIconButton("\uE711", Strings.ConvRemoveAttachment(att.Name), 11);
            removeBtn.Padding = new Thickness(4);
            removeBtn.Click += (_, _) =>
            {
                _pendingAttachments.RemoveAt(idx);
                RebuildAttachmentStrip();
            };

            var chip = new Border
            {
                CornerRadius = new CornerRadius(14),
                Padding = new Thickness(10, 4, 4, 4),
                Background = (Brush)Application.Current.Resources["LayerFillColorDefaultBrush"],
                Child = new StackPanel
                {
                    Orientation = Orientation.Horizontal,
                    Spacing = 6,
                    Children = { UiHelpers.EllipsizedText(att.Name, fontSize: 12), removeBtn },
                },
            };
            _attachmentStrip.Children.Add(chip);
        }
    }

    private void SendMessage()
    {
        if (CurrentThread.IsEmpty) return;
        string text = _composerInput.Text?.Trim() ?? string.Empty;
        if (string.IsNullOrEmpty(text) && _pendingAttachments.Count == 0) return;

        var thread = CurrentThread;
        var attachments = _pendingAttachments.ToList();

        _suppressDraft = true;
        _composerInput.Text = string.Empty;
        _suppressDraft = false;
        _pendingAttachments.Clear();
        RebuildAttachmentStrip();
        UpdateCharCounter();
        FlushDraft();

        ScrollToBottom(force: true);

        string actionId = _ctrl.RegisterAction(res =>
        {
            if (!res.OK)
            {
                _ctrl.Store.RemovePendingByActionId(thread, res.ActionID);
                SyncTimeline(forceRebuild: false);
                string msg = DateFormatting.FormatActionError(res.ErrorCode, res.Error);
                if (!string.IsNullOrEmpty(msg)) _ = _overlays.ShowAlertAsync(Strings.AppName(), msg);
            }
        });

        var pendingTimer = DispatcherQueue.CreateTimer();
        pendingTimer.Interval = TimeSpan.FromMilliseconds(300);
        pendingTimer.IsRepeating = false;
        pendingTimer.Tick += (_, _) =>
        {
            if (_ctrl.Store.Timelines.TryGetValue(thread, out var tl) &&
                !tl.Items.Any(x => string.Equals(x.ActionId, actionId, StringComparison.OrdinalIgnoreCase)))
            {
                _ctrl.Store.AddOptimisticPendingMessage(thread, actionId, text);
                if (CurrentThread == thread)
                {
                    SyncTimeline(forceRebuild: false);
                    ScrollToBottom(force: true);
                }
            }
        };
        pendingTimer.Start();

        string cmd = thread.Kind == ThreadKind.DirectMessage ? "SendDirectMessage" : "SendGroupMessage";
        string err = NativeEngine.Command(cmd, new
        {
            ThreadID = thread.Id,
            Text = text,
            Attachments = attachments,
            ActionID = actionId,
        });
        if (!string.IsNullOrEmpty(err))
        {
            pendingTimer.Stop();
            _ = _overlays.ShowAlertAsync(Strings.AppName(), err);
        }
    }

    private static T? FindDescendant<T>(DependencyObject root) where T : DependencyObject
    {
        int count = VisualTreeHelper.GetChildrenCount(root);
        for (int i = 0; i < count; i++)
        {
            var child = VisualTreeHelper.GetChild(root, i);
            if (child is T match) return match;
            var nested = FindDescendant<T>(child);
            if (nested is not null) return nested;
        }
        return null;
    }
}
