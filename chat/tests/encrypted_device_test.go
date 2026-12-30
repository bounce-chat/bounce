package tests

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
)

func TestEncryptedDeviceStoreAndForwardDMAndAttachment(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice, bob)

	host := newEncryptedHost(t, mesh)
	fromAlice := alice.Mark()
	claimEncryptedHost(t, bob, host)

	// Wait until Alice receives Bob's updateUser announcing the encrypted device before taking Bob offline.
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SetUserState) bool {
		return ev.ID == bob.UserID()
	})

	// Confirm the encrypted device shows up as a device for Bob.
	bob.Restart(t, "")
	foundEnc := false
	for _, d := range bob.InitialState().SyncDevices {
		if d.Encrypted && d.ID == host.DeviceID() {
			foundEnc = true
			break
		}
	}
	assert.True(t, foundEnc)

	// Confirm Bob's mailbox registration on the host settles, then take Bob offline.
	fromAlice = alice.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SendDirectMessage(alice.UserID(), "ping before offline", nil, id)
	})
	awaitDMFrom(t, alice, fromAlice, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "ping before offline"
	})
	alice.Engine().UserConnectionDesired(bob.UserID())
	time.Sleep(250 * time.Millisecond)

	bob.SetOffline(true)

	// Alice sends a message with an attachment while Bob is offline; encrypted host stores it.
	fileContent := []byte("stored on encrypted host while bob is away")
	fromAlice = alice.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "hello offline bob", []chat.OutgoingAttachment{
			{
				Name:   "note.txt",
				Size:   int64(len(fileContent)),
				Reader: io.NopCloser(bytes.NewReader(fileContent)),
			},
		}, id)
	})
	sent := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.DisplaySentDirectMessage) bool {
		return ev.Text == "hello offline bob"
	})
	alice.Engine().UserConnectionDesired(bob.UserID())
	// Wait for Bob's encrypted host to store and ack the sealed DM (Bob himself is offline).
	awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.MessageDelivered) bool {
		return ev.MessageID == sent.ID && ev.UserID == bob.UserID()
	})
	// Allow the small encrypted chunk transfer to the host to complete before taking Alice offline.
	time.Sleep(500 * time.Millisecond)

	// Take Alice offline before Bob comes back so delivery MUST come from the encrypted host.
	alice.SetOffline(true)

	fromBob := bob.Mark()
	bob.SetOffline(false)
	bob.Engine().UserConnectionDesired(bob.UserID())

	recv := awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.ID == sent.ID
	})
	assert.Equal(t, "hello offline bob", recv.Text)
	assert.Equal(t, 1, len(recv.FileAttachments))

	attID := recv.FileAttachments[0].ID
	if !bob.Engine().FileDownloaded(attID) {
		awaitEventFrom(t, bob, fromBob, defaultTimeout, func(ev chat.FileCompleted) bool {
			return ev.ID == attID
		})
	}
	got, err := bob.Engine().GetFileData(attID)
	assert.NoError(t, err)
	assert.Equal(t, fileContent, got)
}

