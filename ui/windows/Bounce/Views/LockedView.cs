using Bounce.Controls;
using Bounce.I18n;
using Bounce.Models;
using Bounce.Overlays;
using Bounce.Services;
using Microsoft.UI;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;
using Windows.System;
using Windows.UI;

namespace Bounce.Views;

/// <summary>
/// Implements Section 3 Startup, Unlock, Recovery, Dead End, and Open Failed screens.
/// Shows a neutral Opening/Loading state while chat.Open runs and until InitialState arrives.
/// </summary>
public sealed class LockedView : Grid
{
    private readonly AppController _ctrl;
    private readonly OverlayHost _overlays;
    private readonly Action _onQuitRequested;
    private readonly Border _card;
    private readonly StackPanel _content;

    public LockedView(AppController ctrl, OverlayHost overlays, Action onQuitRequested)
    {
        _ctrl = ctrl;
        _overlays = overlays;
        _onQuitRequested = onQuitRequested;

        HorizontalAlignment = HorizontalAlignment.Stretch;
        VerticalAlignment = VerticalAlignment.Stretch;

        _content = new StackPanel { Spacing = 14 };
        _card = new Border
        {
            MaxWidth = 440,
            MinWidth = 340,
            Padding = new Thickness(28),
            CornerRadius = new CornerRadius(12),
            Background = (Brush)Application.Current.Resources["CardBackgroundFillColorDefaultBrush"],
            BorderBrush = (Brush)Application.Current.Resources["CardStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(1),
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
            Child = _content,
        };
        Children.Add(_card);
        ShowLoading(Strings.StartupOpening());
    }

    public void ShowLoading(string message)
    {
        _content.Children.Clear();
        _content.Children.Add(new ProgressRing { IsActive = true, Width = 36, Height = 36, HorizontalAlignment = HorizontalAlignment.Center });
        _content.Children.Add(new TextBlock
        {
            Text = message,
            FontSize = 15,
            HorizontalAlignment = HorizontalAlignment.Center,
            Opacity = 0.85,
        });
    }

    public void RouteOpenFailure(string errorCode, string errorMessage)
    {
        switch (errorCode)
        {
            case EngineConstants.ErrorPasswordRequired:
                ShowUnlock(wrongPassword: false);
                break;
            case EngineConstants.ErrorWrongPassword:
                ShowUnlock(wrongPassword: true);
                break;
            case EngineConstants.ErrorKeystoreSecretMissing:
                ShowRecover(fromKeystoreLoss: true);
                break;
            case EngineConstants.ErrorKeyFileMissing:
                ShowDeadEnd(Strings.LockDeadEndKeyFileMissing());
                break;
            case EngineConstants.ErrorKeyFileDamaged:
                ShowDeadEnd(Strings.LockDeadEndKeyFileDamaged());
                break;
            case EngineConstants.ErrorKeystoreUnavailable:
                ShowRetryableFailure(Strings.LockKeystoreUnavailableTitle(), Strings.LockKeystoreUnavailable());
                break;
            default:
                ShowRetryableFailure(Strings.LockFailedTitle(), errorMessage);
                break;
        }
    }

    private void ShowUnlock(bool wrongPassword)
    {
        _content.Children.Clear();
        _content.Children.Add(new TextBlock { Text = Strings.LockUnlockTitle(), FontSize = 22, FontWeight = FontWeights.SemiBold });

        var pwBox = new PasswordBox { Header = Strings.LockPassword() };
        var errText = new TextBlock
        {
            Text = Strings.LockWrongPassword(),
            Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50)),
            TextWrapping = TextWrapping.Wrap,
            Visibility = wrongPassword ? Visibility.Visible : Visibility.Collapsed,
        };

