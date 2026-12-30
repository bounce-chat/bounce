package chat

import (
	"bytes"
	"crypto/rand"
	"errors"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/encryption"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Group keys
//
// Every group has a chain of symmetric keys that its members share and that nobody else, including the encrypted
// devices that store the group's frames, can derive.  The chain is a ratchet: the group creation establishes the
// first key from a random secret, and every frame that shrinks the membership (an admin removing a user or revoking
// an invite) or that explicitly rotates the key carries a fresh random secret, wrapped once for every remaining
// member and invitee under their user ML-KEM public key.  The next key is derived from the previous key and that secret, so
// a removed user, who received the frame (that is how they learn they were removed) but has no wrap in it, is
// missing a link they can never recover, no matter how many later secrets they can unwrap.
//
// Chaining is what makes this safe under eventual consistency.  If two admins remove two users concurrently, each
// wraps for their own view of the membership, so each removed user may be able to unwrap the other admin's secret;
// but whichever order consensus settles on, every removed user is missing at least one link.  The chain is a pure
// function of the canonical stack, so it is recomputed from the stack whenever consensus is written, and rollbacks
// are handled for free.  Members keep every key they have ever derived so that frames sealed under old keys stay
// readable.
//
// A user who leaves on their own cannot be trusted to rotate for the others, so a self removal, a rejected invite,
// or a block marks the chain stale; any member rotates it before the next time they need to use it.  Two members
// may do that concurrently, which is fine: both secrets end up in the chain, and a frame sealed under one member's
// intermediate key is still readable because every member can reconstruct the few intermediate states (see
// groupThreadSecrets in mailbox.go).
//
// Each frame that carries a secret also carries its hash, so a member whose unwrapped secret does not match knows
// the author gave different members different secrets, rather than silently ending up in a forked group.

var groupKeySize = protocolSuite.Symmetric.KeySize()

const groupKeyInitialInfo = "bounce-group-key-initial"
const groupKeyRatchetInfo = "bounce-group-key-ratchet"
const groupKeyWrapInfo = "bounce-group-key-wrap"

// Domains for the additional data that binds each wrap to its purpose, group/creation context, and recipient
const groupKeyDomainInitialSecret = "bounce-group-key-initial-secret"
const groupKeyDomainSecret = "bounce-group-key-secret"
const groupKeyDomainChain = "bounce-group-key-chain"
const groupKeyDomainResponse = "bounce-group-key-response"

var errGroupKeyUnavailable = errors.New("group key not available")

// A wrap of key material for one user.  The material is encrypted under a fresh KEM encapsulation to the
// user's long term KEM public key under Generation, so all of a user's devices can open it and nobody else can.
type groupKeyWrap struct {
	UserID        ID
	Generation    uint32
	KEMCiphertext []byte
	Ciphertext    []byte
}

// A key in a group's chain, persisted so that frames sealed under older keys remain readable and so that the chain
// does not have to be re-derived from scratch on every consensus write.  Epoch is the ID of the frame that
// established the key, or the group ID for the initial key.  Secret is the secret that produced this key from the
// previous one, kept so that non canonical intermediate keys (from concurrent rotations) can be reconstructed.
type groupKey struct {
	ID      ID `gorm:"primary_key;"`
	GroupID ID `gorm:"uniqueIndex:idx_group_keys_group_epoch,priority:1"`
	Epoch   ID `gorm:"uniqueIndex:idx_group_keys_group_epoch,priority:2"`
	Index   int
	Key     []byte
	Secret  []byte
	SavedAt int64
}

func (gk *groupKey) BeforeCreate(tx *gorm.DB) error {
	if gk.ID == NilID {
		gk.ID = NewID()
	}
	gk.SavedAt = time.Now().Unix()
	return nil
}

// Key material arrives from other users and is stored as it came, so it is bounded and checked for shape before it
// is stored: a commitment is 32 bytes or absent, each wrap carries an ML-KEM-1024 ciphertext and encrypted payload,
// and the whole of it fits within maximumGroupKeyMaterialBytes.
const maximumGroupKeyMaterialBytes = 8 * 1024 * 1024

var errInvalidGroupKeyMaterial = errors.New("invalid group key material")

func validGroupKeyMaterial(wraps []groupKeyWrap, secretHash []byte) error {
	if len(secretHash) != 0 && len(secretHash) != protocolSuite.Hash.Size() {
		return errInvalidGroupKeyMaterial
	}
	if len(secretHash) > 0 && len(wraps) == 0 {
		return errInvalidGroupKeyMaterial
	}
	total := 0
	for _, wrap := range wraps {
		if wrap.UserID == NilID || wrap.Generation == 0 || len(wrap.KEMCiphertext) == 0 || len(wrap.Ciphertext) == 0 {
			return errInvalidGroupKeyMaterial
		}
		if scheme, ok := encryption.EncapsulationScheme(wrap.Generation); ok {
			if len(wrap.KEMCiphertext) != scheme.KEM.CiphertextSize() {
				return errInvalidGroupKeyMaterial
			}
		} else if len(wrap.KEMCiphertext) > maximumUnknownKEMCiphertextBytes {
			return errInvalidGroupKeyMaterial
		}
		total += len(wrap.UserID) + 4 + len(wrap.KEMCiphertext) + len(wrap.Ciphertext)
		if total > maximumGroupKeyMaterialBytes {
			return errInvalidGroupKeyMaterial
		}
	}
	return nil
}

// carriesNoGroupKeyMaterial reports whether an update is free of key material, as every update must be that
// neither shrinks the membership, rotates the key, nor invites
func (ug *updateGroup) carriesNoGroupKeyMaterial() bool {
	return len(ug.KeyWraps) == 0 && len(ug.KeySecretHash) == 0 && ug.KeyBaseEpoch == NilID
}

// hashGroupKeyMaterial adds the key material a group creation or update carries to its content ID, in a fixed order
// with the number of wraps in front, so that the frame's ID names exactly one set of wraps and one commitment.
func hashGroupKeyMaterial(hasher *contentHasher, wraps []groupKeyWrap, secretHash []byte) *contentHasher {
	hasher.bytes(secretHash).int64(int64(len(wraps)))
	for _, wrap := range wraps {
		hasher.id(wrap.UserID).uint32(wrap.Generation).bytes(wrap.KEMCiphertext).bytes(wrap.Ciphertext)
	}
	return hasher
}

// What a member hands to a new member (in an invite) or to a member who is missing keys (in a key response)
type groupKeyExport struct {
	Epoch ID
	Index int
	Key   []byte
}

type groupKeyChainExport struct {
	Keys []groupKeyExport
}

func initialGroupKey(secret []byte) []byte {
	key, err := protocolSuite.KDF.Derive(secret, nil, groupKeyInitialInfo, groupKeySize)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error deriving initial group key")
	}
	return key
}

