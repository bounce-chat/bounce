package chat

import (
	"errors"
	"fmt"
	"strings"
)

// A sync string is the out-of-band pairing code one device shows another to add it as a contact, a sync device, or
// the manager of an encrypted device.  Its grammar is:
//
//	<network>://<address>:<deviceID>:<secret>
//
// The network scheme names the overlay the receiving host must dial us on, the address is the bare overlay locator,
// and deviceID pins this device's ML-DSA-87 identity so the dialer verifies it in the device handshake before
// transmitting the pairing secret.
//
// The network name is owned by the network provider (tor.Network.Name()); the engine never hardcodes a wire
// value for it and always reads it back through b.network.Name().

// buildSyncString renders "<network>://<address>:<deviceID>:<secret>" for our own network, device ID, and secret.
func (b *Bounce) buildSyncString(secret string) string {
	return b.network.Name() + "://" + b.network.Address() + ":" + b.currentDeviceID().String() + ":" + secret
}

// parseSyncString splits a pairing code into its network, address, expected device ID, and secret.
func (b *Bounce) parseSyncString(data string) (networkName string, address string, deviceID ID, secret string, err error) {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(data), "://")
	if !ok {
		return "", "", NilID, "", errors.New("invalid sync string: missing network scheme")
	}
	if _, supported := b.networkFor(scheme); !supported {
		return "", "", NilID, "", fmt.Errorf("unsupported network %q", scheme)
	}

	// Split from the right so future network addresses containing colons (such as IPv6) still parse cleanly.
	lastColon := strings.LastIndex(rest, ":")
	if lastColon <= 0 || lastColon == len(rest)-1 {
		return "", "", NilID, "", errors.New("invalid sync string")
	}
	secret = rest[lastColon+1:]
	beforeSecret := rest[:lastColon]

	prevColon := strings.LastIndex(beforeSecret, ":")
	if prevColon <= 0 || prevColon == len(beforeSecret)-1 {
		return "", "", NilID, "", errors.New("invalid sync string")
	}
	address = beforeSecret[:prevColon]
	deviceIDStr := beforeSecret[prevColon+1:]
	deviceID, err = ParseID(deviceIDStr)
	if err != nil || deviceID == NilID {
		return "", "", NilID, "", errors.New("invalid sync string: invalid device ID")
	}
	return scheme, address, deviceID, secret, nil
}
