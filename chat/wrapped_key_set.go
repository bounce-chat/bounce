package chat

import (
	"crypto/rand"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/encryption"
)

const replaceKeysWrapInfo = "bounce-replace-keys-wrap"
const replaceKeysPayloadDomain = "bounce-replace-keys-payload"
const replaceKeysDEKDomain = "bounce-replace-keys-dek"

var maximumWrappedKeySetPayloadBytes = max(16*1024, signingPrivateKeySize+signingPublicKeySize+kemPrivateKeySize+kemPublicKeySize+sealedSymmetricKeySize+1024)

type keySet struct {
	SigningGeneration uint32
	PrivateSigningKey []byte
	PublicSigningKey  []byte
	KEMGeneration     uint32
	PrivateKEMKey     []byte
	PublicKEMKey      []byte
	Kek               []byte
}

type deviceKeyWrap struct {
	DeviceID      ID
	Generation    uint32
	KEMCiphertext []byte
	Ciphertext    []byte
}

type wrappedKeySet struct {
	Payload []byte
	Wraps   []deviceKeyWrap
}

func validKeySet(ks keySet) bool {
	if !validSigningPrivateKey(ks.SigningGeneration, ks.PrivateSigningKey) || !validSigningPublicKey(ks.SigningGeneration, ks.PublicSigningKey) {
		return false
	}
	if !validKEMPrivateKey(ks.KEMGeneration, ks.PrivateKEMKey) || !validKEMPublicKey(ks.KEMGeneration, ks.PublicKEMKey) {
		return false
	}
	if len(ks.Kek) != 0 && len(ks.Kek) != protocolSuite.Symmetric.KeySize() {
		return false
	}
	return true
}

func validWrappedKeySet(data []byte) error {
	if len(data) == 0 || len(data) > maximumReplaceKeysDataSize {
		return errInvalidKeyMaterial
	}
	var wks wrappedKeySet
	if err := unmarshalMsgpack(data, &wks); err != nil {
		return err
	}
	if len(wks.Payload) == 0 || len(wks.Payload) > maximumWrappedKeySetPayloadBytes {
		return errInvalidKeyMaterial
	}
	if len(wks.Wraps) == 0 || len(wks.Wraps) > defaultMaximumDevicesPerUser {
		return errInvalidKeyMaterial
	}
	for _, w := range wks.Wraps {
		if w.DeviceID == NilID || !validWrappedKeyShape(w.Generation, w.KEMCiphertext, w.Ciphertext) {
			return errInvalidKeyMaterial
		}
	}
	return nil
}

func (b *Bounce) wrapKeySetForOwnDevices(ks keySet) ([]byte, error) {
	plaintext, err := msgpack.Marshal(&ks)
	if err != nil {
		return nil, err
	}
	dek := make([]byte, protocolSuite.Symmetric.KeySize())
	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}
	payloadCT, err := protocolSuite.Symmetric.Seal(dek, plaintext, []byte(replaceKeysPayloadDomain))
	if err != nil {
		return nil, err
	}

	var devices []device
	err = b.database.Where("user_id = ? AND revoked_at = 0", b.currentUserID()).Find(&devices).Error
	if err != nil {
		return nil, err
	}
	wraps := make([]deviceKeyWrap, 0, len(devices))
	for _, d := range devices {
		if !validKEMPublicKey(d.KEMGeneration, d.PublicKEMKey) {
			continue
		}
		aad := append([]byte(replaceKeysDEKDomain), d.ID[:]...)
		kemCT, ct, err := kemSeal(d.KEMGeneration, d.PublicKEMKey, dek, aad, replaceKeysWrapInfo)
		if err != nil {
			continue
		}
		wraps = append(wraps, deviceKeyWrap{
			DeviceID:      d.ID,
			Generation:    d.KEMGeneration,
			KEMCiphertext: kemCT,
			Ciphertext:    ct,
		})
	}
	if len(wraps) == 0 {
		return nil, errInvalidKeyMaterial
	}
	return msgpack.Marshal(wrappedKeySet{
		Payload: payloadCT,
		Wraps:   wraps,
	})
}

