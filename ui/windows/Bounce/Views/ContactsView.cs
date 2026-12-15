using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.Services;
using Bounce.State;
using Microsoft.UI;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;

namespace Bounce.Views;

/// <summary>
/// Section 6.5 Contacts (Address Book):
/// - Search matching both Alias and Name + Add Contact button (disabled when revoked)
/// - Pinned Note to Self row at top (dedicated badge, no online dot, no info button)
/// - Alphabetically grouped (A-Z, #) contact rows + dimmed Blocked section at bottom
/// </summary>
public sealed class ContactsView : Grid
{
    private readonly AppController _ctrl;
    private readonly TextBox _searchBox;
    private readonly Button _addBtn;
    private readonly StackPanel _listPanel;

    public event Action? BackRequested;
    public event Action<ThreadKey>? OpenThreadRequested;
    public event Action<SubviewDestination>? NavigateSubviewRequested;

    public ContactsView(AppController ctrl)
    {
        _ctrl = ctrl;

        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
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

        var title = new TextBlock
        {
            Text = Strings.ContactsTitle(),
            FontSize = 18,
            FontWeight = FontWeights.SemiBold,
            VerticalAlignment = VerticalAlignment.Center,
        };

        _addBtn = new Button
        {
            Content = Strings.AddContact(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
        };
        _addBtn.Click += (_, _) => NavigateSubviewRequested?.Invoke(new SubviewDestination(SubviewKind.AddContact));

        Grid.SetColumn(backBtn, 0);
        Grid.SetColumn(title, 1);
        Grid.SetColumn(_addBtn, 2);
        header.Children.Add(backBtn);
        header.Children.Add(title);
        header.Children.Add(_addBtn);

        _searchBox = new TextBox
        {
            PlaceholderText = Strings.ContactsSearchHint(),
            Margin = new Thickness(16, 12, 16, 8),
        };
        _searchBox.TextChanged += (_, _) => Refresh();

        _listPanel = new StackPanel { Padding = new Thickness(16, 4, 16, 20), Spacing = 4 };
        var scroll = new ScrollViewer
        {
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
            Content = _listPanel,
        };

        Grid.SetRow(header, 0);
        Grid.SetRow(_searchBox, 1);
        Grid.SetRow(scroll, 2);
        Children.Add(header);
        Children.Add(_searchBox);
        Children.Add(scroll);

        Refresh();
    }

    public void Refresh()
    {
        _addBtn.IsEnabled = !_ctrl.Store.DeviceRevoked;
        _listPanel.Children.Clear();

        string q = _searchBox.Text?.Trim() ?? string.Empty;
        var now = DateTimeOffset.Now;

        // Pinned Note to Self at top (when query empty or matches).
        if (_ctrl.Store.Profile is not null)
        {
            string noteTitle = Strings.ContactsNoteToSelf();
            if (string.IsNullOrEmpty(q) || noteTitle.Contains(q, StringComparison.OrdinalIgnoreCase))
            {
                _listPanel.Children.Add(BuildNoteToSelfRow(_ctrl.Store.Profile.ID));
                _listPanel.Children.Add(UiHelpers.MakeDivider());
            }
        }

        var allContacts = _ctrl.Store.Users.Values
            .Where(u => !_ctrl.Store.IsSelf(u.ID))
            .Where(u =>
            {
                if (string.IsNullOrEmpty(q)) return true;
                string dn = _ctrl.Store.DisplayNameForUser(u);
                return dn.Contains(q, StringComparison.OrdinalIgnoreCase) ||
                       u.Name.Contains(q, StringComparison.OrdinalIgnoreCase) ||
                       u.Alias.Contains(q, StringComparison.OrdinalIgnoreCase);
            })
            .ToList();

        var active = allContacts.Where(u => !u.Blocked)
            .OrderBy(u => _ctrl.Store.DisplayNameForUser(u), StringComparer.CurrentCultureIgnoreCase)
            .ToList();
        var blocked = allContacts.Where(u => u.Blocked)
            .OrderBy(u => _ctrl.Store.DisplayNameForUser(u), StringComparer.CurrentCultureIgnoreCase)
            .ToList();

        if (active.Count == 0 && blocked.Count == 0)
        {
            bool hasAnyOthers = _ctrl.Store.Users.Values.Any(u => !_ctrl.Store.IsSelf(u.ID));
            _listPanel.Children.Add(new TextBlock
            {
                Text = hasAnyOthers ? Strings.ContactsNoResults() : Strings.ContactsEmptyTitle(),
                FontSize = 15,
                FontWeight = FontWeights.SemiBold,
                Margin = new Thickness(0, 24, 0, 4),
                HorizontalAlignment = HorizontalAlignment.Center,
            });
            if (!hasAnyOthers)
            {
                _listPanel.Children.Add(new TextBlock
                {
                    Text = Strings.ContactsEmptyBody(),
                    Opacity = 0.7,
                    TextWrapping = TextWrapping.Wrap,
                    HorizontalAlignment = HorizontalAlignment.Center,
                });
            }
            return;
        }

        // Alphabetically grouped (A-Z, #).
        string lastBucket = string.Empty;
        foreach (var u in active)
        {
            string dn = _ctrl.Store.DisplayNameForUser(u);
            string bucket = BucketFor(dn);
            if (bucket != lastBucket)
            {
                lastBucket = bucket;
                _listPanel.Children.Add(new TextBlock
                {
                    Text = bucket,
                    FontSize = 12,
                    FontWeight = FontWeights.SemiBold,
                    Opacity = 0.65,
                    Margin = new Thickness(6, 10, 0, 2),
                });
            }
            _listPanel.Children.Add(BuildContactRow(u, blocked: false, now));
        }

        if (blocked.Count > 0)
        {
            _listPanel.Children.Add(UiHelpers.MakeDivider());
            _listPanel.Children.Add(new TextBlock
            {
                Text = Strings.ContactsBlockedSection(),
                FontSize = 12,
                FontWeight = FontWeights.SemiBold,
                Opacity = 0.65,
                Margin = new Thickness(6, 4, 0, 4),
            });
            foreach (var u in blocked)
            {
                _listPanel.Children.Add(BuildContactRow(u, blocked: true, now));
            }
        }
    }

    private UIElement BuildNoteToSelfRow(string selfId)
    {
        var grid = new Grid { ColumnSpacing = 12, Padding = new Thickness(8, 8, 8, 8) };
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });

        var av = new AvatarControl(40);
        av.Update(selfId, Strings.ContactsNoteToSelf(), null, null, isNoteToSelf: true);

        var text = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 1 };
        text.Children.Add(UiHelpers.EllipsizedText(Strings.ContactsNoteToSelf(), fontSize: 14, bold: true));
        text.Children.Add(UiHelpers.EllipsizedText(Strings.ContactsNoteToSelfSubtitle(), fontSize: 12));
        ((TextBlock)text.Children[1]).Opacity = 0.7;

        Grid.SetColumn(av, 0);
        Grid.SetColumn(text, 1);
        grid.Children.Add(av);
        grid.Children.Add(text);

        var btn = new Button
        {
            Content = grid,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            HorizontalContentAlignment = HorizontalAlignment.Stretch,
            Background = new SolidColorBrush(Colors.Transparent),
            BorderThickness = new Thickness(0),
            Padding = new Thickness(0),
        };
        btn.Click += (_, _) =>
        {
            NativeEngine.Command("SetOpenDM", new { UserID = selfId, Open = true, ActionID = string.Empty });
            OpenThreadRequested?.Invoke(new ThreadKey(ThreadKind.DirectMessage, selfId));
        };
        return btn;
    }

    private UIElement BuildContactRow(UserDto u, bool blocked, DateTimeOffset now)
    {
        string dn = _ctrl.Store.DisplayNameForUser(u);
        bool online = !blocked && _ctrl.Store.OnlineUsers.TryGetValue(u.ID, out bool on) && on;
        bool muted = u.State is not null && Util.DateFormatting.IsMutedAt(u.State.MutedUntil, now);

        var grid = new Grid { ColumnSpacing = 10, Padding = new Thickness(8, 6, 4, 6), Opacity = blocked ? 0.65 : 1.0 };
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        var av = new AvatarControl(38);
        av.Update(u.ID, dn, u.LatestImageId, _ctrl.Images, isOnline: online);

        var textCol = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 1 };
        var nameRow = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6 };
        nameRow.Children.Add(UiHelpers.EllipsizedText(dn, fontSize: 14, bold: true));
        if (muted)
        {
            nameRow.Children.Add(new FontIcon { Glyph = "\uE74F", FontSize = 11, Opacity = 0.6, VerticalAlignment = VerticalAlignment.Center });
        }
        textCol.Children.Add(nameRow);
        if (!string.IsNullOrWhiteSpace(u.Alias) && !string.IsNullOrWhiteSpace(u.Name))
        {
            var sub = UiHelpers.EllipsizedText(u.Name, fontSize: 12);
            sub.Opacity = 0.65;
            textCol.Children.Add(sub);
        }

        Grid.SetColumn(av, 0);
        Grid.SetColumn(textCol, 1);
        grid.Children.Add(av);
        grid.Children.Add(textCol);

        if (blocked)
        {
            var badge = new Border
            {
                CornerRadius = new CornerRadius(6),
                Padding = new Thickness(8, 2, 8, 2),
                Background = (Brush)Application.Current.Resources["LayerFillColorDefaultBrush"],
                VerticalAlignment = VerticalAlignment.Center,
                Child = new TextBlock { Text = Strings.ContactsBlockedBadge(), FontSize = 11 },
            };
            Grid.SetColumn(badge, 2);
            grid.Children.Add(badge);
        }

        var infoBtn = UiHelpers.MakeBorderlessIconButton("\uE946", Strings.ContactsDetails(dn), 15);
        infoBtn.Click += (_, _) => NavigateSubviewRequested?.Invoke(new SubviewDestination(SubviewKind.ContactProfile, u.ID));
        Grid.SetColumn(infoBtn, 3);
        grid.Children.Add(infoBtn);

        var rowBtn = new Border
        {
            CornerRadius = new CornerRadius(8),
            Background = new SolidColorBrush(Colors.Transparent),
            Child = grid,
        };
        rowBtn.Tapped += (_, e) =>
        {
            if (e.OriginalSource is FrameworkElement fe && IsDescendantOf(fe, infoBtn)) return;
            NativeEngine.Command("SetOpenDM", new { UserID = u.ID, Open = true, ActionID = string.Empty });
            OpenThreadRequested?.Invoke(new ThreadKey(ThreadKind.DirectMessage, u.ID));
        };
        return rowBtn;
    }

    private static bool IsDescendantOf(DependencyObject node, DependencyObject ancestor)
    {
        DependencyObject? cur = node;
        while (cur is not null)
        {
            if (ReferenceEquals(cur, ancestor)) return true;
            cur = VisualTreeHelper.GetParent(cur);
        }
        return false;
    }

    private static string BucketFor(string name)
    {
        string trimmed = name.Trim();
        if (trimmed.Length == 0) return "#";
        char c = char.ToUpperInvariant(trimmed[0]);
        return c is >= 'A' and <= 'Z' ? c.ToString() : "#";
    }
}
