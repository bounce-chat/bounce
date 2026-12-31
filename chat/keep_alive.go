package chat

import (
	"crypto/rand"
)

const (
	keepAliveKindPing = byte(1)
	keepAliveKindPong = byte(2)
)

// Keep alives are used to regularly send a small amount of data down all open connections to test that they are still
// alive and measure per-socket round-trip time via ping/pong nonces echoed on the same socket.
type keepAlive struct {
	payload []byte
}

func newKeepAlivePing() (*keepAlive, [8]byte) {
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	payload := make([]byte, 9)
	payload[0] = keepAliveKindPing
	copy(payload[1:], nonce[:])
	return &keepAlive{payload: payload}, nonce
}

func newKeepAlivePong(nonce [8]byte) *keepAlive {
	payload := make([]byte, 9)
	payload[0] = keepAliveKindPong
	copy(payload[1:], nonce[:])
	return &keepAlive{payload: payload}
}

func decodeKeepAlivePingPong(payload []byte) (kind byte, nonce [8]byte, ok bool) {
	if len(payload) != 9 || (payload[0] != keepAliveKindPing && payload[0] != keepAliveKindPong) {
		return 0, nonce, false
	}
	copy(nonce[:], payload[1:9])
	return payload[0], nonce, true
}

func (ka keepAlive) getType() uint16 {
	return typeKeepAlive
}

func (ka keepAlive) getPayload() []byte {
	if len(ka.payload) > 0 {
		return ka.payload
	}
	return []byte("keep-alive")
}

func (b *Bounce) handleKeepAlive(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	return nil, false
}
