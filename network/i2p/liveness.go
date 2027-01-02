package i2p

import (
	"time"

	log "github.com/sirupsen/logrus"
)

// Liveness monitoring for the embedded I2P router.
//
// Unlike Arti (whose Ready flag never retracts), libi2pd continuously tests its own tunnels
// (which expire every 10 minutes), verifies LeaseSet2 publication, and tracks live NTCP2/SSU2
// router peers. DestinationReady becomes false automatically when our LeaseSet expires or our
// outbound tunnel pool empties.
//
// Watching those router signals directly avoids wasting extra tunnels on a self-dial canary
// (and avoids libi2pd's quirk where a ClientDestination cannot reliably look up its own
// LeaseSet). When the router stays unhealthy continuously for livenessUnhealthyWindow and no
// peer connection has read or connected within livenessReadWindow, we report NetworkOffline,
// cycle i2pd's transport online state to flush dead sessions and rebuild tunnels, and report
// NetworkOnline once DestinationReady returns.
//
// Durations are vars so tests can shorten them; nothing else assigns them.
var (
	livenessCheckInterval   = 15 * time.Second
	livenessUnhealthyWindow = 2 * time.Minute
	livenessReadWindow      = 60 * time.Second
	recoverPause            = 3 * time.Second
)

func (n *Network) runLiveness(stopCh <-chan struct{}) {
	n.runLivenessWith(
		ffiStatus,
		stopCh,
		func() { n.recoverRouter(stopCh) },
	)
}

func (n *Network) recoverRouter(stopCh <-chan struct{}) {
	if n.shuttingDown() {
		return
	}
	n.setOnline(false)
	log.Warn("cycling embedded I2P transport online state to recover connectivity")
	ffiSetOnline(false)
	if !sleepUnless(recoverPause, stopCh) {
		return
	}
	ffiSetOnline(true)
	if !n.waitUntilReady(stopCh) {
		return
	}
	n.setOnline(true)
}

func statsHealthy(st Stats) bool {
	return st.RouterRunning && st.DestinationReady && st.ActivePeers > 0 && st.InboundTunnels > 0 && st.OutboundTunnels > 0
}

func (n *Network) runLivenessWith(
	statusFn func() Stats,
	stopCh <-chan struct{},
	recoverFn func(),
) {
	ticker := time.NewTicker(livenessCheckInterval)
	defer ticker.Stop()

	var unhealthySince time.Time

	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
		}

		if n.shuttingDown() {
			return
		}

		st := statusFn()
		if statsHealthy(st) {
			unhealthySince = time.Time{}
			continue
		}

		if n.peersRecentlyActive() {
			unhealthySince = time.Time{}
			log.WithFields(log.Fields{
				"dest_ready":  st.DestinationReady,
				"peers":       st.ActivePeers,
				"in_tunnels":  st.InboundTunnels,
				"out_tunnels": st.OutboundTunnels,
			}).Debug("i2p router status degraded, but peers are still active; deferring recovery")
			continue
		}

		if unhealthySince.IsZero() {
			unhealthySince = time.Now()
			continue
		}

		if time.Since(unhealthySince) < livenessUnhealthyWindow {
			continue
		}

		log.WithFields(log.Fields{
			"dest_ready":  st.DestinationReady,
			"peers":       st.ActivePeers,
			"in_tunnels":  st.InboundTunnels,
			"out_tunnels": st.OutboundTunnels,
			"unhealthy":   time.Since(unhealthySince).Round(time.Second).String(),
		}).Warn("embedded I2P router appears offline and no peer has spoken recently; recovering connectivity")
		unhealthySince = time.Time{}
		recoverFn()
	}
}

func (n *Network) peersRecentlyActive() bool {
	now := time.Now().UnixNano()
	lastRead := n.lastPeerRead.Load()
	if lastRead > 0 && time.Duration(now-lastRead) < livenessReadWindow {
		return true
	}
	lastAccept := n.lastInboundAccept.Load()
	if lastAccept > 0 && time.Duration(now-lastAccept) < livenessReadWindow {
		return true
	}
	return false
}

func sleepUnless(d time.Duration, stopCh <-chan struct{}) bool {
	if d <= 0 {
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-stopCh:
		return false
	}
}