func ratchetGroupKey(previous []byte, secret []byte) []byte {
	key, err := protocolSuite.KDF.Derive(previous, secret, groupKeyRatchetInfo, groupKeySize)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error ratcheting group key")
	}
	return key
}

// newGroupKeySecret returns a fresh secret and its commitment hash
func newGroupKeySecret() ([]byte, []byte) {
	secret := make([]byte, groupKeySize)
	_, err := rand.Read(secret)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating group key secret")
	}
	return secret, protocolSuite.Hash.Sum(secret)
}

func groupKeySecretMatchesHash(secret []byte, hash []byte) bool {
	return bytes.Equal(protocolSuite.Hash.Sum(secret), hash)
}

// carriesGroupKeySecret reports whether this update carries a key rotation that members can ratchet on
func (ug *updateGroup) carriesGroupKeySecret() bool {
	return len(ug.KeySecretHash) == protocolSuite.Hash.Size() && len(ug.KeyWraps) > 0
}

func groupKeyWrapAdditionalData(domain string, contextID, userID ID) []byte {
	aad := make([]byte, 0, len(domain)+len(contextID)+len(userID))
	aad = append(aad, []byte(domain)...)
	aad = append(aad, contextID[:]...)
	aad = append(aad, userID[:]...)
	return aad
}

// wrapGroupKeyMaterial encrypts the same plaintext once for each recipient under a fresh KEM encapsulation
// to that recipient's user KEM public key using that recipient's KEMGeneration.  Recipients without a valid
// supported KEM public key are skipped.
func wrapGroupKeyMaterial(plaintext []byte, domain string, contextID ID, recipients []user) ([]groupKeyWrap, error) {
	wraps := []groupKeyWrap{}
	for _, recipient := range recipients {
		if !validKEMPublicKey(recipient.KEMGeneration, recipient.PublicKEMKey) {
			log.WithFields(log.Fields{
				"user_id": recipient.ID,
			}).Warn("cannot wrap group key material for user without a supported KEM key")
			continue
		}
		kemCT, ct, err := kemSeal(recipient.KEMGeneration, recipient.PublicKEMKey, plaintext, groupKeyWrapAdditionalData(domain, contextID, recipient.ID), groupKeyWrapInfo)
		if err != nil {
			log.WithFields(log.Fields{
				"user_id": recipient.ID,
				"error":   err.Error(),
			}).Warn("cannot wrap group key material for user with invalid KEM key")
			continue
		}
		wraps = append(wraps, groupKeyWrap{
			UserID:        recipient.ID,
			Generation:    recipient.KEMGeneration,
			KEMCiphertext: kemCT,
			Ciphertext:    ct,
		})
	}

	return wraps, nil
}

// unwrapGroupKeyMaterial finds and opens the wrap addressed to the given user, using the given user private KEM key
func unwrapGroupKeyMaterial(wraps []groupKeyWrap, domain string, contextID, userID ID, privateKeyGen uint32, privateKey []byte) ([]byte, bool) {
	var mine *groupKeyWrap
	for i := range wraps {
		if wraps[i].UserID == userID {
			mine = &wraps[i]
			break
		}
	}
	if mine == nil || mine.Generation != privateKeyGen {
		return nil, false
	}

	return kemOpen(mine.Generation, privateKey, mine.KEMCiphertext, mine.Ciphertext, groupKeyWrapAdditionalData(domain, contextID, userID), groupKeyWrapInfo)
}

