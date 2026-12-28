package chat

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"gorm.io/gorm/clause"
)

func TestMessagesAreValidIfCatchUpGivesPermission(t *testing.T) {
	b, alice, _, groupID := createUsersAndGroups(t)

	// Restrict posting to only admins
	err := b.restrictPosting(groupID)
	assert.NoError(t, err)

	// Create an update group to unrestrict posting
	unrestriction := &updateGroup{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix() + 1,
		Type:      updateGroupTypeChangePostingPermission,
		Data:      []byte{permissionUnrestricted},
	}
	unrestriction.Signer = b.currentDeviceID()
	unrestriction.ID = unrestriction.generateID()
	unrestriction.OriginalPayload, err = msgpack.Marshal(unrestriction)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, unrestriction.OriginalPayload)
	unrestriction.Signature = sc.Signature
	unrestriction.Signer = sc.Signer

	// Create a post from a non-admin
	alicePost := &groupMessage{
		SignedFrame: SignedFrame{Signer: alice.currentDeviceID()},
		Nonce:       newNonce(),
		WrittenAt:   time.Now().Unix() + 1,
		Author:      alice.currentUserID(),
		Destination: groupID,
		Text:        "I am allowed to post again",
	}
	alicePost.ID = alicePost.generateID()
	alicePost.OriginalPayload, err = msgpack.Marshal(alicePost)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeGroupMessage, alicePost.OriginalPayload)
	alicePost.Signature = sc.Signature
	alicePost.Signer = sc.Signer

	// Create a catch up with both
	cu := catchUp{
		Frames: []frame{
			frame{
				ID:      unrestriction.ID,
				Type:    typeUpdateGroup,
				Payload: unrestriction.getPayload(),
			},
			frame{
				ID:      alicePost.ID,
				Type:    typeGroupMessage,
				Payload: alicePost.getPayload(),
			},
		},
	}
	cuPayload, err := msgpack.Marshal(cu)
	assert.NoError(t, err)

	// Handle the permission granting and message in the catch up handler
	b.handleCatchUp(b.currentDeviceID(), cuPayload, false)

	// Make sure the message was saved
	var delivered groupMessage
	err = b.database.First(&delivered, "id = ?", alicePost.ID).Error
	assert.NoError(t, err)
	assert.Equal(t, alicePost.Text, delivered.Text)
}

func TestMessagesAreInvalidIfCatchUpRemovesPermission(t *testing.T) {
	b, alice, _, groupID := createUsersAndGroups(t)

	// Create an update group to unrestrict posting
	restriction := &updateGroup{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeChangePostingPermission,
		Data:      []byte{permissionRestricted},
	}
	restriction.Signer = b.currentDeviceID()
	restriction.ID = restriction.generateID()
	var err error
	restriction.OriginalPayload, err = msgpack.Marshal(restriction)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, restriction.OriginalPayload)
	restriction.Signature = sc.Signature
	restriction.Signer = sc.Signer

	// Create a post from a non-admin
	alicePost := &groupMessage{
		SignedFrame: SignedFrame{Signer: alice.currentDeviceID()},
		Nonce:       newNonce(),
		WrittenAt:   time.Now().Unix(),
		Author:      alice.currentUserID(),
		Destination: groupID,
		Text:        "I am not allowed to post now",
	}
	alicePost.ID = alicePost.generateID()
	alicePost.OriginalPayload, err = msgpack.Marshal(alicePost)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeGroupMessage, alicePost.OriginalPayload)
	alicePost.Signature = sc.Signature
	alicePost.Signer = sc.Signer

	// Create a catch up with both
	cu := catchUp{
		Frames: []frame{
			frame{
				ID:      restriction.ID,
				Type:    typeUpdateGroup,
				Payload: restriction.getPayload(),
			},
			frame{
				ID:      alicePost.ID,
				Type:    typeGroupMessage,
				Payload: alicePost.getPayload(),
			},
		},
	}
	cuPayload, err := msgpack.Marshal(cu)
	assert.NoError(t, err)

	// Handle the permission granting and message in the catch up handler
	var aliceDev device
	err = alice.database.First(&aliceDev, "user_id = ?", alice.currentUserID()).Error
	assert.NoError(t, err)
	b.handleCatchUp(aliceDev.ID, cuPayload, false)

	// Make sure the message was not saved
	var delivered groupMessage
	err = b.database.First(&delivered, "id = ?", alicePost.ID).Error
	assert.Error(t, err)
}

func TestMessagesAreValidIfUserBecomesAdminWhenRequired(t *testing.T) {
	b, alice, _, groupID := createUsersAndGroups(t)

	// Restrict posting to only admins
	err := b.restrictPosting(groupID)
	assert.NoError(t, err)

	// Create an update group to make Alice an admin
	aliceID := alice.currentUserID()
	promotion := &updateGroup{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypePromoteAdmin,
		Data:      aliceID[:],
	}
	promotion.Signer = b.currentDeviceID()
	promotion.ID = promotion.generateID()
	promotion.OriginalPayload, err = msgpack.Marshal(promotion)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, promotion.OriginalPayload)
	promotion.Signature = sc.Signature
	promotion.Signer = sc.Signer

	// Create a post from Alice
	alicePost := &groupMessage{
		SignedFrame: SignedFrame{Signer: alice.currentDeviceID()},
		Nonce:       newNonce(),
		WrittenAt:   time.Now().Unix(),
		Author:      alice.currentUserID(),
		Destination: groupID,
		Text:        "I am now an admin",
	}
	alicePost.ID = alicePost.generateID()
	alicePost.OriginalPayload, err = msgpack.Marshal(alicePost)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeGroupMessage, alicePost.OriginalPayload)
	alicePost.Signature = sc.Signature
	alicePost.Signer = sc.Signer

	// Create a catch up with both
	cu := catchUp{
		Frames: []frame{
			frame{
				ID:      promotion.ID,
				Type:    typeUpdateGroup,
				Payload: promotion.getPayload(),
			},
			frame{
				ID:      alicePost.ID,
				Type:    typeGroupMessage,
				Payload: alicePost.getPayload(),
			},
		},
	}
	cuPayload, err := msgpack.Marshal(cu)
	assert.NoError(t, err)

	// Handle the admin granting and message in the catch up handler
	b.handleCatchUp(b.currentDeviceID(), cuPayload, false)

	// Make sure the message was saved
	var delivered groupMessage
	err = b.database.First(&delivered, "id = ?", alicePost.ID).Error
	assert.NoError(t, err)
	assert.Equal(t, alicePost.Text, delivered.Text)
}

func TestMessagesAreInvalidIfUserLoosesAdminWhenRequired(t *testing.T) {
	b, alice, _, groupID := createUsersAndGroups(t)

	// Restrict posting to only admins
	err := b.restrictPosting(groupID)
	assert.NoError(t, err)

	// Make Alice an admin
	aliceID := alice.currentUserID()
	err = b.promoteGroupAdmin(groupID, aliceID)
	assert.NoError(t, err)

	// Create an update group to demote Alice
	demotion := &updateGroup{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix() + 1,
		Type:      updateGroupTypeDemoteAdmin,
		Data:      aliceID[:],
	}
	demotion.Signer = b.currentDeviceID()
	demotion.ID = demotion.generateID()
	demotion.OriginalPayload, err = msgpack.Marshal(demotion)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, demotion.OriginalPayload)
	demotion.Signature = sc.Signature
	demotion.Signer = sc.Signer

	// Create a post from Alice
	alicePost := &groupMessage{
		SignedFrame: SignedFrame{Signer: alice.currentDeviceID()},
		Nonce:       newNonce(),
		WrittenAt:   time.Now().Unix() + 1,
		Author:      alice.currentUserID(),
		Destination: groupID,
		Text:        "I am not an admin now",
	}
	alicePost.ID = alicePost.generateID()
	alicePost.OriginalPayload, err = msgpack.Marshal(alicePost)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeGroupMessage, alicePost.OriginalPayload)
	alicePost.Signature = sc.Signature
	alicePost.Signer = sc.Signer

	// Create a catch up with both
	cu := catchUp{
		Frames: []frame{
			frame{
				ID:      demotion.ID,
				Type:    typeUpdateGroup,
				Payload: demotion.getPayload(),
			},
			frame{
				ID:      alicePost.ID,
				Type:    typeGroupMessage,
				Payload: alicePost.getPayload(),
			},
		},
	}
	cuPayload, err := msgpack.Marshal(cu)
	assert.NoError(t, err)

	// Handle the demotion and message in the catch up handler
	b.handleCatchUp(b.currentDeviceID(), cuPayload, false)

	// Make sure the message was not saved
	var delivered groupMessage
	err = b.database.First(&delivered, "id = ?", alicePost.ID).Error
	assert.Error(t, err)
}

func TestAddingConflictToHistoryStackIsIgnored(t *testing.T) {
	b, alice, _, groupID := createUsersAndGroups(t)

	// Create a canonical stack
	initialState, addressMap, revokedMap, err := b.createInitialGroupState(groupID)
	assert.NoError(t, err)
	stack := newCanonicalStack(initialState, addressMap, revokedMap, groupID, b.currentUserID())

	// Add a restriction to editing permissions to the stack
	restrictEditing := updateGroup{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix() + 1,
		Type:      updateGroupTypeChangeGroupEditsPermission,
		Data:      []byte{permissionRestricted},
	}
	restrictEditing.Signer = b.currentDeviceID()
	restrictEditing.ID = restrictEditing.generateID()
	restrictEditing.OriginalPayload, err = msgpack.Marshal(restrictEditing)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, restrictEditing.OriginalPayload)
	restrictEditing.Signature = sc.Signature
	restrictEditing.Signer = sc.Signer
	b.insertUpdateGroupIntoStack(stack, restrictEditing)

	// Make sure history only has the group creation at the beginning and the restriction on edits
	top, err := stack.top()
	assert.NoError(t, err)
	assert.Equal(t, true, top.editingRestricted)
	assert.Equal(t, 2, len(stack.history))

	// Try to insert an update group that isn't allowed
	unauthorizedEdit := updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix() + 1,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("New Name"),
	}
	unauthorizedEdit.Signer = b.currentDeviceID()
	unauthorizedEdit.ID = unauthorizedEdit.generateID()
	unauthorizedEdit.OriginalPayload, err = msgpack.Marshal(unauthorizedEdit)
	assert.NoError(t, err)
	sc = b.createSignedContainer(typeUpdateGroup, unauthorizedEdit.OriginalPayload)
	unauthorizedEdit.Signature = sc.Signature
	unauthorizedEdit.Signer = sc.Signer
	b.insertUpdateGroupIntoStack(stack, unauthorizedEdit)

	// Ensure the size of the history stack didn't change and Alice's update didn't apply
	top, err = stack.top()
	assert.NoError(t, err)
	assert.Equal(t, "Test Group", top.name)
	assert.Equal(t, 2, len(stack.history))
}

func TestUnconfirmedOldChangesCanBeOverwritten(t *testing.T) {
	b, alice, bob, groupID := createUsersAndGroups(t)

	// Make sure history only has the group creation at the beginning
	stack, err := b.currentGroupStack(groupID)
	assert.NoError(t, err)
	b.consensusStore.Lock()
	stackLen := len(stack.history)
	b.consensusStore.Unlock()
	assert.Equal(t, 5, stackLen)

	// Create an update group that restricts edits and insert
	restrictEdits := updateGroup{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeChangeGroupEditsPermission,
		Data:      []byte{permissionRestricted},
	}
	restrictEdits.Signer = b.currentDeviceID()
	restrictEdits.ID = restrictEdits.generateID()
	restrictEdits.OriginalPayload, err = msgpack.Marshal(restrictEdits)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, restrictEdits.OriginalPayload)
	restrictEdits.Signature = sc.Signature
	restrictEdits.Signer = sc.Signer
	assert.NoError(t, b.database.Create(&restrictEdits).Error)

	// Create the update in the database and reload the stack, see that it was added to history
	b.reloadGroupConsensus(groupID)
	stack, err = b.currentGroupStack(groupID)
	assert.NoError(t, err)
	b.consensusStore.Lock()
	stackLen = len(stack.history)
	b.consensusStore.Unlock()
	assert.Equal(t, 6, stackLen)

	// Create an edit from Alice that happens later
	unauthorizedEdit := updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix() + 2,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("New Name"),
	}
	unauthorizedEdit.Signer = alice.currentDeviceID()
	unauthorizedEdit.ID = unauthorizedEdit.generateID()
	unauthorizedEdit.OriginalPayload, err = msgpack.Marshal(unauthorizedEdit)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeUpdateGroup, unauthorizedEdit.OriginalPayload)
	unauthorizedEdit.Signature = sc.Signature
	unauthorizedEdit.Signer = sc.Signer
	assert.NoError(t, b.database.Create(&unauthorizedEdit).Error)

	// Add confirmations to this later update
	myConfirmation := bnc01Confirmation(b, unauthorizedEdit.ID, groupID)
	assert.NoError(t, b.database.Create(myConfirmation).Error)

	bobConfirmation := bnc01Confirmation(bob, unauthorizedEdit.ID, groupID)
	assert.NoError(t, b.database.Create(bobConfirmation).Error)

	// Reload the stack, ensure there are the same number of changes
	b.reloadGroupConsensus(groupID)
	stack, err = b.currentGroupStack(groupID)
	assert.NoError(t, err)
	b.consensusStore.Lock()
	stackLen = len(stack.history)
	b.consensusStore.Unlock()
	assert.Equal(t, 6, stackLen)

	// Get the final state and check that the name edit applied and the restriction did not.
	// top() reads cs.history, so it needs the same lock the stackLen read above takes:
	// a live engine can be writing that slice from a frame handler.
	b.consensusStore.Lock()
	gs, err := stack.top()
	b.consensusStore.Unlock()
	assert.NoError(t, err)
	assert.Equal(t, "New Name", gs.name)
	assert.Equal(t, false, gs.editingRestricted)
}

