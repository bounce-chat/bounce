package chat

import (
	"errors"
	"net"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

const keepAliveFrequency = 45 * time.Second
const socketIdleTimeout = 135 * time.Second

const lastSeenUpdateInterval = time.Minute
const sendTimeout = time.Duration(15 * time.Second)
const sendChunkTimeout = time.Duration(120 * time.Second)
const frameWriteDeadline = 30 * time.Second
const chunkWriteDeadline = 120 * time.Second

// chunkDutySwitchRatio and chunkDutySwitchSamples add hysteresis to speed-based chunkDuty selection so
// transient latency spikes never flap bulk transfers between overlays.
const chunkDutySwitchRatio = 0.70
const chunkDutySwitchSamples = 2

// Frame handlers run in their own goroutines, so without a bound a peer could spawn as many as it can
// send frames. Each remote device gets maximumRunningHandlersPerDevice concurrent handlers, and the whole engine
// gets maximumRunningHandlersGlobal, so that many peers cannot collectively exhaust memory either. When the slots
// are full the read loop for that socket blocks, which applies back-pressure to the peer through the
// socket rather than queueing frames in memory.
const maximumRunningHandlersPerDevice = 10
const maximumRunningHandlersGlobal = 256

var errUserBlocked = errors.New("refusing to send to blocked user")

// acquireHandlerSlot takes a slot from slots, giving up if the socket closes first so that a read
// loop parked on a full semaphore cannot outlive its socket.
func acquireHandlerSlot(slots chan struct{}, closer chan struct{}) bool {
	select {
	case slots <- struct{}{}:
		return true
	case <-closer:
		return false
	}
}

func releaseHandlerSlot(slots chan struct{}) {
	<-slots
}

func drain(ch chan sendable) {
	for {
		select {
		case s := <-ch:
			completeSendable(s)
		default:
			return
		}
	}
}

type completableSendable interface {
	complete()
}

func completeSendable(s sendable) {
	if cs, ok := s.(completableSendable); ok {
		cs.complete()
	}
}

func isCatchUp(s sendable) bool {
	return s.getType() == typeCatchUp || s.getType() == typeEncryptedCatchUp
}

type remoteDevice struct {
	sync.Mutex
	peerID               ID
	peerSigGen           uint32
	peerPublicKey        []byte
	messages             chan sendable
	chunks               chan sendable
	sockets              []*socket
	chunkNetwork         string
	chunkSwitchCandidate string
	chunkSwitchStreak    int
	handlerSlots         chan struct{}
	catchUpMutex         sync.Mutex
	catchUpInFlight      bool
	uploadRescan         bool
}

func (rd *remoteDevice) signingKey() (uint32, []byte) {
	rd.Lock()
	defer rd.Unlock()
	return rd.peerSigGen, rd.peerPublicKey
}

func (rd *remoteDevice) beginCatchUp() bool {
	rd.catchUpMutex.Lock()
	defer rd.catchUpMutex.Unlock()
	if rd.catchUpInFlight {
		return false
	}
	rd.catchUpInFlight = true
	return true
}

func (rd *remoteDevice) finishCatchUp() {
	rd.catchUpMutex.Lock()
	rd.catchUpInFlight = false
	rd.uploadRescan = false
	rd.catchUpMutex.Unlock()
}

func (rd *remoteDevice) beginEncryptedUpload() bool {
	rd.catchUpMutex.Lock()
	defer rd.catchUpMutex.Unlock()
	if rd.catchUpInFlight {
		rd.uploadRescan = true
		return false
	}
	rd.catchUpInFlight = true
	rd.uploadRescan = false
	return true
}

func (rd *remoteDevice) finishEncryptedUpload(allowRescan bool) bool {
	rd.catchUpMutex.Lock()
	defer rd.catchUpMutex.Unlock()
	if allowRescan && rd.uploadRescan {
		rd.uploadRescan = false
		return true
	}
	rd.uploadRescan = false
	rd.catchUpInFlight = false
	return false
}

func newRemoteDevice(peerID ID) *remoteDevice {
	return &remoteDevice{
		peerID:       peerID,
		messages:     make(chan sendable, 50),
		chunks:       make(chan sendable, 10),
		sockets:      make([]*socket, 0),
		handlerSlots: make(chan struct{}, maximumRunningHandlersPerDevice),
	}
}

func (rd *remoteDevice) connectedSockets() int {
	rd.Lock()
	defer rd.Unlock()

	count := 0
	for _, s := range rd.sockets {
		s.Lock()
		if s.alive && time.Since(s.lastRead) < socketIdleTimeout {
			count += 1
		}
		s.Unlock()
	}
	return count
}

func socketNetworkName(tunnel *deviceTunnel) string {
	if tunnel == nil {
		return ""
	}
	if tunnel.underlyingNet != "" {
		return tunnel.underlyingNet
	}
	if tunnel.conn != nil {
		if addr := tunnel.conn.LocalAddr(); addr != nil {
			return addr.Network()
		}
	}
	return ""
}

func (rd *remoteDevice) pruneSockets() {
	rd.Lock()
	toClose := rd.rebalanceSocketsLocked(false)
	rd.Unlock()

	for _, s := range toClose {
		s.close()
	}
}

func (rd *remoteDevice) onSocketRTTUpdated() {
	rd.Lock()
	toClose := rd.rebalanceSocketsLocked(true)
	rd.Unlock()

	for _, s := range toClose {
		s.close()
	}
}

// rebalanceSocketsLocked prunes dead sockets, selects/maintains chunkNetwork by measured RTT with
// hysteresis, enforces the per-network socket budget (2 on chunkNetwork, 1 on each other network),
// and assigns chunkDuty to the lowest-RTT socket on chunkNetwork.  Callers must close returned sockets
// after releasing rd.Mutex.
func (rd *remoteDevice) rebalanceSocketsLocked(evaluateSwitch bool) []*socket {
	var aliveSockets []*socket
	var toClose []*socket
	for _, s := range rd.sockets {
		s.Lock()
		alive := s.alive
		recentRead := time.Since(s.lastRead) < socketIdleTimeout
		s.Unlock()
		if alive && recentRead {
			aliveSockets = append(aliveSockets, s)
		} else {
			toClose = append(toClose, s)
		}
	}

	if len(aliveSockets) == 0 {
		rd.sockets = nil
		rd.chunkNetwork = ""
		rd.chunkSwitchCandidate = ""
		rd.chunkSwitchStreak = 0
		drain(rd.messages)
		drain(rd.chunks)
		return toClose
	}

	byNet := make(map[string][]*socket)
	bestRTT := make(map[string]time.Duration)
	for _, s := range aliveSockets {
		s.Lock()
		netName := s.network
		rtt := s.rtt
		s.Unlock()
		byNet[netName] = append(byNet[netName], s)
		if rtt > 0 {
			if prev, ok := bestRTT[netName]; !ok || rtt < prev {
				bestRTT[netName] = rtt
			}
		}
	}

	// Pick an initial chunkNetwork or fail over immediately if the current chunkNetwork lost all sockets.
	if rd.chunkNetwork == "" || len(byNet[rd.chunkNetwork]) == 0 {
		bestNet := ""
		var bestNetRTT time.Duration
		for netName := range byNet {
			rtt := bestRTT[netName]
			if bestNet == "" {
				bestNet = netName
				bestNetRTT = rtt
				continue
			}
			// Prefer any network with a measured RTT over unmeasured; break ties deterministically.
			if rtt > 0 && (bestNetRTT == 0 || rtt < bestNetRTT) {
				bestNet = netName
				bestNetRTT = rtt
			} else if rtt == bestNetRTT && netName < bestNet {
				bestNet = netName
				bestNetRTT = rtt
			}
		}
		rd.chunkNetwork = bestNet
		rd.chunkSwitchCandidate = ""
		rd.chunkSwitchStreak = 0
	} else if evaluateSwitch {
		curRTT := bestRTT[rd.chunkNetwork]
		bestOtherNet := ""
		var bestOtherRTT time.Duration
		for netName := range byNet {
			if netName == rd.chunkNetwork {
				continue
			}
			rtt := bestRTT[netName]
			if rtt == 0 {
				continue
			}
			if bestOtherNet == "" || rtt < bestOtherRTT || (rtt == bestOtherRTT && netName < bestOtherNet) {
				bestOtherNet = netName
				bestOtherRTT = rtt
			}
		}
		if bestOtherNet != "" && curRTT > 0 && float64(bestOtherRTT) < float64(curRTT)*chunkDutySwitchRatio {
			if rd.chunkSwitchCandidate == bestOtherNet {
				rd.chunkSwitchStreak++
			} else {
				rd.chunkSwitchCandidate = bestOtherNet
				rd.chunkSwitchStreak = 1
			}
			if rd.chunkSwitchStreak >= chunkDutySwitchSamples {
				rd.chunkNetwork = bestOtherNet
				rd.chunkSwitchCandidate = ""
				rd.chunkSwitchStreak = 0
			}
		} else {
			rd.chunkSwitchCandidate = ""
			rd.chunkSwitchStreak = 0
		}
	}

	// Enforce per-network caps: 2 on chunkNetwork, 1 on every other network.
	keptPerNet := make(map[string]int, len(byNet))
	kept := make([]*socket, 0, len(aliveSockets))
	for _, s := range aliveSockets {
		capForNet := 1
		if s.network == rd.chunkNetwork {
			capForNet = connectionsPerDevice
		}
		if keptPerNet[s.network] < capForNet {
			keptPerNet[s.network]++
			kept = append(kept, s)
		} else {
			toClose = append(toClose, s)
		}
	}
	rd.sockets = kept

	// Assign chunkDuty to the lowest-RTT socket on chunkNetwork.
	var chunkSock *socket
	var chunkSockRTT time.Duration
	for _, s := range rd.sockets {
		if s.network != rd.chunkNetwork {
			continue
		}
		s.Lock()
		rtt := s.rtt
		s.Unlock()
		if chunkSock == nil || (rtt > 0 && (chunkSockRTT == 0 || rtt < chunkSockRTT)) {
			chunkSock = s
			chunkSockRTT = rtt
		}
	}
	for _, s := range rd.sockets {
		s.Lock()
		s.chunkDuty = (s == chunkSock)
		s.Unlock()
	}

	return toClose
}

func (rd *remoteDevice) targetSocketsForNetworkLocked(netName string, onlineNetworkCount int) int {
	if rd.chunkNetwork != "" {
		if netName == rd.chunkNetwork {
			return connectionsPerDevice
		}
		return 1
	}
	if onlineNetworkCount <= 1 {
		return connectionsPerDevice
	}
	return 1
}

// missingNetworks returns the subset of onlineNetworks where this peer currently has fewer alive
// sockets than its per-network target (2 on chunkNetwork, 1 on every other network).
func (rd *remoteDevice) missingNetworks(onlineNetworks []string) []string {
	rd.Lock()
	defer rd.Unlock()

	counts := make(map[string]int, len(onlineNetworks))
	for _, s := range rd.sockets {
		s.Lock()
		alive := s.alive && time.Since(s.lastRead) < socketIdleTimeout
		netName := s.network
		s.Unlock()
		if alive {
			counts[netName]++
		}
	}

	var missing []string
	for _, netName := range onlineNetworks {
		if counts[netName] < rd.targetSocketsForNetworkLocked(netName, len(onlineNetworks)) {
			missing = append(missing, netName)
		}
	}
	return missing
}

func (rd *remoteDevice) socketCountOnNetwork(netName string) int {
	rd.Lock()
	defer rd.Unlock()

	count := 0
	for _, s := range rd.sockets {
		s.Lock()
		alive := s.alive && time.Since(s.lastRead) < socketIdleTimeout
		n := s.network
		s.Unlock()
		if alive && n == netName {
			count++
		}
	}
	return count
}

func (rd *remoteDevice) chunkDutyNetwork() string {
	rd.Lock()
	defer rd.Unlock()
	return rd.chunkNetwork
}

func (rd *remoteDevice) addTunnel(tunnel *deviceTunnel) (*socket, bool) {
	return rd.addTunnelWithRTT(tunnel, 0)
}

func (rd *remoteDevice) addTunnelWithRTT(tunnel *deviceTunnel, handshakeRTT time.Duration) (*socket, bool) {
	rd.Lock()
	if len(tunnel.peerPublicKey) > 0 {
		rd.peerSigGen = tunnel.peerSigGen
		rd.peerPublicKey = tunnel.peerPublicKey
	}

	wasDisconnected := true
	for _, existing := range rd.sockets {
		existing.Lock()
		alive := existing.alive && time.Since(existing.lastRead) < socketIdleTimeout
		existing.Unlock()
		if alive {
			wasDisconnected = false
			break
		}
	}

	s := &socket{
		underlying: tunnel,
		network:    socketNetworkName(tunnel),
		alive:      true,
		lastRead:   time.Now(),
		rtt:        handshakeRTT,
		pongs:      make(chan [8]byte, 4),
		closer:     make(chan struct{}),
	}
	rd.sockets = append(rd.sockets, s)
	toClose := rd.rebalanceSocketsLocked(false)
	rd.Unlock()

	for _, closedSock := range toClose {
		closedSock.close()
	}
	return s, wasDisconnected
}

func (rd *remoteDevice) shutdown() {
	rd.Lock()
	sockets := append([]*socket(nil), rd.sockets...)
	rd.Unlock()

	for _, s := range sockets {
		s.close()
	}
}

func (rd *remoteDevice) closeSocketsForNetwork(networkName string) bool {
	rd.Lock()
	var matching []*socket
	for _, s := range rd.sockets {
		if s.network == networkName {
			matching = append(matching, s)
		}
	}
	rd.Unlock()

	for _, s := range matching {
		s.close()
	}
	if len(matching) > 0 {
		rd.pruneSockets()
		return true
	}
	return false
}

func (rd *remoteDevice) send(s sendable) {
	if rd.connectedSockets() == 0 {
		completeSendable(s)
		return
	}

	if isCatchUp(s) {
		select {
		case rd.messages <- s:
		default:
			completeSendable(s)
			log.Warn("dropping catch up from outgoing remote device channel, channel is backed up")
		}
		return
	}

	select {
	case rd.messages <- s:
	case <-time.After(sendTimeout):
		log.Warn("dropping sendable frame from outgoing remote device channel, channel is backed up")
	}
}

func (rd *remoteDevice) sendChunk(s sendable) {
	if rd.connectedSockets() == 0 {
		return
	}

	select {
	case rd.chunks <- s:
	case <-time.After(sendChunkTimeout):
		log.Warn("dropping chunk from outgoing remote device channel, channel is backed up")
	}
}

type socket struct {
	sync.Mutex
	underlying       *deviceTunnel
	network          string
	alive            bool
	lastRead         time.Time
	chunkDuty        bool
	rtt              time.Duration
	pendingPingNonce [8]byte
	pendingPingSent  time.Time
	hasPendingPing   bool
	pongs            chan [8]byte
	closer           chan struct{}
	closeOnce        sync.Once
}

func (s *socket) nextKeepAlivePing() *keepAlive {
	ping, nonce := newKeepAlivePing()
	s.Lock()
	s.pendingPingNonce = nonce
	s.pendingPingSent = time.Now()
	s.hasPendingPing = true
	s.Unlock()
	return ping
}

func (s *socket) queuePong(nonce [8]byte) {
	if s.pongs == nil {
		return
	}
	select {
	case s.pongs <- nonce:
	default:
	}
}

func (s *socket) recordKeepAlivePong(nonce [8]byte) bool {
	s.Lock()
	if !s.hasPendingPing || s.pendingPingNonce != nonce {
		s.Unlock()
		return false
	}
	sample := time.Since(s.pendingPingSent)
	if sample < time.Millisecond {
		sample = time.Millisecond
	}
	s.hasPendingPing = false
	if s.rtt == 0 {
		s.rtt = sample
	} else {
		s.rtt = (s.rtt*7 + sample*3) / 10
	}
	s.Unlock()
	return true
}

func (s *socket) recordRTTSample(sample time.Duration) {
	if sample < time.Millisecond {
		sample = time.Millisecond
	}
	s.Lock()
	if s.rtt == 0 {
		s.rtt = sample
	} else {
		s.rtt = (s.rtt*7 + sample*3) / 10
	}
	s.Unlock()
}

// readTrackingConn wraps a net.Conn so socket.lastRead advances whenever bytes
// arrive on the wire, keeping slow multi-megabyte frame reads from being pruned
// as idle before the full frame finishes arriving.  When bounce is set, it also
// marks catch-up frames in transit so the reference retry loop does not send a
// duplicate request while a slow catch-up is actively streaming in.
type readTrackingConn struct {
	net.Conn
	sock   *socket
	bounce *Bounce
	peer   ID
}

func (c readTrackingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.sock.Lock()
		c.sock.lastRead = time.Now()
		c.sock.Unlock()
	}
	return n, err
}

