package tests

import (
	"bytes"
	"crypto/rand"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bounce-chat/bounce/chat"
	"github.com/cretz/bine/torutil"
	"github.com/cretz/bine/torutil/ed25519"
)

const defaultTimeout = 10 * time.Second

var errNetworkClosed = errors.New("test network closed")
var testNetworkAddressPattern = regexp.MustCompile(`\b[a-z2-7]{56}\b`)

// --- In-memory network mesh --------------------------------------------------

type testMesh struct {
	mu    sync.Mutex
	hosts map[string]map[string]*testNetwork
}

func newTestMesh() *testMesh {
	return &testMesh{
		hosts: map[string]map[string]*testNetwork{},
	}
}

func (m *testMesh) newNetwork(name string) *testNetwork {
	if name == "" {
		name = "testnet"
	}
	kp, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic("failed to generate test network key: " + err.Error())
	}
	addr := torutil.OnionServiceIDFromV3PublicKey(kp.PublicKey())
	n := &testNetwork{
		mesh:       m,
		name:       name,
		publicKey:  kp.PublicKey(),
		privateKey: kp.PrivateKey(),
		address:    addr,
		done:       make(chan struct{}),
		online:     make(chan struct{}),
		incoming:   make(chan net.Conn, 16),
		conns:      map[net.Conn]struct{}{},
	}
	m.mu.Lock()
	if m.hosts[name] == nil {
		m.hosts[name] = map[string]*testNetwork{}
	}
	m.hosts[name][addr] = n
	m.mu.Unlock()
	return n
}

func (m *testMesh) lookup(networkName, address string) (*testNetwork, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if byAddr := m.hosts[networkName]; byAddr != nil {
		h, ok := byAddr[address]
		return h, ok
	}
	return nil, false
}

type testNetwork struct {
	mesh       *testMesh
	name       string
	publicKey  ed25519.PublicKey
	privateKey ed25519.PrivateKey
	address    string

	mu            sync.Mutex
	offline       bool
	blocked       bool
	closed        bool
	done          chan struct{}
	online        chan struct{}
	onlineClosed  bool
	incoming      chan net.Conn
	conns         map[net.Conn]struct{}
	callbacks     chat.NetworkCallbacks
	rekeyCount    int
	lastMasterKey []byte
	dialEntered   chan struct{}
	dialRelease   chan struct{}
}

func (n *testNetwork) SetDialGate(entered, release chan struct{}) {
	n.mu.Lock()
	n.dialEntered = entered
	n.dialRelease = release
	n.mu.Unlock()
}

func (n *testNetwork) Load(_ string, masterKey []byte) {
	n.mu.Lock()
	n.lastMasterKey = append([]byte(nil), masterKey...)
	n.mu.Unlock()
}

func (n *testNetwork) Rekey(_ string, _ []byte, masterKey []byte) error {
	n.mu.Lock()
	n.rekeyCount++
	n.lastMasterKey = append([]byte(nil), masterKey...)
	n.mu.Unlock()
	return nil
}

func (n *testNetwork) Start(callbacks chat.NetworkCallbacks) {
	n.mu.Lock()
	n.callbacks = callbacks
	done := n.done
	offline := n.offline
	n.mu.Unlock()

	if !offline {
		callbacks.NetworkOnline(n.Name())
		n.mu.Lock()
		if !n.onlineClosed {
			n.onlineClosed = true
			close(n.online)
		}
		n.mu.Unlock()
	}
	<-done
}

func (n *testNetwork) Address() string { return n.address }
func (n *testNetwork) Name() string    { return n.name }

func (n *testNetwork) Accept() (net.Conn, error, bool) {
	n.mu.Lock()
	incoming := n.incoming
	done := n.done
	n.mu.Unlock()

	select {
	case c := <-incoming:
		return c, nil, false
	case <-done:
		return nil, errNetworkClosed, true
	}
}

