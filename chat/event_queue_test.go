package chat

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

func TestEventQueueInitialEventIsAlwaysFirst(t *testing.T) {
	q := newEventQueue()
	defer q.close()

	id1 := NewID()
	id2 := NewID()
	q.emit(DeleteItem{ID: id1})
	q.emit(DeleteItem{ID: id2})

	// Nothing is delivered before emitInitial.
	select {
	case ev := <-q.events():
		t.Fatalf("unexpected event before emitInitial: %T", ev)
	case <-time.After(20 * time.Millisecond):
	}

	q.emitInitial(InitialState{NetworkOnline: true})
	q.close()

	var got []Event
	for ev := range q.events() {
		got = append(got, ev)
	}
	assert.Equal(t, 3, len(got))
	assert.Equal(t, "InitialState", got[0].EventType())
	assert.True(t, got[0].(InitialState).NetworkOnline)
	assert.Equal(t, id1, got[1].(DeleteItem).ID)
	assert.Equal(t, id2, got[2].(DeleteItem).ID)
}

func TestEventQueueCoalescesProgressUpdates(t *testing.T) {
	q := newEventQueue()

	fileA := NewID()
	fileB := NewID()

	// Emit before initialReady so all items sit unread in pending and coalesce deterministically.
	q.emit(FileDownloadProgress{ID: fileA, Progress: 0.1})
	q.emit(FileDownloadProgress{ID: fileB, Progress: 0.2})
	q.emit(FileDownloadProgress{ID: fileA, Progress: 0.5})
	q.emit(FileDownloadProgress{ID: fileA, Progress: 0.9})
	q.emit(InitialSyncProgress{Completed: 1, Total: 4})
	q.emit(InitialSyncProgress{Completed: 3, Total: 4})
	q.emit(FileCompleted{ID: fileA})

	q.emitInitial(InitialState{})
	q.close()

	var got []Event
	for ev := range q.events() {
		got = append(got, ev)
	}
	assert.Equal(t, 5, len(got))
	assert.Equal(t, "InitialState", got[0].EventType())
	assert.Equal(t, Event(FileDownloadProgress{ID: fileA, Progress: 0.9}), got[1])
	assert.Equal(t, Event(FileDownloadProgress{ID: fileB, Progress: 0.2}), got[2])
	assert.Equal(t, Event(InitialSyncProgress{Completed: 3, Total: 4}), got[3])
	assert.Equal(t, Event(FileCompleted{ID: fileA}), got[4])
}

func TestEventQueueNonBlockingBeyondOutputBufferAndBatchAtomic(t *testing.T) {
	q := newEventQueue()
	q.emitInitial(InitialState{})

	const total = eventQueueOutBuffer * 4
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < total; i++ {
			id := NewID()
			q.emit(UserOnline{ID: id}, UserOffline{ID: id})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < total; i++ {
			id := NewID()
			q.emit(DeviceOnline{ID: id}, DeviceOffline{ID: id})
		}
	}()
	wg.Wait()
	q.close()

	var got []Event
	for ev := range q.events() {
		got = append(got, ev)
	}

	assert.Equal(t, 1+total*4, len(got))
	assert.Equal(t, "InitialState", got[0].EventType())
	// Every emitted batch of (Online, Offline) must stay adjacent and never interleave.
	for i := 1; i < len(got); i += 2 {
		switch first := got[i].(type) {
		case UserOnline:
			second, ok := got[i+1].(UserOffline)
			assert.True(t, ok, "UserOnline must be immediately followed by UserOffline")
			assert.Equal(t, first.ID, second.ID)
		case DeviceOnline:
			second, ok := got[i+1].(DeviceOffline)
			assert.True(t, ok, "DeviceOnline must be immediately followed by DeviceOffline")
			assert.Equal(t, first.ID, second.ID)
		default:
			t.Fatalf("unexpected event at index %d: %T", i, got[i])
		}
	}
}

func TestOpenEmitsInitialStateFirst(t *testing.T) {
	platform, netw := newPersistentTestInstall(t)
	e, err := Open([]Network{netw}, []string{netw.Name()}, platform, "")
	assert.NoError(t, err)
	t.Cleanup(e.Shutdown)

	select {
	case ev, ok := <-e.Events():
		assert.True(t, ok)
		assert.Equal(t, "InitialState", ev.EventType())
		_, isInit := ev.(InitialState)
		assert.True(t, isInit)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for InitialState event")
	}
}

