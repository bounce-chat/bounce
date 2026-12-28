package chat

import (
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"github.com/zeebo/blake3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var handleDevicesMutex sync.Mutex

// A device represents an instance of Bounce, identified across overlay networks by its ML-DSA-87 signing key.
type device struct {
	ID                  ID `gorm:"primary_key;"`
	Nonce               nonce
	Name                string `msgpack:"-"`
	UserID              ID
	SignatureGeneration uint32
	PublicSigningKey    []byte
	PrivateSigningKey   []byte     `msgpack:"-"`
	Listeners           []listener `msgpack:"-" gorm:"foreignKey:DeviceID"`
	CarriedAddListeners [][]byte   `gorm:"-"`
	Timestamp           int64
	SavedAt             int64  `msgpack:"-"`
	LastSeen            int64  `msgpack:"-"`
	RevokedAt           int64  `msgpack:"-"`
	KEMPublicKey        []byte `msgpack:"-"`
	KEMPrivateKey       []byte `msgpack:"-"`
	Signature           *introductionSignature
	SelfSignature       []byte
}

func (d *device) getNonce() nonce {
	return d.Nonce
}

// A device's ID is derived directly from its SignatureGeneration and PublicSigningKey so every peer's
// identity is self-verifying from the bidirectional device handshake alone.  Integrity of the rest of the
// device record (Nonce, UserID, Timestamp, Signature) is guaranteed by SelfSignature.
func (d *device) generateID() ID {
	return deviceIDFromSigningKey(d.SignatureGeneration, d.PublicSigningKey)
}

func deviceSelfSignatureDigest(d device) []byte {
	hasher := blake3.New()
	hasher.Write([]byte(deviceSelfSignatureDomain))
	hasher.Write(d.ID[:])
	hasher.Write(d.Nonce[:])
	hasher.Write(d.UserID[:])
	hasher.Write(binary.BigEndian.AppendUint32(nil, d.SignatureGeneration))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(d.PublicSigningKey))))
	hasher.Write(d.PublicSigningKey)
	hasher.Write(binary.BigEndian.AppendUint64(nil, uint64(d.Timestamp)))
	if d.Signature == nil {
		hasher.Write([]byte{0})
	} else {
		hasher.Write([]byte{1})
		hasher.Write(d.Signature.PreexistingDevice[:])
		hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(d.Signature.SignatureOfNewDevice))))
		hasher.Write(d.Signature.SignatureOfNewDevice)
		hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(d.Signature.SignatureOfPreexistingDevice))))
		hasher.Write(d.Signature.SignatureOfPreexistingDevice)
	}
	return hasher.Sum(nil)
}

func (b *Bounce) signDevice(d *device) {
	d.SelfSignature = b.signAsLocalDevice(deviceSelfSignatureDigest(*d), deviceSelfSignatureContext)
}

func (b *Bounce) hasValidSelfSignature(d device) bool {
	if !validDeviceSigningPublicKey(d.SignatureGeneration, d.PublicSigningKey) {
		return false
	}
	if d.ID != deviceIDFromSigningKey(d.SignatureGeneration, d.PublicSigningKey) {
		return false
	}
	return verifyWithDeviceKey(d.SignatureGeneration, d.PublicSigningKey, deviceSelfSignatureDigest(d), d.SelfSignature, deviceSelfSignatureContext)
}

func (d *device) BeforeCreate(tx *gorm.DB) error {
	if !validDeviceSigningPublicKey(d.SignatureGeneration, d.PublicSigningKey) {
		return errInvalidDeviceSigningKey
	}
	if !idMatchesContent(d) {
		return errors.New("device ID is not generated from its signing key")
	}
	if len(d.SelfSignature) == 0 {
		return errors.New("device self-signature is missing")
	}
	if len(d.Listeners) == 0 {
		var existingCount int64
		if err := tx.Model(&listener{}).Where("device_id = ?", d.ID).Count(&existingCount).Error; err != nil {
			return err
		}
		if existingCount == 0 {
			return errDeviceHasNoValidListeners
		}
	}
	if d.Signature != nil {
		d.Signature.ID = d.ID
		d.Signature.DeviceID = d.ID
	}
	d.RevokedAt = 0 // Revoked status can only be set by signed updates
	d.SavedAt = time.Now().Unix()
	return nil
}

