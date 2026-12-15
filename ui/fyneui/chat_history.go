package fyneui

import (
	"image/color"
	"sort"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/ui/i18n"
	log "github.com/sirupsen/logrus"
)

const jumpToBottomIconSize = 46
const mergeSeconds = 300

type chatHistory struct {
	widget.BaseWidget

	id       chat.ID
	myID     chat.ID
	messages *messageStore
	added    map[chat.ID]bool

	ids           []chat.ID
	heights       []float32
	measuredWidth float32

	disableSeenTracking bool
	unread              int
	unloadedUnread      int
	isGroup             bool
	hasMore             bool
	nextCursor          chat.HistoryCursor
	loadingOlder        bool

	jumpToBottomIcon *clickableImage
	jumpBadgeBg      *canvas.Rectangle
	jumpBadgeText    *canvas.Text
	emptyState       *fyne.Container

	template func() fyne.CanvasObject
	sizer    fyne.CanvasObject

	scroller      *container.Scroll
	offsetY       float32
	offsetUpdated func(fyne.Position)

	windowFocused         func() bool
	threadActive          func() bool
	readCallback          func(chat.ID, string)
	unreadCountCallback   func(int)
	markAllAsReadCallback func()
	reportScrolledDown    func(bool)
	loadOlderFn           func(threadID chat.ID, isGroup bool, beforeTimestamp int64, beforeSavedAt int64, beforeID chat.ID, limit int)
	seenTracking          map[chat.ID]bool
}

func (ui *ui) newChatHistory(t thread) *chatHistory {
	_, group := t.(*group)
	ch := &chatHistory{
		id:            t.getID(),
		myID:          ui.state.profile.id,
		isGroup:       group,
		messages:      ui.messages,
		added:         make(map[chat.ID]bool),
		ids:           []chat.ID{},
		heights:       []float32{},
		windowFocused: func() bool { return ui.state.focused },
		threadActive:  func() bool { return ui.isActive(t) },
		readCallback:  ui.bounce.MarkAsRead,
		loadOlderFn:   ui.bounce.LoadThreadHistory,
		unreadCountCallback: func(count int) {
			t.getButtonData().setUnreadCount(count)
			ui.containers.threads.Refresh()
		},
		markAllAsReadCallback: func() {
			if group {
				ui.bounce.MarkAllGroupMessagesAsRead(t.getID())
			} else {
				ui.bounce.MarkAllDirectMessagesAsRead(t.getID())
			}
		},
		reportScrolledDown: func(value bool) {
			ui.bounce.SetScrolledDown(t.getID(), value)
		},
		seenTracking: make(map[chat.ID]bool),
		template: func() fyne.CanvasObject {
			pillBg := canvas.NewRectangle(theme.Color(colorNameIncomingChatBubble))
			pillBg.CornerRadius = 12
			pillText := canvas.NewText("", theme.Color(theme.ColorNamePlaceHolder))
			pillText.TextSize = theme.Size(theme.SizeNameCaptionText)
			pillText.TextStyle = fyne.TextStyle{Bold: true}
			pillText.Alignment = fyne.TextAlignCenter
			pill := container.NewCenter(container.NewPadded(container.NewStack(
				pillBg,
				container.NewPadded(pillText),
			)))
			pill.Hide()
			itemStack := container.NewStack(
				ui.newChatBubbleTemplate(),
				newStatusChangeTemplate(),
			)
			return container.NewVBox(pill, itemStack)
		},
	}

	ch.jumpBadgeBg = canvas.NewRectangle(color.RGBA{R: 0x21, G: 0x7e, B: 0xff, A: 0xff})
	ch.jumpBadgeBg.CornerRadius = 10
	ch.jumpBadgeBg.Hide()
	ch.jumpBadgeText = canvas.NewText("", color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff})
	ch.jumpBadgeText.TextSize = theme.Size(theme.SizeNameCaptionText)
	ch.jumpBadgeText.TextStyle = fyne.TextStyle{Bold: true}
	ch.jumpBadgeText.Alignment = fyne.TextAlignCenter
	ch.jumpBadgeText.Hide()

	emptyTitle := widget.NewLabelWithStyle(i18n.ConvEmptyTitle(), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	emptySub := widget.NewLabel(i18n.ConvEmptySubtitle())
	emptySub.Alignment = fyne.TextAlignCenter
	emptySub.Wrapping = fyne.TextWrapWord
	ch.emptyState = container.NewCenter(container.NewPadded(container.NewVBox(emptyTitle, emptySub)))
	ch.emptyState.Hide()

	ch.jumpToBottomIcon = newClickableImage(
		"",
		canvas.NewImageFromResource(newEmbeddedResource("icons/thread/jump_to_bottom.png")),
		jumpToBottomIconSize,
		jumpToBottomIconSize,
		false,
		func() {
			ch.ScrollToBottom()
			ch.unread = 0
			ch.unloadedUnread = 0
			ch.updateUnreadCounter()
			for index, id := range ch.ids {
				item := ch.getItem(index)
				item.markSeen()
				ch.seenTracking[id] = true
			}
			ch.markAllAsReadCallback()
			if !fyne.CurrentDevice().IsMobile() {
				ui.window.Canvas().Focus(t.getEntry())
			}
		},
	)
	ch.jumpToBottomIcon.Hide()
	ch.updateEmptyState()

	ch.ExtendBaseWidget(ch)
	return ch
}

func (ch *chatHistory) needsDateSeparator(index int) bool {
	if index < 0 || index >= len(ch.ids) {
		return false
	}
	if index == 0 {
		return true
	}
	prevTS := ch.getItem(index - 1).getTimestamp()
	currTS := ch.getItem(index).getTimestamp()
	return !sameLocalDay(safeUnixTime(prevTS), safeUnixTime(currTS))
}

