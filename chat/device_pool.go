package chat

import (
	"errors"
	"math/rand/v2"
	"net"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const poolTypeUser = 0
const poolTypeGroup = 1

const connectionsPerDevice = 2
const connectionsPerThread = 4
const startupDialsPerThread = 50
const dialCooldown = time.Duration(30 * time.Second)
const failedDialCooldown = time.Duration(30 * time.Minute)
const auditFrequency = time.Duration(60 * time.Second)
const pruneFrequency = time.Duration(15 * time.Second)

// The device pool is responsible for peering.  It stores all of the remote devices bounce is aware of in the devices field,
// and these are used when broadcasting to collect a set of devices that are in scope for a frame.  The device pool needs to
// ensure that connections are made to peer with specific groups and users, and to ensure there's no bifurcation of groups
// it needs to keep track of if the intention of a connection was to peer with a user or a group that user is in.  To
// accomplish this, two maps exist in the device pool to keep track of which remote devices were connected to to establish
// peering with users or groups.
type devicePool struct {
	auditing           sync.Mutex
	poolMutex          sync.Mutex
	deviceMutex        sync.Mutex
	onlineMutex        sync.Mutex
	devices            map[ID]*remoteDevice
	groupPools         map[ID][]*remoteDevice
	userPools          map[ID][]*remoteDevice
	userOnlineStatus   map[ID]bool
	deviceOnlineStatus map[ID]bool
	lastDialMutex      sync.Mutex
	lastDial           map[ID]time.Time
	lastFailedDial     map[ID]time.Time
	revokedDevices     map[ID]bool
	revokedMutex       sync.Mutex
	pendingMutex       sync.Mutex
	pendingHandshakes  map[net.Conn]struct{}
}

func newDevicePool() *devicePool {
	return &devicePool{
		devices:            make(map[ID]*remoteDevice),
		groupPools:         make(map[ID][]*remoteDevice),
		userPools:          make(map[ID][]*remoteDevice),
		userOnlineStatus:   make(map[ID]bool),
		deviceOnlineStatus: make(map[ID]bool),
		lastDial:           make(map[ID]time.Time),
		lastFailedDial:     make(map[ID]time.Time),
		revokedDevices:     make(map[ID]bool),
		pendingHandshakes:  make(map[net.Conn]struct{}),
	}
}

func (dp *devicePool) trackPendingHandshake(conn net.Conn) {
	dp.pendingMutex.Lock()
	if dp.pendingHandshakes == nil {
		dp.pendingHandshakes = make(map[net.Conn]struct{})
	}
	dp.pendingHandshakes[conn] = struct{}{}
	dp.pendingMutex.Unlock()
}

func (dp *devicePool) untrackPendingHandshake(conn net.Conn) {
	dp.pendingMutex.Lock()
	delete(dp.pendingHandshakes, conn)
	dp.pendingMutex.Unlock()
}

func (dp *devicePool) closePendingHandshakes() {
	dp.pendingMutex.Lock()
	pending := make([]net.Conn, 0, len(dp.pendingHandshakes))
	for conn := range dp.pendingHandshakes {
		pending = append(pending, conn)
	}
	dp.pendingHandshakes = make(map[net.Conn]struct{})
	dp.pendingMutex.Unlock()

	for _, conn := range pending {
		conn.Close()
	}
}

func (dp *devicePool) isRevoked(deviceID ID) bool {
	dp.revokedMutex.Lock()
	defer dp.revokedMutex.Unlock()

	_, revoked := dp.revokedDevices[deviceID]
	return revoked
}

func (b *Bounce) peer() {
	b.makeInitialPeeringConnections()
	b.background(b.keepRemoteDevicesPruned)
	ticker := time.NewTicker(auditFrequency)
	defer ticker.Stop()
	for {
		select {
		case <-b.lifecycle.done:
			return
		case <-ticker.C:
			b.auditPeers()
		}
	}
}

func (b *Bounce) keepRemoteDevicesPruned() {
	ticker := time.NewTicker(pruneFrequency)
	defer ticker.Stop()

	var devices []*remoteDevice

	for {
		select {
		case <-b.lifecycle.done:
			return
		case <-ticker.C:
		}

		devices = devices[:0]

		b.devicePool.deviceMutex.Lock()
		if cap(devices) < len(b.devicePool.devices) {
			devices = make([]*remoteDevice, 0, len(b.devicePool.devices))
		}
		for _, rd := range b.devicePool.devices {
			devices = append(devices, rd)
		}
		b.devicePool.deviceMutex.Unlock()

		for _, rd := range devices {
			rd.pruneSockets()
		}
	}
}

func (b *Bounce) populateRevokedDevices() {
	var revokedDevices []device
	err := b.database.Not("revoked_at = 0").Find(&revokedDevices).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error loading revoked devices")
	}
	b.devicePool.revokedMutex.Lock()
	for _, dev := range revokedDevices {
		b.devicePool.revokedDevices[dev.ID] = true
	}
	b.devicePool.revokedMutex.Unlock()
}

