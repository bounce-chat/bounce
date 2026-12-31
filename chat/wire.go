package chat

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/encryption"
	log "github.com/sirupsen/logrus"
)

const (
	protocolHandshakeMagic        = "bounce"
	protocolGeneration     uint32 = encryption.CurrentProtocolGeneration
	protocolHandshakeSize         = len(protocolHandshakeMagic) + 4
)

var (
	ErrIncompatibleProtocol = errors.New("device is running an incompatible protocol generation")
	errInvalidHandshake     = errors.New("invalid protocol handshake")
)

func encodeProtocolHandshake(generation uint32) []byte {
	buf := make([]byte, protocolHandshakeSize)
	copy(buf, protocolHandshakeMagic)
	binary.BigEndian.PutUint32(buf[len(protocolHandshakeMagic):], generation)
	return buf
}

func decodeProtocolHandshake(data []byte) (uint32, error) {
	if len(data) != protocolHandshakeSize || string(data[:len(protocolHandshakeMagic)]) != protocolHandshakeMagic {
		return 0, errInvalidHandshake
	}
	return binary.BigEndian.Uint32(data[len(protocolHandshakeMagic):]), nil
}

// onWriteFrame is an optional test-only observer invoked after a complete Bounce frame is written.
var onWriteFrame func(conn net.Conn, frameType uint16, payload []byte)

func writeAll(conn net.Conn, data []byte) error {
	written := 0
	for written < len(data) {
		n, err := conn.Write(data[written:])
		if err != nil {
			return err
		}
		written += n
	}
	return nil
}

// exchangeProtocolGeneration exchanges the protocol generation banner symmetrically over conn and verifies that the
// peer matches expected.  Both sides write and read concurrently so the exchange completes in a single flight without
// needing a dialer/listener role and without deadlocking on unbuffered pipes.  Any failure closes conn.
func exchangeProtocolGeneration(conn net.Conn, expected uint32, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = defaultProtocolHandshakeTimeout
	}
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		conn.Close()
		return err
	}

	outgoing := encodeProtocolHandshake(expected)
	writeErrCh := make(chan error, 1)
	go func() {
		err := writeAll(conn, outgoing)
		if err != nil {
			conn.Close()
		}
		writeErrCh <- err
	}()

	incoming := make([]byte, protocolHandshakeSize)
	_, readErr := io.ReadFull(conn, incoming)
	if readErr != nil {
		conn.Close()
		<-writeErrCh
		return readErr
	}

	peerGeneration, err := decodeProtocolHandshake(incoming)
	if err != nil {
		conn.Close()
		<-writeErrCh
		return err
	}
	if peerGeneration != expected {
		// Allow our banner write to finish so the peer also observes the generation mismatch,
		// bounded tightly in case a misbehaving peer is not reading.
		_ = conn.SetWriteDeadline(time.Now().Add(min(time.Second, timeout)))
		<-writeErrCh
		conn.Close()
		return fmt.Errorf("%w: local %d, remote %d", ErrIncompatibleProtocol, expected, peerGeneration)
	}

	if writeErr := <-writeErrCh; writeErr != nil {
		conn.Close()
		return writeErr
	}

	if err := conn.SetDeadline(time.Time{}); err != nil {
		conn.Close()
		return err
	}
	return nil
}

var headerSize = 14

// payloadPreallocation is how much of a frame's payload buffer is reserved up front.  Most frames are far smaller
// than this, so they cost a single allocation; anything larger grows as its bytes actually arrive, so a peer that
// declares a large frame and then sends little or nothing cannot make us allocate for what it never sent.
const payloadPreallocation = 64 * 1024

var typeSize = 2
var maxPayloadSize = 256 * 1024 * 1024

var maximumPayloadFromKnownDevice = maxPayloadSize
var maximumPayloadFromNonOwnerOnEncryptedDevice = 16 * 1024 * 1024
var maximumPayloadFromUnknownDevice = maximumAddUserFramePayload

// Small update and control frames never need the 256 MiB transport cap reserved for files and catch-ups.
var maximumSmallControlFramePayload = max(64*1024, maximumDMSecretPayloadBytes+4096)
var maximumDeviceFramePayload = max(128*1024, encryption.MaxSignaturePublicKeySize()+kemPublicKeySize+2*encryption.MaxSignatureSize()+64*1024)

