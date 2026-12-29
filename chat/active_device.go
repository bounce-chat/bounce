package chat

import (
	"time"

	log "github.com/sirupsen/logrus"
)

const minimumSecondsBetweenActiveReports = 10
const secondsUntilDeviceInactive = 25

type activeDevice struct{}

func (ad activeDevice) getType() uint16 {
	return typeActiveDevice
}

func (ad activeDevice) getPayload() []byte {
	return []byte("active")
}

func (b *Bounce) handleActiveDevice(peer ID, _ []byte, _ *signature, _ bool) (broadcastable, bool) {
	peerDevice, ok := b.getDeviceByID(peer)
	if !ok {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("received active report from unknown device")
		return nil, false
	}
	if !b.isSyncDevice(peerDevice) {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("received active report from non-sync device")
		return nil, false
	}

	b.ephemeral.mostRecentActiveReportsMutex.Lock()
	if b.ephemeral.mostRecentActiveReports == nil {
		b.ephemeral.mostRecentActiveReports = map[ID]int64{}
	}
	b.ephemeral.mostRecentActiveReports[peer] = time.Now().Unix()
	b.ephemeral.mostRecentActiveReportsMutex.Unlock()

	b.updateOtherDeviceActive()
	b.background(func() {
		if !b.sleepOrDone((secondsUntilDeviceInactive + 1) * time.Second) {
			return
		}
		b.updateOtherDeviceActive()
	})

	return nil, false
}

func (b *Bounce) CurrentDeviceActive() {
	b.enqueueAction(b.currentDeviceActive)
}

func (b *Bounce) currentDeviceActive() {
	now := time.Now().Unix()
	if b.ephemeral.lastActiveReport.Load()+minimumSecondsBetweenActiveReports > now {
		return
	}
	b.ephemeral.lastActiveReport.Store(now)

	currentUser, exists := b.currentUser()
	if !exists {
		return
	}

	for _, dev := range currentUser.Devices {
		if dev.ID == b.localDeviceID {
			continue
		}
		if dev.RevokedAt > 0 {
			continue
		}
		rd := b.getRemoteDevice(dev.ID)
		if rd.connectedSockets() > 0 {
			go rd.send(activeDevice{})
		}
	}
}

func (b *Bounce) updateOtherDeviceActive() {
	b.ephemeral.mostRecentActiveReportsMutex.Lock()
	defer b.ephemeral.mostRecentActiveReportsMutex.Unlock()

	now := time.Now().Unix()
	for _, ts := range b.ephemeral.mostRecentActiveReports {
		if ts+secondsUntilDeviceInactive > now {
			b.ephemeral.anotherDeviceIsActive.Store(true)
			b.emit(AnotherDeviceActive{})
			return
		}
	}

	b.ephemeral.anotherDeviceIsActive.Store(false)
	b.emit(NoOtherDeviceActive{})
}