func (ch *chatHistory) populateRow(row fyne.CanvasObject, index int) {
	vbox, ok := row.(*fyne.Container)
	if !ok || len(vbox.Objects) < 2 {
		ch.getItem(index).populateTemplate(row)
		return
	}
	pillCenter := vbox.Objects[0].(*fyne.Container)
	itemStack := vbox.Objects[1]
	item := ch.getItem(index)
	item.populateTemplate(itemStack)

	if ch.needsDateSeparator(index) && item.getTimestamp() > 0 {
		padded := pillCenter.Objects[0].(*fyne.Container)
		stack := padded.Objects[0].(*fyne.Container)
		bg := stack.Objects[0].(*canvas.Rectangle)
		txtPadded := stack.Objects[1].(*fyne.Container)
		txt := txtPadded.Objects[0].(*canvas.Text)
		bg.FillColor = theme.Color(colorNameIncomingChatBubble)
		txt.Color = theme.Color(theme.ColorNamePlaceHolder)
		txt.Text = formatDateSeparator(item.getTimestamp(), time.Now())
		bg.Refresh()
		txt.Refresh()
		pillCenter.Show()
	} else {
		pillCenter.Hide()
	}
}

func (ch *chatHistory) updateEmptyState() {
	if ch.emptyState == nil {
		return
	}
	if len(ch.ids) == 0 && !ch.hasMore {
		ch.emptyState.Show()
	} else {
		ch.emptyState.Hide()
	}
}

func (ch *chatHistory) setItems(items []threadable, initialSize fyne.Size) {
	ch.ids = make([]chat.ID, 0, len(items))
	ch.heights = ch.heights[:0]
	for _, item := range items {
		if item == nil {
			log.Warn("skipping nil threadable item")
			continue
		}
		ch.ids = append(ch.ids, item.getID())
		ch.messages.insert(item)
	}

	for i, id := range ch.ids {
		if _, ok := ch.added[id]; ok {
			continue
		}
		ch.added[id] = true

		item, _ := ch.messages.get(id)

		if item.isSeen() {
			ch.seenTracking[item.getID()] = true
		}

		if item.countsAsUnread() && !item.isSeen() && !(item.getAuthor() == ch.myID) {
			ch.unread += 1
		}

		ch.setMergeMode(i, false)
	}

	ch.updateEmptyState()
	ch.updateUnreadCounter()
	if ch.scroller != nil {
		ch.Refresh()
	}
}

func (ch *chatHistory) insertItem(item threadable, appendingToEnd bool) {
	if _, ok := ch.added[item.getID()]; ok {
		log.WithFields(log.Fields{
			"id": item.getID(),
		}).Debug("ignoring duplicate thread item in insertItems")
		return
	}
	ch.added[item.getID()] = true

	ch.messages.insert(item)

	if len(ch.ids) == 0 || appendingToEnd {
		ch.ids = append(ch.ids, item.getID())
		ch.setMergeMode(len(ch.ids)-1, true)
	} else {
		for i := len(ch.ids); i >= 0; i-- {
			if i == 0 {
				ch.ids = append([]chat.ID{item.getID()}, ch.ids...)
				ch.heights = append([]float32{0}, ch.heights...)
				ch.setMergeMode(0, true)
				break
			}
			compare := ch.getItem(i - 1)
			if item.getTimestamp() > compare.getTimestamp() {
				ch.ids = append(ch.ids[:i], append([]chat.ID{item.getID()}, ch.ids[i:]...)...)
				// Heights are filled in lazily, so shift whatever has been measured past the insertion point to
				// keep every measured height beside the item it belongs to
				if i < len(ch.heights) {
					ch.heights = append(ch.heights[:i], append([]float32{0}, ch.heights[i:]...)...)
				}
				ch.setMergeMode(i, true)
				break
			}
		}
	}

	if item.countsAsUnread() && !item.isSeen() && !(item.getAuthor() == ch.myID) {
		ch.unread += 1
	}
	ch.updateEmptyState()
	ch.updateUnreadCounter()
}

func (ch *chatHistory) getItem(index int) threadable {
	item, ok := ch.messages.get(ch.ids[index])
	if !ok {
		log.WithFields(log.Fields{
			"index": index,
		}).Fatal("message in chat history missing from message store")
	}
	return item
}

func (ch *chatHistory) deleteItem(id chat.ID) bool {
	location := -1
	for i, itemID := range ch.ids {
		if itemID == id {
			location = i
			break
		}
	}
	if location == -1 {
		return false
	}

	if item, ok := ch.messages.get(id); ok {
		if item.countsAsUnread() && !item.isSeen() && item.getAuthor() != ch.myID && ch.unread > 0 {
			ch.unread -= 1
			ch.updateUnreadCounter()
		}
	}

	ch.ids = append(ch.ids[:location], ch.ids[location+1:]...)
	if location < len(ch.heights) {
		ch.heights = append(ch.heights[:location], ch.heights[location+1:]...)
	}
	delete(ch.added, id)
	delete(ch.seenTracking, id)

	// The bubbles either side may have been merged with the one removed
	if location > 0 {
		ch.setMergeMode(location-1, true)
	}
	if location < len(ch.ids) {
		ch.setMergeMode(location, true)
		if location < len(ch.heights) {
			ch.heights[location] = 0
		}
	}

	ch.updateEmptyState()
	ch.Refresh()
	return true
}

