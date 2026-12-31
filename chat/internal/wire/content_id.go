package wire

import (
	"crypto/rand"
	"database/sql/driver"
	"encoding/binary"
	"fmt"

	"github.com/bounce-chat/bounce/encryption/hashing"
	log "github.com/sirupsen/logrus"
)

// ContentAddressable is implemented by frames whose IDs are derived deterministically from their content and nonce.
type ContentAddressable interface {
	GetID() ID
	GetNonce() Nonce
	GenerateID() ID
}

const ContentIDDomain = "bounce-content-id:"

// Nonce is 16 random bytes that make a content-addressed frame unique.
type Nonce [16]byte

var NoNonce = Nonce{}

func NewNonce() Nonce {
	var n Nonce
	if _, err := rand.Read(n[:]); err != nil {
		log.WithError(err).Fatal("error generating nonce")
	}
	return n
}

func (n Nonce) MarshalBinary() ([]byte, error) {
	return n[:], nil
}

func (n *Nonce) UnmarshalBinary(data []byte) error {
	if len(data) != len(n) {
		return fmt.Errorf("invalid nonce: %d bytes", len(data))
	}
	copy(n[:], data)
	return nil
}

func (n Nonce) Value() (driver.Value, error) {
	return n[:], nil
}

func (n *Nonce) Scan(src interface{}) error {
	switch value := src.(type) {
	case nil:
		*n = NoNonce
		return nil
	case []byte:
		return n.UnmarshalBinary(value)
	default:
		return fmt.Errorf("invalid nonce: cannot scan %T", src)
	}
}

func (Nonce) GormDataType() string {
	return "blob"
}

// ContentHasher accumulates the preimage of a content ID: the domain, the frame type and the nonce, then each field in
// a fixed order with a length in front of anything variable, so no arrangement of fields can produce another's bytes.
type ContentHasher struct {
	hasher hashing.Hasher
}

func NewContentHasher(frameType uint16, n Nonce) *ContentHasher {
	ch := &ContentHasher{hasher: NewHasher()}
	ch.hasher.Write([]byte(ContentIDDomain))
	ch.hasher.Write(binary.BigEndian.AppendUint16(nil, frameType))
	ch.hasher.Write(n[:])
	return ch
}

func (ch *ContentHasher) Bytes(data []byte) *ContentHasher {
	ch.hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(data))))
	ch.hasher.Write(data)
	return ch
}

func (ch *ContentHasher) ID(id ID) *ContentHasher {
	ch.hasher.Write(id[:])
	return ch
}

func (ch *ContentHasher) Uint16(value uint16) *ContentHasher {
	ch.hasher.Write(binary.BigEndian.AppendUint16(nil, value))
	return ch
}

func (ch *ContentHasher) Uint32(value uint32) *ContentHasher {
	ch.hasher.Write(binary.BigEndian.AppendUint32(nil, value))
	return ch
}

func (ch *ContentHasher) Int64(value int64) *ContentHasher {
	ch.hasher.Write(binary.BigEndian.AppendUint64(nil, uint64(value)))
	return ch
}

func (ch *ContentHasher) Generate() ID {
	var id ID
	copy(id[:], ch.hasher.Sum(nil))
	return id
}

// IDMatchesContent reports whether a frame carries a nonce and the ID its content generates.
func IDMatchesContent(f ContentAddressable) bool {
	return f.GetNonce() != NoNonce && f.GetID() != NilID && f.GetID() == f.GenerateID()
}
