package chat

import (
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm/clause"
)

var (
	// Look up a referenced frame definition by frame type
	referencedFramesByType = map[uint16]*referencedFrame{}

	// All types that can be synced via the reference flow
	referencedTypes []uint16

	// Database table names for each referenced frame
	typeTable = map[uint16]string{}

	// Order of frames inside of a catchup, when the timestamps are identical
	catchUpOrder = map[uint16]int{}

	// Frames that are allowed inside of a catch up
	allowedCatchUpFrames = map[uint16]bool{}
)

func init() {
	for i := range referencedFrames {
		rf := referencedFrames[i]

		if _, duplicate := referencedFramesByType[rf.frameType]; duplicate {
			log.WithFields(log.Fields{
				"type": rf.frameType,
			}).Fatal("duplicate frame type in the frame registry")
		}

		referencedFramesByType[rf.frameType] = rf
		typeTable[rf.frameType] = rf.table
		catchUpOrder[rf.frameType] = i
		allowedCatchUpFrames[rf.frameType] = true
		referencedTypes = append(referencedTypes, rf.frameType)
	}
}

type referencedFrame struct {
	frameType  uint16
	table      string
	dialWorthy bool
	load       func(b *Bounce, ids []ID) []broadcastable
	offer      func(b *Bounce, deviceID ID, userID ID, limit int) []frameReference
}

// All frames that are part of the reference flow have additional information defined here.  The order
// of the frames here is used both to fill split reference offers (identity, settings, and group consensus
// before bulk content so group-introduced users, confirmations, and blocked groups settle before messages)
// and to tie break identical timestamps when sorting these frames in a catchup.
var referencedFrames = []*referencedFrame{
	{
		frameType:  typeAddUser,
		table:      "add_users",
		dialWorthy: true,
		load:       loadFrames[addUser](false),
		offer:      (*Bounce).getAddUsersToOffer,
	},
	{
		frameType:  typeUpdateSettings,
		table:      "update_settings",
		dialWorthy: true,
		load:       loadFrames[updateSettings](false),
		offer:      (*Bounce).getUpdateSettingsToOffer,
	},
	{
		frameType:  typeGroupCreation,
		table:      "group_creations",
		dialWorthy: true,
		load:       loadFrames[groupCreation](false),
		offer:      (*Bounce).getGroupCreationsToOffer,
	},
	{
		frameType:  typeUpdateGroup,
		table:      "update_groups",
		dialWorthy: true,
		load:       loadFrames[updateGroup](false),
		offer:      (*Bounce).getUpdateGroupsToOffer,
	},
	{
		frameType:  typeDevice,
		table:      "devices",
		dialWorthy: true,
		load:       loadDevicesForCatchUp,
		offer:      (*Bounce).getDevicesToOffer,
	},
	{
		frameType:  typeUpdateDevice,
		table:      "update_devices",
		dialWorthy: true,
		load:       loadFrames[updateDevice](false),
		offer:      (*Bounce).getUpdateDevicesToOffer,
	},
	{
		frameType:  typeConfirmation,
		table:      "confirmations",
		dialWorthy: true,
		load:       loadFrames[confirmation](false),
		offer:      (*Bounce).getConfirmationsToOffer,
	},
	{
		frameType: typeUpdateUser,
		table:     "update_users",
		load:      loadFrames[updateUser](false),
		offer:     (*Bounce).getUpdateUsersToOffer,
	},
	{
		frameType: typeUpdateDM,
		table:     "update_dms",
		load:      loadFrames[updateDM](false),
		offer:     (*Bounce).getUpdateDMsToOffer,
	},
	{
		frameType:  typeDirectMessage,
		table:      "direct_messages",
		dialWorthy: true,
		load:       loadFrames[directMessage](false),
		offer:      (*Bounce).getDirectMessagesToOffer,
	},
	{
		frameType:  typeGroupMessage,
		table:      "group_messages",
		dialWorthy: true,
		load:       loadFrames[groupMessage](false),
		offer:      (*Bounce).getGroupMessagesToOffer,
	},
	{
		frameType:  typeReadReceipt,
		table:      "read_receipts",
		dialWorthy: true,
		load:       loadFrames[readReceipt](false),
		offer:      (*Bounce).getReadReceiptsToOffer,
	},
	{
		frameType:  typeFile,
		table:      "files",
		dialWorthy: true,
		load:       loadFrames[file](false),
		offer:      (*Bounce).getFilesToOffer,
	},
	{
		frameType:  typeChunkOffer,
		table:      "chunk_offers",
		dialWorthy: true,
		load:       loadFrames[chunkOffer](false),
		offer:      (*Bounce).getChunkOffersToOffer,
	},
	{
		frameType:  typeEncryptedChunkOffer,
		table:      "encrypted_chunk_offers",
		dialWorthy: true,
		load:       loadFrames[encryptedChunkOffer](false),
		offer:      (*Bounce).getEncryptedChunkOffersToOffer,
	},
	{
		frameType:  typeDraft,
		table:      "drafts",
		dialWorthy: true,
		load:       loadFrames[draft](false),
		offer:      (*Bounce).getDraftsToOffer,
	},
}

// framePtr constrains PT to be *T where *T is a broadcastable. This is what
// lets loadFrames allocate a T, hand back a pointer to it, and still satisfy
// the interface - a plain [T broadcastable] would require the value type to
// implement it, which none of these do.
type framePtr[T any] interface {
	*T
	broadcastable
}

// loadFrames builds the per-type loader stored in referencedFrame.load.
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
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error querying for requested frames")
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
