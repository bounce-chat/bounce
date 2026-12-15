package fyneui

import (
	"errors"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
)

type newInstall struct {
	profileNameEntry    *widget.Entry
	newProfileImage     *defaultImage
	newProfileImageData []byte
}

func (ui *ui) showMainContainer() {
	ui.window.SetMainMenu(nil)
	if !ui.state.initialStateSet { // TODO: rename?
		ui.setContent(viewTypeDatabaseLoading, ui.views.databaseLoading)
	} else if ui.state.profile == nil {
		// The database has been loaded but this is a new install with no profile setup.
		// Display the screen that the user is on for walking through new device setup.
		if ui.state.setupStep == setupStepInit {
			ui.setContent(viewTypeNewInstall, ui.views.newInstall)
			ui.state.viewStack = []view{{viewType: viewTypeNewInstall}}
		} else if ui.state.setupStep == setupStepProfile {
			ui.showNewProfileCreator()
		} else {
			log.WithFields(log.Fields{
				"step": ui.state.setupStep,
			}).Fatal("unconfigured user interface is in unknown setup step")
		}
	} else {
		ui.state.viewStack = []view{{viewType: viewTypeAllThreads}}
		ui.refreshSecurity()
		ui.setContent(viewTypeAllThreads, ui.views.main)
		ui.refreshThreadListEmptyState()
	}
}

func (ui *ui) openThreadSearch() {
	if ui.widgets.threadSearchEntry == nil {
		return
	}
	if ui.widgets.threadSearchIcon != nil {
		ui.widgets.threadSearchIcon.Hide()
	}
	ui.widgets.threadSearchEntry.Show()
	if ui.widgets.threadSearchClear != nil {
		if ui.widgets.threadSearchEntry.Text != "" {
			ui.widgets.threadSearchClear.Show()
		} else {
			ui.widgets.threadSearchClear.Hide()
		}
	}
	ui.window.Canvas().Focus(ui.widgets.threadSearchEntry)
}

func (ui *ui) closeThreadSearch() {
	if ui.widgets.threadSearchEntry == nil {
		return
	}
	ui.state.threadSearch = ""
	ui.widgets.threadSearchEntry.SetText("")
	ui.widgets.threadSearchEntry.Hide()
	if ui.widgets.threadSearchClear != nil {
		ui.widgets.threadSearchClear.Hide()
	}
	if ui.widgets.threadSearchIcon != nil {
		ui.widgets.threadSearchIcon.Show()
	}
	ui.containers.threads.Refresh()
	ui.refreshThreadListEmptyState()
}

func (ui *ui) refreshThreadListEmptyState() {
	if ui.containers.threads == nil || ui.widgets.threadEmptyBox == nil || ui.widgets.threadNoResultsBox == nil {
		return
	}
	total := len(ui.threads.sorted())
	matched := len(ui.threads.search(ui.state.threadSearch))
	switch {
	case total == 0:
		ui.containers.threads.Hide()
		ui.widgets.threadNoResultsBox.Hide()
		ui.widgets.threadEmptyBox.Show()
	case matched == 0 && ui.state.threadSearch != "":
		ui.containers.threads.Hide()
		ui.widgets.threadEmptyBox.Hide()
		ui.widgets.threadNoResultsBox.Show()
	default:
		ui.widgets.threadEmptyBox.Hide()
		ui.widgets.threadNoResultsBox.Hide()
		ui.containers.threads.Show()
	}
}

// How often the relative times shown in the UI are redrawn; "now" becomes a minute count after sixty seconds
const timestampRefreshSeconds = 30

