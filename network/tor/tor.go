package tor

import (
	"bytes"
	"container/list"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/encryption/symmetric"
	arti "github.com/bounce-chat/bounce/network/tor/go-arti"
	log "github.com/sirupsen/logrus"
)

// torLock guards the online flag, which the status watcher updates and the
// callbacks read.
var torLock sync.Mutex

var handshakeNonceSize = 32

var handshakeDomain = "bounce-handshake"
var handshakeRoleDialer = byte(0x00)
var handshakeRoleListener = byte(0x01)

// restartWaitLimit bounds how long Accept and Dial will wait for a restart to
// finish. It exists only so a restart that never completes cannot wedge the
// accept loop forever; callers get a non-fatal error and come straight back.
const restartWaitLimit = 4 * time.Minute

// bootstrapTimeout bounds how long a restart waits for Tor to come back.
//
// Without it the wait is unbounded: Bootstrap returns only when the client is
// ready, the client is closed, or the context is done, so with no internet it
// never returns at all - holding restartMutex, leaving the session nil, and
// removing the caller's chance to try again later. A warm bootstrap takes
// about a second and a cold one a few, so anything past a minute already means
// the network is down; three gives generous headroom while still fitting
// inside the caller's retry interval.
const bootstrapTimeout = 3 * time.Minute

// errNetworkRestarting is returned, non-fatally, while the Tor client is being
// replaced. Callers should retry rather than treat it as a failure.
var errNetworkRestarting = errors.New("network is restarting")

// errNetworkStopped is returned once Shutdown has begun.
var errNetworkStopped = errors.New("network is stopped")

// errListenerClosed is returned when a session's listener has gone away for a
// reason that is neither a shutdown nor a restart.
var errListenerClosed = errors.New("listener closed")

// handshakeTimeout bounds the whole three-flight exchange.
//
// It is absolute rather than per-read on purpose: re-arming before each flight
// would let a peer that stalls just under the limit on every one of them hold
// the connection for a multiple of it, which is the same wedge in slow motion.
// A var rather than a const so tests can shorten it; nothing else reassigns it.
var handshakeTimeout = 30 * time.Second

// handshakeFirstFlightTimeout bounds how long an inbound peer may stay silent
// before sending its opening address and nonce.  An honest dialer writes both
// immediately once connected; keeping this short inside handshakeTimeout stops
// silent connections from holding handshake slots for the whole budget.
// A var rather than a const so tests can shorten it; nothing else reassigns it.
var handshakeFirstFlightTimeout = 5 * time.Second

// How long a dial may take before it is abandoned.  A rendezvous that has not completed in this time is not going to,
// and without a bound every dial goroutine lives as long as Arti takes to give up on its own.
const dialTimeout = 90 * time.Second

// acceptQueueDepth is how many completed handshakes may wait for Accept to
// collect them. Past this the workers block, which is backpressure rather than
// loss: nothing is dropped, the pump simply stops taking new connections.
const acceptQueueDepth = 64

// maxConcurrentHandshakes caps the goroutines an inbound flood can create. Each
// costs one socket for at most handshakeTimeout, so this bounds the damage to a
// known number of stalled slots instead of an unbounded number.
const maxConcurrentHandshakes = 256

// session is one generation of the Tor client and the listener published on it.
//
// Restarting builds a whole new session and swaps it in, so a caller either
// sees a matched client/listener generation or none at all. Everything that
// touches Tor goes through awaitSession to get one.
type session struct {
	client *arti.Client

	// accepted carries connections whose handshake has already completed. The
	// pump is the only writer and Accept the only reader, so Accept blocks on a
	// queue rather than on a handshake: one peer that connects and never speaks
	// no longer stalls every other inbound connection.
	//
	// It is closed when the pump exits, which is how Accept tells "this
	// listener is finished" from "nothing has arrived yet".
	accepted chan *torNetworkConnection

	// stopping is closed by the pump once its listener is gone, releasing any
	// worker still trying to hand over a connection nobody will collect.
	stopping chan struct{}

	// canaryAccepted carries the accepting end of this session's canary, the
	// connection it makes to its own address (see liveness.go). The pump routes
	// a connection from our own address here instead of to accepted, so the
	// engine never sees it.
	canaryAccepted chan *torNetworkConnection

	// listenStarted is guarded by Network.sessionMutex and ensures the hidden
	// service (with its accept pump, reachability watcher and canary) is started
	// at most once for this session.
	listenStarted bool
}

type Network struct {
	// DeferHiddenService starts Tor in outbound-only mode: Bootstrap runs and
	// Dial works normally, while hidden-service publication, inbound Accept and
	// the liveness canary are held back until PublishHiddenService is called.
	// Intended for short background polls that only dial sync devices so they do
	// not spend circuits publishing an onion service unless the user opens the
	// app. Read and updated under sessionMutex once Start begins.
	DeferHiddenService bool

	routerDirectory string
	keyDirectory    string
	callbacks       chat.NetworkCallbacks
	publicKey       ed25519.PublicKey
	privateKey      []byte
	address         string
	online          bool
	shutdown        bool
	shutdownMutex   sync.Mutex

	// sessionMutex guards session, ready, DeferHiddenService and session.listenStarted.
	// session is nil whenever there is no usable client, which is the case during a restart.
	//
	// ready is the readiness signal, and it works the way closed channels do:
	// while it is OPEN, receiving from it blocks, so waiters park. Closing it
	// releases every waiter at once, permanently. So a restart installs a fresh
	// open channel to make callers wait, and closing it is what says "go".
	// Signalling this way rather than polling a flag is what keeps the accept
	// loop from spinning while the network is down.
	sessionMutex sync.RWMutex
	session      *session
	ready        chan struct{}

	// listenStarter overrides startHiddenService in tests so deferred-publish
	// transitions can be exercised without a live Tor client.
	listenStarter func(*session)

	// restartMutex serialises restarts.
	restartMutex sync.Mutex

	// stopped is closed by Shutdown, releasing Start.
	stopped     chan struct{}
	stoppedOnce sync.Once

	// lastPeerRead is when a peer connection last read a byte, as UnixNano; the
	// canary's own traffic is excluded.  lastInboundAccept is when our listener
	// last accepted a raw connection and activeHandshakes tracks how many
	// inbound handshakes are currently in flight; either proves the hidden
	// service is reachable and busy rather than dead.  recovering serialises
	// recoveries and restartBackoff is the pause before the next restart of a
	// session whose canary never connected. See liveness.go.
	lastPeerRead      atomic.Int64
	lastInboundAccept atomic.Int64
	activeHandshakes  atomic.Int64
	recovering        atomic.Bool
	// descriptorPublished records that the current session's descriptor has been seen going up, so that the first
	// publication of each session is reported once and the next session's is reported again
	descriptorPublished atomic.Bool
	restartBackoff      atomic.Int64
}

// readyChannel returns the current readiness gate, creating it on first use.
func (bounceTor *Network) readyChannel() chan struct{} {
	bounceTor.sessionMutex.Lock()
	defer bounceTor.sessionMutex.Unlock()
	if bounceTor.ready == nil {
		bounceTor.ready = make(chan struct{})
	}
	return bounceTor.ready
}

