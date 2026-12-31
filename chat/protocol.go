package chat

import (
	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm/clause"
)

const (
	scopeSync             = wire.ScopeSync
	scopeUser             = wire.ScopeUser
	scopeGroup            = wire.ScopeGroup
	scopeGlobal           = wire.ScopeGlobal
	scopeCustom           = wire.ScopeCustom
	scopeGroupWithInvites = wire.ScopeGroupWithInvites

	typeDirectMessage                           = wire.TypeDirectMessage
	typeGroupMessage                            = wire.TypeGroupMessage
	typeReferenceOffer                          = wire.TypeReferenceOffer
	typeReferenceRequest                        = wire.TypeReferenceRequest
	typeCatchUp                                 = wire.TypeCatchUp
	typeAck                                     = wire.TypeAck
	typeKeepAlive                               = wire.TypeKeepAlive
	typeSyncDeviceRequest                       = wire.TypeSyncDeviceRequest
	typeSyncDeviceRequestRejected               = wire.TypeSyncDeviceRequestRejected
	typeSyncDeviceRequestAccepted               = wire.TypeSyncDeviceRequestAccepted
	typeDevice                                  = wire.TypeDevice
	typeUpdateDM                                = wire.TypeUpdateDM
	typeGroupCreation                           = wire.TypeGroupCreation
	typeUpdateGroup                             = wire.TypeUpdateGroup
	typeTypingIndicator                         = wire.TypeTypingIndicator
	typeAddUserRequest                          = wire.TypeAddUserRequest
	typeAddUserRequestAccepted                  = wire.TypeAddUserRequestAccepted
	typeAddUserRequestRejected                  = wire.TypeAddUserRequestRejected
	typeAddUser                                 = wire.TypeAddUser
	typeConfirmation                            = wire.TypeConfirmation
	typeUpdateUser                              = wire.TypeUpdateUser
	typeUpdateDevice                            = wire.TypeUpdateDevice
	typeReadReceipt                             = wire.TypeReadReceipt
	typeUpdateSettings                          = wire.TypeUpdateSettings
	typeFile                                    = wire.TypeFile
	typeChunk                                   = wire.TypeChunk
	typeChunkOffer                              = wire.TypeChunkOffer
	typeChunkRequest                            = wire.TypeChunkRequest
	typeActiveDevice                            = wire.TypeActiveDevice
	typeEncryptedFrame                          = wire.TypeEncryptedFrame
	typeEncryptedCatchUp                        = wire.TypeEncryptedCatchUp
	typeEncryptedDeviceManagementRequest        = wire.TypeEncryptedDeviceManagementRequest
	typeEncryptedDeviceManagementResponse       = wire.TypeEncryptedDeviceManagementResponse
	typeEncryptedReferenceOfferChallenge        = wire.TypeEncryptedReferenceOfferChallenge
	typeEncryptedReferenceOfferResponse         = wire.TypeEncryptedReferenceOfferResponse
	typeRequestReferenceOffer                   = wire.TypeRequestReferenceOffer
	typeManageEncryptedDevice                   = wire.TypeManageEncryptedDevice
	typeEncryptedDeviceManagementActionResponse = wire.TypeEncryptedDeviceManagementActionResponse
	typeGetManagementKeyHash                    = wire.TypeGetManagementKeyHash
	typeManagementKeyHashResponse               = wire.TypeManagementKeyHashResponse
	typeDraft                                   = wire.TypeDraft
	typeEncryptedReceive                        = wire.TypeEncryptedReceive
	typeEncryptedChunkOffer                     = wire.TypeEncryptedChunkOffer
	typeEncryptedStorageReferenceOffer          = wire.TypeEncryptedStorageReferenceOffer
	typeEncryptedStorageReferenceRequest        = wire.TypeEncryptedStorageReferenceRequest
	typeEncryptedChunkStorageRequest            = wire.TypeEncryptedChunkStorageRequest
	typeRequestECRO                             = wire.TypeRequestECRO
	typeEncryptedClearBefore                    = wire.TypeEncryptedClearBefore
	typeChunkUnavailable                        = wire.TypeChunkUnavailable
	typeGroupKeyRequest                         = wire.TypeGroupKeyRequest
	typeGroupKeyResponse                        = wire.TypeGroupKeyResponse
	typeMailboxRequest                          = wire.TypeMailboxRequest
)

type sendable = wire.Sendable

type identifiable interface {
	GetID() ID
}

type catchUpAble interface {
	identifiable
	sendable
	GetSavedAt() int64
}

