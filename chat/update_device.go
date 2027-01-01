package chat

import (
	"bytes"
	"errors"
	"sort"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

var updateDeviceTypeUpdateName = uint16(0)
var updateDeviceTypeRevoke = uint16(1)
var updateDeviceTypeSetPublicKey = uint16(2)
var updateDeviceTypeAddListener = uint16(3)

var errInvalidDeviceName = errors.New("invalid name")
var errInvalidDeviceRevokePayload = errors.New("invalid device revoke payload")
var errUnsupportedUpdateDeviceType = errors.New("unsupported update device type")
var errCannotRevokeAnotherUsersDevice = errors.New("cannot revoke device owned by another user")
var errDeviceAlreadyRevoked = errors.New("device has already been revoked")
var errCannotRevokeLastDevice = errors.New("cannot revoke last device")

type updateDevice struct {
	Signer    ID `msgpack:"-" gorm:"not null"`
	ID        ID `gorm:"primary_key;"`
	Nonce     nonce
	Target    ID
	Type      uint16
	Data      []byte
	Timestamp int64
	SavedAt   int64 `msgpack:"-"`
	Author    ID    `msgpack:"-"`
}

func (ud *updateDevice) getNonce() nonce {
	return ud.Nonce
}

func (ud *updateDevice) generateID() ID {
	return newContentHasher(typeUpdateDevice, ud.Nonce).
		id(ud.Target).
		int64(ud.Timestamp).
		uint16(ud.Type).
		bytes(ud.Data).
		id(ud.Signer).
		generate()
}

func (ud *updateDevice) BeforeCreate(tx *gorm.DB) error {
	if ud.Signer == NilID || !idMatchesContent(ud) {
		return errors.New("update device ID is not generated from its content")
	}
	ud.SavedAt = time.Now().Unix()

	return nil
}

func (ud *updateDevice) AfterDelete(tx *gorm.DB) error {
	if ud.ID == NilID {
		return nil
	}
	if err := tx.Where("frame_id = ? AND frame_type = ?", ud.ID, typeUpdateDevice).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	return deleteSignature(tx, ud.ID, typeUpdateDevice)
}

func (ud *updateDevice) getID() ID {
	return ud.ID
}

func (ud *updateDevice) getScope(myID ID) int {
	if ud.Type == updateDeviceTypeRevoke || ud.Type == updateDeviceTypeAddListener {
		return scopeGlobal
	}

	return scopeSync
}

func (ud *updateDevice) getDestination(myID ID) ID {
	// Destination is not needed in sync or global scoped frames, and
	// a device ID is not a valid destination, however we use this to
	// track which devices need to be updated during a catch up.
	return ud.Target
}

func (ud *updateDevice) getType() uint16 {
	return typeUpdateDevice
}

func (ud *updateDevice) getPayload() []byte {
	bytes, err := msgpack.Marshal(ud)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update device")
	}

	return bytes
}

func (ud *updateDevice) getAuthor() ID {
	return ud.Author
}

func (ud *updateDevice) getTimestamp() int64 {
	return ud.Timestamp
}

func (ud *updateDevice) getSavedAt() int64 {
	return ud.SavedAt
}

func introducedDevicesToKeep(ud updateDevice) ([]ID, error) {
	devices := []ID{}
	if err := unmarshalMsgpack(ud.Data, &devices); err != nil {
		return nil, err
	}
	if len(devices) > defaultMaximumDevicesPerUser {
		return nil, errInvalidDeviceRevokePayload
	}
	return devices, nil
}

func (ud *updateDevice) validPayload() error {
	switch ud.Type {
	case updateDeviceTypeUpdateName:
		if !validDeviceName(string(ud.Data)) {
			return errInvalidDeviceName
		}
	case updateDeviceTypeSetPublicKey:
		if _, _, err := parseKEMPublicKeyPayload(ud.Data); err != nil {
			return err
		}
	case updateDeviceTypeRevoke:
		_, err := introducedDevicesToKeep(*ud)
		return err
	case updateDeviceTypeAddListener:
		_, err := parseAddListenerPayload(ud.Data)
		return err
	default:
		return errUnsupportedUpdateDeviceType
	}

	return nil
}

