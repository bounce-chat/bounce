package chat

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const userIntroductionProfile = "profile"
const userIntroductionAddUser = "add_user"
const userIntroductionGroup = "group"

const maximumUserImages = 128
const maximumEncryptedDevicesPerUser = 100
const maximumCarriedUserUpdates = 1 + maximumEncryptedDevicesPerUser

var errInvalidUserName = errors.New("invalid name")
var errInvalidUserImages = errors.New("user images is not a list of IDs")
var errInvalidEncryptedDevices = errors.New("user encrypted devices is not a list of device IDs")
var errTooManyDeviceRevocations = errors.New("user has too many device revocations")
var errInvalidDeviceRevocation = errors.New("user device revocation frame is too large")
var errTooManyUserUpdates = errors.New("user has too many carried user updates")
var errInvalidUserUpdate = errors.New("user carried update frame is too large")

type user struct {
	ID                         ID `gorm:"primary_key;"`
	Name                       string
	Images                     string
	Profile                    bool   `gorm:"index:,where:profile = true" msgpack:"-"`
	EncryptedDevices           string `msgpack:"-"`
	SigningGeneration          uint32 `msgpack:"-"`
	PublicSigningKey           []byte `msgpack:"-"`
	PrivateSigningKey          []byte `msgpack:"-"`
	KEMGeneration              uint32 `msgpack:"-"`
	PublicKEMKey               []byte `msgpack:"-"`
	PrivateKEMKey              []byte `msgpack:"-"`
	OpenDM                     bool   `msgpack:"-"`
	LastOpened                 int64  `msgpack:"-"`
	Retention                  int64  `msgpack:"-"`
	ClearBefore                int64  `msgpack:"-"`
	MutedUntil                 int64  `msgpack:"-"`
	LastActivity               int64  `msgpack:"-"`
	ReadReceiptsOverridden     bool   `msgpack:"-"`
	ReadReceiptsEnabled        bool   `msgpack:"-"`
	TypingIndicatorsOverridden bool   `msgpack:"-"`
	TypingIndicatorsEnabled    bool   `msgpack:"-"`
	IntroductionMethod         string `msgpack:"-"`
	IntroductionTime           int64  `msgpack:"-"`
	IntroductionMetadata       ID     `msgpack:"-"`
	Alias                      string `msgpack:"-"`
	Notes                      string `msgpack:"-"`
	Blocked                    bool   `msgpack:"-"`
	Accepted                   bool   `msgpack:"-"`
	Devices                    []device
	DeviceRevocations          [][]byte         `gorm:"-"`
	UserUpdates                [][]byte         `gorm:"-"`
	Groups                     []group          `gorm:"many2many:group_users;" msgpack:"-"`
	ProfileSettings            *profileSettings `msgpack:"-"`
}

const userIDDomain = "bounce-user-id:"

func generateUserID(n nonce, originalDeviceID ID) ID {
	ch := &contentHasher{hasher: newHasher()}
	ch.hasher.Write([]byte(userIDDomain))
	ch.hasher.Write(n[:])
	ch.id(originalDeviceID)
	return ch.generate()
}

func userIDMatchesOriginalDevice(id ID, orig device) bool {
	return id != NilID && orig.Nonce != noNonce && orig.ID != NilID &&
		id == generateUserID(orig.Nonce, orig.ID)
}

func (u *user) BeforeCreate(tx *gorm.DB) error {
	if u.ID == NilID {
		return errors.New("user ID must be set before creation")
	}

	if err := validUserRecord(*u); err != nil {
		return err
	}

	var original *device
	for i := range u.Devices {
		if u.Devices[i].Signature == nil {
			if original != nil {
				return errors.New("user has more than one original device")
			}
			original = &u.Devices[i]
		}
	}
	if original == nil {
		var stored []device
		if err := tx.Preload("Signature").Where("user_id = ?", u.ID).Find(&stored).Error; err != nil {
			return err
		}
		for i := range stored {
			if stored[i].Signature == nil {
				if original != nil {
					return errors.New("user has more than one original device")
				}
				original = &stored[i]
			}
		}
	}
	if original == nil || !userIDMatchesOriginalDevice(u.ID, *original) {
		return errors.New("user ID is not derived from its original device")
	}

	u.LastActivity = time.Now().Unix()

	return nil
}

