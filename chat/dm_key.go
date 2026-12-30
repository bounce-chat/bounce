package chat

import (
	"bytes"
	"crypto/rand"
	"errors"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DM keys
//
// Each direct message pair shares a symmetric 32-byte secret used to derive their DM mailbox label, per-copy DEK wrap
// key, and deduplication tag on encrypted devices.  Unlike static-static ECDH, ML-KEM is asymmetric (encapsulate /
// decapsulate), so DM secrets are generated explicitly and ML-KEM-1024-wrapped once for each of the two participants:
//
//   - Contacts added via addUser receive their initial DM secret atomically inside the mutually signed addUser frame.
//   - Users who meet through a shared group (without addUser) establish their first DM secret on demand via a
//     setDMSecret updateDM frame, which can bootstrap asynchronously through a shared group's mailbox.
//   - Whenever either user rotates their user KEM key (for example after revoking a device), they emit a fresh
//     setDMSecret updateDM wrapped to their new KEM public key and the counterparty's KEM public key.  That frame is
//     sealed into the previous DM mailbox on encrypted devices: a revoked device holding the old DM secret still
//     cannot decapsulate either ML-KEM wrap inside the frame, so the DM heals asynchronously.
//
// Every derived DM secret is kept in dm_keys so historical frames on encrypted devices remain readable across
// rotations and concurrent setDMSecret frames.

var dmKeySize = protocolSuite.Symmetric.KeySize()

const dmKeyWrapInfo = "bounce-dm-key-wrap"
const dmKeyDomainSecret = "bounce-dm-key-secret"

var maximumDMSecretPayloadBytes = max(32*1024, protocolSuite.Hash.Size()+2*(len(ID{})+kemCiphertextSize+sealedSymmetricKeySize)+1024)

var errInvalidDMSecretPayload = errors.New("invalid DM secret payload")
var errDMKeyUnavailable = errors.New("DM key not available")

// A key in a DM pair's secret history, persisted so that frames sealed under older secrets remain readable and so
// mailbox derivation does not need to decapsulate ML-KEM wraps on every lookup.
type dmKey struct {
	ID        ID `gorm:"primary_key;"`
	Thread    ID `gorm:"uniqueIndex:idx_dm_keys_thread_epoch,priority:1"`
	Epoch     ID `gorm:"uniqueIndex:idx_dm_keys_thread_epoch,priority:2"`
	Key       []byte
	Timestamp int64
	SavedAt   int64
}

func (dk *dmKey) BeforeCreate(tx *gorm.DB) error {
	if dk.ID == NilID {
		dk.ID = NewID()
	}
	dk.SavedAt = time.Now().Unix()
	return nil
}

type dmKeyWrap struct {
	UserID        ID
	Generation    uint32
	KEMCiphertext []byte
	Ciphertext    []byte
}

type dmSecretPayload struct {
	SecretHash []byte
	Wraps      []dmKeyWrap
}

func dmKeyWrapAdditionalData(thread ID, userID ID) []byte {
	aad := make([]byte, 0, len(dmKeyDomainSecret)+len(thread)+len(userID))
	aad = append(aad, []byte(dmKeyDomainSecret)...)
	aad = append(aad, thread[:]...)
	aad = append(aad, userID[:]...)
	return aad
}

func newDMSecret() ([]byte, []byte) {
	secret := make([]byte, dmKeySize)
	if _, err := rand.Read(secret); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating DM key secret")
	}
	return secret, protocolSuite.Hash.Sum(secret)
}

func dmSecretMatchesHash(secret []byte, hash []byte) bool {
	return bytes.Equal(protocolSuite.Hash.Sum(secret), hash)
}

func validDMSecretPayload(data []byte) (dmSecretPayload, error) {
	if len(data) == 0 || len(data) > maximumDMSecretPayloadBytes {
		return dmSecretPayload{}, errInvalidDMSecretPayload
	}
	var p dmSecretPayload
	if err := unmarshalMsgpack(data, &p); err != nil {
		return dmSecretPayload{}, errInvalidDMSecretPayload
	}
	if len(p.SecretHash) != protocolSuite.Hash.Size() || len(p.Wraps) != 2 {
		return dmSecretPayload{}, errInvalidDMSecretPayload
	}
	if p.Wraps[0].UserID == NilID || p.Wraps[1].UserID == NilID || p.Wraps[0].UserID == p.Wraps[1].UserID {
		return dmSecretPayload{}, errInvalidDMSecretPayload
	}
	for _, w := range p.Wraps {
		if !validWrappedKeyShape(w.Generation, w.KEMCiphertext, w.Ciphertext) {
			return dmSecretPayload{}, errInvalidDMSecretPayload
		}
	}
	return p, nil
}

