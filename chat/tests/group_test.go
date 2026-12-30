package tests

import (
	"fmt"
	"image/color"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
)

func groupHasInvite(g chat.Group, userID chat.ID) bool {
	for _, u := range g.Invites {
		if u.ID == userID {
			return true
		}
	}
	return false
}

func TestGroupLifecycleMessagesAdminRolesAndPermissions(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	carol := newUser(t, mesh, "Carol")
	addContact(t, alice, bob)
	addContact(t, alice, carol)

	// Ensure Bob requires manual invite acceptance so we exercise AcceptInvite.
	bob.Engine().SetAutoJoinGroups(chat.NeverAutoJoinGroups)
	awaitEvent(t, bob, func(ev chat.SetSettings) bool {
		return ev.AutoJoinGroups == chat.NeverAutoJoinGroups
	})

	fromBob := bob.Mark()
	groupID := createGroup(t, alice, "Core Team", bob)

	// Bob receives the invite and accepts it.
	inviteEv := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
		return ev.ID == groupID && groupHasInvite(ev.Group, bob.UserID())
	})
	assert.Equal(t, int64(0), inviteEv.AcceptedAt)

	fromAlice := alice.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().AcceptInvite(groupID, id)
	})
	accepted := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateGroupInviteAccepted) bool {
		return ev.Thread == groupID && ev.Actor == bob.UserID()
	})
	// Ensure wall clock is strictly past acceptInvite's timestamp before Bob issues follow-up group updates.
	waitAfterTimestamp(accepted.Timestamp)

	// Messaging, read receipts, and typing indicators in group.
	// Live group typing indicator shows on Bob and hides when Alice sends a message.
	fromBob = bob.Mark()
	alice.Engine().TypingInGroup(groupID)
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.ShowTypingIndicator) bool {
		return ev.UserID == alice.UserID() && ev.ThreadID == groupID
	})

	fromBob = bob.Mark()
	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendGroupMessage(groupID, "welcome to core", nil, id)
	})
	sent := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentGroupMessage) bool {
		return ev.Thread == groupID && ev.Text == "welcome to core"
	})
	recv := awaitGroupMessageFrom(t, bob, fromBob, defaultTimeout, func(gm chat.GroupMessage) bool {
		return gm.ID == sent.ID
	})
	assert.Equal(t, alice.UserID(), recv.Author)
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.HideTypingIndicator) bool {
		return ev.UserID == alice.UserID() && ev.ThreadID == groupID
	})

	fromAlice = alice.Mark()
	bob.Engine().MarkAsRead(recv.ID, chat.TypeGroupMessage)
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.ReceivedReadReceipt) bool {
		return ev.Target == sent.ID && ev.Actor == bob.UserID()
	})

	fromBob = bob.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SetGroupTypingIndicatorSettings(groupID, true, false, id)
	})
	tState := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
		return ev.ID == groupID && ev.OverrideTypingIndicatorSetting
	})
	assert.False(t, tState.TypingIndicatorsEnabled)

	fromAlice = alice.Mark()
	bob.Engine().TypingInGroup(groupID)
	assertNoEventFrom(t, alice, fromAlice, 300*time.Millisecond, func(ev chat.ShowTypingIndicator) bool {
		return ev.UserID == bob.UserID() && ev.ThreadID == groupID
	})

	// Rename group and change group image.
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().RenameGroup(groupID, "Core Engineering", id)
	})
	renamed := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupName) bool {
		return ev.Thread == groupID && ev.Name == "Core Engineering"
	})
	assert.Equal(t, "Core Engineering", renamed.Name)

	fromBob = bob.Mark()
	icon := tinyPNG(t, 4, 4, color.RGBA{R: 50, G: 180, B: 90, A: 255})
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetGroupImage(groupID, icon, id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupUserChangedGroupImage) bool {
		return ev.Thread == groupID
	})
	gState := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
		return ev.ID == groupID && len(ev.Images) > 0
	})
	iconID := gState.Images[len(gState.Images)-1]
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.FileCompleted) bool {
		return ev.ID == iconID
	})
	gotIcon, err := bob.Engine().GetFileData(iconID)
	assert.NoError(t, err)
	assert.Equal(t, icon, gotIcon)

	// Promote Bob and restrict posting/edits/user-management (all start unrestricted/non-admin).
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().PromoteGroupAdmin(groupID, bob.UserID(), id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupAdminPromoted) bool {
		return ev.Thread == groupID && ev.UserID == bob.UserID()
	})

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().RestrictPosting(groupID, id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupPostingRestricted) bool {
		return ev.Thread == groupID
	})

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().RestrictGroupEdits(groupID, id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupEditsRestricted) bool {
		return ev.Thread == groupID
	})

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().RestrictUserManagement(groupID, id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupUserManagementRestricted) bool {
		return ev.Thread == groupID
	})

	// Advance one Unix second so reversing each state transition sorts strictly after the forward update.
	waitNextSecond()

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().DemoteGroupAdmin(groupID, bob.UserID(), id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupAdminDemoted) bool {
		return ev.Thread == groupID && ev.UserID == bob.UserID()
	})

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().UnrestrictPosting(groupID, id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupPostingUnrestricted) bool {
		return ev.Thread == groupID
	})

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().UnrestrictGroupEdits(groupID, id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupEditsUnrestricted) bool {
		return ev.Thread == groupID
	})

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().UnrestrictUserManagement(groupID, id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupUserManagementUnrestricted) bool {
		return ev.Thread == groupID
	})

	// Retention, clear history, and mute.
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetGroupRetention(groupID, 7200, id)
	})
	ret := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupRetention) bool {
		return ev.Thread == groupID && ev.Retention == 7200
	})
	assert.Equal(t, int64(7200), ret.Retention)

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().ClearGroupChatHistory(groupID, id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupClearHistory) bool {
		return ev.Thread == groupID
	})

	// Invite Carol, revoke invite, re-invite, remove, and finally delete group.
	fromCarol := carol.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().InviteUserToGroup(groupID, carol.UserID(), id)
	})
	awaitEventFrom(t, carol, fromCarol, defaultTimeout, func(ev chat.SetGroupState) bool {
		return ev.ID == groupID && groupHasInvite(ev.Group, carol.UserID())
	})

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().RevokeInvite(groupID, carol.UserID(), id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateGroupInviteRevoked) bool {
		return ev.Thread == groupID && ev.UserID == carol.UserID()
	})

	// Remove Bob -> Bob sees RemovedFromGroup.
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().RemoveUserFromGroup(groupID, bob.UserID(), id)
	})
	removed := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.RemovedFromGroup) bool {
		return ev.Group == groupID
	})
	assert.Equal(t, alice.UserID(), removed.Actor)

	// Delete group -> Alice sees GroupDeleted.
	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().DeleteGroup(groupID, id)
	})
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.GroupDeleted) bool {
		return ev.Group == groupID
	})
}

