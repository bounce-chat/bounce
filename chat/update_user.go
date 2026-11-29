package chat

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const maximumUpdateUserHistoryPerType = 100
const maximumReplaceKeysDataSize = 1024

var (
	updateUserRateLimitCount  = 30
	updateUserRateLimitWindow = time.Minute
)

type updateUserRateKey struct {
	receiver string
	target   ID
}

var updateUserMutex sync.Mutex
var updateUserRateTimestamps = map[updateUserRateKey][]time.Time{}

var updateUserTypeUpdateName = uint16(0)
var updateUserTypeUpdateImage = uint16(1)
var updateUserTypeAddEncryptedDevice = uint16(2)
var updateUserTypeRemoveEncryptedDevice = uint16(3)
var updateUserTypeSetEncryptedDeviceName = uint16(4)
var updateUserTypeReplaceKeys = uint16(5)
var updateUserTypeReplaceECDHPublicKey = uint16(6)

var errUnsupportedUpdateUserType = errors.New("unsupported update user type")
var errInvalidKeyMaterial = errors.New("key material has the wrong size")
var errInvalidAddress = errors.New("address is not a valid onion service id")
var errInvalidEncryptedDeviceSignature = errors.New("invalid encrypted device binding signature")

var onionAddressRegex = regexp.MustCompile(`^[a-z2-7]{56}$`)

type keySet struct {
	PrivateECDSAKey []byte
	PublicECDSAKey  []byte
	PrivateECDHKey  []byte
	PublicECDHKey   []byte
	Kek             []byte
}

type updateUser struct {
	SignedFrame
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
		bytes([]byte(uu.Signer)).
		generate()
}

func (uu *updateUser) BeforeCreate(tx *gorm.DB) error {
	if uu.Signer == "" || !idMatchesContent(uu) {
		return errors.New("update user ID is not generated from its content")
	}
	uu.SavedAt = time.Now().Unix()

	return nil
}

