package storage

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Platform is everything the engine needs from the operating system it runs on.
type Platform struct {
	ConfigDirectory string
	Secrets         SecretStore
	Files           FileStore
}

// FileStore reaches the files an install reads and writes.
type FileStore interface {
	Open(location string) (*os.File, error)
	Create(location string) (*os.File, error)
	Partial(location string) string
	Rename(from, to string) error
	Remove(location string) error
	Release(location string) error
}

// SecretStore keeps one secret for an install in the operating system's keystore.
type SecretStore interface {
	Get() ([]byte, error)
	Store(secret []byte) error
}

// ErrSecretNotFound is returned by a SecretStore that was reached and holds no secret for this install.
var ErrSecretNotFound = errors.New("no secret is stored for this install")

// IsBlobPath reports whether a file's location is inside the blobs directory (meaning it is engine-owned and encrypted).
func (p Platform) IsBlobPath(path string) bool {
	if path == "" || p.ConfigDirectory == "" {
		return false
	}
	if runtime.GOOS == "android" && strings.HasPrefix(path, "content://") {
		return false
	}
	blobsDir, err := filepath.Abs(filepath.Clean(filepath.Join(p.ConfigDirectory, "blobs")))
	if err != nil {
		return false
	}
	candidate, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(blobsDir); err == nil {
		blobsDir = resolved
	}
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
		candidate = resolved
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		blobsDir = strings.ToLower(blobsDir)
		candidate = strings.ToLower(candidate)
	}
	rel, err := filepath.Rel(blobsDir, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
