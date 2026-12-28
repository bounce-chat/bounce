using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.Services;
using Bounce.Util;
using Microsoft.UI;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Media.Imaging;
using Windows.Media.Core;
using Windows.Media.Playback;
using Windows.System;
using Windows.UI;

namespace Bounce.Overlays;

public sealed record ImageViewerItem(string FileId, string? FileName, string? BlurHash, int Width, int Height);

/// <summary>
/// Single-window in-app modal/overlay host (Section 1.5 & 6.4).
/// Stacks confirmations, pickers, security dialogs, Expanded Message, Image Viewer,
/// Video Player (zero temp files via BounceBlobStream), Group Member Quick Card,
/// Edit Device, and Unmanageable Encrypted Device modals strictly inside MainWindow.
/// </summary>
public sealed class OverlayHost : Grid
{
    private readonly List<OverlayEntry> _stack = [];
    private readonly Dictionary<string, OverlayEntry> _tagged = new(StringComparer.OrdinalIgnoreCase);

    private sealed class OverlayEntry
    {
        public required Grid Root { get; init; }
        public bool Dismissible { get; init; }
        public Action? OnEscape { get; init; }
        public Action? OnDismiss { get; init; }
        public string? Tag { get; init; }
    }

    public bool HasActiveOverlay => _stack.Count > 0;

    public OverlayHost()
    {
        HorizontalAlignment = HorizontalAlignment.Stretch;
        VerticalAlignment = VerticalAlignment.Stretch;
        Visibility = Visibility.Collapsed;
    }

    public bool HandleEscape()
    {
        if (_stack.Count == 0) return false;
        var top = _stack[^1];
        if (top.OnEscape is not null)
        {
            top.OnEscape();
            return true;
        }
        if (top.Dismissible)
        {
            Pop(top);
            return true;
        }
        return true; // Swallow Escape on non-dismissible modal (e.g. Your Recovery Code).
    }

    public void DismissByTag(string tag)
    {
        if (_tagged.TryGetValue(tag, out var entry))
        {
            Pop(entry);
        }
    }

    public bool HasTag(string tag) => _tagged.ContainsKey(tag);

    private OverlayEntry Push(UIElement content, bool dismissible = true, bool fullScreen = false, Action? onEscape = null, Action? onDismiss = null, string? tag = null)
    {
        var backdrop = new Grid
        {
            Background = new SolidColorBrush(Color.FromArgb(fullScreen ? (byte)235 : (byte)140, 0, 0, 0)),
            HorizontalAlignment = HorizontalAlignment.Stretch,
            VerticalAlignment = VerticalAlignment.Stretch,
        };

        OverlayEntry? entry = null;
        if (dismissible && !fullScreen)
        {
            backdrop.Tapped += (s, e) =>
            {
                if (ReferenceEquals(e.OriginalSource, backdrop) && entry is not null)
                {
                    Pop(entry);
                }
            };
        }

        if (fullScreen)
        {
            backdrop.Children.Add(content);
        }
        else
        {
            var card = new Border
            {
                MaxWidth = 520,
                MinWidth = 340,
                MaxHeight = 680,
                Margin = new Thickness(24),
                Padding = new Thickness(22),
                CornerRadius = new CornerRadius(12),
                Background = (Brush)Application.Current.Resources["ContentDialogBackground"],
                BorderBrush = (Brush)Application.Current.Resources["SurfaceStrokeColorDefaultBrush"],
                BorderThickness = new Thickness(1),
                HorizontalAlignment = HorizontalAlignment.Center,
                VerticalAlignment = VerticalAlignment.Center,
                Child = content,
            };
            backdrop.Children.Add(card);
        }

        entry = new OverlayEntry
        {
            Root = backdrop,
            Dismissible = dismissible,
            OnEscape = onEscape,
            OnDismiss = onDismiss,
            Tag = tag,
        };
        _stack.Add(entry);
        if (!string.IsNullOrEmpty(tag)) _tagged[tag] = entry;
        Children.Add(backdrop);
        Visibility = Visibility.Visible;
        return entry;
    }

    private void Pop(OverlayEntry entry)
    {
        if (!_stack.Remove(entry)) return;
        if (!string.IsNullOrEmpty(entry.Tag)) _tagged.Remove(entry.Tag);
        Children.Remove(entry.Root);
        entry.OnDismiss?.Invoke();
        if (_stack.Count == 0) Visibility = Visibility.Collapsed;
    }

    // --- Standard dialogs ---

