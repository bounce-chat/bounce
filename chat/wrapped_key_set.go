package chat

import (
	"crypto/rand"

	"github.com/Basekick-Labs/msgpack/v6"
)

const replaceKeysWrapInfo = "bounce-replace-keys-wrap"
const replaceKeysPayloadDomain = "bounce-replace-keys-payload"
const replaceKeysDEKDomain = "bounce-replace-keys-dek"

var maximumWrappedKeySetPayloadBytes = signingPrivateKeySize + signingPublicKeySize + kemPrivateKeySize + kemPublicKeySize + sealedSymmetricKeySize + 1024

type keySet struct {
	PrivateSigningKey []byte
	PublicSigningKey  []byte
	PrivateKEMKey     []byte
	PublicKEMKey      []byte
	Kek               []byte
}

type deviceKeyWrap struct {
	DeviceID      ID
	KEMCiphertext []byte
	Ciphertext    []byte
}

type wrappedKeySet struct {
	Payload []byte
	Wraps   []deviceKeyWrap
}

func validKeySet(ks keySet) bool {
	if !validSigningPrivateKey(ks.PrivateSigningKey) || !validSigningPublicKey(ks.PublicSigningKey) {
		return false
	}
	if !validKEMPrivateKey(ks.PrivateKEMKey) || !validKEMPublicKey(ks.PublicKEMKey) {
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
		if w.DeviceID == NilID || len(w.KEMCiphertext) != kemCiphertextSize || len(w.Ciphertext) == 0 || len(w.Ciphertext) > sealedSymmetricKeySize {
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
		if !validKEMPublicKey(d.PublicKEMKey) {
			continue
		}
		aad := append([]byte(replaceKeysDEKDomain), d.ID[:]...)
		kemCT, ct, err := kemSeal(d.PublicKEMKey, dek, aad, replaceKeysWrapInfo)
		if err != nil {
			continue
		}
		wraps = append(wraps, deviceKeyWrap{
			DeviceID:      d.ID,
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

func unwrapKeySetForDevice(data []byte, deviceID ID, devicePrivateKEMKey []byte) (keySet, bool) {
	if deviceID == NilID || !validKEMPrivateKey(devicePrivateKEMKey) {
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
	if mine == nil {
		return keySet{}, false
	}
	aad := append([]byte(replaceKeysDEKDomain), deviceID[:]...)
	dek, ok := kemOpen(devicePrivateKEMKey, mine.KEMCiphertext, mine.Ciphertext, aad, replaceKeysWrapInfo)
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
	return unwrapKeySetForDevice(data, myDevice.ID, myDevice.PrivateKEMKey)
}
