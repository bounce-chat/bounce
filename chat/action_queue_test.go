package chat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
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

func TestInitialStateWindowingAndThreadHistoryPaging(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)
	selfID := me.currentUserID()
	aliceID := alice.currentUserID()
	bobID := bob.currentUserID()
	now := time.Now().Unix()

	// Add a third contact (carol) whose DM is closed
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	carolID := carol.currentUserID()
	introduce(t, me, carol)
	mustAction(t, me, func(id ID) {
		me.SetOpenDM(carolID, false, id)
	})

	// Seed 135 DMs with Alice (recent open thread: first 40 are unread from Alice, rest read)
	aliceXOR := xor(selfID, aliceID)
	aliceBatch := make([]directMessage, 0, 135)
	for i := 0; i < 135; i++ {
		author := selfID
		seen := true
		if i < 40 {
			author = aliceID
			seen = false
		}
		ts := now - 2000 + int64(i)
		dm := directMessage{
			SignedFrame: SignedFrame{
				OriginalPayload: []byte("payload"),
				Signature:       []byte("sig"),
				Signer:          "signer",
			},
			Nonce:     newNonce(),
			SavedAt:   ts,
			WrittenAt: ts,
			Seen:      seen,
			Author:    author,
			Xor:       aliceXOR,
			Text:      fmt.Sprintf("alice-%03d", i),
		}
		dm.ID = dm.generateID()
		aliceBatch = append(aliceBatch, dm)
	}
	assert.NoError(t, me.database.Create(&aliceBatch).Error)
	assert.NoError(t, me.database.Model(&user{}).Where("id = ?", aliceID).Updates(map[string]any{
		"open_dm":       true,
		"last_activity": now,
		"last_opened":   now,
	}).Error)

	// Seed 30 DMs with Bob (older open thread: 45 days ago) plus a newer status change after the last message
	oldBase := now - int64((45 * 24 * time.Hour).Seconds())
	bobXOR := xor(selfID, bobID)
	bobBatch := make([]directMessage, 0, 30)
	for i := 0; i < 30; i++ {
		ts := oldBase - 1000 + int64(i)
		dm := directMessage{
			SignedFrame: SignedFrame{
				OriginalPayload: []byte("payload"),
				Signature:       []byte("sig"),
				Signer:          "signer",
			},
			Nonce:     newNonce(),
			SavedAt:   ts,
			WrittenAt: ts,
			Seen:      true,
			Author:    bobID,
			Xor:       bobXOR,
			Text:      fmt.Sprintf("bob-%02d", i),
		}
		dm.ID = dm.generateID()
		bobBatch = append(bobBatch, dm)
	}
	assert.NoError(t, me.database.Create(&bobBatch).Error)
	retPayload := make([]byte, 8)
	binary.LittleEndian.PutUint64(retPayload, 3600)
	bobNewerStatus := updateDM{
		SignedFrame: SignedFrame{
			OriginalPayload: []byte("payload"),
			Signature:       []byte("sig"),
			Signer:          "signer",
		},
		Nonce:     newNonce(),
		Actor:     bobID,
		Target:    bobXOR,
		Timestamp: oldBase + 50,
		SavedAt:   oldBase + 50,
		Seen:      true,
		Type:      updateDMTypeChangeRetention,
		Data:      retPayload,
	}
	bobNewerStatus.ID = bobNewerStatus.generateID()
	assert.NoError(t, me.database.Create(&bobNewerStatus).Error)
	assert.NoError(t, me.database.Model(&user{}).Where("id = ?", bobID).Updates(map[string]any{
		"open_dm":           true,
		"introduction_time": oldBase - 2000,
		"last_activity":     oldBase + 50,
		"last_opened":       oldBase,
	}).Error)

	// Seed 25 DMs with Carol (closed DM: must not be loaded in InitialState, must load on reopen)
	carolXOR := xor(selfID, carolID)
	carolBatch := make([]directMessage, 0, 25)
	for i := 0; i < 25; i++ {
		ts := now - 500 + int64(i)
		dm := directMessage{
			SignedFrame: SignedFrame{
				OriginalPayload: []byte("payload"),
				Signature:       []byte("sig"),
				Signer:          "signer",
			},
			Nonce:     newNonce(),
			SavedAt:   ts,
			WrittenAt: ts,
			Seen:      i >= 5, // 5 unread
			Author:    carolID,
			Xor:       carolXOR,
			Text:      fmt.Sprintf("carol-%02d", i),
		}
		dm.ID = dm.generateID()
		carolBatch = append(carolBatch, dm)
	}
	assert.NoError(t, me.database.Create(&carolBatch).Error)

	// Seed 130 group messages (including 5 sharing the same WrittenAt to test cursor tie-breaking,
	// 25 unread from Alice, and an older group rename before the 100-message startup window)
	gmBatch := make([]groupMessage, 0, 130)
	for i := 0; i < 130; i++ {
		author := selfID
		seen := true
		if i < 25 {
			author = aliceID
			seen = false
		}
		ts := now - 3000 + int64(i)
		if i >= 25 && i < 30 {
			// Share identical WrittenAt across 5 messages straddling the initial window boundary
			ts = now - 3000 + 25
		}
		gm := groupMessage{
			SignedFrame: SignedFrame{
				OriginalPayload: []byte("payload"),
				Signature:       []byte("sig"),
				Signer:          "signer",
			},
			Nonce:       newNonce(),
			SavedAt:     now - 3000 + int64(i),
			WrittenAt:   ts,
			Seen:        seen,
			Author:      author,
			Destination: groupID,
			Text:        fmt.Sprintf("gm-%03d", i),
		}
		gm.ID = gm.generateID()
		gmBatch = append(gmBatch, gm)
	}
	assert.NoError(t, me.database.Create(&gmBatch).Error)
	oldGroupRename := updateGroup{
		SignedFrame: SignedFrame{
			OriginalPayload: []byte("payload"),
			Signature:       []byte("sig"),
			Signer:          "signer",
		},
		Nonce:       newNonce(),
		Actor:       selfID,
		Target:      groupID,
		Timestamp:   now - 4000,
		SavedAt:     now - 4000,
		Type:        updateGroupTypeChangeName,
		Data:        []byte("Ancient Name"),
		CustomScope: NilID,
		Applied:     true,
		Seen:        true,
	}
	oldGroupRename.ID = oldGroupRename.generateID()
	assert.NoError(t, me.database.Create(&oldGroupRename).Error)

	// 1. Check bounded InitialState
	st := me.getInitialState()
	stateByThread := map[string]ThreadHistoryState{}
	for _, ts := range st.ThreadStates {
		key := fmt.Sprintf("%v:%s", ts.IsGroup, ts.Thread.String())
		stateByThread[key] = ts
	}

	var aliceInit, bobInit, carolInit []DirectMessage
	for _, dm := range st.DirectMessages {
		switch dm.Thread {
		case aliceID:
			aliceInit = append(aliceInit, dm)
		case bobID:
			bobInit = append(bobInit, dm)
		case carolID:
			carolInit = append(carolInit, dm)
		}
	}
	assert.Equal(t, initialStateRecentLimit, len(aliceInit))
	assert.Equal(t, "alice-035", aliceInit[0].Text)
	assert.Equal(t, "alice-134", aliceInit[len(aliceInit)-1].Text)
	aliceMeta := stateByThread[fmt.Sprintf("false:%s", aliceID.String())]
	assert.True(t, aliceMeta.HasMore)
	assert.Equal(t, 40, aliceMeta.UnreadCount)

	assert.Equal(t, initialStateOlderLimit, len(bobInit))
	assert.Equal(t, "bob-15", bobInit[0].Text)
	assert.Equal(t, "bob-29", bobInit[len(bobInit)-1].Text)
	bobMeta := stateByThread[fmt.Sprintf("false:%s", bobID.String())]
	assert.True(t, bobMeta.HasMore)
	assert.Equal(t, 0, bobMeta.UnreadCount)
	foundBobStatus := false
	for _, u := range st.UpdateDMRetentions {
		if u.ID == bobNewerStatus.ID {
			foundBobStatus = true
		}
	}
	assert.True(t, foundBobStatus, "newer status change on older thread must be included for thread preview")

	assert.Equal(t, 0, len(carolInit), "closed DM messages must not be loaded in InitialState")
	_, hasCarolState := stateByThread[fmt.Sprintf("false:%s", carolID.String())]
	assert.False(t, hasCarolState)

	var grpInit []GroupMessage
	for _, gm := range st.GroupMessages {
		if gm.Thread == groupID {
			grpInit = append(grpInit, gm)
		}
	}
	assert.Equal(t, initialStateRecentLimit, len(grpInit))
	assert.Equal(t, "gm-030", grpInit[0].Text)
	assert.Equal(t, "gm-129", grpInit[len(grpInit)-1].Text)
	grpMeta := stateByThread[fmt.Sprintf("true:%s", groupID.String())]
	assert.True(t, grpMeta.HasMore)
	assert.Equal(t, 25, grpMeta.UnreadCount)
	for _, n := range st.UpdateGroupNames {
		assert.NotEqual(t, oldGroupRename.ID, n.ID, "ancient group update before window should not load at startup")
	}

	// 2. Page Alice's remaining 35 messages via LoadThreadHistory
	recorderFor(me).reset()
	me.LoadThreadHistory(aliceID, false, aliceInit[0].WrittenAt, aliceInit[0].SavedAt, aliceInit[0].ID, 200)
	ev := awaitEventOfType(t, me, "ThreadHistoryPage", 2*time.Second).(ThreadHistoryPage)
	assert.Equal(t, aliceID, ev.Thread)
	assert.False(t, ev.IsGroup)
	assert.False(t, ev.HasMore)
	assert.Equal(t, 35, len(ev.History.DirectMessages))
	assert.Equal(t, "alice-000", ev.History.DirectMessages[0].Text)
	assert.Equal(t, "alice-034", ev.History.DirectMessages[34].Text)

	// 3. Page the group in small 20-item chunks across identical WrittenAt timestamps and verify the ancient rename arrives on the final page
	seenGM := map[ID]bool{}
	for _, gm := range grpInit {
		seenGM[gm.ID] = true
	}
	cursor := historyCursor{Timestamp: grpInit[0].WrittenAt, SavedAt: grpInit[0].SavedAt, ID: grpInit[0].ID}
	foundAncientRename := false
	hasMore := true
	pages := 0
	for hasMore {
		pages++
		assert.True(t, pages <= 5, "paging should terminate cleanly")
		recorderFor(me).reset()
		me.LoadThreadHistory(groupID, true, cursor.Timestamp, cursor.SavedAt, cursor.ID, 20)
		p := awaitEventOfType(t, me, "ThreadHistoryPage", 2*time.Second).(ThreadHistoryPage)
		assert.Equal(t, groupID, p.Thread)
		assert.True(t, p.IsGroup)
		for _, gm := range p.History.GroupMessages {
			assert.False(t, seenGM[gm.ID], "paged message must not duplicate")
			seenGM[gm.ID] = true
		}
		for _, n := range p.History.UpdateGroupNames {
			if n.ID == oldGroupRename.ID {
				foundAncientRename = true
			}
		}
		if len(p.History.GroupMessages) > 0 {
			oldest := p.History.GroupMessages[0]
			cursor = historyCursor{Timestamp: oldest.WrittenAt, SavedAt: oldest.SavedAt, ID: oldest.ID}
		}
		hasMore = p.HasMore
	}
	assert.Equal(t, 130, len(seenGM), "all 130 group messages should be recovered with zero gaps")
	assert.True(t, foundAncientRename, "ancient group rename must appear when paging reaches history start")

	// 4. Reopening Carol's closed DM delivers bounded DMHistory with ThreadStates
	recorderFor(me).reset()
	mustAction(t, me, func(id ID) {
		me.SetOpenDM(carolID, true, id)
	})
	dmHist := awaitEventOfType(t, me, "DMHistory", 2*time.Second).(DMHistory)
	assert.Equal(t, carolID, dmHist.UserID)
	assert.Equal(t, 25, len(dmHist.History.DirectMessages))
	assert.Equal(t, 1, len(dmHist.History.ThreadStates))
	assert.Equal(t, 5, dmHist.History.ThreadStates[0].UnreadCount)
	assert.False(t, dmHist.History.ThreadStates[0].HasMore)

	// 5. Unknown thread returns empty page with HasMore == false
	recorderFor(me).reset()
	unknownID := NewID()
	me.LoadThreadHistory(unknownID, true, now, now, NewID(), 50)
	emptyPage := awaitEventOfType(t, me, "ThreadHistoryPage", 2*time.Second).(ThreadHistoryPage)
	assert.Equal(t, unknownID, emptyPage.Thread)
	assert.False(t, emptyPage.HasMore)
	assert.Equal(t, 0, len(emptyPage.History.GroupMessages))

	// 6. Verify SQLite query planner uses the composite message order indexes
	type planRow struct {
		Detail string
	}
	var dmPlan []planRow
	assert.NoError(t, me.database.Raw(
		"EXPLAIN QUERY PLAN SELECT id FROM direct_messages WHERE xor = ? ORDER BY written_at DESC, saved_at DESC, id DESC LIMIT 100",
		aliceXOR,
	).Scan(&dmPlan).Error)
	dmPlanJoined := ""
	for _, r := range dmPlan {
		dmPlanJoined += r.Detail + " "
	}
	assert.True(t, strings.Contains(dmPlanJoined, "idx_dm_thread_order"), "expected idx_dm_thread_order in plan: %s", dmPlanJoined)

	var gmPlan []planRow
	assert.NoError(t, me.database.Raw(
		"EXPLAIN QUERY PLAN SELECT id FROM group_messages WHERE destination = ? ORDER BY written_at DESC, saved_at DESC, id DESC LIMIT 100",
		groupID,
	).Scan(&gmPlan).Error)
	gmPlanJoined := ""
	for _, r := range gmPlan {
		gmPlanJoined += r.Detail + " "
	}
	assert.True(t, strings.Contains(gmPlanJoined, "idx_gm_thread_order"), "expected idx_gm_thread_order in plan: %s", gmPlanJoined)

	// 7. Verify rank-tiered caps: rank 0 (recent) -> 100, rank 1 -> 15, rank 2+ -> 1 preview item with HasMore
	assert.NoError(t, me.database.Model(&group{}).Where("id = ?", groupID).Update("last_activity", now+100).Error)
	assert.NoError(t, me.database.Model(&user{}).Where("id = ?", aliceID).Updates(map[string]any{
		"last_activity": now + 50,
		"last_opened":   now + 50,
	}).Error)
	assert.NoError(t, me.database.Model(&user{}).Where("id = ?", carolID).Updates(map[string]any{
		"open_dm":       true,
		"last_activity": now + 10,
		"last_opened":   now + 10,
	}).Error)
	// Keep Note-to-Self out of the rank slots if open
	assert.NoError(t, me.database.Model(&user{}).Where("id = ?", selfID).Update("open_dm", false).Error)

	origRecentMax, origWarmMax := initialStateRecentMaxThreads, initialStateWarmMaxThreads
	initialStateRecentMaxThreads = 1
	initialStateWarmMaxThreads = 2
	defer func() {
		initialStateRecentMaxThreads = origRecentMax
		initialStateWarmMaxThreads = origWarmMax
	}()

	tiered := me.getInitialState()
	tieredStates := map[string]ThreadHistoryState{}
	for _, ts := range tiered.ThreadStates {
		tieredStates[fmt.Sprintf("%t:%s", ts.IsGroup, ts.Thread.String())] = ts
	}
	countGMs := 0
	for _, gm := range tiered.GroupMessages {
		if gm.Thread == groupID {
			countGMs++
		}
	}
	countAlice, countCarol, countBob := 0, 0, 0
	var carolLatest string
	for _, dm := range tiered.DirectMessages {
		switch dm.Thread {
		case aliceID:
			countAlice++
		case carolID:
			countCarol++
			carolLatest = dm.Text
		case bobID:
			countBob++
		}
	}
	assert.Equal(t, initialStateRecentLimit, countGMs, "rank 0 recent thread should load 100 messages")
	assert.Equal(t, initialStateOlderLimit, countAlice, "rank 1 warm thread should cap at 15 messages")
	assert.Equal(t, initialStatePreviewLimit, countCarol, "rank 2+ thread should load 1 preview message")
	assert.Equal(t, "carol-24", carolLatest)
	assert.True(t, tieredStates[fmt.Sprintf("false:%s", carolID.String())].HasMore)
	assert.Equal(t, 5, tieredStates[fmt.Sprintf("false:%s", carolID.String())].UnreadCount)
	assert.Equal(t, initialStatePreviewLimit, countBob, "rank 3 thread should load 1 preview message")
	assert.True(t, tieredStates[fmt.Sprintf("false:%s", bobID.String())].HasMore)
}