type broadcastable interface {
	identifiable
	sendable
	getScope(myID ID) int
	getDestination(myID ID) ID
	getAuthor() ID
	getTimestamp() int64
}

type encodedSendable struct {
	frameType  uint16
	payload    []byte
	sigVersion uint32
	sigData    []byte
}

func (es encodedSendable) FrameType() uint16               { return es.frameType }
func (es encodedSendable) RawPayload() []byte              { return es.payload }
func (es encodedSendable) WireSignature() (uint32, []byte) { return es.sigVersion, es.sigData }

type scopeOptions struct {
	excludeDelivered bool
	excludePeer      ID
	onlyConnected    bool
}

func (b *Bounce) broadcast(br broadcastable) {
	b.broadcastWithOptions(br, scopeOptions{excludeDelivered: true})
}

func (b *Bounce) broadcastWithOptions(br broadcastable, opts scopeOptions) {
	log.WithFields(log.Fields{
		"type":        br.FrameType(),
		"scope":       br.getScope(b.currentUserID()),
		"destination": br.getDestination(b.currentUserID()),
	}).Debug("broadcasting frame")

	if dev, ok := br.(*device); ok && len(dev.CarriedAddListeners) == 0 {
		b.attachDeviceListeners(dev)
	}

	frameType, payload, sigVersion, sigData, ok := b.resolveWireFrame(br)
	if !ok {
		return
	}
	es := encodedSendable{
		frameType:  frameType,
		payload:    payload,
		sigVersion: sigVersion,
		sigData:    sigData,
	}

	for _, peer := range b.getBroadcastScopeOpts(br, opts) {
		rd := b.getRemoteDevice(peer)
		go rd.Send(es)
	}

	if br.FrameType() != typeTypingIndicator {
		b.background(func() { b.sendToEncryptedDevices(br) })
	}
}

func (b *Bounce) sendDirect(peer ID, br sendable) {
	rd := b.getRemoteDevice(peer)
	if br.FrameType() == typeChunk {
		rd.SendChunk(br)
	} else {
		rd.Send(br)
	}
}

func (b *Bounce) getBroadcastScope(br broadcastable, excludeDelivered bool) []ID {
	return b.getBroadcastScopeOpts(br, scopeOptions{excludeDelivered: excludeDelivered})
}

func (b *Bounce) getBroadcastScopeOpts(br broadcastable, opts scopeOptions) []ID {
	switch scope := br.getScope(b.currentUserID()); scope {
	case scopeSync:
		return b.getSyncScope(br, opts)
	case scopeUser:
		return b.getUserScope(br, opts)
	case scopeGroup:
		return b.getGroupScope(br, opts, false)
	case scopeGlobal:
		return b.getGlobalScope(br, opts)
	case scopeCustom:
		return b.getCustomScope(br, opts)
	case scopeGroupWithInvites:
		return b.getGroupScope(br, opts, true)
	default:
		log.WithFields(log.Fields{
			"destination": br.getDestination(b.currentUserID()),
			"type":        br.FrameType(),
			"scope":       scope,
		}).Error("unknown broadcast scope")
		return []ID{}
	}
}

func (b *Bounce) filterDevicesForScope(br broadcastable, devices []device, opts scopeOptions, out []ID) []ID {
	for _, dev := range devices {
		if dev.RevokedAt != 0 || dev.ID == b.localDeviceID || dev.ID == opts.excludePeer {
			continue
		}
		if opts.excludeDelivered && b.isDeliveredTo(br, dev.ID) {
			continue
		}
		if opts.onlyConnected && b.getRemoteDevice(dev.ID).ConnectedSockets() == 0 {
			continue
		}
		out = append(out, dev.ID)
	}
	return out
}

func (b *Bounce) getSyncScope(br broadcastable, opts scopeOptions) []ID {
	currentUser, exists := b.currentUser()
	if !exists {
		log.Fatal("cannot broadcast sync scoped frame when no current user exists")
	}
	return b.filterDevicesForScope(br, currentUser.Devices, opts, []ID{})
}

func (b *Bounce) getUserScope(br broadcastable, opts scopeOptions) []ID {
	dest := br.getDestination(b.currentUserID())
	if b.currentUserID() == dest {
		log.WithField("type", br.FrameType()).Warn("a user-scoped message has a sync destination, using sync scope")
		return b.getSyncScope(br, opts)
	}
	if b.blockedUser(dest) {
		return b.getSyncScope(br, opts)
	}
	destinationUser, found := findOnePreload[user](b.database, "id = ?", dest)
	if !found {
		log.WithFields(log.Fields{"frame_id": br.GetID(), "destination": dest, "type": br.FrameType()}).Error("user not found when determining broadcast scope for message")
		return []ID{}
	}
	targets := b.filterDevicesForScope(br, destinationUser.Devices, opts, []ID{})
	return append(targets, b.getSyncScope(br, opts)...)
}