func (uu *updateUser) AfterDelete(tx *gorm.DB) error {
	if uu.ID == NilID {
		return nil
	}
	return tx.Where("frame_id = ? AND frame_type = ?", uu.ID, typeUpdateUser).Delete(&deliveryRecord{}).Error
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
	bytes, err := msgpack.Marshal(signedContainer{
		Payload:   uu.OriginalPayload,
		Signature: uu.Signature,
		Signer:    uu.Signer,
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update user's signed container")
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
		_, err := parseAddEncryptedDevicePayload(uu.Data)
		return err
	case updateUserTypeRemoveEncryptedDevice:
		if !onionAddressRegex.MatchString(string(uu.Data)) {
			return errInvalidAddress
		}
	case updateUserTypeSetEncryptedDeviceName:
		address, name, found := strings.Cut(string(uu.Data), ":")
		if !found || !onionAddressRegex.MatchString(address) {
			return errInvalidAddress
		}
		if !validDeviceName(name) {
			return errInvalidDeviceName
		}
	case updateUserTypeReplaceKeys:
		if len(uu.Data) > maximumReplaceKeysDataSize {
			return errInvalidKeyMaterial
		}
		var ks keySet
		if err := msgpack.Unmarshal(uu.Data, &ks); err != nil {
			return err
		}
		if len(ks.PrivateECDSAKey) != ed25519.PrivateKeySize || len(ks.PublicECDSAKey) != ed25519.PublicKeySize {
			return errInvalidKeyMaterial
		}
		curve := ecdh.X25519()
		if _, err := curve.NewPrivateKey(ks.PrivateECDHKey); err != nil {
			return errInvalidKeyMaterial
		}
		if _, err := curve.NewPublicKey(ks.PublicECDHKey); err != nil {
			return errInvalidKeyMaterial
		}
		if len(ks.Kek) != 0 && len(ks.Kek) != 32 {
			return errInvalidKeyMaterial
		}
	case updateUserTypeReplaceECDHPublicKey:
		if _, err := ecdh.X25519().NewPublicKey(uu.Data); err != nil {
			return errInvalidKeyMaterial
		}
	default:
		return errUnsupportedUpdateUserType
	}

	return nil
}

func (b *Bounce) verifyAddEncryptedDeviceBinding(uu updateUser) (string, error) {
	p, err := parseAddEncryptedDevicePayload(uu.Data)
	if err != nil {
		return "", err
	}
	if !b.network.VerifySignature(p.Address, encryptedDeviceBindingHash(p.Address, uu.Target), p.Signature) {
		return "", errInvalidEncryptedDeviceSignature
	}
	return p.Address, nil
}

func (b *Bounce) handleUpdateUser(peer string, payload []byte, catchUp bool) (broadcastable, bool) {
	if len(payload) > maximumSmallControlFramePayload {
		log.WithFields(log.Fields{
			"peer": peer,
			"size": len(payload),
		}).Warn("ignoring update user larger than maximum allowed payload size")
		return nil, false
	}

	updateUserMutex.Lock()
	defer updateUserMutex.Unlock()

	// Unpack the signed container
	sc, err := b.unpackSignedContainer(typeUpdateUser, payload)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unpacking signed container for update user")
		return nil, false
	}
	var uu updateUser
	err = msgpack.Unmarshal(sc.Payload, &uu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling update user")
		return nil, false
	}
	uu.OriginalPayload = sc.Payload
	uu.Signature = sc.Signature
	uu.Signer = sc.Signer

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
	err = b.database.Select("revoked_at").Where("address = ?", uu.Signer).First(&signerDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"address": uu.Signer,
			}).Error("signer device not found for update user")
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"address": uu.Signer,
				"error":   err.Error(),
			}).Fatal("database error looking up signing device")
		}
	}

	// Make sure this update was signed by the user who it applies to before checking block or revocation status
	if !b.signedByUser(sc, uu.Target) {
		log.WithFields(log.Fields{
			"target": uu.Target,
			"signer": uu.Signer,
			"peer":   peer,
		}).Warn("ignoring update user not signed by the user it targets")
		return nil, false
	}

	// Ignore anything from a blocked user
	if blockedUser(uu.getAuthor()) {
		log.WithFields(log.Fields{
			"id":     uu.ID,
			"author": uu.getAuthor(),
		}).Warn("ignoring update user from blocked user")

		if peerDev, ok := b.getDeviceFromAddress(peer); ok {
			if !blockedUser(peerDev.UserID) {
				go b.sendAck(peer, typeUpdateUser, uu.ID)
			}
		}
		return nil, false
	}

	// Do not allow frames from revoked devices
	if signerDevice.RevokedAt != 0 {
		log.WithFields(log.Fields{
			"id":     uu.ID,
			"signer": uu.Signer,
		}).Warn("ignoring update user signed by revoked device")
		go b.sendAck(peer, typeUpdateUser, uu.ID)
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
	if uu.Type == updateUserTypeAddEncryptedDevice {
		if _, err = b.verifyAddEncryptedDeviceBinding(uu); err != nil {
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
				go b.sendAck(peer, typeUpdateUser, uu.ID)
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
		windowCutoff := now.Add(-updateUserRateLimitWindow)
		key := updateUserRateKey{
			receiver: b.network.Address(),
			target:   uu.Target,
		}
		recent := updateUserRateTimestamps[key]
		kept := recent[:0]
		for _, ts := range recent {
			if ts.After(windowCutoff) {
				kept = append(kept, ts)
			}
		}
		if len(kept) >= updateUserRateLimitCount {
			updateUserRateTimestamps[key] = kept
			log.WithFields(log.Fields{
				"id":     uu.ID,
				"target": uu.Target,
				"peer":   peer,
			}).Warn("rate limiting live update user from remote user")
			return nil, false
		}
		updateUserRateTimestamps[key] = append(kept, now)
	}

	// Save this update, apply the change to the database, and inform the UI
	err = b.saveAndDisplayUpdateUser(uu)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"user_id": uu.Target,
		}).Error("error saving and applying update user")
		return nil, false
	}

	// If we're learning about changes to encrypted devices, audit peers
	if uu.Type == updateUserTypeAddEncryptedDevice || uu.Type == updateUserTypeRemoveEncryptedDevice {
		go b.auditPeers()
	}

	// If we're not in a catchup, set the state now
	if !catchUp {
		b.updateUserState(uu.Target)
	}

	return &uu, true
}

