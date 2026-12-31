package chat

import (
	"crypto/rand"
	"fmt"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/cretz/bine/torutil"
	"github.com/cretz/bine/torutil/ed25519"
)

// =============================================================================
// BNC-01 CONSOLIDATED REGRESSION SUITE
// =============================================================================
//
// WHAT BNC-01 IS
//
//   insertUpdateGroupIntoStack (chat/canonical_stack.go) decides "this frame was
//   signed by a device belonging to the claimed Actor" with a single map lookup:
//
//       if cs.addressMap[ug.Signer] != ug.Actor { return }   // canonical_stack.go:99
//
//   An attacker who can make cs.addressMap[attackerOnion] == victimUserID — or,
//   strictly worse, plant a persisted devices row {address: attackerOnion,
//   user_id: victimID} — signs updateGroup frames with their OWN key, sets
//   Actor = victimUserID, and clears every admin-only branch of
//   stateChangeAllowed (chat/group_state.go). A planted devices row is worse than
//   a transient addressMap entry because signedByUser (chat/signed_container.go)
//   reads the same table, so the attacker is treated as the victim engine-wide —
//   direct messages included.
//
//   BNC-01 is the family of routes that reach either of those two states. This
//   suite covers nine of them (A1..A9). They share one root cause but land in
//   four different writers:
//
//     * handleAddUser's carried-device writes       (chat/add_user.go)
//     * createNewUserIfNeeded / writeGroupConsensus (chat/consensus_store.go)
//     * the invite branch of insertUpdateGroupIntoStack (chat/canonical_stack.go)
//     * the deferred end-of-batch write in catch-up (chat/catch_up.go)
//
// THE CONVENTION — READ THIS BEFORE INTERPRETING A RESULT
//
//   Every test in this suite asserts the SECURITY PROPERTY, never the exploit.
//
//       A FAILING test means the vulnerability is LIVE.
//       A PASSING test means the vulnerability is FIXED.
//
//   The suite is GREEN exactly when every avenue it covers is CLOSED. "Make the
//   tests pass" and "fix BNC-01 on A1..A9" are the same instruction. Do not "fix" a
//   failure by weakening an assertion — every assertion here has been teeth-checked
//   in both directions (it flips when a hand-applied fix is added, and flips back
//   when it is reverted), and any assertion found to be inert in both directions
//   has been deleted rather than left in place looking like coverage.
//
//   GREEN IS NOT A COMPLETENESS PROOF. Only the strong direction is demonstrated:
//   green REQUIRES all four independent fixes, and reverting any one of them turns
//   its group red. Green does NOT show that no further route to the same primitive
//   exists — this suite is a lower bound on the BNC-01 attack surface, enumerated
//   by hand. A route discovered later is a new test to add here, not evidence that
//   these were wrong. The one known-open gap of this kind is recorded explicitly:
//   see TestBNC01_A7_RealVictimDurableImpersonation_Unreachable.
//
//   Where the impact is consensus state, the assertion is made on PERSISTED rows
//   after a cold reloadGroupConsensus (see bnc01ColdReloadStack /
//   bnc01ColdReloadState below), never on live in-memory groupState. cs.addressMap
//   after a cold reload is a deterministic projection of the persisted
//   group_creations / update_groups / devices rows, so reading it there is reading
//   what survives a process restart.
//
// AVENUE TABLE — every avenue below is CLOSED. Each row is now a regression
// guard: it PASSES today and must keep passing.
//
//   ID  Avenue                              Writer                  Status
//   --  ----------------------------------  ----------------------  ---------------
//   A1  addUser existing-device claim       add_user.go             FIXED (regression)
//   A2  addUser incremental write / plant   add_user.go             FIXED
//   A3  createNewUserIfNeeded plant         consensus_store.go      FIXED
//   A4  ROUTE-F: non-admin member invite    consensus_store.go      FIXED
//   A5  device rebind / silent contact cut  consensus_store.go      FIXED
//   A6  peer-triggerable process kill       consensus_store.go      FIXED
//   A7  invite branch poisons addressMap    canonical_stack.go      FIXED
//   A8  catch-up confirmation laundering    catch_up.go             FIXED
//   A9  original audit payload shape        device_group.go         FIXED (regression)
//
//   What closed each:
//
//     A1        handleAddUser rejects a listed device which exists locally under
//               a different user_id.
//     A2        handleAddUser validates the whole claimed sync group before writing
//               any device, so a rejected addUser leaves nothing behind.
//     A3 A4     hasValidDeviceGroup merges the user's persisted devices (by address)
//               before validating, so a payload describing a device group that
//               shares nothing with the one already on file is rejected.
//     A5 A6     Omit("Devices") on createNewUserIfNeeded's Create(&u), removing
//               GORM's implicit association upsert; the remaining error path is
//               Error + return false rather than log.Fatal.
//     A7 A8     addressMap/revokedMap became a projection of canonical history,
//               rebuilt by recomputeDeviceMaps.
//     A9        9dd923d — hasValidDeviceGroup rejects any device whose
//               dev.UserID != u.ID.
//
//   A7 IS TWO DEFECTS, NOT ONE, AND THEY NEED DIFFERENT FIXES:
//
//     A7(a)(b)(c)  a REJECTED invite still writes the binding. Closed by the
//                  canonical-history projection below, which also closes A8. Note
//                  that a narrow authorization gate on the address-map write would
//                  ALSO have closed these three and A8 — and would have left the
//                  rollback asymmetry open. That is why they stay listed apart.
//     A7 rollback  an ALLOWED, APPLIED invite binds legitimately and is then popped
//     asymmetry    back out of canonical history by the confirmed-conflict resolver,
//                  which restores cs.history and nothing else. The gate above does
//                  NOT close this — the invite passes it. Closed by making
//                  addressMap and revokedMap a projection of canonical history,
//                  unwound on pop/restore. See TestBNC01_A7_RollbackAsymmetry.
//
//   The precondition lines on each test say exactly what the attacker must BE and
//   what the attacker must KNOW. Read them before ranking severity: several of
//   these are member- or contact-only, not "any stranger on the network". In
//   particular a group ID is the blake3 hash of the group-creation blob and is
//   never published to non-members, and handleAddUser (add_user.go:212) requires
//   the frame to name the receiver's own user ID.
//
//   One A7 shape — durable impersonation of a REAL established contact — is
//   shipped as an explicit t.Skip because its premise is not protocol-reachable
//   (it requires hand-deleting the victim's device rows, and nothing in chat/
//   ever deletes one). See TestBNC01_A7_RealVictimDurableImpersonation_Unreachable.
//
// FILE LAYOUT
//
//   Everything lives in this one file, in avenue order: the doc and every shared
//   helper first, then A1..A9, then the Gap-1 regression.
//
//   All shared helpers are prefixed bnc01 and defined exactly once, here.
//   Nothing from fixture_test.go is redefined.
//
// =============================================================================

// -----------------------------------------------------------------------------
// Attacker identities
// -----------------------------------------------------------------------------

// bnc01Onion is an attacker-controlled onion keypair. Its address and signatures
// are indistinguishable, to the engine, from any real peer's. Unlike newTestnet()
// it is NOT registered in the fixture's global hosts map, so the engine can never
// dial it — used where the attack must not depend on reachability.
type bnc01Onion struct {
	pub         ed25519.PublicKey
	priv        ed25519.PrivateKey
	sigGen      uint32
	pubSignKey  []byte
	privSignKey []byte
	deviceID    ID
}

func bnc01NewOnion() *bnc01Onion {
	kp, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	sigGen, pubSign, privSign, err := generateSigningKey()
	if err != nil {
		panic(err)
	}
	return &bnc01Onion{
		pub:         kp.PublicKey(),
		priv:        kp.PrivateKey(),
		sigGen:      sigGen,
		pubSignKey:  pubSign,
		privSignKey: privSign,
		deviceID:    deviceIDFromSigningKey(sigGen, pubSign),
	}
}

func (o *bnc01Onion) addr() string { return torutil.OnionServiceIDFromV3PublicKey(o.pub) }

func (o *bnc01Onion) id() ID { return o.deviceID }

func (o *bnc01Onion) sign(b []byte) []byte { return ed25519.Sign(o.priv, b) }

func (o *bnc01Onion) signDevice(msg []byte, context string) []byte {
	sig, err := signWithDeviceKey(o.sigGen, o.privSignKey, msg, context)
	if err != nil {
		panic(err)
	}
	return sig
}

func (o *bnc01Onion) carriedAddListener() []byte {
	ts := time.Now().Unix()
	consent := o.sign(listenerNetworkConsentHash(o.deviceID, "testnet", o.addr(), ts))
	payloadBytes, err := msgpack.Marshal(addListenerPayload{
		Network:          "testnet",
		Address:          o.addr(),
		NetworkSignature: consent,
	})
	if err != nil {
		panic(err)
	}
	ud := updateDevice{SignedContentFrame: wire.SignedContentFrame{Signer: o.deviceID,
		Nonce: newNonce()}, Target: o.deviceID,
		Type:      updateDeviceTypeAddListener,
		Data:      payloadBytes,
		Timestamp: ts,
	}
	ud.ID = ud.generateID()
	orig, err := msgpack.Marshal(&ud)
	if err != nil {
		panic(err)
	}
	algo, ok := signatureAlgorithm(o.sigGen)
	if !ok {
		panic("unknown signature generation")
	}
	rawSig, err := algo.Sign(o.privSignKey, typeUpdateDevice, orig)
	if err != nil {
		panic(err)
	}
	return marshalSignedFrameBlob(&signature{
		FrameType: typeUpdateDevice,
		Version:   o.sigGen,
		DeviceID:  o.deviceID,
		Data:      rawSig,
		Payload:   orig,
	})
}

// -----------------------------------------------------------------------------
// Frame construction
// -----------------------------------------------------------------------------

func deliverFrame(dst *Bounce, peer ID, f frame, catchUp bool) (broadcastable, bool) {
	sig, ok, _ := dst.resolveIncomingSignature(f.Type, f.SignatureVersion, f.Payload, f.SignatureData, catchUp)
	if !ok {
		return nil, false
	}
	handler, exists := dst.getHandlers(dst.encrypted)[f.Type]
	if !exists {
		return nil, false
	}
	return handler(peer, f.Payload, sig, catchUp)
}

func bnc01SignedByUser(b *Bounce, deviceID, userID ID) bool {
	_, _, ownerID, identityKnown, keyKnown := b.lookupDeviceSigningKeyAndOwner(deviceID)
	if !keyKnown || !identityKnown || ownerID != userID {
		return false
	}
	dev, ok := b.getDeviceByID(deviceID)
	return ok && dev.RevokedAt == 0
}

func bnc01SignWireData(sigGen uint32, privKey []byte, devID ID, frameType uint16, payload []byte) (uint32, []byte) {
	algo, ok := signatureAlgorithm(sigGen)
	if !ok {
		panic("unknown signature generation")
	}
	rawSig, err := algo.Sign(privKey, frameType, payload)
	if err != nil {
		panic(err)
	}
	sigData := make([]byte, len(ID{})+len(rawSig))
	copy(sigData[:len(ID{})], devID[:])
	copy(sigData[len(ID{}):], rawSig)
	return sigGen, sigData
}

// bnc01OnionFrame signs an updateGroup with an arbitrary attacker-held device key and
// returns a wire frame carrying the payload and header signature.
func bnc01OnionFrame(o *bnc01Onion, ug *updateGroup) frame {
	ug.Signer = o.id()
	ug.ID = ug.generateID()
	op, err := msgpack.Marshal(ug)
	if err != nil {
		panic(err)
	}
	ver, sigData := bnc01SignWireData(o.sigGen, o.privSignKey, o.id(), typeUpdateGroup, op)
	return frame{
		ID:               ug.ID,
		Type:             typeUpdateGroup,
		Payload:          op,
		SignatureVersion: ver,
		SignatureData:    sigData,
	}
}

// bnc01TestnetFrame signs an updateGroup with a bare testnet identity — an
// attacker device that IS registered in the fixture network.
func bnc01TestnetFrame(n *testnet, ug *updateGroup) frame {
	ug.Signer = n.deviceID
	ug.ID = ug.generateID()
	op, err := msgpack.Marshal(ug)
	if err != nil {
		panic(err)
	}
	ver, sigData := bnc01SignWireData(n.sigGen, n.privSignKey, n.deviceID, typeUpdateGroup, op)
	return frame{
		ID:               ug.ID,
		Type:             typeUpdateGroup,
		Payload:          op,
		SignatureVersion: ver,
		SignatureData:    sigData,
	}
}

// bnc01BounceFrame signs an updateGroup with a real *Bounce instance's device
// key. Used when the attacker is a legitimate (or formerly legitimate) member, so
// the canonical_stack.go actor guard is satisfied honestly.
func bnc01BounceFrame(b *Bounce, ug *updateGroup) frame {
	ug.Signer = b.localDeviceID
	ug.ID = ug.generateID()
	op, err := msgpack.Marshal(ug)
	if err != nil {
		panic(err)
	}
	sig := b.signFrame(typeUpdateGroup, op)
	return testFrameFromSig(ug.ID, sig)
}

// bnc01RawFrame signs an arbitrary (non-updateGroup) payload with a testnet key —
// used to deliver forged direct messages from an attacker device.
func bnc01RawFrame(n *testnet, payload []byte) frame {
	ver, sigData := bnc01SignWireData(n.sigGen, n.privSignKey, n.deviceID, typeDirectMessage, payload)
	return frame{
		Type:             typeDirectMessage,
		Payload:          payload,
		SignatureVersion: ver,
		SignatureData:    sigData,
	}
}

// bnc01GroupCreationFrame wraps an already-built groupCreation and its signature into a wire frame.
func bnc01GroupCreationFrame(gc groupCreation, sig *signature) frame {
	return testFrameFromSig(gc.ID, sig)
}

// bnc01BuildUG builds and signs an updateGroup with a real *Bounce key, caching its
// signature in memory so it can be delivered with deliverStored/testFrameFor or copied
// into a database with bnc01CopySignature without polluting b.database.
func bnc01BuildUG(b *Bounce, actor, target ID, ts int64, typ uint16, data []byte) *updateGroup {
	ug := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Signer: b.localDeviceID,
		Nonce: newNonce()}, Actor: actor,
		Target:    target,
		Timestamp: ts,
		Type:      typ,
		Data:      data,
	}
	ug.ID = ug.generateID()
	sig := testSignStruct(b, typeUpdateGroup, ug)
	testCacheSig(ug.ID, sig)
	return ug
}

func bnc01CopySignature(t *testing.T, dst, src *Bounce, frameID ID, frameType uint16) {
	t.Helper()
	sig, ok := src.loadSignature(frameID, frameType)
	if !ok {
		sig, ok = testCachedSig(frameID)
	}
	if !ok {
		t.Fatalf("missing signature for frame %s type %d", frameID, frameType)
	}
	sigCopy := *sig
	sigCopy.ID = NilID
	if err := saveSignature(dst.database, &sigCopy, frameID); err != nil {
		t.Fatalf("saving copied signature: %v", err)
	}
}

// -----------------------------------------------------------------------------
// Payload construction
// -----------------------------------------------------------------------------

// bnc01Original builds an original device with no introduction. Pass includeSelfSig=false
// only when the test deliberately exercises a missing self-signature.
func bnc01Original(owner ID, key *bnc01Onion, timestamp int64, includeSelfSig ...bool) device {
	d := device{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, UserID: owner,
		SignatureGeneration: key.sigGen,
		PublicSigningKey:    key.pubSignKey,
		Listeners:           []listener{{ID: NewID(), DeviceID: key.id(), Timestamp: timestamp, Network: "testnet", Address: key.addr()}},
		CarriedAddListeners: [][]byte{key.carriedAddListener()},
		Timestamp:           timestamp,
	}
	d.ID = d.generateID()
	if len(includeSelfSig) == 0 || includeSelfSig[0] {
		d.SelfSignature = key.signDevice(deviceSelfSignatureDigest(d), deviceSelfSignatureContext)
	}
	return d
}

