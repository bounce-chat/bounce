package chat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maximumListenersPerDevice = 16
	listenerConsentDomain     = "bounce-listener-network-consent:"
)

const maxVerifiedListenerConsentCacheEntries = 65536

var verifiedListenerConsentsMutex sync.RWMutex
var verifiedListenerConsents = map[[32]byte]struct{}{}

func verifyListenerConsentCached(netProvider Network, network, address string, consentHash, sig []byte) bool {
	if len(sig) == 0 {
		return false
	}
	h := newHasher()
	h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(network))))
	h.Write([]byte(network))
	h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(address))))
	h.Write([]byte(address))
	h.Write(consentHash)
	h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(sig))))
	h.Write(sig)
	var key [32]byte
	copy(key[:], h.Sum(nil))

	verifiedListenerConsentsMutex.RLock()
	_, cached := verifiedListenerConsents[key]
	verifiedListenerConsentsMutex.RUnlock()
	if cached {
		return true
	}

	if !netProvider.VerifySignature(address, consentHash, sig) {
		return false
	}

	verifiedListenerConsentsMutex.Lock()
	if len(verifiedListenerConsents) >= maxVerifiedListenerConsentCacheEntries {
		verifiedListenerConsents = make(map[[32]byte]struct{}, maxVerifiedListenerConsentCacheEntries/2)
	}
	verifiedListenerConsents[key] = struct{}{}
	verifiedListenerConsentsMutex.Unlock()
	return true
}

var (
	errInvalidListenerPayload    = errors.New("invalid add listener payload")
	errUnsupportedListenerNet    = errors.New("unsupported listener network")
	errInvalidListenerConsent    = errors.New("invalid network consent signature for listener")
	errDuplicateListenerNetwork  = errors.New("device already has a listener on this network")
	errDeviceHasNoValidListeners = errors.New("device must carry at least one valid listener")
	errTooManyListeners          = errors.New("device carries too many listeners")
	errInvalidNetworkConfig      = errors.New("invalid network configuration")
)

// listener defines a network and address that can be dialed to reach a device.
// Listeners are append-only and unique per (device, network).
type listener struct {
	ID        ID `gorm:"primary_key;" msgpack:"-"`
	DeviceID  ID `gorm:"index;uniqueIndex:idx_listener_device_network" msgpack:"-"`
	Timestamp int64
	Network   string `gorm:"uniqueIndex:idx_listener_device_network"`
	Address   string `gorm:"index"`
}

func (l *listener) BeforeCreate(tx *gorm.DB) error {
	if l.ID == NilID {
		l.ID = NewID()
	}
	if l.DeviceID == NilID || l.Network == "" || l.Address == "" {
		return errInvalidListenerPayload
	}
	return nil
}

// addListenerPayload is msgpacked into updateDevice.Data for updateDeviceTypeAddListener.
// NetworkSignature is produced by the overlay network key consenting to serve as a listener for Target.
// The enclosing updateDevice frame is signed by the device's own ML-DSA-87 key (ud.Signer == ud.Target),
// which proves the device consents to this network address.
type addListenerPayload struct {
	Network          string
	Address          string
	NetworkSignature []byte
}

func listenerNetworkConsentHash(deviceID ID, network, address string, timestamp int64) []byte {
	hasher := newHasher()
	hasher.Write([]byte(listenerConsentDomain))
	hasher.Write(deviceID[:])
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(network))))
	hasher.Write([]byte(network))
	hasher.Write(binary.BigEndian.AppendUint32(nil, uint32(len(address))))
	hasher.Write([]byte(address))
	hasher.Write(binary.BigEndian.AppendUint64(nil, uint64(timestamp)))
	return hasher.Sum(nil)
}

