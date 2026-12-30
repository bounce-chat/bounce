package chat

import (
	"errors"
	stdlog "log"
	"os"
	"sync"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

var referenceStateOffered = 0
var referenceStateRequested = 1
var referenceStateRefused = 2 // the peer served it and we would not take it; do not ask them for it again

type frameReference struct {
	ID         ID     `gorm:"primary_key;" msgpack:"-"`
	FrameID    ID     `gorm:"index;uniqueIndex:idx_frame_id_type_peer"`
	Type       uint16 `gorm:"index;uniqueIndex:idx_frame_id_type_peer"`
	Peer       ID     `gorm:"index;uniqueIndex:idx_frame_id_type_peer" msgpack:"-"`
	KnownPeer  bool   `gorm:"index" msgpack:"-"`
	State      int    `msgpack:"-"`
	Attempts   int    `msgpack:"-"`
	LastAction int64  `msgpack:"-"`
	CreatedAt  int64  `msgpack:"-"`
}

func (fr *frameReference) BeforeCreate(tx *gorm.DB) error {
	if fr.ID != NilID {
		return errors.New("cannot create frame reference with already specified ID")
	}
	fr.ID = NewID()
	fr.CreatedAt = time.Now().Unix()
	return nil
}

var (
	testRefSchemaDDLMu sync.Mutex
	testRefSchemaDDL   []string
)

func (b *Bounce) openReferenceDatabase() {
	gormLogger := logger.New(
		stdlog.New(os.Stdout, "\r\n", stdlog.LstdFlags),
		logger.Config{
			//SlowThreshold:             time.Second,
			LogLevel:                  logger.Error,
			IgnoreRecordNotFoundError: true,
		},
	)

	var err error
	b.referenceDatabase, err = gorm.Open(sqlite.Open("file::memory:"), &gorm.Config{
		Logger: gormLogger,
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error opening reference database")
	}

	sqliteDB, err := b.referenceDatabase.DB()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error getting underlying database interface from gorm while opening reference database")
	}
	sqliteDB.SetMaxOpenConns(1)

	usedCached := false
	if testing.Testing() {
		testRefSchemaDDLMu.Lock()
		cached := testRefSchemaDDL
		testRefSchemaDDLMu.Unlock()
		if len(cached) > 0 {
			err = b.referenceDatabase.Transaction(func(tx *gorm.DB) error {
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
				}).Fatal("error replaying cached reference database schema")
			}
			usedCached = true
		}
	}
	if !usedCached {
		err = b.referenceDatabase.AutoMigrate(
			&frameReference{},
		)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error migrating the reference database")
		}
		if testing.Testing() {
			var ddl []string
			if err := b.referenceDatabase.Raw("SELECT sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY CASE type WHEN 'table' THEN 0 ELSE 1 END, rowid").Scan(&ddl).Error; err == nil && len(ddl) > 0 {
				testRefSchemaDDLMu.Lock()
				if len(testRefSchemaDDL) == 0 {
					testRefSchemaDDL = ddl
				}
				testRefSchemaDDLMu.Unlock()
			}
		}
	}

	b.background(b.keepReferenceDatabasePruned)
}

func (b *Bounce) keepReferenceDatabasePruned() {
	databasePruningTicker := time.NewTicker(300 * time.Second)
	defer databasePruningTicker.Stop()

	for {
		select {
		case <-b.lifecycle.done:
			return
		case <-databasePruningTicker.C:
		}
		b.pruneReferences()
	}
}

// expireUnknownReferences removes references from unknown peers that have either gone unserved across repeated
// request attempts or lived past unknownReferenceLifetime, even if the peer keeps its socket alive.
func (b *Bounce) expireUnknownReferences() {
	nowMs := time.Now().UnixMilli()
	retryCutoff := nowMs - b.limits.getReferenceRetryInterval().Milliseconds()
	ageCutoff := time.Now().Unix() - int64(b.limits.getUnknownReferenceLifetime().Seconds())
	err := b.referenceDatabase.Where(
		"known_peer = ? AND ((state = ? AND attempts >= ? AND last_action < ?) OR created_at < ?)",
		false,
		referenceStateRequested,
		b.limits.getMaximumUnknownReferenceAttempts(),
		retryCutoff,
		ageCutoff,
	).Delete(&frameReference{}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error expiring unserved references from unknown peers")
	}
}

