package chat

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bounce-chat/bounce/encryption/sqlcipher"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	log "github.com/sirupsen/logrus"
)

const (
	initialStateRecentWindow     = 30 * 24 * time.Hour
	initialStateRecentLimit      = 100
	initialStateOlderLimit       = 15
	initialStatePreviewLimit     = 1
	DefaultThreadHistoryPageSize = 200
	maxThreadHistoryPageSize     = 1000
	maxMessageTimerSleep         = 5 * time.Minute
)

// Who a peer address belongs to can only change when a device row is created, an encrypted sync device is added, or
// the encrypted device cache is written.  Each of those bumps this generation, so a socket loop that could not place
// its peer re-resolves it only once something that could change the answer has happened, rather than on every
// frame.  Without that, each frame from a peer we cannot place costs several database queries, and a stream of tiny
// frames from a stranger keeps the connection pool busy for everything else.
func (b *Bounce) peerIdentitiesChanged() {
	b.contacts.peerIdentityGeneration.Add(1)
}

type identityWatch struct {
	generation *atomic.Uint64
	seen       uint64
}

func (b *Bounce) watchPeerIdentities() *identityWatch {
	return &identityWatch{
		generation: &b.contacts.peerIdentityGeneration,
		seen:       b.contacts.peerIdentityGeneration.Load(),
	}
}