func TestGroupAutoJoinPolicies(t *testing.T) {
	t.Parallel()
	t.Run("NeverAutoJoinRequiresManualAccept", func(t *testing.T) {
		t.Parallel()
		mesh := newTestMesh()
		alice := newUser(t, mesh, "Alice")
		bob := newUser(t, mesh, "Bob")
		addContact(t, alice, bob)

		bob.Engine().SetAutoJoinGroups(chat.NeverAutoJoinGroups)
		awaitEvent(t, bob, func(ev chat.SetSettings) bool {
			return ev.AutoJoinGroups == chat.NeverAutoJoinGroups
		})

		fromBob := bob.Mark()
		groupID := createGroup(t, alice, "Manual Only", bob)
		g := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
			return ev.ID == groupID && groupHasInvite(ev.Group, bob.UserID())
		})
		assert.Equal(t, int64(0), g.AcceptedAt)
		assertNoEventFrom(t, bob, fromBob, 250*time.Millisecond, func(ev chat.UpdateGroupInviteAccepted) bool {
			return ev.Thread == groupID
		})
	})

	t.Run("OnlyAutoJoinWithNoNewUsers", func(t *testing.T) {
		t.Parallel()
		mesh := newTestMesh()
		alice := newUser(t, mesh, "Alice")
		bob := newUser(t, mesh, "Bob")
		stranger := newUser(t, mesh, "Stranger")
		addContact(t, alice, bob)
		addContact(t, alice, stranger)
		// Note: Bob and Stranger are NOT contacts. Default policy is OnlyAutoJoinGroupsWithNoNewUsers.
		assert.Equal(t, chat.OnlyAutoJoinGroupsWithNoNewUsers, bob.InitialState().Settings.AutoJoinGroups)

		// Group with only Alice + Bob -> Bob auto-joins.
		fromAlice := alice.Mark()
		gKnown := createGroup(t, alice, "Known Only", bob)
		awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateGroupInviteAccepted) bool {
			return ev.Thread == gKnown && ev.Actor == bob.UserID()
		})

		// Group containing Stranger -> Bob stays invited and does NOT auto-join.
		fromBob := bob.Mark()
		gUnknown := createGroup(t, alice, "With Stranger", bob, stranger)
		ev := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
			return ev.ID == gUnknown
		})
		assert.Equal(t, int64(0), ev.AcceptedAt)
		assertNoEventFrom(t, bob, fromBob, 250*time.Millisecond, func(ev chat.UpdateGroupInviteAccepted) bool {
			return ev.Thread == gUnknown && ev.Actor == bob.UserID()
		})
	})

	t.Run("AlwaysAutoJoinJoinsWithStrangers", func(t *testing.T) {
		t.Parallel()
		mesh := newTestMesh()
		alice := newUser(t, mesh, "Alice")
		bob := newUser(t, mesh, "Bob")
		stranger := newUser(t, mesh, "Stranger")
		addContact(t, alice, bob)
		addContact(t, alice, stranger)

		bob.Engine().SetAutoJoinGroups(chat.AlwaysAutoJoinGroups)
		awaitEvent(t, bob, func(ev chat.SetSettings) bool {
			return ev.AutoJoinGroups == chat.AlwaysAutoJoinGroups
		})
		// Auto-join only applies to invites created strictly after the setting change timestamp.
		waitNextSecond()

		fromAlice := alice.Mark()
		gID := createGroup(t, alice, "Open To All", bob, stranger)
		awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateGroupInviteAccepted) bool {
			return ev.Thread == gID && ev.Actor == bob.UserID()
		})
	})
}