// pruneReferences forgets what departed peers offered us, and expires unserved references from unknown peers.
// Known peers that are still connected have no time limit so a sync of any size keeps its references until the
// frames arrive or its sockets go.
func (b *Bounce) pruneReferences() {
	var peers []ID
	err := b.referenceDatabase.Model(&frameReference{}).Distinct("peer").Pluck("peer", &peers).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error listing peers with frame references")
	}
	for _, peer := range peers {
		// Every connected peer has a pool entry, whether or not we know whose device it is; this is a peek rather than
		// getRemoteDevice so that a departed peer does not get an empty entry made for it
		b.devicePool.deviceMutex.Lock()
		rd, inPool := b.devicePool.devices[peer]
		b.devicePool.deviceMutex.Unlock()
		if inPool && rd.connectedSockets() > 0 {
			continue
		}

		err := b.referenceDatabase.Where("peer = ?", peer).Delete(&frameReference{}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error pruning frame references of a departed peer")
		}
		b.setIncompleteOfferFrom(peer, false)
	}

	b.expireUnknownReferences()
}

// only load things from the reference offer that we don't have, the ones
// that we do have we ack while handling the offer.  Returns how many offered
// references were dropped for lack of room.
func (b *Bounce) loadReferenceOffer(peer ID, ro []frameReference) int {
	b.locks.referenceRequest.Lock()

	log.WithFields(log.Fields{
		"peer": peer,
		"len":  len(ro),
	}).Debug("reference engine learning about a reference offer")
	now := time.Now().UnixMilli()
	peerKnown := b.isKnownReferencePeer(peer)

	b.expireUnknownReferences()

	// Partition the table between known peers (contacts and sync devices) and unknown peers so throwaway
	// identities cannot crowd out honest catch-ups.  A frame offered again only has its timestamp refreshed:
	// a request already in flight is not made twice.
	var fromPeer, total int64
	b.referenceDatabase.Model(&frameReference{}).Where("peer = ?", peer).Count(&fromPeer)
	b.referenceDatabase.Model(&frameReference{}).Count(&total)
	maxPerOffer := b.limits.getMaximumReferencesPerOffer()
	maxRefs := b.limits.getMaximumReferences()
	var room int64
	if peerKnown {
		room = min(int64(maxPerOffer)-fromPeer, int64(maxRefs)-total)
	} else {
		var totalUnknown int64
		b.referenceDatabase.Model(&frameReference{}).Where("known_peer = ?", false).Count(&totalUnknown)
		peerLimit := min(maxPerOffer, b.limits.getMaximumUnknownReferencesPerPeer())
		unknownLimit := min(maxRefs, b.limits.getMaximumUnknownReferences())
		room = min(int64(peerLimit)-fromPeer, int64(unknownLimit)-totalUnknown, int64(maxRefs)-total)
	}
	refresh := clause.OnConflict{
		Columns:   []clause.Column{{Name: "frame_id"}, {Name: "type"}, {Name: "peer"}},
		DoUpdates: clause.Assignments(map[string]interface{}{"last_action": now, "known_peer": peerKnown}),
	}
	dropped := 0
	if room >= int64(len(ro)) {
		rows := make([]frameReference, len(ro))
		for i, fr := range ro {
			fr.State = referenceStateOffered
			fr.Peer = peer
			fr.KnownPeer = peerKnown
			fr.LastAction = now
			rows[i] = fr
		}
		err := b.referenceDatabase.Transaction(func(tx *gorm.DB) error {
			return tx.Clauses(refresh).CreateInBatches(rows, catchUpMetadataBatchSize).Error
		})
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error loading new reference offer into database")
		}
	} else {
		err := b.referenceDatabase.Transaction(func(tx *gorm.DB) error {
			for _, fr := range ro {
				fr.State = referenceStateOffered
				fr.Peer = peer
				fr.KnownPeer = peerKnown
				fr.LastAction = now

				// Near the allowance, so tell a refresh from a new reference and count only the new ones
				refreshed := tx.Model(&frameReference{}).
					Where("frame_id = ? AND type = ? AND peer = ?", fr.FrameID, fr.Type, peer).
					Updates(map[string]interface{}{"last_action": now, "known_peer": peerKnown})
				if refreshed.Error != nil {
					return refreshed.Error
				}
				if refreshed.RowsAffected > 0 {
					continue
				}
				if room <= 0 {
					dropped++
					continue
				}
				room--

				if err := tx.Clauses(refresh).Create(&fr).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error loading new reference offer into database")
		}
	}
	if dropped > 0 {
		log.WithFields(log.Fields{
			"peer":    peer,
			"dropped": dropped,
		}).Warn("peer offered more references than it may have outstanding, ignoring the rest")
	}

	b.makeReferenceRequests()
	b.scheduleReferenceRetry()
	b.locks.referenceRequest.Unlock()

	return dropped
}

// scheduleReferenceRetry ensures a single timer goroutine is armed to retry unserved
// reference requests after referenceRetryInterval elapses, stopping once none remain.
// Caller must hold referenceRequestMutex.
func (b *Bounce) scheduleReferenceRetry() {
	if b.referenceState.referenceRetryScheduled {
		return
	}
	b.referenceState.referenceRetryScheduled = true
	b.background(func() {
		for {
			retry := b.limits.getReferenceRetryInterval()
			if !b.sleepOrDone(retry + min(retry, time.Second)) {
				return
			}
			b.locks.referenceRequest.Lock()
			// Never race an in-progress applyCatchUp (between b.locks.catchUp.Unlock() and
			// loadCatchUp() / requestOutstandingReferencesFrom()): if any catch-up is
			// actively being processed, wait for the next tick instead of blocking on
			// catchUpMutex while holding referenceRequestMutex.
			if len(b.referenceState.activeCatchUpPeers) > 0 {
				b.locks.referenceRequest.Unlock()
				continue
			}
			b.makeReferenceRequests()
			var pending int64
			err := b.referenceDatabase.Model(&frameReference{}).
				Where("state != ?", referenceStateRefused).
				Count(&pending).Error
			if err != nil {
				b.referenceState.referenceRetryScheduled = false
				b.locks.referenceRequest.Unlock()
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error counting pending frame references for retry")
			}
			if pending == 0 {
				b.referenceState.referenceRetryScheduled = false
				b.locks.referenceRequest.Unlock()
				return
			}
			b.locks.referenceRequest.Unlock()
		}
	})
}

// Inform any devices that offered us a frame that we just handled that we no longer need that frame, and remove those references from the database.
// Returns any other peers whose offered references were completely drained by this catch up, and how many reference rows were removed.
func (b *Bounce) loadCatchUp(peer ID, cu []frameReference) ([]ID, int64) {
	log.WithFields(log.Fields{
		"peer": peer,
		"len":  len(cu),
	}).Debug("reference engine learning about a catch up")
	if len(cu) == 0 {
		return []ID{}, 0
	}

	idsByType := map[uint16][]ID{}
	seen := make(map[frameReference]struct{}, len(cu))
	for _, fr := range cu {
		key := frameReference{FrameID: fr.FrameID, Type: fr.Type}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		idsByType[fr.Type] = append(idsByType[fr.Type], fr.FrameID)
	}

	acks := map[ID][]frameReference{}
	var drained int64
	err := b.referenceDatabase.Transaction(func(tx *gorm.DB) error {
		for frameType, ids := range idsByType {
			for start := 0; start < len(ids); start += catchUpMetadataBatchSize {
				end := min(start+catchUpMetadataBatchSize, len(ids))
				batch := ids[start:end]

				// Get all of the references for each frame in this batch that are not the peer that sent the catch up
				var references []frameReference
				if err := tx.Where("frame_id IN ? AND type = ? AND peer != ?", batch, frameType, peer).Find(&references).Error; err != nil {
					return err
				}

				// Ack these to any peer that offered it, or that didn't respond to our request
				for _, unneededReference := range references {
					acks[unneededReference.Peer] = append(acks[unneededReference.Peer], frameReference{FrameID: unneededReference.FrameID, Type: unneededReference.Type})
				}

				// Batch delete all reference frames in the database for these frames
				res := tx.Where("frame_id IN ? AND type = ?", batch, frameType).Delete(&frameReference{})
				if res.Error != nil {
					return res.Error
				}
				// Only count rows belonging to the peer that sent this catch-up; counting rows deleted
				// for other peers over-advances initial-sync progress and inflates its total estimate.
				if peerDrained := res.RowsAffected - int64(len(references)); peerDrained > 0 {
					drained += peerDrained
				}
			}
		}
		return nil
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error updating reference database for catch up")
	}

	completedPeers := []ID{}
	syncSource := b.waitingForInitialSyncFrom()
	for otherPeer, refs := range acks {
		go b.sendDirect(otherPeer, &ack{References: refs})
		if syncSource != NilID && otherPeer == syncSource && len(refs) > 0 {
			b.advanceInitialSyncCompleted(len(refs))
		}
		if b.outstandingReferencesFrom(otherPeer) == 0 && !b.incompleteOfferFrom(otherPeer) {
			completedPeers = append(completedPeers, otherPeer)
		}
	}
	return completedPeers, drained
}

// requestOutstandingReferencesFrom is called when an incomplete catchup is finished, and is used to request the
// next batch of data from the peer.
func (b *Bounce) requestOutstandingReferencesFrom(peer ID) {
	b.locks.referenceRequest.Lock()
	defer b.locks.referenceRequest.Unlock()

	var outstanding []frameReference
	err := b.referenceDatabase.Where("peer = ? AND state != ?", peer, referenceStateRefused).Find(&outstanding).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error getting outstanding frame references from reference database")
	}
	if len(outstanding) == 0 {
		return
	}

	log.WithFields(log.Fields{
		"peer": peer,
		"len":  len(outstanding),
	}).Debug("requesting the next stage of an incomplete catch up")
	go b.sendDirect(peer, &referenceRequest{References: outstanding})
	err = b.referenceDatabase.
		Table("frame_references").
		Where("peer = ? AND state != ?", peer, referenceStateRefused).
		Updates(map[string]interface{}{
			"state":       referenceStateRequested,
			"last_action": time.Now().UnixMilli(),
		}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error updating frame references after requesting the next stage")
	}
	b.scheduleReferenceRetry()
}

// forgetReferencesFrom drops everything a peer has offered us
func (b *Bounce) forgetReferencesFrom(peer ID) {
	b.locks.referenceRequest.Lock()
	defer b.locks.referenceRequest.Unlock()

	err := b.referenceDatabase.Where("peer = ?", peer).Delete(&frameReference{}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error forgetting the frame references of a peer")
	}
}

// outstandingReferencesFrom counts the frames a peer has offered that we still want from them
func (b *Bounce) outstandingReferencesFrom(peer ID) int64 {
	var outstanding int64
	err := b.referenceDatabase.Model(&frameReference{}).Where("peer = ? AND state != ?", peer, referenceStateRefused).Count(&outstanding).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error counting outstanding frame references")
	}
	return outstanding
}

