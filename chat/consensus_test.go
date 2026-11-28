package chat

import (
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
	err := b.RestrictPosting(groupID)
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
	unrestriction.Signer = b.network.Address()
	unrestriction.ID = unrestriction.generateID()
	unrestriction.OriginalPayload, err = msgpack.Marshal(unrestriction)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, unrestriction.OriginalPayload)
	unrestriction.Signature = sc.Signature
	unrestriction.Signer = sc.Signer

	// Create a post from a non-admin
	alicePost := &groupMessage{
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
	b.handleCatchUp(b.network.Address(), cuPayload, false)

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
	restriction.Signer = b.network.Address()
	restriction.ID = restriction.generateID()
	var err error
	restriction.OriginalPayload, err = msgpack.Marshal(restriction)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, restriction.OriginalPayload)
	restriction.Signature = sc.Signature
	restriction.Signer = sc.Signer

	// Create a post from a non-admin
	alicePost := &groupMessage{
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
	b.handleCatchUp(aliceDev.Address, cuPayload, false)

	// Make sure the message was not saved
	var delivered groupMessage
	err = b.database.First(&delivered, "id = ?", alicePost.ID).Error
	assert.Error(t, err)
}

func TestMessagesAreValidIfUserBecomesAdminWhenRequired(t *testing.T) {
	b, alice, _, groupID := createUsersAndGroups(t)

	// Restrict posting to only admins
	err := b.RestrictPosting(groupID)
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
	promotion.Signer = b.network.Address()
	promotion.ID = promotion.generateID()
	promotion.OriginalPayload, err = msgpack.Marshal(promotion)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, promotion.OriginalPayload)
	promotion.Signature = sc.Signature
	promotion.Signer = sc.Signer

	// Create a post from Alice
	alicePost := &groupMessage{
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
	b.handleCatchUp(b.network.Address(), cuPayload, false)

	// Make sure the message was saved
	var delivered groupMessage
	err = b.database.First(&delivered, "id = ?", alicePost.ID).Error
	assert.NoError(t, err)
	assert.Equal(t, alicePost.Text, delivered.Text)
}

