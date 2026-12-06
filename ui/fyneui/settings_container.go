package fyneui

import (
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
)

var defaultOn = i18n.OverrideDefault(i18n.OverrideOn())
var defaultOff = i18n.OverrideDefault(i18n.OverrideOff())
var on = i18n.OverrideOn()
var off = i18n.OverrideOff()

var whenKnowEveryone = i18n.SettingsAutoJoinKnown()
var never = i18n.SettingsAutoJoinNever()
var always = i18n.SettingsAutoJoinAlways()
var autoAcceptGroupInviteSelections = []string{whenKnowEveryone, never, always}

var autoJoinGroupLabels = map[int]string{
	chat.OnlyAutoJoinGroupsWithNoNewUsers: whenKnowEveryone,
	chat.NeverAutoJoinGroups:              never,
	chat.AlwaysAutoJoinGroups:             always,
}

var autoJoinGroupValues = map[string]int{
	whenKnowEveryone: chat.OnlyAutoJoinGroupsWithNoNewUsers,
	never:            chat.NeverAutoJoinGroups,
	always:           chat.AlwaysAutoJoinGroups,
}

var themeSystemLabel = i18n.SettingsThemeSystem()
var themeLightLabel = i18n.SettingsThemeLight()
var themeDarkLabel = i18n.SettingsThemeDark()
var themeSelections = []string{themeSystemLabel, themeLightLabel, themeDarkLabel}

func refreshLocalizedGlobals() {
	refreshRetentionGlobals()

	defaultOn = i18n.OverrideDefault(i18n.OverrideOn())
	defaultOff = i18n.OverrideDefault(i18n.OverrideOff())
	on = i18n.OverrideOn()
	off = i18n.OverrideOff()

	whenKnowEveryone = i18n.SettingsAutoJoinKnown()
	never = i18n.SettingsAutoJoinNever()
	always = i18n.SettingsAutoJoinAlways()
	autoAcceptGroupInviteSelections = []string{whenKnowEveryone, never, always}
	autoJoinGroupLabels = map[int]string{
		chat.OnlyAutoJoinGroupsWithNoNewUsers: whenKnowEveryone,
		chat.NeverAutoJoinGroups:              never,
		chat.AlwaysAutoJoinGroups:             always,
	}
	autoJoinGroupValues = map[string]int{
		whenKnowEveryone: chat.OnlyAutoJoinGroupsWithNoNewUsers,
		never:            chat.NeverAutoJoinGroups,
		always:           chat.AlwaysAutoJoinGroups,
	}

	themeSystemLabel = i18n.SettingsThemeSystem()
	themeLightLabel = i18n.SettingsThemeLight()
	themeDarkLabel = i18n.SettingsThemeDark()
	themeSelections = []string{themeSystemLabel, themeLightLabel, themeDarkLabel}
}

type settings struct {
	profileNameEntry                      *widget.Entry
	profileIcon                           *defaultImage
	sendReadReceiptsByDefault             *widget.Check
	sendTypingIndicatorsByDefault         *widget.Check
	defaultNewDMRetention                 *widget.Select
	defaultNewGroupRetention              *widget.Select
	defaultNewGroupRestrictUserManagement *widget.Check
	defaultNewGroupRestrictGroupEdits     *widget.Check
	defaultNewGroupRestrictPosting        *widget.Check
	autoAcceptGroupInvites                *widget.Select
	themeSelect                           *widget.Select
	languageSelect                        *widget.Select
	sysTray                               *widget.Check
	securityStatus                        *widget.Label
	setPassword                           *widget.Button
	removePassword                        *widget.Button
	recoveryCodeStatus                    *widget.Label
	createRecoveryCode                    *widget.Button
}

