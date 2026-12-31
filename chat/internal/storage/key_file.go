package storage

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"github.com/bounce-chat/bounce/encryption/hashing"
	"github.com/bounce-chat/bounce/encryption/sqlcipher"
	"github.com/bounce-chat/bounce/encryption/symmetric"
	"golang.org/x/text/unicode/norm"
)

const (
	KeyFileName        = "bounce.key"
	KeyFileVersion     = 2
	MasterKeySize      = 64
	KeystoreSecretSize = 64

	passwordSaltSize         = 16
	passwordLanes            = 4
	maximumPasswordPasses    = 64
	maximumPasswordMemoryKiB = 1024 * 1024

	// HKDF contexts are part of the frozen v2 file format and must never change.
	primarySlotContext          = "bounce.chat 2026-12-30 key file primary slot"
	recoverySlotContext         = "bounce.chat 2026-12-30 key file recovery slot"
	keystoreCheckContext        = "bounce.chat 2026-12-30 keystore check value"
	recoveryCodeChecksumContext = "bounce.chat 2026-12-30 recovery code checksum"
	databaseKeyContext          = "bounce.chat 2026-12-30 database key"
	networkKeyContext           = "bounce.chat 2026-12-30 network identity key"
)

var PasswordPasses uint32 = func() uint32 {
	if testing.Testing() {
		return 2
	}
	return 3
}()

var PasswordMemoryKiB uint32 = func() uint32 {
	if testing.Testing() {
		return 128
	}
	return 64 * 1024
}()

var (
	ErrKeyFileDamaged       = errors.New("the key file cannot be read")
	ErrNoRecoveryCode       = errors.New("this install has no recovery code")
	ErrWrongRecoveryCode    = errors.New("the recovery code does not belong to this install")
	ErrMistypedRecoveryCode = errors.New("the recovery code has a typing mistake in it")
	ErrSlotNotOpened        = errors.New("the key file slot does not open with this key")
)

func DeriveKey(context string, material []byte, length int) []byte {
	key, err := hashing.HKDFSHA256BLAKE3.Derive(material, nil, context, length)
	if err != nil {
		panic("key derivation failed: " + err.Error())
	}
	return key
}

type MasterKeySet struct {
	Master   []byte
	Previous []byte // Set only while a master-key roll is unfinished
}

func (keys MasterKeySet) Bytes() []byte {
	return append(append([]byte{}, keys.Master...), keys.Previous...)
}

func (keys MasterKeySet) Equal(other MasterKeySet) bool {
	return bytes.Equal(keys.Master, other.Master) && bytes.Equal(keys.Previous, other.Previous)
}

func (keys MasterKeySet) DatabaseKey() []byte {
	return DeriveKey(databaseKeyContext, keys.Master, sqlcipher.KeySize)
}

func (keys MasterKeySet) NetworkKey() []byte {
	return DeriveKey(networkKeyContext, keys.Master, symmetric.AES256GCMChaCha20Poly1305.KeySize())
}

func ParseMasterKeySet(data []byte) (MasterKeySet, error) {
	switch len(data) {
	case MasterKeySize:
		return MasterKeySet{Master: data}, nil
	case 2 * MasterKeySize:
		return MasterKeySet{Master: data[:MasterKeySize], Previous: data[MasterKeySize:]}, nil
	}
	return MasterKeySet{}, fmt.Errorf("%w: a key set of %d bytes", ErrKeyFileDamaged, len(data))
}

func sealMasterKeySet(keys MasterKeySet, wrappingKey, associatedData []byte) ([]byte, error) {
	return symmetric.AES256GCMChaCha20Poly1305.Seal(wrappingKey, keys.Bytes(), associatedData)
}

func OpenMasterKeySet(sealed, wrappingKey, associatedData []byte) (MasterKeySet, error) {
	opened, err := symmetric.AES256GCMChaCha20Poly1305.Open(wrappingKey, sealed, associatedData)
	if err != nil {
		return MasterKeySet{}, ErrSlotNotOpened
	}
	return ParseMasterKeySet(opened)
}

