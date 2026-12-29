package chat

import (
	log "github.com/sirupsen/logrus"
)

// A sync device request rejected frame indicates that a recent attempt to become a sync device was rejected
// by the offer user for some reason.  The user interface should only allow one of these interactions at a
// time, but to avoid confusion about which request was rejected, the peer is passed directly to the UI.
type syncDeviceRequestRejected struct{}

func (sdrr *syncDeviceRequestRejected) getType() uint16 {
	return typeSyncDeviceRequestRejected
}

func (sdrr *syncDeviceRequestRejected) getPayload() []byte {
	return []byte{}
}

func (b *Bounce) handleSyncDeviceRequestRejected(peer ID, payload []byte, _ *signature, catchUp bool) (broadcastable, bool) {
	if b.pairing.pendingSyncRequests == nil || !b.pairing.pendingSyncRequests.isExpectedFrom(peer.String()) {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("ignoring sync device request rejected from a peer we did not recently make a sync request to")
		return nil, false
	}

	if b.waitingForInitialSyncFrom() == peer {
		b.setWaitingForInitialSyncFrom(NilID)
	}
	b.emit(SyncDeviceRequestRejected{Peer: peer.String()})
	return nil, false
}
