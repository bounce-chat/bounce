package chat

import (
	"errors"

	log "github.com/sirupsen/logrus"
)

var errStackEmpty = errors.New("stack is empty")
var errInvalidDeviceGroup = errors.New("invalid device group")

type cachedInvite struct {
	userID           ID
	payloadDeviceIDs []ID
}

type canonicalStack struct {
	groupID                 ID
	myID                    ID
	addressMap              map[ID]ID
	revokedMap              map[ID]int64
	inviteCache             map[ID]cachedInvite
	history                 []groupState
	historyStash            []groupState
	hasExcluded             bool
	lowestExcludedTimestamp int64
}

func newCanonicalStack(initialState groupState, addressMap map[ID]ID, revokedMap map[ID]int64, groupID, myID ID) *canonicalStack {
	return &canonicalStack{
		groupID:     groupID,
		myID:        myID,
		addressMap:  addressMap,
		revokedMap:  revokedMap,
		inviteCache: map[ID]cachedInvite{},
		history:     []groupState{initialState},
	}
}

func advanceConfirmedMembership(top, updated groupState, ug updateGroup) ([]ID, []ID) {
	confirmedUsers := make([]ID, 0, len(top.confirmedUsers)+1)
	for _, id := range top.confirmedUsers {
		if updated.isMember(id) {
			confirmedUsers = append(confirmedUsers, id)
		}
	}
	confirmedInvites := make([]ID, 0, len(top.confirmedInvites)+1)
	for _, id := range top.confirmedInvites {
		if updated.isInvited(id) {
			confirmedInvites = append(confirmedInvites, id)
		}
	}
	if ug.Type == updateGroupTypeInviteUser {
		for _, id := range updated.invites {
			if !top.isInvited(id) && isMajorityConfirmed(ug, top.confirmedUsers) {
				confirmedInvites = append(confirmedInvites, id)
			}
		}
	}
	if ug.Type == updateGroupTypeRespondToInvite && !top.isMember(ug.Actor) && updated.isMember(ug.Actor) {
		if top.isConfirmedInvited(ug.Actor) || isMajorityConfirmed(ug, top.confirmedUsers) {
			confirmedUsers = append(confirmedUsers, ug.Actor)
		}
	}
	return confirmedUsers, confirmedInvites
}

func (cs *canonicalStack) refreshConfirmedMembers() {
	for i := 1; i < len(cs.history); i++ {
		cs.history[i].confirmedUsers, cs.history[i].confirmedInvites = advanceConfirmedMembership(
			cs.history[i-1],
			cs.history[i],
			cs.history[i].ug,
		)
	}
}

func (cs *canonicalStack) push(ug updateGroup) error {
	top, err := cs.top()
	if err != nil {
		return err
	}

	updatedGroupState, err := applyUpdateGroupToState(top, ug, cs.myID)
	if err != nil {
		log.WithFields(log.Fields{
			"update_group_id": ug.ID,
			"type":            ug.Type,
			"error":           err.Error(),
		}).Error("cannot push update group onto history stack")
		return err
	}

	if !top.isBlocked(cs.myID) && updatedGroupState.isBlocked(cs.myID) {
		updatedGroupState.blockedBy = &ug
	}

	if updatedGroupState.isMember(cs.myID) || updatedGroupState.isInvited(cs.myID) {
		updatedGroupState.removedBy = nil
	} else {
		if top.isMember(cs.myID) || top.isInvited(cs.myID) {
			updatedGroupState.removedBy = &ug
		}
	}

	if !top.isMember(cs.myID) && updatedGroupState.isMember(cs.myID) {
		updatedGroupState.acceptedAt = ug.Timestamp
	}

	updatedGroupState.confirmedUsers, updatedGroupState.confirmedInvites = advanceConfirmedMembership(top, updatedGroupState, ug)

	cs.history = append(cs.history, updatedGroupState)

	return nil
}

func (cs *canonicalStack) pop() (updateGroup, error) {
	if cs.empty() {
		return updateGroup{}, errStackEmpty
	}

	lastItem := cs.history[len(cs.history)-1]
	cs.history = cs.history[:len(cs.history)-1]
	return lastItem.ug, nil
}

func (cs *canonicalStack) top() (groupState, error) {
	if cs.empty() {
		return groupState{}, errStackEmpty
	}
	return cs.history[len(cs.history)-1], nil
}

func (cs *canonicalStack) empty() bool {
	return len(cs.history) == 0
}

func (cs *canonicalStack) stash() {
	cs.historyStash = append([]groupState(nil), cs.history...)
}

func (cs *canonicalStack) restore() {
	cs.history = cs.historyStash
}

