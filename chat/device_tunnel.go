package chat

import "net"

// deviceAddr is the net.Addr reported by deviceTunnel, carrying the authenticated Bounce device ID.
type deviceAddr struct {
	id ID
}

func (a deviceAddr) Network() string { return "bounce" }
func (a deviceAddr) String() string  { return a.id.String() }
func (a deviceAddr) DeviceID() ID    { return a.id }

// deviceTunnel wraps a network connection after the bidirectional device handshake has authenticated both
// endpoints' ML-DSA-87 signing keys, presenting the local and remote Bounce device IDs as LocalAddr and RemoteAddr.
type deviceTunnel struct {
	net.Conn
	localID        ID
	remoteID       ID
	peerSigGen     uint32
	peerPublicKey  []byte
	underlyingNet  string
	underlyingAddr string
}

func (t *deviceTunnel) LocalAddr() net.Addr  { return deviceAddr{id: t.localID} }
func (t *deviceTunnel) RemoteAddr() net.Addr { return deviceAddr{id: t.remoteID} }
func (t *deviceTunnel) LocalDeviceID() ID    { return t.localID }
func (t *deviceTunnel) RemoteDeviceID() ID   { return t.remoteID }
