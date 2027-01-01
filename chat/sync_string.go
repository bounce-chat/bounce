package chat

import (
	"errors"
	"fmt"
	"strings"
)

// A sync string is the out-of-band pairing code one device shows another to add it as a contact, a sync device, or
// the manager of an encrypted device.  Its grammar is:
//
//	<network1>://<address1>[,<network2>://<address2>...]:<deviceID>:<secret>
//
// Each endpoint names an overlay the receiving host may dial us on, the address is the bare overlay locator,
// and deviceID pins this device's ML-DSA-87 identity so the dialer verifies it in the device handshake before
// transmitting the pairing secret.  When multiple endpoints are present, the dialer races all locally supported
// networks in parallel and ignores unknown schemes for forward compatibility.

// maximumSyncStringBytes bounds generated sync strings so QR codes stay easy to scan on
// screens and terminals even if many overlay networks are enabled.
var maximumSyncStringBytes = 500

type syncEndpoint struct {
	Network string
	Address string
}

// buildSyncString renders "<network>://<address>[,...]:<deviceID>:<secret>" for online local networks
// (falling back to all local networks if none are online yet) in network order until the next endpoint
// would push the string over maximumSyncStringBytes.
func (b *Bounce) buildSyncString(secret string) string {
	return b.buildSyncStringWithLimit(secret, maximumSyncStringBytes)
}

func (b *Bounce) buildSyncStringWithLimit(secret string, maxBytes int) string {
	nets := b.localNetworks()
	var online []Network
	var all []Network
	for _, n := range nets {
		if n == nil || n.Name() == "" || n.Address() == "" {
			continue
		}
		all = append(all, n)
		if b.isNetworkOnline(n.Name()) {
			online = append(online, n)
		}
	}
	selected := online
	if len(selected) == 0 {
		selected = all
	}

	suffix := ":" + b.localDeviceID.String() + ":" + secret
	parts := make([]string, 0, len(selected))
	totalLen := len(suffix)
	for _, n := range selected {
		entry := n.Name() + "://" + n.Address()
		added := len(entry)
		if len(parts) > 0 {
			added++ // comma separator
		}
		if len(parts) > 0 && maxBytes > 0 && totalLen+added > maxBytes {
			break
		}
		parts = append(parts, entry)
		totalLen += added
	}
	return strings.Join(parts, ",") + suffix
}

// parseSyncString splits a single- or multi-network pairing code into its locally supported endpoints,
// expected device ID, and secret.
func (b *Bounce) parseSyncString(data string) (endpoints []syncEndpoint, deviceID ID, secret string, err error) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return nil, NilID, "", errors.New("invalid sync string")
	}

	// Split from the right so future network addresses containing colons (such as IPv6) still parse cleanly.
	lastColon := strings.LastIndex(trimmed, ":")
	if lastColon <= 0 || lastColon == len(trimmed)-1 {
		return nil, NilID, "", errors.New("invalid sync string")
	}
	secret = trimmed[lastColon+1:]
	beforeSecret := trimmed[:lastColon]

	prevColon := strings.LastIndex(beforeSecret, ":")
	if prevColon <= 0 || prevColon == len(beforeSecret)-1 {
		return nil, NilID, "", errors.New("invalid sync string")
	}
	endpointList := beforeSecret[:prevColon]
	deviceIDStr := beforeSecret[prevColon+1:]
	deviceID, err = ParseID(deviceIDStr)
	if err != nil || deviceID == NilID {
		return nil, NilID, "", errors.New("invalid sync string: invalid device ID")
	}

	rawEndpoints := strings.Split(endpointList, ",")
	if len(rawEndpoints) > maximumListenersPerDevice {
		return nil, NilID, "", errors.New("invalid sync string: too many endpoints")
	}

	seen := make(map[string]bool, len(rawEndpoints))
	var unsupported []string
	for _, raw := range rawEndpoints {
		scheme, address, ok := strings.Cut(raw, "://")
		if !ok || scheme == "" || address == "" {
			return nil, NilID, "", errors.New("invalid sync string: missing network scheme")
		}
		if seen[scheme] {
			return nil, NilID, "", fmt.Errorf("invalid sync string: duplicate network %q", scheme)
		}
		seen[scheme] = true
		netProvider, supported := b.networkFor(scheme)
		if !supported {
			unsupported = append(unsupported, scheme)
			continue
		}
		if !netProvider.ValidAddress(address) {
			return nil, NilID, "", fmt.Errorf("invalid sync string: %w for %q", errInvalidAddress, scheme)
		}
		endpoints = append(endpoints, syncEndpoint{
			Network: scheme,
			Address: address,
		})
	}
	if len(endpoints) == 0 {
		if len(unsupported) > 0 {
			return nil, NilID, "", fmt.Errorf("unsupported network %q", strings.Join(unsupported, ","))
		}
		return nil, NilID, "", errors.New("invalid sync string")
	}
	return endpoints, deviceID, secret, nil
}