func (b *Bounce) handleUpdateDevice(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	if len(payload) > maximumSmallControlFramePayload {
		log.WithFields(log.Fields{
			"peer": peer,
			"size": len(payload),
		}).Warn("ignoring update device larger than maximum allowed payload size")
		return nil, false
	}

	if sig == nil || !sig.Verified {
		return nil, false
	}
	var ud updateDevice
	err := unmarshalMsgpack(payload, &ud)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling update device")
		return nil, false
	}
	ud.Signer = sig.DeviceID

	// Make sure the ID is generated from the content
	if !idMatchesContent(&ud) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         ud.getID(),
			"content_id": ud.generateID(),
		}).Error("rejecting update device with an ID not generated from its content")
		return nil, false
	}

	b.locks.updateDevice.Lock()

	// Look up the target device (falling back to encrypted_devices for addListener updates).
	var d device
	isEncryptedTarget := false
	err = b.database.Where("id = ?", ud.Target).First(&d).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) && ud.Type == updateDeviceTypeAddListener {
			var encDev encryptedDevice
			encErr := b.database.Where("id = ?", ud.Target).First(&encDev).Error
			if encErr == nil {
				isEncryptedTarget = true
				ud.Author = encDev.UserID
			} else if errors.Is(encErr, gorm.ErrRecordNotFound) {
				b.locks.updateDevice.Unlock()
				log.WithFields(log.Fields{
					"id":        ud.ID,
					"device_id": ud.Target,
					"error":     err.Error(),
				}).Error("target device not found in update device")
				return nil, false
			} else {
				b.locks.updateDevice.Unlock()
				log.WithFields(log.Fields{
					"device_id": ud.Target,
					"error":     encErr.Error(),
				}).Fatal("database error looking up encrypted device")
			}
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"id":        ud.ID,
				"device_id": ud.Target,
				"error":     err.Error(),
			}).Error("target device not found in update device")
			return nil, false
		} else {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"device_id": ud.Target,
				"error":     err.Error(),
			}).Fatal("database error looking up device")
		}
	} else {
		ud.Author = d.UserID
	}

	if isEncryptedTarget {
		if ud.Signer != ud.Target {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"id":     ud.ID,
				"target": ud.Target,
				"signer": ud.Signer,
			}).Warn("ignoring encrypted device addListener update not signed by the target device")
			return nil, false
		}
	} else {
		// Make sure the user that signed this update owns the device before checking block status
		if !sig.signedByUser(d.UserID) {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"id":     ud.ID,
				"target": ud.Target,
				"signer": ud.Signer,
			}).Warn("ignoring update device not signed by user who owns device")
			return nil, false
		}

		// Only the target device itself may set or rotate its KEM public key or add a listener
		if (ud.Type == updateDeviceTypeSetPublicKey || ud.Type == updateDeviceTypeAddListener) && ud.Signer != d.ID {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"id":     ud.ID,
				"target": ud.Target,
				"signer": ud.Signer,
				"type":   ud.Type,
			}).Warn("ignoring self-only device update not signed by the target device")
			return nil, false
		}
	}

	// Ignore anything from a blocked user
	if b.blockedUser(ud.getAuthor()) {
		b.locks.updateDevice.Unlock()
		log.WithFields(log.Fields{
			"id":     ud.ID,
			"author": ud.getAuthor(),
		}).Warn("ignoring update device from blocked user")

		if peerDev, ok := b.getDeviceByID(peer); ok {
			if !b.blockedUser(peerDev.UserID) {
				go b.sendAck(peer, typeUpdateDevice, ud.ID)
			}
		}
		return nil, false
	}

	// Validate the payload
	if err = ud.validPayload(); err != nil {
		b.locks.updateDevice.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("ignoring update device with invalid payload")
		return nil, false
	}

	// Make sure the signing device was not revoked (encrypted devices are removed at the user level, not revoked)
	if !isEncryptedTarget {
		var signerDevice device
		err = b.database.Select("revoked_at").Where("id = ?", ud.Signer).First(&signerDevice).Error
		if err != nil {
			b.locks.updateDevice.Unlock()
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"signer": ud.Signer,
				}).Error("signer device not found for update device")
				return nil, false
			} else {
				log.WithFields(log.Fields{
					"signer": ud.Signer,
					"error":  err.Error(),
				}).Fatal("database error looking up signing device")
			}
		}

		// Do not allow frames from revoked devices
		if b.rejectRevokedSigner(peer, signerDevice, ud.Timestamp) {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"id":     ud.ID,
				"signer": ud.Signer,
			}).Warn("ignoring update device signed by revoked device")
			if peer != NilID && peer != b.localDeviceID {
				go b.sendAck(peer, typeUpdateDevice, ud.ID)
			}
			return nil, false
		}
	}

	// If we already have this update, we just mark that this peer has it too and return
	var existingUD updateDevice
	err = b.database.Where("id = ?", ud.ID).First(&existingUD).Error
	if err == nil {
		b.locks.updateDevice.Unlock()
		return &existingUD, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		b.locks.updateDevice.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update device")
	}

	// For addListener updates, verify the network consent signature and enforce append-only uniqueness per network
	var newListener *listener
	if ud.Type == updateDeviceTypeAddListener {
		p, err := parseAddListenerPayload(ud.Data)
		if err != nil {
			b.locks.updateDevice.Unlock()
			return nil, false
		}
		netProvider, ok := b.networkFor(p.Network)
		if !ok {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"peer":    peer,
				"target":  ud.Target,
				"network": p.Network,
			}).Warn("ignoring add listener update for unsupported network")
			return nil, false
		}
		if !netProvider.ValidAddress(p.Address) {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"peer":    peer,
				"target":  ud.Target,
				"network": p.Network,
				"address": p.Address,
			}).Warn("ignoring add listener update with invalid network address")
			return nil, false
		}
		if !netProvider.VerifySignature(p.Address, listenerNetworkConsentHash(ud.Target, p.Network, p.Address, ud.Timestamp), p.NetworkSignature) {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"peer":    peer,
				"target":  ud.Target,
				"network": p.Network,
				"address": p.Address,
			}).Warn("ignoring add listener update with invalid network consent signature")
			return nil, false
		}

		var existingListener listener
		lErr := b.database.Where("device_id = ? AND network = ?", ud.Target, p.Network).First(&existingListener).Error
		if lErr == nil {
			// Listeners are append-only and unique per (device, network): never replace or remove an existing listener.
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"peer":    peer,
				"target":  ud.Target,
				"network": p.Network,
			}).Warn("ignoring add listener update because device already has a listener on this network")
			return nil, false
		} else if !errors.Is(lErr, gorm.ErrRecordNotFound) {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"error": lErr.Error(),
			}).Fatal("database error checking existing listener for device")
		}

		var listenerCount int64
		if err := b.database.Model(&listener{}).Where("device_id = ?", ud.Target).Count(&listenerCount).Error; err != nil {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error counting listeners for device")
		}
		if listenerCount >= maximumListenersPerDevice {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"peer":   peer,
				"target": ud.Target,
			}).Warn("ignoring add listener update because device already has the maximum number of listeners")
			return nil, false
		}

		newListener = &listener{
			ID:        NewID(),
			DeviceID:  ud.Target,
			Timestamp: ud.Timestamp,
			Network:   p.Network,
			Address:   p.Address,
		}
	}

	// Save this update, its signature, and any new listener atomically
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&ud).Error; err != nil {
			return err
		}
		if err := saveSignature(tx, sig, ud.ID); err != nil {
			return err
		}
		if newListener != nil {
			if err := tx.Create(newListener).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		b.locks.updateDevice.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error saving update device")
	}
	b.locks.updateDevice.Unlock()

	if newListener != nil && ud.Author == b.currentUserID() {
		b.emit(DeviceListenerAdded{
			DeviceID: ud.Target,
			Listener: Listener{
				Network:   newListener.Network,
				Address:   newListener.Address,
				Timestamp: newListener.Timestamp,
			},
		})
	}

	// If we're not in a catchup, set the state now (outside updateDeviceMutex so consensus follow-ups can apply
	// carried revocations without re-entering the lock).
	if !catchUp && !isEncryptedTarget {
		b.updateDeviceState(ud.Target)
	}

	return &ud, true
}

