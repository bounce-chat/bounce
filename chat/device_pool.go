package chat

import (
	"errors"
	"time"

	"github.com/bounce-chat/bounce/chat/internal/peering"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	poolTypeUser  = peering.PoolTypeUser
	poolTypeGroup = peering.PoolTypeGroup

	connectionsPerDevice  = peering.ConnectionsPerDevice
	connectionsPerThread  = peering.ConnectionsPerThread
	startupDialsPerThread = peering.StartupDialsPerThread
	dialCooldown          = peering.DialCooldown
	failedDialCooldown    = peering.FailedDialCooldown
	auditFrequency        = peering.AuditFrequency
	pruneFrequency        = peering.PruneFrequency
)

type devicePool = peering.Pool

func newDevicePool() *devicePool { return peering.NewPool() }

func chooseN[T any](set []T, n int) []T { return peering.ChooseN(set, n) }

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
		b.devicePool.DeviceMutex.Lock()
		for _, rd := range b.devicePool.Devices {
			devices = append(devices, rd)
		}
		b.devicePool.DeviceMutex.Unlock()
		for _, rd := range devices {
			rd.PruneSockets()
		}
	}
}

func (b *Bounce) populateRevokedDevices() {
	revokedDevices := findAll[device](b.database, "revoked_at != 0")
	b.devicePool.RevokedMutex.Lock()
	for _, dev := range revokedDevices {
		b.devicePool.RevokedDevices[dev.ID] = true
	}
	b.devicePool.RevokedMutex.Unlock()
}

func (b *Bounce) makeInitialPeeringConnections() {
	if b.lifecycle.shutdownStarted.Load() {
		return
	}
	b.devicePool.Auditing.Lock()
	defer b.devicePool.Auditing.Unlock()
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
	b.devicePool.Auditing.Lock()
	defer b.devicePool.Auditing.Unlock()

	if b.lifecycle.shutdownStarted.Load() || !b.lifecycle.networkIsOnline.Load() {
		return
	}
	b.connectToSyncDevices()
	b.connectToGroups(connectionsPerThread)
	b.connectToUsers(connectionsPerThread)
	b.connectToCustomScopes(connectionsPerThread)
	b.closeUnusedConnections()
	b.dialMissingSockets()
}

func (b *Bounce) collectDialCandidates(users []user, skipConnected bool, inPool map[*remoteDevice]bool) []ID {
	candidates := []ID{}
	seen := map[ID]bool{}
	add := func(id ID) {
		if id == NilID || id == b.localDeviceID || seen[id] {
			return
		}
		rd := b.getRemoteDevice(id)
		if inPool != nil && inPool[rd] {
			return
		}
		connected := rd.ConnectedSockets() > 0
		if skipConnected && connected {
			return
		}
		if !connected && b.shouldCooldownDial(id) {
			return
		}
		seen[id] = true
		candidates = append(candidates, id)
	}
	for _, u := range users {
		if u.Blocked {
			continue
		}
		for _, dev := range u.Devices {
			if !b.devicePool.IsRevoked(dev.ID) {
				add(dev.ID)
			}
		}
		for _, encID := range u.encryptedDeviceIDs() {
			add(encID)
		}
	}
	return candidates
}

func (b *Bounce) connectToSyncDevices() {
	currentUser, exists := b.currentUser()
	if !exists {
		return
	}
	pref := b.defaultNetworkPreference()
	for _, dev := range currentUser.Devices {
		if dev.ID == b.localDeviceID || b.devicePool.IsRevoked(dev.ID) {
			continue
		}
		if b.getRemoteDevice(dev.ID).ConnectedSockets() < connectionsPerDevice {
			go b.tryDialing(dev.ID, pref)
		}
	}
	for _, ed := range findAll[encryptedDevice](b.database, "user_id = ?", currentUser.ID) {
		if b.getRemoteDevice(ed.ID).ConnectedSockets() < connectionsPerDevice {
			go b.tryDialing(ed.ID, pref)
		}
	}
}

