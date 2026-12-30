package chat

import (
	"bytes"
	"crypto/rand"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/encryption"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const maximumUpdateUserHistoryPerType = 100

var maximumReplaceKeysDataSize = max(2*1024*1024, maximumWrappedKeySetPayloadBytes+defaultMaximumDevicesPerUser*(len(ID{})+kemCiphertextSize+sealedSymmetricKeySize+64))

type updateUserRateKey struct {
	receiver ID
	target   ID
}

var updateUserTypeUpdateName = uint16(0)
var updateUserTypeUpdateImage = uint16(1)
var updateUserTypeAddEncryptedDevice = uint16(2)
var updateUserTypeRemoveEncryptedDevice = uint16(3)
var updateUserTypeSetEncryptedDeviceName = uint16(4)
var updateUserTypeReplaceKeys = uint16(5)
var updateUserTypeReplaceKEMPublicKey = uint16(6)

var errUnsupportedUpdateUserType = errors.New("unsupported update user type")
var errInvalidKeyMaterial = errors.New("key material has the wrong size")
var errInvalidAddress = errors.New("address is not a valid onion service id")
var errInvalidEncryptedDeviceSignature = errors.New("invalid encrypted device binding signature")

var onionAddressRegex = regexp.MustCompile(`^[a-z2-7]{56}$`)

type updateUser struct {
	Signer       ID `msgpack:"-" gorm:"not null"`
	ID           ID `gorm:"primary_key;"`
	Nonce        nonce
	Target       ID
	Type         uint16
	Data         []byte
	PreviousData []byte `msgpack:"-"` // Used to store the old name during a name change
	Timestamp    int64
	SavedAt      int64 `msgpack:"-"`
	Seen         bool  `msgpack:"-"`
}

func (uu *updateUser) getNonce() nonce {
	return uu.Nonce
}

func (uu *updateUser) generateID() ID {
	return newContentHasher(typeUpdateUser, uu.Nonce).
		id(uu.Target).
		int64(uu.Timestamp).
		uint16(uu.Type).
		bytes(uu.Data).
		id(uu.Signer).
		generate()
}

func (uu *updateUser) BeforeCreate(tx *gorm.DB) error {
	if uu.Signer == NilID || !idMatchesContent(uu) {
		return errors.New("update user ID is not generated from its content")
	}
	uu.SavedAt = time.Now().Unix()

	return nil
}

func (uu *updateUser) AfterDelete(tx *gorm.DB) error {
	if uu.ID == NilID {
		return nil
	}
	if err := tx.Where("frame_id = ? AND frame_type = ?", uu.ID, typeUpdateUser).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	return deleteSignature(tx, uu.ID, typeUpdateUser)
}

func (uu *updateUser) getID() ID {
	return uu.ID
}

func (uu *updateUser) getScope(myID ID) int {
	if uu.Type == updateUserTypeSetEncryptedDeviceName || uu.Type == updateUserTypeReplaceKeys {
		return scopeSync
	}

	return scopeGlobal
}

func (uu *updateUser) getDestination(myID ID) ID {
	return uu.Target
}

func (uu *updateUser) getType() uint16 {
	return typeUpdateUser
}

func (uu *updateUser) getPayload() []byte {
	bytes, err := msgpack.Marshal(uu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update user")
	}

	return bytes
}

func (uu *updateUser) getAuthor() ID {
	return uu.Target
}

func (uu *updateUser) getTimestamp() int64 {
	return uu.Timestamp
}

func (uu *updateUser) getSavedAt() int64 {
	return uu.SavedAt
}

func (uu *updateUser) validPayload() error {
	switch uu.Type {
	case updateUserTypeUpdateName:
		if !validUserName(string(uu.Data)) {
			return errInvalidUserName
		}
	case updateUserTypeUpdateImage:
		_, err := IDFromBytes(uu.Data)
		return err
	case updateUserTypeAddEncryptedDevice:
		_, _, err := parseAddEncryptedDevicePayload(uu.Data)
		return err
	case updateUserTypeRemoveEncryptedDevice:
		_, err := IDFromBytes(uu.Data)
		return err
	case updateUserTypeSetEncryptedDeviceName:
		idStr, name, found := strings.Cut(string(uu.Data), ":")
		if !found {
			return errInvalidAddress
		}
		if _, err := ParseID(idStr); err != nil {
			return err
		}
		if !validDeviceName(name) {
			return errInvalidDeviceName
		}
	case updateUserTypeReplaceKeys:
		return validWrappedKeySet(uu.Data)
	case updateUserTypeReplaceKEMPublicKey:
		if _, _, err := parseKEMPublicKeyPayload(uu.Data); err != nil {
			return err
		}
	default:
		return errUnsupportedUpdateUserType
	}

	return nil
}

func (b *Bounce) verifyAddEncryptedDeviceBinding(uu updateUser) (ID, addEncryptedDevicePayload, []carriedListenerUpdate, []listener, error) {
	p, deviceID, err := parseAddEncryptedDevicePayload(uu.Data)
	if err != nil {
		return NilID, addEncryptedDevicePayload{}, nil, nil, err
	}
	if !verifyWithDeviceKey(p.SignatureGeneration, p.PublicSigningKey, encryptedDeviceBindingHash(deviceID, uu.Target), p.Signature, encryptedDeviceBindContext) {
		return NilID, addEncryptedDevicePayload{}, nil, nil, errInvalidEncryptedDeviceSignature
	}
	updates, listeners, err := b.extractVerifiedCarriedListeners(deviceID, p.SignatureGeneration, p.PublicSigningKey, p.CarriedAddListeners)
	if err != nil {
		return NilID, addEncryptedDevicePayload{}, nil, nil, err
	}
	return deviceID, p, updates, listeners, nil
}

func (b *Bounce) handleUpdateUser(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	if len(payload) > maximumUpdateUserFramePayload {
		log.WithFields(log.Fields{
			"peer": peer,
			"size": len(payload),
		}).Warn("ignoring update user larger than maximum allowed payload size")
		return nil, false
	}

	b.locks.updateUser.Lock()
	defer b.locks.updateUser.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}
	var uu updateUser
	err := unmarshalMsgpack(payload, &uu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling update user")
		return nil, false
	}
	maxPayload := maximumSmallControlFramePayload
	if uu.Type == updateUserTypeReplaceKeys && b.wrappedKeySetHasUnsupportedGeneration(uu.Data) {
		log.WithFields(log.Fields{
			"id":      uu.ID,
			"user_id": uu.Target,
		}).Warn("dropping replace keys update carrying unsupported encapsulation generation without acking")
		return nil, false
	}
	if uu.Type == updateUserTypeAddEncryptedDevice {
		maxPayload = maximumDeviceFramePayload
	}
	if uu.Type != updateUserTypeReplaceKeys && len(payload) > maxPayload {
		log.WithFields(log.Fields{
			"peer": peer,
			"type": uu.Type,
			"size": len(payload),
		}).Warn("ignoring update user larger than maximum allowed control frame size")
		return nil, false
	}
	uu.Signer = sig.DeviceID

	// Make sure the ID is generated from the content
	if !idMatchesContent(&uu) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         uu.getID(),
			"content_id": uu.generateID(),
		}).Error("rejecting update user with an ID not generated from its content")
		return nil, false
	}

	// Make sure the signing device is known
	var signerDevice device
	err = b.database.Select("revoked_at").Where("id = ?", uu.Signer).First(&signerDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"signer": uu.Signer,
			}).Error("signer device not found for update user")
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"signer": uu.Signer,
				"error":  err.Error(),
			}).Fatal("database error looking up signing device")
		}
	}

	// Make sure this update was signed by the user who it applies to before checking block or revocation status
	if !sig.signedByUser(uu.Target) {
		log.WithFields(log.Fields{
			"target": uu.Target,
			"signer": uu.Signer,
			"peer":   peer,
		}).Warn("ignoring update user not signed by the user it targets")
		return nil, false
	}

	// Ignore anything from a blocked user
	if b.blockedUser(uu.getAuthor()) {
		log.WithFields(log.Fields{
			"id":     uu.ID,
			"author": uu.getAuthor(),
		}).Warn("ignoring update user from blocked user")

		if peerDev, ok := b.getDeviceByID(peer); ok {
			if !b.blockedUser(peerDev.UserID) {
				go b.sendAck(peer, typeUpdateUser, uu.ID)
			}
		}
		return nil, false
	}

	// Do not allow frames from revoked devices
	if b.rejectRevokedSigner(peer, signerDevice, uu.Timestamp) {
		log.WithFields(log.Fields{
			"id":     uu.ID,
			"signer": uu.Signer,
		}).Warn("ignoring update user signed by revoked device")
		if peer != NilID && peer != b.localDeviceID {
			go b.sendAck(peer, typeUpdateUser, uu.ID)
		}
		return nil, false
	}

	// Sync-scoped user updates (e.g. ReplaceKeys, SetEncryptedDeviceName) only belong to our own user.
	if uu.getScope(b.currentUserID()) == scopeSync && uu.Target != b.currentUserID() {
		log.WithFields(log.Fields{
			"id":     uu.ID,
			"target": uu.Target,
			"type":   uu.Type,
			"peer":   peer,
		}).Warn("ignoring sync-scoped update user for another user")
		return nil, false
	}

	// If we already have this update, we just mark that this peer has it too and return
	var existingUU updateUser
	err = b.database.Where("id = ?", uu.ID).First(&existingUU).Error
	if err == nil {
		return &existingUU, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update user")
	}

	// Validate the payload before checking history bounds or consuming live rate-limit budget.
	if err = uu.validPayload(); err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"user_id": uu.Target,
		}).Error("error validating update user payload")
		return nil, false
	}
	if uu.Type == updateUserTypeReplaceKeys && b.wrappedKeySetHasUnsupportedGeneration(uu.Data) {
		log.WithFields(log.Fields{
			"id":      uu.ID,
			"user_id": uu.Target,
		}).Warn("dropping replace keys update carrying unsupported encapsulation generation without acking")
		return nil, false
	}
	if uu.Type == updateUserTypeAddEncryptedDevice {
		if _, _, _, _, err = b.verifyAddEncryptedDeviceBinding(uu); err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": uu.Target,
			}).Warn("rejecting add encrypted device update with invalid host binding signature")
			return nil, false
		}
	}

	// If we already hold the maximum history for this (target, type) and this frame is older than the oldest
	// kept entry, it would be pruned immediately.  Ack so peers stop re-offering it and skip storing/replaying.
	if uu.Type != updateUserTypeReplaceKeys {
		var cutoff updateUser
		err = b.database.
			Select("id", "timestamp").
			Where("target = ? AND type = ?", uu.Target, uu.Type).
			Order("timestamp DESC, id DESC").
			Offset(maximumUpdateUserHistoryPerType - 1).
			Limit(1).
			Take(&cutoff).Error
		if err == nil {
			if uu.Timestamp < cutoff.Timestamp || (uu.Timestamp == cutoff.Timestamp && bytes.Compare(uu.ID[:], cutoff.ID[:]) < 0) {
				if peer != NilID && peer != b.localDeviceID {
					go b.sendAck(peer, typeUpdateUser, uu.ID)
				}
				return nil, false
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error checking update user history cutoff")
		}
	}

	// Rate-limit live remote updates per user to prevent CPU/UI/gossip floods, while leaving catch-ups
	// unthrottled so offline devices can churn through legitimate historical updates quickly.
	if !catchUp && uu.Target != b.currentUserID() {
		now := time.Now()
		windowCutoff := now.Add(-b.limits.getUpdateUserRateLimitWindow())
		key := updateUserRateKey{
			receiver: b.localDeviceID,
			target:   uu.Target,
		}
		if b.contacts.updateUserRateTimestamps == nil {
			b.contacts.updateUserRateTimestamps = map[updateUserRateKey][]time.Time{}
		}
		recent := b.contacts.updateUserRateTimestamps[key]
		kept := recent[:0]
		for _, ts := range recent {
			if ts.After(windowCutoff) {
				kept = append(kept, ts)
			}
		}
		if len(kept) >= b.limits.getUpdateUserRateLimitCount() {
			b.contacts.updateUserRateTimestamps[key] = kept
			log.WithFields(log.Fields{
				"id":     uu.ID,
				"target": uu.Target,
				"peer":   peer,
			}).Warn("rate limiting live update user from remote user")
			return nil, false
		}
		b.contacts.updateUserRateTimestamps[key] = append(kept, now)
	}

	// Save this update, apply the change to the database, and inform the UI
	err = b.saveAndDisplayUpdateUser(uu, sig)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"user_id": uu.Target,
		}).Error("error saving and applying update user")
		return nil, false
	}

	// If we're learning about changes to encrypted devices, audit peers
	if uu.Type == updateUserTypeAddEncryptedDevice || uu.Type == updateUserTypeRemoveEncryptedDevice {
		b.background(b.auditPeers)
	}

	// If we're not in a catchup, set the state now
	if !catchUp {
		b.updateUserStateLocked(uu.Target)
	}

	return &uu, true
}