const maximumDraftFramePayload = 128 * 1024
const maximumMessageFramePayload = 2 * 1024 * 1024
const maximumFileFramePayload = 72 * 1024 * 1024
const maximumAddUserFramePayload = 2*maximumAddUserRecordSize + 128*1024

var maximumUpdateUserFramePayload = maximumReplaceKeysDataSize + maximumSmallControlFramePayload

const maximumUpdateGroupFramePayload = maximumUserRecordBytes + maximumGroupKeyMaterialBytes + 64*1024

var maximumGroupKeyResponseFramePayload = maximumGroupKeyMaterialBytes + maximumSmallControlFramePayload

var maximumPayloadByFrameType = map[uint16]uint32{
	typeKeepAlive:                               uint32(maximumSmallControlFramePayload),
	typeDirectMessage:                           maximumMessageFramePayload,
	typeGroupMessage:                            maximumMessageFramePayload,
	typeFile:                                    maximumFileFramePayload,
	typeSyncDeviceRequest:                       uint32(maximumDeviceFramePayload),
	typeSyncDeviceRequestRejected:               uint32(maximumSmallControlFramePayload),
	typeSyncDeviceRequestAccepted:               maximumUpdateGroupFramePayload,
	typeDevice:                                  uint32(maximumDeviceFramePayload),
	typeUpdateUser:                              uint32(maximumUpdateUserFramePayload),
	typeUpdateDevice:                            uint32(maximumSmallControlFramePayload),
	typeUpdateDM:                                uint32(maximumSmallControlFramePayload),
	typeUpdateSettings:                          uint32(maximumSmallControlFramePayload),
	typeReadReceipt:                             uint32(maximumSmallControlFramePayload),
	typeTypingIndicator:                         uint32(maximumSmallControlFramePayload),
	typeConfirmation:                            uint32(maximumSmallControlFramePayload),
	typeChunkOffer:                              uint32(maximumSmallControlFramePayload),
	typeChunkRequest:                            uint32(maximumSmallControlFramePayload),
	typeChunkUnavailable:                        uint32(maximumSmallControlFramePayload),
	typeActiveDevice:                            uint32(maximumSmallControlFramePayload),
	typeRequestReferenceOffer:                   uint32(maximumSmallControlFramePayload),
	typeAddUserRequestRejected:                  uint32(maximumSmallControlFramePayload),
	typeAddUser:                                 maximumAddUserFramePayload,
	typeAddUserRequest:                          maximumAddUserFramePayload,
	typeAddUserRequestAccepted:                  maximumAddUserFramePayload,
	typeGroupCreation:                           maximumUpdateGroupFramePayload,
	typeUpdateGroup:                             maximumUpdateGroupFramePayload,
	typeDraft:                                   maximumDraftFramePayload,
	typeGroupKeyRequest:                         uint32(maximumSmallControlFramePayload),
	typeGroupKeyResponse:                        uint32(maximumGroupKeyResponseFramePayload),
	typeEncryptedChunkOffer:                     uint32(maximumSmallControlFramePayload),
	typeEncryptedDeviceManagementRequest:        uint32(maximumSmallControlFramePayload),
	typeEncryptedDeviceManagementResponse:       uint32(maximumDeviceFramePayload),
	typeEncryptedReferenceOfferChallenge:        uint32(maximumSmallControlFramePayload),
	typeEncryptedReferenceOfferResponse:         uint32(maximumSmallControlFramePayload),
	typeManageEncryptedDevice:                   uint32(maximumSmallControlFramePayload),
	typeEncryptedDeviceManagementActionResponse: uint32(maximumSmallControlFramePayload),
	typeGetManagementKeyHash:                    uint32(maximumSmallControlFramePayload),
	typeManagementKeyHashResponse:               uint32(maximumSmallControlFramePayload),
	typeRequestECRO:                             uint32(maximumSmallControlFramePayload),
}

var errUnknownDeviceFrameTooLarge = errors.New("refusing to read frame from unknown device that is too large")
var errKnownDeviceFrameTooLarge = errors.New("refusing to read frame from device that is too large")
var errChunkFrameTooLarge = errors.New("chunk payload declared size larger than maximum allowed chunk size")
var errFrameTypePayloadTooLarge = errors.New("frame payload declared size larger than maximum allowed for frame type")
var errInvalidSignatureHeader = errors.New("frame header has invalid signature length for its signature version")
var errSignatureTooLarge = errors.New("frame signature declared size larger than maximum allowed signature size")

