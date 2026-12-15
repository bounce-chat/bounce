using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.Util;
using Microsoft.UI;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Documents;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Media.Imaging;
using Windows.ApplicationModel.DataTransfer;
using Windows.Storage.Pickers;
using Windows.System;
using Windows.UI;
using WinRT.Interop;

namespace Bounce.Controls;

public static class UiHelpers
{
    public static Uri BundledAssetUri(string relativePath)
    {
        string full = Path.Combine(AppContext.BaseDirectory, "Assets", relativePath.Replace('/', Path.DirectorySeparatorChar));
        return new Uri(full);
    }

    public static BitmapImage LoadBundledIcon(string relativePath) => new(BundledAssetUri(relativePath));

    public static bool IsDarkTheme(FrameworkElement? el)
    {
        if (el is not null)
        {
            return el.ActualTheme == ElementTheme.Dark;
        }
        return Application.Current.RequestedTheme == ApplicationTheme.Dark;
    }

    public static void CopyToClipboard(string text, bool sensitive = false)
    {
        if (string.IsNullOrEmpty(text)) return;
        try
        {
            var dp = new DataPackage();
            dp.SetText(text);
            if (sensitive)
            {
                Clipboard.SetContentWithOptions(dp, new ClipboardContentOptions
                {
                    IsAllowedInHistory = false,
                    IsRoamable = false,
                });
            }
            else
            {
                Clipboard.SetContent(dp);
            }
            Clipboard.Flush();
        }
        catch
        {
        }
    }

    public static async Task<string> ReadClipboardTextAsync()
    {
        try
        {
            var view = Clipboard.GetContent();
            if (view.Contains(StandardDataFormats.Text))
            {
                return await view.GetTextAsync();
            }
        }
        catch
        {
        }
        return string.Empty;
    }

    public static async Task<string?> PickImageFileAsync(nint hwnd)
    {
        var picker = new FileOpenPicker();
        InitializeWithWindow.Initialize(picker, hwnd);
        picker.ViewMode = PickerViewMode.Thumbnail;
        picker.SuggestedStartLocation = PickerLocationId.PicturesLibrary;
        picker.FileTypeFilter.Add(".png");
        picker.FileTypeFilter.Add(".jpg");
        picker.FileTypeFilter.Add(".jpeg");
        picker.FileTypeFilter.Add(".gif");
        picker.FileTypeFilter.Add(".webp");
        var file = await picker.PickSingleFileAsync();
        return file?.Path;
    }

    public static async Task<IReadOnlyList<string>> PickMultipleFilesAsync(nint hwnd)
    {
        var picker = new FileOpenPicker();
        InitializeWithWindow.Initialize(picker, hwnd);
        picker.SuggestedStartLocation = PickerLocationId.DocumentsLibrary;
        picker.FileTypeFilter.Add("*");
        var files = await picker.PickMultipleFilesAsync();
        if (files is null || files.Count == 0) return [];
        return files.Select(f => f.Path).Where(p => !string.IsNullOrEmpty(p)).ToList();
    }

    public static async Task<string?> PickSaveFileAsync(nint hwnd, string suggestedName)
    {
        string safe = DateFormatting.SanitizeFilename(suggestedName);
        string ext = Path.GetExtension(safe);
        if (string.IsNullOrEmpty(ext)) ext = ".bin";
        var picker = new FileSavePicker();
        InitializeWithWindow.Initialize(picker, hwnd);
        picker.SuggestedStartLocation = PickerLocationId.Downloads;
        picker.SuggestedFileName = Path.GetFileNameWithoutExtension(safe);
        picker.FileTypeChoices.Add(ext.TrimStart('.').ToUpperInvariant(), [ext]);
        var file = await picker.PickSaveFileAsync();
        return file?.Path;
    }