func dmSecretPayloadMatchesUsers(p dmSecretPayload, a ID, b ID) bool {
	if len(p.Wraps) != 2 || a == NilID || b == NilID || a == b {
		return false
	}
	u0, u1 := p.Wraps[0].UserID, p.Wraps[1].UserID
	return (u0 == a && u1 == b) || (u0 == b && u1 == a)
}

func createDMSecretPayload(thread ID, first user, second user) ([]byte, []byte, error) {
	if first.ID == NilID || second.ID == NilID || first.ID == second.ID {
		return nil, nil, errInvalidDMSecretPayload
	}
	if !validKEMPublicKey(first.KEMGeneration, first.PublicKEMKey) || !validKEMPublicKey(second.KEMGeneration, second.PublicKEMKey) {
		return nil, nil, errInvalidKeyMaterial
	}
	secret, hash := newDMSecret()
	wraps := make([]dmKeyWrap, 0, 2)
	for _, recipient := range []user{first, second} {
		kemCT, ct, err := kemSeal(recipient.KEMGeneration, recipient.PublicKEMKey, secret, dmKeyWrapAdditionalData(thread, recipient.ID), dmKeyWrapInfo)
		if err != nil {
			return nil, nil, err
		}
		wraps = append(wraps, dmKeyWrap{
			UserID:        recipient.ID,
			Generation:    recipient.KEMGeneration,
			KEMCiphertext: kemCT,
			Ciphertext:    ct,
		})
	}
	payload, err := msgpack.Marshal(dmSecretPayload{
		SecretHash: hash,
		Wraps:      wraps,
	})
	if err != nil {
		return nil, nil, err
	}
	return secret, payload, nil
}

func unwrapDMSecretWithKey(p dmSecretPayload, thread ID, userID ID, privateKeyGen uint32, privateKey []byte) ([]byte, bool) {
	var mine *dmKeyWrap
	for i := range p.Wraps {
		if p.Wraps[i].UserID == userID {
			mine = &p.Wraps[i]
			break
		}
	}
	if mine == nil || mine.Generation != privateKeyGen {
		return nil, false
	}
	secret, ok := kemOpen(mine.Generation, privateKey, mine.KEMCiphertext, mine.Ciphertext, dmKeyWrapAdditionalData(thread, userID), dmKeyWrapInfo)
	if !ok || len(secret) != dmKeySize || !dmSecretMatchesHash(secret, p.SecretHash) {
		return nil, false
	}
	return secret, true
}

func (b *Bounce) unwrapDMSecret(data []byte, thread ID) ([]byte, bool) {
	p, err := validDMSecretPayload(data)
	if err != nil {
		return nil, false
	}
	me, ok := b.currentUser()
	if !ok || len(me.PrivateKEMKey) == 0 {
		return nil, false
	}
	if secret, ok := unwrapDMSecretWithKey(p, thread, me.ID, me.KEMGeneration, me.PrivateKEMKey); ok {
		return secret, true
	}
	for _, old := range b.encryptionKeyHistory() {
		if old.generation == me.KEMGeneration && bytes.Equal(old.privateKey, me.PrivateKEMKey) {
			continue
		}
		if secret, ok := unwrapDMSecretWithKey(p, thread, me.ID, old.generation, old.privateKey); ok {
			return secret, true
		}
	}
	return nil, false
}

func (b *Bounce) storeDMKey(thread ID, epoch ID, key []byte, timestamp int64) {
	if thread == NilID || epoch == NilID || len(key) != dmKeySize {
		return
	}
	dk := dmKey{
		Thread:    thread,
		Epoch:     epoch,
		Key:       key,
		Timestamp: timestamp,
	}
	err := b.database.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "thread"}, {Name: "epoch"}},
		DoNothing: true,
	}).Create(&dk).Error
	if err != nil {
		log.WithFields(log.Fields{
			"thread": thread,
			"error":  err.Error(),
		}).Fatal("database error saving DM key")
	}
}