func validUserRecord(u user) error {
	if !validUserName(u.Name) {
		return errInvalidUserName
	}
	if !validImageHistory(u.Images) {
		return errInvalidUserImages
	}
	if !validEncryptedDeviceList(u.EncryptedDevices) {
		return errInvalidEncryptedDevices
	}
	if len(u.PublicKEMKey) != 0 && !validKEMPublicKey(u.KEMGeneration, u.PublicKEMKey) {
		return errInvalidKeyMaterial
	}
	if len(u.DeviceRevocations) > defaultMaximumDevicesPerUser {
		return errTooManyDeviceRevocations
	}
	for _, rev := range u.DeviceRevocations {
		if len(rev) > maximumSmallControlFramePayload {
			return errInvalidDeviceRevocation
		}
	}
	if len(u.UserUpdates) > maximumCarriedUserUpdates {
		return errTooManyUserUpdates
	}
	for _, upd := range u.UserUpdates {
		if len(upd) > maximumDeviceFramePayload {
			return errInvalidUserUpdate
		}
	}
	return nil
}

func validEncryptedDeviceList(encryptedDevices string) bool {
	ids, err := parseIDList(encryptedDevices)
	return err == nil && len(ids) <= maximumEncryptedDevicesPerUser
}

func (u *user) encryptedDeviceIDs() []ID {
	ids, err := parseIDList(u.EncryptedDevices)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"user_id": u.ID,
		}).Error("skipping invalid IDs in user encrypted devices list")
	}
	return ids
}

func validImageHistory(images string) bool {
	ids, err := parseIDList(images)
	return err == nil && len(ids) <= maximumUserImages
}

func (u *user) exportedUser() User {
	return User{
		ID:               u.ID,
		Name:             u.Name,
		Alias:            u.Alias,
		Notes:            u.Notes,
		Blocked:          u.Blocked,
		Images:           u.images(),
		IntroductionTime: u.IntroductionTime,
		State: DMState{
			Open:                           u.OpenDM,
			Retention:                      u.Retention,
			MutedUntil:                     u.MutedUntil,
			LastActivity:                   u.LastActivity,
			OverrideReadReceiptSetting:     u.ReadReceiptsOverridden,
			ReadReceiptsEnabled:            u.ReadReceiptsEnabled,
			OverrideTypingIndicatorSetting: u.TypingIndicatorsOverridden,
			TypingIndicatorsEnabled:        u.TypingIndicatorsEnabled,
			LastOpened:                     u.LastOpened,
		},
	}
}

func (u *user) images() []ID {
	imageHistory, err := parseIDList(u.Images)
	if err != nil {
		log.WithFields(log.Fields{
			"error":   err.Error(),
			"user_id": u.ID,
		}).Error("skipping invalid IDs in user images list")
	}
	return imageHistory
}

func (b *Bounce) currentUser() (user, bool) {
	var currentUser user
	err := b.database.Preload("Devices.Signature").Preload("Devices.Listeners").Preload(clause.Associations).Where("profile = ?", true).First(&currentUser).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return currentUser, false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error loading current user")
		}
	}

	return currentUser, true
}

func (b *Bounce) CurrentUserID() ID {
	return b.currentUserID()
}

func (b *Bounce) currentUserID() ID {
	b.locks.currentUser.Lock()
	defer b.locks.currentUser.Unlock()

	if b.userID == NilID {
		currentUser, ok := b.currentUser()
		if !ok {
			log.Fatal("a current user must exist before currentUserID can be called")
		}
		b.userID = currentUser.ID
	}
	return b.userID
}

func (b *Bounce) getDMRetention(id ID) int64 {
	var u user
	err := b.database.Select("retention").First(&u, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Warn("error selecting message retention for unknown user")
			return 0
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error selecting message retention from user")
		}
	}
	return u.Retention
}

