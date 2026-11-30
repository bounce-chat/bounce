package chat

import (
	"encoding/binary"
	"sync"

	log "github.com/sirupsen/logrus"
	"github.com/zeebo/blake3"
)

const maxVerifiedDeviceSignatureCacheEntries = 65536

var verifiedDeviceSignaturesMutex sync.RWMutex
var verifiedDeviceSignatures = map[[32]byte]struct{}{}

// verifyDeviceSignature verifies a device signature and memoizes valid results.  Cryptographic signature
// validity is immutable, so caching valid (network, signer, message, signature) tuples eliminates repeated
// ed25519 verifications during consensus reloads while keeping revocation, ownership, and graph checks dynamic.
func (b *Bounce) verifyDeviceSignature(signer string, message, signature []byte) bool {
	if signer == "" || len(signature) == 0 {
		return false
	}

	hasher := blake3.New()
	netName := b.network.Name()
	receiver := b.network.Address()
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(netName))))
	hasher.Write([]byte(netName))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(receiver))))
	hasher.Write([]byte(receiver))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(signer))))
	hasher.Write([]byte(signer))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(message))))
	hasher.Write(message)
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(signature))))
	hasher.Write(signature)
	var key [32]byte
	hasher.Sum(key[:0])

	verifiedDeviceSignaturesMutex.RLock()
	_, cached := verifiedDeviceSignatures[key]
	verifiedDeviceSignaturesMutex.RUnlock()
	if cached {
		return true
	}

	if !b.network.VerifySignature(signer, message, signature) {
		return false
	}

	verifiedDeviceSignaturesMutex.Lock()
	if len(verifiedDeviceSignatures) >= maxVerifiedDeviceSignatureCacheEntries {
		verifiedDeviceSignatures = make(map[[32]byte]struct{}, maxVerifiedDeviceSignatureCacheEntries/2)
	}
	verifiedDeviceSignatures[key] = struct{}{}
	verifiedDeviceSignaturesMutex.Unlock()
	return true
}

type mutualDeviceSignature struct {
	DeviceOne        string
	DeviceTwo        string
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
//  1. it belongs to the user and its key signed its canonical ID
//  2. it doesn't already exist
//  3. adding it wouldn't put the device group over the size limit
//  4. the new device has a valid mutual signature with an existing device
//  5. if the existing device is revoked, its revoke explicitly retains this new device
func (b *Bounce) isValidAddition(u user, dev device) bool {
	// New device must have ID generated from content
	if !idMatchesContent(&dev) {
		log.WithFields(log.Fields{
			"user":   u.ID,
			"device": dev.ID,
		}).Warn("rejecting device addition because the device ID is not generated from its content")
		return false
	}
	if !b.hasValidSelfSignature(dev) {
		log.WithFields(log.Fields{
			"user":   u.ID,
			"device": dev.ID,
		}).Warn("rejecting device addition because its self-signature is invalid")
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
	if existing, exists := b.getDeviceFromAddress(dev.Address); exists {
		if existing.UserID == u.ID {
			log.WithFields(log.Fields{
				"user":    u.ID,
				"device":  dev.ID,
				"address": dev.Address,
			}).Warn("rejecting device addition because the address is already one of the user's devices")
		} else {
			log.WithFields(log.Fields{
				"user":    u.ID,
				"device":  dev.ID,
				"address": dev.Address,
				"owner":   existing.UserID,
			}).Warn("rejecting device addition because the address is already a device of another user")
		}
		return false
	}

	// Load any devices that are part of this user from the database
	storedDevices := []device{}
	b.database.Where("user_id = ?", u.ID).Find(&storedDevices)
	knownDevices := map[string]device{}
	for _, known := range u.Devices {
		if known.Address != dev.Address {
			knownDevices[known.Address] = known
		}
	}
	for _, stored := range storedDevices {
		knownDevices[stored.Address] = stored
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
			"introducer": introducer.Address,
		}).Warn("rejecting device addition because it was not retained by the revoked introducer")
		return false
	}

	// Verify the mutual signature
	introducerSignsNew := b.verifyDeviceSignature(introducer.Address, deviceIntroductionHash(dev), dev.Signature.SignatureOfNewDevice)
	newSignsIntroducer := b.verifyDeviceSignature(dev.Address, deviceIntroductionRequestHash(dev.Address, introducer.Address), dev.Signature.SignatureOfPreexistingDevice)
	if !introducerSignsNew || !newSignsIntroducer {
		log.WithFields(log.Fields{
			"user":       u.ID,
			"device":     dev.ID,
			"introducer": introducer.Address,
		}).Warn("rejecting device addition because an introduction signature is invalid")
		return false
	}

	return true
}