func (b *Bounce) saveAndDisplayUpdateUser(uu updateUser, sig *signature) error {
	// Make sure this update has a valid payload
	err := uu.validPayload()
	if err != nil {
		return err
	}
	if uu.Type == updateUserTypeReplaceKeys && b.wrappedKeySetHasUnsupportedGeneration(uu.Data) {
		return errUnsupportedEncapsulationGeneration
	}
	if uu.Type == updateUserTypeAddEncryptedDevice {
		if _, _, _, _, err := b.verifyAddEncryptedDeviceBinding(uu); err != nil {
			return err
		}
	}

	// Store the last used name on the update if this update changes the name
	if uu.Type == updateUserTypeUpdateName {
		oldName, err := b.previousName(uu)
		if err != nil {
			return err
		}
		uu.PreviousData = []byte(oldName)
	}

	// Save this update and its signature atomically
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&uu).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, uu.ID)
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving update user")
	}

	// Keep per-(target, type) history bounded, except ReplaceKeys which holds our own historical decryption keys.
	if uu.Type != updateUserTypeReplaceKeys {
		var stale []updateUser
		err = b.database.
			Select("id", "type").
			Where("target = ? AND type = ?", uu.Target, uu.Type).
			Order("timestamp DESC, id DESC").
			Offset(maximumUpdateUserHistoryPerType).
			Limit(maximumUpdateUserHistoryPerType).
			Find(&stale).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting update users to prune")
		}
		for _, old := range stale {
			err = b.database.Delete(&old).Error
			if err != nil {
				log.WithFields(log.Fields{
					"id":    old.ID,
					"error": err.Error(),
				}).Fatal("database error pruning update user")
			}
			if old.Type == updateUserTypeUpdateName || old.Type == updateUserTypeUpdateImage {
				b.emit(DeleteItem{ID: old.ID})
			}
		}
	}

	// Display this update in the UI history
	switch uu.Type {
	case updateUserTypeUpdateName:
		b.informUIUpdateUserUpdateName(uu)
	case updateUserTypeUpdateImage:
		if imageID, err := IDFromBytes(uu.Data); err == nil {
			b.activateReferencedFile(imageID)
		}
		b.informUIUpdateUserUpdateImage(uu)
	case updateUserTypeAddEncryptedDevice:
		// Encrypted devices do not create status changes
	case updateUserTypeRemoveEncryptedDevice:
		// Encrypted devices do not create status changes
	case updateUserTypeSetEncryptedDeviceName:
		// Setting encrypted device name doesn't create status change
	case updateUserTypeReplaceKeys:
		// Changing keys does not create a status change
	case updateUserTypeReplaceKEMPublicKey:
		// Changing keys does not create a status change
	}

	return nil
}

