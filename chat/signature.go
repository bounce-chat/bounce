package chat

import (
	"errors"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const signedFrameHashDomain = wire.SignedFrameHashDomain

var (
	maxSignatureSize             = wire.MaxSignatureSize
	errUnknownSignatureAlgorithm = wire.ErrUnknownSignatureAlgorithm
	errInvalidSignatureLength    = wire.ErrInvalidSignatureLength
	errInvalidSignature          = wire.ErrInvalidSignature
	errMissingSignature          = wire.ErrMissingSignature
	errUnexpectedSignature       = wire.ErrUnexpectedSignature
)

type SignatureAlgorithm = wire.SignatureAlgorithm

func signedFrameHash(frameType uint16, payload []byte) []byte {
	return wire.SignedFrameHash(frameType, payload)
}

func signatureAlgorithm(version uint32) (SignatureAlgorithm, bool) {
	return wire.LookupSignatureAlgorithm(version)
}

// signature stores the wire-level cryptographic signature and exact signed payload for a signed frame.
type signature struct {
	ID            ID     `gorm:"primary_key;"`
	FrameID       ID     `gorm:"uniqueIndex:idx_signature_frame;not null"`
	FrameType     uint16 `gorm:"uniqueIndex:idx_signature_frame;not null"`
	Version       uint32 `gorm:"not null"`
	DeviceID      ID     `gorm:"index;not null"`
	Data          []byte `gorm:"not null"`
	Payload       []byte `gorm:"not null"`
	IdentityKnown bool   `gorm:"-"`
	UserID        ID     `gorm:"-"`
	Verified      bool   `gorm:"-"`
}

func (s *signature) wireData() []byte {
	if s == nil {
		return nil
	}
	out := make([]byte, len(ID{})+len(s.Data))
	copy(out[:len(ID{})], s.DeviceID[:])
	copy(out[len(ID{}):], s.Data)
	return out
}

func (s *signature) signedByUser(userID ID) bool {
	return s != nil && s.IdentityKnown && s.Verified && s.UserID == userID
}

type signedSendable = wire.SignedSendable

type signedFrameBlob struct {
	SignatureVersion uint32
	SignatureData    []byte
	Payload          []byte
}

func marshalSignedFrameBlob(sig *signature) []byte {
	blob, err := msgpack.Marshal(signedFrameBlob{
		SignatureVersion: sig.Version,
		SignatureData:    sig.wireData(),
		Payload:          sig.Payload,
	})
	if err != nil {
		log.WithError(err).Fatal("cannot msgpack marshal signed frame blob")
	}
	return blob
}

func (b *Bounce) parseSignedFrameBlob(frameType uint16, data []byte) (*signature, error) {
	var blob signedFrameBlob
	if err := unmarshalMsgpack(data, &blob); err != nil {
		return nil, err
	}
	if blob.SignatureVersion == 0 {
		return nil, errMissingSignature
	}
	return b.parseSignature(frameType, blob.SignatureVersion, blob.Payload, blob.SignatureData)
}

func (b *Bounce) parseSignature(frameType uint16, version uint32, payload, sigBytes []byte) (*signature, error) {
	algo, ok := signatureAlgorithm(version)
	if !ok {
		return nil, errUnknownSignatureAlgorithm
	}
	if len(sigBytes) != algo.Size() {
		return nil, errInvalidSignatureLength
	}
	deviceID, rawSig, err := algo.Parse(sigBytes)
	if err != nil {
		return nil, err
	}

	payloadCopy := append([]byte(nil), payload...)
	sig := &signature{
		FrameType: frameType,
		Version:   version,
		DeviceID:  deviceID,
		Data:      rawSig,
		Payload:   payloadCopy,
	}

	sigGen, pubKey, userID, identityKnown, keyKnown := b.lookupDeviceSigningKeyAndOwner(deviceID)
	if !keyKnown {
		return sig, nil
	}
	if sigGen != version || deviceIDFromSigningKey(sigGen, pubKey) != deviceID {
		return nil, errInvalidSignature
	}
	if !algo.Verify(pubKey, frameType, payload, rawSig) {
		return nil, errInvalidSignature
	}

	sig.Verified = true
	sig.IdentityKnown = identityKnown
	sig.UserID = userID
	return sig, nil
}

func verifySignatureWithKey(sig *signature, sigGen uint32, pubKey []byte) bool {
	if sig == nil || sigGen != sig.Version || len(pubKey) == 0 {
		return false
	}
	if deviceIDFromSigningKey(sigGen, pubKey) != sig.DeviceID {
		return false
	}
	algo, ok := signatureAlgorithm(sig.Version)
	if !ok || !algo.Verify(pubKey, sig.FrameType, sig.Payload, sig.Data) {
		return false
	}
	sig.Verified = true
	return true
}

func (b *Bounce) resolveIncomingSignature(frameType uint16, sigVersion uint32, payload, sigData []byte, catchUp bool) (*signature, bool, bool) {
	if sigVersion == 0 {
		if isSignedFrameType(frameType) {
			log.WithField("frame_type", frameType).Warn("dropping signed frame type with missing signature")
			return nil, false, false
		}
		if len(sigData) != 0 {
			log.WithField("frame_type", frameType).Warn("dropping unsigned frame carrying signature data")
			return nil, false, false
		}
		return nil, true, false
	}

	if !isSignedFrameType(frameType) {
		log.WithFields(log.Fields{"frame_type": frameType, "version": sigVersion}).Warn("dropping unsigned frame type carrying a signature")
		return nil, false, false
	}

	sig, err := b.parseSignature(frameType, sigVersion, payload, sigData)
	if err != nil {
		if errors.Is(err, errUnknownSignatureAlgorithm) {
			log.WithFields(log.Fields{"frame_type": frameType, "version": sigVersion}).Warn("dropping frame with unsupported signature algorithm version without acking")
			return nil, false, true
		}
		log.WithFields(log.Fields{"frame_type": frameType, "version": sigVersion, "error": err.Error()}).Warn("dropping frame with invalid signature")
		return nil, false, false
	}

	if !sig.Verified {
		if frameType != typeGroupCreation && !(frameType == typeUpdateGroup && catchUp) {
			log.WithFields(log.Fields{"frame_type": frameType, "device_id": sig.DeviceID}).Warn("dropping signed frame from unknown device")
			return nil, false, false
		}
	}

	return sig, true, false
}

func (b *Bounce) signFrame(frameType uint16, payload []byte) *signature {
	algo, ok := signatureAlgorithm(b.localSigGen)
	if !ok {
		log.WithField("version", b.localSigGen).Fatal("unsupported local device signature generation")
	}
	rawSig, err := algo.Sign(b.localPrivateSignKey, frameType, payload)
	if err != nil {
		log.WithError(err).Fatal("error signing frame with local device key")
	}

	payloadCopy := append([]byte(nil), payload...)
	var userID ID
	var identityKnown bool
	if !b.encrypted {
		if u, ok := b.currentUser(); ok {
			userID = u.ID
			identityKnown = true
		}
	}

	return &signature{
		ID:            NewID(),
		FrameType:     frameType,
		Version:       b.localSigGen,
		DeviceID:      b.localDeviceID,
		Data:          rawSig,
		Payload:       payloadCopy,
		IdentityKnown: identityKnown,
		UserID:        userID,
		Verified:      true,
	}
}

func saveSignature(tx *gorm.DB, sig *signature, frameID ID) error {
	if sig == nil {
		return errMissingSignature
	}
	row := *sig
	if row.ID == NilID {
		row.ID = NewID()
	}
	row.FrameID = frameID
	return tx.Create(&row).Error
}

func (b *Bounce) loadSignature(frameID ID, frameType uint16) (*signature, bool) {
	var sig signature
	err := b.database.Where("frame_id = ? AND frame_type = ?", frameID, frameType).First(&sig).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false
		}
		log.WithFields(log.Fields{"frame_id": frameID, "frame_type": frameType, "error": err.Error()}).Fatal("database error loading frame signature")
	}
	return &sig, true
}

