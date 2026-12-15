using Bounce.Controls;
using Bounce.I18n;
using Bounce.Interop;
using Bounce.Models;
using Bounce.Overlays;
using Bounce.Services;
using Microsoft.UI;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;
using Windows.UI;

namespace Bounce.Views;

/// <summary>
/// Dedicated Group Invite screen (Section 6.4):
/// - Inviter attribution, group avatar and name
/// - Join & Reject (with confirmation dialog + "Permanently block group" checkbox)
/// - Searchable lists (> 7 users rule) of Current Members (with Admin badges) and Pending Invites
/// </summary>
public sealed class GroupInviteView : Grid
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly Button _narrowBackBtn;
    private readonly StackPanel _root;
    private string _groupId = string.Empty;

    public event Action? NarrowBackRequested;

    public GroupInviteView(AppController ctrl, OverlayHost overlays)
    {
        _ctrl = ctrl;
        _overlays = overlays;

        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });

        _narrowBackBtn = UiHelpers.MakeBorderlessIconButton("\uE72B", Strings.ActionBack(), 15);
        _narrowBackBtn.HorizontalAlignment = HorizontalAlignment.Left;
        _narrowBackBtn.Margin = new Thickness(12, 10, 12, 0);
        _narrowBackBtn.Visibility = Visibility.Collapsed;
        _narrowBackBtn.Click += (_, _) => NarrowBackRequested?.Invoke();

        _root = new StackPanel
        {
            MaxWidth = 560,
            Margin = new Thickness(24),
            Spacing = 14,
            HorizontalAlignment = HorizontalAlignment.Center,
        };
        var scroll = new ScrollViewer
        {
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
            Content = _root,
        };

        Grid.SetRow(_narrowBackBtn, 0);
        Grid.SetRow(scroll, 1);
        Children.Add(_narrowBackBtn);
        Children.Add(scroll);
    }

    public void SetNarrowMode(bool narrow)
    {
        _narrowBackBtn.Visibility = narrow ? Visibility.Visible : Visibility.Collapsed;
    }

    public void Load(string groupId)
    {
        _groupId = groupId;
        Render();
    }

    public void Refresh()
    {
        if (!string.IsNullOrEmpty(_groupId)) Render();
    }

    private void Render()
    {
        _root.Children.Clear();
        if (!_ctrl.Store.Groups.TryGetValue(_groupId, out var g)) return;

        string inviterName = _ctrl.Store.ResolveUserName(g.InvitedBy);
        string attribution = string.IsNullOrEmpty(inviterName)
            ? Strings.GroupInviteGeneric()
            : Strings.GroupInviteBy(inviterName);

        var avatar = new AvatarControl(120) { HorizontalAlignment = HorizontalAlignment.Center };
        avatar.Update(g.ID, g.Name, g.LatestImageId, _ctrl.Images);

        var nameTb = UiHelpers.EllipsizedText(string.IsNullOrWhiteSpace(g.Name) ? Strings.ContactUnnamed() : g.Name, fontSize: 22, bold: true);
        nameTb.HorizontalAlignment = HorizontalAlignment.Center;

        var attrTb = new TextBlock
        {
            Text = attribution,
            Opacity = 0.8,
            TextWrapping = TextWrapping.Wrap,
            HorizontalAlignment = HorizontalAlignment.Center,
            TextAlignment = TextAlignment.Center,
        };

        var btnRow = new StackPanel
        {
            Orientation = Orientation.Horizontal,
            HorizontalAlignment = HorizontalAlignment.Center,
            Spacing = 12,
            Margin = new Thickness(0, 6, 0, 6),
        };
        var joinBtn = new Button
        {
            Content = Strings.GroupInviteJoin(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            MinWidth = 110,
        };
        joinBtn.Click += (_, _) =>
        {
            joinBtn.IsEnabled = false;
            NativeEngine.Command("AcceptInvite", new { GroupID = g.ID, ActionID = string.Empty });
        };

        var rejectBtn = new Button { Content = Strings.GroupInviteReject(), MinWidth = 110 };
        rejectBtn.Click += async (_, _) =>
        {
            var (confirmed, blockPermanently) = await _overlays.ShowConfirmAsync(
                Strings.GroupInviteRejectTitle(),
                Strings.GroupInviteRejectBody(),
                Strings.GroupInviteReject(),
                destructive: true,
                checkboxLabel: Strings.GroupInviteBlockPermanently());
            if (!confirmed) return;
            if (blockPermanently)
            {
                NativeEngine.Command("BlockGroup", new { GroupID = g.ID, ActionID = string.Empty });
            }
            else
            {
                NativeEngine.Command("RejectInvite", new { GroupID = g.ID, ActionID = string.Empty });
            }
        };

        btnRow.Children.Add(joinBtn);
        btnRow.Children.Add(rejectBtn);

        _root.Children.Add(avatar);
        _root.Children.Add(nameTb);
        _root.Children.Add(attrTb);
        _root.Children.Add(btnRow);
        _root.Children.Add(UiHelpers.MakeDivider());

        // Current members (> 7 rule).
        var members = g.Users ?? [];
        _root.Children.Add(new TextBlock { Text = Strings.GroupInviteCurrentMembers(), FontWeight = FontWeights.SemiBold });
        var memberList = new SearchableUserList();
        var memberEntries = new List<UserListEntry>();
        foreach (var m in members)
        {
            string dn = _ctrl.Store.ResolveUserName(m.ID);
            if (string.IsNullOrEmpty(dn)) dn = m.Name;
            bool isAdmin = _ctrl.Store.IsGroupAdmin(g, m.ID);
            var row = BuildPersonRow(m.ID, dn, _ctrl.Store.ResolveUserAvatarId(m.ID), isAdmin ? Strings.GroupInfoAdmin() : null);
            memberEntries.Add(new UserListEntry(m.ID, dn, row));
        }
        memberList.SetEntries(memberEntries);
        _root.Children.Add(memberList);

        // Pending invites (> 7 rule).
        var invites = g.Invites ?? [];
        if (invites.Count > 0)
        {
            _root.Children.Add(UiHelpers.MakeDivider());
            _root.Children.Add(new TextBlock { Text = Strings.GroupInvitePendingInvites(), FontWeight = FontWeights.SemiBold });
            var invList = new SearchableUserList();
            var invEntries = new List<UserListEntry>();
            foreach (var inv in invites)
            {
                string dn = _ctrl.Store.ResolveUserName(inv.ID);
                if (string.IsNullOrEmpty(dn)) dn = inv.Name;
                invEntries.Add(new UserListEntry(inv.ID, dn, BuildPersonRow(inv.ID, dn, _ctrl.Store.ResolveUserAvatarId(inv.ID), null)));
            }
            invList.SetEntries(invEntries);
            _root.Children.Add(invList);
        }
    }

    private UIElement BuildPersonRow(string id, string name, string imageId, string? badge)
    {
        var grid = new Grid { ColumnSpacing = 10, Padding = new Thickness(4, 4, 4, 4) };
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        var av = new AvatarControl(32);
        av.Update(id, name, imageId, _ctrl.Images);
        var tb = UiHelpers.EllipsizedText(name, fontSize: 14);
        tb.VerticalAlignment = VerticalAlignment.Center;

        Grid.SetColumn(av, 0);
        Grid.SetColumn(tb, 1);
        grid.Children.Add(av);
        grid.Children.Add(tb);

        if (!string.IsNullOrEmpty(badge))
        {
            var b = new Border
            {
                CornerRadius = new CornerRadius(6),
                Padding = new Thickness(8, 2, 8, 2),
                Background = (Brush)Application.Current.Resources["LayerFillColorDefaultBrush"],
                VerticalAlignment = VerticalAlignment.Center,
                Child = new TextBlock { Text = badge, FontSize = 11, Opacity = 0.85 },
            };
            Grid.SetColumn(b, 2);
            grid.Children.Add(b);
        }
        return grid;
    }
}