func (b *Bounce) previousName(uu updateUser) (string, error) {
	// Find the newest update name that isn't this one
	var previousUU updateUser
	err := b.database.Select("data").Where("target = ? AND type = ? AND timestamp < ?", uu.Target, updateUserTypeUpdateName, uu.Timestamp).Order("timestamp desc").Take(&previousUU).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// This user has no earlier name updates, have the current user name be the old name
			var u user
			err = b.database.Select("name").Where("id = ?", uu.Target).Take(&u).Error
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					log.WithFields(log.Fields{
						"user_id": uu.Target,
						"error":   err.Error(),
					}).Error("user not found when attempting to determine previous name for user name change")
					return "", err
				} else {
					log.WithFields(log.Fields{
						"user_id": uu.Target,
						"error":   err.Error(),
					}).Fatal("database error looking up user")
				}
			}
			return u.Name, nil
		} else {
			log.WithFields(log.Fields{
				"user_id": uu.Target,
				"error":   err.Error(),
			}).Fatal("database error looking up update user")
		}
	}

	return string(previousUU.Data), nil
}

func (b *Bounce) informUIUpdateUserUpdateName(uu updateUser) {
	b.emit(UpdateUserUpdateName{
		ID:        uu.ID,
		User:      uu.Target,
		Name:      string(uu.Data),
		OldName:   string(uu.PreviousData),
		Timestamp: uu.Timestamp,
	})
}