func (n *testNetwork) Dial(address string) (net.Conn, error) {
	n.mu.Lock()
	localOffline := n.offline || n.blocked || n.closed
	localDone := n.done
	entered := n.dialEntered
	release := n.dialRelease
	n.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		select {
		case <-release:
		case <-localDone:
			return nil, errNetworkClosed
		}
	}
	if localOffline {
		return nil, errors.New("local test network is offline")
	}

	host, ok := n.mesh.lookup(n.name, address)
	if !ok {
		return nil, errors.New("address not found in test mesh")
	}

	host.mu.Lock()
	remoteOffline := host.offline || host.blocked || host.closed
	remoteIncoming := host.incoming
	remoteDone := host.done
	host.mu.Unlock()
	if remoteOffline {
		return nil, errors.New("remote test network is offline")
	}

	clientRaw, serverRaw := net.Pipe()
	clientConn := &testConn{
		Conn:       clientRaw,
		localAddr:  testAddr{network: n.name, address: n.address},
		remoteAddr: testAddr{network: n.name, address: address},
	}
	serverConn := &testConn{
		Conn:       serverRaw,
		localAddr:  testAddr{network: n.name, address: address},
		remoteAddr: testAddr{network: n.name, address: n.address},
	}

	n.trackConn(clientRaw)
	host.trackConn(serverRaw)

	select {
	case remoteIncoming <- serverConn:
		return clientConn, nil
	case <-remoteDone:
		_ = clientRaw.Close()
		_ = serverRaw.Close()
		return nil, errors.New("remote test network shut down")
	case <-localDone:
		_ = clientRaw.Close()
		_ = serverRaw.Close()
		return nil, errors.New("local test network shut down")
	}
}

func (n *testNetwork) trackConn(c net.Conn) {
	n.mu.Lock()
	if n.conns == nil {
		n.conns = map[net.Conn]struct{}{}
	}
	n.conns[c] = struct{}{}
	n.mu.Unlock()
}

func (n *testNetwork) closeActiveConns() {
	n.mu.Lock()
	conns := make([]net.Conn, 0, len(n.conns))
	for c := range n.conns {
		conns = append(conns, c)
	}
	n.conns = map[net.Conn]struct{}{}
	n.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// DropNetwork simulates a single network transport becoming unreachable without
// firing Bounce's global NetworkOffline callback (for multi-network failover tests).
func (n *testNetwork) DropNetwork() {
	n.mu.Lock()
	n.blocked = true
	n.mu.Unlock()
	n.closeActiveConns()
}

func (n *testNetwork) Sign(message []byte) []byte {
	return ed25519.Sign(n.privateKey, message)
}

func (n *testNetwork) VerifySignature(address string, message []byte, signature []byte) bool {
	pub, err := torutil.PublicKeyFromV3OnionServiceID(address)
	if err != nil {
		return false
	}
	return ed25519.Verify(pub, message, signature)
}

func (n *testNetwork) ValidAddress(address string) bool {
	if len(address) != 56 || address != strings.ToLower(strings.TrimSpace(address)) {
		return false
	}
	_, err := torutil.PublicKeyFromV3OnionServiceID(address)
	return err == nil
}

func (n *testNetwork) AddressPattern() *regexp.Regexp {
	return testNetworkAddressPattern
}

func (n *testNetwork) Relay() {}

func (n *testNetwork) Shutdown() {
	n.mu.Lock()
	if !n.closed {
		n.closed = true
		close(n.done)
	}
	n.mu.Unlock()
}

func (n *testNetwork) Reopen() {
	n.mu.Lock()
	if n.closed {
		n.closed = false
		n.done = make(chan struct{})
		n.online = make(chan struct{})
		n.onlineClosed = false
		n.incoming = make(chan net.Conn, 16)
		n.callbacks = chat.NetworkCallbacks{}
	}
	n.mu.Unlock()
}

func (n *testNetwork) SetOffline(off bool) {
	n.mu.Lock()
	wasOffline := n.offline
	n.offline = off
	cb := n.callbacks
	closed := n.closed
	n.mu.Unlock()

	if !closed && wasOffline != off {
		if off && cb.NetworkOffline != nil {
			cb.NetworkOffline(n.Name())
		} else if !off && cb.NetworkOnline != nil {
			cb.NetworkOnline(n.Name())
		}
	}
}

func (n *testNetwork) RekeyCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.rekeyCount
}

func (n *testNetwork) waitOnline(t *testing.T) {
	t.Helper()
	n.mu.Lock()
	ch := n.online
	n.mu.Unlock()
	select {
	case <-ch:
	case <-time.After(defaultTimeout):
		t.Fatalf("timed out waiting for test network %q to come online", n.name)
	}
}

