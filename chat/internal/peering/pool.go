package peering

import (
	"math/rand/v2"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
)

const (
	PoolTypeUser  = 0
	PoolTypeGroup = 1

	ConnectionsPerThread  = 4
	StartupDialsPerThread = 50
	DialCooldown          = 30 * time.Second
	FailedDialCooldown    = 30 * time.Minute
	AuditFrequency        = 60 * time.Second
	PruneFrequency        = 15 * time.Second
)

// Pool tracks connected remote devices, per-user/per-group connection pools, dial cooldowns,
// online status caches, pending handshakes, and revoked devices.
type Pool struct {
	Auditing           sync.Mutex
	PoolMutex          sync.Mutex
	DeviceMutex        sync.Mutex
	OnlineMutex        sync.Mutex
	Devices            map[wire.ID]*RemoteDevice
	GroupPools         map[wire.ID][]*RemoteDevice
	UserPools          map[wire.ID][]*RemoteDevice
	UserOnlineStatus   map[wire.ID]bool
	DeviceOnlineStatus map[wire.ID]bool
	LastDialMutex      sync.Mutex
	LastDial           map[wire.ID]time.Time
	LastFailedDial     map[wire.ID]time.Time
	RevokedDevices     map[wire.ID]bool
	RevokedMutex       sync.Mutex
	pendingMutex       sync.Mutex
	pendingHandshakes  map[net.Conn]struct{}
}

func NewPool() *Pool {
	return &Pool{
		Devices:            make(map[wire.ID]*RemoteDevice),
		GroupPools:         make(map[wire.ID][]*RemoteDevice),
		UserPools:          make(map[wire.ID][]*RemoteDevice),
		UserOnlineStatus:   make(map[wire.ID]bool),
		DeviceOnlineStatus: make(map[wire.ID]bool),
		LastDial:           make(map[wire.ID]time.Time),
		LastFailedDial:     make(map[wire.ID]time.Time),
		RevokedDevices:     make(map[wire.ID]bool),
		pendingHandshakes:  make(map[net.Conn]struct{}),
	}
}

func (p *Pool) GetOrCreate(peerID wire.ID) *RemoteDevice {
	p.DeviceMutex.Lock()
	defer p.DeviceMutex.Unlock()
	rd, ok := p.Devices[peerID]
	if !ok {
		rd = NewRemoteDevice(peerID)
		p.Devices[peerID] = rd
	}
	return rd
}

func (p *Pool) TrackPendingHandshake(conn net.Conn) {
	p.pendingMutex.Lock()
	if p.pendingHandshakes == nil {
		p.pendingHandshakes = make(map[net.Conn]struct{})
	}
	p.pendingHandshakes[conn] = struct{}{}
	p.pendingMutex.Unlock()
}

func (p *Pool) UntrackPendingHandshake(conn net.Conn) {
	p.pendingMutex.Lock()
	delete(p.pendingHandshakes, conn)
	p.pendingMutex.Unlock()
}

func (p *Pool) PendingHandshakeCount() int {
	p.pendingMutex.Lock()
	n := len(p.pendingHandshakes)
	p.pendingMutex.Unlock()
	return n
}

func (p *Pool) ClosePendingHandshakes() {
	p.pendingMutex.Lock()
	pending := make([]net.Conn, 0, len(p.pendingHandshakes))
	for conn := range p.pendingHandshakes {
		pending = append(pending, conn)
	}
	p.pendingHandshakes = make(map[net.Conn]struct{})
	p.pendingMutex.Unlock()
	for _, conn := range pending {
		_ = conn.Close()
	}
}

func (p *Pool) IsRevoked(deviceID wire.ID) bool {
	p.RevokedMutex.Lock()
	defer p.RevokedMutex.Unlock()
	return p.RevokedDevices[deviceID]
}

func (p *Pool) poolMap(poolType int) map[wire.ID][]*RemoteDevice {
	switch poolType {
	case PoolTypeUser:
		return p.UserPools
	case PoolTypeGroup:
		return p.GroupPools
	default:
		log.WithField("pool_type", poolType).Fatal("unknown pool type")
		return nil
	}
}

func (p *Pool) InsertIntoPool(deviceID wire.ID, poolType int, id wire.ID) {
	p.PoolMutex.Lock()
	defer p.PoolMutex.Unlock()
	rd := p.GetOrCreate(deviceID)
	m := p.poolMap(poolType)
	if !slices.Contains(m[id], rd) {
		m[id] = append(m[id], rd)
	}
}

// PrunePoolLocked removes disconnected devices from a pool. Caller must hold PoolMutex.
func (p *Pool) PrunePoolLocked(poolType int, id wire.ID) []*RemoteDevice {
	m := p.poolMap(poolType)
	alive := make([]*RemoteDevice, 0, len(m[id]))
	for _, rd := range m[id] {
		if rd.ConnectedSockets() > 0 {
			alive = append(alive, rd)
		}
	}
	m[id] = alive
	return alive
}

func (p *Pool) UpdateLastDial(deviceID wire.ID) {
	p.LastDialMutex.Lock()
	p.LastDial[deviceID] = time.Now()
	p.LastDialMutex.Unlock()
}

func (p *Pool) UpdateLastFailedDial(deviceID wire.ID) {
	p.LastDialMutex.Lock()
	p.LastFailedDial[deviceID] = time.Now()
	p.LastDialMutex.Unlock()
}

func (p *Pool) ClearDialCooldown(deviceID wire.ID) {
	p.LastDialMutex.Lock()
	delete(p.LastDial, deviceID)
	delete(p.LastFailedDial, deviceID)
	p.LastDialMutex.Unlock()
}

func (p *Pool) ShouldCooldownDial(deviceID wire.ID) bool {
	p.LastDialMutex.Lock()
	lastDial := p.LastDial[deviceID]
	lastFailed := p.LastFailedDial[deviceID]
	p.LastDialMutex.Unlock()
	now := time.Now()
	return !(now.After(lastDial.Add(DialCooldown)) && now.After(lastFailed.Add(FailedDialCooldown)))
}

func ChooseN[T any](set []T, n int) []T {
	if n <= 0 {
		return []T{}
	}
	if len(set) < n {
		return set
	}
	order := rand.Perm(len(set))
	results := make([]T, n)
	for i, pick := range order[:n] {
		results[i] = set[pick]
	}
	return results
}
