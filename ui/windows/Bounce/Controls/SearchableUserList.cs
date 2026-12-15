using Bounce.I18n;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;

namespace Bounce.Controls;

public sealed record UserListEntry(string Id, string SearchText, UIElement RowElement);

/// <summary>
/// Implements the canonical "> 7 users" rule (Section 6.6):
/// whenever a user list outside the full-height Contacts screen contains more than
/// 7 entries, places it in a bounded vertically scrollable container with a live
/// search filter directly above it.
/// </summary>
public sealed class SearchableUserList : StackPanel
{
    private const int ScrollThreshold = 7;
    private readonly TextBox _searchBox;
    private readonly ScrollViewer _scroll;
    private readonly StackPanel _itemsPanel;
    private readonly TextBlock _emptyLabel;
    private List<UserListEntry> _entries = [];

    public SearchableUserList(double maxHeight = 280)
    {
        Spacing = 6;

        _searchBox = new TextBox
        {
            PlaceholderText = Strings.ThreadsSearch(),
            Visibility = Visibility.Collapsed,
        };
        _searchBox.TextChanged += (_, _) => RebuildVisible();

        _itemsPanel = new StackPanel { Spacing = 4 };
        _scroll = new ScrollViewer
        {
            MaxHeight = maxHeight,
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
            Content = _itemsPanel,
        };

        _emptyLabel = new TextBlock
        {
            Text = Strings.ThreadsNoResults(),
            Opacity = 0.65,
            Margin = new Thickness(4, 6, 4, 6),
            Visibility = Visibility.Collapsed,
        };

        Children.Add(_searchBox);
        Children.Add(_scroll);
        Children.Add(_emptyLabel);
    }

    public void SetEntries(List<UserListEntry> entries)
    {
        _entries = entries;
        bool useSearch = entries.Count > ScrollThreshold;
        _searchBox.Visibility = useSearch ? Visibility.Visible : Visibility.Collapsed;
        _scroll.MaxHeight = useSearch ? 280 : double.PositiveInfinity;
        if (!useSearch && !string.IsNullOrEmpty(_searchBox.Text))
        {
            _searchBox.Text = string.Empty;
        }
        RebuildVisible();
    }

    private void RebuildVisible()
    {
        string q = _searchBox.Text?.Trim() ?? string.Empty;
        _itemsPanel.Children.Clear();
        int shown = 0;
        foreach (var e in _entries)
        {
            if (string.IsNullOrEmpty(q) || e.SearchText.Contains(q, StringComparison.OrdinalIgnoreCase))
            {
                _itemsPanel.Children.Add(e.RowElement);
                shown++;
            }
        }
        _emptyLabel.Visibility = (_entries.Count > 0 && shown == 0) ? Visibility.Visible : Visibility.Collapsed;
    }
}
