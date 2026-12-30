package chat

import (
	"encoding/binary"
	"errors"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/encryption"
	"github.com/bounce-chat/bounce/encryption/dsa"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const signedFrameHashDomain = "bounce-signed-container:"

// maxSignatureSize bounds the signature bytes we will read and discard when a peer sends a
// frame carrying an unknown signature algorithm version.
var maxSignatureSize = max(64*1024, len(ID{})+encryption.MaxSignatureSize())

var (
	errUnknownSignatureAlgorithm = errors.New("unknown signature algorithm version")
	errInvalidSignatureLength    = errors.New("invalid signature data length")
	errInvalidSignature          = errors.New("invalid frame signature")
	errMissingSignature          = errors.New("signed frame type is missing a signature")
	errUnexpectedSignature       = errors.New("unsigned frame type carried a signature")
)

// SignatureAlgorithm defines how a protocol frame signature version is parsed, created, and verified.
type SignatureAlgorithm interface {
	Version() uint32
	Size() int // wire size of DeviceID + raw signature bytes
	Parse(data []byte) (deviceID ID, sig []byte, err error)
	Sign(privateKey []byte, frameType uint16, payload []byte) ([]byte, error)
	Verify(publicKey []byte, frameType uint16, payload []byte, sig []byte) bool
}

func signedFrameHash(frameType uint16, payload []byte) []byte {
	hasher := newHasher()
	hasher.Write([]byte(signedFrameHashDomain))
	hasher.Write(binary.BigEndian.AppendUint16(nil, frameType))
	hasher.Write(payload)
	return hasher.Sum(nil)
}

type frameSignatureAlgorithm struct {
	version uint32
	algo    dsa.Algorithm
}

func (a frameSignatureAlgorithm) Version() uint32 {
	return a.version
}

func (a frameSignatureAlgorithm) Size() int {
	return len(ID{}) + a.algo.SignatureSize()
}

func (a frameSignatureAlgorithm) Parse(data []byte) (ID, []byte, error) {
	if len(data) != a.Size() {
		return NilID, nil, errInvalidSignatureLength
	}
	var deviceID ID
	copy(deviceID[:], data[:len(ID{})])
	if deviceID == NilID {
		return NilID, nil, errInvalidSignature
	}
	rawSig := make([]byte, a.algo.SignatureSize())
	copy(rawSig, data[len(ID{}):])
	return deviceID, rawSig, nil
}

func (a frameSignatureAlgorithm) Sign(privateKey []byte, frameType uint16, payload []byte) ([]byte, error) {
	return signWithDeviceKey(a.version, privateKey, signedFrameHash(frameType, payload), deviceSignedContainerContext)
}

func (a frameSignatureAlgorithm) Verify(publicKey []byte, frameType uint16, payload []byte, sig []byte) bool {
	return verifyWithDeviceKey(a.version, publicKey, signedFrameHash(frameType, payload), sig, deviceSignedContainerContext)
}

func signatureAlgorithm(version uint32) (SignatureAlgorithm, bool) {
	algo, ok := encryption.SignatureAlgorithm(version)
	if !ok {
		return nil, false
	}
	return frameSignatureAlgorithm{version: version, algo: algo}, true
}

// signedFrameTypes lists every frame type that must carry a non-zero signature header on the wire
// (and inside catch-ups, sealed frames, and carried update blobs).
var signedFrameTypes = map[uint16]bool{
	typeDirectMessage:       true,
	typeGroupMessage:        true,
	typeGroupCreation:       true,
	typeUpdateGroup:         true,
	typeConfirmation:        true,
	typeUpdateDM:            true,
	typeUpdateUser:          true,
	typeUpdateDevice:        true,
	typeUpdateSettings:      true,
	typeReadReceipt:         true,
	typeTypingIndicator:     true,
	typeFile:                true,
	typeChunkOffer:          true,
	typeEncryptedChunkOffer: true,
	typeDraft:               true,
}

func isSignedFrameType(frameType uint16) bool {
	return signedFrameTypes[frameType]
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

// signedSendable is implemented by sendables that carry their wire signature in memory (ephemeral
// frames like typingIndicator and pre-encoded broadcast frames).
type signedSendable interface {
	getWireSignature() (uint32, []byte)
}

// signedFrameBlob carries a signed frame (version, signature bytes, and exact signed payload) inside
// another frame, such as device.CarriedAddListeners, user.DeviceRevocations, user.UserUpdates, and
// departedGroup.Frames.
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
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal signed frame blob")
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

// parseSignature parses and (when the signer's key is known locally) verifies a frame signature.
// If the signer device is not yet known, it returns Verified=false, IdentityKnown=false without error
// so the caller can decide whether deferred verification is permitted for this frame type.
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

	payloadCopy := make([]byte, len(payload))
	copy(payloadCopy, payload)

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

// verifySignatureWithKey verifies an unverified signature once the signer's signing key is known.
func verifySignatureWithKey(sig *signature, sigGen uint32, pubKey []byte) bool {
	if sig == nil || sigGen != sig.Version || len(pubKey) == 0 {
		return false
	}
	if deviceIDFromSigningKey(sigGen, pubKey) != sig.DeviceID {
		return false
	}
	algo, ok := signatureAlgorithm(sig.Version)
	if !ok {
		return false
	}
	if !algo.Verify(pubKey, sig.FrameType, sig.Payload, sig.Data) {
		return false
	}
	sig.Verified = true
	return true
}

// resolveIncomingSignature validates the header signature rules for an incoming frame across live
// socket reads, catch-ups, and encrypted-host deliveries.
// Returns (sig, ok, unknownAlgo). When unknownAlgo is true, callers drop the frame without acking
// or refusing it so peers re-offer it after the client upgrades.
func (b *Bounce) resolveIncomingSignature(frameType uint16, sigVersion uint32, payload, sigData []byte, catchUp bool) (*signature, bool, bool) {
	if sigVersion == 0 {
		if isSignedFrameType(frameType) {
			log.WithFields(log.Fields{
				"frame_type": frameType,
			}).Warn("dropping signed frame type with missing signature")
			return nil, false, false
		}
		if len(sigData) != 0 {
			log.WithFields(log.Fields{
				"frame_type": frameType,
			}).Warn("dropping unsigned frame carrying signature data")
			return nil, false, false
		}
		return nil, true, false
	}

	if !isSignedFrameType(frameType) {
		log.WithFields(log.Fields{
			"frame_type": frameType,
			"version":    sigVersion,
		}).Warn("dropping unsigned frame type carrying a signature")
		return nil, false, false
	}

	sig, err := b.parseSignature(frameType, sigVersion, payload, sigData)
	if err != nil {
		if errors.Is(err, errUnknownSignatureAlgorithm) {
			log.WithFields(log.Fields{
				"frame_type": frameType,
				"version":    sigVersion,
			}).Warn("dropping frame with unsupported signature algorithm version without acking")
			return nil, false, true
		}
		log.WithFields(log.Fields{
			"frame_type": frameType,
			"version":    sigVersion,
			"error":      err.Error(),
		}).Warn("dropping frame with invalid signature")
		return nil, false, false
	}

	if !sig.Verified {
		// Only groupCreation (which carries its creator's device keys inside gc.Data) and catch-up
		// updateGroup frames (which may arrive before the invite introducing their signer) are
		// allowed to reach their handler with an unverified signature.
		if frameType != typeGroupCreation && !(frameType == typeUpdateGroup && catchUp) {
			log.WithFields(log.Fields{
				"frame_type": frameType,
				"device_id":  sig.DeviceID,
			}).Warn("dropping signed frame from unknown device")
			return nil, false, false
		}
	}

	return sig, true, false
}

// signFrame signs payload for frameType with the local device's signing key.
func (b *Bounce) signFrame(frameType uint16, payload []byte) *signature {
	algo, ok := signatureAlgorithm(b.localSigGen)
	if !ok {
		log.WithFields(log.Fields{
			"version": b.localSigGen,
		}).Fatal("unsupported local device signature generation")
	}
	rawSig, err := algo.Sign(b.localPrivateSignKey, frameType, payload)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error signing frame with local device key")
	}

	payloadCopy := make([]byte, len(payload))
	copy(payloadCopy, payload)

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

// saveSignature persists sig for frameID inside tx.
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
		log.WithFields(log.Fields{
			"frame_id":   frameID,
			"frame_type": frameType,
			"error":      err.Error(),
		}).Fatal("database error loading frame signature")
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

// resolveWireFrame returns the wire (frameType, payload, sigVersion, sigData) for s.
// For signed frame types it enforces that a valid signature is available (either carried in memory
// via signedSendable or stored in signatures) and returns ok=false otherwise.
func (b *Bounce) resolveWireFrame(s sendable) (uint16, []byte, uint32, []byte, bool) {
	frameType := s.getType()
	if !isSignedFrameType(frameType) {
		return frameType, s.getPayload(), 0, nil, true
	}

	if ss, ok := s.(signedSendable); ok {
		ver, sigData := ss.getWireSignature()
		if ver == 0 || len(sigData) == 0 {
			log.WithFields(log.Fields{
				"frame_type": frameType,
			}).Error("refusing to write signed frame without an attached signature")
			return 0, nil, 0, nil, false
		}
		return frameType, s.getPayload(), ver, sigData, true
	}

	idObj, ok := s.(identifiable)
	if !ok {
		log.WithFields(log.Fields{
			"frame_type": frameType,
		}).Error("refusing to write unidentifiable signed frame without an attached signature")
		return 0, nil, 0, nil, false
	}

	sig, found := b.loadSignature(idObj.getID(), frameType)
	if !found || sig.Version == 0 || len(sig.Data) == 0 {
		log.WithFields(log.Fields{
			"frame_type": frameType,
			"frame_id":   idObj.getID(),
		}).Error("refusing to write signed frame missing its signature from the database")
		return 0, nil, 0, nil, false
	}

	return frameType, sig.Payload, sig.Version, sig.wireData(), true
}
