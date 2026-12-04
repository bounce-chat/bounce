package chat

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/alecthomas/assert/v2"
	"github.com/cretz/bine/torutil"
	"github.com/cretz/bine/torutil/ed25519"
	log "github.com/sirupsen/logrus"
)

var hostsMutex sync.Mutex
var hosts = map[string]*testnet{}

var networkTracking sync.Mutex
var networkWaiting = map[string]chan bool{}
var broadcast = map[string][]frameReference{}
var acked = map[string][]frameReference{}

type testnet struct {
	publicKey  ed25519.PublicKey
	privateKey ed25519.PrivateKey
	incoming   chan net.Conn
}

func newTestnet() *testnet {
	keypair, _ := ed25519.GenerateKey(rand.Reader)
	t := &testnet{
		publicKey:  keypair.PublicKey(),
		privateKey: keypair.PrivateKey(),
		incoming:   make(chan net.Conn),
	}
	hostsMutex.Lock()
	hosts[t.Address()] = t
	hostsMutex.Unlock()

	return t
}

func (t *testnet) Load(_ string, _ []byte) {}

func (t *testnet) Rekey(_ string, _ []byte, _ []byte) error { return nil }

func (t *testnet) Start(callbacks NetworkCallbacks) {
	callbacks.NetworkOnline()
	select {}
}

func (t *testnet) Address() string {
	return torutil.OnionServiceIDFromV3PublicKey(t.publicKey)
}

func (t *testnet) Name() string {
	return "testnet"
}

func (t *testnet) Accept() (conn net.Conn, err error, fatal bool) {
	c := <-t.incoming
	return c, nil, false
}

func (t *testnet) Dial(address string) (net.Conn, error) {
	hostsMutex.Lock()
	host, ok := hosts[address]
	hostsMutex.Unlock()

	if !ok {
		return nil, errors.New("address not found in testnet")
	}

	dialerUnderlying, dialerIntercept := net.Pipe()
	listenerUnderlying, listenerIntercept := net.Pipe()

	go func() {
		defer listenerIntercept.Close()
		for {
			frameType, payload, err := readFrame(dialerIntercept, true)
			if err != nil {
				return
			}
			err = writeFrame(listenerIntercept, frameType, payload)
			if err != nil {
				return
			}
			written(t.Address(), address, frameType, payload)
		}
	}()
	go func() {
		defer dialerIntercept.Close()
		for {
			frameType, payload, err := readFrame(listenerIntercept, true)
			if err != nil {
				return
			}
			err = writeFrame(dialerIntercept, frameType, payload)
			if err != nil {
				return
			}
			written(address, t.Address(), frameType, payload)
		}
	}()

	dialer := &testnetConnection{
		underlying: dialerUnderlying,
		localAddress: &testnetAddress{
			address: t.Address(),
		},
		remoteAddress: &testnetAddress{
			address: address,
		},
	}
	listener := &testnetConnection{
		underlying: listenerUnderlying,
		localAddress: &testnetAddress{
			address: address,
		},
		remoteAddress: &testnetAddress{
			address: t.Address(),
		},
	}

	host.incoming <- listener
	return dialer, nil
}

func (t *testnet) Sign(data []byte) []byte {
	return ed25519.Sign(t.privateKey, data)
}

func (t *testnet) VerifySignature(address string, data []byte, signature []byte) bool {
	publicKey, err := torutil.PublicKeyFromV3OnionServiceID(address)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("invalid address passed to VerifySignature")
		return false
	}
	return ed25519.Verify(publicKey, data, signature)
}

func (t testnet) Shutdown() {}

type testnetConnection struct {
	underlying    net.Conn
	localAddress  net.Addr
	remoteAddress net.Addr
}

func (conn *testnetConnection) Read(b []byte) (int, error) {
	return conn.underlying.Read(b)
}

func (conn *testnetConnection) Write(b []byte) (int, error) {
	return conn.underlying.Write(b)
}

func (conn *testnetConnection) Close() error {
	return conn.underlying.Close()
}

func (conn *testnetConnection) LocalAddr() net.Addr {
	return conn.localAddress
}

