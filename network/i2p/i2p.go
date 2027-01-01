package i2p

import (
	"errors"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bounce-chat/bounce/chat"
	log "github.com/sirupsen/logrus"
)

// Package-level mutexes guarding process-wide libi2pd singleton ownership and online state transitions.
var (
	routerStateMutex sync.Mutex
	activeRouter     *Network
	onlineStateMutex sync.Mutex
)

const (
	defaultTunnelLength   = 3
	defaultTunnelQuantity = 3
	acceptQueueDepth      = 64
	acceptPollInterval    = 500 * time.Millisecond
	logPollInterval       = 500 * time.Millisecond
)

var (
	dialTimeout            = 90 * time.Second
	readyPollInterval      = time.Second
	progressLogInterval    = 15 * time.Second
	relayBandwidthKBps     = 128
	relayShareRatio        = 80
	relayMaxTransitTunnels = uint32(500)
	i2pAddressPattern      = regexp.MustCompile(`\b[a-z2-7]{52}\b`)
	errNetworkStopped      = errors.New("i2p network is stopped")
	errNetworkOffline      = errors.New("i2p network is offline")
	errRouterAlreadyActive = errors.New("another embedded i2pd router is already running in this process")
)

// Stats captures a point-in-time snapshot of the embedded i2pd router's state and bandwidth counters.
type Stats struct {
	RouterRunning             bool
	DestinationReady          bool
	NetworkStatus             int
	KnownRouters              uint32
	ActivePeers               uint32
	InboundTunnels            uint32
	OutboundTunnels           uint32
	TunnelCreationSuccessRate int
	TotalReceivedBytes        uint64
	TotalSentBytes            uint64
	InBandwidthBps            uint32
	OutBandwidthBps           uint32
}

// Network implements chat.Network over an embedded client-only i2pd router (C++ FFI, zero local listeners).
type Network struct {
	// DeferStart holds back booting the embedded i2pd router until Activate() is called.
	// Used on mobile background polls where Tor alone handles short sync windows without
	// spending battery and data warming up I2P tunnels unless the user opens the app.
	DeferStart bool

	// Optional tunnel tuning (0 uses Bounce defaults: 3 hops, 3 tunnels).
	InboundLength    int
	OutboundLength   int
	InboundQuantity  int
	OutboundQuantity int
	EnableIPv6       bool
	LogLevel         string

	routerDirectory string
	keyDirectory    string
	callbacks       chat.NetworkCallbacks
	identity        *Identity
	address         string

	online        bool
	shutdown      bool
	shutdownMutex sync.Mutex

	sessionMutex sync.RWMutex
	ready        chan struct{}
	accepted     chan *i2pConn
	routerUp     bool

	stopped     chan struct{}
	stoppedOnce sync.Once
	activateCh  chan struct{}
	activateMu  sync.Mutex
	activated   bool
	wg          sync.WaitGroup

	lastPeerRead      atomic.Int64
	lastInboundAccept atomic.Int64
	relay             atomic.Bool
}

var _ chat.Network = (*Network)(nil)

func (n *Network) stopChannel() chan struct{} {
	n.shutdownMutex.Lock()
	defer n.shutdownMutex.Unlock()
	if n.stopped == nil {
		n.stopped = make(chan struct{})
	}
	return n.stopped
}

func (n *Network) shuttingDown() bool {
	n.shutdownMutex.Lock()
	defer n.shutdownMutex.Unlock()
	return n.shutdown
}

func (n *Network) ensureChannels() (chan struct{}, chan *i2pConn) {
	n.sessionMutex.Lock()
	defer n.sessionMutex.Unlock()
	if n.ready == nil {
		n.ready = make(chan struct{})
	}
	if n.accepted == nil {
		n.accepted = make(chan *i2pConn, acceptQueueDepth)
	}
	return n.ready, n.accepted
}

