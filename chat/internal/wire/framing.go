package wire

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
	ProtocolHandshakeMagic         = "bounce"
	ProtocolGeneration      uint32 = encryption.CurrentProtocolGeneration
	ProtocolHandshakeSize          = len(ProtocolHandshakeMagic) + 4
	DefaultHandshakeTimeout        = 15 * time.Second

	HeaderSize           = 14
	PayloadPreallocation = 64 * 1024
	MaxPayloadSize       = 256 * 1024 * 1024
	FileChunkSize        = 1024 * 1024 // 1MiB
)

var (
	ErrIncompatibleProtocol     = errors.New("device is running an incompatible protocol generation")
	ErrInvalidHandshake         = errors.New("invalid protocol handshake")
	ErrUnknownDeviceTooLarge    = errors.New("refusing to read frame from unknown device that is too large")
	ErrKnownDeviceTooLarge      = errors.New("refusing to read frame from device that is too large")
	ErrChunkFrameTooLarge       = errors.New("chunk payload declared size larger than maximum allowed chunk size")
	ErrFrameTypePayloadTooLarge = errors.New("frame payload declared size larger than maximum allowed for frame type")
	ErrInvalidSignatureHeader   = errors.New("frame header has invalid signature length for its signature version")
	ErrSignatureTooLarge        = errors.New("frame signature declared size larger than maximum allowed signature size")
)

// OnWriteFrame is an optional test-only observer invoked after a complete Bounce frame is written.
var OnWriteFrame func(conn net.Conn, frameType uint16, payload []byte)

// CatchUpReadObserver is notified around multi-megabyte catch-up payload reads.
type CatchUpReadObserver interface {
	OnCatchUpReadStart()
	OnCatchUpReadEnd()
}

func EncodeProtocolHandshake(generation uint32) []byte {
	buf := make([]byte, ProtocolHandshakeSize)
	copy(buf, ProtocolHandshakeMagic)
	binary.BigEndian.PutUint32(buf[len(ProtocolHandshakeMagic):], generation)
	return buf
}

func DecodeProtocolHandshake(data []byte) (uint32, error) {
	if len(data) != ProtocolHandshakeSize || string(data[:len(ProtocolHandshakeMagic)]) != ProtocolHandshakeMagic {
		return 0, ErrInvalidHandshake
	}
	return binary.BigEndian.Uint32(data[len(ProtocolHandshakeMagic):]), nil
}