// awaitSession blocks until a usable session exists, and is the only way to get
// at the client or the onion service.
//
// It blocks rather than failing fast on purpose: the accept loop retries a
// non-fatal error immediately with no backoff, so returning straight away
// during a restart would spin a core until the restart finished.
func (bounceTor *Network) awaitSession() (*session, error) {
	for {
		bounceTor.sessionMutex.RLock()
		current, ready := bounceTor.session, bounceTor.ready
		bounceTor.sessionMutex.RUnlock()

		if current != nil {
			return current, nil
		}
		if ready == nil {
			ready = bounceTor.readyChannel()
		}

		select {
		case <-ready:
			// A restart finished. Re-read: it may have succeeded, in which case
			// the next pass returns the new session.
		case <-bounceTor.stopChannel():
			return nil, errNetworkStopped
		case <-time.After(restartWaitLimit):
			return nil, errNetworkRestarting
		}
	}
}

// peekSession returns the current session without waiting, for callers that
// have something useful to do when Tor is unavailable.
func (bounceTor *Network) peekSession() *session {
	bounceTor.sessionMutex.RLock()
	defer bounceTor.sessionMutex.RUnlock()
	return bounceTor.session
}

// superseded reports whether s has already been replaced, which is how Accept
// and Dial tell "the network is restarting under me" from a real failure.
func (bounceTor *Network) superseded(s *session) bool {
	bounceTor.sessionMutex.RLock()
	defer bounceTor.sessionMutex.RUnlock()
	return bounceTor.session != s
}

// shuttingDown reports whether Shutdown has been entered.
func (bounceTor *Network) shuttingDown() bool {
	bounceTor.shutdownMutex.Lock()
	defer bounceTor.shutdownMutex.Unlock()
	return bounceTor.shutdown
}

// stopChannel returns the channel closed on shutdown, creating it on first use
// so a zero-value Network still works.
func (bounceTor *Network) stopChannel() chan struct{} {
	bounceTor.shutdownMutex.Lock()
	defer bounceTor.shutdownMutex.Unlock()
	if bounceTor.stopped == nil {
		bounceTor.stopped = make(chan struct{})
	}
	return bounceTor.stopped
}

func (bounceTor *Network) loadConfig(configDirectory string, key []byte) {
	bounceTor.routerDirectory = configDirectory + "/tor/router"
	bounceTor.keyDirectory = configDirectory + "/tor/keys"

	// Create the router directory if needed
	err := os.MkdirAll(bounceTor.routerDirectory, 0700)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating tor router directory")
	}

	// Create the key directory if needed
	err = os.MkdirAll(bounceTor.keyDirectory, 0700)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating tor key directory")
	}

	// Load or create the keypair for the hidden service
	pubkey, privkey := bounceTor.hiddenServiceKey(key)
	bounceTor.publicKey = pubkey
	bounceTor.privateKey = privkey
	if id, err := arti.OnionIDFromPublicKey(pubkey); err == nil {
		bounceTor.address = id
	}
}

// hiddenServiceKey loads the hidden service identity from the key directory, generating one on the first run.  Only
// the private key is stored: it is the 64-byte expanded ed25519 secret, and the public key is derived from it on
// every load, which gives the same key every time and leaves one file to keep safe.
//
// The file holds the private key sealed under the key the engine supplies.  A file of exactly the private key's size
// is the key itself, written in the clear before identities were encrypted, which a sealed key can never be mistaken
// for because sealing makes it longer: it is used as it is and sealed for the next start.  A file that is neither is
// refused with a fatal error rather than worked around, since it is the user's identity and only they can decide what
// to do with a damaged copy.
func (bounceTor *Network) hiddenServiceKey(key []byte) (ed25519.PublicKey, []byte) {
	privateKeyFile := bounceTor.keyDirectory + "/private_key"
	stored, err := os.ReadFile(privateKeyFile)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.WithFields(log.Fields{
				"path":  privateKeyFile,
				"error": err.Error(),
			}).Fatal("cannot read the hidden service private key")
		}

		// This is a first run.  Generate the identity here rather than letting Tor do it when the service is first
		// published: the address and the signing key are needed as soon as the engine starts, for creating a profile,
		// and the service is not published until Tor has finished bootstrapping.
		log.WithFields(log.Fields{
			"path": privateKeyFile,
		}).Debug("no hidden service private key found, generating a new identity")
		publicKey, privateKey := generateHiddenServiceKey()
		if err := writeSealedPrivateKey(privateKeyFile, privateKey, key); err != nil {
			log.WithFields(log.Fields{
				"path":  privateKeyFile,
				"error": err.Error(),
			}).Fatal("error writing private key")
		}
		return publicKey, privateKey
	}

	privateKey := stored
	if len(stored) == arti.PrivateKeySize {
		// The plaintext file stays in place if sealing fails, and the next start tries again
		if err := writeSealedPrivateKey(privateKeyFile, privateKey, key); err != nil {
			log.WithFields(log.Fields{
				"path":  privateKeyFile,
				"error": err.Error(),
			}).Error("the hidden service private key could not be encrypted and is still stored in the clear")
		}
	} else {
		privateKey, err = openSealedPrivateKey(stored, key)
		if err != nil || len(privateKey) != arti.PrivateKeySize {
			log.WithFields(log.Fields{
				"path":     privateKeyFile,
				"size":     len(stored),
				"expected": arti.PrivateKeySize,
			}).Fatal("the hidden service private key file is neither a key of the expected size nor one encrypted for this install")
		}
	}
	publicKey, err := arti.PublicKeyFromPrivate(privateKey)
	if err != nil {
		log.WithFields(log.Fields{
			"path":  privateKeyFile,
			"error": err.Error(),
		}).Fatal("the hidden service private key file is not a usable key")
	}
	return publicKey, privateKey
}

// The private key file is sealed with AES-256-GCM-ChaCha20-Poly1305, with this as associated data so that nothing else
// the engine's key might ever seal can be put in the file's place
var privateKeyFileDomain = "bounce-tor-private-key"

func openSealedPrivateKey(sealed []byte, key []byte) ([]byte, error) {
	return symmetric.AES256GCMChaCha20Poly1305.Open(key, sealed, []byte(privateKeyFileDomain))
}

// writeSealedPrivateKey seals the private key and puts it in place of whatever the file held.  The file is the
// user's identity, so the sealed key is written beside it, synced, and read back and opened again before it is
// renamed over the old file.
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
		return errors.New("the encrypted private key read back differently from how it was written")
	}
	return os.Rename(temporaryFile, privateKeyFile)
}

// generateHiddenServiceKey makes a fresh onion service identity in the form Arti and C Tor both use: the 64-byte
// expanded ed25519 secret, which is SHA-512 of a random seed with the scalar half clamped.  The seed itself is
// never kept, which is also how C Tor stores these keys, so there is nothing else to persist.
func generateHiddenServiceKey() (ed25519.PublicKey, []byte) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating hidden service key")
	}
	expanded := sha512.Sum512(seed)
	expanded[0] &= 248
	expanded[31] &= 127
	expanded[31] |= 64
	privateKey := expanded[:]

	publicKey, err := arti.PublicKeyFromPrivate(privateKey)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("generated hidden service key is not usable")
	}
	return publicKey, privateKey
}

func (bounceTor *Network) Load(configDirectory string, key []byte) {
	bounceTor.loadConfig(configDirectory, key)
}

