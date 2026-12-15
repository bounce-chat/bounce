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

namespace Bounce.Views;

/// <summary>
/// Section 6.8 Settings (all controls write immediately, separated by consistent dividers):
/// 1. Profile (no section heading; 180px clickable hero avatar + pencil badge + inline name)
/// 2. Disappearing Messages defaults
/// 3. Privacy (Read receipts, Typing indicators, Auto-join groups)
/// 4. New Group Defaults (3 restriction toggles)
/// 5. Security (status, desktop/unprotected help, Set/Change/Remove password, Recovery code)
/// 6. Appearance (3-way Theme picker, 31-language picker)
/// 7. Platform Settings (System tray immediate toggle)
/// 8. About (engine.VersionString())
/// </summary>
public sealed class SettingsView : Grid
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly nint _hwnd;
    private readonly StackPanel _content;

    public event Action? BackRequested;

    public SettingsView(AppController ctrl, OverlayHost overlays, nint hwnd)
    {
        _ctrl = ctrl;
        _overlays = overlays;
        _hwnd = hwnd;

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
        var title = new TextBlock { Text = Strings.SettingsTitle(), FontSize = 18, FontWeight = FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(backBtn, 0);
        Grid.SetColumn(title, 1);
        header.Children.Add(backBtn);
        header.Children.Add(title);

        _content = new StackPanel
        {
            MaxWidth = 560,
            Padding = new Thickness(24, 20, 24, 36),
            Spacing = 10,
            HorizontalAlignment = HorizontalAlignment.Center,
        };
        var scroll = new ScrollViewer
        {
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
            Content = _content,
        };

        Grid.SetRow(header, 0);
        Grid.SetRow(scroll, 1);
        Children.Add(header);
        Children.Add(scroll);

        Refresh();
    }

    public void Refresh()
    {
        _content.Children.Clear();
        var profile = _ctrl.Store.Profile;
        var s = _ctrl.Store.Settings;
        var sec = _ctrl.Store.SecurityStatus;

        // 1. Profile edit section (top of screen, NO section heading)
        var avatar = new AvatarControl(180) { HorizontalAlignment = HorizontalAlignment.Center };
        avatar.Update(profile?.ID ?? EngineConstants.NilId, profile?.Name ?? string.Empty, profile?.LatestImageId, _ctrl.Images, showEditBadge: true);
        avatar.Tapped += async (_, _) =>
        {
            string? path = await UiHelpers.PickImageFileAsync(_hwnd);
            if (string.IsNullOrEmpty(path)) return;
            var (bytes, err) = await UiHelpers.ReadAndValidateAvatarAsync(path);
            if (!string.IsNullOrEmpty(err) || bytes is null)
            {
                await _overlays.ShowAlertAsync(Strings.SettingsChangePhoto(), err);
                return;
            }
            NativeEngine.UpdateProfileImage(bytes, string.Empty);
        };
        _content.Children.Add(avatar);

        _content.Children.Add(new TextBlock { Text = Strings.SettingsYourName(), FontSize = 12, Opacity = 0.75 });
        var nameEdit = new InlineEditControl(Strings.SettingsYourName());
        nameEdit.SetValue(profile?.Name ?? string.Empty, force: true);
        nameEdit.SaveRequested += val =>
        {
            if (!string.IsNullOrWhiteSpace(val))
            {
                NativeEngine.Command("UpdateProfileName", new { NewName = val, ActionID = string.Empty });
            }
        };
        _content.Children.Add(nameEdit);

        // 2. Disappearing Messages
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.SettingsDisappearing(), FontSize = 16, FontWeight = FontWeights.SemiBold });
        _content.Children.Add(new TextBlock { Text = Strings.SettingsDisappearingHelp(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap });
        _content.Children.Add(BuildRetentionRow(Strings.SettingsDefaultDmRetention(), s.DefaultDMRetention,
            val => NativeEngine.Command("SetNewDMRetention", new { Value = val })));
        _content.Children.Add(BuildRetentionRow(Strings.SettingsDefaultGroupRetention(), s.DefaultGroupRetention,
            val => NativeEngine.Command("SetNewGroupRetention", new { Value = val })));

        // 3. Privacy
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.SettingsPrivacy(), FontSize = 16, FontWeight = FontWeights.SemiBold });

        var rrToggle = new ToggleSwitch { Header = Strings.SettingsReadReceipts(), IsOn = s.DefaultSendReadReceipts };
        rrToggle.Toggled += (_, _) => NativeEngine.Command("SetReadReceiptsByDefault", new { Value = rrToggle.IsOn });
        _content.Children.Add(rrToggle);
        _content.Children.Add(new TextBlock { Text = Strings.SettingsReadReceiptsHelp(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap });

        var tiToggle = new ToggleSwitch { Header = Strings.SettingsTypingIndicators(), IsOn = s.DefaultSendTypingIndicators };
        tiToggle.Toggled += (_, _) => NativeEngine.Command("SetTypingIndicatorsByDefault", new { Value = tiToggle.IsOn });
        _content.Children.Add(tiToggle);
        _content.Children.Add(new TextBlock { Text = Strings.SettingsTypingIndicatorsHelp(), FontSize = 12, Opacity = 0.7, TextWrapping = TextWrapping.Wrap });

        var ajCombo = new ComboBox { Header = Strings.SettingsAutoJoin(), HorizontalAlignment = HorizontalAlignment.Stretch };
        ajCombo.Items.Add(Strings.SettingsAutoJoinKnown());
        ajCombo.Items.Add(Strings.SettingsAutoJoinNever());
        ajCombo.Items.Add(Strings.SettingsAutoJoinAlways());
        ajCombo.SelectedIndex = Math.Clamp(s.AutoJoinGroups, 0, 2);
        ajCombo.SelectionChanged += (_, _) => NativeEngine.Command("SetAutoJoinGroups", new { Value = ajCombo.SelectedIndex });
        _content.Children.Add(ajCombo);

        // 4. New Group Defaults
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.SettingsNewGroupDefaults(), FontSize = 16, FontWeight = FontWeights.SemiBold });

        var ng1 = new ToggleSwitch { Header = Strings.NewGroupRestrictUserManagement(), IsOn = s.NewGroupRestrictUserManagement };
        ng1.Toggled += (_, _) => NativeEngine.Command("SetNewGroupRestrictUserManagement", new { Value = ng1.IsOn });
        var ng2 = new ToggleSwitch { Header = Strings.NewGroupRestrictGroupEdits(), IsOn = s.NewGroupRestrictGroupEdits };
        ng2.Toggled += (_, _) => NativeEngine.Command("SetNewGroupRestrictGroupEdits", new { Value = ng2.IsOn });
        var ng3 = new ToggleSwitch { Header = Strings.NewGroupRestrictPosting(), IsOn = s.NewGroupRestrictPosting };
        ng3.Toggled += (_, _) => NativeEngine.Command("SetNewGroupRestrictPosting", new { Value = ng3.IsOn });
        _content.Children.Add(ng1);
        _content.Children.Add(ng2);
        _content.Children.Add(ng3);

        // 5. Security
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.SecurityTitle(), FontSize = 16, FontWeight = FontWeights.SemiBold });

        bool canRecover = sec.KeystoreUsed || sec.PasswordSet;
        string statusLine = (sec.KeystoreUsed, sec.PasswordSet) switch
        {
            (true, true) => Strings.SecurityStatusKeystorePassword(),
            (true, false) => Strings.SecurityStatusKeystore(),
            (false, true) => Strings.SecurityStatusPassword(),
            _ => Strings.SecurityStatusNone(),
        };
        string helpLine = canRecover ? Strings.SecurityHelpDesktop() : Strings.SecurityHelpUnprotected();

        _content.Children.Add(new TextBlock { Text = statusLine, FontWeight = FontWeights.SemiBold, TextWrapping = TextWrapping.Wrap });
        _content.Children.Add(new TextBlock { Text = helpLine, FontSize = 12, Opacity = 0.75, TextWrapping = TextWrapping.Wrap });

        var pwBtnRow = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8 };
        var setPwBtn = new Button { Content = sec.PasswordSet ? Strings.SecurityChangePassword() : Strings.SecuritySetPassword() };
        setPwBtn.Click += (_, _) => OpenSetPasswordFlow(sec);
        pwBtnRow.Children.Add(setPwBtn);

        if (sec.PasswordSet)
        {
            var remPwBtn = new Button { Content = Strings.SecurityRemovePassword() };
            remPwBtn.Click += (_, _) => OpenRemovePasswordFlow(sec);
            pwBtnRow.Children.Add(remPwBtn);
        }
        _content.Children.Add(pwBtnRow);

        bool hasRec = sec.RecoveryCodeCreatedAt != 0;
        string recStatus = !canRecover
            ? Strings.SecurityRecoveryUnavailable()
            : (hasRec ? Strings.SecurityRecoveryCreated(DateFormatting.FormatDateOnly(sec.RecoveryCodeCreatedAt)) : Strings.SecurityRecoveryNone());
        _content.Children.Add(new TextBlock { Text = recStatus, FontSize = 13, Opacity = 0.85, TextWrapping = TextWrapping.Wrap, Margin = new Thickness(0, 6, 0, 0) });

        var recBtn = new Button
        {
            Content = hasRec ? Strings.SecurityCreateNewCode() : Strings.SecurityCreateCode(),
            IsEnabled = canRecover,
        };
        recBtn.Click += (_, _) => OpenCreateRecoveryCodeFlow(sec.PasswordSet, hasRec);
        _content.Children.Add(recBtn);

        // 6. Appearance (3-way Theme + 31-language picker)
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.SettingsAppearance(), FontSize = 16, FontWeight = FontWeights.SemiBold });

        var themeCombo = new ComboBox { Header = Strings.SettingsTheme(), HorizontalAlignment = HorizontalAlignment.Stretch };
        themeCombo.Items.Add(new ComboBoxItem { Content = Strings.SettingsThemeSystem(), Tag = "system" });
        themeCombo.Items.Add(new ComboBoxItem { Content = Strings.SettingsThemeLight(), Tag = "light" });
        themeCombo.Items.Add(new ComboBoxItem { Content = Strings.SettingsThemeDark(), Tag = "dark" });
        themeCombo.SelectedIndex = _ctrl.Prefs.Theme switch { "light" => 1, "dark" => 2, _ => 0 };
        themeCombo.SelectionChanged += (_, _) =>
        {
            if (themeCombo.SelectedItem is ComboBoxItem ci && ci.Tag is string t && t != _ctrl.Prefs.Theme)
            {
                _ctrl.SetTheme(t);
            }
        };
        _content.Children.Add(themeCombo);

        var langCombo = UiHelpers.BuildLanguageComboBox(Strings.SettingsLanguage(), tag => _ctrl.SetLocale(tag));
        _content.Children.Add(langCombo);

        // 7. Platform Settings (System tray — applies immediately)
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.SettingsDesktop(), FontSize = 16, FontWeight = FontWeights.SemiBold });
        var trayToggle = new ToggleSwitch { Header = Strings.SettingsSystemTray(), IsOn = _ctrl.Prefs.SystemTray };
        trayToggle.Toggled += (_, _) => _ctrl.SetSystemTray(trayToggle.IsOn);
        _content.Children.Add(trayToggle);

        // 8. About
        _content.Children.Add(UiHelpers.MakeDivider());
        _content.Children.Add(new TextBlock { Text = Strings.SettingsAbout(), FontSize = 16, FontWeight = FontWeights.SemiBold });
        _content.Children.Add(new TextBlock
        {
            Text = NativeEngine.VersionString(),
            IsTextSelectionEnabled = true,
            Opacity = 0.8,
            TextWrapping = TextWrapping.Wrap,
        });
    }

    private UIElement BuildRetentionRow(string label, long currentSeconds, Action<long> onPicked)
    {
        var stack = new StackPanel { Spacing = 4 };
        stack.Children.Add(new TextBlock { Text = label, FontSize = 13 });
        var btn = new Button
        {
            Content = DateFormatting.FormatRetentionLabel(currentSeconds),
            HorizontalAlignment = HorizontalAlignment.Stretch,
            HorizontalContentAlignment = HorizontalAlignment.Left,
        };
        btn.Click += async (_, _) =>
        {
            var opts = DateFormatting.RetentionOptions();
            int idx = await _overlays.ShowPickerAsync(label, opts.Select(o => o.Label).ToList(), opts.ToList().FindIndex(o => o.Seconds == currentSeconds));
            if (idx >= 0) onPicked(opts[idx].Seconds);
        };
        stack.Children.Add(btn);
        return stack;
    }

    private void OpenSetPasswordFlow(SecurityStatusDto sec)
    {
        bool wasSet = sec.PasswordSet;
        bool wasUnwrapped = !sec.KeystoreUsed && !sec.PasswordSet;
        bool hasRec = sec.RecoveryCodeCreatedAt != 0;

        _overlays.ShowPasswordDialog(hasCurrentPassword: wasSet, isRemove: false, isUnwrapped: wasUnwrapped, async (cur, nw) =>
        {
            var tcs = new TaskCompletionSource<ActionResultDto>();
            string aid = _ctrl.RegisterAction(res => tcs.TrySetResult(res));
            NativeEngine.Command("SetPassword", new { CurrentPassword = cur, NewPassword = nw, ActionID = aid });
            var res = await tcs.Task;
            if (!res.OK) return DateFormatting.FormatActionError(res.ErrorCode, res.Error);

            // Show Password Set dialog offering immediate recovery code creation if none exists.
            _ = ShowPasswordSetFollowUpAsync(wasSet, wasUnwrapped, hasRec, nw);
            return string.Empty;
        });
    }

    private async Task ShowPasswordSetFollowUpAsync(bool wasSet, bool wasUnwrapped, bool hasRec, string newPassword)
    {
        string title = wasSet ? Strings.SecurityPasswordChangedTitle() : Strings.SecurityPasswordSetTitle();
        string body = wasSet
            ? Strings.SecurityPasswordChanged()
            : (wasUnwrapped ? Strings.SecurityPasswordSetRestart() : Strings.SecurityPasswordSet());

        if (!hasRec && !wasUnwrapped)
        {
            var (createNow, _) = await _overlays.ShowConfirmAsync(title, body, Strings.SecurityCreateCode());
            if (createNow)
            {
                await RunCreateRecoveryCodeAsync(newPassword);
            }
        }
        else
        {
            await _overlays.ShowAlertAsync(title, body);
        }
    }

    private void OpenRemovePasswordFlow(SecurityStatusDto sec)
    {
        _overlays.ShowPasswordDialog(hasCurrentPassword: true, isRemove: true, isUnwrapped: !sec.KeystoreUsed, async (cur, _) =>
        {
            var tcs = new TaskCompletionSource<ActionResultDto>();
            string aid = _ctrl.RegisterAction(res => tcs.TrySetResult(res));
            NativeEngine.Command("SetPassword", new { CurrentPassword = cur, NewPassword = string.Empty, ActionID = aid });
            var res = await tcs.Task;
            return res.OK ? string.Empty : DateFormatting.FormatActionError(res.ErrorCode, res.Error);
        });
    }

    public void OpenCreateRecoveryCodeFlow(bool passwordSet, bool replacing)
    {
        _overlays.ShowCreateRecoveryCodeDialog(passwordSet, replacing, async password =>
            await RunCreateRecoveryCodeAsync(password));
    }

    private async Task<string> RunCreateRecoveryCodeAsync(string password)
    {
        string? receivedCode = null;
        var tcs = new TaskCompletionSource<ActionResultDto>();
        string aid = _ctrl.RegisterRecoveryCode(
            onCode: code => receivedCode = code,
            onResult: res => tcs.TrySetResult(res));
        NativeEngine.Command("CreateRecoveryCode", new { Password = password, ActionID = aid });
        var res = await tcs.Task;
        if (!res.OK)
        {
            return DateFormatting.FormatActionError(res.ErrorCode, res.Error);
        }
        if (!string.IsNullOrEmpty(receivedCode))
        {
            _overlays.ShowYourRecoveryCode(receivedCode);
        }
        return string.Empty;
    }
}
