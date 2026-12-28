using Bounce.Services;
using Bounce.Util;
using Microsoft.UI;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Windows.UI;

namespace Bounce.Controls;

/// <summary>
/// Circular Bounce avatar supporting decoded real photos, canonical cross-client HSV
/// color + initial fallback, Note to Self badge, capped rim-anchored online dot
/// (radius <= 12px), and lower-right circular pencil edit badge for editable hero avatars.
/// </summary>
public sealed class AvatarControl : Grid
{
    private readonly Ellipse _circle;
    private readonly TextBlock _initialText;
    private readonly FontIcon _noteIcon;
    private readonly Ellipse _onlineDot;
    private readonly Border _editBadge;
    private readonly double _size;

    public string CurrentImageId { get; private set; } = string.Empty;
    public bool HasRealPhoto { get; private set; }

    public AvatarControl(double size = 40)
    {
        _size = size;
        Width = size;
        Height = size;

        _circle = new Ellipse
        {
            Width = size,
            Height = size,
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
        };

        _initialText = new TextBlock
        {
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
            Foreground = new SolidColorBrush(Colors.White),
            FontWeight = FontWeights.SemiBold,
            FontSize = Math.Max(12, size * 0.42),
            IsHitTestVisible = false,
        };

        _noteIcon = new FontIcon
        {
            Glyph = "\uE70F", // Edit pencil (matches GTK canonical Note to Self badge)
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
            Foreground = new SolidColorBrush(Colors.White),
            FontSize = Math.Max(14, size * 0.45),
            Visibility = Visibility.Collapsed,
            IsHitTestVisible = false,
        };

        // Online presence dot capped at radius <= 12px (diameter <= 24px) per Section 6.5.
        double dotDiameter = Math.Min(24.0, Math.Max(10.0, size * 0.28));
        double rimInset = size * 0.08;
        _onlineDot = new Ellipse
        {
            Width = dotDiameter,
            Height = dotDiameter,
            Fill = new SolidColorBrush(Color.FromArgb(255, 46, 204, 113)),
            Stroke = new SolidColorBrush(Colors.White),
            StrokeThickness = size >= 100 ? 3 : 2,
            HorizontalAlignment = HorizontalAlignment.Right,
            VerticalAlignment = VerticalAlignment.Bottom,
            Margin = new Thickness(0, 0, size >= 100 ? rimInset : 0, size >= 100 ? rimInset : 0),
            Visibility = Visibility.Collapsed,
            IsHitTestVisible = false,
        };

        // Lower-right circular pencil edit badge for clickable hero avatars (180px).
        double badgeSize = Math.Min(44.0, Math.Max(26.0, size * 0.24));
        _editBadge = new Border
        {
            Width = badgeSize,
            Height = badgeSize,
            CornerRadius = new CornerRadius(badgeSize / 2.0),
            Background = (Brush)Application.Current.Resources["AccentFillColorDefaultBrush"],
            BorderBrush = new SolidColorBrush(Colors.White),
            BorderThickness = new Thickness(2.5),
            HorizontalAlignment = HorizontalAlignment.Right,
            VerticalAlignment = VerticalAlignment.Bottom,
            Margin = new Thickness(0, 0, size >= 100 ? rimInset : 0, size >= 100 ? rimInset : 0),
            Visibility = Visibility.Collapsed,
            IsHitTestVisible = false,
            Child = new FontIcon
            {
                Glyph = "\uE70F", // Edit pencil
                FontSize = badgeSize * 0.44,
                Foreground = new SolidColorBrush(Colors.White),
                HorizontalAlignment = HorizontalAlignment.Center,
                VerticalAlignment = VerticalAlignment.Center,
            },
        };

        Children.Add(_circle);
        Children.Add(_initialText);
        Children.Add(_noteIcon);
        Children.Add(_onlineDot);
        Children.Add(_editBadge);
    }

    public void Update(
        string id,
        string displayName,
        string? imageId,
        ImageCacheService? cache,
        bool isNoteToSelf = false,
        bool isOnline = false,
        bool showEditBadge = false,
        bool allowBlankInitial = false,
        byte[]? rawPreviewBytes = null)
    {
        CurrentImageId = imageId ?? string.Empty;
        HasRealPhoto = false;
        _onlineDot.Visibility = (!isNoteToSelf && isOnline) ? Visibility.Visible : Visibility.Collapsed;
        _editBadge.Visibility = showEditBadge ? Visibility.Visible : Visibility.Collapsed;

        if (isNoteToSelf)
        {
            _circle.Fill = new SolidColorBrush(Color.FromArgb(255, 54, 133, 227));
            _initialText.Visibility = Visibility.Collapsed;
            _noteIcon.Visibility = Visibility.Visible;
            return;
        }

        _noteIcon.Visibility = Visibility.Collapsed;

        if (rawPreviewBytes is { Length: > 0 })
        {
            var bmp = ImageCacheService.DecodeRawBytesToBitmap(rawPreviewBytes, (int)Math.Ceiling(_size * 2));
            if (bmp is not null)
            {
                _circle.Fill = new ImageBrush { ImageSource = bmp, Stretch = Stretch.UniformToFill };
                _initialText.Visibility = Visibility.Collapsed;
                HasRealPhoto = true;
                return;
            }
        }

        if (!string.IsNullOrEmpty(imageId) && cache is not null)
        {
            var bmp = cache.GetOrRequestFileImage(imageId, (int)Math.Ceiling(_size * 2));
            if (bmp is not null)
            {
                _circle.Fill = new ImageBrush { ImageSource = bmp, Stretch = Stretch.UniformToFill };
                _initialText.Visibility = Visibility.Collapsed;
                HasRealPhoto = true;
                return;
            }
        }

        var (r, g, b) = AvatarColor.FromId(id);
        _circle.Fill = new SolidColorBrush(Color.FromArgb(255, r, g, b));
        string initial = allowBlankInitial && string.IsNullOrWhiteSpace(displayName)
            ? string.Empty
            : AvatarColor.Initial(displayName);
        _initialText.Text = initial;
        _initialText.Visibility = string.IsNullOrEmpty(initial) ? Visibility.Collapsed : Visibility.Visible;
    }
}