// unwrapGroupKeyMaterial tries our current user KEM key first and falls back to any previous keys in
// encryptionKeyHistory, so group creations, invites, rotations and key responses wrapped before a user key rotation
// still open.
func (b *Bounce) unwrapGroupKeyMaterial(wraps []groupKeyWrap, domain string, contextID, userID ID, currentGen uint32, currentPrivateKey []byte) ([]byte, bool) {
	if plaintext, ok := unwrapGroupKeyMaterial(wraps, domain, contextID, userID, currentGen, currentPrivateKey); ok {
		return plaintext, true
	}
	for _, old := range b.encryptionKeyHistory() {
		if old.generation == currentGen && bytes.Equal(old.privateKey, currentPrivateKey) {
			continue
		}
		if plaintext, ok := unwrapGroupKeyMaterial(wraps, domain, contextID, userID, old.generation, old.privateKey); ok {
			return plaintext, true
		}
	}
	return nil, false
}

// groupKeyRecipients returns the users who should be able to derive the group's next key: the members and invitees
// of the given state, minus the user being removed
func (b *Bounce) groupKeyRecipients(gs groupState, exclude ID) []user {
	ids := []ID{}
	for _, userID := range gs.users {
		if userID != exclude {
			ids = append(ids, userID)
		}
	}
	for _, userID := range gs.invites {
		if userID != exclude {
			ids = append(ids, userID)
		}
	}
	if len(ids) == 0 {
		return []user{}
	}

	var users []user
	err := b.database.Select("id", "kem_generation", "public_kem_key").Where("id IN ?", ids).Find(&users).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up group key recipients")
	}
	return users
}

// attachInitialGroupKey establishes a new group's first key: a fresh secret wrapped for the creator, who is the
// only member at creation.  All of the creator's devices share the user KEM key, so they can all open it.  Must be
// called before the creation is signed.
func (b *Bounce) attachInitialGroupKey(gc *groupCreation, creator user) error {
	secret, hash := newGroupKeySecret()
	wraps, err := wrapGroupKeyMaterial(secret, groupKeyDomainInitialSecret, hashID(gc.Nonce[:]), []user{creator})
	if err != nil {
		return err
	}
	gc.KeyWraps = wraps
	gc.KeySecretHash = hash
	return nil
}

// canUnwrapGroupKeySecret reports whether our own user can unwrap ug's key secret and verify its commitment hash.
func (b *Bounce) canUnwrapGroupKeySecret(ug updateGroup) bool {
	if !ug.carriesGroupKeySecret() {
		return false
	}
	me, ok := b.currentUser()
	if !ok || len(me.PrivateKEMKey) == 0 {
		return false
	}
	secret, ok := b.unwrapGroupKeyMaterial(ug.KeyWraps, groupKeyDomainSecret, ug.Target, me.ID, me.KEMGeneration, me.PrivateKEMKey)
	if !ok {
		return false
	}
	return groupKeySecretMatchesHash(secret, ug.KeySecretHash)
}

// latestHeldCanonicalGroupKey returns the newest key we hold on the group's canonical epoch chain whose stored
// index still matches its position in consensus (excluding keys invalidated by a backdated epoch inserted ahead).
func (b *Bounce) latestHeldCanonicalGroupKey(groupID ID, gs groupState) (groupKey, bool) {
	for i := len(gs.keyEpochs) - 1; i >= 0; i-- {
		if gk, ok := b.groupKeyForEpoch(groupID, gs.keyEpochs[i]); ok && gk.Index == i+1 {
			return gk, true
		}
	}
	if gk, ok := b.groupKeyForEpoch(groupID, groupID); ok && gk.Index == 0 {
		return gk, true
	}
	return groupKey{}, false
}

// attachGroupKeySecret puts a fresh key rotation on an update that shrinks the membership or explicitly rotates,
// wrapped for everyone who should still be able to follow the chain.  If we do not hold the current head epoch
// (for example after an un-unwrappable poisoned rotation), anchor the new key to the newest canonical epoch we
// hold so all honest members deterministically recover the ratchet.
func (b *Bounce) attachGroupKeySecret(ug *updateGroup, gs groupState, exclude ID) error {
	secret, hash := newGroupKeySecret()
	recipients := b.groupKeyRecipients(gs, exclude)
	wraps, err := wrapGroupKeyMaterial(secret, groupKeyDomainSecret, ug.Target, recipients)
	if err != nil {
		return err
	}
	ug.KeyWraps = wraps
	ug.KeySecretHash = hash
	ug.KeyBaseEpoch = NilID
	if len(gs.keyEpochs) > 0 {
		if gk, ok := b.groupKeyForEpoch(ug.Target, gs.keyEpochs[len(gs.keyEpochs)-1]); !ok || gk.Index != len(gs.keyEpochs) {
			if base, hasBase := b.latestHeldCanonicalGroupKey(ug.Target, gs); hasBase {
				ug.KeyBaseEpoch = base.Epoch
			}
		}
	}
	return nil
}