func TestTimestampWinsWhenBothConfirmed(t *testing.T) {
	b, alice, bob, groupID := createUsersAndGroups(t)

	// Make sure history only has the group creation at the beginning and the restriction on edits
	stack, err := b.currentGroupStack(groupID)
	assert.NoError(t, err)
	b.consensusStore.Lock()
	stackLen := len(stack.history)
	b.consensusStore.Unlock()
	assert.Equal(t, 5, stackLen)

	// Create an update group that restricts edits and insert
	restrictEdits := updateGroup{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeChangeGroupEditsPermission,
		Data:      []byte{permissionRestricted},
	}
	restrictEdits.Signer = b.currentDeviceID()
	restrictEdits.ID = restrictEdits.generateID()
	restrictEdits.OriginalPayload, err = msgpack.Marshal(restrictEdits)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, restrictEdits.OriginalPayload)
	restrictEdits.Signature = sc.Signature
	restrictEdits.Signer = sc.Signer
	assert.NoError(t, b.database.Create(&restrictEdits).Error)

	// Create the update in the database and reload the stack, see that it was added to history
	b.reloadGroupConsensus(groupID)
	stack, err = b.currentGroupStack(groupID)
	assert.NoError(t, err)
	b.consensusStore.Lock()
	stackLen = len(stack.history)
	b.consensusStore.Unlock()
	assert.Equal(t, 6, stackLen)

	// Add confirmations for it
	aliceConfirmation := bnc01Confirmation(alice, restrictEdits.ID, groupID)
	assert.NoError(t, b.database.Create(aliceConfirmation).Error)

	bobConfirmation := bnc01Confirmation(bob, restrictEdits.ID, groupID)
	assert.NoError(t, b.database.Create(bobConfirmation).Error)

	// Create an edit from Alice that happens later
	unauthorizedEdit := updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix() + 2,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("New Name"),
	}
	unauthorizedEdit.Signer = b.currentDeviceID()
	unauthorizedEdit.ID = unauthorizedEdit.generateID()
	unauthorizedEdit.OriginalPayload, err = msgpack.Marshal(unauthorizedEdit)
	assert.NoError(t, err)
	sc = b.createSignedContainer(typeUpdateGroup, unauthorizedEdit.OriginalPayload)
	unauthorizedEdit.Signature = sc.Signature
	unauthorizedEdit.Signer = sc.Signer
	assert.NoError(t, b.database.Create(&unauthorizedEdit).Error)

	// Add confirmations to this later update
	myConfirmation := bnc01Confirmation(b, unauthorizedEdit.ID, groupID)
	assert.NoError(t, b.database.Create(myConfirmation).Error)

	bobConfirmation = bnc01Confirmation(bob, unauthorizedEdit.ID, groupID)
	assert.NoError(t, b.database.Create(bobConfirmation).Error)

	// Reload the stack, ensure there are the same number of changes
	b.reloadGroupConsensus(groupID)
	stack, err = b.currentGroupStack(groupID)
	assert.NoError(t, err)
	b.consensusStore.Lock()
	stackLen = len(stack.history)
	b.consensusStore.Unlock()
	assert.Equal(t, 6, stackLen)

	// Get the final state and check that the name edit applied and the restriction did not.
	// top() reads cs.history, so it needs the same lock the stackLen read above takes:
	// a live engine can be writing that slice from a frame handler.
	b.consensusStore.Lock()
	gs, err := stack.top()
	b.consensusStore.Unlock()
	assert.NoError(t, err)
	assert.Equal(t, "Test Group", gs.name)
	assert.Equal(t, true, gs.editingRestricted)
}

func TestUpdatesWithCustomScopesGetDeletedWhenAllDelivered(t *testing.T) {
	b, alice, bob, groupID := createUsersAndGroups(t)

	// Create an update for Alice to remove herself from the group, ensure that is gets custom scoped
	myID := alice.currentUserID()
	removal := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeRemoveUser,
		Data:      myID[:],
	}
	removal.Signer = alice.currentDeviceID()
	removal.ID = removal.generateID()
	var err error
	removal.OriginalPayload, err = msgpack.Marshal(removal)
	assert.NoError(t, err)
	sc := alice.createSignedContainer(typeUpdateGroup, removal.OriginalPayload)
	removal.Signature = sc.Signature
	removal.Signer = sc.Signer

	assert.NoError(t, alice.database.Create(&removal).Error)
	alice.reloadGroupConsensus(groupID)
	alice.writeGroupConsensus(groupID)
	assert.NoError(t, alice.database.First(&removal, "id = ?", removal.ID).Error)
	assert.False(t, removal.CustomScope == NilID)

	// Create an ack for this update
	a := &ack{
		References: []frameReference{
			frameReference{
				FrameID: removal.ID,
				Type:    typeUpdateGroup,
			},
		},
	}

	// With one user acking, the update and custom scope should still exist
	alice.handleAck(b.currentDeviceID(), a.getPayload(), false)
	assert.NoError(t, alice.database.First(&removal, "id = ?", removal.ID).Error)
	var cs customScope
	assert.NoError(t, alice.database.First(&cs, "id = ?", groupID).Error)

	// After both users ack, the update and custom scope should be deleted
	alice.handleAck(bob.currentDeviceID(), a.getPayload(), false)
	assert.Error(t, alice.database.First(&removal, "id = ?", removal.ID).Error)
	assert.Error(t, alice.database.First(&cs, "id = ?", groupID).Error)
}

func TestCustomScopesGetRemovedWhenReAddedToGroup(t *testing.T) {
	b, alice, _, groupID := createUsersAndGroups(t)

	// Create an update to remove myself from the group, ensure that is gets custom scoped
	myID := alice.currentUserID()
	removal := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeRemoveUser,
		Data:      myID[:],
	}
	removal.Signer = alice.currentDeviceID()
	removal.ID = removal.generateID()
	var err error
	removal.OriginalPayload, err = msgpack.Marshal(removal)
	assert.NoError(t, err)
	sc := alice.createSignedContainer(typeUpdateGroup, removal.OriginalPayload)
	removal.Signature = sc.Signature
	removal.Signer = sc.Signer

	assert.NoError(t, alice.database.Create(&removal).Error)
	alice.reloadGroupConsensus(groupID)
	alice.writeGroupConsensus(groupID)
	assert.NoError(t, alice.database.First(&removal, "id = ?", removal.ID).Error)
	assert.False(t, removal.CustomScope == NilID)

	// Create an update adding alice back to the group
	var newUser user
	err = alice.database.
		Preload("Devices.Signature").
		Preload("Devices.Listeners").
		Preload(clause.Associations).
		Where("profile = ?", true).First(&newUser).Error
	assert.NoError(t, err)
	alice.attachUserDeviceListeners(&newUser)
	newUserBytes, err := msgpack.Marshal(newUser)
	assert.NoError(t, err)
	add := &updateGroup{
		Nonce:     newNonce(),
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix() + 1,
		Type:      updateGroupTypeInviteUser,
		Data:      newUserBytes,
	}
	add.Signer = b.currentDeviceID()
	add.ID = add.generateID()
	add.OriginalPayload, err = msgpack.Marshal(add)
	assert.NoError(t, err)
	sc = b.createSignedContainer(typeUpdateGroup, add.OriginalPayload)
	add.Signature = sc.Signature
	add.Signer = sc.Signer

	accept := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix() + 2,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	}
	accept.Signer = alice.currentDeviceID()
	accept.ID = accept.generateID()
	accept.OriginalPayload, err = msgpack.Marshal(accept)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeUpdateGroup, accept.OriginalPayload)
	accept.Signature = sc.Signature
	accept.Signer = sc.Signer

	// Re-add Alice to the group via a catch up that contains all of the group history and an add frame
	var gc groupCreation
	assert.NoError(t, b.database.First(&gc, "id = ?", groupID).Error)
	cu := &catchUp{
		Frames: []frame{
			frame{
				ID:      gc.ID,
				Type:    typeGroupCreation,
				Payload: gc.getPayload(),
			},
			frame{
				ID:      removal.ID,
				Type:    typeUpdateGroup,
				Payload: removal.getPayload(),
			},
			frame{
				ID:      add.ID,
				Type:    typeUpdateGroup,
				Payload: add.getPayload(),
			},
			frame{
				ID:      accept.ID,
				Type:    typeUpdateGroup,
				Payload: accept.getPayload(),
			},
		},
	}
	alice.handleCatchUp(b.currentDeviceID(), cu.getPayload(), false)

	// Make sure Alice is now a member of the group again
	state, err := alice.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.True(t, state.isMember(alice.currentUserID()))

	// Ensure the custom scope has been removed from Alice's removal frame
	assert.NoError(t, alice.database.First(&removal, "id = ?", removal.ID).Error)
	assert.True(t, removal.CustomScope == NilID)
	var cs customScope
	assert.Error(t, alice.database.First(&cs, "id = ?", groupID).Error)

	// Make sure all of the group history is re-shown to the UI
	//await(t, alice, "NewGroupChat") TODO: flaky
	//await(t, alice, "RemoveUser")
	//await(t, alice, "AddUser")
}

func TestCannotBeAddedToGroupByUnknownUser(t *testing.T) {
	b, _, _, _ := createUsersAndGroups(t)

	carol := newBounceUser("Carol")
	assert.NoError(t, carol.createGroup(NewGroup{
		Name: "Test Group",
	}))

	var gc groupCreation
	assert.NoError(t, carol.database.First(&gc).Error)

	mb := bnc01MarshalUser(b)

	add := &updateGroup{
		Nonce:     newNonce(),
		Actor:     carol.currentUserID(),
		Target:    gc.ID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeInviteUser,
		Data:      mb,
	}
	add.Signer = carol.currentDeviceID()
	add.ID = add.generateID()
	var err error
	add.OriginalPayload, err = msgpack.Marshal(add)
	assert.NoError(t, err)
	sc := carol.createSignedContainer(typeUpdateGroup, add.OriginalPayload)
	add.Signature = sc.Signature
	add.Signer = sc.Signer

	cu := &catchUp{
		Frames: []frame{
			frame{
				ID:      gc.ID,
				Type:    typeGroupCreation,
				Payload: gc.getPayload(),
			},
			frame{
				ID:      add.ID,
				Type:    typeUpdateGroup,
				Payload: add.getPayload(),
			},
		},
	}
	b.handleCatchUp(carol.currentDeviceID(), cu.getPayload(), false)

	// I should not have saved any information from this exchange because I don't know Carol
	var g group
	var ug updateGroup
	var u user
	assert.Error(t, b.database.First(&u, "id = ?", carol.currentUserID()).Error)
	assert.Error(t, b.database.First(&gc, "id = ?", gc.ID).Error)
	assert.Error(t, b.database.First(&g, "id = ?", gc.ID).Error)
	assert.Error(t, b.database.First(&ug, "id = ?", add.ID).Error)
}

func TestCanLearnAboutCreatingUserFromGroupInvite(t *testing.T) {
	b, alice, _, _ := createUsersAndGroups(t)
	var err error

	// Carol exists and created a group
	carol := newBounceUser("Carol")
	assert.NoError(t, carol.createGroup(NewGroup{
		Name: "Carol Group",
	}))

	var gc groupCreation
	assert.NoError(t, carol.database.First(&gc).Error)
	ts := gc.Timestamp
	ts += 1

	// Carol and Alice are friends
	ab := bnc01MarshalUser(alice)
	var au user
	assert.NoError(t, msgpack.Unmarshal(ab, &au))

	cb := bnc01MarshalUser(carol)
	var cu user
	assert.NoError(t, msgpack.Unmarshal(cb, &cu))

	seedCarriedUser(t, alice, cu)
	seedCarriedUser(t, carol, au)

	// Carol adds alice to the group
	addAlice := &updateGroup{
		Nonce:     newNonce(),
		Actor:     carol.currentUserID(),
		Target:    gc.ID,
		Timestamp: ts,
		Type:      updateGroupTypeInviteUser,
		Data:      ab,
	}
	addAlice.Signer = carol.currentDeviceID()
	addAlice.ID = addAlice.generateID()
	ts += 1
	addAlice.OriginalPayload, err = msgpack.Marshal(addAlice)
	assert.NoError(t, err)
	sc := carol.createSignedContainer(typeUpdateGroup, addAlice.OriginalPayload)
	addAlice.Signature = sc.Signature
	addAlice.Signer = sc.Signer

	// Alice accepts the invite to the group
	accept := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    gc.ID,
		Timestamp: ts,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	}
	accept.Signer = alice.currentDeviceID()
	accept.ID = accept.generateID()
	ts += 1
	accept.OriginalPayload, err = msgpack.Marshal(accept)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeUpdateGroup, accept.OriginalPayload)
	accept.Signature = sc.Signature
	accept.Signer = sc.Signer

	// Carol makes Alice an admin
	aliceID := alice.currentUserID()
	promote := &updateGroup{
		Nonce:     newNonce(),
		ID:        NewID(),
		Actor:     carol.currentUserID(),
		Target:    gc.ID,
		Timestamp: ts,
		Type:      updateGroupTypePromoteAdmin,
		Data:      aliceID[:],
	}
	promote.Signer = carol.currentDeviceID()
	promote.ID = promote.generateID()
	ts += 1
	promote.OriginalPayload, err = msgpack.Marshal(promote)
	assert.NoError(t, err)
	sc = carol.createSignedContainer(typeUpdateGroup, promote.OriginalPayload)
	promote.Signature = sc.Signature
	promote.Signer = sc.Signer

	// Alice adds me to a group Carol created
	mb := bnc01MarshalUser(b)

	addMe := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    gc.ID,
		Timestamp: ts,
		Type:      updateGroupTypeInviteUser,
		Data:      mb,
	}
	addMe.Signer = alice.currentDeviceID()
	addMe.ID = addMe.generateID()
	addMe.OriginalPayload, err = msgpack.Marshal(addMe)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeUpdateGroup, addMe.OriginalPayload)
	addMe.Signature = sc.Signature
	addMe.Signer = sc.Signer

	history := &catchUp{
		Frames: []frame{
			frame{
				ID:      gc.ID,
				Type:    typeGroupCreation,
				Payload: gc.getPayload(),
			},
			frame{
				ID:      addAlice.ID,
				Type:    typeUpdateGroup,
				Payload: addAlice.getPayload(),
			},
			frame{
				ID:      accept.ID,
				Type:    typeUpdateGroup,
				Payload: accept.getPayload(),
			},
			frame{
				ID:      promote.ID,
				Type:    typeUpdateGroup,
				Payload: promote.getPayload(),
			},
			frame{
				ID:      addMe.ID,
				Type:    typeUpdateGroup,
				Payload: addMe.getPayload(),
			},
		},
	}
	b.handleCatchUp(alice.currentDeviceID(), history.getPayload(), false)

	// I should now have this group saved as well as Carol's user
	var g group
	var ug updateGroup
	var u user
	assert.NoError(t, b.database.First(&u, "id = ?", carol.currentUserID()).Error)
	assert.NoError(t, b.database.First(&gc, "id = ?", gc.ID).Error)
	assert.NoError(t, b.database.First(&g, "id = ?", gc.ID).Error)
	assert.NoError(t, b.database.First(&ug, "id = ?", addMe.ID).Error)
}