func (n *Network) Load(configDirectory string, key []byte) {
	n.routerDirectory = configDirectory + "/i2p/router"
	n.keyDirectory = configDirectory + "/i2p/keys"

	if err := os.MkdirAll(n.routerDirectory, 0700); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating i2p router directory")
	}
	if err := os.MkdirAll(n.keyDirectory, 0700); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating i2p key directory")
	}

	id := loadOrGenerateIdentity(n.keyDirectory, key)
	n.identity = id
	n.address = id.Address
}

func (n *Network) Rekey(configDirectory string, previousKey []byte, key []byte) error {
	return rekeyPrivateKey(configDirectory, previousKey, key)
}

func (n *Network) Name() string {
	return networkNameI2P
}

func (n *Network) ValidAddress(address string) bool {
	return IsValidAddress(address)
}

func (n *Network) AddressPattern() *regexp.Regexp {
	return i2pAddressPattern
}

func (n *Network) Address() string {
	if n.address != "" {
		return n.address
	}
	if n.identity != nil {
		return n.identity.Address
	}
	return ""
}

func (n *Network) Sign(data []byte) []byte {
	if n.identity == nil {
		log.Error("cannot sign with unloaded I2P identity")
		return nil
	}
	return n.identity.Sign(data)
}

func (n *Network) VerifySignature(address string, data []byte, signature []byte) bool {
	return VerifyDestinationSignature(address, data, signature)
}

// Relay enables I2P transit tunnel participation (non-floodfill) capped at relayBandwidthKBps.
// Must be called before Start.
func (n *Network) Relay() {
	n.relay.Store(true)
}

// Stats returns the current embedded i2pd router status and cumulative transport bandwidth counters.
func (n *Network) Stats() Stats {
	n.sessionMutex.RLock()
	up := n.routerUp
	n.sessionMutex.RUnlock()
	if !up {
		return Stats{}
	}
	return ffiStatus()
}

func (n *Network) activateChannel() chan struct{} {
	n.activateMu.Lock()
	defer n.activateMu.Unlock()
	if n.activateCh == nil {
		n.activateCh = make(chan struct{})
		if n.activated {
			close(n.activateCh)
		}
	}
	return n.activateCh
}

// Activate ends DeferStart mode and allows Start() to boot the embedded I2P router.
// Safe to call before Start, after Start, or more than once.
func (n *Network) Activate() {
	n.activateMu.Lock()
	if !n.activated {
		n.activated = true
		if n.activateCh != nil {
			close(n.activateCh)
		}
	}
	n.activateMu.Unlock()
}

