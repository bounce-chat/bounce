package chat

import (
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm/clause"
)

// framePlane classifies every wire frame into one of three architectural planes:
//   - planeControl:    transport, reference-sync, catch-up, ack, mailbox, and chunk transfer control frames
//   - planeDirect:     interactive, ephemeral, pairing, and encrypted-device management frames (not persisted in reference flow)
//   - planeReplicated: persisted domain frames distributed via broadcast + reference/catch-up sync
type framePlane uint8

const (
	planeControl framePlane = iota
	planeDirect
	planeReplicated
)

type frameHandlerFn func(b *Bounce, peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool)

// frameSpec is the single authoritative declaration for every wire frame type in Bounce.
type frameSpec struct {
	frameType           uint16
	plane               framePlane
	table               string
	maxPayload          uint32
	signed              bool
	allowWithoutProfile bool
	allowFromRevoked    bool
	allowToRevoked      bool
	dialWorthy          bool
	handle              frameHandlerFn
	handleEncrypted     frameHandlerFn
	load                func(b *Bounce, ids []ID) []broadcastable
	offer               func(b *Bounce, deviceID ID, userID ID, limit int) []frameReference
}

var (
	frameSpecsByType = map[uint16]*frameSpec{}

	// Derived views for the reference/catch-up sync plane, populated from frameSpecs in init().
	// Order of planeReplicated entries defines both split-offer priority (state/identity before bulk content)
	// and timestamp tie-break ordering inside catch-ups.
	referencedFrames       []*frameSpec
	referencedFramesByType = map[uint16]*frameSpec{}
	referencedTypes        []uint16
	typeTable              = map[uint16]string{}
	catchUpOrder           = map[uint16]int{}
	allowedCatchUpFrames   = map[uint16]bool{}

	maximumPayloadByFrameType = map[uint16]uint32{}
)

