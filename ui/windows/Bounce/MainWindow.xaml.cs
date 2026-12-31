using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.Overlays;
using Bounce.Services;
using Bounce.State;
using Bounce.Views;
using Microsoft.UI;
using Microsoft.UI.Input;
using Microsoft.UI.Windowing;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Windows.Graphics;
using Windows.System;
using Windows.UI;
using Windows.UI.Core;
using WinRT.Interop;

namespace Bounce;

public sealed partial class MainWindow : Window
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly VideoThumbnailService _videoThumbs;
    private readonly nint _hwnd;
    private readonly AppWindow _appWindow;

    private LockedView? _lockedView;
    private OnboardingView? _onboardingView;
    private ShellView? _shellView;
    private ConversationView? _conversationView;
    private GroupInviteView? _groupInviteView;
    private UIElement? _activeSubviewElement;

    private bool _exiting;
    private bool _inMainShell;
    private bool _isNarrow;
    private const double NarrowBreakpoint = 720.0;

    public MainWindow()
    {
        InitializeComponent();
        Title = Strings.AppName();
        SystemBackdrop = new MicaBackdrop();

        _hwnd = WindowNative.GetWindowHandle(this);
        var windowId = Win32Interop.GetWindowIdFromWindow(_hwnd);
        _appWindow = AppWindow.GetFromWindowId(windowId);

        string icoPath = Path.Combine(AppContext.BaseDirectory, "Assets", "bounce.ico");
        if (File.Exists(icoPath))
        {
            _appWindow.SetIcon(icoPath);
        }

        _ctrl = new AppController(DispatcherQueue);
        _overlays = new OverlayHost();
        _videoThumbs = new VideoThumbnailService(DispatcherQueue);

        // Layer OverlayHost across the entire window (RowSpan=2) so all modals stay single-window.
        Grid.SetRow(_overlays, 0);
        Grid.SetRowSpan(_overlays, 2);
        RootGrid.Children.Add(_overlays);

        // Apply saved window size.
        _appWindow.Resize(new SizeInt32(
            Math.Clamp(_ctrl.Prefs.WindowWidth, 720, 3840),
            Math.Clamp(_ctrl.Prefs.WindowHeight, 520, 2160)));

        ApplyThemeAndDirection();
        _ctrl.ThemeOrLocaleChanged += OnThemeOrLocaleChanged;
        _ctrl.StoreUpdated += OnStoreUpdated;
        _ctrl.MinuteTick += OnMinuteTick;
        _ctrl.DeepLinkThreadRequested += OnDeepLinkThread;
        _ctrl.Tray.ShowRequested += () => DispatcherQueue.TryEnqueue(RestoreFromTray);
        _ctrl.Tray.QuitRequested += () => DispatcherQueue.TryEnqueue(QuitApplication);

        Activated += (_, e) => _ctrl.SetForeground(e.WindowActivationState != WindowActivationState.Deactivated);
        _appWindow.Closing += OnWindowClosing;
        RootGrid.PreviewKeyDown += OnRootPreviewKeyDown;
        RootGrid.PointerPressed += OnRootPointerPressed;
        RootGrid.SizeChanged += (_, e) => UpdateNarrowMode(e.NewSize.Width);

        ShowLockedAndOpen();
    }

    private void UpdateNarrowMode(double width)
    {
        if (width <= 0) return;
        bool narrow = width < NarrowBreakpoint;
        if (narrow == _isNarrow) return;
        _isNarrow = narrow;
        _shellView?.SetNarrowMode(narrow);
        _conversationView?.SetNarrowMode(narrow);
        _groupInviteView?.SetNarrowMode(narrow);
        RefreshBanners();
    }

    private void OnMinuteTick()
    {
        if (!_inMainShell || _ctrl.Store.Profile is null) return;
        _shellView?.RefreshThreadList();
        _conversationView?.RefreshVisibleTimestamps();
        if (_activeSubviewElement is MyDevicesView mdv)
        {
            mdv.Refresh();
        }
    }

    private void ApplyThemeAndDirection()
    {
        RootGrid.RequestedTheme = _ctrl.Prefs.Theme switch
        {
            "light" => ElementTheme.Light,
            "dark" => ElementTheme.Dark,
            _ => ElementTheme.Default,
        };
        RootGrid.FlowDirection = Strings.IsRtl() ? FlowDirection.RightToLeft : FlowDirection.LeftToRight;
    }

    private void OnThemeOrLocaleChanged()
    {
        ApplyThemeAndDirection();
        Title = Strings.AppName();
        RefreshBanners();

        if (_onboardingView is not null) _onboardingView.RefreshLocalization();
        if (_shellView is not null)
        {
            _shellView.RefreshThreadList();
            if (_ctrl.Store.ActiveSubview.Kind != SubviewKind.None)
            {
                RenderActiveSubview();
            }
            else if (!_ctrl.Store.ActiveThread.IsEmpty)
            {
                OpenThreadInShell(_ctrl.Store.ActiveThread);
            }
            else
            {
                _shellView.ShowEmptyDetail();
            }
        }
    }

    private async void ShowLockedAndOpen()
    {
        _lockedView = new LockedView(_ctrl, _overlays, QuitApplication);
        ContentHost.Children.Clear();
        ContentHost.Children.Add(_lockedView);
        _lockedView.ShowLoading(Strings.StartupOpening());

        var status = await _ctrl.OpenEngineAsync(string.Empty);
        if (!status.Ok)
        {
            _lockedView.RouteOpenFailure(status.ErrorCode, status.ErrorMessage);
        }
        else
        {
            _lockedView.ShowLoading(Strings.StartupLoading());
        }
    }

    private void EnterOnboarding()
    {
        _inMainShell = false;
        _lockedView = null;
        _shellView = null;
        _conversationView = null;
        _groupInviteView = null;
        DisposeActiveSubview();
        BannerStack.Children.Clear();

        _onboardingView = new OnboardingView(_ctrl, _hwnd);
        ContentHost.Children.Clear();
        ContentHost.Children.Add(_onboardingView);
    }

    private void EnterMainShell()
    {
        if (_inMainShell) return;
        _inMainShell = true;
        _lockedView = null;
        _onboardingView = null;

        _shellView = new ShellView(_ctrl, _overlays, _hwnd);
        _conversationView = new ConversationView(_ctrl, _overlays, _videoThumbs, _hwnd, ToggleFullscreen);
        _groupInviteView = new GroupInviteView(_ctrl, _overlays);

        _shellView.ThreadSelected += OpenThreadInShell;
        _shellView.SubviewRequested += NavigateToSubview;
        _conversationView.NavigateSubviewRequested += NavigateToSubview;
        _conversationView.OpenThreadRequested += OpenThreadInShell;
        _conversationView.NarrowBackRequested += CloseActiveThreadInNarrowMode;
        _groupInviteView.NarrowBackRequested += CloseActiveThreadInNarrowMode;

        _shellView.SetNarrowMode(_isNarrow);
        _conversationView.SetNarrowMode(_isNarrow);
        _groupInviteView.SetNarrowMode(_isNarrow);

        ContentHost.Children.Clear();
        ContentHost.Children.Add(_shellView);
        RefreshBanners();
        _shellView.RefreshThreadList();
    }

    private void CloseActiveThreadInNarrowMode()
    {
        if (_shellView is null) return;
        _ctrl.SetActiveThread(default);
        _shellView.ShowEmptyDetail();
        _shellView.RefreshThreadList();
    }

    private void OpenThreadInShell(ThreadKey key)
    {
        if (_shellView is null || _conversationView is null || _groupInviteView is null) return;
        DisposeActiveSubview();
        _ctrl.Store.ClearSubviews();
        _shellView.Visibility = Visibility.Visible;
        _ctrl.Store.ActiveThread = key;

        if (key.Kind == ThreadKind.Group && _ctrl.Store.Groups.TryGetValue(key.Id, out var g) && g.IsPendingInvite)
        {
            _ctrl.SetActiveThread(key);
            _groupInviteView.Load(key.Id);
            _shellView.SetDetailContent(_groupInviteView);
        }
        else
        {
            _conversationView.OpenThread(key);
            _shellView.SetDetailContent(_conversationView);
            DispatcherQueue.TryEnqueue(() =>
            {
                if (_activeSubview is null && (_overlays is null || !_overlays.HasActiveOverlay) && _ctrl.Store.ActiveThread == key)
                {
                    _conversationView?.FocusComposer();
                }
            });
        }
        _shellView.RefreshThreadList();
    }

    private void NavigateToSubview(SubviewDestination dest)
    {
        if (_shellView is null) return;
        if (!_ctrl.Store.IsDestinationValid(dest)) return;
        _ctrl.Store.PushSubview(dest);
        _ctrl.SetActiveThread(default);
        RenderActiveSubview();
        _shellView.RefreshThreadList();
    }

    private void GoBackFromSubview()
    {
        if (_shellView is null) return;
        DisposeActiveSubview();
        var prev = _ctrl.Store.PopSubview();
        if (prev.Kind != SubviewKind.None)
        {
            RenderActiveSubview();
        }
        else
        {
            _shellView.Visibility = Visibility.Visible;
            if (!_ctrl.Store.ActiveThread.IsEmpty)
            {
                OpenThreadInShell(_ctrl.Store.ActiveThread);
            }
            else
            {
                _shellView.ShowEmptyDetail();
            }
        }
        _shellView.RefreshThreadList();
    }

    private void RenderActiveSubview()
    {
        if (_shellView is null) return;
        DisposeActiveSubview();
        var dest = _ctrl.Store.ActiveSubview;
        UIElement? view = dest.Kind switch
        {
            SubviewKind.Contacts => BuildContactsView(),
            SubviewKind.AddContact => BuildAddContactView(),
            SubviewKind.ContactProfile => BuildContactProfileView(dest.TargetId),
            SubviewKind.NewGroup => BuildNewGroupView(),
            SubviewKind.GroupInfo => BuildGroupInfoView(dest.TargetId),
            SubviewKind.MyDevices => BuildMyDevicesView(),
            SubviewKind.LinkDevice => BuildLinkDeviceView(),
            SubviewKind.Settings => BuildSettingsView(),
            _ => null,
        };
        _activeSubviewElement = view;
        if (view is not null)
        {
            // Non-thread screens take over the whole main view below banners, hiding the thread list.
            _shellView.Visibility = Visibility.Collapsed;
            ContentHost.Children.Add(view);
        }
        else
        {
            _shellView.Visibility = Visibility.Visible;
            _shellView.ShowEmptyDetail();
        }
    }

    private UIElement BuildContactsView()
    {
        var v = new ContactsView(_ctrl);
        v.BackRequested += GoBackFromSubview;
        v.OpenThreadRequested += OpenThreadInShell;
        v.NavigateSubviewRequested += NavigateToSubview;
        return v;
    }

    private UIElement BuildAddContactView()
    {
        var v = new AddContactView(_ctrl);
        v.BackRequested += GoBackFromSubview;
        return v;
    }

    private UIElement BuildContactProfileView(string userId)
    {
        var v = new ContactProfileView(_ctrl, _overlays, _hwnd, userId);
        v.BackRequested += GoBackFromSubview;
        v.MessageRequested += OpenThreadInShell;
        v.NavigateSubviewRequested += NavigateToSubview;
        return v;
    }

    private UIElement BuildNewGroupView()
    {
        var v = new NewGroupView(_ctrl, _overlays, _hwnd);
        v.BackRequested += GoBackFromSubview;
        return v;
    }

    private UIElement BuildGroupInfoView(string groupId)
    {
        var v = new GroupInfoView(_ctrl, _overlays, _hwnd, groupId);
        v.BackRequested += GoBackFromSubview;
        v.NavigateSubviewRequested += NavigateToSubview;
        return v;
    }

    private UIElement BuildMyDevicesView()
    {
        var v = new MyDevicesView(_ctrl, _overlays);
        v.BackRequested += GoBackFromSubview;
        v.NavigateSubviewRequested += NavigateToSubview;
        return v;
    }

    private UIElement BuildLinkDeviceView()
    {
        var v = new LinkDeviceView(_ctrl, _overlays);
        v.BackRequested += GoBackFromSubview;
        return v;
    }

    private UIElement BuildSettingsView()
    {
        var v = new SettingsView(_ctrl, _overlays, _hwnd);
        v.BackRequested += GoBackFromSubview;
        return v;
    }

    private void DisposeActiveSubview()
    {
        if (_activeSubviewElement is not null)
        {
            ContentHost.Children.Remove(_activeSubviewElement);
            if (_activeSubviewElement is IDisposable d) d.Dispose();
            _activeSubviewElement = null;
        }
    }

    private void OnStoreUpdated(StoreChanges changes)
    {
        if (changes.QuitRequested)
        {
            QuitApplication();
            return;
        }

        if (changes.InitialStateLoaded)
        {
            if (_ctrl.Store.Profile is null) EnterOnboarding();
            else EnterMainShell();
        }
        else if (!_inMainShell && _ctrl.Store.Profile is not null)
        {
            bool enterNow = changes.PairingSignals.Any(s =>
                s.Type == "ProfileSet" ||
                s.Type == "InitialSyncComplete" ||
                (s.Type == "SyncDeviceRequestAccepted" && s.Detail != "refs"));
            if (enterNow)
            {
                _onboardingView?.OnStoreUpdated(changes);
                EnterMainShell();
            }
        }

        if (_onboardingView is not null)
        {
            _onboardingView.OnStoreUpdated(changes);
            return;
        }

        if (!_inMainShell || _shellView is null) return;

        // Global Unmanageable Encrypted Device Warning (Section 6.7).
        foreach (string devId in changes.UnmanageableEncryptedDevices)
        {
            string label = _ctrl.Store.Devices.TryGetValue(devId, out var d) && !string.IsNullOrWhiteSpace(d.Name) ? d.Name : devId[..Math.Min(8, devId.Length)];
            _overlays.ShowUnmanageableDevice(devId, label, () =>
                NativeEngine.Command("RevokeDevice", new { DeviceID = devId, ActionID = string.Empty }));
        }
        foreach (string devId in changes.ManageableEncryptedDevices)
        {
            _overlays.DismissByTag("unmanageable:" + devId);
        }

        // Uniform Group Removal / Deletion / Rollback handling (Section 6.4).
        foreach (var rem in changes.RemovedFromGroups)
        {
            HandleGroupClosed(rem.Group);
            if (!_ctrl.Store.IsSelf(rem.Actor) && !_ctrl.Store.InitialSyncActive)
            {
                string actor = _ctrl.Store.ResolveUserName(rem.Actor);
                if (string.IsNullOrEmpty(actor)) actor = Strings.ConvSysSomeone();
                _ = _overlays.ShowAlertAsync(Strings.GroupRemovedTitle(), Strings.GroupRemovedBody(actor, rem.Group));
            }
        }
        foreach (var del in changes.DeletedGroups)
        {
            HandleGroupClosed(del.Group);
            if (!_ctrl.Store.IsSelf(del.Actor) && !_ctrl.Store.InitialSyncActive)
            {
                string actor = _ctrl.Store.ResolveUserName(del.Actor);
                if (string.IsNullOrEmpty(actor)) actor = Strings.ConvSysSomeone();
                _ = _overlays.ShowAlertAsync(Strings.GroupDeletedTitle(), Strings.GroupDeletedBody(actor, del.Group));
            }
        }
        foreach (string rb in changes.RolledBackGroups)
        {
            HandleGroupClosed(rb);
        }

        // Auto-open newly created group (Section 6.6).
        foreach (var ng in changes.OpenedNewGroups)
        {
            OpenThreadInShell(new ThreadKey(ThreadKind.Group, ng.ID));
        }

        // Add Contact UserAdded behavior (Section 6.5).
        foreach (var ua in changes.NewlyAddedUsers)
        {
            if (_ctrl.Store.ActiveSubview.Kind == SubviewKind.AddContact)
            {
                NativeEngine.Command("SetOpenDM", new { UserID = ua.ID, Open = true, ActionID = string.Empty });
                OpenThreadInShell(new ThreadKey(ThreadKind.DirectMessage, ua.ID));
            }
            else if (!_ctrl.Store.InitialSyncActive)
            {
                _ = _overlays.ShowAlertAsync(Strings.AddContactAddedTitle(), Strings.AddContactAdded(_ctrl.Store.DisplayNameForUser(ua)));
            }
        }

        // Transition pending Group Invite -> live Group Conversation on accept.
        if (_ctrl.Store.ActiveSubview.Kind == SubviewKind.None &&
            _ctrl.Store.ActiveThread.Kind == ThreadKind.Group &&
            _ctrl.Store.Groups.TryGetValue(_ctrl.Store.ActiveThread.Id, out var activeGroup))
        {
            if (!activeGroup.IsPendingInvite && _conversationView is not null &&
                _conversationView.CurrentThread != _ctrl.Store.ActiveThread)
            {
                OpenThreadInShell(_ctrl.Store.ActiveThread);
            }
            else if (activeGroup.IsPendingInvite)
            {
                _groupInviteView?.Refresh();
            }
        }

        if (changes.BannersChanged) RefreshBanners();
        if (changes.ThreadListChanged) _shellView.RefreshThreadList();
        _conversationView?.OnStoreUpdated(changes);

        // Live-update open subviews.
        if (_ctrl.Store.DeviceRevoked && _ctrl.Store.ActiveSubview.Kind is SubviewKind.AddContact or SubviewKind.MyDevices or SubviewKind.LinkDevice)
        {
            GoBackFromSubview();
        }
        else if (_activeSubviewElement is ContactsView cv && (changes.ContactsChanged || changes.BannersChanged))
        {
            cv.Refresh();
        }
        else if (_activeSubviewElement is AddContactView acv)
        {
            acv.OnStoreUpdated(changes);
        }
        else if (_activeSubviewElement is ContactProfileView cpv && (changes.ContactsChanged || changes.ThreadListChanged || changes.CompletedFiles.Count > 0))
        {
            cpv.Refresh(fullRebuild: false);
        }
        else if (_activeSubviewElement is GroupInfoView giv && (changes.ThreadListChanged || changes.ContactsChanged || changes.CompletedFiles.Count > 0))
        {
            giv.Refresh();
        }
        else if (_activeSubviewElement is MyDevicesView mdv && changes.DevicesChanged)
        {
            mdv.Refresh();
        }
        else if (_activeSubviewElement is LinkDeviceView ldv)
        {
            ldv.OnStoreUpdated(changes);
        }
        else if (_activeSubviewElement is SettingsView sv && (changes.SettingsChanged || changes.SecurityChanged || changes.ProfileChanged || changes.CompletedFiles.Count > 0))
        {
            sv.Refresh();
        }
    }

    private void HandleGroupClosed(string groupId)
    {
        if (_ctrl.Store.ActiveSubview.Kind == SubviewKind.GroupInfo &&
            string.Equals(_ctrl.Store.ActiveSubview.TargetId, groupId, StringComparison.OrdinalIgnoreCase))
        {
            GoBackFromSubview();
        }
        if (_ctrl.Store.ActiveThread.Kind == ThreadKind.Group &&
            string.Equals(_ctrl.Store.ActiveThread.Id, groupId, StringComparison.OrdinalIgnoreCase))
        {
            _ctrl.Store.ActiveThread = default;
            _shellView?.ShowEmptyDetail();
        }
    }

    private void RefreshBanners()
    {
        BannerStack.Children.Clear();
        _shellView?.NarrowBannerSlot.Children.Clear();
        if (!_inMainShell) return;

        // Wide: banners span full app width above both panes. Narrow: above thread list only (Section 6.3).
        StackPanel target = (_isNarrow && _shellView is not null) ? _shellView.NarrowBannerSlot : BannerStack;

        if (_ctrl.Store.DeviceRevoked)
        {
            target.Children.Add(BuildBanner(Strings.ThreadsDeviceRevoked(), Color.FromArgb(255, 196, 43, 28), Colors.White));
        }
        else if (!_ctrl.Store.NetworkOnline)
        {
            string msg = _ctrl.Store.HasEverBeenOnline ? Strings.ThreadsOffline() : Strings.ThreadsConnecting();
            target.Children.Add(BuildBanner(msg, Color.FromArgb(255, 180, 110, 0), Colors.White));
        }

        if (_ctrl.Store.InitialSyncActive)
        {
            target.Children.Add(BuildSyncBanner());
        }

        if (_ctrl.Store.ShouldShowRecoveryBanner(_ctrl.Prefs.RecoveryBannerDismissed))
        {
            string msg = _ctrl.Store.SecurityStatus.PasswordSet
                ? Strings.RecoveryBannerPassword()
                : Strings.RecoveryBannerKeystore();
            target.Children.Add(BuildRecoveryBanner(msg));
        }
    }

    private Border BuildSyncBanner()
    {
        bool preparing = _ctrl.Store.InitialSyncPreparing;
        int done = _ctrl.Store.InitialSyncCompleted;
        int total = _ctrl.Store.InitialSyncTotal;
        bool determinate = !preparing && total > 0;
        double frac = determinate ? Math.Clamp((double)done / total, 0.0, 1.0) : 0.0;

        var headerRow = new Grid();
        headerRow.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        headerRow.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        var label = new TextBlock
        {
            Text = preparing ? Strings.OnboardingSyncPreparing() : Strings.ThreadsSyncing(),
            Foreground = new SolidColorBrush(Colors.White),
            FontSize = 13,
            TextWrapping = TextWrapping.Wrap,
        };
        Grid.SetColumn(label, 0);
        headerRow.Children.Add(label);

        if (determinate)
        {
            var counter = new TextBlock
            {
                Text = $"{frac * 100.0:0.0}% ({done}/{total})",
                Foreground = new SolidColorBrush(Colors.White),
                Opacity = 0.9,
                FontSize = 12,
                HorizontalAlignment = HorizontalAlignment.Right,
                VerticalAlignment = VerticalAlignment.Center,
            };
            Grid.SetColumn(counter, 1);
            headerRow.Children.Add(counter);
        }

        var bar = new ProgressBar
        {
            IsIndeterminate = !determinate,
            Minimum = 0,
            Maximum = 100,
            Value = frac * 100.0,
            Foreground = new SolidColorBrush(Colors.White),
        };

        return new Border
        {
            Background = new SolidColorBrush(Color.FromArgb(255, 0, 102, 180)),
            Padding = new Thickness(16, 8, 16, 10),
            Child = new StackPanel
            {
                Spacing = 6,
                Children = { headerRow, bar },
            },
        };
    }

    private static Border BuildBanner(string text, Color bg, Color fg) => new()
    {
        Background = new SolidColorBrush(bg),
        Padding = new Thickness(16, 8, 16, 8),
        Child = new TextBlock
        {
            Text = text,
            Foreground = new SolidColorBrush(fg),
            HorizontalAlignment = HorizontalAlignment.Center,
            TextWrapping = TextWrapping.Wrap,
            FontSize = 13,
        },
    };

    private Border BuildRecoveryBanner(string text)
    {
        var grid = new Grid { ColumnSpacing = 12 };
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        var tb = new TextBlock { Text = text, TextWrapping = TextWrapping.Wrap, VerticalAlignment = VerticalAlignment.Center, FontSize = 13 };
        var createBtn = new Button { Content = Strings.SecurityCreateCode(), Style = (Style)Application.Current.Resources["AccentButtonStyle"] };
        createBtn.Click += (_, _) =>
        {
            NavigateToSubview(new SubviewDestination(SubviewKind.Settings));
            if (_activeSubviewElement is SettingsView sv)
            {
                sv.OpenCreateRecoveryCodeFlow(_ctrl.Store.SecurityStatus.PasswordSet, replacing: false);
            }
        };
        var dismissBtn = new Button { Content = Strings.ActionDismiss() };
        dismissBtn.Click += (_, _) =>
        {
            _ctrl.Prefs.RecoveryBannerDismissed = true;
            _ctrl.SavePrefs();
            RefreshBanners();
        };

        Grid.SetColumn(tb, 0);
        Grid.SetColumn(createBtn, 1);
        Grid.SetColumn(dismissBtn, 2);
        grid.Children.Add(tb);
        grid.Children.Add(createBtn);
        grid.Children.Add(dismissBtn);

        return new Border
        {
            Background = (Brush)Application.Current.Resources["LayerFillColorDefaultBrush"],
            BorderBrush = (Brush)Application.Current.Resources["DividerStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(0, 0, 0, 1),
            Padding = new Thickness(16, 8, 16, 8),
            Child = grid,
        };
    }

    private void OnDeepLinkThread(string threadId)
    {
        RestoreFromTray();
        if (!_inMainShell) return;
        if (_ctrl.Store.Groups.ContainsKey(threadId))
        {
            OpenThreadInShell(new ThreadKey(ThreadKind.Group, threadId));
        }
        else if (_ctrl.Store.Users.ContainsKey(threadId))
        {
            NativeEngine.Command("SetOpenDM", new { UserID = threadId, Open = true, ActionID = string.Empty });
            OpenThreadInShell(new ThreadKey(ThreadKind.DirectMessage, threadId));
        }
    }

    private void OnRootPreviewKeyDown(object sender, KeyRoutedEventArgs e)
    {
        if (e.Key == VirtualKey.Escape)
        {
            if (_overlays.HandleEscape())
            {
                e.Handled = true;
                return;
            }
            if (_shellView is not null && _shellView.HandleEscape())
            {
                e.Handled = true;
                return;
            }
        }
        else if (e.Key == VirtualKey.F)
        {
            var ctrl = InputKeyboardSource.GetKeyStateForCurrentThread(VirtualKey.Control);
            if ((ctrl & CoreVirtualKeyStates.Down) == CoreVirtualKeyStates.Down && _inMainShell && !_overlays.HasActiveOverlay)
            {
                _shellView?.OpenSearch();
                e.Handled = true;
            }
        }
    }

    private void OnRootPointerPressed(object sender, PointerRoutedEventArgs e)
    {
        // Dead-space clicks blur sidebar search (collapsing if empty) without stealing composer focus.
        if (e.OriginalSource is Grid or Border or StackPanel or ScrollViewer)
        {
            _shellView?.CollapseSearchIfEmpty();
        }
    }

    private void ToggleFullscreen(bool fullscreen)
    {
        _appWindow.SetPresenter(fullscreen ? AppWindowPresenterKind.FullScreen : AppWindowPresenterKind.Default);
    }

    private void RestoreFromTray()
    {
        _appWindow.Show();
        Activate();
    }

    private void OnWindowClosing(AppWindow sender, AppWindowClosingEventArgs args)
    {
        // Save window size.
        _ctrl.Prefs.WindowWidth = sender.Size.Width;
        _ctrl.Prefs.WindowHeight = sender.Size.Height;
        _ctrl.SavePrefs();

        if (!_exiting && _ctrl.Prefs.SystemTray && _ctrl.Tray.IsVisible)
        {
            args.Cancel = true;
            _appWindow.Hide();
            _ctrl.SetForeground(false);
            return;
        }

        _ctrl.Dispose();
    }

    private void QuitApplication()
    {
        _exiting = true;
        _ctrl.Dispose();
        Close();
    }
}
