package network

import (
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/i2p"
	"github.com/bounce-chat/bounce/network/tor"
)

// DefaultNetworks returns the overlay networks Bounce opens.
func DefaultNetworks() []chat.Network {
	return []chat.Network{
		&tor.Network{},
		&i2p.Network{},
	}
}
