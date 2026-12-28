package chat

import (
	"encoding/binary"
	"errors"
	"maps"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

type groupState struct {
	name                       string
	images                     []ID
	users                      []ID
	admins                     []ID
	invites                    []ID
	confirmedUsers             []ID
	confirmedInvites           []ID
	blockedUsers               []ID
	devices                    map[ID][]ID
	mutedUntil                 int64
	retention                  int64
	clearBefore                int64
	postingRestricted          bool
	editingRestricted          bool
	userManagementRestricted   bool
	readReceiptsOverridden     bool
	readReceiptsEnabled        bool
	typingIndicatorsOverridden bool
	typingIndicatorsEnabled    bool
	invitedBy                  ID
	invitedAt                  int64
	acceptedAt                 int64
	deletedBy                  *updateGroup
	removedBy                  *updateGroup
	blockedBy                  *updateGroup
	ug                         updateGroup

	// The frames that have added a secret to the group's key chain, in order (see group_key.go), and whether the
	// membership has shrunk since the last trusted rotation, meaning the next member to seal anything should rotate
	keyEpochs []ID
	keyStale  bool
}

func (b *Bounce) createInitialGroupState(groupID ID) (groupState, map[ID]ID, map[ID]int64, error) {
	// Create the group state
	gs := groupState{
		users:                      []ID{},
		images:                     []ID{},
		admins:                     []ID{},
		invites:                    []ID{},
		confirmedUsers:             []ID{},
		confirmedInvites:           []ID{},
		blockedUsers:               []ID{},
		devices:                    make(map[ID][]ID),
		postingRestricted:          true,
		editingRestricted:          true,
		userManagementRestricted:   true,
		readReceiptsOverridden:     false,
		readReceiptsEnabled:        true,
		typingIndicatorsOverridden: false,
		typingIndicatorsEnabled:    true,
	}
	initialDeviceMap := map[ID]ID{}
	revokedTimeMap := map[ID]int64{}

	// Look up the group creation and unpack the original group
	var gc groupCreation
	err := b.database.Where("id = ?", groupID).First(&gc).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// This happens when we receive an update group for a group we're being added to
			// before we receive the rest of the group information, and usually is not indicative
			// of a bug
			log.WithFields(log.Fields{
				"group_id": groupID,
			}).Debug("group creation not found for consensus calculation")
			return gs, initialDeviceMap, revokedTimeMap, err
		} else {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    err.Error(),
			}).Fatal("database error looking up group creation for consensus calculation")
		}
	}

	var g group
	err = unmarshalMsgpack(gc.Data, &g)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling group")
		return gs, initialDeviceMap, revokedTimeMap, err
	}

	// Set group properties
	gs.name = g.Name
	gs.mutedUntil = g.MutedUntil
	gs.retention = g.Retention
	gs.clearBefore = g.ClearBefore
	gs.postingRestricted = g.RestrictPosting
	gs.editingRestricted = g.RestrictGroupEdits
	gs.userManagementRestricted = g.RestrictUserManagement

	// Get the original image, if there was one
	if len(g.Images) != 0 {
		imageID, err := ParseID(g.Images)
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
				"images":   g.Images,
			}).Error("skipping invalid ID in group creation image")
		} else {
			gs.images = []ID{imageID}
		}
	}

	// Set the values for the original members

	for _, u := range g.Users {
		gs.users = append(gs.users, u.ID)
		gs.confirmedUsers = append(gs.confirmedUsers, u.ID)

		// Collect the addresses into a map to the user user ID, including
		// anything in the database, if present
		var devs []device
		err := b.database.Where("user_id = ?", u.ID).Find(&devs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error finding devices")
		}
		fromDB := len(devs) > 0
		if !fromDB {
			devs = u.Devices
		}

		devIDs := []ID{}
		for _, dev := range devs {
			devIDs = append(devIDs, dev.ID)
			initialDeviceMap[dev.ID] = u.ID
			if fromDB {
				revokedTimeMap[dev.ID] = dev.RevokedAt
			} else {
				revokedTimeMap[dev.ID] = 0
			}
		}
		gs.devices[u.ID] = devIDs
	}

	// Set the values for the original admins
	admins, err := parseIDList(g.Admins)
	if err != nil {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": groupID,
		}).Error("skipping invalid IDs in group admin list")
	}
	gs.admins = admins

	// Return the state
	return gs, initialDeviceMap, revokedTimeMap, nil
}

