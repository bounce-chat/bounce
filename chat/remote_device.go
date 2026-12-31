package chat

import (
	"errors"
	"net"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/peering"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
)

const (
	keepAliveFrequency              = peering.KeepAliveFrequency
	socketIdleTimeout               = peering.SocketIdleTimeout
	lastSeenUpdateInterval          = time.Minute
	sendTimeout                     = peering.SendTimeout
	sendChunkTimeout                = peering.SendChunkTimeout
	maximumRunningHandlersPerDevice = peering.MaxRunningHandlersPerDevice
	maximumRunningHandlersGlobal    = peering.MaxRunningHandlersGlobal
)

var errUserBlocked = errors.New("refusing to send to blocked user")

type (
	remoteDevice        = peering.RemoteDevice
	socket              = peering.Socket
	completableSendable = wire.Completable
)

func newRemoteDevice(peerID ID) *remoteDevice { return peering.NewRemoteDevice(peerID) }
func drain(ch chan sendable)                  { peering.Drain(ch) }
func completeSendable(s sendable)             { peering.CompleteSendable(s) }
func acquireHandlerSlot(slots, closer chan struct{}) bool {
	return peering.AcquireHandlerSlot(slots, closer)
}
func releaseHandlerSlot(slots chan struct{}) { peering.ReleaseHandlerSlot(slots) }

// readTrackingConn wraps a net.Conn so socket.LastRead advances whenever bytes arrive on the wire,
// and marks catch-up frames in transit so the reference retry loop does not duplicate requests mid-stream.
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
		c.sock.LastRead = time.Now()
		c.sock.Unlock()
	}
	return n, err
}

func (c readTrackingConn) OnCatchUpReadStart() {
	if c.bounce == nil {
		return
	}
	c.bounce.locks.referenceRequest.Lock()
	c.bounce.referenceState.activeCatchUpPeers[c.peer]++
	c.bounce.locks.referenceRequest.Unlock()
}

func (c readTrackingConn) OnCatchUpReadEnd() {
	if c.bounce == nil {
		return
	}
	c.bounce.endActiveCatchUp(c.peer)
}

func (b *Bounce) getRemoteDevice(peerID ID) *remoteDevice {
	return b.devicePool.GetOrCreate(peerID)
}

func (b *Bounce) insertConnectionIntoDevicePool(conn net.Conn, role handshakeRole, expectedPeerID ID) (*deviceTunnel, error) {
	return b.insertConnectionIntoDevicePoolWithGeneration(conn, protocolGeneration, role, expectedPeerID)
}

func (b *Bounce) insertConnectionIntoDevicePoolWithGeneration(conn net.Conn, expectedGeneration uint32, role handshakeRole, expectedPeerID ID) (*deviceTunnel, error) {
	if b.lifecycle.shutdownStarted.Load() || (b.lifecycle.networkHasBeenOnline.Load() && !b.lifecycle.networkIsOnline.Load()) {
		conn.Close()
		return nil, errors.New("engine offline or shutting down")
	}

	b.devicePool.TrackPendingHandshake(conn)
	tunnel, err := performDeviceHandshake(
		conn, expectedGeneration, role,
		b.localDeviceID, b.localSigGen, b.localPublicSignKey, b.localPrivateSignKey,
		expectedPeerID, b.limits.getProtocolHandshakeTimeout(),
	)
	b.devicePool.UntrackPendingHandshake(conn)
	if err != nil {
		if errors.Is(err, ErrIncompatibleProtocol) {
			log.WithError(err).Warn("closing connection from peer with incompatible protocol generation")
		} else {
			log.WithError(err).Debug("device handshake failed")
		}
		return nil, err
	}

	peer := tunnel.RemoteDeviceID()
	if b.lifecycle.shutdownStarted.Load() || (b.lifecycle.networkHasBeenOnline.Load() && !b.lifecycle.networkIsOnline.Load()) || b.peerIsBlocked(peer) {
		tunnel.Close()
		if b.peerIsBlocked(peer) {
			return nil, errUserBlocked
		}
		return nil, errors.New("connection closed during handshake")
	}

	rd := b.getRemoteDevice(peer)
	s, wasDisconnected := rd.AddTunnel(tunnel)

	if b.lifecycle.shutdownStarted.Load() || (b.lifecycle.networkHasBeenOnline.Load() && !b.lifecycle.networkIsOnline.Load()) || b.peerIsBlocked(peer) {
		s.Close()
		rd.PruneSockets()
		return nil, errors.New("connection closed during handshake")
	}

	s.Lock()
	alive := s.Alive
	s.Unlock()
	if !alive {
		return tunnel, nil
	}

	if wasDisconnected {
		b.forgetReferencesFrom(peer)
		b.setIncompleteOfferFrom(peer, false)
	}

	if !b.background(func() { b.readFrames(rd, s) }) {
		s.Close()
		return tunnel, nil
	}
	if !b.background(func() { b.writeFrames(rd, s) }) {
		s.Close()
		return tunnel, nil
	}

	if !b.encrypted {
		if owner, ok := b.peerOwner(peer); ok {
			b.insertRemoteDeviceIntoPool(peer, poolTypeUser, owner)
		}
		if b.isEncryptedDevice(peer) {
			b.background(func() { b.sendMailboxRequest(peer) })
		} else {
			b.cancelPendingReferenceOffers(peer)
			b.sendReferences(peer)
			if wasDisconnected {
				b.background(func() { b.requestMissingGroupKeysFrom(peer) })
			}
		}
	} else if wasDisconnected {
		b.challengeUnencryptedPeerForReferenceOffer(peer)
	}

	return tunnel, nil
}