type testAddr struct {
	network string
	address string
}

func (a testAddr) Network() string { return a.network }
func (a testAddr) String() string  { return a.address }

type testConn struct {
	net.Conn
	localAddr  net.Addr
	remoteAddr net.Addr
}

func (c *testConn) LocalAddr() net.Addr  { return c.localAddr }
func (c *testConn) RemoteAddr() net.Addr { return c.remoteAddr }

// --- In-memory SecretStore and test FileStore --------------------------------

type testSecretStore struct {
	mu          sync.Mutex
	secret      []byte
	unavailable error
}

func (s *testSecretStore) Get() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable != nil {
		return nil, s.unavailable
	}
	if len(s.secret) == 0 {
		return nil, chat.ErrSecretNotFound
	}
	return append([]byte(nil), s.secret...), nil
}

func (s *testSecretStore) Store(secret []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable != nil {
		return s.unavailable
	}
	s.secret = append([]byte(nil), secret...)
	return nil
}

func (s *testSecretStore) Clear() {
	s.mu.Lock()
	s.secret = nil
	s.mu.Unlock()
}

func (s *testSecretStore) SetUnavailable(err error) {
	s.mu.Lock()
	s.unavailable = err
	s.mu.Unlock()
}

type testFileStore struct {
	mu         sync.Mutex
	InPlace    bool
	Unreadable map[string]bool
	Released   []string
	Removed    []string
	Renamed    [][2]string
}

func (s *testFileStore) Open(location string) (*os.File, error) {
	s.mu.Lock()
	unreadable := s.Unreadable != nil && s.Unreadable[location]
	s.mu.Unlock()
	if unreadable {
		return nil, os.ErrPermission
	}
	return os.Open(location)
}

func (s *testFileStore) Create(location string) (*os.File, error) {
	return os.OpenFile(location, os.O_RDWR|os.O_CREATE, 0600)
}

func (s *testFileStore) Partial(location string) string {
	s.mu.Lock()
	inPlace := s.InPlace
	s.mu.Unlock()
	if inPlace {
		return location
	}
	return location + ".bouncedownload"
}

func (s *testFileStore) Rename(from, to string) error {
	s.mu.Lock()
	s.Renamed = append(s.Renamed, [2]string{from, to})
	s.mu.Unlock()
	return os.Rename(from, to)
}

func (s *testFileStore) Remove(location string) error {
	s.mu.Lock()
	s.Removed = append(s.Removed, location)
	s.mu.Unlock()
	return os.Remove(location)
}

func (s *testFileStore) Release(location string) error {
	s.mu.Lock()
	s.Released = append(s.Released, location)
	s.mu.Unlock()
	return nil
}

func (s *testFileStore) SetUnreadable(location string, unreadable bool) {
	s.mu.Lock()
	if s.Unreadable == nil {
		s.Unreadable = map[string]bool{}
	}
	s.Unreadable[location] = unreadable
	s.mu.Unlock()
}

func (s *testFileStore) HasReleased(location string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.Released {
		if r == location {
			return true
		}
	}
	return false
}

func newTestPlatform(t *testing.T, withKeystore bool) (chat.Platform, *testSecretStore, *testFileStore) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bounce-itest-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0700); err != nil {
		t.Fatalf("failed to create blobs dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})
	files := &testFileStore{}
	var secrets *testSecretStore
	var secretStore chat.SecretStore
	if withKeystore {
		secrets = &testSecretStore{}
		secretStore = secrets
	}
	return chat.Platform{
		ConfigDirectory: dir,
		Secrets:         secretStore,
		Files:           files,
	}, secrets, files
}

// --- Event stream recorder ---------------------------------------------------

type eventLog struct {
	mu     sync.Mutex
	events []chat.Event
	notify chan struct{}
	closed bool
}

func newEventLog() *eventLog {
	return &eventLog{
		notify: make(chan struct{}),
	}
}

func (l *eventLog) append(ev chat.Event) {
	l.mu.Lock()
	l.events = append(l.events, ev)
	close(l.notify)
	l.notify = make(chan struct{})
	l.mu.Unlock()
}

func (l *eventLog) close() {
	l.mu.Lock()
	if !l.closed {
		l.closed = true
		close(l.notify)
	}
	l.mu.Unlock()
}

func (l *eventLog) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events)
}