// AfterCreate evicts this device's ID from the encrypted device cache and from any user's list of encrypted
// devices.  A device row only exists once its self-signature and any required introduction have verified, so
// when a verified device and an encrypted-device claim disagree, the verified device wins.
func (d *device) AfterCreate(tx *gorm.DB) error {
	peerIdentitiesChanged()
	encryptedDeviceCacheMutex.Lock()
	claimedBy, squatted := encryptedDeviceCache[d.ID]
	if squatted {
		delete(encryptedDeviceCache, d.ID)
	}
	encryptedDeviceCacheMutex.Unlock()
	if squatted {
		log.WithFields(log.Fields{
			"device":     d.ID,
			"claimed_by": claimedBy,
		}).Warn("evicting encrypted device claim for a device ID that is now a verified device")
	}

	_ = tx.Where("id = ?", d.ID).Delete(&encryptedDeviceRecord{}).Error

	deviceIDStr := d.ID.String()
	var claimants []user
	err := tx.Model(&user{}).Select("id", "encrypted_devices").Where("encrypted_devices LIKE ?", "%"+deviceIDStr+"%").Find(&claimants).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error":  err.Error(),
			"device": d.ID,
		}).Error("error looking up users claiming a device ID as an encrypted device")
		return nil
	}
	for _, claimant := range claimants {
		kept := []string{}
		for _, idStr := range strings.Split(claimant.EncryptedDevices, ",") {
			if idStr != "" && idStr != deviceIDStr {
				kept = append(kept, idStr)
			}
		}
		err := tx.Table("users").Where("id = ?", claimant.ID).Update("encrypted_devices", strings.Join(kept, ",")).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error":  err.Error(),
				"device": d.ID,
				"user":   claimant.ID,
			}).Error("error removing device ID from a user's encrypted devices")
		}
	}

	return nil
}

func (d *device) AfterDelete(tx *gorm.DB) error {
	if d.ID == NilID {
		return nil
	}
	if err := tx.Where("device_id = ?", d.ID).Delete(&introductionSignature{}).Error; err != nil {
		return err
	}
	if err := tx.Where("device_id = ?", d.ID).Delete(&listener{}).Error; err != nil {
		return err
	}
	return tx.Where("frame_id = ? AND frame_type = ?", d.ID, typeDevice).Delete(&deliveryRecord{}).Error
}

func (d *device) getID() ID {
	return d.ID
}

func (d *device) getScope(myID ID) int {
	return scopeGlobal
}

func (d *device) getDestination(myID ID) ID {
	return NilID
}

func (d *device) getType() uint16 {
	return typeDevice
}

func (d *device) getPayload() []byte {
	bytes, err := msgpack.Marshal(d)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal device")
	}

	return bytes
}

func (d *device) getAuthor() ID {
	return d.UserID
}

func (d *device) getTimestamp() int64 {
	return d.Timestamp
}

func (d *device) getSavedAt() int64 {
	return d.SavedAt
}

