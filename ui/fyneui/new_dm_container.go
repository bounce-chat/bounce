package fyneui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/ui/i18n"
)

type newDM struct {
	searchEntry *widget.Entry
	clearBtn    *widget.Button
	addBtn      *widget.Button
	listBox     *fyne.Container
	scroll      *container.Scroll
}

func (ui *ui) showNewDM() {
	ui.widgets.newDM.searchEntry.SetText("")
	ui.refreshAllUsersDMLinks()
	ui.pushView(view{viewType: viewTypeNewDM}, ui.views.newDM)
	ui.window.Canvas().Focus(ui.widgets.newDM.searchEntry)
}

func (ui *ui) buildNewDM() {
	ui.widgets.newDM = &newDM{
		listBox: container.NewVBox(),
	}

	closeBar := newScreenHeader(i18n.ContactsTitle(), func() {
		ui.navigateBack()
	})

	ui.widgets.newDM.addBtn = widget.NewButtonWithIcon(i18n.AddContact(), theme.ContentAddIcon(), func() {
		if !ui.state.deviceRevoked {
			ui.showAddUser()
		}
	})
	ui.widgets.newDM.addBtn.Importance = widget.HighImportance

	ui.widgets.newDM.clearBtn = widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		ui.widgets.newDM.searchEntry.SetText("")
	})
	ui.widgets.newDM.clearBtn.Importance = widget.LowImportance
	ui.widgets.newDM.clearBtn.Hide()

	ui.widgets.newDM.searchEntry = widget.NewEntry()
	ui.widgets.newDM.searchEntry.SetPlaceHolder(i18n.ContactsSearchHint())
	ui.widgets.newDM.searchEntry.OnChanged = func(str string) {
		if str != "" {
			ui.widgets.newDM.clearBtn.Show()
		} else {
			ui.widgets.newDM.clearBtn.Hide()
		}
		ui.refreshAllUsersDMLinks()
	}

	searchRight := container.NewHBox(ui.widgets.newDM.clearBtn, ui.widgets.newDM.addBtn)
	searchBar := container.New(
		layout.NewBorderLayout(nil, nil, nil, searchRight),
		searchRight,
		ui.widgets.newDM.searchEntry,
	)

	columnContent := container.NewVBox(
		searchBar,
		widget.NewSeparator(),
		ui.widgets.newDM.listBox,
	)
	ui.widgets.newDM.scroll = newCenteredColumnScroll(columnContent)

	ui.views.newDM = container.New(
		layout.NewBorderLayout(closeBar, nil, nil, nil),
		closeBar,
		ui.widgets.newDM.scroll,
	)
}

func contactAlphaBucket(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "#"
	}
	r, _ := utf8.DecodeRuneInString(trimmed)
	if unicode.IsLetter(r) {
		return strings.ToUpper(string(r))
	}
	return "#"
}

func (ui *ui) refreshAllUsersDMLinks() {
	if ui.widgets.newDM == nil {
		return
	}
	if ui.widgets.newDM.addBtn != nil {
		if ui.state.deviceRevoked {
			ui.widgets.newDM.addBtn.Disable()
		} else {
			ui.widgets.newDM.addBtn.Enable()
		}
	}

	query := strings.TrimSpace(ui.widgets.newDM.searchEntry.Text)
	queryLower := strings.ToLower(query)

	box := ui.widgets.newDM.listBox
	box.Objects = nil

	openUserDM := func(u *user) {
		dm, ok := ui.threads.getDM(u.id)
		if !ok {
			dm = ui.openDM(u)
			if dm == nil {
				return
			}
		}
		ui.bounce.UserConnectionDesired(u.id)
		ui.displayThread(dm)
	}

	// Pinned Note to Self row at top (no online dot, no info button).
	if ui.state.profile != nil {
		self := ui.state.profile
		matchesSelf := queryLower == "" ||
			strings.Contains(strings.ToLower(self.getDisplayName()), queryLower) ||
			strings.Contains(strings.ToLower(i18n.ContactsNoteToSelf()), queryLower)
		if matchesSelf {
			icon := newDefaultImage(self.id, self.images, self.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
			row := newUserButton(icon, self.getDisplayName(), false, func() { openUserDM(self) })
			row.setBadge(i18n.ContactsNoteToSelf())
			row.setSubtitle(i18n.ContactsNoteToSelfSubtitle())
			box.Add(row)
			box.Add(widget.NewSeparator())
		}
	}

	allUsers := ui.users.search(query)
	var activeUsers []*user
	var blockedUsers []*user
	totalNonSelf := 0
	for _, u := range ui.users.alphabetized() {
		if ui.state.profile != nil && u.id == ui.state.profile.id {
			continue
		}
		totalNonSelf++
	}

	for _, u := range allUsers {
		if ui.state.profile != nil && u.id == ui.state.profile.id {
			continue
		}
		if u.blocked {
			blockedUsers = append(blockedUsers, u)
		} else {
			activeUsers = append(activeUsers, u)
		}
	}

	buildContactRow := func(u *user, blocked bool) fyne.CanvasObject {
		icon := newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
		if !blocked {
			icon.setOnline(u.online)
		}
		btn := newUserButton(icon, u.getDisplayName(), false, func() { openUserDM(u) })
		var subtitleParts []string
		if u.alias != "" && u.alias != u.name {
			subtitleParts = append(subtitleParts, u.name)
		}
		if dm, ok := ui.threads.getDM(u.id); ok && ui.isThreadMuted(dm.notificationsMutedUntil) {
			subtitleParts = append(subtitleParts, i18n.ThreadActionMute())
		}
		if len(subtitleParts) > 0 {
			btn.setSubtitle(strings.Join(subtitleParts, " · "))
		}
		if blocked {
			btn.setBadge(i18n.ContactsBlockedBadge())
		}

		infoBtn := widget.NewButtonWithIcon("", theme.InfoIcon(), func() {
			ui.showContactProfile(u)
		})
		infoBtn.Importance = widget.LowImportance
		return container.NewBorder(nil, nil, nil, infoBtn, btn)
	}

	lastBucket := ""
	for _, u := range activeUsers {
		bucket := contactAlphaBucket(u.getDisplayName())
		if bucket != lastBucket {
			lastBucket = bucket
			box.Add(newSectionHeader(bucket))
		}
		box.Add(buildContactRow(u, false))
	}

	if len(blockedUsers) > 0 {
		if len(activeUsers) > 0 {
			box.Add(widget.NewSeparator())
		}
		box.Add(newSectionHeader(i18n.ContactsBlockedSection()))
		for _, u := range blockedUsers {
			box.Add(buildContactRow(u, true))
		}
	}

	if len(activeUsers) == 0 && len(blockedUsers) == 0 {
		if totalNonSelf == 0 && query == "" {
			title := widget.NewLabelWithStyle(i18n.ContactsEmptyTitle(), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
			body := widget.NewLabel(i18n.ContactsEmptyBody())
			body.Alignment = fyne.TextAlignCenter
			body.Wrapping = fyne.TextWrapWord
			box.Add(container.NewPadded(container.NewVBox(title, body)))
		} else if query != "" {
			noRes := widget.NewLabel(i18n.ContactsNoResults())
			noRes.Alignment = fyne.TextAlignCenter
			noRes.Wrapping = fyne.TextWrapWord
			box.Add(container.NewPadded(noRes))
		}
	}

	box.Refresh()
	if ui.widgets.newDM.scroll != nil {
		ui.widgets.newDM.scroll.Refresh()
	}
}