func (b *Bounce) makeInitialPeeringConnections() {
	if b.lifecycle.shutdownStarted.Load() {
		return
	}
	b.devicePool.auditing.Lock()
	defer b.devicePool.auditing.Unlock()
	if b.lifecycle.shutdownStarted.Load() {
		return
	}

	b.connectToSyncDevices()
	b.connectToGroups(startupDialsPerThread)
	b.connectToUsers(startupDialsPerThread)
	b.connectToCustomScopes(startupDialsPerThread)
}

func (b *Bounce) auditPeers() {
	if b.lifecycle.shutdownStarted.Load() {
		return
	}
	b.refreshMailboxRequests()
	if b.lifecycle.shutdownStarted.Load() {
		return
	}
	b.devicePool.auditing.Lock()
	defer b.devicePool.auditing.Unlock()

	// Skip this audit if shutting down or the network isn't online
	if b.lifecycle.shutdownStarted.Load() || !b.lifecycle.networkIsOnline.Load() {
		return
	}

	// Always try to keep a socket open to every sync device
	b.connectToSyncDevices()

	// Connect to any groups we have pending messages for or who we talk to frequently
	b.connectToGroups(connectionsPerThread)

	// Connect to any users we have pending messages for or who we talk to frequently
	b.connectToUsers(connectionsPerThread)

	// Connect to any devices that we have frames for from a deleted group
	b.connectToCustomScopes(connectionsPerThread)

	// Close any extra connections we aren't using
	b.closeUnusedConnections()

	// Dial additional sockets for devices we're already connected to if needed
	b.dialMissingSockets()
}

func (b *Bounce) connectToSyncDevices() {
	currentUser, exists := b.currentUser()
	if !exists {
		return
	}
	pref := b.defaultNetworkPreference()

	for _, dev := range currentUser.Devices {
		if dev.ID == b.localDeviceID {
			continue
		}
		if b.devicePool.isRevoked(dev.ID) {
			continue
		}
		rd := b.getRemoteDevice(dev.ID)
		if rd.connectedSockets() < connectionsPerDevice {
			go b.tryDialing(dev.ID, pref)
		}
	}

	var allEncryptedSyncDevices []encryptedDevice
	err := b.database.Where("user_id = ?", currentUser.ID).Find(&allEncryptedSyncDevices).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error getting all encrypted sync devices")
	}
	for _, ed := range allEncryptedSyncDevices {
		rd := b.getRemoteDevice(ed.ID)
		if rd.connectedSockets() < connectionsPerDevice {
			go b.tryDialing(ed.ID, pref)
		}
	}
}