        var unlockBtn = new Button
        {
            Content = Strings.LockUnlock(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        var forgotBtn = new HyperlinkButton
        {
            Content = Strings.LockForgotPassword(),
            HorizontalAlignment = HorizontalAlignment.Center,
        };
        forgotBtn.Click += (_, _) => ShowRecover(fromKeystoreLoss: false);

        async Task SubmitAsync()
        {
            string pw = pwBox.Password;
            ShowLoading(Strings.StartupOpening());
            var status = await _ctrl.OpenEngineAsync(pw);
            if (!status.Ok) RouteOpenFailure(status.ErrorCode, status.ErrorMessage);
            else ShowLoading(Strings.StartupLoading());
        }

        unlockBtn.Click += async (_, _) => await SubmitAsync();
        pwBox.KeyDown += async (_, e) =>
        {
            if (e.Key == VirtualKey.Enter)
            {
                e.Handled = true;
                await SubmitAsync();
            }
        };

        _content.Children.Add(pwBox);
        _content.Children.Add(errText);
        _content.Children.Add(unlockBtn);
        _content.Children.Add(forgotBtn);
        pwBox.Loaded += (_, _) => pwBox.Focus(FocusState.Programmatic);
    }

    private void ShowRecover(bool fromKeystoreLoss)
    {
        _content.Children.Clear();
        _content.Children.Add(new TextBlock { Text = Strings.LockRecoverTitle(), FontSize = 22, FontWeight = FontWeights.SemiBold });
        _content.Children.Add(new TextBlock
        {
            Text = fromKeystoreLoss ? Strings.LockRecoverKeystore() : Strings.LockRecoverForgotten(),
            TextWrapping = TextWrapping.Wrap,
            Opacity = 0.85,
        });

        var codeBox = new TextBox { Header = Strings.LockRecoveryCode(), FontFamily = new FontFamily("Consolas"), TextWrapping = TextWrapping.Wrap };
        var newPwBox = new PasswordBox { Header = Strings.LockNewPassword() };
        var confirmBox = new PasswordBox { Header = Strings.LockConfirmPassword() };
        var errText = new TextBlock
        {
            Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50)),
            TextWrapping = TextWrapping.Wrap,
            Visibility = Visibility.Collapsed,
        };