func (c readTrackingConn) onCatchUpReadStart() {
	if c.bounce == nil {
		return
	}
	c.bounce.locks.referenceRequest.Lock()
	c.bounce.referenceState.activeCatchUpPeers[c.peer]++
	c.bounce.locks.referenceRequest.Unlock()
}

func (c readTrackingConn) onCatchUpReadEnd() {
	if c.bounce == nil {
		return
	}
	c.bounce.endActiveCatchUp(c.peer)
}

func (s *socket) close() {
	s.closeOnce.Do(func() {
		s.Lock()
		s.alive = false
		s.Unlock()
		close(s.closer)
		s.underlying.Close()
	})
}

func (b *Bounce) getRemoteDevice(peerID ID) *remoteDevice {
	b.devicePool.deviceMutex.Lock()
	defer b.devicePool.deviceMutex.Unlock()

	rd, ok := b.devicePool.devices[peerID]
	if !ok {
		rd = newRemoteDevice(peerID)
		b.devicePool.devices[peerID] = rd
	}
	return rd
}

func (b *Bounce) insertConnectionIntoDevicePool(conn net.Conn, role handshakeRole, expectedPeerID ID) (*deviceTunnel, error) {
	return b.insertConnectionIntoDevicePoolWithGeneration(conn, protocolGeneration, role, expectedPeerID)
}