func TestCanLearnAboutInvitedUserFromGroupInvite(t *testing.T) {
	b, alice, _, groupID := createUsersAndGroups(t)
	var err error

	// Carol exists
	carol := newBounceUser("Carol")
	ts := time.Now().Unix() + 1

	// Carol and Alice are friends
	ab := bnc01MarshalUser(alice)
	var au user
	assert.NoError(t, msgpack.Unmarshal(ab, &au))

	cb := bnc01MarshalUser(carol)
	var cu user
	assert.NoError(t, msgpack.Unmarshal(cb, &cu))

	seedCarriedUser(t, alice, cu)
	seedCarriedUser(t, carol, au)

	// Alice invites Carol to the group
	addCarol := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: ts,
		Type:      updateGroupTypeInviteUser,
		Data:      cb,
	}
	addCarol.Signer = alice.currentDeviceID()
	addCarol.ID = addCarol.generateID()
	ts += 1
	addCarol.OriginalPayload, err = msgpack.Marshal(addCarol)
	assert.NoError(t, err)
	sc := alice.createSignedContainer(typeUpdateGroup, addCarol.OriginalPayload)
	addCarol.Signature = sc.Signature
	addCarol.Signer = sc.Signer

	history := &catchUp{
		Frames: []frame{
			frame{
				ID:      addCarol.ID,
				Type:    typeUpdateGroup,
				Payload: addCarol.getPayload(),
			},
		},
	}
	b.handleCatchUp(alice.currentDeviceID(), history.getPayload(), false)

	// I should now have Carol's user
	var u user
	assert.NoError(t, b.database.First(&u, "id = ?", carol.currentUserID()).Error)
}

func TestUserDoesNotJoinGroupWithUnknownUserByDefault(t *testing.T) {
	_, alice, _, groupID := createUsersAndGroups(t)
	var err error

	// Carol exists
	carol := newBounceUser("Carol")
	ts := time.Now().Unix() + 1

	// Carol and Alice are friends
	ab := bnc01MarshalUser(alice)
	var au user
	assert.NoError(t, msgpack.Unmarshal(ab, &au))

	cb := bnc01MarshalUser(carol)
	var cu user
	assert.NoError(t, msgpack.Unmarshal(cb, &cu))

	seedCarriedUser(t, alice, cu)
	seedCarriedUser(t, carol, au)

	// Get the history of the group up until now
	var gc groupCreation
	err = alice.database.First(&gc, "id = ?", groupID).Error
	assert.NoError(t, err)
	carol.handleGroupCreation(alice.currentDeviceID(), gc.getPayload(), false)

	groupHistory := []frame{
		frame{
			ID:      gc.ID,
			Type:    typeGroupCreation,
			Payload: gc.getPayload(),
		},
	}

	var ugs []updateGroup
	err = alice.database.Order("timestamp asc").Where("target = ?", groupID).Find(&ugs).Error
	assert.NoError(t, err)
	for _, ug := range ugs {
		groupHistory = append(
			groupHistory,
			frame{
				ID:      ug.ID,
				Type:    typeUpdateGroup,
				Payload: ug.getPayload(),
			},
		)
	}

	// Alice invites Carol to the group
	addCarol := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: ts,
		Type:      updateGroupTypeInviteUser,
		Data:      cb,
	}
	addCarol.Signer = alice.currentDeviceID()
	addCarol.ID = addCarol.generateID()
	addCarol.OriginalPayload, err = msgpack.Marshal(addCarol)
	assert.NoError(t, err)
	sc := alice.createSignedContainer(typeUpdateGroup, addCarol.OriginalPayload)
	addCarol.Signature = sc.Signature
	addCarol.Signer = sc.Signer

	history := &catchUp{
		Frames: append(
			groupHistory,
			frame{
				ID:      addCarol.ID,
				Type:    typeUpdateGroup,
				Payload: addCarol.getPayload(),
			},
		),
	}
	carol.handleCatchUp(alice.currentDeviceID(), history.getPayload(), false)

	// Carol should not have automatically accepted the invite
	gs, err := carol.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.False(t, gs.isMember(carol.currentUserID()))
	assert.True(t, gs.isInvited(carol.currentUserID()))
}

// A group creation's string fields are stored exactly as the creator sent them and parsed later, so a bad value has
// to be refused at the handler and again at the database, and a bad column that got in anyway must not take the
// process down.
func TestGroupCreationFieldsAreValidatedBeforeTheyAreStored(t *testing.T) {
	me, alice, _, _ := createUsersAndGroups(t)

	// creationFrom builds a creation the way alice's engine does, with the group changed first
	creationFrom := func(mutate func(g *group)) (groupCreation, []byte) {
		profile, ok := alice.currentUser()
		assert.True(t, ok)
		alice.attachUserDeviceListeners(&profile)
		created := time.Now().Unix() - 3
		g := group{
			Name:      "Tampered",
			CreatedBy: alice.currentUserID(),
			CreatedAt: created,
			Users:     []user{profile},
			Admins:    alice.currentUserID().String(),
		}
		mutate(&g)
		data, err := msgpack.Marshal(g)
		assert.NoError(t, err)
		gc := groupCreation{SignedFrame: SignedFrame{Signer: alice.currentDeviceID()}, Nonce: newNonce(), Timestamp: created, Data: data}
		gc.ID = gc.generateID()
		return gc, signedFrame(t, alice, typeGroupCreation, gc)
	}
	rejected := func(name string, mutate func(g *group)) {
		gc, payload := creationFrom(mutate)
		_, accepted := me.handleGroupCreation(alice.currentDeviceID(), payload, false)
		assert.False(t, accepted, name)
		var count int64
		assert.NoError(t, me.database.Model(&groupCreation{}).Where("id = ?", gc.ID).Count(&count).Error)
		assert.Equal(t, int64(0), count, name)
		assert.NoError(t, me.database.Model(&group{}).Where("id = ?", gc.ID).Count(&count).Error)
		assert.Equal(t, int64(0), count, name)
	}
	rejected("padded name", func(g *group) { g.Name = " padded" })
	rejected("name too long", func(g *group) { g.Name = strings.Repeat("x", MaximumNameLength+1) })
	rejected("image that is not an ID", func(g *group) { g.Images = "not-an-id" })
	rejected("more than one image", func(g *group) { g.Images = NewID().String() + "," + NewID().String() })
	rejected("invites in a creation", func(g *group) { g.Invites = NewID().String() })
	rejected("blocked users in a creation", func(g *group) { g.BlockedUsers = NewID().String() })

	// The same creation left alone passes the record check and is accepted
	gc, payload := creationFrom(func(g *group) {})
	var untouched group
	assert.NoError(t, msgpack.Unmarshal(gc.Data, &untouched))
	assert.NoError(t, validGroupCreationRecord(untouched))
	_, accepted := me.handleGroupCreation(alice.currentDeviceID(), payload, false)
	assert.True(t, accepted)

	// The database refuses a row with a creation-time field out of shape, even if a handler forgets to check
	bad := group{ID: NewID(), Name: "Bad", CreatedBy: alice.currentUserID(), Admins: alice.currentUserID().String(), Invites: "junk"}
	assert.Error(t, me.database.Create(&bad).Error)

	// Corrupt columns on a stored group degrade to skipped entries rather than a fatal error
	good := NewID()
	corrupt := group{ID: NewID(), Admins: good.String() + ",garbage", Invites: "garbage", BlockedUsers: good.String(), Images: "garbage"}
	gs := corrupt.state()
	assert.Equal(t, []ID{good}, gs.admins)
	assert.Equal(t, []ID{}, gs.invites)
	assert.Equal(t, []ID{good}, gs.blockedUsers)
	assert.Equal(t, []ID{}, gs.images)
}

// An invitation of us that consensus later rolls back takes the group down the way a removal does: the group row
// and its consensus state go, its updates stay for our sync devices under a sync scope, and the UI is told.  The
// rebuilt history no longer says who invited us, so this used to fall into the branch for a stranger's group,
// which deleted the creation and updates and left the group row, the consensus state and the thread behind.
func TestARolledBackInviteRemovesTheGroup(t *testing.T) {
	me, alice, bob, _ := createUsersAndGroups(t)
	aliceID, bobID := alice.currentUserID(), bob.currentUserID()
	base := time.Now().Unix() - 10

	// Alice's group, in which Bob is a member and then invites me
	gc := alice.createGroupCreation(NewGroup{Name: "Rollback"})
	groupID := gc.ID
	assert.NoError(t, me.database.Create(&gc).Error)
	bobRecord := bnc01MarshalUser(bob)
	meRecord := bnc01MarshalUser(me)
	for _, ug := range []*updateGroup{
		bnc01BuildUG(alice, aliceID, groupID, base+1, updateGroupTypeInviteUser, bobRecord),
		bnc01BuildUG(bob, bobID, groupID, base+2, updateGroupTypeRespondToInvite, []byte{acceptInvite}),
		bnc01BuildUG(bob, bobID, groupID, base+4, updateGroupTypeInviteUser, meRecord),
	} {
		assert.NoError(t, me.database.Create(ug).Error)
	}
	assert.NoError(t, me.reloadGroupConsensus(groupID))
	assert.NoError(t, me.writeGroupConsensus(groupID))

	count := func(table, where string, args ...interface{}) int64 {
		var n int64
		assert.NoError(t, me.database.Table(table).Where(where, args...).Count(&n).Error)
		return n
	}
	assert.Equal(t, int64(1), count("groups", "id = ?", groupID), "the invite put the group on this device")

	// A confirmed, earlier restriction of user management to admins arrives afterwards, so Bob's invite of me is no
	// longer allowed and consensus rebuilds the history without it
	restrict := bnc01BuildUG(alice, aliceID, groupID, base+3, updateGroupTypeChangeUserManagementPermission, []byte{permissionRestricted})
	assert.NoError(t, me.database.Create(restrict).Error)
	assert.NoError(t, me.database.Create(bnc01Confirmation(alice, restrict.ID, groupID)).Error)
	assert.NoError(t, me.database.Create(bnc01Confirmation(bob, restrict.ID, groupID)).Error)
	assert.NoError(t, me.reloadGroupConsensus(groupID))
	assert.NoError(t, me.writeGroupConsensus(groupID))

	assert.Equal(t, int64(0), count("groups", "id = ?", groupID), "the group row is gone")
	me.consensusStore.Lock()
	_, tracked := me.consensusStore.groups[groupID]
	me.consensusStore.Unlock()
	assert.False(t, tracked, "the consensus state is gone")
	assert.Equal(t, int64(0), count("update_groups", "target = ? AND custom_scope = ?", groupID, NilID), "no update is left in the group's scope")
	assert.NotEqual(t, int64(0), count("update_groups", "target = ? AND custom_scope != ?", groupID, NilID), "the updates are kept for our sync devices")
	ev := awaitEventOfType(t, me, "RollbackGroup", 2*time.Second)
	assert.Equal(t, groupID, ev.(RollbackGroup).ID)
}

func TestInvitedMemberAddingSecondDeviceSurvivesColdReload(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)
	aliceID, bobID := alice.currentUserID(), bob.currentUserID()

	// Promote invited member Alice to admin, and have Alice remove Bob.
	assert.NoError(t, me.promoteGroupAdmin(groupID, aliceID))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gs, err := alice.currentGroupState(groupID)
		if err == nil && gs.isAdmin(aliceID) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.NoError(t, alice.removeUserFromGroup(groupID, bobID))
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gs, err := me.currentGroupState(groupID)
		if err == nil && !gs.isMember(bobID) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	gs, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.True(t, gs.isMember(aliceID))
	assert.False(t, gs.isMember(bobID))

	// Snapshot Alice's 1-device record before pairing, to also verify groupCreation with a later device stored.
	aliceBefore, ok := alice.currentUser()
	assert.True(t, ok)
	alice.attachUserDeviceListeners(&aliceBefore)

	// Pair a real second device onto Alice via GetNewSyncString / RequestToSync.
	aliceSync := newBounce()
	t.Cleanup(aliceSync.Shutdown)
	assert.NoError(t, aliceSync.requestToSync(alice.newSyncString()))
	awaitEventOfType(t, aliceSync, "SyncDeviceRequestAccepted", 3*time.Second)

	// Wait until both Alice and Me store Alice's second device.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, onAlice := alice.getDeviceByID(aliceSync.currentDeviceID())
		_, onMe := me.getDeviceByID(aliceSync.currentDeviceID())
		if onAlice && onMe {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, onAlice := alice.getDeviceByID(aliceSync.currentDeviceID())
	_, onMe := me.getDeviceByID(aliceSync.currentDeviceID())
	assert.True(t, onAlice, "Alice should have stored her paired second device")
	assert.True(t, onMe, "Me should have received Alice's paired second device")

	// Cold-reload consensus on both Me and Alice (dropping in-memory stacks & invite caches, as on restart).
	me.consensusStore.Lock()
	delete(me.consensusStore.groups, groupID)
	me.consensusStore.Unlock()
	alice.consensusStore.Lock()
	delete(alice.consensusStore.groups, groupID)
	alice.consensusStore.Unlock()

	assert.NoError(t, me.reloadGroupConsensus(groupID))
	assert.NoError(t, me.writeGroupConsensus(groupID))
	assert.NoError(t, alice.reloadGroupConsensus(groupID))
	assert.NoError(t, alice.writeGroupConsensus(groupID))

	// Also have removed Bob send a Timestamp=1 update to force a full replay from the invite onward.
	backdated := bnc01BuildUG(bob, bobID, groupID, 1, updateGroupTypeChangeName, []byte("Forced Replay"))
	me.handleUpdateGroup(bob.currentDeviceID(), backdated.getPayload(), false)

	// Me must still see Alice as a member/admin and Bob as removed (both in consensus and in group_users).
	meState, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.True(t, meState.isMember(aliceID), "invited member must remain a member after adding a second device and cold reloading")
	assert.True(t, meState.isAdmin(aliceID), "invited member must remain an admin after cold reload")
	assert.False(t, meState.isMember(bobID), "removed member must stay removed after cold reload")
	assert.False(t, me.userIsInGroup(groupID, bobID), "removed member must not reappear in group_users")

	// Alice's own device must still hold the group row (not deleted by rollbackInvitedGroup).
	var aliceGroupCount int64
	assert.NoError(t, alice.database.Model(&group{}).Where("id = ?", groupID).Count(&aliceGroupCount).Error)
	assert.Equal(t, int64(1), aliceGroupCount, "invited member's own group row must not be deleted on cold reload")
	aliceState, err := alice.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.True(t, aliceState.isMember(aliceID))
	assert.False(t, aliceState.isMember(bobID))

	// Validating Alice's older 1-device user record while Me already stores her 2nd device must also succeed.
	assert.True(t, me.hasValidDeviceGroup(aliceBefore), "preexisting introduced device must load with Signature so hasValidDeviceGroup succeeds")
}

