package chat

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	log "github.com/sirupsen/logrus"
)

// Who a peer address belongs to can only change when a device row is created, an encrypted sync device is added, or
// the encrypted device cache is written.  Each of those bumps this generation, so a socket loop that could not place
// its peer re-resolves it only once something that could change the answer has happened, rather than on every
// frame.  Without that, each frame from a peer we cannot place costs several database queries, and a stream of tiny
// frames from a stranger keeps the connection pool busy for everything else.
var peerIdentityGeneration atomic.Uint64

func peerIdentitiesChanged() {
	peerIdentityGeneration.Add(1)
}

type identityWatch struct {
	seen uint64
}

func watchPeerIdentities() *identityWatch {
	return &identityWatch{seen: peerIdentityGeneration.Load()}
}

func (w *identityWatch) changed() bool {
	current := peerIdentityGeneration.Load()
	if current == w.seen {
		return false
	}
	w.seen = current
	return true
}

func restrictDatabaseFiles(dsn string) {
	path := strings.SplitN(dsn, "?", 2)[0]
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		err := os.Chmod(file, 0600)
		if err != nil && !os.IsNotExist(err) {
			log.WithFields(log.Fields{
				"file":  file,
				"error": err.Error(),
			}).Warn("could not restrict database file mode")
		}
	}
}

// platformContextKey is where the install's Platform is kept in the context of the engine's database
type platformContextKey struct{}

// The DSN a database is opened with holds its key, so only the path is ever logged
func (b *Bounce) openDatabase(databaseKey []byte) {
	databasePath := b.platform.ConfigDirectory + "/bounce.db"
	databaseFile := databasePath + "?_journal_mode=WAL&_busy_timeout=10000&_txlock=immediate&_key=" + sqlcipherKey(databaseKey)
	if testing.Testing() {
		databaseFile += "&_synchronous=OFF"
	} else {
		databaseFile += "&_synchronous=FULL"
	}

	// Define a logger for gorm that uses logrus
	databaseLogLevel := logger.Error
	if os.Getenv("DEBUG") == "true" {
		databaseLogLevel = logger.Warn
	}
	gormLogger := logger.New(
		gormLogWriter{},
		logger.Config{
			LogLevel:                  databaseLogLevel,
			SlowThreshold:             200 * time.Millisecond,
			IgnoreRecordNotFoundError: true,
			ParameterizedQueries:      true,
		},
	)

	// Open the database
	var err error
	b.database, err = gorm.Open(sqlite.Open(databaseFile), &gorm.Config{
		TranslateError:                           true,
		Logger:                                   gormLogger,
		CreateBatchSize:                          1000,
		DisableForeignKeyConstraintWhenMigrating: true, // Use GORM hooks, not schema constraints
	})
	if err != nil {
		log.WithFields(log.Fields{
			"file":  databasePath,
			"error": err.Error(),
		}).Fatal("error opening database")
	}
	restrictDatabaseFiles(databasePath)
	b.requireEncryptedDatabase()

	// A hook on a model is handed the database and nothing else, so what a hook needs of the engine travels with it
	b.database = b.database.WithContext(context.WithValue(context.Background(), platformContextKey{}, b.platform))

	// Keep a small SQLite WAL pool (4 connections) so concurrent reads don't wait behind each other; writes still serialize via _txlock=immediate.
	sqliteDB, err := b.database.DB()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error getting underlying database interface from gorm while opening database")
	}
	sqliteDB.SetMaxOpenConns(4)
	sqliteDB.SetMaxIdleConns(4)

	// Migrate
	err = b.database.AutoMigrate(
		&user{},
		&device{},
		&introductionSignature{},
		&directMessage{},
		&syncDeviceOffer{},
		&deliveryRecord{},
		&updateDM{},
		&groupCreation{},
		&group{},
		&groupMessage{},
		&updateGroup{},
		&addUser{},
		&addUserOffer{},
		&customScope{},
		&departedGroup{},
		&confirmation{},
		&profileSettings{},
		&updateUser{},
		&updateDevice{},
		&readReceipt{},
		&updateSettings{},
		&file{},
		&chunk{},
		&chunkOffer{},
		&imageAttachment{},
		&fileAttachment{},
		&encryptedSyncDevice{},
		&draft{},
		&encryptedChunkOffer{},
		&encryptedClearBefore{},
		&groupKey{},
		&dmKey{},
		&userKeyHistory{},
	)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error migrating the database")
	}

	// Set bool values that are nulled
	err = b.database.Table("profile_settings").Where("default_send_read_receipts IS NULL").Update("default_send_read_receipts", true).Error
	if err != nil {
		log.WithFields(log.Fields{"error": err.Error()}).Fatal("error migrating profile settings")
	}
	err = b.database.Table("profile_settings").Where("default_send_typing_indicators IS NULL").Update("default_send_typing_indicators", true).Error
	if err != nil {
		log.WithFields(log.Fields{"error": err.Error()}).Fatal("error migrating profile settings")
	}
	err = b.database.Table("profile_settings").Where("new_group_restrict_user_management IS NULL").Update("new_group_restrict_user_management", true).Error
	if err != nil {
		log.WithFields(log.Fields{"error": err.Error()}).Fatal("error migrating profile settings")
	}
	err = b.database.Table("profile_settings").Where("new_group_restrict_group_edits IS NULL").Update("new_group_restrict_group_edits", false).Error
	if err != nil {
		log.WithFields(log.Fields{"error": err.Error()}).Fatal("error migrating profile settings")
	}
	err = b.database.Table("profile_settings").Where("new_group_restrict_posting IS NULL").Update("new_group_restrict_posting", false).Error
	if err != nil {
		log.WithFields(log.Fields{"error": err.Error()}).Fatal("error migrating profile settings")
	}

	// Load revoked devices into the in-memory map
	b.populateRevokedDevices()
}

// requireEncryptedDatabase stops the engine unless the database it has just opened is being encrypted.  A driver
// that ignored the key would otherwise read and write a plaintext database without a word, so the cipher is asked
// directly and anything but a clear yes is fatal.
func (b *Bounce) requireEncryptedDatabase() {
	var cipherStatus string
	err := b.database.Raw("PRAGMA cipher_status").Scan(&cipherStatus).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error checking that the database is encrypted")
	}
	if cipherStatus != "1" {
		log.Fatal("the database was opened without encryption")
	}
}

func (b *Bounce) deviceIsRevoked() bool {
	dev, ok := b.getDeviceFromAddress(b.network.Address())
	if !ok {
		return false
	}
	return dev.RevokedAt != 0
}

