package chat

import (
	"errors"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const indicatorAlreadySeenRetentionSeconds = int64(60)
const sendNewTypingIndicatorCooldownSeconds = int64(3)
const followUpTypingIndicatorUpdateInterval = 5 * time.Second
const typingIndicatorDisplayForSeconds = int64(3)

// A typing status contains the state of a user as it relates to a thread: where in the UI we're indicating typing,
// and the last time we updated the indication status
type typingStatus struct {
	lastIndicated int64
	uiIndicating  bool
}

// A typing indicator is sent when someone is typing into an entry widget in the UI, to communicate to the other members
// of the thread that a user is currently typing
type typingIndicator struct {
	ID          ID
	Thread      ID
	MessageType uint16
	Author      ID
	timestamp   int64      // Defined when received and not sent over the wire
	sig         *signature // Ephemeral wire signature (typing indicators are not persisted)
}

func (ti *typingIndicator) getID() ID {
	return ti.ID
}

func (ti *typingIndicator) getScope(myID ID) int {
	if ti.MessageType == typeDirectMessage {
		if ti.getDestination(myID) == myID {
			return scopeSync
		}
		return scopeUser
	} else if ti.MessageType == typeGroupMessage {
		return scopeGroup
	} else {
		log.WithFields(log.Fields{
			"type": ti.MessageType,
		}).Fatal("unknown message type in typing indicator")
		return scopeSync
	}
}

func (ti *typingIndicator) getDestination(myID ID) ID {
	if ti.MessageType == typeDirectMessage {
		return xor(myID, ti.Thread)
	} else if ti.MessageType == typeGroupMessage {
		return ti.Thread
	} else {
		log.WithFields(log.Fields{
			"type": ti.MessageType,
		}).Fatal("unknown message type in typing indicator")
		return NilID
	}
}

func (ti *typingIndicator) getType() uint16 {
	return typeTypingIndicator
}

func (ti *typingIndicator) getPayload() []byte {
	if ti.sig != nil && len(ti.sig.Payload) > 0 {
		return ti.sig.Payload
	}
	bytes, err := msgpack.Marshal(ti)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling typing indicator")
	}

	return bytes
}

func (ti *typingIndicator) getWireSignature() (uint32, []byte) {
	if ti.sig == nil {
		return 0, nil
	}
	return ti.sig.Version, ti.sig.wireData()
}

func (ti *typingIndicator) getAuthor() ID {
	return ti.Author
}

func (ti *typingIndicator) getTimestamp() int64 {
	return ti.timestamp
}