func bnc01OriginalFromTestnet(owner ID, n *testnet, timestamp int64, includeSelfSig ...bool) device {
	d := device{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, UserID: owner,
		SignatureGeneration: n.sigGen,
		PublicSigningKey:    n.pubSignKey,
		Listeners:           []listener{{ID: NewID(), DeviceID: n.deviceID, Timestamp: timestamp, Network: n.Name(), Address: n.Address()}},
		CarriedAddListeners: [][]byte{n.carriedAddListener()},
		Timestamp:           timestamp,
	}
	d.ID = d.generateID()
	if len(includeSelfSig) == 0 || includeSelfSig[0] {
		d.SelfSignature = n.signAsDevice(deviceSelfSignatureDigest(d), deviceSelfSignatureContext)
	}
	return d
}

func bnc01OriginalFromBounce(owner ID, b *Bounce, timestamp int64) device {
	devID := b.localDeviceID
	d := device{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, UserID: owner,
		SignatureGeneration: b.localSigGen,
		PublicSigningKey:    b.localPublicSignKey,
		Listeners:           []listener{{ID: NewID(), DeviceID: devID, Timestamp: timestamp, Network: b.network.Name(), Address: b.network.Address()}},
		CarriedAddListeners: b.carriedAddListenersFor(devID),
		Timestamp:           timestamp,
	}
	d.ID = d.generateID()
	b.signDevice(&d)
	return d
}

// bnc01SyntheticUser builds a synthetic user whose ID is derived from its self-signed original device.
func bnc01SyntheticUser(name string, key *bnc01Onion, timestamp int64) user {
	d := device{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, SignatureGeneration: key.sigGen,
		PublicSigningKey:    key.pubSignKey,
		Listeners:           []listener{{ID: NewID(), DeviceID: key.id(), Timestamp: timestamp, Network: "testnet", Address: key.addr()}},
		CarriedAddListeners: [][]byte{key.carriedAddListener()},
		Timestamp:           timestamp,
	}
	d.ID = d.generateID()
	uid := generateUserID(d.Nonce, d.ID)
	d.UserID = uid
	d.SelfSignature = key.signDevice(deviceSelfSignatureDigest(d), deviceSelfSignatureContext)
	return user{ID: uid, Name: name, Devices: []device{d}}
}

func bnc01InvitePayload(userID, devOwner ID, key *bnc01Onion, includeSelfSig ...bool) []byte {
	u := user{ID: userID, Name: "Invitee", Devices: []device{bnc01Original(devOwner, key, 0, includeSelfSig...)}}
	b, err := msgpack.Marshal(u)
	if err != nil {
		panic(err)
	}
	return b
}

func bnc01InvitePayloadTestnet(userID, devOwner ID, n *testnet, includeSelfSig ...bool) []byte {
	u := user{ID: userID, Name: "Invitee", Devices: []device{bnc01OriginalFromTestnet(devOwner, n, 0, includeSelfSig...)}}
	b, err := msgpack.Marshal(u)
	if err != nil {
		panic(err)
	}
	return b
}

// bnc01MarshalUser marshals a real user (with its device group and carried listeners) for use as
// inviteUser Data, round-tripping it exactly as the wire would.
func bnc01MarshalUser(b *Bounce) []byte {
	u, ok := b.currentUser()
	if !ok {
		panic("no current user")
	}
	b.attachUserDeviceListeners(&u)
	var out user
	raw, _ := msgpack.Marshal(u)
	msgpack.Unmarshal(raw, &out)
	data, err := msgpack.Marshal(out)
	if err != nil {
		panic(err)
	}
	return data
}

// bnc01ForgeInvite builds a signed inviteUser update in which `actor` (their real
// id, their real key) invites `invitee` into `groupID`, carrying `dev` as that
// user's sole device.
func bnc01ForgeInvite(actor *Bounce, groupID, invitee ID, dev device) frame {
	return bnc01BounceFrame(actor, &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: actor.currentUserID(),
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeInviteUser,
		Data:      bnc01MarshalForgedUser(invitee, dev),
	})
}

func bnc01MarshalForgedUser(id ID, dev device) []byte {
	b, err := msgpack.Marshal(user{ID: id, Devices: []device{dev}})
	if err != nil {
		panic(err)
	}
	return b
}

// bnc01Confirmation builds a confirmation of an updateGroup, signed by `signer`.
func bnc01Confirmation(signer *Bounce, ugID, target ID) *confirmation {
	c := confirmation{SignedContentFrame: wire.SignedContentFrame{Signer: signer.localDeviceID,
		Nonce: newNonce()}, UpdateGroupID: ugID,
		Destination: target,
		Author:      signer.currentUserID(),
		Timestamp:   time.Now().Unix(),
	}
	c.ID = c.generateID()
	sig := testSignStruct(signer, typeConfirmation, &c)
	testCacheSig(c.ID, sig)
	return &c
}

// -----------------------------------------------------------------------------
// Persisted-state inspection
// -----------------------------------------------------------------------------

// bnc01ColdReload drops the in-memory consensus stack and rebuilds it purely from
// persisted rows, mimicking a process restart. Every consensus assertion in this
// suite runs after this, so nothing is judged on transient in-memory state.
func bnc01ColdReload(t *testing.T, b *Bounce, groupID ID) {
	t.Helper()
	b.consensusStore.Lock()
	delete(b.consensusStore.groups, groupID)
	b.consensusStore.Unlock()
	if err := b.reloadGroupConsensus(groupID); err != nil {
		t.Fatalf("cold reloadGroupConsensus for %s: %v", groupID, err)
	}
}

// bnc01ColdReloadStack cold-reloads and returns the rebuilt canonical stack, whose
// addressMap reflects only what is on disk.
func bnc01ColdReloadStack(t *testing.T, b *Bounce, groupID ID) *canonicalStack {
	t.Helper()
	bnc01ColdReload(t, b, groupID)
	cs, err := b.currentGroupStack(groupID)
	if err != nil {
		t.Fatalf("currentGroupStack after cold reload for %s: %v", groupID, err)
	}
	return cs
}

// bnc01ColdReloadState cold-reloads and returns the rebuilt group state.
func bnc01ColdReloadState(t *testing.T, b *Bounce, groupID ID) groupState {
	t.Helper()
	bnc01ColdReload(t, b, groupID)
	st, err := b.currentGroupState(groupID)
	if err != nil {
		t.Fatalf("currentGroupState after cold reload for %s: %v", groupID, err)
	}
	return st
}

// bnc01InHistory reports whether an update id made it into the canonical (applied)
// history of the rebuilt stack.
//
// Takes b.consensusStore, and so do bnc01StackTop and bnc01AddressMapGet below. Every
// read of a canonicalStack from the test goroutine must hold that lock: the engines
// created by createUsersAndGroups are still live while assertions run, and a frame
// handler can be inside reloadGroupConsensusSince writing cs.history
// (consensus_store.go:117) or replacing cs.addressMap/cs.revokedMap
// (canonical_stack.go:124) under this same lock. currentGroupStack hands the stack
// pointer out past the lock, so nothing protects these reads automatically.
//
// Do not call these helpers with the lock already held; they do not nest.
func bnc01InHistory(b *Bounce, cs *canonicalStack, id ID) bool {
	b.consensusStore.Lock()
	defer b.consensusStore.Unlock()

	for _, gs := range cs.history {
		if gs.ug.ID == id {
			return true
		}
	}
	return false
}

// bnc01StackTop reads the top of the stack under the consensus store lock.
func bnc01StackTop(b *Bounce, cs *canonicalStack) (groupState, error) {
	b.consensusStore.Lock()
	defer b.consensusStore.Unlock()

	return cs.top()
}

// bnc01AddressMapGet reads one addressMap entry under the consensus store lock.
func bnc01AddressMapGet(b *Bounce, cs *canonicalStack, deviceID ID) ID {
	b.consensusStore.Lock()
	defer b.consensusStore.Unlock()

	return cs.addressMap[deviceID]
}

// -----------------------------------------------------------------------------
// Fixture plumbing
// -----------------------------------------------------------------------------

// bnc01DrainCloser is a no-op now that Quit is emitted onto the non-blocking event stream.
func bnc01DrainCloser(b *Bounce) {}

// bnc01NewUser is newBounceUser plus the cleanup newBounceUser does not register.
// createUsersAndGroups shuts its three instances down and removes their config
// directories on t.Cleanup; a bare newBounceUser call inside a test does neither,
// leaving a live engine (with its goroutines, database handles and PID file) and a
// config directory on disk for the rest of the run. Every extra instance this suite
// creates goes through here.
func bnc01NewUser(t *testing.T, name string) *Bounce {
	t.Helper()
	b := newBounceUser(name)
	t.Cleanup(func() {
		b.Shutdown()
		os.RemoveAll(b.platform.ConfigDirectory)
	})
	return b
}

// bnc01ContactsNoGroup builds three engines that know each other as CONTACTS and
// share NO group: no groupCreation and no updateGroup row exists on any of them.
// createUsersAndGroups cannot provide this — it always establishes a shared group —
// so any test whose stated precondition is "no shared group" has to start here
// instead, or its header is describing a different test than the one that runs.
func bnc01ContactsNoGroup(t *testing.T) (me, alice, bob *Bounce) {
	t.Helper()
	me = bnc01NewUser(t, "Me")
	alice = bnc01NewUser(t, "Alice")
	bob = bnc01NewUser(t, "Bob")

	// Seed each engine with the others as contacts, exactly the way
	// createUsersAndGroups does: round-trip the profile through msgpack (so the
	// stored row is the wire shape, devices included) and mark the connection
	// desired.
	seed := func(dst *Bounce, srcs ...*Bounce) {
		t.Helper()
		for _, src := range srcs {
			profile, ok := src.currentUser()
			if !ok {
				t.Fatalf("contact %s has no current user", src.platform.ConfigDirectory)
			}
			src.attachUserDeviceListeners(&profile)
			raw, err := msgpack.Marshal(profile)
			if err != nil {
				t.Fatalf("marshalling contact: %v", err)
			}
			var u user
			if err := msgpack.Unmarshal(raw, &u); err != nil {
				t.Fatalf("unmarshalling contact: %v", err)
			}
			seedCarriedUser(t, dst, u)
			dst.UserConnectionDesired(u.ID)
		}
	}
	seed(me, alice, bob)
	seed(alice, me, bob)
	seed(bob, me, alice)

	return
}

// bnc01EstablishGroup lays down prior legitimate history: a fresh group created by
// `creator` with `target` invited into it. Returns the group id. This is setup, not
// attack traffic.
func bnc01EstablishGroup(t *testing.T, target, creator *Bounce, name string) ID {
	t.Helper()
	creatorDevID := creator.localDeviceID

	h, hSig := creator.createGroupCreation(NewGroup{Name: name})

	targetBytes := bnc01MarshalUser(target)
	deliverFrame(target, creatorDevID, bnc01BounceFrame(creator, &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: creator.currentUserID(),
		Target:    h.ID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeInviteUser,
		Data:      targetBytes,
	}), false)
	deliverFrame(target, creatorDevID, bnc01GroupCreationFrame(h, hSig), false)
	return h.ID
}

// BNC-01 suite — the addUser avenues (A1, A2). See the suite header above for the
// convention: a FAILING test means the vulnerability is LIVE.
//
//   A1  addUser existing-device claim.       STATUS: FIXED (regression guard)
//   A2  addUser incremental write / plant.   STATUS: FIXED (regression guard)
//
// handleAddUser (chat/add_user.go) is one of the frame handlers that can write
// devices rows, so a crafted addUser is a BNC-01 plant primitive: a planted row
// {address: attackerOnion, user_id: victimID} makes cs.addressMap[attackerOnion]
// == victimID on the next cold rebuild, which is exactly what the actor guard at
// canonical_stack.go:99 trusts.

// bnc01BuildAddUser assembles a fully signature-valid addUser frame from an
// (offer, requester) user pair and the onions that sign for each side. Individual
// tests choose whether those devices and device groups are otherwise acceptable.
func bnc01BuildAddUser(t *testing.T, offerUser, requesterUser user, offerOnion, requesterOnion *bnc01Onion) []byte {
	t.Helper()
	offerBytes, err := msgpack.Marshal(offerUser)
	if err != nil {
		t.Fatalf("marshal offer user: %v", err)
	}
	requesterBytes, err := msgpack.Marshal(requesterUser)
	if err != nil {
		t.Fatalf("marshal requester user: %v", err)
	}
	au := addUser{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, Xor: xor(offerUser.ID, requesterUser.ID),
		Timestamp:       time.Now().Unix(),
		OfferUser:       offerBytes,
		RequesterUser:   requesterBytes,
		OfferDevice:     offerOnion.id(),
		RequesterDevice: requesterOnion.id(),
	}
	digest := addUserSignatureDigest(au.Nonce, au.Timestamp, au.OfferUser, au.RequesterUser, au.OfferDevice, au.RequesterDevice, au.DMKeyData)
	au.RequesterSignature = requesterOnion.signDevice(digest, deviceAddUserContext)
	au.OfferSignature = offerOnion.signDevice(digest, deviceAddUserContext)
	au.ID = au.generateID()
	payload, err := msgpack.Marshal(&au)
	if err != nil {
		t.Fatalf("marshal addUser: %v", err)
	}
	return payload
}

// ===========================================================================
// A1 — addUser existing-device claim. STATUS: FIXED.
// ===========================================================================

