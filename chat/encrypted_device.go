package chat

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/encryption"
	"github.com/mdp/qrterminal/v3"
	log "github.com/sirupsen/logrus"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const referenceOfferChallengeContext = "bounce-reference-offer-challenge"
const manageEncryptedDeviceContext = "bounce-manage-encrypted-device"

const wantToManageWindow = 5 * time.Minute

// EncryptedDevice is a running headless store-and-forward Bounce node.
type EncryptedDevice interface {
	// DeviceID returns this encrypted device's Bounce device ID.
	DeviceID() ID
	// SetupString returns the pairing string needed to claim this device, or "" if it is already claimed.
	SetupString() string
	// Wait blocks until the encrypted device stops (either via Shutdown or when all networks exit).
	Wait()
	// Shutdown stops the encrypted device cleanly.
	Shutdown()
}

func (b *Bounce) DeviceID() ID {
	return b.localDeviceID
}

func (b *Bounce) SetupString() string {
	b.encryptedHost.managementMutex.Lock()
	key := b.encryptedHost.setupKey
	b.encryptedHost.managementMutex.Unlock()
	if key == "" {
		return ""
	}
	return b.buildSyncString(key)
}

func (b *Bounce) Wait() {
	if b.lifecycle.allNetworksDone != nil {
		select {
		case <-b.lifecycle.allNetworksDone:
		case <-b.lifecycle.done:
		}
		return
	}
	<-b.lifecycle.done
}

type authorizedUser struct {
	ID                ID `gorm:"primary_key;"`
	SigningGeneration uint32
	SigningKey        []byte
}

// OpenEncryptedDevice opens and starts a headless encrypted store-and-forward device without installing
// OS signal handlers or printing to stdout. Callers can inspect SetupString(), wait with Wait(), and
// stop the node cleanly with Shutdown().
func OpenEncryptedDevice(networks []Network, platform Platform) (EncryptedDevice, error) {
	nets, err := validateNetworks(networks)
	if err != nil {
		return nil, err
	}
	registerLogNetworks(nets)
	installLogHooks(platform.ConfigDirectory)
	runningEngines.Add(1)

	b := &Bounce{
		encrypted:      true,
		platform:       platform,
		network:        nets[0],
		networks:       nets,
		referenceState: newReferenceState(),
		devicePool:     newDevicePool(),
		lifecycle: engineLifecycle{
			done:            make(chan struct{}),
			allNetworksDone: make(chan struct{}),
			handlerSlots:    make(chan struct{}, maximumRunningHandlersGlobal),
		},
		contacts:      newContactState(),
		pairing:       newPairingState(time.Duration(defaultAddUserOfferValidForSeconds)*time.Second, time.Duration(defaultSyncDeviceOfferValidForSeconds)*time.Second),
		ephemeral:     newEphemeralState(),
		files:         newFileState(),
		encryptedHost: newEncryptedHostState(true),
	}
	b.ensureOnlyOneInstance()

	// An encrypted device has nobody to ask for a password or a recovery code, so its key file is wrapped by the
	// keystore or by nothing, and an install that cannot be unlocked cannot be started at all.
	//
	// It is also never moved onto the keystore after its first run, as Open does for a user's install.  These run
	// on machines with nobody at them, and one that was started a single time from a desktop session would from
	// then on need that session's keyring to start at all.
	databaseFile := b.platform.ConfigDirectory + "/bounce.enc.db"
	isFreshInstall, err := isFreshInstallForMigrations(platform.ConfigDirectory, databaseFile)
	if err != nil {
		b.releaseInstance()
		runningEngines.Add(-1)
		return nil, err
	}
	kf, keys, err := unlock(platform, databaseFile, "")
	if err != nil {
		b.releaseInstance()
		runningEngines.Add(-1)
		return nil, err
	}
	if !kf.wrapped() {
		log.Warn("the data in this install is not protected on this device: it has no keystore")
	}

	databaseKey, networkKey := keys.databaseKey(), keys.networkKey()
	storageCtx := &storageMigrationContext{
		platform:     platform,
		keyFile:      kf,
		keys:         keys,
		databaseFile: databaseFile,
		networks:     b.networks,
		databaseKey:  databaseKey,
		networkKey:   networkKey,
	}
	if err := runStorageMigrations(storageCtx, encryptedStorageMigrations, isFreshInstall); err != nil {
		b.releaseInstance()
		runningEngines.Add(-1)
		return nil, err
	}
	databaseKey = storageCtx.databaseKey
	networkKey = storageCtx.networkKey

	isNewDB, err := b.openEncryptedDatabase(databaseKey)
	if err != nil {
		b.releaseInstance()
		runningEngines.Add(-1)
		return nil, err
	}
	for _, netProvider := range b.networks {
		netProvider.Load(b.platform.ConfigDirectory, networkKey)
	}
	b.ensureLocalListeners()
	b.openReferenceDatabase()
	if err := runEngineMigrations(b, networkKey, encryptedEngineMigrations, isNewDB); err != nil {
		if b.referenceDatabase != nil {
			if refDB, dbErr := b.referenceDatabase.DB(); dbErr == nil {
				refDB.Close()
			}
		}
		if sqlDB, dbErr := b.database.DB(); dbErr == nil {
			sqlDB.Close()
		}
		b.releaseInstance()
		runningEngines.Add(-1)
		return nil, err
	}

	b.background(b.recheckEncryptedBlobStorageSize)
	b.recheckUntrustedEncryptedFrameStorage()

	if !b.encryptedManagerProvisioned() {
		secretBytes := make([]byte, 16)
		rand.Read(secretBytes)
		b.encryptedHost.managementMutex.Lock()
		b.encryptedHost.setupKey = fmt.Sprintf("%x", secretBytes)
		b.encryptedHost.managementMutex.Unlock()
	}

	b.background(b.keepEncryptedDevicePruned)
	b.background(b.keepEncryptedChunksRequested)

	callbacks := NetworkCallbacks{
		NetworkOnline:  b.networkOnline,
		NetworkOffline: b.networkOffline,
	}
	var netWG sync.WaitGroup
	for _, netProvider := range b.networks {
		netWG.Add(1)
		go func(np Network) {
			defer netWG.Done()
			np.Start(callbacks)
		}(netProvider)
	}
	go func() {
		netWG.Wait()
		close(b.lifecycle.allNetworksDone)
	}()

	return b, nil
}

func StartEncryptedDevice(networks []Network, platform Platform) {
	ed, err := OpenEncryptedDevice(networks, platform)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("this encrypted device could not be started")
	}
	b := ed.(*Bounce)
	registerFatalShutdown(b)
	go b.handleInterrupts()

	if setupStr := ed.SetupString(); setupStr != "" {
		fmt.Println("Welcome to Bounce!  This encrypted device is currently unmanaged.  Use the following setup key on an existing device to manage this encrypted device:")
		fmt.Printf("\n%s\n\n", setupStr)
		config := qrterminal.Config{
			Level:     qrterminal.L,
			Writer:    os.Stdout,
			BlackChar: qrterminal.BLACK,
			WhiteChar: qrterminal.WHITE,
			QuietZone: 1,
		}
		qrterminal.GenerateWithConfig(setupStr, config)
		fmt.Print("\n\n")
	}

	ed.Wait()
}

// keepEncryptedDevicePruned is the encrypted device's housekeeping: what has expired is deleted, and what is only
// kept in memory about a peer goes once the peer has
func (b *Bounce) keepEncryptedDevicePruned() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-b.lifecycle.done:
			return
		case <-ticker.C:
		}
		b.pruneEncryptedDevice()
	}
}

func (b *Bounce) pruneEncryptedDevice() {
	now := time.Now().Unix()
	cutoff := time.Now().Add(-b.limits.getEncryptedHostRetention()).Unix()
	err := deleteEach[encryptedFrame](b.database, "(delete_at != 0 AND delete_at <= ?) OR (expires = ? AND saved_at < ?)", now, true, cutoff)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error pruning encrypted frames")
	}
	err = deleteEach[encryptedChunkStorageRequest](b.database, "(delete_at != 0 AND delete_at <= ?) OR (can_batch_delete = ? AND timestamp < ?)", now, true, cutoff)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error pruning encrypted chunk storage requests")
	}

	b.forgetDepartedPeers()

	// Pruning and other deletes do not adjust the in-memory untrusted storage size, so reload it
	b.recheckUntrustedEncryptedFrameStorage()
}