func (b *Bounce) deviceIntroductionAllowed(d device) bool {
	if d.Signature == nil {
		return true
	}

	var preexistingDevice device
	err := b.database.Select("id", "revoked_at").Where("id = ?", d.Signature.PreexistingDevice).First(&preexistingDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"preexisting_device": d.Signature.PreexistingDevice,
			}).Error("preexisting device not found for device")
			return false
		} else {
			log.WithFields(log.Fields{
				"preexisting_device": d.Signature.PreexistingDevice,
				"error":              err.Error(),
			}).Fatal("database error looking up preexisting device")
		}
	}
	if preexistingDevice.RevokedAt != 0 {
		var revoke updateDevice
		err = b.database.Where("target = ? AND type = ? AND timestamp = ?", preexistingDevice.ID, updateDeviceTypeRevoke, preexistingDevice.RevokedAt).First(&revoke).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"preexisting_device": d.Signature.PreexistingDevice,
				}).Error("revoke not found for revoked device")
				return false
			} else {
				log.WithFields(log.Fields{
					"preexisting_device": d.Signature.PreexistingDevice,
					"error":              err.Error(),
				}).Fatal("database error looking up device revoke")
			}
		}
		devicesToKeep, err := introducedDevicesToKeep(revoke)
		if err != nil {
			log.WithFields(log.Fields{
				"signer": d.Signature.PreexistingDevice,
				"error":  err.Error(),
			}).Warn("ignoring device with invalid revoke keep list")
			return false
		}
		keep := false
		for _, deviceID := range devicesToKeep {
			if deviceID == d.ID {
				keep = true
				break
			}
		}
		if !keep {
			log.WithFields(log.Fields{
				"signer": d.Signature.PreexistingDevice,
			}).Warn("ignoring device introduced by revoked device")
			return false
		}
	}

	return true
}

// Select admissible carried devices. Children become eligible only after their parent has been admitted.
func (b *Bounce) admissibleCarriedDevices(carriedDevices []device) []device {
	admissibleDevices := []device{}
	pendingDevices := map[ID]device{}
	for _, dev := range carriedDevices {
		if _, exists := b.getDeviceByID(dev.ID); exists {
			admissibleDevices = append(admissibleDevices, dev)
		} else {
			pendingDevices[dev.ID] = dev
		}
	}
	children := map[ID][]device{}
	devicesToCheck := []device{}
	for _, dev := range pendingDevices {
		if dev.Signature != nil {
			if _, parentPending := pendingDevices[dev.Signature.PreexistingDevice]; parentPending {
				children[dev.Signature.PreexistingDevice] = append(children[dev.Signature.PreexistingDevice], dev)
				continue
			}
		}
		devicesToCheck = append(devicesToCheck, dev)
	}
	newlyAdmitted := map[ID]bool{}
	for len(devicesToCheck) > 0 {
		dev := devicesToCheck[0]
		devicesToCheck = devicesToCheck[1:]
		parentAdmitted := dev.Signature != nil && newlyAdmitted[dev.Signature.PreexistingDevice]
		if !parentAdmitted && !b.deviceIntroductionAllowed(dev) {
			continue
		}
		admissibleDevices = append(admissibleDevices, dev)
		newlyAdmitted[dev.ID] = true
		devicesToCheck = append(devicesToCheck, children[dev.ID]...)
	}
	return admissibleDevices
}

// saveDeviceWithVerifiedListeners saves dev together with its verified carried addListener updates and listener rows.
func (b *Bounce) saveDeviceWithVerifiedListeners(dev device) error {
	updates, listeners, err := b.extractVerifiedCarriedListeners(dev.ID, dev.SignatureGeneration, dev.PublicSigningKey, dev.CarriedAddListeners)
	if err != nil {
		return err
	}
	return b.database.Transaction(func(tx *gorm.DB) error {
		if err := b.persistCarriedListeners(tx, updates, listeners); err != nil {
			return err
		}
		dev.Listeners = nil // listeners already persisted above
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&dev).Error
	})
}

func (b *Bounce) saveCarriedDevices(carriedDevices []device) []device {
	admissibleDevices := b.admissibleCarriedDevices(carriedDevices)
	saved := make([]device, 0, len(admissibleDevices))
	for _, dev := range admissibleDevices {
		if _, exists := b.getDeviceByID(dev.ID); exists {
			b.applyCarriedListenersForDevice(NilID, dev)
			saved = append(saved, dev)
			continue
		}
		if err := b.saveDeviceWithVerifiedListeners(dev); err != nil {
			log.WithFields(log.Fields{
				"device": dev.ID,
				"error":  err.Error(),
			}).Warn("skipping carried device with invalid listeners")
			continue
		}
		saved = append(saved, dev)
	}
	return saved
}