func (b *Bounce) insertConnectionIntoDevicePoolWithGeneration(conn net.Conn, expectedGeneration uint32, role handshakeRole, expectedPeerID ID) (*deviceTunnel, error) {
	if b.lifecycle.shutdownStarted.Load() || (b.lifecycle.networkHasBeenOnline.Load() && !b.lifecycle.networkIsOnline.Load()) {
		conn.Close()
		return nil, errors.New("engine offline or shutting down")
	}

	b.devicePool.trackPendingHandshake(conn)
	handshakeStart := time.Now()
	tunnel, err := performDeviceHandshake(
		conn,
		expectedGeneration,
		role,
		b.localDeviceID,
		b.localSigGen,
		b.localPublicSignKey,
		b.localPrivateSignKey,
		expectedPeerID,
		b.limits.getProtocolHandshakeTimeout(),
	)
	handshakeRTT := time.Since(handshakeStart)
	if handshakeRTT < time.Millisecond {
		handshakeRTT = time.Millisecond
	}
	b.devicePool.untrackPendingHandshake(conn)
	if err != nil {
		if errors.Is(err, ErrIncompatibleProtocol) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Warn("closing connection from peer with incompatible protocol generation")
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Debug("device handshake failed")
		}
		return nil, err
	}

	return b.admitVerifiedTunnel(tunnel, handshakeRTT)
}