func (gs groupState) equals(otherState groupState) bool {
	if gs.name != otherState.name {
		return false
	}

	if len(gs.images) != len(otherState.images) {
		return false
	} else {
		for i, img := range gs.images {
			otherImg := otherState.images[i]
			if img != otherImg {
				return false
			}
		}
	}

	if gs.mutedUntil != otherState.mutedUntil {
		return false
	}

	if gs.retention != otherState.retention {
		return false
	}

	if gs.clearBefore != otherState.clearBefore {
		return false
	}

	if gs.postingRestricted != otherState.postingRestricted {
		return false
	}

	if gs.editingRestricted != otherState.editingRestricted {
		return false
	}

	if gs.userManagementRestricted != otherState.userManagementRestricted {
		return false
	}

	if gs.deletedBy != otherState.deletedBy {
		return false
	}

	if len(gs.users) != len(otherState.users) {
		return false
	}

	for _, userID := range gs.users {
		if !otherState.isMember(userID) {
			return false
		}
	}

	for _, userID := range otherState.users {
		if !gs.isMember(userID) {
			return false
		}
	}

	if len(gs.admins) != len(otherState.admins) {
		return false
	}

	for _, userID := range gs.admins {
		if !otherState.isAdmin(userID) {
			return false
		}
	}

	for _, userID := range otherState.admins {
		if !gs.isAdmin(userID) {
			return false
		}
	}

	if len(gs.invites) != len(otherState.invites) {
		return false
	}

	for _, userID := range gs.invites {
		if !otherState.isInvited(userID) {
			return false
		}
	}

	for _, userID := range otherState.invites {
		if !gs.isInvited(userID) {
			return false
		}
	}

	if len(gs.blockedUsers) != len(otherState.blockedUsers) {
		return false
	}

	for _, userID := range gs.blockedUsers {
		if !otherState.isBlocked(userID) {
			return false
		}
	}

	for _, userID := range otherState.blockedUsers {
		if !gs.isBlocked(userID) {
			return false
		}
	}

	if gs.readReceiptsOverridden != otherState.readReceiptsOverridden {
		return false
	}

	if gs.readReceiptsEnabled != otherState.readReceiptsEnabled {
		return false
	}

	if gs.typingIndicatorsOverridden != otherState.typingIndicatorsOverridden {
		return false
	}

	if gs.typingIndicatorsEnabled != otherState.typingIndicatorsEnabled {
		return false
	}

	if gs.keyStale != otherState.keyStale {
		return false
	}
	if len(gs.keyEpochs) != len(otherState.keyEpochs) {
		return false
	}
	for i := range gs.keyEpochs {
		if gs.keyEpochs[i] != otherState.keyEpochs[i] {
			return false
		}
	}

	return true
}

// recordKeyChange notes the effect of an update on the group's key chain.  A trusted rotation is one carried by a
// frame whose author remains in the group afterwards; a user leaving on their own, blocking the group, or rejecting
// an invite shrinks the set of people who hold the chain without anyone trustworthy rotating it, so the chain
// becomes stale until a remaining member rotates.
func (gs groupState) recordKeyChange(ug updateGroup, departed ID) groupState {
	if ug.carriesGroupKeySecret() && ug.Actor != departed {
		gs.keyEpochs = append(append([]ID{}, gs.keyEpochs...), ug.ID)
		gs.keyStale = false
	} else {
		gs.keyStale = true
	}
	return gs
}