func parseAddListenerPayload(data []byte) (addListenerPayload, error) {
	var p addListenerPayload
	if err := unmarshalMsgpack(data, &p); err != nil {
		return addListenerPayload{}, err
	}
	if p.Network == "" || p.Address == "" || len(p.NetworkSignature) == 0 {
		return addListenerPayload{}, errInvalidListenerPayload
	}
	if p.Network == "tor" && !onionAddressRegex.MatchString(p.Address) {
		return addListenerPayload{}, errInvalidAddress
	}
	if p.Network == "i2p" && !i2pAddressRegex.MatchString(p.Address) {
		return addListenerPayload{}, errInvalidAddress
	}
	return p, nil
}

// validateNetworks verifies that networks is non-empty and every provider is non-nil with a unique non-empty name.
// Slice order determines default dial preference, with networks[0] as the primary network (used for sync strings).
func validateNetworks(networks []Network) ([]Network, error) {
	if len(networks) == 0 {
		return nil, fmt.Errorf("%w: at least one network is required", errInvalidNetworkConfig)
	}

	seen := make(map[string]bool, len(networks))
	nets := make([]Network, 0, len(networks))
	for _, n := range networks {
		if n == nil || n.Name() == "" {
			return nil, fmt.Errorf("%w: network must be non-nil with a non-empty name", errInvalidNetworkConfig)
		}
		if seen[n.Name()] {
			return nil, fmt.Errorf("%w: duplicate network %q", errInvalidNetworkConfig, n.Name())
		}
		seen[n.Name()] = true
		nets = append(nets, n)
	}

	return nets, nil
}

func (b *Bounce) localNetworks() []Network {
	if len(b.networks) > 0 {
		return b.networks
	}
	if b.network != nil {
		return []Network{b.network}
	}
	return nil
}

func (b *Bounce) networkFor(name string) (Network, bool) {
	for _, n := range b.localNetworks() {
		if n != nil && n.Name() == name {
			return n, true
		}
	}
	return nil, false
}

func (b *Bounce) defaultNetworkPreference() []string {
	nets := b.localNetworks()
	prefs := make([]string, 0, len(nets))
	for _, n := range nets {
		prefs = append(prefs, n.Name())
	}
	return prefs
}

type carriedListenerUpdate struct {
	update updateDevice
	sig    *signature
}

// verifyAddListenerUpdate verifies a carried signedFrameBlob updateDeviceTypeAddListener frame against the
// target device's (sigGen, pubKey) and the listener network's signature verification.  It does not require
// the target device to already exist in the database, so it can be used during device admission and pairing.
func (b *Bounce) verifyAddListenerUpdate(targetID ID, sigGen uint32, pubKey []byte, rawPayload []byte) (carriedListenerUpdate, listener, error) {
	if len(rawPayload) == 0 || len(rawPayload) > maximumSmallControlFramePayload {
		return carriedListenerUpdate{}, listener{}, errInvalidListenerPayload
	}
	if targetID == NilID || !validDeviceSigningPublicKey(sigGen, pubKey) || deviceIDFromSigningKey(sigGen, pubKey) != targetID {
		return carriedListenerUpdate{}, listener{}, errInvalidDeviceSigningKey
	}

	var blob signedFrameBlob
	if err := unmarshalMsgpack(rawPayload, &blob); err != nil {
		return carriedListenerUpdate{}, listener{}, err
	}
	if blob.SignatureVersion != sigGen {
		return carriedListenerUpdate{}, listener{}, errInvalidSignature
	}
	algo, ok := signatureAlgorithm(blob.SignatureVersion)
	if !ok {
		return carriedListenerUpdate{}, listener{}, errUnknownSignatureAlgorithm
	}
	signerID, rawSig, err := algo.Parse(blob.SignatureData)
	if err != nil {
		return carriedListenerUpdate{}, listener{}, err
	}
	if signerID != targetID || !algo.Verify(pubKey, typeUpdateDevice, blob.Payload, rawSig) {
		return carriedListenerUpdate{}, listener{}, errInvalidSignature
	}

	var ud updateDevice
	if err := unmarshalMsgpack(blob.Payload, &ud); err != nil {
		return carriedListenerUpdate{}, listener{}, err
	}
	ud.Signer = signerID

	if ud.Type != updateDeviceTypeAddListener || ud.Target != targetID || !idMatchesContent(&ud) {
		return carriedListenerUpdate{}, listener{}, errInvalidListenerPayload
	}

	p, err := parseAddListenerPayload(ud.Data)
	if err != nil {
		return carriedListenerUpdate{}, listener{}, err
	}

	netProvider, ok := b.networkFor(p.Network)
	if !ok {
		return carriedListenerUpdate{}, listener{}, errUnsupportedListenerNet
	}
	consentHash := listenerNetworkConsentHash(targetID, p.Network, p.Address, ud.Timestamp)
	if !verifyListenerConsentCached(netProvider, p.Network, p.Address, consentHash, p.NetworkSignature) {
		return carriedListenerUpdate{}, listener{}, errInvalidListenerConsent
	}

	payloadCopy := make([]byte, len(blob.Payload))
	copy(payloadCopy, blob.Payload)
	sig := &signature{
		FrameID:   ud.ID,
		FrameType: typeUpdateDevice,
		Version:   blob.SignatureVersion,
		DeviceID:  signerID,
		Data:      rawSig,
		Payload:   payloadCopy,
		Verified:  true,
	}

	l := listener{
		ID:        NewID(),
		DeviceID:  targetID,
		Timestamp: ud.Timestamp,
		Network:   p.Network,
		Address:   p.Address,
	}
	return carriedListenerUpdate{update: ud, sig: sig}, l, nil
}