// Rekey seals the identity file under a new key, for when the engine replaces the key it derives for the transport.
// It runs before Load and is safe to repeat.  A file that already opens under the new key is left alone, and so is
// whatever Load deals with itself: no file at all, or a key still stored in the clear.
func (bounceTor *Network) Rekey(configDirectory string, previousKey []byte, key []byte) error {
	privateKeyFile := configDirectory + "/tor/keys/private_key"
	stored, err := os.ReadFile(privateKeyFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(stored) == arti.PrivateKeySize {
		return nil
	}

	_, err = openSealedPrivateKey(stored, key)
	if err == nil {
		return nil
	}
	privateKey, err := openSealedPrivateKey(stored, previousKey)
	if err != nil {
		return errors.New("the hidden service private key file opens under neither key")
	}
	return writeSealedPrivateKey(privateKeyFile, privateKey, key)
}

func (bounceTor *Network) Start(callbacks chat.NetworkCallbacks) {
	bounceTor.callbacks = callbacks
	log.Info("connecting to the Tor network")

	// Route Arti's own logs here, so bootstrap and publication are visible in
	// the application log rather than only on stderr.
	bounceTor.forwardTorLogs()

	s, err := bounceTor.openFirstSession(bounceTor.openSession)
	if err != nil {
		bounceTor.startupFailed(err, "failed to start TOR")
		return
	}
	listening := s.listenStarted
	if !bounceTor.publishSession(s) {
		return
	}

	// Only now report connectivity. NetworkOnline is what starts the accept
	// loop and outbound dials, so announcing it any earlier hands out a session
	// that does not yet exist.
	go bounceTor.watchOnlineStatus(s)

	// Watch the session from the inside once the hidden service is published:
	// Arti never reports that the network went away, so the canary finds out by
	// connecting to our own address. When the hidden service is deferred, the
	// canary starts when PublishHiddenService runs.
	if listening {
		go bounceTor.runCanary(s)
	}

	// Start blocks for the lifetime of the network, as it did before, but
	// returns on shutdown rather than leaving the goroutine parked forever.
	<-bounceTor.stopChannel()
}

// openFirstSession opens the session Start publishes, and waits out an internet connection that is not there yet.
//
// A bootstrap that runs out of time is not a failure to start.  It is what a laptop opened away from its network
// sees, and a phone in flight mode, and a relay that boots faster than its router after a power cut, and ending the
// process there leaves the last of those down for good.  So it is retried every restartInterval for as long as it
// takes, the way a restart that cannot bootstrap is.  Any other error is returned at once, because trying again does
// not fix a state directory that cannot be opened or a service that cannot be created.
func (bounceTor *Network) openFirstSession(open func() (*session, error)) (*session, error) {
	for {
		s, err := open()
		if !errors.Is(err, context.DeadlineExceeded) {
			return s, err
		}
		if bounceTor.routerDirectory != "" {
			os.RemoveAll(bounceTor.routerDirectory)
		}
		log.WithFields(log.Fields{
			"error": err.Error(),
			"wait":  restartInterval.String(),
		}).Info("tor could not bootstrap, retrying")
		if !bounceTor.sleepUnless(restartInterval, nil) {
			return nil, errNetworkStopped
		}
	}
}

// openSession brings up a Tor client and publishes the hidden service on it.
//
// Shared by Start and Restart, which is why it reports errors rather than
// calling startupFailed: each decides for itself what a failure means.  At
// startup only a bootstrap that ran out of time is retried and anything else
// is fatal, and during a restart every failure means we try again later.
func (bounceTor *Network) openSession() (*session, error) {
	// Keep Arti's cached state intact on a clean start so startup and scheduled
	// polls can bootstrap quickly from disk.  The directory is cleared only on
	// Restart or after a timed-out initial bootstrap.
	os.MkdirAll(bounceTor.routerDirectory, 0700)

	client, err := arti.Open(arti.Config{DataDir: bounceTor.routerDirectory})
	if err != nil {
		return nil, err
	}

	// Bound the bootstrap, and abandon it immediately if the app starts
	// shutting down. Shutdown cannot close this client for us: it only closes
	// the published session, and during a restart there is none.
	ctx, cancel := context.WithTimeout(context.Background(), bootstrapTimeout)
	defer cancel()
	go func() {
		select {
		case <-bounceTor.stopChannel():
			cancel()
		case <-ctx.Done():
		}
	}()

	// Report bootstrap progress while it runs. This only logs; connectivity is
	// announced later, once the hidden service can actually accept.
	stopProgress := bounceTor.logProgress(client, "bootstrapping tor")
	err = client.Bootstrap(ctx)
	stopProgress()
	if err != nil {
		client.Close()
		return nil, err
	}
	log.Info("connected to the Tor network")

	s := &session{
		client:         client,
		accepted:       make(chan *torNetworkConnection, acceptQueueDepth),
		stopping:       make(chan struct{}),
		canaryAccepted: make(chan *torNetworkConnection, 1),
	}

	if bounceTor.hiddenServiceDeferred() {
		log.Info("tor ready in outbound-only mode (hidden service deferred)")
		return s, nil
	}

	// Create an onion service to listen on any port but show as 80.
	//
	// NoWait deliberately: the listener accepts as soon as it exists, and
	// connections simply do not arrive until the descriptor is up. Blocking on
	// reachability instead would delay startup by minutes, because Arti reports
	// the service as bootstrapping until its introduction points settle, long
	// after the descriptor has been published.
	//
	// The stored private key is reused, so a restart republishes at the same
	// .onion address and peers reach us where they already expect to.
	onion, err := bounceTor.listenOn(ctx, client)
	if err != nil {
		client.Close()
		return nil, err
	}
	s.listenStarted = true

	// Run handshakes off the accept path. The pump belongs to this session, so
	// a restart replaces the listener and its queue together and Accept keeps
	// telling shutdown, restart and real failure apart exactly as before.
	go bounceTor.acceptPump(s, onion)

	// Report reachability when it arrives, without holding startup for it.
	go bounceTor.reportWhenReachable(onion)

	log.WithFields(log.Fields{
		"id": onion.ID(),
	}).Info("published hidden service")

	return s, nil
}

func (bounceTor *Network) hiddenServiceDeferred() bool {
	bounceTor.sessionMutex.RLock()
	defer bounceTor.sessionMutex.RUnlock()
	return bounceTor.DeferHiddenService
}

func (bounceTor *Network) listenOn(ctx context.Context, client *arti.Client) (*arti.OnionService, error) {
	return client.Listen(ctx, arti.OnionConfig{
		PrivateKey: bounceTor.privateKey,
		Ports:      []int{80},
		NoWait:     true,
	})
}

// PublishHiddenService ends outbound-only mode and publishes the hidden service
// (along with its accept pump, reachability watcher and liveness canary) on the
// live Tor client without restarting Tor. Safe to call before Start, during
// bootstrap, after bootstrap, or more than once.
func (bounceTor *Network) PublishHiddenService() {
	bounceTor.sessionMutex.Lock()
	bounceTor.DeferHiddenService = false
	s := bounceTor.session
	startNow := s != nil && (s.client != nil || bounceTor.listenStarter != nil) && !s.listenStarted && !bounceTor.shuttingDown()
	if startNow {
		s.listenStarted = true
	}
	bounceTor.sessionMutex.Unlock()

	if startNow {
		go bounceTor.launchHiddenService(s)
	}
}

func (bounceTor *Network) launchHiddenService(s *session) {
	if bounceTor.listenStarter != nil {
		bounceTor.listenStarter(s)
		return
	}
	bounceTor.startHiddenService(s)
}

func (bounceTor *Network) startHiddenService(s *session) {
	ctx, cancel := context.WithTimeout(context.Background(), bootstrapTimeout)
	defer cancel()
	go func() {
		select {
		case <-bounceTor.stopChannel():
			cancel()
		case <-ctx.Done():
		}
	}()

	onion, err := bounceTor.listenOn(ctx, s.client)
	if err != nil {
		if bounceTor.shuttingDown() || bounceTor.superseded(s) {
			s.closeChannels()
			return
		}
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Warn("failed to publish deferred hidden service, restarting tor")
		bounceTor.sessionMutex.Lock()
		if bounceTor.session == s {
			s.listenStarted = false
		}
		bounceTor.sessionMutex.Unlock()
		go bounceTor.Restart()
		return
	}

	go bounceTor.acceptPump(s, onion)
	go bounceTor.reportWhenReachable(onion)
	go bounceTor.runCanary(s)

	log.WithFields(log.Fields{
		"id": onion.ID(),
	}).Info("published hidden service")
}

// closeChannels wakes any Accept parked on a session that never started an acceptPump.
func (s *session) closeChannels() {
	if s.stopping != nil {
		close(s.stopping)
	}
	if s.accepted != nil {
		close(s.accepted)
	}
}

// publishSession makes a session visible to Accept and Dial and releases anyone
// waiting on the readiness gate.
//
// A session that finished opening after Shutdown began is closed instead of
// installed, and false is returned: Shutdown takes away whatever session it
// finds and never looks again, so a session published after that point would
// run, with its accept pump and status watcher, for the rest of the process.
// The check is made under the same lock Shutdown takes the session with, so
// one of the two always sees the other.
func (bounceTor *Network) publishSession(s *session) bool {
	bounceTor.sessionMutex.Lock()
	if bounceTor.shuttingDown() {
		bounceTor.sessionMutex.Unlock()
		log.Warn("discarding a tor session that opened after shutdown began")
		s.close()
		return false
	}
	bounceTor.session = s
	bounceTor.descriptorPublished.Store(false)
	bounceTor.lastInboundAccept.Store(0)
	startLater := !bounceTor.DeferHiddenService && !s.listenStarted && (s.client != nil || bounceTor.listenStarter != nil)
	if startLater {
		s.listenStarted = true
	}
	gate := bounceTor.ready
	if gate == nil {
		gate = make(chan struct{})
		bounceTor.ready = gate
	}
	bounceTor.sessionMutex.Unlock()

	// Closing releases every waiter at once, and works whether there are none
	// or many - unlike a send, which would need exactly one receiver.
	releaseGate(gate)
	if startLater {
		go bounceTor.launchHiddenService(s)
	}
	return true
}

// close drops the session's Tor client, which also closes its onion service and
// stops its accept pump
func (s *session) close() {
	if s.client == nil {
		return
	}
	if err := s.client.Close(); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Warn("error closing a tor session")
	}
}