func TestThrowawaySignedUpdateCannotSquatUpdateGroupID(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)
	aliceID := alice.currentUserID()
	now := time.Now().Unix()

	// Me (admin) authors a genuine RemoveUser(Alice), not yet delivered to Bob.
	genuine := bnc01BuildUG(me, me.currentUserID(), groupID, now+10, updateGroupTypeRemoveUser, aliceID[:])

	// Attack 1: Alice takes Me's exact OriginalPayload (same ID) and re-wraps it under a throwaway key K.
	throwaway := bnc01NewOnion()
	reWrappedHash := signedContainerHash(typeUpdateGroup, genuine.OriginalPayload)
	reWrappedWire, err := msgpack.Marshal(signedContainer{
		Signer:    throwaway.id(),
		Payload:   genuine.OriginalPayload,
		Signature: throwaway.signDevice(reWrappedHash, deviceSignedContainerContext),
	})
	assert.NoError(t, err)
	cu1 := catchUp{Frames: []frame{{ID: genuine.ID, Type: typeUpdateGroup, Payload: reWrappedWire}}}
	bob.handleCatchUp(alice.currentDeviceID(), cu1.getPayload(), false)

	var squattedCount int64
	assert.NoError(t, bob.database.Model(&updateGroup{}).Where("id = ?", genuine.ID).Count(&squattedCount).Error)
	assert.Equal(t, int64(0), squattedCount, "re-signed payload with wrong signer must fail idMatchesContent and store nothing")

	// Attack 2: Alice recomputes an ID bound to throwaway key K and sends it in a catch-up from her socket.
	forgedCopy := &updateGroup{
		Nonce:     genuine.Nonce,
		Actor:     genuine.Actor,
		Target:    genuine.Target,
		Timestamp: genuine.Timestamp,
		Type:      genuine.Type,
		Data:      genuine.Data,
	}
	forgedWire := bnc01OnionFrame(throwaway, forgedCopy)
	assert.NotEqual(t, genuine.ID, forgedCopy.ID, "different signers must produce distinct content IDs")

	br, broadcast := bob.handleUpdateGroup(alice.currentDeviceID(), forgedWire, true)
	assert.True(t, br == nil && !broadcast, "unverified throwaway-signed update must not be acked or gossiped")

	// Now Me's genuine RemoveUser(Alice) arrives at Bob; it must be accepted and remove Alice.
	br, broadcast = bob.handleUpdateGroup(me.currentDeviceID(), genuine.getPayload(), false)
	assert.True(t, br != nil && broadcast, "genuine update must not be shadowed by a throwaway-signed copy")
	bobState, err := bob.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.False(t, bobState.isMember(aliceID), "Alice must be removed on Bob once the genuine update arrives")
}

func TestGhostInviteCannotHijackMemberAddress(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)
	now := time.Now().Unix()

	// Bob crafts a ghost user record claiming Me's device signing key under a fresh random user ID.
	meDev, ok := me.getDeviceByID(me.currentDeviceID())
	assert.True(t, ok)
	ghostID := NewID()
	ghostDev := device{
		Nonce:               newNonce(),
		UserID:              ghostID,
		SignatureGeneration: meDev.SignatureGeneration,
		PublicSigningKey:    meDev.PublicSigningKey,
		CarriedAddListeners: me.carriedAddListenersFor(meDev.ID),
		Timestamp:           now - 5,
	}
	ghostDev.ID = ghostDev.generateID()
	ghostDev.SelfSignature = bob.signAsLocalDevice(deviceSelfSignatureDigest(ghostDev), deviceSelfSignatureContext) // signed by Bob, not Me
	ghostUser := user{
		ID:      ghostID,
		Name:    "Ghost",
		Devices: []device{ghostDev},
	}
	ghostBytes, err := msgpack.Marshal(ghostUser)
	assert.NoError(t, err)

	ghostInvite := bnc01BuildUG(bob, bob.currentUserID(), groupID, now+5, updateGroupTypeInviteUser, ghostBytes)
	me.handleUpdateGroup(bob.currentDeviceID(), ghostInvite.getPayload(), false)
	alice.handleUpdateGroup(bob.currentDeviceID(), ghostInvite.getPayload(), false)

	// Me's device must stay bound to Me in both Me's and Alice's stacks, and Me can still remove Bob.
	meStack, err := me.currentGroupStack(groupID)
	assert.NoError(t, err)
	me.consensusStore.Lock()
	assert.Equal(t, me.currentUserID(), meStack.addressMap[me.currentDeviceID()])
	me.consensusStore.Unlock()

	aliceStack, err := alice.currentGroupStack(groupID)
	assert.NoError(t, err)
	alice.consensusStore.Lock()
	assert.Equal(t, me.currentUserID(), aliceStack.addressMap[me.currentDeviceID()])
	alice.consensusStore.Unlock()

	assert.NoError(t, me.removeUserFromGroup(groupID, bob.currentUserID()))
	meState, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.False(t, meState.isMember(bob.currentUserID()))
}

func TestConfirmedUpdateBeatsBackdatedNOPPreemption(t *testing.T) {
	for _, reverseOrder := range []bool{false, true} {
		t.Run(fmt.Sprintf("demotion_reverse_%v", reverseOrder), func(t *testing.T) {
			me, alice, bob, groupID := createUsersAndGroups(t)
			me.networkOffline()
			alice.networkOffline()
			bob.networkOffline()

			meID, bobID := me.currentUserID(), bob.currentUserID()
			base := time.Now().Unix() + 10

			promoteBob := bnc01BuildUG(me, meID, groupID, base+10, updateGroupTypePromoteAdmin, bobID[:])
			demoteBob := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeDemoteAdmin, bobID[:])
			confirmDemoteMe := bnc01Confirmation(me, demoteBob.ID, groupID)
			confirmDemoteAlice := bnc01Confirmation(alice, demoteBob.ID, groupID)

			// Bob backdates U1 (demote Me) and U2 (self-demote Bob) to make confirmed demoteBob look like a no-op,
			// then promotes himself in the empty-admin state and removes Me.
			u1 := bnc01BuildUG(bob, bobID, groupID, base+50, updateGroupTypeDemoteAdmin, meID[:])
			u2 := bnc01BuildUG(bob, bobID, groupID, base+51, updateGroupTypeDemoteAdmin, bobID[:])
			u3 := bnc01BuildUG(bob, bobID, groupID, base+200, updateGroupTypePromoteAdmin, bobID[:])
			u4 := bnc01BuildUG(bob, bobID, groupID, base+201, updateGroupTypeRemoveUser, meID[:])

			for _, eng := range []*Bounce{me, alice} {
				eng.handleUpdateGroup(me.currentDeviceID(), promoteBob.getPayload(), false)
				eng.handleUpdateGroup(me.currentDeviceID(), demoteBob.getPayload(), false)
				eng.handleConfirmation(me.currentDeviceID(), confirmDemoteMe.getPayload(), false)
				eng.handleConfirmation(alice.currentDeviceID(), confirmDemoteAlice.getPayload(), false)

				if reverseOrder {
					eng.handleUpdateGroup(bob.currentDeviceID(), u2.getPayload(), false)
					eng.handleUpdateGroup(bob.currentDeviceID(), u1.getPayload(), false)
				} else {
					eng.handleUpdateGroup(bob.currentDeviceID(), u1.getPayload(), false)
					eng.handleUpdateGroup(bob.currentDeviceID(), u2.getPayload(), false)
				}
				eng.handleUpdateGroup(bob.currentDeviceID(), u3.getPayload(), false)
				eng.handleUpdateGroup(bob.currentDeviceID(), u4.getPayload(), false)

				liveState, err := eng.currentGroupState(groupID)
				assert.NoError(t, err)
				assert.True(t, liveState.isMember(meID), "Me must remain a member")
				assert.True(t, liveState.isAdmin(meID), "Me must remain an admin")
				assert.False(t, liveState.isAdmin(bobID), "Bob must not regain admin via backdated NOP preemption")

				assert.NoError(t, eng.reloadGroupConsensus(groupID))
				reloadedState, err := eng.currentGroupState(groupID)
				assert.NoError(t, err)
				assert.True(t, liveState.equals(reloadedState), "live state must match cold reload")
			}
		})
	}

	t.Run("removal_variant", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, bobID := me.currentUserID(), bob.currentUserID()
		base := time.Now().Unix() + 10

		restrictUsers := bnc01BuildUG(me, meID, groupID, base+5, updateGroupTypeChangeUserManagementPermission, []byte{permissionRestricted})
		promoteBob := bnc01BuildUG(me, meID, groupID, base+10, updateGroupTypePromoteAdmin, bobID[:])
		removeBob := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeRemoveUser, bobID[:])
		confirmRemoveAlice := bnc01Confirmation(alice, removeBob.ID, groupID)

		// Bob backdates demoting Me and removing himself to make confirmed removeBob look like a no-op.
		u1 := bnc01BuildUG(bob, bobID, groupID, base+50, updateGroupTypeDemoteAdmin, meID[:])
		u2 := bnc01BuildUG(bob, bobID, groupID, base+51, updateGroupTypeRemoveUser, bobID[:])

		alice.handleUpdateGroup(me.currentDeviceID(), restrictUsers.getPayload(), false)
		alice.handleUpdateGroup(me.currentDeviceID(), promoteBob.getPayload(), false)
		alice.handleUpdateGroup(me.currentDeviceID(), removeBob.getPayload(), false)
		alice.handleConfirmation(alice.currentDeviceID(), confirmRemoveAlice.getPayload(), false)
		alice.handleUpdateGroup(bob.currentDeviceID(), u2.getPayload(), false)
		alice.handleUpdateGroup(bob.currentDeviceID(), u1.getPayload(), false)

		liveState, err := alice.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, liveState.isAdmin(meID), "Me must remain an admin")
		assert.False(t, liveState.isMember(bobID), "Bob must remain removed")

		assert.NoError(t, alice.reloadGroupConsensus(groupID))
		reloadedState, err := alice.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, liveState.equals(reloadedState))
	})
}

func TestConfirmedUpdateBeatsBackdatedElectorateShrinkage(t *testing.T) {
	t.Run("two_frame_demotion_and_confirmer_removal", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, aliceID, bobID := me.currentUserID(), alice.currentUserID(), bob.currentUserID()
		base := time.Now().Unix() + 10

		promoteBob := bnc01BuildUG(me, meID, groupID, base+10, updateGroupTypePromoteAdmin, bobID[:])
		demoteBob := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeDemoteAdmin, bobID[:])
		confirmAlice := bnc01Confirmation(alice, demoteBob.ID, groupID)

		// Bob backdates RemoveUser(Alice)@50 and DemoteAdmin(Me)@51 to shrink the electorate to {Me, Bob}.
		// Deliver both frames before writeGroupConsensus auto-confirms u1 (as in a catch-up or reverse live order).
		u1 := bnc01BuildUG(bob, bobID, groupID, base+50, updateGroupTypeRemoveUser, aliceID[:])
		u2 := bnc01BuildUG(bob, bobID, groupID, base+51, updateGroupTypeDemoteAdmin, meID[:])

		for _, eng := range []*Bounce{me, alice} {
			eng.handleUpdateGroup(me.currentDeviceID(), promoteBob.getPayload(), false)
			eng.handleUpdateGroup(me.currentDeviceID(), demoteBob.getPayload(), false)
			eng.handleConfirmation(alice.currentDeviceID(), confirmAlice.getPayload(), false)
			cu := catchUp{
				Frames: []frame{
					{ID: u1.ID, Type: typeUpdateGroup, Payload: u1.getPayload()},
					{ID: u2.ID, Type: typeUpdateGroup, Payload: u2.getPayload()},
				},
			}
			eng.handleCatchUp(bob.currentDeviceID(), cu.getPayload(), false)

			liveState, err := eng.currentGroupState(groupID)
			assert.NoError(t, err)
			assert.True(t, liveState.isMember(aliceID), "Alice must remain a member")
			assert.True(t, liveState.isAdmin(meID), "Me must remain an admin")
			assert.False(t, liveState.isAdmin(bobID), "Bob must stay demoted")

			assert.NoError(t, eng.reloadGroupConsensus(groupID))
			reloadedState, err := eng.currentGroupState(groupID)
			assert.NoError(t, err)
			assert.True(t, liveState.equals(reloadedState))
		}
	})

	t.Run("one_frame_author_removal_vs_demotion", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, bobID := me.currentUserID(), bob.currentUserID()
		base := time.Now().Unix() + 10

		promoteBob := bnc01BuildUG(me, meID, groupID, base+10, updateGroupTypePromoteAdmin, bobID[:])
		demoteBob := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeDemoteAdmin, bobID[:])
		confirmAlice := bnc01Confirmation(alice, demoteBob.ID, groupID)
		u1 := bnc01BuildUG(bob, bobID, groupID, base+50, updateGroupTypeRemoveUser, meID[:])

		alice.handleUpdateGroup(me.currentDeviceID(), promoteBob.getPayload(), false)
		alice.handleUpdateGroup(me.currentDeviceID(), demoteBob.getPayload(), false)
		alice.handleConfirmation(alice.currentDeviceID(), confirmAlice.getPayload(), false)
		alice.handleUpdateGroup(bob.currentDeviceID(), u1.getPayload(), false)

		liveState, err := alice.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, liveState.isMember(meID), "Me must remain a member")
		assert.True(t, liveState.isAdmin(meID), "Me must remain an admin")
		assert.False(t, liveState.isAdmin(bobID), "Bob must stay demoted")

		assert.NoError(t, alice.reloadGroupConsensus(groupID))
		reloadedState, err := alice.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, liveState.equals(reloadedState))
	})

	t.Run("one_frame_author_removal_vs_removal", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, bobID := me.currentUserID(), bob.currentUserID()
		base := time.Now().Unix() + 10

		promoteBob := bnc01BuildUG(me, meID, groupID, base+10, updateGroupTypePromoteAdmin, bobID[:])
		removeBob := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeRemoveUser, bobID[:])
		confirmAlice := bnc01Confirmation(alice, removeBob.ID, groupID)
		u1 := bnc01BuildUG(bob, bobID, groupID, base+50, updateGroupTypeRemoveUser, meID[:])

		alice.handleUpdateGroup(me.currentDeviceID(), promoteBob.getPayload(), false)
		alice.handleUpdateGroup(me.currentDeviceID(), removeBob.getPayload(), false)
		alice.handleConfirmation(alice.currentDeviceID(), confirmAlice.getPayload(), false)
		alice.handleUpdateGroup(bob.currentDeviceID(), u1.getPayload(), false)

		liveState, err := alice.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, liveState.isMember(meID), "Me must remain a member")
		assert.True(t, liveState.isAdmin(meID), "Me must remain an admin")
		assert.False(t, liveState.isMember(bobID), "Bob must stay removed")

		assert.NoError(t, alice.reloadGroupConsensus(groupID))
		reloadedState, err := alice.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, liveState.equals(reloadedState))
	})

	t.Run("unconfirmed_creator_update_cannot_evict_accept", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, aliceID, bobID := me.currentUserID(), alice.currentUserID(), bob.currentUserID()
		base := time.Now().Unix() + 10

		// Promote Alice, then Alice removes Me (unconfirmed: 1/3). Me then sends an unconfirmed update (0 confirmations).
		// Walking backwards must NEVER shrink the electorate past Accept(Alice)/Accept(Bob) down to solo creator [Me].
		promoteAlice := bnc01BuildUG(me, meID, groupID, base+10, updateGroupTypePromoteAdmin, aliceID[:])
		removeMe := bnc01BuildUG(alice, aliceID, groupID, base+20, updateGroupTypeRemoveUser, meID[:])
		unconfirmedRename := bnc01BuildUG(me, meID, groupID, base+30, updateGroupTypeChangeName, []byte("Solo Takeover"))

		alice.handleUpdateGroup(me.currentDeviceID(), promoteAlice.getPayload(), false)
		alice.handleUpdateGroup(alice.currentDeviceID(), removeMe.getPayload(), false)
		alice.handleUpdateGroup(me.currentDeviceID(), unconfirmedRename.getPayload(), false)

		gs, err := alice.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, gs.isMember(aliceID), "Alice's membership must never be evicted by an unconfirmed creator update")
		assert.True(t, gs.isMember(bobID), "Bob's membership must never be evicted by an unconfirmed creator update")
		assert.False(t, gs.isMember(meID), "unconfirmed creator update must not overturn removal")
		assert.NotEqual(t, "Solo Takeover", gs.name)
	})
}