func (ch *chatHistory) isLastItem(id chat.ID) bool {
	if len(ch.ids) == 0 {
		return false
	}

	lastID := ch.ids[len(ch.ids)-1]
	return lastID == id
}

func (ch *chatHistory) setMergeMode(index int, neighbors bool) {
	mergeUp := false
	mergeDown := false

	checkUp := true
	checkDown := true

	if index >= len(ch.ids) {
		log.WithFields(log.Fields{
			"index": index,
		}).Warn("out of bounds index while setting merge mode")
		return
	}
	if len(ch.ids)-1 == index {
		checkDown = false
	}
	if index == 0 {
		checkUp = false
	}

	item := ch.getItem(index)
	myType := item.getType()
	if !(myType == chat.TypeGroupMessage || myType == chat.TypeDirectMessage) {
		return
	}
	myAuthor := item.getAuthor()
	myTimestamp := item.getTimestamp()

	if checkUp {
		above := ch.getItem(index - 1)
		aboveType := above.getType()
		aboveAuthor := above.getAuthor()
		aboveTimestamp := above.getTimestamp()
		if (aboveType == chat.TypeGroupMessage || aboveType == chat.TypeDirectMessage) &&
			aboveAuthor == myAuthor &&
			aboveTimestamp > myTimestamp-mergeSeconds &&
			sameLocalDay(safeUnixTime(aboveTimestamp), safeUnixTime(myTimestamp)) {
			mergeUp = true
		}
	}

	if checkDown {
		below := ch.getItem(index + 1)
		belowType := below.getType()
		belowAuthor := below.getAuthor()
		belowTimestamp := below.getTimestamp()
		if (belowType == chat.TypeGroupMessage || belowType == chat.TypeDirectMessage) &&
			belowAuthor == myAuthor &&
			belowTimestamp < myTimestamp+mergeSeconds &&
			sameLocalDay(safeUnixTime(myTimestamp), safeUnixTime(belowTimestamp)) {
			mergeDown = true
		}
	}

	cbd, ok := item.(*chatBubbleData)
	if !ok {
		log.WithFields(log.Fields{
			"index": index,
		}).Warn("threadable message does not have type chatBubbleData while setting mergeMode")
		return
	}
	if mergeUp && mergeDown {
		cbd.mergeMode = mergeModeMiddle
	} else if mergeUp && !mergeDown {
		cbd.mergeMode = mergeModeBottom
	} else if !mergeUp && mergeDown {
		cbd.mergeMode = mergeModeTop
	} else if !mergeUp && !mergeDown {
		cbd.mergeMode = mergeModeStandalone
	}

	if neighbors {
		if mergeUp {
			above := ch.getItem(index - 1)
			aboveCBD, ok := above.(*chatBubbleData)
			if !ok {
				log.WithFields(log.Fields{
					"index": index - 1,
				}).Warn("could not cast chat message into chatBubbleData")
				return
			}
			switch cbd.mergeMode {
			case mergeModeTop:
				if aboveCBD.mergeMode == mergeModeMiddle || aboveCBD.mergeMode == mergeModeTop {
					ch.setMergeMode(index-1, true)
				}
			case mergeModeMiddle, mergeModeBottom:
				if !(aboveCBD.mergeMode == mergeModeMiddle || aboveCBD.mergeMode == mergeModeTop) {
					ch.setMergeMode(index-1, true)
				}
			case mergeModeStandalone:
				if !(aboveCBD.mergeMode == mergeModeBottom || aboveCBD.mergeMode == mergeModeStandalone) {
					ch.setMergeMode(index-1, true)
				}
			}
		}

		if mergeDown {
			below := ch.getItem(index + 1)
			belowCBD, ok := below.(*chatBubbleData)
			if !ok {
				log.WithFields(log.Fields{
					"index": index + 1,
				}).Warn("could not cast chat message into chatBubbleData")
				return
			}

			switch cbd.mergeMode {
			case mergeModeTop, mergeModeMiddle:
				if !(belowCBD.mergeMode == mergeModeMiddle || belowCBD.mergeMode == mergeModeBottom) {
					ch.setMergeMode(index+1, true)
				}
			case mergeModeBottom, mergeModeStandalone:
				if !(belowCBD.mergeMode == mergeModeTop || belowCBD.mergeMode == mergeModeStandalone) {
					ch.setMergeMode(index+1, true)
				}
			}
		}
	}
}

func (ch *chatHistory) headTimestamp() int64 {
	currentHead := int64(0)
	if len(ch.ids) > 0 {
		compare := ch.getItem(len(ch.ids) - 1)
		switch cast := compare.(type) {
		case *chatBubbleData:
			currentHead = cast.writtenAt
		case *statusChangeData:
			currentHead = cast.timestamp
		default:
			log.Warn("cannot compare timestamp with unknown thread item type")
		}
	}

	return currentHead
}

func (ch *chatHistory) seen(index int) {
	if ch.disableSeenTracking {
		return
	}

	id := ch.ids[index]
	if _, ok := ch.seenTracking[id]; !ok {
		ch.seenTracking[id] = true

		item := ch.getItem(index)
		if item.isSeen() {
			return
		}
		item.markSeen()
		if item.countsAsUnread() && !(item.getAuthor() == ch.myID) {
			if ch.unread > 0 {
				ch.unread -= 1
			}
			ch.updateUnreadCounter()
		}
		if ch.windowFocused() {
			go ch.readCallback(id, item.getType())
		}
	}
}

func (ch *chatHistory) totalUnread() int {
	return ch.unread + ch.unloadedUnread
}

