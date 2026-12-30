package chat

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/bounce-chat/bounce/encryption/symmetric"
)

const (
	// transportWireFrameSize is the fixed encrypted size on the wire for every deviceTunnel record.
	// At 8 KiB (8,192 B = 8,160 B plaintext + 32 B cascaded AEAD tags, 8,158 B max payload), every
	// KeepAlive, Ack, typing indicator, read receipt, typical Gen-2 signed message, encrypted host
	// frame, and future chaff frame fits in a single identically-sized wire cell.
	transportWireFrameSize   = 8 * 1024
	transportInnerHeaderSize = 2
	transportNonceSize       = 12
	transportAADSize         = 16
	transportRekeyInterval   = uint64(1 << 20) // silent deterministic rekey every ~8 GiB per direction
	transportRekeyInfo       = "bounce-transport-rekey"
)

var (
	errTransportDecrypt = errors.New("device tunnel decryption or framing failed")
	errTransportKeySize = errors.New("invalid device tunnel key size")
)

// deviceAddr is the net.Addr reported by deviceTunnel, carrying the authenticated Bounce device ID.
type deviceAddr struct {
	id ID
}

func (a deviceAddr) Network() string { return "bounce" }
func (a deviceAddr) String() string  { return a.id.String() }
func (a deviceAddr) DeviceID() ID    { return a.id }

// deviceTunnel wraps a network connection with post-quantum hybrid transport encryption
// (AES-256-GCM-ChaCha20-Poly1305) over fixed-size 8 KiB padded cells. It implements net.Conn
// directly while keeping the underlying conn unexported so callers can never bypass encryption.
type deviceTunnel struct {
	conn           net.Conn
	localID        ID
	remoteID       ID
	peerSigGen     uint32
	peerPublicKey  []byte
	underlyingNet  string
	underlyingAddr string

	plainSize   int
	maxDataSize int
	rekeyEvery  uint64

	writeMu       sync.Mutex
	sendKey       []byte
	sendAEAD      symmetric.AEAD
	sendSeq       uint64
	sendEpoch     uint64
	writeErr      error
	plainWriteBuf []byte
	wireWriteBuf  []byte

	readMu       sync.Mutex
	recvKey      []byte
	recvAEAD     symmetric.AEAD
	recvSeq      uint64
	recvEpoch    uint64
	readErr      error
	wireReadBuf  []byte
	wireReadFill int
	plainReadBuf []byte
	readPending  []byte
}

var _ net.Conn = (*deviceTunnel)(nil)

func newDeviceTunnel(
	conn net.Conn,
	localID ID,
	remoteID ID,
	peerSigGen uint32,
	peerPublicKey []byte,
	sendKey []byte,
	recvKey []byte,
) (*deviceTunnel, error) {
	keySize := protocolSuite.Symmetric.KeySize()
	if len(sendKey) != keySize || len(recvKey) != keySize {
		return nil, errTransportKeySize
	}

	sendKeyCopy := append([]byte(nil), sendKey...)
	recvKeyCopy := append([]byte(nil), recvKey...)

	sendAEAD, err := protocolSuite.Symmetric.NewAEAD(sendKeyCopy)
	if err != nil {
		clear(sendKeyCopy)
		clear(recvKeyCopy)
		return nil, err
	}
	recvAEAD, err := protocolSuite.Symmetric.NewAEAD(recvKeyCopy)
	if err != nil {
		clear(sendKeyCopy)
		clear(recvKeyCopy)
		return nil, err
	}

	tagSize := sendAEAD.Overhead()
	plainSize := transportWireFrameSize - tagSize
	maxDataSize := plainSize - transportInnerHeaderSize

	var underlyingNet, underlyingAddr string
	if addr := conn.RemoteAddr(); addr != nil {
		underlyingNet = addr.Network()
		underlyingAddr = addr.String()
	}

	return &deviceTunnel{
		conn:           conn,
		localID:        localID,
		remoteID:       remoteID,
		peerSigGen:     peerSigGen,
		peerPublicKey:  peerPublicKey,
		underlyingNet:  underlyingNet,
		underlyingAddr: underlyingAddr,
		plainSize:      plainSize,
		maxDataSize:    maxDataSize,
		rekeyEvery:     transportRekeyInterval,
		sendKey:        sendKeyCopy,
		sendAEAD:       sendAEAD,
		plainWriteBuf:  make([]byte, plainSize),
		wireWriteBuf:   make([]byte, 0, transportWireFrameSize),
		recvKey:        recvKeyCopy,
		recvAEAD:       recvAEAD,
		wireReadBuf:    make([]byte, transportWireFrameSize),
		plainReadBuf:   make([]byte, 0, plainSize),
	}, nil
}

