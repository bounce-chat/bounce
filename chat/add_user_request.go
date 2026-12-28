package chat

import (
	"errors"
	"sync"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

var addUserOfferValidForSeconds = int64(300)

var addUserRequestMutex sync.Mutex

// Add user requests are frames sent by a device that has scanned another device's add user offer.  The
// device sending the request sends that secret that was offered, as well as their marshalled user.
type addUserRequest struct {
	Secret        string
	RequesterUser []byte
}

func (aur *addUserRequest) getType() uint16 {
	return typeAddUserRequest
}

func (aur *addUserRequest) getPayload() []byte {
	bytes, err := msgpack.Marshal(aur)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal add user request")
	}
	return bytes
}

func (b *Bounce) claimAddUserOffer(secret string) (offer addUserOffer, found bool, repeat bool) {
	addUserRequestMutex.Lock()
	defer addUserRequestMutex.Unlock()

	if secretRecentlyUsed("add-user-request" + secret) {
		return offer, true, true
	}

	err := b.database.First(&offer, "secret = ?", secret).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return offer, false, false
		}
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up add user offer by secret")
	}

	markSecretUsed("add-user-request"+secret, time.Duration(addUserOfferValidForSeconds)*time.Second)

	err = b.database.Delete(&offer).Error
	if err != nil {
		log.WithFields(log.Fields{
			"id":    offer.ID,
			"error": err.Error(),
		}).Fatal("database error deleting add user offer after use")
	}
	return offer, true, false
}