func (b *Bounce) addBlockedGroup(groupID ID) {
	var joinedBlockedGroups string
	err := b.database.Model(&profileSettings{}).Select("blocked_groups").Where("user_id = ?", b.currentUserID()).First(&joinedBlockedGroups).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting profile user blocked groups")
	}

	blocked := []string{}
	alreadyBlocked := false
	blockedIDs, err := parseIDList(joinedBlockedGroups)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("skipping invalid IDs in blocked groups list")
	}
	for _, blockedID := range blockedIDs {
		if blockedID == groupID {
			alreadyBlocked = true
		}
		blocked = append(blocked, blockedID.String())
	}
	if !alreadyBlocked {
		blocked = append(blocked, groupID.String())
	}

	err = b.database.Model(&profileSettings{}).Select("blocked_groups").Where("user_id = ?", b.currentUserID()).Update("blocked_groups", strings.Join(blocked, ",")).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error updating blocked groups list")
	}
}

func (b *Bounce) blockedGroups() []ID {
	var blocked []ID

	var settings profileSettings
	err := b.database.Select("blocked_groups").Where("user_id = ?", b.currentUserID()).First(&settings).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error selecting profile user blocked groups")
	}

	blocked, err = parseIDList(settings.BlockedGroups)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("skipping invalid IDs in blocked groups list")
	}

	return blocked
}

func (b *Bounce) SetProfile(profileName string, image []byte, deviceName string, actionID ID) {
	cloned := cloneBytes(image)
	b.enqueueTrackedAction(actionID, func() error {
		return b.setProfile(profileName, cloned, deviceName)
	})
}