func WriteAll(conn net.Conn, data []byte) error {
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

// ExchangeProtocolGeneration exchanges the protocol generation banner symmetrically over conn and verifies that the
// peer matches expected. Any failure closes conn.
func ExchangeProtocolGeneration(conn net.Conn, expected uint32, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = DefaultHandshakeTimeout
	}
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		conn.Close()
		return err
	}

	outgoing := EncodeProtocolHandshake(expected)
	writeErrCh := make(chan error, 1)
	go func() {
		err := WriteAll(conn, outgoing)
		if err != nil {
			conn.Close()
		}
		writeErrCh <- err
	}()

	incoming := make([]byte, ProtocolHandshakeSize)
	if _, readErr := io.ReadFull(conn, incoming); readErr != nil {
		conn.Close()
		<-writeErrCh
		return readErr
	}

	peerGeneration, err := DecodeProtocolHandshake(incoming)
	if err != nil {
		conn.Close()
		<-writeErrCh
		return err
	}
	if peerGeneration != expected {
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

// ReadFrameWithLimit reads a single TLV+signature Bounce frame from conn, enforcing maxPayload,
// the chunk size limit, optional per-type payload limits, and signature length bounds.
func ReadFrameWithLimit(conn net.Conn, maxPayload uint32, maxForType func(uint16) (uint32, bool), unknownLimit uint32) (uint16, []byte, uint32, []byte, error) {
	header := make([]byte, HeaderSize)
	if _, err := io.ReadFull(conn, header); err != nil {
		return 0, []byte{}, 0, nil, err
	}

	typeInt := binary.BigEndian.Uint16(header[0:2])
	payloadSize := binary.BigEndian.Uint32(header[2:6])
	sigVersion := binary.BigEndian.Uint32(header[6:10])
	sigSize := binary.BigEndian.Uint32(header[10:14])

	if typeInt == TypeChunk && payloadSize > uint32(FileChunkSize+max(len(ID{}), ProtocolSuite.Symmetric.Overhead())) {
		log.WithFields(log.Fields{
			"peer": conn.RemoteAddr().String(),
			"size": payloadSize,
		}).Warn("ignoring chunk that is larger than chunk size")
		return 0, []byte{}, 0, nil, ErrChunkFrameTooLarge
	}

	if maxForType != nil {
		if typeMax, ok := maxForType(typeInt); ok && payloadSize > typeMax {
			log.WithFields(log.Fields{
				"peer":       conn.RemoteAddr().String(),
				"frame_type": typeInt,
				"size":       payloadSize,
				"max_size":   typeMax,
			}).Warn(ErrFrameTypePayloadTooLarge.Error())
			conn.Close()
			return 0, []byte{}, 0, nil, ErrFrameTypePayloadTooLarge
		}
	}

	if payloadSize > maxPayload {
		errTooLarge := ErrKnownDeviceTooLarge
		if unknownLimit > 0 && maxPayload <= unknownLimit {
			errTooLarge = ErrUnknownDeviceTooLarge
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
			}).Warn(ErrInvalidSignatureHeader.Error())
			conn.Close()
			return 0, []byte{}, 0, nil, ErrInvalidSignatureHeader
		}
	} else if algo, ok := LookupSignatureAlgorithm(sigVersion); ok {
		if sigSize != uint32(algo.Size()) {
			log.WithFields(log.Fields{
				"peer":        conn.RemoteAddr().String(),
				"frame_type":  typeInt,
				"sig_version": sigVersion,
				"sig_size":    sigSize,
				"expected":    algo.Size(),
			}).Warn(ErrInvalidSignatureHeader.Error())
			conn.Close()
			return 0, []byte{}, 0, nil, ErrInvalidSignatureHeader
		}
	} else if sigSize > uint32(MaxSignatureSize) {
		log.WithFields(log.Fields{
			"peer":        conn.RemoteAddr().String(),
			"frame_type":  typeInt,
			"sig_version": sigVersion,
			"sig_size":    sigSize,
		}).Warn(ErrSignatureTooLarge.Error())
		conn.Close()
		return 0, []byte{}, 0, nil, ErrSignatureTooLarge
	}

	var observer CatchUpReadObserver
	if typeInt == TypeCatchUp || typeInt == TypeEncryptedCatchUp {
		if obs, ok := conn.(CatchUpReadObserver); ok {
			observer = obs
			observer.OnCatchUpReadStart()
		}
	}
	var payload bytes.Buffer
	payload.Grow(int(min(payloadSize, uint32(PayloadPreallocation))))
	_, err := io.CopyN(&payload, conn, int64(payloadSize))
	if observer != nil {
		observer.OnCatchUpReadEnd()
	}
	if err != nil {
		return 0, []byte{}, 0, nil, err
	}

	var sigData []byte
	if sigSize > 0 {
		var sigBuf bytes.Buffer
		sigBuf.Grow(int(min(sigSize, uint32(PayloadPreallocation))))
		if _, err = io.CopyN(&sigBuf, conn, int64(sigSize)); err != nil {
			return 0, []byte{}, 0, nil, err
		}
		sigData = sigBuf.Bytes()
	}

	return typeInt, payload.Bytes(), sigVersion, sigData, nil
}

func WriteFrame(conn net.Conn, frameType uint16, payload []byte, sigVersion uint32, sigData []byte) error {
	if len(payload) > MaxPayloadSize {
		log.WithFields(log.Fields{
			"frame_type":   frameType,
			"payload_size": len(payload),
			"maximum_size": MaxPayloadSize,
		}).Error("attempted to send message that does not fit in frame")
		return errors.New("payload cannot fit in frame")
	}
	if sigVersion == 0 && len(sigData) != 0 {
		return ErrInvalidSignatureHeader
	}
	if sigVersion != 0 {
		if algo, ok := LookupSignatureAlgorithm(sigVersion); ok {
			if len(sigData) != algo.Size() {
				return ErrInvalidSignatureHeader
			}
		} else if len(sigData) > MaxSignatureSize {
			return ErrSignatureTooLarge
		}
	}

	totalLen := HeaderSize + len(payload) + len(sigData)
	frame := make([]byte, totalLen)
	binary.BigEndian.PutUint16(frame[0:2], frameType)
	binary.BigEndian.PutUint32(frame[2:6], uint32(len(payload)))
	binary.BigEndian.PutUint32(frame[6:10], sigVersion)
	binary.BigEndian.PutUint32(frame[10:14], uint32(len(sigData)))
	copy(frame[HeaderSize:], payload)
	copy(frame[HeaderSize+len(payload):], sigData)

	conn.SetWriteDeadline(WriteDeadline(totalLen))
	if err := WriteAll(conn, frame); err != nil {
		return err
	}
	if OnWriteFrame != nil {
		OnWriteFrame(conn, frameType, payload)
	}
	return nil
}

func WriteDeadline(size int) time.Time {
	return time.Now().Add(60*time.Second + time.Duration(size/4096)*time.Second)
}

const (
	maximumMsgpackDepth             = 32
	maximumMsgpackContainerElements = 200000
	maximumMsgpackTotalElements     = 600000
)