func (n *Network) Start(callbacks chat.NetworkCallbacks) {
	n.callbacks = callbacks
	ready, accepted := n.ensureChannels()
	stopCh := n.stopChannel()

	if n.shuttingDown() {
		return
	}
	if n.DeferStart {
		log.Info("i2p router startup deferred until activated")
		select {
		case <-n.activateChannel():
		case <-stopCh:
			return
		}
	}
	if n.identity == nil {
		log.Fatal("i2p.Network.Start called before Load")
	}

	certsDir, err := ensureReseedCerts(n.routerDirectory)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to unpack embedded I2P reseed certificates")
		<-stopCh
		return
	}

	routerStateMutex.Lock()
	if activeRouter != nil {
		routerStateMutex.Unlock()
		log.WithFields(log.Fields{
			"error": errRouterAlreadyActive.Error(),
		}).Error("cannot start embedded i2pd router")
		<-stopCh
		return
	}
	activeRouter = n
	routerStateMutex.Unlock()

	logLevel := n.LogLevel
	if logLevel == "" {
		if os.Getenv("DEBUG") == "true" {
			logLevel = "info"
		} else {
			logLevel = "warn"
		}
	}

	inLen := n.InboundLength
	if inLen <= 0 {
		inLen = defaultTunnelLength
	}
	outLen := n.OutboundLength
	if outLen <= 0 {
		outLen = defaultTunnelLength
	}
	inQty := n.InboundQuantity
	if inQty <= 0 {
		inQty = defaultTunnelQuantity
	}
	outQty := n.OutboundQuantity
	if outQty <= 0 {
		outQty = defaultTunnelQuantity
	}

	enableRelay := n.relay.Load()
	if enableRelay {
		log.WithFields(log.Fields{
			"version":        ProviderVersion(),
			"address":        n.Address(),
			"bandwidth_kbps": relayBandwidthKBps,
			"share_ratio":    relayShareRatio,
		}).Info("starting embedded I2P router with relay enabled")
	} else {
		log.WithFields(log.Fields{
			"version": ProviderVersion(),
			"address": n.Address(),
		}).Info("starting embedded I2P router")
	}

	err = ffiStart(ffiConfig{
		DataDir:            n.routerDirectory,
		CertsDir:           certsDir,
		PrivateKeys:        n.identity.PrivateKeys,
		LocalPort:          0,
		InboundLength:      inLen,
		OutboundLength:     outLen,
		InboundQuantity:    inQty,
		OutboundQuantity:   outQty,
		EnableIPv4:         true,
		EnableIPv6:         n.EnableIPv6,
		EnableRelay:        enableRelay,
		RelayBandwidthKBps: relayBandwidthKBps,
		RelayShareRatio:    relayShareRatio,
		MaxTransitTunnels:  relayMaxTransitTunnels,
		LogLevel:           logLevel,
	})
	if err != nil {
		routerStateMutex.Lock()
		if activeRouter == n {
			activeRouter = nil
		}
		routerStateMutex.Unlock()
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to start embedded I2P router")
		<-stopCh
		return
	}

	n.sessionMutex.Lock()
	n.routerUp = true
	n.sessionMutex.Unlock()

	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.pumpLogs(stopCh)
	}()

	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.runAcceptPump(n.Address(), accepted, stopCh)
	}()

	// Wait until the local I2P destination builds its inbound/outbound tunnel pools and LeaseSet2.
	if !n.waitUntilReady(stopCh) {
		return
	}

	// Open the readiness gate and announce online connectivity.
	n.sessionMutex.Lock()
	if !n.shuttingDown() {
		select {
		case <-ready:
		default:
			close(ready)
		}
	}
	n.sessionMutex.Unlock()

	n.setOnline(true)

	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.runLiveness(stopCh)
	}()

	<-stopCh
}

func (n *Network) waitUntilReady(stopCh <-chan struct{}) bool {
	started := time.Now()
	pollTicker := time.NewTicker(readyPollInterval)
	defer pollTicker.Stop()
	progressTicker := time.NewTicker(progressLogInterval)
	defer progressTicker.Stop()

	for {
		st := ffiStatus()
		if st.DestinationReady {
			log.WithFields(log.Fields{
				"elapsed":       time.Since(started).Round(time.Second).String(),
				"known_routers": st.KnownRouters,
				"active_peers":  st.ActivePeers,
				"in_tunnels":    st.InboundTunnels,
				"out_tunnels":   st.OutboundTunnels,
				"tcsr":          st.TunnelCreationSuccessRate,
			}).Info("connected to the I2P network")
			return true
		}

		select {
		case <-stopCh:
			return false
		case <-progressTicker.C:
			log.WithFields(log.Fields{
				"elapsed":       time.Since(started).Round(time.Second).String(),
				"known_routers": st.KnownRouters,
				"active_peers":  st.ActivePeers,
				"in_tunnels":    st.InboundTunnels,
				"out_tunnels":   st.OutboundTunnels,
				"tcsr":          st.TunnelCreationSuccessRate,
				"rx_bytes":      st.TotalReceivedBytes,
				"tx_bytes":      st.TotalSentBytes,
			}).Info("bootstrapping i2p: still working")
		case <-pollTicker.C:
		}
	}
}

