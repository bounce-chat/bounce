package goengine

import (
	"github.com/bounce-chat/bounce/chat"
	log "github.com/sirupsen/logrus"
)

// pumpEvents drains the chat engine's ordered event stream until it closes on
// shutdown, marshalling each event to JSON and handing it to the Kotlin sink.
func pumpEvents(events <-chan chat.Event, sink EventSink, profileKnown func(id string), done chan struct{}) {
	defer close(done)
	for ev := range events {
		forwardEvent(ev, sink, profileKnown)
	}
}

func forwardEvent(ev chat.Event, sink EventSink, profileKnown func(id string)) {
	if profileKnown != nil {
		switch e := ev.(type) {
		case chat.InitialState:
			if e.Profile != nil {
				profileKnown(e.Profile.ID.String())
			}
		case chat.ProfileSetEvent:
			profileKnown(e.User.ID.String())
		case chat.SyncDeviceRequestAcceptedEvent:
			profileKnown(e.User.ID.String())
		}
	}

	eventType, payload, err := chat.MarshalEvent(ev)
	if err != nil {
		log.WithFields(log.Fields{
			"event_type": ev.EventType(),
			"error":      err.Error(),
		}).Error("dropping engine event, marshal failed")
		return
	}
	sink.OnEvent(eventType, string(payload))
}