func TestPartialReloadMatchesFullReplayAcrossDeliveryPermutations(t *testing.T) {
	perms := [][3]int{
		{0, 1, 2},
		{0, 2, 1},
		{1, 0, 2},
		{1, 2, 0},
		{2, 0, 1},
		{2, 1, 0},
	}

	// Fixed-frame-set property test: across all 6 delivery permutations of {U, N, U'} (delivered without
	// intervening auto-confirmations so the persisted frame set is identical), live partial reload must
	// match cold full replay AND all 6 permutations must converge on the exact same state.
	var canonicalRetention int64
	var canonicalName string
	var canonicalHistoryLen int

	for pIdx, perm := range perms {
		t.Run(fmt.Sprintf("fixed_set_perm_%d_%v", pIdx, perm), func(t *testing.T) {
			me, alice, bob, groupID := createUsersAndGroups(t)
			me.networkOffline()
			alice.networkOffline()
			bob.networkOffline()

			meID, aliceID, bobID := me.currentUserID(), alice.currentUserID(), bob.currentUserID()
			base := time.Now().Unix() + 10

			// U: admin restricts edits at t=100 (unconfirmed).
			// N: non-admin Bob changes retention to 60 at t=150 (unconfirmed).
			// U': non-admin Alice renames group at t=200 (confirmed by Alice + Bob = 2/3 > 50%).
			u := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeChangeGroupEditsPermission, []byte{permissionRestricted})
			retData := make([]byte, 8)
			binary.BigEndian.PutUint64(retData, 60)
			n := bnc01BuildUG(bob, bobID, groupID, base+150, updateGroupTypeChangeRetention, retData)
			uPrime := bnc01BuildUG(alice, aliceID, groupID, base+200, updateGroupTypeChangeName, []byte("Confirmed Name"))
			uPrimeConfirmBob := bnc01Confirmation(bob, uPrime.ID, groupID)

			type step struct {
				peer    ID
				ug      *updateGroup
				confirm *confirmation
			}
			steps := [3]step{
				{peer: me.currentDeviceID(), ug: u},
				{peer: bob.currentDeviceID(), ug: n},
				{peer: alice.currentDeviceID(), ug: uPrime, confirm: uPrimeConfirmBob},
			}

			for _, idx := range perm {
				s := steps[idx]
				me.handleUpdateGroup(s.peer, s.ug.getPayload(), true)
				assert.NoError(t, me.reloadGroupConsensusSince(groupID, s.ug.Timestamp))
				if s.confirm != nil {
					me.handleConfirmation(bob.currentDeviceID(), s.confirm.getPayload(), true)
					assert.NoError(t, me.reloadGroupConsensusSince(groupID, s.ug.Timestamp))
				}
			}
			assert.NoError(t, me.writeGroupConsensus(groupID))

			liveState, err := me.currentGroupState(groupID)
			assert.NoError(t, err)
			liveStack, err := me.currentGroupStack(groupID)
			assert.NoError(t, err)
			me.consensusStore.Lock()
			liveLen := len(liveStack.history)
			me.consensusStore.Unlock()

			// Drop the in-memory stack and rebuild from scratch (simulating restart).
			me.consensusStore.Lock()
			delete(me.consensusStore.groups, groupID)
			me.consensusStore.Unlock()
			assert.NoError(t, me.reloadGroupConsensus(groupID))

			reloadedState, err := me.currentGroupState(groupID)
			assert.NoError(t, err)
			reloadedStack, err := me.currentGroupStack(groupID)
			assert.NoError(t, err)
			me.consensusStore.Lock()
			reloadedLen := len(reloadedStack.history)
			me.consensusStore.Unlock()

			assert.True(t, liveState.equals(reloadedState), "live partial-reload state must equal full cold replay")
			assert.Equal(t, reloadedLen, liveLen, "live canonical stack depth must match full cold replay")

			var g group
			assert.NoError(t, me.database.First(&g, "id = ?", groupID).Error)
			assert.Equal(t, reloadedState.retention, g.Retention, "persisted group retention must match full replay")
			assert.Equal(t, reloadedState.name, g.Name, "persisted group name must match full replay")

			if pIdx == 0 {
				canonicalRetention = reloadedState.retention
				canonicalName = reloadedState.name
				canonicalHistoryLen = reloadedLen
			} else {
				assert.Equal(t, canonicalRetention, reloadedState.retention, "all permutations must converge on the same retention")
				assert.Equal(t, canonicalName, reloadedState.name, "all permutations must converge on the same name")
				assert.Equal(t, canonicalHistoryLen, reloadedLen, "all permutations must converge on the same stack depth")
			}
		})
	}

	// Live delivery test of the exact SA2-34 order (U, U', N) through handleUpdateGroup(..., false):
	// live state and persisted group row must match cold reload (retention = 0, not 60).
	t.Run("live_delivery_U_Uprime_N_matches_cold_reload", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, aliceID, bobID := me.currentUserID(), alice.currentUserID(), bob.currentUserID()
		base := time.Now().Unix() + 10

		u := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeChangeGroupEditsPermission, []byte{permissionRestricted})
		retData := make([]byte, 8)
		binary.BigEndian.PutUint64(retData, 60)
		n := bnc01BuildUG(bob, bobID, groupID, base+150, updateGroupTypeChangeRetention, retData)
		uPrime := bnc01BuildUG(alice, aliceID, groupID, base+200, updateGroupTypeChangeName, []byte("Confirmed Name"))
		uPrimeConfirmBob := bnc01Confirmation(bob, uPrime.ID, groupID)

		me.handleUpdateGroup(me.currentDeviceID(), u.getPayload(), false)
		me.handleUpdateGroup(alice.currentDeviceID(), uPrime.getPayload(), false)
		me.handleConfirmation(bob.currentDeviceID(), uPrimeConfirmBob.getPayload(), false)
		me.handleUpdateGroup(bob.currentDeviceID(), n.getPayload(), false)

		liveState, err := me.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.Equal(t, int64(0), liveState.retention, "live partial reload must not keep a post-eviction prefix that admits N")

		me.consensusStore.Lock()
		delete(me.consensusStore.groups, groupID)
		me.consensusStore.Unlock()
		assert.NoError(t, me.reloadGroupConsensus(groupID))
		reloadedState, err := me.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, liveState.equals(reloadedState))
	})

	// Confirmations minted locally by writeGroupConsensus must be reflected in the in-memory stack so a
	// subsequent partial reload at a later timestamp matches a full cold reload from the database.
	t.Run("auto_confirmation_synced_into_live_stack", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, aliceID, bobID := me.currentUserID(), alice.currentUserID(), bob.currentUserID()
		base := time.Now().Unix() + 10

		promoteBob := bnc01BuildUG(me, meID, groupID, base+10, updateGroupTypePromoteAdmin, bobID[:])
		demoteBob := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeDemoteAdmin, bobID[:])
		confirmAlice := bnc01Confirmation(alice, demoteBob.ID, groupID)
		u1 := bnc01BuildUG(bob, bobID, groupID, base+50, updateGroupTypeRemoveUser, aliceID[:])
		u2 := bnc01BuildUG(bob, bobID, groupID, base+51, updateGroupTypeDemoteAdmin, meID[:])

		me.handleUpdateGroup(me.currentDeviceID(), promoteBob.getPayload(), false)
		me.handleUpdateGroup(me.currentDeviceID(), demoteBob.getPayload(), false)
		me.handleConfirmation(alice.currentDeviceID(), confirmAlice.getPayload(), false)
		me.handleUpdateGroup(bob.currentDeviceID(), u1.getPayload(), false)
		me.handleUpdateGroup(bob.currentDeviceID(), u2.getPayload(), false)

		liveState, err := me.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.NoError(t, me.reloadGroupConsensus(groupID))
		reloadedState, err := me.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, liveState.equals(reloadedState), "live state after local auto-confirmation must equal cold reload")
	})
}

