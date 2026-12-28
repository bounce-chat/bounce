package fyneui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
)

type user struct {
	id               chat.ID
	name             string
	alias            string
	initials         string
	images           []chat.ID
	notes            string
	introductionTime int64
	blocked          bool
	online           bool
}

func makeUser(chatUser chat.User) *user {
	u := &user{
		id:               chatUser.ID,
		name:             chatUser.Name,
		images:           chatUser.Images,
		alias:            chatUser.Alias,
		notes:            chatUser.Notes,
		introductionTime: chatUser.IntroductionTime,
		blocked:          chatUser.Blocked,
	}

	u.setInitials()

	return u
}

func (u *user) getDisplayName() string {
	if len(u.alias) > 0 {
		return u.alias
	}
	return u.name
}

func (u *user) setInitials() {
	parts := strings.Fields(u.getDisplayName())
	if len(parts) == 0 {
		u.initials = "?"
		return
	}
	if len(parts) == 1 {
		r, n := utf8.DecodeRuneInString(parts[0])
		if r == utf8.RuneError {
			log.WithFields(log.Fields{
				"rune_error": r,
				"size":       n,
			}).Error("error setting user initials")
			u.initials = "?"
			return
		}
		u.initials = strings.ToUpper(string(r))
	} else {
		firstRune, n := utf8.DecodeRuneInString(parts[0])
		if firstRune == utf8.RuneError {
			log.WithFields(log.Fields{
				"rune_error": firstRune,
				"size":       n,
			}).Error("error setting user initials")
			u.initials = "?"
			return
		}

		lastRune, n := utf8.DecodeRuneInString(parts[len(parts)-1])
		if lastRune == utf8.RuneError {
			log.WithFields(log.Fields{
				"rune_error": lastRune,
				"size":       n,
			}).Error("error setting user initials")
			u.initials = strings.ToUpper(string(firstRune))
			return
		}

		if unicode.IsLetter(lastRune) {
			u.initials = strings.ToUpper(string(firstRune) + string(lastRune))
		} else {
			u.initials = strings.ToUpper(string(firstRune))
		}
	}
}

func (ui *ui) SetUserState(chatUser chat.User) {
	u, ok := ui.users.get(chatUser.ID)
	if !ok {
		log.WithFields(log.Fields{
			"user_id": chatUser.ID,
		}).Error("cannot set state of unknown user")
		return
	}

	// Everything the UI thread reads about this user changes together, on the UI thread: the shared user record,
	// the search indexes keyed by its display name, and the widgets that show it.  The thread list is read on that
	// thread too, so its entry is replaced where no refresh can find the thread missing.
	fyne.DoAndWait(func() {
		u.name = chatUser.Name
		u.alias = chatUser.Alias
		u.notes = chatUser.Notes
		u.images = chatUser.Images
		u.blocked = chatUser.Blocked
		u.setInitials()

		ui.messages.renameUser(chatUser.ID, u.getDisplayName(), u.initials)
		ui.messages.updateUserImage(chatUser.ID, chatUser.Images)

		// Re-add the user to the stores they are in, to regenerate their search tokens
		allUserStoresMutex.Lock()
		for _, us := range allUserStores {
			if us.contains(chatUser.ID) {
				us.remove(chatUser.ID)
				us.add(u)
			}
		}
		allUserStoresMutex.Unlock()

		updateDMWidgets := func(dm *directMessage, inThreads bool) {
			dm.user.images = chatUser.Images
			if dm.editIcon != nil {
				dm.editIcon.images = chatUser.Images
				dm.editIcon.setString(u.initials)
				dm.editIcon.setBackground()
				dm.editIcon.Refresh()
			}
			if dm.headerIcon != nil && !dm.isNoteToSelf {
				dm.headerIcon.images = chatUser.Images
				dm.headerIcon.setString(u.initials)
				dm.headerIcon.setBackground()
				dm.headerIcon.Refresh()
			}
			displayName := u.getDisplayName()
			if dm.isNoteToSelf {
				displayName = i18n.ContactsNoteToSelf()
			}
			if dm.buttonData != nil {
				dm.buttonData.images = chatUser.Images
				dm.buttonData.setName(displayName, u.initials)
			}
			if dm.username != nil {
				dm.username.SetText(displayName)
			}
			if dm.headerUserbutton != nil {
				dm.headerUserbutton.name.Segments[0].(*widget.TextSegment).Text = displayName
				dm.headerUserbutton.Refresh()
			}
			if dm.aliasRow != nil {
				dm.aliasRow.setValue(u.alias)
			}
			if dm.realName != nil {
				if len(u.alias) > 0 && u.alias != u.name {
					dm.realName.Segments[0].(*widget.TextSegment).Text = i18n.ContactHeaderAliasFor(u.name)
					dm.realName.Refresh()
					dm.realName.Show()
				} else {
					dm.realName.Hide()
				}
			}
			if dm.notesEntry != nil && !dm.notesDirty {
				dm.notesUpdating = true
				dm.notesEntry.SetText(chatUser.Notes)
				dm.notesUpdating = false
			}
			if dm.composerRow != nil && dm.composerBanner != nil {
				if u.blocked {
					dm.composerRow.Hide()
					dm.composerBanner.Show()
				} else {
					dm.composerBanner.Hide()
					dm.composerRow.Show()
				}
			} else if dm.entry != nil {
				if u.blocked {
					dm.entry.Disable()
				} else {
					dm.entry.Enable()
				}
			}
			ui.refreshDMProfileView(dm)
			if inThreads {
				dm.chatHistoryScroll().Refresh()
				// Redo the thread's search tokens under its new name
				items := ui.threads.associatedItems(chatUser.ID)
				ui.threads.remove(chatUser.ID)
				ui.threads.add(chatUser.ID, dm)
				ui.threads.bulkAssociate(dm, items)
			}
		}

		if dm, ok := ui.threads.getDM(chatUser.ID); ok {
			updateDMWidgets(dm, true)
		}
		if dm, ok := ui.contactProfiles[chatUser.ID]; ok {
			updateDMWidgets(dm, false)
		}

		if chatUser.ID == ui.state.profile.id {
			ui.widgets.settings.profileIcon.images = u.images
			ui.widgets.settings.profileIcon.setString(u.initials)
			ui.widgets.settings.profileIcon.setBackground()
			ui.widgets.settings.profileIcon.Refresh()
			if ui.widgets.settings.profileNameRow != nil {
				ui.widgets.settings.profileNameRow.setValue(u.getDisplayName())
			}
		}

		// Every bubble of theirs in a group shows the name and icon
		ui.threads.rangeFunc(func(t thread) {
			if g, ok := t.(*group); ok && g.users.contains(chatUser.ID) {
				g.chatHistoryScroll().Refresh()
			}
		})

		ui.containers.threads.Refresh()
	})
}