func (l *eventLog) snapshot() []chat.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]chat.Event, len(l.events))
	copy(out, l.events)
	return out
}

// --- Black-box testClient ----------------------------------------------------

type testClient struct {
	mesh     *testMesh
	networks []*testNetwork
	platform chat.Platform
	secrets  *testSecretStore
	files    *testFileStore

	mu       sync.Mutex
	engine   chat.Engine
	log      *eventLog
	done     chan struct{}
	initial  chat.InitialState
	userID   chat.ID
	deviceID chat.ID
}

type clientOptions struct {
	networkNames []string
	withKeystore bool
	password     string
}

func openTestClient(t *testing.T, mesh *testMesh, opts clientOptions) *testClient {
	t.Helper()
	if len(opts.networkNames) == 0 {
		opts.networkNames = []string{"testnet"}
	}
	plat, secrets, files := newTestPlatform(t, opts.withKeystore)
	nets := make([]*testNetwork, len(opts.networkNames))
	chatNets := make([]chat.Network, len(opts.networkNames))
	for i, name := range opts.networkNames {
		n := mesh.newNetwork(name)
		nets[i] = n
		chatNets[i] = n
	}
	c := &testClient{
		mesh:     mesh,
		networks: nets,
		platform: plat,
		secrets:  secrets,
		files:    files,
	}
	if err := c.start(t, opts.password); err != nil {
		t.Fatalf("chat.Open failed: %v", err)
	}
	t.Cleanup(c.Shutdown)
	return c
}

func (c *testClient) start(t *testing.T, password string) error {
	t.Helper()
	chatNets := make([]chat.Network, len(c.networks))
	for i, n := range c.networks {
		chatNets[i] = n
	}
	eng, err := chat.Open(chatNets, c.platform, password)
	if err != nil {
		return err
	}
	el := newEventLog()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer el.close()
		for ev := range eng.Events() {
			el.append(ev)
		}
	}()

	c.mu.Lock()
	c.engine = eng
	c.log = el
	c.done = done
	c.mu.Unlock()

	// Contract: InitialState is always the very first event emitted by Open.
	first := awaitAnyEventFrom(t, c, 0, defaultTimeout)
	initState, ok := first.(chat.InitialState)
	if !ok {
		t.Fatalf("expected first event from Open to be chat.InitialState, got %T", first)
	}
	c.mu.Lock()
	c.initial = initState
	if initState.Profile != nil {
		c.userID = initState.Profile.ID
	}
	for _, d := range initState.SyncDevices {
		if d.Local {
			c.deviceID = d.ID
			break
		}
	}
	c.mu.Unlock()
	return nil
}

func (c *testClient) Engine() chat.Engine {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.engine
}

func (c *testClient) InitialState() chat.InitialState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.initial
}

func (c *testClient) UserID() chat.ID {
	c.mu.Lock()
	uid := c.userID
	eng := c.engine
	c.mu.Unlock()
	if uid != chat.NilID {
		return uid
	}
	if eng != nil {
		return eng.CurrentUserID()
	}
	return chat.NilID
}

func (c *testClient) DeviceID() chat.ID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deviceID
}

func (c *testClient) Mark() int {
	c.mu.Lock()
	el := c.log
	c.mu.Unlock()
	if el == nil {
		return 0
	}
	return el.len()
}

func (c *testClient) Events() []chat.Event {
	c.mu.Lock()
	el := c.log
	c.mu.Unlock()
	if el == nil {
		return nil
	}
	return el.snapshot()
}

func (c *testClient) DoAction(t *testing.T, fn func(actionID chat.ID)) chat.ActionResult {
	t.Helper()
	from := c.Mark()
	actionID := chat.NewID()
	fn(actionID)
	return awaitEventFrom(t, c, from, defaultTimeout, func(r chat.ActionResult) bool {
		return r.ActionID == actionID
	})
}

func (c *testClient) MustAction(t *testing.T, fn func(actionID chat.ID)) {
	t.Helper()
	res := c.DoAction(t, fn)
	if !res.OK {
		t.Fatalf("action failed (code=%q): %s", res.ErrorCode, res.Error)
	}
}