// Read a Bounce frame from the socket.  This will return the type of frame, the payload bytes, the signature
// version, the signature bytes, and any error.
func readFrame(conn net.Conn, deviceIsKnown bool) (uint16, []byte, uint32, []byte, error) {
	maxPayload := uint32(maximumPayloadFromUnknownDevice)
	if deviceIsKnown {
		maxPayload = uint32(maximumPayloadFromKnownDevice)
	}
	return readFrameWithLimit(conn, maxPayload)
}

type catchUpReadObserver interface {
	onCatchUpReadStart()
	onCatchUpReadEnd()
}

func readFrameWithLimit(conn net.Conn, maxPayload uint32) (uint16, []byte, uint32, []byte, error) {
	header := make([]byte, headerSize)
	_, err := io.ReadFull(conn, header)
	if err != nil {
		return 0, []byte{}, 0, nil, err
	}

	typeInt := binary.BigEndian.Uint16(header[0:2])
	payloadSize := binary.BigEndian.Uint32(header[2:6])
	sigVersion := binary.BigEndian.Uint32(header[6:10])
	sigSize := binary.BigEndian.Uint32(header[10:14])

	if typeInt == typeChunk && payloadSize > uint32(fileChunkSize+max(len(ID{}), protocolSuite.Symmetric.Overhead())) {
		log.WithFields(log.Fields{
			"peer": conn.RemoteAddr().String(),
			"size": payloadSize,
		}).Warn("ignoring chunk that is larger than chunk size")
		return 0, []byte{}, 0, nil, errChunkFrameTooLarge
	}

	if maxForType, ok := maximumPayloadByFrameType[typeInt]; ok && payloadSize > maxForType {
		log.WithFields(log.Fields{
			"peer":       conn.RemoteAddr().String(),
			"frame_type": typeInt,
			"size":       payloadSize,
			"max_size":   maxForType,
		}).Warn(errFrameTypePayloadTooLarge.Error())
		conn.Close()
		return 0, []byte{}, 0, nil, errFrameTypePayloadTooLarge
	}

	if payloadSize > maxPayload {
		errTooLarge := errKnownDeviceFrameTooLarge
		if maxPayload <= uint32(maximumPayloadFromUnknownDevice) {
			errTooLarge = errUnknownDeviceFrameTooLarge
		}
		log.WithFields(log.Fields{
			"peer": conn.RemoteAddr().String(),
			"size": payloadSize,
		}).Warn(errTooLarge.Error())
		conn.Close()
		return 0, []byte{}, 0, nil, errTooLarge
	}

	if sigVersion == 0 {
		if sigSize != 0 {
			log.WithFields(log.Fields{
				"peer":       conn.RemoteAddr().String(),
				"frame_type": typeInt,
				"sig_size":   sigSize,
			}).Warn(errInvalidSignatureHeader.Error())
			conn.Close()
			return 0, []byte{}, 0, nil, errInvalidSignatureHeader
		}
	} else if algo, ok := signatureAlgorithm(sigVersion); ok {
		if sigSize != uint32(algo.Size()) {
			log.WithFields(log.Fields{
				"peer":        conn.RemoteAddr().String(),
				"frame_type":  typeInt,
				"sig_version": sigVersion,
				"sig_size":    sigSize,
				"expected":    algo.Size(),
			}).Warn(errInvalidSignatureHeader.Error())
			conn.Close()
			return 0, []byte{}, 0, nil, errInvalidSignatureHeader
		}
	} else if sigSize > uint32(maxSignatureSize) {
		log.WithFields(log.Fields{
			"peer":        conn.RemoteAddr().String(),
			"frame_type":  typeInt,
			"sig_version": sigVersion,
			"sig_size":    sigSize,
		}).Warn(errSignatureTooLarge.Error())
		conn.Close()
		return 0, []byte{}, 0, nil, errSignatureTooLarge
	}

	// Read exactly payloadSize bytes.  The buffer grows with the bytes received rather than being sized to the
	// declared length, and io.CopyN reports io.EOF if the stream ends before the whole payload arrived.
	var observer catchUpReadObserver
	if typeInt == typeCatchUp || typeInt == typeEncryptedCatchUp {
		if obs, ok := conn.(catchUpReadObserver); ok {
			observer = obs
			observer.onCatchUpReadStart()
		}
	}
	var payload bytes.Buffer
	payload.Grow(int(min(payloadSize, uint32(payloadPreallocation))))
	_, err = io.CopyN(&payload, conn, int64(payloadSize))
	if observer != nil {
		observer.onCatchUpReadEnd()
	}
	if err != nil {
		return 0, []byte{}, 0, nil, err
	}

	var sigData []byte
	if sigSize > 0 {
		var sigBuf bytes.Buffer
		sigBuf.Grow(int(min(sigSize, uint32(payloadPreallocation))))
		_, err = io.CopyN(&sigBuf, conn, int64(sigSize))
		if err != nil {
			return 0, []byte{}, 0, nil, err
		}
		sigData = sigBuf.Bytes()
	}

	return typeInt, payload.Bytes(), sigVersion, sigData, nil
}