func (b *Bounce) updateDeviceState(deviceID ID) {
	b.locks.updateDevice.Lock()

	var d device
	err := b.database.Where("id = ?", deviceID).First(&d).Error
	if err != nil {
		b.locks.updateDevice.Unlock()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"device_id": deviceID,
				"error":     err.Error(),
			}).Error("device not found when updating device state")
			return
		} else {
			log.WithFields(log.Fields{
				"device_id": deviceID,
				"error":     err.Error(),
			}).Fatal("database error looking up device")
		}
	}
	name := d.Name
	revokedAt := d.RevokedAt
	kemGeneration := d.KEMGeneration
	publicKey := []byte{}

	var uds []updateDevice
	err = b.database.Where("target = ?", deviceID).Order("timestamp asc").Find(&uds).Error
	if err != nil {
		b.locks.updateDevice.Unlock()
		log.WithFields(log.Fields{
			"device_id": deviceID,
			"error":     err.Error(),
		}).Fatal("database error looking up update devices")
	}

	var revokeFrame updateDevice
	sendDirect := false
	for _, ud := range uds {
		if b.deviceWasRevokedAt(ud.Signer, ud.Timestamp) {
			continue
		}

		switch ud.Type {
		case updateDeviceTypeUpdateName:
			name = string(ud.Data)
		case updateDeviceTypeRevoke:
			if revokedAt == 0 {
				sendDirect = true
				revokeFrame = ud
				revokedAt = ud.Timestamp
			} else {
				if ud.Timestamp == 0 {
					// Once the revokedAt has been set to a non-zero value, it cannot be zero again
					continue
				} else if ud.Timestamp < revokedAt {
					sendDirect = true
					revokeFrame = ud
					revokedAt = ud.Timestamp
				}
			}
		case updateDeviceTypeSetPublicKey:
			if ud.Signer == d.ID {
				if gen, pub, err := parseKEMPublicKeyPayload(ud.Data); err == nil {
					kemGeneration = gen
					publicKey = pub
				}
			}
		}
	}

	if d.Name != name {
		err := b.database.Table("devices").Where("id = ?", deviceID).Updates(map[string]interface{}{"name": name}).Error
		if err != nil {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"error":     err.Error(),
				"device_id": deviceID,
			}).Fatal("database error updating device name")
		}

		b.emit(DeviceRenamed{ID: deviceID, Name: name})
	}

	groupsToUpdate := map[ID]int64{}
	usersToUpdate := map[ID]bool{}
	sendDirectTo := NilID

	if revokedAt != 0 && (d.RevokedAt == 0 || revokedAt < d.RevokedAt) {
		if d.ID == b.localDeviceID {
			log.Info("this device has been revoked")
			err := b.database.Table("devices").Where("id = ?", deviceID).Updates(map[string]interface{}{"revoked_at": revokedAt}).Error
			if err != nil {
				b.locks.updateDevice.Unlock()
				log.WithFields(log.Fields{
					"error":     err.Error(),
					"device_id": deviceID,
				}).Fatal("database error updating device revoked at")
			}
			go b.goOfflineAfterRevocation()
			b.emit(DeviceRevoked{ID: deviceID})
		} else {
			devicesToKeep, err := introducedDevicesToKeep(revokeFrame)
			if err != nil {
				b.locks.updateDevice.Unlock()
				log.WithFields(log.Fields{
					"error":     err.Error(),
					"device_id": deviceID,
				}).Error("error decoding devices to keep in device revocation")
				return
			}
			err = b.database.Table("devices").Where("id = ?", deviceID).Updates(map[string]interface{}{"revoked_at": revokedAt}).Error
			if err != nil {
				b.locks.updateDevice.Unlock()
				log.WithFields(log.Fields{
					"error":     err.Error(),
					"device_id": deviceID,
				}).Fatal("database error updating device revoked at")
			}
			b.devicePool.revokedMutex.Lock()
			b.devicePool.revokedDevices[d.ID] = true
			b.devicePool.revokedMutex.Unlock()

			b.revokeUnauthorizedDeviceActions(d.ID, revokedAt, devicesToKeep, groupsToUpdate, usersToUpdate)

			if d.UserID == b.currentUserID() {
				b.emit(DeviceRevoked{ID: deviceID})
			}

			if sendDirect {
				sendDirectTo = d.ID
			}
		}
	}

	if len(publicKey) > 0 && d.ID != b.localDeviceID {
		err := b.database.Table("devices").Where("id = ?", deviceID).Updates(map[string]interface{}{
			"kem_generation": kemGeneration,
			"public_kem_key": publicKey,
		}).Error
		if err != nil {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{
				"error":     err.Error(),
				"device_id": deviceID,
			}).Fatal("database error updating device public key")
		}
	}

	b.locks.updateDevice.Unlock()

	if sendDirectTo != NilID {
		rd := b.getRemoteDevice(sendDirectTo)
		rd.send(&revokeFrame)
	}
	for target, since := range groupsToUpdate {
		b.reloadGroupConsensusSince(target, since)
		b.writeGroupConsensus(target)
	}
	for target := range usersToUpdate {
		b.updateUserState(target)
	}
}