func (w *identityWatch) changed() bool {
	current := w.generation.Load()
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

// In tests, cache the exact DDL produced by GORM's AutoMigrate on the first empty database so
// subsequent brand-new test databases replay the identical schema in one SQLite transaction.
var (
	testSchemaDDLMu sync.Mutex
	testSchemaDDL   []string
)

// The DSN a database is opened with holds its key, so only the path is ever logged
func (b *Bounce) openDatabase(databaseKey []byte) (bool, error) {
	databasePath := b.platform.ConfigDirectory + "/bounce.db"
	_, statErr := os.Stat(databasePath)
	isNewDB := errors.Is(statErr, os.ErrNotExist)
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
	dbCtx := context.WithValue(context.Background(), platformContextKey{}, b.platform)
	dbCtx = context.WithValue(dbCtx, bounceContextKey{}, b)
	b.database = b.database.WithContext(dbCtx)

	// Keep a single connection while running schema checks, Stage 2 migrations, and AutoMigrate, then expand to a
	// small SQLite WAL pool (4 connections) so concurrent reads don't wait behind each other; writes still serialize via _txlock=immediate.
	sqliteDB, err := b.database.DB()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error getting underlying database interface from gorm while opening database")
	}
	sqliteDB.SetMaxOpenConns(1)
	if !isNewDB {
		if err := checkDowngradeBeforeMigrate(sqliteDB, databaseMigrations, engineMigrations); err != nil {
			sqliteDB.Close()
			return false, err
		}
		if err := runDatabaseMigrations(sqliteDB, databaseMigrations); err != nil {
			sqliteDB.Close()
			return false, err
		}
	}

	// Migrate (under testing.Testing(), replay the cached DDL for brand-new empty DBs in one transaction)
	usedCachedSchema := false
	if testing.Testing() && isNewDB {
		testSchemaDDLMu.Lock()
		cached := testSchemaDDL
		testSchemaDDLMu.Unlock()
		if len(cached) > 0 {
			err = b.database.Transaction(func(tx *gorm.DB) error {
				for _, stmt := range cached {
					if err := tx.Exec(stmt).Error; err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error replaying cached test database schema")
			}
			usedCachedSchema = true
		}
	}

	if !usedCachedSchema {
		err = b.database.AutoMigrate(
			&localDeviceIdentity{},
			&user{},
			&device{},
			&listener{},
			&encryptedDevice{},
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
			&draft{},
			&encryptedChunkOffer{},
			&encryptedClearBefore{},
			&groupKey{},
			&dmKey{},
			&userKeyHistory{},
			&signature{},
		)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error migrating the database")
		}

		// Composite, partial, and covering indexes for bounded startup loads, per-thread cursor pagination,
		// fast unread counts, fast delivery/receipt lookups, and startup pruning.
		indexes := []string{
			"CREATE INDEX IF NOT EXISTS idx_dm_thread_order ON direct_messages (xor, written_at DESC, saved_at DESC, id DESC)",
			"CREATE INDEX IF NOT EXISTS idx_dm_unseen ON direct_messages (xor, author) WHERE seen = 0",
			"CREATE INDEX IF NOT EXISTS idx_dm_delete_at ON direct_messages (delete_at) WHERE delete_at != 0",
			"CREATE INDEX IF NOT EXISTS idx_dm_pending_undeliverable ON direct_messages (written_at) WHERE undeliverable = 0 AND delivered = 0",
			"CREATE INDEX IF NOT EXISTS idx_gm_thread_order ON group_messages (destination, written_at DESC, saved_at DESC, id DESC)",
			"CREATE INDEX IF NOT EXISTS idx_gm_unseen ON group_messages (destination, author) WHERE seen = 0",
			"CREATE INDEX IF NOT EXISTS idx_gm_delete_at ON group_messages (delete_at) WHERE delete_at != 0",
			"CREATE INDEX IF NOT EXISTS idx_gm_pending_undeliverable ON group_messages (written_at) WHERE undeliverable = 0 AND delivered = 0",
			"CREATE INDEX IF NOT EXISTS idx_udm_target_order ON update_dms (target, timestamp)",
			"CREATE INDEX IF NOT EXISTS idx_ug_target_order ON update_groups (target, applied, custom_scope, timestamp)",
			"CREATE INDEX IF NOT EXISTS idx_uu_type_target_order ON update_users (type, target, timestamp)",
			"CREATE INDEX IF NOT EXISTS idx_dr_type_frame_dest ON delivery_records (frame_type, frame_id, destination)",
			"CREATE INDEX IF NOT EXISTS idx_rr_type_target_dest_id_actor ON read_receipts (target_type, target, destination, id, actor)",
			"CREATE INDEX IF NOT EXISTS idx_files_pending_attached ON files (attached_to) WHERE downloaded = 0 AND wanted = 1",
		}
		for _, stmt := range indexes {
			if err := b.database.Exec(stmt).Error; err != nil {
				log.WithFields(log.Fields{
					"sql":   stmt,
					"error": err.Error(),
				}).Fatal("error creating database index")
			}
		}

		if testing.Testing() && isNewDB {
			var ddl []string
			if err := b.database.Raw("SELECT sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY CASE type WHEN 'table' THEN 0 ELSE 1 END, rowid").Scan(&ddl).Error; err == nil && len(ddl) > 0 {
				testSchemaDDLMu.Lock()
				if len(testSchemaDDL) == 0 {
					testSchemaDDL = ddl
				}
				testSchemaDDLMu.Unlock()
			}
		}
	}

	if isNewDB {
		if err := stampDatabaseMigrationVersion(sqliteDB, latestDatabaseMigrationVersion(databaseMigrations)); err != nil {
			sqliteDB.Close()
			return false, err
		}
	}
	sqliteDB.SetMaxOpenConns(4)
	sqliteDB.SetMaxIdleConns(4)

	// Ensure this install's local ML-DSA-87 signing identity exists
	b.ensureLocalDeviceIdentity()

	// Load revoked devices into the in-memory map
	b.populateRevokedDevices()
	return isNewDB, nil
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
	var provider string
	err = b.database.Raw("PRAGMA cipher_provider").Scan(&provider).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error checking the database cipher provider")
	}
	if provider != sqlcipher.ProviderName {
		log.WithFields(log.Fields{
			"provider": provider,
			"expected": sqlcipher.ProviderName,
		}).Fatal("the database was opened with an unexpected cipher provider")
	}
}