func TestEncryptedDeviceSyncDeviceOfflineCatchUpAndRevocationKeyRoll(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice1 := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice1, bob)

	host := newEncryptedHost(t, mesh)
	claimEncryptedHost(t, alice1, host)

	alice2 := pairSyncDevice(t, alice1, mesh)
	alice3 := pairSyncDevice(t, alice1, mesh)

	// Take alice2 offline, revoke alice3 from alice1 (triggers key roll), and send a new message.
	alice2.SetOffline(true)

	from1 := alice1.Mark()
	alice1.MustAction(t, func(id chat.ID) {
		alice1.Engine().RevokeDevice(alice3.DeviceID(), id)
	})
	awaitEventFrom(t, alice1, from1, defaultTimeout, func(ev chat.DeviceRevoked) bool {
		return ev.ID == alice3.DeviceID()
	})

	// Bob sends a DM while alice2 is offline; alice1 and the encrypted host both receive it.
	from1 = alice1.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SendDirectMessage(alice1.UserID(), "post-roll offline message", nil, id)
	})
	sent := awaitDMFrom(t, alice1, from1, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "post-roll offline message"
	})

	// Also ensure alice1 posts a Note to Self while alice2 is offline.
	from1 = alice1.Mark()
	alice1.MustAction(t, func(id chat.ID) {
		alice1.Engine().SendDirectMessage(alice1.UserID(), "post-roll self note", nil, id)
	})
	selfSent := awaitEventFrom(t, alice1, from1, defaultTimeout, func(ev chat.DisplaySentDirectMessage) bool {
		return ev.Text == "post-roll self note"
	})

	// Allow Alice's encrypted host replication to settle before taking alice1 & bob offline.
	time.Sleep(400 * time.Millisecond)

	// Take alice1 and bob offline so alice2 must catch up purely through the encrypted host.
	alice1.SetOffline(true)
	bob.SetOffline(true)

	from2 := alice2.Mark()
	alice2.SetOffline(false)
	alice2.Engine().UserConnectionDesired(alice2.UserID())

	awaitDMFrom(t, alice2, from2, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.ID == sent.ID
	})
	awaitDMFrom(t, alice2, from2, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.ID == selfSent.ID
	})
}

func TestEncryptedDeviceRenameAndRevoke(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice1 := newUser(t, mesh, "Alice")
	alice2 := pairSyncDevice(t, alice1, mesh)

	host := newEncryptedHost(t, mesh)
	from2 := alice2.Mark()
	claimEncryptedHost(t, alice1, host)
	awaitEventFrom(t, alice2, from2, defaultTimeout, func(ev chat.DeviceAdded) bool {
		return ev.Encrypted && ev.ID == host.DeviceID()
	})

	// Rename the encrypted host and verify propagation + persistence.
	from1 := alice1.Mark()
	from2 = alice2.Mark()
	alice1.MustAction(t, func(id chat.ID) {
		alice1.Engine().RenameDevice(host.DeviceID(), "Home Backup Box", id)
	})
	r1 := awaitEventFrom(t, alice1, from1, defaultTimeout, func(ev chat.DeviceRenamed) bool {
		return ev.ID == host.DeviceID() && ev.Name == "Home Backup Box"
	})
	assert.Equal(t, "Home Backup Box", r1.Name)
	r2 := awaitEventFrom(t, alice2, from2, defaultTimeout, func(ev chat.DeviceRenamed) bool {
		return ev.ID == host.DeviceID() && ev.Name == "Home Backup Box"
	})
	assert.Equal(t, "Home Backup Box", r2.Name)

	alice1.Restart(t, "")
	foundName := ""
	for _, d := range alice1.InitialState().SyncDevices {
		if d.Encrypted && d.ID == host.DeviceID() {
			foundName = d.Name
			break
		}
	}
	assert.Equal(t, "Home Backup Box", foundName)

	// Revoke the encrypted host and verify removal on both devices + persistence.
	// Step into the next second so RemoveEncryptedDevice sorts strictly after AddEncryptedDevice.
	waitNextSecond()
	from1 = alice1.Mark()
	from2 = alice2.Mark()
	alice1.MustAction(t, func(id chat.ID) {
		alice1.Engine().RevokeDevice(host.DeviceID(), id)
	})
	awaitEventFrom(t, alice1, from1, defaultTimeout, func(ev chat.DeviceRevoked) bool {
		return ev.ID == host.DeviceID()
	})
	awaitEventFrom(t, alice2, from2, defaultTimeout, func(ev chat.DeviceRevoked) bool {
		return ev.ID == host.DeviceID()
	})

	alice1.Restart(t, "")
	for _, d := range alice1.InitialState().SyncDevices {
		assert.NotEqual(t, host.DeviceID(), d.ID)
	}
}