func (ui *ui) refreshSettingsWidgets() {
	if ui.state.profile != nil {
		ui.widgets.settings.profileIcon.id = ui.state.profile.id
		ui.widgets.settings.profileIcon.images = ui.state.profile.images
		ui.widgets.settings.profileIcon.foregroundText.Text = ui.state.profile.initials
		ui.widgets.settings.profileIcon.setBackground()
		ui.widgets.settings.profileIcon.Refresh()

		ui.widgets.settings.profileNameEntry.Text = ui.state.profile.getDisplayName()
		ui.widgets.settings.profileNameEntry.Refresh()
		ui.widgets.settings.profileNameEntry.FocusLost()
	}

	ui.widgets.settings.sendReadReceiptsByDefault.Checked = ui.state.settings.DefaultSendReadReceipts
	ui.widgets.settings.sendReadReceiptsByDefault.Refresh()
	ui.widgets.settings.sendTypingIndicatorsByDefault.Checked = ui.state.settings.DefaultSendTypingIndicators
	ui.widgets.settings.sendTypingIndicatorsByDefault.Refresh()
	ui.widgets.settings.defaultNewDMRetention.Selected = getRetentionName(ui.state.settings.DefaultDMRetention)
	ui.widgets.settings.defaultNewDMRetention.Refresh()

	ui.widgets.settings.autoAcceptGroupInvites.Selected = getAutoJoinLabel(ui.state.settings.AutoJoinGroups)
	ui.widgets.settings.autoAcceptGroupInvites.Refresh()
	ui.widgets.settings.defaultNewGroupRetention.Selected = getRetentionName(ui.state.settings.DefaultGroupRetention)
	ui.widgets.settings.defaultNewGroupRetention.Refresh()
	ui.widgets.settings.defaultNewGroupRestrictUserManagement.Checked = ui.state.settings.NewGroupRestrictUserManagement
	ui.widgets.settings.defaultNewGroupRestrictUserManagement.Refresh()
	ui.widgets.settings.defaultNewGroupRestrictGroupEdits.Checked = ui.state.settings.NewGroupRestrictGroupEdits
	ui.widgets.settings.defaultNewGroupRestrictGroupEdits.Refresh()
	ui.widgets.settings.defaultNewGroupRestrictPosting.Checked = ui.state.settings.NewGroupRestrictPosting
	ui.widgets.settings.defaultNewGroupRestrictPosting.Refresh()
	ui.widgets.settings.themeSelect.Selected = themeLabelForMode(ui.currentThemeMode())
	ui.widgets.settings.themeSelect.Refresh()
	ui.widgets.settings.languageSelect.Selected = ui.currentLocaleLabel()
	ui.widgets.settings.languageSelect.Refresh()
	ui.widgets.settings.sysTray.Checked = ui.app.Preferences().Bool(sysTray)
	ui.widgets.settings.sysTray.Refresh()
	ui.refreshSecurity()
}

func (ui *ui) showSettings() {
	ui.refreshSettingsWidgets()

	if fyne.CurrentDevice().IsMobile() {
		ui.state.viewStack = append(ui.state.viewStack, view{viewType: viewTypeSettings})
	}
	ui.setContent(viewTypeSettings, ui.views.settings)
}