func (conn *testnetConnection) RemoteAddr() net.Addr {
	return conn.remoteAddress
}

func (conn *testnetConnection) SetDeadline(t time.Time) error {
	return conn.underlying.SetDeadline(t)
}

func (conn *testnetConnection) SetReadDeadline(t time.Time) error {
	return conn.underlying.SetReadDeadline(t)
}

func (conn *testnetConnection) SetWriteDeadline(t time.Time) error {
	return conn.underlying.SetWriteDeadline(t)
}

type testnetAddress struct {
	address string
}

func (ta *testnetAddress) Network() string {
	return "testnet"
}

func (ta *testnetAddress) String() string {
	return ta.address
}

func written(from, to string, frameType uint16, payload []byte) {
	//id, track, err := getID(frameType, payload)
	//if err != nil {
	//	log.Error(err.Error())
	//	return
	//}

	//if track {
	//	flow := from + to
	//	frameReference{
	//		Type:    frameType,
	//		FrameID: id,
	//	}
	//	broadcast[flow] = append(broadcast[flow], frameReference)
	//	// TODO write any waiters expecting this reference on this flow
	//}

	//if frameType == typeCatchUp {
	//	// TODO: recurse
	//}

	if frameType == typeAck {
		var a ack
		err := msgpack.Unmarshal(payload, &a)
		if err != nil {
			log.Error(err.Error())
			return
		}
		for _, ref := range a.References {
			flow := from + to
			networkTracking.Lock()
			acked[flow] = append(acked[flow], ref)
			signature := flow + strconv.Itoa(int(ref.Type)) + ref.FrameID.String()
			if waiter, ok := networkWaiting[signature]; ok {
				waiter <- true
				delete(networkWaiting, signature)
			}
			networkTracking.Unlock()
		}
	}
}

func awaitAck(t *testing.T, to, from *Bounce, frameType uint16, frameID ID) {
	flow := from.network.Address() + to.network.Address()
	networkTracking.Lock()
	refs := acked[flow]
	for _, ref := range refs {
		if ref.FrameID == frameID && ref.Type == frameType {
			networkTracking.Unlock()
			return
		}
	}

	signature := flow + strconv.Itoa(int(frameType)) + frameID.String()
	if _, ok := networkWaiting[signature]; ok {
		log.Fatal("already awaiting " + signature)
	}

	waiter := make(chan bool, 1)
	networkWaiting[signature] = waiter
	networkTracking.Unlock()

	select {
	case <-waiter:
	case <-time.After(2 * time.Second):
		details := ""
		_, file, no, ok := runtime.Caller(1)
		if ok {
			details = fmt.Sprintf(", from %s:%d", file, no)
		}
		t.Fatal("timeout waiting for network" + details)
	}
}

/*
func getID(frameType uint16, payload []byte) (ID, bool, error) {
	switch frameType {
	case typeDirectMessage:
		var dm directMessage
		err := msgpack.Unmarshal(payload, &dm)
		if err != nil {
			return NilID, true, err
		}
		return dm.getID(), true, nil
	case typeGroupMessage:
		var gm groupMessage
		err := msgpack.Unmarshal(payload, &gm)
		if err != nil {
			return NilID, true, err
		}
		return gm.getID(), true, nil
	case typeReferenceOffer:
		return NilID, false, nil
	case typeReferenceRequest:
		return NilID, false, nil
	case typeCatchUp:
		return NilID, false, nil
	case typeAck:
		return NilID, false, nil
	case typeKeepAlive:
		return NilID, false, nil
	case typeSyncDeviceRequest:
	case typeSyncDeviceRequestRejected:
	case typeSyncDeviceRequestAccepted:
	case typeDevice:
	case typeUpdateDM:
	case typeGroupCreation:
	case typeUpdateGroup:
	case typeTypingIndicator:
	case typeAddUserRequest:
	case typeAddUserRequestAccepted:
	case typeAddUserRequestRejected:
	case typeAddUser:
	case typeConfirmation:
	case typeUpdateUser:
	case typeUpdateDevice:
	case typeReadReceipt:
	case typeUpdateSettings:
	}
	return NilID, false, errors.New("unknown frame type")
}
*/

