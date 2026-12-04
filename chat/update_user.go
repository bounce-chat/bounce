package chat

import (
	"bytes"
	"crypto/rand"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"github.com/zeebo/blake3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const maximumUpdateUserHistoryPerType = 100
const maximumReplaceKeysDataSize = 2 * 1024 * 1024

const replaceKeysWrapInfo = "bounce-replace-keys-wrap"
const replaceKeysPayloadDomain = "bounce-replace-keys-payload"
const replaceKeysDEKDomain = "bounce-replace-keys-dek"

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
var updateUserTypeReplaceKEMPublicKey = uint16(6)

var errUnsupportedUpdateUserType = errors.New("unsupported update user type")
var errInvalidKeyMaterial = errors.New("key material has the wrong size")
var errInvalidAddress = errors.New("address is not a valid onion service id")
var errInvalidEncryptedDeviceSignature = errors.New("invalid encrypted device binding signature")

var onionAddressRegex = regexp.MustCompile(`^[a-z2-7]{56}$`)

type keySet struct {
	PrivateSigningKey []byte
	PublicSigningKey  []byte
	PrivateKEMKey     []byte
	PublicKEMKey      []byte
	Kek               []byte
}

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

type deviceKeyWrap struct {
	DeviceID      ID
	KEMCiphertext []byte
	Ciphertext    []byte
}

type wrappedKeySet struct {
	Payload []byte
	Wraps   []deviceKeyWrap
}

func validKeySet(ks keySet) bool {
	if !validSigningPrivateKey(ks.PrivateSigningKey) || !validSigningPublicKey(ks.PublicSigningKey) {
		return false
	}
	if !validKEMPrivateKey(ks.PrivateKEMKey) || !validKEMPublicKey(ks.PublicKEMKey) {
		return false
	}
	if len(ks.Kek) != 0 && len(ks.Kek) != 32 {
		return false
	}
	return true
}

func validWrappedKeySet(data []byte) error {
	if len(data) == 0 || len(data) > maximumReplaceKeysDataSize {
		return errInvalidKeyMaterial
	}
	var wks wrappedKeySet
	if err := unmarshalMsgpack(data, &wks); err != nil {
		return err
	}
	if len(wks.Payload) == 0 || len(wks.Payload) > 16*1024 {
		return errInvalidKeyMaterial
	}
	if len(wks.Wraps) == 0 || len(wks.Wraps) > maximumDevicesPerUser {
		return errInvalidKeyMaterial
	}
	for _, w := range wks.Wraps {
		if w.DeviceID == NilID || len(w.KEMCiphertext) != kemCiphertextSize || len(w.Ciphertext) == 0 || len(w.Ciphertext) > 128 {
			return errInvalidKeyMaterial
		}
	}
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

func (b *Bounce) wrapKeySetForOwnDevices(ks keySet) ([]byte, error) {
	plaintext, err := msgpack.Marshal(&ks)
	if err != nil {
		return nil, err
	}
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}
	payloadGCM, err := newGCM(dek)
	if err != nil {
		return nil, err
	}
	payloadCT := payloadGCM.Seal(nil, []byte{}, plaintext, []byte(replaceKeysPayloadDomain))

	var devices []device
	err = b.database.Where("user_id = ? AND revoked_at = 0", b.currentUserID()).Find(&devices).Error
	if err != nil {
		return nil, err
	}
	wraps := make([]deviceKeyWrap, 0, len(devices))
	for _, d := range devices {
		if !validKEMPublicKey(d.KEMPublicKey) {
			continue
		}
		aad := append([]byte(replaceKeysDEKDomain), d.ID[:]...)
		kemCT, ct, err := kemSeal(d.KEMPublicKey, dek, aad, replaceKeysWrapInfo)
		if err != nil {
			continue
		}
		wraps = append(wraps, deviceKeyWrap{
			DeviceID:      d.ID,
			KEMCiphertext: kemCT,
			Ciphertext:    ct,
		})
	}
	if len(wraps) == 0 {
		return nil, errInvalidKeyMaterial
	}
	return msgpack.Marshal(wrappedKeySet{
		Payload: payloadCT,
		Wraps:   wraps,
	})
}

func unwrapKeySetForDevice(data []byte, deviceID ID, devicePrivateKEMKey []byte) (keySet, bool) {
	if deviceID == NilID || !validKEMPrivateKey(devicePrivateKEMKey) {
		return keySet{}, false
	}
	var wks wrappedKeySet
	if err := unmarshalMsgpack(data, &wks); err != nil {
		return keySet{}, false
	}
	var mine *deviceKeyWrap
	for i := range wks.Wraps {
		if wks.Wraps[i].DeviceID == deviceID {
			mine = &wks.Wraps[i]
			break
		}
	}
	if mine == nil {
		return keySet{}, false
	}
	aad := append([]byte(replaceKeysDEKDomain), deviceID[:]...)
	dek, ok := kemOpen(devicePrivateKEMKey, mine.KEMCiphertext, mine.Ciphertext, aad, replaceKeysWrapInfo)
	if !ok || len(dek) != 32 {
		return keySet{}, false
	}
	payloadGCM, err := newGCM(dek)
	if err != nil {
		return keySet{}, false
	}
	plaintext, err := payloadGCM.Open(nil, []byte{}, wks.Payload, []byte(replaceKeysPayloadDomain))
	if err != nil {
		return keySet{}, false
	}
	var ks keySet
	if err := unmarshalMsgpack(plaintext, &ks); err != nil || !validKeySet(ks) {
		return keySet{}, false
	}
	return ks, true
}

func (b *Bounce) unwrapKeySet(data []byte) (keySet, bool) {
	myDevice, ok := b.getDeviceFromAddress(b.network.Address())
	if !ok {
		return keySet{}, false
	}
	return unwrapKeySetForDevice(data, myDevice.ID, myDevice.KEMPrivateKey)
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
		return validWrappedKeySet(uu.Data)
	case updateUserTypeReplaceKEMPublicKey:
		if !validKEMPublicKey(uu.Data) {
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
	if len(payload) > maximumUpdateUserFramePayload {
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
	err = unmarshalMsgpack(sc.Payload, &uu)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling update user")
		return nil, false
	}
	if uu.Type != updateUserTypeReplaceKeys && len(payload) > maximumSmallControlFramePayload {
		log.WithFields(log.Fields{
			"peer": peer,
			"type": uu.Type,
			"size": len(payload),
		}).Warn("ignoring update user larger than maximum allowed control frame size")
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
		if peer != "" && peer != b.network.Address() {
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
				if peer != "" && peer != b.network.Address() {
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
	privateSigning := u.PrivateSigningKey
	publicSigning := u.PublicSigningKey
	privateKEM := u.PrivateKEMKey
	publicKEM := u.PublicKEMKey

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
			ks, ok := b.unwrapKeySet(uu.Data)
			if !ok {
				continue
			}
			b.storeUserKeyHistory(ks)
			publicSigning = ks.PublicSigningKey
			privateSigning = ks.PrivateSigningKey
			publicKEM = ks.PublicKEMKey
			privateKEM = ks.PrivateKEMKey
		case updateUserTypeReplaceKEMPublicKey:
			publicKEM = uu.Data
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

				b.emit(DeviceRenamed{ID: esd.ID, Name: desiredDeviceName})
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

	if !bytes.Equal(publicSigning, u.PublicSigningKey) {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"public_signing_key": publicSigning}).Error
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

	if !bytes.Equal(publicKEM, u.PublicKEMKey) {
		err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"public_kem_key": publicKEM}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error updating user")
		}
	}

	if privateKEMChanged && userID == b.currentUserID() {
		b.syncDMKeysFromUpdates()
		go b.refreshMailboxRequests()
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
					b.emit(DeviceAdded{Device: Device{
						ID:        esd.ID,
						Address:   addr,
						CreatedAt: esd.CreatedAt,
						Local:     false,
						Encrypted: true,
						Online:    false,
					}})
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
				b.emit(DeviceRevoked{ID: esd.ID})
			}
		}
	}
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
		Timestamp: nowUnix(),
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
		Timestamp: nowUnix(),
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
		Timestamp: nowUnix(),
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
	oldSigningKey := cu.PrivateSigningKey

	// Generate new user ML-KEM-1024 and ML-DSA-87 keys
	publicKEMKey, privateKEMKey, err := generateKEMKey()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating user ML-KEM keypair")
	}
	publicSigningKey, privateSigningKey, err := generateSigningKey()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating user ML-DSA keypair")
	}
	kek := make([]byte, 32)
	rand.Read(kek)

	ks := keySet{
		PublicSigningKey:  publicSigningKey,
		PrivateSigningKey: privateSigningKey,
		PublicKEMKey:      publicKEMKey,
		PrivateKEMKey:     privateKEMKey,
		Kek:               kek,
	}
	keySetData, err := b.wrapKeySetForOwnDevices(ks)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to wrap key set")
		return err
	}

	// Ensure the rolled key updates sort strictly after any prior key update (including SetProfile's initial key).
	rollTimestamp := nowUnix()
	var latestKeyUpdate updateUser
	err = b.database.
		Select("timestamp").
		Where("target = ? AND type IN ?", b.currentUserID(), []uint16{updateUserTypeReplaceKeys, updateUserTypeReplaceKEMPublicKey}).
		Order("timestamp DESC").
		Take(&latestKeyUpdate).Error
	if err == nil && latestKeyUpdate.Timestamp >= rollTimestamp {
		rollTimestamp = latestKeyUpdate.Timestamp + 1
	} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up latest key update timestamp")
	}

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
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to apply and broadcast new key set")
		return err
	}
	err = b.applyAndBroadcastUpdateUser(updateUser{
		Nonce:     newNonce(),
		Target:    b.currentUserID(),
		Timestamp: rollTimestamp,
		Type:      updateUserTypeReplaceKEMPublicKey,
		Data:      publicKEMKey,
	})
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
				PublicSigningKey: ks.PublicSigningKey,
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
			signature, err := signWithSigningKey(oldSigningKey, encoded, manageEncryptedDeviceContext)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error signing encrypted device management action")
				continue
			}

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

	activeEncrypted := map[string]bool{}
	if len(u.EncryptedDevices) > 0 {
		for _, addr := range strings.Split(u.EncryptedDevices, ",") {
			if addr != "" {
				activeEncrypted[addr] = true
			}
		}
	}

	selected := []updateUser{}
	haveKey := false
	seenEncrypted := map[string]bool{}
	for _, uu := range updates {
		signerDev, known := b.getDeviceFromAddress(uu.Signer)
		if !known || signerDev.RevokedAt != 0 {
			continue
		}
		switch uu.Type {
		case updateUserTypeReplaceKEMPublicKey:
			if haveKey {
				continue
			}
			if len(u.PublicKEMKey) > 0 && !bytes.Equal(uu.Data, u.PublicKEMKey) {
				continue
			}
			haveKey = true
			selected = append(selected, uu)
		case updateUserTypeAddEncryptedDevice:
			p, err := parseAddEncryptedDevicePayload(uu.Data)
			if err != nil || !activeEncrypted[p.Address] || seenEncrypted[p.Address] {
				continue
			}
			seenEncrypted[p.Address] = true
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
		attached = append(attached, selected[i].getPayload())
	}
	u.UserUpdates = attached
}

