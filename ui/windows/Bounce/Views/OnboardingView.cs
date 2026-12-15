using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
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
/// Implements Section 6.2 Onboarding: Welcome (with Language picker), Create Profile,
/// and Link Existing Profile (Name -> Scan/Paste -> Cancellable Sync Progress + post-sync RenameDevice).
/// </summary>
public sealed class OnboardingView : Grid
{
    private readonly AppController _ctrl;
    private readonly nint _hwnd;
    private readonly StackPanel _content;

    private string _pendingDeviceName = Environment.MachineName;
    private string _pendingSyncCode = string.Empty;
    private bool _syncAccepted;
    private bool _syncWaitingNetwork;
    private QrScannerControl? _scanner;

    // Live sync progress widgets
    private TextBlock? _syncPhaseText;
    private TextBlock? _syncPercentText;
    private ProgressBar? _syncBar;
    private Button? _syncCancelBtn;
    private TextBlock? _syncErrorText;
    private Button? _syncRetryBtn;

    public OnboardingView(AppController ctrl, nint hwnd)
    {
        _ctrl = ctrl;
        _hwnd = hwnd;

        HorizontalAlignment = HorizontalAlignment.Stretch;
        VerticalAlignment = VerticalAlignment.Stretch;

        _content = new StackPanel { Spacing = 14 };
        var card = new Border
        {
            MaxWidth = 480,
            MinWidth = 360,
            Margin = new Thickness(24),
            Padding = new Thickness(28),
            CornerRadius = new CornerRadius(12),
            Background = (Brush)Application.Current.Resources["CardBackgroundFillColorDefaultBrush"],
            BorderBrush = (Brush)Application.Current.Resources["CardStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(1),
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
            Child = new ScrollViewer
            {
                VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
                HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
                Content = _content,
            },
        };
        Children.Add(card);
        ShowWelcome();
    }

    public void RefreshLocalization()
    {
        if (_syncPhaseText is null) ShowWelcome();
    }

    public void OnStoreUpdated(StoreChanges changes)
    {
        if (_syncWaitingNetwork && _ctrl.Store.NetworkOnline && !string.IsNullOrEmpty(_pendingSyncCode))
        {
            _syncWaitingNetwork = false;
            SendSyncRequest();
        }

        foreach (var (type, detail) in changes.PairingSignals)
        {
            switch (type)
            {
                case "SyncDeviceRequestAccepted":
                    _syncAccepted = true;
                    if (_syncCancelBtn is not null) _syncCancelBtn.Visibility = Visibility.Collapsed;
                    if (detail != "refs")
                    {
                        ApplyPostSyncDeviceName();
                    }
                    else
                    {
                        if (_syncPhaseText is not null) _syncPhaseText.Text = Strings.OnboardingSyncImporting();
                        if (_syncBar is not null) _syncBar.IsIndeterminate = true;
                        if (_syncPercentText is not null) _syncPercentText.Text = string.Empty;
                    }
                    break;
                case "SyncDeviceRequestRejected":
                    ShowSyncFailure(Strings.OnboardingSyncRejected());
                    break;
                case "SyncDeviceProfileRefused":
                    ShowSyncFailure(string.IsNullOrEmpty(detail) ? Strings.OnboardingSyncRefused() : $"{Strings.OnboardingSyncRefused()}\n{detail}");
                    break;
                case "InitialSyncComplete":
                    ApplyPostSyncDeviceName();
                    break;
            }
        }

        if (changes.SyncProgressChanged && _syncPhaseText is not null && _syncBar is not null)
        {
            if (_ctrl.Store.InitialSyncPreparing)
            {
                _syncPhaseText.Text = Strings.OnboardingSyncPreparing();
                _syncBar.IsIndeterminate = true;
                if (_syncPercentText is not null) _syncPercentText.Text = string.Empty;
            }
            else if (_ctrl.Store.InitialSyncTotal > 0)
            {
                int done = _ctrl.Store.InitialSyncCompleted;
                int total = _ctrl.Store.InitialSyncTotal;
                double frac = Math.Clamp((double)done / total, 0.0, 1.0);
                _syncPhaseText.Text = Strings.OnboardingSyncImporting();
                _syncBar.IsIndeterminate = false;
                _syncBar.Value = frac * 100.0;
                if (_syncPercentText is not null)
                {
                    _syncPercentText.Text = $"{frac * 100.0:0.0}% ({done}/{total})";
                }
            }
            else if (_ctrl.Store.InitialSyncActive)
            {
                _syncPhaseText.Text = Strings.OnboardingSyncImporting();
                _syncBar.IsIndeterminate = true;
                if (_syncPercentText is not null) _syncPercentText.Text = string.Empty;
            }
        }
    }

    private void ApplyPostSyncDeviceName()
    {
        string desired = _pendingDeviceName.Trim();
        if (string.IsNullOrEmpty(desired)) return;
        var localDev = _ctrl.Store.Devices.Values.FirstOrDefault(d => d.Local);
        if (localDev is not null && !string.Equals(localDev.Name, desired, StringComparison.Ordinal))
        {
            NativeEngine.Command("RenameDevice", new { DeviceID = localDev.ID, Name = desired, ActionID = string.Empty });
        }
    }

    private void StopScanner()
    {
        _scanner?.Dispose();
        _scanner = null;
    }

    public void ShowWelcome()
    {
        StopScanner();
        _syncPhaseText = null;
        _content.Children.Clear();

        string logoAsset = UiHelpers.IsDarkTheme(this) ? "logo_dark.png" : "logo.png";
        var logo = new Image
        {
            Source = UiHelpers.LoadBundledIcon(logoAsset),
            Height = 48,
            Stretch = Stretch.Uniform,
            HorizontalAlignment = HorizontalAlignment.Center,
            Margin = new Thickness(0, 4, 0, 8),
        };
        _content.Children.Add(logo);

        var createBtn = new Button
        {
            HorizontalAlignment = HorizontalAlignment.Stretch,
            HorizontalContentAlignment = HorizontalAlignment.Left,
            Padding = new Thickness(14, 12, 14, 12),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            Content = new StackPanel
            {
                Spacing = 2,
                Children =
                {
                    new TextBlock { Text = Strings.OnboardingCreateProfile(), FontWeight = FontWeights.SemiBold, FontSize = 15 },
                    new TextBlock { Text = Strings.OnboardingCreateProfileSubtitle(), FontSize = 12, Opacity = 0.85, TextWrapping = TextWrapping.Wrap },
                },
            },
        };
        createBtn.Click += (_, _) => ShowCreateProfile();

        var linkBtn = new Button
        {
            HorizontalAlignment = HorizontalAlignment.Stretch,
            HorizontalContentAlignment = HorizontalAlignment.Left,
            Padding = new Thickness(14, 12, 14, 12),
            Content = new StackPanel
            {
                Spacing = 2,
                Children =
                {
                    new TextBlock { Text = Strings.OnboardingLinkDevice(), FontWeight = FontWeights.SemiBold, FontSize = 15 },
                    new TextBlock { Text = Strings.OnboardingLinkDeviceSubtitle(), FontSize = 12, Opacity = 0.75, TextWrapping = TextWrapping.Wrap },
                },
            },
        };
        linkBtn.Click += (_, _) => ShowLinkStep1();

        // Language selector at the bottom (Section 6.2)
        var langCombo = UiHelpers.BuildLanguageComboBox(Strings.SettingsLanguage(), tag => _ctrl.SetLocale(tag));
        langCombo.Margin = new Thickness(0, 12, 0, 0);

        _content.Children.Add(createBtn);
        _content.Children.Add(linkBtn);
        _content.Children.Add(langCombo);
    }

    private void ShowCreateProfile()
    {
        StopScanner();
        _content.Children.Clear();
        byte[]? avatarBytes = null;

        var backBtn = UiHelpers.MakeBorderlessIconButton("\uE72B", Strings.ActionBack(), 15);
        backBtn.HorizontalAlignment = HorizontalAlignment.Left;
        backBtn.Click += (_, _) => ShowWelcome();
        _content.Children.Add(backBtn);

        _content.Children.Add(new TextBlock { Text = Strings.OnboardingCreateProfile(), FontSize = 20, FontWeight = FontWeights.SemiBold });

        var avatar = new AvatarControl(140) { HorizontalAlignment = HorizontalAlignment.Center };
        avatar.Update(EngineConstants.NilId, string.Empty, null, null, showEditBadge: true, allowBlankInitial: true);

        var nameBox = new TextBox { Header = Strings.OnboardingYourName(), MaxLength = EngineConstants.MaximumNameLength };
        var devBox = new TextBox
        {
            Header = Strings.OnboardingDeviceName(),
            Text = Environment.MachineName,
            MaxLength = EngineConstants.MaximumNameLength,
        };
        var errText = new TextBlock
        {
            Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50)),
            TextWrapping = TextWrapping.Wrap,
            Visibility = Visibility.Collapsed,
        };

