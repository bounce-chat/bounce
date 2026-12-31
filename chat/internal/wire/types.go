package wire

import (
	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
)

const (
	ScopeSync             = 0
	ScopeUser             = 1
	ScopeGroup            = 2
	ScopeGlobal           = 3
	ScopeCustom           = 4
	ScopeGroupWithInvites = 5
)

const (
	TypeDirectMessage                           uint16 = 0
	TypeGroupMessage                            uint16 = 1
	TypeReferenceOffer                          uint16 = 2
	TypeReferenceRequest                        uint16 = 3
	TypeCatchUp                                 uint16 = 4
	TypeAck                                     uint16 = 5
	TypeKeepAlive                               uint16 = 6
	TypeSyncDeviceRequest                       uint16 = 7
	TypeSyncDeviceRequestRejected               uint16 = 8
	TypeSyncDeviceRequestAccepted               uint16 = 9
	TypeDevice                                  uint16 = 10
	TypeUpdateDM                                uint16 = 11
	TypeGroupCreation                           uint16 = 12
	TypeUpdateGroup                             uint16 = 13
	TypeTypingIndicator                         uint16 = 14
	TypeAddUserRequest                          uint16 = 15
	TypeAddUserRequestAccepted                  uint16 = 16
	TypeAddUserRequestRejected                  uint16 = 17
	TypeAddUser                                 uint16 = 18
	TypeConfirmation                            uint16 = 19
	TypeUpdateUser                              uint16 = 20
	TypeUpdateDevice                            uint16 = 21
	TypeReadReceipt                             uint16 = 22
	TypeUpdateSettings                          uint16 = 23
	TypeFile                                    uint16 = 24
	TypeChunk                                   uint16 = 25
	TypeChunkOffer                              uint16 = 26
	TypeChunkRequest                            uint16 = 27
	TypeActiveDevice                            uint16 = 28
	TypeEncryptedFrame                          uint16 = 29
	TypeEncryptedCatchUp                        uint16 = 30
	TypeEncryptedDeviceManagementRequest        uint16 = 31
	TypeEncryptedDeviceManagementResponse       uint16 = 32
	TypeEncryptedReferenceOfferChallenge        uint16 = 33
	TypeEncryptedReferenceOfferResponse         uint16 = 34
	TypeRequestReferenceOffer                   uint16 = 35
	TypeManageEncryptedDevice                   uint16 = 36
	TypeEncryptedDeviceManagementActionResponse uint16 = 37
	TypeGetManagementKeyHash                    uint16 = 38
	TypeManagementKeyHashResponse               uint16 = 39
	TypeDraft                                   uint16 = 43
	TypeEncryptedReceive                        uint16 = 44
	TypeEncryptedChunkOffer                     uint16 = 45
	TypeEncryptedStorageReferenceOffer          uint16 = 46
	TypeEncryptedStorageReferenceRequest        uint16 = 47
	TypeEncryptedChunkStorageRequest            uint16 = 48
	TypeRequestECRO                             uint16 = 49
	TypeEncryptedClearBefore                    uint16 = 50
	TypeChunkUnavailable                        uint16 = 51
	TypeGroupKeyRequest                         uint16 = 52
	TypeGroupKeyResponse                        uint16 = 53
	TypeMailboxRequest                          uint16 = 54
)

// Sendable is anything that can be written onto a Bounce wire connection.
// Types that do not implement RawPayloader are encoded automatically with msgpack.Marshal.
type Sendable interface {
	FrameType() uint16
}

// RawPayloader overrides the default msgpack serialization for frames with raw or pre-encoded bytes.
type RawPayloader interface {
	RawPayload() []byte
}

// SignedSendable is implemented by sendables that carry their wire signature in memory.
type SignedSendable interface {
	WireSignature() (uint32, []byte)
}

// Completable is implemented by sendables (such as catch-ups) that run a callback once written or dropped.
type Completable interface {
	Complete()
}

// MarshalSendable returns the wire payload for s.
func MarshalSendable(s Sendable) []byte {
	if rp, ok := s.(RawPayloader); ok {
		return rp.RawPayload()
	}
	data, err := msgpack.Marshal(s)
	if err != nil {
		log.WithFields(log.Fields{
			"frame_type": s.FrameType(),
			"error":      err.Error(),
		}).Fatal("cannot msgpack marshal frame")
	}
	return data
}

// EncodedSendable is a pre-encoded wire frame ready for direct socket transmission.
type EncodedSendable struct {
	Type       uint16
	Payload    []byte
	SigVersion uint32
	SigData    []byte
}

func (es EncodedSendable) FrameType() uint16               { return es.Type }
func (es EncodedSendable) RawPayload() []byte              { return es.Payload }
func (es EncodedSendable) WireSignature() (uint32, []byte) { return es.SigVersion, es.SigData }

// Frame carries an embedded frame inside a catch-up or sealed host copy.
type Frame struct {
	ID               ID
	Type             uint16
	Payload          []byte
	SignatureVersion uint32
	SignatureData    []byte
}