func (b *Bounce) admitVerifiedTunnel(tunnel *deviceTunnel, handshakeRTT time.Duration) (*deviceTunnel, error) {
	peer := tunnel.RemoteDeviceID()
	if b.lifecycle.shutdownStarted.Load() || (b.lifecycle.networkHasBeenOnline.Load() && !b.lifecycle.networkIsOnline.Load()) || b.peerIsBlocked(peer) {
		tunnel.Close()
		if b.peerIsBlocked(peer) {
			return nil, errUserBlocked
		}
		return nil, errors.New("connection closed during handshake")
	}

	rd := b.getRemoteDevice(peer)
	s, wasDisconnected := rd.addTunnelWithRTT(tunnel, handshakeRTT)

	if b.lifecycle.shutdownStarted.Load() || (b.lifecycle.networkHasBeenOnline.Load() && !b.lifecycle.networkIsOnline.Load()) || b.peerIsBlocked(peer) {
		s.close()
		rd.pruneSockets()
		return nil, errors.New("connection closed during handshake")
	}

	s.Lock()
	alive := s.alive
	s.Unlock()
	if !alive {
		return tunnel, nil
	}

	// If this peer had no live sockets before this connection, any references still sitting in
	// referenceDatabase for it belonged to a dead connection and would otherwise suppress new
	// referenceRequests for referenceRetryInterval (30s) when the peer re-offers on reconnect.
	if wasDisconnected {
		b.forgetReferencesFrom(peer)
		b.setIncompleteOfferFrom(peer, false)
	}

	// Read and write frames from this socket
	if !b.background(func() { b.readFrames(rd, s) }) {
		s.close()
		return tunnel, nil
	}
	if !b.background(func() { b.writeFrames(rd, s) }) {
		s.close()
		return tunnel, nil
	}

	if !b.encrypted {
		// Associate this connection with the user it belongs to, whether the peer is one of their devices or one of
		// their encrypted devices, so the user's pool shows them reachable either way
		if owner, ok := b.peerOwner(peer); ok {
			b.insertRemoteDeviceIntoPool(peer, poolTypeUser, owner)
		}

		// Only start a fresh reference / mailbox flow when transitioning from 0 -> 1 sockets so a
		// secondary socket landing shortly afterwards on another network does not cancel an in-flight offer.
		if wasDisconnected {
			encryptedPeer := b.isEncryptedDevice(peer)
			if encryptedPeer {
				b.background(func() { b.sendMailboxRequest(peer) })
			} else {
				b.cancelPendingReferenceOffers(peer)
				b.sendReferences(peer)
				b.background(func() { b.requestMissingGroupKeysFrom(peer) })
			}
		}
	} else if wasDisconnected {
		b.challengeUnencryptedPeerForReferenceOffer(peer)
	}

	return tunnel, nil
}