func (b *Bounce) handleTypingIndicator(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	if sig == nil || !sig.Verified {
		return nil, false
	}
	var ti typingIndicator
	err := unmarshalMsgpack(payload, &ti)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling typing indicator")
		return nil, false
	}
	ti.sig = sig

	// Make sure the signing device has not been revoked
	var signerDevice device
	err = b.database.Select("revoked_at").Where("id = ?", sig.DeviceID).First(&signerDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"signer": sig.DeviceID,
			}).Error("signer device not found for typing indicator")
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"signer": sig.DeviceID,
				"error":  err.Error(),
			}).Fatal("database error looking up signing device")
		}
	}
	if signerDevice.RevokedAt != 0 {
		log.WithFields(log.Fields{
			"id":     ti.ID,
			"signer": sig.DeviceID,
		}).Warn("ignoring typing indicator signed by revoked device")
		return nil, false
	}

	// Ignore anything from a blocked user
	if b.blockedUser(ti.getAuthor()) {
		log.WithFields(log.Fields{
			"id":     ti.ID,
			"author": ti.getAuthor(),
		}).Warn("ignoring typing indicator from blocked user")
		return nil, false
	}

	// Do nothing if we've already seen this typing indicator
	if b.typingIndicatorAlreadySeen(ti.ID) {
		return nil, false
	}

	// Make sure that the author of this indicator also signed the message
	if !sig.signedByUser(ti.Author) {
		log.WithFields(log.Fields{
			"peer":   peer,
			"signer": sig.DeviceID,
			"author": ti.Author,
		}).Warn("rejecting typing indicator not signed by the author")
		return nil, false
	}

	// Assume a typing indicator we receive was broadcast just now and assign the timestamp to now
	ti.timestamp = time.Now().Unix()

	// Look up the device that sent this typing indicator
	peerDevice, ok := b.getDeviceByID(peer)
	if !ok {
		log.WithFields(log.Fields{
			"thread":       ti.Thread,
			"message_type": ti.MessageType,
			"timestamp":    ti.timestamp,
			"author":       ti.Author,
		}).Warn("received a valid typing indicator from unknown device")
		return nil, false
	}

	// Verify the typing indicator according to message type
	if ti.MessageType == typeDirectMessage {
		// DM typing indicators can only come from sync devices or devices belonging to the other user
		if !(b.isSyncDevice(peerDevice) || peerDevice.UserID == xor(ti.Thread, b.currentUserID())) {
			log.WithFields(log.Fields{
				"thread":       ti.Thread,
				"message_type": ti.MessageType,
				"timestamp":    ti.timestamp,
				"author":       ti.Author,
			}).Warn("received a valid typing indicator from device outside scope")
			return nil, false
		}
	} else if ti.MessageType == typeGroupMessage {
		// Group typing indicators must come from a user in the group
		var g group
		err = b.database.Where("id = ?", ti.Thread).First(&g).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"thread":       ti.Thread,
					"message_type": ti.MessageType,
					"timestamp":    ti.timestamp,
					"author":       ti.Author,
				}).Warn("received a valid typing indicator for an unknown group")
				return nil, false
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error querying for a group")
			}
		}

		if !b.userIsInGroup(ti.Thread, ti.Author) {
			log.WithFields(log.Fields{
				"thread":       ti.Thread,
				"message_type": ti.MessageType,
				"timestamp":    ti.timestamp,
				"author":       ti.Author,
				"peer":         peer,
				"peer_device":  peerDevice.ID,
				"peer_user":    peerDevice.UserID,
			}).Warn("received a valid typing indicator from user outside of group")
			return nil, false
		}
	} else {
		log.WithFields(log.Fields{
			"thread":       ti.Thread,
			"message_type": ti.MessageType,
			"timestamp":    ti.timestamp,
			"author":       ti.Author,
		}).Warn("received a typing indicator with unsupported message type")
		return nil, false
	}

	// Refresh the frontend if needed
	b.updateTypingState(ti)

	// Since typing indicators don't use delivery tracking, we don't want to use the standard broadcast function.
	// If we did, the peer we broadcast to would send the frame right back to us, which isn't needed.  Instead,
	// we copy the scoping and broadcast functions, and use all the scoped devices except for this peer.
	b.background(func() { b.manuallySendTypingIndicators(&ti, peer) })

	return nil, false
}

