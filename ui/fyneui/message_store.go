package fyneui

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/platform"
)

type messageStore struct {
	sync.Mutex
	messages                 map[chat.ID]threadable
	messagesByAuthor         map[chat.ID]map[chat.ID]threadable
	messagesByFileAttachment map[chat.ID]threadable
}

func newMessageStore() *messageStore {
	// Clean up the legacy plaintext height/merge cache left by earlier Fyne builds.
	_ = os.Remove(filepath.Join(platform.GetConfigDirectory(), "messageStore.cache"))

	return &messageStore{
		messages:                 make(map[chat.ID]threadable),
		messagesByAuthor:         make(map[chat.ID]map[chat.ID]threadable),
		messagesByFileAttachment: make(map[chat.ID]threadable),
	}
}

func (ms *messageStore) insert(t threadable) {
	ms.Lock()
	defer ms.Unlock()

	// Add the the global index
	ms.messages[t.getID()] = t

	// Index by author
	_, ok := ms.messagesByAuthor[t.getAuthor()]
	if !ok {
		ms.messagesByAuthor[t.getAuthor()] = make(map[chat.ID]threadable)
	}
	ms.messagesByAuthor[t.getAuthor()][t.getID()] = t

	// Index by attachment file ID
	if cbd, ok := t.(*chatBubbleData); ok {
		for _, ia := range cbd.imageAttachments {
			ms.messagesByFileAttachment[ia.ID] = t
		}
		for _, fa := range cbd.fileAttachments {
			ms.messagesByFileAttachment[fa.ID] = t
		}
	}
}

func (ms *messageStore) get(id chat.ID) (threadable, bool) {
	ms.Lock()
	t, ok := ms.messages[id]
	ms.Unlock()

	return t, ok
}

func (ms *messageStore) remove(id chat.ID) {
	ms.Lock()
	defer ms.Unlock()

	m, ok := ms.messages[id]
	if !ok {
		return
	}

	// Delete from global index
	delete(ms.messages, id)

	// Delete from index by author
	delete(ms.messagesByAuthor[m.getAuthor()], id)

	// Delete from index by attachment file ID
	if cbd, ok := m.(*chatBubbleData); ok {
		for _, ia := range cbd.imageAttachments {
			delete(ms.messagesByFileAttachment, ia.ID)
		}
		for _, fa := range cbd.fileAttachments {
			delete(ms.messagesByFileAttachment, fa.ID)
		}
	}
}

func (ms *messageStore) renameUser(userID chat.ID, name, initials string) {
	ms.Lock()
	defer ms.Unlock()

	messages, ok := ms.messagesByAuthor[userID]
	if !ok {
		return
	}

	for _, m := range messages {
		switch item := m.(type) {
		case *chatBubbleData:
			item.username = name
			item.initials = initials
		}
	}
}

func (ms *messageStore) updateUserImage(userID chat.ID, images []chat.ID) {
	ms.Lock()
	defer ms.Unlock()

	messages, ok := ms.messagesByAuthor[userID]
	if !ok {
		return
	}

	for _, m := range messages {
		switch item := m.(type) {
		case *chatBubbleData:
			item.iconImages = images
		}
	}
}

func (ms *messageStore) getMessageWithFile(fileID chat.ID) (chat.ID, bool) {
	ms.Lock()
	defer ms.Unlock()

	t, ok := ms.messagesByFileAttachment[fileID]
	if !ok {
		return chat.NilID, false
	}

	return t.getID(), true
}