func (ui *ui) buildMainContainer() {
	// Logo and welcome message / instructions to be shown before a thread is selected
	ui.containers.defaultContainer = container.NewMax(
		container.New(
			layout.NewCenterLayout(),
			container.NewVBox(
				makeLogo(228, 167),
				widget.NewLabelWithStyle(i18n.ThreadsSelectPrompt(), fyne.TextAlignCenter, fyne.TextStyle{}),
			),
		),
	)
	ui.containers.chat = container.NewMax()
	ui.containers.chat.Objects = []fyne.CanvasObject{ui.containers.defaultContainer}
	ui.containers.threads = widget.NewList(
		func() int {
			return len(ui.threads.search(ui.state.threadSearch))
		},
		func() fyne.CanvasObject {
			return newThreadButtonTemplate(ui.bounce.GetFileData)
		},
		func(id widget.ListItemID, bo fyne.CanvasObject) {
			b, ok := bo.(*threadButton)
			if ok {
				ts := ui.threads.search(ui.state.threadSearch)
				if int(id) >= len(ts) {
					// The list shrank between asking its length and drawing this row; the refresh that follows
					// a removal redraws it with the right rows
					return
				}
				data := ts[int(id)].getButtonData()
				b.setSelected(!fyne.CurrentDevice().IsMobile() && data.id == ui.state.openDesktopThread && ui.state.openDesktopThread != chat.NilID)
				b.setContent(data)
				b.threadImage.setBackground()
			} else {
				log.Fatal("only thread buttons can be in the threads list")
			}
		},
	)
	ui.containers.threads.HideSeparators = true

	emptyTitle := widget.NewLabelWithStyle(i18n.ThreadsEmptyTitle(), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	emptyBody := widget.NewLabel(i18n.ThreadsEmptyBody())
	emptyBody.Alignment = fyne.TextAlignCenter
	emptyBody.Wrapping = fyne.TextWrapWord
	ui.widgets.threadEmptyBox = container.NewCenter(container.NewPadded(container.NewVBox(emptyTitle, emptyBody)))
	ui.widgets.threadEmptyBox.Hide()

	noResultsLabel := widget.NewLabel(i18n.ThreadsNoResults())
	noResultsLabel.Alignment = fyne.TextAlignCenter
	noResultsLabel.Wrapping = fyne.TextWrapWord
	ui.widgets.threadNoResultsBox = container.NewCenter(container.NewPadded(noResultsLabel))
	ui.widgets.threadNoResultsBox.Hide()

	ui.containers.threadListStack = container.NewStack(
		ui.containers.threads,
		ui.widgets.threadEmptyBox,
		ui.widgets.threadNoResultsBox,
	)

	// Keep the relative times on the thread buttons and on the chat bubbles of the open thread current.  Only the
	// open thread needs this: a thread is refreshed when it is displayed, so one that is not showing can go stale.
	// This is the one such loop in the app, living as long as the process does.
	go func() {
		for {
			time.Sleep(timestampRefreshSeconds * time.Second)
			fyne.Do(func() {
				ui.containers.threads.Refresh()
				if t, ok := ui.threads.get(ui.state.activeThread); ok && t.chatHistoryScroll() != nil {
					t.chatHistoryScroll().Refresh()
				}
			})
		}
	}()

	icon := canvas.NewImageFromResource(newEmbeddedResource("icon.png"))
	icon.FillMode = canvas.ImageFillContain
	icon.SetMinSize(fyne.NewSize(theme.TextHeadingSize(), theme.TextHeadingSize()))
	ui.widgets.threadSearchIcon = icon

	var searchEntry *autohideEntry
	searchEntry = newAutohideEntry(
		func() {
			if ui.widgets.threadSearchClear != nil {
				ui.widgets.threadSearchClear.Hide()
			}
			icon.Show()
		},
		func() bool {
			return searchEntry.Text != ""
		},
	)
	searchEntry.SetPlaceHolder(i18n.ThreadsSearchHint())
	searchEntry.Hide()
	searchEntry.onEscape = func() {
		ui.closeThreadSearch()
	}
	ui.widgets.threadSearchEntry = searchEntry

	clearSearchBtn := widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		ui.closeThreadSearch()
	})
	clearSearchBtn.Importance = widget.LowImportance
	clearSearchBtn.Hide()
	ui.widgets.threadSearchClear = clearSearchBtn

	searchEntry.OnChanged = func(str string) {
		ui.state.threadSearch = str
		if str != "" {
			clearSearchBtn.Show()
		} else {
			clearSearchBtn.Hide()
		}
		ui.containers.threads.Refresh()
		ui.refreshThreadListEmptyState()
	}

	threadSearch := widget.NewButtonWithIcon("", theme.SearchIcon(), func() {
		if searchEntry.Visible() && searchEntry.Text == "" {
			ui.closeThreadSearch()
			return
		}
		ui.openThreadSearch()
	})
	threadSearch.Importance = widget.LowImportance
	ui.widgets.threadSearchBtn = threadSearch

	if fyne.CurrentDevice().IsMobile() {
		logoWithText := container.NewHBox(
			icon,
			widget.NewRichText(&widget.TextSegment{
				Style: widget.RichTextStyle{
					SizeName: theme.SizeNameHeadingText,
				},
				Text: i18n.AppName(),
			}),
		)
		threadSearch.OnTapped = func() {
			if searchEntry.Visible() && searchEntry.Text == "" {
				searchEntry.Hide()
				clearSearchBtn.Hide()
				logoWithText.Show()
				return
			}
			logoWithText.Hide()
			searchEntry.Show()
			ui.window.Canvas().Focus(searchEntry)
		}
		searchEntry.hideAction = func() {
			clearSearchBtn.Hide()
			logoWithText.Show()
		}
		searchEntry.onEscape = func() {
			ui.state.threadSearch = ""
			searchEntry.SetText("")
			searchEntry.Hide()
			clearSearchBtn.Hide()
			logoWithText.Show()
			ui.containers.threads.Refresh()
			ui.refreshThreadListEmptyState()
		}

		settingsBtn := widget.NewButtonWithIcon("", theme.MenuIcon(), func() {
			ui.showMobileMenu()
		})
		settingsBtn.Importance = widget.LowImportance
		topButtons := container.NewHBox(clearSearchBtn, threadSearch, settingsBtn)

		logoSearchAndMenu := container.New(
			layout.NewBorderLayout(nil, nil, logoWithText, topButtons),
			logoWithText,
			topButtons,
			searchEntry,
		)

		ui.views.main = container.New(
			layout.NewBorderLayout(logoSearchAndMenu, nil, nil, nil),
			logoSearchAndMenu,
			ui.containers.threadListStack,
		)
	} else {
		var menuBtn *widget.Button
		menuBtn = widget.NewButtonWithIcon("", theme.MenuIcon(), func() {
			ui.showDesktopAppMenu(menuBtn)
		})
		menuBtn.Importance = widget.LowImportance
		ui.widgets.threadMenuBtn = menuBtn

		bottomButtons := container.NewHBox(clearSearchBtn, threadSearch, menuBtn)
		logoSearchAndMenu := container.NewVBox(
			widget.NewSeparator(),
			container.New(
				layout.NewBorderLayout(nil, nil, icon, bottomButtons),
				icon,
				bottomButtons,
				searchEntry,
			),
		)

		threads := container.NewHBox(
			container.New(
				layout.NewBorderLayout(nil, logoSearchAndMenu, nil, nil),
				logoSearchAndMenu,
				container.New(
					newMinWidthLayout(threadButtonHeight*5),
					ui.containers.threadListStack,
				),
			),
			widget.NewSeparator(),
		)
		ui.views.main = container.New(
			layout.NewBorderLayout(nil, nil, threads, nil),
			threads,
			ui.containers.chat,
		)
	}
}