// applyDMKeyPayload unwraps a DM secret payload (from an addUser or setDMSecret updateDM) and stores the key.
func (b *Bounce) applyDMKeyPayload(thread ID, epoch ID, timestamp int64, data []byte) bool {
	if len(data) == 0 {
		return false
	}
	secret, ok := b.unwrapDMSecret(data, thread)
	if !ok {
		return false
	}
	b.storeDMKey(thread, epoch, secret, timestamp)
	b.background(b.refreshMailboxRequests)
	return true
}

func (b *Bounce) dmKeysForThread(thread ID) []dmKey {
	var keys []dmKey
	err := b.database.Where("thread = ?", thread).Order("timestamp desc, epoch desc").Find(&keys).Error
	if err != nil {
		log.WithFields(log.Fields{
			"thread": thread,
			"error":  err.Error(),
		}).Fatal("database error loading DM keys")
	}
	return keys
}

func (b *Bounce) currentDMKey(counterpartyID ID) (dmKey, bool) {
	meID := b.currentUserID()
	if meID == NilID || counterpartyID == NilID || counterpartyID == meID {
		return dmKey{}, false
	}
	var dk dmKey
	err := b.database.Where("thread = ?", xor(meID, counterpartyID)).Order("timestamp desc, epoch desc").Take(&dk).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"counterparty": counterpartyID,
				"error":        err.Error(),
			}).Fatal("database error loading current DM key")
		}
		return dmKey{}, false
	}
	return dk, true
}

// previousDMKey returns the newest DM key for thread established strictly before (timestamp, epoch), so a
// setDMSecret rotation is sealed into its predecessor DM mailbox rather than deadlocking on the new secret it
// introduces or on a later rotation.
func (b *Bounce) previousDMKey(thread ID, timestamp int64, excludeEpoch ID) (dmKey, bool) {
	var dk dmKey
	err := b.database.
		Where("thread = ? AND epoch != ? AND (timestamp < ? OR (timestamp = ? AND epoch < ?))", thread, excludeEpoch, timestamp, timestamp, excludeEpoch).
		Order("timestamp desc, epoch desc").
		Take(&dk).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"thread": thread,
				"error":  err.Error(),
			}).Fatal("database error loading previous DM key")
		}
		return dmKey{}, false
	}
	return dk, true
}

// dmThreadSecrets returns every stored DM mailbox secret for a counterparty, newest first.
func (b *Bounce) dmThreadSecrets(counterpartyID ID) [][]byte {
	meID := b.currentUserID()
	if meID == NilID || counterpartyID == NilID || counterpartyID == meID {
		return nil
	}
	keys := b.dmKeysForThread(xor(meID, counterpartyID))
	secrets := make([][]byte, 0, len(keys))
	for _, k := range keys {
		if len(k.Key) == dmKeySize {
			secrets = append(secrets, k.Key)
		}
	}
	return secrets
}

// ensureDMKey returns the current DM key for counterpartyID, creating and broadcasting an initial setDMSecret
// updateDM if none exists yet and both users have KEM public keys.
func (b *Bounce) ensureDMKey(counterpartyID ID) (dmKey, bool) {
	if dk, ok := b.currentDMKey(counterpartyID); ok {
		return dk, true
	}
	b.locks.dmKey.Lock()
	if dk, ok := b.currentDMKey(counterpartyID); ok {
		b.locks.dmKey.Unlock()
		return dk, true
	}
	ud, dk, err := b.createDMKeyUpdate(counterpartyID)
	b.locks.dmKey.Unlock()
	if err != nil {
		return dmKey{}, false
	}
	b.background(b.refreshMailboxRequests)
	b.broadcast(ud)
	return dk, true
}

// rotateDMKey establishes and broadcasts a fresh DM secret with counterpartyID wrapped under both users' current
// ML-KEM public keys.
func (b *Bounce) rotateDMKey(counterpartyID ID) (dmKey, error) {
	b.locks.dmKey.Lock()
	ud, dk, err := b.createDMKeyUpdate(counterpartyID)
	b.locks.dmKey.Unlock()
	if err != nil {
		return dmKey{}, err
	}
	b.background(b.refreshMailboxRequests)
	b.broadcast(ud)
	return dk, nil
}