func (b *Bounce) handleAddUserRequest(peer string, payload []byte, _ bool) (broadcastable, bool) {
	if len(payload) > maximumAddUserFramePayload {
		log.WithFields(log.Fields{
			"peer": peer,
			"size": len(payload),
		}).Warn("ignoring add user request larger than maximum allowed payload size")
		return nil, false
	}

	// Unmarshal the payload
	var aur addUserRequest
	err := unmarshalMsgpack(payload, &aur)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling add user request")
		return nil, false
	}

	if len(aur.RequesterUser) > maximumAddUserRecordSize {
		log.WithFields(log.Fields{
			"peer":                peer,
			"requester_user_size": len(aur.RequesterUser),
		}).Warn("rejecting add user request with oversized user record")
		return nil, false
	}

	// Consume the offer this secret refers to
	offer, found, repeat := b.claimAddUserOffer(aur.Secret)
	if repeat {
		// Someone is resending a valid secret they used, it's ok to silently ignore
		return nil, false
	}
	if !found {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("peer sent an add user request with an invalid secret")
		b.sendDirect(peer, &addUserRequestRejected{})
		return nil, false
	}

	// Enforce the timestamp on the offer
	if time.Now().Unix() > offer.Timestamp+addUserOfferValidForSeconds {
		b.sendDirect(peer, &addUserRequestRejected{})
		return nil, false
	}

	// Unmarshal the user that is requesting to be our friend
	var requesterUser user
	err = unmarshalMsgpack(aur.RequesterUser, &requesterUser)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling requester user while handling user request")
		b.sendDirect(peer, &addUserRequestRejected{})
		return nil, false
	}

	// Validate user fields and  device group
	if err := validUserRecord(requesterUser); err != nil {
		log.WithFields(log.Fields{
			"peer":    peer,
			"user_id": requesterUser.ID,
			"error":   err.Error(),
		}).Warn("rejecting add user request containing invalid user record")
		b.sendDirect(peer, &addUserRequestRejected{})
		return nil, false
	}
	if !b.hasValidDeviceGroup(requesterUser) {
		log.WithFields(log.Fields{
			"peer":    peer,
			"user_id": requesterUser.ID,
			"name":    requesterUser.Name,
		}).Warn("rejecting friend request from user with invalid device group")
		b.sendDirect(peer, &addUserRequestRejected{})
		return nil, false
	}

	// Make sure that the peer that sent us this is part of the requester user's device group
	peerInDeviceGroup := false
	for _, dev := range requesterUser.Devices {
		if dev.Address == peer {
			peerInDeviceGroup = true
		}
	}
	if !peerInDeviceGroup {
		log.Warn("add user request came from device that is not part of the requester user's device group")
		b.sendDirect(peer, &addUserRequestRejected{})
		return nil, false
	}

	// Make sure that we don't have any of these devices already associated with another user
	for _, dev := range requesterUser.Devices {
		// Addresses cannot collide
		if existingDevice, exists := b.getDeviceFromAddress(dev.Address); exists {
			if existingDevice.UserID != requesterUser.ID {
				log.WithFields(log.Fields{
					"address":       dev.Address,
					"new_user":      requesterUser.ID,
					"existing_user": existingDevice.UserID,
				}).Warn("rejecting add user request with device address collision with separate existing user")
				b.sendDirect(peer, &addUserRequestRejected{})
				return nil, false
			}
		}
		// Primary keys cannot collide
		var existingDevice device
		err = b.database.Where("id = ?", dev.ID).First(&existingDevice).Error
		if err == nil {
			if existingDevice.UserID != requesterUser.ID {
				log.WithFields(log.Fields{
					"id":            dev.ID,
					"new_user":      requesterUser.ID,
					"existing_user": existingDevice.UserID,
				}).Warn("rejecting add user with device ID collision with separate existing user")
				b.sendDirect(peer, &addUserRequestRejected{})
				return nil, false
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up device")
		}
	}

	// Accept the request and send back our user
	offerUser, ok := b.currentUser()
	if !ok {
		log.Error("cannot handle add user request when no profile exists")
		b.sendDirect(peer, &addUserRequestRejected{})
		return nil, false
	}
	b.attachDeviceRevocations(&offerUser)
	b.attachUserUpdates(&offerUser)
	offerBytes, err := msgpack.Marshal(offerUser)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal offer user while handling user request")
	}
	auNonce := newNonce()
	auTimestamp := time.Now().Unix()
	var dmKeyData []byte
	requesterKEMPub := b.extractAuthenticatedKEMPublicKey(requesterUser)
	if validKEMPublicKey(offerUser.PublicKEMKey) && validKEMPublicKey(requesterKEMPub) {
		_, dmKeyData, err = createDMSecretPayload(xor(offerUser.ID, requesterUser.ID), offerUser, user{ID: requesterUser.ID, PublicKEMKey: requesterKEMPub})
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Warn("could not wrap initial DM key for add user")
			dmKeyData = nil
		}
	}
	signatureDigest := addUserSignatureDigest(auNonce, auTimestamp, offerBytes, aur.RequesterUser, b.network.Address(), peer, dmKeyData)
	b.sendDirect(peer, &addUserRequestAccepted{
		Nonce:          auNonce,
		Timestamp:      auTimestamp,
		OfferUser:      offerBytes,
		OfferSignature: b.network.Sign(signatureDigest),
		DMKeyData:      dmKeyData,
	})

	return nil, false
}

func (b *Bounce) RequestToAddUser(offer string, actionID ID) {
	b.spawnTrackedAction(actionID, func() error {
		return b.requestToAddUser(offer)
	})
}

func (b *Bounce) requestToAddUser(offer string) error {
	// Parse the offer, which may have been pasted with surrounding whitespace
	address, secret, err := b.parseSyncString(offer)
	if err != nil {
		return err
	}

	// Dial the offer device
	conn, err := b.network.Dial(address)
	if err != nil {
		return errors.New("could not connect to device")
	}
	if err := b.insertConnectionIntoDevicePool(conn); err != nil {
		if errors.Is(err, ErrIncompatibleProtocol) {
			return ErrIncompatibleProtocol
		}
		return errors.New("could not connect to device")
	}

	// Get our user and marshal it
	requesterUser, ok := b.currentUser()
	if !ok {
		err := errors.New("cannot add friends when no profile exists")
		log.Error(err.Error())
		return err
	}
	b.attachDeviceRevocations(&requesterUser)
	b.attachUserUpdates(&requesterUser)
	requesterBytes, err := msgpack.Marshal(requesterUser)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal requester user while adding friend")
	}

	// Record the request
	pendingAddUserRequests.expectFrom(address)

	// Send the request to the offer device
	b.sendDirect(address, &addUserRequest{
		Secret:        secret,
		RequesterUser: requesterBytes,
	})

	return nil
}