// deleteEach deletes every row of T matching the conditions and runs T's delete hooks once per row.  There are no
// foreign keys in this schema; a parent's AfterDelete hook is what removes its children.  GORM runs that hook once,
// on the first returned row, when the destination is a struct, and on a zero value when there is no RETURNING, so
// a delete through a struct literal only ever cascades one row at best.  A slice destination is what makes the
// hook run for each row, so every delete of a hooked model by condition goes through here.
func deleteEach[T any](db *gorm.DB, query string, args ...interface{}) error {
	var rows []T
	return db.Clauses(clause.Returning{}).Where(query, args...).Delete(&rows).Error
}

func (b *Bounce) pruneDirectMessages() {
	// Delete messages from the database that are past expiration
	err := deleteEach[directMessage](b.database, "delete_at != 0 AND delete_at < ?", time.Now().Unix())
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error batch deleting direct messages past retention")
	}

	// Find messages that will expire in the future and create goroutines to delete them when needed
	var dmsToDeleteLater []directMessage
	err = b.database.Select("id", "delete_at").Where("delete_at != 0").Find(&dmsToDeleteLater).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting direct messages that will expire")
	}
	for _, dm := range dmsToDeleteLater {
		b.background(func() { b.deleteDirectMessageAt(dm.DeleteAt, dm.ID) })
	}

	// Mark any messages that can no longer be delivered as undeliverable
	now := time.Now()
	var undeliverableDMs []directMessage
	err = b.database.
		Select("direct_messages.id").
		Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == direct_messages.id AND delivery_records.frame_type == ?", typeDirectMessage).
		Where(
			"delivery_records.id IS NULL AND direct_messages.written_at <= ? AND undeliverable = false",
			now.Add(-undeliverableAfter).Unix(),
		).
		Find(&undeliverableDMs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting direct messages that are undeliverable while pruning database")
	}
	for _, dm := range undeliverableDMs {
		err = b.database.Model(&dm).Update("undeliverable", true).Error
		if err != nil {
			log.WithFields(log.Fields{
				"message_id": dm.ID,
				"error":      err.Error(),
			}).Fatal("error updating undeliverable field of undeliverable direct message")
		}
	}
}

func (b *Bounce) pruneGroupMessages() {
	// Delete messages from the database that are past expiration
	err := deleteEach[groupMessage](b.database, "delete_at != 0 AND delete_at < ?", time.Now().Unix())
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error batch deleting group messages past retention")
	}

	// Find messages that will expire in the future and create goroutines to delete them when needed
	var gmsToDeleteLater []groupMessage
	err = b.database.Select("id", "delete_at").Where("delete_at != 0").Find(&gmsToDeleteLater).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting group messages that will expire")
	}
	for _, gm := range gmsToDeleteLater {
		b.background(func() { b.deleteGroupMessageAt(gm.DeleteAt, gm.ID) })
	}

	// Mark any messages that can no longer be delivered as undeliverable
	now := time.Now()
	var undeliverableGMs []groupMessage
	err = b.database.
		Select("group_messages.id").
		Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == group_messages.id AND delivery_records.frame_type == ?", typeGroupMessage).
		Where(
			"delivery_records.id IS NULL AND group_messages.written_at <= ? AND undeliverable = false",
			now.Add(-undeliverableAfter).Unix(),
		).
		Find(&undeliverableGMs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting group messages that are undeliverable while pruning database")
	}
	for _, gm := range undeliverableGMs {
		err = b.database.Model(&gm).Update("undeliverable", true).Error
		if err != nil {
			log.WithFields(log.Fields{
				"message_id": gm.ID,
				"error":      err.Error(),
			}).Fatal("error updating undeliverable field of undeliverable group message")
		}
	}
}

func (b *Bounce) pruneUndeliverableCustomScopes() {
	deleteBefore := time.Now().Unix() - int64(undeliverableAfter.Seconds())

	// Prune update groups
	err := deleteEach[updateGroup](b.database, "custom_scope != ? AND timestamp < ?", NilID, deleteBefore)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error pruning update groups")
	}
}

func (b *Bounce) pruneUnverifiedUpdateGroups() {
	groupMutex.Lock()
	defer groupMutex.Unlock()

	me, ok := b.currentUser()
	if !ok {
		return
	}

	cutoff := time.Now().Unix() - int64(unverifiedUpdateGroupLifetime.Seconds())
	var orphans []updateGroup
	err := b.database.
		Select("id", "actor", "target", "timestamp", "type", "data", "signer", "custom_scope").
		Where(
			`saved_at < ?
			 AND custom_scope = ?
			 AND (target NOT IN (SELECT id FROM group_creations) OR applied = ?)`,
			cutoff,
			NilID,
			false,
		).Find(&orphans).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up unverified update groups")
	}

	creationCache := map[ID]bool{}
	stateCache := map[ID]*groupState{}
	for _, ug := range orphans {
		haveCreation, cached := creationCache[ug.Target]
		if !cached {
			haveCreation = b.haveGroupCreation(ug.Target)
			creationCache[ug.Target] = haveCreation
		}

		if b.updateGroupIsPruneExempt(ug, me.ID, haveCreation) {
			continue
		}

		// For a known group whose signer is known and not revoked before the update's timestamp, keep
		// unapplied updates authored by current members or invitees (e.g. updates rolled back by consensus);
		// prune updates authored by non-participants or post-revocation signers.
		if haveCreation {
			if signerDev, signerKnown := b.getDeviceFromAddress(ug.Signer); signerKnown && !(signerDev.RevokedAt != 0 && signerDev.RevokedAt < ug.Timestamp) {
				topState, stateCached := stateCache[ug.Target]
				if !stateCached {
					if gs, gsErr := b.currentGroupState(ug.Target); gsErr == nil {
						topState = &gs
					}
					stateCache[ug.Target] = topState
				}
				if topState != nil && (topState.isMember(ug.Actor) || topState.isInvited(ug.Actor)) {
					continue
				}
			}
		}

		err = b.database.Delete(&ug).Error
		if err != nil {
			log.WithFields(log.Fields{
				"id":    ug.ID,
				"error": err.Error(),
			}).Error("error pruning unverified update group")
		}
	}
}