func (ui *ui) buildDatabaseLoading() {
	loading := widget.NewLabel(i18n.StartupLoading())
	loading.Alignment = fyne.TextAlignCenter
	bar := widget.NewProgressBarInfinite()

	ui.views.databaseLoading = container.NewMax(
		container.New(
			layout.NewCenterLayout(),
			container.NewVBox(
				container.NewCenter(makeLogo(228, 167)),
				loading,
				container.New(newMinWidthLayout(260), bar),
			),
		),
	)
}

func (ui *ui) buildNewInstall() {
	header := container.NewVBox(
		container.NewCenter(makeLogo(228, 167)),
	)

	selectNewProfile := newClickableImage(i18n.OnboardingCreateProfile(), canvas.NewImageFromResource(newEmbeddedResource("icons/setup/new_profile.png")), 200, 200, true, func() {
		ui.showNewProfileCreator()
	})

	selectSyncDevice := newClickableImage(i18n.OnboardingLinkDevice(), canvas.NewImageFromResource(newEmbeddedResource("icons/setup/add_to_profile.png")), 200, 200, true, func() {
		ui.showNameNewDevice()
	})

	content := container.NewGridWithColumns(
		1,
		selectNewProfile,
		selectSyncDevice,
	)

	footer := container.NewCenter(ui.newLanguageSelect())

	ui.views.newInstall = container.New(
		layout.NewBorderLayout(header, footer, nil, nil),
		header,
		footer,
		content,
	)
}

