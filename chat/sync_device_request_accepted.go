package chat

import (
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// A sync device request accepted frame is sent from an offer device to a requester device when it is approving the requester
// device as a new sync device.  It contains the full profile that the requester device is being added to, this includes the
// requester device in the device group.
type syncDeviceRequestAccepted struct {
	Profile           user
	KEMGeneration     uint32
	PrivateKEMKey     []byte
	PublicKEMKey      []byte
	SigningGeneration uint32
	PrivateSigningKey []byte
	PublicSigningKey  []byte
	KeyHistory        []keySet
	Settings          *profileSettings
	References        bool // TODO: just send the actual offer in here?
	ReferenceCount    int  // initial-sync frame count estimate for the progress bar
}

func (sdra *syncDeviceRequestAccepted) getType() uint16 {
	return typeSyncDeviceRequestAccepted
}

func (sdra *syncDeviceRequestAccepted) getPayload() []byte {
	bytes, err := msgpack.Marshal(sdra)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal sync device request accepted")
	}
	return bytes
}

func (b *Bounce) handleSyncDeviceRequestAccepted(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	// Make sure we've sent a sync request to this peer before, and note how many requests have been cancelled as of
	// that moment, so that one cancelled while this answer is being checked is seen before the profile is saved
	b.pairing.syncRequestCancelMutex.Lock()
	expected := b.pairing.pendingSyncRequests.isExpectedFrom(peer.String())
	cancelled := b.pairing.syncRequestsCancelled
	b.pairing.syncRequestCancelMutex.Unlock()
	if !expected {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("ignoring sync device request accepted from a peer we did not recently make a sync request to")
		return nil, false
	}

	// Make sure a profile doesn't already exist.  This comes before anything that tells the UI the answer was refused,
	// so that nothing arriving after this device has its profile can raise that
	_, exists := b.currentUser()
	if exists {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("peer sent a sync device request accepted after a profile exists")
		return nil, false
	}

	// From here on the device we asked has answered, and the user is waiting on that answer.  An answer that cannot be
	// used is refused out loud: the usual cause is a device running another version, or one whose profile was made by
	// one, and with only a log line the user is left looking at a pairing that never finishes.

	// Unmarshal the payload
	var sdra syncDeviceRequestAccepted
	err := unmarshalMsgpack(payload, &sdra)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling sync device request accepted")
		b.emit(SyncDeviceProfileRefused{Reason: "its answer could not be read"})
		return nil, false
	}

	if !validSigningPrivateKey(sdra.SigningGeneration, sdra.PrivateSigningKey) || !validSigningPublicKey(sdra.SigningGeneration, sdra.PublicSigningKey) || !validKEMPrivateKey(sdra.KEMGeneration, sdra.PrivateKEMKey) || !validKEMPublicKey(sdra.KEMGeneration, sdra.PublicKEMKey) {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Error("sdra contains invalid key sizes")
		b.emit(SyncDeviceProfileRefused{Reason: "its keys are not valid"})
		return nil, false
	}

	// Profile is excluded in msgpack, make sure it is set here
	sdra.Profile.Profile = true
	sdra.Profile.KEMGeneration = sdra.KEMGeneration
	sdra.Profile.PrivateKEMKey = sdra.PrivateKEMKey
	sdra.Profile.PublicKEMKey = sdra.PublicKEMKey
	sdra.Profile.SigningGeneration = sdra.SigningGeneration
	sdra.Profile.PrivateSigningKey = sdra.PrivateSigningKey
	sdra.Profile.PublicSigningKey = sdra.PublicSigningKey

	// Make sure the profile has valid fields
	if err := validUserRecord(sdra.Profile); err != nil {
		log.WithFields(log.Fields{
			"peer":  peer,
			"error": err.Error(),
		}).Error("sdra contains invalid profile record")
		b.emit(SyncDeviceProfileRefused{Reason: "its profile is not valid: " + err.Error()})
		return nil, false
	}

	// The offer device cannot sign for us. Complete our provisional record before validating the whole device group.
	localDeviceIndex := -1
	for i := range sdra.Profile.Devices {
		dev := &sdra.Profile.Devices[i]
		if dev.ID != b.localDeviceID {
			continue
		}
		if localDeviceIndex != -1 || !idMatchesContent(dev) || dev.Signature == nil || dev.Signature.PreexistingDevice != peer {
			log.WithFields(log.Fields{
				"peer": peer,
			}).Warn("rejecting sync device request accepted with an invalid provisional device")
			b.emit(SyncDeviceProfileRefused{Reason: "the record it made for this device is not valid"})
			return nil, false
		}
		localDeviceIndex = i
		b.signDevice(dev)
	}
	if localDeviceIndex == -1 {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("rejecting sync device request accepted that does not contain this device in the device group")
		b.emit(SyncDeviceProfileRefused{Reason: "its profile does not include this device"})
		return nil, false
	}
	if !b.hasValidDeviceGroup(sdra.Profile) {
		log.Error("sdra contains profile with invalid device group")
		b.emit(SyncDeviceProfileRefused{Reason: "a device in its profile is not valid"})
		return nil, false
	}

	// The offer device must be in the group as our introducer
	peerFound := false
	for _, dev := range sdra.Profile.Devices {
		if dev.ID == peer {
			peerFound = true
		}
	}
	if !peerFound {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("rejecting sync device request accepted that does not contain the peer in the device group")
		b.emit(SyncDeviceProfileRefused{Reason: "its profile does not include the device that answered"})
		return nil, false
	}

	// Pre-extract verified listeners for every device so we can persist them atomically with the profile.
	type verifiedDeviceListeners struct {
		updates   []carriedListenerUpdate
		listeners []listener
	}
	allListeners := make([]verifiedDeviceListeners, 0, len(sdra.Profile.Devices))
	for _, dev := range sdra.Profile.Devices {
		updates, listeners, err := b.extractVerifiedCarriedListeners(dev.ID, dev.SignatureGeneration, dev.PublicSigningKey, dev.CarriedAddListeners)
		if err != nil {
			log.WithFields(log.Fields{
				"peer":   peer,
				"device": dev.ID,
				"error":  err.Error(),
			}).Warn("rejecting sync device request accepted with invalid carried listeners")
			b.emit(SyncDeviceProfileRefused{Reason: "a device in its profile has invalid listeners"})
			return nil, false
		}
		for i := range updates {
			updates[i].update.Author = sdra.Profile.ID
		}
		allListeners = append(allListeners, verifiedDeviceListeners{updates: updates, listeners: listeners})
	}

	// Save the new profile
	if sdra.Settings == nil {
		sdra.Settings = defaultProfileSettings()
	}
	sdra.Profile.ProfileSettings = sdra.Settings
	sdra.Profile.OpenDM = true
	sdra.Profile.IntroductionMethod = userIntroductionProfile
	introTime := time.Now().Unix()
	for _, dev := range sdra.Profile.Devices {
		if dev.Signature == nil && dev.Timestamp > 0 {
			introTime = dev.Timestamp
			break
		}
	}
	sdra.Profile.IntroductionTime = introTime
	b.pairing.syncRequestCancelMutex.Lock()
	if b.pairing.syncRequestsCancelled != cancelled {
		b.pairing.syncRequestCancelMutex.Unlock()
		log.WithFields(log.Fields{
			"peer": peer,
		}).Info("ignoring the answer to a sync device request that was cancelled while the answer was being checked")
		return nil, false
	}
	err = b.database.Transaction(func(tx *gorm.DB) error {
		for _, vl := range allListeners {
			if err := b.persistCarriedListeners(tx, vl.updates, vl.listeners); err != nil {
				return err
			}
		}
		return tx.Create(&sdra.Profile).Error
	})
	b.pairing.syncRequestCancelMutex.Unlock()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error saving new sync profile")
	}

	// Stamp our profile ID as the Author on any local addListener updateDevice row(s) created before syncing.
	_ = b.database.Table("update_devices").
		Where("target = ? AND type = ? AND author = ?", b.localDeviceID, updateDeviceTypeAddListener, NilID).
		Update("author", sdra.Profile.ID).Error

	for _, imageID := range sdra.Profile.images() {
		b.activateReferencedFile(imageID)
	}
	b.storeUserKeyHistory(keySet{
		SigningGeneration: sdra.SigningGeneration,
		PublicSigningKey:  sdra.PublicSigningKey,
		PrivateSigningKey: sdra.PrivateSigningKey,
		KEMGeneration:     sdra.KEMGeneration,
		PublicKEMKey:      sdra.PublicKEMKey,
		PrivateKEMKey:     sdra.PrivateKEMKey,
	})
	for _, hist := range sdra.KeyHistory {
		if validKeySet(hist) {
			b.storeUserKeyHistory(hist)
		}
	}
	b.applyCarriedDeviceRevocations(peer, sdra.Profile)
	b.applyCarriedUserUpdates(peer, sdra.Profile)
	localDevice := sdra.Profile.Devices[localDeviceIndex]
	b.attachDeviceListeners(&localDevice)
	b.broadcast(&localDevice)
	b.createAndShareDeviceKEMKey()

	// Collect the sync devices for the UI from the database so any carried revocations are reflected
	var storedDevices []device
	err = b.database.Preload("Listeners").Where("user_id = ?", sdra.Profile.ID).Find(&storedDevices).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error loading sync devices after applying carried revocations")
	}
	var devices []Device
	for _, dev := range storedDevices {
		if dev.RevokedAt == 0 {
			syncDev := Device{
				ID:        dev.ID,
				Name:      dev.Name,
				Listeners: listenersToUI(dev.Listeners),
				CreatedAt: dev.Timestamp,
				Local:     dev.ID == b.localDeviceID,
				Online:    dev.ID == peer,
			}
			if peer == dev.ID {
				syncDev.LastSeen = time.Now().Unix()
			}
			devices = append(devices, syncDev)
		} else {
			b.devicePool.revokedMutex.Lock()
			b.devicePool.revokedDevices[dev.ID] = true
			b.devicePool.revokedMutex.Unlock()
		}
	}

	// Mark that we're now waiting for a catch up for this device before emitting the event or auditing peers
	if sdra.References {
		b.setWaitingForInitialSyncFrom(peer)
		if sdra.ReferenceCount > 0 {
			b.noteInitialSyncOffered(sdra.ReferenceCount)
		}
	}

	// Inform the UI of the accepted profile, its open self-DM, and its settings
	b.emit(
		SyncDeviceRequestAccepted{
			User:       sdra.Profile.exportedUser(),
			Devices:    devices,
			References: sdra.References,
		},
		SetDMState{
			ID: sdra.Profile.ID,
			State: DMState{
				Open:                           true,
				Retention:                      sdra.Settings.DefaultDMRetention,
				MutedUntil:                     0,
				OverrideReadReceiptSetting:     false,
				ReadReceiptsEnabled:            sdra.Settings.DefaultSendReadReceipts,
				OverrideTypingIndicatorSetting: false,
				TypingIndicatorsEnabled:        sdra.Settings.DefaultSendTypingIndicators,
			},
		},
		SetSettings{
			Settings: Settings{
				DefaultGroupRetention:          sdra.Settings.DefaultGroupRetention,
				DefaultSendReadReceipts:        sdra.Settings.DefaultSendReadReceipts,
				DefaultSendTypingIndicators:    sdra.Settings.DefaultSendTypingIndicators,
				NewGroupRestrictUserManagement: sdra.Settings.NewGroupRestrictUserManagement,
				NewGroupRestrictGroupEdits:     sdra.Settings.NewGroupRestrictGroupEdits,
				NewGroupRestrictPosting:        sdra.Settings.NewGroupRestrictPosting,
				AutoJoinGroups:                 sdra.Settings.AutoJoinGroups,
				DefaultDMRetention:             sdra.Settings.DefaultDMRetention,
			},
		},
	)

	// Connect to any other sync devices now
	b.auditPeers()
	b.updateUserOnlineStatus(peer)

	return nil, false
}
