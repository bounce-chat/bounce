package storage

import (
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"sync"

	"github.com/bounce-chat/bounce/chat/internal/wire"
	"github.com/bounce-chat/bounce/encryption/symmetric"
)

const (
	FileChunkSize       = wire.FileChunkSize
	SealedChunkOverhead = 32
	SealedChunkSize     = FileChunkSize + SealedChunkOverhead
)

var (
	ErrFileInBlobs = errors.New("file is kept encrypted in the blobs directory")
	ErrNoLocalKey  = errors.New("blob has no local key")
)

// FileReader reads a file the install has all of, from any offset, wherever the file is kept.
type FileReader interface {
	io.ReaderAt
	io.Closer
	Size() int64
}

func ChunksFor(size int64) int64 {
	return (size + int64(FileChunkSize) - 1) / int64(FileChunkSize)
}

func NewLocalKey() []byte {
	key := make([]byte, symmetric.AES256GCMChaCha20Poly1305.KeySize())
	crand.Read(key)
	return key
}

func BlobCipher(localKey []byte) (symmetric.AEAD, error) {
	if len(localKey) != symmetric.AES256GCMChaCha20Poly1305.KeySize() {
		return nil, ErrNoLocalKey
	}
	return symmetric.AES256GCMChaCha20Poly1305.NewAEAD(localKey)
}

func SealChunk(blob symmetric.AEAD, index int, data []byte) []byte {
	nonce := make([]byte, blob.NonceSize())
	binary.LittleEndian.PutUint32(nonce, uint32(index))
	return blob.Seal(nil, nonce, data, nil)
}

func OpenChunk(blob symmetric.AEAD, index int, sealed []byte, onto []byte) ([]byte, error) {
	nonce := make([]byte, blob.NonceSize())
	binary.LittleEndian.PutUint32(nonce, uint32(index))
	return blob.Open(onto, nonce, sealed, nil)
}

func SealBlob(localKey []byte, data []byte) ([]byte, error) {
	blob, err := BlobCipher(localKey)
	if err != nil {
		return nil, err
	}
	sealed := make([]byte, 0, int64(len(data))+ChunksFor(int64(len(data)))*SealedChunkOverhead)
	for index := 0; index*FileChunkSize < len(data); index++ {
		sealed = append(sealed, SealChunk(blob, index, data[index*FileChunkSize:min((index+1)*FileChunkSize, len(data))])...)
	}
	return sealed, nil
}

func ReadSealedChunk(fh *os.File, localKey []byte, index int, length int64) ([]byte, error) {
	blob, err := BlobCipher(localKey)
	if err != nil {
		return nil, err
	}
	sealed := make([]byte, length+SealedChunkOverhead)
	if _, err = fh.ReadAt(sealed, int64(index)*SealedChunkSize); err != nil {
		return nil, err
	}
	return OpenChunk(blob, index, sealed, nil)
}

func WriteSealedChunk(fh *os.File, localKey []byte, index int, data []byte) error {
	blob, err := BlobCipher(localKey)
	if err != nil {
		return err
	}
	_, err = fh.WriteAt(SealChunk(blob, index, data), int64(index)*SealedChunkSize)
	return err
}

type BlobReader struct {
	file *os.File
	blob symmetric.AEAD
	size int64

	heldChunkMutex sync.Mutex
	heldChunk      []byte
	heldIndex      int
	sealed         []byte
}

func NewBlobReader(fh *os.File, blob symmetric.AEAD, size int64) *BlobReader {
	return &BlobReader{file: fh, blob: blob, size: size, heldIndex: -1}
}

func (r *BlobReader) Size() int64  { return r.size }
func (r *BlobReader) Close() error { return r.file.Close() }

func (r *BlobReader) ReadAt(p []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, errors.New("negative offset")
	}
	r.heldChunkMutex.Lock()
	defer r.heldChunkMutex.Unlock()

	read := 0
	for read < len(p) && offset+int64(read) < r.size {
		position := offset + int64(read)
		index := int(position / FileChunkSize)
		within := int(position % FileChunkSize)
		length := int(min(int64(FileChunkSize), r.size-int64(index)*FileChunkSize))

		if index != r.heldIndex {
			if r.sealed == nil {
				r.sealed = make([]byte, SealedChunkSize)
			}
			sealed := r.sealed[:length+SealedChunkOverhead]
			_, err := r.file.ReadAt(sealed, int64(index)*SealedChunkSize)
			if err == io.EOF {
				return read, io.ErrUnexpectedEOF
			}
			if err != nil {
				return read, err
			}

			if within == 0 && len(p)-read >= length {
				if _, err = OpenChunk(r.blob, index, sealed, p[read:read]); err != nil {
					return read, err
				}
				read += length
				continue
			}

			r.heldIndex = -1
			r.heldChunk, err = OpenChunk(r.blob, index, sealed, r.heldChunk[:0])
			if err != nil {
				return read, err
			}
			r.heldIndex = index
		}
		read += copy(p[read:], r.heldChunk[within:])
	}

	if read < len(p) {
		return read, io.EOF
	}
	return read, nil
}

type plainReader struct {
	file *os.File
	size int64
}

func (r *plainReader) Size() int64                                { return r.size }
func (r *plainReader) Close() error                               { return r.file.Close() }
func (r *plainReader) ReadAt(p []byte, offset int64) (int, error) { return r.file.ReadAt(p, offset) }

// OpenFileReader opens location via platform.Files, decrypting chunks if location is in blobs/.
func OpenFileReader(platform Platform, location string, size int64, localKey []byte) (FileReader, error) {
	fh, err := platform.Files.Open(location)
	if err != nil {
		return nil, err
	}
	if platform.IsBlobPath(location) {
		blob, err := BlobCipher(localKey)
		if err != nil {
			fh.Close()
			return nil, err
		}
		return NewBlobReader(fh, blob, size), nil
	}

	info, err := fh.Stat()
	if err != nil {
		fh.Close()
		return nil, err
	}
	return &plainReader{file: fh, size: info.Size()}, nil
}