func init() {
	small := uint32(maximumSmallControlFramePayload)
	devMax := uint32(maximumDeviceFramePayload)

	specs := []*frameSpec{
		// ---- Replicated domain frames (order = offer priority & catch-up tie-break order) ----
		{
			frameType:  typeAddUser,
			plane:      planeReplicated,
			table:      "add_users",
			maxPayload: maximumAddUserFramePayload,
			dialWorthy: true,
			handle:     (*Bounce).handleAddUser,
			load:       loadFrames[addUser](false),
			offer:      (*Bounce).getAddUsersToOffer,
		},
		{
			frameType:  typeUpdateSettings,
			plane:      planeReplicated,
			table:      "update_settings",
			maxPayload: small,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleUpdateSettings,
			load:       loadFrames[updateSettings](false),
			offer:      (*Bounce).getUpdateSettingsToOffer,
		},
		{
			frameType:  typeGroupCreation,
			plane:      planeReplicated,
			table:      "group_creations",
			maxPayload: maximumUpdateGroupFramePayload,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleGroupCreation,
			load:       loadFrames[groupCreation](false),
			offer:      (*Bounce).getGroupCreationsToOffer,
		},
		{
			frameType:  typeUpdateGroup,
			plane:      planeReplicated,
			table:      "update_groups",
			maxPayload: maximumUpdateGroupFramePayload,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleUpdateGroup,
			load:       loadFrames[updateGroup](false),
			offer:      (*Bounce).getUpdateGroupsToOffer,
		},
		{
			frameType:  typeDevice,
			plane:      planeReplicated,
			table:      "devices",
			maxPayload: devMax,
			dialWorthy: true,
			handle:     (*Bounce).handleDevice,
			load:       loadDevicesForCatchUp,
			offer:      (*Bounce).getDevicesToOffer,
		},
		{
			frameType:      typeUpdateDevice,
			plane:          planeReplicated,
			table:          "update_devices",
			maxPayload:     small,
			signed:         true,
			allowToRevoked: true,
			dialWorthy:     true,
			handle:         (*Bounce).handleUpdateDevice,
			load:           loadFrames[updateDevice](false),
			offer:          (*Bounce).getUpdateDevicesToOffer,
		},
		{
			frameType:  typeConfirmation,
			plane:      planeReplicated,
			table:      "confirmations",
			maxPayload: small,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleConfirmation,
			load:       loadFrames[confirmation](false),
			offer:      (*Bounce).getConfirmationsToOffer,
		},
		{
			frameType:  typeUpdateUser,
			plane:      planeReplicated,
			table:      "update_users",
			maxPayload: uint32(maximumUpdateUserFramePayload),
			signed:     true,
			handle:     (*Bounce).handleUpdateUser,
			load:       loadFrames[updateUser](false),
			offer:      (*Bounce).getUpdateUsersToOffer,
		},
		{
			frameType:  typeUpdateDM,
			plane:      planeReplicated,
			table:      "update_dms",
			maxPayload: small,
			signed:     true,
			handle:     (*Bounce).handleUpdateDM,
			load:       loadFrames[updateDM](false),
			offer:      (*Bounce).getUpdateDMsToOffer,
		},
		{
			frameType:  typeDirectMessage,
			plane:      planeReplicated,
			table:      "direct_messages",
			maxPayload: maximumMessageFramePayload,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleDirectMessage,
			load:       loadFrames[directMessage](false),
			offer:      (*Bounce).getDirectMessagesToOffer,
		},
		{
			frameType:  typeGroupMessage,
			plane:      planeReplicated,
			table:      "group_messages",
			maxPayload: maximumMessageFramePayload,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleGroupMessage,
			load:       loadFrames[groupMessage](false),
			offer:      (*Bounce).getGroupMessagesToOffer,
		},
		{
			frameType:  typeReadReceipt,
			plane:      planeReplicated,
			table:      "read_receipts",
			maxPayload: small,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleReadReceipt,
			load:       loadFrames[readReceipt](false),
			offer:      (*Bounce).getReadReceiptsToOffer,
		},
		{
			frameType:  typeFile,
			plane:      planeReplicated,
			table:      "files",
			maxPayload: maximumFileFramePayload,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleFile,
			load:       loadFrames[file](false),
			offer:      (*Bounce).getFilesToOffer,
		},
		{
			frameType:  typeChunkOffer,
			plane:      planeReplicated,
			table:      "chunk_offers",
			maxPayload: small,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleChunkOffer,
			load:       loadFrames[chunkOffer](false),
			offer:      (*Bounce).getChunkOffersToOffer,
		},
		{
			frameType:  typeEncryptedChunkOffer,
			plane:      planeReplicated,
			table:      "encrypted_chunk_offers",
			maxPayload: small,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleEncryptedChunkOffer,
			load:       loadFrames[encryptedChunkOffer](false),
			offer:      (*Bounce).getEncryptedChunkOffersToOffer,
		},
		{
			frameType:  typeDraft,
			plane:      planeReplicated,
			table:      "drafts",
			maxPayload: maximumDraftFramePayload,
			signed:     true,
			dialWorthy: true,
			handle:     (*Bounce).handleDraft,
			load:       loadFrames[draft](false),
			offer:      (*Bounce).getDraftsToOffer,
		},

		// ---- Sync, transport, and storage control plane ----
		{
			frameType:           typeKeepAlive,
			plane:               planeControl,
			maxPayload:          small,
			allowWithoutProfile: true,
			allowFromRevoked:    true,
			allowToRevoked:      true,
			handle:              (*Bounce).handleKeepAlive,
			handleEncrypted:     (*Bounce).handleKeepAlive,
		},
		{
			frameType:      typeReferenceOffer,
			plane:          planeControl,
			allowToRevoked: true,
			handle:         (*Bounce).handleReferenceOffer,
		},
		{
			frameType:        typeReferenceRequest,
			plane:            planeControl,
			allowFromRevoked: true,
			handle:           (*Bounce).handleReferenceRequest,
			handleEncrypted:  (*Bounce).handleReferenceRequest,
		},
		{
			frameType:       typeRequestReferenceOffer,
			plane:           planeControl,
			maxPayload:      small,
			handle:          (*Bounce).handleRequestReferenceOffer,
			handleEncrypted: (*Bounce).handleRequestReferenceOffer,
		},
		{
			frameType:       typeCatchUp,
			plane:           planeControl,
			allowToRevoked:  true,
			handle:          (*Bounce).handleCatchUp,
			handleEncrypted: (*Bounce).handleCatchUp,
		},
		{
			frameType:        typeAck,
			plane:            planeControl,
			allowFromRevoked: true,
			allowToRevoked:   true,
			handle:           (*Bounce).handleAck,
			handleEncrypted:  (*Bounce).handleAck,
		},
		{
			frameType:       typeChunkRequest,
			plane:           planeControl,
			maxPayload:      small,
			handle:          (*Bounce).handleChunkRequest,
			handleEncrypted: (*Bounce).handleChunkRequest,
		},
		{
			frameType:       typeChunk,
			plane:           planeControl,
			handle:          (*Bounce).handleChunk,
			handleEncrypted: (*Bounce).handleEncryptedChunk,
		},
		{
			frameType:       typeChunkUnavailable,
			plane:           planeControl,
			maxPayload:      small,
			handle:          (*Bounce).handleChunkUnavailable,
			handleEncrypted: (*Bounce).handleChunkUnavailable,
		},
		{
			frameType:  typeGroupKeyRequest,
			plane:      planeControl,
			maxPayload: small,
			handle:     (*Bounce).handleGroupKeyRequest,
		},
		{
			frameType:  typeGroupKeyResponse,
			plane:      planeControl,
			maxPayload: uint32(maximumGroupKeyResponseFramePayload),
			handle:     (*Bounce).handleGroupKeyResponse,
		},
		{
			frameType:       typeEncryptedFrame,
			plane:           planeControl,
			handleEncrypted: (*Bounce).handleEncryptedFrame,
		},
		{
			frameType: typeEncryptedCatchUp,
			plane:     planeControl,
			handle:    (*Bounce).handleEncryptedCatchUp,
		},
		{
			frameType: typeEncryptedReceive,
			plane:     planeControl,
			handle:    (*Bounce).handleEncryptedReceive,
		},
		{
			frameType:       typeMailboxRequest,
			plane:           planeControl,
			handleEncrypted: (*Bounce).handleMailboxRequest,
		},
		{
			frameType:  typeEncryptedReferenceOfferChallenge,
			plane:      planeControl,
			maxPayload: small,
			handle:     (*Bounce).handleEncryptedReferenceOfferChallenge,
		},
		{
			frameType:       typeEncryptedReferenceOfferResponse,
			plane:           planeControl,
			maxPayload:      small,
			handleEncrypted: (*Bounce).handleEncryptedReferenceOfferResponse,
		},
		{
			frameType: typeEncryptedStorageReferenceOffer,
			plane:     planeControl,
			handle:    (*Bounce).handleEncryptedStorageReferenceOffer,
		},
		{
			frameType:       typeEncryptedStorageReferenceRequest,
			plane:           planeControl,
			handleEncrypted: (*Bounce).handleEncryptedStorageReferenceRequest,
		},
		{
			frameType:       typeEncryptedChunkStorageRequest,
			plane:           planeControl,
			handleEncrypted: (*Bounce).handleEncryptedChunkStorageRequest,
		},
		{
			frameType:       typeRequestECRO,
			plane:           planeControl,
			maxPayload:      small,
			handleEncrypted: (*Bounce).handleRequestECRO,
		},
		{
			frameType:       typeEncryptedClearBefore,
			plane:           planeControl,
			table:           "encrypted_clear_befores",
			handleEncrypted: (*Bounce).handleEncryptedClearBefore,
		},

		// ---- Direct / interactive / pairing / management frames ----
		{
			frameType:  typeSyncDeviceRequest,
			plane:      planeDirect,
			maxPayload: devMax,
			handle:     (*Bounce).handleSyncDeviceRequest,
		},
		{
			frameType:           typeSyncDeviceRequestAccepted,
			plane:               planeDirect,
			maxPayload:          maximumUpdateGroupFramePayload,
			allowWithoutProfile: true,
			handle:              (*Bounce).handleSyncDeviceRequestAccepted,
		},
		{
			frameType:           typeSyncDeviceRequestRejected,
			plane:               planeDirect,
			maxPayload:          small,
			allowWithoutProfile: true,
			handle:              (*Bounce).handleSyncDeviceRequestRejected,
		},
		{
			frameType:  typeAddUserRequest,
			plane:      planeDirect,
			maxPayload: maximumAddUserFramePayload,
			handle:     (*Bounce).handleAddUserRequest,
		},
		{
			frameType:  typeAddUserRequestAccepted,
			plane:      planeDirect,
			maxPayload: maximumAddUserFramePayload,
			handle:     (*Bounce).handleAddUserRequestAccepted,
		},
		{
			frameType:  typeAddUserRequestRejected,
			plane:      planeDirect,
			maxPayload: small,
			handle:     (*Bounce).handleAddUserRequestRejected,
		},
		{
			frameType:  typeTypingIndicator,
			plane:      planeDirect,
			maxPayload: small,
			signed:     true,
			handle:     (*Bounce).handleTypingIndicator,
		},
		{
			frameType:  typeActiveDevice,
			plane:      planeDirect,
			maxPayload: small,
			handle:     (*Bounce).handleActiveDevice,
		},
		{
			frameType:       typeEncryptedDeviceManagementRequest,
			plane:           planeDirect,
			maxPayload:      small,
			handleEncrypted: (*Bounce).handleEncryptedDeviceManagementRequest,
		},
		{
			frameType:  typeEncryptedDeviceManagementResponse,
			plane:      planeDirect,
			maxPayload: devMax,
			handle:     (*Bounce).handleEncryptedDeviceManagementResponse,
		},
		{
			frameType:       typeManageEncryptedDevice,
			plane:           planeDirect,
			maxPayload:      small,
			handleEncrypted: (*Bounce).handleManageEncryptedDevice,
		},
		{
			frameType:  typeEncryptedDeviceManagementActionResponse,
			plane:      planeDirect,
			maxPayload: small,
			handle:     (*Bounce).handleEncryptedDeviceManagementActionResponse,
		},
		{
			frameType:       typeGetManagementKeyHash,
			plane:           planeDirect,
			maxPayload:      small,
			handleEncrypted: (*Bounce).handleGetManagementKeyHash,
		},
		{
			frameType:  typeManagementKeyHashResponse,
			plane:      planeDirect,
			maxPayload: small,
			handle:     (*Bounce).handleManagementKeyHashResponse,
		},
	}

	for _, spec := range specs {
		if _, dup := frameSpecsByType[spec.frameType]; dup {
			log.WithField("type", spec.frameType).Fatal("duplicate frame type in frame registry")
		}
		frameSpecsByType[spec.frameType] = spec
		if spec.maxPayload > 0 {
			maximumPayloadByFrameType[spec.frameType] = spec.maxPayload
		}
		if spec.plane == planeReplicated {
			rank := len(referencedFrames)
			referencedFrames = append(referencedFrames, spec)
			referencedFramesByType[spec.frameType] = spec
			referencedTypes = append(referencedTypes, spec.frameType)
			typeTable[spec.frameType] = spec.table
			catchUpOrder[spec.frameType] = rank
			allowedCatchUpFrames[spec.frameType] = true
		}
	}
}