func (b *Bounce) connectToGroups(desiredConnections int) {
	// Find all recently active groups
	var activeGroups []group
	aMonthAgo := time.Now().Add(-4 * 7 * 24 * time.Hour).Unix()
	err := b.database.Preload("Users.Devices").Preload(clause.Associations).Where("last_activity > ?", aMonthAgo).Find(&activeGroups).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error loading groups to peer with")
	}
	pref := b.defaultNetworkPreference()

	for _, g := range activeGroups {
		// Prune the pool of closed connections and record which devices are already in it
		b.devicePool.poolMutex.Lock()
		b.prunePool(poolTypeGroup, g.ID)
		existingPool := b.devicePool.groupPools[g.ID]
		inPool := make(map[*remoteDevice]bool, len(existingPool))
		for _, rd := range existingPool {
			inPool[rd] = true
		}
		needed := desiredConnections - len(existingPool)
		b.devicePool.poolMutex.Unlock()

		if needed <= 0 {
			continue
		}

		// Collect all regular and encrypted devices associated with this group equally
		groupDeviceIDs := []ID{}
		seen := map[ID]bool{}
		addCandidate := func(id ID) {
			if id == NilID || id == b.localDeviceID || seen[id] {
				return
			}
			rd := b.getRemoteDevice(id)
			if inPool[rd] {
				return
			}
			if rd.connectedSockets() == 0 && b.shouldCooldownDial(id) {
				return
			}
			seen[id] = true
			groupDeviceIDs = append(groupDeviceIDs, id)
		}
		for _, u := range g.Users {
			if u.Blocked {
				log.WithFields(log.Fields{
					"group_id": g.ID,
					"user_id":  u.ID,
				}).Debug("blocking attempt to dial blocked user as part of dialing group")
				continue
			}
			for _, dev := range u.Devices {
				if b.devicePool.isRevoked(dev.ID) {
					continue
				}
				addCandidate(dev.ID)
			}
			for _, encID := range u.encryptedDeviceIDs() {
				addCandidate(encID)
			}
		}

		// Choose a random selection of those devices in order to fill the pool
		devicesToDial := chooseN(groupDeviceIDs, needed)

		// Attempt to dial them
		for _, deviceID := range devicesToDial {
			rd := b.getRemoteDevice(deviceID)
			if rd.connectedSockets() > 0 {
				// If we're already connected to this device, we can just associate the existing connection with this group
				b.insertRemoteDeviceIntoPool(deviceID, poolTypeGroup, g.ID)
			} else {
				// If we have no connections to this device, try to dial it and associate the connection with the group
				go b.tryDialingAndAssociateWithGroup(deviceID, g.ID, pref)
			}
		}
	}
}

func (b *Bounce) connectToUsers(desiredConnections int) {
	// Connect to any users we have interacted with recently
	var activeUsers []user
	aMonthAgo := time.Now().Add(-4 * 7 * 24 * time.Hour).Unix()
	err := b.database.Preload(clause.Associations).Where("profile = ? AND last_activity > ? AND blocked = ?", false, aMonthAgo, false).Find(&activeUsers).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error loading users to peer with")
	}
	pref := b.defaultNetworkPreference()

	for _, u := range activeUsers {
		// Prune the pool of closed connections
		b.devicePool.poolMutex.Lock()
		b.prunePool(poolTypeUser, u.ID)
		needed := desiredConnections - len(b.devicePool.userPools[u.ID])
		b.devicePool.poolMutex.Unlock()

		if needed <= 0 {
			continue
		}

		// Collect all regular and encrypted devices associated with this user that are not connected or on dial cooldown
		unconnectedUserDevices := []ID{}
		seen := map[ID]bool{}
		addCandidate := func(id ID) {
			if id == NilID || id == b.localDeviceID || seen[id] || b.shouldCooldownDial(id) {
				return
			}
			if b.getRemoteDevice(id).connectedSockets() > 0 {
				return
			}
			seen[id] = true
			unconnectedUserDevices = append(unconnectedUserDevices, id)
		}
		for _, dev := range u.Devices {
			if b.devicePool.isRevoked(dev.ID) {
				continue
			}
			addCandidate(dev.ID)
		}
		for _, encID := range u.encryptedDeviceIDs() {
			addCandidate(encID)
		}

		// Choose a random selection of those devices in order to fill the pool
		devicesToDial := chooseN(unconnectedUserDevices, needed)

		// Attempt to dial them
		for _, deviceID := range devicesToDial {
			go b.tryDialing(deviceID, pref)
		}
	}

	// Try to connect to any users we have not interacted with recently, but that we have non-group messages for
	var inactiveUsers []user
	err = b.database.Preload(clause.Associations).Where("profile = ? AND last_activity < ? AND blocked = ?", false, aMonthAgo, false).Find(&inactiveUsers).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error loading inactive users")
	}
	for _, u := range inactiveUsers {
		deviceIDs := []ID{}
		for _, dev := range u.Devices {
			if !b.devicePool.isRevoked(dev.ID) {
				deviceIDs = append(deviceIDs, dev.ID)
			}
		}
		deviceIDs = append(deviceIDs, u.encryptedDeviceIDs()...)
		for _, deviceID := range deviceIDs {
			if b.getRemoteDevice(deviceID).connectedSockets() > 0 || b.shouldCooldownDial(deviceID) {
				continue
			}
			if b.hasUndeliveredDirectContentFor(deviceID, u.ID) {
				go b.tryDialing(deviceID, pref)
			}
		}
	}
}