// KeyFile is the bounce.key v2 structure as stored on disk.
type KeyFile struct {
	Version uint8

	KeystoreUsed bool
	PasswordUsed bool

	PasswordSalt      []byte
	PasswordPasses    uint32
	PasswordMemoryKiB uint32
	PasswordLanes     uint8

	KeystoreCheck []byte

	Primary []byte

	Recovery          []byte
	RecoveryCreatedAt int64

	wrappingKey    []byte
	keystoreSecret []byte
	keystoreTried  bool
}

func KeystoreCheckValue(keystoreSecret []byte) []byte {
	return DeriveKey(keystoreCheckContext, keystoreSecret, 32)
}

func (kf *KeyFile) Wrapped() bool          { return kf.KeystoreUsed || kf.PasswordUsed }
func (kf *KeyFile) KeystoreSecret() []byte { return kf.keystoreSecret }

func (kf *KeyFile) Validate() error {
	if kf.Version != KeyFileVersion {
		return fmt.Errorf("%w: version %d is not supported", ErrKeyFileDamaged, kf.Version)
	}
	if kf.PasswordUsed {
		if len(kf.PasswordSalt) < passwordSaltSize || len(kf.PasswordSalt) > 64 {
			return fmt.Errorf("%w: a password salt of %d bytes", ErrKeyFileDamaged, len(kf.PasswordSalt))
		}
		if kf.PasswordPasses == 0 || kf.PasswordPasses > maximumPasswordPasses || kf.PasswordLanes == 0 ||
			kf.PasswordMemoryKiB < 8*uint32(kf.PasswordLanes) || kf.PasswordMemoryKiB > maximumPasswordMemoryKiB {
			return fmt.Errorf("%w: the password cost is out of range", ErrKeyFileDamaged)
		}
	}
	if kf.KeystoreUsed && len(kf.KeystoreCheck) != 32 {
		return fmt.Errorf("%w: a keystore check value of %d bytes", ErrKeyFileDamaged, len(kf.KeystoreCheck))
	}
	if len(kf.Primary) == 0 {
		return fmt.Errorf("%w: the primary slot is empty", ErrKeyFileDamaged)
	}
	return nil
}

func (kf *KeyFile) PrimaryAssociatedData() []byte {
	data := []byte(primarySlotContext)
	data = append(data, kf.Version)
	if kf.KeystoreUsed {
		data = append(data, 1)
	} else {
		data = append(data, 0)
	}
	if kf.PasswordUsed {
		data = append(data, 1)
	} else {
		data = append(data, 0)
	}
	data = binary.BigEndian.AppendUint32(data, uint32(len(kf.PasswordSalt)))
	data = append(data, kf.PasswordSalt...)
	data = binary.BigEndian.AppendUint32(data, kf.PasswordPasses)
	data = binary.BigEndian.AppendUint32(data, kf.PasswordMemoryKiB)
	data = append(data, kf.PasswordLanes)
	data = binary.BigEndian.AppendUint32(data, uint32(len(kf.KeystoreCheck)))
	data = append(data, kf.KeystoreCheck...)
	return data
}

func (kf *KeyFile) recoveryAssociatedData() []byte {
	data := []byte(recoverySlotContext)
	data = append(data, kf.Version)
	data = binary.BigEndian.AppendUint64(data, uint64(kf.RecoveryCreatedAt))
	return data
}

func (kf *KeyFile) PrimaryWrappingKey(keystoreSecret []byte, password string) []byte {
	if !kf.Wrapped() {
		return nil
	}
	material := []byte{}
	if kf.KeystoreUsed {
		material = append(material, keystoreSecret...)
	}
	if kf.PasswordUsed {
		stretched := hashing.Argon2IDScrypt.Derive(norm.NFKC.Bytes([]byte(password)), kf.PasswordSalt, kf.PasswordPasses, kf.PasswordMemoryKiB, kf.PasswordLanes, 64)
		material = append(material, stretched...)
	}
	return DeriveKey(primarySlotContext, material, symmetric.AES256GCMChaCha20Poly1305.KeySize())
}

