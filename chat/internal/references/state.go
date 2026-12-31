package references

import (
	stdlog "log"
	"os"
	"sync"
	"testing"

	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

const MetadataBatchSize = 500

type pendingOfferKey struct {
	peer    wire.ID
	offerID wire.ID
}

type pendingOfferAck struct {
	done      chan struct{}
	closed    bool
	acked     bool
	cancelled bool
}

type offerRunState struct {
	sync.Mutex
	running bool
	pending bool
}

// OfferCoordinator manages in-flight offer acks, incomplete-offer flags, and coalesced per-peer offer loops.
type OfferCoordinator struct {
	runsMu sync.Mutex
	runs   map[wire.ID]*offerRunState

	incompleteMu sync.Mutex
	incomplete   map[wire.ID]bool

	acksMu sync.Mutex
	acks   map[pendingOfferKey]*pendingOfferAck
}

func NewOfferCoordinator() *OfferCoordinator {
	return &OfferCoordinator{
		runs:       map[wire.ID]*offerRunState{},
		incomplete: map[wire.ID]bool{},
		acks:       map[pendingOfferKey]*pendingOfferAck{},
	}
}

func (c *OfferCoordinator) RegisterPending(peer, offerID wire.ID) <-chan struct{} {
	entry := &pendingOfferAck{done: make(chan struct{})}
	c.acksMu.Lock()
	c.acks[pendingOfferKey{peer: peer, offerID: offerID}] = entry
	c.acksMu.Unlock()
	return entry.done
}

func (c *OfferCoordinator) AckPending(peer, offerID wire.ID) {
	key := pendingOfferKey{peer: peer, offerID: offerID}
	c.acksMu.Lock()
	if entry, ok := c.acks[key]; ok {
		entry.acked = true
		if !entry.closed {
			entry.closed = true
			close(entry.done)
		}
	} else {
		log.WithFields(log.Fields{"peer": peer, "id": offerID}).Debug("ignoring ack for reference offer not in flight")
	}
	c.acksMu.Unlock()
}

func (c *OfferCoordinator) CancelPeer(peer wire.ID) {
	c.acksMu.Lock()
	for key, entry := range c.acks {
		if key.peer == peer && !entry.closed {
			entry.cancelled = true
			entry.closed = true
			close(entry.done)
		}
	}
	c.acksMu.Unlock()
}

func (c *OfferCoordinator) ConsumeAck(peer, offerID wire.ID) bool {
	key := pendingOfferKey{peer: peer, offerID: offerID}
	c.acksMu.Lock()
	entry, ok := c.acks[key]
	acked := ok && entry.acked
	if acked {
		delete(c.acks, key)
	}
	c.acksMu.Unlock()
	return acked
}

func (c *OfferCoordinator) ClearAndCheckCancelled(peer, offerID wire.ID) bool {
	key := pendingOfferKey{peer: peer, offerID: offerID}
	c.acksMu.Lock()
	entry, ok := c.acks[key]
	cancelled := ok && entry.cancelled
	if ok {
		delete(c.acks, key)
	}
	c.acksMu.Unlock()
	return cancelled
}

func (c *OfferCoordinator) ClearPending(peer, offerID wire.ID) {
	c.acksMu.Lock()
	delete(c.acks, pendingOfferKey{peer: peer, offerID: offerID})
	c.acksMu.Unlock()
}

func (c *OfferCoordinator) PendingCountForPeer(peer wire.ID) int {
	c.acksMu.Lock()
	defer c.acksMu.Unlock()
	n := 0
	for key := range c.acks {
		if key.peer == peer {
			n++
		}
	}
	return n
}

func (c *OfferCoordinator) IsIncomplete(peer wire.ID) bool {
	c.incompleteMu.Lock()
	defer c.incompleteMu.Unlock()
	return c.incomplete[peer]
}

func (c *OfferCoordinator) SetIncomplete(peer wire.ID, v bool) {
	c.incompleteMu.Lock()
	defer c.incompleteMu.Unlock()
	if v {
		c.incomplete[peer] = true
	} else {
		delete(c.incomplete, peer)
	}
}

// RunCoalesced coalesces concurrent triggers for peer into one active run and at most one pending follow-up.
func (c *OfferCoordinator) RunCoalesced(peer wire.ID, isShuttingDown func() bool, run func()) {
	c.runsMu.Lock()
	st, ok := c.runs[peer]
	if !ok {
		st = &offerRunState{}
		c.runs[peer] = st
	}
	c.runsMu.Unlock()

	st.Lock()
	if st.running {
		st.pending = true
		st.Unlock()
		return
	}
	st.running = true
	st.Unlock()

	for {
		if isShuttingDown() {
			st.Lock()
			st.pending = false
			st.running = false
			st.Unlock()
			return
		}
		run()

		st.Lock()
		if st.pending && !isShuttingDown() {
			st.pending = false
			st.Unlock()
		} else {
			st.pending = false
			st.running = false
			st.Unlock()
			return
		}
	}
}

// InitialSync tracks progress of an initial history import from a single sync peer.
type InitialSync struct {
	HandleMutex  sync.Mutex // serializes handleCatchUp while importing initial history
	mu           sync.Mutex
	source       wire.ID
	announced    bool
	total        int
	completed    int
	maxCompleted int
}

func (s *InitialSync) Source() wire.ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.source
}