func (ch *chatHistory) updateUnreadCounter() {
	total := ch.totalUnread()
	ch.unreadCountCallback(total)
	if ch.jumpBadgeText != nil && ch.jumpBadgeBg != nil {
		if total > 0 && ch.jumpToBottomIcon != nil && ch.jumpToBottomIcon.Visible() {
			ch.jumpBadgeText.Text = formatUnreadBadge(total)
			ch.jumpBadgeText.Refresh()
			ch.jumpBadgeBg.Show()
			ch.jumpBadgeText.Show()
		} else {
			ch.jumpBadgeBg.Hide()
			ch.jumpBadgeText.Hide()
		}
	}
}

func (ch *chatHistory) applyThreadState(st chat.ThreadHistoryState) {
	ch.hasMore = st.HasMore && st.NextCursor.IsSet()
	if ch.hasMore {
		ch.nextCursor = st.NextCursor
	} else {
		ch.nextCursor = chat.HistoryCursor{}
	}
	ch.loadingOlder = false
	unloaded := st.UnreadCount - ch.unread
	if unloaded < 0 {
		unloaded = 0
	}
	ch.unloadedUnread = unloaded
	ch.updateEmptyState()
	ch.updateUnreadCounter()
}

func (ch *chatHistory) clearUnloadedUnreadBefore(clearTime int64) {
	if ch.unloadedUnread == 0 {
		return
	}
	if len(ch.ids) == 0 || clearTime >= ch.getItem(0).getTimestamp() {
		ch.unloadedUnread = 0
		ch.updateUnreadCounter()
	}
}

func (ch *chatHistory) requestOlderHistory() {
	if !ch.hasMore || ch.loadingOlder || ch.loadOlderFn == nil || !ch.nextCursor.IsSet() {
		return
	}
	ch.loadingOlder = true
	ch.loadOlderFn(ch.id, ch.isGroup, ch.nextCursor.Timestamp, ch.nextCursor.SavedAt, ch.nextCursor.ID, chat.DefaultThreadHistoryPageSize)
}

func (ch *chatHistory) maybePrefetchOnOpen() {
	if !ch.hasMore || ch.loadingOlder {
		return
	}
	if len(ch.ids) < 100 {
		ch.requestOlderHistory()
	}
}

func threadableBefore(a, b threadable) bool {
	if a.getTimestamp() != b.getTimestamp() {
		return a.getTimestamp() < b.getTimestamp()
	}
	if a.getSavedAt() != b.getSavedAt() {
		return a.getSavedAt() < b.getSavedAt()
	}
	return a.getID().String() < b.getID().String()
}

func (ch *chatHistory) prependItems(items []threadable, hasMore bool, nextCursor chat.HistoryCursor) int {
	ch.loadingOlder = false
	ch.hasMore = hasMore && nextCursor.IsSet()
	if ch.hasMore {
		ch.nextCursor = nextCursor
	} else {
		ch.nextCursor = chat.HistoryCursor{}
	}

	var oldestExisting threadable
	if len(ch.ids) > 0 {
		oldestExisting = ch.getItem(0)
	}

	var prefix []threadable
	var interleaved []threadable
	seenInBatch := make(map[chat.ID]struct{}, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		id := item.getID()
		if _, dup := ch.added[id]; dup {
			continue
		}
		if _, dup := seenInBatch[id]; dup {
			continue
		}
		seenInBatch[id] = struct{}{}
		if oldestExisting == nil || threadableBefore(item, oldestExisting) {
			prefix = append(prefix, item)
		} else {
			interleaved = append(interleaved, item)
		}
	}

	sort.Slice(prefix, func(i, j int) bool {
		return threadableBefore(prefix[i], prefix[j])
	})

	added := len(prefix)
	oldLen := len(ch.ids)
	prefixUnread := 0
	var addedHeight float32

	if added > 0 {
		prefixIDs := make([]chat.ID, added)
		prefixHeights := make([]float32, added)

		for i, item := range prefix {
			id := item.getID()
			prefixIDs[i] = id
			ch.added[id] = true
			ch.messages.insert(item)
			if item.isSeen() {
				ch.seenTracking[id] = true
			}
			if item.countsAsUnread() && !item.isSeen() && item.getAuthor() != ch.myID {
				prefixUnread++
			}
		}

		ch.ids = append(prefixIDs, ch.ids...)
		if len(ch.heights) > 0 || ch.template != nil {
			ch.heights = append(prefixHeights, ch.heights...)
		}

		var oldBoundaryMode int
		var oldBoundaryHeight float32
		var hasBoundaryBubble bool
		var hadBoundaryHeight bool
		if oldLen > 0 {
			if cbd, ok := ch.getItem(added).(*chatBubbleData); ok {
				oldBoundaryMode = cbd.mergeMode
				hasBoundaryBubble = true
			}
			oldBoundaryHeight, hadBoundaryHeight = ch.getItemHeight(added)
		}

		for i := 0; i < added; i++ {
			ch.setMergeMode(i, false)
		}
		if oldLen > 0 {
			ch.setMergeMode(added, false)
		}

		var boundaryDelta float32
		if ch.template != nil {
			measureSize := ch.Size()
			if measureSize.Width <= 0 {
				measureSize = chatContainerSizeAtStartup()
			}
			ch.measuredWidth = measureSize.Width
			measureItem := func(idx int) float32 {
				if ch.sizer == nil {
					ch.sizer = ch.template()
				}
				ch.populateRow(ch.sizer, idx)
				ch.sizer.Refresh()
				ch.sizer.Resize(measureSize)
				h := ch.sizer.MinSize().Height
				ch.heights[idx] = h
				return h
			}

			for i := 0; i < added; i++ {
				measureItem(i)
			}

			if oldLen > 0 && hasBoundaryBubble {
				if cbd, ok := ch.getItem(added).(*chatBubbleData); ok && cbd.mergeMode != oldBoundaryMode {
					newBoundaryHeight := measureItem(added)
					if hadBoundaryHeight {
						boundaryDelta = newBoundaryHeight - oldBoundaryHeight
					}
				}
			}
		}

		if ch.scroller != nil && oldLen > 0 {
			padding := ch.Theme().Size(theme.SizeNamePadding)
			for i := 0; i < added; i++ {
				addedHeight += ch.heights[i] + padding
			}
			addedHeight += boundaryDelta
			layout := ch.scroller.Content.(*fyne.Container).Layout.(*chatHistoryLayout)
			for i := range layout.visible {
				layout.visible[i].index += added
			}
		}
	}

	interleavedUnread := 0
	for _, item := range interleaved {
		if item.countsAsUnread() && !item.isSeen() && item.getAuthor() != ch.myID {
			interleavedUnread++
		}
		ch.insertItem(item, false)
	}

	ch.unread += prefixUnread
	totalNewUnread := prefixUnread + interleavedUnread
	if !hasMore {
		ch.unloadedUnread = 0
	} else {
		ch.unloadedUnread -= totalNewUnread
		if ch.unloadedUnread < 0 {
			ch.unloadedUnread = 0
		}
	}
	ch.updateUnreadCounter()

	if ch.scroller != nil && (added > 0 || len(interleaved) > 0) {
		prevDisable := ch.disableSeenTracking
		ch.disableSeenTracking = true

		content := ch.scroller.Content.(*fyne.Container)
		newMin := ch.contentMinSize()
		content.Resize(fyne.NewSize(ch.scroller.Size().Width, newMin.Height))

		if oldLen > 0 && addedHeight > 0 {
			newOffsetY := ch.offsetY + addedHeight
			maxOffset := newMin.Height - ch.scroller.Size().Height
			if maxOffset < 0 {
				maxOffset = 0
			}
			if newOffsetY > maxOffset {
				newOffsetY = maxOffset
			}
			if newOffsetY < 0 {
				newOffsetY = 0
			}
			ch.offsetY = newOffsetY
			ch.scroller.Offset = fyne.NewPos(0, newOffsetY)
		}

		ch.Refresh()
		ch.displayJumpToBottomIfNeeded()
		ch.disableSeenTracking = prevDisable

		if (added > 0 || len(interleaved) > 0) && ch.hasMore && !ch.loadingOlder && ch.threadActive != nil && ch.threadActive() {
			layout := content.Layout.(*chatHistoryLayout)
			if len(layout.visible) > 0 && layout.visible[0].index <= chat.DefaultThreadHistoryPageSize {
				atBottom := ch.offsetY >= ch.contentHeight()-ch.scroller.Size().Height-1
				if !atBottom || len(ch.ids) < 100 {
					ch.requestOlderHistory()
				}
			}
		}
	}

	return added + len(interleaved)
}