func (b *Bounce) getDeviceOrEncryptedSyncDevice(peer ID) (bool, bool, device, encryptedDevice) {
	dev, known := b.getDeviceByID(peer)
	if known {
		return true, false, dev, encryptedDevice{}
	}
	if cu, hasProfile := b.currentUser(); hasProfile {
		if ed, found := findOne[encryptedDevice](b.database, "id = ? AND user_id = ?", peer, cu.ID); found {
			return true, true, device{}, ed
		}
	}
	return false, false, device{}, encryptedDevice{}
}

func (b *Bounce) readFrames(rd *remoteDevice, s *socket) {
	if b.lifecycle.shutdownStarted.Load() {
		return
	}
	peer := rd.PeerID

	var profile user
	var profileExists, deviceIsKnown, deviceIsEncrypted, deviceIsAnotherUsersEncryptedDevice, ownerKnown bool
	var dev device
	var ed encryptedDevice
	var ownerID ID

	identities := b.watchPeerIdentities()
	if !b.encrypted {
		profile, profileExists = b.currentUser()
		deviceIsKnown, deviceIsEncrypted, dev, ed = b.getDeviceOrEncryptedSyncDevice(peer)
		if !deviceIsKnown {
			deviceIsAnotherUsersEncryptedDevice = b.isEncryptedDevice(peer)
		}
		ownerID, ownerKnown = b.peerOwner(peer)
	}

	var lastSeenRecorded time.Time
	trackedConn := readTrackingConn{Conn: s.Underlying, sock: s, bounce: b, peer: peer}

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
			s.Close()
			if !b.lifecycle.shutdownStarted.Load() && rd.ConnectedSockets() == 0 {
				b.cancelPendingReferenceOffers(peer)
				b.flushCatchUpNotifications(peer)
			}
			return
		}

		if b.devicePool.IsRevoked(peer) && !frameAllowedFromRevoked(frameType) {
			continue
		}

		identityChanged := identities.changed()
		if !ownerKnown && identityChanged {
			ownerID, ownerKnown = b.peerOwner(peer)
		}
		if ownerKnown && b.blockedUser(ownerID) {
			s.Close()
			return
		}
		if b.lifecycle.shutdownStarted.Load() {
			return
		}

		if !b.encrypted {
			if !profileExists {
				profile, profileExists = b.currentUser()
			}
			if !profileExists && !frameAllowedWithoutProfile(frameType) {
				log.WithFields(log.Fields{"frame_type": frameType, "peer": peer}).Warn("peer sent a frame that cannot be handled when no profile exists")
				continue
			}
			if !deviceIsKnown && identityChanged {
				deviceIsKnown, deviceIsEncrypted, dev, ed = b.getDeviceOrEncryptedSyncDevice(peer)
				if !deviceIsKnown {
					deviceIsAnotherUsersEncryptedDevice = b.isEncryptedDevice(peer)
				}
			}
			if deviceIsKnown && profileExists && time.Since(lastSeenRecorded) >= lastSeenUpdateInterval {
				lastSeenRecorded = time.Now()
				lastSeen := lastSeenRecorded.Unix()
				table := "devices"
				if deviceIsEncrypted {
					table = "encrypted_devices"
					b.emit(DeviceLastSeen{ID: ed.ID, LastSeen: lastSeen})
				} else if dev.UserID == profile.ID {
					b.emit(DeviceLastSeen{ID: dev.ID, LastSeen: lastSeen})
				}
				if err := b.database.Table(table).Where("id = ?", peer).Updates(map[string]interface{}{"last_seen": lastSeen}).Error; err != nil {
					log.WithFields(log.Fields{"peer": peer, "error": err.Error()}).Error("error updating last time device was seen")
				}
			}
		}

		handler, ok := b.handlerFor(frameType, b.encrypted)
		if !ok {
			log.WithFields(log.Fields{"peer": peer, "type": frameType}).Error("peer sent an unsupported frame type")
			continue
		}

		if !acquireHandlerSlot(rd.HandlerSlots, s.Closer) {
			return
		}
		if !acquireHandlerSlot(b.lifecycle.handlerSlots, s.Closer) {
			releaseHandlerSlot(rd.HandlerSlots)
			return
		}
		if !b.startHandler() {
			releaseHandlerSlot(b.lifecycle.handlerSlots)
			releaseHandlerSlot(rd.HandlerSlots)
			return
		}
		clearGen := b.locks.deliveryClearGen.Load()
		go func() {
			defer releaseHandlerSlot(rd.HandlerSlots)
			defer releaseHandlerSlot(b.lifecycle.handlerSlots)
			defer b.lifecycle.runningHandlers.Done()
			defer func() {
				if r := recover(); r != nil {
					log.WithFields(log.Fields{"peer": peer, "panic": r}).Error("recovered a panic in a handler")
				}
			}()

			sig, sigOK, _ := b.resolveIncomingSignature(frameType, sigVersion, data, sigData, false)
			if !sigOK {
				return
			}
			var br broadcastable
			var firstTimeSeen bool
			if frameType == typeAck {
				br, firstTimeSeen = b.handleAckWithClearGen(peer, data, clearGen)
			} else {
				br, firstTimeSeen = handler(b, peer, data, sig, false)
			}
			if br != nil {
				go b.sendAck(peer, br.FrameType(), br.GetID())
				b.markDeliveredToIfGen(br, peer, clearGen)
				if firstTimeSeen {
					b.broadcast(br)
				}
			}
		}()
	}
}

