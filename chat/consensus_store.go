package chat

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type consensusStore struct {
	sync.Mutex

	groups       map[ID]*canonicalStack
	invitesDirty map[ID]bool
}

func (b *Bounce) currentGroupStack(groupID ID) (*canonicalStack, error) {
	b.consensusStore.Lock()
	stack, ok := b.consensusStore.groups[groupID]
	b.consensusStore.Unlock()
	if !ok {
		b.reloadGroupConsensus(groupID)
		b.consensusStore.Lock()
		stack, ok = b.consensusStore.groups[groupID]
		b.consensusStore.Unlock()
		if !ok {
			return &canonicalStack{}, errors.New("group consensus state doesn't exist after creation")
		}
	}
	return stack, nil
}

func (b *Bounce) currentGroupState(groupID ID) (groupState, error) {
	stack, err := b.currentGroupStack(groupID)
	if err != nil {
		return groupState{}, err
	}

	b.consensusStore.Lock()
	top, err := stack.top()
	b.consensusStore.Unlock()
	if err != nil {
		return groupState{}, err
	}

	return top, nil
}

func (b *Bounce) reloadGroupConsensus(groupID ID) error {
	b.consensusStore.Lock()
	defer b.consensusStore.Unlock()

	// Create the initial group state from the group creation and use that to start history
	initialState, addressMap, revokedMap, err := b.createInitialGroupState(groupID)
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Debug("error creating initial state while updating group consensus")
		return err
	}
	cs := newCanonicalStack(initialState, addressMap, revokedMap, groupID, b.currentUserID())

	// Get all update groups for this group.
	// Include any custom-scoped departure/deletion rows for this group and any durable tombstone frames
	// so replaying pre-departure frames cannot resurrect a group we left or deleted.
	var ugs []updateGroup
	err = b.database.
		Select("id", "actor", "target", "timestamp", "type", "data", "custom_scope", "key_wraps", "key_secret_hash", "key_base_epoch", "applied", "notified", "seen", "signer", "unverified_signature").
		Preload("Confirmations").
		Where("target = ? AND custom_scope IN ?", groupID, []ID{NilID, groupID}).
		Order("timestamp asc, id").
		Find(&ugs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error selecting all update groups")
	}
	ugs = b.mergeDepartedGroupFrames(groupID, 0, ugs)

	// For each update group, attempt to add it to history
	for _, ug := range ugs {
		b.insertUpdateGroupIntoStack(cs, ug)
	}

	// Add this stack to the consensus store
	b.consensusStore.groups[groupID] = cs
	delete(b.consensusStore.invitesDirty, groupID)

	return nil
}

func (b *Bounce) reloadGroupConsensusSince(groupID ID, ts int64) error {
	b.consensusStore.Lock()

	// Reload everything if timestamp is 0
	if ts == 0 {
		b.consensusStore.Unlock()
		return b.reloadGroupConsensus(groupID)
	}

	// Find the stack, reload everything if we don't have a stack yet
	stack, ok := b.consensusStore.groups[groupID]
	if !ok {
		b.consensusStore.Unlock()
		return b.reloadGroupConsensus(groupID)
	}
	defer b.consensusStore.Unlock()

	// If an earlier conflict eviction dropped an update before ts, re-evaluate from that timestamp
	// so partial reload produces the exact same canonical stack as a full replay.
	if stack.hasExcluded && ts > stack.lowestExcludedTimestamp {
		ts = stack.lowestExcludedTimestamp
	}
	stack.hasExcluded = false
	stack.lowestExcludedTimestamp = 0

	// Remove updates that are at or newer than timestamp from the stack, but never
	// allow this process to remove the initial state of the group
	untouchedState := []groupState{}
	for _, gs := range stack.history[1:] {
		if gs.ug.Timestamp < ts {
			untouchedState = append(untouchedState, gs)
		} else {
			break
		}
	}
	stack.history = append([]groupState{stack.history[0]}, untouchedState...)

	// Recompute the device maps for the pruned history
	b.recomputeDeviceMaps(stack)

	// Load all updates that are timestamp or newer from the database.
	var ugs []updateGroup
	err := b.database.
		Select("id", "actor", "target", "timestamp", "type", "data", "custom_scope", "key_wraps", "key_secret_hash", "key_base_epoch", "applied", "notified", "seen", "signer", "unverified_signature").
		Preload("Confirmations").
		Where("target = ? AND timestamp >= ? AND custom_scope IN ?", groupID, ts, []ID{NilID, groupID}).
		Order("timestamp asc, id").
		Find(&ugs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error selecting new update groups during partial reload")
	}
	ugs = b.mergeDepartedGroupFrames(groupID, ts, ugs)

	// Add all updates from the database to the stack
	for _, ug := range ugs {
		b.insertUpdateGroupIntoStack(stack, ug)
	}
	delete(b.consensusStore.invitesDirty, groupID)

	return nil
}

type consensusWriteFollowUp struct {
	carriedUsers     []user
	newUserIDs       []ID
	groupCreated     bool
	referenceGroup   bool
	retryRefusedRefs bool
}

func (b *Bounce) writeGroupConsensus(groupID ID) error {
	b.consensusStore.Lock()

	// Get the canonical history stack
	stack, ok := b.consensusStore.groups[groupID]
	if !ok {
		b.consensusStore.Unlock()
		return errors.New("cannot write group consensus for group without a history stack")
	}

	// Get all update groups for this group (setRollbacksApplicationsAndGroupState only reads id, applied, notified)
	var ugs []updateGroup
	err := b.database.Select("id", "applied", "notified").Where("target = ?", groupID).Find(&ugs).Error
	if err != nil {
		b.consensusStore.Unlock()
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error looking up update groups")
	}

	// Apply the group state to the database and UI, marking updates in the database as applied or not where needed
	followUp := consensusWriteFollowUp{}
	err = b.setRollbacksApplicationsAndGroupState(groupID, stack, ugs, &followUp)
	if err != nil {
		b.consensusStore.Unlock()
		return err
	}

	// Derive the group's keys from the canonical history while the lock keeps it still, unless consensus just
	// deleted or departed the group (in which case tell connected hosts to drop its mailboxes).
	_, stillTracked := b.consensusStore.groups[groupID]
	if stillTracked {
		b.updateGroupKeys(groupID, stack)
	}
	b.consensusStore.Unlock()
	if !stillTracked {
		b.clearGroupKeyRequestCooldown(groupID)
		b.background(b.refreshMailboxRequests)
	}

	// Apply carried device revocations and signed user updates outside the consensus lock (updateDeviceState can
	// reload consensus) and before requesting connections so newly learned revoked devices are never dialed.
	for _, u := range followUp.carriedUsers {
		b.applyCarriedDeviceRevocations(NilID, u)
		b.applyCarriedUserUpdates(NilID, u)
	}
	for _, id := range followUp.newUserIDs {
		b.locks.updateDM.Lock()
		b.updateDMState(id)
		b.locks.updateDM.Unlock()
	}
	for _, u := range followUp.carriedUsers {
		b.userConnectionDesired(u.ID)
	}
	if followUp.groupCreated {
		b.groupConnectionDesired(groupID)
	}
	if followUp.groupCreated || followUp.retryRefusedRefs {
		b.background(b.retryRefusedKnownReferences)
	}
	if followUp.referenceGroup {
		b.referenceAllOnlineDevicesInGroup(groupID)
	}
	return nil
}

