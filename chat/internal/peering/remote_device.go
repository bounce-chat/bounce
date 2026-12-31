package peering

import (
	"sync"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
)

const (
	ConnectionsPerDevice        = 2
	KeepAliveFrequency          = 45 * time.Second
	SocketIdleTimeout           = 135 * time.Second
	SendTimeout                 = 15 * time.Second
	SendChunkTimeout            = 120 * time.Second
	MaxRunningHandlersPerDevice = 10
	MaxRunningHandlersGlobal    = 256
)

// KeepAlive is a periodic transport heartbeat frame.
type KeepAlive struct{}

func (KeepAlive) FrameType() uint16  { return wire.TypeKeepAlive }
func (KeepAlive) RawPayload() []byte { return []byte("keep-alive") }

// AcquireHandlerSlot takes a slot from slots, giving up if closer closes first.
func AcquireHandlerSlot(slots chan struct{}, closer chan struct{}) bool {
	select {
	case slots <- struct{}{}:
		return true
	case <-closer:
		return false
	}
}

func ReleaseHandlerSlot(slots chan struct{}) { <-slots }

func CompleteSendable(s wire.Sendable) {
	if cs, ok := s.(wire.Completable); ok {
		cs.Complete()
	}
}

func Drain(ch chan wire.Sendable) {
	for {
		select {
		case s := <-ch:
			CompleteSendable(s)
		default:
			return
		}
	}
}

func IsCatchUp(s wire.Sendable) bool {
	ft := s.FrameType()
	return ft == wire.TypeCatchUp || ft == wire.TypeEncryptedCatchUp
}

// Socket wraps a single live DeviceTunnel to a peer.
type Socket struct {
	sync.Mutex
	Underlying *wire.DeviceTunnel
	Alive      bool
	LastRead   time.Time
	ChunkDuty  bool
	Closer     chan struct{}
	closeOnce  sync.Once
}

func (s *Socket) Close() {
	s.closeOnce.Do(func() {
		s.Lock()
		s.Alive = false
		s.Unlock()
		if s.Closer != nil {
			close(s.Closer)
		}
		if s.Underlying != nil {
			_ = s.Underlying.Close()
		}
	})
}

// RemoteDevice tracks all live sockets, outbound queues, and handler concurrency for one remote device ID.
type RemoteDevice struct {
	sync.Mutex
	PeerID          wire.ID
	PeerSigGen      uint32
	PeerPublicKey   []byte
	Messages        chan wire.Sendable
	Chunks          chan wire.Sendable
	Sockets         []*Socket
	HandlerSlots    chan struct{}
	catchUpMutex    sync.Mutex
	catchUpInFlight bool
	uploadRescan    bool
}

func NewRemoteDevice(peerID wire.ID) *RemoteDevice {
	return &RemoteDevice{
		PeerID:       peerID,
		Messages:     make(chan wire.Sendable, 50),
		Chunks:       make(chan wire.Sendable, 10),
		Sockets:      make([]*Socket, 0),
		HandlerSlots: make(chan struct{}, MaxRunningHandlersPerDevice),
	}
}

func (rd *RemoteDevice) SigningKey() (uint32, []byte) {
	rd.Lock()
	defer rd.Unlock()
	return rd.PeerSigGen, rd.PeerPublicKey
}

func (rd *RemoteDevice) BeginCatchUp() bool {
	rd.catchUpMutex.Lock()
	defer rd.catchUpMutex.Unlock()
	if rd.catchUpInFlight {
		return false
	}
	rd.catchUpInFlight = true
	return true
}

func (rd *RemoteDevice) FinishCatchUp() {
	rd.catchUpMutex.Lock()
	rd.catchUpInFlight = false
	rd.uploadRescan = false
	rd.catchUpMutex.Unlock()
}