func (b *Bounce) revokeUnauthorizedDeviceActions(deviceID ID, revokedAt int64, devicesToKeep []ID, groupsToUpdate map[ID]int64, usersToUpdate map[ID]bool) {
	// Find any group messages signed by this device after it was revoked and delete those messages
	var unauthorizedGroupMessages []groupMessage
	err := b.database.Where("signer = ? AND written_at > ?", deviceID, revokedAt).Find(&unauthorizedGroupMessages).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error looking up unauthorized group messages")
	}
	for _, gm := range unauthorizedGroupMessages {
		err := deleteEach[groupMessage](b.database, "id = ?", gm.ID)
		if err != nil {
			log.WithFields(log.Fields{
				"id":    gm.ID,
				"error": err.Error(),
			}).Fatal("error deleting unauthorized group message")
		}
		b.emit(DeleteItem{ID: gm.ID})
	}

	// Find any update groups signed by this device after it was revoked so consensus can be reloaded once
	// updateDeviceMutex is released.
	var unauthorizedUpdateGroups []updateGroup
	err = b.database.Where("signer = ? AND timestamp > ?", deviceID, revokedAt).Find(&unauthorizedUpdateGroups).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error looking up unauthorized update groups")
	}
	for _, ug := range unauthorizedUpdateGroups {
		if existingSince, ok := groupsToUpdate[ug.Target]; !ok || revokedAt < existingSince {
			groupsToUpdate[ug.Target] = revokedAt
		}
	}

	// Delete any confirmations signed by this device after it was revoked and reload their groups
	var unauthorizedConfirmations []confirmation
	err = b.database.Where("signer = ? AND timestamp > ?", deviceID, revokedAt).Find(&unauthorizedConfirmations).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error looking up unauthorized confirmations")
	}
	for _, c := range unauthorizedConfirmations {
		if c.Destination != NilID {
			if existingSince, ok := groupsToUpdate[c.Destination]; !ok || revokedAt < existingSince {
				groupsToUpdate[c.Destination] = revokedAt
			}
		}
		if err := b.database.Delete(&c).Error; err != nil {
			log.WithFields(log.Fields{
				"id":    c.ID,
				"error": err.Error(),
			}).Fatal("error deleting unauthorized confirmation")
		}
	}

	// Find any update users signed by this device after it was revoked, then reset the user state after unlocking
	var unauthorizedUpdateUsers []updateUser
	err = b.database.Where("signer = ? AND timestamp > ?", deviceID, revokedAt).Find(&unauthorizedUpdateUsers).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error looking up unauthorized update users")
	}
	for _, uu := range unauthorizedUpdateUsers {
		usersToUpdate[uu.Target] = true
		err = b.database.Delete(&uu).Error
		if err != nil {
			log.WithFields(log.Fields{
				"id":    uu.ID,
				"error": err.Error(),
			}).Fatal("error deleting unauthorized update user")
		}
		b.emit(DeleteItem{ID: uu.ID})
	}

	// Find devices this device introduced that the revoke did not retain, and recursively clear their actions as well
	var unauthorizedDevices []device
	query := b.database.
		Joins("JOIN introduction_signatures ON introduction_signatures.device_id = devices.id").
		Where("introduction_signatures.preexisting_device = ?", deviceID)
	if len(devicesToKeep) > 0 {
		query = query.Where("devices.id NOT IN ?", devicesToKeep)
	}
	err = query.Find(&unauthorizedDevices).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up unauthorized devices")
	}
	for _, dev := range unauthorizedDevices {
		b.devicePool.revokedMutex.Lock()
		b.devicePool.revokedDevices[dev.ID] = true
		b.devicePool.revokedMutex.Unlock()
		b.getRemoteDevice(dev.ID).shutdown()

		err = b.database.Delete(&dev).Error
		if err != nil {
			log.WithFields(log.Fields{
				"id":    dev.ID,
				"error": err.Error(),
			}).Fatal("database error deleting unauthorized devices")
		}
		if dev.UserID == b.currentUserID() {
			b.emit(DeviceRevoked{ID: dev.ID})
		}

		b.revokeUnauthorizedDeviceActions(dev.ID, 0, nil, groupsToUpdate, usersToUpdate)
	}
}