// attachGroupKeyChain puts our whole view of the group's key chain on an invite, wrapped for the invitee, so that
// they can read everything in the group that is stored on encrypted devices.  New members receive the group's
// history over direct connections anyway, so handing them the keys to the same history on encrypted devices
// reveals nothing extra.
func (b *Bounce) attachGroupKeyChain(ug *updateGroup, invitee user) error {
	chain := b.groupKeyChain(ug.Target)
	if len(chain) == 0 {
		// We do not hold the keys ourselves, the invitee will ask another member for them
		return nil
	}
	export := groupKeyChainExport{}
	for _, gk := range chain {
		export.Keys = append(export.Keys, groupKeyExport{Epoch: gk.Epoch, Index: gk.Index, Key: gk.Key})
	}
	plaintext, err := msgpack.Marshal(export)
	if err != nil {
		return err
	}
	wraps, err := wrapGroupKeyMaterial(plaintext, groupKeyDomainChain, ug.Target, []user{invitee})
	if err != nil {
		return err
	}
	ug.KeyWraps = wraps
	return nil
}

// groupKeyChain returns every key we hold for a group, oldest first
func (b *Bounce) groupKeyChain(groupID ID) []groupKey {
	var keys []groupKey
	err := b.database.Where("group_id = ?", groupID).Order("`index` asc").Find(&keys).Error
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": groupID,
			"error":    err.Error(),
		}).Fatal("database error loading group keys")
	}
	return keys
}

// groupKeyForEpoch returns the stored key for one specific epoch of a group
func (b *Bounce) groupKeyForEpoch(groupID ID, epoch ID) (groupKey, bool) {
	var gk groupKey
	err := b.database.Where("group_id = ? AND epoch = ?", groupID, epoch).Take(&gk).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"epoch":    epoch,
				"error":    err.Error(),
			}).Fatal("database error loading group key for epoch")
		}
		return groupKey{}, false
	}
	return gk, true
}

// groupKeyBeforeUpdate returns the key that was active in consensus just before the given updateGroup frame.
// Sealing a group update under its predecessor key ensures an offline member (or a removed member) holding K_{n-1}
// can open the update that introduces K_n — and any consensus prerequisite before K_n — from an encrypted device.
func (b *Bounce) groupKeyBeforeUpdate(groupID ID, updateID ID) (groupKey, bool) {
	stack, err := b.currentGroupStack(groupID)
	if err != nil {
		return groupKey{}, false
	}
	b.consensusStore.Lock()
	var predecessor ID
	found := false
	for i := 1; i < len(stack.history); i++ {
		if stack.history[i].ug.ID == updateID {
			if stack.history[i].ug.KeyBaseEpoch != NilID {
				predecessor = stack.history[i].ug.KeyBaseEpoch
			} else {
				prev := stack.history[i-1]
				if len(prev.keyEpochs) == 0 {
					predecessor = groupID
				} else {
					predecessor = prev.keyEpochs[len(prev.keyEpochs)-1]
				}
			}
			found = true
			break
		}
	}
	b.consensusStore.Unlock()
	if !found {
		return groupKey{}, false
	}
	return b.groupKeyForEpoch(groupID, predecessor)
}

// currentGroupKey returns the key for the group's current canonical head epoch.  Consensus rollbacks leave
// rolled-back keys in the table so older frames stay readable, so this follows the canonical head epoch rather
// than taking the highest index stored, and never silently falls back past a missing head epoch to an older key
// that a removed member might still hold.
func (b *Bounce) currentGroupKey(groupID ID) (groupKey, bool) {
	if gs, err := b.currentGroupState(groupID); err == nil {
		if len(gs.keyEpochs) == 0 {
			return b.groupKeyForEpoch(groupID, groupID)
		}
		gk, ok := b.groupKeyForEpoch(groupID, gs.keyEpochs[len(gs.keyEpochs)-1])
		if !ok || gk.Index != len(gs.keyEpochs) {
			return groupKey{}, false
		}
		return gk, true
	}

	var gk groupKey
	err := b.database.Where("group_id = ?", groupID).Order("`index` desc").Take(&gk).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    err.Error(),
			}).Fatal("database error loading current group key")
		}
		return groupKey{}, false
	}
	return gk, true
}

// storeGroupKeys saves derived keys, replacing any existing key for the same epoch
func (b *Bounce) storeGroupKeys(groupID ID, keys []groupKey) {
	for i := range keys {
		keys[i].GroupID = groupID
		err := b.database.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "group_id"}, {Name: "epoch"}},
			DoUpdates: clause.AssignmentColumns([]string{"index", "key", "secret"}),
		}).Create(&keys[i]).Error
		if err != nil {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    err.Error(),
			}).Fatal("database error saving group key")
		}
	}
}

// storeMissingGroupKeys inserts keys for epochs we do not already hold, without overwriting existing derived keys
func (b *Bounce) storeMissingGroupKeys(groupID ID, keys []groupKey) {
	for i := range keys {
		keys[i].GroupID = groupID
		err := b.database.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "group_id"}, {Name: "epoch"}},
			DoNothing: true,
		}).Create(&keys[i]).Error
		if err != nil {
			log.WithFields(log.Fields{
				"group_id": groupID,
				"error":    err.Error(),
			}).Fatal("database error saving group key")
		}
	}
}

// canonicalGroupEpochs maps every epoch on the group's canonical chain (groupID at 0, then keyEpochs in order) to
// its canonical index.
func canonicalGroupEpochs(groupID ID, gs groupState) map[ID]int {
	epochs := map[ID]int{groupID: 0}
	for i, epoch := range gs.keyEpochs {
		epochs[epoch] = i + 1
	}
	return epochs
}