func (b *Bounce) connectToGroups(desiredConnections int) {
	var activeGroups []group
	aMonthAgo := time.Now().Add(-4 * 7 * 24 * time.Hour).Unix()
	mustDB(b.database.Preload("Users.Devices").Preload(clause.Associations).Where("last_activity > ?", aMonthAgo).Find(&activeGroups).Error, "error loading groups to peer with")
	pref := b.defaultNetworkPreference()

	for _, g := range activeGroups {
		b.devicePool.PoolMutex.Lock()
		existingPool := b.devicePool.PrunePoolLocked(poolTypeGroup, g.ID)
		inPool := make(map[*remoteDevice]bool, len(existingPool))
		for _, rd := range existingPool {
			inPool[rd] = true
		}
		needed := desiredConnections - len(existingPool)
		b.devicePool.PoolMutex.Unlock()
		if needed <= 0 {
			continue
		}
		for _, deviceID := range chooseN(b.collectDialCandidates(g.Users, false, inPool), needed) {
			if b.getRemoteDevice(deviceID).ConnectedSockets() > 0 {
				b.insertRemoteDeviceIntoPool(deviceID, poolTypeGroup, g.ID)
			} else {
				go b.tryDialingAndAssociateWithGroup(deviceID, g.ID, pref)
			}
		}
	}
}

func (b *Bounce) connectToUsers(desiredConnections int) {
	aMonthAgo := time.Now().Add(-4 * 7 * 24 * time.Hour).Unix()
	var activeUsers []user
	mustDB(b.database.Preload(clause.Associations).Where("profile = ? AND last_activity > ? AND blocked = ?", false, aMonthAgo, false).Find(&activeUsers).Error, "error loading users to peer with")
	pref := b.defaultNetworkPreference()

	for _, u := range activeUsers {
		b.devicePool.PoolMutex.Lock()
		existing := b.devicePool.PrunePoolLocked(poolTypeUser, u.ID)
		needed := desiredConnections - len(existing)
		b.devicePool.PoolMutex.Unlock()
		if needed <= 0 {
			continue
		}
		for _, deviceID := range chooseN(b.collectDialCandidates([]user{u}, true, nil), needed) {
			go b.tryDialing(deviceID, pref)
		}
	}

	var inactiveUsers []user
	mustDB(b.database.Preload(clause.Associations).Where("profile = ? AND last_activity < ? AND blocked = ?", false, aMonthAgo, false).Find(&inactiveUsers).Error, "error loading inactive users")
	for _, u := range inactiveUsers {
		for _, deviceID := range b.collectDialCandidates([]user{u}, true, nil) {
			if b.hasUndeliveredDirectContentFor(deviceID, u.ID) {
				go b.tryDialing(deviceID, pref)
			}
		}
	}
}

func (b *Bounce) hasUndeliveredDirectContentFor(deviceID, userID ID) bool {
	thread := xor(userID, b.currentUserID())
	var undelivered int64
	mustDB(b.undeliveredQuery("direct_messages", typeDirectMessage, deviceID).
		Where("direct_messages.written_at >= ? AND direct_messages.xor = ?", time.Now().Add(-b.limits.getUndeliverableAfter()).Unix(), thread).
		Limit(1).Count(&undelivered).Error, "error checking for undelivered direct messages")
	if undelivered > 0 {
		return true
	}
	mustDB(b.undeliveredQuery("update_dms", typeUpdateDM, deviceID).
		Where("update_dms.target = ? AND update_dms.type IN (?)", thread,
			[]uint16{updateDMTypeChangeRetention, updateDMTypeSetClearBefore, updateDMTypeOfferRetention, updateDMTypeSetDMSecret}).
		Limit(1).Count(&undelivered).Error, "error checking for undelivered update DMs")
	return undelivered > 0
}