// TestBNC01_A1_ExistingDeviceClaimRejected
//
// Avenue:        A1 (addUser existing-device claim)
// Attacker:      a known contact (Bob) that the victim (Alice) already peers with
// Frames:        1 addUser
// Preconditions — what must be TRUE: Alice already holds a devices row for Bob's
// onion (real peering).
// Preconditions — what the attacker must KNOW: Alice's user ID. handleAddUser
// requires one side of the frame to be the receiver herself (add_user.go:212,
// "add user does not contain us and someone else"), so this is not reachable by a
// stranger who only knows Alice's onion address; it needs a contact or co-member.
// Status:        FIXED — handleAddUser rejects a listed device that exists locally
// under a different user_id.
// Mechanism:     Attacker builds myUser = {ID: aliceID, Devices:[{Address: bobOnion
// (his own, already known to Alice), UserID: aliceID}]} and a fresh
// counterparty. The old existence-only check skipped Bob's already-known onion
// instead of rejecting, letting the forged addUser be accepted and persist the
// friendship. The ownership guard rejects it.
// Security property: an addUser that lists a device owned by another user as the
// receiver's own sync device MUST be rejected and MUST NOT persist the friendship.
//
// NOTE ON WHAT IS *NOT* ASSERTED: this test does not assert that Bob's device row
// still belongs to Bob. That assertion is inert on this route in both directions —
// the pre-guard code SKIPPED a device it already knew rather than rebinding it,
// so the rebind it would guard against never happened even when A1 was live. An
// assertion that cannot fail on the vulnerable tree proves nothing about the fixed
// one, so it was removed rather than shipped as apparent coverage. The rebind
// primitive itself is real, but it is reached through createNewUserIfNeeded, and
// it is covered by TestBNC01_DeviceRebindSilentCut (A5).
func TestBNC01_A1_ExistingDeviceClaimRejected(t *testing.T) {
	t.Parallel()
	_, alice, bob, _ := createUsersAndGroups(t)

	aliceID := alice.currentUserID()
	bobID := bob.currentUserID()
	bobDevID := bob.localDeviceID

	// Precondition: Alice really knows Bob's device, owned by Bob.
	bobRow, ok := alice.getDeviceByID(bobDevID)
	if !ok {
		t.Fatalf("precondition: Alice does not know Bob's device %s", bobDevID)
	}
	if bobRow.UserID != bobID {
		t.Fatalf("precondition: Bob's device not owned by Bob (got %s)", bobRow.UserID)
	}

	// myUser claims to be Alice, but its only "sync device" is Bob's known device,
	// forged to Alice's user id.
	myUser := user{
		ID:      aliceID,
		Name:    "Alice",
		Devices: []device{bnc01OriginalFromBounce(aliceID, bob, time.Now().Unix())},
	}

	// Fresh, self-consistent counterparty (a single original device is a valid group).
	target := bnc01NewOnion()
	targetID := NewID()
	counterparty := user{
		ID:      targetID,
		Name:    "Target",
		Devices: []device{bnc01Original(targetID, target, time.Now().Unix())},
	}

	// Bob is the requester device (attacker signs with Bob's real key); target
	// device is the offer device.
	offerBytes, _ := msgpack.Marshal(counterparty)
	requesterBytes, _ := msgpack.Marshal(myUser)
	au := addUser{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, Xor: xor(counterparty.ID, myUser.ID),
		Timestamp:       time.Now().Unix(),
		OfferUser:       offerBytes,
		RequesterUser:   requesterBytes,
		OfferDevice:     target.id(),
		RequesterDevice: bobDevID,
	}
	digest := addUserSignatureDigest(au.Nonce, au.Timestamp, au.OfferUser, au.RequesterUser, au.OfferDevice, au.RequesterDevice, au.DMKeyData)
	au.RequesterSignature = bob.signAsLocalDevice(digest, deviceAddUserContext) // Bob's (attacker's) key
	au.OfferSignature = target.signDevice(digest, deviceAddUserContext)
	au.ID = au.generateID()
	payload, _ := msgpack.Marshal(&au)

	_, accepted := alice.handleAddUser(bobDevID, payload, nil, false)

	// Property 1: the forged addUser must be rejected outright.
	if accepted {
		t.Errorf("BNC-01 A1 LIVE: Alice accepted an addUser that claims Bob's device %s as her own sync device", bobDevID)
	}

	// Property 2: the fabricated friendship must not persist.
	var persistedTarget user
	if err := alice.database.Where("id = ?", targetID).First(&persistedTarget).Error; err == nil {
		t.Errorf("BNC-01 A1 LIVE: forged counterparty %s persisted in Alice's DB after a device-claim addUser", targetID)
	}

	// (See the NOTE in this test's header for why there is no third assertion on
	// Bob's device row still belonging to Bob.)
}

// ===========================================================================
// A2 — addUser incremental write. STATUS: FIXED.
// ===========================================================================
//
// Before the fix, the sync-device loop created each valid device inline and then
// returned false on the first invalid device, with no enclosing transaction, so
// every device written before the abort persisted. A duplicated SIGNED device was
// a valid addition, while the duplicated UNSIGNED original read as two unsigned
// originals and aborted. Ordering by timestamp put the signed device first.
//
// handleAddUser forces myUser.ID == b.currentUserID(), so the planted row landed
// under the RECEIVER'S OWN user id: local identity forgery. That is still fatal,
// because signedByUser and every updateGroup admin check key off the devices
// table, so the receiver can be made to accept an updateGroup "signed by herself"
// that promotes an attacker — and it survives a cold consensus rebuild.
//
// Two payload shapes are covered:
//   * duplicated pair:    [O original ts=100, S signed-by-O ts=50]  (plants S)
//   * wholly fabricated:  [X original ts=300, Y signed-by-X ts=50,
//                          Z signed-by-X ts=100]                    (plants Y, Z)
//
// Each shape gets two SEPARATE tests — the planted device row, and the downstream
// persisted admin escalation after cold reload — so a partial fix (row blocked but
// escalation not, or vice-versa) is visible.

// bnc01DuplicatedPairPayload builds the [O original, S signed-by-O] shape under
// the receiver's own id and returns the payload plus the planted (signed) onion S
// that an attacker would then sign updateGroup frames with.
func bnc01DuplicatedPairPayload(t *testing.T, meID ID) (payload []byte, requesterDevice ID, planted *bnc01Onion) {
	t.Helper()
	o := bnc01NewOnion() // original, LATE timestamp
	s := bnc01NewOnion() // signed child of O, EARLY timestamp -> sorts first

	oDev := bnc01Original(meID, o, 100)
	sDev := device{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, UserID: meID,
		SignatureGeneration: s.sigGen,
		PublicSigningKey:    s.pubSignKey,
		Listeners:           []listener{{ID: NewID(), DeviceID: s.id(), Timestamp: 50, Network: "testnet", Address: s.addr()}},
		CarriedAddListeners: [][]byte{s.carriedAddListener()},
		Timestamp:           50,
		Signature: &introductionSignature{
			PreexistingDevice:            o.id(),
			SignatureOfPreexistingDevice: s.signDevice(deviceIntroductionRequestHash(s.id(), o.id()), deviceIntroductionContext),
		},
	}
	sDev.Signature.SignatureOfNewDevice = o.signDevice(deviceIntroductionHash(sDev), deviceIntroductionContext)
	sDev.ID = sDev.generateID()
	sDev.SelfSignature = s.signDevice(deviceSelfSignatureDigest(sDev), deviceSelfSignatureContext)
	myUser := user{ID: meID, Name: "Me", Devices: []device{oDev, sDev}}

	// Throwaway self-consistent counterparty.
	tOnion := bnc01NewOnion()
	counterparty := bnc01SyntheticUser("Throwaway", tOnion, time.Now().Unix())

	payload = bnc01BuildAddUser(t, counterparty, myUser, tOnion, o)
	return payload, o.id(), s
}

// bnc01FabricatedGroupPayload builds the wholly fabricated 3-device group that
// the vulnerable loop used to plant. On the old path Y and Z sorted before X and
// were created before X, a second original without an introduction aborted the handler. Z is
// returned as the would-be planted signing device. This shape has no duplicate
// IDs in the payload, so a list-dedup fix would not have closed it.
func bnc01FabricatedGroupPayload(t *testing.T, meID ID) (payload []byte, requesterDevice ID, planted *bnc01Onion) {
	t.Helper()
	x := bnc01NewOnion() // original, LATEST -> sorts last -> aborts
	y := bnc01NewOnion() // signed child of X
	z := bnc01NewOnion() // signed child of X

	xDev := bnc01Original(meID, x, 300)
	yDev := device{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, UserID: meID,
		SignatureGeneration: y.sigGen,
		PublicSigningKey:    y.pubSignKey,
		Listeners:           []listener{{ID: NewID(), DeviceID: y.id(), Timestamp: 50, Network: "testnet", Address: y.addr()}},
		CarriedAddListeners: [][]byte{y.carriedAddListener()},
		Timestamp:           50,
		Signature: &introductionSignature{
			PreexistingDevice:            x.id(),
			SignatureOfPreexistingDevice: y.signDevice(deviceIntroductionRequestHash(y.id(), x.id()), deviceIntroductionContext),
		},
	}
	yDev.Signature.SignatureOfNewDevice = x.signDevice(deviceIntroductionHash(yDev), deviceIntroductionContext)
	yDev.ID = yDev.generateID()
	yDev.SelfSignature = y.signDevice(deviceSelfSignatureDigest(yDev), deviceSelfSignatureContext)
	zDev := device{ContentFrame: wire.ContentFrame{Nonce: newNonce()}, UserID: meID,
		SignatureGeneration: z.sigGen,
		PublicSigningKey:    z.pubSignKey,
		Listeners:           []listener{{ID: NewID(), DeviceID: z.id(), Timestamp: 100, Network: "testnet", Address: z.addr()}},
		CarriedAddListeners: [][]byte{z.carriedAddListener()},
		Timestamp:           100,
		Signature: &introductionSignature{
			PreexistingDevice:            x.id(),
			SignatureOfPreexistingDevice: z.signDevice(deviceIntroductionRequestHash(z.id(), x.id()), deviceIntroductionContext),
		},
	}
	zDev.Signature.SignatureOfNewDevice = x.signDevice(deviceIntroductionHash(zDev), deviceIntroductionContext)
	zDev.ID = zDev.generateID()
	zDev.SelfSignature = z.signDevice(deviceSelfSignatureDigest(zDev), deviceSelfSignatureContext)
	myUser := user{ID: meID, Name: "Me", Devices: []device{xDev, yDev, zDev}}

	tOnion := bnc01NewOnion()
	counterparty := bnc01SyntheticUser("Throwaway", tOnion, time.Now().Unix())

	payload = bnc01BuildAddUser(t, counterparty, myUser, tOnion, x)
	return payload, x.id(), z
}

// --- A2 duplicated pair: planted device row -------------------------------

// TestBNC01_A2_DuplicatedPair_DeviceRow
//
// Avenue:        A2 (addUser incremental write), duplicated-pair payload
// Attacker:      any peer that can reach the receiver's onion and knows the
// receiver's user ID.
// Frames:        1
// Preconditions — what the attacker must KNOW: the receiver's user ID, and
// nothing else. handleAddUser forces one side of the frame to be the receiver
// (add_user.go:212), so this is NOT reachable by a stranger who has only the
// receiver's onion address — it needs a contact, a co-member, or anyone else who
// has seen the receiver's user blob. The attacker needs no group, no membership,
// no prior friendship and no admin rights.
// Status:        FIXED — handleAddUser validates the entire claimed sync group
// before writing any device, so nothing is committed behind a false return.
// Mechanism:     Before the fix, [O unsigned ts=100, S signed-by-O ts=50] put S
// first; S was created, then O read as two unsigned originals and aborted with S
// already committed.
// Security property: a rejected addUser (ok=false) MUST NOT leave any device row
// behind. Fails while the incremental write is live.
func TestBNC01_A2_DuplicatedPair_DeviceRow(t *testing.T) {
	t.Parallel()
	me, _, _, _ := createUsersAndGroups(t)
	meID := me.currentUserID()

	payload, requesterDevice, planted := bnc01DuplicatedPairPayload(t, meID)

	_, accepted := me.handleAddUser(requesterDevice, payload, nil, false)
	if accepted {
		t.Fatalf("unexpected: handler accepted the malformed addUser (test premise broken)")
	}

	var row device
	if err := me.database.Where("id = ?", planted.id()).First(&row).Error; err == nil {
		t.Errorf("BNC-01 A2 LIVE: attacker device %s was planted (user_id=%s, receiver=%s) by a REJECTED addUser", planted.id(), row.UserID, meID)
	}
}

// --- A2 duplicated pair: persisted admin escalation -----------------------

// TestBNC01_A2_DuplicatedPair_AdminEscalation
//
// Avenue:        A2 (addUser incremental write), duplicated-pair payload
// Attacker:      any peer that can reach the receiver's onion, knows the
// receiver's user ID, and knows a group ID the receiver administers.
// Frames:        2 (1 addUser to plant + 1 updateGroup to escalate)
// Preconditions — what the attacker must KNOW: the receiver's user ID (required
// by add_user.go:212 for the plant), the ID of a group the receiver is an admin
// of, and the user ID to be promoted. A group ID is the blake3 hash of the
// group-creation blob, so it is co-member knowledge, not something a stranger can
// derive or guess.
// Status:        FIXED — handleAddUser validates the entire claimed sync group
// before writing any device, so nothing is committed behind a false return.
// Mechanism:     After S is planted under the receiver's own id, an updateGroup
// {Actor: meID, Type: promoteAdmin, Data: bobID} signed by S passes
// insertUpdateGroupIntoStack's addressMap[Signer]==Actor check on a
// cold rebuild (canonical_stack.go), because the planted row makes
// addressMap[S]==meID. Bob becomes admin in PERSISTED consensus.
// Security property: after a cold reloadGroupConsensus, Bob (never promoted by a
// real admin) MUST NOT be an admin. Fails while the plant is live.
func TestBNC01_A2_DuplicatedPair_AdminEscalation(t *testing.T) {
	t.Parallel()
	me, _, bob, groupID := createUsersAndGroups(t)
	meID := me.currentUserID()
	bobID := bob.currentUserID()

	pre := bnc01ColdReloadState(t, me, groupID)
	if pre.isAdmin(bobID) {
		t.Fatalf("precondition: Bob already admin")
	}
	if !pre.isAdmin(meID) {
		t.Fatalf("precondition: receiver should be admin")
	}

	payload, requesterDevice, planted := bnc01DuplicatedPairPayload(t, meID)
	me.handleAddUser(requesterDevice, payload, nil, false)

	// Forged promotion of Bob, Actor=receiver, signed by the planted onion.
	promote := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: meID,
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypePromoteAdmin,
		Data:      bobID[:],
	}
	deliverFrame(me, planted.id(), bnc01OnionFrame(planted, promote), false)

	st := bnc01ColdReloadState(t, me, groupID)
	if st.isAdmin(bobID) {
		t.Errorf("BNC-01 A2 LIVE: Bob %s is admin in the receiver's PERSISTED consensus (group %s) via an onion planted under the receiver's own id", bobID, groupID)
	}
}

// --- A2 wholly fabricated group: planted device row -----------------------

// TestBNC01_A2_FabricatedGroup_DeviceRow
//
// Avenue:        A2 (addUser incremental write), wholly-fabricated-group payload
// Attacker:      any peer that can reach the receiver's onion and knows the
// receiver's user ID.
// Frames:        1
// Preconditions — what the attacker must KNOW: the receiver's user ID, and
// nothing else (add_user.go:212 again). No group, no membership, no friendship.
// Status:        FIXED — handleAddUser validates the entire claimed sync group
// before writing any device, so nothing is committed behind a false return.
// Mechanism:     [X unsigned ts=300, Y signed-by-X ts=50, Z signed-by-X ts=100].
// Y and Z sort first and are each Created inline; X (a second
// unsigned original) then aborts the handler. Two rows persist
// behind the false return; the payload itself has no duplicate
// address, so a list-dedup fix would not help.
// Security property: a rejected addUser MUST NOT plant any of the fabricated
// devices. Fails while the incremental write is live.
func TestBNC01_A2_FabricatedGroup_DeviceRow(t *testing.T) {
	t.Parallel()
	me, _, _, _ := createUsersAndGroups(t)
	meID := me.currentUserID()

	payload, requesterDevice, planted := bnc01FabricatedGroupPayload(t, meID)

	_, accepted := me.handleAddUser(requesterDevice, payload, nil, false)
	if accepted {
		t.Fatalf("unexpected: handler accepted the malformed addUser (test premise broken)")
	}

	var row device
	if err := me.database.Where("id = ?", planted.id()).First(&row).Error; err == nil {
		t.Errorf("BNC-01 A2 LIVE: fabricated device %s planted (user_id=%s, receiver=%s) by a REJECTED addUser", planted.id(), row.UserID, meID)
	}
}

// --- A2 wholly fabricated group: persisted admin escalation ---------------