func TestMessagesAreInvalidIfUserLoosesAdminWhenRequired(t *testing.T) {
	b, alice, _, groupID := createUsersAndGroups(t)

	// Restrict posting to only admins
	err := b.RestrictPosting(groupID)
	assert.NoError(t, err)

	// Make Alice an admin
	aliceID := alice.currentUserID()
	err = b.PromoteGroupAdmin(groupID, aliceID)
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
	demotion.Signer = b.network.Address()
	demotion.ID = demotion.generateID()
	demotion.OriginalPayload, err = msgpack.Marshal(demotion)
	assert.NoError(t, err)
	sc := b.createSignedContainer(typeUpdateGroup, demotion.OriginalPayload)
	demotion.Signature = sc.Signature
	demotion.Signer = sc.Signer

	// Create a post from Alice
	alicePost := &groupMessage{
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
	b.handleCatchUp(b.network.Address(), cuPayload, false)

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
	restrictEditing.Signer = b.network.Address()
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
	unauthorizedEdit.Signer = b.network.Address()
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
	restrictEdits.Signer = b.network.Address()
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
	unauthorizedEdit.Signer = alice.network.Address()
	unauthorizedEdit.ID = unauthorizedEdit.generateID()
	unauthorizedEdit.OriginalPayload, err = msgpack.Marshal(unauthorizedEdit)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeUpdateGroup, unauthorizedEdit.OriginalPayload)
	unauthorizedEdit.Signature = sc.Signature
	unauthorizedEdit.Signer = sc.Signer
	assert.NoError(t, b.database.Create(&unauthorizedEdit).Error)

	// Add confirmations to this later update
	myConfirmation := confirmation{
		Nonce:         newNonce(),
		UpdateGroupID: unauthorizedEdit.ID,
		Destination:   groupID,
		Author:        b.currentUserID(),
		SigningDevice: b.network.Address(),
		Signature:     b.network.Sign(unauthorizedEdit.ID[:]),
		Timestamp:     time.Now().Unix() + 2,
	}
	myConfirmation.ID = myConfirmation.generateID()
	assert.NoError(t, b.database.Create(&myConfirmation).Error)

	bobConfirmation := confirmation{
		Nonce:         newNonce(),
		UpdateGroupID: unauthorizedEdit.ID,
		Destination:   groupID,
		Author:        bob.currentUserID(),
		SigningDevice: bob.network.Address(),
		Signature:     bob.network.Sign(unauthorizedEdit.ID[:]),
		Timestamp:     time.Now().Unix() + 2,
	}
	bobConfirmation.ID = bobConfirmation.generateID()
	assert.NoError(t, b.database.Create(&bobConfirmation).Error)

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
	restrictEdits.Signer = b.network.Address()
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
	aliceConfirmation := confirmation{
		Nonce:         newNonce(),
		UpdateGroupID: restrictEdits.ID,
		Destination:   groupID,
		Author:        alice.currentUserID(),
		SigningDevice: alice.network.Address(),
		Signature:     alice.network.Sign(restrictEdits.ID[:]),
		Timestamp:     time.Now().Unix(),
	}
	aliceConfirmation.ID = aliceConfirmation.generateID()
	assert.NoError(t, b.database.Create(&aliceConfirmation).Error)

	bobConfirmation := confirmation{
		Nonce:         newNonce(),
		UpdateGroupID: restrictEdits.ID,
		Destination:   groupID,
		Author:        bob.currentUserID(),
		SigningDevice: bob.network.Address(),
		Signature:     bob.network.Sign(restrictEdits.ID[:]),
		Timestamp:     time.Now().Unix(),
	}
	bobConfirmation.ID = bobConfirmation.generateID()
	assert.NoError(t, b.database.Create(&bobConfirmation).Error)

	// Create an edit from Alice that happens later
	unauthorizedEdit := updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix() + 2,
		Type:      updateGroupTypeChangeName,
		Data:      []byte("New Name"),
	}
	unauthorizedEdit.Signer = b.network.Address()
	unauthorizedEdit.ID = unauthorizedEdit.generateID()
	unauthorizedEdit.OriginalPayload, err = msgpack.Marshal(unauthorizedEdit)
	assert.NoError(t, err)
	sc = b.createSignedContainer(typeUpdateGroup, unauthorizedEdit.OriginalPayload)
	unauthorizedEdit.Signature = sc.Signature
	unauthorizedEdit.Signer = sc.Signer
	assert.NoError(t, b.database.Create(&unauthorizedEdit).Error)

	// Add confirmations to this later update
	myConfirmation := confirmation{
		Nonce:         newNonce(),
		UpdateGroupID: unauthorizedEdit.ID,
		Destination:   groupID,
		Author:        b.currentUserID(),
		SigningDevice: b.network.Address(),
		Signature:     b.network.Sign(unauthorizedEdit.ID[:]),
		Timestamp:     time.Now().Unix() + 2,
	}
	myConfirmation.ID = myConfirmation.generateID()
	assert.NoError(t, b.database.Create(&myConfirmation).Error)

	bobConfirmation = confirmation{
		Nonce:         newNonce(),
		UpdateGroupID: unauthorizedEdit.ID,
		Destination:   groupID,
		Author:        bob.currentUserID(),
		SigningDevice: bob.network.Address(),
		Signature:     bob.network.Sign(unauthorizedEdit.ID[:]),
		Timestamp:     time.Now().Unix() + 2,
	}
	bobConfirmation.ID = bobConfirmation.generateID()
	assert.NoError(t, b.database.Create(&bobConfirmation).Error)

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
	removal.Signer = alice.network.Address()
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
	alice.handleAck(b.network.Address(), a.getPayload(), false)
	assert.NoError(t, alice.database.First(&removal, "id = ?", removal.ID).Error)
	var cs customScope
	assert.NoError(t, alice.database.First(&cs, "id = ?", groupID).Error)

	// After both users ack, the update and custom scope should be deleted
	alice.handleAck(bob.network.Address(), a.getPayload(), false)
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
	removal.Signer = alice.network.Address()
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
		Preload(clause.Associations).
		Where("profile = ?", true).First(&newUser).Error
	assert.NoError(t, err)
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
	add.Signer = b.network.Address()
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
	accept.Signer = alice.network.Address()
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
	alice.handleCatchUp(b.network.Address(), cu.getPayload(), false)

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
	assert.NoError(t, carol.CreateGroup(NewGroup{
		Name: "Test Group",
	}))

	var gc groupCreation
	assert.NoError(t, carol.database.First(&gc).Error)

	meUser, _ := b.currentUser()
	var mu user
	mb, _ := msgpack.Marshal(meUser)
	msgpack.Unmarshal(mb, &mu)

	add := &updateGroup{
		Nonce:     newNonce(),
		Actor:     carol.currentUserID(),
		Target:    gc.ID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeInviteUser,
		Data:      mb,
	}
	add.Signer = carol.network.Address()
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
	b.handleCatchUp(carol.network.Address(), cu.getPayload(), false)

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
	assert.NoError(t, carol.CreateGroup(NewGroup{
		Name: "Carol Group",
	}))

	var gc groupCreation
	assert.NoError(t, carol.database.First(&gc).Error)
	ts := gc.Timestamp
	ts += 1

	// Carol and Alice are friends
	aliceUser, _ := alice.currentUser()
	var au user
	ab, _ := msgpack.Marshal(aliceUser)
	msgpack.Unmarshal(ab, &au)

	carolUser, _ := carol.currentUser()
	var cu user
	cb, _ := msgpack.Marshal(carolUser)
	msgpack.Unmarshal(cb, &cu)

	assert.NoError(t, alice.database.Create(&cu).Error)
	assert.NoError(t, carol.database.Create(&au).Error)

	// Carol adds alice to the group
	addAlice := &updateGroup{
		Nonce:     newNonce(),
		Actor:     carol.currentUserID(),
		Target:    gc.ID,
		Timestamp: ts,
		Type:      updateGroupTypeInviteUser,
		Data:      ab,
	}
	addAlice.Signer = carol.network.Address()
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
	accept.Signer = alice.network.Address()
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
	ts += 1
	promote.OriginalPayload, err = msgpack.Marshal(promote)
	assert.NoError(t, err)
	sc = carol.createSignedContainer(typeUpdateGroup, promote.OriginalPayload)
	promote.Signature = sc.Signature
	promote.Signer = sc.Signer

	// Alice adds me to a group Carol created
	meUser, _ := b.currentUser()
	var mu user
	mb, _ := msgpack.Marshal(meUser)
	msgpack.Unmarshal(mb, &mu)

	addMe := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    gc.ID,
		Timestamp: ts,
		Type:      updateGroupTypeInviteUser,
		Data:      mb,
	}
	addMe.Signer = alice.network.Address()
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
	b.handleCatchUp(alice.network.Address(), history.getPayload(), false)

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
	aliceUser, _ := alice.currentUser()
	var au user
	ab, _ := msgpack.Marshal(aliceUser)
	msgpack.Unmarshal(ab, &au)

	carolUser, _ := carol.currentUser()
	var cu user
	cb, _ := msgpack.Marshal(carolUser)
	msgpack.Unmarshal(cb, &cu)

	assert.NoError(t, alice.database.Create(&cu).Error)
	assert.NoError(t, carol.database.Create(&au).Error)

	// Alice invites Carol to the group
	addCarol := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: ts,
		Type:      updateGroupTypeInviteUser,
		Data:      cb,
	}
	addCarol.Signer = alice.network.Address()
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
	b.handleCatchUp(alice.network.Address(), history.getPayload(), false)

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
	aliceUser, _ := alice.currentUser()
	var au user
	ab, _ := msgpack.Marshal(aliceUser)
	msgpack.Unmarshal(ab, &au)

	carolUser, _ := carol.currentUser()
	var cu user
	cb, _ := msgpack.Marshal(carolUser)
	msgpack.Unmarshal(cb, &cu)

	assert.NoError(t, alice.database.Create(&cu).Error)
	assert.NoError(t, carol.database.Create(&au).Error)

	// Get the history of the group up until now
	var gc groupCreation
	err = alice.database.First(&gc, "id = ?", groupID).Error
	assert.NoError(t, err)
	carol.handleGroupCreation(alice.network.Address(), gc.getPayload(), false)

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
	addCarol.Signer = alice.network.Address()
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
	carol.handleCatchUp(alice.network.Address(), history.getPayload(), false)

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
		gc := groupCreation{Nonce: newNonce(), Timestamp: created, Data: data}
		gc.ID = gc.generateID()
		return gc, signedFrame(t, alice, typeGroupCreation, gc)
	}
	rejected := func(name string, mutate func(g *group)) {
		gc, payload := creationFrom(mutate)
		_, accepted := me.handleGroupCreation(alice.network.Address(), payload, false)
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
	_, accepted := me.handleGroupCreation(alice.network.Address(), payload, false)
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
type rollbackCapturingUI struct {
	*testUI
	rolledBack chan ID
}

func (r *rollbackCapturingUI) RollbackGroup(id ID) { r.rolledBack <- id }

func TestARolledBackInviteRemovesTheGroup(t *testing.T) {
	capture := &rollbackCapturingUI{testUI: newTestUI(), rolledBack: make(chan ID, 2)}
	me, alice, bob, _ := createUsersAndGroupsFor(t, newBounceUserWithUI("Me", capture))
	aliceID, bobID := alice.currentUserID(), bob.currentUserID()
	base := time.Now().Unix() - 10

	// Alice's group, in which Bob is a member and then invites me
	gc := alice.createGroupCreation(NewGroup{Name: "Rollback"})
	groupID := gc.ID
	assert.NoError(t, me.database.Create(&gc).Error)
	bobUser, _ := bob.currentUser()
	bobRecord, _ := msgpack.Marshal(bobUser)
	meUser, _ := me.currentUser()
	meRecord, _ := msgpack.Marshal(meUser)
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
	select {
	case id := <-capture.rolledBack:
		assert.Equal(t, groupID, id)
	case <-time.After(2 * time.Second):
		t.Fatal("the UI was not told to take the group down")
	}
}

func TestInvitedMemberAddingSecondDeviceSurvivesColdReload(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)
	aliceID, bobID := alice.currentUserID(), bob.currentUserID()

	// Promote invited member Alice to admin, and have Alice remove Bob.
	assert.NoError(t, me.PromoteGroupAdmin(groupID, aliceID))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gs, err := alice.currentGroupState(groupID)
		if err == nil && gs.isAdmin(aliceID) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.NoError(t, alice.RemoveUserFromGroup(groupID, bobID))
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

	// Pair a real second device onto Alice via GetNewSyncString / RequestToSync.
	aliceSyncUI := &syncDeviceTestUI{testUI: newTestUI()}
	aliceSync := newBounceWithUI(aliceSyncUI)
	t.Cleanup(aliceSync.Shutdown)
	t.Cleanup(func() {
		setWaitingForInitialSyncFrom("")
		initialSyncAnnounced.Store(false)
	})
	assert.NoError(t, aliceSync.RequestToSync(alice.GetNewSyncString()))
	awaitSyncDeviceCall(t, aliceSyncUI, "SyncDeviceRequestAccepted")

	// Wait until both Alice and Me store Alice's second device.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, onAlice := alice.getDeviceFromAddress(aliceSync.network.Address())
		_, onMe := me.getDeviceFromAddress(aliceSync.network.Address())
		if onAlice && onMe {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, onAlice := alice.getDeviceFromAddress(aliceSync.network.Address())
	_, onMe := me.getDeviceFromAddress(aliceSync.network.Address())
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
	me.handleUpdateGroup(bob.network.Address(), backdated.getPayload(), false)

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
		Signer:    throwaway.addr(),
		Payload:   genuine.OriginalPayload,
		Signature: throwaway.sign(reWrappedHash),
	})
	assert.NoError(t, err)
	cu1 := catchUp{Frames: []frame{{ID: genuine.ID, Type: typeUpdateGroup, Payload: reWrappedWire}}}
	bob.handleCatchUp(alice.network.Address(), cu1.getPayload(), false)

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

	br, broadcast := bob.handleUpdateGroup(alice.network.Address(), forgedWire, true)
	assert.True(t, br == nil && !broadcast, "unverified throwaway-signed update must not be acked or gossiped")

	// Now Me's genuine RemoveUser(Alice) arrives at Bob; it must be accepted and remove Alice.
	br, broadcast = bob.handleUpdateGroup(me.network.Address(), genuine.getPayload(), false)
	assert.True(t, br != nil && broadcast, "genuine update must not be shadowed by a throwaway-signed copy")
	bobState, err := bob.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.False(t, bobState.isMember(aliceID), "Alice must be removed on Bob once the genuine update arrives")
}