func (b *Bounce) saveAndDisplayUpdateUser(uu updateUser) error {
	// Make sure this update has a valid payload
	err := uu.validPayload()
	if err != nil {
		return err
	}
	if uu.Type == updateUserTypeAddEncryptedDevice {
		if _, err := b.verifyAddEncryptedDeviceBinding(uu); err != nil {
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

	// Save this update
	err = b.database.Create(&uu).Error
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
				b.ui.DeleteItem(old.ID)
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
	case updateUserTypeReplaceECDHPublicKey:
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
	go b.ui.UserNameUpdated(UpdateUserUpdateName{
		ID:        uu.ID,
		User:      uu.Target,
		Name:      string(uu.Data),
		OldName:   string(uu.PreviousData),
		Timestamp: uu.Timestamp,
	})
}

func (b *Bounce) informUIUpdateUserUpdateImage(uu updateUser) {
	go b.ui.UserImageUpdated(UpdateUserUpdateImage{
		ID:        uu.ID,
		User:      uu.Target,
		Timestamp: uu.Timestamp,
	})
}

func (b *Bounce) updateUserState(userID ID) {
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
	encryptedDevices := map[string]bool{}
	encryptedDeviceNames := map[string]string{}
	privateECDSA := u.PrivateECDSAKey
	publicECDSA := u.PublicECDSAKey
	privateECDH := u.PrivateECDHKey
	publicECDH := u.PublicECDHKey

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
			address, err := b.verifyAddEncryptedDeviceBinding(uu)
			if err != nil {
				log.WithFields(log.Fields{
					"error":   err.Error(),
					"user_id": userID,
				}).Error("refusing to add encrypted device with invalid binding signature")
				continue
			}
			_, ok := b.getDeviceFromAddress(address)
			if ok {
				log.WithFields(log.Fields{
					"address": address,
				}).Error("refusing to add encrypted device with address that matches existing regular device")
				continue
			}

			encryptedDeviceCacheMutex.Lock()
			currentUser, ok := encryptedDeviceCache[address]
			if ok && currentUser != userID {
				log.WithFields(log.Fields{
					"address":     address,
					"currentUser": currentUser,
					"newUser":     userID,
				}).Error("refusing to add encrypted device that already belongs to another user")
			} else {
				encryptedDevices[address] = true
				encryptedDeviceCache[address] = userID
				peerIdentitiesChanged()
			}
			encryptedDeviceCacheMutex.Unlock()
		case updateUserTypeRemoveEncryptedDevice:
			address := string(uu.Data)
			delete(encryptedDevices, address)

			encryptedDeviceCacheMutex.Lock()
			currentUser, ok := encryptedDeviceCache[address]
			if ok && currentUser == userID {
				delete(encryptedDeviceCache, address)
			} else if ok {
				log.WithFields(log.Fields{
					"address":      address,
					"currentUser":  currentUser,
					"removingUser": userID,
				}).Error("refusing to remove encrypted device from cache that doesn't belong to user doing the removal")
			}
			encryptedDeviceCacheMutex.Unlock()
		case updateUserTypeSetEncryptedDeviceName:
			// The address ends at the first colon, which is how validPayload reads it, and not at the length our own
			// network's addresses happen to have
			address, name, found := strings.Cut(string(uu.Data), ":")
			if !found {
				log.WithFields(log.Fields{
					"length": len(uu.Data),
				}).Warn("update user data names no encrypted device to rename")
				continue
			}
			encryptedDeviceNames[address] = name
		case updateUserTypeReplaceKeys:
			var ks keySet
			err = msgpack.Unmarshal(uu.Data, &ks)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("invalid key set in update user")
				continue
			}

			publicECDSA = ks.PublicECDSAKey
			privateECDSA = ks.PrivateECDSAKey
			publicECDH = ks.PublicECDHKey
			privateECDH = ks.PrivateECDHKey
		case updateUserTypeReplaceECDHPublicKey:
			publicECDH = uu.Data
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

	encryptedDeviceList := []string{}
	for encryptedDevice, _ := range encryptedDevices {
		encryptedDeviceList = append(encryptedDeviceList, encryptedDevice)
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

	if userID == b.currentUserID() {
		b.createOrDeleteEncryptedSyncDevices(encryptedDeviceList)

		var allEncryptedSyncDevices []encryptedSyncDevice
		err := b.database.Find(&allEncryptedSyncDevices).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error getting all encrypted sync devices")
		}
		for _, esd := range allEncryptedSyncDevices {
			desiredDeviceName, ok := encryptedDeviceNames[esd.Address]
			if !ok {
				continue
			}
			if esd.Name != desiredDeviceName {
				err := b.database.Table("encrypted_sync_devices").Where("id = ?", esd.ID).Updates(map[string]interface{}{"name": desiredDeviceName}).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Error("error renaming encrypted sync device")
					continue
				}

				go b.ui.DeviceRenamed(esd.ID, desiredDeviceName)
			}
		}
	}

	if !bytes.Equal(privateECDSA, u.PrivateECDSAKey) {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"private_ecdsa_key": privateECDSA}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user")
		}
	}

	if !bytes.Equal(publicECDSA, u.PublicECDSAKey) {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"public_ecdsa_key": publicECDSA}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user")
		}
	}

	if !bytes.Equal(privateECDH, u.PrivateECDHKey) {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"private_ecdh_key": privateECDH}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user")
		}
	}

	if !bytes.Equal(publicECDH, u.PublicECDHKey) {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"public_ecdh_key": publicECDH}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user")
		}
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
	go b.ui.SetUserState(updated.exportedUser())
}