func (ui *ui) buildSettings() {
	disappearingLabel := widget.NewLabel(i18n.SettingsDisappearing())
	disappearingLabel.TextStyle = fyne.TextStyle{Bold: true}

	privacyLabel := widget.NewLabel(i18n.SettingsPrivacy())
	privacyLabel.TextStyle = fyne.TextStyle{Bold: true}

	groupSettingsLabel := widget.NewLabel(i18n.SettingsNewGroupDefaults())
	groupSettingsLabel.TextStyle = fyne.TextStyle{Bold: true}

	securitySettingsLabel := widget.NewLabel(i18n.SecurityTitle())
	securitySettingsLabel.TextStyle = fyne.TextStyle{Bold: true}

	appearanceLabel := widget.NewLabel(i18n.SettingsAppearance())
	appearanceLabel.TextStyle = fyne.TextStyle{Bold: true}

	aboutLabel := widget.NewLabel(i18n.SettingsAbout())
	aboutLabel.TextStyle = fyne.TextStyle{Bold: true}

	var closeBar fyne.CanvasObject
	if fyne.CurrentDevice().IsMobile() {
		closeButton := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
			ui.mobileBack()
		})
		closeButton.Importance = widget.LowImportance

		closeBar = container.New(
			layout.NewBorderLayout(nil, nil, closeButton, nil),
			closeButton,
		)
	} else {
		closeButton := widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
			ui.showMainContainer()
		})
		closeButton.Importance = widget.LowImportance

		closeBar = container.New(
			layout.NewBorderLayout(nil, nil, nil, closeButton),
			closeButton,
		)
	}

	profileIcon := newDefaultImage(chat.NilID, []chat.ID{}, "", 96, ui.bounce.GetFileData, func() {
		dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if reader == nil {
				return
			}
			if err != nil {
				log.WithFields(log.Fields{"error": err.Error()}).Debug("error selecting new profile image")
				return
			}
			size, reader, err := fileSizeInReader(reader)
			if err != nil {
				log.WithFields(log.Fields{"error": err.Error()}).Error("error getting file size")
				reader.Close()
				return
			}
			if size > chat.EmbeddedFileLimit {
				ui.showDialog(dialog.NewError(errors.New(i18n.ConvImageTooLarge()), ui.window), nil)
				reader.Close()
				return
			}
			data, err := io.ReadAll(reader)
			reader.Close()
			if err != nil {
				log.WithFields(log.Fields{"error": err.Error()}).Debug("error reading new profile image")
				return
			}
			ui.bounce.UpdateProfileImage(data, chat.NilID)
		}, ui.window).Show()
	})

	profileNameEntry := widget.NewEntry()
	profileNameEntry.SetPlaceHolder(i18n.SettingsYourName())
	profileNameEntry.OnChanged = func(str string) {
		if trimmed := strings.TrimLeftFunc(str, unicode.IsSpace); trimmed != str {
			str = trimmed
			profileNameEntry.CursorRow = 0
			profileNameEntry.CursorColumn = 0
		}
		profileNameEntry.Text = str
		if utf8.RuneCountInString(str) > chat.MaximumNameLength {
			runes := []rune(str)
			profileNameEntry.Text = string(runes[0:chat.MaximumNameLength])
		}
		profileNameEntry.Refresh()
	}

	saveName := func() {
		trimmed := strings.TrimSpace(profileNameEntry.Text)
		if trimmed == "" {
			return
		}
		ui.bounce.UpdateProfileName(trimmed, ui.onActionError("", nil))
	}
	profileNameEntry.OnSubmitted = func(string) { saveName() }
	saveProfileButton := widget.NewButton(i18n.ActionSave(), saveName)
	saveProfileButton.Importance = widget.HighImportance

	ui.widgets.settings = &settings{
		profileIcon:                           profileIcon,
		profileNameEntry:                      profileNameEntry,
		sendReadReceiptsByDefault:             widget.NewCheck(i18n.SettingsReadReceipts(), func(v bool) { ui.bounce.SetReadReceiptsByDefault(v) }),
		sendTypingIndicatorsByDefault:         widget.NewCheck(i18n.SettingsTypingIndicators(), func(v bool) { ui.bounce.SetTypingIndicatorsByDefault(v) }),
		defaultNewDMRetention:                 widget.NewSelect(retentionSelections, ui.sendDefaultDMRetentionSelection),
		defaultNewGroupRetention:              widget.NewSelect(retentionSelections, ui.sendDefaultGroupRetentionSelection),
		defaultNewGroupRestrictUserManagement: widget.NewCheck(i18n.NewGroupRestrictUserManagement(), func(v bool) { ui.bounce.SetNewGroupRestrictUserManagement(v) }),
		defaultNewGroupRestrictGroupEdits:     widget.NewCheck(i18n.NewGroupRestrictGroupEdits(), func(v bool) { ui.bounce.SetNewGroupRestrictGroupEdits(v) }),
		defaultNewGroupRestrictPosting:        widget.NewCheck(i18n.NewGroupRestrictPosting(), func(v bool) { ui.bounce.SetNewGroupRestrictPosting(v) }),
		autoAcceptGroupInvites:                widget.NewSelect(autoAcceptGroupInviteSelections, ui.sendDefaultAutoJoinGroups),
		themeSelect:                           widget.NewSelect(themeSelections, ui.setThemeSelection),
		languageSelect:                        ui.newLanguageSelect(),
		sysTray:                               widget.NewCheck(i18n.SettingsSystemTray(), ui.setSysTray),
	}
	ui.buildSecurity()

	securityHelp := widget.NewLabel(i18n.SecurityHelpDesktop())
	if fyne.CurrentDevice().IsMobile() {
		securityHelp.SetText(i18n.SecurityHelpMobile())
	}
	securityHelp.Wrapping = fyne.TextWrapWord

	versionText := ui.bounce.VersionString()

	allSettings := container.NewVBox(
		container.NewCenter(profileIcon),
		container.NewBorder(nil, nil, nil, saveProfileButton, profileNameEntry),
		disappearingLabel,
		container.NewHBox(
			widget.NewLabel(i18n.SettingsDefaultDmRetention()),
			ui.widgets.settings.defaultNewDMRetention,
		),
		container.NewHBox(
			widget.NewLabel(i18n.SettingsDefaultGroupRetention()),
			ui.widgets.settings.defaultNewGroupRetention,
		),
		privacyLabel,
		ui.widgets.settings.sendReadReceiptsByDefault,
		ui.widgets.settings.sendTypingIndicatorsByDefault,
		container.NewHBox(
			widget.NewLabel(i18n.SettingsAutoJoin()),
			ui.widgets.settings.autoAcceptGroupInvites,
		),
		groupSettingsLabel,
		ui.widgets.settings.defaultNewGroupRestrictUserManagement,
		ui.widgets.settings.defaultNewGroupRestrictGroupEdits,
		ui.widgets.settings.defaultNewGroupRestrictPosting,
		securitySettingsLabel,
		ui.widgets.settings.securityStatus,
		securityHelp,
		container.NewHBox(
			ui.widgets.settings.setPassword,
			ui.widgets.settings.removePassword,
		),
		container.NewHBox(
			ui.widgets.settings.recoveryCodeStatus,
			ui.widgets.settings.createRecoveryCode,
		),
		appearanceLabel,
		container.NewHBox(
			widget.NewLabel(i18n.SettingsTheme()),
			ui.widgets.settings.themeSelect,
		),
		container.NewHBox(
			widget.NewLabel(i18n.SettingsLanguage()),
			ui.widgets.settings.languageSelect,
		),
	)
	if !fyne.CurrentDevice().IsMobile() {
		allSettings.Add(ui.widgets.settings.sysTray)
	}
	allSettings.Add(aboutLabel)
	allSettings.Add(widget.NewLabel(versionText))

	ui.views.settings = container.New(
		layout.NewBorderLayout(closeBar, nil, nil, nil),
		closeBar,
		container.NewVScroll(allSettings),
	)
}

