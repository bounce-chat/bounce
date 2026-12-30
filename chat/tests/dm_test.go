package tests

import (
	"fmt"
	"image/color"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
)

func TestDirectMessageDeliveryReadReceiptsAndTyping(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	fromAlice := alice.Mark()
	fromBob := bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "hello bob", nil, id)
	})

	sent := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentDirectMessage) bool {
		return ev.Text == "hello bob"
	})
	recv := awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.ID == sent.ID
	})
	assert.Equal(t, alice.UserID(), recv.Author)
	assert.Equal(t, "hello bob", recv.Text)

	// Delivery receipt back to Alice.
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.MessageDelivered) bool {
		return ev.MessageID == sent.ID && ev.UserID == bob.UserID()
	})

	// Bob marks the message read -> Alice receives a read receipt.
	fromAlice = alice.Mark()
	bob.Engine().MarkAsRead(recv.ID, chat.TypeDirectMessage)
	rr := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.ReceivedReadReceipt) bool {
		return ev.Target == sent.ID && ev.Actor == bob.UserID()
	})
	assert.Equal(t, sent.ID, rr.Target)

	// Bob disables read receipts for this DM -> next message is not acknowledged with a receipt.
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SetDMReadReceiptSettings(alice.UserID(), true, false, id)
	})
	fromAlice = alice.Mark()
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "quiet read", nil, id)
	})
	sent2 := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentDirectMessage) bool {
		return ev.Text == "quiet read"
	})
	awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.ID == sent2.ID
	})
	bob.Engine().MarkAsRead(sent2.ID, chat.TypeDirectMessage)
	assertNoEventFrom(t, alice, fromAlice, 300*time.Millisecond, func(ev chat.ReceivedReadReceipt) bool {
		return ev.Target == sent2.ID
	})

	// Live cross-engine typing indicator: Alice typing shows on Bob, and sending a DM clears it.
	fromBob = bob.Mark()
	alice.Engine().TypingInDirectMessage(bob.UserID())
	show := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.ShowTypingIndicator) bool {
		return ev.UserID == alice.UserID() && ev.ThreadID == alice.UserID()
	})
	assert.Equal(t, alice.UserID(), show.UserID)

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "finished typing", nil, id)
	})
	awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "finished typing"
	})
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.HideTypingIndicator) bool {
		return ev.UserID == alice.UserID() && ev.ThreadID == alice.UserID()
	})

	// Typing indicator per-DM override updates DMState and suppresses sending indicators.
	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetDMTypingIndicatorSettings(bob.UserID(), true, false, id)
	})
	st := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SetDMState) bool {
		return ev.ID == bob.UserID() && ev.State.OverrideTypingIndicatorSetting
	})
	assert.False(t, st.State.TypingIndicatorsEnabled)

	fromBob = bob.Mark()
	alice.Engine().TypingInDirectMessage(bob.UserID())
	assertNoEventFrom(t, bob, fromBob, 300*time.Millisecond, func(ev chat.ShowTypingIndicator) bool {
		return ev.UserID == alice.UserID() && ev.ThreadID == alice.UserID()
	})
}

func TestNoteToSelfAndDMStatePersistence(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")

	from := alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetOpenDM(alice.UserID(), true, id)
	})
	awaitEventFrom(t, alice, from, defaultTimeout, func(ev chat.SetDMState) bool {
		return ev.ID == alice.UserID() && ev.State.Open
	})

	from = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(alice.UserID(), "remember milk", nil, id)
	})
	sent := awaitEventFrom(t, alice, from, defaultTimeout, func(ev chat.DisplaySentDirectMessage) bool {
		return ev.Text == "remember milk"
	})
	assert.Equal(t, alice.UserID(), sent.Thread)

	// Restarting keeps Note to Self open and preserves its message.
	alice.Restart(t, "")
	init := alice.InitialState()
	assert.True(t, init.Profile != nil)
	assert.True(t, init.Profile.State.Open)

	found := false
	for _, dm := range init.DirectMessages {
		if dm.ID == sent.ID && dm.Text == "remember milk" {
			found = true
			break
		}
	}
	assert.True(t, found)
}

