package chat

// Keep alives are used to regularly send a small amount of data down all open connections to test that they are still alive
type keepAlive struct{}

func (ka keepAlive) getType() uint16 {
	return typeKeepAlive
}

func (ka keepAlive) getPayload() []byte {
	return []byte("keep-alive")
}

func (b *Bounce) handleKeepAlive(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	return nil, false
}