// Check if the devices belonging to this user constitute a valid device group
func (b *Bounce) hasValidDeviceGroup(u user) bool {
	dg := &deviceGroup{}
	var originalDevice *device
	signers := map[string]bool{}

	if len(u.Devices) == 0 {
		return false
	}

	seen := map[string]bool{}
	for _, dev := range u.Devices {
		seen[dev.Address] = true
	}
	preexistingDevices := []device{}
	if err := b.database.Preload("Signature").Where("user_id = ?", u.ID).Find(&preexistingDevices).Error; err != nil {
		log.WithFields(log.Fields{
			"user":  u.ID,
			"error": err.Error(),
		}).Fatal("database error loading existing devices for device group validation")
	}
	revokedTimes := map[string]int64{}
	for _, dev := range preexistingDevices {
		if !seen[dev.Address] {
			seen[dev.Address] = true
			u.Devices = append(u.Devices, dev)
		}
		revokedTimes[dev.Address] = dev.RevokedAt
	}
	for _, dev := range u.Devices {
		if _, ok := revokedTimes[dev.Address]; !ok {
			revokedTimes[dev.Address] = dev.RevokedAt
		}
	}

	if len(seen) > maximumDevicesPerUser {
		log.WithFields(log.Fields{
			"user":    u.ID,
			"devices": len(seen),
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
			}).Warn("a device group is invalid because a device ID is not generated from its content")
			return false
		}
		if !b.hasValidSelfSignature(dev) {
			log.WithFields(log.Fields{
				"user":   u.ID,
				"device": dev.ID,
			}).Warn("a device group is invalid because a device self-signature is invalid")
			return false
		}

		if dev.Signature != nil {
			dg.signatures = append(
				dg.signatures,
				mutualDeviceSignature{
					DeviceOne:        dev.Address,
					DeviceTwo:        dev.Signature.PreexistingDevice,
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
	if _, present := signers[originalDevice.Address]; !present {
		log.WithFields(log.Fields{
			"original_device": originalDevice.Address,
			"device_count":    len(u.Devices),
			"user":            u.ID,
		}).Warn("a device group is invalid because the original device did not sign any of the other devices")
		return false
	}

	sample := ""
	nodes := map[string]*node{}
	for _, pair := range dg.signatures {
		// Verify that the signatures are valid
		validSignature := b.verifyDeviceSignature(pair.DeviceOne, deviceIntroductionRequestHash(pair.DeviceOne, pair.DeviceTwo), pair.OneSignsTwo)
		if !validSignature {
			log.WithFields(log.Fields{
				"user":           u.ID,
				"signing_device": pair.DeviceOne,
				"target_device":  pair.DeviceTwo,
			}).Warn("a device group is invalid because of an invalid signature")
			return false
		}
		validSignature = b.verifyDeviceSignature(pair.DeviceTwo, pair.IntroductionHash, pair.TwoSignsOne)
		if !validSignature {
			log.WithFields(log.Fields{
				"user":           u.ID,
				"signing_device": pair.DeviceTwo,
				"target_device":  pair.DeviceOne,
			}).Warn("a device group is invalid because of an invalid signature")
			return false
		}

		// Create a node for this device if it doesn't exist
		if _, exists := nodes[pair.DeviceOne]; !exists {
			nodes[pair.DeviceOne] = &node{}
		}
		if _, exists := nodes[pair.DeviceTwo]; !exists {
			nodes[pair.DeviceTwo] = &node{}
		}

		// Bidirectionally link them
		nodes[pair.DeviceOne].connections = append(
			nodes[pair.DeviceOne].connections,
			nodes[pair.DeviceTwo],
		)
		nodes[pair.DeviceTwo].connections = append(
			nodes[pair.DeviceTwo].connections,
			nodes[pair.DeviceOne],
		)

		// Get a starting point for the DFS
		sample = pair.DeviceOne
	}

	dfs(nodes[sample])

	for _, n := range nodes {
		if !n.walked {
			log.WithFields(log.Fields{
				"user": u.ID,
			}).Warn("a device group is invalid because the devices do not create a connected graph")
			return false
		}
	}
	return true
}
