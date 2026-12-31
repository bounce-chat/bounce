package chat

import (
	"bytes"
	"crypto/rand"
	"errors"
	"github.com/bounce-chat/bounce/chat/internal/wire"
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
	wire.SignedContentFrame `msgpack:",inline" gorm:"embedded"`
	Target                  ID
	Type                    uint16
	Data                    []byte
	PreviousData            []byte `msgpack:"-"` // Used to store the old name during a name change
	Timestamp               int64
	Seen                    bool `msgpack:"-"`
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
	return beforeCreateSignedContent(uu, "update user")
}

func (uu *updateUser) AfterDelete(tx *gorm.DB) error {
	return afterDeleteFrame(tx, uu.ID, typeUpdateUser, true)
}

func (uu *updateUser) getScope(_ ID) int {
	if uu.Type == updateUserTypeSetEncryptedDeviceName || uu.Type == updateUserTypeReplaceKeys {
		return scopeSync
	}
	return scopeGlobal
}

func (uu *updateUser) getDestination(_ ID) ID { return uu.Target }
func (uu *updateUser) FrameType() uint16      { return typeUpdateUser }
func (uu *updateUser) getAuthor() ID          { return uu.Target }
func (uu *updateUser) getTimestamp() int64    { return uu.Timestamp }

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
		log.WithFields(log.Fields{"peer": peer, "size": len(payload)}).Warn("ignoring update user larger than maximum allowed payload size")
		return nil, false
	}

	b.locks.updateUser.Lock()
	defer b.locks.updateUser.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}
	var uu updateUser
	if err := unmarshalMsgpack(payload, &uu); err != nil {
		log.WithError(err).Error("error unmarshalling update user")
		return nil, false
	}
	if uu.Type == updateUserTypeReplaceKeys && b.wrappedKeySetHasUnsupportedGeneration(uu.Data) {
		log.WithFields(log.Fields{"id": uu.ID, "user_id": uu.Target}).Warn("dropping replace keys update carrying unsupported encapsulation generation without acking")
		return nil, false
	}
	maxPayload := maximumSmallControlFramePayload
	if uu.Type == updateUserTypeAddEncryptedDevice {
		maxPayload = maximumDeviceFramePayload
	}
	if uu.Type != updateUserTypeReplaceKeys && len(payload) > maxPayload {
		log.WithFields(log.Fields{"peer": peer, "type": uu.Type, "size": len(payload)}).Warn("ignoring update user larger than maximum allowed control frame size")
		return nil, false
	}
	uu.Signer = sig.DeviceID

	if !idMatchesContent(&uu) {
		log.WithFields(log.Fields{"peer": peer, "id": uu.GetID(), "content_id": uu.generateID()}).Error("rejecting update user with an ID not generated from its content")
		return nil, false
	}
	signerDevice, found := b.lookupSignerDevice(uu.Signer)
	if !found {
		log.WithField("signer", uu.Signer).Error("signer device not found for update user")
		return nil, false
	}
	if !sig.signedByUser(uu.Target) {
		log.WithFields(log.Fields{"target": uu.Target, "signer": uu.Signer, "peer": peer}).Warn("ignoring update user not signed by the user it targets")
		return nil, false
	}
	if b.dropBlockedAuthor(peer, typeUpdateUser, uu.ID, uu.getAuthor(), false) {
		return nil, false
	}
	if b.rejectRevokedSigner(peer, signerDevice, uu.Timestamp) {
		log.WithFields(log.Fields{"id": uu.ID, "signer": uu.Signer}).Warn("ignoring update user signed by revoked device")
		b.ackNonLocal(peer, typeUpdateUser, uu.ID)
		return nil, false
	}
	if uu.getScope(b.currentUserID()) == scopeSync && uu.Target != b.currentUserID() {
		return nil, false
	}
	if existing, exists := findOne[updateUser](b.database, "id = ?", uu.ID); exists {
		return &existing, false
	}

	if err := uu.validPayload(); err != nil {
		log.WithFields(log.Fields{"error": err.Error(), "user_id": uu.Target}).Error("error validating update user payload")
		return nil, false
	}
	if uu.Type == updateUserTypeAddEncryptedDevice {
		if _, _, _, _, err := b.verifyAddEncryptedDeviceBinding(uu); err != nil {
			log.WithFields(log.Fields{"error": err.Error(), "user_id": uu.Target}).Warn("rejecting add encrypted device update with invalid host binding signature")
			return nil, false
		}
	}

	// If we already hold the maximum history for this (target, type) and this frame is older than the oldest kept entry,
	// ack so peers stop re-offering it and skip storing/replaying.
	if uu.Type != updateUserTypeReplaceKeys {
		var cutoff updateUser
		err := b.database.Select("id", "timestamp").Where("target = ? AND type = ?", uu.Target, uu.Type).
			Order("timestamp DESC, id DESC").Offset(maximumUpdateUserHistoryPerType - 1).Limit(1).Take(&cutoff).Error
		if err == nil {
			if uu.Timestamp < cutoff.Timestamp || (uu.Timestamp == cutoff.Timestamp && bytes.Compare(uu.ID[:], cutoff.ID[:]) < 0) {
				b.ackNonLocal(peer, typeUpdateUser, uu.ID)
				return nil, false
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			mustDB(err, "database error checking update user history cutoff")
		}
	}

	if !catchUp && uu.Target != b.currentUserID() {
		now := time.Now()
		windowCutoff := now.Add(-b.limits.getUpdateUserRateLimitWindow())
		key := updateUserRateKey{receiver: b.localDeviceID, target: uu.Target}
		if b.contacts.updateUserRateTimestamps == nil {
			b.contacts.updateUserRateTimestamps = map[updateUserRateKey][]time.Time{}
		}
		kept := b.contacts.updateUserRateTimestamps[key][:0]
		for _, ts := range b.contacts.updateUserRateTimestamps[key] {
			if ts.After(windowCutoff) {
				kept = append(kept, ts)
			}
		}
		if len(kept) >= b.limits.getUpdateUserRateLimitCount() {
			b.contacts.updateUserRateTimestamps[key] = kept
			log.WithFields(log.Fields{"id": uu.ID, "target": uu.Target, "peer": peer}).Warn("rate limiting live update user from remote user")
			return nil, false
		}
		b.contacts.updateUserRateTimestamps[key] = append(kept, now)
	}

	if err := b.saveAndDisplayUpdateUser(uu, sig); err != nil {
		log.WithFields(log.Fields{"error": err.Error(), "user_id": uu.Target}).Error("error saving and applying update user")
		return nil, false
	}
	if uu.Type == updateUserTypeAddEncryptedDevice || uu.Type == updateUserTypeRemoveEncryptedDevice {
		b.background(b.auditPeers)
	}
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

	_, err = saveWithSignature(b.database, &uu, sig, uu.ID, false, nil)
	mustDB(err, "database error saving update user")

	// Keep per-(target, type) history bounded, except ReplaceKeys which holds our own historical decryption keys.
	if uu.Type != updateUserTypeReplaceKeys {
		var stale []updateUser
		mustDB(b.database.Select("id", "type").Where("target = ? AND type = ?", uu.Target, uu.Type).
			Order("timestamp DESC, id DESC").Offset(maximumUpdateUserHistoryPerType).Limit(maximumUpdateUserHistoryPerType).
			Find(&stale).Error, "database error selecting update users to prune")
		for _, old := range stale {
			mustDB(b.database.Delete(&old).Error, "database error pruning update user")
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
				log.WithError(err).Error("update user contains image with invalid ID")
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
				log.WithField("device_id", devID).Error("refusing to add encrypted device with ID that matches existing regular device")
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
				log.WithField("length", len(uu.Data)).Warn("update user data names no encrypted device to rename")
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
				log.WithError(err).Fatal("database error looking up encrypted device")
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
				log.WithError(err).Error("database error deleting encrypted device")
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
		mustDB(err, "database error getting all encrypted sync devices")
		for _, ed := range allEncryptedSyncDevices {
			desiredDeviceName, ok := encryptedDeviceNames[ed.ID]
			if !ok {
				continue
			}
			if ed.Name != desiredDeviceName {
				err := b.database.Table("encrypted_devices").Where("id = ?", ed.ID).Updates(map[string]interface{}{"name": desiredDeviceName}).Error
				if err != nil {
					log.WithError(err).Error("error renaming encrypted sync device")
					continue
				}

				b.emit(DeviceRenamed{ID: ed.ID, Name: desiredDeviceName})
			}
		}
	}

	privateKEMChanged := false
	keyUpdates := map[string]interface{}{}
	if !bytes.Equal(privateSigning, u.PrivateSigningKey) {
		keyUpdates["private_signing_key"] = privateSigning
	}
	if signingGeneration != u.SigningGeneration || !bytes.Equal(publicSigning, u.PublicSigningKey) {
		keyUpdates["signing_generation"] = signingGeneration
		keyUpdates["public_signing_key"] = publicSigning
	}
	if !bytes.Equal(privateKEM, u.PrivateKEMKey) {
		privateKEMChanged = true
		keyUpdates["private_kem_key"] = privateKEM
	}
	if kemGeneration != u.KEMGeneration || !bytes.Equal(publicKEM, u.PublicKEMKey) {
		keyUpdates["kem_generation"] = kemGeneration
		keyUpdates["public_kem_key"] = publicKEM
	}
	if len(keyUpdates) > 0 {
		err := b.database.Table("users").Where("id = ?", userID).Updates(keyUpdates).Error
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

	return b.applyAndBroadcastUpdateUser(updateUser{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Target: b.currentUserID(),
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

	return b.applyAndBroadcastUpdateUser(updateUser{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Target: b.currentUserID(),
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
	return b.applyAndBroadcastUpdateUser(updateUser{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Target: b.currentUserID(),
		Timestamp: b.nowUnix(),
		Type:      updateUserTypeAddEncryptedDevice,
		Data:      payload,
	})
}

func (b *Bounce) sendUserUpdate(updateType uint16, timestamp int64, data []byte) error {
	return b.applyAndBroadcastUpdateUser(updateUser{
		SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()},
		Target:             b.currentUserID(),
		Timestamp:          timestamp,
		Type:               updateType,
		Data:               data,
	})
}

func (b *Bounce) rollUserKeySet(rollSigning, rollKEM bool, targetSigningGen, targetKEMGen uint32, notifyEncryptedHosts bool) error {
	b.encryptedHost.keyRollMutex.Lock()
	cu, ok := b.currentUser()
	if !ok {
		b.encryptedHost.keyRollMutex.Unlock()
		return errors.New("cannot roll keys without existing current user")
	}
	if rollSigning && !rollKEM && targetSigningGen > 0 && cu.SigningGeneration >= targetSigningGen {
		b.encryptedHost.keyRollMutex.Unlock()
		return nil
	}
	if rollKEM && !rollSigning && (b.deviceIsRevoked() || (targetKEMGen > 0 && cu.KEMGeneration >= targetKEMGen)) {
		b.encryptedHost.keyRollMutex.Unlock()
		return nil
	}

	oldSigningGen, oldSigningKey := cu.SigningGeneration, cu.PrivateSigningKey
	ks := keySet{
		SigningGeneration: cu.SigningGeneration,
		PublicSigningKey:  cu.PublicSigningKey,
		PrivateSigningKey: cu.PrivateSigningKey,
		KEMGeneration:     cu.KEMGeneration,
		PublicKEMKey:      cu.PublicKEMKey,
		PrivateKEMKey:     cu.PrivateKEMKey,
		Kek:               make([]byte, protocolSuite.Symmetric.KeySize()),
	}
	if _, err := rand.Read(ks.Kek); err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		return err
	}

	if rollKEM {
		var err error
		if targetKEMGen > 0 {
			ks.KEMGeneration = targetKEMGen
			ks.PublicKEMKey, ks.PrivateKEMKey, err = generateKEMKeyForGeneration(targetKEMGen)
		} else {
			ks.KEMGeneration, ks.PublicKEMKey, ks.PrivateKEMKey, err = generateKEMKey()
		}
		if err != nil {
			b.encryptedHost.keyRollMutex.Unlock()
			return err
		}
	}
	if rollSigning {
		var err error
		if targetSigningGen > 0 {
			ks.SigningGeneration = targetSigningGen
			ks.PublicSigningKey, ks.PrivateSigningKey, err = generateSigningKeyForGeneration(targetSigningGen)
		} else {
			ks.SigningGeneration, ks.PublicSigningKey, ks.PrivateSigningKey, err = generateSigningKey()
		}
		if err != nil {
			b.encryptedHost.keyRollMutex.Unlock()
			return err
		}
	}

	keySetData, err := b.wrapKeySetForOwnDevices(ks)
	if err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		return err
	}
	var kemPublicPayload []byte
	if rollKEM {
		if kemPublicPayload, err = marshalKEMPublicKeyPayload(ks.KEMGeneration, ks.PublicKEMKey); err != nil {
			b.encryptedHost.keyRollMutex.Unlock()
			return err
		}
	}

	rollTimestamp := b.nextUserKeyUpdateTimestamp()
	b.storeUserKeyHistory(ks)

	if err = b.sendUserUpdate(updateUserTypeReplaceKeys, rollTimestamp, keySetData); err != nil {
		b.encryptedHost.keyRollMutex.Unlock()
		return err
	}
	if rollKEM {
		err = b.sendUserUpdate(updateUserTypeReplaceKEMPublicKey, rollTimestamp, kemPublicPayload)
	}
	b.encryptedHost.keyRollMutex.Unlock()
	if err != nil {
		return err
	}

	if rollKEM {
		b.rotateAllDMKeys()
	}
	if notifyEncryptedHosts {
		for _, ed := range findAll[encryptedDevice](b.database, "user_id = ?", b.currentUserID()) {
			if b.getRemoteDevice(ed.ID).ConnectedSockets() > 0 {
				b.sendChangeManagementKey(ed.ID, oldSigningGen, oldSigningKey, ks.SigningGeneration, ks.PublicSigningKey)
			}
		}
	}
	return nil
}

func (b *Bounce) rollKeys() error {
	return b.rollUserKeySet(true, true, 0, 0, true)
}

func (b *Bounce) nextUserKeyUpdateTimestamp() int64 {
	rollTimestamp := b.nowUnix()
	var latestKeyUpdate updateUser
	err := b.database.Select("timestamp").
		Where("target = ? AND type IN ?", b.currentUserID(), []uint16{updateUserTypeReplaceKeys, updateUserTypeReplaceKEMPublicKey}).
		Order("timestamp DESC").Take(&latestKeyUpdate).Error
	if err == nil && latestKeyUpdate.Timestamp >= rollTimestamp {
		return latestKeyUpdate.Timestamp + 1
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		mustDB(err, "database error looking up latest key update timestamp")
	}
	return rollTimestamp
}

func (b *Bounce) rollManagementKeyTo(targetGen uint32) error {
	return b.rollUserKeySet(true, false, targetGen, 0, false)
}

func (b *Bounce) rollUserKEMKeyTo(targetGen uint32) error {
	return b.rollUserKeySet(false, true, 0, targetGen, false)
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
	mustDB(err, "error marshalling update user")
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

type carriedSignedBlob struct {
	timestamp int64
	id        ID
	sig       *signature
}

func parseCarriedSignedBlobs[T any](b *Bounce, frameType uint16, raw [][]byte, limit int, extract func(T) (ID, int64, bool)) []carriedSignedBlob {
	if len(raw) > limit {
		raw = raw[:limit]
	}
	seenID := make(map[ID]bool, len(raw))
	items := make([]carriedSignedBlob, 0, len(raw))
	for _, rawPayload := range raw {
		sig, err := b.parseSignedFrameBlob(frameType, rawPayload)
		if err != nil || !sig.Verified {
			log.WithError(err).Warn("ignoring carried frame with invalid signature")
			continue
		}
		var frame T
		if err := unmarshalMsgpack(sig.Payload, &frame); err != nil {
			log.WithError(err).Warn("ignoring carried frame that failed to unmarshal")
			continue
		}
		id, ts, ok := extract(frame)
		if !ok || seenID[id] {
			continue
		}
		seenID[id] = true
		items = append(items, carriedSignedBlob{timestamp: ts, id: id, sig: sig})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].timestamp != items[j].timestamp {
			return items[i].timestamp < items[j].timestamp
		}
		return bytes.Compare(items[i].id[:], items[j].id[:]) < 0
	})
	return items
}

// applyCarriedUserUpdates verifies and applies signed KEM public key and encrypted device updates bundled with a
// carried user record.  Must be called after saving the user's carried devices and applying carried revocations,
// and outside b.consensusStore's lock.
func (b *Bounce) applyCarriedUserUpdates(peer ID, u user) {
	if len(u.UserUpdates) == 0 {
		return
	}
	updates := parseCarriedSignedBlobs(b, typeUpdateUser, u.UserUpdates, maximumCarriedUserUpdates, func(uu updateUser) (ID, int64, bool) {
		if uu.Target != u.ID || (uu.Type != updateUserTypeReplaceKEMPublicKey && uu.Type != updateUserTypeAddEncryptedDevice) {
			return NilID, 0, false
		}
		return uu.ID, uu.Timestamp, true
	})

	fromPeer := peer != NilID && peer != b.localDeviceID
	appliedAny := false
	for _, item := range updates {
		br, accepted := b.handleUpdateUser(peer, item.sig.Payload, item.sig, true)
		if accepted {
			appliedAny = true
		}
		if fromPeer && br != nil {
			go b.sendAck(peer, typeUpdateUser, br.GetID())
			b.markDeliveredTo(br, peer)
		}
	}
	if appliedAny {
		b.updateUserState(u.ID)
		b.background(b.refreshMailboxRequests)
	}
}
