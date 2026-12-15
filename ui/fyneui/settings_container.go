package fyneui

import (
	"errors"
	"io"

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
	profileNameRow                        *inlineEditRow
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
	securityHelp                          *widget.Label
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

		ui.widgets.settings.profileNameRow.resetValue(ui.state.profile.getDisplayName())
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
	ui.pushView(view{viewType: viewTypeSettings}, ui.views.settings)
}

func (ui *ui) buildSettings() {
	disappearingLabel := newSectionHeader(i18n.SettingsDisappearing())
	privacyLabel := newSectionHeader(i18n.SettingsPrivacy())
	groupSettingsLabel := newSectionHeader(i18n.SettingsNewGroupDefaults())
	securitySettingsLabel := newSectionHeader(i18n.SecurityTitle())
	appearanceLabel := newSectionHeader(i18n.SettingsAppearance())
	desktopLabel := newSectionHeader(i18n.SettingsDesktop())
	aboutLabel := newSectionHeader(i18n.SettingsAbout())

	closeBar := newScreenHeader(i18n.SettingsTitle(), func() {
		ui.navigateBack()
	})

	profileIcon := newDefaultImage(chat.NilID, []chat.ID{}, "", heroAvatarSize(), ui.bounce.GetFileData, func() {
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
				if reader != nil {
					reader.Close()
				}
				return
			}
			if size > chat.EmbeddedFileLimit {
				ui.showDialog(dialog.NewError(errors.New(i18n.ConvImageTooLarge()), ui.window), nil)
				reader.Close()
				return
			}
			data, err := io.ReadAll(io.LimitReader(reader, chat.EmbeddedFileLimit+1))
			reader.Close()
			if err != nil {
				log.WithFields(log.Fields{"error": err.Error()}).Debug("error reading new profile image")
				return
			}
			if int64(len(data)) > chat.EmbeddedFileLimit {
				ui.showDialog(dialog.NewError(errors.New(i18n.ConvImageTooLarge()), ui.window), nil)
				return
			}
			if _, _, err := decodeBoundedImage(data); err != nil {
				ui.showDialog(dialog.NewError(errors.New(i18n.ConvInvalidImage()), ui.window), nil)
				return
			}
			ui.bounce.UpdateProfileImage(data, ui.onActionError("", nil))
		}, ui.window).Show()
	})
	profileIcon.setEditable(true)

	profileNameRow := newInlineEditRow("", i18n.SettingsYourName(), chat.MaximumNameLength, false, true, func(name string) {
		ui.bounce.UpdateProfileName(name, ui.onActionError("", nil))
	})

	ui.widgets.settings = &settings{
		profileIcon:                           profileIcon,
		profileNameRow:                        profileNameRow,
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

	disappearingHelp := newHelpLabel(i18n.SettingsDisappearingHelp())
	readReceiptsHelp := newHelpLabel(i18n.SettingsReadReceiptsHelp())
	typingHelp := newHelpLabel(i18n.SettingsTypingIndicatorsHelp())
	deviceOnlyHelp := newHelpLabel(i18n.SettingsDeviceOnlyHelp())

	versionText := ui.bounce.VersionString()

	allSettings := container.NewVBox(
		container.NewCenter(profileIcon),
		widget.NewLabel(i18n.SettingsYourName()),
		profileNameRow.object(),
		widget.NewSeparator(),
		disappearingLabel,
		disappearingHelp,
		container.NewBorder(nil, nil, widget.NewLabel(i18n.SettingsDefaultDmRetention()), ui.widgets.settings.defaultNewDMRetention),
		container.NewBorder(nil, nil, widget.NewLabel(i18n.SettingsDefaultGroupRetention()), ui.widgets.settings.defaultNewGroupRetention),
		widget.NewSeparator(),
		privacyLabel,
		ui.widgets.settings.sendReadReceiptsByDefault,
		readReceiptsHelp,
		ui.widgets.settings.sendTypingIndicatorsByDefault,
		typingHelp,
		container.NewBorder(nil, nil, widget.NewLabel(i18n.SettingsAutoJoin()), ui.widgets.settings.autoAcceptGroupInvites),
		widget.NewSeparator(),
		groupSettingsLabel,
		ui.widgets.settings.defaultNewGroupRestrictUserManagement,
		ui.widgets.settings.defaultNewGroupRestrictGroupEdits,
		ui.widgets.settings.defaultNewGroupRestrictPosting,
		widget.NewSeparator(),
		securitySettingsLabel,
		ui.widgets.settings.securityStatus,
		ui.widgets.settings.securityHelp,
		container.NewHBox(
			ui.widgets.settings.setPassword,
			ui.widgets.settings.removePassword,
		),
		container.NewBorder(nil, nil, nil, ui.widgets.settings.createRecoveryCode, ui.widgets.settings.recoveryCodeStatus),
		widget.NewSeparator(),
		appearanceLabel,
		container.NewBorder(nil, nil, widget.NewLabel(i18n.SettingsTheme()), ui.widgets.settings.themeSelect),
		container.NewBorder(nil, nil, widget.NewLabel(i18n.SettingsLanguage()), ui.widgets.settings.languageSelect),
		deviceOnlyHelp,
	)
	if !fyne.CurrentDevice().IsMobile() {
		allSettings.Add(widget.NewSeparator())
		allSettings.Add(desktopLabel)
		allSettings.Add(ui.widgets.settings.sysTray)
	}
	allSettings.Add(widget.NewSeparator())
	allSettings.Add(aboutLabel)
	allSettings.Add(widget.NewLabel(versionText))

	ui.views.settings = container.New(
		layout.NewBorderLayout(closeBar, nil, nil, nil),
		closeBar,
		newCenteredColumnScroll(allSettings),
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
	ui.refreshAllViewsForTheme()
}

func (ui *ui) refreshAllViewsForTheme() {
	refresh := func(o fyne.CanvasObject) {
		if o != nil {
			o.Refresh()
		}
	}
	refresh(ui.containers.rootShell)
	refresh(ui.views.main)
	refresh(ui.views.newInstall)
	refresh(ui.views.newSyncDevice)
	refresh(ui.views.addSyncDevice)
	refresh(ui.views.nameNewDevice)
	refresh(ui.views.addUser)
	refresh(ui.views.newProfileCreator)
	refresh(ui.views.databaseLoading)
	refresh(ui.views.devices)
	refresh(ui.views.settings)
	refresh(ui.views.newGroup)
	refresh(ui.views.newDM)
	refresh(ui.views.mobileMenu)
	refresh(ui.containers.threads)
	if ui.state.openDesktopThread != chat.NilID {
		if t, ok := ui.threads.get(ui.state.openDesktopThread); ok && t.chatHistoryScroll() != nil {
			t.chatHistoryScroll().Refresh()
		}
	}
}

func (ui *ui) setSysTray(value bool) {
	ui.app.Preferences().SetBool(sysTray, value)
	ui.widgets.settings.sysTray.Checked = value
	ui.widgets.settings.sysTray.Refresh()
	ui.applySystemTraySetting()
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
	openThread := ui.state.openDesktopThread
	ui.applySystemTraySetting()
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
	ui.buildTopBanners()
	ui.buildNewGroup()
	ui.buildNewDM()
	ui.buildMainContainer()
	ui.buildMobileMenu()

	// Refresh open threads' localized select options, subtitles, and chat history.
	rrOpts := ui.readReceiptOverrideSelectionOptions()
	tiOpts := ui.typingIndicatorOverrideSelectionOptions()
	ui.threads.rangeFunc(func(t thread) {
		t.refreshReadReceiptSettingSelection(rrOpts)
		t.refreshTypingIndicatorSettingSelection(tiOpts)
		if dm, ok := t.(*directMessage); ok {
			dm.retentionSelection.Options = retentionSelections
			dm.retentionSelection.Selected = getRetentionName(dm.retention)
			dm.retentionSelection.Refresh()
			ui.refreshDMHeaderSubtitle(dm)
		}
		if g, ok := t.(*group); ok {
			g.retentionSelection.Options = retentionSelections
			g.retentionSelection.Selected = getRetentionName(g.retention)
			g.retentionSelection.Refresh()
		}
	})
	if openThread != chat.NilID {
		if t, ok := ui.threads.get(openThread); ok {
			ui.containers.chat.Objects = []fyne.CanvasObject{t.getView()}
			ui.containers.chat.Refresh()
		}
	}

	switch current {
	case viewTypeNewInstall:
		ui.setContent(viewTypeNewInstall, ui.views.newInstall)
	case viewTypeSettings:
		ui.refreshSettingsWidgets()
		ui.setContent(viewTypeSettings, ui.views.settings)
	case viewTypeAllThreads:
		ui.setContent(viewTypeAllThreads, ui.views.main)
		ui.refreshThreadListEmptyState()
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