        nameBox.TextChanged += (_, _) =>
        {
            if (avatarBytes is null)
            {
                avatar.Update(EngineConstants.NilId, nameBox.Text, null, null, showEditBadge: true, allowBlankInitial: true);
            }
        };

        avatar.Tapped += async (_, _) =>
        {
            string? path = await UiHelpers.PickImageFileAsync(_hwnd);
            if (string.IsNullOrEmpty(path)) return;
            var (bytes, err) = await UiHelpers.ReadAndValidateAvatarAsync(path);
            if (!string.IsNullOrEmpty(err) || bytes is null)
            {
                errText.Text = err;
                errText.Visibility = Visibility.Visible;
                return;
            }
            avatarBytes = bytes;
            errText.Visibility = Visibility.Collapsed;
            avatar.Update(EngineConstants.NilId, nameBox.Text, null, null, showEditBadge: true, rawPreviewBytes: avatarBytes);
        };

        var createBtn = new Button
        {
            Content = Strings.OnboardingCreate(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        createBtn.Click += (_, _) =>
        {
            string name = nameBox.Text.Trim();
            string dev = devBox.Text.Trim();
            if (string.IsNullOrEmpty(name))
            {
                errText.Text = Strings.OnboardingNameRequired();
                errText.Visibility = Visibility.Visible;
                return;
            }
            if (string.IsNullOrEmpty(dev))
            {
                errText.Text = Strings.OnboardingDeviceNameRequired();
                errText.Visibility = Visibility.Visible;
                return;
            }
            createBtn.IsEnabled = false;
            errText.Visibility = Visibility.Collapsed;
            string aid = _ctrl.RegisterAction(res =>
            {
                if (!res.OK)
                {
                    createBtn.IsEnabled = true;
                    errText.Text = string.IsNullOrEmpty(res.Error) ? Strings.OnboardingProfileFailed() : res.Error;
                    errText.Visibility = Visibility.Visible;
                }
            });
            string syncErr = NativeEngine.SetProfile(name, avatarBytes, dev, aid);
            if (!string.IsNullOrEmpty(syncErr))
            {
                createBtn.IsEnabled = true;
                errText.Text = syncErr;
                errText.Visibility = Visibility.Visible;
            }
        };

        _content.Children.Add(avatar);
        _content.Children.Add(nameBox);
        _content.Children.Add(devBox);
        _content.Children.Add(new TextBlock { Text = Strings.OnboardingDeviceNameHelp(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap });
        _content.Children.Add(errText);
        _content.Children.Add(createBtn);
    }

    private void ShowLinkStep1()
    {
        StopScanner();
        _content.Children.Clear();

        var backBtn = UiHelpers.MakeBorderlessIconButton("\uE72B", Strings.ActionBack(), 15);
        backBtn.HorizontalAlignment = HorizontalAlignment.Left;
        backBtn.Click += (_, _) => ShowWelcome();
        _content.Children.Add(backBtn);

        _content.Children.Add(new TextBlock { Text = Strings.OnboardingLinkInstructionsTitle(), FontSize = 20, FontWeight = FontWeights.SemiBold, TextWrapping = TextWrapping.Wrap });
        _content.Children.Add(new TextBlock { Text = Strings.OnboardingLinkInstructions(), TextWrapping = TextWrapping.Wrap, Opacity = 0.85 });

        var devBox = new TextBox
        {
            Header = Strings.OnboardingDeviceName(),
            Text = _pendingDeviceName,
            MaxLength = EngineConstants.MaximumNameLength,
        };
        var errText = new TextBlock
        {
            Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50)),
            Visibility = Visibility.Collapsed,
        };
        var nextBtn = new Button
        {
            Content = Strings.OnboardingScanCode(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        nextBtn.Click += (_, _) =>
        {
            string dev = devBox.Text.Trim();
            if (string.IsNullOrEmpty(dev))
            {
                errText.Text = Strings.OnboardingDeviceNameRequired();
                errText.Visibility = Visibility.Visible;
                return;
            }
            _pendingDeviceName = dev;
            ShowLinkStep2();
        };

        _content.Children.Add(devBox);
        _content.Children.Add(errText);
        _content.Children.Add(nextBtn);
    }

    private void ShowLinkStep2()
    {
        StopScanner();
        _content.Children.Clear();

        var backBtn = UiHelpers.MakeBorderlessIconButton("\uE72B", Strings.ActionBack(), 15);
        backBtn.HorizontalAlignment = HorizontalAlignment.Left;
        backBtn.Click += (_, _) => ShowLinkStep1();
        _content.Children.Add(backBtn);

        _content.Children.Add(new TextBlock { Text = Strings.ScanQrTitle(), FontSize = 20, FontWeight = FontWeights.SemiBold });

        _scanner = new QrScannerControl(DispatcherQueue, Strings.OnboardingSyncButton());
        _scanner.CodeSubmitted += code =>
        {
            _pendingSyncCode = code.Trim();
            StopScanner();
            ShowLinkStep3();
        };
        _content.Children.Add(_scanner);
        _scanner.StartCamera();
    }

    private void ShowLinkStep3()
    {
        _syncAccepted = false;
        _content.Children.Clear();

        _content.Children.Add(new TextBlock { Text = Strings.OnboardingLinkDevice(), FontSize = 20, FontWeight = FontWeights.SemiBold });

        // Progress label row: status on left, X.X% (N/M) right-aligned on same row (Section 4.1.4).
        var row = new Grid();
        row.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        row.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        _syncPhaseText = new TextBlock { Text = Strings.OnboardingSyncWaitingNetwork(), TextWrapping = TextWrapping.Wrap };
        _syncPercentText = new TextBlock { Opacity = 0.75, HorizontalAlignment = HorizontalAlignment.Right };
        Grid.SetColumn(_syncPhaseText, 0);
        Grid.SetColumn(_syncPercentText, 1);
        row.Children.Add(_syncPhaseText);
        row.Children.Add(_syncPercentText);

        _syncBar = new ProgressBar { IsIndeterminate = true, Minimum = 0, Maximum = 100 };
        _syncErrorText = new TextBlock
        {
            Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50)),
            TextWrapping = TextWrapping.Wrap,
            Visibility = Visibility.Collapsed,
        };

        _syncCancelBtn = new Button { Content = Strings.ActionCancel(), HorizontalAlignment = HorizontalAlignment.Stretch };
        _syncCancelBtn.Click += (_, _) =>
        {
            if (_syncAccepted) return;
            _syncWaitingNetwork = false;
            bool cancelled = NativeEngine.CancelSyncRequest();
            if (cancelled) ShowLinkStep2();
        };

        _syncRetryBtn = new Button
        {
            Content = Strings.OnboardingTryAgain(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            HorizontalAlignment = HorizontalAlignment.Stretch,
            Visibility = Visibility.Collapsed,
        };
        _syncRetryBtn.Click += (_, _) => ShowLinkStep2();

        _content.Children.Add(row);
        _content.Children.Add(_syncBar);
        _content.Children.Add(new TextBlock { Text = Strings.OnboardingKeepAppOpen(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap });
        _content.Children.Add(_syncErrorText);
        _content.Children.Add(_syncCancelBtn);
        _content.Children.Add(_syncRetryBtn);

        if (_ctrl.Store.NetworkOnline)
        {
            SendSyncRequest();
        }
        else
        {
            _syncWaitingNetwork = true;
        }
    }

    private void SendSyncRequest()
    {
        if (_syncPhaseText is not null) _syncPhaseText.Text = Strings.OnboardingSyncSending();
        string aid = _ctrl.RegisterAction(res =>
        {
            if (!res.OK)
            {
                if (res.ErrorCode == EngineConstants.ErrorSyncRequestCancelled) return;
                ShowSyncFailure(string.IsNullOrEmpty(res.Error) ? Strings.OnboardingSyncFailed() : res.Error);
            }
            else if (!_syncAccepted && _syncPhaseText is not null)
            {
                _syncPhaseText.Text = Strings.OnboardingSyncWaitingResponse();
            }
        });
        NativeEngine.Command("RequestToSync", new { Data = _pendingSyncCode, ActionID = aid });
    }

    private void ShowSyncFailure(string msg)
    {
        if (_syncBar is not null) _syncBar.Visibility = Visibility.Collapsed;
        if (_syncCancelBtn is not null) _syncCancelBtn.Visibility = Visibility.Collapsed;
        if (_syncErrorText is not null)
        {
            _syncErrorText.Text = msg;
            _syncErrorText.Visibility = Visibility.Visible;
        }
        if (_syncRetryBtn is not null) _syncRetryBtn.Visibility = Visibility.Visible;
    }
}
