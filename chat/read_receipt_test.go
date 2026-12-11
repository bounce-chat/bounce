package chat

import (
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
)

func TestDuplicateReadReceiptsForSameTargetAreIgnored(t *testing.T) {
	me, alice, _, groupID := createUsersAndGroups(t)

	me.sendGroupMessage(groupID, "read me once", nil, NilID)
	var sent groupMessage
	assert.NoError(t, me.database.Where("text = ?", "read me once").First(&sent).Error)
	awaitAck(t, me, alice, typeGroupMessage, sent.ID)

	first := readReceipt{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Actor:       alice.currentUserID(),
		Target:      sent.ID,
		TargetType:  typeGroupMessage,
		Timestamp:   time.Now().Unix(),
	}
	first.ID = first.generateID()
	br, accepted := me.handleReadReceipt(alice.network.Address(), signedFrame(t, alice, typeReadReceipt, first), false)
	assert.True(t, accepted)
	assert.True(t, br != nil)

	// Re-sending read receipts for the same (actor, target, target_type) with fresh nonces must be
	// ignored (no additional rows, no broadcast) rather than accumulating unboundedly.
	for i := 0; i < 5; i++ {
		dup := readReceipt{
			SignedFrame: SignedFrame{Signer: alice.network.Address()},
			Nonce:       newNonce(),
			Actor:       alice.currentUserID(),
			Target:      sent.ID,
			TargetType:  typeGroupMessage,
			Timestamp:   time.Now().Unix() + int64(i+1),
		}
		dup.ID = dup.generateID()
		br, accepted = me.handleReadReceipt(alice.network.Address(), signedFrame(t, alice, typeReadReceipt, dup), false)
		assert.False(t, accepted)
		assert.True(t, br == nil)
	}

	var count int64
	assert.NoError(t, me.database.Model(&readReceipt{}).
		Where("actor = ? AND target = ? AND target_type = ?", alice.currentUserID(), sent.ID, typeGroupMessage).
		Count(&count).Error)
	assert.Equal(t, int64(1), count)

	state := me.getInitialState()
	var receiptCount int
	for _, gm := range state.GroupMessages {
		if gm.ID == sent.ID {
			receiptCount = len(gm.ReadReceipts)
		}
	}
	assert.Equal(t, 1, receiptCount)

	// Local MarkAsRead repeated on the same message must also remain idempotent under the unique constraint.
	alice.MarkAsRead(sent.ID, TypeGroupMessage)
	alice.MarkAsRead(sent.ID, TypeGroupMessage)
	drainActions(t, alice)
	assert.NoError(t, alice.database.Model(&readReceipt{}).
		Where("actor = ? AND target = ? AND target_type = ?", alice.currentUserID(), sent.ID, typeGroupMessage).
		Count(&count).Error)
	assert.Equal(t, int64(1), count)
}

