package chat

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/DeRuina/timberjack"
	log "github.com/sirupsen/logrus"
)

const redactedLogValue = "[redacted]"

var unsanitizedLogs = os.Getenv("UNSANITIZED_LOGS") == "true"
var nocolor = log.TextFormatter{DisableColors: true}

type logAddressPattern struct {
	network string
	pattern *regexp.Regexp
}

var (
	logAddressPatternsMutex sync.RWMutex
	logAddressPatterns      []logAddressPattern
)

// registerLogNetworks records each configured network's AddressPattern so log sanitization
// pseudonymizes addresses for every overlay network without hardcoding network formats in chat.
func registerLogNetworks(networks []Network) {
	logAddressPatternsMutex.Lock()
	defer logAddressPatternsMutex.Unlock()

	changed := false
	for _, n := range networks {
		if n == nil || n.Name() == "" {
			continue
		}
		p := n.AddressPattern()
		if p == nil {
			continue
		}
		name := n.Name()
		found := false
		for i := range logAddressPatterns {
			if logAddressPatterns[i].network == name {
				logAddressPatterns[i].pattern = p
				found = true
				break
			}
		}
		if !found {
			logAddressPatterns = append(logAddressPatterns, logAddressPattern{
				network: name,
				pattern: p,
			})
			changed = true
		}
	}
	if changed {
		sort.Slice(logAddressPatterns, func(i, j int) bool {
			return logAddressPatterns[i].network < logAddressPatterns[j].network
		})
	}
}

// The log file's name is set by installLogHooks, from the config directory of the first engine opened in the process
var logfile = &timberjack.Logger{
	FileMode:           0600,
	MaxAge:             3,
	Compression:        "none",
	LocalTime:          true,
	RotateAt:           []string{"00:00", "12:00"},
	BackupTimeFormat:   "2006-01-02-15-04-05",
	AppendTimeAfterExt: true,
}

var sensitiveLogFields = map[string]bool{
	"name":             true,
	"text":             true,
	"alias":            true,
	"notes":            true,
	"path":             true,
	"source":           true,
	"destination_path": true,
	"file":             true,
}

type sanitizingFormatter struct {
	inner log.Formatter
}

func (f *sanitizingFormatter) Format(e *log.Entry) ([]byte, error) {
	if !unsanitizedLogs {
		e = sanitizeLogEntry(e)
	}
	return f.inner.Format(e)
}

type gormLogWriter struct{}

func (gormLogWriter) Printf(format string, v ...interface{}) {
	log.Warn(fmt.Sprintf(format, v...))
}

var pseudonymKey = func() []byte {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating log pseudonym key")
	}
	return key
}()

func addressPseudonym(network, address string) string {
	hasher := newHasher()
	hasher.Write(pseudonymKey)
	hasher.Write([]byte(address))
	prefix := network
	if prefix == "" {
		prefix = "addr"
	}
	return prefix + "~" + hex.EncodeToString(hasher.Sum(nil))[:8]
}

func snapshotLogAddressPatterns() []logAddressPattern {
	logAddressPatternsMutex.RLock()
	out := make([]logAddressPattern, len(logAddressPatterns))
	copy(out, logAddressPatterns)
	logAddressPatternsMutex.RUnlock()
	return out
}

func sanitizeLogTextWithNetwork(text, preferredNetwork string, patterns []logAddressPattern) string {
	if preferredNetwork != "" {
		for _, p := range patterns {
			if p.network == preferredNetwork {
				netName := p.network
				text = p.pattern.ReplaceAllStringFunc(text, func(match string) string {
					return addressPseudonym(netName, match)
				})
				break
			}
		}
	}
	for _, p := range patterns {
		if p.network == preferredNetwork {
			continue
		}
		netName := p.network
		text = p.pattern.ReplaceAllStringFunc(text, func(match string) string {
			return addressPseudonym(netName, match)
		})
	}
	return text
}

func sanitizeLogText(text string) string {
	return sanitizeLogTextWithNetwork(text, "", snapshotLogAddressPatterns())
}

