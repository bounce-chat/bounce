package chat

import (
	"errors"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/wire"
	"github.com/bounce-chat/bounce/encryption"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const (
	signatureGenerationMLDSA87 uint32 = wire.SignatureGenerationMLDSA87

	deviceIDDomain               = wire.DeviceIDDomain
	deviceSelfSignatureDomain    = wire.DeviceSelfSignatureDomain
	deviceSignedContainerContext = wire.DeviceSignedContainerContext
	deviceHandshakeContext       = wire.DeviceHandshakeContext
	deviceSelfSignatureContext   = wire.DeviceSelfSignatureContext
	deviceIntroductionContext    = wire.DeviceIntroductionContext
	deviceAddUserContext         = wire.DeviceAddUserContext
	encryptedDeviceBindContext   = wire.EncryptedDeviceBindContext
)

var (
	errUnsupportedSignatureGeneration = wire.ErrUnsupportedSignatureGeneration
	errInvalidDeviceSigningKey        = wire.ErrInvalidDeviceSigningKey
)

// localDeviceIdentity persists this install's own ML-DSA-87 signing keypair before a profile exists (and on
// encrypted devices that never hold a profile), so the bidirectional device handshake and initial listener
// consent frames work immediately on startup.
type localDeviceIdentity struct {
	ID                  ID `gorm:"primary_key;"`
	SignatureGeneration uint32
	PublicSigningKey    []byte
	PrivateSigningKey   []byte
	CreatedAt           int64
}

func validDeviceSigningPublicKey(sigGen uint32, key []byte) bool {
	return wire.ValidDeviceSigningPublicKey(sigGen, key)
}
func validDeviceSigningPrivateKey(sigGen uint32, seed []byte) bool {
	return wire.ValidDeviceSigningPrivateKey(sigGen, seed)
}
func deviceIDFromSigningKey(sigGen uint32, publicKey []byte) ID {
	return wire.DeviceIDFromSigningKey(sigGen, publicKey)
}
func signWithDeviceKey(sigGen uint32, privateSeed, message []byte, context string) ([]byte, error) {
	return wire.SignWithDeviceKey(sigGen, privateSeed, message, context)
}
func verifyWithDeviceKey(sigGen uint32, publicKey, message, signature []byte, context string) bool {
	return wire.VerifyWithDeviceKey(sigGen, publicKey, message, signature, context)
}

func (b *Bounce) ensureLocalDeviceIdentity() {
	var identity localDeviceIdentity
	err := b.database.First(&identity).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithError(err).Fatal("database error loading local device identity")
		}
		sigGen := encryption.CurrentSignatureGeneration
		algo, ok := encryption.SignatureAlgorithm(sigGen)
		if !ok {
			log.WithField("generation", sigGen).Fatal("unsupported current device signature generation")
		}
		pub, priv, genErr := algo.GenerateKey()
		if genErr != nil {
			log.WithError(genErr).Fatal("error generating local device signing key")
		}
		identity = localDeviceIdentity{
			ID:                  deviceIDFromSigningKey(sigGen, pub),
			SignatureGeneration: sigGen,
			PublicSigningKey:    pub,
			PrivateSigningKey:   priv,
			CreatedAt:           time.Now().Unix(),
		}
		if createErr := b.database.Create(&identity).Error; createErr != nil {
			log.WithError(createErr).Fatal("database error saving local device identity")
		}
	}

	b.localDeviceID = identity.ID
	b.localSigGen = identity.SignatureGeneration
	b.localPublicSignKey = identity.PublicSigningKey
	b.localPrivateSignKey = identity.PrivateSigningKey
}

func (b *Bounce) signAsLocalDevice(message []byte, context string) []byte {
	sig, err := signWithDeviceKey(b.localSigGen, b.localPrivateSignKey, message, context)
	if err != nil {
		log.WithError(err).Fatal("error signing with local device key")
	}
	return sig
}