// forgetDepartedPeers drops what an encrypted device holds in memory about peers that are no longer connected: the
// key each proved, the mailboxes each asked for, and any challenge still open.  A peer that returns is challenged
// again and says again what it can read, so nothing here needs to outlive the connection.
func (b *Bounce) forgetDepartedPeers() {
	connected := func(peer ID) bool {
		b.devicePool.deviceMutex.Lock()
		rd, inPool := b.devicePool.devices[peer]
		b.devicePool.deviceMutex.Unlock()
		return inPool && rd.connectedSockets() > 0
	}

	b.encryptedHost.peerUserKeyMutex.Lock()
	for peer := range b.encryptedHost.peerUserKeys {
		if !connected(peer) {
			delete(b.encryptedHost.peerUserKeys, peer)
		}
	}
	b.encryptedHost.peerUserKeyMutex.Unlock()

	b.encryptedHost.peerMailboxLabelsMutex.Lock()
	for peer := range b.encryptedHost.peerMailboxLabels {
		if !connected(peer) {
			delete(b.encryptedHost.peerMailboxLabels, peer)
			delete(b.encryptedHost.peerMailboxGeneration, peer)
		}
	}
	b.encryptedHost.peerMailboxLabelsMutex.Unlock()

	b.encryptedHost.lastERORTimeMutex.Lock()
	for peer := range b.encryptedHost.lastERORTime {
		if !connected(peer) {
			delete(b.encryptedHost.lastERORTime, peer)
		}
	}
	b.encryptedHost.lastERORTimeMutex.Unlock()

	b.encryptedHost.referenceOfferChallengeMutex.Lock()
	for peer := range b.encryptedHost.referenceOfferChallengeTime {
		if !connected(peer) {
			delete(b.encryptedHost.referenceOfferChallengeTime, peer)
			delete(b.encryptedHost.referenceOfferChallengeMap, peer)
		}
	}
	b.encryptedHost.referenceOfferChallengeMutex.Unlock()
}

func (b *Bounce) openEncryptedDatabase(databaseKey []byte) (bool, error) {
	databasePath := b.platform.ConfigDirectory + "/bounce.enc.db"
	_, statErr := os.Stat(databasePath)
	isNewDB := errors.Is(statErr, os.ErrNotExist)
	databaseFile := databasePath + "?_key=" + sqlcipherKey(databaseKey)
	if testing.Testing() {
		databaseFile += "&_synchronous=OFF"
	}

	// Define a logger for gorm that uses logrus
	gormLogger := logger.New(
		gormLogWriter{},
		logger.Config{
			LogLevel:                  logger.Error,
			IgnoreRecordNotFoundError: true,
			ParameterizedQueries:      true,
		},
	)

	// Open the database
	var err error
	b.database, err = gorm.Open(sqlite.Open(databaseFile), &gorm.Config{
		TranslateError:                           true,
		Logger:                                   gormLogger,
		DisableForeignKeyConstraintWhenMigrating: true, // Use GORM hooks, not schema constraints
	})
	if err != nil {
		log.WithFields(log.Fields{
			"file":  databasePath,
			"error": err.Error(),
		}).Fatal("error opening database")
	}
	restrictDatabaseFiles(databasePath)
	b.requireEncryptedDatabase()
	dbCtx := context.WithValue(context.Background(), platformContextKey{}, b.platform)
	dbCtx = context.WithValue(dbCtx, bounceContextKey{}, b)
	b.database = b.database.WithContext(dbCtx)

	// Set max connections to 1 to avoid locks
	sqliteDB, err := b.database.DB()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error getting underlying database interface from gorm while opening database")
	}
	sqliteDB.SetMaxOpenConns(1)
	if !isNewDB {
		if err := checkDowngradeBeforeMigrate(sqliteDB, encryptedDatabaseMigrations, encryptedEngineMigrations); err != nil {
			sqliteDB.Close()
			return false, err
		}
		if err := runDatabaseMigrations(sqliteDB, encryptedDatabaseMigrations); err != nil {
			sqliteDB.Close()
			return false, err
		}
	}

	// Migrate
	err = b.database.AutoMigrate(
		&localDeviceIdentity{},
		&listener{},
		&updateDevice{},
		&deliveryRecord{},
		&authorizedUser{},
		&encryptedFrame{},
		&mailboxEntry{},
		&ownerMailbox{},
		&encryptedChunkOffer{},
		&encryptedChunkStorageRequest{},
		&encryptedChunkRecipient{},
		&signature{},
	)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error migrating the database")
	}
	if isNewDB {
		if err := stampDatabaseMigrationVersion(sqliteDB, latestDatabaseMigrationVersion(encryptedDatabaseMigrations)); err != nil {
			sqliteDB.Close()
			return false, err
		}
	}

	b.ensureLocalDeviceIdentity()

	// Find any encrypted storage requests that were downloaded and have had their data deleted and remove them
	var srs []encryptedChunkStorageRequest
	err = b.database.Where("downloaded = ?", true).Find(&srs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error finding downloaded encrypted chunk storage requests")
	}
	for _, sr := range srs {
		path := b.platform.ConfigDirectory + "/blobs/" + sr.Hash
		_, err := os.Stat(path)
		if err != nil {
			log.WithFields(log.Fields{
				"path": path,
			}).Warn("removing downloaded storage request without file")
			b.database.Delete(&sr)
		}
	}
	return isNewDB, nil
}

func (b *Bounce) encryptedManagerProvisioned() bool {
	if !b.encrypted {
		return false
	}

	var au authorizedUser
	err := b.database.First(&au).Error
	return err == nil
}

// validManagementSigningKey reports whether a signing public key under sigGen is usable as the key of the user
// who manages an encrypted device.
func validManagementSigningKey(sigGen uint32, signingKey []byte) bool {
	return validSigningPublicKey(sigGen, signingKey)
}

const encryptedDeviceBindingDomain = "bounce-encrypted-device-binding:"

type addEncryptedDevicePayload struct {
	SignatureGeneration uint32
	PublicSigningKey    []byte
	CarriedAddListeners [][]byte
	Signature           []byte
}

func encryptedDeviceBindingHash(deviceID ID, userID ID) []byte {
	hasher := newHasher()
	hasher.Write([]byte(encryptedDeviceBindingDomain))
	hasher.Write(deviceID[:])
	hasher.Write(userID[:])
	return hasher.Sum(nil)
}

func parseAddEncryptedDevicePayload(data []byte) (addEncryptedDevicePayload, ID, error) {
	var p addEncryptedDevicePayload
	if err := unmarshalMsgpack(data, &p); err != nil {
		return addEncryptedDevicePayload{}, NilID, err
	}
	if !validDeviceSigningPublicKey(p.SignatureGeneration, p.PublicSigningKey) {
		return addEncryptedDevicePayload{}, NilID, errInvalidDeviceSigningKey
	}
	deviceID := deviceIDFromSigningKey(p.SignatureGeneration, p.PublicSigningKey)
	if deviceID == NilID {
		return addEncryptedDevicePayload{}, NilID, errInvalidDeviceSigningKey
	}
	if len(p.CarriedAddListeners) == 0 {
		return addEncryptedDevicePayload{}, NilID, errDeviceHasNoValidListeners
	}
	if len(p.CarriedAddListeners) > maximumListenersPerDevice {
		return addEncryptedDevicePayload{}, NilID, errTooManyListeners
	}
	if len(p.Signature) == 0 {
		return addEncryptedDevicePayload{}, NilID, errInvalidEncryptedDeviceSignature
	}
	return p, deviceID, nil
}

type encryptedDeviceManagementRequest struct {
	UserID            ID
	Secret            string
	SigningGeneration uint32
	SigningKey        []byte
}

func (edmr *encryptedDeviceManagementRequest) getType() uint16 {
	return typeEncryptedDeviceManagementRequest
}

func (edmr *encryptedDeviceManagementRequest) getPayload() []byte {
	payload, err := msgpack.Marshal(edmr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal encrypted device management request")
	}
	return payload
}

