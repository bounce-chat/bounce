package tests

import (
	"image/color"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
)

func TestOnboardingInitialStateAndProfileSetup(t *testing.T) {
	mesh := newTestMesh()
	c := openTestClient(t, mesh, clientOptions{withKeystore: true})

	init := c.InitialState()
	assert.True(t, init.Profile == nil)
	assert.Equal(t, 0, len(init.Users))
	assert.Equal(t, 0, len(init.Groups))
	assert.True(t, init.SecurityStatus.KeystoreUsed)
	assert.False(t, init.SecurityStatus.PasswordSet)

	awaitEvent(t, c, func(chat.NetworkOnline) bool { return true })

	avatar := tinyPNG(t, 4, 4, color.RGBA{R: 10, G: 120, B: 200, A: 255})
	from := c.Mark()
	c.MustAction(t, func(id chat.ID) {
		c.Engine().SetProfile("Alice", avatar, "Alice Laptop", id)
	})

	ps := awaitEventFrom(t, c, from, defaultTimeout, func(chat.ProfileSet) bool { return true })
	assert.Equal(t, "Alice", ps.User.Name)
	assert.NotEqual(t, chat.NilID, ps.User.ID)
	assert.Equal(t, 1, len(ps.User.Images))
	assert.True(t, ps.Device.Local)
	assert.Equal(t, 1, len(ps.Device.Listeners))
	assert.Equal(t, "testnet", ps.Device.Listeners[0].Network)
	renamed := awaitEventFrom(t, c, from, defaultTimeout, func(ev chat.DeviceRenamed) bool {
		return ev.ID == ps.Device.ID
	})
	assert.Equal(t, "Alice Laptop", renamed.Name)

	// Avatar bytes are readable through the exported file API and stored in blobs/.
	data, err := c.Engine().GetFileData(ps.User.Images[0])
	assert.NoError(t, err)
	assert.Equal(t, avatar, data)
	_, err = c.Engine().GetFilePath(ps.User.Images[0])
	assert.IsError(t, err, chat.ErrFileInBlobs)

	// Restarting reloads the saved profile, local device, and avatar.
	c.Restart(t, "")
	after := c.InitialState()
	assert.True(t, after.Profile != nil)
	assert.Equal(t, ps.User.ID, after.Profile.ID)
	assert.Equal(t, "Alice", after.Profile.Name)
	assert.Equal(t, 1, len(after.SyncDevices))
	assert.Equal(t, "Alice Laptop", after.SyncDevices[0].Name)
}

func TestProfileUpdatesPropagateToContacts(t *testing.T) {
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	fromBob := bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().UpdateProfileName("Alice Renamed", id)
	})
	nameEv := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateUserUpdateName) bool {
		return ev.User == alice.UserID()
	})
	assert.Equal(t, "Alice", nameEv.OldName)
	assert.Equal(t, "Alice Renamed", nameEv.Name)

	fromBob = bob.Mark()
	avatar := tinyPNG(t, 4, 4, color.RGBA{R: 220, G: 40, B: 80, A: 255})
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().UpdateProfileImage(avatar, id)
	})
	imgEv := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.UpdateUserUpdateImage) bool {
		return ev.User == alice.UserID()
	})
	assert.Equal(t, alice.UserID(), imgEv.User)

	userState := awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.SetUserState) bool {
		return ev.ID == alice.UserID() && len(ev.Images) > 0
	})
	imgID := userState.Images[len(userState.Images)-1]
	awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.FileCompleted) bool {
		return ev.ID == imgID
	})
	got, err := bob.Engine().GetFileData(imgID)
	assert.NoError(t, err)
	assert.Equal(t, avatar, got)
}

func TestAddUserInvalidStringRejected(t *testing.T) {
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")

	res := alice.DoAction(t, func(id chat.ID) {
		alice.Engine().RequestToAddUser("not-a-valid-add-user-string", id)
	})
	assert.False(t, res.OK)
	assert.True(t, res.Error != "")
}

func TestContactAliasNotesAndBlockUnblock(t *testing.T) {
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	fromAlice := alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().AliasUser(bob.UserID(), "Bobby", id)
	})
	st := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SetUserState) bool {
		return ev.ID == bob.UserID() && ev.Alias == "Bobby"
	})
	assert.Equal(t, "Bobby", st.Alias)

	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SetUserNotes(bob.UserID(), "Met at conference", id)
	})
	st = awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SetUserState) bool {
		return ev.ID == bob.UserID() && ev.Notes == "Met at conference"
	})
	assert.Equal(t, "Met at conference", st.Notes)

	// Block Bob: messages Bob sends while blocked are dropped.
	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().BlockUser(bob.UserID(), id)
	})
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SetUserState) bool {
		return ev.ID == bob.UserID() && ev.Blocked
	})

	fromAlice = alice.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SendDirectMessage(alice.UserID(), "should be blocked", nil, id)
	})
	assertNoEventFrom(t, alice, fromAlice, 300*time.Millisecond, func(ev chat.DisplayDirectMessage) bool {
		return ev.Text == "should be blocked"
	})

	// Unblock Bob: reconnect and verify subsequent messages flow through.
	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().UnblockUser(bob.UserID(), id)
	})
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SetUserState) bool {
		return ev.ID == bob.UserID() && !ev.Blocked
	})
	alice.Engine().UserConnectionDesired(bob.UserID())
	bob.Engine().UserConnectionDesired(alice.UserID())

	fromAlice = alice.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SendDirectMessage(alice.UserID(), "back online", nil, id)
	})
	dm := awaitDMFrom(t, alice, fromAlice, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "back online"
	})
	assert.Equal(t, bob.UserID(), dm.Author)
}
