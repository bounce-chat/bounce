package chat

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"github.com/zeebo/blake3"
	"gorm.io/gorm/clause"
)

// Mailboxes
//
// An encrypted device stores frames it cannot read.  Before this, each stored frame named every recipient by their
// long term public key, so the host could see who talks to whom, who wrote what, which conversation a frame belongs
// to, and when.  Now a frame on a host is addressed to mailboxes instead.  A mailbox label is a pseudorandom value
// derived from a secret that only the participants of a conversation hold - a group's key chain, the ECDH agreement
// between two users for their DM, a user's own key for their sync devices.  The host indexes frames by label and
// serves a frame to any peer that asks for that label; presenting an unguessable label is the proof of membership.
// The host learns that some connection fetched some labels, and how many frames each label holds, and nothing about
// who or what.
//
// Mailboxes are long lived so that an encrypted device can stay online indefinitely without its owner connecting and
// still accept frames for the owner's conversations.  Messages and other ephemeral copies expire on the host after
// encryptedHostRetention (matching undeliverableAfter on normal devices) or on explicit history clears, while
// persistent state frames (contacts, devices, groups, settings, drafts, icons) stay available indefinitely.
//
// Each stored frame carries, for every mailbox it is in, the data encryption key wrapped under a per-copy key derived
// from the mailbox secret and the copy's random host ID.  A group of five hundred members costs one mailbox entry,
// because every member derives the same group key, which is what removes the old cap on recipients.
//
// On the host, a frame's ID is a random value chosen by the sender for that copy, its type is hidden inside the
// ciphertext, and there is no timestamp or conversation identifier: the host orders frames by when it received them.
// Because the ID is per copy, a frame that two devices both relay to the same host would be stored twice; each
// mailbox entry therefore carries a tag derived from the mailbox secret and the frame's real ID, which lets the
// host recognise a copy of a frame it already holds without being able to tell which frame that is.

// How long a host keeps expiring frames (messages, receipts, attachment metadata) and batch-deletable chunk storage
// requests before expiring them.  Matches undeliverableAfter on normal devices.  A var so tests can shrink it.
var encryptedHostRetention = undeliverableAfter

const mailboxLabelSize = 32
const mailboxTagSize = 16

// A copy on a host is in one mailbox per conversation its frame belongs to.  That is one for a message, and one per
// group and per contact outside every group for the few frames a user sends to everyone they know, so this is far
// above anything legitimate; it is here so that a single copy cannot carry an unbounded number of rows onto a host.
const maximumMailboxesPerCopy = 4096

// A peer may ask a host for this many mailboxes.  A device has one mailbox per conversation (plus historical group
// keys and sibling device pairs), so this covers thousands of conversations while keeping queries within database
// bind limits.
const maximumMailboxLabelsPerPeer = 16384

// Maximum number of owner_mailboxes rows kept on a host before evicting the least recently requested labels.
// A var so tests can shrink it.
var maximumOwnerMailboxes = maximumMailboxLabelsPerPeer

// How many labels go into one query when a peer names more than a handful
const mailboxLabelQueryBatch = 500

const mailboxLabelInfo = "bounce-mailbox-label"
const mailboxWrapInfo = "bounce-mailbox-wrap"
const mailboxTagInfo = "bounce-mailbox-tag"
const dmThreadInfo = "bounce-dm-thread"
const syncThreadInfo = "bounce-sync-thread"
const deviceThreadInfo = "bounce-device-thread"

var errNoMailboxForLabel = errors.New("no mailbox secret for label")
var errNothingToSealTo = errors.New("no mailboxes to seal the frame to")

// A mailbox the local device can read: the secret its label derives from
type mailbox struct {
	Label  []byte
	Secret []byte
}

type mailboxIndex struct {
	byLabel map[string]mailbox
	all     []mailbox
}

func (mi *mailboxIndex) labels() [][]byte {
	labels := make([][]byte, 0, len(mi.all))
	for _, mb := range mi.all {
		labels = append(labels, mb.Label)
	}
	return labels
}

func (mi *mailboxIndex) lookup(label []byte) (mailbox, bool) {
	mb, ok := mi.byLabel[string(label)]
	return mb, ok
}

func mailboxLabel(secret []byte) []byte {
	label, err := hkdf.Key(sha256.New, secret, nil, mailboxLabelInfo, mailboxLabelSize)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error deriving mailbox label")
	}
	return label
}

// mailboxWrapKey derives a unique per-copy key for wrapping a frame's DEK, salted with the copy's random host ID so
// that every copy uses a distinct AES-GCM key and a wrapped DEK is bound to its copy ID as well as its label.
func mailboxWrapKey(secret []byte, hostID ID) []byte {
	key, err := hkdf.Key(sha256.New, secret, hostID[:], mailboxWrapInfo, 32)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error deriving mailbox wrap key")
	}
	return key
}

// mailboxTag identifies one frame within one mailbox across copies, to anyone holding the secret
func mailboxTag(secret []byte, frameID ID) []byte {
	tag, err := hkdf.Key(sha256.New, secret, frameID[:], mailboxTagInfo, mailboxTagSize)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error deriving mailbox tag")
	}
	return tag
}

func deriveThreadSecret(shared []byte, info string) []byte {
	secret, err := hkdf.Key(sha256.New, shared, nil, info, 32)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error deriving thread secret")
	}
	return secret
}

// syncThreadSecret is the secret shared by all of one user's devices
func syncThreadSecret(privateECDHKey []byte) []byte {
	return deriveThreadSecret(privateECDHKey, syncThreadInfo)
}