func (ui *ui) UserNameUpdated(uuun chat.UpdateUserUpdateName) {
	if uuun.User == ui.state.profile.id {
		ui.threads.rangeFunc(func(t thread) {
			if _, isInvite := t.(*invite); isInvite {
				return
			}
			ti, err := ui.userChangedName(uuun.ID, uuun.User, uuun.OldName, uuun.Name, uuun.Timestamp)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error creating thread item for user name change")
			} else {
				fyne.DoAndWait(func() { ui.appendThreadItem(t, ti) })
			}
		})
	} else {
		dm, ok := ui.threads.getDM(uuun.User)
		if ok {
			ti, err := ui.userChangedName(uuun.ID, uuun.User, uuun.OldName, uuun.Name, uuun.Timestamp)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error creating thread item for user name change")
			} else {
				fyne.DoAndWait(func() { ui.appendThreadItem(dm, ti) })
			}
		}

		ui.threads.rangeFunc(func(t thread) {
			if g, ok := t.(*group); ok {
				if g.users.contains(uuun.User) {
					ti, err := ui.userChangedName(uuun.ID, uuun.User, uuun.OldName, uuun.Name, uuun.Timestamp)
					if err != nil {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Error("error creating thread item for user name change")
					} else {
						fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
					}
				}
			}
		})
	}
}

func (ui *ui) UserImageUpdated(uuui chat.UpdateUserUpdateImage) {
	if uuui.User == ui.state.profile.id {
		ui.threads.rangeFunc(func(t thread) {
			if _, isInvite := t.(*invite); isInvite {
				return
			}
			ti, err := ui.userChangedImage(uuui.ID, uuui.User, uuui.Timestamp)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error creating thread item for user image change")
			} else {
				fyne.DoAndWait(func() { ui.appendThreadItem(t, ti) })
			}
		})
	} else {
		dm, ok := ui.threads.getDM(uuui.User)
		if ok {
			ti, err := ui.userChangedImage(uuui.ID, uuui.User, uuui.Timestamp)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error creating thread item for user image change")
			} else {
				fyne.DoAndWait(func() { ui.appendThreadItem(dm, ti) })
			}
		}

		ui.threads.rangeFunc(func(t thread) {
			if g, ok := t.(*group); ok {
				if g.users.contains(uuui.User) {
					ti, err := ui.userChangedImage(uuui.ID, uuui.User, uuui.Timestamp)
					if err != nil {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Error("error creating thread item for user image change")
					} else {
						fyne.DoAndWait(func() { ui.appendThreadItem(g, ti) })
					}
				}
			}
		})
	}
}

func (ui *ui) UserOnline(userID chat.ID) {
	fyne.DoAndWait(func() {
		if u, ok := ui.users.get(userID); ok {
			u.online = true
		}
		if dm, ok := ui.threads.getDM(userID); ok {
			isSelf := ui.state.profile != nil && userID == ui.state.profile.id
			dm.buttonData.online = !isSelf
			if dm.headerIcon != nil {
				dm.headerIcon.setOnline(!isSelf)
			}
			if dm.editIcon != nil {
				dm.editIcon.setOnline(!isSelf)
			}
			ui.refreshDMHeaderSubtitle(dm)
		}
		ui.containers.threads.Refresh()
		if ui.state.currentView == viewTypeNewDM && ui.widgets.newDM != nil {
			ui.refreshAllUsersDMLinks()
		}
	})
}

func (ui *ui) UserOffline(userID chat.ID) {
	fyne.DoAndWait(func() {
		if u, ok := ui.users.get(userID); ok {
			u.online = false
		}
		if dm, ok := ui.threads.getDM(userID); ok {
			dm.buttonData.online = false
			if dm.headerIcon != nil {
				dm.headerIcon.setOnline(false)
			}
			if dm.editIcon != nil {
				dm.editIcon.setOnline(false)
			}
			ui.refreshDMHeaderSubtitle(dm)
		}
		ui.containers.threads.Refresh()
		if ui.state.currentView == viewTypeNewDM && ui.widgets.newDM != nil {
			ui.refreshAllUsersDMLinks()
		}
	})
}