func (b *Bounce) setProfile(profileName string, image []byte, deviceName string) error {
	if !validUserName(profileName) {
		return errInvalidUserName
	}
	if !validDeviceName(deviceName) {
		return errInvalidDeviceName
	}

	var count int64
	b.database.Model(&user{}).Where("profile = ?", true).Count(&count)
	if count > 0 {
		return errors.New("profile already exists on this device")
	}

	b.ensureLocalListeners()

	d := device{
		Nonce:               newNonce(),
		SignatureGeneration: b.localSigGen,
		PublicSigningKey:    b.localPublicSignKey,
		Timestamp:           b.nowUnix(),
	}
	d.ID = d.generateID()
	newID := generateUserID(d.Nonce, d.ID)
	d.UserID = newID
	b.signDevice(&d)

	// The icon is prepared after newID is derived so it carries the profile's author ID without querying
	// currentUserID before the user row exists, and published once the profile row is saved.
	var icon *file
	if len(image) > 0 {
		var err error
		icon, err = b.prepareEmbeddedFileForAuthor(newID, image, scopeGlobal, fileTypeUserImage)
		if err != nil {
			return errors.New("error preparing profile image: " + err.Error())
		}
	}

	deviceKEMGen, deviceKEMPublicKey, deviceKEMPrivateKey, err := generateKEMKey()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating device KEM keypair")
	}
	d.KEMGeneration = deviceKEMGen
	d.PublicKEMKey = deviceKEMPublicKey
	d.PrivateKEMKey = deviceKEMPrivateKey

	userKEMGen, publicKEMKey, privateKEMKey, err := generateKEMKey()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating user KEM keypair")
	}
	userSigGen, publicSigningKey, privateSigningKey, err := generateSigningKey()
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating user signing keypair")
	}

	u := &user{
		ID:                 newID,
		Name:               profileName,
		Profile:            true,
		SigningGeneration:  userSigGen,
		PublicSigningKey:   publicSigningKey,
		PrivateSigningKey:  privateSigningKey,
		KEMGeneration:      userKEMGen,
		PublicKEMKey:       publicKEMKey,
		PrivateKEMKey:      privateKEMKey,
		OpenDM:             true,
		Accepted:           true,
		IntroductionMethod: userIntroductionProfile,
		IntroductionTime:   d.Timestamp,
		Devices: []device{
			d,
		},
		ProfileSettings: defaultProfileSettings(),
	}
	if icon != nil {
		u.Images = icon.ID.String()
	} else {
		u.Images = ""
	}
	err = b.database.Create(u).Error
	if err != nil {
		return err
	}

	// Stamp our profile ID as the Author on the local addListener updateDevice row(s) created before the profile existed.
	_ = b.database.Table("update_devices").
		Where("target = ? AND type = ? AND author = ?", d.ID, updateDeviceTypeAddListener, NilID).
		Update("author", u.ID).Error

	b.storeUserKeyHistory(keySet{
		SigningGeneration: u.SigningGeneration,
		PublicSigningKey:  u.PublicSigningKey,
		PrivateSigningKey: u.PrivateSigningKey,
		KEMGeneration:     u.KEMGeneration,
		PublicKEMKey:      u.PublicKEMKey,
		PrivateKEMKey:     u.PrivateKEMKey,
	})

	// Persist a signed ReplaceKEMPublicKey frame synchronously so any carried user record created immediately
	// after SetProfile authenticates our KEM public key to peers without relying on unsigned wire fields.
	initialKEMData, err := marshalKEMPublicKeyPayload(u.KEMGeneration, u.PublicKEMKey)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling initial KEM public key payload")
	}
	initialKEM := updateUser{
		Signer:    b.localDeviceID,
		Nonce:     newNonce(),
		Target:    u.ID,
		Timestamp: d.Timestamp,
		Type:      updateUserTypeReplaceKEMPublicKey,
		Data:      initialKEMData,
	}
	initialKEM.ID = initialKEM.generateID()
	initialKEMPayload, err := msgpack.Marshal(&initialKEM)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling initial KEM public key update")
	}
	initialKEMSig := b.signFrame(typeUpdateUser, initialKEMPayload)
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&initialKEM).Error; err != nil {
			return err
		}
		return saveSignature(tx, initialKEMSig, initialKEM.ID)
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error saving initial KEM public key update")
	}
	if icon != nil {
		err := b.publishFile(icon, u.ID, u.ID)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Warn("error creating file for new profile image")
		}
	}

	b.emit(
		ProfileSet{
			User: u.exportedUser(),
			Device: Device{
				ID:        d.ID,
				Listeners: listenersToUI(b.deviceListeners(d.ID)),
				CreatedAt: d.Timestamp,
				Local:     true,
			},
		},
		SetDMState{
			ID: u.ID,
			State: DMState{
				Open:                           true,
				Retention:                      u.ProfileSettings.DefaultDMRetention,
				MutedUntil:                     0,
				OverrideReadReceiptSetting:     false,
				ReadReceiptsEnabled:            u.ProfileSettings.DefaultSendReadReceipts,
				OverrideTypingIndicatorSetting: false,
				TypingIndicatorsEnabled:        u.ProfileSettings.DefaultSendTypingIndicators,
			},
		},
	)

	b.background(func() {
		b.updateSettingsState()
		b.renameDevice(d.ID, deviceName)
		b.shareDeviceKEMKey(d.ID, d.KEMGeneration, d.PublicKEMKey)

		// Set the keys to their current values in an updateUser, wrapped for our own device, to keep a
		// permanent copy in update_users as well
		ks := keySet{
			SigningGeneration: u.SigningGeneration,
			PublicSigningKey:  u.PublicSigningKey,
			PrivateSigningKey: u.PrivateSigningKey,
			KEMGeneration:     u.KEMGeneration,
			PublicKEMKey:      u.PublicKEMKey,
			PrivateKEMKey:     u.PrivateKEMKey,
		}
		keySetData, err := b.wrapKeySetForOwnDevices(ks)
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("failed to wrap initial key set")
			return
		}

		err = b.applyAndBroadcastUpdateUser(updateUser{
			Nonce:     newNonce(),
			Target:    b.currentUserID(),
			Timestamp: d.Timestamp,
			Type:      updateUserTypeReplaceKeys,
			Data:      keySetData,
		})
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("failed to set initial keys in an updateUser")
		}
	})
	return nil
}

