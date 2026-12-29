package chat

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"github.com/cretz/bine/torutil"
	"github.com/cretz/bine/torutil/ed25519"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

var hostsMutex sync.Mutex
var hostsByNetwork = map[string]map[string]*testnet{}

var networkTracking sync.Mutex
var networkWaiting = map[string]chan bool{}
var acked = map[string][]frameReference{}

var errTestnetClosed = errors.New("testnet shut down")

type testnet struct {
	name        string
	publicKey   ed25519.PublicKey
	privateKey  ed25519.PrivateKey
	incoming    chan net.Conn
	offlineMu   sync.Mutex
	offline     bool
	closed      bool
	done        chan struct{}
	online      chan struct{}
	sigGen      uint32
	pubSignKey  []byte
	privSignKey []byte
	deviceID    ID
}

func newTestnet() *testnet {
	return newNamedTestnet("testnet")
}

func newNamedTestnet(name string) *testnet {
	t := newEngineTestnet(name)
	t.ensureSigningKey()
	return t
}

func newEngineTestnet(name string) *testnet {
	keypair, _ := ed25519.GenerateKey(rand.Reader)
	t := &testnet{
		name:       name,
		publicKey:  keypair.PublicKey(),
		privateKey: keypair.PrivateKey(),
		incoming:   make(chan net.Conn, 16),
		done:       make(chan struct{}),
		online:     make(chan struct{}),
	}
	hostsMutex.Lock()
	if hostsByNetwork[name] == nil {
		hostsByNetwork[name] = map[string]*testnet{}
	}
	hostsByNetwork[name][t.Address()] = t
	hostsMutex.Unlock()

	return t
}

func (t *testnet) ensureSigningKey() {
	t.offlineMu.Lock()
	defer t.offlineMu.Unlock()
	if len(t.pubSignKey) > 0 {
		return
	}
	pubSign, privSign, err := generateSigningKey()
	if err != nil {
		panic("failed to generate testnet ML-DSA key: " + err.Error())
	}
	t.sigGen = signatureGenerationMLDSA87
	t.pubSignKey = pubSign
	t.privSignKey = privSign
	t.deviceID = deviceIDFromSigningKey(signatureGenerationMLDSA87, pubSign)
}

func (t *testnet) setOffline(off bool) {
	t.offlineMu.Lock()
	t.offline = off
	t.offlineMu.Unlock()
}

func (t *testnet) isOffline() bool {
	t.offlineMu.Lock()
	defer t.offlineMu.Unlock()
	return t.offline
}

func (t *testnet) signAsDevice(message []byte, context string) []byte {
	sig, err := signWithDeviceKey(t.sigGen, t.privSignKey, message, context)
	if err != nil {
		panic("failed to sign with testnet device key: " + err.Error())
	}
	return sig
}

func (t *testnet) carriedAddListener() []byte {
	ts := time.Now().Unix()
	consent := t.Sign(listenerNetworkConsentHash(t.deviceID, t.Name(), t.Address(), ts))
	payloadBytes, err := msgpack.Marshal(addListenerPayload{
		Network:          t.Name(),
		Address:          t.Address(),
		NetworkSignature: consent,
	})
	if err != nil {
		panic(err)
	}
	ud := updateDevice{
		Nonce:     newNonce(),
		Target:    t.deviceID,
		Type:      updateDeviceTypeAddListener,
		Data:      payloadBytes,
		Timestamp: ts,
	}
	ud.Signer = t.deviceID
	ud.ID = ud.generateID()
	orig, err := msgpack.Marshal(&ud)
	if err != nil {
		panic(err)
	}
	rawSig := t.signAsDevice(signedFrameHash(typeUpdateDevice, orig), deviceSignedContainerContext)
	sig := &signature{
		FrameID:   ud.ID,
		FrameType: typeUpdateDevice,
		Version:   t.sigGen,
		DeviceID:  t.deviceID,
		Data:      rawSig,
		Payload:   orig,
	}
	return marshalSignedFrameBlob(sig)
}

