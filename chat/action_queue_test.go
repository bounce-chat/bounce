package chat

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

func TestActionQueuePreservesFIFOOrder(t *testing.T) {
	q := newActionQueue()

	const count = 200
	var mu sync.Mutex
	order := make([]int, 0, count)
	done := make(chan struct{})

	for i := 0; i < count; i++ {
		i := i
		assert.True(t, q.enqueue(func() {
			mu.Lock()
			order = append(order, i)
			if len(order) == count {
				close(done)
			}
			mu.Unlock()
		}))
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for actionQueue FIFO drain")
	}

	q.closeFIFO(2 * time.Second)
	assert.Equal(t, count, len(order))
	for i := 0; i < count; i++ {
		assert.Equal(t, i, order[i])
	}
}

func TestActionQueueEnqueueIsNonBlockingWhileWorkerBusy(t *testing.T) {
	q := newActionQueue()
	started := make(chan struct{})
	release := make(chan struct{})

	assert.True(t, q.enqueue(func() {
		close(started)
		<-release
	}))
	<-started

	// Enqueueing many items while the worker is blocked must return immediately.
	enqueued := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			assert.True(t, q.enqueue(func() {}))
		}
		close(enqueued)
	}()

	select {
	case <-enqueued:
	case <-time.After(time.Second):
		t.Fatal("enqueue blocked while FIFO worker was busy")
	}

	close(release)
	q.closeFIFO(2 * time.Second)
	assert.False(t, q.enqueue(func() {}), "enqueue after close must return false")
	assert.False(t, q.spawn(func() {}), "spawn after close must return false")
}

func TestActionQueueSpawnDoesNotBlockFIFO(t *testing.T) {
	q := newActionQueue()
	dialStarted := make(chan struct{})
	dialRelease := make(chan struct{})
	fifoDone := make(chan struct{})

	assert.True(t, q.spawn(func() {
		close(dialStarted)
		<-dialRelease
	}))
	<-dialStarted

	assert.True(t, q.enqueue(func() {
		close(fifoDone)
	}))

	select {
	case <-fifoDone:
	case <-time.After(time.Second):
		t.Fatal("FIFO action was blocked by spawned action")
	}

	q.closeFIFO(2 * time.Second)
	close(dialRelease)
	q.waitSpawned(2 * time.Second)
}

func TestErrorCodeForMapsKnownSentinels(t *testing.T) {
	cases := []struct {
		err  error
		want ErrorCode
	}{
		{ErrWrongPassword, ErrorWrongPassword},
		{fmt.Errorf("wrapped: %w", ErrPasswordRequired), ErrorPasswordRequired},
		{ErrKeystoreUnavailable, ErrorKeystoreUnavailable},
		{ErrKeystoreSecretMissing, ErrorKeystoreSecretMissing},
		{ErrRollUnfinished, ErrorRollUnfinished},
		{ErrInstallUnwrapped, ErrorInstallUnwrapped},
		{ErrSyncRequestCancelled, ErrorSyncRequestCancelled},
		{ErrFileTooBig, ErrorFileTooBig},
		{ErrFileEmpty, ErrorFileEmpty},
		{errors.New("something else"), ErrorNone},
	}

	for _, tc := range cases {
		assert.Equal(t, tc.want, errorCodeFor(tc.err))
	}
}

func TestSetOpenDMReopenEmitsDMHistory(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)
	aliceID := alice.currentUserID()

	// Send a DM so there is history to reload
	mustAction(t, me, func(id ID) {
		me.SendDirectMessage(aliceID, "hello before close", nil, id)
	})

	// Close the DM
	mustAction(t, me, func(id ID) {
		me.SetOpenDM(aliceID, false, id)
	})

	recorderFor(me).reset()

	// Reopen the DM: engine should emit SetDMState(Open: true) and DMHistory atomically
	mustAction(t, me, func(id ID) {
		me.SetOpenDM(aliceID, true, id)
	})

	ev := awaitEventOfType(t, me, "DMHistory", 2*time.Second)
	hist := ev.(DMHistory)
	assert.Equal(t, aliceID, hist.UserID)
	assert.Equal(t, 1, len(hist.History.DirectMessages))
	assert.Equal(t, "hello before close", hist.History.DirectMessages[0].Text)
}

func TestAsyncSecurityActionsEmitStatusAndResult(t *testing.T) {
	b := newBounce()
	t.Cleanup(func() {
		b.Shutdown()
	})

	// InitialState should carry SecurityStatus
	initEv := awaitEventOfType(t, b, "InitialState", 2*time.Second).(InitialState)
	assert.True(t, initEv.SecurityStatus.KeystoreUsed)
	assert.False(t, initEv.SecurityStatus.PasswordSet)

	// Setting a password emits SetSecurityStatus + ActionResult{OK: true}
	mustAction(t, b, func(id ID) {
		b.SetPassword("", "secret-pass", id)
	})
	secEv := awaitEventOfType(t, b, "SetSecurityStatus", 2*time.Second).(SetSecurityStatus)
	assert.True(t, secEv.Status.PasswordSet)

	// Wrong password emits ActionResult with ErrorWrongPassword
	res := doAction(t, b, func(id ID) {
		b.SetPassword("wrong-pass", "new-pass", id)
	})
	assert.False(t, res.OK)
	assert.Equal(t, ErrorWrongPassword, res.ErrorCode)

	// CreateRecoveryCode emits RecoveryCodeCreated + SetSecurityStatus + ActionResult
	codeID := NewID()
	b.CreateRecoveryCode("secret-pass", codeID)
	codeEv := awaitEventMatching(t, b, 2*time.Second, func(ev Event) bool {
		rc, ok := ev.(RecoveryCodeCreated)
		return ok && rc.ActionID == codeID
	}).(RecoveryCodeCreated)
	assert.NotEqual(t, "", codeEv.Code)

	ar := awaitEventMatching(t, b, 2*time.Second, func(ev Event) bool {
		a, ok := ev.(ActionResult)
		return ok && a.ActionID == codeID
	}).(ActionResult)
	assert.True(t, ar.OK)
}