func (b *Bounce) informUIUpdateUserUpdateImage(uu updateUser) {
	b.emit(UpdateUserUpdateImage{
		ID:        uu.ID,
		User:      uu.Target,
		Timestamp: uu.Timestamp,
	})
}

func (b *Bounce) updateUserState(userID ID) {
	b.locks.updateUser.Lock()
	defer b.locks.updateUser.Unlock()
	b.updateUserStateLocked(userID)
}

func (b *Bounce) updateUserStateLocked(userID ID) {
	// Get the user and assign default states
	var u user
	err := b.database.Where("id = ?", userID).First(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"user_id": userID,
				"error":   err.Error(),
			}).Error("user not found when updating user state")
			return
		} else {
			log.WithFields(log.Fields{
				"user_id": userID,
				"error":   err.Error(),
			}).Fatal("database error looking up user")
		}
	}
	newName := u.Name
	images := []string{}
	existingImages := u.images()
	if len(existingImages) > 0 {
		images = []string{existingImages[0].String()}
	}
	imageIDs := []ID{}
	if len(images) > 0 {
		imageIDs = []ID{existingImages[0]}
	}
	encryptedDevices := map[ID]bool{}
	encryptedDeviceNames := map[ID]string{}
	signingGeneration := u.SigningGeneration
	privateSigning := u.PrivateSigningKey
	publicSigning := u.PublicSigningKey
	kemGeneration := u.KEMGeneration
	privateKEM := u.PrivateKEMKey
	publicKEM := u.PublicKEMKey

	type verifiedEncryptedDevice struct {
		sigGen          uint32
		pubKey          []byte
		listenerUpdates []carriedListenerUpdate
		listeners       []listener
	}
	encryptedDeviceDetails := map[ID]verifiedEncryptedDevice{}

	// Get all update users for this user
	var uus []updateUser
	err = b.database.Select("id", "target", "type", "data", "signer", "timestamp").Where("target = ?", userID).Order("timestamp asc, id").Find(&uus).Error
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": userID,
			"error":   err.Error(),
		}).Fatal("database error looking up update users")
	}

	// Iterate through them to get the final user state
	for _, uu := range uus {
		if b.deviceWasRevokedAt(uu.Signer, uu.Timestamp) {
			continue
		}

		switch uu.Type {
		case updateUserTypeUpdateName:
			newName = string(uu.Data)
		case updateUserTypeUpdateImage:
			imageID, err := IDFromBytes(uu.Data)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("update user contains image with invalid ID")
			} else {
				images = append(images, imageID.String())
				imageIDs = append(imageIDs, imageID)
			}
		case updateUserTypeAddEncryptedDevice:
			devID, p, listenerUpdates, listeners, err := b.verifyAddEncryptedDeviceBinding(uu)
			if err != nil {
				log.WithFields(log.Fields{
					"error":   err.Error(),
					"user_id": userID,
				}).Error("refusing to add encrypted device with invalid binding signature")
				continue
			}
			_, ok := b.getDeviceByID(devID)
			if ok {
				log.WithFields(log.Fields{
					"device_id": devID,
				}).Error("refusing to add encrypted device with ID that matches existing regular device")
				continue
			}

			b.contacts.encryptedDeviceCacheMutex.Lock()
			currentUser, ok := b.contacts.encryptedDeviceCache[devID]
			conflict := ok && currentUser != userID
			if conflict {
				log.WithFields(log.Fields{
					"device_id":   devID,
					"currentUser": currentUser,
					"newUser":     userID,
				}).Error("refusing to add encrypted device that already belongs to another user")
			} else {
				encryptedDevices[devID] = true
				b.contacts.encryptedDeviceCache[devID] = userID
				b.peerIdentitiesChanged()
			}
			b.contacts.encryptedDeviceCacheMutex.Unlock()

			if !conflict {
				encryptedDeviceDetails[devID] = verifiedEncryptedDevice{
					sigGen:          p.SignatureGeneration,
					pubKey:          p.PublicSigningKey,
					listenerUpdates: listenerUpdates,
					listeners:       listeners,
				}
			}
		case updateUserTypeRemoveEncryptedDevice:
			devID, err := IDFromBytes(uu.Data)
			if err != nil {
				continue
			}
			delete(encryptedDevices, devID)
			delete(encryptedDeviceDetails, devID)

			b.contacts.encryptedDeviceCacheMutex.Lock()
			currentUser, ok := b.contacts.encryptedDeviceCache[devID]
			if ok && currentUser == userID {
				delete(b.contacts.encryptedDeviceCache, devID)
			} else if ok {
				log.WithFields(log.Fields{
					"device_id":    devID,
					"currentUser":  currentUser,
					"removingUser": userID,
				}).Error("refusing to remove encrypted device from cache that doesn't belong to user doing the removal")
			}
			b.contacts.encryptedDeviceCacheMutex.Unlock()
		case updateUserTypeSetEncryptedDeviceName:
			idStr, name, found := strings.Cut(string(uu.Data), ":")
			if !found {
				log.WithFields(log.Fields{
					"length": len(uu.Data),
				}).Warn("update user data names no encrypted device to rename")
				continue
			}
			devID, err := ParseID(idStr)
			if err != nil {
				continue
			}
			encryptedDeviceNames[devID] = name
		case updateUserTypeReplaceKeys:
			ks, ok := b.unwrapKeySet(uu.Data)
			if !ok {
				continue
			}
			b.storeUserKeyHistory(ks)
			signingGeneration = ks.SigningGeneration
			publicSigning = ks.PublicSigningKey
			privateSigning = ks.PrivateSigningKey
			kemGeneration = ks.KEMGeneration
			publicKEM = ks.PublicKEMKey
			privateKEM = ks.PrivateKEMKey
		case updateUserTypeReplaceKEMPublicKey:
			gen, pub, err := parseKEMPublicKeyPayload(uu.Data)
			if err != nil {
				continue
			}
			kemGeneration = gen
			publicKEM = pub
		default:
			log.WithFields(log.Fields{
				"id":      uu.ID,
				"type":    uu.Type,
				"user_id": uu.Target,
			}).Warn("unsupported update user type")
		}
	}

	if u.Name != newName {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"name": newName}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user name")
		}

		u.Name = newName
	}

	newImages := strings.Join(images, ",")
	if u.Images != newImages {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"images": newImages}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user images")
		}

		u.Images = newImages
	}

	encryptedDeviceIDs := make([]ID, 0, len(encryptedDevices))
	for devID := range encryptedDevices {
		encryptedDeviceIDs = append(encryptedDeviceIDs, devID)
	}
	sort.Slice(encryptedDeviceIDs, func(i, j int) bool {
		return bytes.Compare(encryptedDeviceIDs[i][:], encryptedDeviceIDs[j][:]) < 0
	})

	cu, hasProfile := b.currentUser()
	isOwnUser := hasProfile && userID == cu.ID
	shouldExist := make(map[ID]bool, len(encryptedDeviceIDs))
	for _, devID := range encryptedDeviceIDs {
		shouldExist[devID] = true
		details := encryptedDeviceDetails[devID]

		var existing encryptedDevice
		err := b.database.Where("id = ?", devID).First(&existing).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				ed := encryptedDevice{
					ID:                  devID,
					UserID:              userID,
					SignatureGeneration: details.sigGen,
					PublicSigningKey:    details.pubKey,
					Name:                "",
					CreatedAt:           time.Now().Unix(),
				}
				txErr := b.database.Transaction(func(tx *gorm.DB) error {
					if err := tx.Create(&ed).Error; err != nil {
						return err
					}
					return b.persistCarriedListeners(tx, details.listenerUpdates, details.listeners)
				})
				b.peerIdentitiesChanged()
				if txErr != nil {
					log.WithFields(log.Fields{
						"device_id": devID,
						"error":     txErr.Error(),
					}).Error("database error creating encrypted device")
				} else if isOwnUser {
					b.emit(DeviceAdded{Device: Device{
						ID:        ed.ID,
						Listeners: listenersToUI(b.deviceListeners(ed.ID)),
						CreatedAt: ed.CreatedAt,
						Local:     false,
						Encrypted: true,
						Online:    false,
					}})
				}
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up encrypted device")
			}
		} else {
			txErr := b.database.Transaction(func(tx *gorm.DB) error {
				if existing.SignatureGeneration == 0 && len(details.pubKey) > 0 {
					if err := tx.Table("encrypted_devices").Where("id = ?", devID).Updates(map[string]interface{}{
						"signature_generation": details.sigGen,
						"public_signing_key":   details.pubKey,
					}).Error; err != nil {
						return err
					}
				}
				return b.persistCarriedListeners(tx, details.listenerUpdates, details.listeners)
			})
			if txErr != nil {
				log.WithFields(log.Fields{
					"device_id": devID,
					"error":     txErr.Error(),
				}).Fatal("database error updating encrypted device listeners")
			}
		}
	}

	encryptedDeviceList := make([]string, 0, len(encryptedDeviceIDs))
	for _, devID := range encryptedDeviceIDs {
		encryptedDeviceList = append(encryptedDeviceList, devID.String())
	}
	encryptedDeviceField := strings.Join(encryptedDeviceList, ",")
	if u.EncryptedDevices != encryptedDeviceField {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"encrypted_devices": encryptedDeviceField}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user encryptedDevices")
		}

		u.EncryptedDevices = encryptedDeviceField
	}

	var existingEncryptedDevices []encryptedDevice
	if err := b.database.Where("user_id = ?", userID).Find(&existingEncryptedDevices).Error; err != nil {
		log.WithFields(log.Fields{
			"user_id": userID,
			"error":   err.Error(),
		}).Fatal("database error getting encrypted devices for user")
	}
	for _, ed := range existingEncryptedDevices {
		if !shouldExist[ed.ID] {
			if err := b.database.Delete(&ed).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("database error deleting encrypted device")
			} else {
				b.contacts.encryptedDeviceCacheMutex.Lock()
				if owner, ok := b.contacts.encryptedDeviceCache[ed.ID]; ok && owner == userID {
					delete(b.contacts.encryptedDeviceCache, ed.ID)
				}
				b.contacts.encryptedDeviceCacheMutex.Unlock()
				b.peerIdentitiesChanged()
				if isOwnUser {
					b.emit(DeviceRevoked{ID: ed.ID})
				}
			}
		}
	}

	if isOwnUser {
		var allEncryptedSyncDevices []encryptedDevice
		err := b.database.Where("user_id = ?", userID).Find(&allEncryptedSyncDevices).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error getting all encrypted sync devices")
		}
		for _, ed := range allEncryptedSyncDevices {
			desiredDeviceName, ok := encryptedDeviceNames[ed.ID]
			if !ok {
				continue
			}
			if ed.Name != desiredDeviceName {
				err := b.database.Table("encrypted_devices").Where("id = ?", ed.ID).Updates(map[string]interface{}{"name": desiredDeviceName}).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Error("error renaming encrypted sync device")
					continue
				}

				b.emit(DeviceRenamed{ID: ed.ID, Name: desiredDeviceName})
			}
		}
	}

	privateKEMChanged := false
	if !bytes.Equal(privateSigning, u.PrivateSigningKey) {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"private_signing_key": privateSigning}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user")
		}
	}

	if signingGeneration != u.SigningGeneration || !bytes.Equal(publicSigning, u.PublicSigningKey) {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{
			"signing_generation": signingGeneration,
			"public_signing_key": publicSigning,
		}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user")
		}
	}

	if !bytes.Equal(privateKEM, u.PrivateKEMKey) {
		privateKEMChanged = true
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"private_kem_key": privateKEM}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user")
		}
	}

	if kemGeneration != u.KEMGeneration || !bytes.Equal(publicKEM, u.PublicKEMKey) {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{
			"kem_generation": kemGeneration,
			"public_kem_key": publicKEM,
		}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user")
		}
	}

	if privateKEMChanged && userID == b.currentUserID() {
		b.syncDMKeysFromUpdates()
		b.background(b.refreshMailboxRequests)
	}

	// Hand the UI the row as just written
	var updated user
	err = b.database.Where("id = ?", userID).Take(&updated).Error
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": userID,
			"error":   err.Error(),
		}).Fatal("database error reloading user after applying update users")
	}
	b.emit(SetUserState{User: updated.exportedUser()})
}