func (n *Network) pumpLogs(stopCh <-chan struct{}) {
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		line, ok := ffiPopLog(logPollInterval)
		if !ok {
			return
		}
		if line == "" {
			continue
		}
		entry := log.WithField("network", "i2p")
		switch {
		case strings.Contains(line, "/critical"):
			entry.Error(line)
		case strings.Contains(line, "/error") && strings.Contains(line, "Reseed:"):
			entry.Warn(line)
		default:
			// Routine libi2pd warnings and transient per-peer/per-tunnel errors are normal overlay
			// chatter; Bounce's own liveness and startup logs surface real connectivity problems.
			entry.Debug(line)
		}
	}
}

func (n *Network) runAcceptPump(localAddr string, accepted chan *i2pConn, stopCh <-chan struct{}) {
	defer close(accepted)
	for {
		select {
		case <-stopCh:
			return
		default:
		}

		stream, err := ffiAccept(acceptPollInterval)
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				continue
			}
			if errors.Is(err, errStreamClosed) || n.shuttingDown() {
				return
			}
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Debug("error accepting i2p stream")
			continue
		}

		remote := stream.RemoteB32()
		if remote == localAddr {
			stream.Close()
			stream.Free()
			continue
		}

		n.lastInboundAccept.Store(time.Now().UnixNano())
		conn := newI2PConn(stream, localAddr, remote, &n.lastPeerRead)
		select {
		case accepted <- conn:
		case <-stopCh:
			conn.Close()
			return
		}
	}
}

func (n *Network) setOnline(online bool) {
	onlineStateMutex.Lock()
	defer onlineStateMutex.Unlock()

	if online == n.online {
		return
	}
	n.online = online
	if online {
		if n.callbacks.NetworkOnline != nil {
			n.callbacks.NetworkOnline(n.Name())
		}
	} else {
		if n.callbacks.NetworkOffline != nil {
			n.callbacks.NetworkOffline(n.Name())
		}
	}
}

func (n *Network) isOnline() bool {
	onlineStateMutex.Lock()
	defer onlineStateMutex.Unlock()
	return n.online
}

func (n *Network) Accept() (net.Conn, error, bool) {
	ready, accepted := n.ensureChannels()
	stopCh := n.stopChannel()

	select {
	case <-ready:
	case <-stopCh:
		return nil, errNetworkStopped, true
	}

	select {
	case conn, ok := <-accepted:
		if ok {
			return conn, nil, false
		}
		if n.shuttingDown() {
			return nil, errNetworkStopped, true
		}
		return nil, errNetworkOffline, false
	case <-stopCh:
		return nil, errNetworkStopped, true
	}
}

func (n *Network) Dial(address string) (net.Conn, error) {
	if !IsValidAddress(address) {
		return nil, errInvalidAddress
	}
	if n.shuttingDown() {
		return nil, errNetworkStopped
	}
	if !n.isOnline() {
		return nil, errNetworkOffline
	}
	n.sessionMutex.RLock()
	up := n.routerUp
	n.sessionMutex.RUnlock()
	if !up {
		return nil, errNetworkOffline
	}

	stream, err := ffiDial(address, 0, dialTimeout)
	if err != nil {
		return nil, err
	}
	return newI2PConn(stream, n.Address(), address, &n.lastPeerRead), nil
}

func (n *Network) Shutdown() {
	n.shutdownMutex.Lock()
	if n.shutdown {
		n.shutdownMutex.Unlock()
		return
	}
	n.shutdown = true
	n.shutdownMutex.Unlock()

	stopCh := n.stopChannel()
	n.stoppedOnce.Do(func() { close(stopCh) })

	n.sessionMutex.Lock()
	wasUp := n.routerUp
	n.routerUp = false
	accepted := n.accepted
	n.sessionMutex.Unlock()

	if wasUp {
		log.Info("shutting down embedded I2P router")
		ffiStop()
		n.wg.Wait()

		routerStateMutex.Lock()
		if activeRouter == n {
			activeRouter = nil
		}
		routerStateMutex.Unlock()
		log.Info("embedded I2P router stopped")
	}

	if accepted != nil {
		for {
			select {
			case conn, ok := <-accepted:
				if !ok {
					return
				}
				if conn != nil {
					conn.Close()
				}
			default:
				return
			}
		}
	}
}