func (b *Bounce) deviceIsRevoked() bool {
	dev, ok := b.getDeviceByID(b.localDeviceID)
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

func (b *Bounce) pruneDirectMessages(emitEvents bool) {
	now := time.Now().Unix()

	// Delete messages from the database that are past expiration
	var expired []directMessage
	err := b.database.Clauses(clause.Returning{}).Where("delete_at != 0 AND delete_at <= ?", now).Delete(&expired).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error batch deleting direct messages past retention")
	}
	if emitEvents && len(expired) > 0 {
		events := make([]Event, len(expired))
		for i, dm := range expired {
			events[i] = DeleteItem{ID: dm.ID}
		}
		b.emit(events...)
	}

	// Mark any messages that can no longer be delivered as undeliverable
	undeliverableCutoff := now - int64(b.limits.getUndeliverableAfter().Seconds())
	var candidateIDs []ID
	err = b.database.
		Table("direct_messages").
		Where("undeliverable = 0 AND delivered = 0 AND written_at <= ?", undeliverableCutoff).
		Pluck("id", &candidateIDs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting direct messages that are undeliverable while pruning database")
	}
	if len(candidateIDs) == 0 {
		return
	}

	deliveredSet := b.frameIDsWithDeliveryRecords(typeDirectMessage, candidateIDs)
	var alreadyDelivered []ID
	var undeliverableIDs []ID
	for _, id := range candidateIDs {
		if deliveredSet[id] {
			alreadyDelivered = append(alreadyDelivered, id)
		} else {
			undeliverableIDs = append(undeliverableIDs, id)
		}
	}
	b.markMessagesDelivered(b.database, typeDirectMessage, alreadyDelivered)
	const batchSize = 500
	for start := 0; start < len(undeliverableIDs); start += batchSize {
		batch := undeliverableIDs[start:min(start+batchSize, len(undeliverableIDs))]
		if err := b.database.Table("direct_messages").Where("id IN ?", batch).Update("undeliverable", true).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error updating undeliverable field of undeliverable direct messages")
		}
	}
	if emitEvents && len(undeliverableIDs) > 0 {
		events := make([]Event, len(undeliverableIDs))
		for i, id := range undeliverableIDs {
			events[i] = MarkMessageUndeliverable{ID: id}
		}
		b.emit(events...)
	}
}

func (b *Bounce) pruneGroupMessages(emitEvents bool) {
	now := time.Now().Unix()

	// Delete messages from the database that are past expiration
	var expired []groupMessage
	err := b.database.Clauses(clause.Returning{}).Where("delete_at != 0 AND delete_at <= ?", now).Delete(&expired).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error batch deleting group messages past retention")
	}
	if emitEvents && len(expired) > 0 {
		events := make([]Event, len(expired))
		for i, gm := range expired {
			events[i] = DeleteItem{ID: gm.ID}
		}
		b.emit(events...)
	}

	// Mark any messages that can no longer be delivered as undeliverable
	undeliverableCutoff := now - int64(b.limits.getUndeliverableAfter().Seconds())
	var candidateIDs []ID
	err = b.database.
		Table("group_messages").
		Where("undeliverable = 0 AND delivered = 0 AND written_at <= ?", undeliverableCutoff).
		Pluck("id", &candidateIDs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting group messages that are undeliverable while pruning database")
	}
	if len(candidateIDs) == 0 {
		return
	}

	deliveredSet := b.frameIDsWithDeliveryRecords(typeGroupMessage, candidateIDs)
	var alreadyDelivered []ID
	var undeliverableIDs []ID
	for _, id := range candidateIDs {
		if deliveredSet[id] {
			alreadyDelivered = append(alreadyDelivered, id)
		} else {
			undeliverableIDs = append(undeliverableIDs, id)
		}
	}
	b.markMessagesDelivered(b.database, typeGroupMessage, alreadyDelivered)
	const batchSize = 500
	for start := 0; start < len(undeliverableIDs); start += batchSize {
		batch := undeliverableIDs[start:min(start+batchSize, len(undeliverableIDs))]
		if err := b.database.Table("group_messages").Where("id IN ?", batch).Update("undeliverable", true).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error updating undeliverable field of undeliverable group messages")
		}
	}
	if emitEvents && len(undeliverableIDs) > 0 {
		events := make([]Event, len(undeliverableIDs))
		for i, id := range undeliverableIDs {
			events[i] = MarkMessageUndeliverable{ID: id}
		}
		b.emit(events...)
	}
}