func (ch *chatHistory) MinSize() fyne.Size {
	ch.ExtendBaseWidget(ch)

	return fyne.Size{
		Height: ch.BaseWidget.MinSize().Height,
		Width:  imageAttachmentWidth + bufferSize + iconSize + theme.Padding()*6,
	}
}

func (ch *chatHistory) RefreshItem(index int) {
	if ch.scroller == nil {
		return
	}
	ch.BaseWidget.Refresh()
	lo := ch.scroller.Content.(*fyne.Container).Layout.(*chatHistoryLayout)
	item, ok := lo.searchVisible(lo.visible, index)
	if ok {
		lo.setupItem(item, index)
	}
}

func (ch *chatHistory) storeItemHeight(index int, height float32) {
	if !(len(ch.heights) > index) {
		missing := index + 1 - len(ch.heights)
		ch.heights = append(ch.heights, make([]float32, missing)...)
	}
	ch.heights[index] = height
}

func (ch *chatHistory) SetItemHeight(index int, height float32) {
	if !(len(ch.heights) > index) {
		missing := index + 1 - len(ch.heights)
		ch.heights = append(ch.heights, make([]float32, missing)...)
	}
	refresh := ch.heights[index] != height
	ch.heights[index] = height

	if refresh {
		ch.RefreshItem(index)
	}
}

func (ch *chatHistory) getItemHeight(index int) (float32, bool) {
	if !(len(ch.heights) > index) {
		return 0, false
	}
	if ch.heights[index] == 0 {
		return 0, false
	}
	return ch.heights[index], true
}

func (ch *chatHistory) offsetFor(index int) float32 {
	y := float32(0)
	separatorThickness := ch.Theme().Size(theme.SizeNamePadding)
	for i := 0; i <= index; i++ {
		height, ok := ch.getItemHeight(i)

		if ok {
			y += height + separatorThickness
		} else {
			height = ch.calculateAndSetItemHeight(i, ch.Size())
			y += height + separatorThickness
		}
	}
	y -= separatorThickness

	var h float32
	if ch.scroller != nil {
		h = ch.scroller.Size().Height
	}
	if h == 0 && !fyne.CurrentDevice().IsMobile() {
		h = chatContainerSizeAtStartup().Height
	}

	return y - h
}

func (ch *chatHistory) scrollTo(index int) {
	ch.ScrollToOffset(ch.offsetFor(index))
}

