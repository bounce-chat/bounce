package chat

import (
	"errors"
	"time"
	"unicode/utf8"

	"github.com/Basekick-Labs/msgpack/v6"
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
	Signer     ID `msgpack:"-" gorm:"not null"`
	ID         ID `gorm:"primary_key;"`
	Thread     ID
	Text       string
	Timestamp  int64
	Saved      bool       `gorm:"-" msgpack:"-"`
	SavedAt    int64      `msgpack:"-"`
	pendingSig *signature `gorm:"-" msgpack:"-"`
}

func (d *draft) BeforeCreate(tx *gorm.DB) error {
	d.SavedAt = time.Now().Unix()
	return nil
}

func (d *draft) AfterDelete(tx *gorm.DB) error {
	if err := tx.Where("frame_id = ? AND frame_type = ?", d.ID, typeDraft).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	return deleteSignature(tx, d.ID, typeDraft)
}

func (d *draft) getID() ID {
	return d.ID
}

func (d *draft) getType() uint16 {
	return typeDraft
}

func (d *draft) getPayload() []byte {
	bytes, err := msgpack.Marshal(d)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error marshalling draft")
	}
	return bytes
}

func (d *draft) getTimestamp() int64 {
	return d.Timestamp
}

func (d *draft) getSavedAt() int64 {
	return d.SavedAt
}

func (d *draft) getScope(myID ID) int {
	return scopeSync
}

func (d *draft) getDestination(myID ID) ID {
	return myID
}

func (d *draft) getAuthor() ID {
	return NilID
}

func (b *Bounce) handleDraft(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	b.ephemeral.draftHandlerMutex.Lock()
	defer b.ephemeral.draftHandlerMutex.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}
	var d draft
	err := unmarshalMsgpack(payload, &d)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling draft")
		return nil, false
	}
	d.Signer = sig.DeviceID

	if utf8.RuneCountInString(d.Text) > MaximumMessageCharacters {
		log.Warn("ignoring draft that is too long")
		return nil, false
	}

	var signerDevice device
	err = b.database.Select("revoked_at").Where("id = ?", d.Signer).First(&signerDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"signer": d.Signer,
			}).Error("signer device not found for draft")
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"signer": d.Signer,
				"error":  err.Error(),
			}).Fatal("database error looking up signing device")
		}
	}
	if signerDevice.RevokedAt != 0 {
		log.WithFields(log.Fields{
			"id":     d.ID,
			"signer": d.Signer,
		}).Warn("ignoring draft signed by revoked device")
		go b.sendAck(peer, typeDraft, d.ID)
		return nil, false
	}

	if !sig.signedByUser(b.currentUserID()) {
		log.WithFields(log.Fields{
			"id":     d.ID,
			"signer": sig.DeviceID,
		}).Warn("received draft signed by another user, ignoring")
		return nil, false
	}

	var existingSavedDraft draft
	err = b.database.Take(&existingSavedDraft, "id = ?", d.ID).Error
	if err == nil {
		return &existingSavedDraft, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up draft")
	}

	b.ephemeral.draftMutex.Lock()
	existingDraft, ok := b.ephemeral.draftCache[d.Thread]
	b.ephemeral.draftMutex.Unlock()
	if ok && !(d.Timestamp > existingDraft.Timestamp || (d.Timestamp == existingDraft.Timestamp && d.Text == "")) {
		go b.sendAck(peer, typeDraft, d.ID)
		return nil, false
	}

	err = deleteEach[draft](b.database, "thread = ?", d.Thread)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error deleting drafts superseded by a received draft")
	}
	d.Saved = true
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&d).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, d.ID)
	})
	if err != nil {
		log.WithFields(log.Fields{
			"thread": d.Thread,
			"error":  err.Error(),
		}).Fatal("database error saving received draft")
	}
	b.ephemeral.draftMutex.Lock()
	if b.ephemeral.draftCache == nil {
		b.ephemeral.draftCache = map[ID]*draft{}
	}
	b.ephemeral.draftCache[d.Thread] = &d
	b.ephemeral.draftMutex.Unlock()

	if !catchUp {
		b.emit(SetDraft{Draft: Draft{Thread: d.Thread, Text: d.Text}})
	}
	return &d, true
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
	d := &draft{
		Signer:    b.localDeviceID,
		ID:        NewID(),
		Thread:    threadID,
		Text:      text,
		Timestamp: time.Now().Unix(),
		Saved:     false,
	}
	wirePayload, err := msgpack.Marshal(d)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling draft")
	}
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
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error deleting drafts")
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