// extractVerifiedCarriedListeners validates the carried addListener updateDevice frames for a device.
// Every carried frame must verify cleanly, networks must be unique per device, and at least one valid
// listener is required.
func (b *Bounce) extractVerifiedCarriedListeners(targetID ID, sigGen uint32, pubKey []byte, carried [][]byte) ([]carriedListenerUpdate, []listener, error) {
	if len(carried) == 0 {
		return nil, nil, errDeviceHasNoValidListeners
	}
	if len(carried) > maximumListenersPerDevice {
		return nil, nil, errTooManyListeners
	}

	seenNetwork := make(map[string]bool, len(carried))
	updates := make([]carriedListenerUpdate, 0, len(carried))
	listeners := make([]listener, 0, len(carried))
	for _, raw := range carried {
		clu, l, err := b.verifyAddListenerUpdate(targetID, sigGen, pubKey, raw)
		if err != nil {
			if errors.Is(err, errUnsupportedListenerNet) {
				continue
			}
			return nil, nil, err
		}
		if seenNetwork[l.Network] {
			return nil, nil, errDuplicateListenerNetwork
		}
		seenNetwork[l.Network] = true
		updates = append(updates, clu)
		listeners = append(listeners, l)
	}
	if len(listeners) == 0 {
		return nil, nil, errDeviceHasNoValidListeners
	}
	return updates, listeners, nil
}

// createLocalAddListenerUpdate constructs and signs an updateDeviceTypeAddListener frame for netProvider
// on this local device.
func (b *Bounce) createLocalAddListenerUpdate(netProvider Network) (updateDevice, *signature, listener) {
	ts := b.nowUnix()
	networkName := netProvider.Name()
	address := netProvider.Address()
	deviceID := b.localDeviceID

	consentSig := netProvider.Sign(listenerNetworkConsentHash(deviceID, networkName, address, ts))
	payloadBytes, err := msgpack.Marshal(addListenerPayload{
		Network:          networkName,
		Address:          address,
		NetworkSignature: consentSig,
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling add listener payload")
	}

	ud := updateDevice{
		Nonce:     newNonce(),
		Target:    deviceID,
		Type:      updateDeviceTypeAddListener,
		Data:      payloadBytes,
		Timestamp: ts,
		Signer:    deviceID,
	}
	ud.ID = ud.generateID()
	wirePayload, err := msgpack.Marshal(&ud)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling local add listener update device")
	}
	sig := b.signFrame(typeUpdateDevice, wirePayload)

	l := listener{
		ID:        NewID(),
		DeviceID:  deviceID,
		Timestamp: ts,
		Network:   networkName,
		Address:   address,
	}
	return ud, sig, l
}