func (b *Bounce) manuallySendTypingIndicators(ti *typingIndicator, excludedPeer ID) {
	scope := ti.getScope(b.currentUserID())
	destination := ti.getDestination(b.currentUserID())
	log.WithFields(log.Fields{
		"type":        typeTypingIndicator,
		"scope":       scope,
		"destination": destination,
	}).Debug("broadcasting frame")

	broadcastTargets := []*remoteDevice{}
	if scope == scopeSync {
		currentUser, exists := b.currentUser()
		if !exists {
			log.Fatal("cannot broadcast typing indicator when no current user exists")
		}

		for _, dev := range currentUser.Devices {
			if dev.ID == b.localDeviceID {
				continue
			}
			if dev.ID == excludedPeer {
				continue
			}
			rd := b.getRemoteDevice(dev.ID)
			if rd.connectedSockets() > 0 {
				broadcastTargets = append(broadcastTargets, rd)
			}
		}
	} else if scope == scopeUser {
		// Add their devices
		var destinationUser user
		err := b.database.Preload(clause.Associations).First(&destinationUser, "id = ?", destination).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"scope":       scope,
					"destination": destination,
					"type":        typeTypingIndicator,
				}).Error("user not found when determining broadcast scope for typing indicator")
				return
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error loading user from database")
			}
		}
		for _, dev := range destinationUser.Devices {
			if dev.ID == excludedPeer {
				continue
			}
			rd := b.getRemoteDevice(dev.ID)
			if rd.connectedSockets() > 0 {
				broadcastTargets = append(broadcastTargets, rd)
			}
		}

		// Add our devices
		currentUser, exists := b.currentUser()
		if !exists {
			log.Fatal("cannot broadcast typing indicator when no current user exists")
		}

		for _, dev := range currentUser.Devices {
			if dev.ID == b.localDeviceID {
				continue
			}
			if dev.ID == excludedPeer {
				continue
			}
			rd := b.getRemoteDevice(dev.ID)
			if rd.connectedSockets() > 0 {
				broadcastTargets = append(broadcastTargets, rd)
			}
		}
	} else if scope == scopeGroup {
		var destinationGroup group
		err := b.database.Preload("Users.Devices").Preload(clause.Associations).First(&destinationGroup, "id = ?", destination).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.WithFields(log.Fields{
					"scope":       scope,
					"destination": destination,
					"type":        typeTypingIndicator,
				}).Error("group not found when determining broadcast scope for typing indicator")
			} else {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("error loading group from database")
			}
		}
		for _, u := range destinationGroup.Users {
			for _, dev := range u.Devices {
				if dev.ID == b.localDeviceID {
					continue
				}
				if dev.ID == excludedPeer {
					continue
				}
				rd := b.getRemoteDevice(dev.ID)
				if rd.connectedSockets() > 0 {
					broadcastTargets = append(broadcastTargets, rd)
				}
			}
		}
	} else {
		log.WithFields(log.Fields{
			"scope": scope,
		}).Fatal("unsupported scope for typing indicators")
	}

	frameType, payload, sigVersion, sigData, ok := b.resolveWireFrame(ti)
	if !ok {
		return
	}
	es := encodedSendable{
		frameType:  frameType,
		payload:    payload,
		sigVersion: sigVersion,
		sigData:    sigData,
	}
	for _, peer := range broadcastTargets {
		go peer.send(es)
	}
}

func (b *Bounce) typingIndicatorAlreadySeen(id ID) bool {
	b.ephemeral.typingIndicatorSeenMutex.Lock()
	defer b.ephemeral.typingIndicatorSeenMutex.Unlock()

	if b.ephemeral.typingIndicatorSeen == nil {
		b.ephemeral.typingIndicatorSeen = map[ID]int64{}
	}

	// We'll want to keep this pruned to prevent a (small) memory leak,
	// it's easy to just do that here
	for k, v := range b.ephemeral.typingIndicatorSeen {
		if v < time.Now().Unix()-indicatorAlreadySeenRetentionSeconds {
			delete(b.ephemeral.typingIndicatorSeen, k)
		}
	}

	if _, exists := b.ephemeral.typingIndicatorSeen[id]; exists {
		return true
	} else {
		b.ephemeral.typingIndicatorSeen[id] = time.Now().Unix()
		return false
	}
}

func (b *Bounce) shouldCooldownTypingIndicator(id ID) bool {
	b.ephemeral.typingIndicatorCooldownMutex.Lock()
	defer b.ephemeral.typingIndicatorCooldownMutex.Unlock()

	if b.ephemeral.typingIndicatorCooldown == nil {
		b.ephemeral.typingIndicatorCooldown = map[ID]int64{}
	}

	if lastTime, exists := b.ephemeral.typingIndicatorCooldown[id]; exists {
		if lastTime < time.Now().Unix()-sendNewTypingIndicatorCooldownSeconds {
			b.ephemeral.typingIndicatorCooldown[id] = time.Now().Unix()
			return false
		} else {
			return true
		}
	} else {
		b.ephemeral.typingIndicatorCooldown[id] = time.Now().Unix()
		return false
	}
}