func TestMarshalEventProducesPascalCaseJSON(t *testing.T) {
	id := NewID()
	events := []Event{
		InitialState{NetworkOnline: true},
		AnotherDeviceActive{},
		NoOtherDeviceActive{},
		Quit{},
		NetworkOnline{},
		NetworkOffline{},
		ProfileSet{User: User{ID: id, Name: "Alice"}, Device: Device{ID: id, Name: "Phone"}},
		NewSyncDeviceAdded{},
		SyncDeviceRequestAccepted{User: User{ID: id}, Devices: []Device{{ID: id}}, References: true},
		SyncDeviceRequestRejected{Peer: "peer"},
		SyncDeviceProfileRefused{Reason: "bad"},
		InitialSyncStarting{},
		InitialSyncProgress{Completed: 5, Total: 10},
		InitialSyncPreparing{},
		InitialSyncComplete{},
		DeviceOnline{ID: id},
		DeviceOffline{ID: id},
		DeviceAdded{Device: Device{ID: id, Name: "Phone"}},
		DeviceRevoked{ID: id},
		DeviceRenamed{ID: id, Name: "Laptop"},
		DeviceLastSeen{ID: id, LastSeen: 123},
		EncryptedDeviceAdded{},
		EncryptedDeviceRejected{},
		EncryptedDeviceUnmanageable{ID: id},
		EncryptedDeviceManageable{ID: id},
		AddUserRequestRejected{Peer: "peer"},
		UserAdded{User: User{ID: id, Name: "Bob"}},
		DisplayDirectMessage{DirectMessage: DirectMessage{ID: id, Text: "hi"}},
		DisplaySentDirectMessage{DirectMessage: DirectMessage{ID: id, Text: "hi", ActionID: id}},
		SetDMState{ID: id, State: DMState{Open: true}},
		UpdateDMRetention{ID: id, Retention: 10},
		UpdateDMClearHistory{ID: id, ClearTime: 10},
		OpenNewGroupChat{Group: Group{ID: id, Name: "G"}},
		SetGroupState{Group: Group{ID: id, Name: "G"}},
		DisplayGroupMessage{GroupMessage: GroupMessage{ID: id, Text: "hi"}},
		DisplaySentGroupMessage{GroupMessage: GroupMessage{ID: id, Text: "hi", ActionID: id}},
		UpdateGroupInviteUser{ID: id},
		UpdateGroupRemoveUser{ID: id},
		RemovedFromGroup{Group: id, Actor: id},
		GroupDeleted{Group: id, Actor: id},
		UpdateGroupName{ID: id, Name: "G2"},
		UpdateGroupRetention{ID: id},
		UpdateGroupClearHistory{ID: id},
		UpdateGroupAdminPromoted{ID: id},
		UpdateGroupAdminDemoted{ID: id},
		UpdateGroupUserManagementRestricted{ID: id},
		UpdateGroupUserManagementUnrestricted{ID: id},
		UpdateGroupEditsRestricted{ID: id},
		UpdateGroupEditsUnrestricted{ID: id},
		UpdateGroupPostingRestricted{ID: id},
		UpdateGroupPostingUnrestricted{ID: id},
		UserBlockedGroup{ID: id},
		UpdateGroupUserChangedGroupImage{ID: id},
		UpdateGroupInviteRevoked{ID: id},
		UpdateGroupInviteAccepted{ID: id},
		UpdateGroupInviteRejected{ID: id},
		RollbackGroup{ID: id},
		DeleteItem{ID: id},
		MessageDelivered{MessageID: id, UserID: id},
		MarkMessageUndeliverable{ID: id},
		MessageSeen{ID: id},
		ReceivedReadReceipt{ReadReceipt: ReadReceipt{ID: id, Actor: id, Target: id}},
		ShowTypingIndicator{UserID: id, ThreadID: id},
		HideTypingIndicator{UserID: id, ThreadID: id},
		CatchUpMessages{Update: BulkUpdate{Source: id}, InitialSync: true},
		SetDraft{Draft: Draft{Thread: id, Text: "wip"}},
		SetUserState{User: User{ID: id, Name: "Alice"}},
		UpdateUserUpdateName{ID: id, Name: "Alice2"},
		UpdateUserUpdateImage{ID: id},
		UserOnline{ID: id},
		UserOffline{ID: id},
		SetSettings{Settings: Settings{DefaultGroupRetention: 5}},
		FileCompleted{ID: id},
		FileDownloadProgress{ID: id, Progress: 0.4},
		PostNotification{ID: "n1", Kind: NotificationDirectMessage, OpenThread: id.String(), Icon: []byte{1, 2, 3}, AuthorID: id, AuthorName: "Alice", Text: "C", ImageCount: 1, FileCount: 2},
		ClearNotification{ID: "n1"},
		ActionResult{ActionID: id, OK: false, ErrorCode: ErrorWrongPassword, Error: "wrong password"},
		SetSecurityStatus{Status: SecurityStatus{KeystoreUsed: true, PasswordSet: true}},
		RecoveryCodeCreated{ActionID: id, Code: "ABCD-EFGH"},
		AddUserString{ActionID: id, Value: "tor://addr:secret"},
		SyncString{ActionID: id, Value: "tor://addr:secret"},
		DMHistory{UserID: id, History: InitialState{}},
		ThreadHistoryPage{Thread: id, IsGroup: true, HasMore: true, History: InitialState{}},
	}

	seenTypes := map[string]bool{}
	for _, ev := range events {
		eventType, payload, err := MarshalEvent(ev)
		assert.NoError(t, err)
		assert.True(t, eventType != "")
		assert.False(t, seenTypes[eventType], "duplicate EventType %s", eventType)
		seenTypes[eventType] = true

		var obj map[string]any
		assert.NoError(t, json.Unmarshal(payload, &obj), "event %s must marshal as a JSON object", eventType)
		for k := range obj {
			assert.True(t, len(k) > 0 && strings.ToUpper(k[:1]) == k[:1], "event %s has non-PascalCase field %q", eventType, k)
		}
	}
}
