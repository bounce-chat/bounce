package chat

import (
	"encoding/binary"
	"errors"
	"sync"
	"time"

	"github.com/bounce-chat/bounce/encryption"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const (
	signatureGenerationMLDSA87 uint32 = encryption.SignatureGenerationMLDSA87

	deviceIDDomain               = "bounce-device-id:"
	deviceSelfSignatureDomain    = "bounce-device-self-signature:"
	deviceSignedContainerContext = "bounce-frame-signature"
	deviceHandshakeContext       = "bounce-device-handshake"
	deviceSelfSignatureContext   = "bounce-device-self-signature"
	deviceIntroductionContext    = "bounce-device-introduction"
	deviceAddUserContext         = "bounce-add-user"
	encryptedDeviceBindContext   = "bounce-encrypted-device-binding"
)

var (
	errUnsupportedSignatureGeneration = errors.New("unsupported device signature generation")
	errInvalidDeviceSigningKey        = errors.New("invalid device signing key")
)

const maxVerifiedDeviceSignatureCacheEntries = 65536

var verifiedDeviceSignaturesMutex sync.RWMutex
var verifiedDeviceSignatures = map[[32]byte]struct{}{}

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
	algo, ok := encryption.SignatureAlgorithm(sigGen)
	if !ok {
		return false
	}
	return algo.ValidPublicKey(key)
}

func validDeviceSigningPrivateKey(sigGen uint32, seed []byte) bool {
	algo, ok := encryption.SignatureAlgorithm(sigGen)
	if !ok {
		return false
	}
	return algo.ValidPrivateKey(seed)
}

// deviceIDFromSigningKey derives the canonical 32-byte device ID directly from its signature generation and
// public signing key.  This makes every peer's identity self-verifying from the device handshake alone,
// including pre-profile sync requesters, strangers, and encrypted devices.
func deviceIDFromSigningKey(sigGen uint32, publicKey []byte) ID {
	if len(publicKey) == 0 {
		return NilID
	}
	hasher := newHasher()
	hasher.Write([]byte(deviceIDDomain))
	hasher.Write(binary.BigEndian.AppendUint32(nil, sigGen))
	hasher.Write(publicKey)
	var id ID
	copy(id[:], hasher.Sum(nil))
	return id
}

func signWithDeviceKey(sigGen uint32, privateSeed, message []byte, context string) ([]byte, error) {
	algo, ok := encryption.SignatureAlgorithm(sigGen)
	if !ok {
		return nil, errUnsupportedSignatureGeneration
	}
	return algo.Sign(privateSeed, message, context)
}

// verifyWithDeviceKey verifies a device signature and memoizes valid results.  Cryptographic signature
// validity for a (sigGen, publicKey, context, message, signature) tuple is immutable, so caching valid
// verifications avoids repeated ML-DSA-87 work during consensus reloads while keeping revocation, ownership,
// and graph checks dynamic.
func verifyWithDeviceKey(sigGen uint32, publicKey, message, signature []byte, context string) bool {
	if len(publicKey) == 0 || len(signature) == 0 {
		return false
	}
	algo, ok := encryption.SignatureAlgorithm(sigGen)
	if !ok {
		return false
	}

	hasher := newHasher()
	hasher.Write(binary.BigEndian.AppendUint32(nil, sigGen))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(publicKey))))
	hasher.Write(publicKey)
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(context))))
	hasher.Write([]byte(context))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(message))))
	hasher.Write(message)
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(signature))))
	hasher.Write(signature)
	var key [32]byte
	copy(key[:], hasher.Sum(nil))

	verifiedDeviceSignaturesMutex.RLock()
	_, cached := verifiedDeviceSignatures[key]
	verifiedDeviceSignaturesMutex.RUnlock()
	if cached {
		return true
	}

	if !algo.Verify(publicKey, message, signature, context) {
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

// ensureLocalDeviceIdentity loads or creates this install's ML-DSA-87 signing keypair in the database.
func (b *Bounce) ensureLocalDeviceIdentity() {
	var identity localDeviceIdentity
	err := b.database.First(&identity).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error loading local device identity")
		}
		sigGen := encryption.CurrentSignatureGeneration
		algo, ok := encryption.SignatureAlgorithm(sigGen)
		if !ok {
			log.WithFields(log.Fields{
				"generation": sigGen,
			}).Fatal("unsupported current device signature generation")
		}
		pub, priv, genErr := algo.GenerateKey()
		if genErr != nil {
			log.WithFields(log.Fields{
				"error": genErr.Error(),
			}).Fatal("error generating local device signing key")
		}
		identity = localDeviceIdentity{
			ID:                  deviceIDFromSigningKey(sigGen, pub),
			SignatureGeneration: sigGen,
			PublicSigningKey:    pub,
			PrivateSigningKey:   priv,
			CreatedAt:           time.Now().Unix(),
		}
		if createErr := b.database.Create(&identity).Error; createErr != nil {
			log.WithFields(log.Fields{
				"error": createErr.Error(),
			}).Fatal("database error saving local device identity")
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
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error signing with local device key")
	}
	return sig
}

// lookupDeviceSigningKeyAndOwner returns the verified (SignatureGeneration, PublicSigningKey,
// UserID, identityKnown, keyKnown) for deviceID.
//
// identityKnown is true only for regular user devices (the local non-encrypted device with a profile
// or rows in the devices table). Encrypted devices and active handshake peers in devicePool return
// keyKnown=true so their signatures verify cryptographically, but identityKnown=false / UserID=NilID
// so they can never satisfy signedByUser checks.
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
		b.devicePool.deviceMutex.Lock()
		rd, ok := b.devicePool.devices[deviceID]
		b.devicePool.deviceMutex.Unlock()
		if ok {
			sigGen, pubKey := rd.signingKey()
			if validDeviceSigningPublicKey(sigGen, pubKey) {
				return sigGen, pubKey, NilID, false, true
			}
		}
	}

	return 0, nil, NilID, false, false
}

// lookupDeviceSigningKey returns the verified (SignatureGeneration, PublicSigningKey) for deviceID from:
// 1. this local device,
// 2. stored devices or encrypted devices in the database, or
// 3. an active remoteDevice whose key was proven during the bidirectional device handshake.
func (b *Bounce) lookupDeviceSigningKey(deviceID ID) (uint32, []byte, bool) {
	sigGen, pubKey, _, _, ok := b.lookupDeviceSigningKeyAndOwner(deviceID)
	return sigGen, pubKey, ok
}

func (b *Bounce) verifyDeviceSignatureByID(deviceID ID, message, signature []byte, context string) bool {
	sigGen, pubKey, ok := b.lookupDeviceSigningKey(deviceID)
	if !ok {
		return false
	}
	if deviceIDFromSigningKey(sigGen, pubKey) != deviceID {
		return false
	}
	return verifyWithDeviceKey(sigGen, pubKey, message, signature, context)
}

// lookupGroupDeviceSigningKey resolves a device's signing key first from normal storage/connections, and if not
// yet persisted (for example during catch-up before writeGroupConsensus saves carried users), from the group's
// groupCreation or InviteUser updateGroup records.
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