    public static async Task<(byte[]? Bytes, string Error)> ReadAndValidateAvatarAsync(string filePath)
    {
        return await Task.Run(() =>
        {
            try
            {
                var info = new FileInfo(filePath);
                if (!info.Exists || info.Length == 0) return ((byte[]?)null, Strings.ConvInvalidImage());
                if (info.Length > EngineConstants.EmbeddedFileLimit) return (null, Strings.ConvImageTooLarge());
                byte[] data = File.ReadAllBytes(filePath);
                var (decoded, err) = NativeEngine.DecodeImageBgra(data, 512);
                if (!string.IsNullOrEmpty(err) || decoded is null) return (null, Strings.ConvInvalidImage());
                return (data, string.Empty);
            }
            catch
            {
                return (null, Strings.ConvInvalidImage());
            }
        });
    }

    public static RichTextBlock BuildLinkifiedTextBlock(string text, double fontSize = 14, Brush? foreground = null, bool isTextSelectionEnabled = true)
    {
        var rtb = new RichTextBlock
        {
            TextWrapping = TextWrapping.Wrap,
            IsTextSelectionEnabled = isTextSelectionEnabled,
            FontSize = fontSize,
        };
        if (foreground is not null) rtb.Foreground = foreground;

        var p = new Paragraph();
        foreach (var seg in Linkifier.Parse(text))
        {
            if (seg.Href is null)
            {
                p.Inlines.Add(new Run { Text = seg.Text });
            }
            else
            {
                string href = seg.Href;
                var link = new Hyperlink();
                link.Inlines.Add(new Run { Text = seg.Text });
                link.Click += async (_, _) =>
                {
                    if (Linkifier.IsAllowedExternalUrl(href) && Uri.TryCreate(href, UriKind.Absolute, out Uri? uri))
                    {
                        try { await Launcher.LaunchUriAsync(uri); } catch { }
                    }
                };
                p.Inlines.Add(link);
            }
        }
        rtb.Blocks.Add(p);
        return rtb;
    }

    public static TextBlock EllipsizedText(string text, double fontSize = 14, bool bold = false, Brush? foreground = null)
    {
        var tb = new TextBlock
        {
            Text = text,
            FontSize = fontSize,
            FontWeight = bold ? FontWeights.SemiBold : FontWeights.Normal,
            TextTrimming = TextTrimming.CharacterEllipsis,
            TextWrapping = TextWrapping.NoWrap,
            MaxLines = 1,
        };
        if (foreground is not null) tb.Foreground = foreground;
        return tb;
    }

    public static Button MakeBorderlessIconButton(string glyph, string tooltip, double fontSize = 16)
    {
        var btn = new Button
        {
            Content = new FontIcon { Glyph = glyph, FontSize = fontSize },
            Background = new SolidColorBrush(Colors.Transparent),
            BorderThickness = new Thickness(0),
            Padding = new Thickness(8, 6, 8, 6),
        };
        ToolTipService.SetToolTip(btn, tooltip);
        Microsoft.UI.Xaml.Automation.AutomationProperties.SetName(btn, tooltip);
        return btn;
    }

    public static Border MakeDivider() => new()
    {
        Height = 1,
        HorizontalAlignment = HorizontalAlignment.Stretch,
        Margin = new Thickness(0, 12, 0, 12),
        Background = (Brush)Application.Current.Resources["DividerStrokeColorDefaultBrush"],
    };

    public static SolidColorBrush BrushFromRgb(byte r, byte g, byte b, byte a = 255) =>
        new(Color.FromArgb(a, r, g, b));

    /// <summary>
    /// Converts a Regional Indicator flag emoji (e.g. 🇺🇸) into its lowercase
    /// two-letter ISO 3166-1 alpha-2 code (e.g. "us") for bundled flag PNG lookup.
    /// </summary>
    public static string FlagEmojiToCountryCode(string flagEmoji)
    {
        if (string.IsNullOrWhiteSpace(flagEmoji)) return string.Empty;
        Span<char> chars = stackalloc char[2];
        int n = 0;
        foreach (var rune in flagEmoji.EnumerateRunes())
        {
            if (rune.Value is >= 0x1F1E6 and <= 0x1F1FF && n < 2)
            {
                chars[n++] = (char)('a' + (rune.Value - 0x1F1E6));
            }
        }
        return n == 2 ? new string(chars) : string.Empty;
    }