func (b *Bounce) handleEncryptedDeviceManagementRequest(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	b.encryptedHost.managementMutex.Lock()
	defer b.encryptedHost.managementMutex.Unlock()

	if b.encryptedManagerProvisioned() {
		go b.sendDirect(peer, &encryptedDeviceManagementResponse{Accepted: false})
		return nil, false
	}

	var edmr encryptedDeviceManagementRequest
	err := unmarshalMsgpack(payload, &edmr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling encrypted device management request")
		return nil, false
	}

	// This is the key every later proof of ownership and management action is checked against, so a key that could
	// never check anything is refused here rather than stored
	if edmr.UserID == NilID || !validManagementSigningKey(edmr.SigningGeneration, edmr.SigningKey) {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("invalid user ID or signing key in encrypted device management request")
		go b.sendDirect(peer, &encryptedDeviceManagementResponse{Accepted: false})
		return nil, false
	}

	if b.encryptedHost.setupKey != "" && subtle.ConstantTimeCompare([]byte(edmr.Secret), []byte(b.encryptedHost.setupKey)) == 1 {
		au := authorizedUser{
			ID:                NewID(),
			SigningGeneration: edmr.SigningGeneration,
			SigningKey:        edmr.SigningKey,
		}
		err = b.database.Create(&au).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error creating authorized user")
		}
		b.encryptedHost.setupKey = ""

		// If the claiming peer already answered the connection challenge before this request ran,
		// register any mailboxes it already asked for now that authorized_users holds its key.
		b.registerOwnerMailboxes(peer)

		sig := b.signAsLocalDevice(encryptedDeviceBindingHash(b.localDeviceID, edmr.UserID), encryptedDeviceBindContext)
		go b.sendDirect(peer, &encryptedDeviceManagementResponse{
			Accepted:            true,
			SignatureGeneration: b.localSigGen,
			PublicSigningKey:    b.localPublicSignKey,
			CarriedAddListeners: b.carriedAddListenersFor(b.localDeviceID),
			Signature:           sig,
		})
	} else {
		go b.sendDirect(peer, &encryptedDeviceManagementResponse{Accepted: false})
	}

	return nil, false
}

func (b *Bounce) RequestToManageEncryptedDevice(data string, actionID ID) {
	b.spawnTrackedAction(actionID, func() error {
		return b.requestToManageEncryptedDevice(data)
	})
}

func (b *Bounce) requestToManageEncryptedDevice(data string) error {
	currentUser, ok := b.currentUser()
	if !ok {
		log.Error("cannot manage encrypted device before profile creation")
		return errUserNotFound
	}

	endpoints, deviceID, secret, err := b.parseSyncString(data)
	if err != nil {
		return err
	}

	if _, err := b.dialSyncStringEndpoints(endpoints, deviceID); err != nil {
		if errors.Is(err, ErrIncompatibleProtocol) {
			return ErrIncompatibleProtocol
		}
		return errors.New("could not connect to device")
	}

	edmr := encryptedDeviceManagementRequest{
		UserID:            currentUser.ID,
		SigningGeneration: currentUser.SigningGeneration,
		SigningKey:        currentUser.PublicSigningKey,
		Secret:            secret,
	}

	b.encryptedHost.wantToManageMutex.Lock()
	if b.encryptedHost.wantToManage == nil {
		b.encryptedHost.wantToManage = map[ID]time.Time{}
	}
	for asked, at := range b.encryptedHost.wantToManage {
		if time.Since(at) > wantToManageWindow {
			delete(b.encryptedHost.wantToManage, asked)
		}
	}
	b.encryptedHost.wantToManage[deviceID] = time.Now()
	b.encryptedHost.wantToManageMutex.Unlock()

	go b.sendDirect(deviceID, &edmr)

	return nil
}

type encryptedDeviceManagementResponse struct {
	Accepted            bool
	SignatureGeneration uint32
	PublicSigningKey    []byte
	CarriedAddListeners [][]byte
	Signature           []byte
}

func (edmr *encryptedDeviceManagementResponse) getType() uint16 {
	return typeEncryptedDeviceManagementResponse
}

func (edmr *encryptedDeviceManagementResponse) getPayload() []byte {
	payload, err := msgpack.Marshal(edmr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal encrypted device management response")
	}
	return payload
}

func (b *Bounce) handleEncryptedDeviceManagementResponse(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	var edmr encryptedDeviceManagementResponse
	err := unmarshalMsgpack(payload, &edmr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling encrypted device management response")
		return nil, false
	}

	b.encryptedHost.wantToManageMutex.Lock()
	asked, ok := b.encryptedHost.wantToManage[peer]
	if ok && time.Since(asked) <= wantToManageWindow {
		delete(b.encryptedHost.wantToManage, peer)
	}
	b.encryptedHost.wantToManageMutex.Unlock()
	if !ok || time.Since(asked) > wantToManageWindow {
		log.Warn("received encrypted device management response from peer that we did not request to manage recently")
		return nil, false
	}

	if edmr.Accepted {
		if !validDeviceSigningPublicKey(edmr.SignatureGeneration, edmr.PublicSigningKey) ||
			deviceIDFromSigningKey(edmr.SignatureGeneration, edmr.PublicSigningKey) != peer ||
			!verifyWithDeviceKey(edmr.SignatureGeneration, edmr.PublicSigningKey, encryptedDeviceBindingHash(peer, b.currentUserID()), edmr.Signature, encryptedDeviceBindContext) {
			log.WithFields(log.Fields{
				"peer": peer,
			}).Warn("encrypted device management acceptance had invalid binding signature")
			b.emit(EncryptedDeviceRejected{})
			return nil, false
		}
		_, listeners, err := b.extractVerifiedCarriedListeners(peer, edmr.SignatureGeneration, edmr.PublicSigningKey, edmr.CarriedAddListeners)
		if err != nil {
			log.WithFields(log.Fields{
				"peer":  peer,
				"error": err.Error(),
			}).Warn("encrypted device management acceptance had invalid listeners")
			b.emit(EncryptedDeviceRejected{})
			return nil, false
		}
		err = b.addEncryptedDevice(edmr.SignatureGeneration, edmr.PublicSigningKey, edmr.CarriedAddListeners, edmr.Signature)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error adding new encrypted device")
			return nil, false
		}

		var newED encryptedDevice
		err = b.database.Where("id = ? AND user_id = ?", peer, b.currentUserID()).First(&newED).Error
		if err != nil {
			log.WithFields(log.Fields{
				"device_id": peer,
				"error":     err.Error(),
			}).Error("cannot find local sync device that was just created")
		} else {
			b.emit(
				DeviceAdded{Device: Device{
					ID:        newED.ID,
					Listeners: listenersToUI(listeners),
					LastSeen:  time.Now().Unix(),
					CreatedAt: newED.CreatedAt,
					Local:     false,
					Encrypted: true,
					Online:    true,
				}},
				EncryptedDeviceAdded{},
			)
			b.updateUserOnlineStatus(peer)

			// It was a stranger when we connected to it, so it was told nothing then.  Now that it is ours, tell it
			// which mailboxes we can read; once it answers with its offer we will upload what we hold.
			b.background(func() { b.sendMailboxRequest(peer) })
		}
	} else {
		b.emit(EncryptedDeviceRejected{})
	}

	return nil, false
}

// A frame as an encrypted device stores it (see mailbox.go).  The ID is a random value the sender chose for this
// copy, the payload is sealed, and the mailboxes are the only thing the host can index by.  The type, the real
// frame ID, the author, the conversation and the time are all inside the ciphertext.
type encryptedFrame struct {
	ID        ID    `gorm:"primary_key;"`
	SavedAt   int64 `msgpack:"-" gorm:"index:idx_encrypted_frames_untrusted_age,priority:2"`
	FromOwner bool  `msgpack:"-" gorm:"index:idx_encrypted_frames_untrusted_age,priority:1"` // Stored by a peer that proved it is the owner, so not counted against the untrusted storage budget
	Payload   []byte
	DeleteAt  int64
	Expires   bool   // True for messages and other ephemeral frames that expire after encryptedHostRetention; false for persistent state frames
	Slot      []byte `gorm:"index"` // The slot this copy occupies; see "Slots" in mailbox.go.  Random for all but drafts.
	Version   int64  // Which version of the slot's contents this is; a newer one replaces this copy
	Mailboxes []mailboxEntry
}

// One mailbox a stored frame is in, with the frame's DEK wrapped for that mailbox
type mailboxEntry struct {
	ID               ID     `gorm:"primary_key;" msgpack:"-"`
	EncryptedFrameID ID     `gorm:"index" msgpack:"-"`
	Label            []byte `gorm:"index"`
	Tag              []byte `gorm:"index"`
	WrappedDEK       []byte
}

