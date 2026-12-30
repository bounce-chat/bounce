package chat

import (
	log "github.com/sirupsen/logrus"
)

func (b *Bounce) SetForeground(value bool) {
	b.enqueueAction(func() {
		b.ephemeral.uiIsInForeground.Store(value)
	})
}

func (b *Bounce) SetActiveThread(threadID ID) {
	b.enqueueAction(func() {
		b.ephemeral.notificationContextMutex.Lock()
		b.ephemeral.activeThread = threadID
		b.ephemeral.notificationContextMutex.Unlock()
	})
}

func (b *Bounce) SetScrolledDown(id ID, value bool) {
	b.enqueueAction(func() {
		b.ephemeral.notificationContextMutex.Lock()
		if b.ephemeral.scrolledDown == nil {
			b.ephemeral.scrolledDown = map[ID]bool{}
		}
		b.ephemeral.scrolledDown[id] = value
		b.ephemeral.notificationContextMutex.Unlock()
	})
}

func (b *Bounce) autoscrolling(threadID ID) bool {
	b.ephemeral.notificationContextMutex.Lock()
	defer b.ephemeral.notificationContextMutex.Unlock()

	scrolled, ok := b.ephemeral.scrolledDown[threadID]
	if !ok {
		log.WithFields(log.Fields{
			"thread": threadID,
		}).Debug("thread does not have record of if it is scrolled all the way down")
	}

	return threadID == b.ephemeral.activeThread && scrolled
}

func (b *Bounce) SetNotificationIcon(threadID string, data []byte) {
	cloned := cloneBytes(data)
	b.enqueueAction(func() {
		b.ephemeral.notificationIconsMutex.Lock()
		if b.ephemeral.notificationIcons == nil {
			b.ephemeral.notificationIcons = map[string][]byte{}
		}
		b.ephemeral.notificationIcons[threadID] = cloned
		b.ephemeral.notificationIconsMutex.Unlock()
	})
}

func (b *Bounce) getNotificationIcon(threadID string) []byte {
	b.ephemeral.notificationIconsMutex.Lock()
	defer b.ephemeral.notificationIconsMutex.Unlock()

	data, _ := b.ephemeral.notificationIcons[threadID]
	return data
}
