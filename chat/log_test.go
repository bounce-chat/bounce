package chat

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	log "github.com/sirupsen/logrus"
)

type customPatternNetwork struct {
	*testnet
	name    string
	pattern *regexp.Regexp
}

func (c *customPatternNetwork) Name() string                   { return c.name }
func (c *customPatternNetwork) AddressPattern() *regexp.Regexp { return c.pattern }

// The log file on disk must not be a record of who we talk to.  Addresses are pseudonymised wherever they appear and
// fields carrying things people wrote are redacted, before a line is written.

func TestTheLogFileNamesNoAddresses(t *testing.T) {
	t.Parallel()
	aliceNet := newTestnet()
	bobNet := newTestnet()
	registerLogNetworks([]Network{aliceNet})
	alice := aliceNet.Address()
	bob := bobNet.Address()

	entry := log.WithFields(log.Fields{
		"peer":              alice,
		"encrypted_devices": alice + "," + bob,
		"some_new_field":    "introduced by " + bob,
		"count":             3,
	})
	entry.Message = "handling a frame from " + alice
	entry.Level = log.WarnLevel
	sanitised := sanitizeLogEntry(entry)
	line, err := nocolor.Format(sanitised)
	assert.NoError(t, err)
	text := string(line)

	assert.True(t, strings.HasPrefix(text, "time="), text)
	assert.True(t, strings.Contains(text, "level=warning"), "the level survives sanitising: "+text)
	assert.False(t, strings.Contains(text, alice), "an address in a known field is gone")
	assert.False(t, strings.Contains(text, bob), "and in a list, and in a field nobody listed, and in the message")
	assert.True(t, strings.Contains(text, "count=3"), "ordinary fields are untouched")

	// The same address always gets the same pseudonym within a run, so lines still correlate
	aliceName := addressPseudonym("testnet", alice)
	assert.Equal(t, 3, strings.Count(text, aliceName), "once in the peer field, once in the list, once in the message")
	assert.Equal(t, 2, strings.Count(text, addressPseudonym("testnet", bob)), "once in the list, once in the unlisted field")
	assert.NotEqual(t, aliceName, addressPseudonym("testnet", bob))

	// Console output is what live debugging uses and is left alone
	original, _ := nocolor.Format(entry)
	assert.True(t, strings.Contains(string(original), alice))
}

func TestSanitisingCanBeSwitchedOffForDebugging(t *testing.T) {
	t.Parallel()
	net := newTestnet()
	registerLogNetworks([]Network{net})
	address := net.Address()
	entry := log.WithFields(log.Fields{"peer": address, "name": "Samantha"})

	// Format the entry the way the hook would in each mode
	var scrubbedBuf, rawBuf bytes.Buffer
	scrubbedHook := &filehook{writer: &scrubbedBuf}
	rawHook := &filehook{unsanitized: true, writer: &rawBuf}

	assert.NoError(t, scrubbedHook.Fire(entry))
	assert.NoError(t, rawHook.Fire(entry))
	assert.False(t, strings.Contains(scrubbedBuf.String(), address))
	assert.True(t, strings.Contains(rawBuf.String(), address))
	assert.True(t, strings.Contains(rawBuf.String(), "Samantha"))
}

func TestTheLogFileCarriesNothingPeopleWrote(t *testing.T) {
	t.Parallel()
	entry := log.WithFields(log.Fields{
		"name":  "Samantha",
		"text":  "see you at the usual place",
		"alias": "Sam",
		"notes": "met at the conference",
		"id":    "not sensitive",
	})
	line, err := nocolor.Format(sanitizeLogEntry(entry))
	assert.NoError(t, err)
	text := string(line)
	for _, written := range []string{"Samantha", "usual place", "Sam\"", "conference"} {
		assert.False(t, strings.Contains(text, written))
	}
	assert.True(t, strings.Contains(text, "id=\"not sensitive\""))
	assert.Equal(t, 4, strings.Count(text, redactedLogValue))
}

func TestTheLogFilePseudonymizesRegisteredNetworksWithoutTouchingIDs(t *testing.T) {
	t.Parallel()
	tnet := newTestnet()
	customNet := &customPatternNetwork{
		testnet: tnet,
		name:    "customnet",
		pattern: regexp.MustCompile(`\b[a-z2-7]{52}\b`),
	}
	registerLogNetworks([]Network{tnet, customNet})

	addr56 := tnet.Address()
	addr52 := strings.Repeat("a2b3", 13)
	deviceID := NewID().String()

	entry := log.WithFields(log.Fields{
		"peer":      addr52,
		"other":     addr56,
		"device_id": deviceID,
	})
	entry.Message = "syncing customnet://" + addr52 + ":" + deviceID + ":secret over " + addr56
	entry.Level = log.InfoLevel

	line, err := nocolor.Format(sanitizeLogEntry(entry))
	assert.NoError(t, err)
	text := string(line)

	assert.False(t, strings.Contains(text, addr52), "registered 52-char network address must be pseudonymized: "+text)
	assert.False(t, strings.Contains(text, addr56), "registered 56-char network address must be pseudonymized: "+text)
	assert.True(t, strings.Contains(text, deviceID), "128-char hex device ID must stay intact: "+text)
	assert.Equal(t, 2, strings.Count(text, addressPseudonym("customnet", addr52)))
	assert.Equal(t, 2, strings.Count(text, addressPseudonym("testnet", addr56)))

	// An unrecognized/malformed value in the "address" field is still pseudonymized using the "network" field.
	rawAddr := "non-standard-address.example"
	fallbackEntry := log.WithFields(log.Fields{
		"network": "customnet",
		"address": rawAddr,
	})
	fallbackEntry.Level = log.WarnLevel
	fallbackLine, err := nocolor.Format(sanitizeLogEntry(fallbackEntry))
	assert.NoError(t, err)
	fallbackText := string(fallbackLine)
	assert.False(t, strings.Contains(fallbackText, rawAddr))
	assert.True(t, strings.Contains(fallbackText, addressPseudonym("customnet", rawAddr)))
}