func TestEarlyReadReceiptsAreCappedPerActorAndGlobally(t *testing.T) {
	origPerActor := maximumEarlyReadReceiptsPerActor
	origTotal := maximumEarlyReadReceipts
	maximumEarlyReadReceiptsPerActor = 3
	maximumEarlyReadReceipts = 5
	t.Cleanup(func() {
		maximumEarlyReadReceiptsPerActor = origPerActor
		maximumEarlyReadReceipts = origTotal
	})

	me, alice, bob, _ := createUsersAndGroups(t)

	// Alice sends early receipts for nonexistent targets up to and past the per-actor cap.
	var repeatedTarget ID
	for i := 0; i < 5; i++ {
		target := NewID()
		if i == 0 {
			repeatedTarget = target
		}
		rr := readReceipt{
			SignedFrame: SignedFrame{Signer: alice.network.Address()},
			Nonce:       newNonce(),
			Actor:       alice.currentUserID(),
			Target:      target,
			TargetType:  typeGroupMessage,
			Timestamp:   time.Now().Unix(),
		}
		rr.ID = rr.generateID()
		me.handleReadReceipt(alice.network.Address(), signedFrame(t, alice, typeReadReceipt, rr), false)
	}

	// A duplicate early receipt for an already-stored early target must not add another row.
	dupEarly := readReceipt{
		SignedFrame: SignedFrame{Signer: alice.network.Address()},
		Nonce:       newNonce(),
		Actor:       alice.currentUserID(),
		Target:      repeatedTarget,
		TargetType:  typeGroupMessage,
		Timestamp:   time.Now().Unix() + 1,
	}
	dupEarly.ID = dupEarly.generateID()
	me.handleReadReceipt(alice.network.Address(), signedFrame(t, alice, typeReadReceipt, dupEarly), false)

	var aliceEarly int64
	assert.NoError(t, me.database.Model(&readReceipt{}).
		Where("destination = ? AND actor = ?", NilID, alice.currentUserID()).
		Count(&aliceEarly).Error)
	assert.Equal(t, int64(3), aliceEarly)

	// Bob can only store 2 more before hitting the global cap of 5.
	for i := 0; i < 4; i++ {
		rr := readReceipt{
			SignedFrame: SignedFrame{Signer: bob.network.Address()},
			Nonce:       newNonce(),
			Actor:       bob.currentUserID(),
			Target:      NewID(),
			TargetType:  typeDirectMessage,
			Timestamp:   time.Now().Unix(),
		}
		rr.ID = rr.generateID()
		me.handleReadReceipt(bob.network.Address(), signedFrame(t, bob, typeReadReceipt, rr), false)
	}

	var bobEarly, totalEarly int64
	assert.NoError(t, me.database.Model(&readReceipt{}).
		Where("destination = ? AND actor = ?", NilID, bob.currentUserID()).
		Count(&bobEarly).Error)
	assert.Equal(t, int64(2), bobEarly)
	assert.NoError(t, me.database.Model(&readReceipt{}).
		Where("destination = ?", NilID).
		Count(&totalEarly).Error)
	assert.Equal(t, int64(5), totalEarly)

	// Unresolved early receipts must not be offered to our own sync devices.
	refs := me.getReadReceiptsToOffer("sync-peer-placeholder", me.currentUserID(), 0)
	for _, ref := range refs {
		var rr readReceipt
		assert.NoError(t, me.database.Select("destination").Where("id = ?", ref.FrameID).First(&rr).Error)
		assert.NotEqual(t, NilID, rr.Destination)
	}
}