func unwrapKeySetForDevice(data []byte, deviceID ID, deviceKEMGen uint32, devicePrivateKEMKey []byte) (keySet, bool) {
	if deviceID == NilID || !validKEMPrivateKey(deviceKEMGen, devicePrivateKEMKey) {
		return keySet{}, false
	}
	var wks wrappedKeySet
	if err := unmarshalMsgpack(data, &wks); err != nil {
		return keySet{}, false
	}
	var mine *deviceKeyWrap
	for i := range wks.Wraps {
		if wks.Wraps[i].DeviceID == deviceID {
			mine = &wks.Wraps[i]
			break
		}
	}
	if mine == nil || mine.Generation != deviceKEMGen {
		return keySet{}, false
	}
	aad := append([]byte(replaceKeysDEKDomain), deviceID[:]...)
	dek, ok := kemOpen(mine.Generation, devicePrivateKEMKey, mine.KEMCiphertext, mine.Ciphertext, aad, replaceKeysWrapInfo)
	if !ok || len(dek) != protocolSuite.Symmetric.KeySize() {
		return keySet{}, false
	}
	plaintext, err := protocolSuite.Symmetric.Open(dek, wks.Payload, []byte(replaceKeysPayloadDomain))
	if err != nil {
		return keySet{}, false
	}
	var ks keySet
	if err := unmarshalMsgpack(plaintext, &ks); err != nil || !validKeySet(ks) {
		return keySet{}, false
	}
	return ks, true
}

func (b *Bounce) unwrapKeySet(data []byte) (keySet, bool) {
	myDevice, ok := b.getDeviceByID(b.localDeviceID)
	if !ok {
		return keySet{}, false
	}
	return unwrapKeySetForDevice(data, myDevice.ID, myDevice.KEMGeneration, myDevice.PrivateKEMKey)
}

// wrappedKeySetHasUnsupportedGeneration reports whether data wraps a keySet for this local device
// using an encapsulation generation (either on our device wrap or on the rolled user key inside)
// that this build does not support yet, so handleUpdateUser can refuse it without acking until upgrade.
func (b *Bounce) wrappedKeySetHasUnsupportedGeneration(data []byte) bool {
	myDevice, ok := b.getDeviceByID(b.localDeviceID)
	if !ok || !validKEMPrivateKey(myDevice.KEMGeneration, myDevice.PrivateKEMKey) {
		return false
	}
	var wks wrappedKeySet
	if err := unmarshalMsgpack(data, &wks); err != nil {
		return false
	}
	var mine *deviceKeyWrap
	for i := range wks.Wraps {
		if wks.Wraps[i].DeviceID == myDevice.ID {
			mine = &wks.Wraps[i]
			break
		}
	}
	if mine == nil {
		return false
	}
	if mine.Generation != myDevice.KEMGeneration {
		_, known := encryption.EncapsulationScheme(mine.Generation)
		return !known
	}
	aad := append([]byte(replaceKeysDEKDomain), myDevice.ID[:]...)
	dek, ok := kemOpen(mine.Generation, myDevice.PrivateKEMKey, mine.KEMCiphertext, mine.Ciphertext, aad, replaceKeysWrapInfo)
	if !ok || len(dek) != protocolSuite.Symmetric.KeySize() {
		return false
	}
	plaintext, err := protocolSuite.Symmetric.Open(dek, wks.Payload, []byte(replaceKeysPayloadDomain))
	if err != nil {
		return false
	}
	var ks keySet
	if err := unmarshalMsgpack(plaintext, &ks); err != nil {
		return false
	}
	if ks.KEMGeneration != 0 {
		if _, known := encryption.EncapsulationScheme(ks.KEMGeneration); !known {
			return true
		}
	}
	if ks.SigningGeneration != 0 {
		if _, known := encryption.SignatureAlgorithm(ks.SigningGeneration); !known {
			return true
		}
	}
	return false
}