func TestGroupRejectInviteLeaveAndBlock(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	bob.Engine().SetAutoJoinGroups(chat.NeverAutoJoinGroups)
	awaitEvent(t, bob, func(ev chat.SetSettings) bool {
		return ev.AutoJoinGroups == chat.NeverAutoJoinGroups
	})

	// Reject invite.
	fromBob := bob.Mark()
	fromAlice := alice.Mark()
	g1 := createGroup(t, alice, "Reject Me", bob)
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
		return ev.ID == g1 && groupHasInvite(ev.Group, bob.UserID())
	})
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().RejectInvite(g1, id)
	})
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateGroupInviteRejected) bool {
		return ev.Thread == g1 && ev.Actor == bob.UserID()
	})

	// Join then block group.
	fromBob = bob.Mark()
	fromAlice = alice.Mark()
	g2 := createGroup(t, alice, "Block Me", bob)
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
		return ev.ID == g2 && groupHasInvite(ev.Group, bob.UserID())
	})
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().AcceptInvite(g2, id)
	})
	accepted := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateGroupInviteAccepted) bool {
		return ev.Thread == g2 && ev.Actor == bob.UserID()
	})
	waitAfterTimestamp(accepted.Timestamp)

	fromAlice = alice.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().BlockGroup(g2, id)
	})
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UserBlockedGroup) bool {
		return ev.Thread == g2 && ev.Actor == bob.UserID()
	})

	// Join then leave group voluntarily (self-removal).
	fromBob = bob.Mark()
	fromAlice = alice.Mark()
	g3 := createGroup(t, alice, "Leave Me", bob)
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
		return ev.ID == g3 && groupHasInvite(ev.Group, bob.UserID())
	})
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().AcceptInvite(g3, id)
	})
	accepted3 := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateGroupInviteAccepted) bool {
		return ev.Thread == g3 && ev.Actor == bob.UserID()
	})
	waitAfterTimestamp(accepted3.Timestamp)

	// Reconnect after offline via GroupConnectionDesired before leaving.
	bob.SetOffline(true)
	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendGroupMessage(g3, "while bob offline", nil, id)
	})
	sentOffline := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentGroupMessage) bool {
		return ev.Thread == g3 && ev.Text == "while bob offline"
	})
	fromBob = bob.Mark()
	bob.SetOffline(false)
	bob.Engine().GroupConnectionDesired(g3)
	awaitGroupMessageFrom(t, bob, fromBob, defaultTimeout, func(gm chat.GroupMessage) bool {
		return gm.ID == sentOffline.ID
	})

	fromAlice = alice.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().RemoveUserFromGroup(g3, bob.UserID(), id)
	})
	left := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateGroupRemoveUser) bool {
		return ev.Thread == g3 && ev.Actor == bob.UserID() && ev.User == bob.UserID()
	})
	assert.Equal(t, bob.UserID(), left.User)
	bob.Restart(t, "")
	for _, g := range bob.InitialState().Groups {
		assert.NotEqual(t, g3, g.ID)
	}
}