func (entry *mailboxEntry) BeforeCreate(tx *gorm.DB) error {
	if entry.ID == NilID {
		entry.ID = NewID()
	}
	return nil
}

// A wrapped DEK is a symmetric key sealed with the protocol AEAD; anything larger is not one
var maximumWrappedDEKBytes = sealedSymmetricKeySize

var errInvalidEncryptedFrame = errors.New("invalid encrypted frame")

// validEncryptedFrame checks the shape of a copy a peer wants stored.  A host cannot read a copy, but everything it
// stores about one is of a known size, so anything else is refused before it is stored.
func validEncryptedFrame(ef *encryptedFrame) error {
	if ef.ID == NilID || len(ef.Payload) == 0 || len(ef.Slot) != slotSize || ef.DeleteAt < 0 {
		return errInvalidEncryptedFrame
	}
	if len(ef.Mailboxes) == 0 || len(ef.Mailboxes) > maximumMailboxesPerCopy {
		return errInvalidEncryptedFrame
	}
	for _, entry := range ef.Mailboxes {
		if len(entry.Label) != mailboxLabelSize || len(entry.Tag) != mailboxTagSize {
			return errInvalidEncryptedFrame
		}
		if len(entry.WrappedDEK) == 0 || len(entry.WrappedDEK) > maximumWrappedDEKBytes {
			return errInvalidEncryptedFrame
		}
	}
	return nil
}

func (ef *encryptedFrame) BeforeCreate(tx *gorm.DB) error {
	if err := validEncryptedFrame(ef); err != nil {
		return err
	}
	ef.SavedAt = time.Now().Unix()
	return nil
}

// A stored copy's mailbox entries and the records of who it was delivered to go with it.  The host database is single
// connection, so this must use the transaction it is given and never b.database.
func (ef *encryptedFrame) AfterDelete(tx *gorm.DB) error {
	if ef.ID == NilID {
		return nil
	}
	err := tx.Where("encrypted_frame_id = ?", ef.ID).Delete(&mailboxEntry{}).Error
	if err != nil {
		return err
	}
	return tx.Where("frame_id = ? AND frame_type = ?", ef.ID, typeEncryptedFrame).Delete(&deliveryRecord{}).Error
}

func (ef encryptedFrame) getID() ID {
	return ef.ID
}

func (ef encryptedFrame) getType() uint16 {
	return typeEncryptedFrame
}

func (ef encryptedFrame) getTimestamp() int64 {
	return ef.SavedAt
}

func (ef encryptedFrame) getSavedAt() int64 {
	return ef.SavedAt
}

func (ef encryptedFrame) getPayload() []byte {
	bytes, err := msgpack.Marshal(&ef)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal encrypted frame")
	}

	return bytes
}

func (b *Bounce) handleEncryptedFrame(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	b.encryptedHost.frameMutex.Lock()
	defer b.encryptedHost.frameMutex.Unlock()

	var ef encryptedFrame
	err := unmarshalMsgpack(payload, &ef)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling encrypted frame")
		return nil, false
	}
	if err := validEncryptedFrame(&ef); err != nil {
		log.WithFields(log.Fields{
			"peer":      peer,
			"mailboxes": len(ef.Mailboxes),
		}).Warn("ignoring encrypted frame without an id, payload or slot, or with missing, malformed or too many mailbox entries")
		return nil, false
	}
	labels := [][]byte{}
	tags := [][]byte{}
	for _, entry := range ef.Mailboxes {
		labels = append(labels, entry.Label)
		tags = append(tags, entry.Tag)
	}

	// A peer that passed the reference offer challenge for the authorized user is the owner's own device.  Anyone
	// else may only leave frames in the owner's mailboxes, which the owner registers on every connection; that is
	// how the devices of contacts this device has never met deliver to the owner, without the host learning who
	// they are.  Their frames are stored in the untrusted tier.
	// Checked before duplicate lookups so a stranger cannot probe whether a copy ID or tag is stored here.
	fromOwner := b.peerIsOwner(peer)
	if !fromOwner && !b.ownerCanReadAnyLabel(labels) {
		log.WithFields(log.Fields{
			"id":        ef.ID,
			"peer":      peer,
			"mailboxes": len(ef.Mailboxes),
		}).Warn("ignoring encrypted frame that is not addressed to a mailbox of this device's owner")
		return nil, false
	}

	var existingEF encryptedFrame
	err = b.database.Take(&existingEF, "id = ?", ef.ID).Error
	if err == nil {
		b.markFrameDelivered(ef.ID, typeEncryptedFrame, peer)
		go b.sendAck(peer, typeEncryptedFrame, ef.ID)
		return nil, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up encrypted frame")
	}

	// Another device may have relayed this same frame already under a different copy ID; the mailbox tags say so.
	// Keep the copy we have unless the owner is providing a trusted or more complete copy to replace an untrusted
	// or partial one (so a non-owner cannot poison or narrow an owner copy by racing its tag).
	var existingEntries []mailboxEntry
	err = b.database.Where("tag IN ?", tags).Find(&existingEntries).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up mailbox entries")
	}
	if len(existingEntries) > 0 {
		if !fromOwner {
			b.markFrameDelivered(existingEntries[0].EncryptedFrameID, typeEncryptedFrame, peer)
			go b.sendAck(peer, typeEncryptedFrame, ef.ID)
			return nil, false
		}

		matchedIDs := []ID{}
		seenID := map[ID]bool{}
		for _, entry := range existingEntries {
			if !seenID[entry.EncryptedFrameID] {
				seenID[entry.EncryptedFrameID] = true
				matchedIDs = append(matchedIDs, entry.EncryptedFrameID)
			}
		}
		var matchedFrames []encryptedFrame
		err = b.database.Preload("Mailboxes").Where("id IN ?", matchedIDs).Find(&matchedFrames).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error loading matched encrypted frames")
		}

		alreadyCovered := len(matchedFrames) == 1 && matchedFrames[0].FromOwner
		if alreadyCovered {
			existingLabels := map[string]bool{}
			for _, entry := range matchedFrames[0].Mailboxes {
				existingLabels[string(entry.Label)] = true
			}
			for _, entry := range ef.Mailboxes {
				if !existingLabels[string(entry.Label)] {
					alreadyCovered = false
					break
				}
			}
		}
		if alreadyCovered {
			b.markFrameDelivered(matchedFrames[0].ID, typeEncryptedFrame, peer)
			go b.sendAck(peer, typeEncryptedFrame, ef.ID)
			return nil, false
		}

		for i := range matchedFrames {
			if err := b.database.Delete(&matchedFrames[i]).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error replacing existing encrypted frame with owner copy")
				return nil, false
			}
			if !matchedFrames[i].FromOwner {
				b.adjustUntrustedEncryptedFrameStorage(-int64(len(matchedFrames[i].Payload)), -1)
			}
		}
	}

	if ef.DeleteAt != 0 && ef.DeleteAt <= time.Now().Unix() {
		log.WithFields(log.Fields{
			"id":   ef.ID,
			"peer": peer,
		}).Warn("ignoring encrypted frame that should already be deleted")
		b.markFrameDelivered(ef.ID, typeEncryptedFrame, peer)
		go b.sendAck(peer, typeEncryptedFrame, ef.ID)
		return nil, false
	}

	// An owner frame occupies its slot alone: a newer version replaces what is there, an older one is dropped.  Only
	// owner frames are compared, so nobody else can hold a slot against the owner.  Slots are random for everything
	// but drafts, so this fires only for them (see "Slots" in mailbox.go).
	if fromOwner {
		var occupant encryptedFrame
		err = b.database.Take(&occupant, "slot = ? AND from_owner = ?", ef.Slot, true).Error
		if err == nil {
			if occupant.Version >= ef.Version {
				b.markFrameDelivered(occupant.ID, typeEncryptedFrame, peer)
				go b.sendAck(peer, typeEncryptedFrame, ef.ID)
				return nil, false
			}
			err = b.database.Delete(&occupant).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error replacing the occupant of a slot")
				return nil, false
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up slot occupant")
		}
	}

	// Frames that did not come from the owner share a storage budget
	ef.FromOwner = fromOwner
	if !fromOwner && !b.makeRoomForUntrustedEncryptedFrame(&ef, peer) {
		return nil, false
	}

	err = b.database.Create(&ef).Error
	if err != nil {
		// Not acked and not recorded as delivered, so the sender keeps offering it and a later attempt can store it
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error saving encrypted frame")
		return nil, false
	}
	if !fromOwner {
		b.adjustUntrustedEncryptedFrameStorage(int64(len(ef.Payload)), 1)
	}
	b.markFrameDelivered(ef.ID, typeEncryptedFrame, peer)
	go b.sendAck(peer, typeEncryptedFrame, ef.ID)

	b.background(func() { b.encryptedBroadcast(ef) })

	return nil, false
}

