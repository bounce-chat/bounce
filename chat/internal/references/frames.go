package references

import (
	"errors"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/wire"
	"gorm.io/gorm"
)

const (
	StateOffered   = 0
	StateRequested = 1
	StateRefused   = 2 // the peer served it and we would not take it; do not ask them for it again
)

// FrameReference identifies a replicated frame on the wire and in the in-memory reference store.
type FrameReference struct {
	ID         wire.ID `gorm:"primary_key;" msgpack:"-"`
	FrameID    wire.ID `gorm:"index;uniqueIndex:idx_frame_id_type_peer"`
	Type       uint16  `gorm:"index;uniqueIndex:idx_frame_id_type_peer"`
	Peer       wire.ID `gorm:"index;uniqueIndex:idx_frame_id_type_peer" msgpack:"-"`
	KnownPeer  bool    `gorm:"index" msgpack:"-"`
	State      int     `msgpack:"-"`
	Attempts   int     `msgpack:"-"`
	LastAction int64   `msgpack:"-"`
	CreatedAt  int64   `msgpack:"-"`
}

func (fr *FrameReference) BeforeCreate(tx *gorm.DB) error {
	if fr.ID != wire.NilID {
		return errors.New("cannot create frame reference with already specified ID")
	}
	fr.ID = wire.NewID()
	fr.CreatedAt = time.Now().Unix()
	return nil
}

// ReferenceOffer advertises frames a peer may be missing.
type ReferenceOffer struct {
	ID                wire.ID
	References        []FrameReference
	Incomplete        bool   // more frames than fit in one offer; ask again once these are handled
	MailboxGeneration uint64 // echoed from the peer's latest mailboxRequest on an encrypted host
}

func (ro *ReferenceOffer) FrameType() uint16 { return wire.TypeReferenceOffer }

// RequestReferenceOffer asks a peer for its next reference offer after draining an Incomplete offer.
type RequestReferenceOffer struct{}

func (RequestReferenceOffer) FrameType() uint16  { return wire.TypeRequestReferenceOffer }
func (RequestReferenceOffer) RawPayload() []byte { return []byte{} }

// ReferenceRequest asks a peer for specific offered frames.
type ReferenceRequest struct {
	References []FrameReference
}

func (rr *ReferenceRequest) FrameType() uint16 { return wire.TypeReferenceRequest }

// Ack acknowledges receipt (or prior possession) of one or more frames or offers.
type Ack struct {
	References []FrameReference
}

func (a *Ack) FrameType() uint16 { return wire.TypeAck }

// Frame carries one wire-encoded frame inside a CatchUp batch.
type Frame struct {
	ID               wire.ID
	Type             uint16
	Payload          []byte
	SignatureVersion uint32
	SignatureData    []byte
}

// CatchUp transports a chronologically ordered batch of frames up to the payload budget.
type CatchUp struct {
	Frames     []Frame
	Incomplete bool
	OnComplete func() `msgpack:"-"`
}

func (cu *CatchUp) FrameType() uint16 { return wire.TypeCatchUp }

func (cu *CatchUp) Complete() {
	if cu.OnComplete != nil {
		fn := cu.OnComplete
		cu.OnComplete = nil
		fn()
	}
}

// GroupIDsByType partitions references into a map from frameType to slice of FrameIDs.
func GroupIDsByType(refs []FrameReference, types []uint16) map[uint16][]wire.ID {
	ids := make(map[uint16][]wire.ID, len(types))
	for _, ft := range types {
		ids[ft] = []wire.ID{}
	}
	for _, r := range refs {
		ids[r.Type] = append(ids[r.Type], r.FrameID)
	}
	return ids
}