func (b *Bounce) createDMKeyUpdate(counterpartyID ID) (*updateDM, dmKey, error) {
	me, ok := b.currentUser()
	if !ok || !validKEMPublicKey(me.KEMGeneration, me.PublicKEMKey) {
		return nil, dmKey{}, errUserNotFound
	}
	if counterpartyID == NilID || counterpartyID == me.ID {
		return nil, dmKey{}, errDMKeyUnavailable
	}
	var counterparty user
	err := b.database.Select("id", "kem_generation", "public_kem_key").First(&counterparty, "id = ?", counterpartyID).Error
	if err != nil {
		return nil, dmKey{}, err
	}
	if !validKEMPublicKey(counterparty.KEMGeneration, counterparty.PublicKEMKey) {
		return nil, dmKey{}, errDMKeyUnavailable
	}

	thread := xor(me.ID, counterparty.ID)
	secret, payload, err := createDMSecretPayload(thread, me, counterparty)
	if err != nil {
		return nil, dmKey{}, err
	}

	timestamp := b.nowUnix()
	if latest, hasLatest := b.currentDMKey(counterparty.ID); hasLatest && latest.Timestamp >= timestamp {
		timestamp = latest.Timestamp + 1
	}

	ud := &updateDM{
		Signer:    b.localDeviceID,
		Nonce:     newNonce(),
		Actor:     me.ID,
		Target:    thread,
		Timestamp: timestamp,
		Type:      updateDMTypeSetDMSecret,
		Data:      payload,
	}
	ud.ID = ud.generateID()
	wirePayload, err := msgpack.Marshal(ud)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling setDMSecret update DM")
	}
	sig := b.signFrame(typeUpdateDM, wirePayload)

	b.locks.updateDM.Lock()
	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(ud).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, ud.ID)
	})
	if err == nil {
		b.pruneUpdateDMHistory(ud)
	}
	b.locks.updateDM.Unlock()
	if err != nil {
		return nil, dmKey{}, err
	}

	dk := dmKey{
		Thread:    thread,
		Epoch:     ud.ID,
		Key:       secret,
		Timestamp: ud.Timestamp,
	}
	b.storeDMKey(thread, ud.ID, secret, ud.Timestamp)
	return ud, dk, nil
}

// rotateAllDMKeys rotates the DM secret for every non-blocked contact we already hold a DM key with, called after
// rolling our user KEM key so a revoked device cannot read future DM traffic via encrypted devices.
func (b *Bounce) rotateAllDMKeys() {
	meID := b.currentUserID()
	if meID == NilID {
		return
	}
	var threads []ID
	err := b.database.Model(&dmKey{}).Distinct("thread").Pluck("thread", &threads).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading DM threads to rotate")
	}
	for _, thread := range threads {
		counterpartyID := xor(meID, thread)
		if counterpartyID == NilID || counterpartyID == meID || b.blockedUser(counterpartyID) {
			continue
		}
		if _, err := b.rotateDMKey(counterpartyID); err != nil {
			log.WithFields(log.Fields{
				"counterparty": counterpartyID,
				"error":        err.Error(),
			}).Warn("could not rotate DM key after user key roll")
		}
	}
}

// syncDMKeysFromUpdates retries unwrapping stored addUser and setDMSecret frames whenever our device gains a new
// user KEM private key (e.g. after receiving a ReplaceKeys frame that arrived after a setDMSecret).
func (b *Bounce) syncDMKeysFromUpdates() {
	var updates []updateDM
	err := b.database.Where("type = ?", updateDMTypeSetDMSecret).Find(&updates).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading setDMSecret updates")
	}
	anyNew := false
	for _, ud := range updates {
		var existing dmKey
		if err := b.database.Select("id").Where("thread = ? AND epoch = ?", ud.Target, ud.ID).Take(&existing).Error; err == nil {
			continue
		}
		if secret, ok := b.unwrapDMSecret(ud.Data, ud.Target); ok {
			b.storeDMKey(ud.Target, ud.ID, secret, ud.Timestamp)
			anyNew = true
		}
	}

	var adds []addUser
	err = b.database.Select("id", "xor", "timestamp", "dm_key_data").Where("length(dm_key_data) > 0").Find(&adds).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading add users for DM key sync")
	}
	for _, au := range adds {
		var existing dmKey
		if err := b.database.Select("id").Where("thread = ? AND epoch = ?", au.Xor, au.ID).Take(&existing).Error; err == nil {
			continue
		}
		if secret, ok := b.unwrapDMSecret(au.DMKeyData, au.Xor); ok {
			b.storeDMKey(au.Xor, au.ID, secret, au.Timestamp)
			anyNew = true
		}
	}
	if anyNew {
		b.background(b.refreshMailboxRequests)
	}
}