func (b *Bounce) setRollbacksApplicationsAndGroupState(groupID ID, cs *canonicalStack, ugs []updateGroup, followUp *consensusWriteFollowUp) error {
	finalState, err := cs.top()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("no final state available when updating group consensus state")
		return err
	}

	applied := map[ID]bool{}
	for _, ug := range ugs {
		if ug.Applied {
			applied[ug.ID] = true
		}
	}

	notified := map[ID]bool{}
	for _, ug := range ugs {
		if ug.Notified {
			notified[ug.ID] = true
		}
	}

	// Create a list of all of the users included in this group, starting with the user who created it
	initialGroup, err := b.groupCreationEmbeddedGroup(groupID)
	if err != nil {
		// If we're trying to update consensus on a group that we do not have a group creation for,
		// it is possible we are handling frames we used to block the group.  In that case, make sure
		// the group is blocked.
		var ugs []updateGroup
		ugErr := b.database.Preload(clause.Associations).Where(
			"target = ? AND type = ? AND actor = ?",
			groupID,
			updateGroupTypeBlock,
			b.currentUserID(),
		).Order("timestamp asc").Find(&ugs).Error
		if ugErr != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up update groups")
		}

		if len(ugs) == 0 {
			// There were no blocking update groups for this group and we don't have the group creation, this is unexpected
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("no group creations or blocking updates associated with group consensus update target")
			return err
		} else {
			for _, ug := range ugs {
				if !ug.Applied {
					b.addBlockedGroup(ug.Target)
					err = b.database.Model(&ug).Select("applied").Update("applied", true).Error
					if err != nil {
						log.WithFields(log.Fields{
							"id":    ug.ID,
							"error": err.Error(),
						}).Error("error setting applied on update group that blocks group")
					}
				}
			}
			return nil
		}
	}
	allUsers := []user{initialGroup.Users[0]}
	userInvitedAt := map[ID]int64{
		initialGroup.Users[0].ID: initialGroup.CreatedAt,
	}
	myGroupAwareness := initialGroup.CreatedAt
	if initialGroup.CreatedBy != b.currentUserID() {
		myGroupAwareness = 0
		for _, h := range cs.history[1:] {
			if h.invitedAt > 0 {
				myGroupAwareness = h.invitedAt
				break
			}
		}
		if myGroupAwareness <= 0 {
			myGroupAwareness = finalState.invitedAt
		}
		if myGroupAwareness <= 0 {
			myGroupAwareness = initialGroup.CreatedAt
		}
	}

	// Find any members or invitees in finalState that do not yet have a users row (for example,
	// an invite that was first marked applied while the invitee was absent from finalState and
	// later restored by consensus).
	finalParticipantIDs := make([]ID, 0, len(finalState.users)+len(finalState.invites))
	finalParticipantIDs = append(finalParticipantIDs, finalState.users...)
	finalParticipantIDs = append(finalParticipantIDs, finalState.invites...)
	missingUsers := make(map[ID]bool, len(finalParticipantIDs))
	if len(finalParticipantIDs) > 0 {
		for _, id := range finalParticipantIDs {
			if id != b.currentUserID() {
				missingUsers[id] = true
			}
		}
		if len(missingUsers) > 0 {
			var existingIDs []ID
			if err := b.database.Model(&user{}).Where("id IN ?", finalParticipantIDs).Pluck("id", &existingIDs).Error; err != nil {
				log.WithFields(log.Fields{
					"group_id": groupID,
					"error":    err.Error(),
				}).Fatal("database error checking existing users for group state")
			}
			for _, id := range existingIDs {
				delete(missingUsers, id)
			}
		}
	}

	// Find any canonical update groups that have not been applied and make them as applied and inform the UI if needed
	canonical := make(map[ID]bool)
	newlyInvitedUsers := make(map[ID]bool)
	ugsToNotify := []updateGroup{}
	for i, gs := range cs.history[1:] {
		canonical[gs.ug.ID] = true
		_, wasApplied := applied[gs.ug.ID]
		if !wasApplied {
			err := b.database.Model(&gs.ug).Select("applied").Update("applied", true).Error
			if err != nil {
				return err
			}

			// If we were a member of the group for this update, and we are still in the group and it is not deleted, broadcast a confirmation
			if gs.isMember(b.currentUserID()) {
				if gs.ug.Actor != b.currentUserID() && gs.ug.Type != updateGroupTypeBlock && gs.ug.Type != updateGroupTypeRespondToInvite {
					// We only want confirmations to be send to devices that are in the group in the final group state, so we
					// defer the call to sending confirmations so that it happens after the database has been updated.
					// Never confirm a key-carrying update whose secret we cannot unwrap (prevents confirming a poisoned
					// rotation), and never confirm a backdated invite from an actor who is no longer in the group.
					shouldConfirm := finalState.deletedBy == nil && !finalState.isBlocked(b.currentUserID()) && finalState.isMember(b.currentUserID())
					if shouldConfirm && gs.ug.carriesGroupKeySecret() && !b.canUnwrapGroupKeySecret(gs.ug) {
						shouldConfirm = false
					}
					if shouldConfirm && gs.ug.Type == updateGroupTypeInviteUser && !finalState.isMember(gs.ug.Actor) {
						shouldConfirm = false
					}
					if shouldConfirm {
						if c := b.sendConfirmation(gs.ug); c != nil {
							cs.history[i+1].ug.Confirmations = append(cs.history[i+1].ug.Confirmations, *c)
							cs.refreshConfirmedMembers()
						}
					}
				}
			}
		}

		if gs.ug.Type == updateGroupTypeInviteUser && (!wasApplied || len(missingUsers) > 0) {
			var newUser user
			err := unmarshalMsgpack(gs.ug.Data, &newUser)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("update group add user container invalid user data")
				return err
			}
			if (!wasApplied && (finalState.isMember(newUser.ID) || finalState.isInvited(newUser.ID))) || missingUsers[newUser.ID] {
				allUsers = append(allUsers, newUser)
				if !wasApplied && newUser.ID != b.currentUserID() && (finalState.isMember(newUser.ID) || finalState.isInvited(newUser.ID)) {
					newlyInvitedUsers[newUser.ID] = true
				}
				if _, seen := userInvitedAt[newUser.ID]; !seen {
					userInvitedAt[newUser.ID] = gs.ug.Timestamp
				}
			}
		}

		if _, ok := notified[gs.ug.ID]; !ok {
			if finalState.deletedBy == nil && finalState.isMember(b.currentUserID()) {
				ugsToNotify = append(ugsToNotify, cs.history[i+1].ug)

				err := b.database.Model(&gs.ug).Select("notified").Update("notified", true).Error
				if err != nil {
					return err
				}
			}
		}
	}

	// We can only be invited to groups by people we were aware of before they invited us to a group, this prevents a user who knows our details
	// from being able to bootstrap themselves into our contacts without being introduced by someone we already know.  If we didn't create the
	// group, we check to make sure that whoever invited us already existed in our database.
	if initialGroup.Users[0].ID != b.currentUserID() {
		var invitedByUser user
		err = b.database.Select("id").First(&invitedByUser, "id = ?", finalState.invitedBy).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				// No known user invited us.  If we hold a row for this group we were invited before, and consensus
				// has since rolled that invite back: the history was rebuilt from before it, which is why nothing
				// invites us any more.  Otherwise this is a group a stranger sent us, which we never accepted.
				var g group
				err = b.database.Select("id").First(&g, "id = ?", groupID).Error
				if err == nil {
					b.rollbackInvitedGroup(groupID)
					return nil
				} else if !errors.Is(err, gorm.ErrRecordNotFound) {
					log.WithFields(log.Fields{
						"group_id": groupID,
						"error":    err.Error(),
					}).Fatal("database error looking up group")
				}

				err = deleteEach[groupCreation](b.database, "id = ?", groupID)
				if err != nil {
					log.WithFields(log.Fields{
						"group_id": groupID,
						"error":    err.Error(),
					}).Error("error removing group creation from unauthorized group")
				}

				err = deleteEach[updateGroup](b.database, "target = ?", groupID)
				if err != nil {
					log.WithFields(log.Fields{
						"group_id": groupID,
						"error":    err.Error(),
					}).Error("error removing update groups from unauthorized group")
				}
				delete(b.consensusStore.groups, groupID)

				return nil
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up user")
			}
		}
	}

	// If we blocked this group, save that on user, custom scope our block update, and delete the group
	if finalState.blockedBy != nil {
		// Add this group to our list of blocked groups
		b.addBlockedGroup(groupID)

		// Find our block update and custom scope it
		err = b.createCustomScopeFromGroup(groupID)
		if err == nil {
			err = b.database.Model(&updateGroup{}).Where("id = ?", finalState.blockedBy.ID).Select("custom_scope").Update("custom_scope", groupID).Error
			if err != nil {
				log.WithFields(log.Fields{
					"update_group_id": finalState.blockedBy,
					"error":           err.Error(),
				}).Fatal("error updating custom scope on update group")
			}
		} else {
			log.WithFields(log.Fields{
				"update_group_id": finalState.blockedBy,
				"error":           err.Error(),
			}).Error("error creating custom scope for update group")
		}

		// Inform the UI
		b.emit(GroupDeleted{
			Group: groupID,
			Actor: b.currentUserID(),
		})

		// Delete the group
		delete(b.consensusStore.groups, groupID)
		return b.database.Delete(&initialGroup).Error
	}

	var existingGroup group
	groupRowExists := b.database.Select("id").First(&existingGroup, "id = ?", groupID).Error == nil

	// If the final state is that the group is deleted, delete the group
	if finalState.deletedBy != nil {
		// Determine if the actor who deleted this group was ever not an admin and collect any updates about their admin status
		alwaysAnAdmin := true
		ugsWithAdminStatusSideEffects := []updateGroup{}
		supportingIDs := []ID{}
		for _, gs := range cs.history {
			if !gs.isAdmin(finalState.deletedBy.Actor) {
				alwaysAnAdmin = false
			}

			if gs.ug.Type == updateGroupTypeInviteUser || gs.ug.Type == updateGroupTypeRemoveUser || gs.ug.Type == updateGroupTypePromoteAdmin || gs.ug.Type == updateGroupTypeDemoteAdmin {
				ugsWithAdminStatusSideEffects = append(ugsWithAdminStatusSideEffects, gs.ug)
				supportingIDs = append(supportingIDs, gs.ug.ID)
			} else if gs.ug.Type == updateGroupTypeRespondToInvite && gs.ug.Actor == finalState.deletedBy.Actor {
				supportingIDs = append(supportingIDs, gs.ug.ID)
			}
		}

		// Persist a durable tombstone so replaying pre-deletion frames cannot resurrect the group
		if alwaysAnAdmin {
			b.saveDepartedGroup(groupID, *finalState.deletedBy, nil)
		} else {
			b.saveDepartedGroup(groupID, *finalState.deletedBy, supportingIDs)
		}

		if groupRowExists {
			// Attach a custom scope to this update group
			err = b.createCustomScopeFromGroup(groupID)
			if err == nil {
				err = b.database.Model(&updateGroup{}).Where("id = ?", finalState.deletedBy.ID).Select("custom_scope").Update("custom_scope", groupID).Error
				if err != nil {
					log.WithFields(log.Fields{
						"update_group_id": finalState.deletedBy.ID,
						"error":           err.Error(),
					}).Fatal("error updating custom scope on update group")
				}
			} else {
				log.WithFields(log.Fields{
					"update_group_id": finalState.deletedBy.ID,
					"error":           err.Error(),
				}).Error("error creating custom scope for update group")
			}

			// If this actor was ever not an admin, we need to preserve the history
			if !alwaysAnAdmin {
				// Find the custom scope we just created
				var cs customScope
				err = b.database.First(&cs, "id = ?", groupID).Error
				if err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						log.WithFields(log.Fields{
							"id": groupID,
						}).Warn("cannot find custom scope that was just created")
					} else {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Fatal("database error querying for custom scope")
					}
				} else {
					devIDs := cs.deviceIDs()

					for _, ug := range ugsWithAdminStatusSideEffects {
						allDelivered := true
						for _, devID := range devIDs {
							if b.devicePool.isRevoked(devID) {
								continue
							}
							if !b.isDeliveredTo(&ug, devID) {
								allDelivered = false
							}
						}

						if !allDelivered {
							err = b.database.Model(&ug).Select("custom_scope").Update("custom_scope", groupID).Error
							if err != nil {
								log.WithFields(log.Fields{
									"update_group_id": ug.ID,
									"error":           err.Error(),
								}).Fatal("error updating custom scope on update group")
							}
						}
					}
				}
			}

			// Inform the UI
			b.emit(GroupDeleted{
				Group: groupID,
				Actor: finalState.ug.Actor,
			})
		}

		// Delete the group
		delete(b.consensusStore.groups, groupID)
		return b.database.Delete(&initialGroup).Error
	}

	// If the final state involves us being removed from the group, delete the group
	if finalState.removedBy != nil {
		// Persist a durable tombstone so replaying pre-departure frames cannot resurrect the group.
		// If another user removed us and was not always an admin, also keep their membership/admin chain.
		var supportingIDs []ID
		if finalState.removedBy.Actor != b.currentUserID() {
			alwaysAnAdmin := true
			for _, gs := range cs.history {
				if !gs.isAdmin(finalState.removedBy.Actor) {
					alwaysAnAdmin = false
				}
				if gs.ug.Type == updateGroupTypeInviteUser || gs.ug.Type == updateGroupTypeRemoveUser || gs.ug.Type == updateGroupTypePromoteAdmin || gs.ug.Type == updateGroupTypeDemoteAdmin {
					supportingIDs = append(supportingIDs, gs.ug.ID)
				} else if gs.ug.Type == updateGroupTypeRespondToInvite && gs.ug.Actor == finalState.removedBy.Actor {
					supportingIDs = append(supportingIDs, gs.ug.ID)
				}
			}
			if alwaysAnAdmin {
				supportingIDs = nil
			}
		}
		b.saveDepartedGroup(groupID, *finalState.removedBy, supportingIDs)

		if groupRowExists {
			if finalState.removedBy.CustomScope == NilID {
				// Attach a custom scope to this update group
				err = b.createCustomScopeFromGroup(groupID)
				if err == nil {
					err = b.database.Model(&updateGroup{}).Where("id = ?", finalState.removedBy.ID).Select("custom_scope").Update("custom_scope", groupID).Error
					if err != nil {
						log.WithFields(log.Fields{
							"update_group_id": finalState.removedBy.ID,
							"error":           err.Error(),
						}).Fatal("error updating custom scope on update group")
					}
				} else {
					log.WithFields(log.Fields{
						"update_group_id": finalState.removedBy.ID,
						"error":           err.Error(),
					}).Error("error creating custom scope for update group")
				}
			}

			// Inform the UI
			b.emit(RemovedFromGroup{
				Group: groupID,
				Actor: finalState.removedBy.Actor,
			})
		}

		// Delete the group
		delete(b.consensusStore.groups, groupID)
		return b.database.Delete(&initialGroup).Error
	}

	if !finalState.isMember(b.currentUserID()) && !finalState.isInvited(b.currentUserID()) {
		// We are neither a member nor invited, and have not blocked, left or deleted the group, so our invitation has
		// been rolled back by consensus
		b.rollbackInvitedGroup(groupID)
		return nil
	}

	// If we are only invited (not a member) and hold a departure/deletion tombstone at or after this
	// invite's timestamp, treat it as a stale pre-departure replay (e.g. Invite without Accept) and drop it
	// without clearing the tombstone.
	if !finalState.isMember(b.currentUserID()) && finalState.isInvited(b.currentUserID()) {
		var dg departedGroup
		if dgErr := b.database.First(&dg, "group_id = ?", groupID).Error; dgErr == nil {
			if finalState.invitedAt <= dg.DepartureTimestamp {
				delete(b.consensusStore.groups, groupID)
				return b.database.Delete(&initialGroup).Error
			}
		} else if !errors.Is(dgErr, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    dgErr.Error(),
			}).Fatal("database error looking up departed group tombstone")
		}
	}

	// Consensus confirmed we are legitimately a member or newly re-invited, so clean up any previous
	// departure custom scope or tombstone for this group.
	if err = b.rescopeIfReAddedToGroup(groupID, canonical); err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Error("error cleaning up custom scopes when re-added to group")
	}

	// Find any non-canonical update groups that have been applied and mark them as not applied roll them back in the UI
	for _, ug := range ugs {
		if _, ok := canonical[ug.ID]; !ok {
			if ug.Applied {
				// Forgetting that it was shown is what lets it be shown again should consensus bring it back
				err := b.database.Model(&ug).Select("applied", "notified").Updates(map[string]interface{}{"applied": false, "notified": false}).Error
				if err != nil {
					return err
				}
				b.emit(DeleteItem{ID: ug.ID})
			}
		}
	}

	// If there was a failed attempt to delete the group, clear all delivery records once in order to restore the group
	// for any devices that applied the deletion
	var failedDelete updateGroup
	err = b.database.
		Select("id", "MAX(timestamp)").
		Where("target = ? AND type = ? AND applied = false", groupID, updateGroupTypeDelete).
		Find(&failedDelete).
		Error
	if err == nil {
		b.clearDeliveryRecordsForFailedDelete(groupID, failedDelete.ID, followUp)
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error looking for unapplied update group delete")
	}

	// If an unapplied RemoveUser or RevokeInvite targets a user who is still a member or invitee in
	// the final state, clear that user's group delivery records once so any device that provisionally
	// applied the removal receives the group history and self-heals.
	var failedRemovals []updateGroup
	err = b.database.
		Select("id", "type", "data").
		Where("target = ? AND type IN ? AND applied = false AND delivery_cleared = false AND custom_scope = ?",
			groupID, []uint16{updateGroupTypeRemoveUser, updateGroupTypeRevokeInvite}, NilID).
		Find(&failedRemovals).
		Error
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error looking for unapplied group removals")
	}
	clearedRemovalUsers := map[ID]bool{}
	for _, fr := range failedRemovals {
		targetUserID, parseErr := IDFromBytes(fr.Data)
		if parseErr != nil {
			continue
		}
		if !finalState.isMember(targetUserID) && !finalState.isInvited(targetUserID) {
			continue
		}
		if err = b.database.Model(&updateGroup{}).Where("id = ?", fr.ID).Select("delivery_cleared").Update("delivery_cleared", true).Error; err != nil {
			log.WithFields(log.Fields{
				"group_id":        groupID,
				"update_group_id": fr.ID,
				"error":           err.Error(),
			}).Fatal("database error marking failed removal delivery cleared")
		}
		if clearedRemovalUsers[targetUserID] {
			continue
		}
		clearedRemovalUsers[targetUserID] = true
		b.clearGroupDeliveryRecordsForUser(targetUserID, groupID)
		if followUp != nil {
			followUp.referenceGroup = true
		} else {
			b.referenceAllOnlineDevicesInGroup(groupID)
		}
	}

	// If an unapplied SetClearBefore was rejected by consensus, clear delivery records once for group
	// messages (and their attachments) up to that timestamp so any device that provisionally pruned
	// those messages recovers them via the reference flow.
	var failedClears []updateGroup
	err = b.database.
		Select("id", "timestamp").
		Where("target = ? AND type = ? AND applied = false AND delivery_cleared = false AND custom_scope = ?",
			groupID, updateGroupTypeSetClearBefore, NilID).
		Find(&failedClears).
		Error
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error looking for unapplied group clear-history updates")
	}
	maxFailedClear := int64(0)
	for _, fc := range failedClears {
		if err = b.database.Model(&updateGroup{}).Where("id = ?", fc.ID).Select("delivery_cleared").Update("delivery_cleared", true).Error; err != nil {
			log.WithFields(log.Fields{
				"group_id":        groupID,
				"update_group_id": fc.ID,
				"error":           err.Error(),
			}).Fatal("database error marking failed clear delivery cleared")
		}
		if fc.Timestamp > maxFailedClear {
			maxFailedClear = fc.Timestamp
		}
	}
	if maxFailedClear > 0 {
		b.clearGroupMessageDeliveryRecordsBefore(groupID, maxFailedClear)
		if followUp != nil {
			followUp.referenceGroup = true
		} else {
			b.referenceAllOnlineDevicesInGroup(groupID)
		}
	}

	// If this group contains a blocked user, leave the group if we're in it, or reject it if we're invited
	hasBlockedUser := false
	for _, userID := range finalState.users {
		if b.blockedUser(userID) {
			hasBlockedUser = true
			break
		}
	}
	for _, userID := range finalState.invites {
		if b.blockedUser(userID) {
			hasBlockedUser = true
			break
		}
	}
	if hasBlockedUser {
		// Create an update to block or leave the group depending on our status
		var injectedUpdate updateGroup
		if finalState.isMember(b.currentUserID()) {
			currentUserID := b.currentUserID()
			injectedUpdate = updateGroup{
				Nonce:     newNonce(),
				Actor:     b.currentUserID(),
				Target:    groupID,
				Timestamp: b.nowUnix(),
				Type:      updateGroupTypeRemoveUser,
				Data:      currentUserID[:],
			}
		} else {
			injectedUpdate = updateGroup{
				Nonce:     newNonce(),
				Actor:     b.currentUserID(),
				Target:    groupID,
				Timestamp: b.nowUnix(),
				Type:      updateGroupTypeRespondToInvite,
				Data:      []byte{rejectInvite},
			}
		}
		// Create a custom scope since we are not going to keep this group on disk
		scope := customScope{
			ID:      groupID,
			Devices: strings.Join(finalState.scope(), ","),
		}
		err = b.database.Create(&scope).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error saving custom scope")
		}
		injectedUpdate.CustomScope = scope.ID

		// Derive the ID from the content (including the signer), as every update group's is, then sign it
		injectedUpdate.Signer = b.localDeviceID
		injectedUpdate.ID = injectedUpdate.generateID()
		wirePayload, err := msgpack.Marshal(injectedUpdate)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error marshalling group update")
		}
		sig := b.signFrame(typeUpdateGroup, wirePayload)

		// Save the update and its signature atomically
		err = b.database.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&injectedUpdate).Error; err != nil {
				return err
			}
			return saveSignature(tx, sig, injectedUpdate.ID)
		})
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error saving update group")
		}

		// Push it onto the canonical stack
		err = cs.push(injectedUpdate)
		if err != nil {
			log.Error("error pushing group invite auto-injected update into canonical stack")
		} else {
			// Broadcast it and recursively set the state
			b.broadcast(&injectedUpdate)
			return b.setRollbacksApplicationsAndGroupState(groupID, cs, append(ugs, injectedUpdate), followUp)
		}

	}

	// If we're invited, check our policy for automatically accepting group invites, and act on it if needed
	if finalState.isInvited(b.currentUserID()) {
		// Make sure that if we've set this setting before, we're only using the setting if it was set before this invite.
		// This prevents changing the setting from retroactively causing any invites to be accepted.
		if ts := b.lastAutoJoinGroupSettingChange(); ts == 0 || ts < finalState.invitedAt {
			u, ok := b.currentUser()
			if !ok {
				log.Error("current user doesn't exist when updating group state")
				return errUserNotFound
			}

			unacceptedUsers := false
			for _, userID := range finalState.users {
				var test user
				err := b.database.Select("accepted").Take(&test, "id = ?", userID).Error
				if err != nil {
					unacceptedUsers = true
				} else if !test.Accepted {
					unacceptedUsers = true
				}
			}
			for _, userID := range finalState.invites {
				var test user
				err := b.database.Select("accepted").Take(&test, "id = ?", userID).Error
				if err != nil {
					unacceptedUsers = true
				} else if !test.Accepted {
					unacceptedUsers = true
				}
			}

			if u.ProfileSettings.AutoJoinGroups == AlwaysAutoJoinGroups || (u.ProfileSettings.AutoJoinGroups == OnlyAutoJoinGroupsWithNoNewUsers && !unacceptedUsers) {
				// Place the auto-accept strictly after the invite's timestamp so same-second hash tie-breaks
				// never sort the acceptance ahead of the invite that introduced our device into the group.
				acceptTS := b.nowUnix()
				if acceptTS == finalState.invitedAt {
					acceptTS++
				}
				// Create an update group to auto-accept
				accept := updateGroup{
					Nonce:     newNonce(),
					Actor:     b.currentUserID(),
					Target:    groupID,
					Timestamp: acceptTS,
					Type:      updateGroupTypeRespondToInvite,
					Data:      []byte{acceptInvite},
				}
				accept.Signer = b.localDeviceID
				accept.ID = accept.generateID()
				wirePayload, err := msgpack.Marshal(accept)
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("error marshalling group update")
				}
				sig := b.signFrame(typeUpdateGroup, wirePayload)

				err = b.database.Transaction(func(tx *gorm.DB) error {
					if err := tx.Create(&accept).Error; err != nil {
						return err
					}
					return saveSignature(tx, sig, accept.ID)
				})
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error saving update group")
				}

				b.acceptUsersOf(finalState)

				err = cs.push(accept)
				if err != nil {
					log.Error("error pushing group invite auto-accept into canonical stack")
					b.broadcast(&accept)
				} else {
					// Write the group row first so b.broadcast finds the group's members instead of falling back to sync scope.
					err = b.setRollbacksApplicationsAndGroupState(groupID, cs, append(ugs, accept), followUp)
					b.broadcast(&accept)
					return err
				}
			}
		}
	}

	err = b.writeGroupStateToDatabase(initialGroup, allUsers, finalState, ugsToNotify, myGroupAwareness, userInvitedAt, followUp)
	if err != nil {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": groupID,
		}).Error("error updating group consensus")
		return err
	}

	// Clear delivery records for newly invited users (so a previously departed user who is re-invited
	// receives the full group history again) without wiping delivery records while a user is departed,
	// which would cause getUpdateGroupsToOffer to re-offer pre-departure updates without a group creation.
	for userID := range newlyInvitedUsers {
		b.clearGroupDeliveryRecordsForUser(userID, groupID)
	}

	return nil
}