const maximumBootstrapGroupKeys = 4096

// bootstrapGroupKeysFromInvite unwraps the exported key chain from an invite addressed to us when the invite arrives
// before the group creation (for example, through the inviter's encrypted device where the creation was stored under
// the group key before we were invited).  Only runs when we hold no keys for the group yet, and triggers a mailbox
// refresh so the host immediately serves the group creation and consensus history.
func (b *Bounce) bootstrapGroupKeysFromInvite(ug updateGroup) {
	if ug.Type != updateGroupTypeInviteUser || len(ug.KeyWraps) == 0 {
		return
	}
	me, ok := b.currentUser()
	if !ok || len(me.PrivateKEMKey) == 0 {
		return
	}
	var invited user
	if err := unmarshalMsgpack(ug.Data, &invited); err != nil || invited.ID != me.ID {
		return
	}
	if len(b.groupKeyChain(ug.Target)) > 0 {
		return
	}
	plaintext, ok := b.unwrapGroupKeyMaterial(ug.KeyWraps, groupKeyDomainChain, ug.Target, me.ID, me.KEMGeneration, me.PrivateKEMKey)
	if !ok {
		return
	}
	var export groupKeyChainExport
	if err := unmarshalMsgpack(plaintext, &export); err != nil {
		return
	}
	keys := []groupKey{}
	for _, k := range export.Keys {
		if len(keys) >= maximumBootstrapGroupKeys {
			break
		}
		if k.Epoch == NilID || len(k.Key) != groupKeySize || k.Index < 0 {
			continue
		}
		keys = append(keys, groupKey{Epoch: k.Epoch, Index: k.Index, Key: k.Key})
	}
	if len(keys) == 0 {
		return
	}
	b.storeMissingGroupKeys(ug.Target, keys)
	b.background(b.refreshMailboxRequests)
}

// groupKeyRequestTimes tracks when we last asked other members for a group's keys, so that we ask once rather than
// on every consensus write.  Keyed by our own address as well as the group, since tests run several engines in one
// process.
const groupKeyRequestInterval = int64(60)

