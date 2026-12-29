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
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Windows.UI;

namespace Bounce.Views;

/// <summary>
/// Section 6.7 My Devices:
/// - Sorted list (local first, then online, then most recent LastSeen)
/// - Status dot, name (fallback address), encrypted badge, subtitle
/// - Tap device -> Edit Device modal (inline rename, address/dates, Revoke -> Confirm Revoke)
/// </summary>
public sealed class MyDevicesView : Grid
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly StackPanel _listPanel;

    public event Action? BackRequested;
    public event Action<SubviewDestination>? NavigateSubviewRequested;

    public MyDevicesView(AppController ctrl, OverlayHost overlays)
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
        header.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        var backBtn = UiHelpers.MakeBorderlessIconButton("\uE72B", Strings.ActionBack(), 15);
        backBtn.Click += (_, _) => BackRequested?.Invoke();

        var title = new TextBlock { Text = Strings.DevicesTitle(), FontSize = 18, FontWeight = FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center };

        var linkBtn = new Button
        {
            Content = Strings.LinkDevice(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
        };
        linkBtn.Click += (_, _) => NavigateSubviewRequested?.Invoke(new SubviewDestination(SubviewKind.LinkDevice));

        Grid.SetColumn(backBtn, 0);
        Grid.SetColumn(title, 1);
        Grid.SetColumn(linkBtn, 2);
        header.Children.Add(backBtn);
        header.Children.Add(title);
        header.Children.Add(linkBtn);

        _listPanel = new StackPanel
        {
            MaxWidth = 560,
            Padding = new Thickness(24, 16, 24, 24),
            Spacing = 6,
            HorizontalAlignment = HorizontalAlignment.Center,
        };
        var scroll = new ScrollViewer
        {
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
            Content = _listPanel,
        };

        Grid.SetRow(header, 0);
        Grid.SetRow(scroll, 1);
        Children.Add(header);
        Children.Add(scroll);

        Refresh();
    }

    public void Refresh()
    {
        _listPanel.Children.Clear();
        var devices = _ctrl.Store.GetSortedDevices();
        if (devices.Count == 0)
        {
            _listPanel.Children.Add(new TextBlock { Text = Strings.DevicesEmpty(), Opacity = 0.7, HorizontalAlignment = HorizontalAlignment.Center, Margin = new Thickness(0, 24, 0, 0) });
            return;
        }

        var now = DateTimeOffset.Now;
        foreach (var d in devices)
        {
            _listPanel.Children.Add(BuildDeviceRow(d, now));
        }
    }

    private UIElement BuildDeviceRow(DeviceDto d, DateTimeOffset now)
    {
        string name = string.IsNullOrWhiteSpace(d.Name) ? d.PrimaryAddress : d.Name;
        string sub = d.Local
            ? Strings.DevicesThisDevice()
            : (d.Online ? Strings.DevicesOnline() : DateFormatting.FormatDeviceLastSeen(d.LastSeen, now));

        Color dotColor = d.Local
            ? Color.FromArgb(255, 0, 120, 212)
            : (d.Online ? Color.FromArgb(255, 46, 204, 113) : Color.FromArgb(140, 128, 128, 128));

        var grid = new Grid { ColumnSpacing = 12, Padding = new Thickness(12, 10, 12, 10) };
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        var dot = new Ellipse { Width = 10, Height = 10, Fill = new SolidColorBrush(dotColor), VerticalAlignment = VerticalAlignment.Center };

        var text = new StackPanel { Spacing = 2, VerticalAlignment = VerticalAlignment.Center };
        text.Children.Add(UiHelpers.EllipsizedText(name, fontSize: 14, bold: true));
        var subTb = UiHelpers.EllipsizedText(sub, fontSize: 12);
        subTb.Opacity = 0.7;
        text.Children.Add(subTb);

        Grid.SetColumn(dot, 0);
        Grid.SetColumn(text, 1);
        grid.Children.Add(dot);
        grid.Children.Add(text);

        if (d.Encrypted)
        {
            var badge = new Border
            {
                CornerRadius = new CornerRadius(6),
                Padding = new Thickness(8, 2, 8, 2),
                Background = (Brush)Application.Current.Resources["LayerFillColorDefaultBrush"],
                VerticalAlignment = VerticalAlignment.Center,
                Child = new TextBlock { Text = Strings.DevicesEncrypted(), FontSize = 11 },
            };
            Grid.SetColumn(badge, 2);
            grid.Children.Add(badge);
        }

        var btn = new Button
        {
            Content = grid,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            HorizontalContentAlignment = HorizontalAlignment.Stretch,
            Padding = new Thickness(0),
        };
        btn.Click += (_, _) => _overlays.ShowEditDevice(
            d,
            onRename: newName => NativeEngine.Command("RenameDevice", new { DeviceID = d.ID, Name = newName, ActionID = string.Empty }),
            onRevoke: async () =>
            {
                var (ok, _) = await _overlays.ShowConfirmAsync(
                    Strings.DevicesRevokeTitle(name),
                    Strings.DevicesRevokeBody(),
                    Strings.DevicesRevoke(),
                    destructive: true);
                if (ok)
                {
                    string aid = _ctrl.RegisterAction(res =>
                    {
                        if (!res.OK)
                        {
                            _ = _overlays.ShowAlertAsync(
                                Strings.DevicesRevoke(),
                                DateFormatting.FormatActionError(res.ErrorCode, res.Error));
                        }
                    });
                    NativeEngine.Command("RevokeDevice", new { DeviceID = d.ID, ActionID = aid });
                }
            });
        return btn;
    }
}