func frameAllowedWithoutProfile(frameType uint16) bool {
	allowedFrames := []uint16{
		typeSyncDeviceRequestAccepted,
		typeSyncDeviceRequestRejected,
		typeKeepAlive,
	}

	for _, allowed := range allowedFrames {
		if frameType == allowed {
			return true
		}
	}

	return false
}

func (b *Bounce) getDeviceOrEncryptedSyncDevice(peer ID) (bool, bool, device, encryptedDevice) {
	var deviceIsKnown bool
	var deviceIsEncrypted bool
	var dev device
	var ed encryptedDevice
	dev, deviceIsKnown = b.getDeviceByID(peer)
	if !deviceIsKnown {
		if cu, hasProfile := b.currentUser(); hasProfile {
			err := b.database.Where("id = ? AND user_id = ?", peer, cu.ID).First(&ed).Error
			if err == nil {
				deviceIsKnown = true
				deviceIsEncrypted = true
			}
		}
	}

	return deviceIsKnown, deviceIsEncrypted, dev, ed
}

func (b *Bounce) readFrames(rd *remoteDevice, s *socket) {
	if b.lifecycle.shutdownStarted.Load() {
		s.close()
		return
	}
	handlers := b.getHandlers(b.encrypted)
	peer := rd.peerID

	var profile user
	var profileExists bool
	var deviceIsKnown bool
	var deviceIsEncrypted bool
	var deviceIsAnotherUsersEncryptedDevice bool
	var dev device
	var ed encryptedDevice
	var ownerID ID
	var ownerKnown bool
	// A peer we cannot place is only looked up again once something that could place it has happened
	identities := b.watchPeerIdentities()
	if !b.encrypted {
		profile, profileExists = b.currentUser()
		deviceIsKnown, deviceIsEncrypted, dev, ed = b.getDeviceOrEncryptedSyncDevice(peer)
		if !deviceIsKnown {
			deviceIsAnotherUsersEncryptedDevice = b.isEncryptedDevice(peer)
		}
		ownerID, ownerKnown = b.peerOwner(peer)
	}

	// When this socket last recorded that its device was seen
	var lastSeenRecorded time.Time
	trackedConn := readTrackingConn{Conn: s.underlying, sock: s, bounce: b, peer: peer}

	for {
		maxPayload := uint32(maximumPayloadFromUnknownDevice)
		if b.encrypted {
			if b.peerIsOwner(peer) {
				maxPayload = uint32(maximumPayloadFromKnownDevice)
			} else {
				b.encryptedHost.peerUserKeyMutex.Lock()
				_, verified := b.encryptedHost.peerUserKeys[peer]
				b.encryptedHost.peerUserKeyMutex.Unlock()
				if verified {
					maxPayload = uint32(maximumPayloadFromNonOwnerOnEncryptedDevice)
				}
			}
		} else if deviceIsKnown || deviceIsAnotherUsersEncryptedDevice {
			maxPayload = uint32(maximumPayloadFromKnownDevice)
		}
		frameType, data, sigVersion, sigData, err := readFrameWithLimit(trackedConn, maxPayload)
		if err != nil {
			s.close()
			if !b.lifecycle.shutdownStarted.Load() && rd.connectedSockets() == 0 {
				b.cancelPendingReferenceOffers(peer)
				b.flushCatchUpNotifications(peer)
			}
			return
		}

		if b.devicePool.isRevoked(peer) {
			// Drop everything from a revoked device except what it needs to learn it is revoked
			if !(frameType == typeReferenceRequest || frameType == typeKeepAlive || frameType == typeAck) {
				continue
			}
		}

		identityChanged := identities.changed()
		if !ownerKnown && identityChanged {
			ownerID, ownerKnown = b.peerOwner(peer)
		}
		if ownerKnown && b.blockedUser(ownerID) {
			s.close()
			return
		}

		if b.lifecycle.shutdownStarted.Load() {
			return
		}

		if !b.encrypted {
			// Make sure that we can handle this type of frame without a profile if we don't have one
			if !profileExists {
				// Re-check if we have a profile if needed, just in case one was setup between the last frame and this frame
				profile, profileExists = b.currentUser()
			}
			if !profileExists {
				if !frameAllowedWithoutProfile(frameType) {
					log.WithFields(log.Fields{
						"frame_type": frameType,
						"peer":       peer,
					}).Warn("peer sent a frame that cannot be handled when no profile exists")
					continue
				}
			}

			// Re-check if we're aware of this device, once something has happened that could have made us aware
			if !deviceIsKnown && identityChanged {
				deviceIsKnown, deviceIsEncrypted, dev, ed = b.getDeviceOrEncryptedSyncDevice(peer)
				if !deviceIsKnown {
					deviceIsAnotherUsersEncryptedDevice = b.isEncryptedDevice(peer)
				}
			}
			if deviceIsKnown && profileExists && time.Since(lastSeenRecorded) >= lastSeenUpdateInterval {
				lastSeenRecorded = time.Now()
				lastSeen := lastSeenRecorded.Unix()
				if deviceIsEncrypted {
					b.emit(DeviceLastSeen{ID: ed.ID, LastSeen: lastSeen})
				} else {
					if dev.UserID == profile.ID {
						b.emit(DeviceLastSeen{ID: dev.ID, LastSeen: lastSeen})
					}
				}

				table := "devices"
				if deviceIsEncrypted {
					table = "encrypted_devices"
				}
				err := b.database.Table(table).Where("id = ?", peer).Updates(map[string]interface{}{"last_seen": lastSeen}).Error
				if err != nil {
					log.WithFields(log.Fields{
						"peer":  peer,
						"error": err.Error(),
					}).Error("error updating last time device was seen")
				}
			}
		}

		if frameType == typeKeepAlive {
			if kind, nonce, ok := decodeKeepAlivePingPong(data); ok {
				if kind == keepAliveKindPing {
					s.queuePong(nonce)
				} else if kind == keepAliveKindPong {
					if s.recordKeepAlivePong(nonce) {
						rd.onSocketRTTUpdated()
					}
				}
			}
			continue
		}

		handler, ok := handlers[frameType]
		if !ok {
			log.WithFields(log.Fields{
				"peer": peer,
				"type": frameType,
			}).Error("peer sent an unsupported frame type")
		} else {
			// Wait for a handler slot for this peer and then for the engine as a whole before spawning the
			// handler. While waiting we are not reading from the socket, which is the back-pressure.
			if !acquireHandlerSlot(rd.handlerSlots, s.closer) {
				return
			}
			if !acquireHandlerSlot(b.lifecycle.handlerSlots, s.closer) {
				releaseHandlerSlot(rd.handlerSlots)
				return
			}
			if !b.startHandler() {
				releaseHandlerSlot(b.lifecycle.handlerSlots)
				releaseHandlerSlot(rd.handlerSlots)
				return
			}
			// Snapshot the delivery-record clear generation as the frame leaves the wire so an
			// in-flight ack or relayed frame from before a group rollback cannot resurrect delivery
			// records that clearDeliveryRecordsForFailedDelete / clearGroupDeliveryRecordsForUser wiped.
			clearGen := b.locks.deliveryClearGen.Load()
			go func() {
				defer releaseHandlerSlot(rd.handlerSlots)
				defer releaseHandlerSlot(b.lifecycle.handlerSlots)
				defer b.lifecycle.runningHandlers.Done()
				defer func() {
					if r := recover(); r != nil {
						log.WithFields(log.Fields{
							"peer":  peer,
							"panic": r,
						}).Error("recovered a panic in a handler")
					}
				}()

				log.WithFields(log.Fields{
					"peer": peer,
					"type": frameType,
					"size": len(data),
				}).Debug("handling a frame")

				sig, ok, _ := b.resolveIncomingSignature(frameType, sigVersion, data, sigData, false)
				if !ok {
					return
				}

				var br broadcastable
				var firstTimeSeen bool
				if frameType == typeAck {
					br, firstTimeSeen = b.handleAckWithClearGen(peer, data, clearGen)
				} else {
					br, firstTimeSeen = handler(peer, data, sig, false)
				}
				if br != nil {
					go b.sendAck(peer, br.getType(), br.getID())
					b.markDeliveredToIfGen(br, peer, clearGen)
					if firstTimeSeen {
						b.broadcast(br)
					}
				}
			}()
		}
	}
}

