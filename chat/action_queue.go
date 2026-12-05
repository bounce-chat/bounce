package chat

import (
	"slices"
	"sync"
	"time"
)

func cloneBytes(b []byte) []byte {
	return slices.Clone(b)
}

// actionQueue is an unbounded, non-blocking FIFO queue for UI-initiated engine actions.
// Fast local state and database mutations run sequentially on a single worker goroutine
// so UI submission ordering is preserved without blocking callers.  Long-running network
// dials (such as pairing requests) use spawn so they never head-of-line block local actions.
type actionQueue struct {
	mu      sync.Mutex
	pending []func()
	head    int
	closed  bool
	wake    chan struct{}
	done    chan struct{}
	spawned sync.WaitGroup
}

func newActionQueue() *actionQueue {
	q := &actionQueue{
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	go q.run()
	return q
}

// enqueue appends fn to the FIFO queue without blocking.  Returns false if the queue
// has already been closed for shutdown.
func (q *actionQueue) enqueue(fn func()) bool {
	if fn == nil {
		return false
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	q.pending = append(q.pending, fn)
	q.mu.Unlock()
	q.signal()
	return true
}

// spawn runs fn on its own goroutine tracked for shutdown.  Returns false if the queue
// has already been closed for shutdown.
func (q *actionQueue) spawn(fn func()) bool {
	if fn == nil {
		return false
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	q.spawned.Add(1)
	q.mu.Unlock()

	go func() {
		defer q.spawned.Done()
		fn()
	}()
	return true
}

// closeFIFO stops accepting new actions (both FIFO and spawned) and waits up to timeout
// for the FIFO worker to finish draining queued actions.
func (q *actionQueue) closeFIFO(timeout time.Duration) {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
	}
	q.mu.Unlock()
	q.signal()

	if timeout <= 0 {
		<-q.done
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-q.done:
	case <-timer.C:
	}
}

// waitSpawned waits up to timeout for any spawned actions (such as network dials) to finish.
// Call this after closeFIFO and after shutting down the network so dials have unblocked.
func (q *actionQueue) waitSpawned(timeout time.Duration) {
	finished := make(chan struct{})
	go func() {
		q.spawned.Wait()
		close(finished)
	}()

	if timeout <= 0 {
		<-finished
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-finished:
	case <-timer.C:
	}
}

func (q *actionQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *actionQueue) pop() (fn func(), ok bool, closed bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.head >= len(q.pending) {
		return nil, false, q.closed
	}

	fn = q.pending[q.head]
	q.pending[q.head] = nil
	q.head++

	if q.head == len(q.pending) {
		q.pending = q.pending[:0]
		q.head = 0
	} else if q.head >= 64 && q.head*2 >= len(q.pending) {
		remaining := copy(q.pending, q.pending[q.head:])
		clear(q.pending[remaining:])
		q.pending = q.pending[:remaining]
		q.head = 0
	}

	return fn, true, q.closed
}

func (q *actionQueue) run() {
	defer close(q.done)

	for {
		fn, ok, closed := q.pop()
		if !ok {
			if closed {
				return
			}
			<-q.wake
			continue
		}
		fn()
	}
}