func TestBackdatedDeviceRevokeCannotDeleteGroupOrVoidConfirmedUpdates(t *testing.T) {
	t.Run("backdated_creator_revoke_preserves_group", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meDev, ok := me.getDeviceByID(me.currentDeviceID())
		assert.True(t, ok)

		// Single-device creator revokes its own creating device with backdated Timestamp=1.
		emptyKeep, err := msgpack.Marshal([]ID{})
		assert.NoError(t, err)
		revokeSelf := updateDevice{
			Nonce:     newNonce(),
			Target:    meDev.ID,
			Type:      updateDeviceTypeRevoke,
			Data:      emptyKeep,
			Timestamp: 1,
		}
		revokeSelf.Signer = me.currentDeviceID()
		revokeSelf.ID = revokeSelf.generateID()
		payload, err := msgpack.Marshal(&revokeSelf)
		assert.NoError(t, err)
		sc := me.createSignedContainer(typeUpdateDevice, payload)
		revokeSelf.OriginalPayload = payload
		revokeSelf.Signature = sc.Signature
		revokeSelf.Signer = sc.Signer

		alice.handleUpdateDevice(me.currentDeviceID(), revokeSelf.getPayload(), false)
		bob.handleUpdateDevice(me.currentDeviceID(), revokeSelf.getPayload(), false)

		for _, eng := range []*Bounce{alice, bob} {
			var groupCount int64
			assert.NoError(t, eng.database.Model(&group{}).Where("id = ?", groupID).Count(&groupCount).Error)
			assert.Equal(t, int64(1), groupCount, "backdated revoke of creator device must not delete the group")

			// Cold reload must also succeed cleanly.
			eng.consensusStore.Lock()
			delete(eng.consensusStore.groups, groupID)
			eng.consensusStore.Unlock()
			assert.NoError(t, eng.reloadGroupConsensus(groupID))
			gs, err := eng.currentGroupState(groupID)
			assert.NoError(t, err)
			assert.True(t, gs.isMember(alice.currentUserID()))
			assert.True(t, gs.isMember(bob.currentUserID()))
		}

		// A brand-new group creation signed by an already-revoked device must still be rejected from
		// that revoked device or an unknown peer, while an honest peer sharing an existing group is accepted.
		newGC := me.createGroupCreation(NewGroup{Name: "Post Revoke Bait"})
		unknownPeer := bnc01NewOnion()
		br, broadcast := alice.handleGroupCreation(unknownPeer.id(), newGC.getPayload(), false)
		assert.True(t, br == nil && !broadcast, "new group creation signed by revoked device from unknown peer must be rejected")
		var baitCount int64
		assert.NoError(t, alice.database.Model(&groupCreation{}).Where("id = ?", newGC.ID).Count(&baitCount).Error)
		assert.Equal(t, int64(0), baitCount)
	})

	t.Run("backdated_revoke_pins_confirmed_updates_and_converges_lagging_peer", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, aliceID := me.currentUserID(), alice.currentUserID()
		now := time.Now().Unix()

		// Introduce a second device M2 for Me and register it on Me, Alice, and Bob.
		m2Key := bnc01NewOnion()
		m2 := introducedByBounce(meID, me, m2Key, now-300)
		for _, eng := range []*Bounce{me, alice, bob} {
			_, accepted := eng.handleDevice(me.currentDeviceID(), m2.getPayload(), false)
			assert.True(t, accepted)
		}

		// M2 promotes Alice at t=now+10 (majority-confirmed by Alice + Bob + Me), and M2 also signs an
		// unconfirmed rename at t=now+15. Alice then removes Me at t=now+20 (confirmed by Alice + Bob).
		promoteAlice := &updateGroup{
			Nonce:     newNonce(),
			Actor:     meID,
			Target:    groupID,
			Timestamp: now + 10,
			Type:      updateGroupTypePromoteAdmin,
			Data:      aliceID[:],
		}
		promoteWire := bnc01OnionFrame(m2Key, promoteAlice)
		confirmPromoteAlice := bnc01Confirmation(alice, promoteAlice.ID, groupID)
		confirmPromoteBob := bnc01Confirmation(bob, promoteAlice.ID, groupID)

		unconfirmedRename := &updateGroup{
			Nonce:     newNonce(),
			Actor:     meID,
			Target:    groupID,
			Timestamp: now + 15,
			Type:      updateGroupTypeChangeName,
			Data:      []byte("Unconfirmed Post Revoke"),
		}
		unconfirmedWire := bnc01OnionFrame(m2Key, unconfirmedRename)

		removeMe := bnc01BuildUG(alice, aliceID, groupID, now+20, updateGroupTypeRemoveUser, meID[:])
		confirmRemoveBob := bnc01Confirmation(bob, removeMe.ID, groupID)

		// Alice sees the normal timeline (confirmed promoteAlice + removeMe) BEFORE the backdated revoke.
		alice.handleUpdateGroup(m2Key.id(), promoteWire, false)
		alice.handleConfirmation(alice.currentDeviceID(), confirmPromoteAlice.getPayload(), false)
		alice.handleConfirmation(bob.currentDeviceID(), confirmPromoteBob.getPayload(), false)
		alice.handleUpdateGroup(alice.currentDeviceID(), removeMe.getPayload(), false)
		alice.handleConfirmation(bob.currentDeviceID(), confirmRemoveBob.getPayload(), false)

		// Now Me revokes M2 with backdated Timestamp=1.
		emptyKeep, err := msgpack.Marshal([]ID{})
		assert.NoError(t, err)
		revokeM2 := updateDevice{
			Nonce:     newNonce(),
			Target:    m2.ID,
			Type:      updateDeviceTypeRevoke,
			Data:      emptyKeep,
			Timestamp: 1,
		}
		revokeM2.Signer = me.currentDeviceID()
		revokeM2.ID = revokeM2.generateID()
		revPayload, err := msgpack.Marshal(&revokeM2)
		assert.NoError(t, err)
		sc := me.createSignedContainer(typeUpdateDevice, revPayload)
		revokeM2.OriginalPayload = revPayload
		revokeM2.Signature = sc.Signature
		revokeM2.Signer = sc.Signer

		// Alice processes the backdated revoke AFTER already having the confirmed updates, and then
		// receives an unconfirmed post-revocation rename (which must NOT be applied).
		alice.handleUpdateDevice(me.currentDeviceID(), revokeM2.getPayload(), false)
		alice.handleUpdateGroup(bob.currentDeviceID(), unconfirmedWire, false)

		aliceState, err := alice.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, aliceState.isAdmin(aliceID), "confirmed promotion must stay pinned despite backdated revoke")
		assert.False(t, aliceState.isMember(meID), "removal by confirmed admin must stay applied")
		assert.NotEqual(t, "Unconfirmed Post Revoke", aliceState.name, "unconfirmed post-revocation update must still be dropped")

		// Lagging peer Bob receives the backdated revoke FIRST, then catches up from Alice.
		bob.handleUpdateDevice(me.currentDeviceID(), revokeM2.getPayload(), false)
		cu := catchUp{
			Frames: []frame{
				{ID: promoteAlice.ID, Type: typeUpdateGroup, Payload: promoteWire},
				{ID: unconfirmedRename.ID, Type: typeUpdateGroup, Payload: unconfirmedWire},
				{ID: removeMe.ID, Type: typeUpdateGroup, Payload: removeMe.getPayload()},
				{ID: confirmPromoteAlice.ID, Type: typeConfirmation, Payload: confirmPromoteAlice.getPayload()},
				{ID: confirmPromoteBob.ID, Type: typeConfirmation, Payload: confirmPromoteBob.getPayload()},
				{ID: confirmRemoveBob.ID, Type: typeConfirmation, Payload: confirmRemoveBob.getPayload()},
			},
		}
		bob.handleCatchUp(alice.currentDeviceID(), cu.getPayload(), false)

		bobState, err := bob.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, bobState.isAdmin(aliceID), "lagging peer must pin confirmed promotion after catching up")
		assert.False(t, bobState.isMember(meID), "lagging peer must converge with Alice on Me's removal")
		assert.NotEqual(t, "Unconfirmed Post Revoke", bobState.name, "lagging peer must still drop unconfirmed post-revocation update")
		assert.True(t, aliceState.equals(bobState), "online and lagging peers must converge identically")
	})
}

func TestRestoredInviteeGetsUserRowAndProjectionSucceeds(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)
	me.networkOffline()
	alice.networkOffline()
	bob.networkOffline()

	sock := newBounceUser("Sock")
	t.Cleanup(sock.Shutdown)
	sock.networkOffline()

	meID, aliceID, sockID := me.currentUserID(), alice.currentUserID(), sock.currentUserID()
	sockBytes := bnc01MarshalUser(sock)

	base := time.Now().Unix() + 10

	// Alice builds Invite(Sock) + Accept(Sock) + Remove(Sock) and delivers all three to Bob in one catch-up.
	// Invite(Sock) gets marked applied while Sock is absent from finalState, so Bob stores no users row for Sock.
	inviteSock := bnc01BuildUG(alice, aliceID, groupID, base+10, updateGroupTypeInviteUser, sockBytes)
	acceptSock := bnc01BuildUG(sock, sockID, groupID, base+11, updateGroupTypeRespondToInvite, []byte{acceptInvite})
	removeSock := bnc01BuildUG(alice, aliceID, groupID, base+12, updateGroupTypeRemoveUser, sockID[:])

	cu1 := catchUp{
		Frames: []frame{
			{ID: inviteSock.ID, Type: typeUpdateGroup, Payload: inviteSock.getPayload()},
			{ID: acceptSock.ID, Type: typeUpdateGroup, Payload: acceptSock.getPayload()},
			{ID: removeSock.ID, Type: typeUpdateGroup, Payload: removeSock.getPayload()},
		},
	}
	bob.handleCatchUp(alice.currentDeviceID(), cu1.getPayload(), false)

	var appliedInvite updateGroup
	assert.NoError(t, bob.database.First(&appliedInvite, "id = ?", inviteSock.ID).Error)
	assert.True(t, appliedInvite.Applied, "invite should be marked applied after the initial catch-up")
	var sockCountBefore int64
	assert.NoError(t, bob.database.Model(&user{}).Where("id = ?", sockID).Count(&sockCountBefore).Error)
	assert.Equal(t, int64(0), sockCountBefore, "Sock should not have a users row yet while removed in finalState")

	// Sock authors a rename confirmed by Me and Alice (3/4 > 50%), which evicts Alice's unconfirmed Remove(Sock)
	// and restores Sock as a canonical member without a second invite frame. Me also promotes Alice afterward.
	sockRename := bnc01BuildUG(sock, sockID, groupID, base+14, updateGroupTypeChangeName, []byte("Sock Restored"))
	confirmMe := bnc01Confirmation(me, sockRename.ID, groupID)
	confirmAlice := bnc01Confirmation(alice, sockRename.ID, groupID)
	promoteAlice := bnc01BuildUG(me, meID, groupID, base+20, updateGroupTypePromoteAdmin, aliceID[:])

	cu2 := catchUp{
		Frames: []frame{
			{ID: sockRename.ID, Type: typeUpdateGroup, Payload: sockRename.getPayload()},
			{ID: confirmMe.ID, Type: typeConfirmation, Payload: confirmMe.getPayload()},
			{ID: confirmAlice.ID, Type: typeConfirmation, Payload: confirmAlice.getPayload()},
			{ID: promoteAlice.ID, Type: typeUpdateGroup, Payload: promoteAlice.getPayload()},
		},
	}
	bob.handleCatchUp(me.currentDeviceID(), cu2.getPayload(), false)

	// Bob's projection must succeed, create Sock's user/device rows, and update group_users and admins cleanly.
	assert.NoError(t, bob.writeGroupConsensus(groupID))

	var sockCountAfter int64
	assert.NoError(t, bob.database.Model(&user{}).Where("id = ?", sockID).Count(&sockCountAfter).Error)
	assert.Equal(t, int64(1), sockCountAfter, "restored invitee must receive a users row even when the invite was already applied")

	_, sockDevFound := bob.getDeviceByID(sock.currentDeviceID())
	assert.True(t, sockDevFound, "restored invitee's device row must be created")
	assert.True(t, bob.userIsInGroup(groupID, sockID), "restored invitee must be projected into group_users")
	assert.True(t, bob.isGroupAdmin(groupID, aliceID), "subsequent admin projection must not be aborted by missing user row")

	var g group
	assert.NoError(t, bob.database.First(&g, "id = ?", groupID).Error)
	assert.Equal(t, "Sock Restored", g.Name)
}

func TestDepartedOrDeletedGroupCannotBeRestoredByReplay(t *testing.T) {
	quickReferenceRetries(t)

	snapshotGroupFrames := func(t *testing.T, src *Bounce, groupID ID) []frame {
		t.Helper()
		var gc groupCreation
		assert.NoError(t, src.database.First(&gc, "id = ?", groupID).Error)
		var ugs []updateGroup
		assert.NoError(t, src.database.Where("target = ? AND custom_scope = ?", groupID, NilID).Order("timestamp asc, id").Find(&ugs).Error)
		var gms []groupMessage
		assert.NoError(t, src.database.Where("destination = ?", groupID).Order("written_at asc, id").Find(&gms).Error)

		frames := make([]frame, 0, 1+len(ugs)+len(gms))
		frames = append(frames, frame{ID: gc.ID, Type: typeGroupCreation, Payload: gc.getPayload()})
		for _, ug := range ugs {
			frames = append(frames, frame{ID: ug.ID, Type: typeUpdateGroup, Payload: ug.getPayload()})
		}
		for _, gm := range gms {
			frames = append(frames, frame{ID: gm.ID, Type: typeGroupMessage, Payload: gm.getPayload()})
		}
		return frames
	}

	t.Run("leave_replayed_after_acks_and_reinvite_still_works", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)

		// Send two messages and wait for all members to hold them.
		assert.NoError(t, me.sendGroupMessage(groupID, "hello 1", nil, NilID))
		assert.NoError(t, alice.sendGroupMessage(groupID, "hello 2", nil, NilID))

		var gm1, gm2 groupMessage
		assert.NoError(t, me.database.Where("destination = ? AND text = ?", groupID, "hello 1").First(&gm1).Error)
		assert.NoError(t, alice.database.Where("destination = ? AND text = ?", groupID, "hello 2").First(&gm2).Error)

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var bobMsgs, aliceMsgs int64
			bob.database.Model(&groupMessage{}).Where("id IN ?", []ID{gm1.ID, gm2.ID}).Count(&bobMsgs)
			alice.database.Model(&groupMessage{}).Where("id IN ?", []ID{gm1.ID, gm2.ID}).Count(&aliceMsgs)
			if bobMsgs == 2 && aliceMsgs == 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Snapshot the pre-departure group frames on Alice before Bob leaves.
		preLeaveFrames := snapshotGroupFrames(t, alice, groupID)

		// Advance past the invite/accept second so the departure orders strictly after them on replay.
		waitForTheNextSecond(t)

		// Bob leaves the group; wait until all peers ack and Bob's custom-scoped leave row is deleted.
		assert.NoError(t, bob.removeUserFromGroup(groupID, bob.currentUserID()))
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var gCount, ugCount int64
			bob.database.Model(&group{}).Where("id = ?", groupID).Count(&gCount)
			bob.database.Model(&updateGroup{}).Where("target = ?", groupID).Count(&ugCount)
			meState, meErr := me.currentGroupState(groupID)
			aliceState, aliceErr := alice.currentGroupState(groupID)
			if gCount == 0 && ugCount == 0 && meErr == nil && !meState.isMember(bob.currentUserID()) && aliceErr == nil && !aliceState.isMember(bob.currentUserID()) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		var bobUGsBefore int64
		assert.NoError(t, bob.database.Model(&updateGroup{}).Where("target = ?", groupID).Count(&bobUGsBefore).Error)
		assert.Equal(t, int64(0), bobUGsBefore, "Bob's custom-scoped leave update should be deleted once acked")

		// Replay 1: Alice replays the pre-departure creation, invite, accept, and messages via catch-up.
		replay := catchUp{Frames: preLeaveFrames}
		bob.handleCatchUp(alice.currentDeviceID(), replay.getPayload(), false)

		// Replay 2: Unknown device replays the same pre-departure frames.
		stranger := bnc01NewOnion()
		bob.handleCatchUp(stranger.id(), replay.getPayload(), false)

		var gCount, gcCount, ugCount, gmCount int64
		assert.NoError(t, bob.database.Model(&group{}).Where("id = ?", groupID).Count(&gCount).Error)
		assert.NoError(t, bob.database.Model(&groupCreation{}).Where("id = ?", groupID).Count(&gcCount).Error)
		assert.NoError(t, bob.database.Model(&updateGroup{}).Where("target = ?", groupID).Count(&ugCount).Error)
		assert.NoError(t, bob.database.Model(&groupMessage{}).Where("destination = ?", groupID).Count(&gmCount).Error)
		assert.Equal(t, int64(0), gCount, "replaying pre-leave frames must not restore the group")
		assert.Equal(t, int64(0), gcCount, "replaying pre-leave frames must not leave group_creations behind")
		assert.Equal(t, int64(0), ugCount, "replaying pre-leave frames must not leave update_groups behind")
		assert.Equal(t, int64(0), gmCount, "replaying pre-leave frames must not restore deleted group messages")

		// Replay 3: Partial replay omitting Bob's Accept (only gc + old Invite(Bob)) must also be rejected
		// and must NOT clear the tombstone (a follow-up full replay must still be rejected).
		var partialFrames []frame
		for _, f := range preLeaveFrames {
			if f.Type == typeGroupCreation {
				partialFrames = append(partialFrames, f)
			} else if f.Type == typeUpdateGroup {
				var sc signedContainer
				assert.NoError(t, msgpack.Unmarshal(f.Payload, &sc))
				var ug updateGroup
				assert.NoError(t, msgpack.Unmarshal(sc.Payload, &ug))
				if ug.Type == updateGroupTypeInviteUser {
					partialFrames = append(partialFrames, f)
				}
			}
		}
		bob.handleCatchUp(alice.currentDeviceID(), (&catchUp{Frames: partialFrames}).getPayload(), false)
		assert.NoError(t, bob.database.Model(&group{}).Where("id = ?", groupID).Count(&gCount).Error)
		assert.Equal(t, int64(0), gCount, "stale pre-leave invite replay must not restore a zombie invite")
		bob.handleCatchUp(alice.currentDeviceID(), replay.getPayload(), false)
		assert.NoError(t, bob.database.Model(&group{}).Where("id = ?", groupID).Count(&gCount).Error)
		assert.Equal(t, int64(0), gCount, "stale pre-leave invite replay must not clear the departure tombstone")

		// Genuine re-invite with a strictly later timestamp must still succeed.
		waitForTheNextSecond(t)
		assert.NoError(t, me.inviteUserToGroup(groupID, bob.currentUserID()))
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			gs, gsErr := bob.currentGroupState(groupID)
			if gsErr == nil && gs.isInvited(bob.currentUserID()) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		bobState, err := bob.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, bobState.isInvited(bob.currentUserID()), "genuine re-invite after leaving must still work")
	})

	t.Run("admin_delete_replayed_does_not_resurrect_or_spread", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)

		assert.NoError(t, me.sendGroupMessage(groupID, "secret 1", nil, NilID))
		assert.NoError(t, alice.sendGroupMessage(groupID, "secret 2", nil, NilID))

		var gm1, gm2 groupMessage
		assert.NoError(t, me.database.Where("destination = ? AND text = ?", groupID, "secret 1").First(&gm1).Error)
		assert.NoError(t, alice.database.Where("destination = ? AND text = ?", groupID, "secret 2").First(&gm2).Error)

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var bobMsgs, aliceMsgs int64
			bob.database.Model(&groupMessage{}).Where("id IN ?", []ID{gm1.ID, gm2.ID}).Count(&bobMsgs)
			alice.database.Model(&groupMessage{}).Where("id IN ?", []ID{gm1.ID, gm2.ID}).Count(&aliceMsgs)
			if bobMsgs == 2 && aliceMsgs == 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		preDeleteFrames := snapshotGroupFrames(t, alice, groupID)

		// Advance past the invite/accept second so the deletion orders strictly after them on replay.
		waitForTheNextSecond(t)

		// Admin deletes the group; wait until all three devices have 0 rows for the group.
		assert.NoError(t, me.deleteGroup(groupID))
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			allCleared := true
			for _, eng := range []*Bounce{me, alice, bob} {
				var gCount, ugCount int64
				eng.database.Model(&group{}).Where("id = ?", groupID).Count(&gCount)
				eng.database.Model(&updateGroup{}).Where("target = ?", groupID).Count(&ugCount)
				if gCount != 0 || ugCount != 0 {
					allCleared = false
					break
				}
			}
			if allCleared {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Attacker replays pre-delete frames into Bob while Bob is connected to Me.
		bob.handleCatchUp(alice.currentDeviceID(), (&catchUp{Frames: preDeleteFrames}).getPayload(), false)
		time.Sleep(200 * time.Millisecond)

		for _, eng := range []*Bounce{bob, me} {
			var gCount, gcCount, gmCount int64
			assert.NoError(t, eng.database.Model(&group{}).Where("id = ?", groupID).Count(&gCount).Error)
			assert.NoError(t, eng.database.Model(&groupCreation{}).Where("id = ?", groupID).Count(&gcCount).Error)
			assert.NoError(t, eng.database.Model(&groupMessage{}).Where("destination = ?", groupID).Count(&gmCount).Error)
			assert.Equal(t, int64(0), gCount, "replaying a deleted group must not restore it on Bob or spread back to Me")
			assert.Equal(t, int64(0), gcCount)
			assert.Equal(t, int64(0), gmCount)
		}
	})
}