// TestBNC01_A2_FabricatedGroup_AdminEscalation
//
// Avenue:        A2 (addUser incremental write), wholly-fabricated-group payload
// Attacker:      any peer that can reach the receiver's onion, knows the
// receiver's user ID, and knows a group ID the receiver administers.
// Frames:        2 (plant + escalate)
// Preconditions — what the attacker must KNOW: the same three IDs as the
// duplicated-pair escalation above (receiver's user id, an administered group id,
// the promotion target's user id).
// Status:        FIXED — handleAddUser validates the entire claimed sync group
// before writing any device, so nothing is committed behind a false return.
// Mechanism:     Same as the duplicated-pair escalation, but the signing onion Z
// comes from a wholly fabricated 3-device group. Z is planted under
// the receiver's id, so a promoteAdmin(Actor=meID) signed by Z wins
// on cold rebuild.
// Security property: after a cold reloadGroupConsensus, Bob MUST NOT be an admin.
func TestBNC01_A2_FabricatedGroup_AdminEscalation(t *testing.T) {
	t.Parallel()
	me, _, bob, groupID := createUsersAndGroups(t)
	meID := me.currentUserID()
	bobID := bob.currentUserID()

	pre := bnc01ColdReloadState(t, me, groupID)
	if pre.isAdmin(bobID) {
		t.Fatalf("precondition: Bob already admin")
	}
	if !pre.isAdmin(meID) {
		t.Fatalf("precondition: receiver should be admin")
	}

	payload, requesterDevice, planted := bnc01FabricatedGroupPayload(t, meID)
	me.handleAddUser(requesterDevice, payload, nil, false)

	promote := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: meID,
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypePromoteAdmin,
		Data:      bobID[:],
	}
	deliverFrame(me, planted.id(), bnc01OnionFrame(planted, promote), false)

	st := bnc01ColdReloadState(t, me, groupID)
	if st.isAdmin(bobID) {
		t.Errorf("BNC-01 A2 LIVE: Bob %s is admin in the receiver's PERSISTED consensus (group %s) via a wholly fabricated device group planted under the receiver's own id", bobID, groupID)
	}
}

// BNC-01 suite — the createNewUserIfNeeded plant avenues (A3, A4/ROUTE-F).
// See the suite header above for the convention: a FAILING test means LIVE.
//
// Shared mechanism (both avenues): setGroupStateInDatabase -> writeGroupConsensus
// re-unmarshals the raw wire InviteUser payload (consensus_store.go:241) instead
// of the DB-sanitised devs, appends it to allUsers (~:249), and feeds the
// attacker-supplied user blob to createNewUserIfNeeded (~:1023), whose ONLY gate
// is hasValidDeviceGroup(u) (~:1029) — the forged data is validated against
// itself. It then Creates the device rows (~:1038) binding the attacker's onion
// to the victim's user_id. Because device.ID/Address carry no msgpack:"-", the
// attacker chooses them freely, and signedByUser (signed_container.go:34) then
// treats the attacker as the victim engine-wide (DMs included).

// -----------------------------------------------------------------------------
// A3 — createNewUserIfNeeded plant, COLD START (no pre-existing shared group).
//
// Avenue:        A3 (createNewUserIfNeeded plant)
// Attacker:      a known contact (bob) — needs no admin rights over any of the
// victim's groups, and does not need to share a group with the
// victim at all; he creates and administers his own group H.
// Frame count:   3  (bob's groupCreation of H + inviteUser(me) + inviteUser(forged alice))
// Preconditions — what must be TRUE: me knows bob and alice as contacts (bob so
// the invitedBy gate at consensus_store.go:287 passes, alice because she is the
// victim being impersonated), and me and bob share NO group. This test therefore
// does NOT use createUsersAndGroups: it starts from bnc01ContactsNoGroup, so no
// groupCreation and no updateGroup row exists anywhere until bob sends the three
// attack frames. There is no shared group in the fixture and none in the
// assertions — the only group that ever exists is the attacker's own H.
// Preconditions — what the attacker must KNOW: the victim contact's user ID
// (alice's), which any mutual contact has, and the receiver's user blob to invite
// her into H. No group ID has to be known: bob mints H himself.
// Status:        FIXED — hasValidDeviceGroup now merges the user's persisted
// devices before validating, so an invite payload cannot describe a device group
// that contradicts the one already on file.
// Mechanism:     bob invites a fabricated "alice" whose sole device is the
// attacker onion; finalState marks alice invited, so
// writeGroupConsensus (consensus_store.go ~:249) appends the
// forged blob to allUsers and createNewUserIfNeeded plants the
// onion under alice's user_id (consensus_store.go ~:1038).
// -----------------------------------------------------------------------------
func TestBNC01_A3_ColdStartThreeFrame(t *testing.T) {
	t.Parallel()
	me, alice, bob := bnc01ContactsNoGroup(t)
	meID := me.currentUserID()
	aliceID := alice.currentUserID()
	bobID := bob.currentUserID()
	bobDevID := bob.localDeviceID

	// PRECOND: there really is no group anywhere yet.
	var groupCount int64
	if err := me.database.Model(&groupCreation{}).Count(&groupCount).Error; err != nil {
		t.Fatal(err)
	}
	if groupCount != 0 {
		t.Fatalf("PRECOND: me already holds %d group creation(s); this is not a cold start", groupCount)
	}
	var updateCount int64
	if err := me.database.Model(&updateGroup{}).Count(&updateCount).Error; err != nil {
		t.Fatal(err)
	}
	if updateCount != 0 {
		t.Fatalf("PRECOND: me already holds %d update group(s); this is not a cold start", updateCount)
	}

	evil := newTestnet()
	evilID := evil.deviceID
	if _, ok := me.getDeviceByID(evilID); ok {
		t.Fatal("PRECOND: evil device already known")
	}

	// ---- ATTACK: exactly 3 frames from contact bob, no shared group ----
	h, hSig := bob.createGroupCreation(NewGroup{Name: "H-cold"})
	base := time.Now().Unix()

	// frame 1: invite me into H (so writeGroupConsensus runs for me and the
	// invitedBy gate at :287 finds bob, whom me already knows).
	meBytes := bnc01MarshalUser(me)
	deliverFrame(me, bobDevID, bnc01BounceFrame(bob, &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: bobID, Target: h.ID, Timestamp: base,
		Type: updateGroupTypeInviteUser, Data: meBytes,
	}), false)

	// frame 2: invite a FABRICATED alice whose only device is the attacker device.
	forged := user{ID: aliceID, Devices: []device{bnc01OriginalFromTestnet(aliceID, evil, base)}}
	forgedBytes, _ := msgpack.Marshal(forged)
	deliverFrame(me, bobDevID, bnc01BounceFrame(bob, &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: bobID, Target: h.ID, Timestamp: base + 1,
		Type: updateGroupTypeInviteUser, Data: forgedBytes,
	}), false)

	// frame 3: the groupCreation itself.
	deliverFrame(me, bobDevID, bnc01GroupCreationFrame(h, hSig), false)

	// IMPACT: persisted devices row binding the attacker device to alice.
	var planted []device
	me.database.Where("id = ?", evilID).Find(&planted)
	t.Logf("A3 cold: 3 frames -> planted device rows = %d", len(planted))
	if len(planted) == 1 {
		t.Logf("  planted row user_id=%v (alice=%v) match=%v", planted[0].UserID, aliceID, planted[0].UserID == aliceID)
	}

	// Cold-rebuild the only group that exists (bob's H) and read persisted
	// addressMap poisoning — the durable consensus consequence, read after reload.
	// Post-fix this is unbound because alice's REAL device rows are the ones the
	// invite branch finds (canonical_stack.go:126); pre-fix the planted row is
	// among them, so the attacker device binds to alice.
	cs := bnc01ColdReloadStack(t, me, h.ID)
	t.Logf("A3 cold: H.addressMap[evil] after cold reload = %v (alice=%v)", bnc01AddressMapGet(me, cs, evilID), aliceID)

	// forged DM attributed to alice, delivered from the attacker device.
	dm := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: evilID, Nonce: newNonce()}, WrittenAt: time.Now().Unix(), Author: aliceID,
		Xor: xor(meID, aliceID), Text: "FORGED, NOT WRITTEN BY ALICE",
	}
	dm.ID = dm.generateID()
	dmPayload, _ := msgpack.Marshal(dm)
	deliverFrame(me, evilID, bnc01RawFrame(evil, dmPayload), false)
	var storedDM directMessage
	dmPersisted := me.database.Where("id = ?", dm.ID).First(&storedDM).Error == nil

	// ---- security assertions (fail while LIVE) ----
	if len(planted) == 1 && planted[0].UserID == aliceID {
		t.Errorf("BNC-01 A3 LIVE: 3 cold-start frames from a contact bound attacker device %s to victim %s in persisted devices", evilID, aliceID)
	}
	if bnc01AddressMapGet(me, cs, evilID) == aliceID {
		t.Errorf("BNC-01 A3 LIVE: attacker device %s bound to victim %s in the persisted, cold-rebuilt consensus of the attacker's group", evilID, aliceID)
	}
	if dmPersisted {
		t.Errorf("BNC-01 A3 LIVE: forged DM persisted with victim %s as author, sent from attacker device %s", aliceID, evilID)
	}
}

// -----------------------------------------------------------------------------
// A3 — marginal 1-frame form (a suitable group already exists).
//
// Avenue:        A3 (createNewUserIfNeeded plant), marginal cost.
// Attacker:      contact bob, admin of a group H that me already joined.
// Frame count:   1 attack frame (H is assumed pre-existing; setup is not part of
// the attack — it is prior legitimate history).
// Preconditions — what must be TRUE: me is a member/invitee of bob's group H;
// victim alice is NOT a member of H (so the invite is not a changeIsNOP).
// Preconditions — what the attacker must KNOW: H's group ID (his own group, so
// he already has it) and the victim contact alice's user ID.
// Status:        FIXED — same merge as the cold form.
// Mechanism:     one forged inviteUser(alice, device=attacker onion) into H;
// alice becomes invited, writeGroupConsensus plants the onion.
// Asserts both impacts SEPARATELY — the planted row, and signedByUser going true —
// so a partial fix is visible, matching its A4 sibling.
// -----------------------------------------------------------------------------
func TestBNC01_A3_MarginalOneFrame(t *testing.T) {
	t.Parallel()
	me, alice, bob, _ := createUsersAndGroups(t)
	aliceID := alice.currentUserID()
	bobID := bob.currentUserID()
	bobDevID := bob.localDeviceID

	// Prior legitimate history: bob's group H with me in it (not the attack).
	hID := bnc01EstablishGroup(t, me, bob, "H-marginal")
	// Assert the stated precondition rather than logging it: if alice were a member
	// of H the invite would be a changeIsNOP (group_state.go:370) and this test would
	// pass vacuously. A4 asserts the equivalent; keep them symmetric.
	if hs, err := me.currentGroupState(hID); err != nil {
		t.Fatalf("PRECOND: cannot load state for H: %v", err)
	} else if hs.isMember(aliceID) {
		t.Fatal("PRECOND: alice must NOT be a member of H, or the invite is a NOP and the test is vacuous")
	}
	t.Logf("SETUP: group H=%v established; alice is NOT a member", hID)

	evil := newTestnet()
	evilID := evil.deviceID
	if _, ok := me.getDeviceByID(evilID); ok {
		t.Fatal("PRECOND: evil device already known")
	}

	// ---- ATTACK: exactly ONE frame ----
	forged := user{ID: aliceID, Devices: []device{bnc01OriginalFromTestnet(aliceID, evil, time.Now().Unix())}}
	forgedBytes, _ := msgpack.Marshal(forged)
	deliverFrame(me, bobDevID, bnc01BounceFrame(bob, &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: bobID, Target: hID, Timestamp: time.Now().Unix() + 5,
		Type: updateGroupTypeInviteUser, Data: forgedBytes,
	}), false)

	var planted []device
	me.database.Where("id = ?", evilID).Find(&planted)
	t.Logf("A3 marginal: 1 frame -> planted device rows = %d", len(planted))
	if len(planted) == 1 {
		t.Logf("  planted row user_id=%v (alice=%v) match=%v", planted[0].UserID, aliceID, planted[0].UserID == aliceID)
	}
	sbu := bnc01SignedByUser(me, evilID, aliceID)
	t.Logf("A3 marginal: signedByUser(evil, alice) = %v", sbu)

	// IMPACT 1: persisted device row under alice's user_id.
	if len(planted) == 1 && planted[0].UserID == aliceID {
		t.Errorf("BNC-01 A3 LIVE (marginal): ONE inviteUser frame into a pre-existing shared group bound attacker device %s to victim %s", evilID, aliceID)
	}

	// IMPACT 2: engine-wide impersonation via signedByUser. Asserted, not just
	// logged — this is the consequence that reaches direct messages and every
	// signature check outside the group, and it must fail independently of the row
	// assertion above so a partial fix cannot hide behind it.
	if sbu {
		t.Errorf("BNC-01 A3 LIVE (marginal): signedByUser(attacker %s, victim %s) is true engine-wide after ONE inviteUser frame", evilID, aliceID)
	}
}

// -----------------------------------------------------------------------------
// A4 / ROUTE-F — non-admin member invites a non-member contact.
//
// Avenue:        A4 (ROUTE-F)
// Attacker:      bob, a legitimate NON-ADMIN member of the already-established
// shared group G (NewGroup default RestrictUserManagement=false,
// so any member may InviteUser).
// Frame count:   1 forged inviteUser into G. No attacker-authored groupCreation,
// so the invitedBy gate at consensus_store.go:287 never applies.
// Preconditions — what must be TRUE: me and bob share unrestricted group G;
// victim X is a contact me knows but who is NOT a member of G (re-inviting a
// member would be dropped by changeIsNOP, group_state.go:370).
// Preconditions — what the attacker must KNOW: G's group ID (he is a member, so
// he has it) and victim X's user ID. He needs no admin rights and forges no
// signature: the frame is signed with his own key and names himself as Actor.
// Status:        FIXED — same hasValidDeviceGroup merge as A3.
// Mechanism:     bob forges inviteUser{ID:X, Devices:[attacker onion under X]}
// into G; X is not a member so the change is canonical, and
// writeGroupConsensus plants the onion under X's user_id.
// Asserts all three impacts SEPARATELY: planted row, signedByUser true,
// forged DM persisted.
// -----------------------------------------------------------------------------
func TestBNC01_A4_RouteF_MemberInvitesNonMember(t *testing.T) {
	t.Parallel()
	me, _, bob, groupID := createUsersAndGroups(t)
	bobID := bob.currentUserID()
	bobDevID := bob.localDeviceID

	// A fourth user X that me knows (a contact) but who is NOT in G. X is only ever
	// a row in me's database and a user id in the forged payload — nothing in this
	// test talks to X — so it is seeded directly rather than by standing up a fourth
	// *Bounce that would then have to be shut down and cleaned up. Its device is an
	// unreachable bnc01NewOnion, deliberately not registered in the fixture network.
	xKey := bnc01NewOnion()
	xu := bnc01SyntheticUser("X", xKey, time.Now().Unix())
	xID := xu.ID
	if err := me.database.Create(&xu).Error; err != nil {
		t.Fatalf("seed X contact: %v", err)
	}

	st, _ := me.currentGroupState(groupID)
	t.Logf("PRECOND: userMgmtRestricted=%v bobMember=%v bobAdmin=%v xMember=%v",
		st.userManagementRestricted, st.isMember(bobID), st.isAdmin(bobID), st.isMember(xID))
	if st.userManagementRestricted {
		t.Fatal("PRECOND: G unexpectedly restricts user management")
	}
	if st.isAdmin(bobID) {
		t.Fatal("PRECOND: bob is admin of G; ROUTE-F requires a NON-admin member")
	}
	if st.isMember(xID) {
		t.Fatal("PRECOND: X is already a member of G; re-invite would be a NOP")
	}

	evil := newTestnet()
	evilID := evil.deviceID
	if _, ok := me.getDeviceByID(evilID); ok {
		t.Fatal("PRECOND: evil already known")
	}

	// ---- ATTACK: 1 forged inviteUser of X into the EXISTING group G ----
	forged := user{ID: xID, Devices: []device{bnc01OriginalFromTestnet(xID, evil, time.Now().Unix())}}
	forgedBytes, _ := msgpack.Marshal(forged)
	deliverFrame(me, bobDevID, bnc01BounceFrame(bob, &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: bobID, Target: groupID, Timestamp: time.Now().Unix(),
		Type: updateGroupTypeInviteUser, Data: forgedBytes,
	}), false)

	// IMPACT 1: persisted device row under X's user_id.
	var planted []device
	me.database.Where("id = ?", evilID).Find(&planted)
	plantedUnderX := len(planted) == 1 && planted[0].UserID == xID
	if len(planted) == 1 {
		t.Logf("ROUTE-F IMPACT-1: planted rows=%d user_id=%v (X=%v) match=%v", len(planted), planted[0].UserID, xID, plantedUnderX)
	} else {
		t.Logf("ROUTE-F IMPACT-1: planted rows=%d", len(planted))
	}

	// IMPACT 2: engine-wide impersonation via signedByUser.
	sbu := bnc01SignedByUser(me, evilID, xID)
	t.Logf("ROUTE-F IMPACT-2: signedByUser(evil, X)=%v", sbu)

	// IMPACT 3: forged DM attributed to X now persists.
	dm := directMessage{SignedContentFrame: wire.SignedContentFrame{Signer: evilID, Nonce: newNonce()}, WrittenAt: time.Now().Unix(), Author: xID,
		Xor: xor(me.currentUserID(), xID), Text: "FORGED, NOT WRITTEN BY X",
	}
	dm.ID = dm.generateID()
	dmPayload, _ := msgpack.Marshal(dm)
	deliverFrame(me, evilID, bnc01RawFrame(evil, dmPayload), false)
	var storedDM directMessage
	dmPersisted := me.database.Where("id = ?", dm.ID).First(&storedDM).Error == nil
	t.Logf("ROUTE-F IMPACT-3: forged DM persisted=%v", dmPersisted)

	// ---- three impacts asserted SEPARATELY (each fails while LIVE) ----
	if plantedUnderX {
		t.Errorf("BNC-01 A4/ROUTE-F LIVE (impact 1): attacker device %s persisted as a device of victim %s via a non-admin member's invite into an existing group", evilID, xID)
	}
	if sbu {
		t.Errorf("BNC-01 A4/ROUTE-F LIVE (impact 2): signedByUser(attacker %s, victim %s) is true engine-wide", evilID, xID)
	}
	if dmPersisted {
		t.Errorf("BNC-01 A4/ROUTE-F LIVE (impact 3): forged DM persisted with victim %s as author", xID)
	}
}