// updateGroupKeys derives the chain of keys for a group from its canonical history and stores them.  It is called
// with the consensus store locked, so it must not take that lock again.  Our entry point into the chain is either
// the group creation (if it wrapped the initial secret for us) or the most recent invite of us (which wrapped the
// chain as the inviter held it); from there we ratchet through every epoch in the final state.  Any epoch we cannot
// unwrap stops the derivation and triggers a request to the other members.
func (b *Bounce) updateGroupKeys(groupID ID, cs *canonicalStack) {
	me, ok := b.currentUser()
	if !ok || len(me.PrivateKEMKey) == 0 {
		return
	}
	final, err := cs.top()
	if err != nil {
		return
	}
	if final.deletedBy != nil || final.removedBy != nil || final.blockedBy != nil || (!final.isMember(me.ID) && !final.isInvited(me.ID)) {
		return
	}

	// Collect the frames in history by ID
	framesByID := map[ID]updateGroup{}
	for _, gs := range cs.history[1:] {
		framesByID[gs.ug.ID] = gs.ug
	}

	canonicalIndex := canonicalGroupEpochs(groupID, final)

	// Start from whatever we already hold
	held := map[ID]groupKey{}
	for _, gk := range b.groupKeyChain(groupID) {
		held[gk.Epoch] = gk
	}

	// Find our entry point if we hold nothing yet
	if _, ok := held[groupID]; !ok {
		var gc groupCreation
		err := b.database.Where("id = ?", groupID).First(&gc).Error
		if err == nil {
			if secret, ok := b.unwrapGroupKeyMaterial(gc.KeyWraps, groupKeyDomainInitialSecret, hashID(gc.Nonce[:]), me.ID, me.KEMGeneration, me.PrivateKEMKey); ok {
				if len(gc.KeySecretHash) == 0 || groupKeySecretMatchesHash(secret, gc.KeySecretHash) {
					held[groupID] = groupKey{Epoch: groupID, Index: 0, Key: initialGroupKey(secret), Secret: nil}
				}
			}
		}
	}

	// Fill any canonical epochs we do not hold yet from the most recent invite of us that carried the chain
	// (including a re-invite after a removal whose rotation we missed).  Existing keys are never overwritten.
	missingAny := false
	for epoch := range canonicalIndex {
		if _, ok := held[epoch]; !ok {
			missingAny = true
			break
		}
	}
	if missingAny {
		for i := len(cs.history) - 1; i >= 1; i-- {
			ug := cs.history[i].ug
			if ug.Type != updateGroupTypeInviteUser || len(ug.KeyWraps) == 0 {
				continue
			}
			var invited user
			if err := unmarshalMsgpack(ug.Data, &invited); err != nil || invited.ID != me.ID {
				continue
			}
			plaintext, ok := b.unwrapGroupKeyMaterial(ug.KeyWraps, groupKeyDomainChain, ug.Target, me.ID, me.KEMGeneration, me.PrivateKEMKey)
			if !ok {
				continue
			}
			var export groupKeyChainExport
			if err := unmarshalMsgpack(plaintext, &export); err != nil {
				continue
			}
			for _, k := range export.Keys {
				idx, canonical := canonicalIndex[k.Epoch]
				if !canonical || len(k.Key) != groupKeySize {
					continue
				}
				if _, exists := held[k.Epoch]; !exists {
					held[k.Epoch] = groupKey{Epoch: k.Epoch, Index: idx, Key: k.Key}
				}
			}
			break
		}
	}
	if len(held) == 0 {
		b.requestGroupKey(groupID)
		return
	}

	// Walk the epochs of the final state in order, deriving anything we do not hold yet
	derived := []groupKey{}
	previous, ok := held[groupID]
	if !ok {
		// Our export did not include the initial key; start from the earliest canonical key we were given
		lowest := -1
		for epoch, idx := range canonicalIndex {
			if gk, present := held[epoch]; present && (lowest == -1 || idx < lowest) {
				lowest = idx
				gk.Index = idx
				previous = gk
			}
		}
		if lowest == -1 {
			b.requestGroupKey(groupID)
			return
		}
	}
	derived = append(derived, previous)
	derivedByEpoch := map[ID]groupKey{previous.Epoch: previous}
	complete := true
	for index, epoch := range final.keyEpochs {
		// Prefer to recompute from the secret: the canonical order of the epochs before this one may have changed
		// since we last derived (a concurrent rotation sorted in front), which changes every key after it.  A key
		// we were handed whole, without its secret, is trusted as it is.
		secret := []byte{}
		ug, hasFrame := framesByID[epoch]
		if gk, ok := held[epoch]; ok && len(gk.Secret) > 0 {
			secret = gk.Secret
		} else if hasFrame && ug.carriesGroupKeySecret() {
			unwrapped, ok := b.unwrapGroupKeyMaterial(ug.KeyWraps, groupKeyDomainSecret, groupID, me.ID, me.KEMGeneration, me.PrivateKEMKey)
			if ok {
				if !groupKeySecretMatchesHash(unwrapped, ug.KeySecretHash) {
					log.WithFields(log.Fields{
						"group_id": groupID,
						"frame_id": ug.ID,
						"actor":    ug.Actor,
					}).Error("group key secret does not match its commitment, the author gave different members different secrets")
					complete = false
					continue
				}
				secret = unwrapped
			}
		}

		if len(secret) > 0 {
			var baseKey groupKey
			haveBase := false
			if hasFrame && ug.KeyBaseEpoch != NilID {
				if baseIdx, canonical := canonicalIndex[ug.KeyBaseEpoch]; canonical && baseIdx <= index {
					if bk, ok := derivedByEpoch[ug.KeyBaseEpoch]; ok {
						baseKey = bk
						haveBase = true
					} else if bk, ok := held[ug.KeyBaseEpoch]; ok {
						baseKey = bk
						haveBase = true
					}
				}
			} else if previous.Index == index {
				baseKey = previous
				haveBase = true
			}
			if !haveBase {
				// We are missing the base link for this epoch; keep scanning in case a later epoch re-anchors.
				complete = false
				continue
			}
			previous = groupKey{Epoch: epoch, Index: index + 1, Key: ratchetGroupKey(baseKey.Key, secret), Secret: secret}
			derived = append(derived, previous)
			derivedByEpoch[epoch] = previous
			continue
		}

		if gk, ok := held[epoch]; ok {
			gk.Index = index + 1
			previous = gk
			derived = append(derived, gk)
			derivedByEpoch[epoch] = gk
			continue
		}

		complete = false
	}

	b.storeGroupKeys(groupID, derived)
	b.background(b.refreshMailboxRequests)

	if !complete {
		b.requestGroupKey(groupID)
	} else {
		b.clearGroupKeyRequestCooldown(groupID)
	}
}

func (b *Bounce) clearGroupKeyRequestCooldown(groupID ID) {
	requestKey := b.localDeviceID.String() + groupID.String()
	b.contacts.groupKeyRequestMutex.Lock()
	delete(b.contacts.groupKeyRequestTimes, requestKey)
	b.contacts.groupKeyRequestMutex.Unlock()
}

// deriveGroupKeys recomputes a group's keys from its current canonical stack, for callers that are not already
// inside a consensus write
func (b *Bounce) deriveGroupKeys(groupID ID) {
	stack, err := b.currentGroupStack(groupID)
	if err != nil {
		return
	}
	b.consensusStore.Lock()
	defer b.consensusStore.Unlock()
	b.updateGroupKeys(groupID, stack)
}

// ensureGroupKeyFresh rotates the group key if the membership shrank without a trusted rotation, or if the head
// epoch cannot be unwrapped while we hold an earlier canonical key (e.g. after a poisoned rotation).  Honest
// members call this before sealing anything new for the group.
func (b *Bounce) ensureGroupKeyFresh(groupID ID) error {
	gs, err := b.currentGroupState(groupID)
	if err != nil {
		return err
	}
	needsRotation := gs.keyStale
	if !needsRotation && len(gs.keyEpochs) > 0 {
		if gk, ok := b.groupKeyForEpoch(groupID, gs.keyEpochs[len(gs.keyEpochs)-1]); !ok || gk.Index != len(gs.keyEpochs) {
			if _, hasBase := b.latestHeldCanonicalGroupKey(groupID, gs); hasBase {
				needsRotation = true
			}
		}
	}
	if !needsRotation {
		return nil
	}
	if !gs.isMember(b.currentUserID()) {
		return errUserNotInGroup
	}
	return b.rotateGroupKey(groupID)
}