var (
	ErrMsgpackTooDeep         = errors.New("msgpack nesting depth exceeds limit")
	ErrMsgpackTooManyElements = errors.New("msgpack container element count exceeds limit")
	ErrMsgpackInvalidType     = errors.New("msgpack contains unused format byte")
	ErrMsgpackTruncated       = errors.New("msgpack payload is truncated")
)

// UnmarshalMsgpack validates structural bounds of a msgpack payload before passing it to msgpack.Unmarshal.
func UnmarshalMsgpack(data []byte, v any) error {
	if err := ValidateMsgpack(data); err != nil {
		return err
	}
	return msgpack.Unmarshal(data, v)
}

// ValidateMsgpack walks a single msgpack value iteratively before decoding so a peer cannot trigger unbounded
// allocations or stack overflow via deeply nested containers.
func ValidateMsgpack(data []byte) error {
	if len(data) == 0 {
		return ErrMsgpackTruncated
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
			return ErrMsgpackTruncated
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
		case c >= 0x80 && c <= 0x8f:
			isContainer = true
			childItems = uint64(c&0x0f) * 2
		case c >= 0x90 && c <= 0x9f:
			isContainer = true
			childItems = uint64(c & 0x0f)
		case c >= 0xa0 && c <= 0xbf:
			skip = uint64(c & 0x1f)
		case c == 0xc0 || c == 0xc2 || c == 0xc3:
		case c == 0xc1:
			return ErrMsgpackInvalidType
		case c == 0xc4 || c == 0xd9:
			if total-pos < 1 {
				return ErrMsgpackTruncated
			}
			skip = uint64(data[pos])
			pos++
		case c == 0xc5 || c == 0xda:
			if total-pos < 2 {
				return ErrMsgpackTruncated
			}
			skip = uint64(binary.BigEndian.Uint16(data[pos : pos+2]))
			pos += 2
		case c == 0xc6 || c == 0xdb:
			if total-pos < 4 {
				return ErrMsgpackTruncated
			}
			skip = uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
			pos += 4
		case c == 0xc7:
			if total-pos < 2 {
				return ErrMsgpackTruncated
			}
			skip = uint64(data[pos]) + 1
			pos++
		case c == 0xc8:
			if total-pos < 3 {
				return ErrMsgpackTruncated
			}
			skip = uint64(binary.BigEndian.Uint16(data[pos:pos+2])) + 1
			pos += 2
		case c == 0xc9:
			if total-pos < 5 {
				return ErrMsgpackTruncated
			}
			skip = uint64(binary.BigEndian.Uint32(data[pos:pos+4])) + 1
			pos += 4
		case c == 0xca || c == 0xce || c == 0xd2:
			skip = 4
		case c == 0xcb || c == 0xcf || c == 0xd3:
			skip = 8
		case c == 0xcc || c == 0xd0:
			skip = 1
		case c == 0xcd || c == 0xd1:
			skip = 2
		case c == 0xd4:
			skip = 2
		case c == 0xd5:
			skip = 3
		case c == 0xd6:
			skip = 5
		case c == 0xd7:
			skip = 9
		case c == 0xd8:
			skip = 17
		case c == 0xdc:
			if total-pos < 2 {
				return ErrMsgpackTruncated
			}
			isContainer = true
			childItems = uint64(binary.BigEndian.Uint16(data[pos : pos+2]))
			pos += 2
		case c == 0xdd:
			if total-pos < 4 {
				return ErrMsgpackTruncated
			}
			count := uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
			pos += 4
			if count > maximumMsgpackContainerElements {
				return ErrMsgpackTooManyElements
			}
			isContainer = true
			childItems = count
		case c == 0xde:
			if total-pos < 2 {
				return ErrMsgpackTruncated
			}
			isContainer = true
			childItems = uint64(binary.BigEndian.Uint16(data[pos:pos+2])) * 2
			pos += 2
		case c == 0xdf:
			if total-pos < 4 {
				return ErrMsgpackTruncated
			}
			count := uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
			pos += 4
			if count > maximumMsgpackContainerElements {
				return ErrMsgpackTooManyElements
			}
			isContainer = true
			childItems = count * 2
		}

		remaining := uint64(total - pos)
		if skip > remaining {
			return ErrMsgpackTruncated
		}
		pos += int(skip)
		remaining -= skip

		if isContainer {
			if depth >= maximumMsgpackDepth {
				return ErrMsgpackTooDeep
			}
			if childItems > maximumMsgpackTotalElements || totalElements > maximumMsgpackTotalElements-childItems {
				return ErrMsgpackTooManyElements
			}
			if childItems > remaining || pending > remaining-childItems {
				return ErrMsgpackTruncated
			}
			totalElements += childItems
			if childItems > 0 {
				stack[depth] = childItems
				depth++
				pending += childItems
				continue
			}
		} else if pending > remaining {
			return ErrMsgpackTruncated
		}

		for depth > 0 && stack[depth-1] == 0 {
			depth--
		}
	}

	return nil
}
