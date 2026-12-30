package chat

import (
	"crypto/rand"
	"fmt"
	"time"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const maximumActiveAddUserOffers = 10

// An add user offer is the secret stored on our device that is conveyed to another device that wants to be our friend.
// The other device scans or otherwise gets a string with our address and this secret, then initiates the flow with an
// add user request.  A new secret is generated every time the UI displays this string; up to maximumActiveAddUserOffers
// recent secrets remain valid within addUserOfferValidForSeconds so regenerating a code does not break an in-flight
// connection, and each secret is deleted as soon as it is claimed.
type addUserOffer struct {
	ID        ID `gorm:"primary_key;"`
	Timestamp int64
	Secret    string
}

func (auo *addUserOffer) BeforeCreate(tx *gorm.DB) error {
	if auo.ID != NilID {
		log.Fatal("add user offer cannot have an ID assigned before creation")
	}
	auo.ID = NewID()
	return nil
}

func (b *Bounce) RequestAddUserString(actionID ID) {
	b.enqueueAction(func() {
		b.emit(AddUserString{
			ActionID: actionID,
			Value:    b.newAddUserString(),
		})
	})
}

func (b *Bounce) newAddUserString() string {
	// Generate a secret
	secretBytes := make([]byte, 16)
	if _, err := rand.Read(secretBytes); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating add user offer secret")
	}
	secret := fmt.Sprintf("%x", secretBytes)

	b.locks.addUserRequest.Lock()
	defer b.locks.addUserRequest.Unlock()

	now := time.Now().Unix()

	// Save the new offer
	offer := addUserOffer{
		Timestamp: now,
		Secret:    secret,
	}
	err := b.database.Create(&offer).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error creating add user offer")
	}

	// Prune expired offers and keep only the newest maximumActiveAddUserOffers
	cutoff := now - b.limits.getAddUserOfferValidForSeconds()
	err = b.database.Where("timestamp < ?", cutoff).Delete(&addUserOffer{}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error deleting expired add user offers")
	}

	var recent []addUserOffer
	err = b.database.Select("id").Order("timestamp DESC, rowid DESC").Limit(maximumActiveAddUserOffers).Find(&recent).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error listing recent add user offers")
	}
	if len(recent) == maximumActiveAddUserOffers {
		keepIDs := make([]ID, len(recent))
		for i, r := range recent {
			keepIDs[i] = r.ID
		}
		err = b.database.Where("id NOT IN ?", keepIDs).Delete(&addUserOffer{}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error pruning excess add user offers")
		}
	}

	return b.buildSyncString(secret)
}

func (b *Bounce) pruneAddUserOffers() {
	b.locks.addUserRequest.Lock()
	defer b.locks.addUserRequest.Unlock()

	cutoff := time.Now().Unix() - b.limits.getAddUserOfferValidForSeconds()
	err := b.database.Where("timestamp < ?", cutoff).Delete(&addUserOffer{}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("database error pruning expired add user offers")
	}
}