type call struct {
	function string
	args     []interface{}
}

type testUI struct {
	sync.Mutex

	bounce  *Bounce
	closer  chan bool
	called  chan call
	calls   []call
	waiting map[string]chan bool
}

func newTestUI() *testUI {
	ui := &testUI{
		closer:  make(chan bool),
		called:  make(chan call, 100),
		calls:   []call{},
		waiting: make(map[string]chan bool),
	}

	go func() {
		for {
			c := <-ui.called

			ui.Lock()
			if waiter, ok := ui.waiting[c.function]; ok { // TODO: match args
				waiter <- true
				delete(ui.waiting, c.function)
			}
			ui.calls = append(ui.calls, c)
			ui.Unlock()
		}
	}()

	return ui
}

func await(t *testing.T, b *Bounce, function string, args ...interface{}) {
	ui := b.ui.(*testUI)

	ui.Lock()
	for _, c := range ui.calls {
		// TODO: match args
		if c.function == function {
			ui.Unlock()
			return
		}
	}

	if _, ok := ui.waiting[function]; ok {
		log.Fatal("already awaiting " + function)
	}

	waiter := make(chan bool)
	ui.waiting[function] = waiter
	ui.Unlock()

	select {
	case <-waiter:
	case <-time.After(2 * time.Second):
		details := ""
		_, file, no, ok := runtime.Caller(1)
		if ok {
			details = fmt.Sprintf(", from %s:%d", file, no)
		}
		t.Fatal("timeout waiting for UI" + details)
	}
}

func firstAddress(b *Bounce) string {
	u, _ := b.currentUser()
	return u.Devices[0].Address
}

func (t *testUI) LoadInitialState(InitialState) {}

func (t *testUI) Run() {
	<-t.closer
}

func (t *testUI) Quit() {
	t.closer <- true
}