func (kf *KeyFile) WrapWith(keystoreSecret []byte, password string) error {
	kf.KeystoreUsed = keystoreSecret != nil
	kf.KeystoreCheck = nil
	if kf.KeystoreUsed {
		kf.KeystoreCheck = KeystoreCheckValue(keystoreSecret)
	}

	kf.PasswordUsed = password != ""
	kf.PasswordSalt = nil
	kf.PasswordPasses = 0
	kf.PasswordMemoryKiB = 0
	kf.PasswordLanes = 0
	if kf.PasswordUsed {
		kf.PasswordSalt = make([]byte, passwordSaltSize)
		if _, err := rand.Read(kf.PasswordSalt); err != nil {
			return err
		}
		kf.PasswordPasses = PasswordPasses
		kf.PasswordMemoryKiB = PasswordMemoryKiB
		kf.PasswordLanes = passwordLanes
	}

	kf.wrappingKey = kf.PrimaryWrappingKey(keystoreSecret, password)
	kf.keystoreSecret = keystoreSecret
	return nil
}

func (kf *KeyFile) OpenPrimary(keystoreSecret []byte, password string) (MasterKeySet, error) {
	if !kf.Wrapped() {
		return ParseMasterKeySet(kf.Primary)
	}
	wrappingKey := kf.PrimaryWrappingKey(keystoreSecret, password)
	keys, err := OpenMasterKeySet(kf.Primary, wrappingKey, kf.PrimaryAssociatedData())
	if err != nil {
		return MasterKeySet{}, err
	}
	kf.wrappingKey = wrappingKey
	kf.keystoreSecret = keystoreSecret
	return keys, nil
}

func (kf *KeyFile) SealRecovery(keys MasterKeySet, recoverySecret []byte, createdAt int64) error {
	kf.RecoveryCreatedAt = createdAt
	sealed, err := sealMasterKeySet(keys, DeriveKey(recoverySlotContext, recoverySecret, symmetric.AES256GCMChaCha20Poly1305.KeySize()), kf.recoveryAssociatedData())
	if err != nil {
		return err
	}
	kf.Recovery = sealed
	return nil
}

func (kf *KeyFile) OpenRecovery(recoverySecret []byte) (MasterKeySet, error) {
	if len(kf.Recovery) == 0 {
		return MasterKeySet{}, ErrNoRecoveryCode
	}
	keys, err := OpenMasterKeySet(kf.Recovery, DeriveKey(recoverySlotContext, recoverySecret, symmetric.AES256GCMChaCha20Poly1305.KeySize()), kf.recoveryAssociatedData())
	if errors.Is(err, ErrSlotNotOpened) {
		return MasterKeySet{}, ErrWrongRecoveryCode
	}
	return keys, err
}

func (kf *KeyFile) DropRecovery() {
	kf.Recovery = nil
	kf.RecoveryCreatedAt = 0
}

func ReadKeyFileAt(path string) (*KeyFile, []byte, error) {
	stored, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrKeyFileDamaged, err)
	}

	kf := &KeyFile{}
	if err = wire.UnmarshalMsgpack(stored, kf); err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrKeyFileDamaged, err)
	}
	if err = kf.Validate(); err != nil {
		return nil, nil, err
	}
	return kf, stored, nil
}

func ReadKeyFile(configDirectory string) (*KeyFile, error) {
	kf, _, err := ReadKeyFileAt(configDirectory + "/" + KeyFileName)
	return kf, err
}