func TestDMRetentionClearHistoryMuteAndCloseOpen(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	// Send an initial message so there is history to load / clear.
	fromBob := bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "before clear", nil, id)
	})
	awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "before clear"
	})

	// Update retention -> both sides see UpdateDMRetention.
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetDMRetention(bob.UserID(), 3600, id)
	})
	ret := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateDMRetention) bool {
		return ev.Thread == alice.UserID()
	})
	assert.Equal(t, int64(3600), ret.Retention)

	// Mute DM -> SetDMState reflects MutedUntil.
	muteUntil := time.Now().Add(time.Hour).Unix()
	fromAlice := alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetDMMutedUntil(bob.UserID(), muteUntil, id)
	})
	dmState := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SetDMState) bool {
		return ev.ID == bob.UserID() && ev.State.MutedUntil == muteUntil
	})
	assert.Equal(t, muteUntil, dmState.State.MutedUntil)

	// Close and re-open DM -> DMHistory event is emitted.
	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetOpenDM(bob.UserID(), false, id)
	})
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SetDMState) bool {
		return ev.ID == bob.UserID() && !ev.State.Open
	})

	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetOpenDM(bob.UserID(), true, id)
	})
	hist := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DMHistory) bool {
		return ev.UserID == bob.UserID()
	})
	assert.True(t, len(hist.History.DirectMessages) >= 1)

	// Clear DM history -> Bob receives UpdateDMClearHistory.
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().ClearDMChatHistory(bob.UserID(), id)
	})
	clr := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateDMClearHistory) bool {
		return ev.Thread == alice.UserID()
	})
	assert.Equal(t, alice.UserID(), clr.Actor)

	// SetDMLastOpened persists across restart (Shutdown drains the action FIFO).
	openedAt := time.Now().Unix() + 60
	alice.Engine().SetDMLastOpened(bob.UserID(), openedAt)
	alice.Restart(t, "")
	foundBob := false
	for _, u := range alice.InitialState().Users {
		if u.ID == bob.UserID() {
			foundBob = true
			assert.Equal(t, openedAt, u.State.LastOpened)
		}
	}
	assert.True(t, foundBob)
}

