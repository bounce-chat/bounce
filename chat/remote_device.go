package chat

import (
	"errors"
	"net"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

const keepAliveFrequency = time.Duration(15 * time.Second)

const lastSeenUpdateInterval = time.Minute
const sendTimeout = time.Duration(15 * time.Second)
const sendChunkTimeout = time.Duration(120 * time.Second)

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
	network         string
	messages        chan sendable
	chunks          chan sendable
	sockets         []*socket
	pendingConns    map[net.Conn]struct{}
	handlerSlots    chan struct{}
	catchUpMutex    sync.Mutex
	catchUpInFlight bool
	uploadRescan    bool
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

func newRemoteDevice() *remoteDevice {
	rd := &remoteDevice{
		messages:     make(chan sendable, 50),
		chunks:       make(chan sendable, 10),
		sockets:      make([]*socket, 0),
		pendingConns: make(map[net.Conn]struct{}),
		handlerSlots: make(chan struct{}, maximumRunningHandlersPerDevice),
	}

	return rd
}

func (rd *remoteDevice) connectedSockets() int {
	rd.Lock()
	defer rd.Unlock()

	count := 0
	for _, s := range rd.sockets {
		s.Lock()
		if s.alive && time.Since(s.lastRead) < 60*time.Second {
			count += 1
		}
		s.Unlock()
	}
	return count
}

func (rd *remoteDevice) pruneSockets() {
	rd.Lock()
	defer rd.Unlock()

	aliveSockets := []*socket{}
	for _, s := range rd.sockets {
		s.Lock()
		alive := s.alive
		recentRead := time.Since(s.lastRead) < 60*time.Second
		s.Unlock()
		if alive && recentRead {
			aliveSockets = append(aliveSockets, s)
		} else {
			s.close()
		}
	}
	rd.sockets = aliveSockets
	for i, s := range rd.sockets {
		s.Lock()
		if i == 0 {
			s.chunkDuty = true
		} else {
			s.chunkDuty = false
		}
		s.Unlock()
	}

	if len(rd.sockets) > connectionsPerDevice {
		extra := rd.sockets[len(rd.sockets)-1]
		rd.sockets = rd.sockets[:len(rd.sockets)-1]
		extra.close()
	}

	// Drain pending frames when no sockets are connected
	if len(rd.sockets) == 0 {
		drain(rd.messages)
		drain(rd.chunks)
	}
}

func (rd *remoteDevice) addConnection(conn net.Conn) (*socket, bool, error) {
	return rd.addConnectionWithGeneration(conn, protocolGeneration)
}

func (rd *remoteDevice) addConnectionWithGeneration(conn net.Conn, expectedGeneration uint32) (*socket, bool, error) {
	rd.Lock()
	if rd.pendingConns == nil {
		rd.pendingConns = make(map[net.Conn]struct{})
	}
	rd.pendingConns[conn] = struct{}{}
	rd.Unlock()

	err := exchangeProtocolGeneration(conn, expectedGeneration)

	rd.Lock()
	delete(rd.pendingConns, conn)
	if err != nil {
		rd.Unlock()
		return nil, false, err
	}

	// Record which overlay network this peer connected over, so a device we later introduce for them is stamped
	// with their network rather than ours.
	rd.network = conn.RemoteAddr().Network()

	wasDisconnected := true
	for _, existing := range rd.sockets {
		existing.Lock()
		alive := existing.alive && time.Since(existing.lastRead) < 60*time.Second
		existing.Unlock()
		if alive {
			wasDisconnected = false
			break
		}
	}

	s := &socket{
		underlying: conn,
		alive:      true,
		lastRead:   time.Now(),
		closer:     make(chan struct{}),
	}
	rd.sockets = append(rd.sockets, s)
	rd.Unlock()

	rd.pruneSockets()
	return s, wasDisconnected, nil
}

func (rd *remoteDevice) shutdown() {
	rd.Lock()
	sockets := append([]*socket(nil), rd.sockets...)
	pending := make([]net.Conn, 0, len(rd.pendingConns))
	for conn := range rd.pendingConns {
		pending = append(pending, conn)
	}
	rd.Unlock()

	for _, s := range sockets {
		s.close()
	}
	for _, conn := range pending {
		conn.Close()
	}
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
	underlying net.Conn
	alive      bool
	lastRead   time.Time
	chunkDuty  bool
	closer     chan struct{}
	closeOnce  sync.Once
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
	peer   string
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
	referenceRequestMutex.Lock()
	c.bounce.referenceState.activeCatchUpPeers[c.peer]++
	referenceRequestMutex.Unlock()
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

func (b *Bounce) getRemoteDevice(address string) *remoteDevice {
	b.devicePool.deviceMutex.Lock()
	defer b.devicePool.deviceMutex.Unlock()

	rd, ok := b.devicePool.devices[address]
	if !ok {
		rd = newRemoteDevice()
		b.devicePool.devices[address] = rd
	}
	return rd
}

// peerNetwork reports the overlay network a currently-connected peer reached us on, falling back to our own
// network when no live connection has recorded one.  It is the source for the Network stamped on a device we
// introduce for a peer, which must match the network that peer (and everyone else) computes for that device.
func (b *Bounce) peerNetwork(peer string) string {
	rd := b.getRemoteDevice(peer)
	rd.Lock()
	network := rd.network
	rd.Unlock()
	if network == "" {
		return b.network.Name()
	}
	return network
}

func (b *Bounce) insertConnectionIntoDevicePool(conn net.Conn) error {
	if b.shutdownStarted.Load() {
		conn.Close()
		return errors.New("engine shutting down")
	}

	// Get the remote device
	peer := conn.RemoteAddr().String()
	if b.peerIsBlocked(peer) {
		conn.Close()
		return errUserBlocked
	}

	rd := b.getRemoteDevice(peer)
	s, wasDisconnected, err := rd.addConnection(conn)
	if err != nil {
		if errors.Is(err, ErrIncompatibleProtocol) {
			log.WithFields(log.Fields{
				"peer":  peer,
				"error": err.Error(),
			}).Warn("closing connection from peer with incompatible protocol generation")
		} else {
			log.WithFields(log.Fields{
				"peer":  peer,
				"error": err.Error(),
			}).Debug("protocol generation handshake failed")
		}
		return err
	}

	if b.shutdownStarted.Load() || b.peerIsBlocked(peer) {
		s.close()
		rd.pruneSockets()
		return errors.New("connection closed during handshake")
	}

	s.Lock()
	alive := s.alive
	s.Unlock()
	if !alive {
		return nil
	}

	// If this peer had no live sockets before this connection, any references still sitting in
	// referenceDatabase for it belonged to a dead connection and would otherwise suppress new
	// referenceRequests for referenceRetryInterval (30s) when the peer re-offers on reconnect.
	if wasDisconnected {
		b.forgetReferencesFrom(peer)
		b.setIncompleteOfferFrom(peer, false)
	}

	// Read and write frames from this socket
	go b.readFrames(rd, s)
	go b.writeFrames(rd, s)

	if !b.encrypted {
		// Associate this connection with the user it belongs to, whether the peer is one of their devices or one of
		// their encrypted devices, so the user's pool shows them reachable either way
		if owner, ok := b.peerOwner(peer); ok {
			b.insertRemoteDeviceIntoPool(peer, poolTypeUser, owner)
		}

		// If this is an encrypted device, tell it which mailboxes we can read first.  Once its offer/catch-up has
		// landed we upload what it is missing, so we learn what it already holds and avoid re-uploading duplicates.
		encryptedDeviceCacheMutex.Lock()
		_, encryptedPeer := encryptedDeviceCache[peer]
		encryptedDeviceCacheMutex.Unlock()
		if encryptedPeer {
			go b.sendMailboxRequest(peer)
		} else {
			// Cancel any in-flight reference offer stuck waiting on an older/dead socket so
			// this fresh connection starts a clean reference flow immediately.
			b.cancelPendingReferenceOffers(peer)
			b.sendReferences(peer)
		}
	} else {
		b.challengeUnencryptedPeerForReferenceOffer(peer)
	}

	return nil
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

func (b *Bounce) getDeviceOrEncryptedSyncDevice(peer string) (bool, bool, device, encryptedSyncDevice) {
	var deviceIsKnown bool
	var deviceIsEncrypted bool
	var dev device
	var esd encryptedSyncDevice
	dev, deviceIsKnown = b.getDeviceFromAddress(peer)
	if !deviceIsKnown {
		err := b.database.First(&esd, "address = ?", peer).Error
		if err == nil {
			deviceIsKnown = true
			deviceIsEncrypted = true
		}
	}

	return deviceIsKnown, deviceIsEncrypted, dev, esd
}

func (b *Bounce) readFrames(rd *remoteDevice, s *socket) {
	handlers := b.getHandlers(b.encrypted)
	peer := s.underlying.RemoteAddr().String()

	var profile user
	var profileExists bool
	var deviceIsKnown bool
	var deviceIsEncrypted bool
	var deviceIsAnotherUsersEncryptedDevice bool
	var dev device
	var esd encryptedSyncDevice
	var ownerID ID
	var ownerKnown bool
	// A peer we cannot place is only looked up again once something that could place it has happened
	identities := watchPeerIdentities()
	if !b.encrypted {
		profile, profileExists = b.currentUser()
		deviceIsKnown, deviceIsEncrypted, dev, esd = b.getDeviceOrEncryptedSyncDevice(peer)
		if !deviceIsKnown {
			encryptedDeviceCacheMutex.Lock()
			_, deviceIsAnotherUsersEncryptedDevice = encryptedDeviceCache[peer]
			encryptedDeviceCacheMutex.Unlock()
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
				peerUserKeyMutex.Lock()
				_, verified := peerUserKeys[peer]
				peerUserKeyMutex.Unlock()
				if verified {
					maxPayload = uint32(maximumPayloadFromNonOwnerOnEncryptedDevice)
				}
			}
		} else if deviceIsKnown || deviceIsAnotherUsersEncryptedDevice {
			maxPayload = uint32(maximumPayloadFromKnownDevice)
		}
		frameType, data, err := readFrameWithLimit(trackedConn, maxPayload)
		if err != nil {
			s.close()
			if !b.shutdownStarted.Load() && rd.connectedSockets() == 0 {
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
		if ownerKnown && blockedUser(ownerID) {
			s.close()
			return
		}

		if b.shutdownStarted.Load() {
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
				deviceIsKnown, deviceIsEncrypted, dev, esd = b.getDeviceOrEncryptedSyncDevice(peer)
				if !deviceIsKnown {
					encryptedDeviceCacheMutex.Lock()
					_, deviceIsAnotherUsersEncryptedDevice = encryptedDeviceCache[peer]
					encryptedDeviceCacheMutex.Unlock()
				}
			}
			if deviceIsKnown && profileExists && time.Since(lastSeenRecorded) >= lastSeenUpdateInterval {
				lastSeenRecorded = time.Now()
				lastSeen := lastSeenRecorded.Unix()
				if deviceIsEncrypted {
					b.emit(DeviceLastSeen{ID: esd.ID, LastSeen: lastSeen})
				} else {
					if dev.UserID == profile.ID {
						b.emit(DeviceLastSeen{ID: dev.ID, LastSeen: lastSeen})
					}
				}

				table := "devices"
				if deviceIsEncrypted {
					table = "encrypted_sync_devices"
				}
				err := b.database.Table(table).Where("address = ?", peer).Updates(map[string]interface{}{"last_seen": lastSeen}).Error
				if err != nil {
					log.WithFields(log.Fields{
						"peer":  peer,
						"error": err.Error(),
					}).Error("error updating last time device was seen")
				}
			}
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
			if !acquireHandlerSlot(b.handlerSlots, s.closer) {
				releaseHandlerSlot(rd.handlerSlots)
				return
			}
			if !b.startHandler() {
				releaseHandlerSlot(b.handlerSlots)
				releaseHandlerSlot(rd.handlerSlots)
				return
			}
			go func() {
				defer releaseHandlerSlot(rd.handlerSlots)
				defer releaseHandlerSlot(b.handlerSlots)
				defer b.runningHandlers.Done()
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

				br, firstTimeSeen := handler(peer, data, false)
				if br != nil {
					go b.sendAck(peer, br.getType(), br.getID())
					b.markDeliveredTo(br, peer)
					if firstTimeSeen {
						b.broadcast(br)
					}
				}
			}()
		}
	}
}

func (b *Bounce) writeFrames(rd *remoteDevice, s *socket) {
	if b.shutdownStarted.Load() {
		return
	}
	b.updateUserOnlineStatus(s.underlying.RemoteAddr().String())
	encryptedHandlers := b.getHandlers(true)

	identities := watchPeerIdentities()
	ownerID, ownerKnown := b.peerOwner(s.underlying.RemoteAddr().String())

	writeUnderlying := func(br sendable) error {
		if !ownerKnown && identities.changed() {
			ownerID, ownerKnown = b.peerOwner(s.underlying.RemoteAddr().String())
		}
		if ownerKnown && blockedUser(ownerID) {
			// Close all connections to blocked users
			return errUserBlocked
		}

		if b.devicePool.isRevoked(s.underlying.RemoteAddr().String()) {
			// Only send revoked devices frames that are used to tell them they are revoked, and keep alives
			if !(br.getType() == typeReferenceOffer || br.getType() == typeCatchUp || br.getType() == typeUpdateDevice || br.getType() == typeKeepAlive || br.getType() == typeAck) {
				log.WithFields(log.Fields{
					"type": br.getType(),
					"peer": s.underlying.RemoteAddr().String(),
				}).Warn("attempt to send unexpected frame to revoked device")
				return nil
			}
		}

		// Make sure only frames that can be sent to encrypted devices get sent to encrypted devices
		encryptedDeviceCacheMutex.Lock()
		_, encryptedDevice := encryptedDeviceCache[s.underlying.RemoteAddr().String()]
		encryptedDeviceCacheMutex.Unlock()
		if encryptedDevice {
			if _, ok := encryptedHandlers[br.getType()]; !ok {
				log.WithFields(log.Fields{
					"type": br.getType(),
					"peer": s.underlying.RemoteAddr().String(),
				}).Error("refusing to send frame that cannot be handled on encrypted device to encrypted device")
				return nil
			}
		}

		err := writeFrame(s.underlying, br.getType(), br.getPayload())
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
				"peer":  s.underlying.RemoteAddr().String(),
				"type":  br.getType(),
			}).Debug("error writing frame")

			s.close()
			if !b.shutdownStarted.Load() {
				b.updateUserOnlineStatus(s.underlying.RemoteAddr().String())
			}

			// If this socket died during a write, but there are other sockets that might still be alive,
			// send references for anything that might not have made it through this socket
			if rd.connectedSockets() > 0 && !b.encrypted {
				go b.sendReferences(s.underlying.RemoteAddr().String())
			}
			return err
		}

		return nil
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
					"peer": s.underlying.RemoteAddr().String(),
				}).Debug("closing connection")
				if !b.shutdownStarted.Load() {
					b.updateUserOnlineStatus(s.underlying.RemoteAddr().String())
				}
				return
			case <-sendKeepAlive.C:
				err := writeUnderlying(&keepAlive{})
				if err != nil {
					s.close()
					return
				}
			case br := <-rd.messages:
				err := writeUnderlying(br)
				completeSendable(br)
				if err != nil {
					s.close()
					return
				}
			case br := <-rd.chunks:
				err := writeUnderlying(br)
				if err != nil {
					s.close()
					return
				}
			}
		} else {
			select {
			case <-s.closer:
				log.WithFields(log.Fields{
					"peer": s.underlying.RemoteAddr().String(),
				}).Debug("closing connection")
				if !b.shutdownStarted.Load() {
					b.updateUserOnlineStatus(s.underlying.RemoteAddr().String())
				}
				return
			case <-sendKeepAlive.C:
				err := writeUnderlying(&keepAlive{})
				if err != nil {
					s.close()
					return
				}
			case br := <-rd.messages:
				err := writeUnderlying(br)
				completeSendable(br)
				if err != nil {
					s.close()
					return
				}
			}
		}
	}
}