func (b *Bounce) handleDevice(peer ID, payload []byte, catchUp bool) (broadcastable, bool) {
	handleDevicesMutex.Lock()
	defer handleDevicesMutex.Unlock()

	// Unmarshal the device
	var d device
	err := unmarshalMsgpack(payload, &d)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling device")
		return nil, false
	}

	// Make sure the ID is derived from its signing key
	if !idMatchesContent(&d) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         d.getID(),
			"content_id": d.generateID(),
		}).Error("rejecting device with an ID not derived from its signing key")
		return nil, false
	}

	// Every device frame must be self-signed by its signing key
	if !b.hasValidSelfSignature(d) {
		log.WithFields(log.Fields{
			"peer": peer,
			"id":   d.ID,
		}).Warn("rejecting device without a valid self-signature")
		return nil, false
	}

	// Every device must carry at least one valid verified listener
	listenerUpdates, verifiedListeners, err := b.extractVerifiedCarriedListeners(d.ID, d.SignatureGeneration, d.PublicSigningKey, d.CarriedAddListeners)
	if err != nil {
		log.WithFields(log.Fields{
			"peer":  peer,
			"id":    d.ID,
			"error": err.Error(),
		}).Warn("rejecting device without valid carried listeners")
		return nil, false
	}

	// A device introduced by a revoked device is accepted only when the revoke retained it
	if !b.deviceIntroductionAllowed(d) {
		return nil, false
	}

	// Check if this device already exists.  Only ack when the delivering peer is entitled to know about the
	// existing device (same rule as getDevicesToOffer), so probes from strangers or unrelated contacts get silence.
	var existingDevice device
	err = b.database.Preload(clause.Associations).Where("id = ?", d.ID).First(&existingDevice).Error
	if err == nil {
		var peerUserID ID
		peerAllowed := false
		if peerDev, known := b.getDeviceByID(peer); known {
			if peerDev.RevokedAt == 0 && !blockedUser(peerDev.UserID) {
				peerUserID = peerDev.UserID
				peerAllowed = true
			}
		} else if encOwner := b.encryptedDeviceOwner(peer); encOwner != NilID && !blockedUser(encOwner) {
			peerUserID = encOwner
			peerAllowed = true
		}
		entitled := peerAllowed &&
			(peerUserID == b.currentUserID() ||
				existingDevice.UserID == b.currentUserID() ||
				existingDevice.UserID == peerUserID ||
				b.usersShareGroup(peerUserID, existingDevice.UserID))
		if !entitled {
			return nil, false
		}
		b.applyCarriedListenersForDevice(peer, d)
		b.attachDeviceListeners(&existingDevice)
		return &existingDevice, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up device")
	}

	// Find the user this new device is for
	var targetUser user
	err = b.database.Preload("Devices.Signature").Preload(clause.Associations).First(&targetUser, "id = ?", d.UserID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"user":   d.UserID,
				"device": d.ID,
				"peer":   peer,
			}).Warn("rejecting received device because we do not have the specified user")
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up user while receiving new device")
		}
	}

	// Make sure this device is properly introduced by checking if adding the device to the user would result in an
	// invalid device group
	if !b.isValidAddition(targetUser, d) {
		log.WithFields(log.Fields{
			"user":   targetUser.ID,
			"device": d.ID,
			"peer":   peer,
		}).Warn("rejecting received device because it would result in an invalid device group")
		return nil, false
	}

	// Ignore anything from a blocked user, checked only after introduction verifies so contacts cannot probe our block list
	if blockedUser(d.getAuthor()) {
		log.WithFields(log.Fields{
			"id":     d.ID,
			"author": d.getAuthor(),
		}).Warn("ignoring device from blocked user")

		if peerDev, ok := b.getDeviceByID(peer); ok {
			if !blockedUser(peerDev.UserID) {
				go b.sendAck(peer, typeDevice, d.ID)
			}
		}
		return nil, false
	}

	// Save the device together with its verified listeners and carried addListener updates
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := b.persistCarriedListeners(tx, listenerUpdates, verifiedListeners); err != nil {
			return err
		}
		d.Listeners = nil
		return tx.Create(&d).Error
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error saving new device")
		return nil, false
	}
	b.attachDeviceListeners(&d)

	// Inform the UI if this is a new sync device
	if d.UserID == b.currentUserID() {
		rd := b.getRemoteDevice(d.ID)
		online := rd.connectedSockets() > 0
		var lastSeen int64
		if peer == d.ID {
			lastSeen = time.Now().Unix()
		}

		if pendingSyncDeviceOffers.isExpectedFrom(syncDeviceCompletionKey(b.currentDeviceID(), d.ID)) {
			b.emit(NewSyncDeviceAdded{})
		}
		b.emit(DeviceAdded{Device: Device{
			ID:        d.ID,
			Name:      d.Name,
			Listeners: listenersToUI(verifiedListeners),
			CreatedAt: d.Timestamp,
			LastSeen:  lastSeen,
			Local:     false,
			Online:    online,
		}})
		b.updateUserOnlineStatus(d.ID)
		go b.sendReferences(d.ID)
	}

	return &d, true
}