func (b *Bounce) hasUndeliveredDirectContentFor(deviceID ID, userID ID) bool {
	thread := xor(userID, b.currentUserID())

	var undelivered int64
	err := b.database.
		Model(&directMessage{}).
		Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == direct_messages.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", deviceID, typeDirectMessage).
		Where(
			"delivery_records.id IS NULL AND direct_messages.written_at >= ? AND direct_messages.xor = ?",
			time.Now().Add(-b.limits.getUndeliverableAfter()).Unix(),
			thread,
		).
		Limit(1).
		Count(&undelivered).Error
	if err != nil {
		log.WithFields(log.Fields{
			"peer":  deviceID,
			"error": err.Error(),
		}).Fatal("error checking for undelivered direct messages")
	}
	if undelivered > 0 {
		return true
	}

	// Only the update DMs that are user scoped travel to the other user; the rest are for our own sync devices
	err = b.database.
		Model(&updateDM{}).
		Joins("LEFT JOIN delivery_records ON delivery_records.frame_id == update_dms.id AND delivery_records.destination == ? AND delivery_records.frame_type == ?", deviceID, typeUpdateDM).
		Where(
			"delivery_records.id IS NULL AND update_dms.target = ? AND update_dms.type IN (?)",
			thread,
			[]uint16{updateDMTypeChangeRetention, updateDMTypeSetClearBefore, updateDMTypeOfferRetention, updateDMTypeSetDMSecret},
		).
		Limit(1).
		Count(&undelivered).Error
	if err != nil {
		log.WithFields(log.Fields{
			"peer":  deviceID,
			"error": err.Error(),
		}).Fatal("error checking for undelivered update DMs")
	}
	return undelivered > 0
}

func (b *Bounce) connectToCustomScopes(desiredConnections int) {
	// treat each custom scope like a group, use the same logic otherwise
	// Connect to all custom scopes
	var customScopes []customScope
	threeMonthsAgo := time.Now().Add(-3 * 4 * 7 * 24 * time.Hour).Unix()
	err := b.database.Where("created_at > ?", threeMonthsAgo).Find(&customScopes).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error loading custom scopes to peer with")
	}
	pref := b.defaultNetworkPreference()

	for _, cs := range customScopes {
		// Prune the pool of closed connections
		b.devicePool.poolMutex.Lock()
		b.prunePool(poolTypeGroup, cs.ID)
		b.devicePool.poolMutex.Unlock()

		// Collect all the devices associated with this custom scope that are not on dial cooldown
		scopeDeviceIDs := []ID{}
		for _, deviceID := range cs.deviceIDs() {
			if b.devicePool.isRevoked(deviceID) {
				continue
			}
			if !b.shouldCooldownDial(deviceID) && deviceID != b.localDeviceID {
				scopeDeviceIDs = append(scopeDeviceIDs, deviceID)
			}
		}

		// Choose a random selection of those devices in order to fill the pool
		b.devicePool.poolMutex.Lock()
		devicesToDial := chooseN(scopeDeviceIDs, desiredConnections-len(b.devicePool.groupPools[cs.ID]))
		b.devicePool.poolMutex.Unlock()

		// Attempt to dial them
		for _, deviceID := range devicesToDial {
			rd := b.getRemoteDevice(deviceID)
			if rd.connectedSockets() > 0 {
				// If we're already connected to this device, we can just associate the existing connection with this group
				b.insertRemoteDeviceIntoPool(deviceID, poolTypeGroup, cs.ID)
			} else {
				// If we have no connections to this device, try to dial it and associate the connection with the group
				go b.tryDialingAndAssociateWithGroup(deviceID, cs.ID, pref)
			}
		}
	}
}