        var recoverBtn = new Button
        {
            Content = Strings.LockRecover(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        recoverBtn.Click += async (_, _) =>
        {
            string code = codeBox.Text.Trim();
            string newPw = newPwBox.Password;
            string confirm = confirmBox.Password;
            if (newPw != confirm)
            {
                errText.Text = Strings.LockPasswordsDiffer();
                errText.Visibility = Visibility.Visible;
                return;
            }
            recoverBtn.IsEnabled = false;
            errText.Visibility = Visibility.Collapsed;
            var res = await _ctrl.RecoverAsync(code, newPw);
            recoverBtn.IsEnabled = true;
            if (res.Ok)
            {
                ShowRecoveredConfirmation(newPw);
                return;
            }
            switch (res.ErrorCode)
            {
                case EngineConstants.ErrorMistypedRecoveryCode:
                    errText.Text = Strings.LockCodeMistyped();
                    errText.Visibility = Visibility.Visible;
                    break;
                case EngineConstants.ErrorWrongRecoveryCode:
                    errText.Text = Strings.LockCodeWrong();
                    errText.Visibility = Visibility.Visible;
                    break;
                case EngineConstants.ErrorNoRecoveryCode:
                    ShowDeadEnd(Strings.LockDeadEndNeverHadCode());
                    break;
                case EngineConstants.ErrorKeyFileMissing:
                    ShowDeadEnd(Strings.LockDeadEndKeyFileMissing());
                    break;
                case EngineConstants.ErrorKeyFileDamaged:
                    ShowDeadEnd(Strings.LockDeadEndKeyFileDamaged());
                    break;
                default:
                    errText.Text = Strings.LockRecoverFailed(res.ErrorMessage);
                    errText.Visibility = Visibility.Visible;
                    break;
            }
        };

        var noCodeBtn = new HyperlinkButton
        {
            Content = Strings.LockNoCode(),
            HorizontalAlignment = HorizontalAlignment.Center,
        };
        noCodeBtn.Click += (_, _) => ShowDeadEnd(Strings.LockDeadEndNoCode());

        _content.Children.Add(codeBox);
        _content.Children.Add(newPwBox);
        _content.Children.Add(confirmBox);
        _content.Children.Add(errText);
        _content.Children.Add(recoverBtn);
        _content.Children.Add(noCodeBtn);

        if (!fromKeystoreLoss)
        {
            var backBtn = new HyperlinkButton { Content = Strings.ActionBack(), HorizontalAlignment = HorizontalAlignment.Center };
            backBtn.Click += (_, _) => ShowUnlock(wrongPassword: false);
            _content.Children.Add(backBtn);
        }
    }

    private void ShowRecoveredConfirmation(string newPassword)
    {
        _content.Children.Clear();
        _content.Children.Add(new TextBlock { Text = Strings.LockRecoveredTitle(), FontSize = 22, FontWeight = FontWeights.SemiBold });
        _content.Children.Add(new TextBlock
        {
            Text = string.IsNullOrEmpty(newPassword) ? Strings.LockRecoveredNoPassword() : Strings.LockRecoveredPassword(),
            TextWrapping = TextWrapping.Wrap,
            Opacity = 0.85,
        });
        _content.Children.Add(new TextBlock
        {
            Text = Strings.LockRecoveredSettings(),
            TextWrapping = TextWrapping.Wrap,
            Opacity = 0.75,
            FontSize = 13,
        });

        var openBtn = new Button
        {
            Content = Strings.LockOpen(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        openBtn.Click += async (_, _) =>
        {
            ShowLoading(Strings.StartupOpening());
            var status = await _ctrl.OpenEngineAsync(newPassword);
            if (!status.Ok) RouteOpenFailure(status.ErrorCode, status.ErrorMessage);
            else ShowLoading(Strings.StartupLoading());
        };
        _content.Children.Add(openBtn);
    }

    private void ShowDeadEnd(string reason)
    {
        _content.Children.Clear();
        _content.Children.Add(new TextBlock { Text = Strings.LockDeadEndTitle(), FontSize = 22, FontWeight = FontWeights.SemiBold });
        _content.Children.Add(new TextBlock { Text = reason, TextWrapping = TextWrapping.Wrap, Opacity = 0.9 });
        _content.Children.Add(new TextBlock { Text = Strings.LockResetExplanation(), TextWrapping = TextWrapping.Wrap, Opacity = 0.75, FontSize = 13 });

        var errText = new TextBlock
        {
            Foreground = new SolidColorBrush(Color.FromArgb(255, 220, 60, 50)),
            TextWrapping = TextWrapping.Wrap,
            Visibility = Visibility.Collapsed,
        };

        var resetBtn = new Button
        {
            Content = Strings.LockReset(),
            Background = new SolidColorBrush(Color.FromArgb(255, 196, 43, 28)),
            Foreground = new SolidColorBrush(Colors.White),
            HorizontalAlignment = HorizontalAlignment.Stretch,
        };
        resetBtn.Click += async (_, _) =>
        {
            var (confirmed, _) = await _overlays.ShowConfirmAsync(
                Strings.LockResetConfirmTitle(),
                Strings.LockResetConfirmBody(),
                Strings.LockResetConfirm(),
                destructive: true);
            if (!confirmed) return;

            ShowLoading(Strings.StartupOpening());
            var r = await _ctrl.ResetAsync();
            if (!r.Ok)
            {
                ShowDeadEnd(reason);
                errText.Text = Strings.LockResetFailed(r.ErrorMessage);
                errText.Visibility = Visibility.Visible;
                return;
            }
            var openRes = await _ctrl.OpenEngineAsync(string.Empty);
            if (!openRes.Ok) RouteOpenFailure(openRes.ErrorCode, openRes.ErrorMessage);
            else ShowLoading(Strings.StartupLoading());
        };

        var quitBtn = new Button { Content = Strings.ActionQuit(), HorizontalAlignment = HorizontalAlignment.Stretch };
        quitBtn.Click += (_, _) => _onQuitRequested();

        _content.Children.Add(errText);
        _content.Children.Add(resetBtn);
        _content.Children.Add(quitBtn);
    }

    private void ShowRetryableFailure(string title, string body)
    {
        _content.Children.Clear();
        _content.Children.Add(new TextBlock { Text = title, FontSize = 22, FontWeight = FontWeights.SemiBold, TextWrapping = TextWrapping.Wrap });
        _content.Children.Add(new TextBlock { Text = body, TextWrapping = TextWrapping.Wrap, Opacity = 0.85 });

        var btnRow = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, Spacing = 8 };
        var quitBtn = new Button { Content = Strings.ActionQuit() };
        quitBtn.Click += (_, _) => _onQuitRequested();
        var retryBtn = new Button
        {
            Content = Strings.LockTryAgain(),
            Style = (Style)Application.Current.Resources["AccentButtonStyle"],
        };
        retryBtn.Click += async (_, _) =>
        {
            ShowLoading(Strings.StartupOpening());
            var status = await _ctrl.OpenEngineAsync(string.Empty);
            if (!status.Ok) RouteOpenFailure(status.ErrorCode, status.ErrorMessage);
            else ShowLoading(Strings.StartupLoading());
        };
        btnRow.Children.Add(quitBtn);
        btnRow.Children.Add(retryBtn);
        _content.Children.Add(btnRow);
    }
}
