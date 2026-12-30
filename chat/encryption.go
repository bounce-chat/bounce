package chat

import (
	"errors"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/encryption"
	"github.com/bounce-chat/bounce/encryption/hashing"
	"github.com/bounce-chat/bounce/encryption/hpke"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	protocolSuite = encryption.CurrentSuite()

	kemPublicKeySize       = encryption.MaxKEMPublicKeySize()
	kemPrivateKeySize      = encryption.MaxKEMPrivateKeySize()
	kemCiphertextSize      = encryption.MaxKEMCiphertextSize()
	signingPublicKeySize   = encryption.MaxSignaturePublicKeySize()
	signingPrivateKeySize  = protocolSuite.DSA.PrivateKeySize()
	signingSignatureSize   = encryption.MaxSignatureSize()
	sealedSymmetricKeySize = protocolSuite.Symmetric.KeySize() + protocolSuite.Symmetric.NonceSize() + protocolSuite.Symmetric.Overhead()

	// Bounds for wraps carrying an unknown future encapsulation generation, so older clients
	// can skip wraps addressed to upgraded peers without rejecting consensus or DM frames.
	maximumUnknownKEMCiphertextBytes        = max(64*1024, encryption.MaxKEMCiphertextSize())
	maximumUnknownWrappedKeyCiphertextBytes = max(256, sealedSymmetricKeySize)

	errUnsupportedEncapsulationGeneration = errors.New("unsupported encapsulation generation")
)

type kemPublicKeyPayload struct {
	Generation uint32
	PublicKey  []byte
}

func marshalKEMPublicKeyPayload(kemGen uint32, publicKey []byte) ([]byte, error) {
	return msgpack.Marshal(kemPublicKeyPayload{
		Generation: kemGen,
		PublicKey:  publicKey,
	})
}

func parseKEMPublicKeyPayload(data []byte) (uint32, []byte, error) {
	var p kemPublicKeyPayload
	if err := unmarshalMsgpack(data, &p); err != nil {
		return 0, nil, errInvalidKeyMaterial
	}
	if !validKEMPublicKey(p.Generation, p.PublicKey) {
		return 0, nil, errInvalidKeyMaterial
	}
	return p.Generation, p.PublicKey, nil
}

func maxWrappedKeyCiphertextSize(scheme hpke.Scheme) int {
	return protocolSuite.Symmetric.KeySize() + scheme.Symmetric.NonceSize() + scheme.Symmetric.Overhead()
}

func validWrappedKeyShape(gen uint32, kemCT, ct []byte) bool {
	if gen == 0 || len(kemCT) == 0 || len(ct) == 0 {
		return false
	}
	if scheme, ok := encryption.EncapsulationScheme(gen); ok {
		return len(kemCT) == scheme.KEM.CiphertextSize() && len(ct) <= maxWrappedKeyCiphertextSize(scheme)
	}
	return len(kemCT) <= maximumUnknownKEMCiphertextBytes && len(ct) <= maximumUnknownWrappedKeyCiphertextBytes
}

func newHasher() hashing.Hasher {
	return protocolSuite.Hash.New()
}

func hashID(data []byte) ID {
	var id ID
	copy(id[:], protocolSuite.Hash.Sum(data))
	return id
}

func generateKEMKeyForGeneration(kemGen uint32) (publicKey []byte, privateSeed []byte, err error) {
	scheme, ok := encryption.EncapsulationScheme(kemGen)
	if !ok {
		return nil, nil, errUnsupportedEncapsulationGeneration
	}
	return scheme.KEM.GenerateKey()
}

func generateKEMKey() (kemGen uint32, publicKey []byte, privateSeed []byte, err error) {
	kemGen = encryption.CurrentEncapsulationGeneration
	publicKey, privateSeed, err = generateKEMKeyForGeneration(kemGen)
	return kemGen, publicKey, privateSeed, err
}