func (b *Bounce) closeUnusedConnections() {
	b.devicePool.poolMutex.Lock()
	defer b.devicePool.poolMutex.Unlock()

	// Close any extra connections to any groups
	for groupID := range b.devicePool.groupPools {
		// Prune the pool
		b.prunePool(poolTypeGroup, groupID)
	}

	// Close any extra connections to any users
	myUser, profileExists := b.currentUser()
	for userID := range b.devicePool.userPools {
		// Don't close connections to sync devices
		if profileExists && userID == myUser.ID {
			continue
		}

		// Prune the pool
		b.prunePool(poolTypeUser, userID)
	}
}

func (b *Bounce) dialMissingSockets() {
	b.devicePool.deviceMutex.Lock()
	defer b.devicePool.deviceMutex.Unlock()

	pref := b.defaultNetworkPreference()
	for deviceID, rd := range b.devicePool.devices {
		if b.devicePool.isRevoked(deviceID) {
			continue
		}
		if rd.connectedSockets() > 0 && rd.connectedSockets() < connectionsPerDevice {
			go b.tryDialing(deviceID, pref)
		}
	}
}

func (b *Bounce) UserConnectionDesired(id ID) {
	b.enqueueAction(func() {
		b.userConnectionDesired(id)
	})
}

func (b *Bounce) userConnectionDesired(id ID) {
	if id == b.currentUserID() {
		// We always connect to sync devices, this is probably called because the UI
		// opened a thread to ourselves, we can ignore
		return
	}

	// Look up the user
	var u user
	err := b.database.Preload(clause.Associations).First(&u, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"user_id": id,
			}).Error("connection desired to unknown user")
			return
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up user")
		}
	}

	// Ensure we never dial blocked users
	if u.Blocked {
		log.WithFields(log.Fields{
			"user_id": u.ID,
		}).Debug("blocking attempt to dial blocked user")
		return
	}

	// Prune the pool of closed connections
	b.devicePool.poolMutex.Lock()
	b.prunePool(poolTypeUser, u.ID)
	b.devicePool.poolMutex.Unlock()

	// If we have no connections to this user, try to dial a large number of devices
	b.devicePool.poolMutex.Lock()
	connectedCount := len(b.devicePool.userPools[u.ID])
	b.devicePool.poolMutex.Unlock()
	if connectedCount == 0 {
		pref := b.defaultNetworkPreference()
		userDevices := []ID{}
		seen := map[ID]bool{}
		addCandidate := func(id ID) {
			if id == NilID || id == b.localDeviceID || seen[id] || b.shouldCooldownDial(id) {
				return
			}
			seen[id] = true
			userDevices = append(userDevices, id)
		}
		for _, dev := range u.Devices {
			if b.devicePool.isRevoked(dev.ID) {
				continue
			}
			addCandidate(dev.ID)
		}
		for _, encID := range u.encryptedDeviceIDs() {
			addCandidate(encID)
		}

		// Choose a random selection of those devices in order to fill the pool
		devicesToDial := chooseN(userDevices, startupDialsPerThread)

		// Attempt to dial them
		for _, deviceID := range devicesToDial {
			go b.tryDialing(deviceID, pref)
		}
	}
}

func (b *Bounce) GroupConnectionDesired(id ID) {
	b.enqueueAction(func() {
		b.groupConnectionDesired(id)
	})
}

