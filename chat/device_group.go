package chat

import (
	log "github.com/sirupsen/logrus"
)

type mutualDeviceSignature struct {
	DeviceOne        device
	DeviceTwo        device
	IntroductionHash []byte
	OneSignsTwo      []byte
	TwoSignsOne      []byte
}

type deviceGroup struct {
	signatures []mutualDeviceSignature
}

type node struct {
	walked      bool
	connections []*node
}

func dfs(n *node) {
	n.walked = true

	for _, connection := range n.connections {
		if !connection.walked {
			dfs(connection)
		}
	}
}

// Maximum number of devices that can ever be associated with a profile for the lifetime of that profile
const maximumDevicesPerUser = 1024

// A new device can be added to a device group if:
//  1. it belongs to the user, its ID matches its signing key, its self-signature is valid, and it carries >=1 valid listener
//  2. it doesn't already exist
//  3. adding it wouldn't put the device group over the size limit
//  4. the new device has a valid mutual signature with an existing device
//  5. if the existing device is revoked, its revoke explicitly retains this new device
func (b *Bounce) isValidAddition(u user, dev device) bool {
	if !idMatchesContent(&dev) {
		log.WithFields(log.Fields{
			"user":   u.ID,
			"device": dev.ID,
		}).Warn("rejecting device addition because the device ID does not match its signing key")
		return false
	}
	if !b.hasValidSelfSignature(dev) {
		log.WithFields(log.Fields{
			"user":   u.ID,
			"device": dev.ID,
		}).Warn("rejecting device addition because its self-signature is invalid")
		return false
	}
	if _, _, err := b.extractVerifiedCarriedListeners(dev.ID, dev.SignatureGeneration, dev.PublicSigningKey, dev.CarriedAddListeners); err != nil {
		log.WithFields(log.Fields{
			"user":   u.ID,
			"device": dev.ID,
			"error":  err.Error(),
		}).Warn("rejecting device addition because it does not carry at least one valid listener")
		return false
	}

	// New device must belong to the user
	if dev.UserID != u.ID {
		log.WithFields(log.Fields{
			"user":   u.ID,
			"device": dev.ID,
			"owner":  dev.UserID,
		}).Warn("rejecting device addition because the device belongs to another user")
		return false
	}

	// New device should not already exist
	if existing, exists := b.getDeviceByID(dev.ID); exists {
		if existing.UserID == u.ID {
			log.WithFields(log.Fields{
				"user":   u.ID,
				"device": dev.ID,
			}).Warn("rejecting device addition because the device is already one of the user's devices")
		} else {
			log.WithFields(log.Fields{
				"user":   u.ID,
				"device": dev.ID,
				"owner":  existing.UserID,
			}).Warn("rejecting device addition because the device already belongs to another user")
		}
		return false
	}

	// Load any devices that are part of this user from the database
	storedDevices := []device{}
	b.database.Preload("Signature").Where("user_id = ?", u.ID).Find(&storedDevices)
	knownDevices := map[ID]device{}
	for _, known := range u.Devices {
		if known.ID != dev.ID {
			knownDevices[known.ID] = known
		}
	}
	for _, stored := range storedDevices {
		knownDevices[stored.ID] = stored
	}

	// New device must not exceed cap on number of devices
	if len(knownDevices) >= maximumDevicesPerUser {
		log.WithFields(log.Fields{
			"user":    u.ID,
			"device":  dev.ID,
			"devices": len(knownDevices),
		}).Warn("rejecting device addition because the user has the maximum number of devices")
		return false
	}

	// Do not allow additions to empty device groups
	if len(knownDevices) == 0 {
		log.WithFields(log.Fields{
			"user":   u.ID,
			"device": dev.ID,
		}).Warn("rejecting device addition for a user with no devices")
		return false
	}

	// New device must carry a signature from an existing device
	if dev.Signature == nil {
		log.WithFields(log.Fields{
			"user":   u.ID,
			"device": dev.ID,
		}).Warn("rejecting device addition because the device does not have an introduction signature and is not the original device")
		return false
	}
	introducer, known := knownDevices[dev.Signature.PreexistingDevice]
	if !known {
		log.WithFields(log.Fields{
			"user":       u.ID,
			"device":     dev.ID,
			"introducer": dev.Signature.PreexistingDevice,
		}).Warn("rejecting device addition because it was introduced by a device that is not one of the user's devices")
		return false
	}

	// A revoked introducer's keep list, not the new device's claimed timestamp, controls admission
	if introducer.RevokedAt != 0 && !b.deviceIntroductionAllowed(dev) {
		log.WithFields(log.Fields{
			"user":       u.ID,
			"device":     dev.ID,
			"introducer": introducer.ID,
		}).Warn("rejecting device addition because it was not retained by the revoked introducer")
		return false
	}

	// Verify the mutual signature
	introducerSignsNew := verifyWithDeviceKey(introducer.SignatureGeneration, introducer.PublicSigningKey, deviceIntroductionHash(dev), dev.Signature.SignatureOfNewDevice, deviceIntroductionContext)
	newSignsIntroducer := verifyWithDeviceKey(dev.SignatureGeneration, dev.PublicSigningKey, deviceIntroductionRequestHash(dev.ID, introducer.ID), dev.Signature.SignatureOfPreexistingDevice, deviceIntroductionContext)
	if !introducerSignsNew || !newSignsIntroducer {
		log.WithFields(log.Fields{
			"user":       u.ID,
			"device":     dev.ID,
			"introducer": introducer.ID,
		}).Warn("rejecting device addition because an introduction signature is invalid")
		return false
	}

	return true
}