func (b *Bounce) writeFrames(rd *remoteDevice, s *socket) {
	if b.lifecycle.shutdownStarted.Load() {
		return
	}
	peer := rd.peerID
	b.updateUserOnlineStatus(peer)
	encryptedHandlers := b.getHandlers(true)

	identities := b.watchPeerIdentities()
	ownerID, ownerKnown := b.peerOwner(peer)

	writeUnderlying := func(br sendable, deadline time.Duration) error {
		if !ownerKnown && identities.changed() {
			ownerID, ownerKnown = b.peerOwner(peer)
		}
		if ownerKnown && b.blockedUser(ownerID) {
			// Close all connections to blocked users
			return errUserBlocked
		}

		if b.devicePool.isRevoked(peer) {
			// Only send revoked devices frames that are used to tell them they are revoked, and keep alives
			if !(br.getType() == typeReferenceOffer || br.getType() == typeCatchUp || br.getType() == typeUpdateDevice || br.getType() == typeKeepAlive || br.getType() == typeAck) {
				log.WithFields(log.Fields{
					"type": br.getType(),
					"peer": peer,
				}).Warn("attempt to send unexpected frame to revoked device")
				return nil
			}
		}

		// Make sure only frames that can be sent to encrypted devices get sent to encrypted devices
		isEncrypted := b.isEncryptedDevice(peer)
		if isEncrypted {
			if _, ok := encryptedHandlers[br.getType()]; !ok {
				log.WithFields(log.Fields{
					"type": br.getType(),
					"peer": peer,
				}).Error("refusing to send frame that cannot be handled on encrypted device to encrypted device")
				return nil
			}
		}

		frameType, payload, sigVersion, sigData, ok := b.resolveWireFrame(br)
		if !ok {
			return nil
		}

		if deadline > 0 {
			_ = s.underlying.SetWriteDeadline(time.Now().Add(deadline))
		}
		err := writeFrame(s.underlying, frameType, payload, sigVersion, sigData)
		if deadline > 0 {
			_ = s.underlying.SetWriteDeadline(time.Time{})
		}
		if err != nil {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"peer":    peer,
				"network": s.network,
				"type":    br.getType(),
			}).Debug("error writing frame")

			s.close()
			if !b.lifecycle.shutdownStarted.Load() {
				b.updateUserOnlineStatus(peer)
			}

			// If this socket died during a write, but there are other sockets that might still be alive,
			// send references for anything that might not have made it through this socket
			if rd.connectedSockets() > 0 && !b.encrypted {
				b.scheduleSendReferences(peer)
			}
			return err
		}

		return nil
	}

	requeueOrCompleteMessage := func(br sendable, writeErr error) {
		if writeErr == nil || errors.Is(writeErr, errUserBlocked) || rd.connectedSockets() == 0 {
			completeSendable(br)
			return
		}
		select {
		case rd.messages <- br:
		default:
			completeSendable(br)
		}
	}

	requeueChunk := func(br sendable, writeErr error) {
		if writeErr == nil || errors.Is(writeErr, errUserBlocked) || rd.connectedSockets() == 0 {
			return
		}
		select {
		case rd.chunks <- br:
		default:
		}
	}

	sendKeepAlive := time.NewTicker(keepAliveFrequency)
	defer sendKeepAlive.Stop()

	for {
		// Only one socket at a time is responsible for sending chunks, in order to keep other
		// frames delivering in a low latency way while a large file is being transferred
		s.Lock()
		chunkDuty := s.chunkDuty
		s.Unlock()
		if chunkDuty {
			select {
			case <-s.closer:
				log.WithFields(log.Fields{
					"peer": peer,
				}).Debug("closing connection")
				if !b.lifecycle.shutdownStarted.Load() {
					b.updateUserOnlineStatus(peer)
				}
				return
			case nonce := <-s.pongs:
				err := writeUnderlying(newKeepAlivePong(nonce), frameWriteDeadline)
				if err != nil {
					s.close()
					return
				}
			case <-sendKeepAlive.C:
				err := writeUnderlying(s.nextKeepAlivePing(), frameWriteDeadline)
				if err != nil {
					s.close()
					return
				}
			case br := <-rd.messages:
				err := writeUnderlying(br, frameWriteDeadline)
				requeueOrCompleteMessage(br, err)
				if err != nil {
					s.close()
					return
				}
			case br := <-rd.chunks:
				err := writeUnderlying(br, chunkWriteDeadline)
				requeueChunk(br, err)
				if err != nil {
					s.close()
					return
				}
			}
		} else {
			select {
			case <-s.closer:
				log.WithFields(log.Fields{
					"peer": peer,
				}).Debug("closing connection")
				if !b.lifecycle.shutdownStarted.Load() {
					b.updateUserOnlineStatus(peer)
				}
				return
			case nonce := <-s.pongs:
				err := writeUnderlying(newKeepAlivePong(nonce), frameWriteDeadline)
				if err != nil {
					s.close()
					return
				}
			case <-sendKeepAlive.C:
				err := writeUnderlying(s.nextKeepAlivePing(), frameWriteDeadline)
				if err != nil {
					s.close()
					return
				}
			case br := <-rd.messages:
				err := writeUnderlying(br, frameWriteDeadline)
				requeueOrCompleteMessage(br, err)
				if err != nil {
					s.close()
					return
				}
			}
		}
	}
}