// sharedGroupKeysWith returns the current group mailbox secrets for every group we share with counterpartyID (as
// member or invitee), used to bootstrap a first setDMSecret asynchronously between group co-members who never ran
// addUser.
func (b *Bounce) sharedGroupKeysWith(counterpartyID ID) []threadSecret {
	meID := b.currentUserID()
	if meID == NilID || counterpartyID == NilID || counterpartyID == meID {
		return nil
	}
	var groupIDs []ID
	err := b.database.Model(&groupKey{}).Distinct("group_id").Order("group_id").Pluck("group_id", &groupIDs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading groups for DM key bootstrap")
	}
	secrets := []threadSecret{}
	for _, groupID := range groupIDs {
		gs, err := b.currentGroupState(groupID)
		if err != nil {
			continue
		}
		if !(gs.isMember(meID) || gs.isInvited(meID)) || !(gs.isMember(counterpartyID) || gs.isInvited(counterpartyID)) {
			continue
		}
		gk, ok := b.currentGroupKey(groupID)
		if !ok {
			continue
		}
		secrets = append(secrets, threadSecret{secret: gk.Key, group: groupID})
	}
	return secrets
}

// extractAuthenticatedKEMPublicKey inspects the signed updateUser frames carried on a wire user record and returns
// the newest valid supported ReplaceKEMPublicKey signed by one of the user's devices.
func (b *Bounce) extractAuthenticatedKEMPublicKey(u user) (uint32, []byte) {
	if len(u.UserUpdates) == 0 {
		return 0, nil
	}
	userDevices := make(map[ID]device, len(u.Devices))
	for _, d := range u.Devices {
		userDevices[d.ID] = d
	}
	limit := min(len(u.UserUpdates), maximumCarriedUserUpdates)
	var bestTimestamp int64
	var bestID ID
	var bestGen uint32
	var bestKey []byte
	for _, raw := range u.UserUpdates[:limit] {
		var blob signedFrameBlob
		if err := unmarshalMsgpack(raw, &blob); err != nil {
			continue
		}
		algo, ok := signatureAlgorithm(blob.SignatureVersion)
		if !ok {
			continue
		}
		signerID, rawSig, err := algo.Parse(blob.SignatureData)
		if err != nil {
			continue
		}
		dev, ok := userDevices[signerID]
		if !ok || dev.SignatureGeneration != blob.SignatureVersion || !validDeviceSigningPublicKey(dev.SignatureGeneration, dev.PublicSigningKey) {
			continue
		}
		if deviceIDFromSigningKey(dev.SignatureGeneration, dev.PublicSigningKey) != signerID || !algo.Verify(dev.PublicSigningKey, typeUpdateUser, blob.Payload, rawSig) {
			continue
		}
		var uu updateUser
		if err := unmarshalMsgpack(blob.Payload, &uu); err != nil {
			continue
		}
		uu.Signer = signerID
		if uu.Target != u.ID || uu.Type != updateUserTypeReplaceKEMPublicKey || !idMatchesContent(&uu) {
			continue
		}
		kemGen, pubKey, err := parseKEMPublicKeyPayload(uu.Data)
		if err != nil {
			continue
		}
		if bestKey == nil || uu.Timestamp > bestTimestamp || (uu.Timestamp == bestTimestamp && bytes.Compare(uu.ID[:], bestID[:]) > 0) {
			bestTimestamp = uu.Timestamp
			bestID = uu.ID
			bestGen = kemGen
			bestKey = pubKey
		}
	}
	return bestGen, bestKey
}
