package network

import (
	"sync/atomic"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/i2p"
	"github.com/bounce-chat/bounce/network/tor"
)

var relayEnabled atomic.Bool

// EnableRelay requests that DefaultNetworks enable overlay relaying on supported networks.
func EnableRelay() {
	relayEnabled.Store(true)
}

// DefaultNetworks returns the overlay networks Bounce opens.
func DefaultNetworks() []chat.Network {
	nets := []chat.Network{
		&tor.Network{},
		&i2p.Network{},
	}
	if relayEnabled.Load() {
		for _, n := range nets {
			n.Relay()
		}
	}
	return nets
}