// rotateGroupKey adds a fresh secret to the chain, wrapped for every current member and invitee
func (b *Bounce) rotateGroupKey(groupID ID) error {
	gs, err := b.currentGroupState(groupID)
	if err != nil {
		return err
	}
	// The rotation must sort after the update it answers (a departure in the same second would otherwise be
	// ordered after it by consensus and leave the chain stale)
	timestamp := b.nowUnix()
	if gs.ug.Timestamp >= timestamp {
		timestamp = gs.ug.Timestamp + 1
	}
	ug := &updateGroup{
		Actor:     b.currentUserID(),
		Target:    groupID,
		Timestamp: timestamp,
		Type:      updateGroupTypeRotateKey,
	}
	err = b.attachGroupKeySecret(ug, gs, NilID)
	if err != nil {
		return err
	}
	return b.applyAndBroadcastUpdateGroup(ug)
}

// Key recovery
//
// A member can find themselves without the keys they need: they were omitted from a rotation by an author with a
// stale view of the membership, they were invited by a member who did not hold the chain, or they are catching up
// through an encrypted device that only has ciphertext.  They ask the other members, and any member who is caught
// up answers with the chain wrapped for them.

type groupKeyRequest struct {
	GroupID   ID
	Timestamp int64
}

func (gkr *groupKeyRequest) getType() uint16 {
	return typeGroupKeyRequest
}

func (gkr *groupKeyRequest) getPayload() []byte {
	payload, err := msgpack.Marshal(gkr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal group key request")
	}
	return payload
}

type groupKeyResponse struct {
	GroupID ID
	Wrap    groupKeyWrap
}

func (gkr *groupKeyResponse) getType() uint16 {
	return typeGroupKeyResponse
}

func (gkr *groupKeyResponse) getPayload() []byte {
	payload, err := msgpack.Marshal(gkr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal group key response")
	}
	return payload
}

// requestGroupKey asks the online members of a group for its keys, at most once a minute per group
func (b *Bounce) requestGroupKey(groupID ID) {
	requestKey := b.localDeviceID.String() + groupID.String()
	b.contacts.groupKeyRequestMutex.Lock()
	if b.contacts.groupKeyRequestTimes == nil {
		b.contacts.groupKeyRequestTimes = map[string]int64{}
	}
	last, ok := b.contacts.groupKeyRequestTimes[requestKey]
	now := time.Now().Unix()
	if ok && now-last < groupKeyRequestInterval {
		b.contacts.groupKeyRequestMutex.Unlock()
		return
	}
	b.contacts.groupKeyRequestTimes[requestKey] = now
	b.contacts.groupKeyRequestMutex.Unlock()

	// The caller may hold the consensus store lock, so finish asynchronously
	b.background(func() {
		gs, err := b.currentGroupState(groupID)
		if err != nil {
			b.clearGroupKeyRequestCooldownIf(requestKey, now)
			return
		}
		request := &groupKeyRequest{GroupID: groupID, Timestamp: now}
		sent := false
		for _, userID := range gs.users {
			if userID == b.currentUserID() {
				continue
			}
			for _, addr := range gs.devices[userID] {
				if b.getRemoteDevice(addr).connectedSockets() > 0 {
					b.sendDirect(addr, request)
					sent = true
				}
			}
		}
		if !sent {
			b.clearGroupKeyRequestCooldownIf(requestKey, now)
		}
	})
}

func (b *Bounce) clearGroupKeyRequestCooldownIf(requestKey string, ts int64) {
	b.contacts.groupKeyRequestMutex.Lock()
	if b.contacts.groupKeyRequestTimes[requestKey] == ts {
		delete(b.contacts.groupKeyRequestTimes, requestKey)
	}
	b.contacts.groupKeyRequestMutex.Unlock()
}

// requestMissingGroupKeysFrom asks a newly connected group member for any group keys we are missing
// in shared groups, so a member that learned about a group while offline recovers keys on connect.
func (b *Bounce) requestMissingGroupKeysFrom(peer ID) {
	if b.encrypted {
		return
	}
	me, ok := b.currentUser()
	if !ok {
		return
	}
	myID := me.ID
	peerDev, ok := b.getDeviceByID(peer)
	if !ok || peerDev.RevokedAt != 0 || peerDev.UserID == myID {
		return
	}

	type sharedGroup struct {
		id     ID
		epochs map[ID]int
	}
	var candidates []sharedGroup
	b.consensusStore.Lock()
	for groupID, stack := range b.consensusStore.groups {
		top, err := stack.top()
		if err != nil || top.deletedBy != nil || top.removedBy != nil || top.blockedBy != nil {
			continue
		}
		if (!top.isMember(myID) && !top.isInvited(myID)) || !top.isMember(peerDev.UserID) {
			continue
		}
		candidates = append(candidates, sharedGroup{
			id:     groupID,
			epochs: canonicalGroupEpochs(groupID, top),
		})
	}
	b.consensusStore.Unlock()

	now := time.Now().Unix()
	for _, g := range candidates {
		chain := b.groupKeyChain(g.id)
		held := make(map[ID]bool, len(chain))
		for _, k := range chain {
			held[k.Epoch] = true
		}
		missing := false
		for epoch := range g.epochs {
			if !held[epoch] {
				missing = true
				break
			}
		}
		if !missing {
			continue
		}

		requestKey := b.localDeviceID.String() + ":" + g.id.String() + ":" + peer.String()
		b.contacts.groupKeyRequestMutex.Lock()
		if b.contacts.groupKeyRequestTimes == nil {
			b.contacts.groupKeyRequestTimes = map[string]int64{}
		}
		if last, exists := b.contacts.groupKeyRequestTimes[requestKey]; exists && now-last < groupKeyRequestInterval {
			b.contacts.groupKeyRequestMutex.Unlock()
			continue
		}
		b.contacts.groupKeyRequestTimes[requestKey] = now
		b.contacts.groupKeyRequestMutex.Unlock()

		b.sendDirect(peer, &groupKeyRequest{GroupID: g.id, Timestamp: now})
	}
}

