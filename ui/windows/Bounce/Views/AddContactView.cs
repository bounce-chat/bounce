using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Services;
using Bounce.State;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;
using Windows.UI;

namespace Bounce.Views;

/// <summary>
/// Section 6.5 Add Contact:
/// - Tab 1: My code (RequestAddUserString -> QR + copyable code + both-online note)
/// - Tab 2: Scan (embedded camera QR + paste input directly on tab -> RequestToAddUser)
/// </summary>
public sealed class AddContactView : Grid, IDisposable
{
    private readonly AppController _ctrl;
    private readonly Image _qrImage;
    private readonly TextBox _codeBox;
    private readonly QrScannerControl _scanner;
    private readonly TextBlock _scanStatus;
    private string _pendingOffer = string.Empty;
    private bool _waitingOnline;

    public event Action? BackRequested;

    public AddContactView(AppController ctrl)
    {
        _ctrl = ctrl;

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
        var title = new TextBlock { Text = Strings.AddContact(), FontSize = 18, FontWeight = FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(backBtn, 0);
        Grid.SetColumn(title, 1);
        header.Children.Add(backBtn);
        header.Children.Add(title);

        // My Code tab
        _qrImage = new Image { Width = 220, Height = 220, Stretch = Stretch.Uniform, HorizontalAlignment = HorizontalAlignment.Center };
        _codeBox = new TextBox
        {
            Header = Strings.AddContactCodeLabel(),
            IsReadOnly = true,
            FontFamily = new FontFamily("Consolas"),
            TextWrapping = TextWrapping.Wrap,
        };
        var copyBtn = new Button { Content = Strings.ActionCopy(), Style = (Style)Application.Current.Resources["AccentButtonStyle"] };
        copyBtn.Click += (_, _) => UiHelpers.CopyToClipboard(_codeBox.Text);

        var myCodePanel = new StackPanel
        {
            MaxWidth = 460,
            Spacing = 12,
            Padding = new Thickness(20),
            HorizontalAlignment = HorizontalAlignment.Center,
            Children =
            {
                new TextBlock { Text = Strings.AddContactShareInstructions(), TextWrapping = TextWrapping.Wrap, Opacity = 0.85 },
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
                new TextBlock { Text = Strings.AddContactBothOnline(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap },
            },
        };

        // Scan tab
        _scanner = new QrScannerControl(DispatcherQueue, Strings.AddContact());
        _scanStatus = new TextBlock { TextWrapping = TextWrapping.Wrap, Visibility = Visibility.Collapsed };
        _scanner.CodeSubmitted += OnOfferSubmitted;

        var scanPanel = new StackPanel
        {
            MaxWidth = 460,
            Spacing = 12,
            Padding = new Thickness(20),
            HorizontalAlignment = HorizontalAlignment.Center,
            Children =
            {
                new TextBlock { Text = Strings.AddContactScanInstructions(), TextWrapping = TextWrapping.Wrap, Opacity = 0.85 },
                _scanner,
                _scanStatus,
                new TextBlock { Text = Strings.AddContactBothOnline(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap },
            },
        };

        var pivot = new Pivot();
        pivot.Items.Add(new PivotItem { Header = Strings.AddContactTabMyCode(), Content = new ScrollViewer { Content = myCodePanel } });
        pivot.Items.Add(new PivotItem { Header = Strings.AddContactTabScan(), Content = new ScrollViewer { Content = scanPanel } });
        pivot.SelectionChanged += (_, _) =>
        {
            if (pivot.SelectedIndex == 1) _scanner.StartCamera();
            else _scanner.StopCamera();
        };

        Grid.SetRow(header, 0);
        Grid.SetRow(pivot, 1);
        Children.Add(header);
        Children.Add(pivot);

        RequestCode();
    }

    private void RequestCode()
    {
        string aid = _ctrl.RegisterAddUserString(val =>
        {
            _codeBox.Text = val;
            var bmp = ImageCacheService.CreateQrBitmap(val, 256);
            if (bmp is not null) _qrImage.Source = bmp;
        });
        NativeEngine.Command("RequestAddUserString", new { ActionID = aid });
    }

    private void OnOfferSubmitted(string offer)
    {
        _pendingOffer = offer.Trim();
        if (string.IsNullOrEmpty(_pendingOffer)) return;
        if (_ctrl.Store.NetworkOnline)
        {
            SendAddUserRequest();
        }
        else
        {
            _waitingOnline = true;
            _scanStatus.Text = Strings.OnboardingSyncWaitingNetwork();
            _scanStatus.ClearValue(TextBlock.ForegroundProperty);
            _scanStatus.Visibility = Visibility.Visible;
            _scanner.SetBusy(true);
        }
    }

    private void SendAddUserRequest()
    {
        _scanner.SetBusy(true);
        _scanStatus.Text = Strings.AddContactSending();
        _scanStatus.ClearValue(TextBlock.ForegroundProperty);
        _scanStatus.Visibility = Visibility.Visible;

        string aid = _ctrl.RegisterAction(res =>
        {
            _scanner.SetBusy(false);
            if (!res.OK)
            {
                _scanner.ResetScanLock();
                _scanStatus.Text = Strings.AddContactFailed(res.Error);
                _scanStatus.Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50));
            }
            else
            {
                _scanStatus.Text = Strings.AddContactWaitingResponse();
            }
        });
        NativeEngine.Command("RequestToAddUser", new { Offer = _pendingOffer, ActionID = aid });
    }

    public void OnStoreUpdated(StoreChanges changes)
    {
        if (_waitingOnline && _ctrl.Store.NetworkOnline && !string.IsNullOrEmpty(_pendingOffer))
        {
            _waitingOnline = false;
            SendAddUserRequest();
        }
        foreach (var (type, _) in changes.PairingSignals)
        {
            if (type == "AddUserRequestRejected")
            {
                _scanner.SetBusy(false);
                _scanner.ResetScanLock();
                _scanStatus.Text = Strings.AddContactRejected();
                _scanStatus.Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50));
                _scanStatus.Visibility = Visibility.Visible;
            }
        }
    }

    public void Dispose() => _scanner.Dispose();
}