// releaseGate closes a readiness channel unless it is already closed.
//
// Restarts are serialised by restartMutex and Start runs before any of them, so
// there is never a second closer racing this.
func releaseGate(gate chan struct{}) {
	if gate == nil {
		return
	}
	select {
	case <-gate:
		// already released
	default:
		close(gate)
	}
}

// Restart replaces the Tor client with a fresh one against the same state
// directory, and is the blunt way to recover when Tor is up but useless. The
// transport decides when: its canary (liveness.go) calls in here through
// recoverNetwork once the network appears to be dead.
//
// No guard failure state is persisted by Arti, so a new client starts with
// every guard retriable and no accumulated backoff - which is the effect we
// would otherwise get from GuardMgr::mark_all_guards_retriable, if that were
// reachable from an embedder.
//
// Accept and Dial park on the readiness channel while this runs, so callers see
// a pause rather than a burst of errors. The one caller already inside
// onion.Accept when the old client closes gets a non-fatal error and retries.
//
// A failed attempt leaves the network offline and returns the error; it does
// not retry. The returned error is advisory, never fatal - the usual cause is
// simply that the internet is still down - and the caller is expected to try
// again later if connectivity has not come back.
//
// It blocks for up to bootstrapTimeout. Note that the guard state this exists
// to discard is already gone by the time Tor is reached: Arti persists no guard
// failure state, so opening a fresh client wipes it, whether or not the
// bootstrap that follows succeeds.
func (bounceTor *Network) Restart() error {
	bounceTor.restartMutex.Lock()
	defer bounceTor.restartMutex.Unlock()

	if bounceTor.shuttingDown() {
		return errNetworkStopped
	}

	// Withdraw the session and install a fresh, unclosed ready channel before
	// tearing anything down, so no caller reaches into a client that is being
	// dropped. Callers park on the new channel until this restart finishes.
	bounceTor.sessionMutex.Lock()
	old := bounceTor.session
	hadListener := old != nil && old.listenStarted
	previous := bounceTor.ready
	bounceTor.session = nil
	bounceTor.ready = make(chan struct{})
	bounceTor.sessionMutex.Unlock()

	// Release anyone still parked on the previous channel so they re-read and
	// park on the new one. Without this, a waiter left over from a restart that
	// FAILED is holding a channel nothing will ever close, and would sit there
	// for the full restartWaitLimit even after a later restart succeeded.
	// They wake once, find no session and the new channel, and park again.
	releaseGate(previous)

	log.Warn("restarting tor")
	bounceTor.setOnline(false)

	if old != nil {
		// Closing stops the event pump, closes the onion listener, and drops
		// Arti's runtime - which blocks until its tasks wind down, so the state
		// directory lock is free by the time this returns. That is what lets us
		// reopen the same DataDir immediately below.
		if old.client != nil {
			if err := old.client.Close(); err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Warn("error closing the previous tor client")
			}
		}
		if !hadListener {
			old.closeChannels()
		}
	}

	// Clear Arti's persisted router state on restart so stale guards or
	// network-transition artifacts cannot wedge the recovery session.
	if bounceTor.routerDirectory != "" {
		os.RemoveAll(bounceTor.routerDirectory)
	}

	s, err := bounceTor.openSession()
	if err != nil {
		// Give up on this attempt and stay offline. There is deliberately no
		// retry here: the caller decides when to try again, and knows whether
		// it is worth doing - it can see whether any sockets have come back.
		//
		// The ready channel is left unclosed. Closing it with no session to
		// hand out would release every waiter, send them round the loop, and
		// park them on the same already-closed channel: a hot spin until their
		// deadline. Leaving it open costs them nothing, since they stay
		// descheduled until restartWaitLimit and then return non-fatally. The
		// next Restart releases them explicitly when it installs its own
		// channel, so they do not wait out the full deadline for nothing.
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to restart tor, network is offline until the next attempt")
		return err
	}

	listening := s.listenStarted
	if !bounceTor.publishSession(s) {
		return errNetworkStopped
	}
	go bounceTor.watchOnlineStatus(s)
	if listening {
		go bounceTor.runCanary(s)
	}
	bounceTor.setOnline(true)

	log.WithFields(log.Fields{
		"id": bounceTor.Address(),
	}).Info("tor restarted")
	return nil
}