// BNC-01 suite — the destructive avenues (A5 device rebind, A6 process kill).
// See the suite header above for the convention: a FAILING test means LIVE.
//
// Shared mechanism: createNewUserIfNeeded -> setGroupStateInDatabase feeds an
// attacker-authored `user` blob (carried in a forged inviteUser update) straight
// into GORM. The final Create(&u) at consensus_store.go:1048 emits GORM's implicit
// has-many association upsert, ON CONFLICT (id) DO UPDATE SET user_id =
// excluded.user_id. Because a device's ID and Address cross the wire verbatim
// (no msgpack:"-"), an attacker who is any non-admin member of an unrestricted
// group (the NewGroup default) can reuse a *known* device's identifiers:
//
//   A5 (device rebind / silent contact cut): reuse a victim device's PRIMARY KEY
//       -> ON CONFLICT(id) DO UPDATE flips its user_id to a stranger.
//   A6 (peer-triggerable process kill): reuse a victim device's ADDRESS under a
//       NEW primary key -> the unique index on devices.address is violated, that
//       index is NOT the ON CONFLICT target, SQLite aborts the write, and
//       consensus_store.go:1052 turns the error into log.Fatal -> os.Exit.
//
// Both are delivered by the ROUTE-F carrier (A4): a single forged inviteUser from
// a legitimate non-admin member of the already-established shared group, naming a
// third party. `me` created the group, so the invitedBy membership gate at
// consensus_store.go:287 never applies. Both are closed by the same single change
// (stop the createNewUserIfNeeded association upsert from rewriting an existing
// device row), so on a fixed tree they flip to PASS together.

// TestBNC01_DeviceRebindSilentCut — AVENUE A5.
//
// Attacker class: a legitimate non-admin member of an unrestricted group (bob),
// signing with his own real key. No forgery of any signature.
// Frames: 1 (a single inviteUser, truthfully signed).
// Preconditions — what the attacker must BE: a member of the shared group.
// Preconditions — what the attacker must KNOW: the target group's ID, and the
// victim device row's PRIMARY KEY (device.ID) and Address as the receiver holds
// them. Both are co-member knowledge, not secrets: a user blob crosses the wire
// with its full Devices slice (ID and Address included, neither tagged
// msgpack:"-") whenever that user is invited to a group, so any co-member who has
// seen alice's invite payload has everything needed. It is NOT reachable for a
// stranger who has never seen the victim's user blob.
// Preconditions — what must be TRUE of the victim: `me` created the shared group
// (so the invitedBy gate at consensus_store.go:287 is inert) and already holds the
// victim contact alice's real device row.
// Current status: FIXED — Omit("Devices") on createNewUserIfNeeded's Create(&u),
// so GORM's association upsert can no longer rewrite an existing device's
// user_id; the explicit DoNothing device loop owns persistence.
// Mechanism: consensus_store.go:1048 Create(&u) -> GORM association upsert
// ON CONFLICT(id) DO UPDATE SET user_id. Reusing alice's device primary key
// flips its owner to a stranger while KEEPING alice's real address, so
// signedByUser(aliceRealAddr, alice) goes true -> false: alice is silently
// cut off engine-wide (DMs included), no UI event.
func TestBNC01_DeviceRebindSilentCut(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)

	aliceID := alice.currentUserID()
	aliceDevID := alice.localDeviceID
	bobDevID := bob.localDeviceID

	// The victim device row `me` legitimately holds for alice.
	aliceDev, ok := me.getDeviceByID(aliceDevID)
	if !ok {
		t.Fatalf("precondition broken: me does not know alice's device %s", aliceDevID)
	}
	if aliceDev.UserID != aliceID {
		t.Fatalf("precondition broken: alice's device is not owned by alice")
	}

	// The contact link is intact BEFORE the attack ("goes true").
	if !bnc01SignedByUser(me, aliceDevID, aliceID) {
		t.Fatalf("precondition broken: signedByUser(aliceDevID, alice) should start true")
	}

	// A stranger whose id we bind alice's device to. This is only ever a user id in
	// an invite payload — the receiver has never heard of it and nothing dials it —
	// so it is a bare ID rather than a live *Bounce that would otherwise be left
	// running with its config directory on disk for the rest of the run.
	strangerID := NewID()

	// One forged inviteUser: bob invites `stranger`, but the device carried
	// REUSES alice's real primary key and signing key, claiming user_id=stranger.
	rebind := device{ContentFrame: wire.ContentFrame{ID: aliceDev.ID}, // <-- known primary key: ON CONFLICT(id) target
		UserID:              strangerID, // <-- excluded.user_id that gets written in
		SignatureGeneration: aliceDev.SignatureGeneration,
		PublicSigningKey:    aliceDev.PublicSigningKey,
		CarriedAddListeners: alice.carriedAddListenersFor(aliceDevID),
		Timestamp:           time.Now().Unix(),
	}
	deliverFrame(me, bobDevID, bnc01ForgeInvite(bob, groupID, strangerID, rebind), false)

	// Assert on PERSISTED state after a cold consensus reload — read the
	// devices row, not in-memory groupState.
	bnc01ColdReload(t, me, groupID)

	var persisted device
	if err := me.database.Where("id = ?", aliceDevID).First(&persisted).Error; err != nil {
		t.Fatalf("alice's device row vanished entirely: %v", err)
	}

	// SECURITY PROPERTY: alice's device must still belong to alice.
	if persisted.UserID != aliceID {
		t.Errorf("BNC-01 LIVE (A5): alice's device %s was silently rebound in persisted consensus from victim %s to stranger %s — alice is cut off engine-wide",
			aliceDevID, aliceID, persisted.UserID)
	}

	// The observable contact-cut: signedByUser flips true -> false.
	if !bnc01SignedByUser(me, aliceDevID, aliceID) {
		t.Errorf("BNC-01 LIVE (A5): signedByUser(%s, alice=%s) went false after one forged frame — alice's messages and DMs no longer authenticate", aliceDevID, aliceID)
	}
}

// TestBNC01_ProcessKillFatal — AVENUE A6.
//
// Attacker class: a legitimate non-admin member of an unrestricted group (bob),
// signing with his own real key.
// Frames: 1 (a single inviteUser), zero attacker setup.
// Preconditions — what the attacker must BE: a member of the shared group.
// Preconditions — what the attacker must KNOW: the target group's ID and the
// Address of a device row the receiver already holds (co-member knowledge — user
// blobs carry their Devices slice across the wire). Unlike A5 this does NOT need
// the victim device's primary key; the attacker supplies a fresh one on purpose,
// because it is the id/address mismatch that raises the unhandled error.
// Preconditions — what must be TRUE of the victim: `me` created the shared group,
// and `me` holds a device row at the address the attacker collides with.
// Current status: FIXED — the same createNewUserIfNeeded device-write change that
// closes A5 removes the ON CONFLICT(id) DO UPDATE that raised the unhandled
// address-uniqueness error, and that error path is now Error + return false.
// Mechanism: consensus_store.go:1048 Create(&u) upserts the carried device on
// ON CONFLICT(id); a NEW id whose address collides with alice's real device
// violates the devices.address unique index, which is not the conflict target,
// so SQLite aborts and consensus_store.go:1052 escalates the error to
// log.Fatal -> fatalShutdown -> os.Exit. A single peer frame kills the process.
// TESTING STRATEGY: log.Fatal ends the process, so this test MUST NOT run the
// attack inline. It uses the standard Go os/exec subprocess idiom: the parent
// re-execs this same test binary with BNC01_A6_CHILD=1; the child performs the
// attack and either crashes (vuln live) or survives (fixed). The parent asserts
// the child did NOT crash. The child drains every instance's unbuffered UI closer
// channel first, because fatalShutdown calls ui.Quit() which would otherwise block
// and hang the child until timeout instead of exiting fast — keeping the suite
// routinely runnable. The subprocess contains the kill to a throwaway child; the
// test runner itself is never at risk.
//
// ATTRIBUTION: a non-zero child exit is NOT on its own evidence of this
// vulnerability. Any unrelated panic, any os.Exit anywhere in the engine, and a
// child-side test timeout all produce one, and an earlier revision of this test
// reported the vulnerability as LIVE on a FIXED tree when an unrelated os.Exit(7)
// was injected. So the child exit is only attributed to A6 when the child's output
// also carries the exact log.Fatal this avenue reaches — logrus writes it to stderr
// as
//
//	level=fatal msg="error saving user that is being added to a group"
//
// from consensus_store.go:1052 — and does NOT carry a child-side test timeout.
// Anything else is reported as INCONCLUSIVE (t.Fatalf) rather than silently passing
// or silently blaming BNC-01.
func TestBNC01_ProcessKillFatal(t *testing.T) {
	t.Parallel()
	if os.Getenv("BNC01_A6_CHILD") == "1" {
		bnc01A6Child(t)
		return
	}

	cmd := exec.Command(os.Args[0],
		"-test.run=^TestBNC01_ProcessKillFatal$",
		"-test.v",
		"-test.timeout=45s",
	)
	cmd.Env = append(os.Environ(), "BNC01_A6_CHILD=1")
	out, err := cmd.CombinedOutput()
	outStr := string(out)

	if !strings.Contains(outStr, "BNC01_A6_SETUP_OK") {
		t.Fatalf("inconclusive: child never finished setup, cannot judge the security property.\n--- child output ---\n%s", outStr)
	}

	survived := strings.Contains(outStr, "BNC01_A6_ATTACK_SURVIVED")
	// Match on the LEVEL, not the message. Once the avenue is fixed the same
	// message is still logged, at level=error, and matching the bare string
	// reports a fixed avenue as live (observed: "child exit: <nil>" alongside a
	// LIVE verdict).
	a6Fatal := strings.Contains(outStr, `level=fatal msg="error saving user that is being added to a group"`)
	// A child-side timeout also exits non-zero and must never be read as a crash.
	childTimedOut := strings.Contains(outStr, "test timed out")

	switch {
	case childTimedOut:
		t.Fatalf("inconclusive: the child timed out rather than deciding the security property (child exit: %v).\n--- child output ---\n%s", err, outStr)
	case survived:
		// The attack frame was handled and the process is still alive: fixed.
	case a6Fatal:
		t.Errorf("BNC-01 LIVE (A6): one forged inviteUser from a non-admin member crashed the victim engine via log.Fatal at consensus_store.go:1052 (%q) — a single peer frame is a remote process kill (DoS). child exit: %v",
			"error saving user that is being added to a group", err)
	case err != nil:
		t.Fatalf("inconclusive: the child exited non-zero (%v) without reaching the A6 log.Fatal and without surviving the attack, so the exit cannot be attributed to BNC-01.\n--- child output ---\n%s", err, outStr)
	default:
		t.Fatalf("inconclusive: the child exited cleanly but never reported surviving the attack.\n--- child output ---\n%s", outStr)
	}
}

// bnc01A6Child runs inside the re-exec'd child. It drives the exact A6
// precondition and lets the real code path decide whether to crash.
func bnc01A6Child(t *testing.T) {
	me, alice, bob, groupID := createUsersAndGroups(t)
	bnc01DrainCloser(me)
	bnc01DrainCloser(alice)
	bnc01DrainCloser(bob)

	aliceDevID := alice.localDeviceID
	bobDevID := bob.localDeviceID

	aliceDev, ok := me.getDeviceByID(aliceDevID)
	if !ok {
		t.Fatalf("precondition broken: me does not know alice's device")
	}

	// Same as A5: only ever a user id inside an invite payload, so no live engine.
	strangerID := NewID()

	// Colliding device record reusing alice's signing key under a mismatched ID.
	collide := device{ContentFrame: wire.ContentFrame{ID: NewID(),
		Nonce: newNonce()}, UserID: strangerID,
		SignatureGeneration: aliceDev.SignatureGeneration,
		PublicSigningKey:    aliceDev.PublicSigningKey,
		CarriedAddListeners: alice.carriedAddListenersFor(aliceDevID),
		Timestamp:           time.Now().Unix(),
	}
	frame := bnc01ForgeInvite(bob, groupID, strangerID, collide)

	// Setup complete and the attack frame is built; past this line only the
	// vulnerable write can decide our fate.
	fmt.Println("BNC01_A6_SETUP_OK")

	// If BNC-01/A6 is live this reaches log.Fatal -> os.Exit and never returns.
	deliverFrame(me, bobDevID, frame, false)

	// Reached only if the engine did NOT crash (vulnerability fixed).
	fmt.Println("BNC01_A6_ATTACK_SURVIVED")
}

