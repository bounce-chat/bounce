package platform

import (
	"os"
	"runtime"
	"testing"

	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
)

var testID = uuid.New()

func GetConfigDirectory() string {
	var configDirectory string
	if testing.Testing() {
		configDirectory = os.TempDir() + "/bounce-test-" + testID.String()
	} else if runtime.GOOS == "android" {
		configDirectory = "/data/data/chat.bounce/bounce"
	} else {
		configDir, err := os.UserConfigDir()
		if err != nil {
			log.WithFields(log.Fields{
				"at":    "configDirectory",
				"error": err.Error(),
			}).Fatal("error getting user config directory")
		}
		configDirectory = configDir + "/bounce"
	}

	err := os.MkdirAll(configDirectory+"/blobs/", 0700)
	if err != nil {
		log.WithFields(log.Fields{
			"path":  configDirectory,
			"error": err.Error(),
		}).Fatal("error creating config directory")
	}

	return configDirectory
}

func GetEncryptedConfigDirectory() string {
	var configDirectory string
	if testing.Testing() {
		configDirectory = os.TempDir() + "/bounce-encrypted-test-" + testID.String()
	} else if runtime.GOOS == "android" {
		configDirectory = "/data/data/chat.bounce/bounce-encrypted"
	} else {
		configDir, err := os.UserConfigDir()
		if err != nil {
			log.WithFields(log.Fields{
				"at":    "configDirectory",
				"error": err.Error(),
			}).Fatal("error getting user config directory")
		}
		configDirectory = configDir + "/bounce-encrypted"
	}

	err := os.MkdirAll(configDirectory+"/blobs/", 0700)
	if err != nil {
		log.WithFields(log.Fields{
			"path":  configDirectory,
			"error": err.Error(),
		}).Fatal("error creating config directory")
	}

	return configDirectory
}