func (b *Bounce) UpdateProfileImage(newImage []byte, actionID ID) {
	cloned := cloneBytes(newImage)
	b.enqueueTrackedAction(actionID, func() error {
		return b.updateProfileImage(cloned)
	})
}

func (b *Bounce) updateProfileImage(newImage []byte) error {
	currentUser, ok := b.currentUser()
	if !ok {
		return errUserNotFound
	}

	if !validImage(newImage) {
		return errInvalidImage
	}

	f, err := b.embedFile(newImage, scopeGlobal, currentUser.ID, fileTypeUserImage, currentUser.ID)
	if err != nil {
		return err
	}

	return b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: b.nowUnix(),
		Type:      updateUserTypeUpdateImage,
		Data:      f.ID[:],
	})
}

func (b *Bounce) UpdateProfileName(newName string, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.updateProfileName(newName)
	})
}

func (b *Bounce) updateProfileName(newName string) error {
	currentUser, ok := b.currentUser()
	if !ok {
		return errUserNotFound
	}
	if currentUser.Name == newName {
		return nil
	}

	return b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: b.nowUnix(),
		Type:      updateUserTypeUpdateName,
		Data:      []byte(newName),
	})
}

func (b *Bounce) addEncryptedDevice(sigGen uint32, publicSigningKey []byte, carriedListeners [][]byte, signature []byte) error {
	payload, err := msgpack.Marshal(addEncryptedDevicePayload{
		SignatureGeneration: sigGen,
		PublicSigningKey:    publicSigningKey,
		CarriedAddListeners: carriedListeners,
		Signature:           signature,
	})
	if err != nil {
		return err
	}
	return b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: b.nowUnix(),
		Type:      updateUserTypeAddEncryptedDevice,
		Data:      payload,
	})
}