// nextMessageTimerDeadline finds the soonest expiration or undeliverable deadline across both message tables
// using the partial delete_at and pending-undeliverable indexes (four O(log N) leftmost-leaf lookups).
func (b *Bounce) nextMessageTimerDeadline() (int64, bool) {
	var next int64
	found := false
	consider := func(ts int64) {
		if !found || ts < next {
			next = ts
			found = true
		}
	}

	undeliverableSecs := int64(b.limits.getUndeliverableAfter().Seconds())

	var dmDelete sql.NullInt64
	if err := b.database.Raw("SELECT MIN(delete_at) FROM direct_messages WHERE delete_at != 0").Scan(&dmDelete).Error; err != nil {
		log.WithFields(log.Fields{"error": err.Error()}).Fatal("error finding next direct message expiration")
	}
	if dmDelete.Valid {
		consider(dmDelete.Int64)
	}

	var gmDelete sql.NullInt64
	if err := b.database.Raw("SELECT MIN(delete_at) FROM group_messages WHERE delete_at != 0").Scan(&gmDelete).Error; err != nil {
		log.WithFields(log.Fields{"error": err.Error()}).Fatal("error finding next group message expiration")
	}
	if gmDelete.Valid {
		consider(gmDelete.Int64)
	}

	var dmWritten sql.NullInt64
	if err := b.database.Raw("SELECT MIN(written_at) FROM direct_messages WHERE undeliverable = 0 AND delivered = 0").Scan(&dmWritten).Error; err != nil {
		log.WithFields(log.Fields{"error": err.Error()}).Fatal("error finding next direct message undeliverable deadline")
	}
	if dmWritten.Valid {
		consider(dmWritten.Int64 + undeliverableSecs)
	}

	var gmWritten sql.NullInt64
	if err := b.database.Raw("SELECT MIN(written_at) FROM group_messages WHERE undeliverable = 0 AND delivered = 0").Scan(&gmWritten).Error; err != nil {
		log.WithFields(log.Fields{"error": err.Error()}).Fatal("error finding next group message undeliverable deadline")
	}
	if gmWritten.Valid {
		consider(gmWritten.Int64 + undeliverableSecs)
	}

	return next, found
}

// runMessageTimers drives all disappearing-message expirations and undeliverable transitions from a single
// goroutine by sleeping until the next indexed deadline and batch-processing everything due on wake.
func (b *Bounce) runMessageTimers() {
	for {
		nextUnix, ok := b.nextMessageTimerDeadline()
		if !ok {
			select {
			case <-b.lifecycle.done:
				return
			case <-b.lifecycle.messageTimerWake:
				continue
			}
		}

		wait := time.Until(time.Unix(nextUnix, 0))
		if wait > maxMessageTimerSleep {
			// Cap the sleep so monotonic-clock pauses across OS suspend/hibernate catch up promptly after wake.
			wait = maxMessageTimerSleep
		}
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-b.lifecycle.done:
				timer.Stop()
				return
			case <-b.lifecycle.messageTimerWake:
				timer.Stop()
				continue
			case <-timer.C:
			}
		}

		select {
		case <-b.lifecycle.done:
			return
		default:
		}

		if time.Now().Unix() < nextUnix {
			continue
		}

		b.pruneDirectMessages(true)
		b.pruneGroupMessages(true)
	}
}

func (b *Bounce) pruneUndeliverableCustomScopes() {
	deleteBefore := time.Now().Unix() - int64(b.limits.getUndeliverableAfter().Seconds())

	// Prune update groups
	err := deleteEach[updateGroup](b.database, "custom_scope != ? AND timestamp < ?", NilID, deleteBefore)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error pruning update groups")
	}
}