func (b *Bounce) connectToCustomScopes(desiredConnections int) {
	threeMonthsAgo := time.Now().Add(-3 * 4 * 7 * 24 * time.Hour).Unix()
	customScopes := findAll[customScope](b.database, "created_at > ?", threeMonthsAgo)
	pref := b.defaultNetworkPreference()

	for _, cs := range customScopes {
		b.devicePool.PoolMutex.Lock()
		existing := b.devicePool.PrunePoolLocked(poolTypeGroup, cs.ID)
		needed := desiredConnections - len(existing)
		b.devicePool.PoolMutex.Unlock()
		if needed <= 0 {
			continue
		}

		scopeDeviceIDs := []ID{}
		for _, deviceID := range cs.deviceIDs() {
			if !b.devicePool.IsRevoked(deviceID) && !b.shouldCooldownDial(deviceID) && deviceID != b.localDeviceID {
				scopeDeviceIDs = append(scopeDeviceIDs, deviceID)
			}
		}
		for _, deviceID := range chooseN(scopeDeviceIDs, needed) {
			if b.getRemoteDevice(deviceID).ConnectedSockets() > 0 {
				b.insertRemoteDeviceIntoPool(deviceID, poolTypeGroup, cs.ID)
			} else {
				go b.tryDialingAndAssociateWithGroup(deviceID, cs.ID, pref)
			}
		}
	}
}

func (b *Bounce) closeUnusedConnections() {
	b.devicePool.PoolMutex.Lock()
	defer b.devicePool.PoolMutex.Unlock()
	for groupID := range b.devicePool.GroupPools {
		b.devicePool.PrunePoolLocked(poolTypeGroup, groupID)
	}
	myUser, profileExists := b.currentUser()
	for userID := range b.devicePool.UserPools {
		if profileExists && userID == myUser.ID {
			continue
		}
		b.devicePool.PrunePoolLocked(poolTypeUser, userID)
	}
}

func (b *Bounce) dialMissingSockets() {
	b.devicePool.DeviceMutex.Lock()
	defer b.devicePool.DeviceMutex.Unlock()
	pref := b.defaultNetworkPreference()
	for deviceID, rd := range b.devicePool.Devices {
		if b.devicePool.IsRevoked(deviceID) {
			continue
		}
		if n := rd.ConnectedSockets(); n > 0 && n < connectionsPerDevice {
			go b.tryDialing(deviceID, pref)
		}
	}
}

func (b *Bounce) UserConnectionDesired(id ID) {
	b.enqueueAction(func() { b.userConnectionDesired(id) })
}

func (b *Bounce) userConnectionDesired(id ID) {
	if id == b.currentUserID() {
		return
	}
	u, found := findOnePreload[user](b.database, "id = ?", id)
	if !found || u.Blocked {
		return
	}
	b.devicePool.PoolMutex.Lock()
	connectedCount := len(b.devicePool.PrunePoolLocked(poolTypeUser, u.ID))
	b.devicePool.PoolMutex.Unlock()
	if connectedCount == 0 {
		pref := b.defaultNetworkPreference()
		for _, deviceID := range chooseN(b.collectDialCandidates([]user{u}, false, nil), startupDialsPerThread) {
			go b.tryDialing(deviceID, pref)
		}
	}
}

func (b *Bounce) GroupConnectionDesired(id ID) {
	b.enqueueAction(func() { b.groupConnectionDesired(id) })
}

func (b *Bounce) groupConnectionDesired(id ID) {
	var g group
	err := b.database.Preload("Users.Devices").Preload(clause.Associations).First(&g, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithField("group_id", id).Error("connection desired to unknown group")
			return
		}
		mustDB(err, "database error looking up group")
	}
	b.devicePool.PoolMutex.Lock()
	connectedCount := len(b.devicePool.PrunePoolLocked(poolTypeGroup, g.ID))
	b.devicePool.PoolMutex.Unlock()
	if connectedCount == 0 {
		pref := b.defaultNetworkPreference()
		for _, deviceID := range chooseN(b.collectDialCandidates(g.Users, false, nil), startupDialsPerThread) {
			go b.tryDialingAndAssociateWithGroup(deviceID, id, pref)
		}
	}
}