func (b *Bounce) setGroupStateInDatabase(initialGroup group, allUsers []user, gs groupState, ugsToNotify []updateGroup) error {
	return b.writeGroupStateToDatabase(initialGroup, allUsers, gs, ugsToNotify, 0, nil, nil)
}

func (b *Bounce) writeGroupStateToDatabase(initialGroup group, allUsers []user, gs groupState, ugsToNotify []updateGroup, baseIntroTime int64, userInvitedAt map[ID]int64, followUp *consensusWriteFollowUp) error {
	if baseIntroTime <= 0 {
		baseIntroTime = gs.invitedAt
	}
	if baseIntroTime <= 0 {
		baseIntroTime = initialGroup.CreatedAt
	}
	newUsers := make(map[ID]bool)
	for _, u := range allUsers {
		introTime := baseIntroTime
		if invitedAt := userInvitedAt[u.ID]; invitedAt > introTime {
			introTime = invitedAt
		}
		if followUp != nil {
			created, ok := b.saveCarriedUser(u, initialGroup.ID, introTime)
			newUsers[u.ID] = created
			if ok {
				followUp.carriedUsers = append(followUp.carriedUsers, u)
			}
		} else {
			newUsers[u.ID] = b.createNewUserIfNeeded(u, initialGroup.ID, introTime)
		}
	}
	var g group
	err := b.database.Preload(clause.Associations).Where("id = ?", initialGroup.ID).First(&g).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			g = initialGroup
			err = b.database.Omit("Users.*").Create(&initialGroup).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error":    err.Error(),
					"group_id": initialGroup.ID,
				}).Error("error creating group")
				return err
			}
			if followUp != nil {
				followUp.groupCreated = true
			} else {
				b.groupConnectionDesired(g.ID)
			}

			// Do not notify when syncing a group we created, unless someone else has
			// since invited or re-added us to it.
			selfCreated := initialGroup.CreatedBy == b.currentUserID() && (gs.invitedBy == NilID || gs.invitedBy == b.currentUserID())
			if !selfCreated {
				deferToAnotherDevice := !b.ephemeral.uiIsInForeground.Load() && b.ephemeral.anotherDeviceIsActive.Load()
				if !deferToAnotherDevice && b.waitingForInitialSyncFrom() == NilID {
					if gs.isMember(b.currentUserID()) {
						b.emit(PostNotification{
							ID:         initialGroup.ID.String(),
							Kind:       NotificationGroupAdded,
							OpenThread: initialGroup.ID.String(),
							Icon:       []byte{},
							GroupName:  initialGroup.Name,
						})
					} else {
						b.emit(PostNotification{
							ID:         initialGroup.ID.String(),
							Kind:       NotificationGroupInvited,
							OpenThread: initialGroup.ID.String(),
							Icon:       []byte{},
							GroupName:  initialGroup.Name,
						})
					}
				}
			}
		} else {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": initialGroup.ID,
			}).Fatal("database error looking up group")
		}
	}
	b.updateLastGroupActivity(initialGroup.ID, gs.ug.Timestamp)

	// Prune cleared messages
	if gs.clearBefore > 0 {
		b.pruneMessagesBeforeClear(gs.clearBefore, g.ID)
	}

	// Set fields
	if g.Name != gs.name {
		err := b.database.Model(&g).Select("name").Update("name", gs.name).Error
		if err != nil {
			return err
		}
	}
	if g.Retention != gs.retention {
		err := b.database.Model(&g).Select("retention").Update("retention", gs.retention).Error
		if err != nil {
			return err
		}
	}
	if g.ClearBefore != gs.clearBefore {
		if gs.clearBefore < g.ClearBefore && followUp != nil {
			followUp.retryRefusedRefs = true
		}
		err := b.database.Model(&g).Select("clear_before").Update("clear_before", gs.clearBefore).Error
		if err != nil {
			return err
		}
	}
	if g.MutedUntil != gs.mutedUntil {
		err := b.database.Model(&g).Select("muted_until").Update("muted_until", gs.mutedUntil).Error
		if err != nil {
			return err
		}
	}
	if g.RestrictUserManagement != gs.userManagementRestricted {
		err := b.database.Model(&g).Select("restrict_user_management").Update("restrict_user_management", gs.userManagementRestricted).Error
		if err != nil {
			return err
		}
	}
	if g.RestrictGroupEdits != gs.editingRestricted {
		err := b.database.Model(&g).Select("restrict_group_edits").Update("restrict_group_edits", gs.editingRestricted).Error
		if err != nil {
			return err
		}
	}
	if g.RestrictPosting != gs.postingRestricted {
		err := b.database.Model(&g).Select("restrict_posting").Update("restrict_posting", gs.postingRestricted).Error
		if err != nil {
			return err
		}
	}
	if g.InvitedBy != gs.invitedBy {
		err := b.database.Model(&g).Select("invited_by").Update("invited_by", gs.invitedBy).Error
		if err != nil {
			return err
		}
	}
	if g.InvitedAt != gs.invitedAt {
		err := b.database.Model(&g).Select("invited_at").Update("invited_at", gs.invitedAt).Error
		if err != nil {
			return err
		}
	}
	if g.AcceptedAt != gs.acceptedAt {
		err := b.database.Model(&g).Select("accepted_at").Update("accepted_at", gs.acceptedAt).Error
		if err != nil {
			return err
		}
	}

	// Set group members
	for _, u := range g.Users {
		if !gs.isMember(u.ID) {
			err := b.database.Exec("DELETE FROM group_users WHERE group_id = ? AND user_id = ?", g.ID, u.ID).Error
			if err != nil {
				return err
			}
		}
	}
	finalUsers := []User{}
	for _, userID := range gs.users {
		var u user
		err := b.database.First(&u, "id = ?", userID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"error":   err.Error(),
					"user_id": userID,
				}).Error("group final state contains user not in database")
				continue
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up user")
			}
		}
		finalUsers = append(finalUsers, u.exportedUser())

		if !b.userIsInGroup(g.ID, userID) {
			err = b.database.Exec("INSERT INTO group_users VALUES(?, ?)", g.ID, userID).Error
			if err != nil {
				if !errors.Is(err, gorm.ErrDuplicatedKey) {
					return err
				}
			}
		}
	}

	// Set the image history
	imageIDStrings := []string{}
	for _, imageID := range gs.images {
		imageIDStrings = append(imageIDStrings, imageID.String())
	}
	err = b.database.Model(&g).Select("images").Update("images", strings.Join(imageIDStrings, ",")).Error
	if err != nil {
		return err
	}
	for _, imageID := range gs.images {
		b.activateReferencedFile(imageID)
	}

	// Set group admins
	admins, err := parseIDList(g.Admins)
	if err != nil {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": g.ID,
		}).Error("skipping invalid IDs in group admin list")
	}
	for _, adminID := range admins {
		if !gs.isAdmin(adminID) {
			b.removeGroupAdmin(g.ID, adminID)
		}
	}
	for _, adminID := range gs.admins {
		if !b.isGroupAdmin(g.ID, adminID) {
			b.addGroupAdmin(g.ID, adminID)
		}
	}

	// Set the invited users
	invited, err := parseIDList(g.Invites)
	if err != nil {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": g.ID,
		}).Error("skipping invalid IDs in group invite list")
	}
	for _, invitedID := range invited {
		if !gs.isInvited(invitedID) {
			b.removeGroupInvite(g.ID, invitedID)
		}
	}
	finalInvites := []User{}
	for _, invitedID := range gs.invites {
		if !b.isInvited(g.ID, invitedID) {
			b.addGroupInvite(g.ID, invitedID)
		}

		var u user
		err := b.database.First(&u, "id = ?", invitedID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"error":   err.Error(),
					"user_id": invitedID,
				}).Error("group final state contains invited user not in database")
				continue
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up user")
			}
		}
		finalInvites = append(finalInvites, u.exportedUser())
	}

	// Set blocked users
	for _, blockedID := range gs.blockedUsers {
		if !b.isBlockedFromGroup(g.ID, blockedID) {
			b.blockUserFromGroup(g.ID, blockedID)
		}
	}

	// Set the read receipt and typing indicator overrides
	if g.ReadReceiptsOverridden != gs.readReceiptsOverridden {
		err := b.database.Model(&g).Select("read_receipts_overridden").Update("read_receipts_overridden", gs.readReceiptsOverridden).Error
		if err != nil {
			return err
		}
	}
	if g.ReadReceiptsEnabled != gs.readReceiptsEnabled {
		err := b.database.Model(&g).Select("read_receipts_enabled").Update("read_receipts_enabled", gs.readReceiptsEnabled).Error
		if err != nil {
			return err
		}
	}
	if g.TypingIndicatorsOverridden != gs.typingIndicatorsOverridden {
		err := b.database.Model(&g).Select("typing_indicators_overridden").Update("typing_indicators_overridden", gs.typingIndicatorsOverridden).Error
		if err != nil {
			return err
		}
	}
	if g.TypingIndicatorsEnabled != gs.typingIndicatorsEnabled {
		err := b.database.Model(&g).Select("typing_indicators_enabled").Update("typing_indicators_enabled", gs.typingIndicatorsEnabled).Error
		if err != nil {
			return err
		}
	}

	// Mark every update group and group message that occurred before the last time we accepted the invite as having already been seen
	if gs.acceptedAt != 0 {
		err := b.database.Exec("UPDATE update_groups SET seen = true WHERE target = ? AND timestamp < ?", g.ID, gs.acceptedAt).Error
		if err != nil {
			log.WithFields(log.Fields{
				"group_id": g.ID,
				"error":    err.Error(),
			}).Error("error marking update groups that occurred before accepting the group as seen")
		}
		err = b.database.Exec("UPDATE group_messages SET seen = true WHERE destination = ? AND written_at < ?", g.ID, gs.acceptedAt).Error
		if err != nil {
			log.WithFields(log.Fields{
				"group_id": g.ID,
				"error":    err.Error(),
			}).Error("error marking group messages that occurred before accepting the group as seen")
		}
	}

	batch := make([]Event, 0, 1+len(ugsToNotify))
	batch = append(batch, SetGroupState{Group: Group{
		ID:                             g.ID,
		Name:                           g.Name,
		Images:                         gs.images,
		Users:                          finalUsers,
		Admins:                         gs.admins,
		Invites:                        finalInvites,
		InvitedBy:                      gs.invitedBy,
		InvitedAt:                      gs.invitedAt,
		AcceptedAt:                     gs.acceptedAt,
		BlockedUsers:                   gs.blockedUsers,
		Retention:                      g.Retention,
		MutedUntil:                     g.MutedUntil,
		LastActivity:                   g.LastActivity,
		CreatedBy:                      g.CreatedBy,
		CreatedAt:                      g.CreatedAt,
		RestrictUserManagement:         g.RestrictUserManagement,
		RestrictGroupEdits:             g.RestrictGroupEdits,
		RestrictPosting:                g.RestrictPosting,
		OverrideReadReceiptSetting:     g.ReadReceiptsOverridden,
		ReadReceiptsEnabled:            g.ReadReceiptsEnabled,
		OverrideTypingIndicatorSetting: g.TypingIndicatorsOverridden,
		TypingIndicatorsEnabled:        g.TypingIndicatorsEnabled,
	}})
	for _, ug := range ugsToNotify {
		if gs.acceptedAt != 0 && ug.Timestamp < gs.acceptedAt {
			ug.Seen = true
		}
		if ev, ok := updateGroupEvent(ug); ok {
			batch = append(batch, ev)
		}
	}
	b.emit(batch...)

	for id, created := range newUsers {
		if created {
			if followUp != nil {
				followUp.newUserIDs = append(followUp.newUserIDs, id)
			} else {
				b.locks.updateDM.Lock()
				b.updateDMState(id)
				b.locks.updateDM.Unlock()
			}
		}
	}

	if followUp != nil {
		followUp.referenceGroup = true
	} else {
		b.referenceAllOnlineDevicesInGroup(g.ID)
	}

	return nil
}

