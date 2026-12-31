package chat

import "github.com/bounce-chat/bounce/chat/internal/peering"

type keepAlive = peering.KeepAlive

func (b *Bounce) handleKeepAlive(_ ID, _ []byte, _ *signature, _ bool) (broadcastable, bool) {
	return nil, false
}