func transportNonceAndAAD(epoch, seq uint64) ([transportNonceSize]byte, [transportAADSize]byte) {
	var nonce [transportNonceSize]byte
	var aad [transportAADSize]byte
	binary.BigEndian.PutUint64(nonce[4:], seq)
	binary.BigEndian.PutUint64(aad[0:8], epoch)
	binary.BigEndian.PutUint64(aad[8:16], seq)
	return nonce, aad
}

func ratchetTransportKey(currentKey []byte, nextEpoch uint64) ([]byte, symmetric.AEAD, error) {
	var salt [8]byte
	binary.BigEndian.PutUint64(salt[:], nextEpoch)
	nextKey, err := protocolSuite.KDF.Derive(currentKey, salt[:], transportRekeyInfo, protocolSuite.Symmetric.KeySize())
	if err != nil {
		return nil, nil, err
	}
	nextAEAD, err := protocolSuite.Symmetric.NewAEAD(nextKey)
	if err != nil {
		clear(nextKey)
		return nil, nil, err
	}
	return nextKey, nextAEAD, nil
}

// rekey installs fresh directional keys (used at the end of the handshake to transition from
// handshake-encrypted identity exchange to identity-bound application transport keys).
func (t *deviceTunnel) rekey(sendKey, recvKey []byte) error {
	keySize := protocolSuite.Symmetric.KeySize()
	if len(sendKey) != keySize || len(recvKey) != keySize {
		return errTransportKeySize
	}

	t.writeMu.Lock()
	t.readMu.Lock()
	defer t.readMu.Unlock()
	defer t.writeMu.Unlock()

	if len(t.readPending) != 0 || t.wireReadFill != 0 {
		return errInvalidDeviceHandshake
	}

	nextSendKey := append([]byte(nil), sendKey...)
	nextRecvKey := append([]byte(nil), recvKey...)
	nextSendAEAD, err := protocolSuite.Symmetric.NewAEAD(nextSendKey)
	if err != nil {
		clear(nextSendKey)
		clear(nextRecvKey)
		return err
	}
	nextRecvAEAD, err := protocolSuite.Symmetric.NewAEAD(nextRecvKey)
	if err != nil {
		clear(nextSendKey)
		clear(nextRecvKey)
		return err
	}

	clear(t.sendKey)
	clear(t.recvKey)
	t.sendKey = nextSendKey
	t.sendAEAD = nextSendAEAD
	t.sendSeq = 0
	t.sendEpoch++

	t.recvKey = nextRecvKey
	t.recvAEAD = nextRecvAEAD
	t.recvSeq = 0
	t.recvEpoch++
	return nil
}

// writeTransportRecord encrypts and sends a single fixed-size 8 KiB record containing data
// (0 <= len(data) <= t.maxDataSize) with zero-filled padding. Caller must hold t.writeMu.
func (t *deviceTunnel) writeTransportRecord(data []byte) error {
	if t.writeErr != nil {
		return t.writeErr
	}
	if len(data) > t.maxDataSize {
		t.writeErr = errTransportDecrypt
		_ = t.conn.Close()
		return t.writeErr
	}

	binary.BigEndian.PutUint16(t.plainWriteBuf[0:transportInnerHeaderSize], uint16(len(data)))
	copy(t.plainWriteBuf[transportInnerHeaderSize:], data)
	clear(t.plainWriteBuf[transportInnerHeaderSize+len(data):])

	nonce, aad := transportNonceAndAAD(t.sendEpoch, t.sendSeq)
	sealed := t.sendAEAD.Seal(t.wireWriteBuf[:0], nonce[:], t.plainWriteBuf, aad[:])

	if err := writeAll(t.conn, sealed); err != nil {
		t.writeErr = err
		_ = t.conn.Close()
		return err
	}

	t.sendSeq++
	if t.sendSeq >= t.rekeyEvery {
		nextEpoch := t.sendEpoch + 1
		nextKey, nextAEAD, err := ratchetTransportKey(t.sendKey, nextEpoch)
		if err != nil {
			t.writeErr = err
			_ = t.conn.Close()
			return err
		}
		clear(t.sendKey)
		t.sendKey = nextKey
		t.sendAEAD = nextAEAD
		t.sendEpoch = nextEpoch
		t.sendSeq = 0
	}
	return nil
}