func writeFrame(conn net.Conn, frameType uint16, payload []byte, sigVersion uint32, sigData []byte) error {
	if len(payload) > maxPayloadSize {
		log.WithFields(log.Fields{
			"frame_type":   frameType,
			"payload_size": len(payload),
			"maximum_size": maxPayloadSize,
		}).Error("attempted to send message that does not fit in frame")
		return errors.New("payload cannot fit in frame")
	}
	if sigVersion == 0 && len(sigData) != 0 {
		return errInvalidSignatureHeader
	}
	if sigVersion != 0 {
		if algo, ok := signatureAlgorithm(sigVersion); ok {
			if len(sigData) != algo.Size() {
				return errInvalidSignatureHeader
			}
		} else if len(sigData) > maxSignatureSize {
			return errSignatureTooLarge
		}
	}

	totalLen := headerSize + len(payload) + len(sigData)
	frame := make([]byte, totalLen)
	binary.BigEndian.PutUint16(frame[0:2], frameType)
	binary.BigEndian.PutUint32(frame[2:6], uint32(len(payload)))
	binary.BigEndian.PutUint32(frame[6:10], sigVersion)
	binary.BigEndian.PutUint32(frame[10:14], uint32(len(sigData)))
	copy(frame[headerSize:], payload)
	copy(frame[headerSize+len(payload):], sigData)

	conn.SetWriteDeadline(writeDeadline(totalLen))
	if err := writeAll(conn, frame); err != nil {
		return err
	}
	if onWriteFrame != nil {
		onWriteFrame(conn, frameType, payload)
	}
	return nil
}

func writeDeadline(size int) time.Time {
	// Writes should finish in 60s, + allowing 4KiB/s for chunks and larger frames
	return time.Now().Add(time.Duration(60*time.Second) + time.Duration(size/4096)*time.Second)
}

const (
	maximumMsgpackDepth             = 32
	maximumMsgpackContainerElements = 200000
	maximumMsgpackTotalElements     = 600000
)

var (
	errMsgpackTooDeep         = errors.New("msgpack nesting depth exceeds limit")
	errMsgpackTooManyElements = errors.New("msgpack container element count exceeds limit")
	errMsgpackInvalidType     = errors.New("msgpack contains unused format byte")
	errMsgpackTruncated       = errors.New("msgpack payload is truncated")
)

// unmarshalMsgpack validates the structural bounds of a msgpack payload before passing it to msgpack.Unmarshal.
func unmarshalMsgpack(data []byte, v any) error {
	if err := validateMsgpack(data); err != nil {
		return err
	}
	return msgpack.Unmarshal(data, v)
}

