package chat

import (
	"encoding/binary"
	"errors"

	"github.com/zeebo/blake3"
	"gorm.io/gorm"
)

var errDeviceIDIsNil = errors.New("device ID is nil")

const (
	deviceIntroductionRequestDomain = "bounce-device-introduction-request:"
	deviceIntroductionDomain        = "bounce-device-introduction:"
)

// deviceIntroductionRequestHash binds a pairing requester's consent signature to both device IDs.
func deviceIntroductionRequestHash(newDevice, preexistingDevice ID) []byte {
	hasher := blake3.New()
	hasher.Write([]byte(deviceIntroductionRequestDomain))
	hasher.Write(newDevice[:])
	hasher.Write(preexistingDevice[:])
	return hasher.Sum(nil)
}

// deviceIntroductionHash binds the introducer's signature to every identifying field of the introduced device
// except SignatureOfNewDevice itself, so an introduced device cannot re-mint a second record under the same
// introduction.
func deviceIntroductionHash(d device) []byte {
	hasher := blake3.New()
	hasher.Write([]byte(deviceIntroductionDomain))
	hasher.Write(d.Nonce[:])
	hasher.Write(d.UserID[:])
	hasher.Write(binary.BigEndian.AppendUint32(nil, d.SignatureGeneration))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(d.PublicSigningKey))))
	hasher.Write(d.PublicSigningKey)
	hasher.Write(binary.BigEndian.AppendUint64(nil, uint64(d.Timestamp)))
	if d.Signature != nil {
		hasher.Write(d.Signature.PreexistingDevice[:])
		hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(d.Signature.SignatureOfPreexistingDevice))))
		hasher.Write(d.Signature.SignatureOfPreexistingDevice)
	}
	return hasher.Sum(nil)
}

type introductionSignature struct {
	ID                           ID `gorm:"primary_key;" msgpack:"-"`
	DeviceID                     ID `msgpack:"-"`
	PreexistingDevice            ID
	SignatureOfNewDevice         []byte
	SignatureOfPreexistingDevice []byte
}

func (is *introductionSignature) BeforeCreate(tx *gorm.DB) error {
	is.ID = is.DeviceID
	if is.ID == NilID {
		return errDeviceIDIsNil
	}
	return nil
}