func copyHandshakeMessage(dst io.Writer, src io.Reader, maxSize uint32) error {
	var lenBuf [4]byte
	if _, err := io.ReadFull(src, lenBuf[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(lenBuf[:])
	if size == 0 || size > maxSize {
		return errInvalidDeviceHandshake
	}
	if err := writeAll(dst.(net.Conn), lenBuf[:]); err != nil {
		return err
	}
	_, err := io.CopyN(dst, src, int64(size))
	return err
}

func copyDeviceHandshake(dst, src net.Conn) error {
	if _, err := io.CopyN(dst, src, int64(protocolHandshakeSize)); err != nil {
		return err
	}
	if err := copyHandshakeMessage(dst, src, maxDeviceHandshakeHelloSize); err != nil {
		return err
	}
	if err := copyHandshakeMessage(dst, src, maxDeviceHandshakeProofSize); err != nil {
		return err
	}
	return nil
}

func (t *testnet) Load(_ string, _ []byte) {}

func (t *testnet) Rekey(_ string, _ []byte, _ []byte) error { return nil }

func (t *testnet) ensureChannelsLocked() {
	if t.done == nil {
		t.done = make(chan struct{})
	}
	if t.online == nil {
		t.online = make(chan struct{})
	}
}

func (t *testnet) Start(callbacks NetworkCallbacks) {
	t.offlineMu.Lock()
	if t.closed {
		t.closed = false
		t.done = make(chan struct{})
		t.online = make(chan struct{})
	}
	t.ensureChannelsLocked()
	done := t.done
	online := t.online
	t.offlineMu.Unlock()

	hostsMutex.Lock()
	if hostsByNetwork[t.Name()] == nil {
		hostsByNetwork[t.Name()] = map[string]*testnet{}
	}
	hostsByNetwork[t.Name()][t.Address()] = t
	hostsMutex.Unlock()

	callbacks.NetworkOnline()
	select {
	case <-online:
	default:
		close(online)
	}
	<-done
}

func (t *testnet) Address() string {
	return torutil.OnionServiceIDFromV3PublicKey(t.publicKey)
}

func (t *testnet) Name() string {
	if t.name == "" {
		return "testnet"
	}
	return t.name
}

func (t *testnet) Accept() (conn net.Conn, err error, fatal bool) {
	t.offlineMu.Lock()
	t.ensureChannelsLocked()
	done := t.done
	t.offlineMu.Unlock()

	select {
	case c := <-t.incoming:
		return c, nil, false
	case <-done:
		return nil, errTestnetClosed, true
	}
}

func (t *testnet) Dial(address string) (net.Conn, error) {
	if t.isOffline() {
		return nil, errors.New("local testnet is offline")
	}
	hostsMutex.Lock()
	var host *testnet
	var ok bool
	if netHosts := hostsByNetwork[t.Name()]; netHosts != nil {
		host, ok = netHosts[address]
	}
	hostsMutex.Unlock()

	if !ok {
		return nil, errors.New("address not found in testnet")
	}
	if host.isOffline() {
		return nil, errors.New("remote testnet is offline")
	}

	dialerUnderlying, dialerIntercept := net.Pipe()
	listenerUnderlying, listenerIntercept := net.Pipe()

	go func() {
		defer listenerIntercept.Close()
		if err := copyDeviceHandshake(listenerIntercept, dialerIntercept); err != nil {
			return
		}
		for {
			frameType, payload, sigVersion, sigData, err := readFrame(dialerIntercept, true)
			if err != nil {
				return
			}
			err = writeFrame(listenerIntercept, frameType, payload, sigVersion, sigData)
			if err != nil {
				return
			}
			written(t.Address(), address, frameType, payload)
		}
	}()
	go func() {
		defer dialerIntercept.Close()
		if err := copyDeviceHandshake(dialerIntercept, listenerIntercept); err != nil {
			return
		}
		for {
			frameType, payload, sigVersion, sigData, err := readFrame(listenerIntercept, true)
			if err != nil {
				return
			}
			err = writeFrame(dialerIntercept, frameType, payload, sigVersion, sigData)
			if err != nil {
				return
			}
			written(address, t.Address(), frameType, payload)
		}
	}()

	dialer := &testnetConnection{
		underlying: dialerUnderlying,
		localAddress: &testnetAddress{
			network: t.Name(),
			address: t.Address(),
		},
		remoteAddress: &testnetAddress{
			network: t.Name(),
			address: address,
		},
	}
	listener := &testnetConnection{
		underlying: listenerUnderlying,
		localAddress: &testnetAddress{
			network: t.Name(),
			address: address,
		},
		remoteAddress: &testnetAddress{
			network: t.Name(),
			address: t.Address(),
		},
	}

	t.offlineMu.Lock()
	t.ensureChannelsLocked()
	localDone := t.done
	localClosed := t.closed
	t.offlineMu.Unlock()
	if localClosed {
		_ = dialerUnderlying.Close()
		_ = listenerUnderlying.Close()
		return nil, errors.New("local testnet shut down")
	}

	host.offlineMu.Lock()
	host.ensureChannelsLocked()
	remoteDone := host.done
	remoteClosed := host.closed
	host.offlineMu.Unlock()
	if remoteClosed {
		_ = dialerUnderlying.Close()
		_ = listenerUnderlying.Close()
		return nil, errors.New("remote testnet shut down")
	}

	select {
	case host.incoming <- listener:
		return dialer, nil
	case <-remoteDone:
		_ = dialerUnderlying.Close()
		_ = listenerUnderlying.Close()
		return nil, errors.New("remote testnet shut down")
	case <-localDone:
		_ = dialerUnderlying.Close()
		_ = listenerUnderlying.Close()
		return nil, errors.New("local testnet shut down")
	}
}

func (t *testnet) Sign(data []byte) []byte {
	return ed25519.Sign(t.privateKey, data)
}

func (t *testnet) VerifySignature(address string, data []byte, signature []byte) bool {
	publicKey, err := torutil.PublicKeyFromV3OnionServiceID(address)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("invalid address passed to VerifySignature")
		return false
	}
	return ed25519.Verify(publicKey, data, signature)
}

func (t *testnet) Shutdown() {
	t.offlineMu.Lock()
	if !t.closed {
		t.closed = true
		t.ensureChannelsLocked()
		close(t.done)
	}
	t.offlineMu.Unlock()

	hostsMutex.Lock()
	if netHosts := hostsByNetwork[t.Name()]; netHosts != nil && netHosts[t.Address()] == t {
		delete(netHosts, t.Address())
	}
	hostsMutex.Unlock()
}

// dialTestPeer dials address on a bare *testnet peer, completes the bidirectional device handshake using from's
// ML-DSA-87 identity, and registers connection cleanup.
func dialTestPeer(t *testing.T, from *testnet, address string) *deviceTunnel {
	t.Helper()
	from.ensureSigningKey()
	conn, err := from.Dial(address)
	assert.NoError(t, err)
	tunnel, err := performDeviceHandshake(
		conn,
		protocolGeneration,
		handshakeRoleDialer,
		from.deviceID,
		from.sigGen,
		from.pubSignKey,
		from.privSignKey,
		NilID,
		defaultProtocolHandshakeTimeout,
	)
	assert.NoError(t, err)
	t.Cleanup(func() { tunnel.Close() })
	return tunnel
}

// dialTestEngine dials target from a real *Bounce engine, completing the bidirectional device handshake under
// from's own ML-DSA-87 identity and pinning target's device ID.
func dialTestEngine(t *testing.T, from *Bounce, target *Bounce) *deviceTunnel {
	t.Helper()
	conn, err := from.network.Dial(target.network.Address())
	assert.NoError(t, err)
	tunnel, err := performDeviceHandshake(
		conn,
		protocolGeneration,
		handshakeRoleDialer,
		from.localDeviceID,
		from.localSigGen,
		from.localPublicSignKey,
		from.localPrivateSignKey,
		target.localDeviceID,
		defaultProtocolHandshakeTimeout,
	)
	assert.NoError(t, err)
	t.Cleanup(func() { tunnel.Close() })
	return tunnel
}

type testnetConnection struct {
	underlying    net.Conn
	localAddress  net.Addr
	remoteAddress net.Addr
}

func (conn *testnetConnection) Read(b []byte) (int, error) {
	return conn.underlying.Read(b)
}

func (conn *testnetConnection) Write(b []byte) (int, error) {
	return conn.underlying.Write(b)
}

func (conn *testnetConnection) Close() error {
	return conn.underlying.Close()
}

func (conn *testnetConnection) LocalAddr() net.Addr {
	return conn.localAddress
}

func (conn *testnetConnection) RemoteAddr() net.Addr {
	return conn.remoteAddress
}

func (conn *testnetConnection) SetDeadline(t time.Time) error {
	return conn.underlying.SetDeadline(t)
}

func (conn *testnetConnection) SetReadDeadline(t time.Time) error {
	return conn.underlying.SetReadDeadline(t)
}

func (conn *testnetConnection) SetWriteDeadline(t time.Time) error {
	return conn.underlying.SetWriteDeadline(t)
}

type testnetAddress struct {
	network string
	address string
}

func (ta *testnetAddress) Network() string {
	if ta.network == "" {
		return "testnet"
	}
	return ta.network
}

func (ta *testnetAddress) String() string {
	return ta.address
}

func written(from, to string, frameType uint16, payload []byte) {
	if frameType == typeAck {
		var a ack
		err := msgpack.Unmarshal(payload, &a)
		if err != nil {
			log.Error(err.Error())
			return
		}
		for _, ref := range a.References {
			flow := from + to
			networkTracking.Lock()
			acked[flow] = append(acked[flow], ref)
			signature := flow + strconv.Itoa(int(ref.Type)) + ref.FrameID.String()
			if waiter, ok := networkWaiting[signature]; ok {
				waiter <- true
				delete(networkWaiting, signature)
			}
			networkTracking.Unlock()
		}
	}
}

func awaitAck(t *testing.T, to, from *Bounce, frameType uint16, frameID ID) {
	flow := from.network.Address() + to.network.Address()
	networkTracking.Lock()
	refs := acked[flow]
	for _, ref := range refs {
		if ref.FrameID == frameID && ref.Type == frameType {
			networkTracking.Unlock()
			return
		}
	}

	signature := flow + strconv.Itoa(int(frameType)) + frameID.String()
	if _, ok := networkWaiting[signature]; ok {
		log.Fatal("already awaiting " + signature)
	}

	waiter := make(chan bool, 1)
	networkWaiting[signature] = waiter
	networkTracking.Unlock()

	select {
	case <-waiter:
	case <-time.After(2 * time.Second):
		details := ""
		_, file, no, ok := runtime.Caller(1)
		if ok {
			details = fmt.Sprintf(", from %s:%d", file, no)
		}
		t.Fatal("timeout waiting for network" + details)
	}
}

type testEventMatcher struct {
	match func(Event) bool
	ch    chan Event
}

type testEventRecorder struct {
	sync.Mutex

	events   []Event
	waiting  map[string][]chan Event
	matchers []*testEventMatcher
	done     chan struct{}
}

var (
	testRecordersMu sync.Mutex
	testRecorders   = map[*Bounce]*testEventRecorder{}
)

func attachTestRecorder(b *Bounce) *testEventRecorder {
	r := &testEventRecorder{
		waiting: make(map[string][]chan Event),
		done:    make(chan struct{}),
	}
	testRecordersMu.Lock()
	testRecorders[b] = r
	testRecordersMu.Unlock()

	go func() {
		defer close(r.done)
		for ev := range b.Events() {
			r.Lock()
			r.events = append(r.events, ev)
			if waiters, ok := r.waiting[ev.EventType()]; ok {
				for _, ch := range waiters {
					ch <- ev
				}
				delete(r.waiting, ev.EventType())
			}
			if len(r.matchers) > 0 {
				kept := r.matchers[:0]
				for _, m := range r.matchers {
					if m.match(ev) {
						m.ch <- ev
					} else {
						kept = append(kept, m)
					}
				}
				r.matchers = kept
			}
			r.Unlock()
		}
	}()

	return r
}

func recorderFor(b *Bounce) *testEventRecorder {
	testRecordersMu.Lock()
	r := testRecorders[b]
	testRecordersMu.Unlock()
	if r == nil {
		return attachTestRecorder(b)
	}
	return r
}

func (r *testEventRecorder) reset() {
	r.Lock()
	r.events = nil
	r.Unlock()
}

func (r *testEventRecorder) snapshot() []Event {
	r.Lock()
	out := make([]Event, len(r.events))
	copy(out, r.events)
	r.Unlock()
	return out
}

func await(t *testing.T, b *Bounce, eventType string, args ...interface{}) {
	t.Helper()
	awaitEventOfType(t, b, eventType, 2*time.Second)
}

func awaitEventOfType(t *testing.T, b *Bounce, eventType string, timeout time.Duration) Event {
	t.Helper()
	r := recorderFor(b)

	r.Lock()
	for _, ev := range r.events {
		if ev.EventType() == eventType {
			r.Unlock()
			return ev
		}
	}

	waiter := make(chan Event, 1)
	r.waiting[eventType] = append(r.waiting[eventType], waiter)
	r.Unlock()

	select {
	case ev := <-waiter:
		return ev
	case <-time.After(timeout):
		details := ""
		_, file, no, ok := runtime.Caller(1)
		if ok {
			details = fmt.Sprintf(", from %s:%d", file, no)
		}
		t.Fatal("timeout waiting for UI event " + eventType + details)
		return nil
	}
}

func awaitEventMatching(t *testing.T, b *Bounce, timeout time.Duration, match func(Event) bool) Event {
	t.Helper()
	r := recorderFor(b)

	r.Lock()
	for _, ev := range r.events {
		if match(ev) {
			r.Unlock()
			return ev
		}
	}

	m := &testEventMatcher{match: match, ch: make(chan Event, 1)}
	r.matchers = append(r.matchers, m)
	r.Unlock()

	select {
	case ev := <-m.ch:
		return ev
	case <-time.After(timeout):
		t.Fatal("timeout waiting for matching engine event")
		return nil
	}
}

func doAction(t *testing.T, b *Bounce, call func(actionID ID)) ActionResult {
	t.Helper()
	id := NewID()
	r := recorderFor(b)
	m := &testEventMatcher{
		match: func(ev Event) bool {
			ar, ok := ev.(ActionResult)
			return ok && ar.ActionID == id
		},
		ch: make(chan Event, 1),
	}
	r.Lock()
	r.matchers = append(r.matchers, m)
	r.Unlock()

	call(id)

	select {
	case ev := <-m.ch:
		return ev.(ActionResult)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for ActionResult")
		return ActionResult{}
	}
}

func mustAction(t *testing.T, b *Bounce, call func(actionID ID)) {
	t.Helper()
	res := doAction(t, b, call)
	if !res.OK {
		t.Fatalf("expected action to succeed, got error (%s): %s", res.ErrorCode, res.Error)
	}
}

func getAddUserString(t *testing.T, b *Bounce) string {
	t.Helper()
	id := NewID()
	r := recorderFor(b)
	m := &testEventMatcher{
		match: func(ev Event) bool {
			s, ok := ev.(AddUserString)
			return ok && s.ActionID == id
		},
		ch: make(chan Event, 1),
	}
	r.Lock()
	r.matchers = append(r.matchers, m)
	r.Unlock()

	b.RequestAddUserString(id)

	select {
	case ev := <-m.ch:
		return ev.(AddUserString).Value
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for AddUserString")
		return ""
	}
}

func getSyncString(t *testing.T, b *Bounce) string {
	t.Helper()
	id := NewID()
	r := recorderFor(b)
	m := &testEventMatcher{
		match: func(ev Event) bool {
			s, ok := ev.(SyncString)
			return ok && s.ActionID == id
		},
		ch: make(chan Event, 1),
	}
	r.Lock()
	r.matchers = append(r.matchers, m)
	r.Unlock()

	b.RequestSyncString(id)

	select {
	case ev := <-m.ch:
		return ev.(SyncString).Value
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for SyncString")
		return ""
	}
}

func drainActions(t *testing.T, b *Bounce) {
	t.Helper()
	done := make(chan struct{})
	if !b.enqueueAction(func() { close(done) }) {
		return
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout draining action queue")
	}
}

func firstDeviceID(b *Bounce) ID {
	u, _ := b.currentUser()
	return u.Devices[0].ID
}

func seedCarriedUser(t *testing.T, dst *Bounce, u user) {
	t.Helper()
	assert.NoError(t, dst.database.Transaction(func(tx *gorm.DB) error {
		for i := range u.Devices {
			updates, listeners, err := dst.extractVerifiedCarriedListeners(
				u.Devices[i].ID,
				u.Devices[i].SignatureGeneration,
				u.Devices[i].PublicSigningKey,
				u.Devices[i].CarriedAddListeners,
			)
			if err != nil {
				return err
			}
			if err := dst.persistCarriedListeners(tx, updates, listeners); err != nil {
				return err
			}
			u.Devices[i].Listeners = nil
		}
		return tx.Create(&u).Error
	}))
	dst.applyCarriedUserUpdates(NilID, u)
}

func newBounce() *Bounce {
	return newBounceOnNetwork(newEngineTestnet("testnet"))
}

// newBounceOnNetwork opens an engine on a network the test made, for tests that stand in the network's way
func newBounceOnNetwork(network Network) *Bounce {
	return newBounceOnNetworks([]Network{network})
}

var (
	testEngineDirsMu sync.Mutex
	testEngineDirs   []string
)

func TestMain(m *testing.M) {
	code := m.Run()
	testEngineDirsMu.Lock()
	dirs := append([]string(nil), testEngineDirs...)
	testEngineDirsMu.Unlock()
	for _, dir := range dirs {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

// newBounceOnNetworks opens an engine with an ordered list of networks (slice order is dial preference).
func newBounceOnNetworks(networks []Network) *Bounce {
	configDirectory := os.TempDir() + "/bounce-test-" + NewID().String()
	testEngineDirsMu.Lock()
	testEngineDirs = append(testEngineDirs, configDirectory)
	testEngineDirsMu.Unlock()
	os.MkdirAll(configDirectory, 0700)
	os.MkdirAll(configDirectory+"/blobs/", 0700)

	engine, err := Open(networks, Platform{ConfigDirectory: configDirectory, Secrets: &testSecretStore{}, Files: &testFileStore{}}, "")
	if err != nil {
		panic("the test engine could not be opened: " + err.Error())
	}
	b := engine.(*Bounce)
	attachTestRecorder(b)
	return b
}

// A testSecretStore is a keystore held in memory, so no test ever reaches the real one.  Setting unavailable makes
// it fail the way a locked or unreachable keystore does.
type testSecretStore struct {
	sync.Mutex
	secret      []byte
	unavailable error
}

func (s *testSecretStore) Get() ([]byte, error) {
	s.Lock()
	defer s.Unlock()
	if s.unavailable != nil {
		return nil, s.unavailable
	}
	if s.secret == nil {
		return nil, ErrSecretNotFound
	}
	return append([]byte{}, s.secret...), nil
}

func (s *testSecretStore) Store(secret []byte) error {
	s.Lock()
	defer s.Unlock()
	if s.unavailable != nil {
		return s.unavailable
	}
	s.secret = append([]byte{}, secret...)
	return nil
}

// A testFileStore reaches paths the way a desktop does and remembers what it was asked, so a test can tell which files
// the engine reached through the platform and which locations it said it was finished with.  Setting unreadable
// makes every open fail the way a location does once the platform has lost its permission to read it.  Setting
// inPlace makes it a platform that cannot keep a second file beside the one the user picked, as Android is, so a
// download is written straight into its destination.
type testFileStore struct {
	sync.Mutex
	opened     []string
	renamed    []string
	removed    []string
	released   []string
	unreadable error
	inPlace    bool
}

func (s *testFileStore) Open(location string) (*os.File, error) {
	s.Lock()
	defer s.Unlock()
	s.opened = append(s.opened, location)
	if s.unreadable != nil {
		return nil, s.unreadable
	}
	return os.Open(location)
}

func (s *testFileStore) Create(location string) (*os.File, error) {
	return os.OpenFile(location, os.O_RDWR|os.O_CREATE, 0600)
}

func (s *testFileStore) Partial(location string) string {
	if s.inPlace {
		return location
	}
	return location + downloadExtension
}

func (s *testFileStore) Rename(from, to string) error {
	s.Lock()
	defer s.Unlock()
	s.renamed = append(s.renamed, to)
	return os.Rename(from, to)
}

func (s *testFileStore) Remove(location string) error {
	s.Lock()
	defer s.Unlock()
	s.removed = append(s.removed, location)
	return os.Remove(location)
}

func (s *testFileStore) Release(location string) error {
	s.Lock()
	defer s.Unlock()
	s.released = append(s.released, location)
	return nil
}

// opens is how many times the engine has opened a location through the platform
func (s *testFileStore) opens(location string) int {
	s.Lock()
	defer s.Unlock()
	count := 0
	for _, opened := range s.opened {
		if opened == location {
			count++
		}
	}
	return count
}

// releases is every location the engine has said it is finished with, in order
func (s *testFileStore) releases() []string {
	s.Lock()
	defer s.Unlock()
	return append([]string{}, s.released...)
}

// largeSourceFile writes a file just too large to embed outside every engine's config directory, where a user's own
// file would be, and returns where it is and what is in it
func largeSourceFile(t *testing.T) (string, []byte) {
	t.Helper()
	data := make([]byte, EmbeddedFileLimit+fileChunkSize/2)
	_, err := rand.Read(data)
	assert.NoError(t, err)
	source := scratchDirectory(t) + "/large.bin"
	assert.NoError(t, os.WriteFile(source, data, 0600))
	return source, data
}

// scratchDirectory makes a directory outside every engine's config directory, for files that are the user's
func scratchDirectory(t *testing.T) string {
	t.Helper()
	directory := os.TempDir() + "/bounce-test-files-" + NewID().String()
	assert.NoError(t, os.MkdirAll(directory, 0700))
	t.Cleanup(func() { os.RemoveAll(directory) })
	return directory
}

// sendFile sends a group message with one attachment and returns the message's ID and the file the engine made of it
func sendFile(t *testing.T, b *Bounce, groupID ID, text string, attachment OutgoingAttachment) (ID, file) {
	t.Helper()
	mustAction(t, b, func(id ID) {
		b.SendGroupMessage(groupID, text, []OutgoingAttachment{attachment}, id)
	})
	var gm groupMessage
	assert.NoError(t, b.database.Preload("FileAttachments").First(&gm, "text = ?", text).Error)
	assert.Equal(t, 1, len(gm.FileAttachments))
	var f file
	assert.NoError(t, b.database.First(&f, "id = ?", gm.FileAttachments[0].FileID).Error)
	return gm.ID, f
}

// receiveFile waits until a message another user sent, and the file attached to it, have reached b
func receiveFile(t *testing.T, b *Bounce, messageID ID, fileID ID) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var f file
		if b.database.First(&groupMessage{}, "id = ?", messageID).Error == nil && b.database.First(&f, "id = ?", fileID).Error == nil && f.Referenced {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the message and its file never arrived")
}

func newBounceUser(name string) *Bounce {
	b := newBounce()
	if err := b.setProfile(name, []byte{}, "test"); err != nil {
		panic("failed to set test profile: " + err.Error())
	}
	return b
}

func createUsersAndGroups(t *testing.T) (me, alice, bob *Bounce, groupID ID) {
	return createUsersAndGroupsFor(t, newBounceUser("Me"))
}

// createUsersAndGroupsFor is createUsersAndGroups around an engine the test has already built, for tests that need
// "me" opened on a UI of their own
func createUsersAndGroupsFor(t *testing.T, me *Bounce) (_, alice, bob *Bounce, groupID ID) {
	meUser, ok := me.currentUser()
	assert.True(t, ok)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		alice = newBounceUser("Alice")
	}()
	go func() {
		defer wg.Done()
		bob = newBounceUser("Bob")
	}()
	wg.Wait()

	aliceUser, ok := alice.currentUser()
	assert.True(t, ok)
	bobUser, ok := bob.currentUser()
	assert.True(t, ok)

	me.attachUserDeviceListeners(&meUser)
	me.attachUserUpdates(&meUser)
	alice.attachUserDeviceListeners(&aliceUser)
	alice.attachUserUpdates(&aliceUser)
	bob.attachUserDeviceListeners(&bobUser)
	bob.attachUserUpdates(&bobUser)

	var mu user
	mb, _ := msgpack.Marshal(meUser)
	msgpack.Unmarshal(mb, &mu)
	var au user
	ab, _ := msgpack.Marshal(aliceUser)
	msgpack.Unmarshal(ab, &au)
	var bu user
	bb, _ := msgpack.Marshal(bobUser)
	msgpack.Unmarshal(bb, &bu)

	seedCarriedUser(t, me, au)
	seedCarriedUser(t, me, bu)
	seedCarriedUser(t, alice, mu)
	seedCarriedUser(t, alice, bu)
	seedCarriedUser(t, bob, mu)
	seedCarriedUser(t, bob, au)

	// Seed initial shared DM keys between each pair of fixture users (as an addUser handshake would establish)
	seedPairDMKey := func(a, b *Bounce) {
		secret, _ := newDMSecret()
		epoch := NewID()
		ts := a.nowUnix() - 4
		thread := xor(a.currentUserID(), b.currentUserID())
		a.storeDMKey(thread, epoch, secret, ts)
		b.storeDMKey(thread, epoch, secret, ts)
	}
	seedPairDMKey(me, alice)
	seedPairDMKey(me, bob)
	seedPairDMKey(alice, bob)

	gc, gcSig := me.createGroupCreation(NewGroup{
		Name: "Test Group",
	})
	groupID = gc.ID

	inviteTime := me.nowUnix() - 2
	acceptTime := inviteTime + 1

	addAlice := &updateGroup{
		Signer:    me.localDeviceID,
		Nonce:     newNonce(),
		Actor:     me.currentUserID(),
		Target:    groupID,
		Timestamp: inviteTime,
		Type:      updateGroupTypeInviteUser,
		Data:      ab,
	}
	addAlice.ID = addAlice.generateID()
	addAliceSig := testSignStruct(me, typeUpdateGroup, addAlice)

	addBob := &updateGroup{
		Signer:    me.localDeviceID,
		Nonce:     newNonce(),
		Actor:     me.currentUserID(),
		Target:    groupID,
		Timestamp: inviteTime,
		Type:      updateGroupTypeInviteUser,
		Data:      bb,
	}
	addBob.ID = addBob.generateID()
	addBobSig := testSignStruct(me, typeUpdateGroup, addBob)

	aliceAccepts := &updateGroup{
		Signer:    alice.localDeviceID,
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: acceptTime,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	}
	aliceAccepts.ID = aliceAccepts.generateID()
	aliceAcceptsSig := testSignStruct(alice, typeUpdateGroup, aliceAccepts)

	bobAccepts := &updateGroup{
		Signer:    bob.localDeviceID,
		Nonce:     newNonce(),
		Actor:     bob.currentUserID(),
		Target:    groupID,
		Timestamp: acceptTime,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	}
	bobAccepts.ID = bobAccepts.generateID()
	bobAcceptsSig := testSignStruct(bob, typeUpdateGroup, bobAccepts)

	// Mark the pre-seeded group creation and invite/accept updates as already delivered between the
	// three members before inserting them, so background peering never fights an initial redundant
	// reference-offer storm across every member pair.
	seeded := []struct {
		id        ID
		frameType uint16
	}{
		{gc.ID, typeGroupCreation},
		{addAlice.ID, typeUpdateGroup},
		{addBob.ID, typeUpdateGroup},
		{aliceAccepts.ID, typeUpdateGroup},
		{bobAccepts.ID, typeUpdateGroup},
	}
	engines := []*Bounce{me, alice, bob}
	for _, src := range engines {
		var records []deliveryRecord
		for _, dst := range engines {
			if src == dst {
				continue
			}
			for _, f := range seeded {
				records = append(records, deliveryRecord{
					Destination: dst.localDeviceID,
					FrameID:     f.id,
					FrameType:   f.frameType,
				})
			}
		}
		assert.NoError(t, src.database.Create(&records).Error)
	}

	for _, eng := range engines {
		testSaveSignedFrame(t, eng, &gc, gcSig)
		testSaveSignedFrame(t, eng, addAlice, addAliceSig)
		testSaveSignedFrame(t, eng, addBob, addBobSig)
		testSaveSignedFrame(t, eng, aliceAccepts, aliceAcceptsSig)
		testSaveSignedFrame(t, eng, bobAccepts, bobAcceptsSig)
	}

	me.reloadGroupConsensus(groupID)
	me.writeGroupConsensus(groupID)
	alice.reloadGroupConsensus(groupID)
	alice.writeGroupConsensus(groupID)
	bob.reloadGroupConsensus(groupID)
	bob.writeGroupConsensus(groupID)

	me.UserConnectionDesired(aliceUser.ID)
	me.UserConnectionDesired(bobUser.ID)
	alice.UserConnectionDesired(bobUser.ID)

	connectDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(connectDeadline) {
		if me.getRemoteDevice(alice.localDeviceID).connectedSockets() > 0 &&
			alice.getRemoteDevice(me.localDeviceID).connectedSockets() > 0 &&
			me.getRemoteDevice(bob.localDeviceID).connectedSockets() > 0 &&
			bob.getRemoteDevice(me.localDeviceID).connectedSockets() > 0 &&
			alice.getRemoteDevice(bob.localDeviceID).connectedSockets() > 0 &&
			bob.getRemoteDevice(alice.localDeviceID).connectedSockets() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	t.Cleanup(func() {
		var stopWG sync.WaitGroup
		stopWG.Add(3)
		for _, eng := range []*Bounce{me, alice, bob} {
			go func(e *Bounce) {
				defer stopWG.Done()
				e.Shutdown()
			}(eng)
		}
		stopWG.Wait()
		testRecordersMu.Lock()
		delete(testRecorders, me)
		delete(testRecorders, alice)
		delete(testRecorders, bob)
		testRecordersMu.Unlock()
		networkTracking.Lock()
		addrs := []string{me.network.Address(), alice.network.Address(), bob.network.Address()}
		for _, a := range addrs {
			for _, b := range addrs {
				if a != b {
					delete(acked, a+b)
				}
			}
		}
		networkTracking.Unlock()
		os.RemoveAll(me.platform.ConfigDirectory)
		os.RemoveAll(alice.platform.ConfigDirectory)
		os.RemoveAll(bob.platform.ConfigDirectory)
	})

	recorderFor(me).reset()
	recorderFor(alice).reset()
	recorderFor(bob).reset()

	return me, alice, bob, groupID
}

func (b *Bounce) createGroupCreation(ng NewGroup) (groupCreation, *signature) {
	profile, _ := b.currentUser()
	b.attachUserDeviceListeners(&profile)
	b.attachUserUpdates(&profile)
	creationTime := b.nowUnix() - 3 // Subtract one second to ensure any invites are ordered after the group creation
	g := group{
		ID:                     NilID,
		Name:                   ng.Name,
		Images:                 "",
		CreatedBy:              b.currentUserID(),
		CreatedAt:              creationTime,
		Retention:              ng.Retention,
		Users:                  []user{profile},
		Admins:                 b.currentUserID().String(),
		RestrictUserManagement: ng.RestrictUserManagement,
		RestrictGroupEdits:     ng.RestrictGroupEdits,
		RestrictPosting:        ng.RestrictPosting,
		LastActivity:           time.Now().Unix(),
	}

	groupData, err := msgpack.Marshal(g)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal group")
	}

	gc := groupCreation{
		Signer:    b.localDeviceID,
		Nonce:     newNonce(),
		Timestamp: creationTime,
		Data:      groupData,
	}
	err = b.attachInitialGroupKey(&gc, profile)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating group key")
	}
	gc.ID = gc.generateID()
	g.ID = gc.ID
	sig := testSignStruct(b, typeGroupCreation, gc)
	return gc, sig
}

func testSignStruct(b *Bounce, frameType uint16, v any) *signature {
	payload, err := msgpack.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b.signFrame(frameType, payload)
}

func testSaveSignedFrame(t *testing.T, b *Bounce, f identifiable, sig *signature) {
	t.Helper()
	assert.NoError(t, b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(f).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, f.getID())
	}))
}

