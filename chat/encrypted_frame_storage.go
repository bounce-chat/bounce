package chat

import (
	"os"
	"time"

	log "github.com/sirupsen/logrus"
)

const untrustedEncryptedFrameEvictionBatch = 100

func (b *Bounce) untrustedEncryptedFrameStorage() (int64, int64) {
	b.encryptedHost.untrustedFrameStorageMutex.Lock()
	defer b.encryptedHost.untrustedFrameStorageMutex.Unlock()

	return b.encryptedHost.untrustedFrameStorageSize, b.encryptedHost.untrustedFrameCount
}

func (b *Bounce) adjustUntrustedEncryptedFrameStorage(sizeDelta int64, countDelta int64) {
	b.encryptedHost.untrustedFrameStorageMutex.Lock()
	defer b.encryptedHost.untrustedFrameStorageMutex.Unlock()

	b.encryptedHost.untrustedFrameStorageSize += sizeDelta
	if b.encryptedHost.untrustedFrameStorageSize < 0 {
		b.encryptedHost.untrustedFrameStorageSize = 0
	}
	b.encryptedHost.untrustedFrameCount += countDelta
	if b.encryptedHost.untrustedFrameCount < 0 {
		b.encryptedHost.untrustedFrameCount = 0
	}
}

// recheckUntrustedEncryptedFrameStorage loads the size of the untrusted tier from the database with a single
// aggregate query
func (b *Bounce) recheckUntrustedEncryptedFrameStorage() {
	var result struct {
		Size  int64
		Count int64
	}
	err := b.database.
		Model(&encryptedFrame{}).
		Select("COALESCE(SUM(LENGTH(payload)), 0) AS size, COUNT(*) AS count").
		Where("from_owner = ?", false).
		Scan(&result).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error checking untrusted encrypted frame storage size")
		return
	}

	b.encryptedHost.untrustedFrameStorageMutex.Lock()
	defer b.encryptedHost.untrustedFrameStorageMutex.Unlock()

	b.encryptedHost.untrustedFrameStorageSize = result.Size
	b.encryptedHost.untrustedFrameCount = result.Count
}

// makeRoomForUntrustedEncryptedFrame reports whether an untrusted frame may be stored, evicting old untrusted frames
// to make room for it if needed
func (b *Bounce) makeRoomForUntrustedEncryptedFrame(ef *encryptedFrame, peer ID) bool {
	payloadSize := int64(len(ef.Payload))
	if payloadSize > b.limits.getUntrustedEncryptedFramePayloadLimit() {
		log.WithFields(log.Fields{
			"id":   ef.ID,
			"peer": peer,
			"size": payloadSize,
		}).Warn("refusing untrusted encrypted frame that is larger than any legitimate frame")
		return false
	}

	if os.Getenv("UNLIMITED_STORAGE") == "true" {
		return true
	}

	evictableBefore := time.Now().Add(-b.limits.getUntrustedEncryptedFrameEvictableAfter()).Unix()
	storageLimit := b.limits.getUntrustedEncryptedFrameStorageLimit()
	countLimit := b.limits.getUntrustedEncryptedFrameCountLimit()
	for {
		size, count := b.untrustedEncryptedFrameStorage()
		if size+payloadSize <= storageLimit && count+1 <= countLimit {
			return true
		}

		_, evicted := b.evictUntrustedEncryptedFramesSavedBefore(evictableBefore)
		if evicted == 0 {
			// Everything left in the untrusted tier is recent.  Refuse this frame rather than push out something a
			// contact left recently; the peer will offer it again later.  Debug, because a flood of refusals must
			// not become a flood of log lines.
			log.WithFields(log.Fields{
				"id":   ef.ID,
				"peer": peer,
			}).Debug("refusing untrusted encrypted frame, storage is full of recent frames")
			return false
		}
	}
}

// evictUntrustedEncryptedFramesSavedBefore deletes a batch of the oldest untrusted frames saved before the given
// time, returning the bytes and number of frames freed
func (b *Bounce) evictUntrustedEncryptedFramesSavedBefore(before int64) (int64, int64) {
	var oldest []struct {
		ID   ID
		Size int64
	}
	err := b.database.
		Model(&encryptedFrame{}).
		Select("id, LENGTH(payload) AS size").
		Where("from_owner = ? AND saved_at < ?", false, before).
		Order("saved_at asc").
		Limit(untrustedEncryptedFrameEvictionBatch).
		Scan(&oldest).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error finding oldest untrusted encrypted frames to evict")
		return 0, 0
	}
	if len(oldest) == 0 {
		return 0, 0
	}

	ids := make([]ID, 0, len(oldest))
	freed := int64(0)
	for _, frame := range oldest {
		ids = append(ids, frame.ID)
		freed += frame.Size
	}
	err = deleteEach[encryptedFrame](b.database, "id IN (?)", ids)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error evicting oldest untrusted encrypted frames")
		return 0, 0
	}
	b.adjustUntrustedEncryptedFrameStorage(-freed, -int64(len(ids)))

	log.WithFields(log.Fields{
		"frames": len(ids),
		"bytes":  freed,
	}).Warn("evicted oldest untrusted encrypted frames to free storage")

	return freed, int64(len(ids))
}