func validKEMPublicKey(kemGen uint32, key []byte) bool {
	scheme, ok := encryption.EncapsulationScheme(kemGen)
	if !ok {
		return false
	}
	return scheme.KEM.ValidPublicKey(key)
}

func validKEMPrivateKey(kemGen uint32, seed []byte) bool {
	scheme, ok := encryption.EncapsulationScheme(kemGen)
	if !ok {
		return false
	}
	return scheme.KEM.ValidPrivateKey(seed)
}

func generateSigningKeyForGeneration(sigGen uint32) (publicKey []byte, privateSeed []byte, err error) {
	algo, ok := encryption.SignatureAlgorithm(sigGen)
	if !ok {
		return nil, nil, errUnsupportedSignatureGeneration
	}
	return algo.GenerateKey()
}

func generateSigningKey() (sigGen uint32, publicKey []byte, privateSeed []byte, err error) {
	sigGen = encryption.CurrentSignatureGeneration
	publicKey, privateSeed, err = generateSigningKeyForGeneration(sigGen)
	return sigGen, publicKey, privateSeed, err
}

func validSigningPublicKey(sigGen uint32, key []byte) bool {
	return validDeviceSigningPublicKey(sigGen, key)
}

func validSigningPrivateKey(sigGen uint32, seed []byte) bool {
	return validDeviceSigningPrivateKey(sigGen, seed)
}

func signWithSigningKey(sigGen uint32, privateSeed []byte, message []byte, context string) ([]byte, error) {
	return signWithDeviceKey(sigGen, privateSeed, message, context)
}

func verifyWithSigningKey(sigGen uint32, publicKey []byte, message []byte, signature []byte, context string) bool {
	return verifyWithDeviceKey(sigGen, publicKey, message, signature, context)
}

// kemSeal encapsulates a fresh shared key to recipientPublicKey under kemGen, derives a symmetric key
// bound to the KEM ciphertext and domain info, and seals plaintext with aad.
func kemSeal(kemGen uint32, recipientPublicKey []byte, plaintext []byte, aad []byte, info string) ([]byte, []byte, error) {
	scheme, ok := encryption.EncapsulationScheme(kemGen)
	if !ok {
		return nil, nil, errUnsupportedEncapsulationGeneration
	}
	return scheme.Seal(recipientPublicKey, plaintext, aad, info)
}

// kemOpen decapsulates kemCT with privateSeed under kemGen and opens ciphertext under the derived symmetric key and aad.
func kemOpen(kemGen uint32, privateSeed []byte, kemCT []byte, ciphertext []byte, aad []byte, info string) ([]byte, bool) {
	scheme, ok := encryption.EncapsulationScheme(kemGen)
	if !ok {
		return nil, false
	}
	return scheme.Open(privateSeed, kemCT, ciphertext, aad, info)
}

func (b *Bounce) isEncryptedDevice(peer ID) bool {
	b.contacts.encryptedDeviceCacheMutex.Lock()
	_, ok := b.contacts.encryptedDeviceCache[peer]
	b.contacts.encryptedDeviceCacheMutex.Unlock()
	return ok
}

func (b *Bounce) setEncryptedDeviceOwner(deviceID, ownerID ID) {
	b.contacts.encryptedDeviceCacheMutex.Lock()
	if b.contacts.encryptedDeviceCache == nil {
		b.contacts.encryptedDeviceCache = map[ID]ID{}
	}
	b.contacts.encryptedDeviceCache[deviceID] = ownerID
	b.contacts.encryptedDeviceCacheMutex.Unlock()
	b.peerIdentitiesChanged()
}

func (b *Bounce) evictEncryptedDeviceCache(deviceID ID) (ID, bool) {
	b.contacts.encryptedDeviceCacheMutex.Lock()
	claimedBy, squatted := b.contacts.encryptedDeviceCache[deviceID]
	if squatted {
		delete(b.contacts.encryptedDeviceCache, deviceID)
	}
	b.contacts.encryptedDeviceCacheMutex.Unlock()
	return claimedBy, squatted
}

