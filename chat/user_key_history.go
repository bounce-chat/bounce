package chat

import (
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/zeebo/blake3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Local-only history of our own user keypairs so we can unwrap historical group/DM keys and re-key encrypted devices
// that were offline across earlier rolls, even on sibling devices that joined after an older ReplaceKeys frame.
type userKeyHistory struct {
	ID                ID     `gorm:"primary_key;"`
	PublicKEMHash     string `gorm:"uniqueIndex"`
	PublicSigningKey  []byte
	PrivateSigningKey []byte
	PublicKEMKey      []byte
	PrivateKEMKey     []byte
	SavedAt           int64
}

func (ukh *userKeyHistory) BeforeCreate(tx *gorm.DB) error {
	if ukh.ID == NilID {
		ukh.ID = NewID()
	}
	ukh.SavedAt = time.Now().Unix()
	return nil
}

func (b *Bounce) storeUserKeyHistory(ks keySet) {
	if !validKeySet(ks) {
		return
	}
	row := userKeyHistory{
		PublicKEMHash:     hashString(blake3.Sum256(ks.PublicKEMKey)),
		PublicSigningKey:  ks.PublicSigningKey,
		PrivateSigningKey: ks.PrivateSigningKey,
		PublicKEMKey:      ks.PublicKEMKey,
		PrivateKEMKey:     ks.PrivateKEMKey,
	}
	err := b.database.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "public_kem_hash"}},
		DoNothing: true,
	}).Create(&row).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving user key history")
	}
}

func (b *Bounce) loadUserKeyHistory() []keySet {
	var rows []userKeyHistory
	err := b.database.Order("saved_at asc").Find(&rows).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading user key history")
	}
	history := make([]keySet, 0, len(rows))
	for _, r := range rows {
		history = append(history, keySet{
			PublicSigningKey:  r.PublicSigningKey,
			PrivateSigningKey: r.PrivateSigningKey,
			PublicKEMKey:      r.PublicKEMKey,
			PrivateKEMKey:     r.PrivateKEMKey,
		})
	}
	return history
}