func TestPrematureRemovalFromDemotedOrRemovedActorSelfHeals(t *testing.T) {
	quickReferenceRetries(t)

	runVariant := func(t *testing.T, restricted bool) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		aliceID, bobID := alice.currentUserID(), bob.currentUserID()

		if restricted {
			assert.NoError(t, me.restrictUserManagement(groupID))
			assert.NoError(t, me.promoteGroupAdmin(groupID, aliceID))
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				aliceState, err1 := alice.currentGroupState(groupID)
				bobState, err2 := bob.currentGroupState(groupID)
				if err1 == nil && err2 == nil && aliceState.userManagementRestricted && aliceState.isAdmin(aliceID) && bobState.userManagementRestricted && bobState.isAdmin(aliceID) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}

		assert.NoError(t, me.sendGroupMessage(groupID, "before split", nil, NilID))
		var gm1 groupMessage
		assert.NoError(t, me.database.Where("destination = ? AND text = ?", groupID, "before split").First(&gm1).Error)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			var bobCount int64
			bob.database.Model(&groupMessage{}).Where("id = ?", gm1.ID).Count(&bobCount)
			if bobCount == 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Take everyone offline to simulate Bob being partitioned while Me revokes Alice's permission.
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		if restricted {
			// Ensure DemoteAdmin sorts strictly after PromoteAdmin even within the same second.
			demoteAlice := bnc01BuildUG(me, me.currentUserID(), groupID, time.Now().Unix()+2, updateGroupTypeDemoteAdmin, aliceID[:])
			me.handleUpdateGroup(me.currentDeviceID(), demoteAlice.getPayload(), false)
			meState, err := me.currentGroupState(groupID)
			assert.NoError(t, err)
			assert.False(t, meState.isAdmin(aliceID), "Me must demote Alice")
		} else {
			assert.NoError(t, me.removeUserFromGroup(groupID, aliceID))
		}

		// Attacker Alice signs RemoveUser(Bob) with a timestamp AFTER her demotion/removal and delivers
		// it directly to Bob before Bob catches up on the demotion/removal.
		prematureRemove := bnc01BuildUG(alice, aliceID, groupID, time.Now().Unix()+5, updateGroupTypeRemoveUser, bobID[:])
		bob.handleUpdateGroup(alice.currentDeviceID(), prematureRemove.getPayload(), false)

		var bobGroupBefore int64
		assert.NoError(t, bob.database.Model(&group{}).Where("id = ?", groupID).Count(&bobGroupBefore).Error)
		assert.Equal(t, int64(0), bobGroupBefore, "Bob should provisionally delete the group before learning of Alice's demotion/removal")

		// Bring Me and Bob back online and wait for their connection to come up before Me receives the
		// rejected premature removal and automatically re-offers the group via writeGroupConsensus.
		me.networkOnline()
		bob.networkOnline()
		me.auditPeers()
		bob.auditPeers()
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if me.getRemoteDevice(bob.currentDeviceID()).connectedSockets() > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		assert.True(t, me.getRemoteDevice(bob.currentDeviceID()).connectedSockets() > 0, "Me and Bob should reconnect")

		me.handleUpdateGroup(bob.currentDeviceID(), prematureRemove.getPayload(), false)

		// Wait for Bob to heal: group row, membership, and pre-split message must all be restored.
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var gCount, msgCount int64
			bob.database.Model(&group{}).Where("id = ?", groupID).Count(&gCount)
			bob.database.Model(&groupMessage{}).Where("id = ?", gm1.ID).Count(&msgCount)
			if gCount == 1 && msgCount == 1 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}

		var bobGroupAfter, bobMsgAfter int64
		assert.NoError(t, bob.database.Model(&group{}).Where("id = ?", groupID).Count(&bobGroupAfter).Error)
		assert.NoError(t, bob.database.Model(&groupMessage{}).Where("id = ?", gm1.ID).Count(&bobMsgAfter).Error)
		assert.Equal(t, int64(1), bobGroupAfter, "Bob must restore the group once peers re-offer it")
		assert.Equal(t, int64(1), bobMsgAfter, "Bob must recover pre-split group messages")

		bobState, err := bob.currentGroupState(groupID)
		assert.NoError(t, err)
		assert.True(t, bobState.isMember(bobID), "Bob must be a member again after self-healing")

		// Subsequent messages from Me must reach Bob normally.
		assert.NoError(t, me.sendGroupMessage(groupID, "after heal", nil, NilID))
		var gm2 groupMessage
		assert.NoError(t, me.database.Where("destination = ? AND text = ?", groupID, "after heal").First(&gm2).Error)
		deadline = time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			var count int64
			bob.database.Model(&groupMessage{}).Where("id = ?", gm2.ID).Count(&count)
			if count == 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		var gm2Count int64
		assert.NoError(t, bob.database.Model(&groupMessage{}).Where("id = ?", gm2.ID).Count(&gm2Count).Error)
		assert.Equal(t, int64(1), gm2Count, "post-heal group messages must reach Bob")
	}

	t.Run("restricted_demoted_admin", func(t *testing.T) {
		runVariant(t, true)
	})
	t.Run("unrestricted_removed_member", func(t *testing.T) {
		runVariant(t, false)
	})
}

func TestPrematureClearHistoryFromRemovedOrDemotedActorRecoversMessages(t *testing.T) {
	quickReferenceRetries(t)

	me, alice, bob, groupID := createUsersAndGroups(t)
	aliceID := alice.currentUserID()

	// Add a 4th member Carol so Alice + Bob's local auto-confirmation of a premature clear is 2/4 (50%),
	// not a majority that would overturn Alice's earlier removal.
	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	var mu, cu user
	mb := bnc01MarshalUser(me)
	cb := bnc01MarshalUser(carol)
	assert.NoError(t, msgpack.Unmarshal(mb, &mu))
	assert.NoError(t, msgpack.Unmarshal(cb, &cu))
	seedCarriedUser(t, me, cu)
	seedCarriedUser(t, carol, mu)
	me.UserConnectionDesired(carol.currentUserID())
	carol.UserConnectionDesired(me.currentUserID())
	assert.NoError(t, me.inviteUserToGroup(groupID, carol.currentUserID()))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var gCount int64
		carol.database.Model(&group{}).Where("id = ?", groupID).Count(&gCount)
		gs, err := carol.currentGroupState(groupID)
		if gCount == 1 && err == nil && gs.isInvited(carol.currentUserID()) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Ensure AcceptInvite has a strictly later timestamp than InviteUser so it cannot sort before it.
	waitForTheNextSecond(t)
	assert.NoError(t, carol.acceptInvite(groupID))
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		meState, err1 := me.currentGroupState(groupID)
		bobState, err2 := bob.currentGroupState(groupID)
		if err1 == nil && err2 == nil && meState.isMember(carol.currentUserID()) && bobState.isMember(carol.currentUserID()) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	assert.NoError(t, me.sendGroupMessage(groupID, "message 1", nil, NilID))
	assert.NoError(t, bob.sendGroupMessage(groupID, "message 2", nil, NilID))

	var gm1, gm2 groupMessage
	assert.NoError(t, me.database.Where("destination = ? AND text = ?", groupID, "message 1").First(&gm1).Error)
	assert.NoError(t, bob.database.Where("destination = ? AND text = ?", groupID, "message 2").First(&gm2).Error)

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var bobCount, meCount int64
		bob.database.Model(&groupMessage{}).Where("id IN ?", []ID{gm1.ID, gm2.ID}).Count(&bobCount)
		me.database.Model(&groupMessage{}).Where("id IN ?", []ID{gm1.ID, gm2.ID}).Count(&meCount)
		if bobCount == 2 && meCount == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Partition Bob from Me while Me removes Alice.
	me.networkOffline()
	alice.networkOffline()
	bob.networkOffline()
	carol.networkOffline()
	waitForTheNextSecond(t)
	assert.NoError(t, me.removeUserFromGroup(groupID, aliceID))

	// Removed Alice pushes SetClearBefore directly to lagging Bob BEFORE Bob learns of Alice's removal.
	prematureClear := bnc01BuildUG(alice, aliceID, groupID, nowUnix()+5, updateGroupTypeSetClearBefore, nil)
	bob.handleUpdateGroup(alice.currentDeviceID(), prematureClear.getPayload(), false)

	var bobMsgsAfterPrematureClear int64
	assert.NoError(t, bob.database.Model(&groupMessage{}).Where("id IN ?", []ID{gm1.ID, gm2.ID}).Count(&bobMsgsAfterPrematureClear).Error)
	assert.Equal(t, int64(0), bobMsgsAfterPrematureClear, "Bob provisionally pruned messages on premature clear")

	// Bring Me and Bob back online, wait for their connection, and let Me reject the premature clear.
	me.networkOnline()
	bob.networkOnline()
	me.auditPeers()
	bob.auditPeers()
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if me.getRemoteDevice(bob.currentDeviceID()).connectedSockets() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.True(t, me.getRemoteDevice(bob.currentDeviceID()).connectedSockets() > 0, "Me and Bob should reconnect")

	me.handleUpdateGroup(bob.currentDeviceID(), prematureClear.getPayload(), false)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var bobCount int64
		bob.database.Model(&groupMessage{}).Where("id IN ?", []ID{gm1.ID, gm2.ID}).Count(&bobCount)
		if bobCount == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var bobRecovered int64
	assert.NoError(t, bob.database.Model(&groupMessage{}).Where("id IN ?", []ID{gm1.ID, gm2.ID}).Count(&bobRecovered).Error)
	assert.Equal(t, int64(2), bobRecovered, "Bob must recover messages wiped by a rejected premature SetClearBefore")

	bobState, err := bob.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.Equal(t, int64(0), bobState.clearBefore, "rejected SetClearBefore must roll back clearBefore")
}