// dmThreadSecret is the secret shared by two users, derived the same way from either side
func (b *Bounce) dmThreadSecret(privateECDHKey []byte, counterpartyPublicKey []byte) ([]byte, error) {
	shared, err := ecdhSharedSecret(privateECDHKey, counterpartyPublicKey)
	if err != nil {
		return nil, err
	}
	return deriveThreadSecret(shared, dmThreadInfo), nil
}

// deviceThreadSecret is the secret shared by two devices of the same user, used for re-key frames that must not be
// readable with the user key that is being replaced
func (b *Bounce) deviceThreadSecret(myDevicePrivateKey []byte, otherDevicePublicKey []byte) ([]byte, error) {
	shared, err := ecdhSharedSecret(myDevicePrivateKey, otherDevicePublicKey)
	if err != nil {
		return nil, err
	}
	return deriveThreadSecret(shared, deviceThreadInfo), nil
}

// groupThreadSecrets returns every key under which a group's frames might be sealed: the canonical chain plus the
// intermediate keys concurrent rotations can produce, so that a frame sealed by a member who had applied one
// rotation but not another is still found and opened
func (b *Bounce) groupThreadSecrets(groupID ID) [][]byte {
	chain := b.groupKeyChain(groupID)
	secrets := [][]byte{}
	seen := map[string]bool{}
	add := func(key []byte) {
		if !seen[string(key)] {
			seen[string(key)] = true
			secrets = append(secrets, key)
		}
	}
	rotationSecrets := [][]byte{}
	for _, gk := range chain {
		add(gk.Key)
		if len(gk.Secret) > 0 {
			rotationSecrets = append(rotationSecrets, gk.Secret)
		}
	}
	// Limit concurrent-rotation combinations to a small recent window so mailbox derivation stays bounded
	// instead of growing O(N^3) with group history.
	const recentRotationWindow = 4
	recentChain := chain
	if len(recentChain) > recentRotationWindow {
		recentChain = recentChain[len(recentChain)-recentRotationWindow:]
	}
	recentSecrets := rotationSecrets
	if len(recentSecrets) > recentRotationWindow {
		recentSecrets = recentSecrets[len(recentSecrets)-recentRotationWindow:]
	}
	for _, gk := range recentChain {
		for i, first := range recentSecrets {
			candidate := ratchetGroupKey(gk.Key, first)
			add(candidate)
			for j, second := range recentSecrets {
				if i != j {
					add(ratchetGroupKey(candidate, second))
				}
			}
		}
	}
	return secrets
}

// A secret a frame can be sealed to, and whose conversation it is: a group's key (the group), the secret shared with
// one other user for their DM (that user), or our own sync secret (our user)
type threadSecret struct {
	secret []byte
	user   ID
	group  ID
}

