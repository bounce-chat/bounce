package chat

import (
	"crypto/rand"
	"fmt"
	"time"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const maximumActiveSyncDeviceOffers = 10

// A sync device offer is the secret stored on our device that is conveyed to another device that wants to be a sync device for our user.
// The other device scans or otherwise gets a string with our address and this secret, then initiates the flow with a sync device request.
// A new secret is generated every time the UI displays this string; up to maximumActiveSyncDeviceOffers recent secrets remain valid
// within syncDeviceOfferValidForSeconds so regenerating a code does not break an in-flight connection, and each secret is deleted as soon
// as it is claimed.
type syncDeviceOffer struct {
	ID        ID `gorm:"primary_key;"`
	Timestamp int64
	Secret    string
}

func (sdo *syncDeviceOffer) BeforeCreate(tx *gorm.DB) error {
	if sdo.ID != NilID {
		log.Fatal("sync device offer cannot have an ID assigned before creation")
	}
	sdo.ID = NewID()
	return nil
}

func (b *Bounce) RequestSyncString(actionID ID) {
	b.enqueueAction(func() {
		b.emit(SyncString{
			ActionID: actionID,
			Value:    b.newSyncString(),
		})
	})
}

func (b *Bounce) newSyncString() string {
	// Generate a secret
	secretBytes := make([]byte, 16)
	if _, err := rand.Read(secretBytes); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating sync device offer secret")
	}
	secret := fmt.Sprintf("%x", secretBytes)

	b.locks.syncDeviceRequest.Lock()
	defer b.locks.syncDeviceRequest.Unlock()

	now := time.Now().Unix()

	// Save the new offer
	offer := syncDeviceOffer{
		Timestamp: now,
		Secret:    secret,
	}
	err := b.database.Create(&offer).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error creating sync device offer")
	}

	// Prune expired offers and keep only the newest maximumActiveSyncDeviceOffers
	cutoff := now - b.limits.getSyncDeviceOfferValidForSeconds()
	err = b.database.Where("timestamp < ?", cutoff).Delete(&syncDeviceOffer{}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error deleting expired sync device offers")
	}

	var recent []syncDeviceOffer
	err = b.database.Select("id").Order("timestamp DESC, rowid DESC").Limit(maximumActiveSyncDeviceOffers).Find(&recent).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error listing recent sync device offers")
	}
	if len(recent) == maximumActiveSyncDeviceOffers {
		keepIDs := make([]ID, len(recent))
		for i, r := range recent {
			keepIDs[i] = r.ID
		}
		err = b.database.Where("id NOT IN ?", keepIDs).Delete(&syncDeviceOffer{}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error pruning excess sync device offers")
		}
	}

	return b.buildSyncString(secret)
}

func (b *Bounce) pruneSyncDeviceOffers() {
	b.locks.syncDeviceRequest.Lock()
	defer b.locks.syncDeviceRequest.Unlock()

	cutoff := time.Now().Unix() - b.limits.getSyncDeviceOfferValidForSeconds()
	err := b.database.Where("timestamp < ?", cutoff).Delete(&syncDeviceOffer{}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error pruning expired sync device offers")
	}
}