func isSignedFrameType(frameType uint16) bool {
	s := frameSpecsByType[frameType]
	return s != nil && s.signed
}

func maxPayloadForFrameType(frameType uint16) (uint32, bool) {
	s := frameSpecsByType[frameType]
	if s == nil || s.maxPayload == 0 {
		return 0, false
	}
	return s.maxPayload, true
}

func frameAllowedWithoutProfile(frameType uint16) bool {
	s := frameSpecsByType[frameType]
	return s != nil && s.allowWithoutProfile
}

func frameAllowedFromRevoked(frameType uint16) bool {
	s := frameSpecsByType[frameType]
	return s != nil && s.allowFromRevoked
}

func frameAllowedToRevoked(frameType uint16) bool {
	s := frameSpecsByType[frameType]
	return s != nil && s.allowToRevoked
}

func frameAllowedToEncryptedDevice(frameType uint16) bool {
	s := frameSpecsByType[frameType]
	return s != nil && s.handleEncrypted != nil
}

func tableForAckedFrame(frameType uint16, encrypted bool) (string, bool) {
	if encrypted {
		if frameType == typeEncryptedChunkOffer {
			return "encrypted_chunk_offers", true
		}
		return "encrypted_frames", true
	}
	s := frameSpecsByType[frameType]
	if s == nil || s.table == "" {
		return "", false
	}
	return s.table, true
}