func (t *testUI) NetworkOnline()                                 {}
func (t *testUI) NetworkOffline()                                {}
func (t *testUI) NewSyncDeviceAdded()                            {}
func (t *testUI) SyncDeviceRequestAccepted(User, []Device, bool) {}
func (t *testUI) SyncDeviceRequestRejected(peer string)          {}
func (t *testUI) SyncDeviceProfileRefused(reason string)         {}
func (t *testUI) ProfileSet(User, Device)                        {}
func (t *testUI) InitialSyncStarting()                           {}
func (t *testUI) InitialSyncProgress(float64)                    {}
func (t *testUI) InitialSyncPreparing()                          {}
func (t *testUI) InitialSyncComplete()                           {}
func (t *testUI) AddUserRequestRejected(string)                  {}
func (t *testUI) UserAdded(u User) {
	t.called <- call{function: "UserAdded", args: []interface{}{u}}
}
func (t *testUI) DeleteItem(ID)                             {}
func (t *testUI) MarkMessageUndeliverable(ID)               {}
func (t *testUI) DisplayDirectMessage(DirectMessage)        {}
func (t *testUI) DisplaySentDirectMessage(DirectMessage)    {}
func (t *testUI) SetDMState(ID, DMState)                    {}
func (t *testUI) DMRetentionChanged(UpdateDMRetention)      {}
func (t *testUI) DMChatHistoryCleared(UpdateDMClearHistory) {}
func (t *testUI) SetUserName(ID, string)                    {}
func (t *testUI) UserNameUpdated(UpdateUserUpdateName)      {}
func (t *testUI) OpenNewGroupChat(Group)                    {}
func (t *testUI) NewGroupChat(g Group) {
	t.called <- call{function: "NewGroupChat", args: []interface{}{g}}
}
func (t *testUI) SetGroupState(g Group) {
	t.called <- call{function: "SetGroupState", args: []interface{}{g}}
}
func (t *testUI) DisplaySentGroupMessage(GroupMessage) {}
func (t *testUI) DisplayGroupMessage(GroupMessage)     {}
func (t *testUI) RemoveUser(ugru UpdateGroupRemoveUser) {
	t.called <- call{function: "RemoveUser", args: []interface{}{ugru}}
}
func (t *testUI) RemovedFromGroup(RemovedFromGroup) {}
func (t *testUI) GroupDeleted(GroupDeleted)         {}
func (t *testUI) UserBlockedGroup(UserBlockedGroup) {}
func (t *testUI) RenameGroup(u UpdateGroupName) {
	t.called <- call{function: "RenameGroup", args: []interface{}{u}}
}
func (t *testUI) GroupRetentionChanged(UpdateGroupRetention)                       {}
func (t *testUI) GroupChatHistoryCleared(UpdateGroupClearHistory)                  {}
func (t *testUI) AdminPromoted(UpdateGroupAdminPromoted)                           {}
func (t *testUI) AdminDemoted(UpdateGroupAdminDemoted)                             {}
func (t *testUI) UserManagementRestricted(UpdateGroupUserManagementRestricted)     {}
func (t *testUI) UserManagementUnrestricted(UpdateGroupUserManagementUnrestricted) {}
func (t *testUI) GroupEditsRestricted(UpdateGroupEditsRestricted)                  {}
func (t *testUI) GroupEditsUnrestricted(UpdateGroupEditsUnrestricted)              {}
func (t *testUI) PostingRestricted(UpdateGroupPostingRestricted)                   {}
func (t *testUI) PostingUnrestricted(UpdateGroupPostingUnrestricted)               {}
func (t *testUI) InviteUser(UpdateGroupInviteUser)                                 {}
func (t *testUI) RollbackGroup(ID)                                                 {}
func (t *testUI) GroupInviteRevoked(UpdateGroupInviteRevoked)                      {}
func (t *testUI) GroupInviteAccepted(UpdateGroupInviteAccepted)                    {}
func (t *testUI) GroupInviteRejected(UpdateGroupInviteRejected)                    {}
func (t *testUI) ShowTypingIndicator(userID, threadID ID)                          {}
func (t *testUI) HideTypingIndicator(userID, threadID ID)                          {}
func (t *testUI) UserOnline(userID ID)                                             {}
func (t *testUI) UserOffline(userID ID)                                            {}
func (t *testUI) DeviceOnline(ID)                                                  {}
func (t *testUI) DeviceOffline(ID)                                                 {}
func (t *testUI) DeviceAdded(Device)                                               {}
func (t *testUI) DeviceRevoked(ID)                                                 {}
func (t *testUI) DeviceRenamed(ID, string)                                         {}
func (t *testUI) DeviceLastSeen(ID, int64)                                         {}
func (t *testUI) MessageSeen(ID)                                                   {}
func (t *testUI) ReceivedReadReceipt(ReadReceipt)                                  {}
func (t *testUI) SetSettings(Settings)                                             {}
func (t *testUI) MessageDelivered(messageID, userID ID)                            {}
func (t *testUI) SetDarkMode(value bool)                                           {}
func (t *testUI) SetUserState(User)                                                {}
func (t *testUI) FileCompleted(ID)                                                 {}
func (t *testUI) UserChangedGroupImage(UpdateGroupUserChangedGroupImage)           {}
func (t *testUI) UserImageUpdated(UpdateUserUpdateImage)                           {}
func (t *testUI) FileDownloadProgress(ID, float64)                                 {}
func (t *testUI) CatchUpMessages(BulkUpdate, bool)                                 {}
func (t *testUI) AnotherDeviceActive()                                             {}
func (t *testUI) NoOtherDeviceActive()                                             {}
func (t *testUI) EncryptedDeviceAdded()                                            {}
func (t *testUI) EncryptedDeviceRejected()                                         {}
func (t *testUI) EncryptedDeviceManageable(ID)                                     {}
func (t *testUI) EncryptedDeviceUnmanageable(ID)                                   {}
func (t *testUI) UpdateDraft(Draft)                                                {}

func (t *testUI) PostNotification(id, title, content, openThread string, icon []byte) {
	t.called <- call{function: "PostNotification", args: []interface{}{id, title, content, openThread}}
}

func (t *testUI) ClearNotification(id string) {
	t.called <- call{function: "ClearNotification", args: []interface{}{id}}
}