func TestGhostInviteCannotHijackMemberAddress(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)
	now := time.Now().Unix()

	// Bob crafts a ghost user record claiming Me's device address under a fresh random user ID.
	ghostID := NewID()
	ghostDev := device{
		Nonce:     newNonce(),
		UserID:    ghostID,
		Address:   me.network.Address(),
		Network:   me.network.Name(),
		Timestamp: now - 5,
	}
	ghostDev.ID = ghostDev.generateID()
	ghostDev.SelfSignature = bob.network.Sign(deviceSelfSignatureHash(ghostDev.ID)) // signed by Bob, not Me
	ghostUser := user{
		ID:      ghostID,
		Name:    "Ghost",
		Devices: []device{ghostDev},
	}
	ghostBytes, err := msgpack.Marshal(ghostUser)
	assert.NoError(t, err)

	ghostInvite := bnc01BuildUG(bob, bob.currentUserID(), groupID, now+5, updateGroupTypeInviteUser, ghostBytes)
	me.handleUpdateGroup(bob.network.Address(), ghostInvite.getPayload(), false)
	alice.handleUpdateGroup(bob.network.Address(), ghostInvite.getPayload(), false)

	// Me's address must stay bound to Me in both Me's and Alice's stacks, and Me can still remove Bob.
	meStack, err := me.currentGroupStack(groupID)
	assert.NoError(t, err)
	me.consensusStore.Lock()
	assert.Equal(t, me.currentUserID(), meStack.addressMap[me.network.Address()])
	me.consensusStore.Unlock()

	aliceStack, err := alice.currentGroupStack(groupID)
	assert.NoError(t, err)
	alice.consensusStore.Lock()
	assert.Equal(t, me.currentUserID(), aliceStack.addressMap[me.network.Address()])
	alice.consensusStore.Unlock()

	assert.NoError(t, me.RemoveUserFromGroup(groupID, bob.currentUserID()))
	meState, err := me.currentGroupState(groupID)
	assert.NoError(t, err)
	assert.False(t, meState.isMember(bob.currentUserID()))
}