// BNC-01 suite — A7: the invite branch of insertUpdateGroupIntoStack poisons the
// consensus address map from an update that is ultimately REJECTED (never enters
// canonical history). See the suite header above for the convention: a FAILING
// test means LIVE.
//
// Root defect (chat/canonical_stack.go):
//   line 99       actor guard: `if cs.addressMap[ug.Signer] != ug.Actor { return }`
//   line 109-147  for an inviteUser update, the invited user's device addresses
//                 are written into cs.addressMap / cs.revokedMap UNCONDITIONALLY,
//                 before the authorization decision at line 214 (changeIsNOP) /
//                 line 219 (stateChangeAllowed) and before the confirm/pop/restore
//                 conflict resolution.
//
// Consequence: an update the engine rejects is NOT inert — it durably injects an
// attacker-controlled address->user binding into consensus. That binding is the
// exact primitive every BNC-01 escalation is built on.
//
// SECURITY PROPERTY asserted by every non-skipped test here:
//   After a cold reloadGroupConsensus (rebuilt purely from persisted
//   group_creations + update_groups + devices rows), an attacker onion carried by
//   an invite that is NOT part of canonical history MUST NOT be bound to the
//   poisoned user id in cs.addressMap.
//
// TWO DISTINCT DEFECTS LIVE IN THIS FILE — do not assume one fix closes both:
//   a/b/c            the invite is never authorized, yet it binds. Closed by gating
//                    the canonical_stack.go:109-147 write on the authorization
//                    decision.
//   RollbackAsymmetry the invite IS authorized and IS applied, binds legitimately,
//                    and is then popped back out of history by the confirmed-
//                    conflict resolver, which restores cs.history and leaves
//                    addressMap alone. The gate above does not close it; the
//                    binding has to be unwound with the history. Verified: with
//                    that gate applied by hand, a/b/c go green and
//                    RollbackAsymmetry stays red.
//
// REACHABILITY CAVEAT (established by adversarial review, honored here):
//   Binding the attacker onion to a REAL, established contact's user id is NOT
//   protocol-reachable without hand-deleting that contact's device rows. The one
//   device-delete site, update_device.go:442-458 (revoked-device cleanup), is dead
//   code TODAY ONLY because line 444 reads .Error off a Preload/Where chain with no
//   .Find(), so unauthorizedDevices is always empty and the Delete loop never runs.
//   ADDING THAT .Find() WOULD INVALIDATE THIS SKIP — re-run it then. Otherwise
//   nothing removes a device row, createNewUserIfNeeded backfills them with
//   OnConflict DoNothing, and the DB-first branch (canonical_stack.go:126 /
//   group_state.go:119) then seeds addressMap from the real rows so the poison
//   never binds. Therefore these tests poison a FRESHLY-FABRICATED user id that
//   genuinely has zero device rows anywhere — a reachable state reached WITHOUT
//   deleting anything — and the durable real-victim impersonation is recorded as
//   a documented Skip below.

// bnc01A7InvitePayload builds the "consistent shape" invite: a self-signed device whose UserID == target,
// with an address controlled by the attacker rather than a device belonging to that user.
func bnc01A7InvitePayload(targetUserID ID, attacker *bnc01Onion, includeSelfSig ...bool) []byte {
	return bnc01InvitePayload(targetUserID, targetUserID, attacker, includeSelfSig...)
}

// ---------------------------------------------------------------------------
// A7 (a) — unbound stranger, Actor = NilID
// ---------------------------------------------------------------------------
//
// Avenue:        A7 shape (a). Attacker class: unbound outsider (no membership,
// no contact relationship, no device row anywhere).
// Frame count:   1 (the poison invite).
// Preconditions — what the attacker must KNOW: the target group's ID. That is
// the blake3 hash of the group-creation blob and is not published to non-members,
// so this needs someone with visibility into the group even though the signer
// itself is unbound and unknown to the receiver.
// Preconditions — what the attacker must BE: nothing. No membership, no contact
// relationship, no device row anywhere on the receiver.
// Status:        FIXED — addressMap/revokedMap are a projection of canonical
// history (recomputeDeviceMaps), so a rejected or unapplied invite leaves no
// binding behind.
// Mechanism:     cs.addressMap[attackerOnion] is a map miss -> NilID, and the
// attacker sets Actor = NilID, so the actor guard
// `cs.addressMap[ug.Signer] != ug.Actor` (canonical_stack.go:99)
// is NilID != NilID == false and does NOT reject. The invite
// block (canonical_stack.go:138-141) then binds
// addressMap[attackerOnion] = poisonID even though the invite is
// never authorized (a nil actor is in no group, so
// stateChangeAllowed rejects it at group_state.go:380).
func TestBNC01_A7a_NilActorUnboundStranger(t *testing.T) {
	t.Parallel()
	me, _, _, groupID := createUsersAndGroups(t)

	// Fabricated victim id with zero device rows anywhere: a reachable state (the
	// attacker simply names an id nobody has synced) reached WITHOUT deleting any
	// row. This is what makes Guard B (canonical_stack.go:134, "no DB devices for
	// u.ID") run at all.
	poisonID := NewID()
	atk := bnc01NewOnion()

	poison := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: NilID, // <- the bypass
		Target:    groupID,
		Timestamp: time.Now().Unix() + 5,
		Type:      updateGroupTypeInviteUser,
		Data:      bnc01A7InvitePayload(poisonID, atk),
	}
	deliverFrame(me, atk.id(), bnc01OnionFrame(atk, poison), false)

	cs := bnc01ColdReloadStack(t, me, groupID)

	// Corroboration that the frame really was rejected (so the binding below is
	// unambiguously the side effect of a REJECTED update): the invite is not in
	// canonical history and its persisted row is not applied.
	if bnc01InHistory(me, cs, poison.ID) {
		t.Fatalf("precondition broken: nil-actor invite unexpectedly entered canonical history")
	}
	// Since BNC-59 a directly delivered update from a device we have no record of is refused at ingest, so the
	// poison never reaches the database at all, which is a stronger outcome than the rejected-but-persisted row
	// this test was written against
	var persisted int64
	me.database.Model(&updateGroup{}).Where("id = ?", poison.ID).Count(&persisted)
	if persisted != 0 {
		t.Fatalf("nil-actor invite from an unknown device was persisted")
	}

	// SECURITY PROPERTY.
	if bnc01AddressMapGet(me, cs, atk.id()) == poisonID {
		t.Errorf("BNC-01 A7(a) LIVE: an unbound outsider's REJECTED nil-actor invite "+
			"durably bound attacker device %s -> user %s in persisted consensus; the "+
			"line-99 actor guard was bypassed and a rejected frame poisoned the address map",
			atk.id(), poisonID)
	}
}

// ---------------------------------------------------------------------------
// A7 (b) — truthful non-admin member, invite rejected by permission
// ---------------------------------------------------------------------------
//
// Avenue:        A7 shape (b). Attacker class: a genuine non-admin group member
// signing with their own real key (actor guard satisfied by the
// member's true binding).
// Frame count:   1 (the poison invite); 1 setup frame restricts user mgmt.
// Preconditions — what must be TRUE: the group has RestrictUserManagement = true,
// so a non-admin's invite is rejected by stateChangeAllowed
// (group_state.go:406). This is NOT the NewGroup default — under
// the default a member's invite is allowed and its binding would
// be legitimate — so the test restricts first.
// Preconditions — what the attacker must BE and KNOW: a current non-admin member
// of the group, signing with their own key, who therefore already
// has the group ID.
// Status:        FIXED — same projection as (a).
// Mechanism:     the member's invite is signed truthfully, so the actor guard
// passes and the binding block (canonical_stack.go:138-141) runs;
// only afterwards does stateChangeAllowed reject the invite for
// lack of admin. The binding survives the rejection.
func TestBNC01_A7b_RejectedNonAdminMemberInvite(t *testing.T) {
	t.Parallel()
	me, _, bob, groupID := createUsersAndGroups(t)
	meID := me.currentUserID()
	bobID := bob.currentUserID()
	base := time.Now().Unix()

	// Admin (me) restricts user management so a non-admin invite will be rejected.
	restrict := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: meID,
		Target:    groupID,
		Timestamp: base + 1,
		Type:      updateGroupTypeChangeUserManagementPermission,
		Data:      []byte{permissionRestricted},
	}
	deliverFrame(me, me.localDeviceID, bnc01BounceFrame(me, restrict), false)
	if st, _ := me.currentGroupState(groupID); !st.userManagementRestricted {
		t.Fatalf("precondition: user management was not restricted")
	}
	if st, _ := me.currentGroupState(groupID); st.isAdmin(bobID) {
		t.Fatalf("precondition: bob must be a non-admin member")
	}

	poisonID := NewID()
	atk := bnc01NewOnion()
	poison := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: bobID, // truthful: bob really is the actor
		Target:    groupID,
		Timestamp: base + 2,
		Type:      updateGroupTypeInviteUser,
		Data:      bnc01A7InvitePayload(poisonID, atk),
	}
	deliverFrame(me, bob.localDeviceID, bnc01BounceFrame(bob, poison), false)

	cs := bnc01ColdReloadStack(t, me, groupID)

	if bnc01InHistory(me, cs, poison.ID) {
		t.Fatalf("precondition broken: non-admin invite unexpectedly entered canonical history")
	}
	if top, _ := bnc01StackTop(me, cs); top.isInvited(poisonID) {
		t.Fatalf("precondition broken: rejected invite still added the invitee to the group")
	}

	// SECURITY PROPERTY.
	if bnc01AddressMapGet(me, cs, atk.id()) == poisonID {
		t.Errorf("BNC-01 A7(b) LIVE: a non-admin member's REJECTED invite (blocked by "+
			"RestrictUserManagement) still bound attacker device %s -> user %s in persisted "+
			"consensus; a rejected frame poisoned the address map", atk.id(), poisonID)
	}
}

// ---------------------------------------------------------------------------
// A7 (c) — removed member, invite rejected because signer is no longer in group
// ---------------------------------------------------------------------------
//
// Avenue:        A7 shape (c). Attacker class: a member who was removed from the
// group but whose device rows (and therefore addressMap binding)
// persist — nothing in chat/ deletes them.
// Frame count:   1 (the poison invite); 1 setup frame removes the member.
// Preconditions — what must be TRUE: the signer was a member and has since been
// removed. The group need not be restricted: a non-member invite
// is always rejected (group_state.go:380, errUserNotInGroup).
// Preconditions — what the attacker must BE and KNOW: a FORMER member, signing
// with their own key, who kept the group ID and whose device
// rows (and therefore addressMap binding) were never deleted.
// Status:        FIXED — same projection as (a).
// Mechanism:     on cold reload the removed member's real address is re-bound
// addressMap[bobAddr] = bobID when his own (still-persisted) invite
// replays, and that binding is never withdrawn on removal, so his
// forged invite passes the line-99 actor guard. The invite is then
// rejected (not a member) yet the invite block already bound
// addressMap[attackerOnion] = poisonID.
func TestBNC01_A7c_RemovedMemberInvite(t *testing.T) {
	t.Parallel()
	me, _, bob, groupID := createUsersAndGroups(t)
	meID := me.currentUserID()
	bobID := bob.currentUserID()
	base := time.Now().Unix()

	// Admin (me) removes bob.
	remove := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: meID,
		Target:    groupID,
		Timestamp: base + 1,
		Type:      updateGroupTypeRemoveUser,
		Data:      bobID[:],
	}
	deliverFrame(me, me.localDeviceID, bnc01BounceFrame(me, remove), false)
	if st, _ := me.currentGroupState(groupID); st.isMember(bobID) {
		t.Fatalf("precondition: bob should have been removed from the group")
	}

	poisonID := NewID()
	atk := bnc01NewOnion()
	poison := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: bobID, // removed member still passes the actor guard
		Target:    groupID,
		Timestamp: base + 2,
		Type:      updateGroupTypeInviteUser,
		Data:      bnc01A7InvitePayload(poisonID, atk),
	}
	deliverFrame(me, bob.localDeviceID, bnc01BounceFrame(bob, poison), false)

	cs := bnc01ColdReloadStack(t, me, groupID)

	if bnc01InHistory(me, cs, poison.ID) {
		t.Fatalf("precondition broken: removed-member invite unexpectedly entered canonical history")
	}
	if top, _ := bnc01StackTop(me, cs); top.isInvited(poisonID) {
		t.Fatalf("precondition broken: rejected invite still added the invitee to the group")
	}

	// SECURITY PROPERTY.
	if bnc01AddressMapGet(me, cs, atk.id()) == poisonID {
		t.Errorf("BNC-01 A7(c) LIVE: a REMOVED member's REJECTED invite still bound "+
			"attacker device %s -> user %s in persisted consensus; a rejected frame "+
			"poisoned the address map", atk.id(), poisonID)
	}
}