func (ui *ui) sendDefaultGroupRetentionSelection(selection string) {
	value, ok := retentionValues[selection]
	if !ok {
		log.WithFields(log.Fields{
			"selection": selection,
		}).Error("unsupported retention selection")
		return
	}
	ui.bounce.SetNewGroupRetention(value)
}

func (ui *ui) sendDefaultDMRetentionSelection(selection string) {
	value, ok := retentionValues[selection]
	if !ok {
		log.WithFields(log.Fields{
			"selection": selection,
		}).Error("unsupported retention selection")
		return
	}
	ui.bounce.SetNewDMRetention(value)
}

func (ui *ui) sendDefaultAutoJoinGroups(selection string) {
	value, ok := autoJoinGroupValues[selection]
	if !ok {
		log.WithFields(log.Fields{
			"selection": selection,
		}).Error("unsupported auto join group selection")
		return
	}
	ui.bounce.SetAutoJoinGroups(value)
}

func getAutoJoinLabel(setting int) string {
	autoJoinLabel, ok := autoJoinGroupLabels[setting]
	if !ok {
		return ""
	}
	return autoJoinLabel
}

func (ui *ui) SetSettings(settings chat.Settings) {
	fyne.DoAndWait(func() {
		updateReadReceipts := ui.state.settings.DefaultSendReadReceipts != settings.DefaultSendReadReceipts
		updateTypingIndicators := ui.state.settings.DefaultSendTypingIndicators != settings.DefaultSendTypingIndicators

		ui.state.settings = settings

		ui.widgets.settings.defaultNewDMRetention.Selected = getRetentionName(settings.DefaultDMRetention)
		ui.widgets.settings.defaultNewDMRetention.Refresh()

		ui.widgets.settings.defaultNewGroupRetention.Selected = getRetentionName(settings.DefaultGroupRetention)
		ui.widgets.settings.defaultNewGroupRetention.Refresh()

		ui.widgets.settings.autoAcceptGroupInvites.Selected = getAutoJoinLabel(settings.AutoJoinGroups)
		ui.widgets.settings.autoAcceptGroupInvites.Refresh()

		if updateReadReceipts {
			ui.widgets.settings.sendReadReceiptsByDefault.Checked = settings.DefaultSendReadReceipts
			ui.widgets.settings.sendReadReceiptsByDefault.Refresh()
			ui.threads.rangeFunc(func(t thread) {
				t.refreshReadReceiptSettingSelection(ui.readReceiptOverrideSelectionOptions())
			})
		}

		if updateTypingIndicators {
			ui.widgets.settings.sendTypingIndicatorsByDefault.Checked = settings.DefaultSendTypingIndicators
			ui.widgets.settings.sendTypingIndicatorsByDefault.Refresh()
			ui.threads.rangeFunc(func(t thread) {
				t.refreshTypingIndicatorSettingSelection(ui.typingIndicatorOverrideSelectionOptions())
			})
		}

		ui.widgets.settings.defaultNewGroupRestrictUserManagement.Checked = settings.NewGroupRestrictUserManagement
		ui.widgets.settings.defaultNewGroupRestrictUserManagement.Refresh()

		ui.widgets.settings.defaultNewGroupRestrictGroupEdits.Checked = settings.NewGroupRestrictGroupEdits
		ui.widgets.settings.defaultNewGroupRestrictGroupEdits.Refresh()

		ui.widgets.settings.defaultNewGroupRestrictPosting.Checked = settings.NewGroupRestrictPosting
		ui.widgets.settings.defaultNewGroupRestrictPosting.Refresh()
	})
}