func (b *Bounce) directMessageWrittenBeforeHistoryCleared(userID ID, messageWrittenAt int64) bool {
	// User ID is computed via XOR of my ID with source and destination, if it's a self-DM it would be nil
	if userID == NilID {
		userID = b.currentUserID()
	}

	var u user
	err := b.database.Select("clear_before").First(&u, "id = ?", userID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"id":    userID,
				"error": err.Error(),
			}).Error("error selecting clear before for unknown user")
			return false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error selecting clear before from group")
		}
	}

	return messageWrittenAt < u.ClearBefore
}

func (b *Bounce) updateLastUserActivity(userID ID, timestamp int64) {
	var u user
	err := b.database.Where("id = ?", userID).First(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"user_id": userID,
			}).Error("error finding user for last activity update")
			return
		} else {
			log.WithFields(log.Fields{
				"user_id": userID,
			}).Fatal("database error finding user for last activity update")
		}
	}

	if timestamp > u.LastActivity {
		err = b.database.Model(&u).Update("last_activity", timestamp).Error
		if err != nil {
			log.WithFields(log.Fields{
				"user_id": userID,
			}).Fatal("database error updating user last activity")
		}
	}
}

func (b *Bounce) dmOpenByDefault(userID ID) bool {
	var u user
	err := b.database.Select("introduction_method").Where("id = ?", userID).First(&u).Error
	if err != nil {
		return false
	}

	return u.IntroductionMethod != userIntroductionGroup
}

func validUserName(name string) bool {
	if name == "" {
		return false
	}

	if name != strings.TrimSpace(name) {
		return false
	}

	if strings.Contains(name, "\n") {
		return false
	}

	return utf8.ValidString(name) && utf8.RuneCountInString(name) <= MaximumNameLength
}

func xor(one, two ID) ID {
	var xored ID
	for i := range one {
		xored[i] = one[i] ^ two[i]
	}
	return xored
}

func (b *Bounce) cacheBlockedUser(userID ID) {
	b.contacts.blockedUsersMutex.Lock()
	defer b.contacts.blockedUsersMutex.Unlock()

	if b.contacts.blockedUsers == nil {
		b.contacts.blockedUsers = map[ID]bool{}
	}
	b.contacts.blockedUsers[userID] = true
}

func (b *Bounce) cacheUnblockedUser(userID ID) {
	b.contacts.blockedUsersMutex.Lock()
	defer b.contacts.blockedUsersMutex.Unlock()

	delete(b.contacts.blockedUsers, userID)
}

func (b *Bounce) blockedUser(userID ID) bool {
	b.contacts.blockedUsersMutex.Lock()
	defer b.contacts.blockedUsersMutex.Unlock()

	_, ok := b.contacts.blockedUsers[userID]
	return ok
}

func (b *Bounce) peerOwner(peer ID) (ID, bool) {
	if b.encrypted {
		// An encrypted device holds no device or user records; it knows its peers only by the mailboxes they ask for
		return NilID, false
	}
	if dev, ok := b.getDeviceByID(peer); ok {
		return dev.UserID, true
	}
	b.contacts.encryptedDeviceCacheMutex.Lock()
	owner, ok := b.contacts.encryptedDeviceCache[peer]
	b.contacts.encryptedDeviceCacheMutex.Unlock()
	return owner, ok
}

func (b *Bounce) peerIsBlocked(peer ID) bool {
	owner, ok := b.peerOwner(peer)
	return ok && b.blockedUser(owner)
}

func (b *Bounce) SetDMLastOpened(userID ID, timestamp int64) {
	b.enqueueAction(func() {
		b.setDMLastOpened(userID, timestamp)
	})
}

func (b *Bounce) setDMLastOpened(userID ID, timestamp int64) {
	err := b.database.Table("users").Where("id = ?", userID).Updates(map[string]interface{}{"last_opened": timestamp}).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error updating user last opened time")
	}
}