func (ch *chatHistory) Resize(s fyne.Size) {
	ch.BaseWidget.Resize(s)
	if ch.scroller == nil {
		return
	}
	if s.Width > 0 && ch.measuredWidth > 0 && s.Width != ch.measuredWidth {
		ch.heights = ch.heights[:0]
		ch.measuredWidth = s.Width
	}

	ch.offsetUpdated(ch.scroller.Offset)
	ch.scroller.Content.(*fyne.Container).Layout.(*chatHistoryLayout).updateList(true)
}

func (ch *chatHistory) ScrollTo(id int) {
	if id < 0 || id >= len(ch.ids) {
		return
	}
	ch.scrollTo(id)
	ch.Refresh()
}

func (ch *chatHistory) ScrollToBottom() {
	if ch.scroller == nil {
		return
	}
	if c, ok := ch.scroller.Content.(*fyne.Container); ok {
		min := ch.contentMinSize()
		if c.Size().Height != min.Height {
			c.Resize(fyne.NewSize(c.Size().Width, min.Height))
		}
	}
	ch.scroller.ScrollToBottom()
	ch.offsetUpdated(ch.scroller.Offset)
}

func (ch *chatHistory) ScrollToTop() {
	if ch.scroller == nil {
		return
	}
	ch.scroller.ScrollToTop()
	ch.offsetUpdated(ch.scroller.Offset)
}

func (ch *chatHistory) scrollToLastRead() {
	if ch.scroller == nil {
		return
	}
	for i, _ := range ch.ids {
		item := ch.getItem(i)

		if !item.countsAsUnread() {
			continue
		}
		if !item.isSeen() {
			if i == 0 {
				ch.ScrollToTop()
			} else {
				ch.ScrollTo(i - 1)
			}
			return
		}
	}
	ch.ScrollToBottom()
}

func (ch *chatHistory) ScrollToOffset(offset float32) {
	if ch.scroller == nil {
		return
	}
	if offset < 0 {
		offset = 0
	}
	contentHeight := ch.contentMinSize().Height
	if ch.Size().Height >= contentHeight {
		return
	}
	if offset > contentHeight {
		offset = contentHeight
	}
	ch.scroller.ScrollToOffset(fyne.NewPos(0, offset))
	ch.offsetUpdated(ch.scroller.Offset)
	ch.Refresh()
}

func (ch *chatHistory) GetScrollOffset() float32 {
	return ch.offsetY
}

func (ch *chatHistory) displayJumpToBottomIfNeeded() {
	if ch.scroller == nil {
		return
	}
	scrollerHeight := ch.scroller.Size().Height
	if scrollerHeight <= 0 {
		scrollerHeight = chatContainerSizeAtStartup().Height
	}
	distanceFromBottom := ch.contentHeight() - scrollerHeight - ch.offsetY
	if distanceFromBottom > scrollerHeight {
		ch.jumpToBottomIcon.Show()
		if ch.totalUnread() > 0 && ch.jumpBadgeBg != nil && ch.jumpBadgeText != nil {
			ch.jumpBadgeText.Text = formatUnreadBadge(ch.totalUnread())
			ch.jumpBadgeText.Refresh()
			ch.jumpBadgeBg.Show()
			ch.jumpBadgeText.Show()
		}
	} else {
		ch.jumpToBottomIcon.Hide()
		if ch.jumpBadgeBg != nil && ch.jumpBadgeText != nil {
			ch.jumpBadgeBg.Hide()
			ch.jumpBadgeText.Hide()
		}
	}
}

func (ch *chatHistory) contentMinSize() fyne.Size {
	scrollerHeight := ch.scroller.Size().Height
	if scrollerHeight == 0 {
		scrollerHeight = chatContainerSizeAtStartup().Height
	}
	return fyne.NewSize(
		0,
		ch.offsetFor(len(ch.ids)-1)+scrollerHeight,
	)
}

func (ch *chatHistory) contentHeight() float32 {
	if ch.scroller == nil {
		return 0
	}
	return ch.scroller.Content.(*fyne.Container).Size().Height
}

func (ch *chatHistory) calculateAndSetItemHeight(index int, containerSize fyne.Size) float32 {
	if containerSize.Width <= 0 {
		containerSize = chatContainerSizeAtStartup()
	}
	ch.measuredWidth = containerSize.Width
	if ch.sizer == nil {
		ch.sizer = ch.template()
	}
	ch.populateRow(ch.sizer, index)
	ch.sizer.Refresh() // Unclear why this is required for smooth scrolling, widget should be updated already
	ch.sizer.Resize(containerSize)
	height := ch.sizer.MinSize().Height
	ch.storeItemHeight(index, height)
	return height
}

func (ch *chatHistory) CreateRenderer() fyne.WidgetRenderer {
	ch.ExtendBaseWidget(ch)

	layout := &fyne.Container{Layout: newChatHistoryLayout(ch)}
	ch.scroller = container.NewVScroll(layout)
	ch.scroller.OnScrolled = ch.offsetUpdated
	layout.Resize(layout.MinSize())
	return newChatHistoryRenderer(ch)
}

type chatHistoryRenderer struct {
	//cachedWidth  float32
	//cachedHeight float32
	ch      *chatHistory
	objects []fyne.CanvasObject
}

func newChatHistoryRenderer(ch *chatHistory) *chatHistoryRenderer {
	chr := &chatHistoryRenderer{
		ch: ch,
		objects: []fyne.CanvasObject{
			ch.scroller,
			ch.emptyState,
			ch.jumpToBottomIcon,
			ch.jumpBadgeBg,
			ch.jumpBadgeText,
		},
	}

	return chr
}