func (b *Bounce) pruneUnverifiedUpdateGroups() {
	b.locks.group.Lock()
	defer b.locks.group.Unlock()

	me, ok := b.currentUser()
	if !ok {
		return
	}

	cutoff := time.Now().Unix() - int64(b.limits.getUnverifiedUpdateGroupLifetime().Seconds())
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
			if signerDev, signerKnown := b.getDeviceByID(ug.Signer); signerKnown && !(signerDev.RevokedAt != 0 && signerDev.RevokedAt < ug.Timestamp) {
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
	cutoff := time.Now().Unix() - int64(b.limits.getUnverifiedUpdateGroupLifetime().Seconds())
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
		if err := deleteSignatures(b.database, ids, typeConfirmation); err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error pruning early confirmation signatures")
		}
		if err := b.database.Where("id IN ?", ids).Delete(&confirmation{}).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error pruning early confirmations")
		}
	}
}

// keepDatabasePruned runs startup background pruning once right after Open emits InitialState, then
// runs periodic prunes for the life of the engine: rows that are only worth keeping for a while and
// have no event of their own to remove them.
func (b *Bounce) keepDatabasePruned() {
	startupSteps := []func(){
		b.pruneUndeliverableCustomScopes,
		b.pruneUnverifiedUpdateGroups,
		b.pruneEarlyConfirmations,
		b.pruneEarlyReadReceipts,
		b.pruneUnreferencedFiles,
		b.pruneAddUserOffers,
		b.pruneSyncDeviceOffers,
	}
	for _, step := range startupSteps {
		select {
		case <-b.lifecycle.done:
			return
		default:
			step()
		}
	}

	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-b.lifecycle.done:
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
	// Prune expired and overdue undeliverable messages synchronously so InitialState never displays them;
	// non-display cleanup passes run asynchronously in keepDatabasePruned and future deadlines in runMessageTimers.
	b.pruneDirectMessages(false)
	b.pruneGroupMessages(false)

	// Load the profile and sync devices
	var profile *User
	var settings Settings
	syncDevices := []Device{}
	var dbProfile user
	err := b.database.Preload("Devices.Listeners").Preload(clause.Associations).Where("profile = ?", true).First(&dbProfile).Error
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
					Listeners: listenersToUI(dev.Listeners),
					CreatedAt: dev.Timestamp,
					LastSeen:  dev.LastSeen,
					Local:     dev.ID == b.localDeviceID,
					Encrypted: false,
					Online:    false,
				},
			)
		}

		var allEncryptedSyncDevices []encryptedDevice
		err = b.database.Where("user_id = ?", dbProfile.ID).Find(&allEncryptedSyncDevices).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error getting all encrypted sync devices")
		}
		for _, ed := range allEncryptedSyncDevices {
			b.setEncryptedDeviceOwner(ed.ID, dbProfile.ID)
			syncDevices = append(
				syncDevices,
				Device{
					ID:        ed.ID,
					Name:      ed.Name,
					Listeners: listenersToUI(b.deviceListeners(ed.ID)),
					CreatedAt: ed.CreatedAt,
					LastSeen:  ed.LastSeen,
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
			b.cacheBlockedUser(u.ID)
		}

		for _, encID := range u.encryptedDeviceIDs() {
			// A verified device always wins over a claim that the same device ID is an encrypted device
			if _, isDevice := b.getDeviceByID(encID); isDevice {
				log.WithFields(log.Fields{
					"device": encID,
					"user":   u.ID,
				}).Warn("ignoring encrypted device claim for a device ID that is a verified device")
				continue
			}

			b.contacts.encryptedDeviceCacheMutex.Lock()
			if b.contacts.encryptedDeviceCache == nil {
				b.contacts.encryptedDeviceCache = map[ID]ID{}
			}
			assigned, ok := b.contacts.encryptedDeviceCache[encID]
			if ok {
				if assigned != u.ID {
					log.WithFields(log.Fields{
						"assigned_to": assigned,
						"claiming":    u.ID,
						"device":      encID,
					}).Error("encrypted device already assigned to different user")
					b.contacts.encryptedDeviceCacheMutex.Unlock()
					continue
				}
			}
			b.contacts.encryptedDeviceCache[encID] = u.ID
			b.contacts.encryptedDeviceCacheMutex.Unlock()
			b.peerIdentitiesChanged()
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

	selfID := NilID
	if profile != nil {
		selfID = profile.ID
	}
	recentCutoff := time.Now().Add(-initialStateRecentWindow).Unix()
	dmUnread, gmUnread := b.unreadCountsByThread(selfID)

	threadStates := make([]ThreadHistoryState, 0, len(chatUsers)+len(chatGroups)+1)
	userUpdateFloor := map[ID]int64{}
	recordUserFloor := func(uid ID, floor int64) {
		if uid == NilID {
			return
		}
		if existing, ok := userUpdateFloor[uid]; !ok || floor < existing {
			userUpdateFloor[uid] = floor
		}
	}

	type openDMThread struct {
		threadID     ID
		threadXOR    ID
		introTime    int64
		lastActivity int64
	}
	openDMs := make([]openDMThread, 0, len(chatUsers)+1)
	if profile != nil && profile.State.Open {
		openDMs = append(openDMs, openDMThread{
			threadID:     profile.ID,
			threadXOR:    xor(selfID, profile.ID),
			introTime:    profile.IntroductionTime,
			lastActivity: max(profile.State.LastActivity, profile.State.LastOpened),
		})
	}
	for _, u := range chatUsers {
		if !u.State.Open {
			continue
		}
		openDMs = append(openDMs, openDMThread{
			threadID:     u.ID,
			threadXOR:    xor(selfID, u.ID),
			introTime:    u.IntroductionTime,
			lastActivity: max(u.State.LastActivity, max(u.State.LastOpened, u.IntroductionTime)),
		})
	}

	type rankedThread struct {
		isGroup      bool
		dm           openDMThread
		group        Group
		lastActivity int64
	}
	ranked := make([]rankedThread, 0, len(openDMs)+len(chatGroups))
	for _, dmThread := range openDMs {
		ranked = append(ranked, rankedThread{
			isGroup:      false,
			dm:           dmThread,
			lastActivity: dmThread.lastActivity,
		})
	}
	for _, g := range chatGroups {
		lastAct := max(g.LastActivity, max(g.LastOpened, max(g.AcceptedAt, max(g.InvitedAt, g.CreatedAt))))
		ranked = append(ranked, rankedThread{
			isGroup:      true,
			group:        g,
			lastActivity: lastAct,
		})
	}
	slices.SortFunc(ranked, func(a, b rankedThread) int {
		if a.lastActivity != b.lastActivity {
			if a.lastActivity > b.lastActivity {
				return -1
			}
			return 1
		}
		aid, bid := a.dm.threadID, b.dm.threadID
		if a.isGroup {
			aid = a.group.ID
		}
		if b.isGroup {
			bid = b.group.ID
		}
		return cmp.Compare(aid.String(), bid.String())
	})

	dms := []directMessage{}
	udms := []updateDM{}
	gms := []groupMessage{}
	ugs := []updateGroup{}

	recentMaxThreads := b.limits.getInitialStateRecentMaxThreads()
	warmMaxThreads := b.limits.getInitialStateWarmMaxThreads()
	for rank, rt := range ranked {
		var limit int
		switch {
		case rank < recentMaxThreads && rt.lastActivity >= recentCutoff:
			limit = initialStateRecentLimit
		case rank < warmMaxThreads:
			limit = initialStateOlderLimit
		default:
			limit = initialStatePreviewLimit
		}

		if !rt.isGroup {
			dmThread := rt.dm
			threadDMs, hasMoreMsgs := b.loadDirectMessagesPage(dmThread.threadXOR, HistoryCursor{}, limit)
			var minMsgTS int64
			if len(threadDMs) > 0 {
				minMsgTS = threadDMs[0].WrittenAt
			}
			threadUDMs, hasMoreUpdates := b.loadUpdateDMsWindow(dmThread.threadXOR, minMsgTS, HistoryCursor{}, limit, hasMoreMsgs)
			hasMore := hasMoreMsgs || hasMoreUpdates
			nextCursor := nextDMHistoryCursor(threadDMs, hasMoreMsgs, threadUDMs, hasMoreUpdates)

			dms = append(dms, threadDMs...)
			udms = append(udms, threadUDMs...)
			threadStates = append(threadStates, ThreadHistoryState{
				Thread:      dmThread.threadID,
				IsGroup:     false,
				UnreadCount: dmUnread[dmThread.threadXOR],
				HasMore:     hasMore,
				NextCursor:  nextCursor,
			})

			floor := dmThread.introTime
			if hasMore {
				if earliest, ok := earliestDMWindowTS(threadDMs, threadUDMs); ok && earliest > floor {
					floor = earliest
				}
			}
			recordUserFloor(selfID, floor)
			recordUserFloor(dmThread.threadID, floor)
			continue
		}

		g := rt.group
		threadGMs, hasMoreMsgs := b.loadGroupMessagesPage(g.ID, HistoryCursor{}, limit)
		var minMsgTS int64
		if len(threadGMs) > 0 {
			minMsgTS = threadGMs[0].WrittenAt
		}
		threadUGs, hasMoreUpdates := b.loadUpdateGroupsWindow(g.ID, minMsgTS, HistoryCursor{}, limit, hasMoreMsgs)
		hasMore := hasMoreMsgs || hasMoreUpdates
		nextCursor := nextGroupHistoryCursor(threadGMs, hasMoreMsgs, threadUGs, hasMoreUpdates)

		gms = append(gms, threadGMs...)
		ugs = append(ugs, threadUGs...)
		threadStates = append(threadStates, ThreadHistoryState{
			Thread:      g.ID,
			IsGroup:     true,
			UnreadCount: gmUnread[g.ID],
			HasMore:     hasMore,
			NextCursor:  nextCursor,
		})

		floor := g.CreatedAt
		if hasMore {
			if earliest, ok := earliestGroupWindowTS(threadGMs, threadUGs); ok && earliest > floor {
				floor = earliest
			}
		}
		recordUserFloor(selfID, floor)
		for _, member := range g.Users {
			recordUserFloor(member.ID, floor)
		}
	}

	dmIDs := make([]ID, 0, len(dms))
	outgoingDMIDs := make([]ID, 0, len(dms))
	for _, dm := range dms {
		dmIDs = append(dmIDs, dm.ID)
		if dm.Author == selfID {
			outgoingDMIDs = append(outgoingDMIDs, dm.ID)
		}
	}
	gmIDs := make([]ID, 0, len(gms))
	outgoingGMIDs := make([]ID, 0, len(gms))
	for _, gm := range gms {
		gmIDs = append(gmIDs, gm.ID)
		if gm.Author == selfID {
			outgoingGMIDs = append(outgoingGMIDs, gm.ID)
		}
	}
	allMsgIDs := make([]ID, 0, len(dmIDs)+len(gmIDs))
	allMsgIDs = append(allMsgIDs, dmIDs...)
	allMsgIDs = append(allMsgIDs, gmIDs...)

	imagesByMsg, filesByMsg := b.messageAttachments(allMsgIDs)
	dmRRmap := b.readReceiptsForTargets(typeDirectMessage, outgoingDMIDs)
	gmRRmap := b.readReceiptsForTargets(typeGroupMessage, outgoingGMIDs)
	dmDRmap := b.deliveredUsers(typeDirectMessage, outgoingDMIDs)
	gmDRmap := b.deliveredUsers(typeGroupMessage, outgoingGMIDs)

	exportedDMs := b.exportDirectMessages(selfID, dms, imagesByMsg, filesByMsg, dmRRmap, dmDRmap)
	exportedUpdateDMRetentions, exportedUpdateDMClearHistories := exportUpdateDMs(selfID, udms)
	exportedGMs := b.exportGroupMessages(selfID, gms, imagesByMsg, filesByMsg, gmRRmap, gmDRmap)
	gu := exportUpdateGroups(ugs)
	uus := b.loadUpdateUsersForInitialState(userUpdateFloor)
	exportedUpdateUserUpdateNames, exportedUpdateUserUpdateImages := exportUpdateUsers(uus)

	var pendingFiles []file
	err = b.database.Where("downloaded = ? AND wanted = ? AND size > ?", false, true, EmbeddedFileLimit).Find(&pendingFiles).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up files in progress")
	}
	fileProgress := b.fileProgressForFiles(pendingFiles)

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
		b.ephemeral.draftMutex.Lock()
		if b.ephemeral.draftCache == nil {
			b.ephemeral.draftCache = map[ID]*draft{}
		}
		dr := &draft{
			Signer:    d.Signer,
			ID:        d.ID,
			Thread:    d.Thread,
			Text:      d.Text,
			Timestamp: d.Timestamp,
			Saved:     true,
		}
		b.ephemeral.draftCache[d.Thread] = dr
		b.ephemeral.draftMutex.Unlock()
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
		NetworkOnline:                          b.lifecycle.networkIsOnline.Load(),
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
		UpdateGroupRetentions:                  gu.retentions,
		UpdateGroupNames:                       gu.names,
		UpdateGroupInvitedUsers:                gu.invitedUsers,
		UpdateGroupRemoveUsers:                 gu.removeUsers,
		UpdateGroupClearHistories:              gu.clearHistories,
		UpdateGroupAdminPromotions:             gu.adminPromotions,
		UpdateGroupAdminDemotions:              gu.adminDemotions,
		UpdateGroupUserManagementsRestricted:   gu.userManagementsRestricted,
		UpdateGroupUserManagementsUnrestricted: gu.userManagementsUnrestricted,
		UpdateGroupEditsRestricted:             gu.editsRestricted,
		UpdateGroupEditsUnrestricted:           gu.editsUnrestricted,
		UpdateGroupPostingsRestricted:          gu.postingsRestricted,
		UpdateGroupPostingsUnrestricted:        gu.postingsUnrestricted,
		UpdateGroupUserBlockedGroups:           gu.userBlockedGroups,
		UpdateGroupUserChangedGroupImages:      gu.userChangedGroupImages,
		UpdateGroupRevokedInvites:              gu.invitesRevoked,
		UpdateGroupAcceptedInvites:             gu.invitesAccepted,
		UpdateGroupRejectedInvites:             gu.invitesRejected,
		UpdateUserUpdateNames:                  exportedUpdateUserUpdateNames,
		UpdateUserUpdateImages:                 exportedUpdateUserUpdateImages,
		FileProgress:                           fileProgress,
		Drafts:                                 exportedDrafts,
		ThreadStates:                           threadStates,
	}
}

// Get the initial bounded window of structures threaded in a direct message when reopening it.
func (b *Bounce) getDMHistory(userID ID) InitialState {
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
		}
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"user_id": userID,
		}).Fatal("database error looking up user")
	}
	chatUsers = append(chatUsers, u.exportedUser())

	selfID := b.currentUserID()
	page := b.loadThreadHistory(userID, false, HistoryCursor{}, initialStateRecentLimit)

	var exportedDrafts []Draft
	var d draft
	err = b.database.Where("thread = ?", userID).Order("timestamp desc").Limit(1).First(&d).Error
	if err == nil {
		exportedDrafts = append(exportedDrafts, Draft{Thread: userID, Text: d.Text})
	}

	hist := page.History
	hist.Users = chatUsers
	hist.Drafts = exportedDrafts
	hist.ThreadStates = []ThreadHistoryState{
		{
			Thread:      userID,
			IsGroup:     false,
			UnreadCount: b.unreadCountForDM(selfID, userID),
			HasMore:     page.HasMore,
			NextCursor:  page.NextCursor,
		},
	}
	return hist
}