func (s *InitialSync) SetSource(peer wire.ID) {
	s.mu.Lock()
	s.source = peer
	s.announced = false
	s.total = 0
	s.completed = 0
	s.maxCompleted = 0
	s.mu.Unlock()
}

func (s *InitialSync) TryAnnounce(peer wire.ID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.source != peer || s.announced {
		return false
	}
	s.announced = true
	return true
}

func (s *InitialSync) ClampProgress(done, total int) (int, bool) {
	if total <= 0 {
		return 0, false
	}
	if done > total {
		done = total
	}
	s.mu.Lock()
	if done < s.maxCompleted {
		done = s.maxCompleted
	} else {
		s.maxCompleted = done
	}
	if done > total {
		done = total
	}
	s.mu.Unlock()
	return done, true
}

func (s *InitialSync) NoteOffered(remaining int) {
	s.mu.Lock()
	if est := s.completed + remaining; est > s.total {
		s.total = est
	}
	s.mu.Unlock()
}

func (s *InitialSync) BeginChunk(knownRemaining int) (start, total int) {
	s.mu.Lock()
	start = s.completed
	if start+knownRemaining > s.total {
		s.total = start + knownRemaining
	}
	total = s.total
	s.mu.Unlock()
	return start, total
}

func (s *InitialSync) Advance(delta int) (done, total int, emit bool) {
	if delta <= 0 {
		return 0, 0, false
	}
	s.mu.Lock()
	s.completed += delta
	done, total = s.completed, s.total
	s.mu.Unlock()
	if total <= 0 {
		return 0, 0, false
	}
	clamped, ok := s.ClampProgress(done, total)
	return clamped, total, ok
}

var (
	testRefSchemaDDLMu sync.Mutex
	testRefSchemaDDL   []string
)

// OpenMemoryDB opens and migrates an in-memory SQLite database holding FrameReference rows.
func OpenMemoryDB() *gorm.DB {
	gormLogger := logger.New(
		stdlog.New(os.Stdout, "\r\n", stdlog.LstdFlags),
		logger.Config{
			LogLevel:                  logger.Error,
			IgnoreRecordNotFoundError: true,
		},
	)
	db, err := gorm.Open(sqlite.Open("file::memory:"), &gorm.Config{Logger: gormLogger})
	if err != nil {
		log.WithError(err).Fatal("error opening reference database")
	}
	sqlDB, err := db.DB()
	if err != nil {
		log.WithError(err).Fatal("error getting underlying reference database")
	}
	sqlDB.SetMaxOpenConns(1)

	usedCached := false
	if testing.Testing() {
		testRefSchemaDDLMu.Lock()
		cached := testRefSchemaDDL
		testRefSchemaDDLMu.Unlock()
		if len(cached) > 0 {
			err = db.Transaction(func(tx *gorm.DB) error {
				for _, stmt := range cached {
					if err := tx.Exec(stmt).Error; err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				log.WithError(err).Fatal("error replaying cached reference database schema")
			}
			usedCached = true
		}
	}
	if !usedCached {
		if err := db.AutoMigrate(&FrameReference{}); err != nil {
			log.WithError(err).Fatal("error migrating the reference database")
		}
		if testing.Testing() {
			var ddl []string
			if err := db.Raw("SELECT sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY CASE type WHEN 'table' THEN 0 ELSE 1 END, rowid").Scan(&ddl).Error; err == nil && len(ddl) > 0 {
				testRefSchemaDDLMu.Lock()
				if len(testRefSchemaDDL) == 0 {
					testRefSchemaDDL = ddl
				}
				testRefSchemaDDLMu.Unlock()
			}
		}
	}
	return db
}

// UpsertOffer inserts or refreshes offered references for peer within the room budget, returning dropped count.
func UpsertOffer(db *gorm.DB, peer wire.ID, peerKnown bool, nowMs int64, offered []FrameReference, room int64) int {
	refresh := clause.OnConflict{
		Columns:   []clause.Column{{Name: "frame_id"}, {Name: "type"}, {Name: "peer"}},
		DoUpdates: clause.Assignments(map[string]interface{}{"last_action": nowMs, "known_peer": peerKnown}),
	}
	dropped := 0
	if room >= int64(len(offered)) {
		rows := make([]FrameReference, len(offered))
		for i, fr := range offered {
			fr.State = StateOffered
			fr.Peer = peer
			fr.KnownPeer = peerKnown
			fr.LastAction = nowMs
			rows[i] = fr
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			return tx.Clauses(refresh).CreateInBatches(rows, MetadataBatchSize).Error
		})
		if err != nil {
			log.WithError(err).Fatal("error loading new reference offer into database")
		}
		return 0
	}

	err := db.Transaction(func(tx *gorm.DB) error {
		for _, fr := range offered {
			fr.State = StateOffered
			fr.Peer = peer
			fr.KnownPeer = peerKnown
			fr.LastAction = nowMs

			refreshed := tx.Model(&FrameReference{}).
				Where("frame_id = ? AND type = ? AND peer = ?", fr.FrameID, fr.Type, peer).
				Updates(map[string]interface{}{"last_action": nowMs, "known_peer": peerKnown})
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
		log.WithError(err).Fatal("error loading new reference offer into database")
	}
	return dropped
}