func (b *Bounce) getGroupScope(br broadcastable, opts scopeOptions, includeInvites bool) []ID {
	var destinationGroup group
	err := b.database.Preload("Users.Devices").Preload(clause.Associations).First(&destinationGroup, "id = ?", br.getDestination(b.currentUserID())).Error
	if err != nil {
		if err.Error() == "record not found" {
			return b.getSyncScope(br, opts)
		}
		// Fallback check with errors.Is handled cleanly via findOne-like check:
		if _, exists := findOne[group](b.database, "id = ?", br.getDestination(b.currentUserID())); !exists {
			return b.getSyncScope(br, opts)
		}
		mustDB(err, "error loading group from database")
	}

	targets := []ID{}
	for _, u := range destinationGroup.Users {
		if b.blockedUser(u.ID) {
			continue
		}
		targets = b.filterDevicesForScope(br, u.Devices, opts, targets)
	}
	if !includeInvites {
		return targets
	}

	invites, err := parseIDList(destinationGroup.Invites)
	if err != nil {
		log.WithFields(log.Fields{"error": err.Error(), "group_id": destinationGroup.ID}).Error("skipping invalid IDs in group invite list")
	}
	for _, userID := range invites {
		if u, found := findOnePreload[user](b.database, "id = ?", userID); found {
			targets = b.filterDevicesForScope(br, u.Devices, opts, targets)
		}
	}
	return targets
}

func (b *Bounce) getGlobalScope(br broadcastable, opts scopeOptions) []ID {
	author := br.getAuthor()
	if author == b.currentUserID() {
		var allDevices []device
		mustDB(b.database.Select("user_id", "id").Where("revoked_at IS NULL OR revoked_at = 0").Find(&allDevices).Error, "error selecting all device IDs")
		targets := []ID{}
		for _, d := range allDevices {
			if b.blockedUser(d.UserID) {
				continue
			}
			targets = b.filterDevicesForScope(br, []device{d}, opts, targets)
		}
		return targets
	}

	// Global frame authored by someone else: send to our devices, theirs, and anyone sharing a group with them.
	var groups []group
	mustDB(b.database.Distinct().Select("groups.id").Joins("JOIN group_users ON group_users.group_id = groups.id").Where("user_id = ?", author).Find(&groups).Error,
		"database error looking up groups user is in")

	overlapMap := map[ID]device{}
	for _, g := range groups {
		state, err := b.currentGroupState(g.ID)
		if err != nil {
			log.WithError(err).Error("error getting consensus state for group during overlap scope calculation")
			continue
		}
		for _, userID := range state.users {
			if b.blockedUser(userID) {
				continue
			}
			if u, found := findOnePreload[user](b.database, "id = ?", userID); found {
				for _, dev := range u.Devices {
					overlapMap[dev.ID] = dev
				}
			}
		}
		for _, userID := range state.invites {
			if u, found := findOnePreload[user](b.database, "id = ?", userID); found {
				for _, dev := range u.Devices {
					overlapMap[dev.ID] = dev
				}
			}
		}
	}

	devs := make([]device, 0, len(overlapMap))
	for _, dev := range overlapMap {
		devs = append(devs, dev)
	}
	return b.filterDevicesForScope(br, devs, opts, []ID{})
}

func (b *Bounce) getCustomScope(br broadcastable, opts scopeOptions) []ID {
	cs, found := findOne[customScope](b.database, "id = ?", br.getDestination(b.currentUserID()))
	if !found {
		log.WithFields(log.Fields{"frame_id": br.GetID(), "type": br.FrameType(), "scope": br.getDestination(b.currentUserID())}).Error("cannot broadcast to unknown custom scope")
		return []ID{}
	}

	targets := []ID{}
	for _, deviceID := range cs.deviceIDs() {
		if b.peerIsBlocked(deviceID) || b.devicePool.IsRevoked(deviceID) || deviceID == b.localDeviceID || deviceID == opts.excludePeer {
			continue
		}
		if opts.excludeDelivered && b.isDeliveredTo(br, deviceID) {
			continue
		}
		if b.isEncryptedDevice(deviceID) {
			continue
		}
		if opts.onlyConnected && b.getRemoteDevice(deviceID).ConnectedSockets() == 0 {
			continue
		}
		targets = append(targets, deviceID)
	}
	return targets
}