func newBounce() *Bounce {
	return newBounceWithUI(newTestUI())
}

// newBounceWithUI opens an engine on the given UI.  A test that wants to observe UI callbacks must supply its UI
// here rather than assign b.ui afterwards: the engine's goroutines read that field from the moment it is opened.
func newBounceWithUI(ui UI) *Bounce {
	return newBounceOnNetwork(ui, newTestnet())
}

// newBounceOnNetwork opens an engine on a network the test made, for tests that stand in the network's way
func newBounceOnNetwork(ui UI, network Network) *Bounce {
	configDirectory := os.TempDir() + "/bounce-test-" + NewID().String()
	os.MkdirAll(configDirectory, 0700)
	os.MkdirAll(configDirectory+"/blobs/", 0700)

	engine, err := Open(ui, network, Platform{ConfigDirectory: configDirectory, Secrets: &testSecretStore{}, Files: &testFileStore{}}, "")
	if err != nil {
		panic("the test engine could not be opened: " + err.Error())
	}
	return engine.(*Bounce)
}

// A testSecretStore is a keystore held in memory, so no test ever reaches the real one.  Setting unavailable makes
// it fail the way a locked or unreachable keystore does.
type testSecretStore struct {
	sync.Mutex
	secret      []byte
	unavailable error
}

func (s *testSecretStore) Get() ([]byte, error) {
	s.Lock()
	defer s.Unlock()
	if s.unavailable != nil {
		return nil, s.unavailable
	}
	if s.secret == nil {
		return nil, ErrSecretNotFound
	}
	return append([]byte{}, s.secret...), nil
}

func (s *testSecretStore) Store(secret []byte) error {
	s.Lock()
	defer s.Unlock()
	if s.unavailable != nil {
		return s.unavailable
	}
	s.secret = append([]byte{}, secret...)
	return nil
}

// A testFileStore reaches paths the way a desktop does and remembers what it was asked, so a test can tell which files
// the engine reached through the platform and which locations it said it was finished with.  Setting unreadable
// makes every open fail the way a location does once the platform has lost its permission to read it.  Setting
// inPlace makes it a platform that cannot keep a second file beside the one the user picked, as Android is, so a
// download is written straight into its destination.
type testFileStore struct {
	sync.Mutex
	opened     []string
	renamed    []string
	removed    []string
	released   []string
	unreadable error
	inPlace    bool
}

func (s *testFileStore) Open(location string) (*os.File, error) {
	s.Lock()
	defer s.Unlock()
	s.opened = append(s.opened, location)
	if s.unreadable != nil {
		return nil, s.unreadable
	}
	return os.Open(location)
}

func (s *testFileStore) Create(location string) (*os.File, error) {
	return os.OpenFile(location, os.O_RDWR|os.O_CREATE, 0600)
}

func (s *testFileStore) Partial(location string) string {
	if s.inPlace {
		return location
	}
	return location + downloadExtension
}

func (s *testFileStore) Rename(from, to string) error {
	s.Lock()
	defer s.Unlock()
	s.renamed = append(s.renamed, to)
	return os.Rename(from, to)
}

func (s *testFileStore) Remove(location string) error {
	s.Lock()
	defer s.Unlock()
	s.removed = append(s.removed, location)
	return os.Remove(location)
}

func (s *testFileStore) Release(location string) error {
	s.Lock()
	defer s.Unlock()
	s.released = append(s.released, location)
	return nil
}

// opens is how many times the engine has opened a location through the platform
func (s *testFileStore) opens(location string) int {
	s.Lock()
	defer s.Unlock()
	count := 0
	for _, opened := range s.opened {
		if opened == location {
			count++
		}
	}
	return count
}

// releases is every location the engine has said it is finished with, in order
func (s *testFileStore) releases() []string {
	s.Lock()
	defer s.Unlock()
	return append([]string{}, s.released...)
}

