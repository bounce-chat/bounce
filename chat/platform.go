package chat

import "github.com/bounce-chat/bounce/chat/internal/storage"

type Platform = storage.Platform
type FileStore = storage.FileStore
type SecretStore = storage.SecretStore

var ErrSecretNotFound = storage.ErrSecretNotFound
