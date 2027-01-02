package i2p

import (
	"bytes"
	"errors"
	"os"

	"github.com/bounce-chat/bounce/encryption/symmetric"
	log "github.com/sirupsen/logrus"
)

// The I2P private key file is sealed with AES-256-GCM-ChaCha20-Poly1305 under this domain AAD
// so nothing else sealed by the engine's network key can be substituted for it.
const privateKeyFileDomain = "bounce-i2p-private-key"

func openSealedPrivateKey(sealed []byte, key []byte) ([]byte, error) {
	return symmetric.AES256GCMChaCha20Poly1305.Open(key, sealed, []byte(privateKeyFileDomain))
}

// writeSealedPrivateKey seals raw private key bytes and atomically replaces privateKeyFile after
// syncing and verifying that the written file decrypts back identically.
func writeSealedPrivateKey(privateKeyFile string, privateKey []byte, key []byte) error {
	sealed, err := symmetric.AES256GCMChaCha20Poly1305.Seal(key, privateKey, []byte(privateKeyFileDomain))
	if err != nil {
		return err
	}

	temporaryFile := privateKeyFile + ".tmp"
	err = os.Remove(temporaryFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(temporaryFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(sealed)
	if err != nil {
		file.Close()
		os.Remove(temporaryFile)
		return err
	}
	err = file.Sync()
	if err != nil {
		file.Close()
		os.Remove(temporaryFile)
		return err
	}
	err = file.Close()
	if err != nil {
		os.Remove(temporaryFile)
		return err
	}

	written, err := os.ReadFile(temporaryFile)
	if err != nil {
		os.Remove(temporaryFile)
		return err
	}
	reopened, err := openSealedPrivateKey(written, key)
	if err != nil {
		os.Remove(temporaryFile)
		return err
	}
	if !bytes.Equal(reopened, privateKey) {
		os.Remove(temporaryFile)
		return errors.New("the encrypted I2P private key read back differently from how it was written")
	}
	return os.Rename(temporaryFile, privateKeyFile)
}

func loadOrGenerateIdentity(keyDirectory string, key []byte) *Identity {
	privateKeyFile := keyDirectory + "/private_key"
	stored, err := os.ReadFile(privateKeyFile)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.WithFields(log.Fields{
				"path":  privateKeyFile,
				"error": err.Error(),
			}).Fatal("cannot read the I2P private key")
		}

		log.WithFields(log.Fields{
			"path": privateKeyFile,
		}).Debug("no I2P private key found, generating a new identity")
		id, err := GenerateIdentity()
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("error generating I2P identity")
		}
		if err := writeSealedPrivateKey(privateKeyFile, id.PrivateKeys, key); err != nil {
			log.WithFields(log.Fields{
				"path":  privateKeyFile,
				"error": err.Error(),
			}).Fatal("error writing I2P private key")
		}
		return id
	}

	raw := stored
	if len(stored) == PrivateKeySize {
		if err := writeSealedPrivateKey(privateKeyFile, raw, key); err != nil {
			log.WithFields(log.Fields{
				"path":  privateKeyFile,
				"error": err.Error(),
			}).Error("the I2P private key could not be encrypted and is still stored in the clear")
		}
	} else {
		raw, err = openSealedPrivateKey(stored, key)
		if err != nil || len(raw) != PrivateKeySize {
			log.WithFields(log.Fields{
				"path":     privateKeyFile,
				"size":     len(stored),
				"expected": PrivateKeySize,
			}).Fatal("the I2P private key file is neither a key of the expected size nor one encrypted for this install")
		}
	}

	id, err := ParseIdentity(raw)
	if err != nil {
		log.WithFields(log.Fields{
			"path":  privateKeyFile,
			"error": err.Error(),
		}).Fatal("the I2P private key file is not a usable identity")
	}
	return id
}

func rekeyPrivateKey(configDirectory string, previousKey []byte, key []byte) error {
	privateKeyFile := configDirectory + "/i2p/keys/private_key"
	stored, err := os.ReadFile(privateKeyFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(stored) == PrivateKeySize {
		return nil
	}
	if _, err := openSealedPrivateKey(stored, key); err == nil {
		return nil
	}
	raw, err := openSealedPrivateKey(stored, previousKey)
	if err != nil {
		return errors.New("the I2P private key file opens under neither key")
	}
	return writeSealedPrivateKey(privateKeyFile, raw, key)
}