// startupFailed reports a failure to bring the network up.
//
// Closing the app while the hidden service is still publishing cancels these
// operations, and that is ordinary rather than fatal - publication routinely
// takes minutes, so a user quitting before it finishes must not be treated as
// a crash.
func (bounceTor *Network) startupFailed(err error, message string) {
	bounceTor.shutdownMutex.Lock()
	shuttingDown := bounceTor.shutdown
	bounceTor.shutdownMutex.Unlock()

	entry := log.WithFields(log.Fields{"error": err.Error()})
	if shuttingDown {
		entry.Info(message + " (cancelled by shutdown)")
		return
	}
	entry.Fatal(message)
}

// reportWhenReachable logs when Arti considers the service fully reachable.
//
// Purely informational: startup does not wait for it, because it can lag the
// descriptor going up by several minutes.
func (bounceTor *Network) reportWhenReachable(onion *arti.OnionService) {
	started := time.Now()
	if err := onion.WaitPublished(context.Background()); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Debug("stopped waiting for hidden service reachability")
		return
	}
	log.WithFields(log.Fields{
		"id":      onion.ID(),
		"elapsed": time.Since(started).Round(time.Second).String(),
	}).Info("hidden service is fully reachable")
}

var (
	torLogMutex         sync.Mutex
	activeTorLogNetwork *Network
	torLoggingOnce      sync.Once
)

// forwardTorLogs sends Arti's log records to the application log.
//
// Arti is the only thing that knows why a bootstrap is slow, so without this
// a stall is indistinguishable from ordinary progress.  Arti's tracing subscriber
// is process-wide and can only be installed once, so one pump stays alive across
// repeated Start/Shutdown cycles (such as mobile background polls) and routes
// session diagnostics to whichever Network is currently active.
func (bounceTor *Network) forwardTorLogs() {
	torLogMutex.Lock()
	activeTorLogNetwork = bounceTor
	torLogMutex.Unlock()

	torLoggingOnce.Do(func() {
		records, err := arti.EnableLogging("info")
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Warn("could not capture tor logs")
			return
		}
		go pumpTorLogs(records)
	})
}

func pumpTorLogs(records <-chan arti.LogRecord) {
	for record := range records {
		torLogMutex.Lock()
		active := activeTorLogNetwork
		torLogMutex.Unlock()
		if active == nil {
			continue
		}

		// Arti has no API for "the descriptor is up" - its status aggregates the publisher with the introduction
		// point manager and reports neither alone. The publisher does announce its next upload once one has
		// succeeded, so recognising that gives an accurate first-publication time, once per session. Diagnostic
		// only: if Arti rewrites the message this silently stops reporting, and nothing depends on it.
		if record.Target == "tor_hsservice::publish::reactor" && strings.Contains(record.Message, "reuploading descriptor") &&
			active.descriptorPublished.CompareAndSwap(false, true) {
			log.WithFields(log.Fields{
				"id": active.Address(),
			}).Info("hidden service descriptor published")
		}

		entry := log.WithFields(log.Fields{
			"network": "tor",
			"target":  record.Target,
		})
		switch record.Level {
		case "ERROR":
			entry.Error(record.Message)
		default:
			// Routine Arti WARN/INFO messages (preemptive circuit retries, single guard retries,
			// HSDir quirks) are normal background chatter; Bounce's own bootstrap, online-status,
			// and canary logs surface actual connectivity issues.
			entry.Debug(record.Message)
		}
	}
}

// logProgress reports bootstrap progress until the returned function is called.
//
// Only bootstrap has a meaningful progress figure; publication does not, which
// is why nothing waits on it.
func (bounceTor *Network) logProgress(client *arti.Client, what string) func() {
	done := make(chan struct{})
	started := time.Now()

	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				status := client.Status()
				log.WithFields(log.Fields{
					"elapsed":  time.Since(started).Round(time.Second).String(),
					"progress": status.Progress,
					"status":   status.Summary,
				}).Info(what + ": still working")
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			log.WithFields(log.Fields{
				"elapsed": time.Since(started).Round(time.Second).String(),
			}).Info(what + ": done")
		})
	}
}

// watchOnlineStatus reports connectivity changes to the callbacks.
//
// An update is pushed whenever the client's bootstrap view changes.
//
// Known limitation: Ready does not retract. Arti derives it from timestamps
// written on success and never cleared, so once bootstrap succeeds it stays
// true for the life of the process - losing the network does not turn it off,
// and regaining it produces no event. In practice this reports coming online
// once at startup and never reports going offline. Restoring that needs a
// liveness signal go-arti does not currently expose.
func (bounceTor *Network) watchOnlineStatus(s *session) {
	updates := s.client.StatusUpdates()
	defer s.client.Unsubscribe(updates)

	// Subscribe first, then seed from the current status: updates only arrive
	// on a change, and by this point the client is usually already online, so
	// waiting for one would mean never reporting the state we are in.
	bounceTor.setOnline(s.client.Status().Ready)

	for status := range updates {
		log.WithFields(log.Fields{
			"progress": status.Progress,
			"ready":    status.Ready,
			"summary":  status.Summary,
		}).Trace("tor status changed")
		bounceTor.setOnline(status.Ready)
	}
}

// setOnline notifies the callbacks when connectivity changes state.
func (bounceTor *Network) setOnline(online bool) {
	torLock.Lock()
	defer torLock.Unlock()

	if online == bounceTor.online {
		return
	}
	bounceTor.online = online
	if online {
		bounceTor.callbacks.NetworkOnline(bounceTor.Name())
	} else {
		bounceTor.callbacks.NetworkOffline(bounceTor.Name())
	}
}

// Online reports whether the embedded Tor network currently considers itself online.
func (bounceTor *Network) Online() bool {
	torLock.Lock()
	defer torLock.Unlock()
	return bounceTor.online
}

func (bounceTor *Network) Address() string {
	if bounceTor.address != "" {
		return bounceTor.address
	}

	// Derive the address from the loaded key (also used by tests that construct a
	// Network with publicKey directly instead of calling Load).
	if bounceTor.publicKey == nil {
		return ""
	}
	id, err := arti.OnionIDFromPublicKey(bounceTor.publicKey)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("stored public key is not a valid onion identity")
		return ""
	}
	return id
}

// networkNameTor is the single source of the wire value "tor".  Both Network.Name() and torAddress.Network()
// return it, so a device's self-assigned network always equals the network its peers observe for it.
const networkNameTor = "tor"

var torAddressPattern = regexp.MustCompile(`\b[a-z2-7]{56}\b`)

// Name is the overlay-network identifier Bounce stamps onto addresses reached over this provider.  It must match
// torAddress.Network() so that a device's self-assigned network equals what its peers observe for it.
func (bounceTor *Network) Name() string {
	return networkNameTor
}

// ValidAddress reports whether address is a canonical bare v3 onion service ID (56 lowercase base32 chars,
// no .onion suffix, valid checksum/version, and not a low-order public key).
func (bounceTor *Network) ValidAddress(address string) bool {
	if len(address) != 56 {
		return false
	}
	canonical := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(address)), ".onion")
	if address != canonical {
		return false
	}
	publicKey, err := arti.PublicKeyFromOnionID(address)
	if err != nil {
		return false
	}
	return !isLowOrderKey(publicKey)
}

func (bounceTor *Network) AddressPattern() *regexp.Regexp {
	return torAddressPattern
}