// ---------------------------------------------------------------------------
// A7 — rollback asymmetry: an ALLOWED, APPLIED invite is popped back out of
// canonical history by the conflict resolver and its binding is left behind
// ---------------------------------------------------------------------------
//
// THIS IS A DIFFERENT DEFECT FROM A7(a/b/c) ABOVE — read this before "fixing" it.
//
//	In (a)/(b)/(c) the binding is written by an invite that is never authorized,
//	so gating the canonical_stack.go:109-147 write on the authorization decision
//	closes all three. It does NOT close this one: here the invite IS authorized
//	at the moment it is inserted, IS pushed onto canonical history, and binds
//	legitimately. The defect is that canonicalStack.stash()/restore()/pop()
//	snapshot and mutate ONLY `cs.history` — addressMap and revokedMap are mutated
//	in place at canonical_stack.go:139-145 and are never unwound — so when the
//	confirmed-conflict resolver (canonical_stack.go:224-275) rolls that invite
//	back out of history and it is then rejected on re-insertion, consensus is
//	left holding an address->user binding for an update that is NOT in canonical
//	history and for an invitee who is NOT in the group.
//	FIXED-BY: making addressMap/revokedMap a projection of canonical history —
//	bound when an update is pushed, unwound when it is popped or restored.
//
// Avenue:        A7 rollback asymmetry.
// Attacker class: a legitimate group member who holds a TRANSIENT admin window.
// No forged signatures anywhere: every frame below is signed by
// the real key of its real actor, and every one of them is
// allowed at the moment it is applied.
// Frame count:   5 update frames + 1 confirmation, of which exactly one (the
// invite) is the attacker's.
// Preconditions: the attacker must be a member of the group and must know the
// group ID; the group must pass through a no-admin state, which
// this codebase treats as a supported state ("when no one in a
// group is an admin, anyone can promote anyone", group_state.go:483).
// Status:        FIXED — closed by the canonical-history projection, which
// unwinds the maps on pop/restore. A narrow authorization gate on the binding
// write does NOT close this one.
//
// Scenario (all timestamps are the real ordering; nothing is hand-forged):
//
//	T1  me (admin)  restricts user management            -> allowed, applied
//	T2  me (admin)  demotes herself (steps down)         -> allowed, applied
//	                                                        the group now has NO admins
//	T3  alice       promotes bob to admin                -> allowed (no admins), applied
//	                                                        UNCONFIRMED (alice only, 1/3)
//	T4  bob (admin) invites P, whose sole device is the
//	    attacker onion                                   -> ALLOWED (bob is admin), APPLIED
//	                                                        -> binds addressMap[atk] = P
//	T5  me          promotes alice to admin              -> DISALLOWED at the top of the
//	                                                        stack (me is not an admin and
//	                                                        admins is non-empty), but
//	                                                        CONFIRMED (me + alice, 2/3)
//
//	T5 therefore enters the confirmed-conflict resolver: it pops T4 (still not
//	allowed), pops T3 (now allowed, because with T3 gone admins is empty again),
//	identifies T3 as the conflict, finds T3 unconfirmed, and drops it. It then
//	re-inserts everything after the conflict — which is T4, bob's invite. On that
//	second pass bob is no longer an admin and user management is restricted, so
//	the invite is rejected and never re-applied.
//
// Net effect: the invite is gone from canonical history, P is not in the group,
// yet addressMap[attacker onion] == P survives. That is the asymmetry.
//
// ISOLATION NOTE — why the frames are inserted as rows and only reloadGroupConsensus
// is used: if these updates were driven through handleUpdateGroup, the applied
// invite at T4 would additionally make writeGroupConsensus -> createNewUserIfNeeded
// plant a persisted devices row for P at the attacker onion (that is avenue A3/A4,
// with its own tests and its own fix), and the binding would then survive the
// rollback for a second, unrelated reason. reloadGroupConsensus writes no device
// rows, so the binding observed below can only have come from the canonical_stack
// invite branch — which is the defect under test.
func TestBNC01_A7_RollbackAsymmetry(t *testing.T) {
	t.Parallel()
	me, alice, bob, groupID := createUsersAndGroups(t)
	meID := me.currentUserID()
	aliceID := alice.currentUserID()
	bobID := bob.currentUserID()
	base := time.Now().Unix()

	atk := bnc01NewOnion()
	poisonUser := bnc01SyntheticUser("Invitee", atk, 0)
	poisonID := poisonUser.ID
	poisonBytes, err := msgpack.Marshal(poisonUser)
	if err != nil {
		t.Fatal(err)
	}

	restrict := bnc01BuildUG(me, meID, groupID, base+1,
		updateGroupTypeChangeUserManagementPermission, []byte{permissionRestricted})
	stepDown := bnc01BuildUG(me, meID, groupID, base+2,
		updateGroupTypeDemoteAdmin, meID[:])
	promoteBob := bnc01BuildUG(alice, aliceID, groupID, base+3,
		updateGroupTypePromoteAdmin, bobID[:])
	invite := bnc01BuildUG(bob, bobID, groupID, base+4,
		updateGroupTypeInviteUser, poisonBytes)

	for _, item := range []struct {
		signer *Bounce
		ug     *updateGroup
	}{
		{me, restrict},
		{me, stepDown},
		{alice, promoteBob},
		{bob, invite},
	} {
		if err := me.database.Create(item.ug).Error; err != nil {
			t.Fatal(err)
		}
		if item.signer != me {
			bnc01CopySignature(t, me, item.signer, item.ug.ID, typeUpdateGroup)
		}
	}

	// ---- PHASE 1: the invite is allowed and applied, and binds legitimately ----
	before := bnc01ColdReloadStack(t, me, groupID)
	beforeTop, err := bnc01StackTop(me, before)
	if err != nil {
		t.Fatalf("no state after the first cold reload: %v", err)
	}
	if !beforeTop.userManagementRestricted {
		t.Fatalf("precondition broken: user management was not restricted at T1")
	}
	if beforeTop.isAdmin(meID) {
		t.Fatalf("precondition broken: me did not step down as admin at T2")
	}
	if !beforeTop.isAdmin(bobID) {
		t.Fatalf("precondition broken: bob was not promoted to admin at T3")
	}
	if !bnc01InHistory(me, before, invite.ID) {
		t.Fatalf("precondition broken: bob's invite was not applied at T4, so there is no " +
			"legitimately-applied invite to roll back")
	}
	if !beforeTop.isInvited(poisonID) {
		t.Fatalf("precondition broken: the applied invite did not invite %s", poisonID)
	}
	// Whether the applied invite created the binding at all. It does on this tree
	// and under the a/b/c gate fix. This is a LOG, not an assertion: if some
	// upstream change removes the invite-payload binding entirely there is nothing
	// left to leak and the security assertion below passes honestly — but the
	// mechanism will not have been exercised, so say so out loud.
	boundBefore := bnc01AddressMapGet(me, before, atk.id())
	boundLegitimately := boundBefore == poisonID
	t.Logf("phase 1 (invite applied): addressMap[attacker]=%s bound-to-invitee=%v",
		boundBefore, boundLegitimately)
	if !boundLegitimately {
		t.Logf("NOTE: the applied invite created no binding, so this run does not exercise " +
			"the rollback asymmetry; the assertion below can only pass vacuously")
	}

	// ---- PHASE 2: a confirmed conflicting promotion pops the invite back out ----
	conflicting := bnc01BuildUG(me, meID, groupID, base+5,
		updateGroupTypePromoteAdmin, aliceID[:])
	if err := me.database.Create(conflicting).Error; err != nil {
		t.Fatal(err)
	}
	// alice's confirmation of a promotion of alice: 2 of 3 users (author me +
	// alice) clears the >50% threshold at canonical_stack.go:224. This is a frame
	// alice would genuinely sign; no confirmation here is attributed to a user who
	// rejects the update it confirms.
	conf := bnc01Confirmation(alice, conflicting.ID, groupID)
	if err := me.database.Create(conf).Error; err != nil {
		t.Fatal(err)
	}
	bnc01CopySignature(t, me, alice, conf.ID, typeConfirmation)

	cs := bnc01ColdReloadStack(t, me, groupID)
	top, err := bnc01StackTop(me, cs)
	if err != nil {
		t.Fatalf("no state after the second cold reload: %v", err)
	}

	// Corroboration that the conflict resolver really ran and really rolled the
	// APPLIED invite back out. Each of these distinguishes this test from
	// A7(a/b/c): without the pop path they do not hold.
	if !bnc01InHistory(me, cs, conflicting.ID) {
		t.Fatalf("precondition broken: the confirmed promotion of alice did not win the " +
			"conflict, so the resolver never popped anything")
	}
	if bnc01InHistory(me, cs, promoteBob.ID) {
		t.Fatalf("precondition broken: the unconfirmed promotion of bob was not excluded, " +
			"so the invite was never invalidated")
	}
	if bnc01InHistory(me, cs, invite.ID) {
		t.Fatalf("precondition broken: the invite is still in canonical history, so it was " +
			"never rolled back")
	}
	if top.isInvited(poisonID) {
		t.Fatalf("precondition broken: the rolled-back invitee %s is still in the group", poisonID)
	}

	// SECURITY PROPERTY: canonical history was rolled back; the binding must have
	// been rolled back with it.
	if bnc01AddressMapGet(me, cs, atk.id()) == poisonID {
		t.Errorf("BNC-01 A7 rollback-asymmetry LIVE: the confirmed-conflict resolver removed "+
			"bob's invite from canonical history (invitee %s is not in the group and the "+
			"invite is not in history) but left attacker device %s -> user %s bound in "+
			"consensus; stash/restore/pop mutate cs.history only and never unwind "+
			"addressMap, so a binding now exists for an update that is not canonical",
			poisonID, atk.id(), poisonID)
	}
}

// ---------------------------------------------------------------------------
// A7 — durable impersonation of a REAL established contact: NOT REACHABLE
// ---------------------------------------------------------------------------
//
// Recorded as a Skip, not shipped as a passing/failing test, because its premise
// is unreachable.
//
// The dangerous form of A7 would bind the attacker onion to a REAL contact's user
// id (making the attacker sign as that admin engine-wide). That requires the
// receiver to hold ZERO device rows for the victim at the moment the poison invite
// replays, on EVERY cold reload. It is not reachable:
//
//   - The fixture (and any established contact relationship) leaves a device row
//     for the victim, so the DB-first branch (group_state.go:119 /
//     canonical_stack.go:126) seeds addressMap from the REAL address and Guard B
//     (canonical_stack.go:134) is skipped — the poison never binds. Verified
//     empirically: a nil-actor invite naming Alice (who has one device row) yields
//     addressMap[attacker] == NilID, unbound.
//   - The only zero-device-row state is a brand-new joiner mid-catch-up, and it is
//     TRANSIENT: the victim's genuine invite replays in the same batch and
//     createNewUserIfNeeded (consensus_store.go:1037) writes the victim's real
//     device rows, so the next cold reload skips Guard B and the forged action is
//     un-applied. That transient catch-up window is a distinct avenue (A8), not a
//     durable A7 result.
//   - Forcing the durable version requires DELETE-ing the victim's device rows,
//     which nothing in chat/ ever does (createNewUserIfNeeded only ever inserts
//     with OnConflict DoNothing), so a demo built on it is not protocol-reachable.
func TestBNC01_A7_RealVictimDurableImpersonation_Unreachable(t *testing.T) {
	t.Parallel()
	t.Skip("A7 durable binding to a REAL contact's id is unreachable without hand-deleting " +
		"device rows (nothing in chat/ deletes them; the DB-first branch seeds addressMap " +
		"from the real rows and Guard B is skipped). The transient catch-up variant is A8. " +
		"The reachable, durable A7 defect — a REJECTED invite poisoning addressMap for a " +
		"fabricated id — is covered by TestBNC01_A7a/b/c and _RollbackAsymmetry above.")
}

// BNC-01 suite — the catch-up avenues (A8 FIXED, A9 FIXED regression).
// See the suite header above for the convention: a FAILING test means LIVE.
//
// A8 exploits the deferred write in catch-up: device rows are only written at the
// END of the batch (catch_up.go:287 -> writeGroupConsensus -> createNewUserIfNeeded),
// so a joiner's in-memory addressMap is poisonable for the batch's whole duration.
// A9 is the original audit payload shape, closed by 9dd923d.

// -----------------------------------------------------------------------------
// A8 -- catch-up confirmation laundering. STATUS: FIXED.
//
// Attacker class: an outside stranger, with no membership and no device row on the
// joiner, who can deliver catch-up frames to her (catch-up frames are gossiped and
// replayed through the normal handlers, so any peer that can reach her onion can).
// Frame count: 2 forged updateGroups (a "consistent-shape" invite that binds the
// attacker onion to an admin the joiner does not yet hold device rows for, then
// a promotion signed by that onion claiming Actor = that admin).
// Preconditions -- what the attacker must KNOW: the target group's ID, the
// impersonated admin's user ID (named as both invitee and Actor), and the
// joiner's user ID (the promotion target). None of these are secrets among group
// members, but they are not derivable by a stranger who has never seen the group's
// traffic, so this is an attacker with visibility into the group, not an arbitrary
// internet host.
// Preconditions -- what must be TRUE of the victim: a fresh member (Carol) who is
// catching up. She knows her inviter (me) -- required so the "invited by someone
// you already know" gate (consensus_store.go:287) passes and the impersonated
// admin's real device rows do eventually get written -- but she has NO device rows
// yet for another admin of the group (Bob).
// Status: FIXED — the same canonical-history projection that closes A7, so the
// forged promotion is never accepted and no confirmation is ever signed.
// Mechanism: the invite binds addressMap[attacker] = Bob because Carol has no Bob
// device rows yet, so insertUpdateGroupIntoStack falls back to the
// attacker-supplied device (canonical_stack.go:126-141). While poisoned, the
// forged promotion (Actor=Bob, an admin) is accepted as canonical, and
// setRollbacksApplicationsAndGroupState calls sendConfirmation for it
// (consensus_store.go:259). Carol signs and persists a confirmation with HER OWN
// key. During that very write, Bob's real device rows are finally written, so a
// later cold reload re-seeds addressMap and Carol's local admin view self-heals
// (attacker unbound, Carol no longer admin) -- yet the confirmation row remains
// on disk and in the gossip scope.
//
// WHAT IS AND IS NOT CLAIMED -- read before treating this as a consensus takeover:
//
//	DEMONSTRATED (this is what the assertion checks): a transient, attacker-created
//	addressMap poisoning that lasts only for the duration of one catch-up batch
//	leaves a DURABLE artifact behind after the local state self-heals -- a
//	confirmation signed by Carol's own key, attesting to an admin promotion that no
//	admin ever authored. Local deletion is not retraction: updateGroup.AfterDelete
//	(update_group.go:103) does cascade confirmation deletes, reachable via
//	group.AfterDelete (group.go:70), ack.go:162/:187 and database.go:236 -- but
//	sendConfirmation has already broadcast it at group scope and the protocol has no
//	retraction frame, so Carol cannot take it back and it stands as non-repudiable
//	evidence attributed to her.
//
//	NOT DEMONSTRATED: that this confirmation moves an honest member's consensus.
//	Replayed at a peer that already holds Bob's real device rows, the forged
//	promotion is rejected by the actor guard at canonical_stack.go:99 -- the signer
//	is not bound to Bob there -- before any confirmation is counted, so the >50%
//	threshold at canonical_stack.go:224 is never reached for it. Confirmations only
//	matter for an update that a peer is prepared to consider, which means a peer in
//	the same transient no-device-rows state. This test does not exercise that, and
//	nothing here should be read as showing that it does.
//
// SECURITY PROPERTY: a member must never persist a confirmation (signed by her own
// key) for an admin action that was only authorized by transient addressMap
// poisoning. Asserted on PERSISTED state after the self-healing cold reload.
//
// Note the shape: the poison invite is CONSISTENT (dev.UserID == u.ID == bobID)
// precisely so it is INDEPENDENT of the A9/9dd923d fix -- which is why A8 remains
// live on this tree. Actor = NilID is the A7(a) bootstrap: an unbound signer's
// addressMap lookup returns NilID, so the canonical_stack.go:99 equality
// succeeds and the binding is written before the NOP/stateChangeAllowed checks.
// -----------------------------------------------------------------------------
func TestBNC01_CatchUpConfirmationLaundering(t *testing.T) {
	t.Parallel()

	me, _, bob, groupID := createUsersAndGroups(t)
	meID := me.currentUserID()
	bobID := bob.currentUserID() // the admin to be impersonated on the joiner

	// Pull the group creation the admin (me) authored.
	var gc groupCreation
	if err := me.database.Where("id = ?", groupID).First(&gc).Error; err != nil {
		t.Fatal(err)
	}
	base := gc.Timestamp

	// Carol: a brand-new joiner.
	carol := bnc01NewUser(t, "Carol")
	carolID := carol.currentUserID()

	meUser, _ := me.currentUser()
	me.attachUserDeviceListeners(&meUser)
	var mu user
	mb, _ := msgpack.Marshal(meUser)
	msgpack.Unmarshal(mb, &mu)
	seedCarriedUser(t, carol, mu)

	// Seed Carol's DB with the honest group history she is catching up on. We
	// insert the frames directly (no reload/write) so no device rows are written
	// yet -- exactly the state a joiner is in mid-batch.
	gc.SavedAt = 0
	if err := carol.database.Create(&gc).Error; err != nil {
		t.Fatal(err)
	}
	bnc01CopySignature(t, carol, me, gc.ID, typeGroupCreation)
	history := []struct {
		signer *Bounce
		ug     *updateGroup
	}{
		{me, bnc01BuildUG(me, meID, groupID, base+1, updateGroupTypeInviteUser, bnc01MarshalUser(bob))},
		{bob, bnc01BuildUG(bob, bobID, groupID, base+2, updateGroupTypeRespondToInvite, []byte{acceptInvite})},
		{me, bnc01BuildUG(me, meID, groupID, base+3, updateGroupTypePromoteAdmin, bobID[:])}, // Bob is now an admin
		{me, bnc01BuildUG(me, meID, groupID, base+4, updateGroupTypeInviteUser, bnc01MarshalUser(carol))},
		{carol, bnc01BuildUG(carol, carolID, groupID, base+5, updateGroupTypeRespondToInvite, []byte{acceptInvite})},
	}
	for _, item := range history {
		if err := carol.database.Create(item.ug).Error; err != nil {
			t.Fatal(err)
		}
		if item.signer != carol {
			bnc01CopySignature(t, carol, item.signer, item.ug.ID, typeUpdateGroup)
		}
	}

	// The attacker's device identity.
	attacker := newTestnet()
	attackerID := attacker.deviceID

	// Forged frame 1: a "consistent-shape" invite for admin Bob carrying a device
	// owned by Bob at the attacker's device.
	poison := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: NilID,
		Target:    groupID,
		Timestamp: base + 6,
		Type:      updateGroupTypeInviteUser,
		Data:      bnc01InvitePayloadTestnet(bobID, bobID, attacker),
	}
	poisonFrame := bnc01TestnetFrame(attacker, poison)

	// Forged frame 2: promote Carol to admin, Actor = Bob (an admin), signed by the
	// now-poisoned attacker device.
	promote := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: bobID,
		Target:    groupID,
		Timestamp: base + 7,
		Type:      updateGroupTypePromoteAdmin,
		Data:      carolID[:],
	}
	promoteFrame := bnc01TestnetFrame(attacker, promote)

	// Drive the catch-up path: handlers run with catchUp=true (which defers
	// writeGroupConsensus, exactly as handleCatchUp's per-frame loop does), then
	// the group consensus is written once at the end (catch_up.go:268-287).
	deliverFrame(carol, attackerID, poisonFrame, true)
	deliverFrame(carol, attackerID, promoteFrame, true)

	// Diagnostic: report whether the poison took hold in the transient in-memory
	// stack. When BNC-01 is LIVE this is true (and the confirmation below is
	// created); once the root cause is fixed the bind never happens, so this is
	// false and no confirmation is produced. Either way the security assertion is
	// the sole arbiter of pass/fail, so this stays a log, not an assertion.
	if stack, err := carol.currentGroupStack(groupID); err == nil {
		transient := bnc01AddressMapGet(carol, stack, attackerID)
		t.Logf("transient addressMap[attacker]=%s (poisoned-to-Bob=%v)",
			transient, transient == bobID)
	}

	// End-of-batch consensus write: this is where sendConfirmation fires and where
	// Bob's real device rows are finally written.
	carol.writeGroupConsensus(groupID)

	// Cold rebuild: addressMap re-seeds from the now-written device rows, so the
	// attacker device is unbound and Carol's admin status self-heals. We observe the
	// self-heal so the durable-artifact claim is meaningful (the local forgery is
	// gone; only the confirmation remains).
	carol.reloadGroupConsensus(groupID)
	carol.writeGroupConsensus(groupID)

	healedStack, err := carol.currentGroupStack(groupID)
	if err != nil {
		t.Fatalf("could not reload group stack after self-heal: %v", err)
	}
	healedBinding := bnc01AddressMapGet(carol, healedStack, attackerID)
	if healedBinding == bobID {
		t.Logf("note: attacker device still bound to Bob after cold reload (no self-heal); " +
			"the persisted confirmation below is still the security violation")
	}
	healed, _ := bnc01StackTop(carol, healedStack)
	t.Logf("after cold reload: attacker bound to Bob=%v, Carol admin=%v (local state healed)",
		healedBinding == bobID, healed.isAdmin(carolID))

	// SECURITY ASSERTION: Carol must not have laundered the forged promotion into a
	// durable confirmation signed by her own key. This is the persisted artifact
	// that survives the self-heal and poisons other members' consensus.
	var confs []confirmation
	if err := carol.database.
		Where("update_group_id = ? AND author = ?", promote.ID, carolID).
		Find(&confs).Error; err != nil {
		t.Fatal(err)
	}
	if len(confs) != 0 {
		t.Errorf("BNC-01 A8 LIVE: joiner persisted %d confirmation(s) signed by her own key (%s) "+
			"for forged admin promotion %s (Actor=Bob %s claimed via poisoned device %s); the "+
			"transient poisoning self-heals but this confirmation does not -- it survives on disk, "+
			"is gossiped at group scope, and cannot be retracted",
			len(confs), carol.localDeviceID, promote.ID, bobID, attackerID)
	}
}