func (b *Bounce) groupConnectionDesired(id ID) {
	// Look up the group
	var g group
	err := b.database.Preload("Users.Devices").Preload(clause.Associations).First(&g, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"group_id": id,
			}).Error("connection desired to unknown group")
			return
		} else {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error looking up group")
		}
	}

	// Prune the pool of closed connections
	b.devicePool.poolMutex.Lock()
	b.prunePool(poolTypeGroup, g.ID)
	b.devicePool.poolMutex.Unlock()

	// If we have no connections to this group, try to dial a large number of devices
	b.devicePool.poolMutex.Lock()
	connectedCount := len(b.devicePool.groupPools[g.ID])
	b.devicePool.poolMutex.Unlock()
	if connectedCount == 0 {
		pref := b.defaultNetworkPreference()
		groupDevices := []ID{}
		seen := map[ID]bool{}
		addCandidate := func(id ID) {
			if id == NilID || id == b.localDeviceID || seen[id] || b.shouldCooldownDial(id) {
				return
			}
			seen[id] = true
			groupDevices = append(groupDevices, id)
		}
		for _, u := range g.Users {
			// A blocked user's devices are never dialled, their encrypted ones included
			if u.Blocked {
				log.WithFields(log.Fields{
					"group_id": g.ID,
					"user_id":  u.ID,
				}).Debug("blocking attempt to dial blocked user as part of dialing group")
				continue
			}
			for _, dev := range u.Devices {
				if b.devicePool.isRevoked(dev.ID) {
					continue
				}
				addCandidate(dev.ID)
			}
			for _, encID := range u.encryptedDeviceIDs() {
				addCandidate(encID)
			}
		}

		// Choose a random selection of those devices in order to fill the pool
		devicesToDial := chooseN(groupDevices, startupDialsPerThread)

		// Attempt to dial them
		for _, deviceID := range devicesToDial {
			go b.tryDialingAndAssociateWithGroup(deviceID, id, pref)
		}
	}
}

func (b *Bounce) tryDialingAndAssociateWithGroup(deviceID ID, groupID ID, networkPreference []string) {
	if b.tryDialing(deviceID, networkPreference) {
		b.insertRemoteDeviceIntoPool(deviceID, poolTypeGroup, groupID)
	}
}

// tryDialing dials deviceID by loading its listeners, ordering them by networkPreference, and trying each
// listener in order until one completes the bidirectional device handshake for deviceID.
func (b *Bounce) tryDialing(deviceID ID, networkPreference []string) bool {
	if !b.startHandler() {
		return false
	}
	if b.lifecycle.shutdownStarted.Load() || !b.lifecycle.networkIsOnline.Load() {
		b.lifecycle.runningHandlers.Done()
		return false
	}
	if deviceID == NilID || b.shouldCooldownDial(deviceID) {
		b.lifecycle.runningHandlers.Done()
		return false
	}
	if deviceID == b.localDeviceID {
		log.Warn("ignoring request to dial self")
		b.lifecycle.runningHandlers.Done()
		return false
	}
	if b.devicePool.isRevoked(deviceID) || b.peerIsBlocked(deviceID) {
		b.lifecycle.runningHandlers.Done()
		return false
	}

	if len(networkPreference) == 0 {
		networkPreference = b.defaultNetworkPreference()
	}

	listeners := sortListenersByPreference(b.deviceListeners(deviceID), networkPreference)
	b.lifecycle.runningHandlers.Done()
	if len(listeners) == 0 {
		log.WithFields(log.Fields{
			"peer": deviceID,
		}).Debug("no dialable listeners for device")
		b.devicePool.updateLastFailedDial(deviceID)
		return false
	}

	b.devicePool.updateLastDial(deviceID)
	for _, l := range listeners {
		if b.lifecycle.shutdownStarted.Load() {
			return false
		}
		netProvider, ok := b.networkFor(l.Network)
		if !ok || !b.isNetworkOnline(l.Network) {
			continue
		}
		log.WithFields(log.Fields{
			"peer":    deviceID,
			"network": l.Network,
			"address": l.Address,
		}).Debug("attempting to dial listener")
		conn, err := netProvider.Dial(l.Address)
		if err != nil {
			log.WithFields(log.Fields{
				"peer":    deviceID,
				"network": l.Network,
				"address": l.Address,
				"error":   err.Error(),
			}).Debug("error dialing listener")
			continue
		}
		log.WithFields(log.Fields{
			"peer":    deviceID,
			"network": l.Network,
			"address": l.Address,
		}).Debug("dialed listener")
		if !b.startHandler() {
			conn.Close()
			return false
		}
		_, err = b.insertConnectionIntoDevicePool(conn, handshakeRoleDialer, deviceID)
		b.lifecycle.runningHandlers.Done()
		if err != nil {
			continue
		}
		return true
	}

	b.devicePool.updateLastFailedDial(deviceID)
	return false
}

