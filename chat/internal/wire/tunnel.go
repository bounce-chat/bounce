package wire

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
	TransportWireFrameSize   = 8 * 1024
	transportInnerHeaderSize = 2
	transportNonceSize       = 12
	transportAADSize         = 16
	TransportRekeyInterval   = uint64(1 << 20) // silent deterministic rekey every ~8 GiB per direction
	transportRekeyInfo       = "bounce-transport-rekey"
)

var (
	ErrTransportDecrypt = errors.New("device tunnel decryption or framing failed")
	ErrTransportKeySize = errors.New("invalid device tunnel key size")
)

type deviceAddr struct {
	id ID
}

func (a deviceAddr) Network() string { return "bounce" }
func (a deviceAddr) String() string  { return a.id.String() }
func (a deviceAddr) DeviceID() ID    { return a.id }

// DeviceTunnel wraps a network connection with post-quantum hybrid transport encryption
// (AES-256-GCM-ChaCha20-Poly1305) over fixed-size 8 KiB padded cells.
type DeviceTunnel struct {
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

var _ net.Conn = (*DeviceTunnel)(nil)

func NewDeviceTunnel(
	conn net.Conn,
	localID ID,
	remoteID ID,
	peerSigGen uint32,
	peerPublicKey []byte,
	sendKey []byte,
	recvKey []byte,
) (*DeviceTunnel, error) {
	keySize := ProtocolSuite.Symmetric.KeySize()
	if len(sendKey) != keySize || len(recvKey) != keySize {
		return nil, ErrTransportKeySize
	}

	sendKeyCopy := append([]byte(nil), sendKey...)
	recvKeyCopy := append([]byte(nil), recvKey...)

	sendAEAD, err := ProtocolSuite.Symmetric.NewAEAD(sendKeyCopy)
	if err != nil {
		clear(sendKeyCopy)
		clear(recvKeyCopy)
		return nil, err
	}
	recvAEAD, err := ProtocolSuite.Symmetric.NewAEAD(recvKeyCopy)
	if err != nil {
		clear(sendKeyCopy)
		clear(recvKeyCopy)
		return nil, err
	}

	tagSize := sendAEAD.Overhead()
	plainSize := TransportWireFrameSize - tagSize
	maxDataSize := plainSize - transportInnerHeaderSize

	var underlyingNet, underlyingAddr string
	if addr := conn.RemoteAddr(); addr != nil {
		underlyingNet = addr.Network()
		underlyingAddr = addr.String()
	}

	return &DeviceTunnel{
		conn:           conn,
		localID:        localID,
		remoteID:       remoteID,
		peerSigGen:     peerSigGen,
		peerPublicKey:  peerPublicKey,
		underlyingNet:  underlyingNet,
		underlyingAddr: underlyingAddr,
		plainSize:      plainSize,
		maxDataSize:    maxDataSize,
		rekeyEvery:     TransportRekeyInterval,
		sendKey:        sendKeyCopy,
		sendAEAD:       sendAEAD,
		plainWriteBuf:  make([]byte, plainSize),
		wireWriteBuf:   make([]byte, 0, TransportWireFrameSize),
		recvKey:        recvKeyCopy,
		recvAEAD:       recvAEAD,
		wireReadBuf:    make([]byte, TransportWireFrameSize),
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
	nextKey, err := ProtocolSuite.KDF.Derive(currentKey, salt[:], transportRekeyInfo, ProtocolSuite.Symmetric.KeySize())
	if err != nil {
		return nil, nil, err
	}
	nextAEAD, err := ProtocolSuite.Symmetric.NewAEAD(nextKey)
	if err != nil {
		clear(nextKey)
		return nil, nil, err
	}
	return nextKey, nextAEAD, nil
}

func (t *DeviceTunnel) Rekey(sendKey, recvKey []byte) error {
	keySize := ProtocolSuite.Symmetric.KeySize()
	if len(sendKey) != keySize || len(recvKey) != keySize {
		return ErrTransportKeySize
	}

	t.writeMu.Lock()
	t.readMu.Lock()
	defer t.readMu.Unlock()
	defer t.writeMu.Unlock()

	if len(t.readPending) != 0 || t.wireReadFill != 0 {
		return ErrInvalidDeviceHandshake
	}

	nextSendKey := append([]byte(nil), sendKey...)
	nextRecvKey := append([]byte(nil), recvKey...)
	nextSendAEAD, err := ProtocolSuite.Symmetric.NewAEAD(nextSendKey)
	if err != nil {
		clear(nextSendKey)
		clear(nextRecvKey)
		return err
	}
	nextRecvAEAD, err := ProtocolSuite.Symmetric.NewAEAD(nextRecvKey)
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

func (t *DeviceTunnel) writeTransportRecord(data []byte) error {
	if t.writeErr != nil {
		return t.writeErr
	}
	if len(data) > t.maxDataSize {
		t.writeErr = ErrTransportDecrypt
		_ = t.conn.Close()
		return t.writeErr
	}

	binary.BigEndian.PutUint16(t.plainWriteBuf[0:transportInnerHeaderSize], uint16(len(data)))
	copy(t.plainWriteBuf[transportInnerHeaderSize:], data)
	clear(t.plainWriteBuf[transportInnerHeaderSize+len(data):])

	nonce, aad := transportNonceAndAAD(t.sendEpoch, t.sendSeq)
	sealed := t.sendAEAD.Seal(t.wireWriteBuf[:0], nonce[:], t.plainWriteBuf, aad[:])

	if err := WriteAll(t.conn, sealed); err != nil {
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

func (t *DeviceTunnel) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	t.writeMu.Lock()
	defer t.writeMu.Unlock()

	written := 0
	for written < len(p) {
		end := min(written+t.maxDataSize, len(p))
		if err := t.writeTransportRecord(p[written:end]); err != nil {
			return written, err
		}
		written = end
	}
	return written, nil
}

func (t *DeviceTunnel) SendChaff() error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	return t.writeTransportRecord(nil)
}

func (t *DeviceTunnel) Read(p []byte) (int, error) {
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
			t.readErr = ErrTransportDecrypt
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
			t.readErr = ErrTransportDecrypt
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

func (t *DeviceTunnel) Close() error                       { return t.conn.Close() }
func (t *DeviceTunnel) LocalAddr() net.Addr                { return deviceAddr{id: t.localID} }
func (t *DeviceTunnel) RemoteAddr() net.Addr               { return deviceAddr{id: t.remoteID} }
func (t *DeviceTunnel) SetDeadline(dl time.Time) error     { return t.conn.SetDeadline(dl) }
func (t *DeviceTunnel) SetReadDeadline(dl time.Time) error { return t.conn.SetReadDeadline(dl) }
func (t *DeviceTunnel) SetWriteDeadline(dl time.Time) error {
	return t.conn.SetWriteDeadline(dl)
}
func (t *DeviceTunnel) LocalDeviceID() ID        { return t.localID }
func (t *DeviceTunnel) RemoteDeviceID() ID       { return t.remoteID }
func (t *DeviceTunnel) PeerSigGen() uint32       { return t.peerSigGen }
func (t *DeviceTunnel) PeerPublicKey() []byte    { return t.peerPublicKey }
func (t *DeviceTunnel) UnderlyingNet() string    { return t.underlyingNet }
func (t *DeviceTunnel) UnderlyingAddr() string   { return t.underlyingAddr }
func (t *DeviceTunnel) UnderlyingConn() net.Conn { return t.conn }
func (t *DeviceTunnel) SendEpoch() uint64 {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	return t.sendEpoch
}
func (t *DeviceTunnel) RecvEpoch() uint64 {
	t.readMu.Lock()
	defer t.readMu.Unlock()
	return t.recvEpoch
}
func (t *DeviceTunnel) SetRekeyEvery(n uint64) {
	t.writeMu.Lock()
	t.readMu.Lock()
	t.rekeyEvery = n
	t.readMu.Unlock()
	t.writeMu.Unlock()
}

// NewStubTunnel returns a minimal DeviceTunnel wrapping a raw connection for tests.
func NewStubTunnel(conn net.Conn, localID, remoteID ID) *DeviceTunnel {
	return &DeviceTunnel{conn: conn, localID: localID, remoteID: remoteID}
}