// largeSourceFile writes a file just too large to embed outside every engine's config directory, where a user's own
// file would be, and returns where it is and what is in it
func largeSourceFile(t *testing.T) (string, []byte) {
	t.Helper()
	data := make([]byte, EmbeddedFileLimit+fileChunkSize/2)
	_, err := rand.Read(data)
	assert.NoError(t, err)
	source := scratchDirectory(t) + "/large.bin"
	assert.NoError(t, os.WriteFile(source, data, 0600))
	return source, data
}

// scratchDirectory makes a directory outside every engine's config directory, for files that are the user's
func scratchDirectory(t *testing.T) string {
	t.Helper()
	directory := os.TempDir() + "/bounce-test-files-" + NewID().String()
	assert.NoError(t, os.MkdirAll(directory, 0700))
	t.Cleanup(func() { os.RemoveAll(directory) })
	return directory
}

// sendFile sends a group message with one attachment and returns the message's ID and the file the engine made of it
func sendFile(t *testing.T, b *Bounce, groupID ID, text string, attachment OutgoingAttachment) (ID, file) {
	t.Helper()
	assert.NoError(t, b.SendGroupMessage(groupID, text, []OutgoingAttachment{attachment}, NilID))
	var gm groupMessage
	assert.NoError(t, b.database.Preload("FileAttachments").First(&gm, "text = ?", text).Error)
	assert.Equal(t, 1, len(gm.FileAttachments))
	var f file
	assert.NoError(t, b.database.First(&f, "id = ?", gm.FileAttachments[0].FileID).Error)
	return gm.ID, f
}

// receiveFile waits until a message another user sent, and the file attached to it, have reached b
func receiveFile(t *testing.T, b *Bounce, messageID ID, fileID ID) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b.database.First(&groupMessage{}, "id = ?", messageID).Error == nil && b.database.First(&file{}, "id = ?", fileID).Error == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the message and its file never arrived")
}

func newBounceUser(name string) *Bounce {
	b := newBounce()
	b.SetProfile(name, []byte{}, "test")
	return b
}

func newBounceUserWithUI(name string, ui UI) *Bounce {
	b := newBounceWithUI(ui)
	b.SetProfile(name, []byte{}, "test")
	return b
}

func createUsersAndGroups(t *testing.T) (me, alice, bob *Bounce, groupID ID) {
	return createUsersAndGroupsFor(t, newBounceUser("Me"))
}