func (b *Bounce) rollKeys() error {
	b.encryptedHost.keyRollMutex.Lock()

	// Cache the current signing key that is about to be replaced
	cu, ok := b.currentUser()
	if !ok {
		b.encryptedHost.keyRollMutex.Unlock()
		return errors.New("cannot roll keys without existing current user")
	}
	oldSigningGen := cu.SigningGeneration
	oldSigningKey := cu.PrivateSigningKey

	// Generate new user KEM and signing keys
	kemGen, publicKEMKey, privateKEMKey, err := generateKEMKey()
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating user KEM keypair")
	}
	sigGen, publicSigningKey, privateSigningKey, err := generateSigningKey()
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating user signing keypair")
	}
	kek := make([]byte, protocolSuite.Symmetric.KeySize())
	rand.Read(kek)

	ks := keySet{
		SigningGeneration: sigGen,
		PublicSigningKey:  publicSigningKey,
		PrivateSigningKey: privateSigningKey,
		KEMGeneration:     kemGen,
		PublicKEMKey:      publicKEMKey,
		PrivateKEMKey:     privateKEMKey,
		Kek:               kek,
	}
	keySetData, err := b.wrapKeySetForOwnDevices(ks)
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to wrap key set")
		return err
	}

	// Ensure the rolled key updates sort strictly after any prior key update (including SetProfile's initial key).
	rollTimestamp := b.nextUserKeyUpdateTimestamp()

	b.storeUserKeyHistory(ks)

	// Apply and broadcast the new keys locally first so our own user record already holds the new keys before
	// we ask online encrypted devices to rotate (and re-challenge us under the new key).
	err = b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: rollTimestamp,
		Type:      updateUserTypeReplaceKeys,
		Data:      keySetData,
	})
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to apply and broadcast new key set")
		return err
	}
	kemPublicPayload, err := marshalKEMPublicKeyPayload(kemGen, publicKEMKey)
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to marshal new KEM public key payload")
		return err
	}
	err = b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: rollTimestamp,
		Type:      updateUserTypeReplaceKEMPublicKey,
		Data:      kemPublicPayload,
	})
	b.encryptedHost.keyRollMutex.Unlock()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to apply and broadcast new KEM public key")
		return err
	}

	// Rotate every existing DM mailbox secret under our new user KEM key so a revoked device holding the old
	// user key and old DM secrets cannot read future DM traffic on encrypted devices.
	b.rotateAllDMKeys()

	// Update any encrypted devices that are currently online
	var allEDs []encryptedDevice
	err = b.database.Where("user_id = ?", b.currentUserID()).Find(&allEDs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading all encrypted sync devices")
	}
	for _, ed := range allEDs {
		rd := b.getRemoteDevice(ed.ID)
		if rd.connectedSockets() > 0 {
			b.sendChangeManagementKey(ed.ID, oldSigningGen, oldSigningKey, ks.SigningGeneration, ks.PublicSigningKey)
		}
	}

	return nil
}