// validateMsgpack walks a single msgpack value iteratively before decoding so a peer cannot trigger unbounded
// byte or slice preallocations (declaring more bytes or elements than the payload holds) or stack overflow via
// deeply nested containers skipped during struct decoding.
func validateMsgpack(data []byte) error {
	if len(data) == 0 {
		return errMsgpackTruncated
	}

	var stack [maximumMsgpackDepth]uint64
	stack[0] = 1
	depth := 1
	pending := uint64(1)
	totalElements := uint64(1)
	pos := 0
	total := len(data)

	for depth > 0 {
		if pos >= total {
			return errMsgpackTruncated
		}
		c := data[pos]
		pos++

		stack[depth-1]--
		pending--

		var skip uint64
		var isContainer bool
		var childItems uint64

		switch {
		case c <= 0x7f || c >= 0xe0:
			// positive / negative fixint
		case c >= 0x80 && c <= 0x8f:
			// fixmap
			isContainer = true
			childItems = uint64(c&0x0f) * 2
		case c >= 0x90 && c <= 0x9f:
			// fixarray
			isContainer = true
			childItems = uint64(c & 0x0f)
		case c >= 0xa0 && c <= 0xbf:
			// fixstr
			skip = uint64(c & 0x1f)
		case c == 0xc0 || c == 0xc2 || c == 0xc3:
			// nil, false, true
		case c == 0xc1:
			return errMsgpackInvalidType
		case c == 0xc4 || c == 0xd9:
			// bin8, str8
			if total-pos < 1 {
				return errMsgpackTruncated
			}
			skip = uint64(data[pos])
			pos++
		case c == 0xc5 || c == 0xda:
			// bin16, str16
			if total-pos < 2 {
				return errMsgpackTruncated
			}
			skip = uint64(binary.BigEndian.Uint16(data[pos : pos+2]))
			pos += 2
		case c == 0xc6 || c == 0xdb:
			// bin32, str32
			if total-pos < 4 {
				return errMsgpackTruncated
			}
			skip = uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
			pos += 4
		case c == 0xc7:
			// ext8: 1-byte length + 1-byte type + length bytes
			if total-pos < 2 {
				return errMsgpackTruncated
			}
			skip = uint64(data[pos]) + 1
			pos++
		case c == 0xc8:
			// ext16: 2-byte length + 1-byte type + length bytes
			if total-pos < 3 {
				return errMsgpackTruncated
			}
			skip = uint64(binary.BigEndian.Uint16(data[pos:pos+2])) + 1
			pos += 2
		case c == 0xc9:
			// ext32: 4-byte length + 1-byte type + length bytes
			if total-pos < 5 {
				return errMsgpackTruncated
			}
			skip = uint64(binary.BigEndian.Uint32(data[pos:pos+4])) + 1
			pos += 4
		case c == 0xca || c == 0xce || c == 0xd2:
			// float32, uint32, int32
			skip = 4
		case c == 0xcb || c == 0xcf || c == 0xd3:
			// float64, uint64, int64
			skip = 8
		case c == 0xcc || c == 0xd0:
			// uint8, int8
			skip = 1
		case c == 0xcd || c == 0xd1:
			// uint16, int16
			skip = 2
		case c == 0xd4:
			// fixext1: type + 1 byte
			skip = 2
		case c == 0xd5:
			// fixext2: type + 2 bytes
			skip = 3
		case c == 0xd6:
			// fixext4: type + 4 bytes
			skip = 5
		case c == 0xd7:
			// fixext8: type + 8 bytes
			skip = 9
		case c == 0xd8:
			// fixext16: type + 16 bytes
			skip = 17
		case c == 0xdc:
			// array16
			if total-pos < 2 {
				return errMsgpackTruncated
			}
			count := uint64(binary.BigEndian.Uint16(data[pos : pos+2]))
			pos += 2
			isContainer = true
			childItems = count
		case c == 0xdd:
			// array32
			if total-pos < 4 {
				return errMsgpackTruncated
			}
			count := uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
			pos += 4
			if count > maximumMsgpackContainerElements {
				return errMsgpackTooManyElements
			}
			isContainer = true
			childItems = count
		case c == 0xde:
			// map16
			if total-pos < 2 {
				return errMsgpackTruncated
			}
			count := uint64(binary.BigEndian.Uint16(data[pos : pos+2]))
			pos += 2
			isContainer = true
			childItems = count * 2
		case c == 0xdf:
			// map32
			if total-pos < 4 {
				return errMsgpackTruncated
			}
			count := uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
			pos += 4
			if count > maximumMsgpackContainerElements {
				return errMsgpackTooManyElements
			}
			isContainer = true
			childItems = count * 2
		}

		remaining := uint64(total - pos)
		if skip > remaining {
			return errMsgpackTruncated
		}
		pos += int(skip)
		remaining -= skip

		if isContainer {
			if depth >= maximumMsgpackDepth {
				return errMsgpackTooDeep
			}
			if childItems > maximumMsgpackTotalElements || totalElements > maximumMsgpackTotalElements-childItems {
				return errMsgpackTooManyElements
			}
			if childItems > remaining || pending > remaining-childItems {
				return errMsgpackTruncated
			}
			totalElements += childItems
			if childItems > 0 {
				stack[depth] = childItems
				depth++
				pending += childItems
				continue
			}
		} else if pending > remaining {
			return errMsgpackTruncated
		}

		for depth > 0 && stack[depth-1] == 0 {
			depth--
		}
	}

	return nil
}