func (b *Bounce) updateTypingState(ti typingIndicator) {
	b.ephemeral.typingStateMutex.Lock()
	if b.ephemeral.typingState == nil {
		b.ephemeral.typingState = map[ID]map[ID]*typingStatus{}
	}
	if b.ephemeral.threadTypes == nil {
		b.ephemeral.threadTypes = map[ID]uint16{}
	}

	threadID := ti.Thread
	if ti.MessageType == typeDirectMessage {
		threadID = xor(b.currentUserID(), ti.Thread)
	}

	if _, ok := b.ephemeral.typingState[threadID]; !ok {
		b.ephemeral.threadTypes[threadID] = ti.MessageType
		b.ephemeral.typingState[threadID] = map[ID]*typingStatus{}
	}
	users := b.ephemeral.typingState[threadID]

	if _, ok := users[ti.Author]; !ok {
		users[ti.Author] = &typingStatus{}
	}

	users[ti.Author].lastIndicated = ti.timestamp
	b.ephemeral.typingStateMutex.Unlock()

	b.updateFrontendTypingIndicators()
	b.background(func() {
		if !b.sleepOrDone(followUpTypingIndicatorUpdateInterval) {
			return
		}
		b.updateFrontendTypingIndicators()
	})
}

func (b *Bounce) updateFrontendTypingIndicators() {
	b.ephemeral.typingStateMutex.Lock()
	defer b.ephemeral.typingStateMutex.Unlock()

	for thread, users := range b.ephemeral.typingState {
		indicatingUsers := map[ID]*typingStatus{}

		for u, status := range users {
			if status.uiIndicating && status.lastIndicated < time.Now().Unix()-typingIndicatorDisplayForSeconds {
				status.uiIndicating = false
				b.emit(HideTypingIndicator{UserID: u, ThreadID: thread})
			}
			if !status.uiIndicating && status.lastIndicated > time.Now().Unix()-typingIndicatorDisplayForSeconds {
				if b.typingIndicatorsEnabledForThread(thread) {
					status.uiIndicating = true
					b.emit(ShowTypingIndicator{UserID: u, ThreadID: thread})
				}
			}

			if status.uiIndicating {
				indicatingUsers[u] = status
			}
		}
	}
}

func (b *Bounce) clearUserTypingIndicator(userID, threadID ID, threadType uint16) {
	b.ephemeral.typingStateMutex.Lock()
	if b.ephemeral.typingState == nil {
		b.ephemeral.typingState = map[ID]map[ID]*typingStatus{}
	}
	if b.ephemeral.threadTypes == nil {
		b.ephemeral.threadTypes = map[ID]uint16{}
	}

	_, ok := b.ephemeral.threadTypes[threadID]
	if !ok {
		b.ephemeral.threadTypes[threadID] = threadType
	}

	if _, ok = b.ephemeral.typingState[threadID]; !ok {
		b.ephemeral.typingState[threadID] = map[ID]*typingStatus{}
	}
	users := b.ephemeral.typingState[threadID]

	var status *typingStatus
	if status, ok = users[userID]; !ok {
		status = &typingStatus{}
	}

	status.lastIndicated = 0
	b.ephemeral.typingStateMutex.Unlock()

	b.updateFrontendTypingIndicators()
}

func (b *Bounce) typingIndicatorsEnabledForThread(threadID ID) bool {
	t, ok := b.ephemeral.threadTypes[threadID]
	if !ok {
		log.WithFields(log.Fields{
			"thread_id": threadID,
		}).Warn("unknown thread type for typing indicators")
		return false
	}

	if t == typeGroupMessage {
		return b.typingIndicatorsEnabledForGroup(threadID)
	} else if t == typeDirectMessage {
		return b.typingIndicatorsEnabledForUser(threadID)
	}

	log.WithFields(log.Fields{
		"thread_id": threadID,
		"type":      t,
	}).Warn("unknown thread type for typing indicators")
	return false
}