// threadSecretsFor returns every secret a frame could be sealed to, one per conversation it belongs to, according
// to its scope.  Group frames use the group's current key (rotating it first if the membership shrank without a
// rotation); frames to other users use the secret shared with each of them.  Our own devices derive every one of
// those secrets too, so the sync secret is only used for frames that have no conversation at all.
//
// A frame of our own for everyone we know, such as a change to our profile, is sealed to every group we are in and
// to the DM of each user we know who is in none of them.  A group's key reaches all of its members through one
// mailbox, however many they are, so nobody has to be left out and there is nothing to choose.  The price is that a
// copy on one of our own encrypted devices is in all of those mailboxes at once, which tells that device they have
// a member in common.
func (b *Bounce) threadSecretsFor(br broadcastable) ([]threadSecret, error) {
	me, ok := b.currentUser()
	if !ok {
		return nil, errUserNotFound
	}

	secrets := []threadSecret{}
	addUsers := func(users []user) {
		for _, u := range users {
			if u.ID == me.ID || len(u.PublicECDHKey) == 0 {
				continue
			}
			secret, err := b.dmThreadSecret(me.PrivateECDHKey, u.PublicECDHKey)
			if err != nil {
				log.WithFields(log.Fields{
					"user_id": u.ID,
					"error":   err.Error(),
				}).Warn("cannot derive DM thread secret for user")
				continue
			}
			secrets = append(secrets, threadSecret{secret: secret, user: u.ID})
		}
	}

	scope := br.getScope(me.ID)
	switch scope {
	case scopeSync:
		secrets = append(secrets, threadSecret{secret: syncThreadSecret(me.PrivateECDHKey), user: me.ID})
	case scopeUser, scopeCustom:
		addUsers(b.getUsersInScope(br))
		if br.getType() == typeAddUser {
			// Include our sync mailbox so an offline sibling device that does not yet know this contact can still
			// pull the addUser from our own encrypted device, learn the contact's key, and derive the DM mailbox.
			// secretsForOwner restricts this entry to our own hosts.
			secrets = append(secrets, threadSecret{secret: syncThreadSecret(me.PrivateECDHKey), user: me.ID})
		}
	case scopeGlobal:
		if br.getAuthor() != me.ID {
			// Someone else's frame is passed on to the users it is for through the DM we share with each
			addUsers(b.getUsersInScope(br))
			break
		}

		var groupIDs []ID
		err := b.database.Model(&groupKey{}).Distinct("group_id").Order("group_id").Pluck("group_id", &groupIDs).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error loading the groups we hold keys for")
		}
		inAGroup := map[ID]bool{}
		for _, groupID := range groupIDs {
			gs, err := b.currentGroupState(groupID)
			if err != nil || !gs.isMember(me.ID) {
				continue
			}
			// The key is used as it stands.  A profile change is not what rotates a group's key: whoever left the
			// group still knows us, and is sent the frame directly as well.
			gk, ok := b.currentGroupKey(groupID)
			if !ok {
				continue
			}
			secrets = append(secrets, threadSecret{secret: gk.Key, group: groupID})
			for _, member := range gs.users {
				inAGroup[member] = true
			}
		}

		// Someone only invited to a group may not hold its keys yet, so they are reached through their DM as well
		outsideEveryGroup := []user{}
		for _, u := range b.getUsersInScope(br) {
			if !inAGroup[u.ID] {
				outsideEveryGroup = append(outsideEveryGroup, u)
			}
		}
		addUsers(outsideEveryGroup)
	case scopeGroup, scopeGroupWithInvites:
		groupID := br.getDestination(me.ID)
		var gk groupKey
		var ok bool
		switch br.getType() {
		case typeGroupCreation:
			// The creation establishes the group's initial key K_0
			gk, ok = b.groupKeyForEpoch(groupID, groupID)
			if !ok {
				gk, ok = b.currentGroupKey(groupID)
			}
		case typeUpdateGroup:
			// Each consensus update is sealed under the key active just before it in consensus, so an offline
			// member holding K_{n-1} can open the update that introduces K_n (and any consensus prerequisite
			// before it) rather than deadlocking on the key the update itself establishes.
			gk, ok = b.groupKeyBeforeUpdate(groupID, br.getID())
			if !ok {
				gk, ok = b.currentGroupKey(groupID)
			}
		default:
			if err := b.ensureGroupKeyFresh(groupID); err != nil && !errors.Is(err, errUserNotInGroup) {
				log.WithFields(log.Fields{
					"group_id": groupID,
					"error":    err.Error(),
				}).Warn("could not rotate stale group key before sealing")
			}
			gk, ok = b.currentGroupKey(groupID)
		}
		if !ok {
			return nil, errGroupKeyUnavailable
		}
		secrets = append(secrets, threadSecret{secret: gk.Key, group: groupID})

		// Pending invitees do not hold the group key chain until they receive their invite.  Include our DM
		// mailbox with each pending invitee for GroupWithInvites frames so they can receive the group creation,
		// consensus updates, and their invite through either their encrypted device or ours while we are offline.
		if scope == scopeGroupWithInvites {
			if gs, err := b.currentGroupState(groupID); err == nil && len(gs.invites) > 0 {
				var invitees []user
				err := b.database.Select("id", "public_ecdh_key").Where("id IN ?", gs.invites).Find(&invitees).Error
				if err != nil {
					log.WithFields(log.Fields{
						"error": err.Error(),
					}).Fatal("database error loading group invitees for sealing")
				}
				addUsers(invitees)
			}
		}

		// Include our sync mailbox on groupCreation and on any invite updateGroup addressed to us so an offline
		// sibling device that does not yet hold this group's key chain can still pull the group bootstrap frames
		// from our own encrypted device, unwrap the keys, and derive the group's mailboxes.  secretsForOwner
		// restricts this entry to our own hosts.
		if br.getType() == typeGroupCreation || isInviteFor(br, me.ID) {
			secrets = append(secrets, threadSecret{secret: syncThreadSecret(me.PrivateECDHKey), user: me.ID})
		}
	default:
		return nil, errors.New("unknown scope for sealing")
	}

	if len(secrets) == 0 {
		secrets = append(secrets, threadSecret{secret: syncThreadSecret(me.PrivateECDHKey), user: me.ID})
	}
	return secrets, nil
}

// isInviteFor reports whether br is a group invite updateGroup targeting userID
func isInviteFor(br broadcastable, userID ID) bool {
	if br.getType() != typeUpdateGroup {
		return false
	}
	ug, ok := br.(*updateGroup)
	if !ok || ug.Type != updateGroupTypeInviteUser {
		return false
	}
	for _, w := range ug.KeyWraps {
		if w.UserID == userID {
			return true
		}
	}
	var invited user
	if err := unmarshalMsgpack(ug.Data, &invited); err == nil && invited.ID == userID {
		return true
	}
	return false
}

// encryptedDeviceOwner returns the user an encrypted device belongs to, or nil if we do not know
func (b *Bounce) encryptedDeviceOwner(host string) ID {
	encryptedDeviceCacheMutex.Lock()
	owner, ok := encryptedDeviceCache[host]
	encryptedDeviceCacheMutex.Unlock()
	if ok {
		return owner
	}
	var esd encryptedSyncDevice
	if b.database.Select("id").First(&esd, "address = ?", host).Error == nil {
		return b.currentUserID()
	}
	return NilID
}

// secretsForOwner picks, from everything a frame could be sealed to, the mailboxes to use on a host that belongs
// to owner.  Our own hosts get every mailbox, so our contacts can fetch from them while we are offline.  Another
// user's host only gets the mailboxes that user can read: the groups we share and the DM between us.  That keeps a
// host from holding entries for conversations its owner is not part of, from learning how many conversations a
// frame fans out to, and lets its owner clear a conversation without leaving copies behind in mailboxes it cannot
// name.  An unknown host (owner == NilID) fails closed and gets nothing.
func (b *Bounce) secretsForOwner(secrets []threadSecret, owner ID) [][]byte {
	if owner == NilID {
		return nil
	}
	chosen := [][]byte{}
	ours := owner == b.currentUserID()
	for _, ts := range secrets {
		if ours || (ts.user != NilID && ts.user == owner) {
			chosen = append(chosen, ts.secret)
			continue
		}
		if ts.group == NilID {
			continue
		}

		// A group's mailbox goes on the host of a user who is in the group, or invited to it
		gs, err := b.currentGroupState(ts.group)
		if err != nil {
			log.WithFields(log.Fields{
				"group_id": ts.group,
				"error":    err.Error(),
			}).Warn("cannot tell who is in a group, not using its mailbox on another user's encrypted device")
			continue
		}
		if gs.isMember(owner) || gs.isInvited(owner) {
			chosen = append(chosen, ts.secret)
		}
	}
	return chosen
}

