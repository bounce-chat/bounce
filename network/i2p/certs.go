package i2p

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed i2pd/contrib/certificates/reseed/*.crt
var embeddedReseedCerts embed.FS

// ensureReseedCerts unpacks the embedded I2P reseed X.509 certificates into
// <routerDir>/certificates/reseed/ so libi2pd can cryptographically verify .su3
// reseed bundles on fresh installs without external data files.
func ensureReseedCerts(routerDir string) (string, error) {
	certsRoot := filepath.Join(routerDir, "certificates")
	reseedDir := filepath.Join(certsRoot, "reseed")
	if err := os.MkdirAll(reseedDir, 0700); err != nil {
		return "", err
	}
	// Create an empty family directory so libi2pd does not emit a startup warning
	// mentioning the local filesystem path on every boot.
	if err := os.MkdirAll(filepath.Join(certsRoot, "family"), 0700); err != nil {
		return "", err
	}

	entries, err := fs.ReadDir(embeddedReseedCerts, "i2pd/contrib/certificates/reseed")
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		dst := filepath.Join(reseedDir, entry.Name())
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		data, err := embeddedReseedCerts.ReadFile("i2pd/contrib/certificates/reseed/" + entry.Name())
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(dst, data, 0600); err != nil {
			return "", err
		}
	}
	return certsRoot, nil
}