var testSigCacheMutex sync.Mutex
var testSigCache = map[ID]*signature{}

func testCacheSig(frameID ID, sig *signature) {
	testSigCacheMutex.Lock()
	testSigCache[frameID] = sig
	testSigCacheMutex.Unlock()
}

func testCachedSig(frameID ID) (*signature, bool) {
	testSigCacheMutex.Lock()
	sig, ok := testSigCache[frameID]
	testSigCacheMutex.Unlock()
	return sig, ok
}

func testFrameFor(b *Bounce, br catchUpAble) frame {
	frameType, payload, sigVersion, sigData, ok := b.resolveWireFrame(br)
	if !ok {
		if sig, cached := testCachedSig(br.getID()); cached {
			return testFrameFromSig(br.getID(), sig)
		}
		panic("missing signature for test catchUpAble")
	}
	return frame{
		ID:               br.getID(),
		Type:             frameType,
		Payload:          payload,
		SignatureVersion: sigVersion,
		SignatureData:    sigData,
	}
}

func testFrameFromSig(id ID, sig *signature) frame {
	return frame{
		ID:               id,
		Type:             sig.FrameType,
		Payload:          sig.Payload,
		SignatureVersion: sig.Version,
		SignatureData:    sig.wireData(),
	}
}

func testHandleSigned(b *Bounce, peer ID, frameType uint16, payload []byte, sigVersion uint32, sigData []byte, catchUp bool) (broadcastable, bool) {
	sig, ok, _ := b.resolveIncomingSignature(frameType, sigVersion, payload, sigData, catchUp)
	if !ok {
		return nil, false
	}
	handler := b.getHandlers(b.encrypted)[frameType]
	return handler(peer, payload, sig, catchUp)
}

func deliverSigned(dst *Bounce, peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	return testHandleSigned(dst, peer, sig.FrameType, payload, sig.Version, sig.wireData(), catchUp)
}

func deliverStored(dst *Bounce, peer ID, src *Bounce, br sendable, catchUp bool) (broadcastable, bool) {
	frameType, payload, sigVersion, sigData, ok := src.resolveWireFrame(br)
	if !ok {
		if idObj, hasID := br.(identifiable); hasID {
			if sig, cached := testCachedSig(idObj.getID()); cached {
				return testHandleSigned(dst, peer, sig.FrameType, sig.Payload, sig.Version, sig.wireData(), catchUp)
			}
		}
		return nil, false
	}
	return testHandleSigned(dst, peer, frameType, payload, sigVersion, sigData, catchUp)
}

func expireGroupMessage(t *testing.T, b *Bounce, id ID) {
	t.Helper()
	assert.NoError(t, deleteEach[groupMessage](b.database, "id = ?", id))
	b.emit(DeleteItem{ID: id})
}

func expireDirectMessage(t *testing.T, b *Bounce, id ID) {
	t.Helper()
	assert.NoError(t, deleteEach[directMessage](b.database, "id = ?", id))
	b.emit(DeleteItem{ID: id})
}
