package chat

import (
	"time"

	log "github.com/sirupsen/logrus"
)

func (b *Bounce) NetworkOnline() bool {
	return b.lifecycle.networkIsOnline.Load()
}

func (b *Bounce) networkOnline() {
	b.lifecycle.networkIsOnline.Store(true)
	// CompareAndSwap rather than test-and-set: the network calls this back on its
	// own goroutine and may do so more than once, and two callbacks that both pass
	// a plain check would each start a second accept loop and peer loop.
	if b.lifecycle.networkHasBeenOnline.CompareAndSwap(false, true) {
		// acceptConnections is deliberately not a tracked background task: it blocks in
		// network.Accept, which cannot be interrupted, so joining it would stall Shutdown.
		// It returns via its own shutdownStarted checks instead.
		for _, netProvider := range b.localNetworks() {
			go b.acceptConnections(netProvider)
		}
		if !b.encrypted {
			b.background(b.peer)
		} else {
			b.background(b.keepRemoteDevicesPruned)
		}
	}
	if !b.encrypted {
		b.auditPeers()
		b.emit(NetworkOnline{})
	}
}

func (b *Bounce) networkOffline() {
	b.lifecycle.networkIsOnline.Store(false)

	// The network only says this once nothing can be read any more, so every remote device entry is stale.  They
	// are cleared now, along with the dial cooldowns, so that the audit run by the online report that follows a
	// recovery dials into a pool that survives rather than one about to be thrown away.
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
						"error": err.Error(),
					}).Fatal("fatal error accepting connection")
				}
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Debug("error accepting connection")
			}
		} else {
			log.WithFields(log.Fields{
				"peer":    conn.RemoteAddr().String(),
				"network": netProvider.Name(),
			}).Debug("accepted connection")
		}
		if conn == nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"fatal": fatal,
			}).Error("accepted nil connection")
		} else if !b.lifecycle.networkIsOnline.Load() || b.lifecycle.shutdownStarted.Load() || b.lifecycle.networkStopped.Load() {
			conn.Close()
		} else if !b.background(func() { _, _ = b.insertConnectionIntoDevicePool(conn, handshakeRoleAccepter, NilID) }) {
			conn.Close()
		}
	}
}