// Write encrypts p into one or more fixed-size 8 KiB padded transport cells and writes them
// to the underlying connection.
func (t *deviceTunnel) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	t.writeMu.Lock()
	defer t.writeMu.Unlock()

	written := 0
	for written < len(p) {
		end := written + t.maxDataSize
		if end > len(p) {
			end = len(p)
		}
		if err := t.writeTransportRecord(p[written:end]); err != nil {
			return written, err
		}
		written = end
	}
	return written, nil
}

// SendChaff writes a fixed-size 8 KiB encrypted record containing 0 bytes of protocol data and
// 100% encrypted padding. Receivers discard it transparently inside Read.
func (t *deviceTunnel) SendChaff() error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	return t.writeTransportRecord(nil)
}

// Read returns decrypted Bounce protocol bytes, reading and authenticating fixed-size 8 KiB
// transport cells from the underlying connection as needed and discarding chaff cells.
func (t *deviceTunnel) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	t.readMu.Lock()
	defer t.readMu.Unlock()

	for len(t.readPending) == 0 {
		if t.readErr != nil {
			return 0, t.readErr
		}
		for t.wireReadFill < len(t.wireReadBuf) {
			n, err := t.conn.Read(t.wireReadBuf[t.wireReadFill:])
			t.wireReadFill += n
			if t.wireReadFill == len(t.wireReadBuf) {
				break
			}
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					return 0, err
				}
				if errors.Is(err, io.EOF) && t.wireReadFill > 0 {
					err = io.ErrUnexpectedEOF
				}
				t.readErr = err
				_ = t.conn.Close()
				return 0, err
			}
		}
		t.wireReadFill = 0

		nonce, aad := transportNonceAndAAD(t.recvEpoch, t.recvSeq)
		plain, err := t.recvAEAD.Open(t.plainReadBuf[:0], nonce[:], t.wireReadBuf, aad[:])
		if err != nil || len(plain) != t.plainSize {
			t.readErr = errTransportDecrypt
			_ = t.conn.Close()
			return 0, t.readErr
		}

		t.recvSeq++
		if t.recvSeq >= t.rekeyEvery {
			nextEpoch := t.recvEpoch + 1
			nextKey, nextAEAD, err := ratchetTransportKey(t.recvKey, nextEpoch)
			if err != nil {
				t.readErr = err
				_ = t.conn.Close()
				return 0, err
			}
			clear(t.recvKey)
			t.recvKey = nextKey
			t.recvAEAD = nextAEAD
			t.recvEpoch = nextEpoch
			t.recvSeq = 0
		}

		dataLen := int(binary.BigEndian.Uint16(plain[0:transportInnerHeaderSize]))
		if dataLen > t.maxDataSize {
			t.readErr = errTransportDecrypt
			_ = t.conn.Close()
			return 0, t.readErr
		}
		if dataLen == 0 {
			continue
		}
		t.readPending = plain[transportInnerHeaderSize : transportInnerHeaderSize+dataLen]
	}

	n := copy(p, t.readPending)
	t.readPending = t.readPending[n:]
	return n, nil
}

func (t *deviceTunnel) Close() error                       { return t.conn.Close() }
func (t *deviceTunnel) LocalAddr() net.Addr                { return deviceAddr{id: t.localID} }
func (t *deviceTunnel) RemoteAddr() net.Addr               { return deviceAddr{id: t.remoteID} }
func (t *deviceTunnel) SetDeadline(dl time.Time) error     { return t.conn.SetDeadline(dl) }
func (t *deviceTunnel) SetReadDeadline(dl time.Time) error { return t.conn.SetReadDeadline(dl) }
func (t *deviceTunnel) SetWriteDeadline(dl time.Time) error {
	return t.conn.SetWriteDeadline(dl)
}
func (t *deviceTunnel) LocalDeviceID() ID  { return t.localID }
func (t *deviceTunnel) RemoteDeviceID() ID { return t.remoteID }