func (b *Bounce) saveCarriedUser(u user, groupID ID, introducedAt int64) (bool, bool) {
	if u.ID == b.currentUserID() {
		return false, false
	}

	// Ensure the user is valid
	if err := validUserRecord(u); err != nil {
		log.WithFields(log.Fields{
			"user_id": u.ID,
			"error":   err.Error(),
		}).Warn("refusing to save user with invalid user record")
		return false, false
	}
	if !b.hasValidDeviceGroup(u) {
		log.WithFields(log.Fields{
			"user_id": u.ID,
		}).Warn("refusing to save user with invalid device group")
		return false, false
	}

	b.saveCarriedDevices(u.Devices)
	u.IntroductionMethod = userIntroductionGroup
	if introducedAt <= 0 {
		introducedAt = time.Now().Unix()
	}
	u.IntroductionTime = introducedAt
	u.IntroductionMetadata = groupID
	u.EncryptedDevices = ""
	u.KEMGeneration = 0
	u.PublicKEMKey = nil
	res := b.database.Clauses(clause.OnConflict{DoNothing: true}).Omit("Devices").Create(&u)
	if res.Error != nil {
		log.WithFields(log.Fields{
			"error": res.Error.Error(),
		}).Error("error saving user that is being added to a group")
		return false, false
	}
	if res.RowsAffected == 1 {
		for _, imageID := range u.images() {
			b.activateReferencedFile(imageID)
		}
	}

	return res.RowsAffected == 1, true
}