func (b *Bounce) writeFrames(rd *remoteDevice, s *socket) {
	if b.lifecycle.shutdownStarted.Load() {
		return
	}
	peer := rd.PeerID
	b.updateUserOnlineStatus(peer)

	identities := b.watchPeerIdentities()
	ownerID, ownerKnown := b.peerOwner(peer)

	writeUnderlying := func(br sendable) error {
		if !ownerKnown && identities.changed() {
			ownerID, ownerKnown = b.peerOwner(peer)
		}
		if ownerKnown && b.blockedUser(ownerID) {
			return errUserBlocked
		}
		if b.devicePool.IsRevoked(peer) && !frameAllowedToRevoked(br.FrameType()) {
			log.WithFields(log.Fields{"type": br.FrameType(), "peer": peer}).Warn("attempt to send unexpected frame to revoked device")
			return nil
		}
		if b.isEncryptedDevice(peer) && !frameAllowedToEncryptedDevice(br.FrameType()) {
			log.WithFields(log.Fields{"type": br.FrameType(), "peer": peer}).Error("refusing to send frame that cannot be handled on encrypted device to encrypted device")
			return nil
		}

		frameType, payload, sigVersion, sigData, ok := b.resolveWireFrame(br)
		if !ok {
			return nil
		}
		if err := writeFrame(s.Underlying, frameType, payload, sigVersion, sigData); err != nil {
			log.WithFields(log.Fields{"error": err.Error(), "peer": peer, "type": br.FrameType()}).Debug("error writing frame")
			s.Close()
			if !b.lifecycle.shutdownStarted.Load() {
				b.updateUserOnlineStatus(peer)
			}
			if rd.ConnectedSockets() > 0 && !b.encrypted {
				b.scheduleSendReferences(peer)
			}
			return err
		}
		return nil
	}

	sendKeepAlive := time.NewTicker(keepAliveFrequency)
	defer sendKeepAlive.Stop()

	for {
		s.Lock()
		chunkDuty := s.ChunkDuty
		s.Unlock()
		var chunks chan sendable
		if chunkDuty {
			chunks = rd.Chunks
		}

		select {
		case <-s.Closer:
			if !b.lifecycle.shutdownStarted.Load() {
				b.updateUserOnlineStatus(peer)
			}
			return
		case <-sendKeepAlive.C:
			if err := writeUnderlying(&keepAlive{}); err != nil {
				s.Close()
				return
			}
		case br := <-rd.Messages:
			err := writeUnderlying(br)
			completeSendable(br)
			if err != nil {
				s.Close()
				return
			}
		case br := <-chunks:
			if err := writeUnderlying(br); err != nil {
				s.Close()
				return
			}
		}
	}
}
