package fyneui

import (
	"sort"
	"sync"

	"github.com/bounce-chat/bounce/chat"
	log "github.com/sirupsen/logrus"
)

type deviceStore struct {
	sync.Mutex
	devices map[chat.ID]*chat.Device
	ordered []*chat.Device
	local   *chat.Device
}

func newDeviceStore() *deviceStore {
	return &deviceStore{
		devices: make(map[chat.ID]*chat.Device),
		ordered: []*chat.Device{},
	}
}

func (ds *deviceStore) add(d *chat.Device) {
	ds.Lock()
	defer ds.Unlock()

	_, exists := ds.devices[d.ID]
	if exists {
		return
	}

	ds.devices[d.ID] = d

	smaller := 0
	for _, existingDevice := range ds.ordered {
		if existingDevice.CreatedAt < d.CreatedAt {
			smaller++
		}
	}
	smallerDevices := ds.ordered[:smaller]
	largerDevices := ds.ordered[smaller:]
	ds.ordered = append(smallerDevices, append([]*chat.Device{d}, largerDevices...)...)

	if d.Local {
		ds.local = d
	}
}

func (ds *deviceStore) isLocal(id chat.ID) bool {
	ds.Lock()
	defer ds.Unlock()

	return ds.local != nil && ds.local.ID == id
}

func (ds *deviceStore) remove(id chat.ID) {
	ds.Lock()
	defer ds.Unlock()

	delete(ds.devices, id)
	newList := []*chat.Device{}
	for _, d := range ds.ordered {
		if d.ID != id {
			newList = append(newList, d)
		}
	}
	ds.ordered = newList
}

func (ds *deviceStore) all() []*chat.Device {
	ds.Lock()
	defer ds.Unlock()

	var local []*chat.Device
	var online []*chat.Device
	var offline []*chat.Device

	for _, dev := range ds.ordered {
		switch {
		case dev.Local:
			local = append(local, dev)
		case dev.Online:
			online = append(online, dev)
		default:
			offline = append(offline, dev)
		}
	}

	sort.SliceStable(online, func(i, j int) bool {
		if online[i].LastSeen != online[j].LastSeen {
			return online[i].LastSeen > online[j].LastSeen
		}
		return online[i].CreatedAt > online[j].CreatedAt
	})
	sort.SliceStable(offline, func(i, j int) bool {
		if offline[i].LastSeen != offline[j].LastSeen {
			return offline[i].LastSeen > offline[j].LastSeen
		}
		return offline[i].CreatedAt > offline[j].CreatedAt
	})

	liveOrder := make([]*chat.Device, 0, len(ds.ordered))
	liveOrder = append(liveOrder, local...)
	liveOrder = append(liveOrder, online...)
	liveOrder = append(liveOrder, offline...)
	return liveOrder
}

func (ds *deviceStore) online(id chat.ID) {
	ds.Lock()
	defer ds.Unlock()

	d, ok := ds.devices[id]
	if !ok {
		log.WithFields(log.Fields{
			"id": id,
		}).Warn("device not found in device store while setting online")
		return
	}

	d.Online = true
}

func (ds *deviceStore) offline(id chat.ID) {
	ds.Lock()
	defer ds.Unlock()

	d, ok := ds.devices[id]
	if !ok {
		log.WithFields(log.Fields{
			"id": id,
		}).Warn("device not found in device store while setting offline")
		return
	}

	d.Online = false
}

func (ds *deviceStore) rename(id chat.ID, name string) {
	ds.Lock()
	defer ds.Unlock()

	d, ok := ds.devices[id]
	if !ok {
		log.WithFields(log.Fields{
			"id": id,
		}).Warn("device not found in device store while setting name")
		return
	}

	d.Name = name
}

func (ds *deviceStore) updateLastSeen(id chat.ID, timestamp int64) {
	ds.Lock()
	defer ds.Unlock()

	d, ok := ds.devices[id]
	if !ok {
		log.WithFields(log.Fields{
			"id": id,
		}).Warn("device not found in device store while setting last seen time")
		return
	}

	d.LastSeen = timestamp
}

func (ds *deviceStore) addListener(id chat.ID, l chat.Listener) {
	ds.Lock()
	defer ds.Unlock()

	d, ok := ds.devices[id]
	if !ok {
		return
	}
	for _, existing := range d.Listeners {
		if existing.Network == l.Network {
			return
		}
	}
	d.Listeners = append(d.Listeners, l)
}