func (b *Bounce) RenameDevice(deviceID ID, name string, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.renameDevice(deviceID, name)
	})
}

func (b *Bounce) renameDevice(deviceID ID, name string) error {
	cu, ok := b.currentUser()
	if !ok {
		return errors.New("profile does not exist")
	}
	var ed encryptedDevice
	err := b.database.Where("id = ? AND user_id = ?", deviceID, cu.ID).First(&ed).Error
	if err == nil {
		return b.applyAndBroadcastUpdateUser(updateUser{
			Nonce:     newNonce(),
			Target:    cu.ID,
			Timestamp: time.Now().Unix(),
			Type:      updateUserTypeSetEncryptedDeviceName,
			Data:      []byte(ed.ID.String() + ":" + name),
		})
	}

	ud := updateDevice{
		Nonce:     newNonce(),
		Target:    deviceID,
		Type:      updateDeviceTypeUpdateName,
		Data:      []byte(name),
		Timestamp: time.Now().Unix(),
		Author:    b.currentUserID(),
	}

	return b.applyAndBroadcastUpdateDevice(ud)
}

func (b *Bounce) goOfflineAfterRevocation() {
	b.lifecycle.networkIsOnline.Store(false)
	b.devicePool.closePendingHandshakes()

	b.devicePool.deviceMutex.Lock()
	devices := make([]*remoteDevice, 0, len(b.devicePool.devices))
	for _, rd := range b.devicePool.devices {
		devices = append(devices, rd)
	}
	b.devicePool.devices = make(map[ID]*remoteDevice)
	b.devicePool.deviceMutex.Unlock()

	for _, rd := range devices {
		rd.shutdown()
	}

	if b.lifecycle.networkStopped.CompareAndSwap(false, true) {
		for _, netProvider := range b.localNetworks() {
			netProvider.Shutdown()
		}
	}
}

