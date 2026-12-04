package goengine

// EventSink receives engine events. It is implemented in Kotlin and handed to
// Engine.Start; gobind emits it as a Java interface and routes calls back
// through JNI into that implementation.
//
// THREADING CONTRACT - read this before implementing:
//
//   - OnEvent runs sequentially on a single Go-owned OS thread draining
//     chat.Engine.Events(). It is NEVER on the Android main looper.
//   - Keep the implementation a single non-blocking handoff - Channel.trySend -
//     and nothing else. Do not touch Views or parse JSON here; do that in the
//     Kotlin collector so the Go stream stays drained.
//
// Kept deliberately minimal because gobind requires a Java implementation to
// supply every method, so each one added here is a source-breaking change.
type EventSink interface {
	// OnEvent delivers a structured event in FIFO order. eventType is the
	// chat.Event's EventType(); payload is a JSON object using PascalCase field
	// names. The first event delivered after Start is always "InitialState".
	OnEvent(eventType string, payload string)
}