// ensureLocalListeners ensures this install has a signed updateDeviceTypeAddListener and listener row for
// every local network provider.  If a new network is added after a profile already exists, the new update
// is broadcast to peers.
func (b *Bounce) ensureLocalListeners() {
	deviceID := b.localDeviceID
	for _, netProvider := range b.localNetworks() {
		var existing listener
		err := b.database.Where("device_id = ? AND network = ?", deviceID, netProvider.Name()).First(&existing).Error
		if err == nil {
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"network": netProvider.Name(),
				"error":   err.Error(),
			}).Fatal("database error checking local listener")
		}

		ud, sig, l := b.createLocalAddListenerUpdate(netProvider)
		hasProfile := false
		if !b.encrypted {
			if cu, ok := b.currentUser(); ok {
				ud.Author = cu.ID
				hasProfile = true
			}
		}
		err = b.database.Transaction(func(tx *gorm.DB) error {
			res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&ud)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected > 0 {
				if err := saveSignature(tx, sig, ud.ID); err != nil {
					return err
				}
			}
			return tx.Create(&l).Error
		})
		if err != nil {
			log.WithFields(log.Fields{
				"network": netProvider.Name(),
				"error":   err.Error(),
			}).Fatal("database error saving local listener")
		}

		if hasProfile {
			b.broadcast(&ud)
		}
	}
}

func (b *Bounce) carriedAddListenersFor(deviceID ID) [][]byte {
	var updates []updateDevice
	err := b.database.
		Where("target = ? AND type = ?", deviceID, updateDeviceTypeAddListener).
		Order("timestamp asc, id asc").
		Find(&updates).Error
	if err != nil {
		log.WithFields(log.Fields{
			"device_id": deviceID,
			"error":     err.Error(),
		}).Fatal("database error loading add listener updates for device")
	}
	if len(updates) == 0 {
		return nil
	}

	seenNetwork := make(map[string]bool, len(updates))
	attached := make([][]byte, 0, len(updates))
	for i := range updates {
		p, err := parseAddListenerPayload(updates[i].Data)
		if err != nil || seenNetwork[p.Network] {
			continue
		}
		sig, ok := b.loadSignature(updates[i].ID, typeUpdateDevice)
		if !ok {
			continue
		}
		seenNetwork[p.Network] = true
		attached = append(attached, marshalSignedFrameBlob(sig))
		if len(attached) >= maximumListenersPerDevice {
			break
		}
	}
	return attached
}

func (b *Bounce) attachDeviceListeners(d *device) {
	if d == nil || d.ID == NilID {
		return
	}
	d.CarriedAddListeners = b.carriedAddListenersFor(d.ID)
}

func (b *Bounce) attachUserDeviceListeners(u *user) {
	if u == nil || len(u.Devices) == 0 {
		return
	}
	ids := make([]ID, 0, len(u.Devices))
	for _, dev := range u.Devices {
		ids = append(ids, dev.ID)
	}

	var updates []updateDevice
	err := b.database.
		Where("target IN ? AND type = ?", ids, updateDeviceTypeAddListener).
		Order("timestamp asc, id asc").
		Find(&updates).Error
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": u.ID,
			"error":   err.Error(),
		}).Fatal("database error loading add listener updates for user devices")
	}

	byTarget := make(map[ID][][]byte, len(ids))
	seenByTarget := make(map[ID]map[string]bool, len(ids))
	for i := range updates {
		ud := updates[i]
		p, err := parseAddListenerPayload(ud.Data)
		if err != nil {
			continue
		}
		seen := seenByTarget[ud.Target]
		if seen == nil {
			seen = make(map[string]bool)
			seenByTarget[ud.Target] = seen
		}
		if seen[p.Network] || len(byTarget[ud.Target]) >= maximumListenersPerDevice {
			continue
		}
		sig, ok := b.loadSignature(ud.ID, typeUpdateDevice)
		if !ok {
			continue
		}
		seen[p.Network] = true
		byTarget[ud.Target] = append(byTarget[ud.Target], marshalSignedFrameBlob(sig))
	}

	for i := range u.Devices {
		u.Devices[i].CarriedAddListeners = byTarget[u.Devices[i].ID]
	}
}