func (b *Bounce) RevokeDevice(deviceID ID, actionID ID) {
	b.enqueueTrackedAction(actionID, func() error {
		return b.revokeDevice(deviceID)
	})
}

func (b *Bounce) revokeDevice(deviceID ID) error {
	cu, ok := b.currentUser()
	if !ok {
		return errors.New("profile does not exist")
	}
	var ed encryptedDevice
	err := b.database.Where("id = ? AND user_id = ?", deviceID, cu.ID).First(&ed).Error
	if err == nil {
		return b.applyAndBroadcastUpdateUser(updateUser{
			Nonce:     newNonce(),
			Target:    cu.ID,
			Timestamp: time.Now().Unix(),
			Type:      updateUserTypeRemoveEncryptedDevice,
			Data:      ed.ID[:],
		})
	}

	var dev device
	err = b.database.First(&dev, "id = ?", deviceID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		} else {
			log.WithFields(log.Fields{
				"id":    deviceID,
				"error": err.Error(),
			}).Fatal("database error looking up device to revoke")
		}
	}

	if dev.UserID != b.currentUserID() {
		return errCannotRevokeAnotherUsersDevice
	}

	if dev.RevokedAt != 0 {
		return errDeviceAlreadyRevoked
	}

	profile, ok := b.currentUser()
	if !ok {
		log.Fatal("cannot revoke devices when no profile exists")
	}

	unrevokedDevices := 0
	for _, d := range profile.Devices {
		if d.RevokedAt == 0 {
			unrevokedDevices += 1
		}
	}
	if unrevokedDevices <= 1 {
		return errCannotRevokeLastDevice
	}

	devicesToKeep := []ID{}
	for _, d := range profile.Devices {
		if d.Signature != nil && d.Signature.PreexistingDevice == dev.ID {
			devicesToKeep = append(devicesToKeep, d.ID)
		}
	}
	data, err := msgpack.Marshal(devicesToKeep)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling devices to keep when revoking a device")
	}

	ud := updateDevice{
		Nonce:     newNonce(),
		Target:    deviceID,
		Type:      updateDeviceTypeRevoke,
		Data:      data,
		Timestamp: time.Now().Unix(),
		Author:    b.currentUserID(),
	}

	err = b.applyAndBroadcastUpdateDevice(ud)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error applying update device that revokes a device")
		return err
	}

	if err := b.rollKeys(); err != nil {
		return err
	}

	// Rotate keys for every group we belong to so the revoked device cannot keep reading future group traffic via
	// encrypted devices under the old chain.
	var groupIDs []ID
	if err := b.database.Table("group_users").Where("user_id = ?", b.currentUserID()).Pluck("group_id", &groupIDs).Error; err == nil {
		for _, groupID := range groupIDs {
			if rotErr := b.rotateGroupKey(groupID); rotErr != nil {
				log.WithFields(log.Fields{
					"group_id": groupID,
					"error":    rotErr.Error(),
				}).Warn("error rotating group key after device revocation")
			}
		}
	}

	return nil
}