func (b *Bounce) tryDialingAndAssociateWithGroup(deviceID, groupID ID, networkPreference []string) {
	if b.tryDialing(deviceID, networkPreference) {
		b.insertRemoteDeviceIntoPool(deviceID, poolTypeGroup, groupID)
	}
}

func (b *Bounce) tryDialing(deviceID ID, networkPreference []string) bool {
	if !b.startHandler() {
		return false
	}
	if b.lifecycle.shutdownStarted.Load() || !b.lifecycle.networkIsOnline.Load() ||
		deviceID == NilID || b.shouldCooldownDial(deviceID) ||
		deviceID == b.localDeviceID || b.devicePool.IsRevoked(deviceID) || b.peerIsBlocked(deviceID) {
		b.lifecycle.runningHandlers.Done()
		return false
	}
	if len(networkPreference) == 0 {
		networkPreference = b.defaultNetworkPreference()
	}
	listeners := sortListenersByPreference(b.deviceListeners(deviceID), networkPreference)
	b.lifecycle.runningHandlers.Done()
	if len(listeners) == 0 {
		b.devicePool.UpdateLastFailedDial(deviceID)
		return false
	}

	b.devicePool.UpdateLastDial(deviceID)
	for _, l := range listeners {
		if b.lifecycle.shutdownStarted.Load() {
			return false
		}
		netProvider, ok := b.networkFor(l.Network)
		if !ok {
			continue
		}
		conn, err := netProvider.Dial(l.Address)
		if err != nil {
			continue
		}
		if !b.startHandler() {
			conn.Close()
			return false
		}
		_, err = b.insertConnectionIntoDevicePool(conn, handshakeRoleDialer, deviceID)
		b.lifecycle.runningHandlers.Done()
		if err == nil {
			return true
		}
	}
	b.devicePool.UpdateLastFailedDial(deviceID)
	return false
}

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
	b.devicePool.InsertIntoPool(deviceID, poolType, id)
}

func (b *Bounce) shouldCooldownDial(deviceID ID) bool {
	return b.devicePool.ShouldCooldownDial(deviceID)
}

func (b *Bounce) updateUserOnlineStatus(deviceID ID) {
	if b.encrypted {
		return
	}
	b.devicePool.OnlineMutex.Lock()
	defer b.devicePool.OnlineMutex.Unlock()

	u, exists := b.currentUser()
	if !exists {
		return
	}

	var deviceOwner ID
	if ed, found := findOne[encryptedDevice](b.database, "id = ? AND user_id = ?", deviceID, u.ID); found {
		deviceOwner = ed.UserID
	} else if dev, ok := b.getDeviceByID(deviceID); ok {
		deviceOwner = dev.UserID
	} else {
		return
	}

	online := b.getRemoteDevice(deviceID).ConnectedSockets() > 0
	if deviceOwner == u.ID {
		knownOnline := b.devicePool.DeviceOnlineStatus[deviceID]
		if online != knownOnline {
			b.devicePool.DeviceOnlineStatus[deviceID] = online
			if online {
				b.emit(DeviceOnline{ID: deviceID})
			} else {
				b.emit(DeviceOffline{ID: deviceID})
			}
		}
	} else {
		knownOnline := b.devicePool.UserOnlineStatus[deviceOwner]
		if online != knownOnline {
			b.devicePool.UserOnlineStatus[deviceOwner] = online
			if online {
				b.emit(UserOnline{ID: deviceOwner})
			} else {
				b.emit(UserOffline{ID: deviceOwner})
			}
		}
	}
}
