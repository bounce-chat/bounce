package chat

import (
	"sync"
	"sync/atomic"

	log "github.com/sirupsen/logrus"
)

var uiIsInForeground = atomic.Bool{}

var activeThread ID
var notificationContextMutex sync.Mutex

var scrolledDown = make(map[ID]bool)

var notificationIcons = map[string][]byte{}
var notificationIconsMutex sync.Mutex

func resetNotificationContext() {
	uiIsInForeground.Store(false)
	notificationContextMutex.Lock()
	activeThread = NilID
	scrolledDown = make(map[ID]bool)
	notificationContextMutex.Unlock()
}

func (b *Bounce) SetForeground(value bool) {
	b.enqueueAction(func() {
		uiIsInForeground.Store(value)
	})
}

func (b *Bounce) SetActiveThread(threadID ID) {
	b.enqueueAction(func() {
		notificationContextMutex.Lock()
		activeThread = threadID
		notificationContextMutex.Unlock()
	})
}

func (b *Bounce) SetScrolledDown(id ID, value bool) {
	b.enqueueAction(func() {
		notificationContextMutex.Lock()
		scrolledDown[id] = value
		notificationContextMutex.Unlock()
	})
}

func autoscrolling(threadID ID) bool {
	notificationContextMutex.Lock()
	defer notificationContextMutex.Unlock()

	scrolled, ok := scrolledDown[threadID]
	if !ok {
		log.WithFields(log.Fields{
			"thread": threadID,
		}).Debug("thread does not have record of if it is scrolled all the way down")
	}

	return threadID == activeThread && scrolled
}

func (b *Bounce) SetNotificationIcon(threadID string, data []byte) {
	cloned := cloneBytes(data)
	b.enqueueAction(func() {
		notificationIconsMutex.Lock()
		notificationIcons[threadID] = cloned
		notificationIconsMutex.Unlock()
	})
}

func (b *Bounce) getNotificationIcon(threadID string) []byte {
	notificationIconsMutex.Lock()
	defer notificationIconsMutex.Unlock()

	data, _ := notificationIcons[threadID]
	return data
}