func (b *Bounce) createNewUserIfNeeded(u user, groupID ID, introducedAt int64) bool {
	created, ok := b.saveCarriedUser(u, groupID, introducedAt)
	if !ok {
		return false
	}

	b.applyCarriedDeviceRevocations(NilID, u)
	b.applyCarriedUserUpdates(NilID, u)

	// Attempt to make a connection to the user
	b.userConnectionDesired(u.ID)

	return created
}

func (b *Bounce) clearGroupDeliveryRecordsForUser(userID, groupID ID) {
	b.locks.deliveryRecord.Lock()
	defer b.locks.deliveryRecord.Unlock()

	// Get the user
	var u user
	err := b.database.Preload(clause.Associations).Where("id = ?", userID).First(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"user_id":  userID,
			}).Error("user not found when attempting to delete delivery records for group user was removed from")
			return
		} else {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error looking up user")
		}
	}

	// Get the images in the group
	var g group
	err = b.database.Select("images").Where("id = ?", groupID).Find(&g).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"user_id":  userID,
			}).Error("group not found when attempting to delete delivery records for group user was removed from")
			return
		} else {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error looking up group")
		}
	}
	imageHistory, err := parseIDList(g.Images)
	if err != nil {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": groupID,
		}).Error("skipping invalid IDs in group image list")
	}

	// Delete all delivery records for this user for items in this group, and send the removal directly
	for _, dev := range u.Devices {
		// Delete the delivery records for each group message
		gms := []groupMessage{}
		err = b.database.Select("id").Where("destination = ?", groupID).Find(&gms).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Fatal("database error looking up all group messages for a group")
		}
		for _, gm := range gms {
			err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id = ?", dev.ID, typeGroupMessage, gm.ID).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error":    err.Error(),
					"user_id":  userID,
					"group_id": groupID,
				}).Fatal("database error deleting delivery records")
			}

			// Clear delivery records for any files associated with this message
			fas := []fileAttachment{}
			err = b.database.Select("file_id").Where("message_id = ?", gm.ID).Find(&fas).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up all file attachments for a message")
			}
			for _, fa := range fas {
				offers := []chunkOffer{}
				err := b.database.Select("id").Where("file_id = ?", fa.FileID).Find(&offers).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error":    err.Error(),
						"user_id":  userID,
						"group_id": groupID,
					}).Fatal("database error deleting delivery records")
				}
				for _, offer := range offers {
					err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id = ?", dev.ID, typeChunkOffer, offer.ID).Error
					if err != nil {
						log.WithFields(log.Fields{
							"error":    err.Error(),
							"user_id":  userID,
							"group_id": groupID,
						}).Fatal("database error deleting delivery records")
					}
				}

				err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id = ?", dev.ID, typeFile, fa.FileID).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error":    err.Error(),
						"user_id":  userID,
						"group_id": groupID,
					}).Fatal("database error deleting delivery records")
				}
			}

			ias := []imageAttachment{}
			err = b.database.Select("file_id").Where("message_id = ?", gm.ID).Find(&ias).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up all image attachments for a message")
			}
			for _, ia := range ias {
				offers := []chunkOffer{}
				err := b.database.Select("id").Where("file_id = ?", ia.FileID).Find(&offers).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error":    err.Error(),
						"user_id":  userID,
						"group_id": groupID,
					}).Fatal("database error deleting delivery records")
				}
				for _, offer := range offers {
					err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id = ?", dev.ID, typeChunkOffer, offer.ID).Error
					if err != nil {
						log.WithFields(log.Fields{
							"error":    err.Error(),
							"user_id":  userID,
							"group_id": groupID,
						}).Fatal("database error deleting delivery records")
					}
				}

				err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id = ?", dev.ID, typeFile, ia.FileID).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error":    err.Error(),
						"user_id":  userID,
						"group_id": groupID,
					}).Fatal("database error deleting delivery records")
				}
			}
		}

		// Delete the delivery records for each update group
		ugs := []updateGroup{}
		err = b.database.Select("id").Where("target = ?", groupID).Find(&ugs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Fatal("database error looking up all updates for a group")
		}
		for _, ugToDelete := range ugs {
			// Find any confirmations for this update group
			var confirmations []confirmation
			err = b.database.Select("id").Where("update_group_id = ?", ugToDelete.ID).Find(&confirmations).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error":    err.Error(),
					"group_id": groupID,
				}).Fatal("database error looking up all confirmations for an update group")
			}
			for _, c := range confirmations {
				err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id = ?", dev.ID, typeConfirmation, c.ID).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error":    err.Error(),
						"user_id":  userID,
						"group_id": groupID,
					}).Fatal("database error deleting delivery records")
				}
			}

			// Delete the delivery records for the update group
			err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id = ?", dev.ID, typeUpdateGroup, ugToDelete.ID).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error":    err.Error(),
					"user_id":  userID,
					"group_id": groupID,
				}).Fatal("database error deleting delivery records")
			}
		}

		// Delete the delivery records for the original group creation
		err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id = ?", dev.ID, typeGroupCreation, groupID).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"user_id":  userID,
				"group_id": groupID,
			}).Fatal("database error deleting delivery records")
		}

		// Clear delivery records for any files or file related frames for this group
		err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id IN (?)", dev.ID, typeFile, imageHistory).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"user_id":  userID,
				"group_id": groupID,
			}).Fatal("database error deleting delivery records")
		}

		for _, img := range imageHistory {
			offers := []chunkOffer{}
			err := b.database.Select("id").Where("file_id = ?", img).Find(&offers).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error":    err.Error(),
					"user_id":  userID,
					"group_id": groupID,
				}).Fatal("database error deleting delivery records")
			}
			for _, offer := range offers {
				err = b.database.Exec("DELETE FROM delivery_records WHERE destination = ? AND frame_type = ? AND frame_id = ?", dev.ID, typeChunkOffer, offer.ID).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error":    err.Error(),
						"user_id":  userID,
						"group_id": groupID,
					}).Fatal("database error deleting delivery records")
				}
			}
		}
	}
	b.locks.deliveryClearGen.Add(1)
}