func deleteSignature(tx *gorm.DB, frameID ID, frameType uint16) error {
	return tx.Where("frame_id = ? AND frame_type = ?", frameID, frameType).Delete(&signature{}).Error
}

func deleteSignatures(tx *gorm.DB, frameIDs []ID, frameType uint16) error {
	if len(frameIDs) == 0 {
		return nil
	}
	return tx.Where("frame_id IN ? AND frame_type = ?", frameIDs, frameType).Delete(&signature{}).Error
}

func (b *Bounce) resolveWireFrame(s sendable) (uint16, []byte, uint32, []byte, bool) {
	frameType := s.FrameType()
	if !isSignedFrameType(frameType) {
		return frameType, marshalPayload(s), 0, nil, true
	}

	if ss, ok := s.(signedSendable); ok {
		ver, sigData := ss.WireSignature()
		if ver == 0 || len(sigData) == 0 {
			log.WithField("frame_type", frameType).Error("refusing to write signed frame without an attached signature")
			return 0, nil, 0, nil, false
		}
		return frameType, marshalPayload(s), ver, sigData, true
	}

	idObj, ok := s.(identifiable)
	if !ok {
		log.WithField("frame_type", frameType).Error("refusing to write unidentifiable signed frame without an attached signature")
		return 0, nil, 0, nil, false
	}

	sig, found := b.loadSignature(idObj.GetID(), frameType)
	if !found || sig.Version == 0 || len(sig.Data) == 0 {
		log.WithFields(log.Fields{"frame_type": frameType, "frame_id": idObj.GetID()}).Error("refusing to write signed frame missing its signature from the database")
		return 0, nil, 0, nil, false
	}

	return frameType, sig.Payload, sig.Version, sig.wireData(), true
}