func (b *Bounce) createOrDeleteEncryptedSyncDevices(addresses []string) {
	shouldExist := map[string]bool{}
	for _, addr := range addresses {
		shouldExist[addr] = true

		var existingEncryptedSyncDevice encryptedSyncDevice
		err := b.database.Where("address = ?", addr).First(&existingEncryptedSyncDevice).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				esd := encryptedSyncDevice{
					ID:        NewID(),
					Address:   addr,
					Name:      "",
					CreatedAt: time.Now().Unix(),
				}
				err = b.database.Create(&esd).Error
				peerIdentitiesChanged()
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Error("database error creating encrypted sync device")
				} else {
					go b.ui.DeviceAdded(Device{
						ID:        esd.ID,
						Address:   addr,
						CreatedAt: esd.CreatedAt,
						Local:     false,
						Encrypted: true,
						Online:    false,
					})
				}
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error looking up encrypted sync device")
			}
		}
	}

	var allEncryptedSyncDevices []encryptedSyncDevice
	err := b.database.Find(&allEncryptedSyncDevices).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error getting all encrypted sync devices")
	}
	for _, esd := range allEncryptedSyncDevices {
		if _, ok := shouldExist[esd.Address]; !ok {
			err = b.database.Delete(&esd).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("database error deleting encrypted sync device")
			} else {
				go b.ui.DeviceRevoked(esd.ID)
			}
		}
	}
}

func (b *Bounce) UpdateProfileImage(newImage []byte) error {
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
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeUpdateImage,
		Data:      f.ID[:],
	})
}