func TestGroupThreadHistoryPagination(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	fromAlice := alice.Mark()
	gID := createGroup(t, alice, "Paged Group", bob)
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateGroupInviteAccepted) bool {
		return ev.Thread == gID && ev.Actor == bob.UserID()
	})

	const total = 5
	sentIDs := make([]chat.ID, 0, total)
	for i := 0; i < total; i++ {
		text := fmt.Sprintf("gmsg-%d", i)
		from := alice.Mark()
		alice.MustAction(t, func(id chat.ID) {
			alice.Engine().SendGroupMessage(gID, text, nil, id)
		})
		ev := awaitEventFrom(t, alice, from, defaultTimeout, func(ev chat.DisplaySentGroupMessage) bool {
			return ev.Thread == gID && ev.Text == text
		})
		sentIDs = append(sentIDs, ev.ID)
	}

	var cursor chat.HistoryCursor
	var collected []chat.ID
	for pageNum := 0; pageNum < 10; pageNum++ {
		from := alice.Mark()
		alice.Engine().LoadThreadHistory(gID, true, cursor.Timestamp, cursor.SavedAt, cursor.ID, 2)
		page := awaitEventFrom(t, alice, from, defaultTimeout, func(ev chat.ThreadHistoryPage) bool {
			return ev.Thread == gID && ev.IsGroup
		})
		for _, gm := range page.History.GroupMessages {
			collected = append(collected, gm.ID)
		}
		if !page.HasMore {
			break
		}
		cursor = page.NextCursor
	}
	assert.Equal(t, total, len(collected))
	for _, id := range sentIDs {
		found := false
		for _, got := range collected {
			if got == id {
				found = true
				break
			}
		}
		assert.True(t, found)
	}
}