func (bounceTor *Network) Accept() (net.Conn, error, bool) {
	// Wait for a live session rather than failing fast: the accept loop retries
	// non-fatal errors with no backoff, so returning immediately during a
	// restart would spin.
	s, err := bounceTor.awaitSession()
	if err != nil {
		// Shutdown is terminal for the accept loop, and must be reported as
		// fatal to stop it: the caller only leaves the loop on a fatal error,
		// and treats one during shutdown as a clean exit. Reporting it as
		// non-fatal spins, because once the network is stopped every
		// subsequent call returns immediately with the same error.
		return nil, err, errors.Is(err, errNetworkStopped)
	}

	return bounceTor.acceptFrom(s)
}

// acceptFrom waits for the next completed handshake on one session.
//
// Split from Accept so the queue-closed branches - which are how a shutdown and
// a restart are told apart - can be exercised against a known session instead
// of racing awaitSession.
func (bounceTor *Network) acceptFrom(s *session) (net.Conn, error, bool) {
	// Take the next connection whose handshake has already completed. The pump
	// runs those concurrently, so a peer that connects and never speaks costs
	// one slot for handshakeTimeout instead of blocking every other peer.
	select {
	case torConn, ok := <-s.accepted:
		if ok {
			return torConn, nil, false
		}
		// The pump closed the queue, so this session's listener is gone.
		// Shutting down is terminal for the accept loop, same as before.
		if bounceTor.shuttingDown() {
			return nil, errNetworkStopped, true
		}
		// A restart replaced our session underneath us. Not a failure: report
		// it non-fatally and let the caller come back for the new listener.
		if bounceTor.superseded(s) {
			return nil, errNetworkRestarting, false
		}
		return nil, errListenerClosed, true
	case <-bounceTor.stopChannel():
		return nil, errNetworkStopped, true
	}
}

// acceptPump owns one session's listener. It accepts raw connections and runs
// each handshake on its own goroutine, publishing only completed ones.
//
// Handshake failures are logged at Debug and dropped here rather than returned
// from Accept: the caller retries non-fatal errors with no backoff and treats a
// nil connection as fatal, so surfacing peer-triggered failures would let any
// peer spin that loop and flood the log.
func (bounceTor *Network) acceptPump(s *session, onion *arti.OnionService) {
	bounceTor.runAcceptPump(onion, onion.ID(), s.accepted, s.canaryAccepted, s.stopping)
}

// The pause before retrying a failed Accept.
const acceptRetryDelay = time.Second

// acceptor is the part of a listener the pump needs. *arti.OnionService already
// satisfies it; tests supply their own so the pump can run without Tor.
type acceptor interface {
	Accept() (net.Conn, error)
}

// firstFlightQueue tracks inbound connections that have not yet sent their
// opening address and nonce, in arrival order, so a full handshake pool can
// evict the oldest silent connection instead of stalling Accept.
type firstFlightQueue struct {
	mu   sync.Mutex
	list list.List
}

func (q *firstFlightQueue) add(conn net.Conn) *list.Element {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.list.PushBack(conn)
}

func (q *firstFlightQueue) remove(elem *list.Element) {
	if elem == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if elem.Value == nil {
		return
	}
	elem.Value = nil
	q.list.Remove(elem)
}

func (q *firstFlightQueue) evictOldest() net.Conn {
	q.mu.Lock()
	defer q.mu.Unlock()
	front := q.list.Front()
	if front == nil {
		return nil
	}
	conn, _ := front.Value.(net.Conn)
	front.Value = nil
	q.list.Remove(front)
	return conn
}

func (q *firstFlightQueue) closeAll() {
	q.mu.Lock()
	var conns []net.Conn
	for front := q.list.Front(); front != nil; front = q.list.Front() {
		if conn, ok := front.Value.(net.Conn); ok && conn != nil {
			conns = append(conns, conn)
		}
		front.Value = nil
		q.list.Remove(front)
	}
	q.mu.Unlock()

	for _, conn := range conns {
		conn.Close()
	}
}

// runAcceptPump is acceptPump with its dependencies passed in. A connection
// from our own address is the canary dialling in and goes to canary, never to
// accepted; with no canary channel it is closed.
func (bounceTor *Network) runAcceptPump(
	listener acceptor,
	listenerAddress string,
	accepted chan *torNetworkConnection,
	canary chan *torNetworkConnection,
	stopping chan struct{},
) {
	slots := make(chan struct{}, maxConcurrentHandshakes)
	var awaitingFirstFlight firstFlightQueue
	var workers sync.WaitGroup

	// Accept errors other than the listener being closed are transient - the
	// process is out of descriptors, or a connection was aborted before it was
	// accepted - and a healthy listener keeps working afterwards, so they are
	// retried after a pause rather than ending the pump, which the engine
	// would treat as fatal.
acceptLoop:
	for {
		connection, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				// The listener is gone: shutdown, or a restart that replaced
				// this session. Either way this pump is finished.
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Debug("accept loop for this session is finished")
				break
			}
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Warn("error accepting a connection, retrying")
			select {
			case <-time.After(acceptRetryDelay):
				continue
			case <-bounceTor.stopChannel():
			}
			break
		}

		// Reaching Accept proves our hidden service is receiving connections over Tor.
		bounceTor.lastInboundAccept.Store(time.Now().UnixNano())

		// Bound concurrent handshakes.  When all slots are full, evict the oldest
		// connection still waiting for its first flight so silent peers cannot
		// starve honest dialers or the liveness canary.
		select {
		case slots <- struct{}{}:
		default:
			if evicted := awaitingFirstFlight.evictOldest(); evicted != nil {
				evicted.Close()
			}
			select {
			case slots <- struct{}{}:
			case <-bounceTor.stopChannel():
				connection.Close()
				break acceptLoop
			}
		}

		bounceTor.activeHandshakes.Add(1)
		waitElem := awaitingFirstFlight.add(connection)
		workers.Add(1)
		go func(raw net.Conn, elem *list.Element) {
			defer workers.Done()
			defer func() {
				awaitingFirstFlight.remove(elem)
				bounceTor.activeHandshakes.Add(-1)
				<-slots
			}()

			torConn, err := bounceTor.handshakeListenerWith(listenerAddress, raw, func() {
				awaitingFirstFlight.remove(elem)
			})
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Debug("inbound handshake failed")
				return
			}
			if torConn.RemoteAddr().String() == listenerAddress {
				// Ourselves: held by the liveness check, and not peer traffic.
				// The canary drains this channel before each dial, so a full
				// one means an attempt it has already given up on.
				torConn.tracker = nil
				if canary == nil {
					torConn.Close()
					return
				}
				select {
				case canary <- torConn:
				default:
					torConn.Close()
				}
				return
			}
			select {
			case accepted <- torConn:
			case <-stopping:
				// Nobody will collect this one.
				torConn.Close()
			}
		}(connection, waitElem)
	}

	// Release any worker still trying to hand over a connection, drop any silent
	// peers still waiting for their first flight, wait for all workers to finish,
	// then close the queue so a parked Accept wakes up.
	close(stopping)
	awaitingFirstFlight.closeAll()
	workers.Wait()
	close(accepted)
}

// handshakeListener runs the listener half of the handshake on a raw connection
// and returns the authenticated wrapper. Every failure path closes the socket:
// a rejected peer must not leak a descriptor.
func (bounceTor *Network) handshakeListener(listenerAddress string, connection net.Conn) (*torNetworkConnection, error) {
	return bounceTor.handshakeListenerWith(listenerAddress, connection, nil)
}