func (b *Bounce) nextUserKeyUpdateTimestamp() int64 {
	rollTimestamp := b.nowUnix()
	var latestKeyUpdate updateUser
	err := b.database.
		Select("timestamp").
		Where("target = ? AND type IN ?", b.currentUserID(), []uint16{updateUserTypeReplaceKeys, updateUserTypeReplaceKEMPublicKey}).
		Order("timestamp DESC").
		Take(&latestKeyUpdate).Error
	if err == nil && latestKeyUpdate.Timestamp >= rollTimestamp {
		return latestKeyUpdate.Timestamp + 1
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up latest key update timestamp")
	}
	return rollTimestamp
}

// rollManagementKeyTo upgrades only the user's encrypted-device management signing key to targetGen,
// preserving the user's KEM keys and DM secrets.  It is a no-op if the current user is already at or
// above targetGen.
func (b *Bounce) rollManagementKeyTo(targetGen uint32) error {
	b.encryptedHost.keyRollMutex.Lock()
	defer b.encryptedHost.keyRollMutex.Unlock()

	cu, ok := b.currentUser()
	if !ok {
		return errors.New("cannot upgrade management key without existing current user")
	}
	if cu.SigningGeneration >= targetGen {
		return nil
	}

	publicSigningKey, privateSigningKey, err := generateSigningKeyForGeneration(targetGen)
	if err != nil {
		return err
	}
	kek := make([]byte, protocolSuite.Symmetric.KeySize())
	if _, err := rand.Read(kek); err != nil {
		return err
	}

	ks := keySet{
		SigningGeneration: targetGen,
		PublicSigningKey:  publicSigningKey,
		PrivateSigningKey: privateSigningKey,
		KEMGeneration:     cu.KEMGeneration,
		PublicKEMKey:      cu.PublicKEMKey,
		PrivateKEMKey:     cu.PrivateKEMKey,
		Kek:               kek,
	}
	keySetData, err := b.wrapKeySetForOwnDevices(ks)
	if err != nil {
		return err
	}

	rollTimestamp := b.nextUserKeyUpdateTimestamp()
	b.storeUserKeyHistory(ks)

	return b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: rollTimestamp,
		Type:      updateUserTypeReplaceKeys,
		Data:      keySetData,
	})
}

// rollUserKEMKeyTo upgrades only the user's KEM keypair to targetGen, preserving the encrypted-device
// management signing key, and rotates all DM mailbox secrets so future DM traffic is wrapped under the
// new generation.  It is a no-op if the current user is already at or above targetGen.
func (b *Bounce) rollUserKEMKeyTo(targetGen uint32) error {
	b.encryptedHost.keyRollMutex.Lock()

	cu, ok := b.currentUser()
	if !ok {
		b.encryptedHost.keyRollMutex.Unlock()
		return errors.New("cannot upgrade user KEM key without existing current user")
	}
	if b.deviceIsRevoked() || cu.KEMGeneration >= targetGen {
		b.encryptedHost.keyRollMutex.Unlock()
		return nil
	}

	publicKEMKey, privateKEMKey, err := generateKEMKeyForGeneration(targetGen)
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		return err
	}
	kek := make([]byte, protocolSuite.Symmetric.KeySize())
	if _, err := rand.Read(kek); err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		return err
	}

	ks := keySet{
		SigningGeneration: cu.SigningGeneration,
		PublicSigningKey:  cu.PublicSigningKey,
		PrivateSigningKey: cu.PrivateSigningKey,
		KEMGeneration:     targetGen,
		PublicKEMKey:      publicKEMKey,
		PrivateKEMKey:     privateKEMKey,
		Kek:               kek,
	}
	keySetData, err := b.wrapKeySetForOwnDevices(ks)
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		return err
	}

	kemPublicPayload, err := marshalKEMPublicKeyPayload(targetGen, publicKEMKey)
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		return err
	}

	rollTimestamp := b.nextUserKeyUpdateTimestamp()
	b.storeUserKeyHistory(ks)

	err = b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: rollTimestamp,
		Type:      updateUserTypeReplaceKeys,
		Data:      keySetData,
	})
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		return err
	}
	err = b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: rollTimestamp,
		Type:      updateUserTypeReplaceKEMPublicKey,
		Data:      kemPublicPayload,
	})
	b.encryptedHost.keyRollMutex.Unlock()
	if err != nil {
		return err
	}

	b.rotateAllDMKeys()
	return nil
}

// ensureUserKEMGenerationCurrent upgrades our user KEM key on startup when this build supports a
// newer encapsulation generation than the one currently stored on our profile.
func (b *Bounce) ensureUserKEMGenerationCurrent() {
	if b.encrypted || b.deviceIsRevoked() || b.waitingForInitialSyncFrom() != NilID {
		return
	}
	cu, ok := b.currentUser()
	if !ok || cu.KEMGeneration >= encryption.CurrentEncapsulationGeneration {
		return
	}
	if err := b.rollUserKEMKeyTo(encryption.CurrentEncapsulationGeneration); err != nil {
		log.WithFields(log.Fields{
			"current_generation": cu.KEMGeneration,
			"target_generation":  encryption.CurrentEncapsulationGeneration,
			"error":              err.Error(),
		}).Warn("failed to upgrade user KEM key to current generation")
	}
}

func (b *Bounce) applyAndBroadcastUpdateUser(uu updateUser) error {
	// Give the update its nonce and derive the ID from content
	if uu.Nonce == noNonce {
		uu.Nonce = newNonce()
	}
	uu.Signer = b.localDeviceID
	uu.ID = uu.generateID()

	// Sign this update
	wirePayload, err := msgpack.Marshal(&uu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update user")
	}
	sig := b.signFrame(typeUpdateUser, wirePayload)

	b.locks.updateUser.Lock()
	err = b.saveAndDisplayUpdateUser(uu, sig)
	if err != nil {
		b.locks.updateUser.Unlock()
		log.WithFields(log.Fields{
			"id":    uu.ID,
			"error": err.Error(),
		}).Error("error applying update user")
		return err
	}

	b.updateUserStateLocked(uu.Target)
	b.locks.updateUser.Unlock()

	b.broadcast(&uu)

	return nil
}

