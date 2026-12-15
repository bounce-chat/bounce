using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.Overlays;
using Bounce.Services;
using Bounce.Util;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;
using Windows.UI;

namespace Bounce.Views;

/// <summary>
/// Section 6.6 New Group:
/// - 180px hero avatar initialized with NilID canonical color + blank text, live-updating
///   uppercased first non-whitespace initial as group name is typed, clickable with lower-right
///   circular pencil badge (no separate Change/Add Photo button)
/// - +/- member picker (selected members listed ABOVE search box with - buttons; available
///   contacts below with + buttons; both obey the > 7 users scrollable-box rule)
/// - Advanced section seeded from global settings (retention incl. 1 hour + 3 restriction toggles)
/// </summary>
public sealed class NewGroupView : Grid
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly nint _hwnd;

    private readonly AvatarControl _avatar;
    private readonly TextBox _nameBox;
    private readonly TextBlock _selectedHeader;
    private readonly SearchableUserList _selectedList;
    private readonly SearchableUserList _availableList;
    private readonly TextBlock _errText;
    private readonly Button _createBtn;

    private readonly HashSet<string> _selectedIds = new(StringComparer.OrdinalIgnoreCase);
    private byte[]? _imageBytes;
    private long _retention;
    private bool _restrictUserMgmt;
    private bool _restrictGroupEdits;
    private bool _restrictPosting;

    public event Action? BackRequested;

    public NewGroupView(AppController ctrl, OverlayHost overlays, nint hwnd)
    {
        _ctrl = ctrl;
        _overlays = overlays;
        _hwnd = hwnd;

        _retention = ctrl.Store.Settings.DefaultGroupRetention;
        _restrictUserMgmt = ctrl.Store.Settings.NewGroupRestrictUserManagement;
        _restrictGroupEdits = ctrl.Store.Settings.NewGroupRestrictGroupEdits;
        _restrictPosting = ctrl.Store.Settings.NewGroupRestrictPosting;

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
        var title = new TextBlock { Text = Strings.NewGroup(), FontSize = 18, FontWeight = FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(backBtn, 0);
        Grid.SetColumn(title, 1);
        header.Children.Add(backBtn);
        header.Children.Add(title);

        var body = new StackPanel
        {
            MaxWidth = 560,
            Padding = new Thickness(24, 20, 24, 32),
            Spacing = 12,
            HorizontalAlignment = HorizontalAlignment.Center,
        };

        // 180px NilID hero avatar with lower-right circular pencil badge (Section 6.6).
        _avatar = new AvatarControl(180) { HorizontalAlignment = HorizontalAlignment.Center };
        _avatar.Update(EngineConstants.NilId, string.Empty, null, null, showEditBadge: true, allowBlankInitial: true);
        _avatar.Tapped += async (_, _) => await PickGroupPhotoAsync();

        _nameBox = new TextBox { Header = Strings.NewGroupName(), MaxLength = EngineConstants.MaximumNameLength };
        _nameBox.TextChanged += (_, _) =>
        {
            if (_imageBytes is null)
            {
                _avatar.Update(EngineConstants.NilId, _nameBox.Text, null, null, showEditBadge: true, allowBlankInitial: true);
            }
        };

        _selectedHeader = new TextBlock { FontWeight = FontWeights.SemiBold };
        _selectedList = new SearchableUserList();
        _availableList = new SearchableUserList();

        // Advanced section seeded from global settings.
        var advStack = new StackPanel { Spacing = 10 };
        var retBtn = new Button
        {
            Content = DateFormatting.FormatRetentionLabel(_retention),
            HorizontalAlignment = HorizontalAlignment.Stretch,
            HorizontalContentAlignment = HorizontalAlignment.Left,
        };
        retBtn.Click += async (_, _) =>
        {
            var opts = DateFormatting.RetentionOptions();
            int idx = await _overlays.ShowPickerAsync(Strings.ConvDisappearingMessages(), opts.Select(o => o.Label).ToList(), opts.ToList().FindIndex(o => o.Seconds == _retention));
            if (idx >= 0)
            {
                _retention = opts[idx].Seconds;
                retBtn.Content = opts[idx].Label;
            }
        };
        var t1 = new ToggleSwitch { Header = Strings.NewGroupRestrictUserManagement(), IsOn = _restrictUserMgmt };
        t1.Toggled += (_, _) => _restrictUserMgmt = t1.IsOn;
        var t2 = new ToggleSwitch { Header = Strings.NewGroupRestrictGroupEdits(), IsOn = _restrictGroupEdits };
        t2.Toggled += (_, _) => _restrictGroupEdits = t2.IsOn;
        var t3 = new ToggleSwitch { Header = Strings.NewGroupRestrictPosting(), IsOn = _restrictPosting };
        t3.Toggled += (_, _) => _restrictPosting = t3.IsOn;

        advStack.Children.Add(new TextBlock { Text = Strings.ConvDisappearingMessages(), FontSize = 13 });
        advStack.Children.Add(retBtn);
        advStack.Children.Add(t1);
        advStack.Children.Add(t2);
        advStack.Children.Add(t3);
        var advExpander = new Expander { Header = Strings.NewGroupAdvanced(), HorizontalAlignment = HorizontalAlignment.Stretch, Content = advStack };

        _errText = new TextBlock
        {
            Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50)),
            TextWrapping = TextWrapping.Wrap,
            Visibility = Visibility.Collapsed,
        };

        _createBtn = new Button
        {
            Content = Strings.NewGroupCreate(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        _createBtn.Click += (_, _) => CreateGroup();

        body.Children.Add(_avatar);
        body.Children.Add(_nameBox);
        body.Children.Add(UiHelpers.MakeDivider());
        body.Children.Add(_selectedHeader);
        body.Children.Add(_selectedList);
        body.Children.Add(new TextBlock { Text = Strings.NewGroupAllContacts(), FontWeight = FontWeights.SemiBold, Margin = new Thickness(0, 6, 0, 0) });
        body.Children.Add(_availableList);
        body.Children.Add(UiHelpers.MakeDivider());
        body.Children.Add(advExpander);
        body.Children.Add(_errText);
        body.Children.Add(_createBtn);

        var scroll = new ScrollViewer
        {
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
            Content = body,
        };

        Grid.SetRow(header, 0);
        Grid.SetRow(scroll, 1);
        Children.Add(header);
        Children.Add(scroll);

        RebuildMemberLists();
    }

    private async Task PickGroupPhotoAsync()
    {
        string? path = await UiHelpers.PickImageFileAsync(_hwnd);
        if (string.IsNullOrEmpty(path)) return;
        var (bytes, err) = await UiHelpers.ReadAndValidateAvatarAsync(path);
        if (!string.IsNullOrEmpty(err) || bytes is null)
        {
            _errText.Text = err;
            _errText.Visibility = Visibility.Visible;
            return;
        }
        _imageBytes = bytes;
        _errText.Visibility = Visibility.Collapsed;
        _avatar.Update(EngineConstants.NilId, _nameBox.Text, null, null, showEditBadge: true, rawPreviewBytes: _imageBytes);
    }

    public void RebuildMemberLists()
    {
        var eligible = _ctrl.Store.Users.Values
            .Where(u => !_ctrl.Store.IsSelf(u.ID) && !u.Blocked)
            .OrderBy(u => _ctrl.Store.DisplayNameForUser(u), StringComparer.CurrentCultureIgnoreCase)
            .ToList();

        var selected = eligible.Where(u => _selectedIds.Contains(u.ID)).ToList();
        var available = eligible.Where(u => !_selectedIds.Contains(u.ID)).ToList();

        _selectedHeader.Text = Strings.NewGroupSelected(selected.Count);
        _selectedList.SetEntries(selected.Select(u => MakePickerEntry(u, isSelected: true)).ToList());
        _availableList.SetEntries(available.Select(u => MakePickerEntry(u, isSelected: false)).ToList());
    }

    private UserListEntry MakePickerEntry(UserDto u, bool isSelected)
    {
        string dn = _ctrl.Store.DisplayNameForUser(u);
        var grid = new Grid { ColumnSpacing = 10, Padding = new Thickness(4, 4, 4, 4) };
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        var av = new AvatarControl(32);
        av.Update(u.ID, dn, u.LatestImageId, _ctrl.Images);
        var nameTb = UiHelpers.EllipsizedText(dn, fontSize: 14);
        nameTb.VerticalAlignment = VerticalAlignment.Center;

        var actionBtn = UiHelpers.MakeBorderlessIconButton(
            isSelected ? "\uE738" : "\uE710",
            isSelected ? Strings.ActionCancel() : Strings.NewGroupAddMembers(),
            13);
        actionBtn.Click += (_, _) =>
        {
            if (isSelected) _selectedIds.Remove(u.ID);
            else _selectedIds.Add(u.ID);
            RebuildMemberLists();
        };

        Grid.SetColumn(av, 0);
        Grid.SetColumn(nameTb, 1);
        Grid.SetColumn(actionBtn, 2);
        grid.Children.Add(av);
        grid.Children.Add(nameTb);
        grid.Children.Add(actionBtn);
        return new UserListEntry(u.ID, $"{dn} {u.Name}", grid);
    }

    private void CreateGroup()
    {
        string name = _nameBox.Text.Trim();
        if (string.IsNullOrEmpty(name))
        {
            _errText.Text = Strings.NewGroupNameRequired();
            _errText.Visibility = Visibility.Visible;
            return;
        }
        _errText.Visibility = Visibility.Collapsed;
        _createBtn.IsEnabled = false;

        string aid = _ctrl.RegisterAction(res =>
        {
            _createBtn.IsEnabled = true;
            if (!res.OK)
            {
                _errText.Text = string.IsNullOrEmpty(res.Error) ? Strings.NewGroupFailed() : res.Error;
                _errText.Visibility = Visibility.Visible;
            }
        });

        string err = NativeEngine.CreateGroup(
            name,
            _selectedIds.ToList(),
            _retention,
            _restrictUserMgmt,
            _restrictGroupEdits,
            _restrictPosting,
            _imageBytes,
            aid);
        if (!string.IsNullOrEmpty(err))
        {
            _createBtn.IsEnabled = true;
            _errText.Text = err;
            _errText.Visibility = Visibility.Visible;
        }
    }
}