func (gs groupState) isAdmin(userID ID) bool {
	for _, adminID := range gs.admins {
		if adminID == userID {
			return true
		}
	}
	return false
}

func (gs groupState) isInvited(userID ID) bool {
	for _, invitedID := range gs.invites {
		if invitedID == userID {
			return true
		}
	}
	return false
}

func (gs groupState) isMember(userID ID) bool {
	for _, memberID := range gs.users {
		if memberID == userID {
			return true
		}
	}
	return false
}

func (gs groupState) isConfirmedMember(userID ID) bool {
	for _, memberID := range gs.confirmedUsers {
		if memberID == userID {
			return true
		}
	}
	return false
}

func (gs groupState) isConfirmedInvited(userID ID) bool {
	for _, invitedID := range gs.confirmedInvites {
		if invitedID == userID {
			return true
		}
	}
	return false
}

func (gs groupState) isBlocked(userID ID) bool {
	for _, memberID := range gs.blockedUsers {
		if memberID == userID {
			return true
		}
	}
	return false
}

func (gs groupState) scope() []string {
	scope := []string{}

	for _, id := range gs.users {
		devs, ok := gs.devices[id]
		if !ok {
			log.WithFields(log.Fields{
				"id": id,
			}).Error("user in group state has no devices")
			continue
		}

		for _, devID := range devs {
			scope = append(scope, devID.String())
		}
	}

	for _, id := range gs.invites {
		devs, ok := gs.devices[id]
		if !ok {
			log.WithFields(log.Fields{
				"id": id,
			}).Error("invited user in group state has no devices")
			continue
		}

		for _, devID := range devs {
			scope = append(scope, devID.String())
		}
	}

	return scope
}

func changeIsNOP(lastState groupState, ug updateGroup, myID ID) bool {
	updatedGroupState, err := applyUpdateGroupToState(lastState, ug, myID)
	if err != nil {
		return true
	}

	return updatedGroupState.equals(lastState)
}