    public static ComboBox BuildLanguageComboBox(string header, Action<string> onLocaleSelected)
    {
        var combo = new ComboBox
        {
            Header = header,
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        int selIdx = 0;
        for (int i = 0; i < Strings.AvailableLocales.Count; i++)
        {
            var loc = Strings.AvailableLocales[i];
            string cc = FlagEmojiToCountryCode(loc.Flag);
            string flagPath = Path.Combine(AppContext.BaseDirectory, "Assets", "Flags", $"{cc}.png");

            var row = new StackPanel
            {
                Orientation = Orientation.Horizontal,
                Spacing = 8,
                VerticalAlignment = VerticalAlignment.Center,
            };
            if (!string.IsNullOrEmpty(cc) && File.Exists(flagPath))
            {
                row.Children.Add(new Border
                {
                    Width = 22,
                    Height = 16,
                    CornerRadius = new CornerRadius(2),
                    BorderBrush = new SolidColorBrush(Color.FromArgb(40, 128, 128, 128)),
                    BorderThickness = new Thickness(0.5),
                    VerticalAlignment = VerticalAlignment.Center,
                    Child = new Image
                    {
                        Source = new BitmapImage(new Uri(flagPath)),
                        Stretch = Stretch.UniformToFill,
                    },
                });
            }
            else if (!string.IsNullOrEmpty(loc.Flag))
            {
                row.Children.Add(new TextBlock { Text = loc.Flag, VerticalAlignment = VerticalAlignment.Center });
            }
            row.Children.Add(new TextBlock { Text = loc.Name, VerticalAlignment = VerticalAlignment.Center });

            combo.Items.Add(new ComboBoxItem { Content = row, Tag = loc.Tag });
            if (string.Equals(loc.Tag, Strings.CurrentLocale, StringComparison.OrdinalIgnoreCase)) selIdx = i;
        }
        combo.SelectedIndex = selIdx;
        combo.SelectionChanged += (_, _) =>
        {
            if (combo.SelectedItem is ComboBoxItem ci && ci.Tag is string tag &&
                !string.Equals(tag, Strings.CurrentLocale, StringComparison.OrdinalIgnoreCase))
            {
                onLocaleSelected(tag);
            }
        };
        return combo;
    }

    public static Grid BuildCenteredTabView(
        string tab1Label,
        UIElement tab1Content,
        string tab2Label,
        UIElement tab2Content,
        Action<int> onTabChanged)
    {
        var tab1 = new SelectorBarItem { Text = tab1Label, IsSelected = true };
        var tab2 = new SelectorBarItem { Text = tab2Label };
        var bar = new SelectorBar
        {
            HorizontalAlignment = HorizontalAlignment.Center,
            Margin = new Thickness(0, 10, 0, 4),
            Items = { tab1, tab2 },
            SelectedItem = tab1,
        };

        var pane1 = new ScrollViewer { Content = tab1Content, Visibility = Visibility.Visible };
        var pane2 = new ScrollViewer { Content = tab2Content, Visibility = Visibility.Collapsed };

        bar.SelectionChanged += (_, _) =>
        {
            int idx = ReferenceEquals(bar.SelectedItem, tab2) ? 1 : 0;
            pane1.Visibility = idx == 0 ? Visibility.Visible : Visibility.Collapsed;
            pane2.Visibility = idx == 1 ? Visibility.Visible : Visibility.Collapsed;
            onTabChanged(idx);
        };

        var container = new Grid();
        container.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        container.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        Grid.SetRow(bar, 0);
        Grid.SetRow(pane1, 1);
        Grid.SetRow(pane2, 1);
        container.Children.Add(bar);
        container.Children.Add(pane1);
        container.Children.Add(pane2);
        return container;
    }
}
