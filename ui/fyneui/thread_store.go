package fyneui

import (
	"sort"
	"strings"
	"sync"

	"github.com/bounce-chat/bounce/chat"
)

type threadStore struct {
	sync.Mutex
	threads map[chat.ID]thread             // thread ID to thread
	items   map[chat.ID]map[chat.ID]thread // thread item ID to thread ID -> thread
	ngrams  map[string][]thread
}

func newThreadStore() *threadStore {
	return &threadStore{
		threads: map[chat.ID]thread{},
		items:   map[chat.ID]map[chat.ID]thread{},
		ngrams:  make(map[string][]thread),
	}
}

func (ts *threadStore) add(id chat.ID, t thread) {
	ts.Lock()
	defer ts.Unlock()

	ts.threads[id] = t

	seenGrams := make(map[string]struct{})
	addTerms := func(s string) {
		if s == "" {
			return
		}
		for _, gram := range makeNgrams(strings.ToLower(s)) {
			if _, ok := seenGrams[gram]; ok {
				continue
			}
			seenGrams[gram] = struct{}{}
			ts.ngrams[gram] = append(ts.ngrams[gram], t)
		}
	}
	addTerms(t.getName())
	if dm, ok := t.(*directMessage); ok && dm.user != nil {
		addTerms(dm.user.name)
		addTerms(dm.user.alias)
	}
}

func (ts *threadStore) get(id chat.ID) (thread, bool) {
	ts.Lock()
	defer ts.Unlock()

	t, ok := ts.threads[id]
	return t, ok
}

func (ts *threadStore) remove(id chat.ID) {
	ts.Lock()
	defer ts.Unlock()

	// Prune the items map of entries pointing to this thread
	for itemID, owners := range ts.items {
		delete(owners, id)
		if len(owners) == 0 {
			delete(ts.items, itemID)
		}
	}

	if g, ok := ts.threads[id].(*group); ok {
		g.users.release()
		g.pendingUsers.release()
	}
	delete(ts.threads, id)

	prunedNgrams := map[string][]thread{}
	for gram, threads := range ts.ngrams {
		threadsWithoutThisThread := []thread{}
		for _, t := range threads {
			if t.getID() != id {
				threadsWithoutThisThread = append(threadsWithoutThisThread, t)
			}
		}
		prunedNgrams[gram] = threadsWithoutThisThread
	}
	ts.ngrams = prunedNgrams
}

func (ts *threadStore) associate(t thread, itemID chat.ID) {
	ts.Lock()
	defer ts.Unlock()

	owners, ok := ts.items[itemID]
	if !ok {
		owners = make(map[chat.ID]thread)
		ts.items[itemID] = owners
	}
	owners[t.getID()] = t
}

func (ts *threadStore) bulkAssociate(t thread, items []chat.ID) {
	ts.Lock()
	defer ts.Unlock()

	for _, itemID := range items {
		owners, ok := ts.items[itemID]
		if !ok {
			owners = make(map[chat.ID]thread)
			ts.items[itemID] = owners
		}
		owners[t.getID()] = t
	}
}

func (ts *threadStore) associatedItems(threadID chat.ID) []chat.ID {
	ts.Lock()
	defer ts.Unlock()

	items := []chat.ID{}
	for itemID, owners := range ts.items {
		if _, ok := owners[threadID]; ok {
			items = append(items, itemID)
		}
	}
	return items
}

func (ts *threadStore) withItem(id chat.ID) (thread, bool) {
	ts.Lock()
	defer ts.Unlock()

	owners, ok := ts.items[id]
	if !ok || len(owners) == 0 {
		return nil, false
	}
	for _, t := range owners {
		return t, true
	}
	return nil, false
}

func (ts *threadStore) withItems(id chat.ID) []thread {
	ts.Lock()
	defer ts.Unlock()

	owners, ok := ts.items[id]
	if !ok || len(owners) == 0 {
		return nil
	}
	out := make([]thread, 0, len(owners))
	for _, t := range owners {
		out = append(out, t)
	}
	return out
}

func (ts *threadStore) removeItem(id chat.ID) {
	ts.Lock()
	defer ts.Unlock()

	delete(ts.items, id)
}

func (ts *threadStore) groupsContainingUser(id chat.ID) []*group {
	ts.Lock()
	defer ts.Unlock()

	var out []*group
	for _, t := range ts.threads {
		if g, ok := t.(*group); ok && g.users.contains(id) {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		li := strings.ToLower(out[i].name)
		lj := strings.ToLower(out[j].name)
		if li != lj {
			return li < lj
		}
		return out[i].id.String() < out[j].id.String()
	})
	return out
}

func (ts *threadStore) getGroup(id chat.ID) (*group, bool) {
	ts.Lock()
	defer ts.Unlock()

	t, ok := ts.threads[id]
	if !ok {
		return nil, false
	}

	g, ok := t.(*group)
	if !ok {
		return nil, false
	}

	return g, true
}

func (ts *threadStore) getDM(id chat.ID) (*directMessage, bool) {
	ts.Lock()
	defer ts.Unlock()

	t, ok := ts.threads[id]
	if !ok {
		return nil, false
	}

	dm, ok := t.(*directMessage)
	if !ok {
		return nil, false
	}

	return dm, true
}

func (ts *threadStore) rangeFunc(f func(t thread)) {
	threads := []thread{}
	ts.Lock()
	for _, t := range ts.threads {
		threads = append(threads, t)
	}
	ts.Unlock()

	for _, t := range threads {
		f(t)
	}
}

func (ts *threadStore) sorted() []thread {
	threads := sortableThreads{}
	ts.Lock()
	for _, t := range ts.threads {
		threads = append(threads, t)
	}
	ts.Unlock()

	sort.Sort(threads)
	return threads
}

func (ts *threadStore) groupsWithUser(id chat.ID) int {
	ts.Lock()
	defer ts.Unlock()

	count := 0
	for _, t := range ts.threads {
		g, ok := t.(*group)
		if ok {
			if g.users.contains(id) {
				count += 1
			}
		}
	}

	return count
}

func (ts *threadStore) search(str string) []thread {
	if str == "" {
		return ts.sorted()
	}

	ts.Lock()
	defer ts.Unlock()
	results, ok := ts.ngrams[strings.ToLower(str)]
	if !ok {
		return []thread{}
	}

	threads := sortableThreads{}
	for _, r := range results {
		threads = append(threads, r)
	}
	sort.Sort(threads)
	return threads
}