func (kf *KeyFile) Save(configDirectory string, keys MasterKeySet) error {
	if kf.Wrapped() {
		if kf.wrappingKey == nil {
			return errors.New("the key file has to be opened before it can be saved")
		}
		sealed, err := sealMasterKeySet(keys, kf.wrappingKey, kf.PrimaryAssociatedData())
		if err != nil {
			return err
		}
		kf.Primary = sealed
	} else {
		kf.Primary = keys.Bytes()
	}

	if err := kf.Validate(); err != nil {
		return err
	}
	encoded, err := msgpack.Marshal(kf)
	if err != nil {
		return err
	}

	keyFilePath := configDirectory + "/" + KeyFileName
	temporaryPath := keyFilePath + ".tmp"

	err = os.Remove(temporaryPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(temporaryPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = file.Write(encoded); err != nil {
		file.Close()
		os.Remove(temporaryPath)
		return err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		os.Remove(temporaryPath)
		return err
	}
	if err = file.Close(); err != nil {
		os.Remove(temporaryPath)
		return err
	}

	written, stored, err := ReadKeyFileAt(temporaryPath)
	if err != nil {
		os.Remove(temporaryPath)
		return fmt.Errorf("the new key file could not be read back: %w", err)
	}
	if !bytes.Equal(stored, encoded) {
		os.Remove(temporaryPath)
		return errors.New("the new key file read back differently from how it was written")
	}
	var reopened MasterKeySet
	if written.Wrapped() {
		reopened, err = OpenMasterKeySet(written.Primary, kf.wrappingKey, written.PrimaryAssociatedData())
	} else {
		reopened, err = ParseMasterKeySet(written.Primary)
	}
	if err != nil {
		os.Remove(temporaryPath)
		return fmt.Errorf("the new key file could not be opened again: %w", err)
	}
	if !reopened.Equal(keys) {
		os.Remove(temporaryPath)
		return errors.New("the new key file opened to a different key set")
	}

	if err = os.Rename(temporaryPath, keyFilePath); err != nil {
		os.Remove(temporaryPath)
		return err
	}

	if directory, err := os.Open(configDirectory); err == nil {
		directory.Sync()
		directory.Close()
	}
	return nil
}

const (
	RecoveryCodeSecretSize   = 32
	recoveryCodeChecksumSize = 3
)

var recoveryCodeEncoding = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)
var recoveryCodeInput = strings.NewReplacer(" ", "", "-", "", "\t", "", "\r", "", "\n", "", "O", "0", "I", "1", "L", "1")

func recoveryCodeChecksum(recoverySecret []byte) []byte {
	return DeriveKey(recoveryCodeChecksumContext, recoverySecret, recoveryCodeChecksumSize)
}

func NewRecoveryCode() (string, []byte, error) {
	recoverySecret := make([]byte, RecoveryCodeSecretSize)
	if _, err := rand.Read(recoverySecret); err != nil {
		return "", nil, err
	}
	encoded := recoveryCodeEncoding.EncodeToString(append(append([]byte{}, recoverySecret...), recoveryCodeChecksum(recoverySecret)...))
	groups := make([]string, 0, len(encoded)/4)
	for i := 0; i < len(encoded); i += 4 {
		groups = append(groups, encoded[i:i+4])
	}
	return strings.Join(groups, "-"), recoverySecret, nil
}

func ParseRecoveryCode(code string) ([]byte, error) {
	characters := recoveryCodeInput.Replace(strings.ToUpper(code))
	if len(characters) != recoveryCodeEncoding.EncodedLen(RecoveryCodeSecretSize+recoveryCodeChecksumSize) {
		return nil, ErrMistypedRecoveryCode
	}
	decoded, err := recoveryCodeEncoding.DecodeString(characters)
	if err != nil || len(decoded) != RecoveryCodeSecretSize+recoveryCodeChecksumSize {
		return nil, ErrMistypedRecoveryCode
	}
	recoverySecret := decoded[:RecoveryCodeSecretSize]
	if !bytes.Equal(decoded[RecoveryCodeSecretSize:], recoveryCodeChecksum(recoverySecret)) {
		return nil, ErrMistypedRecoveryCode
	}
	return recoverySecret, nil
}