func (b *Bounce) recomputeDeviceMaps(cs *canonicalStack) {
	_, addressMap, revokedMap, err := b.createInitialGroupState(cs.groupID)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error reloading group address maps")
		return
	}
	for _, canonical := range cs.history {
		if canonical.ug.Type == updateGroupTypeInviteUser {
			addressMapAdditions, revokedMapAdditions, err := b.inviteAddressMaps(cs, canonical.ug)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error parsing update group invite user")
				continue
			}
			for addr, id := range addressMapAdditions {
				addressMap[addr] = id
			}
			for addr, ts := range revokedMapAdditions {
				revokedMap[addr] = ts
			}
		}
	}
	cs.addressMap = addressMap
	cs.revokedMap = revokedMap
}

func (b *Bounce) inviteAddressMaps(cs *canonicalStack, ug updateGroup) (map[ID]ID, map[ID]int64, error) {
	if cs != nil && cs.inviteCache != nil {
		if cached, ok := cs.inviteCache[ug.ID]; ok {
			var devs []device
			err := b.database.Select("id", "revoked_at").Where("user_id = ?", cached.userID).Find(&devs).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error finding devices")
			}

			// If any device for this user is revoked, or the merged device count could exceed the cap,
			// fall back to full validation so dynamic revocation and size checks still run.
			hasRevoked := false
			mergedIDs := make(map[ID]struct{}, len(cached.payloadDeviceIDs)+len(devs))
			for _, devID := range cached.payloadDeviceIDs {
				mergedIDs[devID] = struct{}{}
			}
			for _, dev := range devs {
				mergedIDs[dev.ID] = struct{}{}
				if dev.RevokedAt != 0 {
					hasRevoked = true
					break
				}
			}

			if !hasRevoked && len(mergedIDs) <= maximumDevicesPerUser {
				addressMap := make(map[ID]ID, len(mergedIDs))
				revokedMap := make(map[ID]int64, len(mergedIDs))
				if len(devs) > 0 {
					for _, dev := range devs {
						if _, set := addressMap[dev.ID]; !set {
							addressMap[dev.ID] = cached.userID
						}
						ts, set := revokedMap[dev.ID]
						if !set || ts > dev.RevokedAt {
							revokedMap[dev.ID] = dev.RevokedAt
						}
					}
				} else {
					for _, devID := range cached.payloadDeviceIDs {
						if _, set := addressMap[devID]; !set {
							addressMap[devID] = cached.userID
						}
						revokedMap[devID] = 0
					}
				}
				return addressMap, revokedMap, nil
			}
		}
	}

	addressMap := map[ID]ID{}
	revokedMap := map[ID]int64{}

	var u user
	err := unmarshalMsgpack(ug.Data, &u)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling user in update group")
		return addressMap, revokedMap, err
	}

	if err := validUserRecord(u); err != nil {
		log.WithFields(log.Fields{
			"user_id": u.ID,
			"error":   err.Error(),
		}).Warn("rejecting user invite for user with invalid user record")
		return addressMap, revokedMap, err
	}
	if !b.hasValidDeviceGroup(u) {
		log.WithFields(log.Fields{
			"user_id": u.ID,
		}).Warn("rejecting user invite for user with invalid device group")
		return addressMap, revokedMap, errInvalidDeviceGroup
	}

	if cs != nil {
		summary := cachedInvite{
			userID:           u.ID,
			payloadDeviceIDs: make([]ID, len(u.Devices)),
		}
		for i, dev := range u.Devices {
			summary.payloadDeviceIDs[i] = dev.ID
		}
		if cs.inviteCache == nil {
			cs.inviteCache = map[ID]cachedInvite{}
		}
		cs.inviteCache[ug.ID] = summary
	}

	var devs []device
	err = b.database.Select("id", "revoked_at").Where("user_id = ?", u.ID).Find(&devs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error finding devices")
	}

	fromDB := len(devs) > 0
	if !fromDB {
		devs = u.Devices
	}

	for _, dev := range devs {
		if _, set := addressMap[dev.ID]; !set {
			addressMap[dev.ID] = u.ID
		}
		revokedAt := int64(0)
		if fromDB {
			revokedAt = dev.RevokedAt
		}
		ts, ok := revokedMap[dev.ID]
		if !ok || ts > revokedAt {
			revokedMap[dev.ID] = revokedAt
		}
	}

	return addressMap, revokedMap, nil
}

func isMajorityConfirmed(ug updateGroup, users []ID) bool {
	if len(users) == 0 {
		return false
	}
	return (float64(ug.confirmingUsers(users)) / float64(len(users))) > 0.5
}