func (b *Bounce) shareDeviceKEMKey(deviceID ID, kemGen uint32, publicKeyBytes []byte) {
	payload, err := marshalKEMPublicKeyPayload(kemGen, publicKeyBytes)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling device KEM public key payload")
	}
	b.applyAndBroadcastUpdateDevice(updateDevice{
		Nonce:     newNonce(),
		Target:    deviceID,
		Type:      updateDeviceTypeSetPublicKey,
		Data:      payload,
		Timestamp: time.Now().Unix(),
		Author:    b.currentUserID(),
	})
}

func (b *Bounce) createAndShareDeviceKEMKey() {
	d, ok := b.getDeviceByID(b.localDeviceID)
	if !ok {
		log.Error("cannot set device KEM key before device exists")
		return
	}

	kemGen, publicKeyBytes, privateKeyBytes, err := generateKEMKey()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating device KEM keypair")
	}

	err = b.database.Table("devices").Where("id = ?", b.localDeviceID).Updates(map[string]interface{}{
		"kem_generation":  kemGen,
		"public_kem_key":  publicKeyBytes,
		"private_kem_key": privateKeyBytes,
	}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error setting device KEM key")
	}

	b.shareDeviceKEMKey(d.ID, kemGen, publicKeyBytes)
}

func (b *Bounce) applyAndBroadcastUpdateDevice(ud updateDevice) error {
	// Give the update its nonce and derive the ID from content
	if ud.Nonce == noNonce {
		ud.Nonce = newNonce()
	}
	ud.Signer = b.localDeviceID
	ud.ID = ud.generateID()

	wirePayload, err := msgpack.Marshal(&ud)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling update device")
	}
	sig := b.signFrame(typeUpdateDevice, wirePayload)

	if err = ud.validPayload(); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("refusing to apply update device with invalid payload")
		return err
	}

	b.locks.updateDevice.Lock()
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&ud).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, ud.ID)
	})
	b.locks.updateDevice.Unlock()
	if err != nil {
		log.WithFields(log.Fields{
			"id":    ud.ID,
			"error": err.Error(),
		}).Error("error saving update device")
		return err
	}

	b.updateDeviceState(ud.Target)

	b.broadcast(&ud)

	return nil
}