type carriedUserUpdate struct {
	timestamp int64
	id        ID
	payload   []byte
}

// applyCarriedUserUpdates verifies and applies signed KEM public key and encrypted device updates bundled with a
// carried user record.  Must be called after saving the user's carried devices and applying carried revocations,
// and outside b.consensusStore's lock.
func (b *Bounce) applyCarriedUserUpdates(peer string, u user) {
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
		sc, err := b.unpackSignedContainer(typeUpdateUser, rawPayload)
		if err != nil {
			log.WithFields(log.Fields{
				"user_id": u.ID,
				"error":   err.Error(),
			}).Warn("ignoring carried user update with invalid signed container")
			continue
		}
		var uu updateUser
		if err := unmarshalMsgpack(sc.Payload, &uu); err != nil {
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
			payload:   rawPayload,
		})
	}

	sort.Slice(updates, func(i, j int) bool {
		if updates[i].timestamp != updates[j].timestamp {
			return updates[i].timestamp < updates[j].timestamp
		}
		return bytes.Compare(updates[i].id[:], updates[j].id[:]) < 0
	})

	fromPeer := peer != "" && peer != b.network.Address()
	appliedAny := false
	for _, item := range updates {
		br, accepted := b.handleUpdateUser(peer, item.payload, true)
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
		go b.refreshMailboxRequests()
	}
}
