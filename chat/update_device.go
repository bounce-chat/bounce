package chat

import (
	"errors"
	"github.com/bounce-chat/bounce/chat/internal/wire"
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
	wire.SignedContentFrame `msgpack:",inline" gorm:"embedded"`
	Target                  ID
	Type                    uint16
	Data                    []byte
	Timestamp               int64
	Author                  ID `msgpack:"-"`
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
	return beforeCreateSignedContent(ud, "update device")
}

func (ud *updateDevice) AfterDelete(tx *gorm.DB) error {
	return afterDeleteFrame(tx, ud.ID, typeUpdateDevice, true)
}

func (ud *updateDevice) getScope(_ ID) int {
	if ud.Type == updateDeviceTypeRevoke || ud.Type == updateDeviceTypeAddListener {
		return scopeGlobal
	}
	return scopeSync
}

func (ud *updateDevice) getDestination(_ ID) ID {
	// Destination is not needed in sync or global scoped frames, and
	// a device ID is not a valid destination, however we use this to
	// track which devices need to be updated during a catch up.
	return ud.Target
}

func (ud *updateDevice) FrameType() uint16   { return typeUpdateDevice }
func (ud *updateDevice) getAuthor() ID       { return ud.Author }
func (ud *updateDevice) getTimestamp() int64 { return ud.Timestamp }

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
		log.WithFields(log.Fields{"peer": peer, "size": len(payload)}).Warn("ignoring update device larger than maximum allowed payload size")
		return nil, false
	}
	if sig == nil || !sig.Verified {
		return nil, false
	}
	var ud updateDevice
	if err := unmarshalMsgpack(payload, &ud); err != nil {
		log.WithError(err).Error("error unmarshalling update device")
		return nil, false
	}
	ud.Signer = sig.DeviceID
	if !idMatchesContent(&ud) {
		log.WithFields(log.Fields{"peer": peer, "id": ud.GetID(), "content_id": ud.generateID()}).Error("rejecting update device with an ID not generated from its content")
		return nil, false
	}

	b.locks.updateDevice.Lock()

	d, found := findOne[device](b.database, "id = ?", ud.Target)
	isEncryptedTarget := false
	if !found {
		if ud.Type == updateDeviceTypeAddListener {
			if encDev, ok := findOne[encryptedDevice](b.database, "id = ?", ud.Target); ok {
				isEncryptedTarget = true
				ud.Author = encDev.UserID
				found = true
			}
		}
		if !found {
			b.locks.updateDevice.Unlock()
			log.WithFields(log.Fields{"id": ud.ID, "device_id": ud.Target}).Error("target device not found in update device")
			return nil, false
		}
	} else {
		ud.Author = d.UserID
	}

	if isEncryptedTarget {
		if ud.Signer != ud.Target {
			b.locks.updateDevice.Unlock()
			return nil, false
		}
	} else {
		if !sig.signedByUser(d.UserID) {
			b.locks.updateDevice.Unlock()
			return nil, false
		}
		if (ud.Type == updateDeviceTypeSetPublicKey || ud.Type == updateDeviceTypeAddListener) && ud.Signer != d.ID {
			b.locks.updateDevice.Unlock()
			return nil, false
		}
	}

	if b.dropBlockedAuthor(peer, typeUpdateDevice, ud.ID, ud.getAuthor(), false) {
		b.locks.updateDevice.Unlock()
		return nil, false
	}
	if err := ud.validPayload(); err != nil {
		b.locks.updateDevice.Unlock()
		log.WithError(err).Error("ignoring update device with invalid payload")
		return nil, false
	}

	if !isEncryptedTarget {
		signerDevice, ok := b.lookupSignerDevice(ud.Signer)
		if !ok {
			b.locks.updateDevice.Unlock()
			return nil, false
		}
		if b.rejectRevokedSigner(peer, signerDevice, ud.Timestamp) {
			b.locks.updateDevice.Unlock()
			b.ackNonLocal(peer, typeUpdateDevice, ud.ID)
			return nil, false
		}
	}

	if existing, exists := findOne[updateDevice](b.database, "id = ?", ud.ID); exists {
		b.locks.updateDevice.Unlock()
		return &existing, false
	}

	var newListener *listener
	if ud.Type == updateDeviceTypeAddListener {
		p, err := parseAddListenerPayload(ud.Data)
		if err != nil {
			b.locks.updateDevice.Unlock()
			return nil, false
		}
		netProvider, ok := b.networkFor(p.Network)
		if !ok || !netProvider.VerifySignature(p.Address, listenerNetworkConsentHash(ud.Target, p.Network, p.Address, ud.Timestamp), p.NetworkSignature) {
			b.locks.updateDevice.Unlock()
			return nil, false
		}
		if _, exists := findOne[listener](b.database, "device_id = ? AND network = ?", ud.Target, p.Network); exists {
			b.locks.updateDevice.Unlock()
			return nil, false
		}
		if countRows[listener](b.database, "device_id = ?", ud.Target) >= maximumListenersPerDevice {
			b.locks.updateDevice.Unlock()
			return nil, false
		}
		newListener = &listener{ID: NewID(), DeviceID: ud.Target, Timestamp: ud.Timestamp, Network: p.Network, Address: p.Address}
	}

	var extra func(*gorm.DB) error
	if newListener != nil {
		extra = func(tx *gorm.DB) error { return tx.Create(newListener).Error }
	}
	_, err := saveWithSignature(b.database, &ud, sig, ud.ID, false, extra)
	if err != nil {
		b.locks.updateDevice.Unlock()
		log.WithError(err).Fatal("database error saving update device")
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
			b.devicePool.RevokedMutex.Lock()
			b.devicePool.RevokedDevices[d.ID] = true
			b.devicePool.RevokedMutex.Unlock()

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
		rd.Send(&revokeFrame)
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
	mustDB(err, "error looking up unauthorized group messages")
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
	mustDB(err, "error looking up unauthorized update groups")
	for _, ug := range unauthorizedUpdateGroups {
		if existingSince, ok := groupsToUpdate[ug.Target]; !ok || revokedAt < existingSince {
			groupsToUpdate[ug.Target] = revokedAt
		}
	}

	// Delete any confirmations signed by this device after it was revoked and reload their groups
	var unauthorizedConfirmations []confirmation
	err = b.database.Where("signer = ? AND timestamp > ?", deviceID, revokedAt).Find(&unauthorizedConfirmations).Error
	mustDB(err, "error looking up unauthorized confirmations")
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
	mustDB(err, "error looking up unauthorized update users")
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
	mustDB(err, "database error looking up unauthorized devices")
	for _, dev := range unauthorizedDevices {
		b.devicePool.RevokedMutex.Lock()
		b.devicePool.RevokedDevices[dev.ID] = true
		b.devicePool.RevokedMutex.Unlock()
		b.getRemoteDevice(dev.ID).Shutdown()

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
		return b.applyAndBroadcastUpdateUser(updateUser{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Target: cu.ID,
			Timestamp: time.Now().Unix(),
			Type:      updateUserTypeSetEncryptedDeviceName,
			Data:      []byte(ed.ID.String() + ":" + name),
		})
	}

	ud := updateDevice{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Target: deviceID,
		Type:      updateDeviceTypeUpdateName,
		Data:      []byte(name),
		Timestamp: time.Now().Unix(),
		Author:    b.currentUserID(),
	}

	return b.applyAndBroadcastUpdateDevice(ud)
}