// encryptedDevice stores any known encrypted device (both our own encrypted sync devices and contacts' encrypted
// devices, distinguished by UserID) along with its verified ML-DSA-87 signing key so frames and listener updates
// signed by that host can be verified locally.
type encryptedDevice struct {
	ID                  ID `gorm:"primary_key;"`
	UserID              ID `gorm:"index"`
	SignatureGeneration uint32
	PublicSigningKey    []byte
	ManagementKeyHash   string // Local-only hash of the management key currently active on this host when it lags behind our current user key
	Name                string
	CreatedAt           int64
	LastSeen            int64
}

// sendToEncryptedDevices stores a frame, sealed, on every online encrypted device of every user in scope.  Each
// copy is addressed to the mailboxes of the conversation it belongs to (see mailbox.go), so the host learns nothing
// about who is in scope.
func (b *Bounce) sendToEncryptedDevices(br broadcastable) {
	reKey, err := b.replacesUserKeys(br)
	if err != nil {
		log.WithFields(log.Fields{
			"id":    br.getID(),
			"error": err.Error(),
		}).Error("cannot tell whether an update user replaces our keys, not sealing it for encrypted devices")
		return
	}

	// A re-key goes to our own encrypted devices; everything else to those of every user in scope
	var hosts map[ID]*remoteDevice
	if reKey {
		hosts = b.onlineEncryptedSyncDevices()
	} else {
		hosts = b.onlineEncryptedDevicesOf(b.getUsersInScope(br))
	}

	// Each host gets its own copy, sealed to the mailboxes its owner can read.  A host we know to hold the frame
	// already, because it is where we got it, is not sent another.
	for hostID, rd := range hosts {
		if b.isDeliveredTo(br, hostID) {
			continue
		}
		ef := b.sealForHost(br, hostID)
		if ef == nil {
			continue
		}
		rd.send(*ef)
	}
}

// replacesUserKeys reports whether a frame is the update that replaces our user keys.  That frame carries the new
// keySet wrapped individually under each unrevoked sibling device's ML-KEM public key, so it is sealed into our
// sync mailboxes (including prior user keys' sync mailboxes so offline siblings can fetch it) on our own hosts only.
// An update user we cannot classify is an error, so that it is never sealed the ordinary way by default.
func (b *Bounce) replacesUserKeys(br broadcastable) (bool, error) {
	if br.getType() != typeUpdateUser {
		return false, nil
	}
	if uu, ok := br.(*updateUser); ok {
		return uu.Type == updateUserTypeReplaceKeys, nil
	}

	var uu updateUser
	err := unmarshalMsgpack(br.getPayload(), &uu)
	if err != nil {
		return false, err
	}
	return uu.Type == updateUserTypeReplaceKeys, nil
}

// onlineEncryptedDevicesOf returns the connected encrypted devices belonging to any of the given users
func (b *Bounce) onlineEncryptedDevicesOf(users []user) map[ID]*remoteDevice {
	available := map[ID]*remoteDevice{}
	for _, u := range users {
		for _, devID := range u.encryptedDeviceIDs() {
			rd := b.getRemoteDevice(devID)
			if rd.connectedSockets() > 0 {
				available[devID] = rd
			}
		}
	}
	return available
}

// onlineEncryptedSyncDevices returns our own connected encrypted devices
func (b *Bounce) onlineEncryptedSyncDevices() map[ID]*remoteDevice {
	cu, ok := b.currentUser()
	if !ok {
		return map[ID]*remoteDevice{}
	}
	var allEDs []encryptedDevice
	err := b.database.Where("user_id = ?", cu.ID).Find(&allEDs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading all encrypted sync devices")
	}

	available := map[ID]*remoteDevice{}
	for _, ed := range allEDs {
		rd := b.getRemoteDevice(ed.ID)
		if rd.connectedSockets() > 0 {
			available[ed.ID] = rd
		}
	}
	return available
}