// pruneEarlyConfirmations forgets confirmations of updates that never arrived.  A confirmation reaching us before its
// update is kept so it can count when the update does arrive, but any known peer can sign any ID, so one that has
// waited as long as an unverified update is allowed to is dropped in bounded batches.
func (b *Bounce) pruneEarlyConfirmations() {
	cutoff := time.Now().Unix() - int64(unverifiedUpdateGroupLifetime.Seconds())
	for {
		var ids []ID
		err := b.database.Model(&confirmation{}).
			Where("saved_at < ? AND update_group_id NOT IN (SELECT id FROM update_groups)", cutoff).
			Limit(500).
			Pluck("id", &ids).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error loading early confirmations to prune")
		}
		if len(ids) == 0 {
			return
		}
		if err := b.database.Where("frame_id IN ? AND frame_type = ?", ids, typeConfirmation).Delete(&deliveryRecord{}).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error pruning early confirmation delivery records")
		}
		if err := b.database.Where("id IN ?", ids).Delete(&confirmation{}).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error pruning early confirmations")
		}
	}
}

// keepDatabasePruned runs the periodic prunes for the life of the engine: rows that are only worth keeping for a
// while and have no event of their own to remove them
func (b *Bounce) keepDatabasePruned() {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-ticker.C:
			b.pruneUnverifiedUpdateGroups()
			b.pruneEarlyConfirmations()
			b.pruneEarlyReadReceipts()
			b.pruneUnreferencedFiles()
			b.pruneAddUserOffers()
			b.pruneSyncDeviceOffers()
		}
	}
}

// messageAttachments loads image and file attachments grouped by message ID without GORM's Preload IN-clause,
// which hits SQLite's SQLITE_MAX_VARIABLE_NUMBER (32,766) once a table or thread exceeds that many messages.
// Passing nil loads all attachments in two single queries; passing a slice queries in 500-ID batches.
func (b *Bounce) messageAttachments(messageIDs []ID) (map[ID][]ImageAttachment, map[ID][]FileAttachment) {
	var imageRows []imageAttachment
	var fileRows []fileAttachment

	if messageIDs == nil {
		if err := b.database.Find(&imageRows).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up image attachments")
		}
		if err := b.database.Find(&fileRows).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up file attachments")
		}
	} else if len(messageIDs) > 0 {
		const batchSize = 500
		for start := 0; start < len(messageIDs); start += batchSize {
			batch := messageIDs[start:min(start+batchSize, len(messageIDs))]
			var imgBatch []imageAttachment
			if err := b.database.Where("message_id IN ?", batch).Find(&imgBatch).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up image attachments")
			}
			imageRows = append(imageRows, imgBatch...)

			var fileBatch []fileAttachment
			if err := b.database.Where("message_id IN ?", batch).Find(&fileBatch).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up file attachments")
			}
			fileRows = append(fileRows, fileBatch...)
		}
	}

	imagesByMsg := make(map[ID][]ImageAttachment, len(imageRows))
	for _, ia := range imageRows {
		imagesByMsg[ia.MessageID] = append(imagesByMsg[ia.MessageID], ImageAttachment{
			ID:       ia.FileID,
			Name:     ia.Name,
			Size:     ia.Size,
			Width:    ia.Width,
			Height:   ia.Height,
			BlurHash: ia.BlurHash,
		})
	}
	filesByMsg := make(map[ID][]FileAttachment, len(fileRows))
	for _, fa := range fileRows {
		filesByMsg[fa.MessageID] = append(filesByMsg[fa.MessageID], FileAttachment{
			ID:   fa.FileID,
			Name: fa.Name,
			Size: fa.Size,
		})
	}
	return imagesByMsg, filesByMsg
}

