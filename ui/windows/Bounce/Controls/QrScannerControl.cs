using Bounce.I18n;
using Bounce.Services;
using Microsoft.UI;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;

namespace Bounce.Controls;

/// <summary>
/// Embedded live camera QR viewfinder (1:1 aspect-preserving) paired directly with
/// a first-class paste-a-code input (used by Onboarding Link Device, Add Contact Scan,
/// and Link Encrypted Device). No intermediate "Open camera" button.
/// </summary>
public sealed class QrScannerControl : StackPanel, IDisposable
{
    private readonly CameraService _camera;
    private readonly Border _previewBox;
    private readonly Image _previewImage;
    private readonly TextBlock _cameraStatus;
    private readonly TextBox _pasteInput;
    private readonly Button _submitBtn;
    private bool _disposed;
    private bool _scanConsumed;

    public event Action<string>? CodeSubmitted;

    public QrScannerControl(DispatcherQueue dispatcher, string submitLabel)
    {
        Spacing = 12;
        _camera = new CameraService(dispatcher);

        _previewImage = new Image
        {
            Stretch = Stretch.Uniform,
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
        };
        _cameraStatus = new TextBlock
        {
            Text = Strings.QrPointAtCode(),
            TextWrapping = TextWrapping.Wrap,
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
            Opacity = 0.75,
            Margin = new Thickness(12),
        };

        var previewGrid = new Grid();
        previewGrid.Children.Add(_previewImage);
        previewGrid.Children.Add(_cameraStatus);

        _previewBox = new Border
        {
            Height = 200,
            MaxWidth = 360,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            CornerRadius = new CornerRadius(10),
            Background = (Brush)Application.Current.Resources["LayerFillColorDefaultBrush"],
            BorderBrush = (Brush)Application.Current.Resources["CardStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(1),
            Child = previewGrid,
        };

        _camera.FrameReady += bmp =>
        {
            if (_disposed) return;
            _previewImage.Source = bmp;
            _cameraStatus.Visibility = Visibility.Collapsed;
        };
        _camera.QrCodeDetected += code =>
        {
            if (_disposed || _scanConsumed) return;
            _scanConsumed = true;
            if (_pasteInput is not null) _pasteInput.Text = code;
            CodeSubmitted?.Invoke(code);
        };

        var pasteHeader = new TextBlock
        {
            Text = Strings.QrPasteInstead(),
            Opacity = 0.8,
            FontSize = 13,
        };

        _pasteInput = new TextBox
        {
            PlaceholderText = Strings.QrPasteLabel(),
            TextWrapping = TextWrapping.Wrap,
            AcceptsReturn = false,
        };

        var btnRow = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8 };
        var pasteBtn = new Button { Content = Strings.QrPasteFromClipboard() };
        pasteBtn.Click += async (_, _) =>
        {
            string clip = await UiHelpers.ReadClipboardTextAsync();
            if (!string.IsNullOrWhiteSpace(clip))
            {
                _pasteInput.Text = clip.Trim();
            }
        };

        _submitBtn = new Button
        {
            Content = submitLabel,
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
        };
        _submitBtn.Click += (_, _) =>
        {
            string val = _pasteInput.Text.Trim();
            if (!string.IsNullOrEmpty(val))
            {
                CodeSubmitted?.Invoke(val);
            }
        };

        btnRow.Children.Add(pasteBtn);
        btnRow.Children.Add(_submitBtn);

        Children.Add(_previewBox);
        Children.Add(pasteHeader);
        Children.Add(_pasteInput);
        Children.Add(btnRow);
    }

    public async void StartCamera()
    {
        _scanConsumed = false;
        string? err = await _camera.StartAsync();
        if (_disposed) return;
        if (!string.IsNullOrEmpty(err))
        {
            _cameraStatus.Visibility = Visibility.Visible;
            _cameraStatus.Text = err == "permission_denied"
                ? Strings.QrPermissionDenied()
                : Strings.QrCameraUnavailable();
        }
    }

    public void StopCamera() => _camera.Stop();

    public void ResetScanLock() => _scanConsumed = false;

    public void SetBusy(bool busy)
    {
        _pasteInput.IsEnabled = !busy;
        _submitBtn.IsEnabled = !busy;
    }

    public void Dispose()
    {
        if (_disposed) return;
        _disposed = true;
        _camera.Dispose();
    }
}