func TestPrivateReadReceiptsStaySyncScopedAcrossCatchUp(t *testing.T) {
	quickReferenceRetries(t)

	// Subtest covering global off, per-DM off, and per-group off when a sync device catches up from stale settings.
	runMode := func(t *testing.T, mode string) {
		me, alice, bob, groupID := createUsersAndGroups(t)

		// Pair a second sync device for Me while read receipts are still enabled globally.
		meSync := newBounce()
		t.Cleanup(meSync.Shutdown)
		t.Cleanup(func() {
			setWaitingForInitialSyncFrom("")
			initialSyncAnnounced.Store(false)
		})
		assert.NoError(t, meSync.requestToSync(me.newSyncString()))
		awaitEventOfType(t, meSync, "SyncDeviceRequestAccepted", 3*time.Second)

		// Wait until meSync has the group and Alice's DM thread ready.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var gCount, uCount int64
			meSync.database.Model(&group{}).Where("id = ?", groupID).Count(&gCount)
			meSync.database.Model(&user{}).Where("id = ?", alice.currentUserID()).Count(&uCount)
			if gCount == 1 && uCount == 1 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}

		// Deliver a DM from Alice and a group message from Bob to both Me and meSync.
		assert.NoError(t, alice.sendDirectMessage(me.currentUserID(), "private dm "+mode, nil, NilID))
		assert.NoError(t, bob.sendGroupMessage(groupID, "private gm "+mode, nil, NilID))

		var dm directMessage
		var gm groupMessage
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			err1 := me.database.Where("text = ?", "private dm "+mode).First(&dm).Error
			err2 := me.database.Where("text = ?", "private gm "+mode).First(&gm).Error
			var syncDM, syncGM int64
			meSync.database.Model(&directMessage{}).Where("text = ?", "private dm "+mode).Count(&syncDM)
			meSync.database.Model(&groupMessage{}).Where("text = ?", "private gm "+mode).Count(&syncGM)
			if err1 == nil && err2 == nil && syncDM == 1 && syncGM == 1 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		assert.NotEqual(t, NilID, dm.ID)
		assert.NotEqual(t, NilID, gm.ID)

		// Take both Me and meSync offline so meSync's local settings remain "read receipts ON" while Me disables them.
		me.networkOffline()
		meSync.networkOffline()

		var targetID ID
		var targetType string
		var peerToCheck *Bounce
		switch mode {
		case "global_off":
			me.SetReadReceiptsByDefault(false)
			drainActions(t, me)
			targetID = dm.ID
			targetType = TypeDirectMessage
			peerToCheck = alice
		case "per_dm_off":
			assert.NoError(t, me.setDMReadReceiptSettings(alice.currentUserID(), true, false))
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				var u user
				if me.database.Select("read_receipts_overridden", "read_receipts_enabled").First(&u, "id = ?", alice.currentUserID()).Error == nil &&
					u.ReadReceiptsOverridden && !u.ReadReceiptsEnabled {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			targetID = dm.ID
			targetType = TypeDirectMessage
			peerToCheck = alice
		case "per_group_off":
			assert.NoError(t, me.setGroupReadReceiptSettings(groupID, true, false))
			targetID = gm.ID
			targetType = TypeGroupMessage
			peerToCheck = bob
		}

		// Mark the message read on Me; Me must produce a Private=true, Scope=scopeSync receipt.
		me.MarkAsRead(targetID, targetType)
		drainActions(t, me)
		var meRR readReceipt
		assert.NoError(t, me.database.Where("actor = ? AND target = ?", me.currentUserID(), targetID).First(&meRR).Error)
		assert.True(t, meRR.Private, "receipt authored while read receipts are off must be signed Private=true")
		assert.Equal(t, scopeSync, meRR.Scope)

		// Verify Private is bound into the content ID (flipping it to false fails idMatchesContent).
		tampered := meRR
		tampered.Private = false
		assert.False(t, idMatchesContent(&tampered), "flipping Private must invalidate readReceipt content ID")

		// Deliver a catch-up to meSync carrying the private read receipt BEFORE meSync applies any settings change.
		cu := catchUp{
			Frames: []frame{{
				ID:      meRR.ID,
				Type:    typeReadReceipt,
				Payload: meRR.getPayload(),
			}},
		}
		cuPayload, err := msgpack.Marshal(cu)
		assert.NoError(t, err)
		meSync.handleCatchUp(me.network.Address(), cuPayload, false)

		var syncRR readReceipt
		assert.NoError(t, meSync.database.Where("id = ?", meRR.ID).First(&syncRR).Error)
		assert.True(t, syncRR.Private, "sync device must preserve Private=true")
		assert.Equal(t, scopeSync, syncRR.Scope, "sync device must keep private receipt at scopeSync even with stale ON settings")

		// Neither meSync's reference offers nor live delivery may leak the private receipt to the counterparty/group.
		for _, ref := range meSync.getReferenceOfferFor(peerToCheck.network.Address()).References {
			assert.NotEqual(t, meRR.ID, ref.FrameID, "sync device must never offer a private read receipt to %s", mode)
		}
		time.Sleep(100 * time.Millisecond)
		var leaked int64
		assert.NoError(t, peerToCheck.database.Model(&readReceipt{}).Where("id = ?", meRR.ID).Count(&leaked).Error)
		assert.Equal(t, int64(0), leaked, "counterparty/group must never receive a private read receipt")
	}

	for _, mode := range []string{"global_off", "per_dm_off", "per_group_off"} {
		t.Run(mode, func(t *testing.T) {
			runMode(t, mode)
		})
	}
}
