using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Overlays;
using Bounce.Services;
using Bounce.State;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;
using Windows.UI;

namespace Bounce.Views;

/// <summary>
/// Section 6.7 Link a Device:
/// - Standard tab: RequestSyncString -> QR + copyable code + NewSyncDeviceAdded confirmation
/// - Encrypted tab: explainer + embedded QrScannerControl -> RequestToManageEncryptedDevice
/// </summary>
public sealed class LinkDeviceView : Grid, IDisposable
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly Image _qrImage;
    private readonly TextBox _codeBox;
    private readonly QrScannerControl _scanner;
    private readonly TextBlock _encStatus;

    public event Action? BackRequested;

    public LinkDeviceView(AppController ctrl, OverlayHost overlays)
    {
        _ctrl = ctrl;
        _overlays = overlays;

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
        var title = new TextBlock { Text = Strings.DevicesLinkTitle(), FontSize = 18, FontWeight = FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(backBtn, 0);
        Grid.SetColumn(title, 1);
        header.Children.Add(backBtn);
        header.Children.Add(title);

        // Standard tab
        _qrImage = new Image { Width = 220, Height = 220, Stretch = Stretch.Uniform, HorizontalAlignment = HorizontalAlignment.Center };
        _codeBox = new TextBox
        {
            Header = Strings.DevicesLinkCodeLabel(),
            IsReadOnly = true,
            FontFamily = new FontFamily("Consolas"),
            TextWrapping = TextWrapping.Wrap,
        };
        var copyBtn = new Button { Content = Strings.ActionCopy(), Style = (Style)Application.Current.Resources["AccentButtonStyle"] };
        copyBtn.Click += (_, _) => UiHelpers.CopyToClipboard(_codeBox.Text, sensitive: true);

        var stdPanel = new StackPanel
        {
            MaxWidth = 460,
            Spacing = 12,
            Padding = new Thickness(20),
            HorizontalAlignment = HorizontalAlignment.Center,
            Children =
            {
                new TextBlock { Text = Strings.DevicesLinkInstructions(), TextWrapping = TextWrapping.Wrap, Opacity = 0.85 },
                new Border
                {
                    CornerRadius = new CornerRadius(12),
                    Padding = new Thickness(12),
                    Background = new SolidColorBrush(Microsoft.UI.Colors.White),
                    HorizontalAlignment = HorizontalAlignment.Center,
                    Child = _qrImage,
                },
                _codeBox,
                copyBtn,
            },
        };

        // Encrypted tab
        _scanner = new QrScannerControl(DispatcherQueue, Strings.LinkDevice());
        _encStatus = new TextBlock { TextWrapping = TextWrapping.Wrap, Visibility = Visibility.Collapsed };
        _scanner.CodeSubmitted += OnEncryptedCodeSubmitted;

        var encPanel = new StackPanel
        {
            MaxWidth = 460,
            Spacing = 12,
            Padding = new Thickness(20),
            HorizontalAlignment = HorizontalAlignment.Center,
            Children =
            {
                new TextBlock { Text = Strings.DevicesEncryptedExplainer(), TextWrapping = TextWrapping.Wrap, Opacity = 0.85 },
                _scanner,
                _encStatus,
            },
        };

        var pivot = new Pivot();
        pivot.Items.Add(new PivotItem { Header = Strings.DevicesLinkTabStandard(), Content = new ScrollViewer { Content = stdPanel } });
        pivot.Items.Add(new PivotItem { Header = Strings.DevicesLinkTabEncrypted(), Content = new ScrollViewer { Content = encPanel } });
        pivot.SelectionChanged += (_, _) =>
        {
            if (pivot.SelectedIndex == 1) _scanner.StartCamera();
            else _scanner.StopCamera();
        };

        Grid.SetRow(header, 0);
        Grid.SetRow(pivot, 1);
        Children.Add(header);
        Children.Add(pivot);

        RequestSyncCode();
    }

    private void RequestSyncCode()
    {
        string aid = _ctrl.RegisterSyncString(val =>
        {
            _codeBox.Text = val;
            var bmp = ImageCacheService.CreateQrBitmap(val, 256);
            if (bmp is not null) _qrImage.Source = bmp;
        });
        NativeEngine.Command("RequestSyncString", new { ActionID = aid });
    }

    private void OnEncryptedCodeSubmitted(string code)
    {
        _scanner.SetBusy(true);
        _encStatus.Text = Strings.DevicesEncryptedSending();
        _encStatus.ClearValue(TextBlock.ForegroundProperty);
        _encStatus.Visibility = Visibility.Visible;

        string aid = _ctrl.RegisterAction(res =>
        {
            _scanner.SetBusy(false);
            if (!res.OK)
            {
                _scanner.ResetScanLock();
                _encStatus.Text = string.IsNullOrEmpty(res.Error) ? Strings.DevicesEncryptedFailed() : res.Error;
                _encStatus.Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50));
            }
        });
        NativeEngine.Command("RequestToManageEncryptedDevice", new { Data = code.Trim(), ActionID = aid });
    }

    public async void OnStoreUpdated(StoreChanges changes)
    {
        foreach (var (type, _) in changes.PairingSignals)
        {
            if (type == "NewSyncDeviceAdded")
            {
                await _overlays.ShowAlertAsync(Strings.DevicesAddedTitle(), Strings.DevicesAdded());
                BackRequested?.Invoke();
                return;
            }
            if (type == "EncryptedDeviceAdded")
            {
                _scanner.SetBusy(false);
                await _overlays.ShowAlertAsync(Strings.DevicesAddedTitle(), Strings.DevicesAdded());
                BackRequested?.Invoke();
                return;
            }
            if (type == "EncryptedDeviceRejected")
            {
                _scanner.SetBusy(false);
                _scanner.ResetScanLock();
                _encStatus.Text = Strings.DevicesEncryptedFailed();
                _encStatus.Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50));
                _encStatus.Visibility = Visibility.Visible;
            }
        }
    }

    public void Dispose() => _scanner.Dispose();
}