func stateChangeAllowed(gs groupState, ug updateGroup, myID ID) error {
	if !gs.isMember(ug.Actor) && !(ug.Type == updateGroupTypeRespondToInvite || ug.Type == updateGroupTypeBlock) {
		return errUserNotInGroup
	}

	switch ug.Type {
	case updateGroupTypeChangeName:
		if gs.editingRestricted {
			if gs.isAdmin(ug.Actor) {
				return nil
			} else {
				return errNoPermissionToEditGroup
			}
		} else {
			return nil
		}
	case updateGroupTypeSetImage:
		if gs.editingRestricted {
			if gs.isAdmin(ug.Actor) {
				return nil
			} else {
				return errNoPermissionToEditGroup
			}
		} else {
			return nil
		}
	case updateGroupTypeInviteUser:
		if gs.userManagementRestricted {
			if gs.isAdmin(ug.Actor) {
				return nil
			} else {
				return errNoPermissionToManageUsers
			}
		} else {
			return nil
		}
	case updateGroupTypeRemoveUser:
		userID, err := IDFromBytes(ug.Data)
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"actor":   ug.Actor,
				"user_id": ug.Data,
			}).Error("update group attempted to remove user with invalid ID")
			return err
		}
		if ug.Actor == userID {
			return nil
		}
		if gs.deletedBy != nil && gs.deletedBy.Actor == userID {
			return errCannotDemoteAdminWhoDeletedGroup
		}
		if gs.userManagementRestricted {
			if gs.isAdmin(ug.Actor) {
				return nil
			} else {
				return errNoPermissionToManageUsers
			}
		} else {
			if gs.isAdmin(userID) && !gs.isAdmin(ug.Actor) {
				return errNonAdminCannotRemoveAdmin
			} else {
				return nil
			}
		}
	case updateGroupTypeChangeMutedUntil:
		if myID == ug.Actor {
			return nil
		} else {
			return errMutedUntilOnlyMutableBySelf
		}
	case updateGroupTypeChangeRetention:
		if gs.editingRestricted {
			if gs.isAdmin(ug.Actor) {
				return nil
			} else {
				return errNoPermissionToEditGroup
			}
		} else {
			return nil
		}
	case updateGroupTypeSetClearBefore:
		if gs.editingRestricted {
			if gs.isAdmin(ug.Actor) {
				return nil
			} else {
				return errNoPermissionToEditGroup
			}
		} else {
			return nil
		}
	case updateGroupTypePromoteAdmin:
		if gs.isAdmin(ug.Actor) {
			userID, err := IDFromBytes(ug.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"error":   err.Error(),
					"actor":   ug.Actor,
					"user_id": ug.Data,
				}).Error("update group attempted to promote admin with invalid ID")
				return err
			}
			if gs.isMember(userID) {
				return nil
			} else {
				return errCannotPromoteAdminNotInGroup
			}
		} else {
			if len(gs.admins) == 0 {
				// When no one in a group is an admin, anyone can promote anyone to admin
				return nil
			} else {
				return errAdminRequired
			}
		}
	case updateGroupTypeDemoteAdmin:
		userID, err := IDFromBytes(ug.Data)
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"actor":   ug.Actor,
				"user_id": ug.Data,
			}).Error("update group attempted to demote admin with invalid ID")
			return err
		}
		if gs.deletedBy != nil && gs.deletedBy.Actor == userID {
			return errCannotDemoteAdminWhoDeletedGroup
		}
		if gs.isAdmin(ug.Actor) {
			return nil
		} else {
			return errAdminRequired
		}
	case updateGroupTypeChangeUserManagementPermission:
		if gs.isAdmin(ug.Actor) {
			return nil
		} else {
			return errAdminRequired
		}
	case updateGroupTypeChangeGroupEditsPermission:
		if gs.isAdmin(ug.Actor) {
			return nil
		} else {
			return errAdminRequired
		}
	case updateGroupTypeChangePostingPermission:
		if gs.isAdmin(ug.Actor) {
			return nil
		} else {
			return errAdminRequired
		}
	case updateGroupTypeDelete:
		if gs.deletedBy != nil {
			return errAlreadyDeleted
		}
		if gs.isAdmin(ug.Actor) {
			return nil
		} else {
			return errAdminRequired
		}
	case updateGroupTypeBlock:
		return nil
	case updateGroupTypeSetReadReceiptSettings:
		if myID == ug.Actor {
			return nil
		} else {
			return errReadReceiptOnlyMutableBySelf
		}
	case updateGroupTypeSetTypingIndicatorSettings:
		if myID == ug.Actor {
			return nil
		} else {
			return errTypingIndicatorOnlyMutableBySelf
		}
	case updateGroupTypeRevokeInvite:
		if gs.userManagementRestricted {
			if gs.isAdmin(ug.Actor) {
				return nil
			} else {
				return errNoPermissionToManageUsers
			}
		} else {
			return nil
		}
	case updateGroupTypeRespondToInvite:
		if gs.isInvited(ug.Actor) {
			return nil
		} else {
			return errMustBeInvitedToRespond
		}
	case updateGroupTypeRotateKey:
		// Any member may add entropy to the chain, membership is checked above
		return nil
	default:
		log.WithFields(log.Fields{
			"type": ug.Type,
		}).Warn("cannot apply update group with unknown type")
		return errUpdateGroupWithUnknownType
	}
}

