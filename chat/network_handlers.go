package chat

import (
	"time"

	log "github.com/sirupsen/logrus"
)

func (b *Bounce) NetworkOnline() bool {
	return b.lifecycle.networkIsOnline.Load()
}

func (b *Bounce) isNetworkOnline(networkName string) bool {
	b.lifecycle.networkStatusMutex.RLock()
	tracked := len(b.lifecycle.onlineNetworks) > 0
	online := b.lifecycle.onlineNetworks[networkName]
	b.lifecycle.networkStatusMutex.RUnlock()
	if !tracked {
		return b.lifecycle.networkIsOnline.Load()
	}
	return online
}

func (b *Bounce) anyNetworkOnlineLocked() bool {
	for _, online := range b.lifecycle.onlineNetworks {
		if online {
			return true
		}
	}
	return false
}

func (b *Bounce) networkCallbacksFor(netProvider Network) NetworkCallbacks {
	return NetworkCallbacks{
		NetworkOnline:  func() { b.networkOnlineFor(netProvider) },
		NetworkOffline: func() { b.networkOfflineFor(netProvider) },
	}
}

func (b *Bounce) networkOnline() {
	if b.network != nil {
		b.networkOnlineFor(b.network)
		return
	}
	b.lifecycle.networkIsOnline.Store(true)
}

func (b *Bounce) networkOffline() {
	if b.network != nil {
		b.networkOfflineFor(b.network)
		return
	}
	b.clearAllNetworkConnections()
}

func (b *Bounce) networkOnlineFor(netProvider Network) {
	name := netProvider.Name()

	b.lifecycle.networkStatusMutex.Lock()
	if b.lifecycle.onlineNetworks == nil {
		b.lifecycle.onlineNetworks = make(map[string]bool)
	}
	if b.lifecycle.acceptLoopStarted == nil {
		b.lifecycle.acceptLoopStarted = make(map[string]bool)
	}
	wasAnyOnline := b.anyNetworkOnlineLocked()
	b.lifecycle.onlineNetworks[name] = true
	startAccept := !b.lifecycle.acceptLoopStarted[name]
	if startAccept {
		b.lifecycle.acceptLoopStarted[name] = true
	}
	b.lifecycle.networkStatusMutex.Unlock()

	b.lifecycle.networkIsOnline.Store(true)

	// acceptConnections is deliberately not a tracked background task: it blocks in
	// network.Accept, which cannot be interrupted, so joining it would stall Shutdown.
	// It returns via its own shutdownStarted checks instead.
	if startAccept {
		go b.acceptConnections(netProvider)
	}

	// CompareAndSwap rather than test-and-set: multiple networks call this back on their
	// own goroutines and may do so more than once; we only want one peer/prune loop.
	if b.lifecycle.networkHasBeenOnline.CompareAndSwap(false, true) {
		if !b.encrypted {
			b.background(b.peer)
		} else {
			b.background(b.keepRemoteDevicesPruned)
		}
	}

	// A network just came online, so clear failed-dial cooldowns to allow immediate dialing over it.
	b.devicePool.lastDialMutex.Lock()
	b.devicePool.lastFailedDial = make(map[ID]time.Time)
	b.devicePool.lastDialMutex.Unlock()

	if !b.encrypted {
		b.auditPeers()
		if !wasAnyOnline {
			b.emit(NetworkOnline{})
		}
	}
}

func (b *Bounce) networkOfflineFor(netProvider Network) {
	name := netProvider.Name()

	b.lifecycle.networkStatusMutex.Lock()
	if b.lifecycle.onlineNetworks == nil {
		b.lifecycle.onlineNetworks = make(map[string]bool)
	}
	b.lifecycle.onlineNetworks[name] = false
	stillOnline := b.anyNetworkOnlineLocked()
	b.lifecycle.networkStatusMutex.Unlock()

	if !stillOnline {
		b.clearAllNetworkConnections()
		return
	}

	// At least one other network provider is still online: tear down only sockets that used
	// the offline network, reset dial cooldowns, and trigger an audit to fail over onto the
	// surviving network(s) without emitting a global NetworkOffline event.
	b.devicePool.lastDialMutex.Lock()
	b.devicePool.lastDial = make(map[ID]time.Time)
	b.devicePool.lastFailedDial = make(map[ID]time.Time)
	b.devicePool.lastDialMutex.Unlock()

	b.devicePool.deviceMutex.Lock()
	devices := make([]*remoteDevice, 0, len(b.devicePool.devices))
	for _, rd := range b.devicePool.devices {
		devices = append(devices, rd)
	}
	b.devicePool.deviceMutex.Unlock()

	for _, rd := range devices {
		rd.closeSocketsForNetwork(name)
	}

	if !b.encrypted {
		b.auditPeers()
	}
}

func (b *Bounce) clearAllNetworkConnections() {
	b.lifecycle.networkIsOnline.Store(false)

	// No network is online any more, so every remote device entry is stale. They are cleared
	// now, along with the dial cooldowns, so that the audit run by the online report that
	// follows a recovery dials into a pool that survives rather than one about to be thrown away.
	b.devicePool.lastDialMutex.Lock()
	b.devicePool.lastDial = make(map[ID]time.Time)
	b.devicePool.lastFailedDial = make(map[ID]time.Time)
	b.devicePool.lastDialMutex.Unlock()
	b.devicePool.closePendingHandshakes()
	b.devicePool.deviceMutex.Lock()
	oldDevices := b.devicePool.devices
	b.devicePool.devices = make(map[ID]*remoteDevice)
	b.devicePool.deviceMutex.Unlock()
	for _, rd := range oldDevices {
		rd.shutdown()
	}

	if !b.encrypted {
		b.emit(NetworkOffline{})
	}
}

func (b *Bounce) acceptConnections(netProvider Network) {
	defer func() {
		if r := recover(); r != nil {
			errString := "recovered a panic while accepting a connection, this can occur when the network returns a non-fatal Accept error but the next attempt causes a panic in the network provider"
			if b.lifecycle.shutdownStarted.Load() || b.lifecycle.networkStopped.Load() {
				log.Error(errString)
			} else {
				log.Fatal(errString)
			}
		}
	}()
	for {
		conn, err, fatal := netProvider.Accept()
		if err != nil {
			if fatal {
				if b.lifecycle.shutdownStarted.Load() || b.lifecycle.networkStopped.Load() {
					return
				} else {
					log.WithFields(log.Fields{
						"error":   err.Error(),
						"network": netProvider.Name(),
					}).Fatal("fatal error accepting connection")
				}
			} else {
				log.WithFields(log.Fields{
					"error":   err.Error(),
					"network": netProvider.Name(),
				}).Debug("error accepting connection")
			}
		} else {
			log.WithFields(log.Fields{
				"peer":    conn.RemoteAddr().String(),
				"network": netProvider.Name(),
			}).Debug("accepted connection")
		}
		if conn == nil {
			if err != nil {
				log.WithFields(log.Fields{
					"error":   err.Error(),
					"fatal":   fatal,
					"network": netProvider.Name(),
				}).Error("accepted nil connection")
			}
		} else if !b.isNetworkOnline(netProvider.Name()) || b.lifecycle.shutdownStarted.Load() || b.lifecycle.networkStopped.Load() {
			conn.Close()
		} else if !b.background(func() { _, _ = b.insertConnectionIntoDevicePool(conn, handshakeRoleAccepter, NilID) }) {
			conn.Close()
		}
	}
}
