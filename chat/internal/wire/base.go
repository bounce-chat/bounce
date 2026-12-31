package wire

// SignedContentFrame is embedded by persisted, signed, content-addressed frames.
// Fields are inlined into msgpack via `msgpack:",inline"` and flattened by GORM via `gorm:"embedded"`,
// keeping the SQLite schema and wire encoding flat.
type SignedContentFrame struct {
	Signer  ID `msgpack:"-" gorm:"not null"`
	ID      ID `gorm:"primary_key;"`
	Nonce   Nonce
	SavedAt int64 `msgpack:"-"`
}

func (f *SignedContentFrame) GetID() ID          { return f.ID }
func (f *SignedContentFrame) SetID(id ID)        { f.ID = id }
func (f *SignedContentFrame) GetNonce() Nonce    { return f.Nonce }
func (f *SignedContentFrame) SetNonce(n Nonce)   { f.Nonce = n }
func (f *SignedContentFrame) GetSigner() ID      { return f.Signer }
func (f *SignedContentFrame) SetSigner(id ID)    { f.Signer = id }
func (f *SignedContentFrame) GetSavedAt() int64  { return f.SavedAt }
func (f *SignedContentFrame) SetSavedAt(t int64) { f.SavedAt = t }

// SignedBase is embedded by persisted signed frames that do not carry a content-ID nonce
// (draft, chunkOffer, encryptedChunkOffer).
type SignedBase struct {
	Signer  ID    `msgpack:"-" gorm:"not null"`
	ID      ID    `gorm:"primary_key;"`
	SavedAt int64 `msgpack:"-"`
}

func (f *SignedBase) GetID() ID          { return f.ID }
func (f *SignedBase) SetID(id ID)        { f.ID = id }
func (f *SignedBase) GetSigner() ID      { return f.Signer }
func (f *SignedBase) SetSigner(id ID)    { f.Signer = id }
func (f *SignedBase) GetSavedAt() int64  { return f.SavedAt }
func (f *SignedBase) SetSavedAt(t int64) { f.SavedAt = t }

// ContentFrame is embedded by persisted content-addressed frames without a single-device wire
// signature header (addUser, device).
type ContentFrame struct {
	ID      ID `gorm:"primary_key;"`
	Nonce   Nonce
	SavedAt int64 `msgpack:"-"`
}

func (f *ContentFrame) GetID() ID          { return f.ID }
func (f *ContentFrame) SetID(id ID)        { f.ID = id }
func (f *ContentFrame) GetNonce() Nonce    { return f.Nonce }
func (f *ContentFrame) SetNonce(n Nonce)   { f.Nonce = n }
func (f *ContentFrame) GetSavedAt() int64  { return f.SavedAt }
func (f *ContentFrame) SetSavedAt(t int64) { f.SavedAt = t }