func (ui *ui) showNewProfileCreator() {
	ui.state.setupStep = setupStepProfile
	ui.setContent(viewTypeProfileCreator, ui.views.newProfileCreator)
	ui.views.newProfileCreator.Show()
	if fyne.CurrentDevice().IsMobile() {
		ui.state.viewStack = append(ui.state.viewStack, view{viewType: viewTypeProfileCreator})
	}
	ui.window.Canvas().Focus(ui.widgets.newInstall.profileNameEntry)
}

func (ui *ui) buildNewProfileCreator() {
	ui.widgets.newInstall = &newInstall{
		profileNameEntry: widget.NewEntry(),
	}

	ui.widgets.newInstall.profileNameEntry.OnChanged = func(str string) {
		// Remove any leading whitespace
		if trimmed := strings.TrimLeftFunc(str, unicode.IsSpace); trimmed != str {
			str = trimmed
			ui.widgets.newInstall.profileNameEntry.CursorRow = 0
			ui.widgets.newInstall.profileNameEntry.CursorColumn = 0
		}
		ui.widgets.newInstall.profileNameEntry.Text = str

		// Enforce length limit
		if utf8.RuneCountInString(str) > chat.MaximumNameLength {
			runes := []rune(str)
			truncated := runes[0:chat.MaximumNameLength]
			ui.widgets.newInstall.profileNameEntry.Text = string(truncated)
		}
		ui.widgets.newInstall.profileNameEntry.Refresh()

		// Set the user icon
		parts := strings.Split(str, " ")
		if len(parts) == 1 {
			r, _ := utf8.DecodeRuneInString(parts[0])
			if r == utf8.RuneError {
				ui.widgets.newInstall.newProfileImage.setString("")
				return
			}

			ui.widgets.newInstall.newProfileImage.setString(string(r))
		} else {
			firstRune, _ := utf8.DecodeRuneInString(parts[0])
			if firstRune == utf8.RuneError {
				ui.widgets.newInstall.newProfileImage.setString("")
				return
			}

			lastRune, _ := utf8.DecodeRuneInString(parts[len(parts)-1])
			if lastRune == utf8.RuneError {
				ui.widgets.newInstall.newProfileImage.setString(string(firstRune))
				return
			}

			ui.widgets.newInstall.newProfileImage.setString(string(firstRune) + string(lastRune))
		}
	}

	ui.widgets.newInstall.newProfileImageData = []byte{}
	fileGetter := func(id chat.ID) ([]byte, error) {
		return ui.widgets.newInstall.newProfileImageData, nil
	}
	ui.widgets.newInstall.newProfileImage = newDefaultImage(chat.NilID, []chat.ID{}, "", heroAvatarSize(), fileGetter, func() {
		dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if reader == nil {
				return
			}

			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Debug("error selecting image for new profile")
				return
			}

			limited := io.LimitReader(reader, chat.EmbeddedFileLimit+1)
			data, err := io.ReadAll(limited)
			reader.Close()
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Debug("error reading new profile image")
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

			ui.widgets.newInstall.newProfileImageData = data
			ui.widgets.newInstall.newProfileImage.images = []chat.ID{chat.NewID()}
			ui.widgets.newInstall.newProfileImage.setBackground()
			ui.widgets.newInstall.newProfileImage.Refresh()
			ui.views.newProfileCreator.Refresh()
		}, ui.window).Show() // We do not use showDialog here because on mobile this uses a native intent
	})
	ui.widgets.newInstall.newProfileImage.setEditable(true)

	deviceNameEntry := widget.NewEntry()
	hostname, err := os.Hostname()
	if err == nil {
		deviceNameEntry.PlaceHolder = hostname
	}
	deviceNameEntry.OnChanged = func(str string) {
		// Remove any leading whitespace
		if trimmed := strings.TrimLeftFunc(str, unicode.IsSpace); trimmed != str {
			str = trimmed
			deviceNameEntry.CursorRow = 0
			deviceNameEntry.CursorColumn = 0
		}
		deviceNameEntry.Text = str

		// Enforce length limit
		if utf8.RuneCountInString(str) > chat.MaximumNameLength {
			runes := []rune(str)
			truncated := runes[0:chat.MaximumNameLength]
			deviceNameEntry.Text = string(truncated)
		}
		deviceNameEntry.Refresh()
	}

	profileForm := widget.NewForm(
		&widget.FormItem{
			Text:   i18n.OnboardingYourName(),
			Widget: ui.widgets.newInstall.profileNameEntry,
		},
		&widget.FormItem{
			Text:     i18n.OnboardingDeviceName(),
			Widget:   deviceNameEntry,
			HintText: i18n.OnboardingDeviceNameHelp(),
		},
	)

	profileDetails := container.NewVBox(
		container.NewCenter(ui.widgets.newInstall.newProfileImage),
		profileForm,
	)

	saveButton := widget.NewButton(i18n.OnboardingCreate(), func() {
		if ui.widgets.newInstall.profileNameEntry.Text == "" {
			ui.showDialog(dialog.NewError(errors.New(i18n.OnboardingNameRequired()), ui.window), nil)
			return
		}

		if deviceNameEntry.Text == "" {
			deviceNameEntry.Text = deviceNameEntry.PlaceHolder
		}
		if deviceNameEntry.Text == "" {
			ui.showDialog(dialog.NewError(errors.New(i18n.OnboardingDeviceNameRequired()), ui.window), nil)
			return
		}
		ui.bounce.SetProfile(
			strings.TrimSpace(ui.widgets.newInstall.profileNameEntry.Text),
			ui.widgets.newInstall.newProfileImageData,
			strings.TrimSpace(deviceNameEntry.Text),
			ui.onAction(func(res chat.ActionResult) {
				if !res.OK {
					ui.showDialog(dialog.NewError(errors.New(i18n.OnboardingProfileFailed()), ui.window), nil)
				}
			}),
		)
	})
	saveButton.Importance = widget.HighImportance
	backButton := widget.NewButton(i18n.ActionBack(), func() {
		ui.widgets.newInstall.profileNameEntry.Text = ""
		ui.widgets.newInstall.profileNameEntry.Refresh()
		ui.widgets.newInstall.newProfileImage.setString("")
		deviceNameEntry.Text = ""
		deviceNameEntry.Refresh()
		ui.widgets.newInstall.newProfileImageData = []byte{}
		ui.widgets.newInstall.newProfileImage.images = []chat.ID{}
		ui.widgets.newInstall.newProfileImage.Refresh()
		ui.state.setupStep = setupStepInit
		ui.setContent(viewTypeNewInstall, ui.views.newInstall)
	})
	actionButtons := container.New(
		layout.NewBorderLayout(nil, nil, backButton, saveButton),
		saveButton,
		backButton,
	)

	ui.views.newProfileCreator = container.New(
		layout.NewBorderLayout(nil, actionButtons, nil, nil),
		actionButtons,
		newCenteredColumnScroll(profileDetails),
	)
}

func (ui *ui) ProfileSet(u chat.User, d chat.Device) {
	fyne.DoAndWait(func() {
		profile := makeUser(u)
		ui.users.add(profile)
		ui.state.profile = profile
		ui.widgets.settings.profileIcon.images = ui.state.profile.images
		ui.showMainContainer()
		ui.NewDirectMessage(u)

		ui.devices.add(&d)
		ui.updateDeviceStatus()
	})
}

func makeLogo(width, height float32) *themedImage {
	dark := newEmbeddedResource("logo_dark.png")
	light := newEmbeddedResource("logo.png")

	return newThemedImage(dark, light, width, height)
}
