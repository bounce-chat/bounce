package chat

import "github.com/bounce-chat/bounce/chat/internal/wire"

type contentAddressable interface {
	GetID() ID
	GetNonce() nonce
	generateID() ID
}

const contentIDDomain = wire.ContentIDDomain

type nonce = wire.Nonce

var noNonce = wire.NoNonce

func newNonce() nonce { return wire.NewNonce() }

type contentHasher struct {
	*wire.ContentHasher
}

func newContentHasher(frameType uint16, n nonce) *contentHasher {
	return &contentHasher{ContentHasher: wire.NewContentHasher(frameType, n)}
}

func (ch *contentHasher) bytes(data []byte) *contentHasher { ch.Bytes(data); return ch }
func (ch *contentHasher) id(id ID) *contentHasher          { ch.ID(id); return ch }
func (ch *contentHasher) uint16(v uint16) *contentHasher   { ch.Uint16(v); return ch }
func (ch *contentHasher) uint32(v uint32) *contentHasher   { ch.Uint32(v); return ch }
func (ch *contentHasher) int64(v int64) *contentHasher     { ch.Int64(v); return ch }
func (ch *contentHasher) generate() ID                     { return ch.Generate() }

func idMatchesContent(f contentAddressable) bool {
	return f.GetNonce() != noNonce && f.GetID() != NilID && f.GetID() == f.generateID()
}