// createUsersAndGroupsFor is createUsersAndGroups around an engine the test has already built, for tests that need
// "me" opened on a UI of their own
func createUsersAndGroupsFor(t *testing.T, me *Bounce) (_, alice, bob *Bounce, groupID ID) {
	meUser, ok := me.currentUser()
	assert.True(t, ok)

	alice = newBounceUser("Alice")
	aliceUser, ok := alice.currentUser()
	assert.True(t, ok)

	bob = newBounceUser("Bob")
	bobUser, ok := bob.currentUser()
	assert.True(t, ok)

	me.attachUserUpdates(&meUser)
	alice.attachUserUpdates(&aliceUser)
	bob.attachUserUpdates(&bobUser)

	var mu user
	mb, _ := msgpack.Marshal(meUser)
	msgpack.Unmarshal(mb, &mu)
	var au user
	ab, _ := msgpack.Marshal(aliceUser)
	msgpack.Unmarshal(ab, &au)
	var bu user
	bb, _ := msgpack.Marshal(bobUser)
	msgpack.Unmarshal(bb, &bu)

	assert.NoError(t, me.database.Create(&au).Error)
	assert.NoError(t, me.database.Create(&bu).Error)
	me.applyCarriedUserUpdates("", au)
	me.applyCarriedUserUpdates("", bu)
	assert.NoError(t, alice.database.Create(&mu).Error)
	assert.NoError(t, alice.database.Create(&bu).Error)
	alice.applyCarriedUserUpdates("", mu)
	alice.applyCarriedUserUpdates("", bu)
	assert.NoError(t, bob.database.Create(&mu).Error)
	assert.NoError(t, bob.database.Create(&au).Error)
	bob.applyCarriedUserUpdates("", mu)
	bob.applyCarriedUserUpdates("", au)

	// Seed initial shared DM keys between each pair of fixture users (as an addUser handshake would establish)
	seedPairDMKey := func(a, b *Bounce) {
		secret, _ := newDMSecret()
		epoch := NewID()
		ts := nowUnix() - 4
		thread := xor(a.currentUserID(), b.currentUserID())
		a.storeDMKey(thread, epoch, secret, ts)
		b.storeDMKey(thread, epoch, secret, ts)
	}
	seedPairDMKey(me, alice)
	seedPairDMKey(me, bob)
	seedPairDMKey(alice, bob)

	gc := me.createGroupCreation(NewGroup{
		Name: "Test Group",
	})
	groupID = gc.ID

	inviteTime := nowUnix() - 2
	acceptTime := inviteTime + 1
	var err error

	addAlice := &updateGroup{
		Nonce:     newNonce(),
		Actor:     me.currentUserID(),
		Target:    groupID,
		Timestamp: inviteTime,
		Type:      updateGroupTypeInviteUser,
		Data:      ab,
	}
	addAlice.Signer = me.network.Address()
	addAlice.ID = addAlice.generateID()
	addAlice.OriginalPayload, err = msgpack.Marshal(addAlice)
	assert.NoError(t, err)
	sc := me.createSignedContainer(typeUpdateGroup, addAlice.OriginalPayload)
	addAlice.Signature = sc.Signature
	addAlice.Signer = sc.Signer

	addBob := &updateGroup{
		Nonce:     newNonce(),
		Actor:     me.currentUserID(),
		Target:    groupID,
		Timestamp: inviteTime,
		Type:      updateGroupTypeInviteUser,
		Data:      bb,
	}
	addBob.Signer = me.network.Address()
	addBob.ID = addBob.generateID()
	addBob.OriginalPayload, err = msgpack.Marshal(addBob)
	assert.NoError(t, err)
	sc = me.createSignedContainer(typeUpdateGroup, addBob.OriginalPayload)
	addBob.Signature = sc.Signature
	addBob.Signer = sc.Signer

	aliceAccepts := &updateGroup{
		Nonce:     newNonce(),
		Actor:     alice.currentUserID(),
		Target:    groupID,
		Timestamp: acceptTime,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	}
	aliceAccepts.Signer = alice.network.Address()
	aliceAccepts.ID = aliceAccepts.generateID()
	aliceAccepts.OriginalPayload, err = msgpack.Marshal(aliceAccepts)
	assert.NoError(t, err)
	sc = alice.createSignedContainer(typeUpdateGroup, aliceAccepts.OriginalPayload)
	aliceAccepts.Signature = sc.Signature
	aliceAccepts.Signer = sc.Signer

	bobAccepts := &updateGroup{
		Nonce:     newNonce(),
		Actor:     bob.currentUserID(),
		Target:    groupID,
		Timestamp: acceptTime,
		Type:      updateGroupTypeRespondToInvite,
		Data:      []byte{acceptInvite},
	}
	bobAccepts.Signer = bob.network.Address()
	bobAccepts.ID = bobAccepts.generateID()
	bobAccepts.OriginalPayload, err = msgpack.Marshal(bobAccepts)
	assert.NoError(t, err)
	sc = bob.createSignedContainer(typeUpdateGroup, bobAccepts.OriginalPayload)
	bobAccepts.Signature = sc.Signature
	bobAccepts.Signer = sc.Signer

	// Mark the pre-seeded group creation and invite/accept updates as already delivered between the
	// three members before inserting them, so background peering never fights an initial redundant
	// reference-offer storm across every member pair.
	seeded := []struct {
		id        ID
		frameType uint16
	}{
		{gc.ID, typeGroupCreation},
		{addAlice.ID, typeUpdateGroup},
		{addBob.ID, typeUpdateGroup},
		{aliceAccepts.ID, typeUpdateGroup},
		{bobAccepts.ID, typeUpdateGroup},
	}
	engines := []*Bounce{me, alice, bob}
	for _, src := range engines {
		var records []deliveryRecord
		for _, dst := range engines {
			if src == dst {
				continue
			}
			for _, f := range seeded {
				records = append(records, deliveryRecord{
					Destination: dst.network.Address(),
					FrameID:     f.id,
					FrameType:   f.frameType,
				})
			}
		}
		assert.NoError(t, src.database.Create(&records).Error)
	}

	assert.NoError(t, me.database.Create(&gc).Error)
	assert.NoError(t, alice.database.Create(&gc).Error)
	assert.NoError(t, bob.database.Create(&gc).Error)

	assert.NoError(t, me.database.Create(addAlice).Error)
	assert.NoError(t, me.database.Create(addBob).Error)
	assert.NoError(t, me.database.Create(aliceAccepts).Error)
	assert.NoError(t, me.database.Create(bobAccepts).Error)
	assert.NoError(t, alice.database.Create(addAlice).Error)
	assert.NoError(t, alice.database.Create(addBob).Error)
	assert.NoError(t, alice.database.Create(aliceAccepts).Error)
	assert.NoError(t, alice.database.Create(bobAccepts).Error)
	assert.NoError(t, bob.database.Create(addAlice).Error)
	assert.NoError(t, bob.database.Create(addBob).Error)
	assert.NoError(t, bob.database.Create(aliceAccepts).Error)
	assert.NoError(t, bob.database.Create(bobAccepts).Error)

	me.reloadGroupConsensus(groupID)
	me.writeGroupConsensus(groupID)
	alice.reloadGroupConsensus(groupID)
	alice.writeGroupConsensus(groupID)
	bob.reloadGroupConsensus(groupID)
	bob.writeGroupConsensus(groupID)

	me.UserConnectionDesired(aliceUser.ID)
	me.UserConnectionDesired(bobUser.ID)
	alice.UserConnectionDesired(meUser.ID)
	alice.UserConnectionDesired(bobUser.ID)
	bob.UserConnectionDesired(meUser.ID)
	bob.UserConnectionDesired(aliceUser.ID)

	t.Cleanup(func() {
		me.Shutdown()
		alice.Shutdown()
		bob.Shutdown()
		os.RemoveAll(me.platform.ConfigDirectory)
		os.RemoveAll(alice.platform.ConfigDirectory)
		os.RemoveAll(bob.platform.ConfigDirectory)
	})

	me.ui.(callRecorder).resetCalls()
	alice.ui.(callRecorder).resetCalls()
	bob.ui.(callRecorder).resetCalls()

	return me, alice, bob, groupID
}