// hostSecretsFor returns the secrets to seal a frame to for one encrypted device
func (b *Bounce) hostSecretsFor(br broadcastable, host string) ([][]byte, error) {
	secrets, err := b.threadSecretsFor(br)
	if err != nil {
		return nil, err
	}
	chosen := b.secretsForOwner(secrets, b.encryptedDeviceOwner(host))
	if len(chosen) == 0 {
		return nil, errNothingToSealTo
	}
	return chosen, nil
}

// mailboxLabels derives the mailbox labels for a set of conversation secrets
func mailboxLabels(secrets [][]byte) [][]byte {
	labels := make([][]byte, 0, len(secrets))
	seen := map[string]bool{}
	for _, secret := range secrets {
		label := mailboxLabel(secret)
		if seen[string(label)] {
			continue
		}
		seen[string(label)] = true
		labels = append(labels, label)
	}
	return labels
}

func (b *Bounce) ownPrivateECDHKeys(current []byte) [][]byte {
	keys := [][]byte{}
	if len(current) > 0 {
		keys = append(keys, current)
	}
	for _, old := range b.encryptionKeyHistory() {
		if len(old) == 0 || bytes.Equal(old, current) {
			continue
		}
		keys = append(keys, old)
	}
	return keys
}

func (b *Bounce) contactPublicECDHKeysByUser() map[ID][][]byte {
	byUser := map[ID][][]byte{}
	var keyUpdates []updateUser
	err := b.database.Select("target", "data").Where("type = ?", updateUserTypeReplaceECDHPublicKey).Find(&keyUpdates).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading contact ECDH key history")
	}
	for _, uu := range keyUpdates {
		if len(uu.Data) == 0 {
			continue
		}
		dup := false
		for _, existing := range byUser[uu.Target] {
			if bytes.Equal(existing, uu.Data) {
				dup = true
				break
			}
		}
		if !dup {
			byUser[uu.Target] = append(byUser[uu.Target], uu.Data)
		}
	}
	return byUser
}

// mailboxIndex builds every mailbox this device can read: its own sync mailbox, a DM mailbox per contact, a mailbox
// per key of every group it is in, and a device mailbox per sibling device.
func (b *Bounce) mailboxIndex() *mailboxIndex {
	return b.mailboxIndexForOwner(b.currentUserID())
}

// mailboxIndexForOwner builds the mailboxes this device can read that belong on a host owned by owner.  For our own
// hosts (owner == currentUserID), that is every mailbox we can read.  For another user's host, it is restricted to
// the DM mailboxes we share with owner and the group mailboxes for groups owner is a member of or invited to, so a
// contact's host never learns our sync mailbox, unrelated DMs or groups, or when unrelated conversations change.
func (b *Bounce) mailboxIndexForOwner(owner ID) *mailboxIndex {
	index := &mailboxIndex{byLabel: map[string]mailbox{}}
	if owner == NilID {
		return index
	}
	me, ok := b.currentUser()
	if !ok || len(me.PrivateECDHKey) == 0 {
		return index
	}
	ours := owner == me.ID
	if !ours && blockedUser(owner) {
		return index
	}

	// Our current key and any we have replaced, so frames sealed to a previous key still open
	privateKeys := b.ownPrivateECDHKeys(me.PrivateECDHKey)

	secrets := [][]byte{}
	if ours {
		for _, priv := range privateKeys {
			secrets = append(secrets, syncThreadSecret(priv))
		}
	}

	var contacts []user
	contactQuery := b.database.Select("id", "public_ecdh_key").Where("profile = ? AND length(public_ecdh_key) > 0", false)
	if !ours {
		contactQuery = contactQuery.Where("id = ?", owner)
	}
	err := contactQuery.Find(&contacts).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading contacts for mailbox index")
	}
	contactKeyHistory := b.contactPublicECDHKeysByUser()
	for _, contact := range contacts {
		if blockedUser(contact.ID) {
			continue
		}
		pubKeys := [][]byte{contact.PublicECDHKey}
		for _, oldPub := range contactKeyHistory[contact.ID] {
			if !bytes.Equal(oldPub, contact.PublicECDHKey) {
				pubKeys = append(pubKeys, oldPub)
			}
		}
		for _, pub := range pubKeys {
			for _, priv := range privateKeys {
				secret, err := b.dmThreadSecret(priv, pub)
				if err != nil {
					continue
				}
				secrets = append(secrets, secret)
			}
		}
	}

	var groupIDs []ID
	err = b.database.Model(&groupKey{}).Distinct("group_id").Pluck("group_id", &groupIDs).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error loading group ids for mailbox index")
	}
	for _, groupID := range groupIDs {
		if !ours {
			gs, err := b.currentGroupState(groupID)
			if err == nil {
				if !gs.isMember(owner) && !gs.isInvited(owner) {
					continue
				}
			} else {
				// Before groupCreation arrives, we may already hold keys bootstrapped from an early invite.
				// Ask only the inviter's host for those group mailboxes so we can fetch groupCreation from it
				// without disclosing the group to any other contact's host.
				var inviteCount int64
				if err := b.database.Model(&updateGroup{}).Where("target = ? AND type = ? AND actor = ?", groupID, updateGroupTypeInviteUser, owner).Count(&inviteCount).Error; err != nil || inviteCount == 0 {
					continue
				}
			}
		}
		secrets = append(secrets, b.groupThreadSecrets(groupID)...)
	}

	if ours {
		if myDevice, ok := b.getDeviceFromAddress(b.network.Address()); ok && len(myDevice.ECDHPrivateKey) > 0 {
			var siblings []device
			err = b.database.Where("user_id = ? AND address != ?", me.ID, b.network.Address()).Find(&siblings).Error
			if err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Fatal("database error loading sibling devices for mailbox index")
			}
			for _, sibling := range siblings {
				if len(sibling.ECDHPublicKey) == 0 {
					continue
				}
				secret, err := b.deviceThreadSecret(myDevice.ECDHPrivateKey, sibling.ECDHPublicKey)
				if err != nil {
					continue
				}
				secrets = append(secrets, secret)
			}
		}
	}

	for _, secret := range secrets {
		mb := mailbox{Label: mailboxLabel(secret), Secret: secret}
		if _, exists := index.byLabel[string(mb.Label)]; exists {
			continue
		}
		index.byLabel[string(mb.Label)] = mb
		index.all = append(index.all, mb)
	}

	return index
}