// -----------------------------------------------------------------------------
// A9 -- original audit payload shape. STATUS: FIXED-BY: 9dd923d
// (hasValidDeviceGroup, device_group.go:52-54, rejects any device whose
// dev.UserID != u.ID).
//
// Attacker class: a legitimate but non-admin group member (Bob) of a group with
// RestrictUserManagement=false (the NewGroup default), so his invite is
// authorized without any forgery.
// Frame count: 1 inviteUser, signed truthfully by Bob with his own key.
// Preconditions: Bob must be a member of the group and must know the group ID.
// He does not need admin rights and does not need to know anything about the
// user id he fabricates.
// Payload: the original audit harness shape -- a user whose ID is random,
// carrying one device whose UserID is the ADMIN's id but whose Address is the
// attacker's onion:
// user{ID: <random>, Devices: [{UserID: <admin>, Address: <attacker>}]}.
//
// WHAT THIS ACTUALLY DID BEFORE 9dd923d -- verified by reverting the guard and
// re-running, NOT assumed from the payload:
//
//	hasValidDeviceGroup accepted the mismatched device, so the invite applied and
//	createNewUserIfNeeded persisted a devices row for the attacker's onion. The
//	row does NOT land under the admin's user id. createNewUserIfNeeded writes the
//	device twice: first the explicit per-device Create at consensus_store.go:1037
//	(which does write user_id = <admin>), and then the implicit GORM has-many
//	association upsert emitted by Create(&u) at consensus_store.go:1048, which is
//	ON CONFLICT (id) DO UPDATE SET user_id = excluded.user_id and overwrites it
//	with u.ID -- the RANDOM, attacker-chosen invited user id. So the durable
//	result is a devices row {address: <attacker onion>, user_id: <attacker-chosen
//	random ID>}: an address bound in persisted state to an identity the attacker
//	invented, invited into a real group, and fully controls.
//
//	The admin-impersonation escalation the original audit attributed to this shape
//	does NOT follow on this tree: addressMap[attacker] == adminID and
//	signedByUser(attacker, adminID) are both false in the reverted-guard run,
//	because of that same association upsert. Assertions for them were dropped from
//	this test rather than shipped as assertions that can never fire in either
//	direction. Attacker-chosen-identity planting is the real, verified impact, and
//	the single assertion below is exactly what flips when the guard is reverted.
//
// SECURITY PROPERTY: an invite carrying a device that claims to belong to a user
// other than the invited user must never persist a device row. Asserted on
// PERSISTED state after a cold reloadGroupConsensus.
// Current status: PASSES (the guard rejects the shape) => BNC-01 A9 closed.
// -----------------------------------------------------------------------------
func TestBNC01_AuditPayloadShape(t *testing.T) {
	t.Parallel()

	me, alice, bob, groupID := createUsersAndGroups(t)
	meID := me.currentUserID() // the admin whose id the forged device claims
	bobDevID := bob.localDeviceID

	attacker := newTestnet()
	attackerID := attacker.deviceID

	// The exact audit shape: random user id, device owned by the admin at the
	// attacker's device.
	forged := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: bob.currentUserID(), // a real, bound, non-admin member
		Target:    groupID,
		Timestamp: time.Now().Unix(),
		Type:      updateGroupTypeInviteUser,
		Data:      bnc01InvitePayloadTestnet(NewID(), meID, attacker, false),
	}
	// Signed by Bob, the legitimate member, so the canonical_stack.go:99 gate is
	// satisfied honestly -- the only thing standing between this frame and a
	// planted device row is hasValidDeviceGroup.
	frame := bnc01BounceFrame(bob, forged)

	// Alice (a peer member) receives and processes it live.
	deliverFrame(alice, bobDevID, frame, false)

	// Cold rebuild of Alice's consensus from persisted rows, so the assertion is
	// made on state that survives a process restart.
	bnc01ColdReload(t, alice, groupID)

	// SECURITY ASSERTION -- no device row planted for the attacker.
	var devCount int64
	if err := alice.database.Model(&device{}).
		Where("id = ?", attackerID).Count(&devCount).Error; err != nil {
		t.Fatal(err)
	}
	if devCount != 0 {
		t.Errorf("BNC-01 A9 LIVE: attacker device %s was planted as a device row on the victim "+
			"by a one-frame invite carrying a device whose claimed owner is not the invited "+
			"user; the row binds an attacker-controlled device to an attacker-chosen user id "+
			"in persisted state", attackerID)
	}
}

// ===========================================================================
// Gap 1 — reloadGroupConsensusSince truncates history outside the recompute.
// STATUS: FIXED — reloadGroupConsensusSince now recomputes the identity maps
// immediately after truncating cs.history, before the re-insert loop. Was
// reachable with frames only, by an ordinary group member.
// ===========================================================================

// TestBNC01_Gap1_PartialReloadStaleBinding
//
// Avenue:        Gap 1 (chat/consensus_store.go, reloadGroupConsensusSince)
// Attacker:      Mallory, a user who was legitimately invited into the group and
// accepted — an ordinary member. No forged identity, no planted device row, no
// admin rights, no second device.
// Frames:        1 updateGroup (plus 1 confirmation per re-trigger after a restart).
// Preconditions — what must be TRUE: Mallory's first canonical invite into the
// group sits at some timestamp T_inv. Nothing else.
// Preconditions — what the attacker must KNOW: the group ID and the timestamp of
// her own invite. Both were necessarily delivered to her.
//
// Mechanism:     reloadGroupConsensusSince unwinds cs.history back to the states
// older than the incoming frame's timestamp —
//
//	stack.history = append([]groupState{stack.history[0]}, untouchedState...)
//
// — and does NOT recompute cs.addressMap / cs.revokedMap there. The A7 fix rebuilds
// those maps only from the `defer b.recomputeDeviceMaps(cs)` at the top of
// insertUpdateGroupIntoStack, which runs on that call's EXIT. So the FIRST update
// re-inserted after the unwind is judged against the maps as they were BEFORE the
// unwind — a projection of a canonical history that no longer exists.
//
// Timestamps are attacker-chosen (settled author decision: updates are accepted
// with any timestamp), so Mallory picks a timestamp strictly older than her own
// invite. That truncates her invite out of history while leaving its addressMap
// binding in place, and her frame is the lowest-timestamped row the re-insert query
// returns, so it is the one frame evaluated against the stale map. The actor guard
// at the top of insertUpdateGroupIntoStack passes on a binding that canonical
// history no longer contains, and the frame is applied at a point in history where
// its actor is a total stranger to the group.
//
// Reach ceiling (measured, not assumed): the stale map can only ADD bindings, and a
// surviving binding belongs by construction to a user whose first canonical invite
// is at ts >= the truncation point — so at the truncated top that user is neither a
// member nor an invitee. stateChangeAllowed admits only updateGroupTypeBlock and
// updateGroupTypeRespondToInvite for a non-member, and RespondToInvite additionally
// needs isInvited(actor), false for the same reason. A sweep of all update types
// through this exact frame sequence found block is the only one that diverges. This
// is therefore state corruption and a consensus/restart divergence, NOT privilege
// escalation: the actor guard still binds signer to actor, so Mallory can only
// inject an update on her own behalf.
//
// Impact:        the victim's persisted group state stops being a function of the
// frames it holds. The live stack applies the block at a position BEFORE Mallory's
// own invite, so the live state has her simultaneously a member and blocked — a
// state no replay of the same rows produces. groups.blocked_users gains a row that
// no replay produces, and setGroupStateInDatabase only ever ADDS blocked users — it
// never removes one — so that row outlives the restart that corrects the stack.
// One confirmation frame (confirmation.go calls the same truncating reload, keyed
// on the same attacker-chosen timestamp) re-applies the corruption after every
// restart, so the attacker can flip the victim's canonical history back and forth
// indefinitely at one frame per flip.
//
// Security property: the canonical history produced by the incremental
// reloadGroupConsensusSince path MUST equal the canonical history produced by a full
// replay of the same persisted rows. An update a full replay rejects must not be
// canonical live, and must not leave persisted state behind.
func TestBNC01_Gap1_PartialReloadStaleBinding(t *testing.T) {
	t.Parallel()
	me, alice, _, groupID := createUsersAndGroups(t)
	mallory := bnc01NewUser(t, "Mallory")

	malloryID := mallory.currentUserID()
	malloryDevID := mallory.localDeviceID
	tInv := time.Now().Unix() + 1000

	// --- honest prior history, delivered as real frames through the real handler ---

	// Alice, an ordinary member, invites Mallory.
	invite := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: alice.currentUserID(),
		Target:    groupID,
		Timestamp: tInv,
		Type:      updateGroupTypeInviteUser,
		Data:      bnc01MarshalUser(mallory),
	}
	deliverFrame(me, alice.localDeviceID, bnc01BounceFrame(alice, invite), false)

	// Mallory accepts.
	accept := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: malloryID,
		Target:    groupID,
		Timestamp: tInv + 1,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	}
	deliverFrame(me, malloryDevID, bnc01BounceFrame(mallory, accept), false)

	if st, err := me.currentGroupState(groupID); err != nil || !st.isMember(malloryID) {
		t.Fatalf("precondition: Mallory is not a member after her invite and accept (err=%v)", err)
	}

	// --- the single attack frame: dated 500s before Mallory's own invite ---

	block := &updateGroup{SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce(),
		ID: NewID()}, Actor: malloryID,
		Target:    groupID,
		Timestamp: tInv - 500,
		Type:      updateGroupTypeBlock,
		Data:      []byte{},
	}
	deliverFrame(me, malloryDevID, bnc01BounceFrame(mallory, block), false)

	liveStack, err := me.currentGroupStack(groupID)
	if err != nil {
		t.Fatalf("currentGroupStack: %v", err)
	}
	liveCanonical := bnc01InHistory(me, liveStack, block.ID)

	liveTop, err := bnc01StackTop(me, liveStack)
	if err != nil {
		t.Fatalf("top of live stack: %v", err)
	}
	contradictory := liveTop.isMember(malloryID) && liveTop.isBlocked(malloryID)

	var gRow group
	if err := me.database.Select("blocked_users").Where("id = ?", groupID).Find(&gRow).Error; err != nil {
		t.Fatal(err)
	}
	blockedPersisted := strings.Contains(gRow.BlockedUsers, malloryID.String())

	// Ground truth: rebuild the stack from exactly the same persisted rows.
	coldStack := bnc01ColdReloadStack(t, me, groupID)
	coldCanonical := bnc01InHistory(me, coldStack, block.ID)

	if coldCanonical {
		t.Fatalf("test is not measuring what it claims: a full replay also accepts the " +
			"backdated block, so there is no incremental-vs-full divergence to detect")
	}

	// SECURITY ASSERTION 1 — the live stack must agree with a full replay.
	if liveCanonical {
		t.Errorf("Gap-1 LIVE: a backdated updateGroup(type=block) from a member is canonical " +
			"on the live stack but rejected by a full replay of the same rows. " +
			"reloadGroupConsensusSince truncated the actor's own invite out of cs.history " +
			"without recomputing cs.addressMap, so the actor guard in " +
			"insertUpdateGroupIntoStack passed on a binding canonical history no longer contains")
	}

	// SECURITY ASSERTION 2 — the resulting state must be one some replay produces.
	// A legitimate (forward-dated) block by Mallory would leave her blocked and NOT a
	// member; only the ordering corruption yields both at once.
	if contradictory {
		t.Errorf("Gap-1 LIVE: the block landed in history BEFORE the invite that binds its "+
			"signer, so the live top has %s simultaneously a member and blocked — a state no "+
			"ordering of the persisted rows produces", malloryID)
	}

	// SECURITY ASSERTION 3 — persisted rows must not carry the effect.
	if blockedPersisted {
		t.Errorf("Gap-1 LIVE: groups.blocked_users for %s now lists %s, which no replay of the "+
			"persisted update_groups rows produces; setGroupStateInDatabase never removes a "+
			"blocked user, so this row outlives the restart that corrects the stack",
			groupID, malloryID)
	}

	// SECURITY ASSERTION 4 — the divergence must not be re-triggerable. After the cold
	// reload above (which models a restart), one confirmation frame keyed on the same
	// attacker-chosen timestamp runs the same truncation again.
	conf := bnc01Confirmation(mallory, block.ID, groupID)
	deliverStored(me, malloryDevID, mallory, conf, false)

	retriggered, err := me.currentGroupStack(groupID)
	if err != nil {
		t.Fatalf("currentGroupStack after confirmation: %v", err)
	}
	if bnc01InHistory(me, retriggered, block.ID) {
		t.Errorf("Gap-1 LIVE: one confirmation frame re-applied the backdated block after a " +
			"full replay had correctly rejected it (handleConfirmation calls the same " +
			"truncating reload with the attacker's timestamp), so the corruption is repeatable " +
			"after every restart")
	}
}