// dialListenerAddress dials an explicit (network, address) pair for first-contact pairing flows where the
// remote device is not yet in the database, pinning expectedDeviceID in the device handshake.
func (b *Bounce) dialListenerAddress(networkName, address string, expectedDeviceID ID) (*deviceTunnel, error) {
	netProvider, ok := b.networkFor(networkName)
	if !ok {
		return nil, errUnsupportedListenerNet
	}
	conn, err := netProvider.Dial(address)
	if err != nil {
		return nil, err
	}
	return b.insertConnectionIntoDevicePool(conn, handshakeRoleDialer, expectedDeviceID)
}

func (b *Bounce) insertRemoteDeviceIntoPool(deviceID ID, poolType int, id ID) {
	b.devicePool.poolMutex.Lock()
	defer b.devicePool.poolMutex.Unlock()

	rd := b.getRemoteDevice(deviceID)
	if poolType == poolTypeUser {
		currentPool, ok := b.devicePool.userPools[id]
		if !ok {
			b.devicePool.userPools[id] = []*remoteDevice{rd}
			return
		}
		alreadyIn := false
		for _, existingRD := range currentPool {
			if existingRD == rd {
				alreadyIn = true
				break
			}
		}
		if !alreadyIn {
			b.devicePool.userPools[id] = append(b.devicePool.userPools[id], rd)
		}
	} else if poolType == poolTypeGroup {
		currentPool, ok := b.devicePool.groupPools[id]
		if !ok {
			b.devicePool.groupPools[id] = []*remoteDevice{rd}
			return
		}
		alreadyIn := false
		for _, existingRD := range currentPool {
			if existingRD == rd {
				alreadyIn = true
				break
			}
		}
		if !alreadyIn {
			b.devicePool.groupPools[id] = append(b.devicePool.groupPools[id], rd)
		}
	} else {
		log.WithFields(log.Fields{
			"pool_type": poolType,
		}).Fatal("cannot associate connection with unknown pool type")
	}
}

func (b *Bounce) prunePool(poolType int, id ID) {
	if poolType == poolTypeUser {
		_, ok := b.devicePool.userPools[id]
		if !ok {
			b.devicePool.userPools[id] = []*remoteDevice{}
		}
		alivePool := []*remoteDevice{}
		for _, rd := range b.devicePool.userPools[id] {
			if rd.connectedSockets() > 0 {
				alivePool = append(alivePool, rd)
			}
		}
		b.devicePool.userPools[id] = alivePool
	} else if poolType == poolTypeGroup {
		_, ok := b.devicePool.groupPools[id]
		if !ok {
			b.devicePool.groupPools[id] = []*remoteDevice{}
		}
		alivePool := []*remoteDevice{}
		for _, rd := range b.devicePool.groupPools[id] {
			if rd.connectedSockets() > 0 {
				alivePool = append(alivePool, rd)
			}
		}
		b.devicePool.groupPools[id] = alivePool
	} else {
		log.WithFields(log.Fields{
			"pool_type": poolType,
		}).Fatal("cannot prune unknown pool type")
	}
}

func (dp *devicePool) getLastDial(deviceID ID) time.Time {
	dp.lastDialMutex.Lock()
	defer dp.lastDialMutex.Unlock()

	t, ok := dp.lastDial[deviceID]
	if !ok {
		t = time.Time{}
		dp.lastDial[deviceID] = t
	}
	return t
}