func TestGroupNotificationsMuteAndMarkAllAsRead(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)
	t.Cleanup(func() {
		if eng := bob.Engine(); eng != nil {
			eng.SetForeground(false)
			eng.SetActiveThread(chat.NilID)
		}
	})

	fromAlice := alice.Mark()
	gID := createGroup(t, alice, "Alerts Group", bob)
	accepted := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.UpdateGroupInviteAccepted) bool {
		return ev.Thread == gID && ev.Actor == bob.UserID()
	})
	waitAfterTimestamp(accepted.Timestamp)

	bob.Engine().SetForeground(false)
	bob.Engine().SetActiveThread(chat.NilID)
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SetGroupReadReceiptSettings(gID, true, true, id)
	})

	fromAlice = alice.Mark()
	fromBob := bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendGroupMessage(gID, "group ping 1", nil, id)
	})
	sent1 := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentGroupMessage) bool {
		return ev.Text == "group ping 1"
	})
	notif := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.PostNotification) bool {
		return ev.Kind == chat.NotificationGroupMessage && ev.Text == "group ping 1"
	})
	assert.Equal(t, "Alerts Group", notif.GroupName)

	fromAlice = alice.Mark()
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendGroupMessage(gID, "group ping 2", nil, id)
	})
	sent2 := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentGroupMessage) bool {
		return ev.Text == "group ping 2"
	})
	awaitGroupMessageFrom(t, bob, fromBob, defaultTimeout, func(gm chat.GroupMessage) bool {
		return gm.ID == sent2.ID
	})

	// MarkAllGroupMessagesAsRead sends read receipts for both unread messages.
	fromAlice = alice.Mark()
	bob.Engine().MarkAllGroupMessagesAsRead(gID)
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.ReceivedReadReceipt) bool {
		return ev.Target == sent1.ID && ev.Actor == bob.UserID()
	})
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.ReceivedReadReceipt) bool {
		return ev.Target == sent2.ID && ev.Actor == bob.UserID()
	})
	fromBob = bob.Mark()
	bob.Engine().MarkAsRead(sent1.ID, chat.TypeGroupMessage)
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.ClearNotification) bool {
		return ev.ID == notif.ID
	})

	// Muting the group suppresses subsequent notifications.
	muteUntil := time.Now().Add(time.Hour).Unix()
	fromBob = bob.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SetGroupMutedUntil(gID, muteUntil, id)
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
		return ev.ID == gID && ev.MutedUntil == muteUntil
	})

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendGroupMessage(gID, "while muted", nil, id)
	})
	awaitGroupMessageFrom(t, bob, fromBob, defaultTimeout, func(gm chat.GroupMessage) bool {
		return gm.Text == "while muted"
	})
	assertNoEventFrom(t, bob, fromBob, 250*time.Millisecond, func(ev chat.PostNotification) bool {
		return ev.Text == "while muted"
	})

	// Disabling group read receipts via per-group override suppresses outgoing receipts.
	waitNextSecond()
	fromBob = bob.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SetGroupReadReceiptSettings(gID, true, false, id)
	})
	rrState := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetGroupState) bool {
		return ev.ID == gID && ev.OverrideReadReceiptSetting && !ev.ReadReceiptsEnabled
	})
	assert.False(t, rrState.ReadReceiptsEnabled)
	fromAlice = alice.Mark()
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendGroupMessage(gID, "quiet group read", nil, id)
	})
	sentQuiet := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentGroupMessage) bool {
		return ev.Text == "quiet group read"
	})
	awaitGroupMessageFrom(t, bob, fromBob, defaultTimeout, func(gm chat.GroupMessage) bool {
		return gm.ID == sentQuiet.ID
	})
	bob.Engine().MarkAsRead(sentQuiet.ID, chat.TypeGroupMessage)
	assertNoEventFrom(t, alice, fromAlice, 300*time.Millisecond, func(ev chat.ReceivedReadReceipt) bool {
		return ev.Target == sentQuiet.ID
	})

	// SetGroupLastOpened persists across restart (Shutdown drains the action FIFO).
	openedAt := time.Now().Unix() + 60
	bob.Engine().SetGroupLastOpened(gID, openedAt)
	bob.Restart(t, "")
	foundGroup := false
	for _, g := range bob.InitialState().Groups {
		if g.ID == gID {
			foundGroup = true
			assert.Equal(t, openedAt, g.LastOpened)
		}
	}
	assert.True(t, foundGroup)
}