// sealForHost seals one copy of a frame for one encrypted device.  It is the only way a frame is sealed, for a live
// broadcast and for a catch up alike, so the two cannot disagree about which mailboxes a frame belongs in.  Every
// host gets a copy of its own, with its own ID and key, so hosts cannot recognise each other's copies.
func (b *Bounce) sealForHost(br broadcastable, hostID ID) *encryptedFrame {
	reKey, err := b.replacesUserKeys(br)
	if err != nil {
		log.WithFields(log.Fields{
			"id":    br.getID(),
			"error": err.Error(),
		}).Error("cannot tell whether an update user replaces our keys, not sealing it for encrypted devices")
		return nil
	}

	var secrets [][]byte
	if reKey {
		owner := b.encryptedDeviceOwner(hostID)
		if owner != b.currentUserID() {
			log.WithFields(log.Fields{
				"id":   br.getID(),
				"type": br.getType(),
				"host": hostID,
			}).Debug("skipping re-key frame for encrypted device owned by another user")
			return nil
		}
		secrets = b.reKeySecrets(br)
		if len(secrets) == 0 {
			// None of our other devices still needs it
			log.WithFields(log.Fields{
				"id":   br.getID(),
				"type": br.getType(),
				"host": hostID,
			}).Debug("skipping re-key frame because no other device needs it")
			return nil
		}
	} else {
		secrets, err = b.hostSecretsFor(br, hostID)
		if err != nil {
			entry := log.WithFields(log.Fields{
				"id":    br.getID(),
				"type":  br.getType(),
				"host":  hostID,
				"error": err.Error(),
			})
			if errors.Is(err, errNothingToSealTo) {
				entry.Debug("not sealing frame for encrypted device")
			} else {
				entry.Warn("could not seal frame for encrypted device")
			}
			return nil
		}
	}

	ef, err := b.sealFrame(br, secrets, b.copySettingsFor(br))
	if err != nil {
		log.WithFields(log.Fields{
			"id":    br.getID(),
			"error": err.Error(),
		}).Error("error sealing frame for encrypted device")
		return nil
	}
	b.recordSealedCopy(ef.ID, hostID, br)
	return ef
}

// reKeySecrets returns the secrets a frame that replaces our user keys is sealed to on our own hosts: our sync
// mailbox(es) (current and historical user KEM keys) whenever at least one unrevoked sibling device still needs the
// frame.  The new keySet inside the frame is ML-KEM-wrapped per unrevoked sibling device, so a revoked device that
// reads from an old sync mailbox still cannot decapsulate the new user keys.
func (b *Bounce) reKeySecrets(br broadcastable) [][]byte {
	me, ok := b.currentUser()
	if !ok || len(me.PrivateKEMKey) == 0 {
		log.Error("cannot seal re-key frames with no current user")
		return nil
	}

	needsDelivery := false
	for _, devID := range b.getBroadcastScope(br, true) {
		recipientDevice, ok := b.getDeviceByID(devID)
		if !ok {
			continue
		}
		if recipientDevice.UserID != me.ID {
			log.Error("refusing to seal a re-key frame for a device that isn't mine")
			continue
		}
		needsDelivery = true
		break
	}
	if !needsDelivery {
		return nil
	}

	secrets := [][]byte{}
	for _, priv := range b.ownPrivateKEMKeys(me.PrivateKEMKey) {
		secrets = append(secrets, syncThreadSecret(priv))
	}
	return secrets
}

