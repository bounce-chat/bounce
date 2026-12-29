# Bounce Technical Design

This document will build Bounce up from basic components.  It's a high-level overview intended to familiarize you with the concepts behind Bounce.

## The Network and Device Handshake

Bounce instances communicate with each other via one or more embedded overlay networks.  Tor is used currently, and devices can attach additional networks over time.  Overlay network keys are only ever used to sign a network address's consent to serve as a listener for a Bounce device; all Bounce protocol frames are signed by the device's own ML-DSA-87 signing key.

Every network connection undergoes a bidirectional **device handshake** before any Bounce frames are exchanged:

1. **Protocol generation banner:** Both sides exchange a fixed header (`"bounce"` + big-endian uint32 protocol generation) and immediately disconnect if their generations differ.
2. **Identity and challenge exchange:** Both sides send their signing key generation, ML-DSA-87 public signing key, and a 32-byte random challenge.  Each side derives the peer's device ID from `(SignatureGeneration, PublicSigningKey)`.  When dialing a known device or pairing sync string, the dialer checks that the accepter's derived device ID matches the expected device ID and closes the connection before sending its own proof if it does not.
3. **Transcript-bound ownership proof:** Both sides sign a BLAKE3 transcript binding the protocol generation, signer role (dialer vs. accepter), both device IDs, and both challenges with their ML-DSA-87 private key and verify the peer's proof.

Once the handshake succeeds, the connection is wrapped in a `deviceTunnel` whose local and remote addresses are the authenticated Bounce device IDs.  All higher-level engine logic identifies connected peers by device ID rather than by overlay network address.

## User Identities

A user has a few basic properties like a name and profile image, and a collection of devices they own known as a "Device Group".

### Device Identities and Listeners

Every device (both regular and encrypted) generates a persistent ML-DSA-87 signing keypair (`SignatureGeneration = 1`).  A device's Bounce ID is deterministically derived from a domain-separated BLAKE3 hash of its `SignatureGeneration` and `PublicSigningKey`, and its `SelfSignature` commits to all wire fields of the device record.

Network reachability is represented separately by **Listeners** (`Network`, `Address`, `Timestamp`).  A device attaches a listener by broadcasting an `updateDevice` of type `updateDeviceTypeAddListener` whose payload carries the network name, overlay address, and a `NetworkSignature` produced by that network's key over `(deviceID, network, address, timestamp)`.  The enclosing `updateDevice` frame is signed by the device's own ML-DSA-87 key, providing mutual consent between the device and the network address.

Listeners obey three invariants:
- Every device must carry at least one valid, verified listener (`CarriedAddListeners`) to be admitted or saved.
- Listeners are append-only and unique per `(device, network)`: once a device has a listener on a network (such as `tor`), it can never be replaced or removed, though listeners on new networks may be appended later.
- Device records carried over the wire (in `device` frames, `addUser`, `syncDevice`, `groupCreation`, `updateGroup` invites, and `updateUser` encrypted-device announcements) carry their verified `addListener` frames alongside them so recipients always know how to reach the device.

### Device Groups

A device group is a set of devices owned by the same person.  They are defined as a tree structure of mutual ML-DSA-87 signatures over device IDs and signing keys.  This means that any device can add a new device to the group, and devices have to consent to be added.  Every device also self-signs all wire fields of its device record to prove that it approved its binding to the user and prevent tampering or claims from other users.

For example:
1. A user creates their Bounce profile on their phone, and their device group consists of just one device, the phone
2. The user now wants to add their laptop to their profile, which has its own ML-DSA-87 signing key and local listener(s)
3. The phone signs the laptop's device identity (consenting to add), and the laptop signs the phone's device identity (consenting to be added)
4. The phone constructs a provisional device record but does not save it, then sends it to the laptop with the profile details
5. The laptop self-signs its device record, attaches its verified carried listeners, saves the profile, and broadcasts its completed device frame
6. The phone and other peers accept the device through the normal device validation path

