package network

import (
	"os"
	"strings"
	"sync"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/i2p"
	"github.com/bounce-chat/bounce/network/tor"
	log "github.com/sirupsen/logrus"
)

var (
	overrideMutex sync.RWMutex
	overrideSpec  string
)

// SetOverride sets an explicit comma-separated network preference list (for example
// "tor,i2p", "i2p,tor", "tor", or "i2p"), taking precedence over BOUNCE_NETWORKS and
// the platform default.
func SetOverride(spec string) {
	overrideMutex.Lock()
	overrideSpec = strings.TrimSpace(spec)
	overrideMutex.Unlock()
}

// DefaultNetworks returns the ordered list of overlay networks Bounce should open.
// Slice order determines dial preference and networks[0] is the primary network used
// for pairing sync strings.
func DefaultNetworks() []chat.Network {
	overrideMutex.RLock()
	spec := overrideSpec
	overrideMutex.RUnlock()

	if spec == "" {
		spec = strings.TrimSpace(os.Getenv("BOUNCE_NETWORKS"))
	}
	if spec == "" {
		if i2p.Supported() {
			spec = "tor,i2p"
		} else {
			spec = "tor"
		}
	}

	return parseNetworkSpec(spec)
}

func parseNetworkSpec(spec string) []chat.Network {
	parts := strings.Split(spec, ",")
	seen := make(map[string]bool, len(parts))
	nets := make([]chat.Network, 0, len(parts))

	for _, raw := range parts {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" || seen[name] {
			continue
		}
		switch name {
		case "tor":
			seen[name] = true
			nets = append(nets, &tor.Network{})
		case "i2p":
			if !i2p.Supported() {
				log.Warn("i2p network requested but embedded i2pd is not compiled for this platform; skipping")
				continue
			}
			seen[name] = true
			nets = append(nets, &i2p.Network{})
		default:
			log.WithField("network", name).Warn("ignoring unknown network in BOUNCE_NETWORKS")
		}
	}

	if len(nets) == 0 {
		log.WithField("spec", spec).Warn("no usable networks selected, falling back to tor")
		return []chat.Network{&tor.Network{}}
	}
	return nets
}
