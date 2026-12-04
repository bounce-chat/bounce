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
	q.emit(DeleteItemEvent{ID: id1})
	q.emit(DeleteItemEvent{ID: id2})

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
	assert.Equal(t, id1, got[1].(DeleteItemEvent).ID)
	assert.Equal(t, id2, got[2].(DeleteItemEvent).ID)
}

func TestEventQueueCoalescesProgressUpdates(t *testing.T) {
	q := newEventQueue()

	fileA := NewID()
	fileB := NewID()

	// Emit before initialReady so all items sit unread in pending and coalesce deterministically.
	q.emit(FileDownloadProgressEvent{ID: fileA, Progress: 0.1})
	q.emit(FileDownloadProgressEvent{ID: fileB, Progress: 0.2})
	q.emit(FileDownloadProgressEvent{ID: fileA, Progress: 0.5})
	q.emit(FileDownloadProgressEvent{ID: fileA, Progress: 0.9})
	q.emit(InitialSyncProgressEvent{Progress: 0.25})
	q.emit(InitialSyncProgressEvent{Progress: 0.75})
	q.emit(FileCompletedEvent{ID: fileA})

	q.emitInitial(InitialState{})
	q.close()

	var got []Event
	for ev := range q.events() {
		got = append(got, ev)
	}
	assert.Equal(t, 5, len(got))
	assert.Equal(t, "InitialState", got[0].EventType())
	assert.Equal(t, Event(FileDownloadProgressEvent{ID: fileA, Progress: 0.9}), got[1])
	assert.Equal(t, Event(FileDownloadProgressEvent{ID: fileB, Progress: 0.2}), got[2])
	assert.Equal(t, Event(InitialSyncProgressEvent{Progress: 0.75}), got[3])
	assert.Equal(t, Event(FileCompletedEvent{ID: fileA}), got[4])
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
			q.emit(UserOnlineEvent{ID: id}, UserOfflineEvent{ID: id})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < total; i++ {
			id := NewID()
			q.emit(DeviceOnlineEvent{ID: id}, DeviceOfflineEvent{ID: id})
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
		case UserOnlineEvent:
			second, ok := got[i+1].(UserOfflineEvent)
			assert.True(t, ok, "UserOnlineEvent must be immediately followed by UserOfflineEvent")
			assert.Equal(t, first.ID, second.ID)
		case DeviceOnlineEvent:
			second, ok := got[i+1].(DeviceOfflineEvent)
			assert.True(t, ok, "DeviceOnlineEvent must be immediately followed by DeviceOfflineEvent")
			assert.Equal(t, first.ID, second.ID)
		default:
			t.Fatalf("unexpected event at index %d: %T", i, got[i])
		}
	}
}

func TestOpenEmitsInitialStateFirst(t *testing.T) {
	platform, netw := newPersistentTestInstall(t)
	e, err := Open(netw, platform, "")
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
		AnotherDeviceActiveEvent{},
		NoOtherDeviceActiveEvent{},
		QuitEvent{},
		NetworkOnlineEvent{},
		NetworkOfflineEvent{},
		ProfileSetEvent{User: User{ID: id, Name: "Alice"}, Device: Device{ID: id, Name: "Phone"}},
		NewSyncDeviceAddedEvent{},
		SyncDeviceRequestAcceptedEvent{User: User{ID: id}, Devices: []Device{{ID: id}}, References: true},
		SyncDeviceRequestRejectedEvent{Peer: "peer"},
		SyncDeviceProfileRefusedEvent{Reason: "bad"},
		InitialSyncStartingEvent{},
		InitialSyncProgressEvent{Progress: 0.5},
		InitialSyncPreparingEvent{},
		InitialSyncCompleteEvent{},
		DeviceOnlineEvent{ID: id},
		DeviceOfflineEvent{ID: id},
		DeviceAddedEvent{Device: Device{ID: id, Name: "Phone"}},
		DeviceRevokedEvent{ID: id},
		DeviceRenamedEvent{ID: id, Name: "Laptop"},
		DeviceLastSeenEvent{ID: id, LastSeen: 123},
		EncryptedDeviceAddedEvent{},
		EncryptedDeviceRejectedEvent{},
		EncryptedDeviceUnmanageableEvent{ID: id},
		EncryptedDeviceManageableEvent{ID: id},
		AddUserRequestRejectedEvent{Peer: "peer"},
		UserAddedEvent{User: User{ID: id, Name: "Bob"}},
		DisplayDirectMessageEvent{DirectMessage: DirectMessage{ID: id, Text: "hi"}},
		DisplaySentDirectMessageEvent{DirectMessage: DirectMessage{ID: id, Text: "hi", ClientRef: id}},
		SetDMStateEvent{ID: id, State: DMState{Open: true}},
		UpdateDMRetention{ID: id, Retention: 10},
		UpdateDMClearHistory{ID: id, ClearTime: 10},
		OpenNewGroupChatEvent{Group: Group{ID: id, Name: "G"}},
		SetGroupStateEvent{Group: Group{ID: id, Name: "G"}},
		DisplayGroupMessageEvent{GroupMessage: GroupMessage{ID: id, Text: "hi"}},
		DisplaySentGroupMessageEvent{GroupMessage: GroupMessage{ID: id, Text: "hi", ClientRef: id}},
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
		RollbackGroupEvent{ID: id},
		DeleteItemEvent{ID: id},
		MessageDeliveredEvent{MessageID: id, UserID: id},
		MarkMessageUndeliverableEvent{ID: id},
		MessageSeenEvent{ID: id},
		ReceivedReadReceiptEvent{ReadReceipt: ReadReceipt{ID: id, Actor: id, Target: id}},
		ShowTypingIndicatorEvent{UserID: id, ThreadID: id},
		HideTypingIndicatorEvent{UserID: id, ThreadID: id},
		CatchUpMessagesEvent{Update: BulkUpdate{Source: id}, InitialSync: true},
		UpdateDraftEvent{Draft: Draft{Thread: id, Text: "wip"}},
		SetUserStateEvent{User: User{ID: id, Name: "Alice"}},
		UpdateUserUpdateName{ID: id, Name: "Alice2"},
		UpdateUserUpdateImage{ID: id},
		UserOnlineEvent{ID: id},
		UserOfflineEvent{ID: id},
		SetSettingsEvent{Settings: Settings{DefaultGroupRetention: 5}},
		FileCompletedEvent{ID: id},
		FileDownloadProgressEvent{ID: id, Progress: 0.4},
		PostNotificationEvent{ID: "n1", Title: "T", Content: "C", OpenThread: id.String(), Icon: []byte{1, 2, 3}},
		ClearNotificationEvent{ID: "n1"},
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