// encryptedBroadcast pushes a newly stored frame to every connected peer that has asked for one of its mailboxes
func (b *Bounce) encryptedBroadcast(ef encryptedFrame) {
	b.encryptedHost.peerMailboxLabelsMutex.Lock()
	readers := map[ID]mailboxEntry{}
	for peer, labels := range b.encryptedHost.peerMailboxLabels {
		for _, entry := range ef.Mailboxes {
			if labels[string(entry.Label)] {
				readers[peer] = entry
				break
			}
		}
	}
	b.encryptedHost.peerMailboxLabelsMutex.Unlock()

	for peer, entry := range readers {
		var dr deliveryRecord
		err := b.database.Where("destination = ? AND frame_id = ? AND frame_type = ?", peer, ef.ID, typeEncryptedFrame).First(&dr).Error
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		rd := b.getRemoteDevice(peer)
		if rd.connectedSockets() > 0 {
			go b.sendDirect(peer, encryptedReceive{
				ID:         ef.ID,
				Payload:    ef.Payload,
				Label:      entry.Label,
				WrappedDEK: entry.WrappedDEK,
			})
		}
	}
}

// A clear of a conversation's history on encrypted devices.  Locally it records which thread was cleared and up to
// when; on the wire it carries the conversation's mailbox labels and the clear timestamp, so the host deletes only
// entries saved at or before that time without knowing which conversation the labels name.
type encryptedClearBefore struct {
	ID        ID `gorm:"primary_key;"`
	BatchKey  ID `msgpack:"-"`
	Timestamp int64
	Labels    [][]byte `gorm:"-"`
}

func (ecb encryptedClearBefore) getType() uint16 {
	return typeEncryptedClearBefore
}

func (ecb encryptedClearBefore) getPayload() []byte {
	bytes, err := msgpack.Marshal(ecb)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal encrypted clear before")
	}
	return bytes
}

func (b *Bounce) handleEncryptedClearBefore(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	var ecb encryptedClearBefore
	err := unmarshalMsgpack(payload, &ecb)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling encrypted clear before")
		return nil, false
	}

	labels := [][]byte{}
	for _, label := range ecb.Labels {
		if len(label) == mailboxLabelSize {
			labels = append(labels, label)
		}
	}
	if len(labels) == 0 || ecb.Timestamp <= 0 {
		go b.sendAck(peer, typeEncryptedClearBefore, ecb.ID)
		return nil, false
	}

	// Presenting a label is the proof of being able to read that mailbox, which is the same standing as being
	// allowed to clear it.  Only expiring history copies (messages, receipts, attachment metadata) saved at or before
	// ecb.Timestamp are cleared, matching can_batch_delete on stored chunks so persistent state frames (contacts,
	// devices, groups, consensus updates/confirmations, profile updates, icons) survive history clears.  A copy is
	// deleted once none of its mailboxes remain, so newer copies in the same mailbox survive and clearing one
	// conversation does not wipe a multi-mailbox copy from another conversation.  Labels and frame IDs are taken a
	// batch at a time, so that however many a peer sends, no one query binds more than the database allows.
	for start := 0; start < len(labels); start += mailboxLabelQueryBatch {
		batch := labels[start:min(start+mailboxLabelQueryBatch, len(labels))]

		var affectedFrameIDs []ID
		err = b.database.Model(&mailboxEntry{}).
			Distinct("mailbox_entries.encrypted_frame_id").
			Joins("JOIN encrypted_frames ON encrypted_frames.id = mailbox_entries.encrypted_frame_id").
			Where("mailbox_entries.label IN ? AND encrypted_frames.expires = ? AND encrypted_frames.saved_at <= ?", batch, true, ecb.Timestamp).
			Pluck("mailbox_entries.encrypted_frame_id", &affectedFrameIDs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error finding encrypted frames for clear before")
		} else if len(affectedFrameIDs) > 0 {
			for fStart := 0; fStart < len(affectedFrameIDs); fStart += mailboxLabelQueryBatch {
				frameBatch := affectedFrameIDs[fStart:min(fStart+mailboxLabelQueryBatch, len(affectedFrameIDs))]
				err = b.database.Where("label IN ? AND encrypted_frame_id IN ?", batch, frameBatch).Delete(&mailboxEntry{}).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Error("error deleting mailbox entries for clear before")
					continue
				}
				stillHasEntries := b.database.Model(&mailboxEntry{}).Select("encrypted_frame_id").Where("encrypted_frame_id IN ?", frameBatch)
				err = deleteEach[encryptedFrame](b.database, "id IN ? AND id NOT IN (?)", frameBatch, stillHasEntries)
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Error("error deleting encrypted frames for clear before")
				}
			}
		}

		// Likewise for batch-deletable stored chunks saved at or before ecb.Timestamp, whose files go once their last
		// storage request is gone
		var affectedRequestIDs []ID
		err = b.database.Model(&encryptedChunkRecipient{}).
			Distinct("encrypted_chunk_recipients.encrypted_chunk_storage_request_id").
			Joins("JOIN encrypted_chunk_storage_requests ON encrypted_chunk_storage_requests.id = encrypted_chunk_recipients.encrypted_chunk_storage_request_id").
			Where("encrypted_chunk_recipients.label IN ? AND encrypted_chunk_storage_requests.can_batch_delete = ? AND encrypted_chunk_storage_requests.timestamp <= ?", batch, true, ecb.Timestamp).
			Pluck("encrypted_chunk_recipients.encrypted_chunk_storage_request_id", &affectedRequestIDs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error finding encrypted chunk storage requests for clear before")
		} else if len(affectedRequestIDs) > 0 {
			for rStart := 0; rStart < len(affectedRequestIDs); rStart += mailboxLabelQueryBatch {
				reqBatch := affectedRequestIDs[rStart:min(rStart+mailboxLabelQueryBatch, len(affectedRequestIDs))]
				err = b.database.Where("label IN ? AND encrypted_chunk_storage_request_id IN ?", batch, reqBatch).Delete(&encryptedChunkRecipient{}).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Error("error deleting encrypted chunk recipients for clear before")
					continue
				}
				stillHasRecipients := b.database.Model(&encryptedChunkRecipient{}).Select("encrypted_chunk_storage_request_id").Where("encrypted_chunk_storage_request_id IN ?", reqBatch)
				err = deleteEach[encryptedChunkStorageRequest](b.database, "id IN ? AND id NOT IN (?)", reqBatch, stillHasRecipients)
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Error("error deleting encrypted chunk storage requests for clear before")
				}
			}
		}
	}

	b.recheckUntrustedEncryptedFrameStorage()
	go b.sendAck(peer, typeEncryptedClearBefore, ecb.ID)

	return nil, false
}

func (b *Bounce) updateEncryptedClearBefore(thread ID, timestamp int64) {
	err := b.database.Where("batch_key = ?", thread).Delete(&encryptedClearBefore{}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error":  err.Error(),
			"thread": thread,
		}).Error("error removing old encrypted clear before records")
	}

	err = b.database.Create(&encryptedClearBefore{
		ID:        NewID(),
		BatchKey:  thread,
		Timestamp: timestamp,
	}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error":  err.Error(),
			"thread": thread,
		}).Error("error saving new encrypted clear before record")
		return
	}

	b.contacts.encryptedDeviceCacheMutex.Lock()
	for peerID := range b.contacts.encryptedDeviceCache {
		if b.getRemoteDevice(peerID).connectedSockets() > 0 {
			b.background(func() { b.sendEncryptedClearBefores(peerID) })
		}
	}
	b.contacts.encryptedDeviceCacheMutex.Unlock()
}