func (b *Bounce) pruneMessagesBeforeClear(clearBefore int64, groupID ID) {
	gms := []groupMessage{}
	err := b.database.Select("id").Where("written_at <= ? AND destination = ?", clearBefore, groupID).Find(&gms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting group messages to delete while clearing chat history")
	}
	for _, gm := range gms {
		err := b.database.Delete(&gm).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"id":    gm.ID,
			}).Fatal("error deleting group message while clearing chat history")
		}
		b.emit(DeleteItem{ID: gm.ID})
	}
}

func (b *Bounce) clearGroupMessageDeliveryRecordsBefore(groupID ID, clearBefore int64) {
	b.locks.deliveryRecord.Lock()
	defer b.locks.deliveryRecord.Unlock()

	gms := []groupMessage{}
	err := b.database.Select("id").Where("destination = ? AND written_at <= ?", groupID, clearBefore).Find(&gms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": groupID,
		}).Fatal("database error selecting group messages to clear delivery records")
	}
	for _, gm := range gms {
		if err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeGroupMessage, gm.ID).Error; err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Fatal("database error clearing delivery records for group message")
		}

		fas := []fileAttachment{}
		if err = b.database.Select("file_id").Where("message_id = ?", gm.ID).Find(&fas).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up file attachments while clearing delivery records")
		}
		for _, fa := range fas {
			offers := []chunkOffer{}
			if err = b.database.Select("id").Where("file_id = ?", fa.FileID).Find(&offers).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up chunk offers while clearing delivery records")
			}
			for _, offer := range offers {
				if err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeChunkOffer, offer.ID).Error; err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error clearing delivery records for chunk offer")
				}
			}
			if err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeFile, fa.FileID).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error clearing delivery records for file")
			}
		}

		ias := []imageAttachment{}
		if err = b.database.Select("file_id").Where("message_id = ?", gm.ID).Find(&ias).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up image attachments while clearing delivery records")
		}
		for _, ia := range ias {
			offers := []chunkOffer{}
			if err = b.database.Select("id").Where("file_id = ?", ia.FileID).Find(&offers).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up chunk offers while clearing delivery records")
			}
			for _, offer := range offers {
				if err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeChunkOffer, offer.ID).Error; err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error clearing delivery records for chunk offer")
				}
			}
			if err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeFile, ia.FileID).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error clearing delivery records for file")
			}
		}
	}
	b.locks.deliveryClearGen.Add(1)
}

