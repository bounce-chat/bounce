package chat

import (
	"errors"
	"os"

	"github.com/bounce-chat/bounce/chat/internal/storage"
	"github.com/bounce-chat/bounce/encryption/symmetric"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const (
	sealedChunkOverhead = storage.SealedChunkOverhead
	sealedChunkSize     = storage.SealedChunkSize
)

var (
	ErrFileInBlobs = storage.ErrFileInBlobs
	errNoLocalKey  = storage.ErrNoLocalKey
)

type FileReader = storage.FileReader
type blobReader = storage.BlobReader

func newLocalKey() []byte                                { return storage.NewLocalKey() }
func blobCipher(localKey []byte) (symmetric.AEAD, error) { return storage.BlobCipher(localKey) }
func sealChunk(cipher symmetric.AEAD, index int, plaintext []byte) []byte {
	return storage.SealChunk(cipher, index, plaintext)
}
func sealBlob(localKey []byte, data []byte) ([]byte, error) {
	return storage.SealBlob(localKey, data)
}
func readSealedChunk(fh *os.File, localKey []byte, index int, length int64) ([]byte, error) {
	return storage.ReadSealedChunk(fh, localKey, index, length)
}
func writeSealedChunk(fh *os.File, localKey []byte, index int, data []byte) error {
	return storage.WriteSealedChunk(fh, localKey, index, data)
}

func (b *Bounce) readFileAt(f file, location string) (FileReader, error) {
	return storage.OpenFileReader(b.platform, location, f.Size, f.LocalKey)
}

// OpenFile opens a file the install has all of, to be read from any offset. A file in the blobs directory is
// decrypted as it is read.
func (b *Bounce) OpenFile(fileID ID) (FileReader, error) {
	var f file
	err := b.database.Select("path", "size", "local_key").Where("id = ? AND downloaded = ?", fileID, true).Take(&f).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errFileNotFound
		}
		log.WithError(err).Fatal("database error looking up file")
	}
	return b.readFileAt(f, f.Path)
}