The above process can repeat indefinitely, with the phone able to add another device, and the laptop now also able to add devices and extend the device group.  The device group that you own is known as your "sync devices".

### Revoking Devices

Any device can revoke another member of the device group by broadcasting a signed frame that does so.  Revocation is always at the device level, never at the individual listener level: trust is anchored in the device's ML-DSA-87 signing key rather than in any overlay network key.  Revoking a device does not revoke any other devices that device previously added.  Revoked devices are marked as revoked and lose the ability to do anything, but they are retained in the device group forever, as their keys might be necessary to validate the historic mutual signatures in a device group.

A revoke carries the IDs of devices introduced by the revoked key that the revoker still recognizes.  Recipients remove introduced devices outside that set, to prevent a revoked device from being able to continue to add new devices to the device group via a backdated timestamp.

Losing control over device keys can destroy a device group.  If a bad actor steals a device they can revoke the legitimate devices in the group, and other users will not be able to tell that this was done by a bad actor.  If a device is stolen, a race occurs to revoke that device before it revokes you, potentially leading to an unrecoverable loss of control over your identity.  Such is the nature of distributed cryptographic systems.

## Frames

All communication between Bounce instances occurs by sending frames, defined as golang structs.  Frames do not have a request-response cycle, all communication is asynchronous and event-driven.  When a frame is received, it is sent to a corresponding handler function for processing.  Frames are encoded with msgpack and sent on the wire via a 14-byte big-endian Type-Length-Value-Signature (TLV-S) header followed by the payload and optional signature bytes:

```
[type: uint16 BE][payloadLen: uint32 BE][sigVersion: uint32 BE][sigLen: uint32 BE][payload][sigData]
```

### Frame Signatures

Frame signing is handled at the protocol envelope rather than embedded inside individual frame structs.  A `sigVersion` of `0` (requiring `sigLen == 0`) indicates an unsigned frame, used for control, reference-flow, pairing/sync, and encrypted-host transport frames.  A non-zero `sigVersion` identifies a `SignatureAlgorithm` implementation (`version = 1` is ML-DSA-87 over a domain-separated BLAKE3 hash of `(frameType, payload)`), and `sigData` carries `DeviceID (32 bytes) || RawSignature`.