// clearLabelsForThread returns the mailbox labels for a conversation, so that clearing a thread's history can be
// expressed to a host as "delete entries in these mailboxes saved before this timestamp" without naming the thread.
// The thread is a DM counterparty (the xor of the two user IDs) or a group.
func (b *Bounce) clearLabelsForThread(thread ID) [][]byte {
	me, ok := b.currentUser()
	if !ok {
		return nil
	}
	privateKeys := b.ownPrivateECDHKeys(me.PrivateECDHKey)
	secrets := [][]byte{}
	if thread == NilID {
		for _, priv := range privateKeys {
			secrets = append(secrets, syncThreadSecret(priv))
		}
	} else if len(b.groupKeyChain(thread)) > 0 {
		secrets = b.groupThreadSecrets(thread)
	} else {
		var counterparty user
		err := b.database.Select("id", "public_ecdh_key").First(&counterparty, "id = ?", xor(thread, me.ID)).Error
		if err != nil {
			return nil
		}
		pubKeys := [][]byte{counterparty.PublicECDHKey}
		for _, oldPub := range b.contactPublicECDHKeysByUser()[counterparty.ID] {
			if !bytes.Equal(oldPub, counterparty.PublicECDHKey) {
				pubKeys = append(pubKeys, oldPub)
			}
		}
		for _, pub := range pubKeys {
			for _, priv := range privateKeys {
				secret, err := b.dmThreadSecret(priv, pub)
				if err != nil {
					continue
				}
				secrets = append(secrets, secret)
			}
		}
	}

	return mailboxLabels(secrets)
}

// What is inside a sealed frame: everything a recipient needs to handle it, and nothing the host needs to see
type sealedFrame struct {
	Type    uint16
	ID      ID
	Payload []byte
}

func sealedFrameAdditionalData(hostID ID) []byte {
	return append([]byte("bounce-sealed-frame"), hostID[:]...)
}

func mailboxEntryAdditionalData(label []byte) []byte {
	return append([]byte("bounce-mailbox-entry"), label...)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// Slots
//
// Every copy on a host occupies a slot, and a host keeps at most one owner frame per slot: a newer version replaces
// an older one, and an older one arriving late is dropped.  Drafts are the frames that need this.  A device saves a
// new draft frame every time the text changes, keeps only the newest per thread, and clears a thread with an empty
// draft; without slots a host would accumulate every version and hand all of them to a device catching up.  A
// draft's slot is derived from the user's sync secret and the thread, so every device of the user derives the same
// slot, the host cannot tell which thread it is, and nobody else can derive it at all.  The version is the draft's
// own timestamp, which is what devices already compare, so two devices that come online in either order converge
// on the newest draft without knowing of each other's copies.
//
// Every other frame carries sixteen random bytes as its slot.  That slot never matches another, so the rule never
// fires for them; it exists so that drafts are not the only frames with a slot, which would let the host tell which
// of its frames are drafts and when they were typed.  A random slot is an unused field, deliberately.

const slotSize = 16
const draftSlotInfo = "bounce-draft-slot"

// What a sealed copy carries besides its mailboxes
type copySettings struct {
	DeleteAt int64
	Expires  bool
	Slot     []byte
	Version  int64
}

func draftSlot(syncSecret []byte, thread ID) []byte {
	slot, err := hkdf.Key(sha256.New, syncSecret, thread[:], draftSlotInfo, slotSize)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error deriving draft slot")
	}
	return slot
}

func randomSlot() []byte {
	slot := make([]byte, slotSize)
	if _, err := rand.Read(slot); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error generating random slot")
	}
	return slot
}

