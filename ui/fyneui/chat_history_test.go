package fyneui

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/bounce-chat/bounce/chat"
)

// bareChatHistory is a chat history with no widgets behind it, enough to exercise how items and their measured
// heights are kept in step
func bareChatHistory() *chatHistory {
	return &chatHistory{
		messages: &messageStore{
			messages:                 map[chat.ID]threadable{},
			messagesByAuthor:         map[chat.ID]map[chat.ID]threadable{},
			messagesByFileAttachment: map[chat.ID]threadable{},
			cache:                    map[chat.ID]cachedData{},
		},
		added:               map[chat.ID]bool{},
		seenTracking:        map[chat.ID]bool{},
		myID:                me,
		unreadCountCallback: func(int) {},
		windowFocused:       func() bool { return false },
	}
}

var me = chat.NewID()
var alice = chat.NewID()

func bubble(author chat.ID, timestamp int64, seen bool) *chatBubbleData {
	return &chatBubbleData{id: chat.NewID(), frameType: chat.TypeDirectMessage, author: author, writtenAt: timestamp, seen: seen}
}

func statusAt(timestamp int64) *statusChangeData {
	return &statusChangeData{id: chat.NewID(), timestamp: timestamp, seen: true}
}

func TestInsertingAnOlderItemKeepsMeasuredHeightsBesideTheirItems(t *testing.T) {
	ch := bareChatHistory()
	first, second, third := statusAt(10), statusAt(20), statusAt(30)
	for _, item := range []*statusChangeData{first, second, third} {
		ch.insertItem(item, true)
	}
	// Only the first two have been measured so far
	ch.SetItemHeight(0, 11)
	ch.SetItemHeight(1, 22)

	// A late arriving item from between them is placed by timestamp
	late := statusAt(15)
	ch.insertItem(late, false)
	assert.Equal(t, []chat.ID{first.id, late.id, second.id, third.id}, ch.ids)

	height, ok := ch.getItemHeight(0)
	assert.True(t, ok)
	assert.Equal(t, float32(11), height)
	_, ok = ch.getItemHeight(1)
	assert.False(t, ok, "the inserted item should not have inherited a neighbour's height")
	height, ok = ch.getItemHeight(2)
	assert.True(t, ok, "the second item's height was lost")
	assert.Equal(t, float32(22), height)
}

func TestInsertingBeforeEverythingShiftsHeights(t *testing.T) {
	ch := bareChatHistory()
	only := statusAt(20)
	ch.insertItem(only, true)
	ch.SetItemHeight(0, 42)

	ch.insertItem(statusAt(10), false)
	height, ok := ch.getItemHeight(1)
	assert.True(t, ok)
	assert.Equal(t, float32(42), height)
}

func TestDeletingAnUnreadMessageLowersTheUnreadCountAndForgetsIt(t *testing.T) {
	ch := bareChatHistory()
	first, second := bubble(alice, 10, false), bubble(alice, 20, false)
	ch.insertItem(first, true)
	ch.insertItem(second, true)
	ch.insertItem(bubble(me, 30, false), true)
	assert.Equal(t, 2, ch.unread, "only the other user's unseen messages count")

	assert.True(t, ch.deleteItem(first.id))
	assert.Equal(t, 1, ch.unread, "deleting an unread message should lower the count")
	assert.Equal(t, 2, len(ch.ids))

	// The same message arriving again is not a duplicate any more
	ch.insertItem(first, false)
	assert.Equal(t, 3, len(ch.ids), "a deleted message could not be inserted again")
	assert.Equal(t, 2, ch.unread)
}

func TestDeletingAMessageRecomputesTheMergesAroundIt(t *testing.T) {
	ch := bareChatHistory()
	// Each neighbour is within the merge window, the outer two are not
	first, middle, last := bubble(alice, 0, true), bubble(alice, 200, true), bubble(alice, 400, true)
	for _, b := range []*chatBubbleData{first, middle, last} {
		ch.insertItem(b, true)
	}
	assert.Equal(t, mergeModeTop, first.mergeMode)
	assert.Equal(t, mergeModeMiddle, middle.mergeMode)
	assert.Equal(t, mergeModeBottom, last.mergeMode)

	ch.deleteItem(middle.id)
	assert.Equal(t, mergeModeStandalone, first.mergeMode, "the bubble above still thinks it merges downward")
	assert.Equal(t, mergeModeStandalone, last.mergeMode, "the bubble below still thinks it merges upward")
}

func TestDeletingPastTheMeasuredHeightsDoesNotPanic(t *testing.T) {
	ch := bareChatHistory()
	first, second := bubble(alice, 10, true), bubble(alice, 20, true)
	ch.insertItem(first, true)
	ch.insertItem(second, true)
	ch.SetItemHeight(0, 10)

	assert.True(t, ch.deleteItem(second.id))
	assert.Equal(t, 1, len(ch.ids))
}

func TestScrollingPastAnAlreadySeenMessageDoesNotLowerTheUnreadCount(t *testing.T) {
	ch := bareChatHistory()
	unread, seenElsewhere := bubble(alice, 10, false), bubble(alice, 20, true)
	ch.insertItem(unread, true)
	ch.insertItem(seenElsewhere, true)
	assert.Equal(t, 1, ch.unread)

	ch.seen(1)
	assert.Equal(t, 1, ch.unread, "a message seen on another device was counted as read here")
	ch.seen(0)
	assert.Equal(t, 0, ch.unread)
}