func (c *testClient) SetOffline(off bool) {
	for _, n := range c.networks {
		n.SetOffline(off)
	}
}

func (c *testClient) Shutdown() {
	c.mu.Lock()
	eng := c.engine
	done := c.done
	c.engine = nil
	c.done = nil
	c.mu.Unlock()

	if eng != nil {
		eng.Shutdown()
	}
	if done != nil {
		<-done
	}
}

func (c *testClient) TryRestart(t *testing.T, password string) error {
	t.Helper()
	c.Shutdown()
	for _, n := range c.networks {
		n.Reopen()
	}
	return c.start(t, password)
}

func (c *testClient) Restart(t *testing.T, password string) {
	t.Helper()
	if err := c.TryRestart(t, password); err != nil {
		t.Fatalf("Restart failed: %v", err)
	}
	awaitEventFrom(t, c, 0, defaultTimeout, func(chat.NetworkOnline) bool { return true })
}

func awaitAnyEventFrom(t *testing.T, c *testClient, from int, timeout time.Duration) chat.Event {
	t.Helper()
	c.mu.Lock()
	el := c.log
	c.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		el.mu.Lock()
		if from < len(el.events) {
			ev := el.events[from]
			el.mu.Unlock()
			return ev
		}
		if el.closed {
			el.mu.Unlock()
			t.Fatalf("event stream closed before receiving event at index %d", from)
		}
		ch := el.notify
		el.mu.Unlock()

		select {
		case <-ch:
		case <-timer.C:
			t.Fatalf("timed out waiting for any event after %v", timeout)
		}
	}
}

func awaitEvent[T chat.Event](t *testing.T, c *testClient, pred func(T) bool) T {
	t.Helper()
	return awaitEventFrom(t, c, 0, defaultTimeout, pred)
}

func awaitEventFrom[T chat.Event](t *testing.T, c *testClient, from int, timeout time.Duration, pred func(T) bool) T {
	t.Helper()
	c.mu.Lock()
	el := c.log
	c.mu.Unlock()

	var zero T
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	idx := from
	for {
		el.mu.Lock()
		for idx < len(el.events) {
			ev := el.events[idx]
			idx++
			if typed, ok := ev.(T); ok && (pred == nil || pred(typed)) {
				el.mu.Unlock()
				return typed
			}
		}
		if el.closed {
			el.mu.Unlock()
			t.Fatalf("event stream closed before receiving %T", zero)
		}
		ch := el.notify
		el.mu.Unlock()

		select {
		case <-ch:
		case <-timer.C:
			el.mu.Lock()
			seen := make([]string, 0, len(el.events)-from)
			for _, ev := range el.events[from:] {
				seen = append(seen, ev.EventType())
			}
			el.mu.Unlock()
			t.Fatalf("timed out waiting for %T after %v (events since mark %d: %v)", zero, timeout, from, seen)
		}
	}
}

func assertNoEventFrom[T chat.Event](t *testing.T, c *testClient, from int, wait time.Duration, pred func(T) bool) {
	t.Helper()
	c.mu.Lock()
	el := c.log
	c.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	idx := from
	for {
		el.mu.Lock()
		for idx < len(el.events) {
			ev := el.events[idx]
			idx++
			if typed, ok := ev.(T); ok && (pred == nil || pred(typed)) {
				el.mu.Unlock()
				t.Fatalf("unexpectedly received event %T: %+v", typed, typed)
			}
		}
		if el.closed {
			el.mu.Unlock()
			return
		}
		ch := el.notify
		el.mu.Unlock()

		select {
		case <-ch:
		case <-timer.C:
			return
		}
	}
}

// --- Black-box encrypted device host -----------------------------------------

type testEncryptedHost struct {
	mesh     *testMesh
	net      *testNetwork
	platform chat.Platform

	mu   sync.Mutex
	host chat.EncryptedDevice
}

func newEncryptedHost(t *testing.T, mesh *testMesh) *testEncryptedHost {
	t.Helper()
	plat, _, _ := newTestPlatform(t, false)
	n := mesh.newNetwork("testnet")
	h := &testEncryptedHost{
		mesh:     mesh,
		net:      n,
		platform: plat,
	}
	dev, err := chat.OpenEncryptedDevice([]chat.Network{n}, plat)
	if err != nil {
		t.Fatalf("OpenEncryptedDevice failed: %v", err)
	}
	h.host = dev
	n.waitOnline(t)
	t.Cleanup(h.Shutdown)
	return h
}