// sealFrame produces the envelope a host stores for one copy of a frame: a fresh host ID, the frame sealed under a
// fresh DEK, and that DEK wrapped once per mailbox under a per-copy key salted with the host ID
func sealFrame(br broadcastable, secrets [][]byte, settings copySettings) (*encryptedFrame, error) {
	hostID := NewID()
	plaintext, err := msgpack.Marshal(sealedFrame{Type: br.getType(), ID: br.getID(), Payload: br.getPayload()})
	if err != nil {
		return nil, err
	}

	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}
	dekGCM, err := newGCM(dek)
	if err != nil {
		return nil, err
	}
	ciphertext := dekGCM.Seal(nil, []byte{}, plaintext, sealedFrameAdditionalData(hostID))

	entries := []mailboxEntry{}
	seen := map[string]bool{}
	for _, secret := range secrets {
		label := mailboxLabel(secret)
		if seen[string(label)] {
			continue
		}
		seen[string(label)] = true
		wrapGCM, err := newGCM(mailboxWrapKey(secret, hostID))
		if err != nil {
			return nil, err
		}
		entries = append(entries, mailboxEntry{
			Label:      label,
			Tag:        mailboxTag(secret, br.getID()),
			WrappedDEK: wrapGCM.Seal(nil, []byte{}, dek, mailboxEntryAdditionalData(label)),
		})
	}
	if len(entries) == 0 {
		return nil, errNothingToSealTo
	}

	slot := settings.Slot
	if len(slot) != slotSize {
		slot = randomSlot()
	}
	return &encryptedFrame{
		ID:        hostID,
		Payload:   ciphertext,
		DeleteAt:  settings.DeleteAt,
		Expires:   settings.Expires,
		Slot:      slot,
		Version:   settings.Version,
		Mailboxes: entries,
	}, nil
}

// open recovers a frame from what a host sends, using the mailbox the label belongs to
func (mi *mailboxIndex) open(er encryptedReceive) (frame, error) {
	var empty frame
	mb, ok := mi.lookup(er.Label)
	if !ok {
		return empty, errNoMailboxForLabel
	}
	wrapGCM, err := newGCM(mailboxWrapKey(mb.Secret, er.ID))
	if err != nil {
		return empty, err
	}
	dek, err := wrapGCM.Open(nil, []byte{}, er.WrappedDEK, mailboxEntryAdditionalData(er.Label))
	if err != nil {
		return empty, err
	}
	dekGCM, err := newGCM(dek)
	if err != nil {
		return empty, err
	}
	plaintext, err := dekGCM.Open(nil, []byte{}, er.Payload, sealedFrameAdditionalData(er.ID))
	if err != nil {
		return empty, err
	}
	var sf sealedFrame
	err = unmarshalMsgpack(plaintext, &sf)
	if err != nil {
		return empty, err
	}
	return frame{ID: sf.ID, Type: sf.Type, Payload: sf.Payload}, nil
}

// Sealed copies
//
// A host acks a stored copy by the random ID we gave that copy, so the sender remembers which frame each copy was
// for long enough to turn the host's ack into delivery tracking for the real frame.
type sealedCopy struct {
	host      string
	reference frameReference
	sealedAt  int64
}

var sealedCopies = map[ID]sealedCopy{}
var sealedCopiesMutex sync.Mutex

const sealedCopyMemorySeconds = int64(60 * 60)

func recordSealedCopy(hostID ID, host string, br broadcastable) {
	sealedCopiesMutex.Lock()
	defer sealedCopiesMutex.Unlock()
	now := time.Now().Unix()
	if len(sealedCopies) > 10000 {
		for id, copy := range sealedCopies {
			if now-copy.sealedAt > sealedCopyMemorySeconds {
				delete(sealedCopies, id)
			}
		}
	}
	sealedCopies[hostID] = sealedCopy{
		host:      host,
		reference: frameReference{FrameID: br.getID(), Type: br.getType()},
		sealedAt:  now,
	}
}

func sealedCopyReference(hostID ID, peer string) (frameReference, bool) {
	sealedCopiesMutex.Lock()
	defer sealedCopiesMutex.Unlock()
	copy, ok := sealedCopies[hostID]
	if !ok || (copy.host != "" && copy.host != peer) {
		return frameReference{}, false
	}
	delete(sealedCopies, hostID)
	return copy.reference, true
}

// forgetSealedCopy drops the record of a copy that was sealed but never sent
func forgetSealedCopy(hostID ID) {
	sealedCopiesMutex.Lock()
	defer sealedCopiesMutex.Unlock()
	delete(sealedCopies, hostID)
}

// The host side

// A mailbox request is how a device tells a host which mailboxes it can read.  The host answers with a reference
// offer of the frames in those mailboxes it has not delivered to this device, and pushes new ones as they arrive.
type mailboxRequest struct {
	Labels [][]byte
}

func (mr *mailboxRequest) getType() uint16 {
	return typeMailboxRequest
}

func (mr *mailboxRequest) getPayload() []byte {
	payload, err := msgpack.Marshal(mr)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal mailbox request")
	}
	return payload
}

// A label the owner of this encrypted device can read.  Frames from peers that have not proven they are the owner
// are only stored if they are addressed to one of these, so the host stays a store for its owner and not a dead
// drop for anyone.  Labels are long lived so the host can stay online indefinitely without its owner connecting.
type ownerMailbox struct {
	ID      ID     `gorm:"primary_key;"`
	Label   []byte `gorm:"uniqueIndex"`
	SavedAt int64
}

func (b *Bounce) peerLabels(peer string) map[string]bool {
	b.peerMailboxLabelsMutex.Lock()
	defer b.peerMailboxLabelsMutex.Unlock()
	labels := map[string]bool{}
	for label := range b.peerMailboxLabels[peer] {
		labels[label] = true
	}
	return labels
}

func (b *Bounce) peerCanReadLabel(peer string, label []byte) bool {
	b.peerMailboxLabelsMutex.Lock()
	defer b.peerMailboxLabelsMutex.Unlock()
	return b.peerMailboxLabels[peer][string(label)]
}

