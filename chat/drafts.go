package chat

import (
	"time"
	"unicode/utf8"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

func (b *Bounce) keepDraftsSynced() {
	for {
		if !b.sleepOrDone(5 * time.Second) {
			return
		}
		b.syncDrafts()
	}
}

type draft struct {
	wire.SignedBase `msgpack:",inline" gorm:"embedded"`
	Thread          ID
	Text            string
	Timestamp       int64
	Saved           bool       `gorm:"-" msgpack:"-"`
	pendingSig      *signature `gorm:"-" msgpack:"-"`
}

func (d *draft) BeforeCreate(tx *gorm.DB) error { d.SavedAt = time.Now().Unix(); return nil }

func (d *draft) AfterDelete(tx *gorm.DB) error {
	return afterDeleteFrame(tx, d.ID, typeDraft, true)
}

func (d *draft) FrameType() uint16         { return typeDraft }
func (d *draft) getTimestamp() int64       { return d.Timestamp }
func (d *draft) getScope(_ ID) int         { return scopeSync }
func (d *draft) getDestination(myID ID) ID { return myID }
func (d *draft) getAuthor() ID             { return NilID }

func (b *Bounce) handleDraft(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	b.ephemeral.draftHandlerMutex.Lock()
	defer b.ephemeral.draftHandlerMutex.Unlock()

	return ingestSignedFrame[draft](b, peer, payload, sig, signedIngestOpts[draft]{
		name:             "draft",
		frameType:        typeDraft,
		skipContentID:    true,
		revokedAnyTime:   true,
		checkAuthor:      func(_ *draft) ID { return b.currentUserID() },
		skipBlockedCheck: true,
		preAuthValidate: func(d *draft) ingestAction {
			if utf8.RuneCountInString(d.Text) > MaximumMessageCharacters {
				log.Warn("ignoring draft that is too long")
				return ingestDrop
			}
			return ingestAccept
		},
		validate: func(d *draft) ingestAction {
			b.ephemeral.draftMutex.Lock()
			existingDraft, ok := b.ephemeral.draftCache[d.Thread]
			b.ephemeral.draftMutex.Unlock()
			if ok && !(d.Timestamp > existingDraft.Timestamp || (d.Timestamp == existingDraft.Timestamp && d.Text == "")) {
				return ingestAck
			}
			if err := deleteEach[draft](b.database, "thread = ?", d.Thread); err != nil {
				log.WithError(err).Error("error deleting drafts superseded by a received draft")
			}
			d.Saved = true
			return ingestAccept
		},
		onSaved: func(d *draft) {
			b.ephemeral.draftMutex.Lock()
			if b.ephemeral.draftCache == nil {
				b.ephemeral.draftCache = map[ID]*draft{}
			}
			b.ephemeral.draftCache[d.Thread] = d
			b.ephemeral.draftMutex.Unlock()
			if !catchUp {
				b.emit(SetDraft{Draft: Draft{Thread: d.Thread, Text: d.Text}})
			}
		},
	})
}

func (b *Bounce) UpdateDraft(threadID ID, text string) {
	b.enqueueAction(func() {
		b.updateDraft(threadID, text)
	})
}

func (b *Bounce) updateDraft(threadID ID, text string) {
	if utf8.RuneCountInString(text) > MaximumMessageCharacters {
		log.Warn("ignoring draft that is too long")
		return
	}
	d := &draft{SignedBase: wire.SignedBase{Signer: b.localDeviceID,
		ID: NewID()}, Thread: threadID,
		Text:      text,
		Timestamp: time.Now().Unix(),
		Saved:     false,
	}
	wirePayload, err := msgpack.Marshal(d)
	mustDB(err, "error marshalling draft")
	d.pendingSig = b.signFrame(typeDraft, wirePayload)

	b.ephemeral.draftMutex.Lock()
	if b.ephemeral.draftCache == nil {
		b.ephemeral.draftCache = map[ID]*draft{}
	}
	b.ephemeral.draftCache[threadID] = d
	b.ephemeral.draftMutex.Unlock()

	if text == "" {
		b.syncDrafts()
	}
}

func (b *Bounce) syncDrafts() {
	b.ephemeral.draftMutex.Lock()
	defer b.ephemeral.draftMutex.Unlock()

	for _, d := range b.ephemeral.draftCache {
		if !d.Saved {
			err := deleteEach[draft](b.database, "thread = ?", d.Thread)
			if err != nil {
				log.WithError(err).Error("error deleting drafts")
			}

			d.Saved = true
			sig := d.pendingSig
			err = b.database.Transaction(func(tx *gorm.DB) error {
				if err := tx.Create(d).Error; err != nil {
					return err
				}
				return saveSignature(tx, sig, d.ID)
			})
			if err != nil {
				log.WithFields(log.Fields{
					"thread": d.Thread,
					"error":  err.Error(),
				}).Error("error saving draft")
				continue
			}
			d.pendingSig = nil

			b.broadcast(d)
		}
	}
}