func applyUpdateGroupToState(gs groupState, ug updateGroup, myID ID) (groupState, error) {
	gs.ug = ug

	switch ug.Type {
	case updateGroupTypeChangeName:
		return applyUpdateGroupChangeNameToState(gs, ug)
	case updateGroupTypeSetImage:
		return applyUpdateGroupSetImageToState(gs, ug)
	case updateGroupTypeInviteUser:
		return applyUpdateGroupInviteUserToState(gs, ug, myID)
	case updateGroupTypeRemoveUser:
		return applyUpdateGroupRemoveUserToState(gs, ug)
	case updateGroupTypeChangeMutedUntil:
		return applyUpdateGroupChangeMutedUntilToState(gs, ug)
	case updateGroupTypeChangeRetention:
		return applyUpdateGroupChangeRetentionToState(gs, ug)
	case updateGroupTypeSetClearBefore:
		return applyUpdateGroupSetClearBeforeToState(gs, ug)
	case updateGroupTypePromoteAdmin:
		return applyUpdateGroupPromoteAdminToState(gs, ug)
	case updateGroupTypeDemoteAdmin:
		return applyUpdateGroupDemoteAdminToState(gs, ug)
	case updateGroupTypeChangeUserManagementPermission:
		return applyUpdateGroupChangeUserManagementPermissionToState(gs, ug)
	case updateGroupTypeChangeGroupEditsPermission:
		return applyUpdateGroupChangeGroupEditsPermissionToState(gs, ug)
	case updateGroupTypeChangePostingPermission:
		return applyUpdateGroupChangePostingPermissionToState(gs, ug)
	case updateGroupTypeDelete:
		return applyUpdateGroupDeleteToState(gs, ug)
	case updateGroupTypeBlock:
		return applyUpdateGroupBlockToState(gs, ug)
	case updateGroupTypeSetReadReceiptSettings:
		return applyUpdateGroupSetReadReceiptsToState(gs, ug)
	case updateGroupTypeSetTypingIndicatorSettings:
		return applyUpdateGroupSetTypingIndicatorsToState(gs, ug)
	case updateGroupTypeRevokeInvite:
		return applyUpdateGroupRevokeInviteToState(gs, ug)
	case updateGroupTypeRespondToInvite:
		return applyUpdateGroupRespondToInviteToState(gs, ug)
	case updateGroupTypeRotateKey:
		return applyUpdateGroupRotateKeyToState(gs, ug)
	default:
		log.WithFields(log.Fields{
			"type": ug.Type,
		}).Warn("cannot apply update group with unknown type")
		return gs, errUpdateGroupWithUnknownType
	}
}

func applyUpdateGroupRotateKeyToState(gs groupState, ug updateGroup) (groupState, error) {
	if !ug.carriesGroupKeySecret() {
		return gs, errInvalidPayloadLength
	}
	return gs.recordKeyChange(ug, NilID), nil
}

func applyUpdateGroupChangeNameToState(gs groupState, ug updateGroup) (groupState, error) {
	newName := string(ug.Data)
	if !validGroupName(newName) {
		log.WithFields(log.Fields{
			"name": newName,
		}).Warn("cannot apply update group with invalid name")
		return gs, errInvalidGroupName
	}
	gs.name = newName

	return gs, nil
}

func applyUpdateGroupSetImageToState(gs groupState, ug updateGroup) (groupState, error) {
	fileID, err := IDFromBytes(ug.Data)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
			"actor": ug.Actor,
			"image": ug.Data,
		}).Error("update group attempted to set image with invalid ID")
		return gs, err
	}

	gs.images = append(gs.images, fileID)

	return gs, nil
}

func applyUpdateGroupInviteUserToState(gs groupState, ug updateGroup, myID ID) (groupState, error) {
	var u user
	err := unmarshalMsgpack(ug.Data, &u)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling user in update group")
		return gs, err
	}

	if gs.isMember(u.ID) {
		return gs, nil
	}

	if !gs.isInvited(u.ID) {
		gs.invites = append(gs.invites, u.ID)
	}

	if u.ID == myID {
		gs.invitedBy = ug.Actor
		gs.invitedAt = ug.Timestamp
	}

	devIDs := []ID{}
	for _, dev := range u.Devices {
		devIDs = append(devIDs, dev.ID)
	}
	gs.devices = maps.Clone(gs.devices)
	if gs.devices == nil {
		gs.devices = make(map[ID][]ID)
	}
	gs.devices[u.ID] = devIDs

	return gs, nil
}

