package chat

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

var syncDeviceOfferValidForSeconds = int64(300)
var syncDeviceRequestMutex sync.Mutex

var ErrSyncRequestCancelled = errors.New("the request to sync was cancelled")

// syncRequestCancelMutex guards how many times a request to become a sync device has been cancelled, and with it
// the two decisions that depend on that count: whether a request that was dialling when it changed is still sent,
// and whether the answer to a request is still accepted.  The second is settled under the lock together with saving
// the profile, so a cancel and an answer that cross end one way or the other, never both.
var syncRequestCancelMutex sync.Mutex
var syncRequestsCancelled int

// Address of new sync device we're expecting our first catch up from, which will contain all of our history
var initialSyncSource atomic.Value

func waitingForInitialSyncFrom() string {
	source, _ := initialSyncSource.Load().(string)
	return source
}

func setWaitingForInitialSyncFrom(peer string) {
	initialSyncSource.Store(peer)
	resetInitialSyncProgress()
}

// A sync device request is our request to join an existing profile.  We do this by sending the secret that was present in an offer,
// as well as our signature of the address of the device that made the offer.
type syncDeviceRequest struct {
	Signature []byte
	Secret    string
}

func (sdr *syncDeviceRequest) getType() uint16 {
	return typeSyncDeviceRequest
}

func (sdr *syncDeviceRequest) getPayload() []byte {
	bytes, err := msgpack.Marshal(sdr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal sync device request")
	}
	return bytes
}

func (b *Bounce) claimSyncDeviceOffer(secret string) (offer syncDeviceOffer, found bool, repeat bool) {
	syncDeviceRequestMutex.Lock()
	defer syncDeviceRequestMutex.Unlock()

	if secretRecentlyUsed("sync-device-request" + secret) {
		return offer, true, true
	}

	err := b.database.First(&offer, "secret = ?", secret).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return offer, false, false
		}
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up sync device offer by secret")
	}

	markSecretUsed("sync-device-request"+secret, time.Duration(syncDeviceOfferValidForSeconds)*time.Second)

	err = b.database.Delete(&offer).Error
	if err != nil {
		log.WithFields(log.Fields{
			"id":    offer.ID,
			"error": err.Error(),
		}).Fatal("database error deleting sync device offer after use")
	}
	return offer, true, false
}

func (b *Bounce) handleSyncDeviceRequest(peer string, payload []byte, catchUp bool) (broadcastable, bool) {
	// Unmarshal the payload
	var sdr syncDeviceRequest
	err := unmarshalMsgpack(payload, &sdr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling sync device request")
		return nil, false
	}

	// Consume the offer this secret refers to
	offer, found, repeat := b.claimSyncDeviceOffer(sdr.Secret)
	if repeat {
		// Someone is resending a valid secret they used, it's ok to silently ignore
		return nil, false
	}
	if !found {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("peer sent a sync device request with an invalid secret")
		b.sendDirect(peer, &syncDeviceRequestRejected{})
		return nil, false
	}

	// Enforce the timestamp on the offer
	if time.Now().Unix() > offer.Timestamp+syncDeviceOfferValidForSeconds {
		b.sendDirect(peer, &syncDeviceRequestRejected{})
		return nil, false
	}

	// Validate the signature is the peer signing this device
	if !b.network.VerifySignature(peer, deviceIntroductionRequestHash(peer, b.network.Address()), sdr.Signature) {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("peer sent a sync device request with a valid secret but invalid signature")
		b.sendDirect(peer, &syncDeviceRequestRejected{})
		return nil, false
	}

	// Look up our user
	profile, exists := b.currentUser()
	if !exists {
		log.Error("cannot accept new sync device when no profile exists")
		b.sendDirect(peer, &syncDeviceRequestRejected{})
		return nil, false
	}
	b.attachDeviceRevocations(&profile)
	b.attachUserUpdates(&profile)

	// Make sure we don't already know this device belongs to another user
	dev, exists := b.getDeviceFromAddress(peer)
	if exists && dev.UserID != profile.ID {
		log.WithFields(log.Fields{
			"peer": peer,
			"user": dev.UserID,
		}).Warn("a peer that is known to belong to another user sent a valid sync device request, rejecting")
		b.sendDirect(peer, &syncDeviceRequestRejected{})
		return nil, false
	}

	if exists {
		// This is already a known sync device.  The device must be requesting to sync again because something went
		// wrong on their end during the process.  That's fine, everything about this device has been validated in
		// the past, so we just send our information over again and drop all delivery records in case they lost data.
		err = b.database.Where("destination = ?", peer).Delete(&deliveryRecord{}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"peer":  peer,
				"error": err.Error(),
			}).Error("error deleting old delivery records for sync device that is re-syncing")
		}

		// TODO: re-send in loop until they make a reference request
		refCount := b.countReferencesForSyncDevice(peer, profile.ID)
		b.sendDirect(peer, &syncDeviceRequestAccepted{
			Profile:        profile,
			Settings:       profile.ProfileSettings,
			References:     refCount > 0,
			ReferenceCount: refCount,
		})
	} else {
		// Enforce device cap
		if len(profile.Devices) >= maximumDevicesPerUser {
			log.WithFields(log.Fields{
				"peer":    peer,
				"devices": len(profile.Devices),
			}).Warn("rejecting sync device request because we already have the maximum number of devices")
			b.sendDirect(peer, &syncDeviceRequestRejected{})
			return nil, false
		}

		// Give the requester a complete record to self-sign. The offer device does not save it until the signed
		// device frame comes back through the normal device handler.
		newDevice := device{
			Nonce:     newNonce(),
			UserID:    b.currentUserID(),
			Address:   peer,
			Network:   b.peerNetwork(peer),
			Timestamp: time.Now().Unix(),
			LastSeen:  time.Now().Unix(),
			Signature: &introductionSignature{
				PreexistingDevice:            b.network.Address(),
				SignatureOfPreexistingDevice: sdr.Signature,
			},
		}
		newDevice.Signature.SignatureOfNewDevice = b.network.Sign(deviceIntroductionHash(newDevice))
		newDevice.ID = newDevice.generateID()
		profile.Devices = append(profile.Devices, newDevice)
		pendingSyncDeviceOffers.expectFrom(syncDeviceCompletionKey(b.network.Address(), peer))

		refCount := b.countReferencesForSyncDevice(peer, profile.ID)
		b.sendDirect(peer, &syncDeviceRequestAccepted{
			Profile:           profile,
			PrivateKEMKey:     profile.PrivateKEMKey,
			PublicKEMKey:      profile.PublicKEMKey,
			PrivateSigningKey: profile.PrivateSigningKey,
			PublicSigningKey:  profile.PublicSigningKey,
			KeyHistory:        b.loadUserKeyHistory(),
			Settings:          profile.ProfileSettings,
			References:        refCount > 0,
			ReferenceCount:    refCount,
		})
	}

	if exists {
		b.sendReferences(peer)
	}

	return nil, false
}