func (chr *chatHistoryRenderer) Layout(size fyne.Size) {
	chr.ch.scroller.Resize(size)
	if chr.ch.emptyState != nil {
		chr.ch.emptyState.Resize(size)
		chr.ch.emptyState.Move(fyne.Position{})
	}
	if chr.ch.jumpToBottomIcon.Visible() {
		jPos := fyne.Position{
			X: size.Width - jumpToBottomIconSize - theme.Padding()*3,
			Y: size.Height - jumpToBottomIconSize - theme.Padding()*3,
		}
		chr.ch.jumpToBottomIcon.Resize(fyne.Size{Width: jumpToBottomIconSize, Height: jumpToBottomIconSize})
		chr.ch.jumpToBottomIcon.Move(jPos)
		if chr.ch.jumpBadgeBg != nil && chr.ch.jumpBadgeBg.Visible() {
			tMin := chr.ch.jumpBadgeText.MinSize()
			badgeW := tMin.Width + theme.Padding()*2
			if badgeW < 20 {
				badgeW = 20
			}
			badgeH := tMin.Height + theme.Padding()
			if badgeH < 20 {
				badgeH = 20
			}
			bx := jPos.X + jumpToBottomIconSize - badgeW/2
			by := jPos.Y - badgeH/3
			chr.ch.jumpBadgeBg.Resize(fyne.NewSize(badgeW, badgeH))
			chr.ch.jumpBadgeBg.Move(fyne.NewPos(bx, by))
			chr.ch.jumpBadgeText.Resize(tMin)
			chr.ch.jumpBadgeText.Move(fyne.NewPos(bx+(badgeW-tMin.Width)/2, by+(badgeH-tMin.Height)/2))
		}
	}
}

func (chr *chatHistoryRenderer) MinSize() fyne.Size {
	return chr.ch.scroller.MinSize()
}

func (chr *chatHistoryRenderer) Refresh() {
	chr.Layout(chr.ch.Size())
	for _, obj := range chr.Objects() {
		obj.Refresh()
	}

	layout := chr.ch.scroller.Content.(*fyne.Container).Layout.(*chatHistoryLayout)
	layout.updateList(false)

	canvas.Refresh(chr.ch)
}

func (chr *chatHistoryRenderer) Destroy() {
}

func (chr chatHistoryRenderer) Objects() []fyne.CanvasObject {
	return chr.objects
}

type itemAndIndex struct {
	item  fyne.CanvasObject
	index int
}

type chatHistoryLayout struct {
	ch       *chatHistory
	children []fyne.CanvasObject
	visible  []itemAndIndex

	itemPool          sync.Pool
	slicePool         sync.Pool
	visibleRowHeights []float32
}

func newChatHistoryLayout(ch *chatHistory) fyne.Layout {
	l := &chatHistoryLayout{ch: ch}
	l.slicePool.New = func() any {
		s := make([]itemAndIndex, 0)
		return &s
	}
	ch.offsetUpdated = l.offsetUpdated

	return l
}

func (chl *chatHistoryLayout) calculateVisibleRowHeights(length int, th fyne.Theme) (offY float32, minRow int) {
	rowOffset := float32(0)
	isVisible := false
	chl.visibleRowHeights = chl.visibleRowHeights[:0]

	if chl.ch.scroller.Size().Height <= 0 {
		return
	}

	padding := th.Size(theme.SizeNamePadding)

	for i := 0; i < length; i++ {
		var height float32
		if h, ok := chl.ch.getItemHeight(i); ok {
			height = h
		} else {
			height = chl.ch.calculateAndSetItemHeight(i, chl.ch.Size())
		}

		if rowOffset <= chl.ch.offsetY-height-padding {
			// before scroll
		} else if rowOffset <= chl.ch.offsetY {
			minRow = i
			offY = rowOffset
			isVisible = true
		}
		if rowOffset >= chl.ch.offsetY+chl.ch.scroller.Size().Height {
			break
		}

		rowOffset += height + padding
		if isVisible {
			chl.visibleRowHeights = append(chl.visibleRowHeights, height)
		}
	}
	return
}

func (chl *chatHistoryLayout) Layout([]fyne.CanvasObject, fyne.Size) {
	chl.updateList(true)
}

func (chl *chatHistoryLayout) MinSize([]fyne.CanvasObject) fyne.Size {
	return chl.ch.contentMinSize()
}

func (chl *chatHistoryLayout) getItem() fyne.CanvasObject {
	var item fyne.CanvasObject
	o := chl.itemPool.Get()
	if o != nil {
		item = o.(fyne.CanvasObject)
	}
	if item == nil {
		item = chl.ch.template()
	}
	return item
}

func (chl *chatHistoryLayout) offsetUpdated(pos fyne.Position) {
	if chl.ch.offsetY == pos.Y {
		return
	}
	scrollingUp := pos.Y < chl.ch.offsetY

	chl.ch.offsetY = pos.Y
	chl.updateList(true)

	chl.ch.displayJumpToBottomIfNeeded()

	if pos.Y == chl.ch.contentHeight()-chl.ch.scroller.Size().Height {
		chl.ch.reportScrolledDown(true)
		if chl.ch.totalUnread() > 0 && !chl.ch.disableSeenTracking {
			chl.ch.markAllAsReadCallback()
			chl.ch.unread = 0
			chl.ch.unloadedUnread = 0
			chl.ch.updateUnreadCounter()

			for index, id := range chl.ch.ids {
				item := chl.ch.getItem(index)
				item.markSeen()
				chl.ch.seenTracking[id] = true
			}
		}
	} else {
		chl.ch.reportScrolledDown(false)
	}

	if scrollingUp && chl.ch.threadActive != nil && chl.ch.threadActive() && chl.ch.hasMore && !chl.ch.loadingOlder {
		if len(chl.visible) > 0 && chl.visible[0].index <= chat.DefaultThreadHistoryPageSize {
			chl.ch.requestOlderHistory()
		}
	}
}