func (b *Bounce) UpdateProfileName(newName string) error {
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
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeUpdateName,
		Data:      []byte(newName),
	})
}

func (b *Bounce) addEncryptedDevice(address string, signature []byte) error {
	payload, err := msgpack.Marshal(addEncryptedDevicePayload{
		Address:   address,
		Signature: signature,
	})
	if err != nil {
		return err
	}
	return b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeAddEncryptedDevice,
		Data:      payload,
	})
}

func (b *Bounce) rollKeys() error {
	// Cache the current signing key that is about to be replaced
	cu, ok := b.currentUser()
	if !ok {
		return errors.New("cannot roll keys without existing current user")
	}
	oldECDSA := cu.PrivateECDSAKey

	// Generate new user keys
	curve := ecdh.X25519()
	privateECDHKey, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating x25519 private key")
	}
	publicECDHKey := privateECDHKey.PublicKey()
	publicECDSAKey, privateECDSAKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating ECDSA keypair")
	}
	kek := make([]byte, 32)
	rand.Read(kek)

	ks := keySet{
		PublicECDSAKey:  []byte(publicECDSAKey),
		PrivateECDSAKey: privateECDSAKey,
		PublicECDHKey:   publicECDHKey.Bytes(),
		PrivateECDHKey:  privateECDHKey.Bytes(),
		Kek:             kek,
	}
	keySetData, err := msgpack.Marshal(&ks)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to marshal key set")
		return err
	}

	// Apply and broadcast the new keys locally first so our own user record already holds the new ECDH key before
	// we ask online encrypted devices to rotate (and re-challenge us under the new key).
	err = b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeReplaceKeys,
		Data:      keySetData,
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to apply and broadcast new key set")
		return err
	}
	err = b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: time.Now().Unix(),
		Type:      updateUserTypeReplaceECDHPublicKey,
		Data:      publicECDHKey.Bytes(),
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to apply and broadcast new ECDH key")
		return err
	}

	// Update any encrypted devices that are currently online
	var allESDs []encryptedSyncDevice
	err = b.database.Find(&allESDs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading all encrypted sync devices")
	}
	for _, esd := range allESDs {
		rd := b.getRemoteDevice(esd.Address)
		if rd.connectedSockets() > 0 {
			esdks := keySet{
				PublicECDSAKey: ks.PublicECDSAKey,
				PublicECDHKey:  ks.PublicECDHKey,
			}
			esdKeySetData, err := msgpack.Marshal(&esdks)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("failed to marshal key set")
				continue
			}

			edma := encryptedDeviceManagementAction{
				ActionType: actionTypeChangeManagementKey,
				Data:       esdKeySetData,
			}
			encoded, err := msgpack.Marshal(&edma)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error encoding encrypted device management action")
				continue
			}
			signature := ed25519.Sign(oldECDSA, encoded)

			med := manageEncryptedDevice{
				ID:        NewID(),
				Action:    encoded,
				Signature: signature,
			}

			b.sendDirect(esd.Address, &med)
		}
	}

	return nil
}

func (b *Bounce) applyAndBroadcastUpdateUser(uu updateUser) error {
	// Give the update its nonce and derive the ID from content
	if uu.Nonce == noNonce {
		uu.Nonce = newNonce()
	}
	uu.Signer = b.network.Address()
	uu.ID = uu.generateID()

	// Create the signed container for this update
	var err error
	uu.OriginalPayload, err = msgpack.Marshal(&uu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update user")
	}
	sc := b.createSignedContainer(typeUpdateUser, uu.OriginalPayload)
	uu.Signature = sc.Signature
	uu.Signer = sc.Signer

	err = b.saveAndDisplayUpdateUser(uu)
	if err != nil {
		log.WithFields(log.Fields{
			"id":    uu.ID,
			"error": err.Error(),
		}).Error("error applying update user")
		return err
	}

	b.updateUserState(uu.Target)

	b.broadcast(&uu)

	return nil
}