func (b *Bounce) getDeviceByID(id ID) (device, bool) {
	if id == NilID {
		return device{}, false
	}
	var dev device
	err := b.database.Preload(clause.Associations).Where("id = ?", id).First(&dev).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return dev, false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up device")
		}
	}
	return dev, true
}

func (b *Bounce) isSyncDevice(dev device) bool {
	return dev.UserID == b.currentUserID()
}

// isActiveSyncPeer reports whether peer is one of our own unrevoked plaintext sync devices.
// Encrypted hosts live in encrypted_sync_devices rather than devices, so this returns false for them.
func (b *Bounce) isActiveSyncPeer(peer ID) bool {
	if b.encrypted || peer == NilID {
		return false
	}
	dev, ok := b.getDeviceByID(peer)
	return ok && dev.UserID == b.currentUserID() && dev.RevokedAt == 0
}

// rejectRevokedSigner reports whether a frame signed by signerDevice and delivered by peer should be
// refused because signerDevice is revoked.  Active plaintext sync devices are trusted to relay historical
// frames they accepted before learning of the revocation (with timestamp <= RevokedAt when timestamped;
// pass 0 for untimestamped frames like read receipts and files).
func (b *Bounce) rejectRevokedSigner(peer ID, signerDevice device, timestamp int64) bool {
	if signerDevice.RevokedAt == 0 {
		return false
	}
	if !b.isActiveSyncPeer(peer) {
		return true
	}
	return timestamp > signerDevice.RevokedAt
}

func (b *Bounce) deviceWasRevokedAt(deviceID ID, ts int64) bool {
	dev, ok := b.getDeviceByID(deviceID)
	if !ok {
		return false
	}

	if dev.RevokedAt == 0 {
		return false
	}

	return dev.RevokedAt < ts
}

func validDeviceName(name string) bool {
	if name != strings.TrimSpace(name) {
		return false
	}

	if strings.Contains(name, "\n") {
		return false
	}

	return utf8.ValidString(name) && utf8.RuneCountInString(name) <= MaximumNameLength
}

//
// When testing if a set of devices are all valid additions to a device group, we need to test adding them
// in the order they were created, so we implement the sort interface for a slice of devices.
//

type devices []device

func (ds devices) Len() int {
	return len(ds)
}
func (ds devices) Swap(i, j int) {
	ds[i], ds[j] = ds[j], ds[i]
}
func (ds devices) Less(i, j int) bool {
	return ds[i].getTimestamp() < ds[j].getTimestamp()
}
