package goengine

import (
	"testing"

	"github.com/bounce-chat/bounce/chat"
)

type droppedEvents struct{}

func (droppedEvents) OnEvent(string, string) {}

// The binding learns the local user's ID from whichever event carries the profile, so CurrentUserID works after
// initial load, profile creation, or device sync, and forgets it when the engine stops.
func TestTheProfileIDIsLearnedFromEitherProfileEvent(t *testing.T) {
	var engine Engine
	if _, err := engine.CurrentUserID(); err == nil {
		t.Fatal("a fresh binding should not know a user ID")
	}

	loaded := chat.NewID()
	forwardEvent(chat.InitialState{Profile: &chat.User{ID: loaded}}, droppedEvents{}, engine.setUserID)
	if id, err := engine.CurrentUserID(); err != nil || id != loaded.String() {
		t.Fatalf("after InitialState: id=%q err=%v", id, err)
	}

	created := chat.NewID()
	forwardEvent(chat.ProfileSetEvent{User: chat.User{ID: created}}, droppedEvents{}, engine.setUserID)
	if id, err := engine.CurrentUserID(); err != nil || id != created.String() {
		t.Fatalf("after ProfileSet: id=%q err=%v", id, err)
	}

	synced := chat.NewID()
	forwardEvent(chat.SyncDeviceRequestAcceptedEvent{User: chat.User{ID: synced}}, droppedEvents{}, engine.setUserID)
	if id, err := engine.CurrentUserID(); err != nil || id != synced.String() {
		t.Fatalf("after SyncDeviceRequestAccepted: id=%q err=%v", id, err)
	}

	engine.Stop()
	if _, err := engine.CurrentUserID(); err == nil {
		t.Fatal("Stop should forget the user ID")
	}
}
