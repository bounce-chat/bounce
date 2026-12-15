using Bounce.I18n;
using Bounce.Models;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Bounce.Controls;

/// <summary>
/// Inline-editable name field with compact icon buttons strictly ordered:
/// Save (checkmark, left) -> Cancel (cross, right) per UI-BUILD-INSTRUCTIONS Section 1.4.
/// Protects in-progress edits from being overwritten by incoming live engine events.
/// </summary>
public sealed class InlineEditControl : Grid
{
    private readonly TextBox _input;
    private readonly Button _saveBtn;
    private readonly Button _cancelBtn;
    private string _committedValue = string.Empty;
    private bool _suppressChanged;

    public event Action<string>? SaveRequested;

    public bool IsDirty => !string.Equals(_input.Text, _committedValue, StringComparison.Ordinal);

    public InlineEditControl(string placeholder, int maxLength = EngineConstants.MaximumNameLength)
    {
        ColumnSpacing = 6;
        ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

        _input = new TextBox
        {
            PlaceholderText = placeholder,
            MaxLength = maxLength,
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        _input.TextChanged += (_, _) =>
        {
            if (!_suppressChanged) UpdateButtons();
        };
        _input.KeyDown += (_, e) =>
        {
            if (e.Key == VirtualKey.Enter && IsDirty)
            {
                e.Handled = true;
                Commit();
            }
            else if (e.Key == VirtualKey.Escape && IsDirty)
            {
                e.Handled = true;
                Revert();
            }
        };

        // Order: Save (checkmark, left) -> Cancel (cross, right).
        _saveBtn = UiHelpers.MakeBorderlessIconButton("\uE73E", Strings.ActionSave(), 15);
        _saveBtn.Click += (_, _) => Commit();

        _cancelBtn = UiHelpers.MakeBorderlessIconButton("\uE711", Strings.ActionCancel(), 15);
        _cancelBtn.Click += (_, _) => Revert();

        SetColumn(_input, 0);
        SetColumn(_saveBtn, 1);
        SetColumn(_cancelBtn, 2);

        Children.Add(_input);
        Children.Add(_saveBtn);
        Children.Add(_cancelBtn);
        UpdateButtons();
    }

    public void SetValue(string value, bool force = false)
    {
        string next = value ?? string.Empty;
        if (!force && IsDirty && _input.FocusState != FocusState.Unfocused)
        {
            _committedValue = next;
            return;
        }
        _committedValue = next;
        _suppressChanged = true;
        _input.Text = next;
        _suppressChanged = false;
        UpdateButtons();
    }

    public void SetReadOnly(bool readOnly)
    {
        _input.IsReadOnly = readOnly;
        UpdateButtons();
    }

    private void Commit()
    {
        string value = _input.Text.Trim();
        _committedValue = value;
        _suppressChanged = true;
        _input.Text = value;
        _suppressChanged = false;
        UpdateButtons();
        SaveRequested?.Invoke(value);
    }

    private void Revert()
    {
        _suppressChanged = true;
        _input.Text = _committedValue;
        _suppressChanged = false;
        UpdateButtons();
    }

    private void UpdateButtons()
    {
        bool editable = !_input.IsReadOnly;
        _saveBtn.Visibility = editable ? Visibility.Visible : Visibility.Collapsed;
        _cancelBtn.Visibility = editable ? Visibility.Visible : Visibility.Collapsed;
        _saveBtn.IsEnabled = editable && IsDirty;
        _cancelBtn.IsEnabled = editable && IsDirty;
    }
}