func TestWindowedHistoryPrependUnreadAndCursor(t *testing.T) {
	ch := bareChatHistory()
	var reportedUnread int
	ch.unreadCountCallback = func(n int) {
		reportedUnread = n
	}

	// Start with two recent messages (1 unread, 1 seen) and 3 older unread messages still on disk
	recent1 := &chatBubbleData{id: chat.NewID(), frameType: chat.TypeDirectMessage, author: alice, writtenAt: 500, savedAt: 501, seen: false}
	recent2 := &chatBubbleData{id: chat.NewID(), frameType: chat.TypeDirectMessage, author: alice, writtenAt: 600, savedAt: 601, seen: true}
	ch.insertItem(recent1, true)
	ch.insertItem(recent2, true)
	ch.SetItemHeight(0, 30)
	ch.SetItemHeight(1, 40)

	ch.applyThreadState(chat.ThreadHistoryState{
		Thread:      ch.id,
		IsGroup:     false,
		UnreadCount: 4,
		HasMore:     true,
		NextCursor:  chat.HistoryCursor{Timestamp: recent1.writtenAt, SavedAt: recent1.savedAt, ID: recent1.id},
	})
	assert.True(t, ch.hasMore)
	assert.Equal(t, 1, ch.unread)
	assert.Equal(t, 3, ch.unloadedUnread)
	assert.Equal(t, 4, reportedUnread)

	// An out-of-order delayed message arriving before recent1 must not overwrite the engine cursor
	outOfOrder := &chatBubbleData{id: chat.NewID(), frameType: chat.TypeDirectMessage, author: alice, writtenAt: 250, savedAt: 550, seen: true}
	ch.insertItem(outOfOrder, false)
	assert.Equal(t, outOfOrder.id, ch.ids[0])

	// maybePrefetchOnOpen fires once with the engine cursor (not outOfOrder) and guards against duplicate concurrent requests
	var calls int
	var reqTS, reqSaved int64
	var reqID chat.ID
	ch.loadOlderFn = func(threadID chat.ID, isGroup bool, beforeTimestamp int64, beforeSavedAt int64, beforeID chat.ID, limit int) {
		calls++
		reqTS = beforeTimestamp
		reqSaved = beforeSavedAt
		reqID = beforeID
	}
	ch.maybePrefetchOnOpen()
	ch.maybePrefetchOnOpen()
	assert.Equal(t, 1, calls)
	assert.Equal(t, int64(500), reqTS)
	assert.Equal(t, int64(501), reqSaved)
	assert.Equal(t, recent1.id, reqID)
	assert.True(t, ch.loadingOlder)

	// First older page brings 2 unread messages (interleaved after outOfOrder, before recent1) + 1 duplicate of recent1
	older1 := &chatBubbleData{id: chat.NewID(), frameType: chat.TypeDirectMessage, author: alice, writtenAt: 300, savedAt: 301, seen: false}
	older2 := &chatBubbleData{id: chat.NewID(), frameType: chat.TypeDirectMessage, author: alice, writtenAt: 400, savedAt: 401, seen: false}
	nextCursor := chat.HistoryCursor{Timestamp: older1.writtenAt, SavedAt: older1.savedAt, ID: older1.id}
	added := ch.prependItems([]threadable{older2, recent1, older1}, true, nextCursor)
	assert.Equal(t, 2, added)
	assert.False(t, ch.loadingOlder)
	assert.True(t, ch.hasMore)
	assert.Equal(t, nextCursor, ch.nextCursor)
	assert.Equal(t, []chat.ID{outOfOrder.id, older1.id, older2.id, recent1.id, recent2.id}, ch.ids)
	assert.Equal(t, 3, ch.unread)
	assert.Equal(t, 1, ch.unloadedUnread)
	assert.Equal(t, 4, reportedUnread)

	// Previously measured heights remain associated with recent1 and recent2
	h3, ok := ch.getItemHeight(3)
	assert.True(t, ok)
	assert.Equal(t, float32(30), h3)
	h4, ok := ch.getItemHeight(4)
	assert.True(t, ok)
	assert.Equal(t, float32(40), h4)

	// Merge modes updated across the seam (outOfOrder@250 -> older1@300 -> older2@400 -> recent1@500 -> recent2@600)
	assert.Equal(t, mergeModeTop, outOfOrder.mergeMode)
	assert.Equal(t, mergeModeMiddle, older1.mergeMode)
	assert.Equal(t, mergeModeMiddle, older2.mergeMode)
	assert.Equal(t, mergeModeMiddle, recent1.mergeMode)
	assert.Equal(t, mergeModeBottom, recent2.mergeMode)

	// Final page with HasMore=false zeroes any remaining unloadedUnread and clears nextCursor
	created := &statusChangeData{id: chat.NewID(), frameType: chat.TypeGroupCreation, timestamp: 100, seen: true}
	ch.prependItems([]threadable{created}, false, chat.HistoryCursor{})
	assert.False(t, ch.hasMore)
	assert.False(t, ch.nextCursor.IsSet())
	assert.Equal(t, 0, ch.unloadedUnread)
	assert.Equal(t, 3, reportedUnread)

	// clearUnloadedUnreadBefore zeroes unloadedUnread when clearTime covers the unloaded region
	ch.unloadedUnread = 5
	ch.clearUnloadedUnreadBefore(400)
	assert.Equal(t, 0, ch.unloadedUnread)
}
