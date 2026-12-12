package chat

import (
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"gorm.io/gorm/clause"
)

func TestCanRenameGroupAndConfirm(t *testing.T) {
	b, alice, bob, groupID := createUsersAndGroups(t)
	userIDs := []ID{b.currentUserID(), alice.currentUserID(), bob.currentUserID()}

	newName := "New Name"
	b.renameGroup(groupID, newName)
	var ug updateGroup
	err := b.database.Select("id").First(&ug, "target = ? AND type = ?", groupID, updateGroupTypeChangeName).Error
	assert.NoError(t, err)

	var g group
	err = b.database.First(&g, "id = ?", groupID).Error
	assert.NoError(t, err)
	assert.Equal(t, newName, g.Name)

	await(t, alice, "RenameGroup")
	err = alice.database.First(&g, "id = ?", groupID).Error
	assert.NoError(t, err)
	assert.Equal(t, newName, g.Name)

	await(t, bob, "RenameGroup")
	err = bob.database.First(&g, "id = ?", groupID).Error
	assert.NoError(t, err)
	assert.Equal(t, newName, g.Name)

	// I didn't confirm it, because I wrote it
	var c confirmation
	err = b.database.First(&c, "update_group_id = ? AND author = ?", ug.ID, b.currentUserID()).Error
	assert.Error(t, err)

	// Alice confirmed it
	var ac confirmation
	err = alice.database.First(&ac, "update_group_id = ? AND author = ?", ug.ID, alice.currentUserID()).Error
	assert.NoError(t, err)

	// Bob confirmed it
	var bc confirmation
	err = bob.database.First(&bc, "update_group_id = ? AND author = ?", ug.ID, bob.currentUserID()).Error
	assert.NoError(t, err)

	// I see three confirmations
	awaitAck(t, alice, b, typeConfirmation, ac.ID)
	awaitAck(t, bob, b, typeConfirmation, bc.ID)
	err = b.database.Preload(clause.Associations).First(&ug, "target = ? AND type = ?", groupID, updateGroupTypeChangeName).Error
	assert.NoError(t, err)
	assert.Equal(t, 3, ug.confirmingUsers(userIDs))

	// Alice sees three confirmations
	awaitAck(t, bob, alice, typeConfirmation, bc.ID)
	var aug updateGroup
	err = alice.database.Preload(clause.Associations).First(&aug, "target = ? AND type = ?", groupID, updateGroupTypeChangeName).Error
	assert.NoError(t, err)
	assert.Equal(t, 3, aug.confirmingUsers(userIDs))

	// Bob sees three confirmations
	awaitAck(t, alice, bob, typeConfirmation, ac.ID)
	var bug updateGroup
	err = bob.database.Preload(clause.Associations).First(&bug, "target = ? AND type = ?", groupID, updateGroupTypeChangeName).Error
	assert.NoError(t, err)
	assert.Equal(t, 3, bug.confirmingUsers(userIDs))
}

func TestEarlyConfirmationWorks(t *testing.T) {
	b, alice, bob, groupID := createUsersAndGroups(t)
	userIDs := []ID{b.currentUserID(), alice.currentUserID(), bob.currentUserID()}

	// Make an arbitrary update group
	restrictEdits := updateGroup{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeChangeGroupEditsPermission,
		Data:      []byte{permissionRestricted},
	}
	restrictEdits.Signer = b.network.Address()
	restrictEdits.ID = restrictEdits.generateID()
	var err error
	restrictEdits.OriginalPayload, err = msgpack.Marshal(restrictEdits)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, restrictEdits.OriginalPayload)
	restrictEdits.Signature = sc.Signature
	restrictEdits.Signer = sc.Signer

	// Create a confirmation from Alice
	aliceConfirmation := *bnc01Confirmation(alice, restrictEdits.ID, groupID)

	// Handle the confirmation, ensure it gets saved
	fr, _ := b.handleConfirmation(alice.network.Address(), aliceConfirmation.getPayload(), false)
	assert.True(t, fr == nil)
	var c confirmation
	assert.NoError(t, b.database.First(&c, "id = ?", aliceConfirmation.ID).Error)

	// Handle the update group and ensure that it gets saved
	fr, _ = b.handleUpdateGroup(alice.network.Address(), restrictEdits.getPayload(), false)
	assert.False(t, fr == nil)

	// Load the update from the database and see that it already has a confirmation
	var ug updateGroup
	assert.NoError(t, b.database.Preload(clause.Associations).First(&ug, "id = ?", restrictEdits.ID).Error)
	assert.Equal(t, 2, ug.confirmingUsers(userIDs))
}

func TestConfirmationSignatureBindsFieldsAndEarlyConfirmationsAreBounded(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)

	// Trigger a real confirmation from Alice via RenameGroup.
	assert.NoError(t, me.renameGroup(groupID, "Signed Container Confirmed"))
	var ug updateGroup
	assert.NoError(t, me.database.Select("id").First(&ug, "target = ? AND type = ?", groupID, updateGroupTypeChangeName).Error)
	await(t, alice, "RenameGroup")

	var ac confirmation
	assert.NoError(t, alice.database.First(&ac, "update_group_id = ? AND author = ?", ug.ID, alice.currentUserID()).Error)

	// Wire payload must be wrapped in a domain-separated signedContainer binding Nonce and Timestamp.
	sc, err := bob.unpackSignedContainer(typeConfirmation, ac.getPayload())
	assert.NoError(t, err, "confirmations must be wrapped in a signedContainer")

	var decoded confirmation
	assert.NoError(t, unmarshalMsgpack(sc.Payload, &decoded))
	mutated := decoded
	mutated.Nonce = newNonce()
	mutated.Timestamp = decoded.Timestamp + 123
	mutated.ID = mutated.generateID()
	mutatedBytes, err := msgpack.Marshal(&mutated)
	assert.NoError(t, err)
	replayedFrame, err := msgpack.Marshal(signedContainer{
		Signer:    sc.Signer,
		Payload:   mutatedBytes,
		Signature: sc.Signature,
	})
	assert.NoError(t, err)
	_, accepted := bob.handleConfirmation(alice.network.Address(), replayedFrame, false)
	assert.False(t, accepted, "reusing a confirmation signature over a different Nonce/Timestamp must be rejected")

	// Flooding unresolved early confirmations must be capped per author and never offered to sync devices.
	for i := 0; i < 210; i++ {
		early := bnc01Confirmation(alice, NewID(), NilID)
		me.handleConfirmation(alice.network.Address(), early.getPayload(), false)
	}
	var earlyCount int64
	assert.NoError(t, me.database.Model(&confirmation{}).Where("destination = ?", NilID).Count(&earlyCount).Error)
	assert.True(t, earlyCount <= 200, "unresolved early confirmations per author must be bounded, got %d", earlyCount)

	syncOffer := me.getConfirmationsToOffer(bnc01NewOnion().addr(), me.currentUserID(), 0)
	var earlyIDs []ID
	assert.NoError(t, me.database.Model(&confirmation{}).Where("destination = ?", NilID).Pluck("id", &earlyIDs).Error)
	earlySet := map[ID]bool{}
	for _, id := range earlyIDs {
		earlySet[id] = true
	}
	for _, ref := range syncOffer {
		assert.False(t, earlySet[ref.FrameID], "unresolved early confirmations must not be replicated to sync devices")
	}
}