// sendEncryptedClearBefores sends an encrypted device every clear it has not yet received, as mailbox labels.  Our
// own encrypted devices get every clear; another user's encrypted device gets the clears for the conversations we
// share with that user.
func (b *Bounce) sendEncryptedClearBefores(peer ID) {
	b.contacts.encryptedDeviceCacheMutex.Lock()
	ownerID, ok := b.contacts.encryptedDeviceCache[peer]
	b.contacts.encryptedDeviceCacheMutex.Unlock()
	if !ok {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Error("cannot send encrypted clear befores to device with unknown owner")
		return
	}

	var clears []encryptedClearBefore
	if ownerID == b.currentUserID() {
		err := b.database.
			Select("encrypted_clear_befores.*").
			Distinct().
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == encrypted_clear_befores.id AND delivery_records.destination == ?", peer).
			Where("delivery_records.id IS NULL").
			Find(&clears).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up encrypted clear befores")
		}
	} else {
		groupIDs := []ID{}
		b.consensusStore.Lock()
		for groupID, stack := range b.consensusStore.groups {
			top, err := stack.top()
			if err != nil {
				continue
			}
			if top.isMember(ownerID) {
				groupIDs = append(groupIDs, groupID)
			}
		}
		b.consensusStore.Unlock()
		threads := append(groupIDs, xor(b.currentUserID(), ownerID))

		err := b.database.
			Select("encrypted_clear_befores.*").
			Distinct().
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == encrypted_clear_befores.id AND delivery_records.destination == ?", peer).
			Where("delivery_records.id IS NULL AND batch_key IN (?)", threads).
			Find(&clears).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up encrypted clear befores")
		}
	}

	for _, ecb := range clears {
		ecb.Labels = b.clearLabelsForThread(ecb.BatchKey)
		if len(ecb.Labels) == 0 {
			continue
		}
		b.sendDirect(peer, ecb)
	}
}

type encryptedReferenceOfferChallenge struct {
	Challenge []byte
}

func (eroc *encryptedReferenceOfferChallenge) getType() uint16 {
	return typeEncryptedReferenceOfferChallenge
}

func (eroc *encryptedReferenceOfferChallenge) getPayload() []byte {
	bytes, err := msgpack.Marshal(&eroc)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal encrypted reference offer challenge")
	}
	return bytes
}

func referenceOfferChallengeMessage(challenge []byte, hostID ID, peerID ID) []byte {
	return slices.Concat(challenge, hostID[:], peerID[:])
}

func (b *Bounce) handleEncryptedReferenceOfferChallenge(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	currentUser, ok := b.currentUser()
	if !ok {
		log.Error("cannot handle encrypted reference offer challenge when no profile exists")
		return nil, false
	}

	var eroc encryptedReferenceOfferChallenge
	err := unmarshalMsgpack(payload, &eroc)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling encrypted reference offer challenge")
		return nil, false
	}
	if len(eroc.Challenge) == 0 || len(eroc.Challenge) > 64 {
		log.WithFields(log.Fields{
			"peer":   peer,
			"length": len(eroc.Challenge),
		}).Warn("ignoring encrypted reference offer challenge with invalid length")
		return nil, false
	}

	sigGen := currentUser.SigningGeneration
	pubKey := currentUser.PublicSigningKey
	privKey := currentUser.PrivateSigningKey
	var ed encryptedDevice
	if err := b.database.Select("management_key_hash").Where("id = ? AND user_id = ?", peer, currentUser.ID).First(&ed).Error; err == nil && ed.ManagementKeyHash != "" {
		if oldKey, ok := b.managementKeyHistory()[ed.ManagementKeyHash]; ok {
			sigGen = oldKey.generation
			pubKey = oldKey.publicKey
			privKey = oldKey.privateKey
		}
	}

	message := referenceOfferChallengeMessage(eroc.Challenge, peer, b.localDeviceID)
	signature, err := signWithSigningKey(sigGen, privKey, message, referenceOfferChallengeContext)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error signing encrypted reference offer challenge")
		return nil, false
	}

	go b.sendDirect(peer, &encryptedReferenceOfferResponse{
		SigningGeneration: sigGen,
		SigningKey:        pubKey,
		Signature:         signature,
	})

	// The challenge is an encrypted device asking who we are; one we know of is also told what we can read.  Anyone
	// can pose a challenge, and our mailboxes are not for anyone who asks.
	if b.isEncryptedDevice(peer) {
		b.background(func() { b.sendMailboxRequest(peer) })
	}

	return nil, false
}

func (b *Bounce) challengeUnencryptedPeerForReferenceOffer(peer ID) {
	challenge := make([]byte, 32)
	rand.Read(challenge)

	b.encryptedHost.referenceOfferChallengeMutex.Lock()
	if b.encryptedHost.referenceOfferChallengeMap == nil {
		b.encryptedHost.referenceOfferChallengeMap = map[ID][]byte{}
	}
	if b.encryptedHost.referenceOfferChallengeTime == nil {
		b.encryptedHost.referenceOfferChallengeTime = map[ID]int64{}
	}
	b.encryptedHost.referenceOfferChallengeMap[peer] = challenge
	b.encryptedHost.referenceOfferChallengeTime[peer] = time.Now().Unix()
	b.encryptedHost.referenceOfferChallengeMutex.Unlock()

	start := time.Now().Unix()
	b.background(func() {
		success := false
		for range 5 {
			go b.sendDirect(peer, &encryptedReferenceOfferChallenge{
				Challenge: challenge,
			})

			select {
			case <-b.lifecycle.done:
				return
			case <-time.After(5 * time.Second):
			}

			b.encryptedHost.lastERORTimeMutex.Lock()
			t, ok := b.encryptedHost.lastERORTime[peer]
			b.encryptedHost.lastERORTimeMutex.Unlock()
			if ok && t >= start {
				success = true
				break
			}
		}
		if !success {
			log.WithFields(log.Fields{
				"peer": peer,
			}).Warn("gave up delivering encrypted reference offer challenge to peer")
		}
	})
}

type encryptedReferenceOfferResponse struct {
	SigningGeneration uint32
	SigningKey        []byte
	Signature         []byte
}

func (eroc *encryptedReferenceOfferResponse) getType() uint16 {
	return typeEncryptedReferenceOfferResponse
}

func (eroc *encryptedReferenceOfferResponse) getPayload() []byte {
	bytes, err := msgpack.Marshal(&eroc)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal encrypted reference offer response")
	}
	return bytes
}

func (b *Bounce) handleEncryptedReferenceOfferResponse(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	b.encryptedHost.lastERORTimeMutex.Lock()
	if b.encryptedHost.lastERORTime == nil {
		b.encryptedHost.lastERORTime = map[ID]int64{}
	}
	b.encryptedHost.lastERORTime[peer] = time.Now().Unix()
	b.encryptedHost.lastERORTimeMutex.Unlock()

	var eror encryptedReferenceOfferResponse
	err := unmarshalMsgpack(payload, &eror)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling encrypted reference offer response")
		return nil, false
	}

	// Make sure that we offered a challenge to this device recently
	b.encryptedHost.referenceOfferChallengeMutex.Lock()
	for p, ts := range b.encryptedHost.referenceOfferChallengeTime {
		if ts < time.Now().Add(-5*time.Minute).Unix() {
			delete(b.encryptedHost.referenceOfferChallengeTime, p)
			delete(b.encryptedHost.referenceOfferChallengeMap, p)
		}
	}
	challenge, ok := b.encryptedHost.referenceOfferChallengeMap[peer]
	b.encryptedHost.referenceOfferChallengeMutex.Unlock()
	if !ok {
		// A slow peer answering a challenge that has since expired does this routinely
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("received encrypted reference offer response for unknown challenge")
		return nil, false
	}

	message := referenceOfferChallengeMessage(challenge, b.localDeviceID, peer)
	if verifyWithSigningKey(eror.SigningGeneration, eror.SigningKey, message, eror.Signature, referenceOfferChallengeContext) {
		// Discard the single-use challenge immediately
		b.encryptedHost.referenceOfferChallengeMutex.Lock()
		delete(b.encryptedHost.referenceOfferChallengeTime, peer)
		delete(b.encryptedHost.referenceOfferChallengeMap, peer)
		b.encryptedHost.referenceOfferChallengeMutex.Unlock()

		b.encryptedHost.peerUserKeyMutex.Lock()
		if b.encryptedHost.peerUserKeys == nil {
			b.encryptedHost.peerUserKeys = map[ID]verifiedUserKey{}
		}
		b.encryptedHost.peerUserKeys[peer] = verifiedUserKey{
			generation: eror.SigningGeneration,
			publicKey:  eror.SigningKey,
		}
		b.encryptedHost.peerUserKeyMutex.Unlock()

		// The peer proved who it is; what it can read is decided by the mailboxes it asks for.  If it already
		// asked before proving itself, register those as the owner's and answer now.
		b.registerOwnerMailboxes(peer)
		if len(b.peerLabels(peer)) > 0 {
			go b.sendDirect(peer, b.hostOfferFor(peer))
		}

		b.wakeEncryptedChunkRequests()
	} else {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Error("received encrypted reference offer response with invalid signature")
	}

	return nil, false
}

