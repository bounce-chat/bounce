package tests

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
)

func TestSyncDevicePairingHistoryRenameRevokeAndActivity(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice1 := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice1, bob)

	// Exchange a DM before pairing so initial sync has history to transfer.
	fromBob := bob.Mark()
	alice1.MustAction(t, func(id chat.ID) {
		alice1.Engine().SendDirectMessage(bob.UserID(), "pre-sync message", nil, id)
	})
	awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "pre-sync message"
	})

	alice2 := pairSyncDevice(t, alice1, mesh)
	assert.Equal(t, alice1.UserID(), alice2.UserID())
	awaitEventFrom(t, alice1, 0, defaultTimeout, func(ev chat.DeviceOnline) bool {
		return ev.ID == alice2.DeviceID()
	})

	// Second device receives the synced DM history via CatchUpMessages or InitialState after restart.
	from1Offline := alice1.Mark()
	alice2.Shutdown()
	awaitEventFrom(t, alice1, from1Offline, defaultTimeout, func(ev chat.DeviceOffline) bool {
		return ev.ID == alice2.DeviceID()
	})
	from1Online := alice1.Mark()
	alice2.Restart(t, "")
	init2 := alice2.InitialState()
	foundHistory := false
	for _, dm := range init2.DirectMessages {
		if dm.Text == "pre-sync message" {
			foundHistory = true
			break
		}
	}
	assert.True(t, foundHistory)

	// Live messages sent by Bob arrive on both of Alice's devices.
	from1 := alice1.Mark()
	from2 := alice2.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SendDirectMessage(alice1.UserID(), "to both devices", nil, id)
	})
	awaitDMFrom(t, alice1, from1, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "to both devices"
	})
	awaitDMFrom(t, alice2, from2, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "to both devices"
	})

	// Activity signal is ephemeral (sent only to currently connected sync devices), so wait until
	// both devices have reconnected after the restart before signaling activity.
	awaitEventFrom(t, alice1, from1Online, defaultTimeout, func(ev chat.DeviceOnline) bool {
		return ev.ID == alice2.DeviceID()
	})
	awaitEventFrom(t, alice2, 0, defaultTimeout, func(ev chat.DeviceOnline) bool {
		return ev.ID == alice1.DeviceID()
	})
	from2 = alice2.Mark()
	alice1.Engine().CurrentDeviceActive()
	awaitEventFrom(t, alice2, from2, defaultTimeout, func(chat.AnotherDeviceActive) bool { return true })

	// Rename device propagates to sibling device.
	from2 = alice2.Mark()
	alice1.MustAction(t, func(id chat.ID) {
		alice1.Engine().RenameDevice(alice2.DeviceID(), "Alice Tablet", id)
	})
	renamed := awaitEventFrom(t, alice2, from2, defaultTimeout, func(ev chat.DeviceRenamed) bool {
		return ev.ID == alice2.DeviceID()
	})
	assert.Equal(t, "Alice Tablet", renamed.Name)

	// Revoke second device -> second device learns it is revoked and stops receiving new messages.
	from2 = alice2.Mark()
	alice1.MustAction(t, func(id chat.ID) {
		alice1.Engine().RevokeDevice(alice2.DeviceID(), id)
	})
	awaitEventFrom(t, alice2, from2, defaultTimeout, func(ev chat.DeviceRevoked) bool {
		return ev.ID == alice2.DeviceID()
	})

	from1 = alice1.Mark()
	from2 = alice2.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SendDirectMessage(alice1.UserID(), "after revoke", nil, id)
	})
	awaitDMFrom(t, alice1, from1, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "after revoke"
	})
	assertNoEventFrom(t, alice2, from2, 300*time.Millisecond, func(ev chat.DisplayDirectMessage) bool {
		return ev.Text == "after revoke"
	})
}

func TestMultiNetworkListenerFailover(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice", "net-a", "net-b")
	bob := newUser(t, mesh, "Bob", "net-a", "net-b")
	addContact(t, alice, bob)

	// Drop net-a without firing Bounce's global NetworkOffline, then restart Alice so her
	// fresh dial attempt tries net-a first and fails over to net-b.
	bob.networks[0].DropNetwork()
	alice.networks[0].DropNetwork()

	// Both devices should still advertise listeners on both networks across restart.
	alice.Restart(t, "")
	assert.Equal(t, 1, len(alice.InitialState().SyncDevices))
	assert.Equal(t, 2, len(alice.InitialState().SyncDevices[0].Listeners))

	fromBob := bob.Mark()
	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "delivered over net-b", nil, id)
	})
	dm := awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "delivered over net-b"
	})
	assert.Equal(t, "delivered over net-b", dm.Text)
}