func (dp *devicePool) getLastFailedDial(deviceID ID) time.Time {
	dp.lastDialMutex.Lock()
	defer dp.lastDialMutex.Unlock()

	t, ok := dp.lastFailedDial[deviceID]
	if !ok {
		t = time.Time{}
		dp.lastFailedDial[deviceID] = t
	}
	return t
}

func (dp *devicePool) updateLastDial(deviceID ID) {
	dp.lastDialMutex.Lock()
	defer dp.lastDialMutex.Unlock()

	dp.lastDial[deviceID] = time.Now()
}

func (dp *devicePool) updateLastFailedDial(deviceID ID) {
	dp.lastDialMutex.Lock()
	defer dp.lastDialMutex.Unlock()

	dp.lastFailedDial[deviceID] = time.Now()
}

func (dp *devicePool) clearDialCooldown(deviceID ID) {
	dp.lastDialMutex.Lock()
	defer dp.lastDialMutex.Unlock()

	delete(dp.lastDial, deviceID)
	delete(dp.lastFailedDial, deviceID)
}

func (b *Bounce) shouldCooldownDial(deviceID ID) bool {
	lastDial := b.devicePool.getLastDial(deviceID)
	lastFailedDial := b.devicePool.getLastFailedDial(deviceID)
	if time.Now().After(lastDial.Add(dialCooldown)) && time.Now().After(lastFailedDial.Add(failedDialCooldown)) {
		return false
	}
	return true
}

func (b *Bounce) updateUserOnlineStatus(deviceID ID) {
	if b.encrypted {
		return
	}
	b.devicePool.onlineMutex.Lock()
	defer b.devicePool.onlineMutex.Unlock()

	// Ignore if we don't have a profile yet
	u, exists := b.currentUser()
	if !exists {
		return
	}

	var deviceOwner ID
	var ed encryptedDevice
	err := b.database.Where("id = ? AND user_id = ?", deviceID, u.ID).First(&ed).Error
	if err == nil {
		deviceOwner = ed.UserID
	} else {
		dev, exists := b.getDeviceByID(deviceID)
		if !exists {
			// Ignore unknown devices
			return
		}
		deviceOwner = dev.UserID
	}

	// Get the remote device
	rd := b.getRemoteDevice(deviceID)

	// Check if the user is currently online
	online := rd.connectedSockets() > 0

	// Track sync devices on a per-device basis
	if deviceOwner == u.ID {
		// Get the current state for this device
		knownOnline, ok := b.devicePool.deviceOnlineStatus[deviceID]
		if !ok {
			b.devicePool.deviceOnlineStatus[deviceID] = false
			knownOnline = false
		}

		// Update the UI and cache if there's a state change
		if online && !knownOnline {
			b.devicePool.deviceOnlineStatus[deviceID] = true
			b.emit(DeviceOnline{ID: deviceID})
		} else if !online && knownOnline {
			b.devicePool.deviceOnlineStatus[deviceID] = false
			b.emit(DeviceOffline{ID: deviceID})
		}
	} else {
		// Get the current state for this user
		knownOnline, ok := b.devicePool.userOnlineStatus[deviceOwner]
		if !ok {
			b.devicePool.userOnlineStatus[deviceOwner] = false
			knownOnline = false
		}

		// Update the UI and cache if there's a state change
		if online && !knownOnline {
			b.devicePool.userOnlineStatus[deviceOwner] = true
			b.emit(UserOnline{ID: deviceOwner})
		} else if !online && knownOnline {
			b.devicePool.userOnlineStatus[deviceOwner] = false
			b.emit(UserOffline{ID: deviceOwner})
		}
	}
}

func chooseN[T any](set []T, n int) []T {
	if n <= 0 {
		return []T{}
	}
	if len(set) < n {
		return set
	}
	order := rand.Perm(len(set))
	picks := order[0:n]
	results := make([]T, 0, n)
	for _, pick := range picks {
		results = append(results, set[pick])
	}
	return results
}
