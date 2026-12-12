package chat

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"time"

	log "github.com/sirupsen/logrus"
)

// BackgroundSyncShutdownHeadroom is reserved from a background sync budget so Shutdown has time to flush state and
// stop the network cleanly before the operating system ends a scheduled task (for example iOS BGAppRefreshTask).
const BackgroundSyncShutdownHeadroom = 2 * time.Second

// DefaultBackgroundSyncTimeout is a safe default wait budget for WaitForSync under iOS's ~30 second
// BGAppRefreshTask limit, leaving BackgroundSyncShutdownHeadroom for Shutdown.
const DefaultBackgroundSyncTimeout = 28 * time.Second

type peerSyncState struct {
	inboundDone   bool
	outboundDone  bool
	offerAcked    bool
	sentDigest    [32]byte
	hasSentDigest bool
	mailboxGen    uint64
	offerGen      uint64
}

// WaitForSync blocks until at least one sync device (regular or encrypted) has finished a bidirectional frame
// reference flow since Open, or until ctx is done or the engine shuts down.  It returns true when a sync device
// finished syncing and false otherwise.  If no profile exists yet or this device is revoked, it returns false
// immediately; if the user simply has no other sync devices, it waits until ctx is done so contacts and groups can
// still peer during the window.
func (b *Bounce) WaitForSync(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if b.encrypted || b.deviceIsRevoked() {
		return false
	}
	if _, exists := b.currentUser(); !exists {
		return false
	}

	started := time.Now()
	select {
	case <-b.referenceState.syncDone:
		log.WithFields(log.Fields{
			"synced":  true,
			"elapsed": time.Since(started).Round(time.Millisecond).String(),
		}).Info("background sync wait finished")
		return true
	case <-b.done:
		log.WithFields(log.Fields{
			"synced":  false,
			"reason":  "shutdown",
			"elapsed": time.Since(started).Round(time.Millisecond).String(),
		}).Info("background sync wait finished")
		return false
	case <-ctx.Done():
		log.WithFields(log.Fields{
			"synced":  false,
			"reason":  ctx.Err().Error(),
			"elapsed": time.Since(started).Round(time.Millisecond).String(),
		}).Info("background sync wait finished")
		return false
	}
}

func (b *Bounce) peerSyncStateLocked(peer string) *peerSyncState {
	ps, ok := b.referenceState.syncProgress[peer]
	if !ok {
		ps = &peerSyncState{}
		b.referenceState.syncProgress[peer] = ps
	}
	return ps
}

func (b *Bounce) checkSyncCompleteLocked(ps *peerSyncState) {
	if b.referenceState.syncCompleted {
		return
	}
	if ps.inboundDone && ps.outboundDone {
		b.referenceState.syncCompleted = true
		close(b.referenceState.syncDone)
	}
}

func (b *Bounce) isSyncDeviceAddress(peer string) bool {
	if b.encrypted || peer == "" || peer == b.network.Address() {
		return false
	}
	if b.devicePool.isRevoked(peer) {
		return false
	}
	u, exists := b.currentUser()
	if !exists {
		return false
	}
	if dev, ok := b.getDeviceFromAddress(peer); ok {
		return dev.UserID == u.ID && dev.RevokedAt == 0
	}
	var count int64
	if err := b.database.Model(&encryptedSyncDevice{}).Where("address = ?", peer).Count(&count).Error; err != nil {
		log.WithFields(log.Fields{
			"peer":  peer,
			"error": err.Error(),
		}).Error("error checking if peer is an encrypted sync device")
		return false
	}
	return count > 0
}

// noteMailboxRequestSent records the mailbox digest sent to an encrypted host so inbound sync does not complete
// before the host answers our latest set of mailboxes.
func (b *Bounce) noteMailboxRequestSent(peer string, digest [32]byte) uint64 {
	b.referenceState.syncProgressMutex.Lock()
	defer b.referenceState.syncProgressMutex.Unlock()

	ps := b.peerSyncStateLocked(peer)
	if ps.hasSentDigest && ps.sentDigest == digest {
		return ps.mailboxGen
	}
	var buf [8]byte
	var gen uint64
	for gen == 0 || gen == ps.mailboxGen {
		_, _ = rand.Read(buf[:])
		gen = binary.BigEndian.Uint64(buf[:])
	}
	wasFirst := !ps.hasSentDigest
	ps.sentDigest = digest
	ps.hasSentDigest = true
	ps.mailboxGen = gen
	ps.inboundDone = false
	if !wasFirst {
		ps.outboundDone = false
	}
	return ps.mailboxGen
}

// noteSyncOfferReceived captures which mailboxRequest generation a host's referenceOffer is answering.
func (b *Bounce) noteSyncOfferReceived(peer string, mailboxGen uint64) {
	b.referenceState.syncProgressMutex.Lock()
	defer b.referenceState.syncProgressMutex.Unlock()

	if b.referenceState.syncCompleted {
		return
	}
	ps := b.peerSyncStateLocked(peer)
	if mailboxGen == 0 || mailboxGen == ps.mailboxGen {
		ps.offerGen = ps.mailboxGen
	}
}

