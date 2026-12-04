package chat

import (
	"sync"
	"time"
)

const (
	eventQueueOutBuffer       = 64
	eventQueueShutdownTimeout = 5 * time.Second
)

type progressCoalesceKey struct {
	kind   string
	fileID ID
}

func coalesceKeyFor(ev Event) (progressCoalesceKey, bool) {
	switch e := ev.(type) {
	case FileDownloadProgressEvent:
		return progressCoalesceKey{kind: "file", fileID: e.ID}, true
	case InitialSyncProgressEvent:
		return progressCoalesceKey{kind: "initialsync"}, true
	default:
		return progressCoalesceKey{}, false
	}
}

// eventQueue is an unbounded, non-blocking FIFO queue that delivers engine Events
// to a single consumer channel.  Engine goroutines never block on the UI.
//
// Until emitInitial is called, any events emitted are buffered behind the initial
// snapshot so that InitialState is always delivered as the very first event on the
// stream.  Unread progress ticks for the same file or initial sync are coalesced in
// place so a slow UI never accumulates stale progress updates ahead of real events.
type eventQueue struct {
	mu           sync.Mutex
	pending      []Event
	head         int
	progressIdx  map[progressCoalesceKey]int
	initialReady bool
	closed       bool
	closedCh     chan struct{}
	wake         chan struct{}
	out          chan Event
	done         chan struct{}
}

func newEventQueue() *eventQueue {
	q := &eventQueue{
		progressIdx: make(map[progressCoalesceKey]int),
		closedCh:    make(chan struct{}),
		wake:        make(chan struct{}, 1),
		out:         make(chan Event, eventQueueOutBuffer),
		done:        make(chan struct{}),
	}
	go q.pump()
	return q
}

func (q *eventQueue) events() <-chan Event {
	return q.out
}

// emitInitial places ev at the very front of the queue and opens delivery to the
// consumer.  Any events already buffered before emitInitial follow immediately in
// their original order.
func (q *eventQueue) emitInitial(ev Event) {
	q.mu.Lock()
	if q.closed || q.initialReady {
		q.mu.Unlock()
		return
	}
	q.initialReady = true
	if len(q.pending) == 0 {
		q.pending = append(q.pending, ev)
	} else {
		// Prepend ev before any events that arrived during initial state creation,
		// shifting any recorded coalescing indices accordingly.
		q.pending = append(q.pending, nil)
		copy(q.pending[1:], q.pending[:len(q.pending)-1])
		q.pending[0] = ev
		for k, idx := range q.progressIdx {
			q.progressIdx[k] = idx + 1
		}
	}
	q.mu.Unlock()
	q.signal()
}

// emit appends one or more events atomically under the queue lock so multi-event
// updates (such as SetGroupState followed by its update items) cannot interleave
// with events from other goroutines.
func (q *eventQueue) emit(events ...Event) {
	if len(events) == 0 {
		return
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	for _, ev := range events {
		if key, ok := coalesceKeyFor(ev); ok {
			if idx, exists := q.progressIdx[key]; exists && idx >= q.head && idx < len(q.pending) {
				q.pending[idx] = ev
				continue
			}
			q.progressIdx[key] = len(q.pending)
		}
		q.pending = append(q.pending, ev)
	}
	ready := q.initialReady
	q.mu.Unlock()
	if ready {
		q.signal()
	}
}

// close marks the queue closed so no further events are accepted and wakes the
// pump to finish draining any queued events and close the output channel.
func (q *eventQueue) close() {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	close(q.closedCh)
	q.mu.Unlock()
	q.signal()
}

func (q *eventQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *eventQueue) pop() (ev Event, ok bool, closed bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if !q.initialReady {
		return nil, false, q.closed
	}
	if q.head >= len(q.pending) {
		return nil, false, q.closed
	}

	ev = q.pending[q.head]
	q.pending[q.head] = nil
	if key, isProgress := coalesceKeyFor(ev); isProgress {
		if idx, exists := q.progressIdx[key]; exists && idx == q.head {
			delete(q.progressIdx, key)
		}
	}
	q.head++

	if q.head == len(q.pending) {
		q.pending = q.pending[:0]
		q.head = 0
		clear(q.progressIdx)
	} else if q.head >= 64 && q.head*2 >= len(q.pending) {
		shift := q.head
		remaining := copy(q.pending, q.pending[shift:])
		clear(q.pending[remaining:])
		q.pending = q.pending[:remaining]
		q.head = 0
		for k, idx := range q.progressIdx {
			q.progressIdx[k] = idx - shift
		}
	}

	return ev, true, q.closed
}

func (q *eventQueue) pump() {
	defer close(q.done)
	defer close(q.out)

	for {
		ev, ok, closed := q.pop()
		if !ok {
			if closed {
				return
			}
			<-q.wake
			continue
		}

		if !closed {
			select {
			case q.out <- ev:
				continue
			case <-q.closedCh:
			}
		}

		// During shutdown, drain remaining queued events to an active consumer,
		// but don't hang forever if nobody is reading the stream.
		timer := time.NewTimer(eventQueueShutdownTimeout)
		select {
		case q.out <- ev:
			timer.Stop()
		case <-timer.C:
			return
		}
	}
}