func (b *Bounce) clearDeliveryRecordsForFailedDelete(groupID, updateGroupID ID, followUp *consensusWriteFollowUp) {
	b.locks.deliveryRecord.Lock()
	defer b.locks.deliveryRecord.Unlock()

	// Check if we've already cleared delivery records as a result of this update group
	var g group
	err := b.database.Select("images", "delivery_records_cleared_for").Where("id = ?", groupID).Find(&g).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": groupID,
		}).Error("error finding group while clearing delivery records after failed delete")
		return
	}

	if g.DeliveryRecordsClearedFor != updateGroupID {
		// Store on the group that we've cleared delivery records as a result of this update group
		err = b.database.Model(&group{}).Where("id = ?", groupID).Select("delivery_records_cleared_for").Update("delivery_records_cleared_for", updateGroupID).Error
		if err != nil {
			log.WithFields(log.Fields{
				"group_id": groupID,
			}).Error("error updating delivery records cleared for field on group")
			return
		}

		// Clear all delivery records for this group's group creation
		err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeGroupCreation, groupID).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Fatal("database error deleting delivery records")
		}

		// Clear all delivery records for all update groups in this group
		var ugs []updateGroup
		err = b.database.Select("id").Where("target = ?", groupID).Find(&ugs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Fatal("database error getting all update groups")
		}
		for _, ug := range ugs {
			err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeUpdateGroup, ug.ID).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error":    err.Error(),
					"group_id": groupID,
				}).Fatal("database error deleting delivery records")

			}
		}

		// Clear all delivery records for all group messages in this group
		var gms []groupMessage
		err = b.database.Select("id").Where("destination = ?", groupID).Find(&gms).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Fatal("database error getting all group messages")
		}
		for _, gm := range gms {
			err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeGroupMessage, gm.ID).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error":    err.Error(),
					"group_id": groupID,
				}).Fatal("database error deleting delivery records")

			}

			// Clear delivery records for any files associated with this message
			fas := []fileAttachment{}
			err = b.database.Select("file_id").Where("message_id = ?", gm.ID).Find(&fas).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up all file attachments for a message")
			}
			for _, fa := range fas {
				err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeFile, fa.FileID).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error":    err.Error(),
						"group_id": groupID,
					}).Fatal("database error deleting delivery records")
				}
			}

			ias := []imageAttachment{}
			err = b.database.Select("file_id").Where("message_id = ?", gm.ID).Find(&ias).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up all image attachments for a message")
			}
			for _, ia := range ias {
				err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id = ?", typeFile, ia.FileID).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error":    err.Error(),
						"group_id": groupID,
					}).Fatal("database error deleting delivery records")
				}
			}
		}

		// Clear delivery records for any group images
		imageHistory, err := parseIDList(g.Images)
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Error("skipping invalid IDs in group image list")
		}
		err = b.database.Exec("DELETE FROM delivery_records WHERE frame_type = ? AND frame_id IN (?)", typeFile, imageHistory).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Fatal("database error deleting delivery records")
		}

		b.locks.deliveryClearGen.Add(1)
		followUp.referenceGroup = true
	}
}