func TestPerNetworkOfflineFailsOverWithoutGlobalOffline(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice", "net-a", "net-b")
	bob := newUser(t, mesh, "Bob", "net-a", "net-b")
	addContact(t, alice, bob)

	// Take primary network net-a explicitly offline on both peers (firing NetworkOffline on net-a only)
	// while fallback net-b stays online. Neither peer should emit a global NetworkOffline event, and
	// traffic should seamlessly fail over to net-b.
	fromAlice := alice.Mark()
	fromBob := bob.Mark()
	alice.networks[0].SetOffline(true)
	bob.networks[0].SetOffline(true)

	assert.True(t, alice.Engine().NetworkOnline())
	assert.True(t, bob.Engine().NetworkOnline())
	assertNoEventFrom(t, alice, fromAlice, 200*time.Millisecond, func(chat.NetworkOffline) bool { return true })
	assertNoEventFrom(t, bob, fromBob, 200*time.Millisecond, func(chat.NetworkOffline) bool { return true })

	alice.MustAction(t, func(id chat.ID) {
		alice.Engine().SendDirectMessage(bob.UserID(), "failover after net-a offline", nil, id)
	})
	dm := awaitDMFrom(t, bob, fromBob, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "failover after net-a offline"
	})
	assert.Equal(t, "failover after net-a offline", dm.Text)

	// Taking the last remaining network (net-b) offline MUST emit global NetworkOffline.
	fromAlice2 := alice.Mark()
	alice.networks[1].SetOffline(true)
	awaitEventFrom(t, alice, fromAlice2, defaultTimeout, func(chat.NetworkOffline) bool { return true })
	assert.False(t, alice.Engine().NetworkOnline())
}

func TestBackgroundSyncWaitForSync(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice1 := newUser(t, mesh, "Alice")
	bob := newUser(t, mesh, "Bob")
	addContact(t, alice1, bob)
	alice2 := pairSyncDevice(t, alice1, mesh)

	// Take alice2 offline while Bob sends a message.
	alice2.SetOffline(true)
	from1 := alice1.Mark()
	bob.MustAction(t, func(id chat.ID) {
		bob.Engine().SendDirectMessage(alice1.UserID(), "queued while offline", nil, id)
	})
	awaitDMFrom(t, alice1, from1, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "queued while offline"
	})

	// Bring alice2 back online and WaitForSync should settle and receive the message.
	from2 := alice2.Mark()
	alice2.SetOffline(false)
	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()
	synced := alice2.Engine().WaitForSync(ctx)
	assert.True(t, synced)

	awaitDMFrom(t, alice2, from2, defaultTimeout, func(dm chat.DirectMessage) bool {
		return dm.Text == "queued while offline"
	})
}

func TestSyncDeviceWrongSecretRejected(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")
	fresh := openTestClient(t, mesh, clientOptions{withKeystore: true})
	awaitEvent(t, fresh, func(chat.NetworkOnline) bool { return true })

	fromAlice := alice.Mark()
	reqID := chat.NewID()
	alice.Engine().RequestSyncString(reqID)
	syncStr := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SyncString) bool {
		return ev.ActionID == reqID
	})

	lastColon := strings.LastIndex(syncStr.Value, ":")
	assert.True(t, lastColon > 0)
	badSecret := syncStr.Value[:lastColon+1] + "00000000000000000000000000000000"

	fromFresh := fresh.Mark()
	fresh.MustAction(t, func(id chat.ID) {
		fresh.Engine().RequestToSync(badSecret, id)
	})
	rej := awaitEventFrom(t, fresh, fromFresh, defaultTimeout, func(chat.SyncDeviceRequestRejected) bool { return true })
	assert.True(t, rej.Peer != "")
}

func TestCancelSyncRequest(t *testing.T) {
	t.Parallel()
	mesh := newTestMesh()
	alice := newUser(t, mesh, "Alice")

	// Once a profile exists, CancelSyncRequest returns false.
	assert.False(t, alice.Engine().CancelSyncRequest())

	fresh := openTestClient(t, mesh, clientOptions{withKeystore: true})
	awaitEvent(t, fresh, func(chat.NetworkOnline) bool { return true })

	fromAlice := alice.Mark()
	reqID := chat.NewID()
	alice.Engine().RequestSyncString(reqID)
	syncStr := awaitEventFrom(t, alice, fromAlice, defaultTimeout, func(ev chat.SyncString) bool {
		return ev.ActionID == reqID
	})

	// Hold the dial so CancelSyncRequest runs deterministically while RequestToSync is in flight.
	dialEntered := make(chan struct{}, 1)
	dialRelease := make(chan struct{})
	fresh.networks[0].SetDialGate(dialEntered, dialRelease)
	t.Cleanup(func() {
		fresh.networks[0].SetDialGate(nil, nil)
	})

	fromFresh := fresh.Mark()
	syncActionID := chat.NewID()
	fresh.Engine().RequestToSync(syncStr.Value, syncActionID)

	select {
	case <-dialEntered:
	case <-time.After(defaultTimeout):
		t.Fatal("timed out waiting for sync request dial")
	}

	assert.True(t, fresh.Engine().CancelSyncRequest())
	close(dialRelease)

	res := awaitEventFrom(t, fresh, fromFresh, defaultTimeout, func(ev chat.ActionResult) bool {
		return ev.ActionID == syncActionID
	})
	assert.False(t, res.OK)
	assert.Equal(t, chat.ErrorSyncRequestCancelled, res.ErrorCode)

	fresh.Restart(t, "")
	assert.True(t, fresh.InitialState().Profile == nil)
}