func (rd *RemoteDevice) BeginEncryptedUpload() bool {
	rd.catchUpMutex.Lock()
	defer rd.catchUpMutex.Unlock()
	if rd.catchUpInFlight {
		rd.uploadRescan = true
		return false
	}
	rd.catchUpInFlight = true
	rd.uploadRescan = false
	return true
}

func (rd *RemoteDevice) FinishEncryptedUpload(allowRescan bool) bool {
	rd.catchUpMutex.Lock()
	defer rd.catchUpMutex.Unlock()
	if allowRescan && rd.uploadRescan {
		rd.uploadRescan = false
		return true
	}
	rd.uploadRescan = false
	rd.catchUpInFlight = false
	return false
}

func (rd *RemoteDevice) ConnectedSockets() int {
	rd.Lock()
	defer rd.Unlock()
	count := 0
	for _, s := range rd.Sockets {
		s.Lock()
		if s.Alive && time.Since(s.LastRead) < SocketIdleTimeout {
			count++
		}
		s.Unlock()
	}
	return count
}

func (rd *RemoteDevice) PruneSockets() {
	rd.Lock()
	defer rd.Unlock()

	aliveSockets := make([]*Socket, 0, len(rd.Sockets))
	for _, s := range rd.Sockets {
		s.Lock()
		alive := s.Alive && time.Since(s.LastRead) < SocketIdleTimeout
		s.Unlock()
		if alive {
			aliveSockets = append(aliveSockets, s)
		} else {
			s.Close()
		}
	}
	rd.Sockets = aliveSockets
	for i, s := range rd.Sockets {
		s.Lock()
		s.ChunkDuty = i == 0
		s.Unlock()
	}
	if len(rd.Sockets) > ConnectionsPerDevice {
		extra := rd.Sockets[len(rd.Sockets)-1]
		rd.Sockets = rd.Sockets[:len(rd.Sockets)-1]
		extra.Close()
	}
	if len(rd.Sockets) == 0 {
		Drain(rd.Messages)
		Drain(rd.Chunks)
	}
}

func (rd *RemoteDevice) AddTunnel(tunnel *wire.DeviceTunnel) (*Socket, bool) {
	rd.Lock()
	if len(tunnel.PeerPublicKey()) > 0 {
		rd.PeerSigGen = tunnel.PeerSigGen()
		rd.PeerPublicKey = tunnel.PeerPublicKey()
	}
	wasDisconnected := true
	for _, existing := range rd.Sockets {
		existing.Lock()
		alive := existing.Alive && time.Since(existing.LastRead) < SocketIdleTimeout
		existing.Unlock()
		if alive {
			wasDisconnected = false
			break
		}
	}
	s := &Socket{
		Underlying: tunnel,
		Alive:      true,
		LastRead:   time.Now(),
		Closer:     make(chan struct{}),
	}
	rd.Sockets = append(rd.Sockets, s)
	rd.Unlock()

	rd.PruneSockets()
	return s, wasDisconnected
}

func (rd *RemoteDevice) Shutdown() {
	rd.Lock()
	sockets := append([]*Socket(nil), rd.Sockets...)
	rd.Unlock()
	for _, s := range sockets {
		s.Close()
	}
}

func (rd *RemoteDevice) Send(s wire.Sendable) {
	if rd.ConnectedSockets() == 0 {
		CompleteSendable(s)
		return
	}
	if IsCatchUp(s) {
		select {
		case rd.Messages <- s:
		default:
			CompleteSendable(s)
			log.Warn("dropping catch up from outgoing remote device channel, channel is backed up")
		}
		return
	}
	select {
	case rd.Messages <- s:
	case <-time.After(SendTimeout):
		log.Warn("dropping sendable frame from outgoing remote device channel, channel is backed up")
	}
}

func (rd *RemoteDevice) SendChunk(s wire.Sendable) {
	if rd.ConnectedSockets() == 0 {
		return
	}
	select {
	case rd.Chunks <- s:
	case <-time.After(SendChunkTimeout):
		log.Warn("dropping chunk from outgoing remote device channel, channel is backed up")
	}
}