func (b *Bounce) typingIndicatorsEnabledForUser(userID ID) bool {
	var u user
	err := b.database.Select("typing_indicators_overridden", "typing_indicators_enabled").First(&u, "id = ?", userID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Error("user not found looking up typing indicator settings")
			return false
		} else {
			log.WithFields(log.Fields{
				"error":   err.Error(),
				"user_id": userID,
			}).Fatal("database error looking up user typing indicator settings")
		}
	}
	if u.TypingIndicatorsOverridden {
		return u.TypingIndicatorsEnabled
	}

	var defaultSendTypingIndicators bool
	err = b.database.Model(&profileSettings{}).Select("default_send_typing_indicators").Where("user_id = ?", b.currentUserID()).First(&defaultSendTypingIndicators).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("profile settings not found looking up typing indicator settings")
			return false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up default typing indicator settings")
		}
	}
	return defaultSendTypingIndicators
}

func (b *Bounce) TypingInDirectMessage(userID ID) {
	b.enqueueAction(func() {
		b.typingInDirectMessage(userID)
	})
}

func (b *Bounce) typingInDirectMessage(userID ID) {
	if !b.typingIndicatorsEnabledForUser(userID) {
		return
	}
	b.broadcastTypingIndicator(xor(userID, b.currentUserID()), typeDirectMessage)
}

func (b *Bounce) typingIndicatorsEnabledForGroup(groupID ID) bool {
	var g group
	err := b.database.Select("typing_indicators_overridden", "typing_indicators_enabled").Take(&g, "id = ?", groupID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Error("group not found looking up typing indicator settings")
			return false
		} else {
			log.WithFields(log.Fields{
				"error":    err.Error(),
				"group_id": groupID,
			}).Fatal("database error looking up group typing indicator settings")
		}
	}
	if g.TypingIndicatorsOverridden {
		return g.TypingIndicatorsEnabled
	}

	var defaultSendTypingIndicators bool
	err = b.database.Model(&profileSettings{}).Select("default_send_typing_indicators").Where("user_id = ?", b.currentUserID()).Take(&defaultSendTypingIndicators).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("profile settings not found looking up typing indicator settings")
			return false
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up default typing indicator settings")
		}
	}
	return defaultSendTypingIndicators
}

func (b *Bounce) TypingInGroup(groupID ID) { // TODO: merge with typing in DM?
	b.enqueueAction(func() {
		b.typingInGroup(groupID)
	})
}

func (b *Bounce) typingInGroup(groupID ID) {
	if !b.typingIndicatorsEnabledForGroup(groupID) {
		return
	}
	b.broadcastTypingIndicator(groupID, typeGroupMessage)
}

func (b *Bounce) broadcastTypingIndicator(threadID ID, messageType uint16) {
	if b.shouldCooldownTypingIndicator(threadID) {
		return
	}

	ti := &typingIndicator{
		ID:          NewID(),
		Thread:      threadID,
		MessageType: messageType,
		Author:      b.currentUserID(),
	}

	wirePayload, err := msgpack.Marshal(ti)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("unable to marshal typing indicator")
	}
	ti.sig = b.signFrame(typeTypingIndicator, wirePayload)

	// Record that we've already seen this ID before we broadcast it to avoid a broadcast loop
	b.ephemeral.typingIndicatorSeenMutex.Lock()
	if b.ephemeral.typingIndicatorSeen == nil {
		b.ephemeral.typingIndicatorSeen = map[ID]int64{}
	}
	b.ephemeral.typingIndicatorSeen[ti.ID] = time.Now().Unix()
	b.ephemeral.typingIndicatorSeenMutex.Unlock()

	b.broadcast(ti)
}