// refuseReference records that a peer served us a frame we would not take, so that we never ask them for it again.
// It is not acked: a client that learns to take the frame later can still be offered it by the peer.
// Returns how many previously non-refused reference rows were transitioned to refused.
func (b *Bounce) refuseReference(peer ID, frameID ID, frameType uint16) int64 {
	res := b.referenceDatabase.
		Table("frame_references").
		Where("frame_id = ? AND type = ? AND peer = ? AND state != ?", frameID, frameType, peer, referenceStateRefused).
		Updates(map[string]interface{}{
			"state":       referenceStateRefused,
			"last_action": time.Now().UnixMilli(),
		})
	if res.Error != nil {
		log.WithFields(log.Fields{
			"error": res.Error.Error(),
		}).Fatal("error marking a frame reference refused")
	}
	return res.RowsAffected
}

// retryRefusedKnownReferences re-queues previously refused references from known peers so frames
// that were only rejected before a group was restored or a premature clear rolled back are fetched.
func (b *Bounce) retryRefusedKnownReferences() {
	b.locks.referenceRequest.Lock()
	res := b.referenceDatabase.
		Table("frame_references").
		Where("known_peer = ? AND state = ?", true, referenceStateRefused).
		Updates(map[string]interface{}{
			"state":       referenceStateOffered,
			"last_action": time.Now().UnixMilli(),
		})
	if res.Error != nil {
		b.locks.referenceRequest.Unlock()
		log.WithFields(log.Fields{
			"error": res.Error.Error(),
		}).Fatal("error re-queueing refused references from known peers")
	}
	if res.RowsAffected > 0 {
		b.makeReferenceRequests()
		b.scheduleReferenceRetry()
	}
	b.locks.referenceRequest.Unlock()
}