func (b *Bounce) goOfflineAfterRevocation() {
	b.lifecycle.networkIsOnline.Store(false)
	b.devicePool.ClosePendingHandshakes()

	b.devicePool.DeviceMutex.Lock()
	devices := make([]*remoteDevice, 0, len(b.devicePool.Devices))
	for _, rd := range b.devicePool.Devices {
		devices = append(devices, rd)
	}
	b.devicePool.Devices = make(map[ID]*remoteDevice)
	b.devicePool.DeviceMutex.Unlock()

	for _, rd := range devices {
		rd.Shutdown()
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
		return b.applyAndBroadcastUpdateUser(updateUser{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Target: cu.ID,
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
	mustDB(err, "error marshalling devices to keep when revoking a device")

	ud := updateDevice{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Target: deviceID,
		Type:      updateDeviceTypeRevoke,
		Data:      data,
		Timestamp: time.Now().Unix(),
		Author:    b.currentUserID(),
	}

	err = b.applyAndBroadcastUpdateDevice(ud)
	if err != nil {
		log.WithError(err).Error("error applying update device that revokes a device")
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
	mustDB(err, "error marshalling device KEM public key payload")
	b.applyAndBroadcastUpdateDevice(updateDevice{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()}, Target: deviceID,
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
	mustDB(err, "error generating device KEM keypair")

	err = b.database.Table("devices").Where("id = ?", b.localDeviceID).Updates(map[string]interface{}{
		"kem_generation":  kemGen,
		"public_kem_key":  publicKeyBytes,
		"private_kem_key": privateKeyBytes,
	}).Error
	mustDB(err, "database error setting device KEM key")

	b.shareDeviceKEMKey(d.ID, kemGen, publicKeyBytes)
}

func (b *Bounce) applyAndBroadcastUpdateDevice(ud updateDevice) error {
	// Give the update its nonce and derive the ID from content
	if ud.Nonce == noNonce {
		ud.Nonce = newNonce()
	}
	ud.Signer = b.localDeviceID
	ud.ID = ud.generateID()

	sig := b.signFrame(typeUpdateDevice, marshalPayload(&ud))
	if err := ud.validPayload(); err != nil {
		log.WithError(err).Error("refusing to apply update device with invalid payload")
		return err
	}

	b.locks.updateDevice.Lock()
	_, err := saveWithSignature(b.database, &ud, sig, ud.ID, false, nil)
	b.locks.updateDevice.Unlock()
	if err != nil {
		log.WithFields(log.Fields{"id": ud.ID, "error": err.Error()}).Error("error saving update device")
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

	revocations := parseCarriedSignedBlobs(b, typeUpdateDevice, u.DeviceRevocations, b.limits.getMaximumDevicesPerUser(), func(ud updateDevice) (ID, int64, bool) {
		if ud.Type != updateDeviceTypeRevoke || !allowedTargets[ud.Target] {
			return NilID, 0, false
		}
		return ud.ID, ud.Timestamp, true
	})

	fromPeer := peer != NilID && peer != b.localDeviceID
	for _, rev := range revocations {
		br, firstTimeSeeing := b.handleUpdateDevice(peer, rev.sig.Payload, rev.sig, false)
		if br == nil {
			continue
		}
		if fromPeer {
			go b.sendAck(peer, typeUpdateDevice, br.GetID())
			b.markDeliveredTo(br, peer)
		}
		if firstTimeSeeing {
			b.broadcast(br)
		}
	}
}