func (b *Bounce) lookupDeviceSigningKeyAndOwner(deviceID ID) (uint32, []byte, ID, bool, bool) {
	if deviceID == NilID {
		return 0, nil, NilID, false, false
	}
	if deviceID == b.localDeviceID && len(b.localPublicSignKey) > 0 {
		if !b.encrypted {
			if u, ok := b.currentUser(); ok {
				return b.localSigGen, b.localPublicSignKey, u.ID, true, true
			}
		}
		return b.localSigGen, b.localPublicSignKey, NilID, false, true
	}

	if !b.encrypted && b.database != nil {
		var dev device
		if err := b.database.Select("user_id", "signature_generation", "public_signing_key").Where("id = ?", deviceID).First(&dev).Error; err == nil {
			if validDeviceSigningPublicKey(dev.SignatureGeneration, dev.PublicSigningKey) {
				return dev.SignatureGeneration, dev.PublicSigningKey, dev.UserID, true, true
			}
		}

		var encDev encryptedDevice
		if err := b.database.Select("signature_generation", "public_signing_key").Where("id = ?", deviceID).First(&encDev).Error; err == nil {
			if validDeviceSigningPublicKey(encDev.SignatureGeneration, encDev.PublicSigningKey) {
				return encDev.SignatureGeneration, encDev.PublicSigningKey, NilID, false, true
			}
		}
	}

	if b.devicePool != nil {
		b.devicePool.DeviceMutex.Lock()
		rd, ok := b.devicePool.Devices[deviceID]
		b.devicePool.DeviceMutex.Unlock()
		if ok {
			sigGen, pubKey := rd.SigningKey()
			if validDeviceSigningPublicKey(sigGen, pubKey) {
				return sigGen, pubKey, NilID, false, true
			}
		}
	}

	return 0, nil, NilID, false, false
}

func (b *Bounce) lookupDeviceSigningKey(deviceID ID) (uint32, []byte, bool) {
	sigGen, pubKey, _, _, ok := b.lookupDeviceSigningKeyAndOwner(deviceID)
	return sigGen, pubKey, ok
}

func (b *Bounce) verifyDeviceSignatureByID(deviceID ID, message, signature []byte, context string) bool {
	sigGen, pubKey, ok := b.lookupDeviceSigningKey(deviceID)
	if !ok || deviceIDFromSigningKey(sigGen, pubKey) != deviceID {
		return false
	}
	return verifyWithDeviceKey(sigGen, pubKey, message, signature, context)
}

func (b *Bounce) lookupGroupDeviceSigningKey(groupID, deviceID ID) (uint32, []byte, bool) {
	if sigGen, pubKey, ok := b.lookupDeviceSigningKey(deviceID); ok {
		return sigGen, pubKey, true
	}
	if groupID == NilID || deviceID == NilID || b.database == nil {
		return 0, nil, false
	}

	var gc groupCreation
	if err := b.database.Select("data").First(&gc, "id = ?", groupID).Error; err == nil {
		var g group
		if unmarshalMsgpack(gc.Data, &g) == nil {
			for _, u := range g.Users {
				for _, dev := range u.Devices {
					if dev.ID == deviceID && validDeviceSigningPublicKey(dev.SignatureGeneration, dev.PublicSigningKey) &&
						deviceIDFromSigningKey(dev.SignatureGeneration, dev.PublicSigningKey) == deviceID {
						return dev.SignatureGeneration, dev.PublicSigningKey, true
					}
				}
			}
		}
	}

	var invites []updateGroup
	if err := b.database.Select("data").Where("target = ? AND type = ?", groupID, updateGroupTypeInviteUser).Find(&invites).Error; err == nil {
		for _, inv := range invites {
			var u user
			if unmarshalMsgpack(inv.Data, &u) != nil {
				continue
			}
			for _, dev := range u.Devices {
				if dev.ID == deviceID && validDeviceSigningPublicKey(dev.SignatureGeneration, dev.PublicSigningKey) &&
					deviceIDFromSigningKey(dev.SignatureGeneration, dev.PublicSigningKey) == deviceID {
					return dev.SignatureGeneration, dev.PublicSigningKey, true
				}
			}
		}
	}

	return 0, nil, false
}