// attachDeviceRevocations attaches the signed effective revoke frame for each revoked device in u.Devices so
// recipients learn which carried devices are already revoked before dialing them or relying on catch-up order.
func (b *Bounce) attachDeviceRevocations(u *user) {
	revokedAtByID := make(map[ID]int64)
	revokedIDs := make([]ID, 0)
	for _, dev := range u.Devices {
		if dev.RevokedAt != 0 {
			if _, seen := revokedAtByID[dev.ID]; !seen {
				revokedAtByID[dev.ID] = dev.RevokedAt
				revokedIDs = append(revokedIDs, dev.ID)
			}
		}
	}
	if len(revokedIDs) == 0 {
		u.DeviceRevocations = nil
		return
	}

	var revokes []updateDevice
	err := b.database.
		Where("target IN ? AND type = ?", revokedIDs, updateDeviceTypeRevoke).
		Order("timestamp asc, id asc").
		Find(&revokes).Error
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": u.ID,
			"error":   err.Error(),
		}).Fatal("database error looking up device revocations to attach to user")
	}

	seenTarget := make(map[ID]bool, len(revokedIDs))
	attached := make([][]byte, 0, len(revokedIDs))
	for i := range revokes {
		ud := revokes[i]
		if seenTarget[ud.Target] || ud.Timestamp != revokedAtByID[ud.Target] {
			continue
		}
		sig, ok := b.loadSignature(ud.ID, typeUpdateDevice)
		if !ok {
			continue
		}
		seenTarget[ud.Target] = true
		attached = append(attached, marshalSignedFrameBlob(sig))
	}
	u.DeviceRevocations = attached
}

type carriedDeviceRevocation struct {
	timestamp int64
	id        ID
	sig       *signature
}

// applyCarriedDeviceRevocations verifies and applies signed device revocations bundled with a carried user record.
// Must not be called while holding b.consensusStore's lock, because updateDeviceState can reload group consensus.
func (b *Bounce) applyCarriedDeviceRevocations(peer ID, u user) {
	if len(u.DeviceRevocations) == 0 {
		return
	}

	allowedTargets := make(map[ID]bool, len(u.Devices))
	for _, dev := range u.Devices {
		if dev.UserID == u.ID {
			allowedTargets[dev.ID] = true
		}
	}

	limit := len(u.DeviceRevocations)
	maxDevices := b.limits.getMaximumDevicesPerUser()
	if limit > maxDevices {
		limit = maxDevices
	}

	seenID := make(map[ID]bool, limit)
	revocations := make([]carriedDeviceRevocation, 0, limit)
	for _, rawPayload := range u.DeviceRevocations[:limit] {
		sig, err := b.parseSignedFrameBlob(typeUpdateDevice, rawPayload)
		if err != nil || !sig.Verified {
			log.WithFields(log.Fields{
				"user_id": u.ID,
				"error":   err,
			}).Warn("ignoring carried device revocation with invalid signature")
			continue
		}
		var ud updateDevice
		if err := unmarshalMsgpack(sig.Payload, &ud); err != nil {
			log.WithFields(log.Fields{
				"user_id": u.ID,
				"error":   err.Error(),
			}).Warn("ignoring carried device revocation that failed to unmarshal")
			continue
		}
		if ud.Type != updateDeviceTypeRevoke || !allowedTargets[ud.Target] {
			log.WithFields(log.Fields{
				"user_id": u.ID,
				"target":  ud.Target,
				"type":    ud.Type,
			}).Warn("ignoring carried device update that is not a revocation for this user")
			continue
		}
		if seenID[ud.ID] {
			continue
		}
		seenID[ud.ID] = true
		revocations = append(revocations, carriedDeviceRevocation{
			timestamp: ud.Timestamp,
			id:        ud.ID,
			sig:       sig,
		})
	}

	sort.Slice(revocations, func(i, j int) bool {
		if revocations[i].timestamp != revocations[j].timestamp {
			return revocations[i].timestamp < revocations[j].timestamp
		}
		return bytes.Compare(revocations[i].id[:], revocations[j].id[:]) < 0
	})

	fromPeer := peer != NilID && peer != b.localDeviceID
	for _, rev := range revocations {
		br, firstTimeSeeing := b.handleUpdateDevice(peer, rev.sig.Payload, rev.sig, false)
		if br == nil {
			continue
		}
		if fromPeer {
			go b.sendAck(peer, typeUpdateDevice, br.getID())
			b.markDeliveredTo(br, peer)
		}
		if firstTimeSeeing {
			b.broadcast(br)
		}
	}
}