func (b *Bounce) persistCarriedListeners(tx *gorm.DB, updates []carriedListenerUpdate, listeners []listener) error {
	for i := range updates {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&updates[i].update)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			if err := saveSignature(tx, updates[i].sig, updates[i].update.ID); err != nil {
				return err
			}
		}
	}
	for i := range listeners {
		var existing listener
		err := tx.Where("device_id = ? AND network = ?", listeners[i].DeviceID, listeners[i].Network).First(&existing).Error
		if err == nil {
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := tx.Create(&listeners[i]).Error; err != nil {
			return err
		}
	}
	return nil
}

// applyCarriedListenersForDevice applies any newly carried addListener updates for an existing device
// through handleUpdateDevice so peers learn newly added networks even when arriving bundled on a device frame.
func (b *Bounce) applyCarriedListenersForDevice(peer ID, dev device) {
	if len(dev.CarriedAddListeners) == 0 {
		return
	}
	limit := len(dev.CarriedAddListeners)
	if limit > maximumListenersPerDevice {
		limit = maximumListenersPerDevice
	}
	fromPeer := peer != NilID && peer != b.localDeviceID
	for _, raw := range dev.CarriedAddListeners[:limit] {
		sig, err := b.parseSignedFrameBlob(typeUpdateDevice, raw)
		if err != nil || !sig.Verified {
			continue
		}
		br, firstTimeSeeing := b.handleUpdateDevice(peer, sig.Payload, sig, false)
		if br == nil {
			continue
		}
		if fromPeer {
			go b.sendAck(peer, typeUpdateDevice, br.getID())
			b.markDeliveredTo(br, peer)
		}
		if firstTimeSeeing {
			b.broadcast(br)
		}
	}
}

func (b *Bounce) deviceListeners(deviceID ID) []listener {
	var listeners []listener
	err := b.database.Where("device_id = ?", deviceID).Order("timestamp asc, network asc").Find(&listeners).Error
	if err != nil {
		log.WithFields(log.Fields{
			"device_id": deviceID,
			"error":     err.Error(),
		}).Fatal("database error loading listeners for device")
	}
	return listeners
}

// sortListenersByPreference filters listeners to networks present in preference and returns them sorted
// in preference order.
func sortListenersByPreference(listeners []listener, preference []string) []listener {
	rank := make(map[string]int, len(preference))
	for i, netName := range preference {
		if _, exists := rank[netName]; !exists {
			rank[netName] = i
		}
	}

	matched := make([]listener, 0, len(listeners))
	for _, l := range listeners {
		if _, ok := rank[l.Network]; ok {
			matched = append(matched, l)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		ri, rj := rank[matched[i].Network], rank[matched[j].Network]
		if ri != rj {
			return ri < rj
		}
		if matched[i].Timestamp != matched[j].Timestamp {
			return matched[i].Timestamp < matched[j].Timestamp
		}
		return matched[i].Address < matched[j].Address
	})
	return matched
}

func listenersToUI(listeners []listener) []Listener {
	out := make([]Listener, 0, len(listeners))
	for _, l := range listeners {
		out = append(out, Listener{
			Network:   l.Network,
			Address:   l.Address,
			Timestamp: l.Timestamp,
		})
	}
	return out
}