// attachUserUpdates attaches signed updateUser frames that authenticate u.PublicKEMKey and u.EncryptedDevices
// so recipients never trust unsigned wire fields for KEM keys or encrypted device ownership.
func (b *Bounce) attachUserUpdates(u *user) {
	u.UserUpdates = nil

	var updates []updateUser
	err := b.database.
		Where("target = ? AND type IN ?", u.ID, []uint16{updateUserTypeReplaceKEMPublicKey, updateUserTypeAddEncryptedDevice}).
		Order("timestamp desc, id desc").
		Find(&updates).Error
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": u.ID,
			"error":   err.Error(),
		}).Fatal("database error looking up user updates to attach to user")
	}

	activeEncrypted := map[ID]bool{}
	for _, devID := range u.encryptedDeviceIDs() {
		activeEncrypted[devID] = true
	}

	selected := []updateUser{}
	haveKey := false
	seenEncrypted := map[ID]bool{}
	for _, uu := range updates {
		signerDev, known := b.getDeviceByID(uu.Signer)
		if !known || signerDev.RevokedAt != 0 {
			continue
		}
		switch uu.Type {
		case updateUserTypeReplaceKEMPublicKey:
			if haveKey {
				continue
			}
			gen, pub, err := parseKEMPublicKeyPayload(uu.Data)
			if err != nil {
				continue
			}
			if len(u.PublicKEMKey) > 0 && (gen != u.KEMGeneration || !bytes.Equal(pub, u.PublicKEMKey)) {
				continue
			}
			haveKey = true
			selected = append(selected, uu)
		case updateUserTypeAddEncryptedDevice:
			_, devID, err := parseAddEncryptedDevicePayload(uu.Data)
			if err != nil || !activeEncrypted[devID] || seenEncrypted[devID] {
				continue
			}
			seenEncrypted[devID] = true
			selected = append(selected, uu)
		}
		if len(selected) >= maximumCarriedUserUpdates {
			break
		}
	}

	// Order deterministically so repeated marshals of the same user record produce identical bytes.
	sort.Slice(selected, func(i, j int) bool {
		if selected[i].Timestamp != selected[j].Timestamp {
			return selected[i].Timestamp < selected[j].Timestamp
		}
		return bytes.Compare(selected[i].ID[:], selected[j].ID[:]) < 0
	})

	if len(selected) == 0 {
		return
	}
	attached := make([][]byte, 0, len(selected))
	for i := range selected {
		sig, ok := b.loadSignature(selected[i].ID, typeUpdateUser)
		if !ok {
			continue
		}
		attached = append(attached, marshalSignedFrameBlob(sig))
	}
	u.UserUpdates = attached
}

type carriedUserUpdate struct {
	timestamp int64
	id        ID
	sig       *signature
}

// applyCarriedUserUpdates verifies and applies signed KEM public key and encrypted device updates bundled with a
// carried user record.  Must be called after saving the user's carried devices and applying carried revocations,
// and outside b.consensusStore's lock.
func (b *Bounce) applyCarriedUserUpdates(peer ID, u user) {
	if len(u.UserUpdates) == 0 {
		return
	}

	limit := len(u.UserUpdates)
	if limit > maximumCarriedUserUpdates {
		limit = maximumCarriedUserUpdates
	}

	seenID := make(map[ID]bool, limit)
	updates := make([]carriedUserUpdate, 0, limit)
	for _, rawPayload := range u.UserUpdates[:limit] {
		sig, err := b.parseSignedFrameBlob(typeUpdateUser, rawPayload)
		if err != nil || !sig.Verified {
			log.WithFields(log.Fields{
				"user_id": u.ID,
				"error":   err,
			}).Warn("ignoring carried user update with invalid signature")
			continue
		}
		var uu updateUser
		if err := unmarshalMsgpack(sig.Payload, &uu); err != nil {
			log.WithFields(log.Fields{
				"user_id": u.ID,
				"error":   err.Error(),
			}).Warn("ignoring carried user update that failed to unmarshal")
			continue
		}
		if uu.Target != u.ID || (uu.Type != updateUserTypeReplaceKEMPublicKey && uu.Type != updateUserTypeAddEncryptedDevice) {
			log.WithFields(log.Fields{
				"user_id": u.ID,
				"target":  uu.Target,
				"type":    uu.Type,
			}).Warn("ignoring carried user update that is not an allowed update for this user")
			continue
		}
		if seenID[uu.ID] {
			continue
		}
		seenID[uu.ID] = true
		updates = append(updates, carriedUserUpdate{
			timestamp: uu.Timestamp,
			id:        uu.ID,
			sig:       sig,
		})
	}

	sort.Slice(updates, func(i, j int) bool {
		if updates[i].timestamp != updates[j].timestamp {
			return updates[i].timestamp < updates[j].timestamp
		}
		return bytes.Compare(updates[i].id[:], updates[j].id[:]) < 0
	})

	fromPeer := peer != NilID && peer != b.localDeviceID
	appliedAny := false
	for _, item := range updates {
		br, accepted := b.handleUpdateUser(peer, item.sig.Payload, item.sig, true)
		if accepted {
			appliedAny = true
		}
		if fromPeer && br != nil {
			go b.sendAck(peer, typeUpdateUser, br.getID())
			b.markDeliveredTo(br, peer)
		}
	}
	if appliedAny {
		b.updateUserState(u.ID)
		b.background(b.refreshMailboxRequests)
	}
}