func sanitizeLogEntry(e *log.Entry) *log.Entry {
	patterns := snapshotLogAddressPatterns()
	preferredNetwork, _ := e.Data["network"].(string)

	// Dup copies the time, caller and fields but not the level or the message, and a zero level is panic
	sanitised := e.Dup()
	sanitised.Level = e.Level
	sanitised.Message = sanitizeLogTextWithNetwork(e.Message, preferredNetwork, patterns)
	for key, value := range e.Data {
		if sensitiveLogFields[key] {
			sanitised.Data[key] = redactedLogValue
			continue
		}
		raw := fmt.Sprint(value)
		cleaned := sanitizeLogTextWithNetwork(raw, preferredNetwork, patterns)
		if key == "address" && raw != "" && cleaned == raw {
			cleaned = addressPseudonym(preferredNetwork, raw)
		}
		sanitised.Data[key] = cleaned
	}
	return sanitised
}

type filehook struct {
	unsanitized bool
	writer      io.Writer
}

func (h *filehook) Levels() []log.Level {
	return log.AllLevels
}

func (h *filehook) Fire(e *log.Entry) error {
	if !unsanitizedLogs && !h.unsanitized {
		e = sanitizeLogEntry(e)
	}
	line, err := nocolor.Format(e)
	if err == nil {
		w := h.writer
		if w == nil {
			w = logfile
		}
		w.Write(line)
	}
	return nil
}

// The process is shutting down once at least one engine has begun to and none remains that has not.  Shutdown gives
// up waiting on each of its stages after a couple of seconds, so work it left behind keeps running into a closed
// database, and the convention that a database error is Fatal would turn a clean quit into an exit(1) from whichever
// straggler got there first.  Rather than teaching every path in the engine to notice a shutdown, the hook below
// catches the Fatal itself.
//
// These counts are process-wide where Bounce.shutdownStarted is per engine, because a logrus hook cannot tell which
// engine logged.  In production one engine runs per process and the two views always agree; in a test binary several
// engines share a process, and counting is what keeps one engine's shutdown from muffling a real Fatal in another.
var runningEngines atomic.Int32
var engineShutdowns atomic.Int32

func processShuttingDown() bool {
	return engineShutdowns.Load() > 0 && runningEngines.Load() == 0
}

var logHooksInstalled sync.Once

// installLogHooks registers the engine's logrus hooks once per process.  Both are stateless and write to package-level
// state, so every engine opened in a process, test binaries included, shares the same two, and the log file lives in
// the config directory of the first of them.  The shutdown hook goes first so that a Fatal during shutdown reaches the
// log file as the warning it is turned into.
func installLogHooks(configDirectory string) {
	logHooksInstalled.Do(func() {
		if os.Getenv("REPORT_CALLER") == "true" {
			log.SetReportCaller(true)
		}
		if os.Getenv("DEBUG") == "true" {
			log.SetLevel(log.DebugLevel)
		} else {
			log.SetLevel(log.InfoLevel)
		}
		logfile.Filename = configDirectory + "/bounce-log.txt"
		log.SetFormatter(&sanitizingFormatter{inner: log.StandardLogger().Formatter})
		log.AddHook(&shutdownFatalHook{})
		log.AddHook(&filehook{})
	})
}

// A shutdownFatalHook turns a Fatal logged after shutdown has begun into a warning and then parks the goroutine that
// logged it.  Hooks run on the logging goroutine before the entry is written and before Fatal calls Exit, so the
// line never appears as fatal and the process is never exited from here; it ends when Shutdown returns.  The
// goroutine was about to end the process anyway, so nothing is lost by never letting it continue.
type shutdownFatalHook struct{}

func (h *shutdownFatalHook) Levels() []log.Level {
	return []log.Level{log.FatalLevel}
}

func (h *shutdownFatalHook) Fire(e *log.Entry) error {
	if !processShuttingDown() {
		return nil
	}
	log.WithFields(e.Data).WithField("during_shutdown", true).Warn(e.Message)
	select {}
}