func TestGroupCreationNotificationExcludesOwnGroupUnlessReinvited(t *testing.T) {
	me := newBounceUser("Me")
	t.Cleanup(me.Shutdown)
	alice := newBounceUser("Alice")
	t.Cleanup(alice.Shutdown)
	recorder := recorderFor(me)

	// Wait for the SetGroupState that ends each setGroupStateInDatabase call so any
	// PostNotification emitted ahead of it is already in the recorder, then collect
	// notifications since the previous reset.
	collectNotificationsForGroup := func(groupID ID) []NotificationKind {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			events := recorder.snapshot()
			for _, ev := range events {
				if gs, ok := ev.(SetGroupState); ok && gs.ID == groupID {
					var kinds []NotificationKind
					for _, e := range events {
						if n, ok := e.(PostNotification); ok {
							kinds = append(kinds, n.Kind)
						}
					}
					recorder.reset()
					return kinds
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for SetGroupState for group %s", groupID)
		return nil
	}
	awaitEventOfType(t, me, "ProfileSet", 2*time.Second)
	recorder.reset()

	myID := me.currentUserID()
	aliceID := alice.currentUserID()
	myUser, _ := me.currentUser()
	me.attachUserDeviceListeners(&myUser)
	aliceUser, _ := alice.currentUser()
	alice.attachUserDeviceListeners(&aliceUser)

	// Case 1: Another of our own devices syncs a group we created (CreatedBy == myID, invitedBy == NilID).
	ownGroupID := NewID()
	ownGroup := group{
		ID:        ownGroupID,
		Name:      "My Own Group",
		CreatedBy: myID,
		CreatedAt: nowUnix(),
		Admins:    myID.String(),
	}
	ownState := groupState{
		name:   ownGroup.Name,
		users:  []ID{myID},
		admins: []ID{myID},
	}
	assert.NoError(t, me.setGroupStateInDatabase(ownGroup, []user{myUser}, ownState, nil))
	assert.Equal(t, 0, len(collectNotificationsForGroup(ownGroupID)), "must not notify when syncing a group we created")

	// Case 2: A group we created, left, and were later re-invited to by Alice (invited).
	reinvitedGroupID := NewID()
	reinvitedGroup := group{
		ID:        reinvitedGroupID,
		Name:      "Reinvited Group",
		CreatedBy: myID,
		CreatedAt: nowUnix(),
		Admins:    aliceID.String(),
	}
	reinvitedState := groupState{
		name:      reinvitedGroup.Name,
		users:     []ID{aliceID},
		admins:    []ID{aliceID},
		invites:   []ID{myID},
		invitedBy: aliceID,
	}
	assert.NoError(t, me.setGroupStateInDatabase(reinvitedGroup, []user{aliceUser, myUser}, reinvitedState, nil))
	assert.Equal(t, []NotificationKind{NotificationGroupInvited}, collectNotificationsForGroup(reinvitedGroupID), "must notify when re-invited to own group by someone else")

	// Case 3: A group we created, left, and were re-added to by Alice (e.g. auto-accepted / accepted on another device).
	readdedGroupID := NewID()
	readdedGroup := group{
		ID:        readdedGroupID,
		Name:      "Readded Group",
		CreatedBy: myID,
		CreatedAt: nowUnix(),
		Admins:    aliceID.String(),
	}
	readdedState := groupState{
		name:      readdedGroup.Name,
		users:     []ID{aliceID, myID},
		admins:    []ID{aliceID},
		invitedBy: aliceID,
	}
	assert.NoError(t, me.setGroupStateInDatabase(readdedGroup, []user{aliceUser, myUser}, readdedState, nil))
	assert.Equal(t, []NotificationKind{NotificationGroupAdded}, collectNotificationsForGroup(readdedGroupID), "must notify when re-added to own group by someone else")

	// Case 4: A group created by Alice where we are already a member (auto-join).
	otherGroupID := NewID()
	otherGroup := group{
		ID:        otherGroupID,
		Name:      "Alice Group",
		CreatedBy: aliceID,
		CreatedAt: nowUnix(),
		Admins:    aliceID.String(),
	}
	otherState := groupState{
		name:      otherGroup.Name,
		users:     []ID{aliceID, myID},
		admins:    []ID{aliceID},
		invitedBy: aliceID,
	}
	assert.NoError(t, me.setGroupStateInDatabase(otherGroup, []user{aliceUser, myUser}, otherState, nil))
	assert.Equal(t, []NotificationKind{NotificationGroupAdded}, collectNotificationsForGroup(otherGroupID), "must still notify for groups created by someone else")
}

func TestConfirmedUpdateBeatsBackdatedSockpuppetElectorateInflation(t *testing.T) {
	buildSockpuppetAttack := func(t *testing.T, attacker *Bounce, groupID ID, base int64, count int) (invites, accepts []updateGroup, delUG updateGroup, sockConfs []confirmation) {
		t.Helper()
		attackerID := attacker.currentUserID()
		delUG = *bnc01BuildUG(attacker, attackerID, groupID, base+50, updateGroupTypeDelete, nil)
		for i := 0; i < count; i++ {
			sockKey := bnc01NewOnion()
			sockUser := bnc01SyntheticUser(fmt.Sprintf("Sock-%d", i), sockKey, base)
			sockBytes, err := msgpack.Marshal(sockUser)
			assert.NoError(t, err)
			inv := bnc01BuildUG(attacker, attackerID, groupID, base+40, updateGroupTypeInviteUser, sockBytes)
			acc := &updateGroup{
				SignedFrame: SignedFrame{Signer: sockKey.id()},
				Nonce:       newNonce(),
				Actor:       sockUser.ID,
				Target:      groupID,
				Timestamp:   base + 41,
				Type:        updateGroupTypeRespondToInvite,
				Data:        []byte{acceptInvite},
			}
			acc.ID = acc.generateID()
			accPayload, err := msgpack.Marshal(acc)
			assert.NoError(t, err)
			acc.OriginalPayload = accPayload
			acc.Signature = sockKey.signDevice(signedContainerHash(typeUpdateGroup, accPayload), deviceSignedContainerContext)

			conf := confirmation{
				SignedFrame:   SignedFrame{Signer: sockKey.id()},
				Nonce:         newNonce(),
				UpdateGroupID: delUG.ID,
				Destination:   groupID,
				Author:        sockUser.ID,
				Timestamp:     base + 51,
			}
			conf.ID = conf.generateID()
			confPayload, err := msgpack.Marshal(&conf)
			assert.NoError(t, err)
			conf.OriginalPayload = confPayload
			conf.Signature = sockKey.signDevice(signedContainerHash(typeConfirmation, confPayload), deviceSignedContainerContext)

			invites = append(invites, *inv)
			accepts = append(accepts, *acc)
			sockConfs = append(sockConfs, conf)
		}
		return invites, accepts, delUG, sockConfs
	}

	t.Run("batch_catchup_delete_with_sockpuppet_confirmations", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, aliceID, bobID := me.currentUserID(), alice.currentUserID(), bob.currentUserID()
		base := time.Now().Unix() + 10

		promoteBob := bnc01BuildUG(me, meID, groupID, base+10, updateGroupTypePromoteAdmin, bobID[:])
		removeBob := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeRemoveUser, bobID[:])
		confirmAlice := bnc01Confirmation(alice, removeBob.ID, groupID)

		invites, accepts, delUG, sockConfs := buildSockpuppetAttack(t, bob, groupID, base, 5)
		// Deliver sockpuppet invites/accepts first so their devices are persisted, then deliver DeleteGroup
		// together with all 5 sockpuppet confirmations (which would otherwise form a 6/8 raw majority).
		admitFrames := []frame{}
		for _, inv := range invites {
			admitFrames = append(admitFrames, frame{ID: inv.ID, Type: typeUpdateGroup, Payload: inv.getPayload()})
		}
		for _, acc := range accepts {
			admitFrames = append(admitFrames, frame{ID: acc.ID, Type: typeUpdateGroup, Payload: acc.getPayload()})
		}
		deleteFrames := []frame{
			{ID: delUG.ID, Type: typeUpdateGroup, Payload: delUG.getPayload()},
		}
		for _, conf := range sockConfs {
			deleteFrames = append(deleteFrames, frame{ID: conf.ID, Type: typeConfirmation, Payload: conf.getPayload()})
		}
		cuAdmit := catchUp{Frames: admitFrames}
		cuDelete := catchUp{Frames: deleteFrames}

		for _, eng := range []*Bounce{me, alice} {
			eng.handleUpdateGroup(me.currentDeviceID(), promoteBob.getPayload(), false)
			eng.handleUpdateGroup(me.currentDeviceID(), removeBob.getPayload(), false)
			eng.handleConfirmation(alice.currentDeviceID(), confirmAlice.getPayload(), false)
			eng.handleCatchUp(bob.currentDeviceID(), cuAdmit.getPayload(), false)
			eng.handleCatchUp(bob.currentDeviceID(), cuDelete.getPayload(), false)

			liveState, err := eng.currentGroupState(groupID)
			assert.NoError(t, err, "group must not be deleted by backdated sockpuppet electorate inflation")
			assert.True(t, liveState.deletedBy == nil, "group must remain undeleted")
			assert.True(t, liveState.isMember(meID))
			assert.True(t, liveState.isMember(aliceID))
			assert.False(t, liveState.isMember(bobID), "Bob must stay removed despite sockpuppet inflation")

			assert.NoError(t, eng.reloadGroupConsensus(groupID))
			reloadedState, err := eng.currentGroupState(groupID)
			assert.NoError(t, err)
			assert.True(t, liveState.equals(reloadedState))
		}
	})

	t.Run("drip_feed_backdated_invites_after_removal_not_autoconfirmed", func(t *testing.T) {
		me, alice, bob, groupID := createUsersAndGroups(t)
		me.networkOffline()
		alice.networkOffline()
		bob.networkOffline()

		meID, aliceID, bobID := me.currentUserID(), alice.currentUserID(), bob.currentUserID()
		base := time.Now().Unix() + 10

		promoteBob := bnc01BuildUG(me, meID, groupID, base+10, updateGroupTypePromoteAdmin, bobID[:])
		removeBob := bnc01BuildUG(me, meID, groupID, base+100, updateGroupTypeRemoveUser, bobID[:])
		confirmAlice := bnc01Confirmation(alice, removeBob.ID, groupID)

		invites, accepts, delUG, sockConfs := buildSockpuppetAttack(t, bob, groupID, base, 5)

		for _, eng := range []*Bounce{me, alice} {
			eng.handleUpdateGroup(me.currentDeviceID(), promoteBob.getPayload(), false)
			eng.handleUpdateGroup(me.currentDeviceID(), removeBob.getPayload(), false)
			eng.handleConfirmation(alice.currentDeviceID(), confirmAlice.getPayload(), false)

			// Phase 1: Bob drip-feeds only the backdated invites first to try to harvest auto-confirmations.
			for _, inv := range invites {
				eng.handleUpdateGroup(bob.currentDeviceID(), inv.getPayload(), false)
				var autoConfs int64
				assert.NoError(t, eng.database.Model(&confirmation{}).Where("update_group_id = ? AND author = ?", inv.ID, eng.currentUserID()).Count(&autoConfs).Error)
				assert.Equal(t, int64(0), autoConfs, "must not auto-confirm a backdated invite from a removed actor")
			}

			// Phase 2: Bob follows with sockpuppet accepts and DeleteGroup confirmed by all sockpuppets.
			phase2 := []frame{}
			for _, acc := range accepts {
				phase2 = append(phase2, frame{ID: acc.ID, Type: typeUpdateGroup, Payload: acc.getPayload()})
			}
			phase2 = append(phase2, frame{ID: delUG.ID, Type: typeUpdateGroup, Payload: delUG.getPayload()})
			for _, conf := range sockConfs {
				phase2 = append(phase2, frame{ID: conf.ID, Type: typeConfirmation, Payload: conf.getPayload()})
			}
			cu2 := catchUp{Frames: phase2}
			eng.handleCatchUp(bob.currentDeviceID(), cu2.getPayload(), false)

			liveState, err := eng.currentGroupState(groupID)
			assert.NoError(t, err)
			assert.True(t, liveState.deletedBy == nil, "group must remain undeleted after two-phase sockpuppet attack")
			assert.True(t, liveState.isMember(meID))
			assert.True(t, liveState.isMember(aliceID))
			assert.False(t, liveState.isMember(bobID), "Bob must stay removed")
		}
	})
}

func TestUnsignedWireDeviceRevokedAtCannotSplitConsensus(t *testing.T) {
	me, alice, _, groupID := createUsersAndGroups(t)
	me.networkOffline()
	alice.networkOffline()

	carol := newBounceUser("Carol")
	t.Cleanup(carol.Shutdown)
	carol.networkOffline()
	carolUser, ok := carol.currentUser()
	assert.True(t, ok)
	carol.attachUserDeviceListeners(&carolUser)

	meID, aliceID, carolID := me.currentUserID(), alice.currentUserID(), carol.currentUserID()
	base := time.Now().Unix() + 10
	promoteAlice := bnc01BuildUG(me, meID, groupID, base+5, updateGroupTypePromoteAdmin, aliceID[:])
	me.handleUpdateGroup(me.currentDeviceID(), promoteAlice.getPayload(), false)

	// Alice sends a carried user record for Carol (whom Me does not yet have in DB) with an unsigned wire
	// RevokedAt = 1 on Carol's device and no signed DeviceRevocations.
	carolDev := carolUser.Devices[0]
	tamperedUser, err := msgpack.Marshal(map[string]interface{}{
		"ID":     carolUser.ID,
		"Name":   carolUser.Name,
		"Images": carolUser.Images,
		"Devices": []map[string]interface{}{
			{
				"ID":                  carolDev.ID,
				"Nonce":               carolDev.Nonce,
				"UserID":              carolDev.UserID,
				"SignatureGeneration": carolDev.SignatureGeneration,
				"PublicSigningKey":    carolDev.PublicSigningKey,
				"CarriedAddListeners": carolDev.CarriedAddListeners,
				"Timestamp":           carolDev.Timestamp,
				"RevokedAt":           int64(1),
				"SelfSignature":       carolDev.SelfSignature,
			},
		},
	})
	assert.NoError(t, err)

	inviteCarol := bnc01BuildUG(alice, aliceID, groupID, base+10, updateGroupTypeInviteUser, tamperedUser)
	acceptCarol := bnc01BuildUG(carol, carolID, groupID, base+11, updateGroupTypeRespondToInvite, []byte{acceptInvite})

	cu := catchUp{
		Frames: []frame{
			{ID: inviteCarol.ID, Type: typeUpdateGroup, Payload: inviteCarol.getPayload()},
			{ID: acceptCarol.ID, Type: typeUpdateGroup, Payload: acceptCarol.getPayload()},
		},
	}
	me.handleCatchUp(alice.currentDeviceID(), cu.getPayload(), false)

	gs, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.True(t, gs.isMember(carolID), "unsigned wire device.RevokedAt must not cause Carol's accept to be rejected")
}