func applyUpdateGroupRemoveUserToState(gs groupState, ug updateGroup) (groupState, error) {
	userID, err := IDFromBytes(ug.Data)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"actor":   ug.Actor,
			"user_id": ug.Data,
		}).Error("update group attempted to remove user with invalid ID")
		return gs, err
	}

	membersWithoutUser := []ID{}
	for _, id := range gs.users {
		if id != userID {
			membersWithoutUser = append(membersWithoutUser, id)
		}
	}

	adminsWithoutUser := []ID{}
	for _, id := range gs.admins {
		if id != userID {
			adminsWithoutUser = append(adminsWithoutUser, id)
		}
	}

	gs.users = membersWithoutUser
	gs.admins = adminsWithoutUser

	if gs.deletedBy != nil && gs.deletedBy.Actor == userID {
		gs.deletedBy = nil
	}

	return gs.recordKeyChange(ug, userID), nil
}

func applyUpdateGroupChangeMutedUntilToState(gs groupState, ug updateGroup) (groupState, error) {
	if len(ug.Data) != 8 {
		return gs, errInvalidPayloadLength
	}

	gs.mutedUntil = int64(binary.BigEndian.Uint64(ug.Data))

	return gs, nil
}

func applyUpdateGroupChangeRetentionToState(gs groupState, ug updateGroup) (groupState, error) {
	if len(ug.Data) != 8 {
		return gs, errInvalidPayloadLength
	}

	gs.retention = int64(binary.BigEndian.Uint64(ug.Data))

	return gs, nil
}

func applyUpdateGroupSetClearBeforeToState(gs groupState, ug updateGroup) (groupState, error) {
	gs.clearBefore = ug.Timestamp

	return gs, nil
}

func applyUpdateGroupPromoteAdminToState(gs groupState, ug updateGroup) (groupState, error) {
	userID, err := IDFromBytes(ug.Data)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"actor":   ug.Actor,
			"user_id": ug.Data,
		}).Error("update group attempted to promote admin with invalid ID")
		return gs, err
	}

	if !gs.isMember(userID) {
		return gs, errCannotPromoteAdminNotInGroup
	}

	if !gs.isAdmin(userID) {
		gs.admins = append(gs.admins, userID)
	}

	return gs, nil
}

func applyUpdateGroupDemoteAdminToState(gs groupState, ug updateGroup) (groupState, error) {
	userID, err := IDFromBytes(ug.Data)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"actor":   ug.Actor,
			"user_id": ug.Data,
		}).Error("update group attempted to demote admin with invalid ID")
		return gs, err
	}

	adminsWithoutUser := []ID{}
	for _, id := range gs.admins {
		if id != userID {
			adminsWithoutUser = append(adminsWithoutUser, id)
		}
	}

	gs.admins = adminsWithoutUser

	if gs.deletedBy != nil && gs.deletedBy.Actor == userID {
		gs.deletedBy = nil
	}

	return gs, nil
}

func applyUpdateGroupChangeUserManagementPermissionToState(gs groupState, ug updateGroup) (groupState, error) {
	restricted, err := ug.permissionPayloadIsRestricted()
	if err != nil {
		return gs, err
	}

	gs.userManagementRestricted = restricted

	return gs, nil
}

func applyUpdateGroupChangeGroupEditsPermissionToState(gs groupState, ug updateGroup) (groupState, error) {
	restricted, err := ug.permissionPayloadIsRestricted()
	if err != nil {
		return gs, err
	}

	gs.editingRestricted = restricted

	return gs, nil
}