func (bounceTor *Network) handshakeListenerWith(listenerAddress string, connection net.Conn, onFirstFlight func()) (*torNetworkConnection, error) {
	// One absolute budget for the whole exchange, with a tighter initial budget
	// for the opening address and nonce that an honest dialer writes at once.
	now := time.Now()
	overallDeadline := now.Add(handshakeTimeout)
	firstFlightDeadline := now.Add(min(handshakeFirstFlightTimeout, handshakeTimeout))
	if err := connection.SetDeadline(firstFlightDeadline); err != nil {
		connection.Close()
		return nil, err
	}

	// Handshake step one: read the dialer's address and nonce
	dialerAddress, err := read(connection, len(listenerAddress))
	if err != nil {
		connection.Close()
		return nil, err
	}
	canonical := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(string(dialerAddress))), ".onion")
	if string(dialerAddress) != canonical {
		log.WithFields(log.Fields{
			"address": string(dialerAddress),
		}).Warn("received non-canonical dialer address")
		connection.Close()
		return nil, errors.New("received non-canonical dialer address")
	}
	dialerPublicKey, err := arti.PublicKeyFromOnionID(string(dialerAddress))
	if err != nil || isLowOrderKey(dialerPublicKey) {
		connection.Close()
		return nil, errors.New("received invalid dialer address")
	}

	dialerNonce, err := read(connection, handshakeNonceSize)
	if err != nil {
		connection.Close()
		return nil, err
	}

	// First flight received: restore the remainder of the absolute handshake
	// budget for steps two and three, keeping the connection evictable until
	// the dialer proves its identity in step three.
	if err := connection.SetDeadline(overallDeadline); err != nil {
		connection.Close()
		return nil, err
	}

	// Handshake step two: generate and send a nonce, and generate a session and
	// send a signature of that session
	listenerNonce := make([]byte, handshakeNonceSize)
	n, err := rand.Read(listenerNonce)
	if n != handshakeNonceSize {
		connection.Close()
		return nil, errors.New("failed to generate random listener nonce")
	}
	if err != nil {
		connection.Close()
		return nil, err
	}

	err = write(connection, listenerNonce)
	if err != nil {
		connection.Close()
		return nil, err
	}

	listenerSessionBytes := slices.Concat(
		[]byte(handshakeDomain),
		[]byte{handshakeRoleListener},
		dialerAddress,
		dialerNonce,
		listenerNonce,
	)
	listenerSessionSignature := bounceTor.Sign(listenerSessionBytes)

	err = write(connection, listenerSessionSignature)
	if err != nil {
		connection.Close()
		return nil, err
	}

	// Handshake step three: read the dialer's session signature and verify
	dialerSessionSignature, err := read(connection, arti.SignatureSize)
	if err != nil {
		connection.Close()
		return nil, err
	}

	dialerSessionBytes := slices.Concat(
		[]byte(handshakeDomain),
		[]byte{handshakeRoleDialer},
		[]byte(listenerAddress),
		dialerNonce,
		listenerNonce,
	)

	ok := bounceTor.VerifySignature(string(dialerAddress), dialerSessionBytes, dialerSessionSignature)
	if !ok {
		connection.Close()
		return nil, errors.New("invalid dialer session signature")
	}
	if onFirstFlight != nil {
		onFirstFlight()
	}

	// Clear the handshake budget before handing the socket to the engine, which
	// manages its own lifetime and must not inherit a deadline.
	if err := connection.SetDeadline(time.Time{}); err != nil {
		connection.Close()
		return nil, err
	}

	return &torNetworkConnection{
		underlying: connection,
		localAddress: &torAddress{
			address: listenerAddress,
		},
		remoteAddress: &torAddress{
			address: string(dialerAddress),
		},
		tracker: &bounceTor.lastPeerRead,
	}, nil
}

func (bounceTor *Network) Dial(address string) (net.Conn, error) {
	// Same gate as Accept. A dial that arrives mid-restart waits for the new
	// client instead of failing, and callers that cannot wait get
	// errNetworkRestarting after restartWaitLimit, which they treat like any
	// other failed dial.
	s, err := bounceTor.awaitSession()
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	conn, err := s.client.DialContext(ctx, "tcp", address+".onion:80")
	if err != nil {
		return nil, err
	}

	return bounceTor.handshakeDialer(bounceTor.Address(), address, conn)
}

// handshakeDialer runs the dialer half of the handshake on a raw connection and
// returns the authenticated wrapper. Split out of Dial so it can be driven over
// a net.Pipe with no Tor running. Every failure path closes the socket.
//
// localAddress is our own onion id; listenerAddress is the address we dialled,
// which is what the listener's proof must name.
func (bounceTor *Network) handshakeDialer(localAddress, listenerAddress string, conn net.Conn) (*torNetworkConnection, error) {
	// Bound the whole handshake. Without this a listener that accepts and then
	// says nothing parks this goroutine forever.
	if err := conn.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		conn.Close()
		return nil, err
	}

	// Handshake step one: send our address and our nonce
	err := write(conn, []byte(localAddress))
	if err != nil {
		conn.Close()
		return nil, err
	}
	dialerNonce := make([]byte, handshakeNonceSize)
	n, err := rand.Read(dialerNonce)
	if n != handshakeNonceSize {
		conn.Close()
		return nil, errors.New("failed to generate random dialer nonce")
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	err = write(conn, dialerNonce)
	if err != nil {
		conn.Close()
		return nil, err
	}

	// Handshake step two: read a listener nonce and a signature of the session,
	// verify the signature
	listenerNonce, err := read(conn, handshakeNonceSize)
	if err != nil {
		conn.Close()
		return nil, err
	}
	listenerSessionSignature, err := read(conn, arti.SignatureSize)
	if err != nil {
		conn.Close()
		return nil, err
	}

	listenerSessionBytes := slices.Concat(
		[]byte(handshakeDomain),
		[]byte{handshakeRoleListener},
		[]byte(localAddress),
		dialerNonce,
		listenerNonce,
	)
	ok := bounceTor.VerifySignature(listenerAddress, listenerSessionBytes, listenerSessionSignature)
	if !ok {
		conn.Close()
		return nil, errors.New("invalid listener session signature")
	}

	// Handshake step three: send back our session signature
	dialerSessionBytes := slices.Concat(
		[]byte(handshakeDomain),
		[]byte{handshakeRoleDialer},
		[]byte(listenerAddress),
		dialerNonce,
		listenerNonce,
	)
	dialerSessionSignature := bounceTor.Sign(dialerSessionBytes)

	err = write(conn, dialerSessionSignature)
	if err != nil {
		conn.Close()
		return nil, err
	}

	// Clear the handshake budget before handing the socket to the engine.
	if err := conn.SetDeadline(time.Time{}); err != nil {
		conn.Close()
		return nil, err
	}

	torConn := &torNetworkConnection{
		underlying: conn,
		localAddress: &torAddress{
			address: localAddress,
		},
		remoteAddress: &torAddress{
			address: listenerAddress,
		},
		tracker: &bounceTor.lastPeerRead,
	}
	return torConn, nil
}

func (bounceTor *Network) Sign(data []byte) []byte {
	signature, err := arti.Sign(bounceTor.privateKey, data)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("failed to sign with the hidden service key")
		return nil
	}
	return signature
}