// noteSyncInboundComplete records that we have processed everything peer offered (or an empty offer) with nothing
// remaining to request.  For an encrypted sync device, completion waits if newly received frames changed our
// mailbox set and require another mailboxRequest round-trip.
func (b *Bounce) noteSyncInboundComplete(peer string) {
	b.referenceState.syncProgressMutex.Lock()
	alreadyCompleted := b.referenceState.syncCompleted
	b.referenceState.syncProgressMutex.Unlock()
	if alreadyCompleted || !b.isSyncDeviceAddress(peer) {
		return
	}

	encryptedDeviceCacheMutex.Lock()
	_, encryptedPeer := encryptedDeviceCache[peer]
	encryptedDeviceCacheMutex.Unlock()

	var currentDigest [32]byte
	if encryptedPeer {
		owner := b.encryptedDeviceOwner(peer)
		if owner == NilID {
			return
		}
		currentDigest = b.mailboxIndexForOwner(owner).digest()
	}

	b.referenceState.syncProgressMutex.Lock()
	if b.referenceState.syncCompleted {
		b.referenceState.syncProgressMutex.Unlock()
		return
	}
	ps := b.peerSyncStateLocked(peer)
	var checkedGen uint64
	if encryptedPeer {
		if !ps.hasSentDigest || ps.offerGen != ps.mailboxGen || ps.sentDigest != currentDigest {
			needRefresh := ps.hasSentDigest && ps.sentDigest != currentDigest
			b.referenceState.syncProgressMutex.Unlock()
			if needRefresh {
				go b.refreshMailboxRequests()
			}
			return
		}
		checkedGen = ps.mailboxGen
	}
	b.referenceState.syncProgressMutex.Unlock()

	// Re-check referenceDatabase after confirming offerGen == mailboxGen so a referenceOffer that
	// loaded new rows and updated offerGen while our caller was transitioning out of applyCatchUp
	// cannot be missed.
	referenceRequestMutex.Lock()
	remaining := b.outstandingReferencesFrom(peer)
	referenceRequestMutex.Unlock()
	if remaining > 0 || b.incompleteOfferFrom(peer) {
		return
	}

	b.referenceState.syncProgressMutex.Lock()
	if !b.referenceState.syncCompleted {
		ps = b.peerSyncStateLocked(peer)
		if !encryptedPeer || (ps.hasSentDigest && ps.mailboxGen == checkedGen && ps.offerGen == ps.mailboxGen && ps.sentDigest == currentDigest) {
			ps.inboundDone = true
			b.checkSyncCompleteLocked(ps)
		}
	}
	b.referenceState.syncProgressMutex.Unlock()
}

// noteSyncOutboundComplete records that we have finished uploading everything we owe peer (either an empty
// referenceOffer was acked, all frames we offered a regular sync device have been acked, or an encrypted host's
// upload catch-up finished cleanly).
func (b *Bounce) noteSyncOutboundComplete(peer string) {
	b.referenceState.syncProgressMutex.Lock()
	alreadyCompleted := b.referenceState.syncCompleted
	b.referenceState.syncProgressMutex.Unlock()
	if alreadyCompleted || !b.isSyncDeviceAddress(peer) {
		return
	}

	b.referenceState.syncProgressMutex.Lock()
	if !b.referenceState.syncCompleted {
		ps := b.peerSyncStateLocked(peer)
		ps.outboundDone = true
		b.checkSyncCompleteLocked(ps)
	}
	b.referenceState.syncProgressMutex.Unlock()
}

// noteSyncOfferAcked records that a regular sync device acknowledged our non-empty referenceOffer, and completes
// outbound sync immediately if it has already acknowledged every frame we had to offer.
func (b *Bounce) noteSyncOfferAcked(peer string) {
	b.referenceState.syncProgressMutex.Lock()
	alreadyCompleted := b.referenceState.syncCompleted
	b.referenceState.syncProgressMutex.Unlock()
	if alreadyCompleted || !b.isSyncDeviceAddress(peer) {
		return
	}

	b.referenceState.syncProgressMutex.Lock()
	ps := b.peerSyncStateLocked(peer)
	ps.offerAcked = true
	outboundDone := ps.outboundDone || b.referenceState.syncCompleted
	b.referenceState.syncProgressMutex.Unlock()

	if !outboundDone && !b.hasAnyReferencesFor(peer) {
		b.noteSyncOutboundComplete(peer)
	}
}

// checkSyncOutboundAfterAck checks whether acks just received from a regular sync device have drained everything
// we owed it.
func (b *Bounce) checkSyncOutboundAfterAck(peer string) {
	b.referenceState.syncProgressMutex.Lock()
	if b.referenceState.syncCompleted {
		b.referenceState.syncProgressMutex.Unlock()
		return
	}
	ps, ok := b.referenceState.syncProgress[peer]
	if !ok || !ps.offerAcked || ps.outboundDone {
		b.referenceState.syncProgressMutex.Unlock()
		return
	}
	b.referenceState.syncProgressMutex.Unlock()

	if !b.hasAnyReferencesFor(peer) {
		b.noteSyncOutboundComplete(peer)
	}
}