func applyUpdateGroupChangePostingPermissionToState(gs groupState, ug updateGroup) (groupState, error) {
	restricted, err := ug.permissionPayloadIsRestricted()
	if err != nil {
		return gs, err
	}

	gs.postingRestricted = restricted

	return gs, nil
}

func applyUpdateGroupDeleteToState(gs groupState, ug updateGroup) (groupState, error) {
	gs.deletedBy = &ug

	return gs, nil
}

func applyUpdateGroupBlockToState(gs groupState, ug updateGroup) (groupState, error) {
	// Anyone may block a group, but only someone who was in it or invited to it held its keys
	heldTheChain := gs.isMember(ug.Actor) || gs.isInvited(ug.Actor)

	if !gs.isBlocked(ug.Actor) {
		gs.blockedUsers = append(gs.blockedUsers, ug.Actor)
	}

	membersWithoutUser := []ID{}
	for _, id := range gs.users {
		if id != ug.Actor {
			membersWithoutUser = append(membersWithoutUser, id)
		}
	}

	adminsWithoutUser := []ID{}
	for _, id := range gs.admins {
		if id != ug.Actor {
			adminsWithoutUser = append(adminsWithoutUser, id)
		}
	}

	invitesWithoutUser := []ID{}
	for _, id := range gs.invites {
		if id != ug.Actor {
			invitesWithoutUser = append(invitesWithoutUser, id)
		}
	}

	gs.users = membersWithoutUser
	gs.admins = adminsWithoutUser
	gs.invites = invitesWithoutUser

	// A user who blocks the group leaves it on their own, like one who removes themselves: they held the chain and
	// cannot be trusted to rotate it for the others
	if heldTheChain {
		return gs.recordKeyChange(ug, ug.Actor), nil
	}
	return gs, nil
}

func applyUpdateGroupSetReadReceiptsToState(gs groupState, ug updateGroup) (groupState, error) {
	if len(ug.Data) != 2 {
		return gs, errInvalidPayloadLength
	}

	gs.readReceiptsOverridden = ug.Data[0] == readReceiptsOverriddenValue
	gs.readReceiptsEnabled = ug.Data[1] == readReceiptsEnabledValue

	return gs, nil
}

func applyUpdateGroupSetTypingIndicatorsToState(gs groupState, ug updateGroup) (groupState, error) {
	if len(ug.Data) != 2 {
		return gs, errInvalidPayloadLength
	}

	gs.typingIndicatorsOverridden = ug.Data[0] == typingIndicatorsOverriddenValue
	gs.typingIndicatorsEnabled = ug.Data[1] == typingIndicatorsEnabledValue

	return gs, nil
}

func applyUpdateGroupRevokeInviteToState(gs groupState, ug updateGroup) (groupState, error) {
	userID, err := IDFromBytes(ug.Data)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"actor":   ug.Actor,
			"user_id": ug.Data,
		}).Error("update group attempted to revoke invite with invalid ID")
		return gs, err
	}

	invitesWithoutUser := []ID{}
	for _, id := range gs.invites {
		if id != userID {
			invitesWithoutUser = append(invitesWithoutUser, id)
		}
	}

	gs.invites = invitesWithoutUser

	return gs.recordKeyChange(ug, userID), nil
}

func applyUpdateGroupRespondToInviteToState(gs groupState, ug updateGroup) (groupState, error) {
	if len(ug.Data) != 1 {
		return gs, errInvalidPayloadLength
	}
	accepted := ug.Data[0] == acceptInvite

	invitesWithoutUser := []ID{}
	for _, id := range gs.invites {
		if id != ug.Actor {
			invitesWithoutUser = append(invitesWithoutUser, id)
		}
	}
	gs.invites = invitesWithoutUser

	if accepted {
		gs.users = append(gs.users, ug.Actor)
		return gs, nil
	}

	// An invitee who rejects held the chain, and cannot be trusted to rotate it for the others
	return gs.recordKeyChange(ug, ug.Actor), nil
}
