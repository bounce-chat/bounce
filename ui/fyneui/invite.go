package fyneui

import (
	"sort"
	"strings"
	"time"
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

type invite struct {
	id                 chat.ID
	name               string
	initial            string
	members            []chat.ID
	invited            []chat.ID
	admins             []chat.ID
	invitedBy          chat.ID
	inviteLabel        *widget.RichText
	icon               *defaultImage
	nameLabel          *widget.RichText
	images             []chat.ID
	view               *fyne.Container
	buttonData         *threadButtonData
	membersSearchEntry *widget.Entry
	membersHost        *fyne.Container
	invitesSearchEntry *widget.Entry
	invitesHost        *fyne.Container
	invitesSection     *fyne.Container
	timestamp          int64
	lastOpened         int64
}

func (ui *ui) buildNewGroupChatInvite(bounceGroup chat.Group) {
	ts := bounceGroup.InvitedAt
	if bounceGroup.CreatedAt > ts {
		ts = bounceGroup.CreatedAt
	}
	i := &invite{
		id:        bounceGroup.ID,
		name:      bounceGroup.Name,
		images:    bounceGroup.Images,
		invitedBy: bounceGroup.InvitedBy,
		inviteLabel: widget.NewRichText(
			&widget.TextSegment{
				Text: "",
				Style: widget.RichTextStyle{
					TextStyle: fyne.TextStyle{
						Italic: true,
					},
					Alignment: fyne.TextAlignCenter,
				},
			},
		),
		nameLabel: widget.NewRichText(
			&widget.TextSegment{
				Text: bounceGroup.Name,
				Style: widget.RichTextStyle{
					SizeName:  theme.SizeNameHeadingText,
					Alignment: fyne.TextAlignCenter,
				},
			},
		),
		membersSearchEntry: widget.NewEntry(),
		membersHost:        container.NewVBox(),
		invitesSearchEntry: widget.NewEntry(),
		invitesHost:        container.NewVBox(),
		timestamp:          ts,
	}

	i.inviteLabel.Truncation = fyne.TextTruncateEllipsis
	i.nameLabel.Truncation = fyne.TextTruncateEllipsis
	i.setInitial()

	i.membersSearchEntry.SetPlaceHolder(i18n.ThreadsSearchHint())
	i.membersSearchEntry.OnChanged = func(string) { ui.refreshInviteUsers(i) }
	i.membersSearchEntry.Hide()

	i.invitesSearchEntry.SetPlaceHolder(i18n.ThreadsSearchHint())
	i.invitesSearchEntry.OnChanged = func(string) { ui.refreshInviteUsers(i) }
	i.invitesSearchEntry.Hide()

	i.icon = newDefaultImage(i.id, i.images, i.initial, heroAvatarSize(), ui.bounce.GetFileData, nil)

	acceptButton := widget.NewButton(i18n.GroupInviteJoin(), func() {
		ui.bounce.AcceptInvite(i.id, ui.onActionError("", nil))
	})
	acceptButton.Importance = widget.HighImportance

	blockWarning := newHelpLabel(i18n.GroupInviteRejectBody())
	blockCheck := widget.NewCheck(i18n.GroupInviteBlockPermanently(), nil)
	rejectConfirmDialog := dialog.NewCustomConfirm(i18n.GroupInviteRejectTitle(), i18n.GroupInviteReject(), i18n.ActionCancel(), container.NewVBox(blockWarning, blockCheck), func(confirmed bool) {
		defer blockCheck.SetChecked(false)

		if !confirmed {
			return
		}

		id := ui.onActionError("", nil)
		if blockCheck.Checked {
			ui.bounce.BlockGroup(i.id, id)
		} else {
			ui.bounce.RejectInvite(i.id, id)
		}
	}, ui.window)
	rejectButton := widget.NewButton(i18n.GroupInviteReject(), func() {
		ui.showDialog(rejectConfirmDialog, nil)
	})
	rejectButton.Importance = widget.DangerImportance

	// Ensure non-contact members and invitees are registered in ui.users so none are dropped.
	for _, bounceUser := range bounceGroup.Users {
		if !ui.users.contains(bounceUser.ID) {
			ui.users.add(makeUser(bounceUser))
		}
		admin := false
		for _, adminID := range bounceGroup.Admins {
			if bounceUser.ID == adminID {
				admin = true
				break
			}
		}

		i.members = append(i.members, bounceUser.ID)
		if admin {
			i.admins = append(i.admins, bounceUser.ID)
		}
	}
	for _, invitedUser := range bounceGroup.Invites {
		if !ui.users.contains(invitedUser.ID) {
			ui.users.add(makeUser(invitedUser))
		}
		i.invited = append(i.invited, invitedUser.ID)
	}

	i.invitesSection = container.NewVBox(
		widget.NewSeparator(),
		newSectionHeader(i18n.GroupInvitePendingInvites()),
		i.invitesSearchEntry,
		i.invitesHost,
	)

	body := container.NewVBox(
		i.inviteLabel,
		container.NewCenter(i.icon),
		i.nameLabel,
		container.NewCenter(container.New(layout.NewGridLayoutWithColumns(2), acceptButton, rejectButton)),
		widget.NewSeparator(),
		newSectionHeader(i18n.GroupInviteCurrentMembers()),
		i.membersSearchEntry,
		i.membersHost,
		i.invitesSection,
	)
	scrollBody := newCenteredColumnScroll(body)

	if fyne.CurrentDevice().IsMobile() {
		closeBar := newScreenHeader(bounceGroup.Name, func() {
			ui.navigateBack()
		})
		i.view = container.New(
			layout.NewBorderLayout(closeBar, nil, nil, nil),
			closeBar,
			scrollBody,
		)
	} else {
		i.view = container.NewStack(scrollBody)
	}

	openThread := func() {
		ui.displayThread(i)
		i.lastOpened = time.Now().Unix()
		ui.bounce.SetGroupLastOpened(i.id, time.Now().Unix())
	}
	i.buttonData = &threadButtonData{
		id:       i.id,
		images:   i.images,
		name:     i.name,
		initials: i.initial,
		clicked:  openThread,
	}

	ui.refreshInvitedBy(i)
	ui.refreshInviteUsers(i)
	ui.threads.add(bounceGroup.ID, i)
	ui.containers.threads.Refresh()
	ui.refreshThreadListEmptyState()
}

func (ui *ui) refreshInviteUsers(i *invite) {
	adminMap := map[chat.ID]bool{}
	for _, adminID := range i.admins {
		adminMap[adminID] = true
	}

	// Current members (admins first, then alphabetical), obeying the > 7 scrollable-box rule.
	var members []*user
	for _, memberID := range i.members {
		if u, ok := ui.users.get(memberID); ok {
			members = append(members, u)
		}
	}
	sort.SliceStable(members, func(a, b int) bool {
		aAdmin := adminMap[members[a].id]
		bAdmin := adminMap[members[b].id]
		if aAdmin != bAdmin {
			return aAdmin
		}
		return strings.ToLower(members[a].getDisplayName()) < strings.ToLower(members[b].getDisplayName())
	})

	if len(members) > userBoxScrollThreshold {
		i.membersSearchEntry.Show()
	} else {
		i.membersSearchEntry.Hide()
	}
	mq := strings.ToLower(strings.TrimSpace(i.membersSearchEntry.Text))
	memberRows := container.NewVBox()
	for _, u := range members {
		if mq != "" && !strings.Contains(strings.ToLower(u.getDisplayName()), mq) && !strings.Contains(strings.ToLower(u.name), mq) {
			continue
		}
		icon := newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
		memberRows.Add(newUserButton(icon, u.getDisplayName(), adminMap[u.id], nil))
	}
	if len(members) > userBoxScrollThreshold {
		i.membersHost.Objects = []fyne.CanvasObject{newFixedHeightBox(userBoxScrollMaxHeight, container.NewVScroll(memberRows))}
	} else {
		i.membersHost.Objects = []fyne.CanvasObject{memberRows}
	}
	i.membersHost.Refresh()

	// Pending invites, obeying the > 7 scrollable-box rule.
	var invitees []*user
	for _, invitedID := range i.invited {
		if u, ok := ui.users.get(invitedID); ok {
			invitees = append(invitees, u)
		}
	}
	if len(invitees) == 0 {
		i.invitesSection.Hide()
		return
	}
	i.invitesSection.Show()
	sort.SliceStable(invitees, func(a, b int) bool {
		return strings.ToLower(invitees[a].getDisplayName()) < strings.ToLower(invitees[b].getDisplayName())
	})
	if len(invitees) > userBoxScrollThreshold {
		i.invitesSearchEntry.Show()
	} else {
		i.invitesSearchEntry.Hide()
	}
	iq := strings.ToLower(strings.TrimSpace(i.invitesSearchEntry.Text))
	inviteRows := container.NewVBox()
	for _, u := range invitees {
		if iq != "" && !strings.Contains(strings.ToLower(u.getDisplayName()), iq) && !strings.Contains(strings.ToLower(u.name), iq) {
			continue
		}
		icon := newDefaultImage(u.id, u.images, u.initials, theme.IconInlineSize()*2, ui.bounce.GetFileData, nil)
		inviteRows.Add(newUserButton(icon, u.getDisplayName(), false, nil))
	}
	if len(invitees) > userBoxScrollThreshold {
		i.invitesHost.Objects = []fyne.CanvasObject{newFixedHeightBox(userBoxScrollMaxHeight, container.NewVScroll(inviteRows))}
	} else {
		i.invitesHost.Objects = []fyne.CanvasObject{inviteRows}
	}
	i.invitesHost.Refresh()
}

func (ui *ui) refreshInvitedBy(i *invite) {
	invitedString := i18n.GroupInviteGeneric()
	if i.invitedBy != chat.NilID {
		invitingUser, ok := ui.users.get(i.invitedBy)
		if ok {
			invitedString = i18n.GroupInviteBy(invitingUser.getDisplayName())
		}
	}

	i.inviteLabel.Segments[0].(*widget.TextSegment).Text = invitedString
	i.inviteLabel.Refresh()

	i.buttonData.setLastAction(invitedString, false)
	if i.timestamp > 0 {
		i.buttonData.setLastMessageTime(safeUnixTime(i.timestamp))
	}
}

func (i *invite) setInitial() {
	trimmed := strings.TrimSpace(i.name)
	if trimmed == "" {
		i.initial = "?"
		return
	}
	r, n := utf8.DecodeRuneInString(trimmed)
	if r == utf8.RuneError {
		log.WithFields(log.Fields{
			"rune_error": r,
			"size":       n,
		}).Warn("error setting group initial")
		i.initial = "?"
	} else {
		i.initial = strings.ToUpper(string(r))
	}
}

func (i *invite) getID() chat.ID {
	return i.id
}

func (i *invite) getName() string {
	return i.name
}

func (i *invite) getView() *fyne.Container {
	return i.view
}

func (i *invite) getEntry() *threadEntry {
	return nil
}

func (i *invite) chatHistoryScroll() *chatHistory {
	return nil
}

func (i *invite) getButtonData() *threadButtonData {
	return i.buttonData
}

func (i *invite) getTypingIndicator() *typingIndicator {
	return nil
}

func (i *invite) getLastMessageTime() int64 {
	return i.timestamp
}

func (i *invite) setLastMessageTime(timestamp int64) {
}

func (i *invite) refreshReadReceiptSettingSelection([]string) {}

func (i *invite) refreshTypingIndicatorSettingSelection([]string) {}

func (i *invite) getEditIcon() *defaultImage {
	return i.icon
}

func (i *invite) getHeaderIcon() *defaultImage {
	return nil
}

func (i *invite) setOpened() {
}

func (i *invite) hasBeenOpened() bool {
	return true
}

func (i *invite) getLastOpenTime() int64 {
	return i.lastOpened
}

func (i *invite) hasDraft() bool {
	return false
}