func (b *Bounce) ownerCanReadAnyLabel(labels [][]byte) bool {
	for start := 0; start < len(labels); start += mailboxLabelQueryBatch {
		batch := labels[start:min(start+mailboxLabelQueryBatch, len(labels))]
		var count int64
		err := b.database.Model(&ownerMailbox{}).Where("label IN ?", batch).Count(&count).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error checking owner mailboxes")
		}
		if count > 0 {
			return true
		}
	}
	return false
}

// A digest of the labels we last sent each encrypted device, so that the request is re-sent whenever the set of
// mailboxes we can read changes: a new contact, a new group or group key, or a sibling device.  Keyed by our own
// address as well as the peer, since tests run several engines in one process.
var mailboxRequestDigests = map[string][32]byte{}
var mailboxRequestDigestsMutex sync.Mutex

func (b *Bounce) clearMailboxRequestDigests() {
	addr := b.network.Address()
	if addr == "" {
		return
	}
	mailboxRequestDigestsMutex.Lock()
	for key := range mailboxRequestDigests {
		if strings.HasPrefix(key, addr) {
			delete(mailboxRequestDigests, key)
		}
	}
	mailboxRequestDigestsMutex.Unlock()
}

func (mi *mailboxIndex) digest() [32]byte {
	labels := mi.labels()
	sort.Slice(labels, func(i, j int) bool { return bytes.Compare(labels[i], labels[j]) < 0 })
	hasher := blake3.New()
	for _, label := range labels {
		hasher.Write(label)
	}
	var digest [32]byte
	copy(digest[:], hasher.Sum(nil))
	return digest
}

// sendMailboxRequest tells an encrypted device which mailboxes we can read that are relevant to its owner
func (b *Bounce) sendMailboxRequest(peer string) {
	owner := b.encryptedDeviceOwner(peer)
	if owner == NilID {
		return
	}
	b.sendMailboxRequestFrom(peer, b.mailboxIndexForOwner(owner))
}

func (b *Bounce) sendMailboxRequestFrom(peer string, index *mailboxIndex) {
	if len(index.all) == 0 {
		return
	}
	digest := index.digest()
	mailboxRequestDigestsMutex.Lock()
	mailboxRequestDigests[b.network.Address()+peer] = digest
	mailboxRequestDigestsMutex.Unlock()
	b.noteMailboxRequestSent(peer, digest)

	// A host takes no more than this many, in the order given, so log a warning if we ever exceed the cap rather
	// than silently leaving conversations out.
	labels := index.labels()
	if len(labels) > maximumMailboxLabelsPerPeer {
		log.WithFields(log.Fields{
			"peer":      peer,
			"mailboxes": len(labels),
			"limit":     maximumMailboxLabelsPerPeer,
		}).Warn("we can read more mailboxes than an encrypted device will take, asking for the first of them only")
		labels = labels[:maximumMailboxLabelsPerPeer]
	}
	b.sendDirect(peer, &mailboxRequest{Labels: labels})
}

// refreshMailboxRequests re-sends our mailboxes to every connected encrypted device whose view of them is stale.
// It runs with every peer audit, which follows adding users, joining groups and catching up, so a host learns about
// a new conversation shortly after we do rather than at the next connection.
func (b *Bounce) refreshMailboxRequests() {
	if b.encrypted {
		return
	}
	encryptedDeviceCacheMutex.Lock()
	hosts := make(map[string]ID, len(encryptedDeviceCache))
	for addr, owner := range encryptedDeviceCache {
		hosts[addr] = owner
	}
	encryptedDeviceCacheMutex.Unlock()

	indexesByOwner := map[ID]*mailboxIndex{}
	for addr, owner := range hosts {
		if owner == NilID || b.getRemoteDevice(addr).connectedSockets() == 0 {
			continue
		}
		index, ok := indexesByOwner[owner]
		if !ok {
			index = b.mailboxIndexForOwner(owner)
			indexesByOwner[owner] = index
		}
		digest := index.digest()
		mailboxRequestDigestsMutex.Lock()
		last, seen := mailboxRequestDigests[b.network.Address()+addr]
		mailboxRequestDigestsMutex.Unlock()
		if seen && last == digest {
			continue
		}
		go b.sendMailboxRequestFrom(addr, index)
	}
}

// registerOwnerMailboxes records the labels a peer has asked for as the owner's, once the peer has proven it is the
// owner, refreshing saved_at on existing labels so least-recently-requested labels can be evicted if the table ever
// exceeds maximumOwnerMailboxes.  The mailbox request and the proof race on a new connection, so this runs after
// either arrives.
func (b *Bounce) registerOwnerMailboxes(peer string) {
	if !b.peerIsOwner(peer) {
		return
	}
	labels := b.peerLabels(peer)
	if len(labels) == 0 {
		return
	}
	now := time.Now().Unix()
	rows := make([]ownerMailbox, 0, len(labels))
	for label := range labels {
		rows = append(rows, ownerMailbox{ID: NewID(), Label: []byte(label), SavedAt: now})
	}
	err := b.database.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "label"}},
		DoUpdates: clause.AssignmentColumns([]string{"saved_at"}),
	}).CreateInBatches(rows, mailboxLabelQueryBatch).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error saving owner mailboxes")
		return
	}

	var count int64
	if err := b.database.Model(&ownerMailbox{}).Count(&count).Error; err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error counting owner mailboxes")
		return
	}
	if count > int64(maximumOwnerMailboxes) {
		excess := int(count - int64(maximumOwnerMailboxes))
		var staleIDs []ID
		if err := b.database.Model(&ownerMailbox{}).Order("saved_at asc, rowid asc").Limit(excess).Pluck("id", &staleIDs).Error; err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Error("error finding stale owner mailboxes to evict")
			return
		}
		for start := 0; start < len(staleIDs); start += mailboxLabelQueryBatch {
			batch := staleIDs[start:min(start+mailboxLabelQueryBatch, len(staleIDs))]
			if err := b.database.Where("id IN ?", batch).Delete(&ownerMailbox{}).Error; err != nil {
				log.WithFields(log.Fields{
					"error": err.Error(),
				}).Error("error evicting stale owner mailboxes")
				return
			}
		}
	}
}