func (b *Bounce) getInitialState() InitialState {
	// Prune the database
	b.pruneDirectMessages()
	b.pruneGroupMessages()
	b.pruneUndeliverableCustomScopes()
	b.pruneUnverifiedUpdateGroups()
	b.pruneEarlyConfirmations()
	b.pruneEarlyReadReceipts()
	b.pruneUnreferencedFiles()
	b.pruneAddUserOffers()
	b.pruneSyncDeviceOffers()

	// Load the profile and sync devices
	var profile *User
	var settings Settings
	syncDevices := []Device{}
	var dbProfile user
	err := b.database.Preload(clause.Associations).Where("profile = ?", true).First(&dbProfile).Error
	if err == nil {
		exportedProfile := dbProfile.exportedUser()
		profile = &exportedProfile
		settings.DefaultDMRetention = dbProfile.ProfileSettings.DefaultDMRetention
		settings.DefaultGroupRetention = dbProfile.ProfileSettings.DefaultGroupRetention
		settings.DefaultSendReadReceipts = dbProfile.ProfileSettings.DefaultSendReadReceipts
		settings.DefaultSendTypingIndicators = dbProfile.ProfileSettings.DefaultSendTypingIndicators
		settings.NewGroupRestrictUserManagement = dbProfile.ProfileSettings.NewGroupRestrictUserManagement
		settings.NewGroupRestrictGroupEdits = dbProfile.ProfileSettings.NewGroupRestrictGroupEdits
		settings.NewGroupRestrictPosting = dbProfile.ProfileSettings.NewGroupRestrictPosting
		for _, dev := range dbProfile.Devices {
			if dev.RevokedAt != 0 {
				continue
			}
			syncDevices = append(
				syncDevices,
				Device{
					ID:        dev.ID,
					Name:      dev.Name,
					Address:   dev.Address,
					CreatedAt: dev.Timestamp,
					LastSeen:  dev.LastSeen,
					Local:     dev.Address == b.network.Address(),
					Encrypted: false,
					Online:    false,
				},
			)
		}

		var allEncryptedSyncDevices []encryptedSyncDevice
		err = b.database.Find(&allEncryptedSyncDevices).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error getting all encrypted sync devices")
		}
		for _, esd := range allEncryptedSyncDevices {
			encryptedDeviceCacheMutex.Lock()
			encryptedDeviceCache[esd.Address] = dbProfile.ID
			encryptedDeviceCacheMutex.Unlock()
			peerIdentitiesChanged()
			syncDevices = append(
				syncDevices,
				Device{
					ID:        esd.ID,
					Name:      esd.Name,
					Address:   esd.Address,
					CreatedAt: esd.CreatedAt,
					LastSeen:  esd.LastSeen,
					Local:     false,
					Encrypted: true,
					Online:    false,
				},
			)
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up profile user")
	}

	// Load all users
	users := []user{}
	err = b.database.Where("profile = ?", false).Find(&users).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up all users")
	}
	chatUsers := []User{}
	for _, u := range users {
		chatUsers = append(chatUsers, u.exportedUser())

		if u.Blocked {
			cacheBlockedUser(u.ID)
		}

		if len(u.EncryptedDevices) > 0 {
			for _, addr := range strings.Split(u.EncryptedDevices, ",") {
				// A verified device always wins over a claim that the same address is an encrypted device
				if _, isDevice := b.getDeviceFromAddress(addr); isDevice {
					log.WithFields(log.Fields{
						"address": addr,
						"user":    u.ID,
					}).Warn("ignoring encrypted device claim for an address that is a verified device")
					continue
				}

				encryptedDeviceCacheMutex.Lock()
				assigned, ok := encryptedDeviceCache[addr]
				if ok {
					if assigned != u.ID {
						log.WithFields(log.Fields{
							"assigned_to": assigned,
							"claiming":    u.ID,
							"address":     addr,
						}).Error("encrypted device already assigned to different user")
						encryptedDeviceCacheMutex.Unlock()
						continue
					}
				}
				encryptedDeviceCache[addr] = u.ID
				encryptedDeviceCacheMutex.Unlock()
				peerIdentitiesChanged()
			}
		}
	}

	// Load all groups
	groups := []group{}
	err = b.database.Preload(clause.Associations).Find(&groups).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up all groups")
	}
	chatGroups := []Group{}
	for _, g := range groups {
		imageHistory, err := parseIDList(g.Images)
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": g.ID,
			}).Error("skipping invalid IDs in group image list")
		}
		userList := []User{}
		for _, u := range g.Users {
			userList = append(userList, User{ID: u.ID, Name: u.Name})
		}
		adminList, err := parseIDList(g.Admins)
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": g.ID,
			}).Error("skipping invalid IDs in group admin list")
		}
		invitedList := []User{}
		invitedIDs, err := parseIDList(g.Invites)
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": g.ID,
			}).Error("skipping invalid IDs in group invite list")
		}
		for _, invitedID := range invitedIDs {
			var u user
			err = b.database.Select("name").First(&u, "id = ?", invitedID).Error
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
			invitedList = append(invitedList, User{ID: invitedID, Name: u.Name})
		}
		blockedList, err := parseIDList(g.BlockedUsers)
		if err != nil {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": g.ID,
			}).Error("skipping invalid IDs in group blocked user list")
		}
		chatGroups = append(chatGroups, Group{
			ID:                             g.ID,
			Name:                           g.Name,
			Images:                         imageHistory,
			Users:                          userList,
			Admins:                         adminList,
			Invites:                        invitedList,
			InvitedBy:                      g.InvitedBy,
			InvitedAt:                      g.InvitedAt,
			AcceptedAt:                     g.AcceptedAt,
			BlockedUsers:                   blockedList,
			CreatedBy:                      g.CreatedBy,
			CreatedAt:                      g.CreatedAt,
			Retention:                      g.Retention,
			MutedUntil:                     g.MutedUntil,
			LastActivity:                   g.LastActivity,
			RestrictUserManagement:         g.RestrictUserManagement,
			RestrictGroupEdits:             g.RestrictGroupEdits,
			RestrictPosting:                g.RestrictPosting,
			OverrideReadReceiptSetting:     g.ReadReceiptsOverridden,
			ReadReceiptsEnabled:            g.ReadReceiptsEnabled,
			OverrideTypingIndicatorSetting: g.TypingIndicatorsOverridden,
			TypingIndicatorsEnabled:        g.TypingIndicatorsEnabled,
			LastOpened:                     g.LastOpened,
		})
	}

	// Load all message attachments once without GORM's unbounded Preload IN-clause
	imagesByMsg, filesByMsg := b.messageAttachments(nil)

	// Load all direct messages
	dms := []directMessage{}
	err = b.database.
		Select("id", "author", "xor", "written_at", "saved_at", "delete_at", "text", "seen", "undeliverable").
		Order("saved_at asc").
		Find(&dms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up all direct messages")
	}

	dmRRs := []readReceipt{}
	err = b.database.Select("id", "actor", "target").Where("target_type = ? AND destination != ?", typeDirectMessage, NilID).Find(&dmRRs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error looking up read receipts")
	}
	dmRRmap := groupReadReceiptsByTarget(dmRRs)

	dmDRmap := b.deliveredUsers(typeDirectMessage, nil)

	exportedDMs := []DirectMessage{}
	for _, dm := range dms {
		readReceipts, ok := dmRRmap[dm.ID]
		if !ok {
			readReceipts = []ReadReceipt{}
		}
		deliveredTo, ok := dmDRmap[dm.ID]
		if !ok {
			deliveredTo = []ID{}
			if !dm.Undeliverable {
				b.background(func() {
					b.checkIfDirectMessageUndeliverableAt(time.Unix(dm.WrittenAt, 0).Add(undeliverableAfter).Unix(), dm.ID)
				})
			}
		}
		uiImageAttachments, ok := imagesByMsg[dm.ID]
		if !ok {
			uiImageAttachments = []ImageAttachment{}
		}
		uiFileAttachments, ok := filesByMsg[dm.ID]
		if !ok {
			uiFileAttachments = []FileAttachment{}
		}
		exportedDMs = append(
			exportedDMs,
			DirectMessage{
				ID:               dm.ID,
				Author:           dm.Author,
				Thread:           dm.getDestination(b.currentUserID()),
				WrittenAt:        dm.WrittenAt,
				SavedAt:          dm.SavedAt,
				ExpiresAt:        dm.DeleteAt,
				Text:             dm.Text,
				ImageAttachments: uiImageAttachments,
				FileAttachments:  uiFileAttachments,
				Seen:             dm.Seen,
				Undeliverable:    dm.Undeliverable,
				ReadReceipts:     readReceipts,
				DeliveredTo:      deliveredTo,
			},
		)
	}

	udms := []updateDM{}
	err = b.database.Order("timestamp asc").Find(&udms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up all update DMs")
	}
	exportedUpdateDMRetentions := []UpdateDMRetention{}
	exportedUpdateDMClearHistories := []UpdateDMClearHistory{}
	for _, udm := range udms {
		switch udm.Type {
		case updateDMTypeChangeRetention:
			if len(udm.Data) != 8 {
				log.WithFields(log.Fields{
					"id": udm.ID,
				}).Warn("refusing to load invalid update DM from database")
				continue
			}
			exportedUpdateDMRetentions = append(
				exportedUpdateDMRetentions,
				UpdateDMRetention{
					ID:        udm.ID,
					Thread:    xor(udm.Target, b.currentUserID()),
					Actor:     udm.Actor,
					Timestamp: udm.Timestamp,
					Seen:      udm.Seen,
					Retention: int64(binary.LittleEndian.Uint64(udm.Data)),
				},
			)
		case updateDMTypeSetClearBefore:
			exportedUpdateDMClearHistories = append(
				exportedUpdateDMClearHistories,
				UpdateDMClearHistory{
					ID:        udm.ID,
					Thread:    xor(udm.Target, b.currentUserID()),
					Actor:     udm.Actor,
					Timestamp: udm.Timestamp,
					Seen:      udm.Seen,
					ClearTime: udm.Timestamp,
				},
			)
		}
	}

	// Load all group messages
	gms := []groupMessage{}
	err = b.database.
		Select("id", "author", "destination", "written_at", "saved_at", "delete_at", "text", "seen", "undeliverable").
		Order("saved_at asc").
		Find(&gms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up all group messages")
	}

	gmRRs := []readReceipt{}
	err = b.database.Select("id", "actor", "target").Where("target_type = ? AND destination != ?", typeGroupMessage, NilID).Find(&gmRRs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error looking up read receipts")
	}
	gmRRmap := groupReadReceiptsByTarget(gmRRs)

	gmDRmap := b.deliveredUsers(typeGroupMessage, nil)

	exportedGMs := []GroupMessage{}
	for _, gm := range gms {
		readReceipts, ok := gmRRmap[gm.ID]
		if !ok {
			readReceipts = []ReadReceipt{}
		}
		deliveredTo, ok := gmDRmap[gm.ID]
		if !ok {
			deliveredTo = []ID{}
			if !gm.Undeliverable {
				b.background(func() {
					b.checkIfGroupMessageUndeliverableAt(time.Unix(gm.WrittenAt, 0).Add(undeliverableAfter).Unix(), gm.ID)
				})
			}
		}
		uiImageAttachments, ok := imagesByMsg[gm.ID]
		if !ok {
			uiImageAttachments = []ImageAttachment{}
		}
		uiFileAttachments, ok := filesByMsg[gm.ID]
		if !ok {
			uiFileAttachments = []FileAttachment{}
		}
		exportedGMs = append(
			exportedGMs,
			GroupMessage{
				ID:               gm.ID,
				Author:           gm.Author,
				Thread:           gm.getDestination(b.currentUserID()),
				WrittenAt:        gm.WrittenAt,
				SavedAt:          gm.SavedAt,
				ExpiresAt:        gm.DeleteAt,
				Text:             gm.Text,
				ImageAttachments: uiImageAttachments,
				FileAttachments:  uiFileAttachments,
				Seen:             gm.Seen,
				Undeliverable:    gm.Undeliverable,
				ReadReceipts:     readReceipts,
				DeliveredTo:      deliveredTo,
			},
		)
	}

	// Load all update groups
	ugs := []updateGroup{}
	err = b.database.Where("applied = true AND custom_scope = ?", NilID).Order("timestamp asc").Find(&ugs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up all update groups")
	}
	exportedUpdateGroupRetentions := []UpdateGroupRetention{}
	exportedUpdateGroupNames := []UpdateGroupName{}
	exportedUpdateGroupInvitedUsers := []UpdateGroupInviteUser{}
	exportedUpdateGroupRemoveUsers := []UpdateGroupRemoveUser{}
	exportedUpdateGroupClearHistories := []UpdateGroupClearHistory{}
	exportedUpdateGroupAdminPromotions := []UpdateGroupAdminPromoted{}
	exportedUpdateGroupAdminDemotions := []UpdateGroupAdminDemoted{}
	exportedUpdateGroupUserManagementsRestricted := []UpdateGroupUserManagementRestricted{}
	exportedUpdateGroupUserManagementsUnrestricted := []UpdateGroupUserManagementUnrestricted{}
	exportedUpdateGroupEditsRestricted := []UpdateGroupEditsRestricted{}
	exportedUpdateGroupEditsUnrestricted := []UpdateGroupEditsUnrestricted{}
	exportedUpdateGroupPostingsRestricted := []UpdateGroupPostingRestricted{}
	exportedUpdateGroupPostingsUnrestricted := []UpdateGroupPostingUnrestricted{}
	exportedUpdateGroupUserBlockedGroups := []UserBlockedGroup{}
	exportedUpdateGroupUserChangedGroupImages := []UpdateGroupUserChangedGroupImage{}
	exportedUpdateGroupInvitesRevoked := []UpdateGroupInviteRevoked{}
	exportedUpdateGroupInvitesAccepted := []UpdateGroupInviteAccepted{}
	exportedUpdateGroupInvitesRejected := []UpdateGroupInviteRejected{}
	for _, ug := range ugs {
		switch ug.Type {
		case updateGroupTypeChangeName:
			exportedUpdateGroupNames = append(
				exportedUpdateGroupNames,
				UpdateGroupName{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
					Seen:      ug.Seen,
					Name:      string(ug.Data),
				},
			)
		case updateGroupTypeChangeRetention:
			if len(ug.Data) != 8 {
				log.WithFields(log.Fields{
					"id": ug.ID,
				}).Warn("refusing to load invalid update group from database")
				continue
			}
			exportedUpdateGroupRetentions = append(
				exportedUpdateGroupRetentions,
				UpdateGroupRetention{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
					Seen:      ug.Seen,
					Retention: int64(binary.LittleEndian.Uint64(ug.Data)),
				},
			)
		case updateGroupTypeInviteUser:
			var u user
			err := unmarshalMsgpack(ug.Data, &u)
			if err != nil {
				log.WithFields(log.Fields{
					"id":    ug.ID,
					"error": err.Error(),
				}).Fatal("error unmarshalling user in update group invite user in database")
			}

			exportedUpdateGroupInvitedUsers = append(
				exportedUpdateGroupInvitedUsers,
				UpdateGroupInviteUser{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
					Seen:      ug.Seen,
					User: User{
						ID:   u.ID,
						Name: u.Name,
					},
				},
			)
		case updateGroupTypeRemoveUser:
			userID, err := IDFromBytes(ug.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"data":  ug.Data,
					"error": err.Error(),
				}).Fatal("error parsing user ID for remove user in database")
			}
			exportedUpdateGroupRemoveUsers = append(
				exportedUpdateGroupRemoveUsers,
				UpdateGroupRemoveUser{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
					Seen:      ug.Seen,
					User:      userID,
				},
			)
		case updateGroupTypeSetClearBefore:
			exportedUpdateGroupClearHistories = append(
				exportedUpdateGroupClearHistories,
				UpdateGroupClearHistory{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
					Seen:      ug.Seen,
					ClearTime: ug.Timestamp,
				},
			)
		case updateGroupTypePromoteAdmin:
			userID, err := IDFromBytes(ug.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"data":  ug.Data,
					"error": err.Error(),
				}).Fatal("error parsing user ID for admin promotion in database")
			}

			exportedUpdateGroupAdminPromotions = append(
				exportedUpdateGroupAdminPromotions,
				UpdateGroupAdminPromoted{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
					Seen:      ug.Seen,
					UserID:    userID,
				},
			)
		case updateGroupTypeDemoteAdmin:
			userID, err := IDFromBytes(ug.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"data":  ug.Data,
					"error": err.Error(),
				}).Fatal("error parsing user ID for admin demotion in database")
			}

			exportedUpdateGroupAdminDemotions = append(
				exportedUpdateGroupAdminDemotions,
				UpdateGroupAdminDemoted{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
					Seen:      ug.Seen,
					UserID:    userID,
				},
			)
		case updateGroupTypeChangeUserManagementPermission:
			restricted, err := ug.permissionPayloadIsRestricted()
			if err != nil {
				log.WithFields(log.Fields{
					"id":    ug.ID,
					"error": err.Error(),
				}).Fatal("invalid update group permission payload in database")
			}

			if restricted {
				exportedUpdateGroupUserManagementsRestricted = append(
					exportedUpdateGroupUserManagementsRestricted,
					UpdateGroupUserManagementRestricted{
						ID:        ug.ID,
						Thread:    ug.Target,
						Actor:     ug.Actor,
						Timestamp: ug.Timestamp,
						Seen:      ug.Seen,
					},
				)
			} else {
				exportedUpdateGroupUserManagementsUnrestricted = append(
					exportedUpdateGroupUserManagementsUnrestricted,
					UpdateGroupUserManagementUnrestricted{
						ID:        ug.ID,
						Thread:    ug.Target,
						Actor:     ug.Actor,
						Timestamp: ug.Timestamp,
						Seen:      ug.Seen,
					},
				)
			}
		case updateGroupTypeChangeGroupEditsPermission:
			restricted, err := ug.permissionPayloadIsRestricted()
			if err != nil {
				log.WithFields(log.Fields{
					"id":    ug.ID,
					"error": err.Error(),
				}).Fatal("invalid update group permission payload in database")
			}

			if restricted {
				exportedUpdateGroupEditsRestricted = append(
					exportedUpdateGroupEditsRestricted,
					UpdateGroupEditsRestricted{
						ID:        ug.ID,
						Thread:    ug.Target,
						Actor:     ug.Actor,
						Timestamp: ug.Timestamp,
						Seen:      ug.Seen,
					},
				)
			} else {
				exportedUpdateGroupEditsUnrestricted = append(
					exportedUpdateGroupEditsUnrestricted,
					UpdateGroupEditsUnrestricted{
						ID:        ug.ID,
						Thread:    ug.Target,
						Actor:     ug.Actor,
						Timestamp: ug.Timestamp,
						Seen:      ug.Seen,
					},
				)
			}
		case updateGroupTypeChangePostingPermission:
			restricted, err := ug.permissionPayloadIsRestricted()
			if err != nil {
				log.WithFields(log.Fields{
					"id":    ug.ID,
					"error": err.Error(),
				}).Fatal("invalid update group permission payload in database")
			}

			if restricted {
				exportedUpdateGroupPostingsRestricted = append(
					exportedUpdateGroupPostingsRestricted,
					UpdateGroupPostingRestricted{
						ID:        ug.ID,
						Thread:    ug.Target,
						Actor:     ug.Actor,
						Timestamp: ug.Timestamp,
						Seen:      ug.Seen,
					},
				)
			} else {
				exportedUpdateGroupPostingsUnrestricted = append(
					exportedUpdateGroupPostingsUnrestricted,
					UpdateGroupPostingUnrestricted{
						ID:        ug.ID,
						Thread:    ug.Target,
						Actor:     ug.Actor,
						Timestamp: ug.Timestamp,
						Seen:      ug.Seen,
					},
				)
			}

		case updateGroupTypeBlock:
			exportedUpdateGroupUserBlockedGroups = append(
				exportedUpdateGroupUserBlockedGroups,
				UserBlockedGroup{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
				},
			)
		case updateGroupTypeSetImage:
			exportedUpdateGroupUserChangedGroupImages = append(
				exportedUpdateGroupUserChangedGroupImages,
				UpdateGroupUserChangedGroupImage{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
				},
			)
		case updateGroupTypeRevokeInvite:
			userID, err := IDFromBytes(ug.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"data":  ug.Data,
					"error": err.Error(),
				}).Fatal("error parsing user ID for invite revocation in database")
			}

			exportedUpdateGroupInvitesRevoked = append(
				exportedUpdateGroupInvitesRevoked,
				UpdateGroupInviteRevoked{
					ID:        ug.ID,
					Thread:    ug.Target,
					Actor:     ug.Actor,
					Timestamp: ug.Timestamp,
					UserID:    userID,
					Seen:      ug.Seen,
				},
			)
		case updateGroupTypeRespondToInvite:
			if len(ug.Data) != 1 {
				log.WithFields(log.Fields{
					"id": ug.ID,
				}).Error("invalid payload length for update group respond to invite")
				continue
			}
			rejected := ug.Data[0] == rejectInvite
			accepted := ug.Data[0] == acceptInvite

			if accepted {
				exportedUpdateGroupInvitesAccepted = append(
					exportedUpdateGroupInvitesAccepted,
					UpdateGroupInviteAccepted{
						ID:        ug.ID,
						Thread:    ug.Target,
						Actor:     ug.Actor,
						Timestamp: ug.Timestamp,
						Seen:      ug.Seen,
					},
				)
			} else if rejected {
				exportedUpdateGroupInvitesRejected = append(
					exportedUpdateGroupInvitesRejected,
					UpdateGroupInviteRejected{
						ID:        ug.ID,
						Thread:    ug.Target,
						Actor:     ug.Actor,
						Timestamp: ug.Timestamp,
						Seen:      ug.Seen,
					},
				)
			} else {
				log.WithFields(log.Fields{
					"id":      ug.ID,
					"payload": ug.Data[0],
				}).Error("invalid payload for update group respond to invite")
				continue
			}
		}
	}

	// Load all update users
	uus := []updateUser{}
	err = b.database.
		Select("id", "target", "type", "data", "previous_data", "timestamp").
		Where("type IN ?", []uint16{updateUserTypeUpdateName, updateUserTypeUpdateImage}).
		Order("timestamp asc").
		Find(&uus).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up all update users")
	}
	exportedUpdateUserUpdateNames := []UpdateUserUpdateName{}
	exportedUpdateUserUpdateImages := []UpdateUserUpdateImage{}
	for _, uu := range uus {
		switch uu.Type {
		case updateUserTypeUpdateName:
			exportedUpdateUserUpdateNames = append(
				exportedUpdateUserUpdateNames,
				UpdateUserUpdateName{
					ID:        uu.ID,
					User:      uu.Target,
					Name:      string(uu.Data),
					OldName:   string(uu.PreviousData),
					Timestamp: uu.Timestamp,
				},
			)
		case updateUserTypeUpdateImage:
			exportedUpdateUserUpdateImages = append(
				exportedUpdateUserUpdateImages,
				UpdateUserUpdateImage{
					ID:        uu.ID,
					User:      uu.Target,
					Timestamp: uu.Timestamp,
				},
			)
		case updateUserTypeAddEncryptedDevice:
			// Encrypted devices do not create status changes
		case updateUserTypeRemoveEncryptedDevice:
			// Encrypted devices do not create status changes
		case updateUserTypeSetEncryptedDeviceName:
			// Setting encrypted device name doesn't create status change
		case updateUserTypeReplaceKeys:
			// Changing keys does not create a status change
		case updateUserTypeReplaceKEMPublicKey:
			// Changing keys does not create a status change
		default:
			log.WithFields(log.Fields{
				"id":      uu.ID,
				"type":    uu.Type,
				"user_id": uu.Target,
			}).Warn("unsupported update user type")
		}
	}

	fileProgress := []FileProgress{}
	var pendingFiles []file
	err = b.database.Where("downloaded = ? AND wanted = ? AND size > ?", false, true, EmbeddedFileLimit).Find(&pendingFiles).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up files in progress")
	}
	for _, f := range pendingFiles {
		downloadedSize := int64(0)

		var chunks []chunk
		err = b.database.Where("file_id = ?", f.ID).Find(&chunks).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up chunks")
		}

		downloadedSize = downloadedBytes(f, chunks)

		fileDataDownloadedMutex.Lock()
		fileDataDownloaded[f.ID] = downloadedSize
		fileDataDownloadedMutex.Unlock()
		fileProgress = append(fileProgress, FileProgress{ID: f.ID, Progress: float64(downloadedSize) / float64(f.Size)})
	}

	var exportedDrafts []Draft
	var drafts []draft
	err = b.database.Find(&drafts).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error finding drafts")
	}
	latestDrafts := map[ID]draft{}
	for _, d := range drafts {
		existing, ok := latestDrafts[d.Thread]
		if !ok || existing.Timestamp < d.Timestamp {
			latestDrafts[d.Thread] = d
		}
	}
	for _, d := range latestDrafts {
		exportedDrafts = append(exportedDrafts, Draft{Thread: d.Thread, Text: d.Text})
		draftMutex.Lock()
		dr := &draft{
			ID:        d.ID,
			Thread:    d.Thread,
			Text:      d.Text,
			Timestamp: d.Timestamp,
			Saved:     true,
		}
		dr.OriginalPayload = d.OriginalPayload
		dr.Signer = d.Signer
		dr.Signature = d.Signature
		draftCache[d.Thread] = dr
		draftMutex.Unlock()
	}

	securityStatus, err := b.securityStatus()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Warn("error loading security status for initial state")
	}

	// Create the initial state for the UI
	return InitialState{
		DeviceRevoked:                          b.deviceIsRevoked(),
		NetworkOnline:                          b.networkIsOnline.Load(),
		SecurityStatus:                         securityStatus,
		Profile:                                profile,
		Settings:                               settings,
		SyncDevices:                            syncDevices,
		Users:                                  chatUsers,
		Groups:                                 chatGroups,
		DirectMessages:                         exportedDMs,
		UpdateDMRetentions:                     exportedUpdateDMRetentions,
		UpdateDMClearHistories:                 exportedUpdateDMClearHistories,
		GroupMessages:                          exportedGMs,
		UpdateGroupRetentions:                  exportedUpdateGroupRetentions,
		UpdateGroupNames:                       exportedUpdateGroupNames,
		UpdateGroupInvitedUsers:                exportedUpdateGroupInvitedUsers,
		UpdateGroupRemoveUsers:                 exportedUpdateGroupRemoveUsers,
		UpdateGroupClearHistories:              exportedUpdateGroupClearHistories,
		UpdateGroupAdminPromotions:             exportedUpdateGroupAdminPromotions,
		UpdateGroupAdminDemotions:              exportedUpdateGroupAdminDemotions,
		UpdateGroupUserManagementsRestricted:   exportedUpdateGroupUserManagementsRestricted,
		UpdateGroupUserManagementsUnrestricted: exportedUpdateGroupUserManagementsUnrestricted,
		UpdateGroupEditsRestricted:             exportedUpdateGroupEditsRestricted,
		UpdateGroupEditsUnrestricted:           exportedUpdateGroupEditsUnrestricted,
		UpdateGroupPostingsRestricted:          exportedUpdateGroupPostingsRestricted,
		UpdateGroupPostingsUnrestricted:        exportedUpdateGroupPostingsUnrestricted,
		UpdateGroupUserBlockedGroups:           exportedUpdateGroupUserBlockedGroups,
		UpdateGroupUserChangedGroupImages:      exportedUpdateGroupUserChangedGroupImages,
		UpdateGroupRevokedInvites:              exportedUpdateGroupInvitesRevoked,
		UpdateGroupAcceptedInvites:             exportedUpdateGroupInvitesAccepted,
		UpdateGroupRejectedInvites:             exportedUpdateGroupInvitesRejected,
		UpdateUserUpdateNames:                  exportedUpdateUserUpdateNames,
		UpdateUserUpdateImages:                 exportedUpdateUserUpdateImages,
		FileProgress:                           fileProgress,
		Drafts:                                 exportedDrafts,
	}
}