func (chl *chatHistoryLayout) setupItem(item fyne.CanvasObject, index int) {
	chl.ch.populateRow(item, index)
	chl.ch.SetItemHeight(index, item.MinSize().Height)
}

func (chl *chatHistoryLayout) updateList(newOnly bool) {
	th := chl.ch.Theme()
	separatorThickness := th.Size(theme.SizeNamePadding)
	width := chl.ch.Size().Width
	length := len(chl.ch.ids)

	// Keep pointer reference for copying slice header when returning to the pool
	// https://blog.mike.norgate.xyz/unlocking-go-slice-performance-navigating-sync-pool-for-enhanced-efficiency-7cb63b0b453e
	wasVisiblePtr := chl.slicePool.Get().(*[]itemAndIndex)
	wasVisible := (*wasVisiblePtr)[:0]
	wasVisible = append(wasVisible, chl.visible...)

	offY, minRow := chl.calculateVisibleRowHeights(length, th)
	if len(chl.visibleRowHeights) == 0 && length > 0 { // we can't show anything until we have some dimensions
		return
	}

	oldVisibleLen := len(chl.visible)
	chl.visible = chl.visible[:0]

	oldChildrenLen := len(chl.children)
	chl.children = chl.children[:0]

	y := offY
	for index, itemHeight := range chl.visibleRowHeights {
		row := index + minRow
		size := fyne.NewSize(width, itemHeight)

		c, ok := chl.searchVisible(wasVisible, row)
		if !ok {
			c = chl.getItem()
			if c == nil {
				continue
			}
			c.Resize(size)
		}

		c.Move(fyne.NewPos(0, y))
		c.Resize(size)

		y += itemHeight + separatorThickness
		chl.visible = append(chl.visible, itemAndIndex{index: row, item: c})
		chl.children = append(chl.children, c)
	}
	chl.nilOldSliceData(chl.children, len(chl.children), oldChildrenLen)
	chl.nilOldVisibleSliceData(chl.visible, len(chl.visible), oldVisibleLen)

	for _, wasVis := range wasVisible {
		if _, ok := chl.searchVisible(chl.visible, wasVis.index); !ok {
			chl.itemPool.Put(wasVis.item)
		}
	}

	c := chl.ch.scroller.Content.(*fyne.Container)
	oldObjLen := len(c.Objects)
	c.Objects = c.Objects[:0]
	c.Objects = append(c.Objects, chl.children...)
	chl.nilOldSliceData(c.Objects, len(c.Objects), oldObjLen)

	// make a local deep copy of chl.visible since rest of this function is unlocked
	// and cannot safely access chl.visible
	visiblePtr := chl.slicePool.Get().(*[]itemAndIndex)
	visible := (*visiblePtr)[:0]
	visible = append(visible, chl.visible...)

	if newOnly {
		for _, vis := range visible {
			if vis.index > len(chl.ch.ids)-1 {
				log.Warn("ignoring attempt to set up chat history item outside of bounds")
				return
			}
			if _, ok := chl.searchVisible(wasVisible, vis.index); !ok {
				chl.setupItem(vis.item, vis.index)
			}

			offset := chl.ch.GetScrollOffset()
			if offset >= chl.ch.offsetFor(vis.index) {
				if chl.ch.threadActive() && chl.ch.windowFocused() {
					chl.ch.seen(vis.index)
				}
			}
		}
	} else {
		for _, vis := range visible {
			if vis.index > len(chl.ch.ids)-1 {
				log.Warn("ignoring attempt to set up chat history item outside of bounds")
				return
			}
			chl.setupItem(vis.item, vis.index)

			offset := chl.ch.GetScrollOffset()
			if offset >= chl.ch.offsetFor(vis.index) {
				if chl.ch.threadActive() && chl.ch.windowFocused() {
					chl.ch.seen(vis.index)
				}
			}
		}

		// a full refresh may change theme, we should drain the pool of unused items instead of refreshing them.
		for chl.itemPool.Get() != nil {
		}
	}

	// nil out all references before returning slices to pool
	for i := 0; i < len(wasVisible); i++ {
		wasVisible[i].item = nil
	}
	for i := 0; i < len(visible); i++ {
		visible[i].item = nil
	}

	*wasVisiblePtr = wasVisible // Copy the stack header over to the heap
	*visiblePtr = visible
	chl.slicePool.Put(wasVisiblePtr)
	chl.slicePool.Put(visiblePtr)
}

// invariant: visible is in ascending order of IDs
func (chl *chatHistoryLayout) searchVisible(visible []itemAndIndex, index int) (fyne.CanvasObject, bool) {
	ln := len(visible)
	idx := sort.Search(ln, func(i int) bool { return visible[i].index >= index })
	if idx < ln && visible[idx].index == index {
		return visible[idx].item, true
	}
	return nil, false
}

func (chl *chatHistoryLayout) nilOldSliceData(objs []fyne.CanvasObject, len, oldLen int) {
	if oldLen > len {
		objs = objs[:oldLen] // gain view into old data
		for i := len; i < oldLen; i++ {
			objs[i] = nil
		}
	}
}

func (chl *chatHistoryLayout) nilOldVisibleSliceData(objs []itemAndIndex, len, oldLen int) {
	if oldLen > len {
		objs = objs[:oldLen] // gain view into old data
		for i := len; i < oldLen; i++ {
			objs[i].item = nil
		}
	}
}