- **Incoming verification:** Live socket reads, `catchUp` batches, `sealedFrame` payloads from encrypted hosts, and carried `signedFrameBlob` updates (`CarriedAddListeners`, `DeviceRevocations`, `UserUpdates`, and `departedGroup` tombstones) all pass through the same signature parser before reaching handlers.  Signed frame types arriving unsigned or with an invalid signature are dropped without acknowledgment.
- **Forward compatibility:** If a frame declares an unknown non-zero `sigVersion` with `sigLen` within the maximum signature size (64 KiB), the wire reader skips its payload and signature bytes without closing the socket and drops the frame without acknowledging or refusing it, so peers re-offer it once the client upgrades.  (Frames with `sigVersion == 0` and `sigLen != 0`, or with `sigLen` exceeding the cap, are protocol errors and close the connection.)
- **Deferred verification:** Only `groupCreation` (which carries its creator's device keys) and `updateGroup` frames inside a catch-up (which may precede the invite introducing their signer) may reach their handler before the signer's key is locally known; they are verified once those keys are available.
- **Persistence and write enforcement:** Verified (and permitted deferred) signatures are stored atomically in a dedicated `signatures` table together with the exact signed wire payload and deleted automatically when their owning frame is deleted.  When writing a signed frame type on the wire or into a catch-up/sealed envelope, Bounce loads its signature from storage (or from memory for ephemeral frames such as typing indicators) and refuses to emit the frame if the signature is missing.

## Scopes

Frames are distributed by broadcasting them to a scope via a basic gossip protocol.  The broadcast function loads all the devices that are in scope and writes the frame to any device that is online and has not already acknowledged the frame.  In some special cases frames are sent speificially to one device, for example, when a new device is joining an existing profile, it sends a secret to the device that is adding it. 

### Sync

The sync scope consists of your sync devices.  Frames that might be sent to your sync devices include messages to yourself, and settings that only impact your devices (like which chats you have muted, or your default message retention settings).

### User

The user scope contains all of your sync devices, as well as all of the devices belonging to one other user.  This is used for direct messages, as well as settings related to a DM (message retention, etc).

### Group

The group scope is used for group messages and contains all of the devices belonging to all of the users who are members of the group.

### GroupWithInvites

The GroupWithInvites scope extends the group scope to include the device groups of all of the users who have a pending invite.  This scope is used for all of the metadata about a group (see: Group Consensus), including its creation, any name or image changes, as well as changes to the list of invited and active members.  This allows users to see the group details before they join, but prevents them from having access to group messages until they join.

When a user with an invite accepts the invite and becomes a member, they go from being in the GroupWithInvites scope to being in the Group scope for that group, and as a result can see all of the historic messages for the group.

### Global / Overlap

The global scope is used to share profile updates with all known contacts and includes all devices associated with known users.  When a user updates their name or profile picture, this is broadcast using the global scope.  When a user receives someone else's globally scoped updated, the user broadcasts it to the best of their ability using the Overlap Scope.  The overlap scope is defined as all devices belonging to users who share a group with the user in question.  This way, if user A changes their name, and you know user A is in a group with user B, you know it's safe to send that update to user B, since they will necessarily be in user A's global scope.  Both you and user A might be friends with user C, but if you don't share a group you can't be certain of that, and so you do not share the update with user C.

### Custom

The custom scope uses records in the database that define a specific set of devices.  This is used when the context for a scope is disappearing, but it is important to share a frame with certain devices.  For example, when a group is deleted, the group is removed from the database.  But the frame that deletes the group should be saved, and shared with any members of the group who might come online later and need to be informed.  This is accomplished by saving the devices that are in the group in a custom scope, deleting the group, and preserving the delete action with that custom scope.

## Peering

Each instance of Bounce attempts to connect to peers by device ID.  When dialing a peer (`tryDialing(deviceID, networkPreference)`), Bounce loads that device's stored listeners, filters and sorts them according to the caller's network preference order, and dials each listener in turn until one completes the bidirectional device handshake for that `deviceID`, failing over to less preferred networks if earlier ones are unreachable.  Bounce instances always attempt to dial all of their sync devices.  Users and groups are dialed if they have been interacted with in the last 30 days, or if there is data on that device for those users or groups (for example, you might not dial someone you haven't written in 3 months, but as soon as you have a pending message for them, you dial them).  When dialing a user or group, 4 random devices from that scope are selected to be dialed.  Bounce will continue to try other devices until there are 4 representatives of the scope connected, if possible.

## Delivery Tracking and References

In order to prevent re-delivering frames, Bounce keeps track of which devices have received a frame.  This is done by sending an ack frame back to the source of a frame after successfully handling it, and saving a delivery record when an ack is received.  Acks are always from one device to another, Bounce has no mechanism to indirectly learn if a device has a frame.  When two devices connect, both can search for frames that other should have but might not have.  After exchanging this list of IDs, both devices can look for frames they need from the other, and request them.  This allows two devices to only share data that the other doesn't have when syncing back up, and is known as the "reference flow", as devices pass around "references" (consisting of the ID and type of a frame) to each other.

### Reference Offer

The reference offer is the first step in the reference flow.  Every time a device opens a socket to another device, it checks if it has any frames to offer that peer.  To generate a reference offer, a device checks every frame that the peer is authorized to have, and if there is no record of that peer acking the frame in the past, a reference to the frame is included in the reference offer.

A reference offer has a maximum number of frames it can hold, and when there are more frames than that to include, the reference offer is sorted, truncated, and marked as incomplete.  Peers handling incomplete reference offers mark that peer as having more references waiting, and after the reference flow completes with the first offer, it asks for the next offer to be sent.

### Reference Request

When handling a reference offer, a device checks each reference and sees if it has the frame in the database.  If it already has the frame, it includes the reference in an ack that gets sent back to the peer.  If it doesn't have the frame, it includes the reference in a reference request that gets sent back to the peer.

### Catch Up

When handling a reference request, a device iterates through the references and confirms that the requesting peer does indeed have the right to view the frame.  It first loads only the frame IDs and local save times needed to order the response, then loads the frames one at a time until the catch up's size limit is reached.  If more requested frames remain, the catch up is marked as incomplete; after processing it, the device sends another reference request for the remaining frames.  Only one catch up may be queued or written for a remote device at a time, and further requests are ignored until that catch up is written or dropped, to prevent a peer from being able to exhaust memory.

When handling a catch up, each frame is sequentially processed by the same handler that would process it if it was received in real time on the wire.  However, when handlers know that a frame is part of a catchup, they forgo some calls into the UI.  The catch up handler keeps track of which UI states might need to be updated, and updates them in bulk after all of the frames are processed.  This prevents the UI from replaying everything that happened while the device was offline in sequence, and simply brings the UI up to speed all at once.

## Adding Users

Users add each other using the following flow:

1. One of the users generates a random secret that is valid for 5 minutes.  This is known as the "offer user".
2. The offer user displays a pairing sync string of the form `<network>://<address>:<deviceID>:<secret>`.  This information is scanned or pasted by the other user, which is known as the "requester user".
3. The requester user parses the sync string and connects to `<address>` over `<network>`, pinning `<deviceID>` during the device handshake so the secret is only transmitted after the remote device proves ownership of `<deviceID>`.  It then sends an "add user request", which is a structure containing the secret, as well as the entire requester user's user structure (which includes their ID, name, device group, carried device listeners, etc).
4. The offer user receives this request and ensures the secret is correct and not expired, then validates the user inside, making sure the device group and carried listeners are valid, the data doesn't conflict with any existing users, and that the request came from one of the devices in the requester user's device group.
5. The offer user accepts this request by sending an "add user request accepted" structure.  This structure contains the offer user's user structure, as well as the offer user's device's signature of a hash of the requester user's user structure that was provided in the add user request.
6. The requester user receives this, validates the offer user data, and uses their device to sign a hash of the offer user data.  The requester then creates the final "add user" struct.  This struct includes both of the full user structures, both of the signatures, and the device IDs of both signing devices.  The requester user runs this add user through the add user handler, and broadcasts it to all of their devices and all of the offer user's devices.

The add user struct that was created by this process contains proof that a device belonging to each user's device groups consented to the adding of the other user.  It can be shared with any device that is a member of either user's device group now or in the future, and so long as neither of the signing devices are revoked, it can be used to add the contact.  This design makes it possible for a device to add a user it has never seen before, without hearing about that user from one of its sync devices.  For example:

1. Offer user A owns a laptop and phone
2. Requester user B owns a desktop
3. A's laptop does the add user flow with B's desktop while A's phone is offline
4. A's laptop goes offline, then A's phone comes online, and still doesn't know anything about user B
5. User B's desktop can dial user A's phone now, and prove that user A's laptop added user B as a friend while the phone was offline

## Sending Messages

With the above out of the way, sending messages is straightforward.  A user creates a message structure containing the text of their message, as well as the IDs of any attachments, and signs it.  If it is a direct message, it is user-scoped to the counterparty of the direct message thread.  If it is a group message, it is group-scoped to the group.  The message is then broadcast and gossiped to any devices that are online, and any devices that are offline will pick it up via the reference flow when coming back online.  Upon seeing a message, users can broadcast read receipts, which are scoped and distributed in the same way.

## Group Consensus

The state of groups (including the group attributes, like the name and settings, as well as who is a member or invited, and the permission of the members) must be consistent across all devices with the same data, regardless of the order that data was received in.  This is accomplished via a process called "group consensus".

Groups are created via a frame called a "groupCreation", which defines the original state of the group, and changes to groups are accomplished via atomic updates known as "updateGroups".  The ID of a group is derived from a hash of the original state as defined by the groupCreation, making it impossible for a client to lie about the original state of a group and still be referring to the same group.  Updates are applied in timestamp order, however relying just on the timestamps opens up a trivial vulnerability.  Consider the following situation:

1. Group G contains admins A and B
2. A decides to revoke B's admin status via an updateGroup, and broadcasts it
3. B sees this and immediately broadcasts an updateGroup that revokes A's admin status with an earlier timestamp

In a naive implementation, B always wins.  Bounce instances are eventually-consistent and need to be able to handle out of order data, so they have no way to tell that B is lying about the timestamp.

Bounce imperfectly solves this problem by having clients broadcast a "confirmation" when they see a valid updateGroup, which is simply a signature of the update.  When a conflicting update is encountered, the update with the later timestamp can still be considered the valid one if it has the majority of users confirming it and the earlier one does not.  This means that if A can get their revoke seen by a majority of users in the group before B broadcasts the conflicting "earlier" update, B will never be able to undo that change by sharing their conflicting update with an earlier timestamp.  Either way, all of the devices will share the same state of the group regardless of what happens.

Group consensus is implemented as a stack.  The stack begins with the group creation, then updates are applied in timestamp order.  If an update cannot be applied for any reason (permission issue, membership, etc), the stack is popped until the conflicting update is discovered.  The conflicting updates are compared, and the "earlier" one wins unless the "older" one has >50% of users confirming it and the earlier one does not.  Once all of the updates are pushed onto the stack and deconflicted this way, the stack contains the set of accepted canonical updates to the group, and the user broadcasts confirmations for any of these updates they have not already confirmed.  The current group state can then be determined by starting with the original state in the groupCreation, and applying all the valid updates in order.

## Files

Distributing files is an important part of several features in Bounce.  Users and groups can have icons, and messages can have both image and file attachments.  Files are identified by ID and are distributed as a hash list, each hash created from a chunk with a maximum size of 1MiB.  Small files (20MiB or less) are embedded in Bounce's blobs directory, and are automatically downloaded by clients.  This size also serves as the limit for user and group icons, and for images displayed in messages.  Larger files are "seeded" off disk where they are and are not copied into Bounce's blobs directory.  The exception is a file that cannot be relied on to stay readable where it is, such as one picked from cloud storage on Android: it is copied into the blobs directory when it is sent.

### Chunk Offers

A chunk offer is a frame that indicates a device has a chunk, for the purposes of informing other clients where they can get the data from.  When a client distributes a file, they broadcast a chunk offer for each chunk in the file, and clients that want the file send back "chunk requests", asking the device with the data to send it over.  Once the clients receive the data, they broadcast their own chunk offers for the same chunk, indicating they now have the data as well.  Once a file is on several devices, new devices have options for where they can get chunks, and implement a strategy to parallelize requesting different parts of the file from different devices, in a process comparable to bittorrent.

Bounce clients attempt to keep two sockets open with each peer they connect to, and always limit chunk sending to one socket when multiple are available.  This prevents a chunk that is slow to send from blocking smaller messages that should remain low latency, like typing indicators and messages.

## Encrypted Devices

The goal with encrypted devices is for them to serve the role of a normal device, in that they are able to receive, broadcast, and reference frames, including file chunks, without being able to read any of the content of the frames or generate their own new frames.  The encrypted device should only have access to the minimum amount of metadata required to accomplish this.  This enables hosting instances of Bounce in less-trusted environments, such as VPSes, without concern that compromise of those hosts would result in a breach of confidentiality or loss of control over one's identity in Bounce.  Encrypted devices, however, cannot be used to recover ones identity in the case that all regular devices are lost.

### User Keys

To facilitate encrypted devices, each user has a persistent ML-KEM-1024 keypair (for wrapping conversation and group key material) and a persistent ML-DSA-87 signing keypair (for authenticating ownership and management actions to encrypted devices).  Initial keys are created when the profile is created, and they are rolled whenever the user revokes a device.  Each regular device also has its own ML-KEM-1024 keypair so user key rolls can be wrapped exclusively for unrevoked sibling devices.

### Group Keys

Groups have keys in the form of a symmetric key chain known by all members.  This is first defined in the group creation, and is rotated whenever the size of the group decreases (or when a member revokes a device).  When a key is rolled, the new secret is ML-KEM-1024-encapsulated individually for each recipient who should still have access, using their user KEM public key.  Key rotations can happen asynchronously, and the consensus process orders them so a final key can be derived.  Should frames fail to decrypt with the latest key, other keys are tried based on previous states of the group, so out of order and asynchronous events are still possible.

### DM Keys

Each direct message pair shares a random symmetric secret that derives their DM mailbox on encrypted devices.  For contacts added via `addUser`, the initial DM secret is ML-KEM-1024-wrapped for both users and carried inside the mutually signed `addUser` frame.  For users who only met through a shared group, the first DM secret is established on demand via a `setDMSecret` `updateDM` frame bootstrapped through a shared group mailbox.  Whenever a user rolls their user KEM key, they emit a fresh `setDMSecret` wrapped to their new KEM public key and the counterparty's KEM public key, sealed into the previous DM mailbox so the counterparty heals asynchronously while any revoked device holding the old DM secret cannot decapsulate the new one.

### Mailboxes

Frames on an encrypted device are addressed to mailboxes rather than to users.  Every conversation has a secret that only its participants hold: a user's own devices share a sync secret derived from the user's KEM private seed, two users share their DM secret, and a group's members share the group's key chain.  A mailbox is derived directly from that conversation secret; its label is a pseudorandom value that changes whenever the underlying secret rotates (on group key rotations, DM key rotations, or user KEM key rolls) and nothing about a label reveals which conversation, or which users, it belongs to.

To store a frame on an encrypted device, a normal device seals the frame under a fresh per-copy encryption key and assigns the copy a random ID.  It then attaches one mailbox entry per conversation the frame belongs to, each carrying the mailbox label, the copy's key wrapped under that conversation's secret, and a deduplication tag so the host can recognize the same frame relayed by multiple peers without seeing its real ID.  A user's own devices hold every DM and group secret the user holds, so they read the user's frames through the same mailboxes as everyone else; the sync mailbox is used for frames with no conversation (such as drafts and device records) and as a bootstrap entry on the owner's own hosts for new contacts, DM key updates, and group invites so offline sibling devices can discover them before knowing their keys.

A frame a user writes for everyone they know, such as a change to their profile, is sealed to every group they are in and to the DM they share with each user who is in none of those groups.  Each group's members are reached through that group's one mailbox, so nobody is left out however many users that is, and the frame is in the same mailboxes every time it is sealed.  On another user's encrypted device such a copy carries only the groups shared with that user, or failing any, their DM.  On the author's own encrypted devices it carries all of them, which tells those devices that these mailboxes have a member in common.

To query for frames, a device derives the mailboxes it can read for a given encrypted device's owner and sends their labels in a mailboxRequest, opening whatever comes back with the matching secret and copy ID.  The request is re-sent per host whenever that host's scoped label set changes, so a host learns about a new shared contact, group, or key shortly after the device does.

When a user rolls their keys, the `ReplaceKeys` frame carries the new user key set encrypted under a fresh key that is ML-KEM-1024-wrapped individually for each unrevoked sibling device's per-device KEM public key.  That frame is sealed into the user's sync mailboxes (including prior user keys' sync mailboxes) on the owner's own hosts only, so an offline sibling device can fetch it from its old sync mailbox and jump straight to the new keys, while a revoked device reading the old sync mailbox has no wrap and cannot decapsulate the new user keys.

### Encrypted Reference Flow

Encrypted devices do not know which devices belong to which users, only which labels each connected peer has asked for.  On every connection to a known encrypted device, the normal device sends its scoped `mailboxRequest` first, and the encrypted device answers with a reference offer of the stored copies in those mailboxes it has not already delivered to that peer, by copy ID and in the order they arrived.  The normal device requests the ones it has no delivery record for, and the encrypted device serves them in that same order, staged like any other catch up.  The normal device opens them, replays the frames inside through the normal handlers (recording delivery against the host for each inner frame), and acks only the copy IDs of the ones it accepted.

For uploads in the other direction, normal devices never send a plaintext `referenceOffer` to an encrypted device, so an encrypted device never sees real frame IDs or real frame types.  Once the host's initial download offer/catch-up has finished, the normal device computes what is still undelivered locally and streams sealed copies directly in staged `catchUp` batches (at most a catch-up budget at a time, in the order a plain catch-up would carry them).  The host deduplicates any frame relayed by multiple devices using its mailbox tags and acks each copy by its random copy ID; the sender maps each ack back to the real frame for delivery tracking and sends the next batch once the current batch is acked.

### Pairing and Ownership

An encrypted device owns its own persistent ML-DSA-87 signing keypair and verified local listener(s), and starts unclaimed with a one-time setup key presented as a sync string (`<network>://<address>:<deviceID>:<secret>`).  To claim it, one of the owner's normal devices dials that sync string (pinning the encrypted device's ID in the device handshake), sends the setup key and the owner's ML-DSA-87 public signing key, and exchanges mutual signatures binding the encrypted device's ID to the owner's user ID; the setup key is then cleared.  The owner announces the encrypted device on their user record (`updateUserTypeAddEncryptedDevice`) carrying its signing key generation, ML-DSA-87 public signing key, verified `CarriedAddListeners`, and binding signature, so contacts can verify the pairing, store its signing key and listeners, and dial or verify offers from that host.

The encrypted device also needs to know which connected peers are its owner's own devices, because only the owner may store arbitrary frames.  It sends an `encryptedReferenceOfferChallenge` containing random bytes.  The regular device signs the challenge together with both device IDs using its user ML-DSA-87 signing key under a dedicated challenge context, and sends back its public signing key and the signature.  The labels an owner asks for are remembered as the owner's mailboxes, and anyone else may only store frames addressed to one of those: that is how the devices of contacts the encrypted device has never met deliver to the owner, without the device learning who they are.  Those frames are stored in a separate, bounded tier so that strangers cannot fill the device.

### Encrypted File Storage

When files are distributed, the file structure contains an encryption key, as well as an encrypted version of the hash list.  This means that any device with the file knows how to request and decrypt encrypted versions of the chunks that make up the file.

Encrypted devices do not have access to these file structures or chunk offers, and so they cannot know which chunks they should be requesting to store.  Therefore, file storage works in the other direction for encrypted devices: regular devices send encryptedChunkStorageRequests to encrypted devices, asking them to store a chunk of ciphertext and to distribute it to a set of mailboxes, the same labels the file's frames are addressed to.  Encrypted devices do so when the request comes from their owner or names one of the owner's mailboxes, fetching one chunk at a time from each peer that has some waiting, and once they have the data they offer the encrypted chunk to any peer that has asked for one of those labels, via an encryptedChunkOffer signed by the encrypted device.  Regular devices can use these encryptedChunkOffers alongside regular chunkOffers when strategizing how to download a file.