const actionTypeChangeManagementKey = 0

type encryptedDeviceManagementAction struct {
	ActionType int
	Data       []byte
}

type manageEncryptedDevice struct {
	ID        ID
	Action    []byte
	Signature []byte
}

func (med *manageEncryptedDevice) getID() ID {
	return med.ID
}

func (med *manageEncryptedDevice) getType() uint16 {
	return typeManageEncryptedDevice
}

func (med *manageEncryptedDevice) getPayload() []byte {
	bytes, err := msgpack.Marshal(med)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal manage encrypted device")
	}
	return bytes
}

func (b *Bounce) handleManageEncryptedDevice(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	var med manageEncryptedDevice
	err := unmarshalMsgpack(payload, &med)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling manage encrypted device")
		return nil, false
	}

	response := encryptedDeviceManagementActionResponse{
		ID: med.ID,
	}

	var au authorizedUser
	err = b.database.First(&au).Error
	if err != nil {
		go b.sendDirect(peer, &response)
		return nil, false
	}

	if !validManagementSigningKey(au.SigningGeneration, au.SigningKey) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"generation": au.SigningGeneration,
			"length":     len(au.SigningKey),
		}).Error("invalid signing key in manage encrypted device frame")
		go b.sendDirect(peer, &response)
		return nil, false
	}

	if !verifyWithSigningKey(au.SigningGeneration, au.SigningKey, med.Action, med.Signature, manageEncryptedDeviceContext) {
		log.Warn("manage encrypted device has invalid signature with authorized user key")
		go b.sendDirect(peer, &response)
		return nil, false
	} else {
		response.Authorized = true
	}

	var edma encryptedDeviceManagementAction
	err = unmarshalMsgpack(med.Action, &edma)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to unmarshal manage encrypted device payload")
		go b.sendDirect(peer, &response)
		return nil, false
	}
	response.Type = edma.ActionType

	switch edma.ActionType {
	case actionTypeChangeManagementKey:
		// The new signing key replaces the one every later action and owner challenge is checked against, so it is
		// checked first: a key that could never verify anything would leave the device unmanageable for good
		var ks keySet
		err = unmarshalMsgpack(edma.Data, &ks)
		if err != nil || !validManagementSigningKey(ks.SigningGeneration, ks.PublicSigningKey) {
			log.WithFields(log.Fields{
				"peer": peer,
			}).Error("invalid key set in manage encrypted device")
			go b.sendDirect(peer, &response)
			return nil, false
		}

		// Update the key in the database before revoking active owner sessions for the old key
		err = b.database.Table("authorized_users").Where("id = ?", au.ID).Updates(map[string]interface{}{
			"signing_generation": ks.SigningGeneration,
			"signing_key":        ks.PublicSigningKey,
		}).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error updating management key")
			go b.sendDirect(peer, &response)
		} else {
			// Drop every cached owner proof under the replaced key and re-challenge connected peers so that
			// revoked devices cannot keep owner privileges on an existing connection while legitimate devices
			// with the new key re-prove ownership.  Peers that already proved the new key before the host
			// learned it are now the owner, so register any mailboxes they already requested and wake sync.
			rechallenge := []ID{}
			newlyAuthorized := []ID{}
			b.encryptedHost.peerUserKeyMutex.Lock()
			for peerID, key := range b.encryptedHost.peerUserKeys {
				if key.generation == au.SigningGeneration && bytes.Equal(key.publicKey, au.SigningKey) {
					delete(b.encryptedHost.peerUserKeys, peerID)
					rechallenge = append(rechallenge, peerID)
				} else if key.generation == ks.SigningGeneration && bytes.Equal(key.publicKey, ks.PublicSigningKey) {
					newlyAuthorized = append(newlyAuthorized, peerID)
				}
			}
			b.encryptedHost.peerUserKeyMutex.Unlock()
			for _, peerID := range rechallenge {
				if b.getRemoteDevice(peerID).connectedSockets() > 0 {
					b.challengeUnencryptedPeerForReferenceOffer(peerID)
				}
			}
			for _, peerID := range newlyAuthorized {
				b.registerOwnerMailboxes(peerID)
				if len(b.peerLabels(peerID)) > 0 {
					go b.sendDirect(peerID, b.hostOfferFor(peerID))
				}
			}
			if len(newlyAuthorized) > 0 {
				b.wakeEncryptedChunkRequests()
			}

			response.Applied = true
			go b.sendDirect(peer, &response)
		}
	default:
		log.WithFields(log.Fields{
			"action_type": edma.ActionType,
		}).Warn("unknown management action received from managing user")
		go b.sendDirect(peer, &response)
	}

	return nil, false
}

type encryptedDeviceManagementActionResponse struct {
	ID         ID
	Type       int
	Authorized bool
	Applied    bool
}

func (edmar *encryptedDeviceManagementActionResponse) getID() ID {
	return edmar.ID
}

func (edmar *encryptedDeviceManagementActionResponse) getType() uint16 {
	return typeEncryptedDeviceManagementActionResponse
}

func (edmar *encryptedDeviceManagementActionResponse) getPayload() []byte {
	bytes, err := msgpack.Marshal(edmar)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal encrypted device management action response")
	}
	return bytes
}

func (b *Bounce) handleEncryptedDeviceManagementActionResponse(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	var edmr encryptedDeviceManagementActionResponse
	err := unmarshalMsgpack(payload, &edmr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling encrypted device management action response")
		return nil, false
	}

	// A key change the device authorized but could not apply leaves it on a key we no longer use, which is as
	// unmanageable as one that would not authorize us at all
	manageable := edmr.Authorized
	if edmr.Type == actionTypeChangeManagementKey {
		if edmr.Authorized && edmr.Applied {
			b.setEncryptedDeviceManagementKeyHash(peer, "")
		} else if !edmr.Applied {
			manageable = false
		}
	}
	b.updateManageableWarning(peer, manageable)

	return nil, false
}

func (b *Bounce) setEncryptedDeviceManagementKeyHash(peer ID, keyHash string) {
	cuID := b.currentUserID()
	if cuID == NilID {
		return
	}
	_ = b.database.Table("encrypted_devices").
		Where("id = ? AND user_id = ?", peer, cuID).
		Update("management_key_hash", keyHash).Error
}

func highestCommonSignatureGeneration(peerSupported []uint32) uint32 {
	var best uint32
	for _, gen := range peerSupported {
		if _, ok := encryption.SignatureAlgorithm(gen); ok && gen > best {
			best = gen
		}
	}
	return best
}

func (b *Bounce) sendChangeManagementKey(peer ID, oldSigGen uint32, oldPrivKey []byte, newSigGen uint32, newPubKey []byte) bool {
	ks := keySet{
		SigningGeneration: newSigGen,
		PublicSigningKey:  newPubKey,
	}
	keySetData, err := msgpack.Marshal(&ks)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to marshal key set")
		return false
	}

	edma := encryptedDeviceManagementAction{
		ActionType: actionTypeChangeManagementKey,
		Data:       keySetData,
	}
	encoded, err := msgpack.Marshal(&edma)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error encoding encrypted device management action")
		return false
	}
	signature, err := signWithSigningKey(oldSigGen, oldPrivKey, encoded, manageEncryptedDeviceContext)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error signing encrypted device management action")
		return false
	}

	med := manageEncryptedDevice{
		ID:        NewID(),
		Action:    encoded,
		Signature: signature,
	}
	go b.sendDirect(peer, &med)
	return true
}

type getManagementKeyHash struct{}

func (gmkh *getManagementKeyHash) getPayload() []byte {
	return []byte{}
}

func (gmkh *getManagementKeyHash) getType() uint16 {
	return typeGetManagementKeyHash
}

