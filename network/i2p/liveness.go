package i2p

import (
	"errors"
	"net"
	"time"

	log "github.com/sirupsen/logrus"
)

// Liveness monitoring for the embedded I2P destination.
//
// Once our local destination reports ready, we wait canaryDelay for our LeaseSet2 to propagate
// across floodfills, then dial our own .b32 address and keep a low-bandwidth self-connection open.
// If the canary cannot be re-established within canaryRedialWindow and no peer connection has read
// or connected recently, we report NetworkOffline, cycle i2pd's transport online state to drop
// stale sessions and rebuild tunnels, and report NetworkOnline once the destination is ready again.
var (
	canaryDelay             = 3 * time.Minute
	canaryKeepAliveInterval = 15 * time.Second
	canaryReadWindow        = 60 * time.Second
	canaryRedialWindow      = 5 * time.Minute
	canaryRedialPause       = 30 * time.Second
	canaryDialTimeout       = 60 * time.Second
	recoverPause            = 3 * time.Second
)

const canaryByte = byte(0x42)

var errCanaryNotAccepted = errors.New("i2p listener never accepted canary connection")

type canaryEnds struct {
	dialled  net.Conn
	accepted net.Conn
}

func (n *Network) runLiveness(canaryCh <-chan *i2pConn, stopCh <-chan struct{}) {
	n.runLivenessWith(
		func() (net.Conn, error) { return n.dialSelf() },
		canaryCh,
		stopCh,
		func() { n.recoverRouter(stopCh) },
	)
}

func (n *Network) dialSelf() (net.Conn, error) {
	if n.shuttingDown() {
		return nil, errNetworkStopped
	}
	stream, err := ffiDial(n.Address(), 0, canaryDialTimeout)
	if err != nil {
		return nil, err
	}
	return newI2PConn(stream, n.Address(), n.Address(), nil), nil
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

func (n *Network) runLivenessWith(
	dial func() (net.Conn, error),
	accepted <-chan *i2pConn,
	stopCh <-chan struct{},
	recoverFn func(),
) {
	if !sleepUnless(canaryDelay, stopCh) {
		return
	}

	for {
		ends, stopped := n.establishCanary(dial, accepted, stopCh)
		if stopped {
			return
		}
		if ends == nil {
			if n.shuttingDown() {
				return
			}
			if n.peersRecentlyActive() {
				log.Warn("i2p self-canary failed, but peers are still active; not recovering")
				if !sleepUnless(canaryRedialPause, stopCh) {
					return
				}
				continue
			}
			log.Warn("i2p self-canary failed and no peer has spoken recently; recovering I2P connectivity")
			recoverFn()
			if !sleepUnless(canaryDelay, stopCh) {
				return
			}
			continue
		}

		log.Info("connected to our own I2P destination, I2P is reachable")
		if holdCanary(ends, stopCh) {
			return
		}
		log.Debug("i2p canary connection dropped, re-establishing")
	}
}

func (n *Network) peersRecentlyActive() bool {
	now := time.Now().UnixNano()
	lastRead := n.lastPeerRead.Load()
	if lastRead > 0 && time.Duration(now-lastRead) < canaryReadWindow {
		return true
	}
	lastAccept := n.lastInboundAccept.Load()
	if lastAccept > 0 && time.Duration(now-lastAccept) < canaryReadWindow {
		return true
	}
	return false
}

func (n *Network) establishCanary(
	dial func() (net.Conn, error),
	accepted <-chan *i2pConn,
	stopCh <-chan struct{},
) (*canaryEnds, bool) {
	deadline := time.Now().Add(canaryRedialWindow)
	for {
		// Drain any stale accepted self-connection before dialling.
		for {
			select {
			case stale := <-accepted:
				if stale != nil {
					stale.Close()
				}
			default:
				goto drained
			}
		}
	drained:
		dialled, err := dial()
		if err == nil {
			// Write a canary byte immediately so the accepting side receives a packet even on lazy SYN.
			_ = dialled.SetWriteDeadline(time.Now().Add(canaryDialTimeout))
			_, werr := dialled.Write([]byte{canaryByte})
			_ = dialled.SetWriteDeadline(time.Time{})
			if werr == nil {
				timer := time.NewTimer(canaryDialTimeout)
				select {
				case acc := <-accepted:
					timer.Stop()
					if acc != nil {
						// Consume the initial probe byte.
						buf := make([]byte, 1)
						_ = acc.SetReadDeadline(time.Now().Add(canaryReadWindow))
						_, rerr := acc.Read(buf)
						_ = acc.SetReadDeadline(time.Time{})
						if rerr == nil {
							return &canaryEnds{dialled: dialled, accepted: acc}, false
						}
						acc.Close()
					}
					dialled.Close()
				case <-timer.C:
					dialled.Close()
					log.WithField("error", errCanaryNotAccepted.Error()).Debug("i2p canary dial was not accepted")
				case <-stopCh:
					timer.Stop()
					dialled.Close()
					return nil, true
				}
			} else {
				dialled.Close()
			}
		} else {
			log.WithField("error", err.Error()).Debug("i2p canary dial failed")
		}

		if time.Now().After(deadline) {
			return nil, false
		}
		if !sleepUnless(canaryRedialPause, stopCh) {
			return nil, true
		}
	}
}

// holdCanary keeps an established canary connection alive until it fails (returns false)
// or stopCh closes (returns true).
func holdCanary(ends *canaryEnds, stopCh <-chan struct{}) bool {
	defer ends.dialled.Close()
	defer ends.accepted.Close()

	ticker := time.NewTicker(canaryKeepAliveInterval)
	defer ticker.Stop()

	buf := make([]byte, 1)
	for {
		select {
		case <-stopCh:
			return true
		case <-ticker.C:
			_ = ends.dialled.SetWriteDeadline(time.Now().Add(canaryReadWindow))
			if _, err := ends.dialled.Write([]byte{canaryByte}); err != nil {
				return false
			}
			_ = ends.accepted.SetReadDeadline(time.Now().Add(canaryReadWindow))
			if _, err := ends.accepted.Read(buf); err != nil {
				return false
			}
		}
	}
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