func (b *Bounce) referenceAllOnlineDevicesInGroup(groupID ID) {
	// Get the current state of the group
	b.consensusStore.Lock()
	cs, ok := b.consensusStore.groups[groupID]
	if !ok {
		b.consensusStore.Unlock()
		log.WithFields(log.Fields{
			"group_id": groupID,
		}).Error("cannot reference online devices of group without consensus stack")
		return
	}
	gs, err := cs.top()
	if err != nil {
		b.consensusStore.Unlock()
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Error("cannot reference online devices of group without consensus stack")
		return
	}
	userIDs := make([]ID, 0, len(gs.users)+len(gs.invites))
	userIDs = append(userIDs, gs.users...)
	userIDs = append(userIDs, gs.invites...)
	b.consensusStore.Unlock()

	// Get all the device IDs for all these users' devices, excluding this device
	var deviceIDs []ID
	err = b.database.Table("devices").
		Select("id").
		Where("id != ? AND user_id IN (?)", b.localDeviceID, userIDs).
		Find(&deviceIDs).
		Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error getting device IDs in group")
	}

	// Send references to any online devices
	for _, devID := range deviceIDs {
		// TODO: check if blocked / revoked?
		rd := b.getRemoteDevice(devID)
		if rd.connectedSockets() >= 1 {
			b.scheduleSendReferences(devID)
		}
	}

	for _, devID := range b.onlineEncryptedDevicesInGroup(groupID) {
		b.scheduleSendReferences(devID)
	}
}

// rollbackInvitedGroup takes down a group whose invitation of us consensus has rolled back: its updates are kept
// for our sync devices under a sync scope, the group and everything hanging off it is deleted through its hooks,
// its consensus state is dropped, and the UI is told to remove the thread.  Called with the consensus store locked.
func (b *Bounce) rollbackInvitedGroup(groupID ID) {
	b.cleanupRolledBackInvite(groupID)
	delete(b.consensusStore.groups, groupID)
	b.emit(RollbackGroup{ID: groupID})
}

func (b *Bounce) cleanupRolledBackInvite(groupID ID) {
	id := b.createCustomScopeForSync()
	err := b.database.Model(&updateGroup{}).Where("target = ?", groupID).Select("custom_scope").Update("custom_scope", id).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error updating custom scope on update groups")
	}

	var g group
	err = b.database.First(&g, "id = ?", groupID).Error
	if err == nil {
		err = b.database.Delete(&g).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Error("error deleting rollback group")
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": groupID,
		}).Fatal("database error looking up group")
	} else {
		// Clear any keys bootstrapped from an early invite even if the group row was never created
		if err = b.database.Where("group_id = ?", groupID).Delete(&groupKey{}).Error; err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Error("error deleting group keys for rollback group")
		}
	}
}

func (b *Bounce) onlineEncryptedDevicesInGroup(groupID ID) []ID {
	ids := []ID{}

	var g group
	err := b.database.Preload(clause.Associations).Take(&g, "id = ?", groupID).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error getting group when collecting encrypted devices")
		return []ID{}
	}
	userIDs := []ID{}
	for _, u := range g.Users {
		userIDs = append(userIDs, u.ID)
	}
	invitedIDs, err := parseIDList(g.Invites)
	if err != nil {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": g.ID,
		}).Error("skipping invalid IDs in group invite list")
	}
	userIDs = append(userIDs, invitedIDs...)
	for _, userID := range userIDs {
		var u user
		err = b.database.Select("encrypted_devices").Take(&u, "id = ?", userID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"user_id": userID,
				}).Error("user not found in group")
				continue
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error getting encrypted devices from user")
			}
		}
		for _, devID := range u.encryptedDeviceIDs() {
			rd := b.getRemoteDevice(devID)
			if rd.connectedSockets() >= 1 {
				ids = append(ids, devID)
			}
		}
	}

	return ids
}