    public Task<(bool Confirmed, bool Checked)> ShowConfirmAsync(
        string title,
        string body,
        string confirmLabel,
        bool destructive = false,
        string? checkboxLabel = null)
    {
        var tcs = new TaskCompletionSource<(bool, bool)>();
        CheckBox? cb = null;
        OverlayEntry? entry = null;

        var panel = new StackPanel { Spacing = 14 };
        panel.Children.Add(new TextBlock
        {
            Text = title,
            FontSize = 18,
            FontWeight = FontWeights.SemiBold,
            TextWrapping = TextWrapping.Wrap,
        });
        panel.Children.Add(new TextBlock
        {
            Text = body,
            TextWrapping = TextWrapping.Wrap,
            Opacity = 0.85,
        });
        if (!string.IsNullOrEmpty(checkboxLabel))
        {
            cb = new CheckBox { Content = checkboxLabel };
            panel.Children.Add(cb);
        }

        var buttons = new StackPanel
        {
            Orientation = Orientation.Horizontal,
            HorizontalAlignment = HorizontalAlignment.Right,
            Spacing = 8,
            Margin = new Thickness(0, 6, 0, 0),
        };
        var cancelBtn = new Button { Content = Strings.ActionCancel() };
        var okBtn = new Button { Content = confirmLabel };
        if (destructive)
        {
            okBtn.Background = new SolidColorBrush(Color.FromArgb(255, 196, 43, 28));
            okBtn.Foreground = new SolidColorBrush(Colors.White);
        }
        else
        {
            okBtn.Style = (Style)Application.Current.Resources["AccentButtonStyle"];
        }

        cancelBtn.Click += (_, _) =>
        {
            tcs.TrySetResult((false, false));
            if (entry is not null) Pop(entry);
        };
        okBtn.Click += (_, _) =>
        {
            bool ch = cb?.IsChecked == true;
            tcs.TrySetResult((true, ch));
            if (entry is not null) Pop(entry);
        };

        buttons.Children.Add(cancelBtn);
        buttons.Children.Add(okBtn);
        panel.Children.Add(buttons);

        entry = Push(panel, dismissible: true, onDismiss: () => tcs.TrySetResult((false, false)));
        return tcs.Task;
    }

    public Task ShowAlertAsync(string title, string body)
    {
        var tcs = new TaskCompletionSource();
        OverlayEntry? entry = null;

        var panel = new StackPanel { Spacing = 14 };
        panel.Children.Add(new TextBlock { Text = title, FontSize = 18, FontWeight = FontWeights.SemiBold, TextWrapping = TextWrapping.Wrap });
        panel.Children.Add(new TextBlock { Text = body, TextWrapping = TextWrapping.Wrap, Opacity = 0.85 });

        var okBtn = new Button
        {
            Content = Strings.ActionOk(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            HorizontalAlignment = HorizontalAlignment.Right,
        };
        okBtn.Click += (_, _) => { tcs.TrySetResult(); if (entry is not null) Pop(entry); };
        panel.Children.Add(okBtn);

        entry = Push(panel, dismissible: true, onDismiss: () => tcs.TrySetResult());
        return tcs.Task;
    }

    public Task<int> ShowPickerAsync(string title, IReadOnlyList<string> labels, int selectedIndex = -1)
    {
        var tcs = new TaskCompletionSource<int>();
        OverlayEntry? entry = null;

        var panel = new StackPanel { Spacing = 8 };
        panel.Children.Add(new TextBlock { Text = title, FontSize = 18, FontWeight = FontWeights.SemiBold, Margin = new Thickness(0, 0, 0, 6) });

        for (int i = 0; i < labels.Count; i++)
        {
            int idx = i;
            var btn = new Button
            {
                Content = labels[i],
                HorizontalAlignment = HorizontalAlignment.Stretch,
                HorizontalContentAlignment = HorizontalAlignment.Left,
                Padding = new Thickness(12, 8, 12, 8),
            };
            if (idx == selectedIndex)
            {
                btn.Style = (Style)Application.Current.Resources["AccentButtonStyle"];
            }
            btn.Click += (_, _) =>
            {
                tcs.TrySetResult(idx);
                if (entry is not null) Pop(entry);
            };
            panel.Children.Add(btn);
        }

        var cancel = new Button { Content = Strings.ActionCancel(), HorizontalAlignment = HorizontalAlignment.Right, Margin = new Thickness(0, 8, 0, 0) };
        cancel.Click += (_, _) => { tcs.TrySetResult(-1); if (entry is not null) Pop(entry); };
        panel.Children.Add(cancel);

        entry = Push(panel, dismissible: true, onDismiss: () => tcs.TrySetResult(-1));
        return tcs.Task;
    }

    // --- Expanded Message Overlay (Section 6.4 — clamped + WORD_CHAR wrap) ---

    public void ShowExpandedMessage(string senderName, long timestamp, string fullText)
    {
        OverlayEntry? entry = null;
        var root = new Grid { RowSpacing = 12, MaxWidth = 500 };
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });

        var header = new StackPanel { Spacing = 2 };
        header.Children.Add(UiHelpers.EllipsizedText(
            string.IsNullOrEmpty(senderName) ? Strings.ReadmoreUnknownSender() : senderName,
            fontSize: 16, bold: true));
        header.Children.Add(new TextBlock
        {
            Text = DateFormatting.FormatFullTimestamp(timestamp),
            FontSize = 12,
            Opacity = 0.65,
        });

        var rtb = UiHelpers.BuildLinkifiedTextBlock(fullText, fontSize: 14);
        rtb.TextWrapping = TextWrapping.Wrap;
        rtb.MaxWidth = 460;

        var scroll = new ScrollViewer
        {
            MaxHeight = 460,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
            HorizontalScrollMode = ScrollMode.Disabled,
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            Content = rtb,
        };

        var btnRow = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, Spacing = 8 };
        var copyBtn = new Button { Content = Strings.ActionCopy() };
        copyBtn.Click += (_, _) => UiHelpers.CopyToClipboard(fullText);
        var closeBtn = new Button { Content = Strings.ActionClose(), Style = (Style)Application.Current.Resources["AccentButtonStyle"] };
        closeBtn.Click += (_, _) => { if (entry is not null) Pop(entry); };
        btnRow.Children.Add(copyBtn);
        btnRow.Children.Add(closeBtn);

        Grid.SetRow(header, 0);
        Grid.SetRow(scroll, 1);
        Grid.SetRow(btnRow, 2);
        root.Children.Add(header);
        root.Children.Add(scroll);
        root.Children.Add(btnRow);

        entry = Push(root, dismissible: true);
    }

    // --- Full-Window Image Viewer (Section 6.4) ---

    public void ShowImageViewer(IReadOnlyList<ImageViewerItem> items, int startIndex, ImageCacheService images, nint hwnd)
    {
        if (items.Count == 0) return;
        int index = Math.Clamp(startIndex, 0, items.Count - 1);
        OverlayEntry? entry = null;

        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });

        var countLabel = new TextBlock
        {
            Foreground = new SolidColorBrush(Colors.White),
            VerticalAlignment = VerticalAlignment.Center,
            FontSize = 14,
            FontWeight = FontWeights.SemiBold,
        };

        var saveBtn = new Button { Content = Strings.ActionSave() };
        var closeBtn = new Button { Content = Strings.ActionClose() };
        closeBtn.Click += (_, _) => { if (entry is not null) Pop(entry); };

        var topBar = new Grid
        {
            Padding = new Thickness(16, 12, 16, 12),
            Background = new SolidColorBrush(Color.FromArgb(160, 0, 0, 0)),
        };
        topBar.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        topBar.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        topBar.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        topBar.ColumnSpacing = 8;
        Grid.SetColumn(countLabel, 0);
        Grid.SetColumn(saveBtn, 1);
        Grid.SetColumn(closeBtn, 2);
        topBar.Children.Add(countLabel);
        topBar.Children.Add(saveBtn);
        topBar.Children.Add(closeBtn);

        var img = new Image { Stretch = Stretch.Uniform };
        var zoomScroll = new ScrollViewer
        {
            ZoomMode = ZoomMode.Enabled,
            MinZoomFactor = 1.0f,
            MaxZoomFactor = 6.0f,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Auto,
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            Content = img,
        };
        zoomScroll.DoubleTapped += (_, _) =>
        {
            float target = zoomScroll.ZoomFactor > 1.2f ? 1.0f : 2.5f;
            zoomScroll.ChangeView(null, null, target);
        };

        var prevBtn = new Button
        {
            Content = new FontIcon { Glyph = "\uE76B" },
            HorizontalAlignment = HorizontalAlignment.Left,
            VerticalAlignment = VerticalAlignment.Center,
            Margin = new Thickness(16),
            Visibility = items.Count > 1 ? Visibility.Visible : Visibility.Collapsed,
        };
        var nextBtn = new Button
        {
            Content = new FontIcon { Glyph = "\uE76C" },
            HorizontalAlignment = HorizontalAlignment.Right,
            VerticalAlignment = VerticalAlignment.Center,
            Margin = new Thickness(16),
            Visibility = items.Count > 1 ? Visibility.Visible : Visibility.Collapsed,
        };

        void LoadCurrent()
        {
            var cur = items[index];
            countLabel.Text = items.Count > 1 ? Strings.ConvPhotoCount(index + 1, items.Count) : (cur.FileName ?? Strings.ConvPhoto());
            zoomScroll.ChangeView(0, 0, 1.0f, true);

            if (!string.IsNullOrEmpty(cur.BlurHash))
            {
                img.Source = images.GetOrCreateBlurHash(cur.BlurHash, 32, 32);
            }
            var full = images.GetOrRequestFileImage(cur.FileId, 0);
            if (full is not null) img.Source = full;
        }

        void OnImageReady(string fid)
        {
            if (string.Equals(fid, items[index].FileId, StringComparison.OrdinalIgnoreCase))
            {
                var full = images.GetOrRequestFileImage(fid, 0);
                if (full is not null) img.Source = full;
            }
        }
        images.ImageReady += OnImageReady;

        prevBtn.Click += (_, _) => { index = (index - 1 + items.Count) % items.Count; LoadCurrent(); };
        nextBtn.Click += (_, _) => { index = (index + 1) % items.Count; LoadCurrent(); };

        saveBtn.Click += async (_, _) =>
        {
            var cur = items[index];
            var (data, err) = await Task.Run(() => NativeEngine.GetFileData(cur.FileId));
            if (!string.IsNullOrEmpty(err) || data is null || data.Length == 0)
            {
                await ShowAlertAsync(Strings.ConvSaveFailed(), err);
                return;
            }
            string suggested = !string.IsNullOrWhiteSpace(cur.FileName)
                ? cur.FileName
                : "photo" + NativeEngine.DetectImageExt(data);
            if (string.IsNullOrEmpty(Path.GetExtension(suggested)))
            {
                suggested += NativeEngine.DetectImageExt(data);
            }
            string? dest = await UiHelpers.PickSaveFileAsync(hwnd, suggested);
            if (string.IsNullOrEmpty(dest)) return;
            try
            {
                await File.WriteAllBytesAsync(dest, data);
            }
            catch (Exception ex)
            {
                await ShowAlertAsync(Strings.ConvSaveFailed(), ex.Message);
            }
        };

        var bodyGrid = new Grid();
        bodyGrid.Children.Add(zoomScroll);
        bodyGrid.Children.Add(prevBtn);
        bodyGrid.Children.Add(nextBtn);

        Grid.SetRow(topBar, 0);
        Grid.SetRow(bodyGrid, 1);
        root.Children.Add(topBar);
        root.Children.Add(bodyGrid);

        LoadCurrent();
        entry = Push(root, dismissible: true, fullScreen: true, onDismiss: () => images.ImageReady -= OnImageReady);
    }

    // --- Full-Window Video Player via BounceBlobStream (zero plaintext temp files) ---

    public void ShowVideoPlayer(string fileId, string fileName, nint hwnd, Action<bool>? onToggleWindowFullscreen)
    {
        OverlayEntry? entry = null;
        BounceBlobStream? blobStream = null;
        MediaPlayer? player = null;
        bool isFullscreen = false;

        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });

        var titleText = UiHelpers.EllipsizedText(
            string.IsNullOrWhiteSpace(fileName) ? Strings.VideoUntitled() : fileName,
            fontSize: 15, bold: true, foreground: new SolidColorBrush(Colors.White));
        titleText.VerticalAlignment = VerticalAlignment.Center;

        var fsBtn = new Button { Content = Strings.VideoFullscreen() };
        var saveBtn = new Button { Content = Strings.VideoSave() };
        var closeBtn = new Button { Content = Strings.VideoClose() };

        var topBar = new Grid
        {
            Padding = new Thickness(16, 10, 16, 10),
            Background = new SolidColorBrush(Color.FromArgb(180, 0, 0, 0)),
            ColumnSpacing = 8,
        };
        topBar.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        topBar.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        topBar.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        topBar.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        Grid.SetColumn(titleText, 0);
        Grid.SetColumn(fsBtn, 1);
        Grid.SetColumn(saveBtn, 2);
        Grid.SetColumn(closeBtn, 3);
        topBar.Children.Add(titleText);
        topBar.Children.Add(fsBtn);
        topBar.Children.Add(saveBtn);
        topBar.Children.Add(closeBtn);

        var mpe = new MediaPlayerElement
        {
            AreTransportControlsEnabled = true,
            AutoPlay = true,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            VerticalAlignment = VerticalAlignment.Stretch,
        };
        mpe.TransportControls.IsCompact = false;

        var errorPanel = new StackPanel
        {
            Spacing = 8,
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
            Visibility = Visibility.Collapsed,
        };
        errorPanel.Children.Add(new TextBlock
        {
            Text = Strings.VideoPlaybackFailed(),
            Foreground = new SolidColorBrush(Colors.White),
            FontSize = 18,
            FontWeight = FontWeights.SemiBold,
            HorizontalAlignment = HorizontalAlignment.Center,
        });
        errorPanel.Children.Add(new TextBlock
        {
            Text = Strings.VideoPlaybackFailedDetail(),
            Foreground = new SolidColorBrush(Colors.White),
            Opacity = 0.8,
            TextWrapping = TextWrapping.Wrap,
            MaxWidth = 420,
            HorizontalAlignment = HorizontalAlignment.Center,
        });

        var surfaceGrid = new Grid();
        surfaceGrid.Children.Add(mpe);
        surfaceGrid.Children.Add(errorPanel);

        // Clicking video surface toggles pause/resume.
        surfaceGrid.Tapped += (_, e) =>
        {
            if (player is null) return;
            // Avoid stealing taps from transport controls bar at bottom.
            var pos = e.GetPosition(surfaceGrid);
            if (surfaceGrid.ActualHeight - pos.Y < 80) return;
            if (player.PlaybackSession.PlaybackState == MediaPlaybackState.Playing) player.Pause();
            else player.Play();
        };

        void SetFullscreen(bool fs)
        {
            if (isFullscreen == fs) return;
            isFullscreen = fs;
            fsBtn.Content = fs ? Strings.VideoExitFullscreen() : Strings.VideoFullscreen();
            onToggleWindowFullscreen?.Invoke(fs);
        }

        fsBtn.Click += (_, _) => SetFullscreen(!isFullscreen);
        closeBtn.Click += (_, _) =>
        {
            SetFullscreen(false);
            if (entry is not null) Pop(entry);
        };
        saveBtn.Click += async (_, _) =>
        {
            string? dest = await UiHelpers.PickSaveFileAsync(hwnd, string.IsNullOrWhiteSpace(fileName) ? "video.mp4" : fileName);
            if (string.IsNullOrEmpty(dest)) return;
            string err = await BounceBlobStream.CopyBlobToDestinationAsync(fileId, dest);
            if (!string.IsNullOrEmpty(err)) await ShowAlertAsync(Strings.ConvSaveFailed(), err);
        };

        root.KeyDown += (_, e) =>
        {
            if (e.Key == VirtualKey.Space && player is not null)
            {
                e.Handled = true;
                if (player.PlaybackSession.PlaybackState == MediaPlaybackState.Playing) player.Pause();
                else player.Play();
            }
            else if (e.Key is VirtualKey.F or VirtualKey.F11)
            {
                e.Handled = true;
                SetFullscreen(!isFullscreen);
            }
        };

        var (stream, openErr) = BounceBlobStream.Open(fileId);
        if (stream is null || !string.IsNullOrEmpty(openErr))
        {
            mpe.Visibility = Visibility.Collapsed;
            errorPanel.Visibility = Visibility.Visible;
        }
        else
        {
            blobStream = stream;
            player = new MediaPlayer();
            player.MediaFailed += (_, _) =>
            {
                root.DispatcherQueue.TryEnqueue(() =>
                {
                    mpe.Visibility = Visibility.Collapsed;
                    errorPanel.Visibility = Visibility.Visible;
                });
            };
            string mime = BounceBlobStream.MimeTypeForFilename(fileName);
            player.Source = MediaSource.CreateFromStream(blobStream, mime);
            mpe.SetMediaPlayer(player);
        }

        Grid.SetRow(topBar, 0);
        Grid.SetRow(surfaceGrid, 1);
        root.Children.Add(topBar);
        root.Children.Add(surfaceGrid);

        entry = Push(
            root,
            dismissible: true,
            fullScreen: true,
            onEscape: () =>
            {
                if (isFullscreen) SetFullscreen(false);
                else if (entry is not null) Pop(entry);
            },
            onDismiss: () =>
            {
                SetFullscreen(false);
                try { mpe.SetMediaPlayer(null); } catch { }
                try { player?.Dispose(); } catch { }
                try { blobStream?.Dispose(); } catch { }
            });
    }

    // --- Group Member Quick Card ---

    public void ShowGroupMemberCard(
        string userId,
        string displayName,
        string imageId,
        ImageCacheService images,
        Action onMessage,
        Action onViewDetails,
        Action? onViewPhoto)
    {
        OverlayEntry? entry = null;
        var panel = new StackPanel { Spacing = 14, HorizontalAlignment = HorizontalAlignment.Center, MinWidth = 280 };

        var avatar = new Controls.AvatarControl(88);
        avatar.Update(userId, displayName, imageId, images);
        if (!string.IsNullOrEmpty(imageId) && onViewPhoto is not null)
        {
            avatar.Tapped += (_, _) => { if (entry is not null) Pop(entry); onViewPhoto(); };
        }

        var nameTb = UiHelpers.EllipsizedText(displayName, fontSize: 18, bold: true);
        nameTb.HorizontalAlignment = HorizontalAlignment.Center;

        var btnRow = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Center, Spacing = 10 };
        var msgBtn = new Button { Content = Strings.UserCardMessage(), Style = (Style)Application.Current.Resources["AccentButtonStyle"] };
        msgBtn.Click += (_, _) => { if (entry is not null) Pop(entry); onMessage(); };
        var detailsBtn = new Button { Content = Strings.UserCardDetails() };
        detailsBtn.Click += (_, _) => { if (entry is not null) Pop(entry); onViewDetails(); };
        btnRow.Children.Add(msgBtn);
        btnRow.Children.Add(detailsBtn);

        panel.Children.Add(avatar);
        panel.Children.Add(nameTb);
        panel.Children.Add(btnRow);

        entry = Push(panel, dismissible: true);
    }

    // --- Non-dismissible One-Time Recovery Code Dialog (Section 6.8) ---

    public void ShowYourRecoveryCode(string code)
    {
        OverlayEntry? entry = null;
        var panel = new StackPanel { Spacing = 14 };
        panel.Children.Add(new TextBlock { Text = Strings.SecurityCodeTitle(), FontSize = 18, FontWeight = FontWeights.SemiBold, TextWrapping = TextWrapping.Wrap });
        panel.Children.Add(new TextBlock { Text = Strings.SecurityCodeInstructions(), TextWrapping = TextWrapping.Wrap, Opacity = 0.85 });

        var codeBox = new TextBox
        {
            Text = code,
            IsReadOnly = true,
            FontFamily = new FontFamily("Consolas"),
            FontSize = 16,
            TextWrapping = TextWrapping.Wrap,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            IsTabStop = false,
        };

        var btnRow = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, Spacing = 8 };
        var copyBtn = new Button { Content = Strings.ActionCopy() };
        copyBtn.Click += (_, _) => UiHelpers.CopyToClipboard(code, sensitive: true);
        var doneBtn = new Button { Content = Strings.SecurityCodeDone(), Style = (Style)Application.Current.Resources["AccentButtonStyle"] };
        doneBtn.Click += (_, _) => { if (entry is not null) Pop(entry); };
        btnRow.Children.Add(copyBtn);
        btnRow.Children.Add(doneBtn);

        panel.Children.Add(codeBox);
        panel.Children.Add(btnRow);

        // Move focus off codeBox and clear selection on open per Section 6.8.
        doneBtn.Loaded += (_, _) =>
        {
            codeBox.SelectionLength = 0;
            doneBtn.Focus(FocusState.Programmatic);
        };

        entry = Push(panel, dismissible: false);
    }

    // --- Edit Device Dialog (Section 6.7) ---

    public void ShowEditDevice(DeviceDto device, Action<string> onRename, Func<Task> onRevoke)
    {
        OverlayEntry? entry = null;
        var panel = new StackPanel { Spacing = 12 };
        panel.Children.Add(new TextBlock { Text = Strings.DevicesDetailsTitle(), FontSize = 18, FontWeight = FontWeights.SemiBold });

        panel.Children.Add(new TextBlock { Text = Strings.DevicesDeviceName(), FontSize = 12, Opacity = 0.7 });
        var edit = new Controls.InlineEditControl(Strings.DevicesDeviceName());
        edit.SetValue(device.Name, force: true);
        edit.SaveRequested += newName => onRename(newName);
        panel.Children.Add(edit);

        if (device.Listeners is { Count: > 0 })
        {
            foreach (var listener in device.Listeners)
            {
                panel.Children.Add(new TextBlock
                {
                    Text = $"{Strings.DevicesAddressLabel()} ({listener.Network}): {listener.Address}",
                    IsTextSelectionEnabled = true,
                    TextWrapping = TextWrapping.Wrap,
                    FontSize = 12,
                    Opacity = 0.8,
                });
            }
        }
        panel.Children.Add(new TextBlock { Text = $"{Strings.DevicesLastSeenLabel()}: {DateFormatting.FormatDeviceLastSeen(device.LastSeen, DateTimeOffset.Now)}", FontSize = 12, Opacity = 0.8 });
        panel.Children.Add(new TextBlock { Text = $"{Strings.DevicesCreatedLabel()}: {DateFormatting.FormatFullTimestamp(device.CreatedAt)}", FontSize = 12, Opacity = 0.8 });

        var btnRow = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, Spacing = 8, Margin = new Thickness(0, 8, 0, 0) };
        if (!device.Local)
        {
            var revokeBtn = new Button
            {
                Content = Strings.DevicesRevoke(),
                Background = new SolidColorBrush(Color.FromArgb(255, 196, 43, 28)),
                Foreground = new SolidColorBrush(Colors.White),
            };
            revokeBtn.Click += async (_, _) =>
            {
                if (entry is not null) Pop(entry);
                await onRevoke();
            };
            btnRow.Children.Add(revokeBtn);
        }
        var closeBtn = new Button { Content = Strings.ActionClose() };
        closeBtn.Click += (_, _) => { if (entry is not null) Pop(entry); };
        btnRow.Children.Add(closeBtn);
        panel.Children.Add(btnRow);

        entry = Push(panel, dismissible: true);
    }

    // --- Unmanageable Encrypted Device Warning (Section 6.7) ---

    public void ShowUnmanageableDevice(string deviceId, string deviceLabel, Action onRemove)
    {
        string tag = "unmanageable:" + deviceId;
        if (HasTag(tag)) return;
        OverlayEntry? entry = null;

        var panel = new StackPanel { Spacing = 14 };
        panel.Children.Add(new TextBlock { Text = Strings.DevicesUnmanageableTitle(), FontSize = 18, FontWeight = FontWeights.SemiBold, TextWrapping = TextWrapping.Wrap });
        panel.Children.Add(new TextBlock { Text = Strings.DevicesUnmanageableBody(deviceLabel), TextWrapping = TextWrapping.Wrap, Opacity = 0.85 });

        var btnRow = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, Spacing = 8 };
        var keepBtn = new Button { Content = Strings.DevicesUnmanageableKeep() };
        keepBtn.Click += (_, _) => { if (entry is not null) Pop(entry); };
        var removeBtn = new Button
        {
            Content = Strings.DevicesUnmanageableRemove(),
            Background = new SolidColorBrush(Color.FromArgb(255, 196, 43, 28)),
            Foreground = new SolidColorBrush(Colors.White),
        };
        removeBtn.Click += (_, _) =>
        {
            if (entry is not null) Pop(entry);
            onRemove();
        };
        btnRow.Children.Add(keepBtn);
        btnRow.Children.Add(removeBtn);
        panel.Children.Add(btnRow);

        entry = Push(panel, dismissible: true, tag: tag);
    }

    // --- Password / Recovery Security Input Dialogs (Section 6.8) ---

    public void ShowPasswordDialog(bool hasCurrentPassword, bool isRemove, bool isUnwrapped, Func<string, string, Task<string>> onSubmit)
    {
        OverlayEntry? entry = null;
        var panel = new StackPanel { Spacing = 12 };
        string title = isRemove
            ? Strings.SecurityRemovePassword()
            : (hasCurrentPassword ? Strings.SecurityChangePassword() : Strings.SecuritySetPassword());
        panel.Children.Add(new TextBlock { Text = title, FontSize = 18, FontWeight = FontWeights.SemiBold });

        if (!isRemove)
        {
            panel.Children.Add(new TextBlock { Text = Strings.SecurityPasswordConsequencesDesktop(), TextWrapping = TextWrapping.Wrap, Opacity = 0.8, FontSize = 13 });
        }
        else
        {
            panel.Children.Add(new TextBlock
            {
                Text = isUnwrapped ? Strings.SecurityRemoveUnprotected() : Strings.SecurityRemoveKeepsKeystore(),
                TextWrapping = TextWrapping.Wrap,
                Opacity = 0.8,
                FontSize = 13,
            });
        }

        PasswordBox? curBox = null;
        if (hasCurrentPassword)
        {
            curBox = new PasswordBox { Header = Strings.SecurityCurrentPassword() };
            panel.Children.Add(curBox);
        }

        PasswordBox? newBox = null;
        PasswordBox? confirmBox = null;
        if (!isRemove)
        {
            newBox = new PasswordBox { Header = Strings.SecurityNewPassword() };
            confirmBox = new PasswordBox { Header = Strings.SecurityConfirmPassword() };
            panel.Children.Add(newBox);
            panel.Children.Add(confirmBox);
        }

        var errorText = new TextBlock
        {
            Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50)),
            TextWrapping = TextWrapping.Wrap,
            Visibility = Visibility.Collapsed,
        };
        panel.Children.Add(errorText);

        var btnRow = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, Spacing = 8, Margin = new Thickness(0, 4, 0, 0) };
        var cancelBtn = new Button { Content = Strings.ActionCancel() };
        var okBtn = new Button { Content = Strings.ActionConfirm(), Style = (Style)Application.Current.Resources["AccentButtonStyle"] };
        cancelBtn.Click += (_, _) => { if (entry is not null) Pop(entry); };
        okBtn.Click += async (_, _) =>
        {
            string cur = curBox?.Password ?? string.Empty;
            string nw = newBox?.Password ?? string.Empty;
            if (!isRemove)
            {
                if (string.IsNullOrEmpty(nw))
                {
                    errorText.Text = Strings.SecurityEnterNewPassword();
                    errorText.Visibility = Visibility.Visible;
                    return;
                }
                if (nw != (confirmBox?.Password ?? string.Empty))
                {
                    errorText.Text = Strings.SecurityPasswordsDiffer();
                    errorText.Visibility = Visibility.Visible;
                    return;
                }
            }
            okBtn.IsEnabled = false;
            errorText.Visibility = Visibility.Collapsed;
            string err = await onSubmit(cur, nw);
            okBtn.IsEnabled = true;
            if (!string.IsNullOrEmpty(err))
            {
                errorText.Text = err;
                errorText.Visibility = Visibility.Visible;
            }
            else if (entry is not null)
            {
                Pop(entry);
            }
        };
        btnRow.Children.Add(cancelBtn);
        btnRow.Children.Add(okBtn);
        panel.Children.Add(btnRow);

        entry = Push(panel, dismissible: true);
    }

    public void ShowCreateRecoveryCodeDialog(bool passwordSet, bool replacing, Func<string, Task<string>> onSubmit)
    {
        OverlayEntry? entry = null;
        var panel = new StackPanel { Spacing = 12 };
        panel.Children.Add(new TextBlock { Text = Strings.SecurityCodeDialogTitle(), FontSize = 18, FontWeight = FontWeights.SemiBold });
        panel.Children.Add(new TextBlock
        {
            Text = replacing ? Strings.SecurityCodeReplaces() : Strings.SecurityCodeExplanation(),
            TextWrapping = TextWrapping.Wrap,
            Opacity = 0.85,
        });

        PasswordBox? pwBox = null;
        if (passwordSet)
        {
            pwBox = new PasswordBox { Header = Strings.SecurityPassword() };
            panel.Children.Add(pwBox);
        }

        var errorText = new TextBlock
        {
            Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50)),
            TextWrapping = TextWrapping.Wrap,
            Visibility = Visibility.Collapsed,
        };
        panel.Children.Add(errorText);

        var btnRow = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, Spacing = 8 };
        var cancelBtn = new Button { Content = Strings.ActionCancel() };
        var okBtn = new Button { Content = Strings.ActionContinue(), Style = (Style)Application.Current.Resources["AccentButtonStyle"] };
        cancelBtn.Click += (_, _) => { if (entry is not null) Pop(entry); };
        okBtn.Click += async (_, _) =>
        {
            okBtn.IsEnabled = false;
            errorText.Visibility = Visibility.Collapsed;
            string err = await onSubmit(pwBox?.Password ?? string.Empty);
            okBtn.IsEnabled = true;
            if (!string.IsNullOrEmpty(err))
            {
                errorText.Text = err;
                errorText.Visibility = Visibility.Visible;
            }
            else if (entry is not null)
            {
                Pop(entry);
            }
        };
        btnRow.Children.Add(cancelBtn);
        btnRow.Children.Add(okBtn);
        panel.Children.Add(btnRow);

        entry = Push(panel, dismissible: true);
    }
}