// Check if the devices belonging to this user constitute a valid device group
func (b *Bounce) hasValidDeviceGroup(u user) bool {
	dg := &deviceGroup{}
	var originalDevice *device
	signers := map[ID]bool{}

	if len(u.Devices) == 0 {
		return false
	}

	byID := map[ID]device{}
	carriedSet := map[ID]bool{}
	for _, dev := range u.Devices {
		if _, dup := byID[dev.ID]; dup {
			return false
		}
		byID[dev.ID] = dev
		carriedSet[dev.ID] = true
	}

	preexistingDevices := []device{}
	if err := b.database.Preload("Signature").Preload("Listeners").Where("user_id = ?", u.ID).Find(&preexistingDevices).Error; err != nil {
		log.WithFields(log.Fields{
			"user":  u.ID,
			"error": err.Error(),
		}).Fatal("database error loading existing devices for device group validation")
	}
	revokedTimes := map[ID]int64{}
	storedHasListeners := map[ID]bool{}
	for _, dev := range preexistingDevices {
		if _, present := byID[dev.ID]; !present {
			byID[dev.ID] = dev
			u.Devices = append(u.Devices, dev)
		}
		revokedTimes[dev.ID] = dev.RevokedAt
		storedHasListeners[dev.ID] = len(dev.Listeners) > 0
	}
	for _, dev := range u.Devices {
		if _, ok := revokedTimes[dev.ID]; !ok {
			revokedTimes[dev.ID] = 0
		}
	}

	if len(byID) > maximumDevicesPerUser {
		log.WithFields(log.Fields{
			"user":    u.ID,
			"devices": len(byID),
		}).Warn("a device group is invalid because it has more than the maximum number of devices")
		return false
	}

	for _, dev := range u.Devices {
		if dev.UserID != u.ID {
			return false
		}
		if !idMatchesContent(&dev) {
			log.WithFields(log.Fields{
				"user":   u.ID,
				"device": dev.ID,
			}).Warn("a device group is invalid because a device ID does not match its signing key")
			return false
		}
		if !b.hasValidSelfSignature(dev) {
			log.WithFields(log.Fields{
				"user":   u.ID,
				"device": dev.ID,
			}).Warn("a device group is invalid because a device self-signature is invalid")
			return false
		}
		// Every carried device must carry >=1 valid verified listener (already-stored devices merged from DB
		// were verified when saved and already have listener rows in DB).
		if carriedSet[dev.ID] {
			if _, _, err := b.extractVerifiedCarriedListeners(dev.ID, dev.SignatureGeneration, dev.PublicSigningKey, dev.CarriedAddListeners); err != nil {
				log.WithFields(log.Fields{
					"user":   u.ID,
					"device": dev.ID,
					"error":  err.Error(),
				}).Warn("a device group is invalid because a carried device does not carry valid listeners")
				return false
			}
		} else if !storedHasListeners[dev.ID] {
			return false
		}

		if dev.Signature != nil {
			introducer, exists := byID[dev.Signature.PreexistingDevice]
			if !exists {
				log.WithFields(log.Fields{
					"signer": dev.Signature.PreexistingDevice,
				}).Warn("introducer device missing from device group")
				return false
			}
			dg.signatures = append(
				dg.signatures,
				mutualDeviceSignature{
					DeviceOne:        dev,
					DeviceTwo:        introducer,
					IntroductionHash: deviceIntroductionHash(dev),
					OneSignsTwo:      dev.Signature.SignatureOfPreexistingDevice,
					TwoSignsOne:      dev.Signature.SignatureOfNewDevice,
				},
			)
			signers[dev.Signature.PreexistingDevice] = true

			// Make sure no devices were added by revoked devices
			signerRevokedTime, ok := revokedTimes[dev.Signature.PreexistingDevice]
			if !ok {
				log.WithFields(log.Fields{
					"signer": dev.Signature.PreexistingDevice,
				}).Warn("no revoked time for device that added another device to a device group")
				return false
			}
			if signerRevokedTime != 0 && signerRevokedTime < dev.Timestamp {
				log.WithFields(log.Fields{
					"user": u.ID,
				}).Warn("a device group is invalid because a device was added by another device that had already been revoked")
				return false
			}
		} else {
			if originalDevice != nil {
				// Only one original device can lack an introduction
				log.WithFields(log.Fields{
					"user": u.ID,
				}).Warn("a device group is invalid because it has more than one original device")
				return false
			} else {
				orig := dev
				originalDevice = &orig
			}
		}
	}

	if originalDevice == nil {
		log.WithFields(log.Fields{
			"user": u.ID,
		}).Warn("a device group is invalid because it has no original device")
		return false
	}
	if !userIDMatchesOriginalDevice(u.ID, *originalDevice) {
		log.WithFields(log.Fields{
			"user":            u.ID,
			"original_device": originalDevice.ID,
		}).Warn("a device group is invalid because the user ID is not derived from its original device")
		return false
	}

	// A group of one device with no introductions is valid
	if len(dg.signatures) == 0 && len(u.Devices) == 1 {
		return true
	}

	// The original device that has no introduction signature must have been used to
	// sign at least one of the other devices
	if _, present := signers[originalDevice.ID]; !present {
		log.WithFields(log.Fields{
			"original_device": originalDevice.ID,
			"device_count":    len(u.Devices),
			"user":            u.ID,
		}).Warn("a device group is invalid because the original device did not sign any of the other devices")
		return false
	}

	sample := NilID
	graph := map[ID]*node{}
	for _, signature := range dg.signatures {
		if sample == NilID {
			sample = signature.DeviceOne.ID
		}

		// Verify both directions of the mutual signature
		oneSignsTwo := verifyWithDeviceKey(
			signature.DeviceOne.SignatureGeneration,
			signature.DeviceOne.PublicSigningKey,
			deviceIntroductionRequestHash(signature.DeviceOne.ID, signature.DeviceTwo.ID),
			signature.OneSignsTwo,
			deviceIntroductionContext,
		)
		twoSignsOne := verifyWithDeviceKey(
			signature.DeviceTwo.SignatureGeneration,
			signature.DeviceTwo.PublicSigningKey,
			signature.IntroductionHash,
			signature.TwoSignsOne,
			deviceIntroductionContext,
		)
		if !oneSignsTwo || !twoSignsOne {
			log.WithFields(log.Fields{
				"device_one": signature.DeviceOne.ID,
				"device_two": signature.DeviceTwo.ID,
			}).Warn("invalid mutual signature in device group")
			return false
		}

		// Build the graph
		nodeOne, ok := graph[signature.DeviceOne.ID]
		if !ok {
			nodeOne = &node{walked: false, connections: []*node{}}
			graph[signature.DeviceOne.ID] = nodeOne
		}
		nodeTwo, ok := graph[signature.DeviceTwo.ID]
		if !ok {
			nodeTwo = &node{walked: false, connections: []*node{}}
			graph[signature.DeviceTwo.ID] = nodeTwo
		}
		nodeOne.connections = append(nodeOne.connections, nodeTwo)
		nodeTwo.connections = append(nodeTwo.connections, nodeOne)
	}

	if sample == NilID {
		return false
	}

	// Walk the graph to ensure all nodes are reachable from any node
	dfs(graph[sample])
	for _, n := range graph {
		if !n.walked {
			return false
		}
	}

	return true
}