func TestDMThreadHistoryPagination(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	// Send 5 messages sequentially so we can page 2 at a time.
	const total = 5
	sentIDs := make([]chat.ID, 0, total)
	for i := 0; i < total; i++ {
		text := fmt.Sprintf("msg-%d", i)
		from := alice.Mark()
		alice.MustAction(t, func(id chat.ID) {
			alice.Engine().SendDirectMessage(bob.UserID(), text, nil, id)
		})
		ev := awaitEventFrom(t, alice, from, defaultTimeout, func(ev chat.DisplaySentDirectMessage) bool {
			return ev.Text == text
		})
		sentIDs = append(sentIDs, ev.ID)
	}

	// Page backwards using LoadThreadHistory with limit=2 until HasMore is false.
	var cursor chat.HistoryCursor
	var collected []chat.ID
	for pageNum := 0; pageNum < 10; pageNum++ {
		from := alice.Mark()
		alice.Engine().LoadThreadHistory(bob.UserID(), false, cursor.Timestamp, cursor.SavedAt, cursor.ID, 2)
		page := awaitEventFrom(t, alice, from, defaultTimeout, func(ev chat.ThreadHistoryPage) bool {
			return ev.Thread == bob.UserID() && !ev.IsGroup
		})
		for _, dm := range page.History.DirectMessages {
			collected = append(collected, dm.ID)
		}
		if !page.HasMore {
			break
		}
		assert.True(t, page.NextCursor.IsSet())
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

func TestDraftSyncsAcrossDevicesAndPersistsAcrossRestart(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice1 := newUser(t, mesh, "Alice")
	alice2 := pairSyncDevice(t, alice1, mesh)

	// Non-empty drafts flush on the 5s draft-sync ticker and propagate to sibling devices.
	from2 := alice2.Mark()
	alice1.Engine().UpdateDraft(alice1.UserID(), "half typed draft")
	synced := awaitEventFrom(t, alice2, from2, 10*time.Second, func(ev chat.SetDraft) bool {
		return ev.Draft.Thread == alice1.UserID() && ev.Draft.Text == "half typed draft"
	})
	assert.Equal(t, "half typed draft", synced.Draft.Text)

	// Draft persists across restart on both devices.
	alice1.Restart(t, "")
	found := false
	for _, d := range alice1.InitialState().Drafts {
		if d.Thread == alice1.UserID() && d.Text == "half typed draft" {
			found = true
			break
		}
	}
	assert.True(t, found)

	// Clearing the draft syncs immediately to the sibling device and persists across restart.
	from2 = alice2.Mark()
	alice1.Engine().UpdateDraft(alice1.UserID(), "")
	cleared := awaitEventFrom(t, alice2, from2, defaultTimeout, func(ev chat.SetDraft) bool {
		return ev.Draft.Thread == alice1.UserID() && ev.Draft.Text == ""
	})
	assert.Equal(t, "", cleared.Draft.Text)

	alice1.Restart(t, "")
	for _, d := range alice1.InitialState().Drafts {
		if d.Thread == alice1.UserID() {
			assert.Equal(t, "", d.Text)
		}
	}
}

func TestDMNotificationsAndMarkAllAsRead(t *testing.T) {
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

	// Background Bob with a custom notification icon for Alice's thread.
	icon := tinyPNG(t, 4, 4, color.RGBA{R: 20, G: 90, B: 200, A: 255})
	bob.Engine().SetForeground(false)
	bob.Engine().SetActiveThread(chat.NilID)
	bob.Engine().SetNotificationIcon(alice.UserID().String(), icon)
	// Synchronize Bob's action queue before Alice sends.
	bob.MustAction(t, func(id chat.ID) { bob.Engine().SetOpenDM(alice.UserID(), true, id) })

	fromAlice := alice.Mark()
	fromBob := bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "first unread", nil, id)
	})
	sent1 := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentDirectMessage) bool {
		return ev.Text == "first unread"
	})
	notif1 := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.PostNotification) bool {
		return ev.Kind == chat.NotificationDirectMessage && ev.Text == "first unread"
	})
	assert.Equal(t, alice.UserID(), notif1.AuthorID)
	assert.Equal(t, icon, notif1.Icon)

	fromAlice = alice.Mark()
	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "second unread", nil, id)
	})
	sent2 := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentDirectMessage) bool {
		return ev.Text == "second unread"
	})
	awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.ID == sent2.ID
	})

	// MarkAllDirectMessagesAsRead sends read receipts for both unread messages.
	fromAlice = alice.Mark()
	bob.Engine().MarkAllDirectMessagesAsRead(alice.UserID())
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.ReceivedReadReceipt) bool {
		return ev.Target == sent1.ID && ev.Actor == bob.UserID()
	})
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.ReceivedReadReceipt) bool {
		return ev.Target == sent2.ID && ev.Actor == bob.UserID()
	})

	// MarkAsRead emits ClearNotification for the specific message ID.
	fromBob = bob.Mark()
	bob.Engine().MarkAsRead(sent1.ID, chat.TypeDirectMessage)
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.ClearNotification) bool {
		return ev.ID == notif1.ID
	})

	// Foreground + active thread scrolled down suppresses notifications.
	bob.Engine().SetForeground(true)
	bob.Engine().SetActiveThread(alice.UserID())
	bob.Engine().SetScrolledDown(alice.UserID(), true)
	bob.MustAction(t, func(id chat.ID) { bob.Engine().SetOpenDM(alice.UserID(), true, id) })

	fromBob = bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "while viewing", nil, id)
	})
	awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "while viewing"
	})
	assertNoEventFrom(t, bob, fromBob, 250*time.Millisecond, func(ev chat.PostNotification) bool {
		return ev.Text == "while viewing"
	})
}