func (ui *ui) currentThemeMode() string {
	mode := ui.app.Preferences().String(themeModePref)
	if mode == themeModeSystem || mode == themeModeLight || mode == themeModeDark {
		return mode
	}
	// Migrate legacy darkMode preference if present.
	if ui.app.Preferences().Bool(darkMode) {
		return themeModeDark
	}
	return themeModeSystem
}

func themeLabelForMode(mode string) string {
	switch mode {
	case themeModeLight:
		return themeLightLabel
	case themeModeDark:
		return themeDarkLabel
	default:
		return themeSystemLabel
	}
}

func (ui *ui) applyThemeMode(mode string) {
	switch mode {
	case themeModeDark:
		ui.app.Settings().SetTheme(&forcedVariant{Theme: theme.DefaultTheme(), force: true, variant: theme.VariantDark})
		setStatusBar(true)
	case themeModeLight:
		ui.app.Settings().SetTheme(&forcedVariant{Theme: theme.DefaultTheme(), force: true, variant: theme.VariantLight})
		setStatusBar(false)
	default:
		ui.app.Settings().SetTheme(&forcedVariant{Theme: theme.DefaultTheme(), force: false})
		setStatusBar(ui.app.Settings().ThemeVariant() == theme.VariantDark)
	}
}

func (ui *ui) setThemeSelection(selection string) {
	mode := themeModeSystem
	switch selection {
	case themeLightLabel:
		mode = themeModeLight
	case themeDarkLabel:
		mode = themeModeDark
	}
	ui.app.Preferences().SetString(themeModePref, mode)
	ui.applyThemeMode(mode)
	if fyne.CurrentDevice().IsMobile() {
		ui.views.main.Refresh()
		ui.views.newInstall.Refresh()
		ui.views.newSyncDevice.Refresh()
		ui.views.addSyncDevice.Refresh()
		ui.views.nameNewDevice.Refresh()
		ui.views.addUser.Refresh()
		ui.views.newProfileCreator.Refresh()
		ui.views.databaseLoading.Refresh()
		ui.views.devices.Refresh()
		ui.views.settings.Refresh()
		ui.views.newGroup.Refresh()
		ui.views.newDM.Refresh()
		ui.views.mobileMenu.Refresh()
		ui.containers.threads.Refresh()
	}
}