// Given an update group, add it into the history stack if it should be applied, detecting and removing any conflicts in the process
func (b *Bounce) insertUpdateGroupIntoStack(cs *canonicalStack, ug updateGroup) {
	// Make sure that the actor for this update is the user who signed it
	if cs.addressMap[ug.Signer] != ug.Actor {
		log.WithFields(log.Fields{
			"id":             ug.ID,
			"actor":          ug.Actor,
			"signing_device": ug.Signer,
		}).Warn("rejecting update group that was not signed by the actor")
		return
	}

	// If this update was stored during catch-up before its signer's key was known, verify its ML-DSA-87
	// signature now that consensus has mapped the signer, and promote it to verified on success.
	if ug.UnverifiedSignature {
		origPayload := ug.OriginalPayload
		sig := ug.Signature
		if len(origPayload) == 0 || len(sig) == 0 {
			var full updateGroup
			if err := b.database.Select("original_payload", "signature").Where("id = ?", ug.ID).First(&full).Error; err == nil {
				origPayload = full.OriginalPayload
				sig = full.Signature
			}
		}
		sigGen, pubKey, keyKnown := b.lookupGroupDeviceSigningKey(cs.groupID, ug.Signer)
		if !keyKnown || !verifyWithDeviceKey(sigGen, pubKey, signedContainerHash(typeUpdateGroup, origPayload), sig, deviceSignedContainerContext) {
			log.WithFields(log.Fields{
				"id":             ug.ID,
				"actor":          ug.Actor,
				"signing_device": ug.Signer,
			}).Warn("rejecting update group with invalid signature")
			return
		}
		ug.UnverifiedSignature = false
		if err := b.database.Model(&updateGroup{}).Where("id = ?", ug.ID).Update("unverified_signature", false).Error; err != nil {
			log.WithFields(log.Fields{
				"id":    ug.ID,
				"error": err.Error(),
			}).Error("database error marking update group signature verified")
		}
	}

	// Validate an invite's device group before applying, but wait to merge its address maps until the
	// invite is actually pushed onto canonical history so rejected inserts never require a full recompute.
	var addressMapAdditions map[ID]ID
	var revokedMapAdditions map[ID]int64
	if ug.Type == updateGroupTypeInviteUser {
		var err error
		addressMapAdditions, revokedMapAdditions, err = b.inviteAddressMaps(cs, ug)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error parsing update group invite user")
			return
		}
	}

	// Check whether the signing device has a revocation timestamp earlier than this update.
	// Unconfirmed post-revocation updates are rejected, while majority-confirmed updates remain pinned
	// so a backdated device revoke cannot retroactively rewrite confirmed group history.
	signerRevokedAfter := false
	if revokedAt, ok := cs.revokedMap[ug.Signer]; ok {
		if revokedAt != 0 && revokedAt < ug.Timestamp {
			signerRevokedAfter = true
		}
	} else {
		log.WithFields(log.Fields{
			"address": ug.Signer,
		}).Warn("no revocation time found for address")
	}
	if !signerRevokedAfter {
		var dev device
		if err := b.database.First(&dev, "id = ?", ug.Signer).Error; err == nil {
			if dev.RevokedAt > 0 && dev.RevokedAt < ug.Timestamp {
				signerRevokedAfter = true
			}
		}
	}

	// Make sure the payload of this update is valid for its type
	if !ug.validPayloadFormat() {
		log.WithFields(log.Fields{
			"id": ug.ID,
		}).Error("ignoring update group with invalid data")
		return
	}

	// Get the current state of history
	lastState, err := cs.top()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("cannot insert update group into history")
		return
	}

	// Enforce time ordering on everything after the group creation
	if len(cs.history) > 1 {
		if ug.Timestamp < lastState.ug.Timestamp {
			log.WithFields(log.Fields{
				"previous": lastState.ug.ID,
				"current":  ug.ID,
			}).Error("out of order update group inserted into canonical history")
			return
		}
	}

	// Stop allowing any new changes once a group has been blocked
	if lastState.blockedBy != nil {
		return
	}

	// Evaluate permissions and revocation pinning before discarding no-ops so a majority-confirmed
	// update whose effect was pre-empted by an unconfirmed backdated conflict still runs conflict resolution.
	allowed := stateChangeAllowed(lastState, ug, cs.myID) == nil
	confirmedAtTop := !signerRevokedAfter || isMajorityConfirmed(ug, lastState.confirmedUsers)

	if allowed && confirmedAtTop {
		if changeIsNOP(lastState, ug, cs.myID) {
			return
		}
		if pushErr := cs.push(ug); pushErr == nil && ug.Type == updateGroupTypeInviteUser {
			for addr, id := range addressMapAdditions {
				cs.addressMap[addr] = id
			}
			for addr, ts := range revokedMapAdditions {
				cs.revokedMap[addr] = ts
			}
		}
		return
	}

	// Gate the conflict walk cheaply so unconfirmed updates never traverse the history stack.
	// Evaluate against confirmedUsers so unconfirmed sockpuppet admissions cannot inflate the electorate,
	// and restoring absent confirmers adds each one to both numerator and denominator, so a majority is
	// only reachable if len(rawConfirmers) + inCurrent > len(lastState.confirmedUsers).
	possiblyConfirmed := false
	if len(lastState.confirmedUsers) > 0 {
		if len(ug.Confirmations) == 0 {
			possiblyConfirmed = len(lastState.confirmedUsers) == 1 && lastState.confirmedUsers[0] == ug.getAuthor()
		} else {
			rawConfirmers := make(map[ID]struct{}, len(ug.Confirmations)+1)
			for _, c := range ug.Confirmations {
				rawConfirmers[c.Author] = struct{}{}
			}
			rawConfirmers[ug.getAuthor()] = struct{}{}
			inCurrent := 0
			for _, id := range lastState.confirmedUsers {
				if _, ok := rawConfirmers[id]; ok {
					inCurrent++
				}
			}
			possiblyConfirmed = len(rawConfirmers)+inCurrent > len(lastState.confirmedUsers)
		}
	}
	if !possiblyConfirmed {
		if signerRevokedAfter {
			log.WithFields(log.Fields{
				"id":             ug.ID,
				"actor":          ug.Actor,
				"signing_device": ug.Signer,
			}).Warn("rejecting unconfirmed update group signed by revoked device")
		}
		return
	}

	// Walk back through history until the update is both allowed and majority-confirmed.
	// Initialize from confirmedUsers (excluding unconfirmed sockpuppet admissions) and restore confirmed
	// members removed by unconfirmed updates into the electorate so neither backdated unconfirmed removals
	// nor backdated unconfirmed additions can manipulate the electorate of a majority-confirmed update.
	electorate := append([]ID(nil), lastState.confirmedUsers...)
	electorateSet := make(map[ID]struct{}, len(electorate))
	for _, id := range electorate {
		electorateSet[id] = struct{}{}
	}

	recheck := []updateGroup{}
	cs.stash()
	prevTop := lastState
	for {
		// Remove the latest change and add it to a slice
		removed, err := cs.pop()
		if err != nil {
			// This shouldn't be possible
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error popping group state history stack")
		}
		recheck = append([]updateGroup{removed}, recheck...)

		// If the history is now empty, then this change was never allowed and confirmed, so reset the stack
		if cs.empty() {
			cs.restore()
			return
		}

		// Now that one item has been removed, check if that makes this change allowed and confirmed
		newTop, err := cs.top()
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error getting top of group state history stack")
		}

		conflictConfirmed := isMajorityConfirmed(removed, newTop.confirmedUsers)
		if !conflictConfirmed {
			for _, id := range newTop.confirmedUsers {
				if !prevTop.isConfirmedMember(id) {
					if _, exists := electorateSet[id]; !exists {
						electorateSet[id] = struct{}{}
						electorate = append(electorate, id)
					}
				}
			}
		}
		prevTop = newTop

		if stateChangeAllowed(newTop, ug, cs.myID) == nil && isMajorityConfirmed(ug, electorate) {
			if conflictConfirmed {
				// If the conflict was confirmed as well, then the conflict wins because it's older, and we ignore this change
				cs.restore()
				return
			}

			// Record the lowest evicted conflict timestamp so partial reloads re-evaluate from here
			if !cs.hasExcluded || removed.Timestamp < cs.lowestExcludedTimestamp {
				cs.hasExcluded = true
				cs.lowestExcludedTimestamp = removed.Timestamp
			}

			// Only rebuild device maps if any popped entry was an InviteUser.
			poppedInvite := false
			for _, rc := range recheck {
				if rc.Type == updateGroupTypeInviteUser {
					poppedInvite = true
					break
				}
			}
			if poppedInvite {
				b.recomputeDeviceMaps(cs)
			}
			// If the conflict is not confirmed then we exclude it, and attempt to re-add everything that happened since the conflict was removed
			for _, rc := range recheck[1:] {
				b.insertUpdateGroupIntoStack(cs, rc)
			}
			// Now that we've removed the conflict and corrected the history since, we can try to add our update again
			b.insertUpdateGroupIntoStack(cs, ug)
			return
		}
	}
}