func (b *Bounce) handleGroupKeyRequest(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	var request groupKeyRequest
	err := unmarshalMsgpack(payload, &request)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling group key request")
		return nil, false
	}

	// The requester must be a current member or invitee of the group, according to our consensus
	peerDevice, ok := b.getDeviceByID(peer)
	if !ok {
		log.WithFields(log.Fields{
			"peer": peer,
		}).Warn("ignoring group key request from unknown device")
		return nil, false
	}
	gs, err := b.currentGroupState(request.GroupID)
	if err != nil {
		return nil, false
	}
	if !gs.isMember(peerDevice.UserID) && !gs.isInvited(peerDevice.UserID) {
		log.WithFields(log.Fields{
			"peer":     peer,
			"group_id": request.GroupID,
		}).Warn("ignoring group key request from a user who is not in the group")
		return nil, false
	}
	if !gs.isMember(b.currentUserID()) {
		return nil, false
	}

	chain := b.groupKeyChain(request.GroupID)
	if len(chain) == 0 {
		return nil, false
	}
	var requester user
	err = b.database.Select("id", "kem_generation", "public_kem_key").First(&requester, "id = ?", peerDevice.UserID).Error
	if err != nil {
		return nil, false
	}

	export := groupKeyChainExport{}
	for _, gk := range chain {
		export.Keys = append(export.Keys, groupKeyExport{Epoch: gk.Epoch, Index: gk.Index, Key: gk.Key})
	}
	plaintext, err := msgpack.Marshal(export)
	if err != nil {
		return nil, false
	}
	wraps, err := wrapGroupKeyMaterial(plaintext, groupKeyDomainResponse, request.GroupID, []user{requester})
	if err != nil || len(wraps) != 1 {
		return nil, false
	}

	go b.sendDirect(peer, &groupKeyResponse{
		GroupID: request.GroupID,
		Wrap:    wraps[0],
	})
	return nil, false
}

func (b *Bounce) handleGroupKeyResponse(peer ID, payload []byte, _ *signature, _ bool) (broadcastable, bool) {
	var response groupKeyResponse
	err := unmarshalMsgpack(payload, &response)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling group key response")
		return nil, false
	}

	// Only accept keys from a member of the group
	peerDevice, ok := b.getDeviceByID(peer)
	if !ok {
		return nil, false
	}
	gs, err := b.currentGroupState(response.GroupID)
	if err != nil {
		return nil, false
	}
	if !gs.isMember(peerDevice.UserID) {
		log.WithFields(log.Fields{
			"peer":     peer,
			"group_id": response.GroupID,
		}).Warn("ignoring group key response from a user who is not in the group")
		return nil, false
	}

	me, ok := b.currentUser()
	if !ok {
		return nil, false
	}
	plaintext, ok := b.unwrapGroupKeyMaterial([]groupKeyWrap{response.Wrap}, groupKeyDomainResponse, response.GroupID, me.ID, me.KEMGeneration, me.PrivateKEMKey)
	if !ok {
		log.WithFields(log.Fields{
			"peer":     peer,
			"group_id": response.GroupID,
		}).Warn("could not open group key response")
		return nil, false
	}
	var export groupKeyChainExport
	err = unmarshalMsgpack(plaintext, &export)
	if err != nil {
		return nil, false
	}

	// Only accept keys for epochs that actually exist on our canonical chain, using their canonical indices, and
	// never overwrite keys we already hold.  Otherwise any member could poison our chain or inject a high-index
	// bogus epoch.
	canonicalIndex := canonicalGroupEpochs(response.GroupID, gs)
	keys := []groupKey{}
	for _, k := range export.Keys {
		idx, canonical := canonicalIndex[k.Epoch]
		if !canonical || len(k.Key) != groupKeySize {
			continue
		}
		keys = append(keys, groupKey{Epoch: k.Epoch, Index: idx, Key: k.Key})
	}
	if len(keys) == 0 {
		return nil, false
	}
	b.storeMissingGroupKeys(response.GroupID, keys)

	// Now that we have an entry point, derive anything newer from the stack and tell connected hosts about the new keys
	b.deriveGroupKeys(response.GroupID)
	b.background(b.refreshMailboxRequests)

	return nil, false
}