func (ui *ui) setSysTray(value bool) {
	ui.app.Preferences().SetBool(sysTray, value)
	ui.widgets.settings.sysTray.Checked = value
	ui.widgets.settings.sysTray.Refresh()
}

func (ui *ui) currentLocaleTag() string {
	saved := ui.app.Preferences().StringWithFallback(languagePref, "en")
	if loc, ok := i18n.LocaleByTag(saved); ok {
		return loc.Tag
	}
	return "en"
}

func (ui *ui) currentLocaleLabel() string {
	if loc, ok := i18n.LocaleByTag(ui.currentLocaleTag()); ok {
		return loc.Label()
	}
	if len(i18n.AvailableLocales) > 0 {
		return i18n.AvailableLocales[0].Label()
	}
	return "🇺🇸 English"
}

func (ui *ui) applyLocale(tag string) {
	if err := i18n.SetLocale(tag); err != nil {
		_ = i18n.SetLocale("en")
	}
	refreshLocalizedGlobals()
}

func (ui *ui) newLanguageSelect() *widget.Select {
	options := make([]string, len(i18n.AvailableLocales))
	for i, loc := range i18n.AvailableLocales {
		options[i] = loc.Label()
	}
	sel := widget.NewSelect(options, nil)
	sel.Selected = ui.currentLocaleLabel()
	sel.OnChanged = func(selected string) {
		for _, loc := range i18n.AvailableLocales {
			if loc.Label() == selected {
				if loc.Tag == ui.currentLocaleTag() {
					return
				}
				ui.app.Preferences().SetString(languagePref, loc.Tag)
				ui.applyLocale(loc.Tag)
				ui.rebuildLocalizedViews()
				return
			}
		}
	}
	return sel
}

func (ui *ui) rebuildLocalizedViews() {
	if ui.window != nil {
		ui.window.SetTitle(i18n.AppName())
	}
	if ui.bounce == nil {
		return
	}
	current := ui.state.currentView
	ui.buildMenu()
	ui.buildNewSyncDeviceWidgets()
	ui.buildNewInstall()
	ui.buildNewSyncDevice()
	ui.buildNameNewDevice()
	ui.buildAddUser()
	ui.buildNewProfileCreator()
	ui.buildDatabaseLoading()
	ui.buildDevices()
	ui.buildDisplaySyncString()
	ui.buildSettings()
	ui.buildNewGroup()
	ui.buildNewDM()
	ui.buildMobileMenu()

	switch current {
	case viewTypeNewInstall:
		ui.setContent(viewTypeNewInstall, ui.views.newInstall)
	case viewTypeSettings:
		ui.refreshSettingsWidgets()
		ui.setContent(viewTypeSettings, ui.views.settings)
	}
}

func (ui *ui) readReceiptOverrideSelectionOptions() []string {
	opts := []string{}
	if ui.state.settings.DefaultSendReadReceipts {
		opts = append(opts, defaultOn)
	} else {
		opts = append(opts, defaultOff)
	}
	opts = append(opts, on, off)
	return opts
}

func (ui *ui) typingIndicatorOverrideSelectionOptions() []string {
	opts := []string{}
	if ui.state.settings.DefaultSendTypingIndicators {
		opts = append(opts, defaultOn)
	} else {
		opts = append(opts, defaultOff)
	}
	opts = append(opts, on, off)
	return opts
}