func (h *testEncryptedHost) SetupString() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.host.SetupString()
}

func (h *testEncryptedHost) DeviceID() chat.ID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.host.DeviceID()
}

func (h *testEncryptedHost) SetOffline(off bool) {
	h.net.SetOffline(off)
}

func (h *testEncryptedHost) Shutdown() {
	h.mu.Lock()
	dev := h.host
	h.host = nil
	h.mu.Unlock()
	if dev != nil {
		dev.Shutdown()
	}
}

func (h *testEncryptedHost) Restart(t *testing.T) {
	t.Helper()
	h.Shutdown()
	h.net.Reopen()
	dev, err := chat.OpenEncryptedDevice([]chat.Network{h.net}, h.platform)
	if err != nil {
		t.Fatalf("OpenEncryptedDevice restart failed: %v", err)
	}
	h.mu.Lock()
	h.host = dev
	h.mu.Unlock()
	h.net.waitOnline(t)
}

// --- High-level black-box flow helpers ---------------------------------------

func newUser(t *testing.T, mesh *testMesh, name string, networkNames ...string) *testClient {
	t.Helper()
	c := openTestClient(t, mesh, clientOptions{
		networkNames: networkNames,
		withKeystore: true,
	})
	awaitEvent(t, c, func(chat.NetworkOnline) bool { return true })
	from := c.Mark()
	c.MustAction(t, func(id chat.ID) {
		c.Engine().SetProfile(name, nil, name+"-device", id)
	})
	ps := awaitEventFrom(t, c, from, defaultTimeout, func(chat.ProfileSet) bool { return true })
	c.mu.Lock()
	c.userID = ps.User.ID
	c.deviceID = ps.Device.ID
	c.mu.Unlock()
	return c
}

func addContact(t *testing.T, offerer, requester *testClient) {
	t.Helper()
	fromOffer := offerer.Mark()
	fromReq := requester.Mark()

	reqID := chat.NewID()
	offerer.Engine().RequestAddUserString(reqID)
	addStr := awaitEventFrom(t, offerer, fromOffer, defaultTimeout, func(ev chat.AddUserString) bool {
		return ev.ActionID == reqID
	})

	requester.MustAction(t, func(id chat.ID) {
		requester.Engine().RequestToAddUser(addStr.Value, id)
	})

	awaitEventFrom(t, offerer, fromOffer, defaultTimeout, func(ev chat.UserAdded) bool {
		return ev.User.ID == requester.UserID()
	})
	awaitEventFrom(t, requester, fromReq, defaultTimeout, func(ev chat.UserAdded) bool {
		return ev.User.ID == offerer.UserID()
	})
}

func pairSyncDevice(t *testing.T, existing *testClient, mesh *testMesh, networkNames ...string) *testClient {
	t.Helper()
	peer := openTestClient(t, mesh, clientOptions{
		networkNames: networkNames,
		withKeystore: true,
	})
	awaitEvent(t, peer, func(chat.NetworkOnline) bool { return true })

	fromExisting := existing.Mark()
	fromPeer := peer.Mark()

	reqID := chat.NewID()
	existing.Engine().RequestSyncString(reqID)
	syncStr := awaitEventFrom(t, existing, fromExisting, defaultTimeout, func(ev chat.SyncString) bool {
		return ev.ActionID == reqID
	})

	peer.MustAction(t, func(id chat.ID) {
		peer.Engine().RequestToSync(syncStr.Value, id)
	})

	accepted := awaitEventFrom(t, peer, fromPeer, defaultTimeout, func(chat.SyncDeviceRequestAccepted) bool { return true })
	awaitEventFrom(t, peer, fromPeer, defaultTimeout, func(chat.InitialSyncComplete) bool { return true })
	added := awaitEventFrom(t, existing, fromExisting, defaultTimeout, func(ev chat.DeviceAdded) bool {
		return !ev.Local && !ev.Encrypted
	})

	peer.mu.Lock()
	peer.userID = accepted.User.ID
	peer.deviceID = added.ID
	peer.mu.Unlock()
	return peer
}