// callRecorder is what the fixture needs of a UI: *testUI, or anything that embeds one
type callRecorder interface {
	resetCalls()
}

func (t *testUI) resetCalls() {
	t.Lock()
	t.calls = []call{}
	t.Unlock()
}

func (b *Bounce) createGroupCreation(ng NewGroup) groupCreation {
	profile, _ := b.currentUser()
	creationTime := nowUnix() - 3 // Subtract one second to ensure any invites are ordered after the group creation
	g := group{
		ID:                     NilID,
		Name:                   ng.Name,
		Images:                 "",
		CreatedBy:              b.currentUserID(),
		CreatedAt:              creationTime,
		Retention:              ng.Retention,
		Users:                  []user{profile},
		Admins:                 b.currentUserID().String(),
		RestrictUserManagement: ng.RestrictUserManagement,
		RestrictGroupEdits:     ng.RestrictGroupEdits,
		RestrictPosting:        ng.RestrictPosting,
		LastActivity:           time.Now().Unix(),
	}

	groupData, err := msgpack.Marshal(g)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("cannot msgpack marshal group")
	}

	gc := groupCreation{
		SignedFrame: SignedFrame{Signer: b.network.Address()},
		Nonce:       newNonce(),
		Timestamp:   creationTime,
		Data:        groupData,
	}
	err = b.attachInitialGroupKey(&gc, profile)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error creating group key")
	}
	gc.ID = gc.generateID()
	g.ID = gc.ID
	gc.OriginalPayload, err = msgpack.Marshal(gc)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling group creation")
	}
	sc := b.createSignedContainer(typeGroupCreation, gc.OriginalPayload)
	gc.Signature = sc.Signature
	gc.Signer = sc.Signer

	return gc
}