func (b *Bounce) RequestToSync(data string, actionID ID) {
	// Capture the cancel counter synchronously before spawning so a CancelSyncRequest called immediately after
	// RequestToSync returns still cancels this request even before the dial goroutine begins executing.
	syncRequestCancelMutex.Lock()
	cancelled := syncRequestsCancelled
	syncRequestCancelMutex.Unlock()

	b.spawnTrackedAction(actionID, func() error {
		return b.requestToSyncFrom(data, cancelled)
	})
}

func (b *Bounce) requestToSync(data string) error {
	syncRequestCancelMutex.Lock()
	cancelled := syncRequestsCancelled
	syncRequestCancelMutex.Unlock()

	return b.requestToSyncFrom(data, cancelled)
}

func (b *Bounce) requestToSyncFrom(data string, cancelled int) error {
	// Bail out early if cancelled before we even started dialling
	syncRequestCancelMutex.Lock()
	if syncRequestsCancelled != cancelled {
		syncRequestCancelMutex.Unlock()
		return ErrSyncRequestCancelled
	}
	syncRequestCancelMutex.Unlock()

	// Make sure we don't have a profile before trying to become a sync device for another profile
	if _, exists := b.currentUser(); exists {
		return errors.New("profile already exists")
	}

	// Parse the offer, which may have been pasted with surrounding whitespace
	address, secret, err := b.parseSyncString(data)
	if err != nil {
		return err
	}

	// Dial the offer device
	conn, err := b.network.Dial(address)
	if err != nil {
		return errors.New("could not connect to device")
	}
	b.insertConnectionIntoDevicePool(conn)

	// The dial cannot be interrupted, so a request that was cancelled while it ran ends here with nothing sent.  The
	// connection stays in the pool, where the connection of any request goes.
	syncRequestCancelMutex.Lock()
	if syncRequestsCancelled != cancelled {
		syncRequestCancelMutex.Unlock()
		return ErrSyncRequestCancelled
	}

	// Track who we are willing to accept an answer from, and for how long
	pendingSyncRequests.expectFrom(address)
	syncRequestCancelMutex.Unlock()

	// Send our request
	b.sendDirect(address, &syncDeviceRequest{
		Signature: b.network.Sign(deviceIntroductionRequestHash(b.network.Address(), address)),
		Secret:    secret,
	})

	return nil
}

// CancelSyncRequest gives up on the request this device made to become a sync device.  A request that is still
// dialling sends nothing when the dial returns, and the answer to one that was sent is ignored when it arrives.
// Nothing needs undoing on the device that was asked: it saves the new device only once this one has accepted its
// answer, and all it has spent is the secret in its offer, so asking again takes a new offer from it.
//
// It reports whether the request was given up.  False means the answer was accepted first, and this device has the
// profile now: there is nothing left to cancel, and the import that follows is not something to back out of.
func (b *Bounce) CancelSyncRequest() bool {
	syncRequestCancelMutex.Lock()
	defer syncRequestCancelMutex.Unlock()

	if _, exists := b.currentUser(); exists {
		return false
	}
	syncRequestsCancelled++
	pendingSyncRequests.forgetAll()
	return true
}