// Get all structures that could be threaded in a direct message
func (b *Bounce) getDMHistory(userID ID) InitialState {
	// Load the user
	var chatUsers []User
	var u user
	err := b.database.Where("id = ?", userID).First(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Error("user not found when getting DM history")
			return InitialState{}
		} else {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error looking up user")
		}
	}
	chatUsers = append(chatUsers, u.exportedUser())

	// Load all direct messages
	dms := []directMessage{}
	err = b.database.
		Select("id", "author", "xor", "written_at", "saved_at", "delete_at", "text", "seen", "undeliverable").
		Order("saved_at asc").
		Where("xor = ?", xor(b.currentUserID(), userID)).
		Find(&dms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up direct messages")
	}

	dmRRs := []readReceipt{}
	err = b.database.Select("id", "actor", "target").Where("target_type = ? AND destination = ?", typeDirectMessage, userID).Find(&dmRRs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error looking up read receipts")
	}
	dmRRmap := groupReadReceiptsByTarget(dmRRs)

	dmIDs := make([]ID, 0, len(dms))
	for _, dm := range dms {
		dmIDs = append(dmIDs, dm.ID)
	}
	dmDRmap := b.deliveredUsers(typeDirectMessage, dmIDs)
	imagesByMsg, filesByMsg := b.messageAttachments(dmIDs)

	fileProgress := []FileProgress{}
	exportedDMs := []DirectMessage{}
	for _, dm := range dms {
		readReceipts, ok := dmRRmap[dm.ID]
		if !ok {
			readReceipts = []ReadReceipt{}
		}
		deliveredTo, ok := dmDRmap[dm.ID]
		if !ok {
			deliveredTo = []ID{}
			if !dm.Undeliverable {
				b.background(func() {
					b.checkIfDirectMessageUndeliverableAt(time.Unix(dm.WrittenAt, 0).Add(undeliverableAfter).Unix(), dm.ID)
				})
			}
		}

		uiImageAttachments, ok := imagesByMsg[dm.ID]
		if !ok {
			uiImageAttachments = []ImageAttachment{}
		}
		uiFileAttachments, ok := filesByMsg[dm.ID]
		if !ok {
			uiFileAttachments = []FileAttachment{}
		}

		var pendingFiles []file
		err = b.database.Where("downloaded = ? AND wanted = ? AND size > ? AND attached_to = ?", false, true, EmbeddedFileLimit, dm.ID).Find(&pendingFiles).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up files in progress")
		}
		for _, f := range pendingFiles {
			downloadedSize := int64(0)

			var chunks []chunk
			err = b.database.Where("file_id = ?", f.ID).Find(&chunks).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up chunks")
			}

			downloadedSize = downloadedBytes(f, chunks)

			fileDataDownloadedMutex.Lock()
			fileDataDownloaded[f.ID] = downloadedSize
			fileDataDownloadedMutex.Unlock()
			fileProgress = append(fileProgress, FileProgress{ID: f.ID, Progress: float64(downloadedSize) / float64(f.Size)})
		}

		exportedDMs = append(
			exportedDMs,
			DirectMessage{
				ID:               dm.ID,
				Author:           dm.Author,
				Thread:           dm.getDestination(b.currentUserID()),
				WrittenAt:        dm.WrittenAt,
				SavedAt:          dm.SavedAt,
				ExpiresAt:        dm.DeleteAt,
				Text:             dm.Text,
				ImageAttachments: uiImageAttachments,
				FileAttachments:  uiFileAttachments,
				Seen:             dm.Seen,
				Undeliverable:    dm.Undeliverable,
				ReadReceipts:     readReceipts,
				DeliveredTo:      deliveredTo,
			},
		)
	}

	udms := []updateDM{}
	err = b.database.Order("timestamp asc").Where("target = ?", xor(b.currentUserID(), userID)).Find(&udms).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up all update DMs")
	}
	exportedUpdateDMRetentions := []UpdateDMRetention{}
	exportedUpdateDMClearHistories := []UpdateDMClearHistory{}
	for _, udm := range udms {
		switch udm.Type {
		case updateDMTypeChangeRetention:
			if len(udm.Data) != 8 {
				log.WithFields(log.Fields{
					"id": udm.ID,
				}).Warn("refusing to load invalid update DM from database")
				continue
			}
			exportedUpdateDMRetentions = append(
				exportedUpdateDMRetentions,
				UpdateDMRetention{
					ID:        udm.ID,
					Thread:    xor(udm.Target, b.currentUserID()),
					Actor:     udm.Actor,
					Timestamp: udm.Timestamp,
					Seen:      udm.Seen,
					Retention: int64(binary.LittleEndian.Uint64(udm.Data)),
				},
			)
		case updateDMTypeSetClearBefore:
			exportedUpdateDMClearHistories = append(
				exportedUpdateDMClearHistories,
				UpdateDMClearHistory{
					ID:        udm.ID,
					Thread:    xor(udm.Target, b.currentUserID()),
					Actor:     udm.Actor,
					Timestamp: udm.Timestamp,
					Seen:      udm.Seen,
					ClearTime: udm.Timestamp,
				},
			)
		}
	}

	// Load all update users
	uus := []updateUser{}
	err = b.database.
		Select("id", "target", "type", "data", "previous_data", "timestamp").
		Where("type IN ? AND timestamp >= ? AND (target = ? OR target = ?)", []uint16{updateUserTypeUpdateName, updateUserTypeUpdateImage}, u.IntroductionTime, b.currentUserID(), userID).
		Order("timestamp asc").
		Find(&uus).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up all update users")
	}
	exportedUpdateUserUpdateNames := []UpdateUserUpdateName{}
	exportedUpdateUserUpdateImages := []UpdateUserUpdateImage{}
	for _, uu := range uus {
		switch uu.Type {
		case updateUserTypeUpdateName:
			exportedUpdateUserUpdateNames = append(
				exportedUpdateUserUpdateNames,
				UpdateUserUpdateName{
					ID:        uu.ID,
					User:      uu.Target,
					Name:      string(uu.Data),
					OldName:   string(uu.PreviousData),
					Timestamp: uu.Timestamp,
				},
			)
		case updateUserTypeUpdateImage:
			exportedUpdateUserUpdateImages = append(
				exportedUpdateUserUpdateImages,
				UpdateUserUpdateImage{
					ID:        uu.ID,
					User:      uu.Target,
					Timestamp: uu.Timestamp,
				},
			)
		case updateUserTypeAddEncryptedDevice:
			// Encrypted devices do not create status changes
		case updateUserTypeRemoveEncryptedDevice:
			// Encrypted devices do not create status changes
		case updateUserTypeSetEncryptedDeviceName:
			// Setting encrypted device name doesn't create status change
		case updateUserTypeReplaceKeys:
			// Changing keys does not create a status change
		case updateUserTypeReplaceKEMPublicKey:
			// Changing keys does not create a status change
		default:
			log.WithFields(log.Fields{
				"id":      uu.ID,
				"type":    uu.Type,
				"user_id": uu.Target,
			}).Warn("unsupported update user type")
		}
	}

	var exportedDrafts []Draft
	var d draft
	err = b.database.Where("thread = ?", userID).Order("timestamp asc").Limit(1).First(&d).Error
	if err == nil {
		exportedDrafts = append(exportedDrafts, Draft{Thread: userID, Text: d.Text})
	}

	// Create the initial state for the UI
	return InitialState{
		Users:                  chatUsers,
		DirectMessages:         exportedDMs,
		UpdateDMRetentions:     exportedUpdateDMRetentions,
		UpdateDMClearHistories: exportedUpdateDMClearHistories,
		UpdateUserUpdateNames:  exportedUpdateUserUpdateNames,
		UpdateUserUpdateImages: exportedUpdateUserUpdateImages,
		FileProgress:           fileProgress,
		Drafts:                 exportedDrafts,
	}
}