func (b *Bounce) handleGetManagementKeyHash(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	var au authorizedUser
	err := b.database.First(&au).Error
	if err != nil {
		log.Error("cannot return management key hash when no managing user exists")
		return nil, false
	}

	go b.sendDirect(peer, &managementKeyHashResponse{
		Hash:                          hashString(protocolSuite.Hash.Sum(au.SigningKey)),
		SigningGeneration:             au.SigningGeneration,
		SupportedSignatureGenerations: encryption.SupportedSignatureGenerations(),
	})

	return nil, false
}

func (b *Bounce) getManagementKeyHash(peer ID) {
	cu, ok := b.currentUser()
	if !ok {
		return
	}
	var ed encryptedDevice
	err := b.database.Where("id = ? AND user_id = ?", peer, cu.ID).First(&ed).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up encrypted sync device")
		}
	}

	go b.sendDirect(peer, &getManagementKeyHash{})
}

type managementKeyHashResponse struct {
	Hash                          string
	SigningGeneration             uint32
	SupportedSignatureGenerations []uint32
}

func (mkhr *managementKeyHashResponse) getPayload() []byte {
	payload, err := msgpack.Marshal(mkhr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal management key hash response")
	}
	return payload
}

func (mkhr *managementKeyHashResponse) getType() uint16 {
	return typeManagementKeyHashResponse
}

func (b *Bounce) handleManagementKeyHashResponse(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	cu, ok := b.currentUser()
	if !ok {
		return nil, false
	}
	var ed encryptedDevice
	if err := b.database.Select("id", "management_key_hash").Where("id = ? AND user_id = ?", peer, cu.ID).First(&ed).Error; err != nil {
		return nil, false
	}

	var mkhr managementKeyHashResponse
	err := unmarshalMsgpack(payload, &mkhr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling management key hash response")
		return nil, false
	}

	currentKeyHash := hashString(protocolSuite.Hash.Sum(cu.PublicSigningKey))
	if mkhr.Hash == currentKeyHash {
		if ed.ManagementKeyHash != "" {
			b.setEncryptedDeviceManagementKeyHash(peer, "")
		}

		// If both this device and this encrypted host support a newer signature generation,
		// upgrade the management key now and push it to this host.
		if targetGen := highestCommonSignatureGeneration(mkhr.SupportedSignatureGenerations); targetGen > cu.SigningGeneration {
			if err := b.rollManagementKeyTo(targetGen); err != nil {
				log.WithFields(log.Fields{
					"peer":       peer,
					"generation": targetGen,
					"error":      err.Error(),
				}).Warn("failed to upgrade management signing key")
			} else if updatedUser, ok := b.currentUser(); ok && updatedUser.SigningGeneration == targetGen {
				if oldKey, ok := b.managementKeyHistory()[mkhr.Hash]; ok {
					b.sendChangeManagementKey(peer, oldKey.generation, oldKey.privateKey, updatedUser.SigningGeneration, updatedUser.PublicSigningKey)
				}
			}
		}

		b.updateManageableWarning(peer, true)
		return nil, false
	}

	oldKeys := b.managementKeyHistory()
	if oldKey, ok := oldKeys[mkhr.Hash]; ok {
		if len(mkhr.SupportedSignatureGenerations) == 0 || slices.Contains(mkhr.SupportedSignatureGenerations, cu.SigningGeneration) {
			b.sendChangeManagementKey(peer, oldKey.generation, oldKey.privateKey, cu.SigningGeneration, cu.PublicSigningKey)
		} else {
			// This encrypted host does not support our newer management key generation yet.
			// Keep authenticating to it with the historical key it holds until it upgrades.
			if ed.ManagementKeyHash != mkhr.Hash {
				b.setEncryptedDeviceManagementKeyHash(peer, mkhr.Hash)
			}
			log.WithFields(log.Fields{
				"peer":            peer,
				"host_generation": oldKey.generation,
				"user_generation": cu.SigningGeneration,
			}).Warn("encrypted device does not support current management key generation yet; continuing with prior key until upgraded")
		}
		b.updateManageableWarning(peer, true)
	} else {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("encrypted device cannot be managed with any known key")
		b.updateManageableWarning(peer, false)
	}

	return nil, false
}

func (b *Bounce) updateManageableWarning(peer ID, manageable bool) {
	cu, ok := b.currentUser()
	if !ok {
		return
	}
	var ed encryptedDevice
	err := b.database.Where("id = ? AND user_id = ?", peer, cu.ID).First(&ed).Error
	if err == nil {
		if manageable {
			b.emit(EncryptedDeviceManageable{ID: ed.ID})
		} else {
			b.emit(EncryptedDeviceUnmanageable{ID: ed.ID})
		}
	} else if errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Error("key hash response from unknown encrypted sync device")
	} else {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up encrypted sync device")
	}
}

type storedSigningKey struct {
	generation uint32
	publicKey  []byte
	privateKey []byte
}

// Create a map from public signing key hash to stored signing keypair for all encrypted device management keys we've ever used
func (b *Bounce) managementKeyHistory() map[string]storedSigningKey {
	results := make(map[string]storedSigningKey)

	var u user
	err := b.database.Where("id = ?", b.currentUserID()).First(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("cannot get management key history before user exists")
			return results
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up current user")
		}
	}

	if u.SigningGeneration != 0 && len(u.PublicSigningKey) > 0 && len(u.PrivateSigningKey) > 0 {
		results[hashString(protocolSuite.Hash.Sum(u.PublicSigningKey))] = storedSigningKey{
			generation: u.SigningGeneration,
			publicKey:  u.PublicSigningKey,
			privateKey: u.PrivateSigningKey,
		}
	}

	for _, ks := range b.loadUserKeyHistory() {
		if ks.SigningGeneration != 0 && len(ks.PublicSigningKey) > 0 && len(ks.PrivateSigningKey) > 0 {
			results[hashString(protocolSuite.Hash.Sum(ks.PublicSigningKey))] = storedSigningKey{
				generation: ks.SigningGeneration,
				publicKey:  ks.PublicSigningKey,
				privateKey: ks.PrivateSigningKey,
			}
		}
	}

	var uus []updateUser
	err = b.database.Where("target = ? AND type = ?", b.currentUserID(), updateUserTypeReplaceKeys).Find(&uus).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update users")
	}
	for _, uu := range uus {
		ks, ok := b.unwrapKeySet(uu.Data)
		if !ok {
			continue
		}
		results[hashString(protocolSuite.Hash.Sum(ks.PublicSigningKey))] = storedSigningKey{
			generation: ks.SigningGeneration,
			publicKey:  ks.PublicSigningKey,
			privateKey: ks.PrivateSigningKey,
		}
	}

	return results
}

type storedKEMKey struct {
	generation uint32
	privateKey []byte
}

func (b *Bounce) encryptionKeyHistory() map[string]storedKEMKey {
	results := make(map[string]storedKEMKey)

	var u user
	err := b.database.Where("id = ?", b.currentUserID()).First(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("cannot get encryption key history before user exists")
			return results
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up current user")
		}
	}

	if u.KEMGeneration != 0 && len(u.PublicKEMKey) > 0 && len(u.PrivateKEMKey) > 0 {
		results[hashString(protocolSuite.Hash.Sum(u.PublicKEMKey))] = storedKEMKey{
			generation: u.KEMGeneration,
			privateKey: u.PrivateKEMKey,
		}
	}

	for _, ks := range b.loadUserKeyHistory() {
		if ks.KEMGeneration != 0 && len(ks.PublicKEMKey) > 0 && len(ks.PrivateKEMKey) > 0 {
			results[hashString(protocolSuite.Hash.Sum(ks.PublicKEMKey))] = storedKEMKey{
				generation: ks.KEMGeneration,
				privateKey: ks.PrivateKEMKey,
			}
		}
	}

	var uus []updateUser
	err = b.database.Where("target = ? AND type = ?", b.currentUserID(), updateUserTypeReplaceKeys).Find(&uus).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up update users")
	}
	for _, uu := range uus {
		ks, ok := b.unwrapKeySet(uu.Data)
		if !ok {
			continue
		}
		results[hashString(protocolSuite.Hash.Sum(ks.PublicKEMKey))] = storedKEMKey{
			generation: ks.KEMGeneration,
			privateKey: ks.PrivateKEMKey,
		}
	}

	return results
}