// copySettingsFor decides, per frame type, how a copy on an encrypted device behaves beyond its mailboxes: when the
// host should delete it on its own, whether it is ephemeral history (expiring after encryptedHostRetention and
// removable by history clears), and which slot it occupies (see mailbox.go).  Messages, read receipts, chunk offers,
// and message attachment files are ephemeral history, while persistent state frames (contacts, devices, profile/group
// updates, consensus confirmations, settings, drafts, and icons) stay indefinitely and survive history clears so a
// device can catch up after months offline.  Drafts take the slot of their thread so the host keeps only the newest,
// including an empty one that clears the thread, which stays until the next draft replaces it.  Everything else takes
// a random slot.
func (b *Bounce) copySettingsFor(br broadcastable) copySettings {
	settings := copySettings{Slot: randomSlot()}
	switch br.getType() {
	case typeDirectMessage:
		settings.Expires = true
		if item, ok := br.(*directMessage); ok {
			settings.DeleteAt = item.DeleteAt
		}
	case typeGroupMessage:
		settings.Expires = true
		if item, ok := br.(*groupMessage); ok {
			settings.DeleteAt = item.DeleteAt
		}
	case typeReadReceipt, typeChunkOffer, typeEncryptedChunkOffer:
		settings.Expires = true
	case typeFile:
		if item, ok := br.(*file); ok && item.Type == fileTypeMessageAttachment {
			settings.Expires = true
		}
	case typeDraft:
		if item, ok := br.(*draft); ok {
			if me, ok := b.currentUser(); ok {
				settings.Slot = draftSlot(syncThreadSecret(me.PrivateKEMKey), item.Thread)
				settings.Version = item.Timestamp
			}
		}
	}
	return settings
}

func (b *Bounce) getUsersInScope(br broadcastable) []user {
	// Get all of the users that should receive this frame
	var users []user
	scope := br.getScope(b.currentUserID())
	if scope == scopeSync {
		currentUser, ok := b.currentUser()
		if !ok {
			log.Error("cannot get users in scope before profile exists")
			return users
		}
		users = append(users, currentUser)
	} else if scope == scopeUser {
		err := b.database.Preload(clause.Associations).Where("id = ? OR id = ?", b.currentUserID(), br.getDestination(b.currentUserID())).Find(&users).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up users")
		}
	} else if scope == scopeGroup {
		var destinationGroup group
		err := b.database.Preload("Users.Devices").Preload(clause.Associations).First(&destinationGroup, "id = ?", br.getDestination(b.currentUserID())).Error
		if err == nil {
			for _, u := range destinationGroup.Users {
				users = append(users, u)
			}
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("database error looking up group while getting users in group scope for encryption, using sync scope")
			currentUser, ok := b.currentUser()
			if !ok {
				log.Error("cannot get users in scope before profile exists")
				return users
			}
			users = append(users, currentUser)
		}
	} else if scope == scopeGlobal {
		users = b.getUsersInGlobalScope(br.getAuthor())
	} else if scope == scopeCustom {
		users = b.getUsersInCustomScope(br)
		profileIncluded := false
		for _, u := range users {
			if u.ID == b.currentUserID() {
				profileIncluded = true
			}
		}
		if !profileIncluded {
			currentUser, ok := b.currentUser()
			if !ok {
				log.Error("cannot get users in scope before profile exists")
				return users
			}
			users = append(users, currentUser)
		}
	} else if scope == scopeGroupWithInvites {
		users = b.getUsersInGroupWithInvitesScope(br)
	} else {
		log.WithFields(log.Fields{
			"destination": br.getDestination(b.currentUserID()),
			"type":        br.getType(),
			"scope":       scope,
		}).Error("unknown broadcast scope for encrypted frame")
	}

	var unblockedUsers []user
	for _, u := range users {
		if !b.blockedUser(u.ID) {
			unblockedUsers = append(unblockedUsers, u)
		}
	}

	return unblockedUsers
}

