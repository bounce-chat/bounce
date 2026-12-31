package network

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/network/i2p"
)

func TestParseNetworkSpec(t *testing.T) {
	nets := parseNetworkSpec("tor")
	assert.Equal(t, 1, len(nets))
	assert.Equal(t, "tor", nets[0].Name())

	if i2p.Supported() {
		nets = parseNetworkSpec("tor,i2p")
		assert.Equal(t, 2, len(nets))
		assert.Equal(t, "tor", nets[0].Name())
		assert.Equal(t, "i2p", nets[1].Name())

		nets = parseNetworkSpec("i2p, tor, i2p, unknown")
		assert.Equal(t, 2, len(nets))
		assert.Equal(t, "i2p", nets[0].Name())
		assert.Equal(t, "tor", nets[1].Name())

		nets = parseNetworkSpec("i2p")
		assert.Equal(t, 1, len(nets))
		assert.Equal(t, "i2p", nets[0].Name())
	}

	// Empty or all-unknown falls back safely to tor.
	nets = parseNetworkSpec("bogus")
	assert.Equal(t, 1, len(nets))
	assert.Equal(t, "tor", nets[0].Name())
}
