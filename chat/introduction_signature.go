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

// deviceIntroductionRequestHash binds a pairing requester's consent signature to both device addresses.
func deviceIntroductionRequestHash(newDevice, preexistingDevice string) []byte {
	hasher := blake3.New()
	hasher.Write([]byte(deviceIntroductionRequestDomain))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(newDevice))))
	hasher.Write([]byte(newDevice))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(preexistingDevice))))
	hasher.Write([]byte(preexistingDevice))
	return hasher.Sum(nil)
}

// deviceIntroductionHash binds the introducer's signature to every content-ID field of the introduced device
// except SignatureOfNewDevice itself, so an introduced device cannot re-mint a second ID under the same
// introduction.
func deviceIntroductionHash(d device) []byte {
	hasher := blake3.New()
	hasher.Write([]byte(deviceIntroductionDomain))
	hasher.Write(d.Nonce[:])
	hasher.Write(d.UserID[:])
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(d.Address))))
	hasher.Write([]byte(d.Address))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(d.Network))))
	hasher.Write([]byte(d.Network))
	hasher.Write(binary.BigEndian.AppendUint64(nil, uint64(d.Timestamp)))
	if d.Signature != nil {
		hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(d.Signature.PreexistingDevice))))
		hasher.Write([]byte(d.Signature.PreexistingDevice))
		hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(d.Signature.SignatureOfPreexistingDevice))))
		hasher.Write(d.Signature.SignatureOfPreexistingDevice)
	}
	return hasher.Sum(nil)
}

type introductionSignature struct {
	ID                           ID `gorm:"primary_key;" msgpack:"-"`
	DeviceID                     ID `msgpack:"-"`
	PreexistingDevice            string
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
