package chat

import (
	"net"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/wire"
	"github.com/bounce-chat/bounce/encryption"
)

const (
	protocolHandshakeMagic        = wire.ProtocolHandshakeMagic
	protocolGeneration     uint32 = wire.ProtocolGeneration
	protocolHandshakeSize         = wire.ProtocolHandshakeSize
	payloadPreallocation          = wire.PayloadPreallocation
)

var (
	ErrIncompatibleProtocol       = wire.ErrIncompatibleProtocol
	errInvalidHandshake           = wire.ErrInvalidHandshake
	errUnknownDeviceFrameTooLarge = wire.ErrUnknownDeviceTooLarge
	errKnownDeviceFrameTooLarge   = wire.ErrKnownDeviceTooLarge
	errChunkFrameTooLarge         = wire.ErrChunkFrameTooLarge
	errFrameTypePayloadTooLarge   = wire.ErrFrameTypePayloadTooLarge
	errInvalidSignatureHeader     = wire.ErrInvalidSignatureHeader
	errSignatureTooLarge          = wire.ErrSignatureTooLarge
	errMsgpackTooDeep             = wire.ErrMsgpackTooDeep
	errMsgpackTooManyElements     = wire.ErrMsgpackTooManyElements
	errMsgpackInvalidType         = wire.ErrMsgpackInvalidType
	errMsgpackTruncated           = wire.ErrMsgpackTruncated
	errUnexpectedDeviceIdentity   = wire.ErrUnexpectedDeviceIdentity
	errInvalidDeviceHandshake     = wire.ErrInvalidDeviceHandshake
	errSelfConnection             = wire.ErrSelfConnection
	errTransportDecrypt           = wire.ErrTransportDecrypt
	errTransportKeySize           = wire.ErrTransportKeySize
)

type (
	deviceTunnel                 = wire.DeviceTunnel
	handshakeRole                = wire.HandshakeRole
	deviceHandshakeKEMInit       = wire.DeviceHandshakeKEMInit
	deviceHandshakeKEMReply      = wire.DeviceHandshakeKEMReply
	deviceHandshakeIdentityProof = wire.DeviceHandshakeIdentityProof
)

const (
	handshakeRoleDialer    = wire.HandshakeRoleDialer
	handshakeRoleAccepter  = wire.HandshakeRoleAccepter
	transportWireFrameSize = wire.TransportWireFrameSize
)

var (
	headerSize     = wire.HeaderSize
	typeSize       = 2
	maxPayloadSize = wire.MaxPayloadSize

	maximumPayloadFromKnownDevice               = maxPayloadSize
	maximumPayloadFromNonOwnerOnEncryptedDevice = 16 * 1024 * 1024
	maximumPayloadFromUnknownDevice             = maximumAddUserFramePayload

	maximumSmallControlFramePayload = max(64*1024, maximumDMSecretPayloadBytes+4096)
	maximumDeviceFramePayload       = max(128*1024, encryption.MaxSignaturePublicKeySize()+kemPublicKeySize+2*encryption.MaxSignatureSize()+64*1024)
)

const (
	maximumDraftFramePayload       = 128 * 1024
	maximumMessageFramePayload     = 2 * 1024 * 1024
	maximumFileFramePayload        = 72 * 1024 * 1024
	maximumAddUserFramePayload     = 2*maximumAddUserRecordSize + 128*1024
	maximumUpdateGroupFramePayload = maximumUserRecordBytes + maximumGroupKeyMaterialBytes + 64*1024
)

var (
	maximumUpdateUserFramePayload       = maximumReplaceKeysDataSize + maximumSmallControlFramePayload
	maximumGroupKeyResponseFramePayload = maximumGroupKeyMaterialBytes + maximumSmallControlFramePayload
)

func encodeProtocolHandshake(generation uint32) []byte {
	return wire.EncodeProtocolHandshake(generation)
}
func decodeProtocolHandshake(data []byte) (uint32, error) {
	return wire.DecodeProtocolHandshake(data)
}
func writeAll(conn net.Conn, data []byte) error { return wire.WriteAll(conn, data) }
func exchangeProtocolGeneration(conn net.Conn, expected uint32, timeout time.Duration) error {
	return wire.ExchangeProtocolGeneration(conn, expected, timeout)
}

func readFrame(conn net.Conn, deviceIsKnown bool) (uint16, []byte, uint32, []byte, error) {
	maxPayload := uint32(maximumPayloadFromUnknownDevice)
	if deviceIsKnown {
		maxPayload = uint32(maximumPayloadFromKnownDevice)
	}
	return readFrameWithLimit(conn, maxPayload)
}

func readFrameWithLimit(conn net.Conn, maxPayload uint32) (uint16, []byte, uint32, []byte, error) {
	return wire.ReadFrameWithLimit(conn, maxPayload, maxPayloadForFrameType, uint32(maximumPayloadFromUnknownDevice))
}

func writeFrame(conn net.Conn, frameType uint16, payload []byte, sigVersion uint32, sigData []byte) error {
	return wire.WriteFrame(conn, frameType, payload, sigVersion, sigData)
}

func writeDeadline(size int) time.Time          { return wire.WriteDeadline(size) }
func unmarshalMsgpack(data []byte, v any) error { return wire.UnmarshalMsgpack(data, v) }
func validateMsgpack(data []byte) error         { return wire.ValidateMsgpack(data) }

func performDeviceHandshake(conn net.Conn, expectedGeneration uint32, role handshakeRole, localID ID, localSigGen uint32, localPubKey, localPrivKey []byte, expectedPeerID ID, timeout time.Duration) (*deviceTunnel, error) {
	return wire.PerformDeviceHandshake(conn, expectedGeneration, role, localID, localSigGen, localPubKey, localPrivKey, expectedPeerID, timeout)
}
func newDeviceTunnel(conn net.Conn, localID, remoteID ID, peerSigGen uint32, peerPublicKey, sendKey, recvKey []byte) (*deviceTunnel, error) {
	return wire.NewDeviceTunnel(conn, localID, remoteID, peerSigGen, peerPublicKey, sendKey, recvKey)
}
func writeHandshakeMessage(conn net.Conn, data []byte) error {
	return wire.WriteHandshakeMessage(conn, data)
}
func readHandshakeMessage(conn net.Conn, maxSize uint32) ([]byte, error) {
	return wire.ReadHandshakeMessage(conn, maxSize)
}
