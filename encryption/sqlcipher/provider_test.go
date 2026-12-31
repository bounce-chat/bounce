package sqlcipher

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func rawKeyDSN(path string, key []byte) string {
	return path + "?_key=x'" + hex.EncodeToString(key) + "'"
}

func randomKey(t *testing.T, size int) []byte {
	t.Helper()
	b := make([]byte, size)
	_, err := rand.Read(b)
	assert.NoError(t, err)
	return b
}

func TestHybridSQLCipherProviderRoundTripRekeyAndTamperDetection(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hybrid.db")
	key1 := randomKey(t, KeySize)
	key2 := randomKey(t, KeySize)

	// 1. Create database under 64-byte hybrid key and verify provider/status.
	db, err := sql.Open("sqlite3", rawKeyDSN(dbPath, key1))
	assert.NoError(t, err)
	var provider, status string
	assert.NoError(t, db.QueryRow("PRAGMA cipher_provider").Scan(&provider))
	assert.Equal(t, ProviderName, provider)
	assert.NoError(t, db.QueryRow("PRAGMA cipher_status").Scan(&status))
	assert.Equal(t, "1", status)

	_, err = db.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)")
	assert.NoError(t, err)
	_, err = db.Exec("INSERT INTO notes (body) VALUES (?)", "super-secret-post-quantum-payload")
	assert.NoError(t, err)
	assert.NoError(t, db.Close())

	// 2. Ciphertext on disk must not contain SQLite header or plaintext.
	raw, err := os.ReadFile(dbPath)
	assert.NoError(t, err)
	assert.NotContains(t, string(raw), "SQLite format 3")
	assert.NotContains(t, string(raw), "super-secret-post-quantum-payload")

	// 3. Reopening with wrong key (either half flipped!) must fail.
	wrongChaChaHalf := append([]byte(nil), key1...)
	wrongChaChaHalf[0] ^= 0x01
	badDB, err := sql.Open("sqlite3", rawKeyDSN(dbPath, wrongChaChaHalf))
	assert.NoError(t, err)
	var count int
	assert.Error(t, badDB.QueryRow("SELECT count(*) FROM notes").Scan(&count))
	assert.NoError(t, badDB.Close())

	wrongAESHalf := append([]byte(nil), key1...)
	wrongAESHalf[32] ^= 0x01
	badDB2, err := sql.Open("sqlite3", rawKeyDSN(dbPath, wrongAESHalf))
	assert.NoError(t, err)
	assert.Error(t, badDB2.QueryRow("SELECT count(*) FROM notes").Scan(&count))
	assert.NoError(t, badDB2.Close())

	// 4. Reopening with right key reads data and passes integrity check + PRAGMA rekey.
	db, err = sql.Open("sqlite3", rawKeyDSN(dbPath, key1))
	assert.NoError(t, err)
	var body string
	assert.NoError(t, db.QueryRow("SELECT body FROM notes WHERE id = 1").Scan(&body))
	assert.Equal(t, "super-secret-post-quantum-payload", body)

	rows, err := db.Query("PRAGMA cipher_integrity_check")
	assert.NoError(t, err)
	assert.False(t, rows.Next(), "integrity check reported damaged pages")
	assert.NoError(t, rows.Close())

	var rekeyAns string
	assert.NoError(t, db.QueryRow(`PRAGMA rekey = "x'`+hex.EncodeToString(key2)+`'"`).Scan(&rekeyAns))
	assert.Equal(t, "ok", rekeyAns)
	assert.NoError(t, db.Close())

	// 5. After rekey, key1 fails and key2 opens cleanly.
	oldDB, err := sql.Open("sqlite3", rawKeyDSN(dbPath, key1))
	assert.NoError(t, err)
	assert.Error(t, oldDB.QueryRow("SELECT count(*) FROM notes").Scan(&count))
	assert.NoError(t, oldDB.Close())

	newDB, err := sql.Open("sqlite3", rawKeyDSN(dbPath, key2))
	assert.NoError(t, err)
	assert.NoError(t, newDB.QueryRow("SELECT body FROM notes WHERE id = 1").Scan(&body))
	assert.Equal(t, "super-secret-post-quantum-payload", body)
	assert.NoError(t, newDB.Close())

	// 6. Flipping a single byte in the encrypted DB must fail page MAC verification.
	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-10] ^= 0x80
	tamperedPath := filepath.Join(dir, "tampered.db")
	assert.NoError(t, os.WriteFile(tamperedPath, tampered, 0600))
	tDB, err := sql.Open("sqlite3", rawKeyDSN(tamperedPath, key1))
	assert.NoError(t, err)
	assert.Error(t, tDB.QueryRow("SELECT count(*) FROM notes").Scan(&count))
	assert.NoError(t, tDB.Close())
}