func claimEncryptedHost(t *testing.T, owner *testClient, host *testEncryptedHost) {
	t.Helper()
	from := owner.Mark()
	owner.MustAction(t, func(id chat.ID) {
		owner.Engine().RequestToManageEncryptedDevice(host.SetupString(), id)
	})
	awaitEventFrom(t, owner, from, defaultTimeout, func(chat.EncryptedDeviceAdded) bool { return true })
}

func createGroup(t *testing.T, creator *testClient, name string, invitees ...*testClient) chat.ID {
	t.Helper()
	inviteIDs := make([]chat.ID, len(invitees))
	for i, u := range invitees {
		inviteIDs[i] = u.UserID()
	}
	from := creator.Mark()
	creator.MustAction(t, func(id chat.ID) {
		creator.Engine().CreateGroup(chat.NewGroup{
			Name:           name,
			InitialInvites: inviteIDs,
		}, id)
	})
	ev := awaitEventFrom(t, creator, from, defaultTimeout, func(ev chat.OpenNewGroupChat) bool {
		return ev.Name == name
	})
	return ev.ID
}

func tinyPNG(t *testing.T, width, height int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("failed to encode png: %v", err)
	}
	return buf.Bytes()
}

// awaitDMFrom waits for a direct message matching pred delivered either live
// (DisplayDirectMessage / DisplaySentDirectMessage) or via catch-up (CatchUpMessages).
func awaitDMFrom(t *testing.T, c *testClient, from int, timeout time.Duration, pred func(chat.DirectMessage) bool) chat.DirectMessage {
	t.Helper()
	c.mu.Lock()
	el := c.log
	c.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	idx := from
	for {
		el.mu.Lock()
		for idx < len(el.events) {
			ev := el.events[idx]
			idx++
			switch typed := ev.(type) {
			case chat.DisplayDirectMessage:
				if pred(typed.DirectMessage) {
					el.mu.Unlock()
					return typed.DirectMessage
				}
			case chat.DisplaySentDirectMessage:
				if pred(typed.DirectMessage) {
					el.mu.Unlock()
					return typed.DirectMessage
				}
			case chat.CatchUpMessages:
				for _, list := range typed.Update.DirectMessages {
					for _, dm := range list {
						if pred(dm) {
							el.mu.Unlock()
							return dm
						}
					}
				}
			}
		}
		if el.closed {
			el.mu.Unlock()
			t.Fatalf("event stream closed before receiving matching direct message")
		}
		ch := el.notify
		el.mu.Unlock()

		select {
		case <-ch:
		case <-timer.C:
			t.Fatalf("timed out waiting for direct message after %v", timeout)
		}
	}
}

// awaitGroupMessageFrom waits for a group message matching pred delivered either live
// (DisplayGroupMessage / DisplaySentGroupMessage) or via catch-up (CatchUpMessages).
func awaitGroupMessageFrom(t *testing.T, c *testClient, from int, timeout time.Duration, pred func(chat.GroupMessage) bool) chat.GroupMessage {
	t.Helper()
	c.mu.Lock()
	el := c.log
	c.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	idx := from
	for {
		el.mu.Lock()
		for idx < len(el.events) {
			ev := el.events[idx]
			idx++
			switch typed := ev.(type) {
			case chat.DisplayGroupMessage:
				if pred(typed.GroupMessage) {
					el.mu.Unlock()
					return typed.GroupMessage
				}
			case chat.DisplaySentGroupMessage:
				if pred(typed.GroupMessage) {
					el.mu.Unlock()
					return typed.GroupMessage
				}
			case chat.CatchUpMessages:
				for _, list := range typed.Update.GroupMessages {
					for _, gm := range list {
						if pred(gm) {
							el.mu.Unlock()
							return gm
						}
					}
				}
			}
		}
		if el.closed {
			el.mu.Unlock()
			t.Fatalf("event stream closed before receiving matching group message")
		}
		ch := el.notify
		el.mu.Unlock()

		select {
		case <-ch:
		case <-timer.C:
			t.Fatalf("timed out waiting for group message after %v", timeout)
		}
	}
}

func waitNextSecond() {
	waitAfterTimestamp(time.Now().Unix())
}

func waitAfterTimestamp(ts int64) {
	for time.Now().Unix() <= ts {
		time.Sleep(25 * time.Millisecond)
	}
}