func (b *Bounce) handlerFor(frameType uint16, encrypted bool) (frameHandlerFn, bool) {
	s := frameSpecsByType[frameType]
	if s == nil {
		return nil, false
	}
	if encrypted {
		return s.handleEncrypted, s.handleEncrypted != nil
	}
	return s.handle, s.handle != nil
}

func (b *Bounce) getHandlers(encrypted bool) map[uint16]func(ID, []byte, *signature, bool) (broadcastable, bool) {
	out := make(map[uint16]func(ID, []byte, *signature, bool) (broadcastable, bool), len(frameSpecsByType))
	for ft, spec := range frameSpecsByType {
		fn := spec.handle
		if encrypted {
			fn = spec.handleEncrypted
		}
		if fn != nil {
			h := fn
			out[ft] = func(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
				return h(b, peer, payload, sig, catchUp)
			}
		}
	}
	return out
}

// framePtr constrains PT to be *T where *T is a broadcastable.
type framePtr[T any] interface {
	*T
	broadcastable
}

// loadFrames builds the per-type loader stored in frameSpec.load.
func loadFrames[T any, PT framePtr[T]](preload bool) func(*Bounce, []ID) []broadcastable {
	return func(b *Bounce, ids []ID) []broadcastable {
		if len(ids) == 0 {
			return []broadcastable{}
		}
		loaded := make([]broadcastable, 0, len(ids))
		for start := 0; start < len(ids); start += catchUpMetadataBatchSize {
			end := min(start+catchUpMetadataBatchSize, len(ids))
			var rows []T
			query := b.database
			if preload {
				query = query.Preload(clause.Associations)
			}
			if err := query.Where("id IN ?", ids[start:end]).Find(&rows).Error; err != nil {
				log.WithError(err).Fatal("database error querying for requested frames")
			}
			for i := range rows {
				loaded = append(loaded, PT(&rows[i]))
			}
		}
		return loaded
	}
}

func loadDevicesForCatchUp(b *Bounce, ids []ID) []broadcastable {
	loaded := loadFrames[device](true)(b, ids)
	for _, br := range loaded {
		if dev, ok := br.(*device); ok {
			b.attachDeviceListeners(dev)
		}
	}
	return loaded
}