func (b *Bounce) handleMailboxRequest(peer string, payload []byte, _ bool) (broadcastable, bool) {
	var request mailboxRequest
	err := unmarshalMsgpack(payload, &request)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling mailbox request")
		return nil, false
	}

	labels := map[string]bool{}
	for _, label := range request.Labels {
		if len(labels) >= maximumMailboxLabelsPerPeer {
			log.WithFields(log.Fields{
				"peer":      peer,
				"mailboxes": len(request.Labels),
			}).Warn("peer asked for more mailboxes than it may, ignoring the rest")
			break
		}
		if len(label) == mailboxLabelSize {
			labels[string(label)] = true
		}
	}
	b.peerMailboxLabelsMutex.Lock()
	if b.peerMailboxLabels == nil {
		b.peerMailboxLabels = map[string]map[string]bool{}
	}
	b.peerMailboxLabels[peer] = labels
	b.peerMailboxLabelsMutex.Unlock()

	// If this is the owner, remember these labels as the owner's, so frames addressed to them can be accepted
	// from anyone
	b.registerOwnerMailboxes(peer)

	go b.sendDirect(peer, b.hostOfferFor(peer))
	go b.sendEncryptedStorageReferenceOffer(peer)
	return nil, false
}

// peerIsOwner reports whether a peer has proven, through the reference offer challenge, that it holds the key of
// this encrypted device's owner
func (b *Bounce) peerIsOwner(peer string) bool {
	peerUserKeyMutex.Lock()
	key, ok := peerUserKeys[peer]
	peerUserKeyMutex.Unlock()
	if !ok {
		return false
	}
	var au authorizedUser
	err := b.database.Take(&au, "public_key = ?", key).Error
	return err == nil
}

// hostOfferFor builds the reference offer of the frames in the peer's mailboxes that we have not delivered to it, in
// the order they arrived here.  Like any reference offer it names at most maximumReferencesPerOffer frames and is
// flagged Incomplete when it left some out; the peer asks for the next part once it has drained this one, and the
// offer regenerated then leaves out what was delivered in between.
func (b *Bounce) hostOfferFor(peer string) *referenceOffer {
	labels := b.peerLabels(peer)
	offer := &referenceOffer{ID: NewID(), References: []frameReference{}}
	if len(labels) == 0 {
		return offer
	}
	labelList := make([][]byte, 0, len(labels))
	for label := range labels {
		labelList = append(labelList, []byte(label))
	}

	type offerRow struct {
		ID      ID
		SavedAt int64
		RowID   int64
	}
	seen := map[ID]offerRow{}
	for start := 0; start < len(labelList); start += mailboxLabelQueryBatch {
		batch := labelList[start:min(start+mailboxLabelQueryBatch, len(labelList))]
		var rows []offerRow
		err := b.database.
			Model(&encryptedFrame{}).
			Select("encrypted_frames.id AS id, encrypted_frames.saved_at AS saved_at, encrypted_frames.rowid AS row_id").
			Joins("JOIN mailbox_entries ON mailbox_entries.encrypted_frame_id = encrypted_frames.id").
			Joins("LEFT JOIN delivery_records ON delivery_records.frame_id = encrypted_frames.id AND delivery_records.destination = ? AND delivery_records.frame_type = ?", peer, typeEncryptedFrame).
			Where("mailbox_entries.label IN ? AND delivery_records.id IS NULL", batch).
			Group("encrypted_frames.id").
			Order("encrypted_frames.saved_at asc, encrypted_frames.rowid asc").
			Limit(maximumReferencesPerOffer + 1).
			Scan(&rows).Error
		if err != nil {
			log.WithFields(log.Fields{
				"error": err.Error(),
			}).Fatal("database error building mailbox offer")
		}
		for _, r := range rows {
			if _, exists := seen[r.ID]; !exists {
				seen[r.ID] = r
			}
		}
	}

	ordered := make([]offerRow, 0, len(seen))
	for _, r := range seen {
		ordered = append(ordered, r)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].SavedAt != ordered[j].SavedAt {
			return ordered[i].SavedAt < ordered[j].SavedAt
		}
		return ordered[i].RowID < ordered[j].RowID
	})
	if len(ordered) > maximumReferencesPerOffer {
		ordered = ordered[:maximumReferencesPerOffer]
		offer.Incomplete = true
	}
	for _, r := range ordered {
		offer.References = append(offer.References, frameReference{FrameID: r.ID, Type: typeEncryptedFrame})
	}
	return offer
}

// mailboxEntryFor finds the entry of a stored frame that the peer can read, if any
func (b *Bounce) mailboxEntryFor(peer string, ef encryptedFrame) (mailboxEntry, bool) {
	for _, entry := range ef.Mailboxes {
		if b.peerCanReadLabel(peer, entry.Label) {
			return entry, true
		}
	}
	return mailboxEntry{}, false
}