func (b *Bounce) makeReferenceRequests() {
	b.expireUnknownReferences()

	// Make sure we aren't handling a catch up while checking what we still need to request
	b.locks.catchUp.Lock()

	now := time.Now().UnixMilli()
	retryCutoff := now - b.limits.getReferenceRetryInterval().Milliseconds()

	// Get a unique list of all the frames we need to learn about and a device we can get them from.  This includes all frames that have been offered to
	// us that we haven't requested yet (skipping peers that already have an active request in flight so catch-ups from the same peer do not race or
	// reorder), as well as alternative devices for frames that we have requested but have not received a response for in time
	references := []frameReference{}
	err := b.referenceDatabase.
		Where(
			"(state = ? AND frame_id NOT IN (?) AND peer NOT IN (?)) OR (state = ? AND last_action < ?)",
			referenceStateOffered,
			b.referenceDatabase.Select("frame_id").
				Where(
					"state = ? AND last_action > ?",
					referenceStateRequested,
					retryCutoff,
				).
				Table("frame_references"),
			b.referenceDatabase.Select("peer").
				Where(
					"state = ? AND last_action > ?",
					referenceStateRequested,
					retryCutoff,
				).
				Table("frame_references"),
			referenceStateRequested,
			retryCutoff,
		).
		Find(&references).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error getting frame references from reference database")
	}
	b.locks.catchUp.Unlock()

	// Prepare reference requests for each device that is in the list of references to request
	referenceRequests := map[ID][]frameReference{}
	for _, reference := range references {
		if b.referenceState.activeCatchUpPeers[reference.Peer] > 0 {
			continue
		}
		referenceRequests[reference.Peer] = append(referenceRequests[reference.Peer], reference)
	}
	for peer, frs := range referenceRequests {
		// Drop any references whose frames arrived concurrently (via catch-up or live broadcast)
		// since this offer was loaded, so we do not loop requesting frames the peer already marked delivered.
		if b.database != nil && !b.encrypted && !b.isEncryptedDevice(peer) {
			stillNeeded, acks := b.processReferenceOffer(peer, frs)
			if len(stillNeeded) < len(frs) {
				neededSet := make(map[frameReference]bool, len(stillNeeded))
				for _, ref := range stillNeeded {
					neededSet[frameReference{FrameID: ref.FrameID, Type: ref.Type}] = true
				}
				kept := make([]frameReference, 0, len(stillNeeded))
				staleRowIDs := make([]ID, 0, len(frs)-len(stillNeeded))
				for _, fr := range frs {
					if neededSet[frameReference{FrameID: fr.FrameID, Type: fr.Type}] {
						kept = append(kept, fr)
					} else {
						staleRowIDs = append(staleRowIDs, fr.ID)
					}
				}
				if len(staleRowIDs) > 0 {
					err = b.referenceDatabase.Transaction(func(tx *gorm.DB) error {
						for start := 0; start < len(staleRowIDs); start += catchUpMetadataBatchSize {
							end := min(start+catchUpMetadataBatchSize, len(staleRowIDs))
							if err := tx.Where("id IN ?", staleRowIDs[start:end]).Delete(&frameReference{}).Error; err != nil {
								return err
							}
						}
						return nil
					})
					if err != nil {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Fatal("error deleting already-received frame references")
					}
				}
				requestNext := len(kept) == 0 && b.outstandingReferencesFrom(peer) == 0 && b.incompleteOfferFrom(peer)
				if requestNext {
					b.setIncompleteOfferFrom(peer, false)
				}
				if len(acks) > 0 || requestNext {
					peerID := peer
					peerAcks := acks
					askNext := requestNext
					b.background(func() {
						if len(peerAcks) > 0 {
							b.sendDirect(peerID, &ack{References: peerAcks})
						}
						if askNext {
							b.sendDirect(peerID, requestReferenceOffer{})
						}
					})
				}
				if len(kept) == 0 {
					if !requestNext && b.outstandingReferencesFrom(peer) == 0 {
						peerID := peer
						b.background(func() { b.noteSyncInboundComplete(peerID) })
					}
					continue
				}
				frs = kept
			}
		}

		log.WithFields(log.Fields{
			"peer": peer,
			"len":  len(frs),
		}).Debug("making a reference request")
		// Send the reference request to the peer and batch-update the requested rows
		go b.sendDirect(peer, &referenceRequest{References: frs})
		rowIDs := make([]ID, len(frs))
		for i, fr := range frs {
			rowIDs[i] = fr.ID
		}
		err = b.referenceDatabase.Transaction(func(tx *gorm.DB) error {
			for start := 0; start < len(rowIDs); start += catchUpMetadataBatchSize {
				end := min(start+catchUpMetadataBatchSize, len(rowIDs))
				if err := tx.
					Table("frame_references").
					Where("id IN ?", rowIDs[start:end]).
					Updates(map[string]interface{}{
						"state":       referenceStateRequested,
						"last_action": now,
						"attempts":    gorm.Expr("attempts + 1"),
					}).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error updating frame references after making reference request")
		}
	}
	if len(referenceRequests) > 0 {
		b.scheduleReferenceRetry()
	}
}

func referencedIDs(references []frameReference) map[uint16][]ID {
	ids := make(map[uint16][]ID, len(referencedTypes))
	for _, frameType := range referencedTypes {
		ids[frameType] = []ID{}
	}

	for _, reference := range references {
		ids[reference.Type] = append(ids[reference.Type], reference.FrameID)
	}

	return ids
}
