package chat

import "github.com/bounce-chat/bounce/chat/internal/wire"

type ID = wire.ID

const idSize = wire.IDSize

var (
	NilID        = wire.NilID
	errInvalidID = wire.ErrInvalidID
)

func NewID() ID                               { return wire.NewID() }
func IDFromBytes(data []byte) (ID, error)     { return wire.IDFromBytes(data) }
func ParseID(text string) (ID, error)         { return wire.ParseID(text) }
func parseIDList(joined string) ([]ID, error) { return wire.ParseIDList(joined) }
func MustParseID(text string) ID              { return wire.MustParseID(text) }