func (b *Bounce) getUsersInGlobalScope(userID ID) []user {
	var users []user
	if userID == b.currentUserID() {
		// Anything global that we create is for every user we know.  None of them is left out: a frame is sealed
		// to mailboxes, not to users, so how many of them there are does not limit it (see threadSecretsFor).
		err := b.database.Find(&users).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error getting all users")
		}
	} else {
		userMap := map[ID]user{}

		// Include the frame's author so their own global frames (such as updateUser and device records) can be
		// sealed into the DM mailbox we share with them when relaying to their encrypted devices even if we
		// share no groups.
		var author user
		if err := b.database.Preload(clause.Associations).First(&author, "id = ?", userID).Error; err == nil {
			userMap[author.ID] = author
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up author during overlap scope calculation")
		}

		// Find all the groups this user is in
		var groups []group
		err := b.database.
			Distinct().
			Select("groups.id").
			Joins("JOIN group_users ON group_users.group_id = groups.id").
			Where("user_id = ?", userID).
			Find(&groups).
			Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up groups user is in")
		}

		// Collect all of the devices belonging to all of the users and invites in these groups
		for _, g := range groups {
			state, err := b.currentGroupState(g.ID)
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error getting consensus state for group during overlap scope calculation")
				continue
			}

			for _, userID := range state.users {
				var u user
				err := b.database.Preload(clause.Associations).First(&u, "id = ?", userID).Error
				if err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						log.WithFields(log.Fields{
							"user_id": userID,
						}).Error("group contains user not found in database")
						continue
					} else {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Fatal("database error looking up user")
					}
				}
				userMap[u.ID] = u
			}

			for _, userID := range state.invites {
				var u user
				err := b.database.Preload(clause.Associations).First(&u, "id = ?", userID).Error
				if err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						log.WithFields(log.Fields{
							"user_id": userID,
						}).Error("group contains invited user not found in database")
						continue
					} else {
						log.WithFields(log.Fields{
							"error": err.Error(),
						}).Fatal("database error looking up user")
					}
				}
				userMap[u.ID] = u
			}
		}

		for _, u := range userMap {
			users = append(users, u)
		}
	}
	return users
}

func (b *Bounce) getUsersInCustomScope(br broadcastable) []user {
	var users = []user{}

	var cs customScope
	err := b.database.Where("id = ?", br.getDestination(b.currentUserID())).First(&cs).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"frame_id": br.getID(),
				"type":     br.getType(),
				"id":       br.getID(),
				"scope":    br.getDestination(b.currentUserID()),
			}).Error("cannot broadcast to unknown custom scope")
			return users

		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up custom scope")
		}
	}

	userIDs := map[ID]bool{}
	for _, devID := range cs.deviceIDs() {
		if b.devicePool.isRevoked(devID) {
			continue
		}
		dev, ok := b.getDeviceByID(devID)
		if ok {
			userIDs[dev.UserID] = true
		}
	}

	userList := []ID{}
	for userID, _ := range userIDs {
		userList = append(userList, userID)
	}
	err = b.database.Where("id IN (?)", userList).Find(&users).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up users")
	}

	return users
}

func (b *Bounce) getUsersInGroupWithInvitesScope(br broadcastable) []user {
	var users []user

	var destinationGroup group
	err := b.database.Preload("Users.Devices").Preload(clause.Associations).First(&destinationGroup, "id = ?", br.getDestination(b.currentUserID())).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Warn("group not found when trying to get users in group with invite scope")

			currentUser, ok := b.currentUser()
			if !ok {
				log.Error("cannot get users in scope before profile exists")
				return users
			}
			users = append(users, currentUser)
			return users
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up group")
		}
	}
	for _, u := range destinationGroup.Users {
		users = append(users, u)
	}
	invites, err := parseIDList(destinationGroup.Invites)
	if err != nil {
		log.WithFields(log.Fields{
			"error":    err.Error(),
			"group_id": destinationGroup.ID,
		}).Error("skipping invalid IDs in group invite list")
	}
	for _, userID := range invites {
		var u user
		err := b.database.Preload(clause.Associations).First(&u, "id = ?", userID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"frame_id":    br.getID(),
					"destination": br.getDestination(b.currentUserID()),
					"type":        br.getType(),
				}).Error("user not found when adding invitees to group scope")
				continue
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error loading user from database")
			}
		}
		users = append(users, u)
	}

	return users
}