func (bounceTor *Network) VerifySignature(address string, data []byte, signature []byte) bool {
	canonical := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(address)), ".onion")
	if len(address) != 56 || address != canonical {
		log.WithFields(log.Fields{
			"address": address,
		}).Error("non-canonical address passed to VerifySignature")
		return false
	}

	publicKey, err := arti.PublicKeyFromOnionID(address)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("invalid address passed to VerifySignature")
		return false
	}

	if isLowOrderKey(publicKey) {
		log.WithFields(log.Fields{
			"address": address,
		}).Error("rejecting low-order public key in VerifySignature")
		return false
	}

	return arti.Verify(publicKey, data, signature)
}

// Relay is intentionally a no-op for Tor: co-locating a public Tor relay with an onion service is
// discouraged for anonymity and operational reasons, so Tor stays client + onion-service only.
func (bounceTor *Network) Relay() {}

func (bounceTor *Network) Shutdown() {
	bounceTor.shutdownMutex.Lock()
	if bounceTor.shutdown {
		// We're already shutting down, there's no need to enter this
		// function again, and doing so can cause segfaults.
		bounceTor.shutdownMutex.Unlock()
		return
	}
	bounceTor.shutdown = true
	bounceTor.shutdownMutex.Unlock()

	// Release Start, and anything else waiting on the network.
	stop := bounceTor.stopChannel()
	bounceTor.stoppedOnce.Do(func() { close(stop) })

	log.Info("shutting down tor")

	// Take the session away first, so nothing new reaches into a client we are
	// about to drop. Anyone already waiting is released by stopChannel above.
	bounceTor.sessionMutex.Lock()
	current := bounceTor.session
	bounceTor.session = nil
	bounceTor.sessionMutex.Unlock()

	if current == nil {
		// Network never fully started and we're already closing the app
		log.Warn("stopping tor before the hidden service was published")
	} else if current.client != nil {
		// Closing the client also closes the onion service's listener, so there
		// is no separate teardown for it.
		if err := current.client.Close(); err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error stopping tor")
		}
	}
	torLogMutex.Lock()
	if activeTorLogNetwork == bounceTor {
		activeTorLogNetwork = nil
	}
	torLogMutex.Unlock()
	log.Info("tor stopped")
}

//
// torNetworkConnection is an implementation of net.Conn that allows us to specify the onion ID as the remote and local address
//

type torNetworkConnection struct {
	underlying    net.Conn
	localAddress  net.Addr
	remoteAddress net.Addr

	// tracker, when set, records the time of every successful read so the
	// liveness check can tell whether peers are still talking to us. Nil on
	// the canary's own connections.
	tracker *atomic.Int64
}

func (conn *torNetworkConnection) Read(b []byte) (int, error) {
	n, err := conn.underlying.Read(b)
	if n > 0 && conn.tracker != nil {
		conn.tracker.Store(time.Now().UnixNano())
	}
	return n, err
}

func (conn *torNetworkConnection) Write(b []byte) (int, error) {
	return conn.underlying.Write(b)
}

func (conn *torNetworkConnection) Close() error {
	return conn.underlying.Close()
}

func (conn *torNetworkConnection) LocalAddr() net.Addr {
	return conn.localAddress
}

func (conn *torNetworkConnection) RemoteAddr() net.Addr {
	return conn.remoteAddress
}

func (conn *torNetworkConnection) SetDeadline(t time.Time) error {
	return conn.underlying.SetDeadline(t)
}

func (conn *torNetworkConnection) SetReadDeadline(t time.Time) error {
	return conn.underlying.SetReadDeadline(t)
}

func (conn *torNetworkConnection) SetWriteDeadline(t time.Time) error {
	return conn.underlying.SetWriteDeadline(t)
}

type torAddress struct {
	address string
}

func (ta *torAddress) Network() string {
	return networkNameTor
}

func (ta *torAddress) String() string {
	return ta.address
}

//
// Wire primitives for the handshake
//

// read returns exactly size bytes from the connection.  Only used for the fixed-size handshake fields, so sizing
// the buffer up front is fine; a stream that ends early is an error.
func read(conn net.Conn, size int) ([]byte, error) {
	payload := make([]byte, size)
	_, err := io.ReadFull(conn, payload)
	if err != nil {
		return []byte{}, err
	}
	return payload, nil
}

func write(conn net.Conn, payload []byte) error {
	bytesToWrite := len(payload)
	bytesWritten := 0
	for bytesWritten < bytesToWrite {
		n, err := conn.Write(payload[bytesWritten:])
		if err != nil {
			return err
		}
		bytesWritten += n
	}
	return nil
}

// p = 2^255 - 19, little-endian.
var fieldModulus = [32]byte{
	0xed, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f,
}

// The five canonical y-coordinates of the ed25519 8-torsion subgroup, little
// endian, sign bit cleared and reduced mod p. Eight points: the identity, one
// of order 2, two of order 4 (both y = 0), and four of order 8 (two y values,
// each with x and -x).
var lowOrderYValues = [5][32]byte{
	{},     // y = 0, the two order-4 points
	{0x01}, // y = 1, the identity
	{ // y = p-1, the order-2 point
		0xec, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f,
	},
	{ // order 8
		0xc7, 0x17, 0x6a, 0x70, 0x3d, 0x4d, 0xd8, 0x4f,
		0xba, 0x3c, 0x0b, 0x76, 0x0d, 0x10, 0x67, 0x0f,
		0x2a, 0x20, 0x53, 0xfa, 0x2c, 0x39, 0xcc, 0xc6,
		0x4e, 0xc7, 0xfd, 0x77, 0x92, 0xac, 0x03, 0x7a,
	},
	{ // order 8, the negation of the above; the two sum to p
		0x26, 0xe8, 0x95, 0x8f, 0xc2, 0xb2, 0x27, 0xb0,
		0x45, 0xc3, 0xf4, 0x89, 0xf2, 0xef, 0x98, 0xf0,
		0xd5, 0xdf, 0xac, 0x05, 0xd3, 0xc6, 0x33, 0x39,
		0xb1, 0x38, 0x02, 0x88, 0x6d, 0x53, 0xfc, 0x05,
	},
}

// isLowOrderKey reports whether key encodes a point in the 8-torsion subgroup.
// Signatures for such a key are forgeable without the private key: with S = 0
// and R = the identity encoding, [S]B == R + [k]A holds for every message.
//
// This blocks POINTS, not encodings. crypto/ed25519 accepts more than one
// 32-byte spelling per point — the top bit is the sign of x, and y is not range
// checked against p — so a literal blocklist is only as complete as whoever
// wrote it. Normalising first makes the set exhaustive by construction.
func isLowOrderKey(key ed25519.PublicKey) bool {
	if len(key) != ed25519.PublicKeySize {
		return true
	}

	var y [32]byte
	copy(y[:], key)
	y[31] &= 0x7f // the top bit is the sign of x, not part of y

	// Reduce mod p. y < 2^255 and p > 2^255 - 2^5, so one conditional
	// subtraction suffices. Constant time.
	var reduced [32]byte
	var borrow int
	for i := 0; i < 32; i++ {
		d := int(y[i]) - int(fieldModulus[i]) - borrow
		borrow = (d >> 8) & 1
		reduced[i] = byte(d)
	}
	subtle.ConstantTimeCopy(1-borrow, y[:], reduced[:])

	blocked := 0
	for i := range lowOrderYValues {
		blocked |= subtle.ConstantTimeCompare(y[:], lowOrderYValues[i][:])
	}
	return blocked == 1
}
