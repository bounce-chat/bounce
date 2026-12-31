package chat

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// bounceContextKey carries the owning *Bounce on b.database's context so GORM hooks
// (which receive only *gorm.DB) can update per-engine state without package globals.
type bounceContextKey struct{}

// Default production limits and timing values.  Tests override these per engine via Bounce.limits
// rather than mutating package globals, so tests can run in parallel without racing or skewing
// sibling engines.
const (
	defaultUndeliverableAfter                       = 4 * 7 * 24 * time.Hour
	defaultProtocolHandshakeTimeout                 = 15 * time.Second
	defaultMaximumDevicesPerUser                    = 1024
	defaultInitialStateRecentMaxThreads             = 30
	defaultInitialStateWarmMaxThreads               = 100
	defaultAddUserOfferValidForSeconds              = int64(300)
	defaultSyncDeviceOfferValidForSeconds           = int64(300)
	defaultReferenceRetryMillisProd                 = int64(30_000)
	defaultReferenceRetryMillisTest                 = int64(250)
	defaultMaximumReferencesPerOffer                = int64(100_000)
	defaultMaximumReferences                        = 1_000_000
	defaultMaximumUnknownReferencesPerPeer          = 1_000
	defaultMaximumUnknownReferences                 = 10_000
	defaultMaximumUnknownReferenceAttempts          = 3
	defaultUnknownReferenceLifetime                 = 5 * time.Minute
	defaultMaximumEarlyConfirmationsPerAuthor       = 200
	defaultMaximumEarlyConfirmations                = 2_000
	defaultMaximumEarlyReadReceiptsPerActor         = 200
	defaultMaximumEarlyReadReceipts                 = 2_000
	defaultMaximumUnreferencedFilesPerAuthor        = int64(128)
	defaultUnreferencedFileLifetime                 = 24 * time.Hour
	defaultMaximumUnverifiedUpdateGroupsPerPeer     = int64(100)
	defaultMaximumUnverifiedUpdateGroupBytesPerPeer = int64(4 * 1024 * 1024)
	defaultMaximumUnverifiedUpdateGroups            = int64(1_000)
	defaultMaximumUnverifiedUpdateGroupBytes        = int64(32 * 1024 * 1024)
	defaultMaximumUnappliedUpdateGroupsPerActor     = int64(100)
	defaultMaximumUnappliedUpdateGroupBytesPerActor = int64(2 * 1024 * 1024)
	defaultUnverifiedUpdateGroupLifetime            = 24 * time.Hour
	defaultUpdateUserRateLimitCount                 = 30
	defaultUpdateUserRateLimitWindow                = time.Minute
	defaultEncryptedHostRetention                   = defaultUndeliverableAfter
	defaultMaximumOwnerMailboxes                    = maximumMailboxLabelsPerPeer
	defaultUntrustedEncryptedFrameStorageLimit      = int64(1024 * 1024 * 1024)
	defaultUntrustedEncryptedFrameCountLimit        = int64(1_000_000)
	defaultUntrustedEncryptedFramePayloadLimit      = int64(1024 * 1024)
	defaultUntrustedEncryptedFrameEvictableAfter    = 7 * 24 * time.Hour
)

// engineLifecycle groups the engine's startup/shutdown gates, network online state,
// goroutine tracking, and per-engine test clock offset.
type engineLifecycle struct {
	networkIsOnline      atomic.Bool
	networkHasBeenOnline atomic.Bool
	networkStopped       atomic.Bool
	primaryNetworkDone   chan struct{}

	shutdownStarted atomic.Bool
	shutdownMutex   sync.Mutex

	// done is closed once, by stopBackgroundTasks, to tell every engine-lifetime
	// loop to return. backgroundTasks counts those loops so Shutdown can join them.
	// Registration and closing both happen under backgroundMutex so that a task
	// starting concurrently with Shutdown can never call Add after Wait has begun.
	done              chan struct{}
	backgroundTasks   sync.WaitGroup
	backgroundMutex   sync.Mutex
	backgroundStopped bool

	// handlersMutex guards registration with runningHandlers so that an Add can never
	// overlap the Wait in Shutdown. See startHandler.
	handlersMutex   sync.Mutex
	handlersStopped bool
	runningHandlers sync.WaitGroup

	// handlerSlots bounds the number of frame handlers running at once across all peers.
	// See maximumRunningHandlersGlobal in remote_device.go.
	handlerSlots chan struct{}

	// messageTimerWake wakes the single next-deadline message timer goroutine whenever a
	// new expiring or outgoing message is saved.
	messageTimerWake chan struct{}

	// clockOffset is zero in production; tests can increment it per engine to get strictly
	// increasing 1-second Unix timestamps without burning wall-clock time or skewing other tests.
	clockOffset atomic.Int64
}

// engineLimits holds per-engine protocol quotas and timeouts.  A zero atomic value falls back
// to the corresponding production default constant so bare &Bounce{} literals in unit tests
// behave identically to opened engines, while tests can adjust any limit safely under -race.
type engineLimits struct {
	undeliverableAfter                       atomic.Int64 // nanoseconds
	protocolHandshakeTimeout                 atomic.Int64 // nanoseconds
	maximumDevicesPerUser                    atomic.Int64
	initialStateRecentMaxThreads             atomic.Int64
	initialStateWarmMaxThreads               atomic.Int64
	addUserOfferValidForSeconds              atomic.Int64
	syncDeviceOfferValidForSeconds           atomic.Int64
	referenceRetryMillis                     atomic.Int64
	catchUpPayloadBudget                     atomic.Int64
	catchUpLoadBatchSize                     atomic.Int64
	maximumReferencesPerOffer                atomic.Int64
	maximumReferences                        atomic.Int64
	maximumUnknownReferencesPerPeer          atomic.Int64
	maximumUnknownReferences                 atomic.Int64
	maximumUnknownReferenceAttempts          atomic.Int64
	unknownReferenceLifetime                 atomic.Int64 // nanoseconds
	maximumEarlyConfirmationsPerAuthor       atomic.Int64
	maximumEarlyConfirmations                atomic.Int64
	maximumEarlyReadReceiptsPerActor         atomic.Int64
	maximumEarlyReadReceipts                 atomic.Int64
	maximumUnreferencedFilesPerAuthor        atomic.Int64
	unreferencedFileLifetime                 atomic.Int64 // nanoseconds
	maximumUnverifiedUpdateGroupsPerPeer     atomic.Int64
	maximumUnverifiedUpdateGroupBytesPerPeer atomic.Int64
	maximumUnverifiedUpdateGroups            atomic.Int64
	maximumUnverifiedUpdateGroupBytes        atomic.Int64
	maximumUnappliedUpdateGroupsPerActor     atomic.Int64
	maximumUnappliedUpdateGroupBytesPerActor atomic.Int64
	unverifiedUpdateGroupLifetime            atomic.Int64 // nanoseconds
	updateUserRateLimitCount                 atomic.Int64
	updateUserRateLimitWindow                atomic.Int64 // nanoseconds
	encryptedHostRetention                   atomic.Int64 // nanoseconds
	maximumOwnerMailboxes                    atomic.Int64
	untrustedEncryptedFrameStorageLimit      atomic.Int64
	untrustedEncryptedFrameCountLimit        atomic.Int64
	untrustedEncryptedFramePayloadLimit      atomic.Int64
	untrustedEncryptedFrameEvictableAfter    atomic.Int64 // nanoseconds
}

func loadInt64Limit(v *atomic.Int64, def int64) int64 {
	if n := v.Load(); n > 0 {
		return n
	}
	return def
}

func loadIntLimit(v *atomic.Int64, def int) int {
	return int(loadInt64Limit(v, int64(def)))
}

func loadDurationLimit(v *atomic.Int64, def time.Duration) time.Duration {
	return time.Duration(loadInt64Limit(v, int64(def)))
}

func (l *engineLimits) getUndeliverableAfter() time.Duration {
	return loadDurationLimit(&l.undeliverableAfter, defaultUndeliverableAfter)
}
func (l *engineLimits) getProtocolHandshakeTimeout() time.Duration {
	return loadDurationLimit(&l.protocolHandshakeTimeout, defaultProtocolHandshakeTimeout)
}
func (l *engineLimits) getMaximumDevicesPerUser() int {
	return loadIntLimit(&l.maximumDevicesPerUser, defaultMaximumDevicesPerUser)
}
func (l *engineLimits) getInitialStateRecentMaxThreads() int {
	return loadIntLimit(&l.initialStateRecentMaxThreads, defaultInitialStateRecentMaxThreads)
}
func (l *engineLimits) getInitialStateWarmMaxThreads() int {
	return loadIntLimit(&l.initialStateWarmMaxThreads, defaultInitialStateWarmMaxThreads)
}
func (l *engineLimits) getAddUserOfferValidForSeconds() int64 {
	return loadInt64Limit(&l.addUserOfferValidForSeconds, defaultAddUserOfferValidForSeconds)
}
func (l *engineLimits) getSyncDeviceOfferValidForSeconds() int64 {
	return loadInt64Limit(&l.syncDeviceOfferValidForSeconds, defaultSyncDeviceOfferValidForSeconds)
}
func (l *engineLimits) getReferenceRetryInterval() time.Duration {
	def := defaultReferenceRetryMillisProd
	if testing.Testing() {
		def = defaultReferenceRetryMillisTest
	}
	return time.Duration(loadInt64Limit(&l.referenceRetryMillis, def)) * time.Millisecond
}
func (l *engineLimits) getCatchUpPayloadBudget() int {
	return loadIntLimit(&l.catchUpPayloadBudget, defaultCatchUpPayloadBudget)
}
func (l *engineLimits) getCatchUpLoadBatchSize() int {
	return loadIntLimit(&l.catchUpLoadBatchSize, defaultCatchUpLoadBatchSize)
}
func (l *engineLimits) getMaximumReferencesPerOffer() int {
	return loadIntLimit(&l.maximumReferencesPerOffer, int(defaultMaximumReferencesPerOffer))
}
func (l *engineLimits) getMaximumReferences() int {
	return loadIntLimit(&l.maximumReferences, defaultMaximumReferences)
}
func (l *engineLimits) getMaximumUnknownReferencesPerPeer() int {
	return loadIntLimit(&l.maximumUnknownReferencesPerPeer, defaultMaximumUnknownReferencesPerPeer)
}
func (l *engineLimits) getMaximumUnknownReferences() int {
	return loadIntLimit(&l.maximumUnknownReferences, defaultMaximumUnknownReferences)
}
func (l *engineLimits) getMaximumUnknownReferenceAttempts() int {
	return loadIntLimit(&l.maximumUnknownReferenceAttempts, defaultMaximumUnknownReferenceAttempts)
}
func (l *engineLimits) getUnknownReferenceLifetime() time.Duration {
	return loadDurationLimit(&l.unknownReferenceLifetime, defaultUnknownReferenceLifetime)
}
func (l *engineLimits) getMaximumEarlyConfirmationsPerAuthor() int {
	return loadIntLimit(&l.maximumEarlyConfirmationsPerAuthor, defaultMaximumEarlyConfirmationsPerAuthor)
}
func (l *engineLimits) getMaximumEarlyConfirmations() int {
	return loadIntLimit(&l.maximumEarlyConfirmations, defaultMaximumEarlyConfirmations)
}
func (l *engineLimits) getMaximumEarlyReadReceiptsPerActor() int {
	return loadIntLimit(&l.maximumEarlyReadReceiptsPerActor, defaultMaximumEarlyReadReceiptsPerActor)
}
func (l *engineLimits) getMaximumEarlyReadReceipts() int {
	return loadIntLimit(&l.maximumEarlyReadReceipts, defaultMaximumEarlyReadReceipts)
}
func (l *engineLimits) getMaximumUnreferencedFilesPerAuthor() int64 {
	return loadInt64Limit(&l.maximumUnreferencedFilesPerAuthor, defaultMaximumUnreferencedFilesPerAuthor)
}
func (l *engineLimits) getUnreferencedFileLifetime() time.Duration {
	return loadDurationLimit(&l.unreferencedFileLifetime, defaultUnreferencedFileLifetime)
}
func (l *engineLimits) getMaximumUnverifiedUpdateGroupsPerPeer() int64 {
	return loadInt64Limit(&l.maximumUnverifiedUpdateGroupsPerPeer, defaultMaximumUnverifiedUpdateGroupsPerPeer)
}
func (l *engineLimits) getMaximumUnverifiedUpdateGroupBytesPerPeer() int64 {
	return loadInt64Limit(&l.maximumUnverifiedUpdateGroupBytesPerPeer, defaultMaximumUnverifiedUpdateGroupBytesPerPeer)
}
func (l *engineLimits) getMaximumUnverifiedUpdateGroups() int64 {
	return loadInt64Limit(&l.maximumUnverifiedUpdateGroups, defaultMaximumUnverifiedUpdateGroups)
}
func (l *engineLimits) getMaximumUnverifiedUpdateGroupBytes() int64 {
	return loadInt64Limit(&l.maximumUnverifiedUpdateGroupBytes, defaultMaximumUnverifiedUpdateGroupBytes)
}
func (l *engineLimits) getMaximumUnappliedUpdateGroupsPerActor() int64 {
	return loadInt64Limit(&l.maximumUnappliedUpdateGroupsPerActor, defaultMaximumUnappliedUpdateGroupsPerActor)
}
func (l *engineLimits) getMaximumUnappliedUpdateGroupBytesPerActor() int64 {
	return loadInt64Limit(&l.maximumUnappliedUpdateGroupBytesPerActor, defaultMaximumUnappliedUpdateGroupBytesPerActor)
}
func (l *engineLimits) getUnverifiedUpdateGroupLifetime() time.Duration {
	return loadDurationLimit(&l.unverifiedUpdateGroupLifetime, defaultUnverifiedUpdateGroupLifetime)
}
func (l *engineLimits) getUpdateUserRateLimitCount() int {
	return loadIntLimit(&l.updateUserRateLimitCount, defaultUpdateUserRateLimitCount)
}
func (l *engineLimits) getUpdateUserRateLimitWindow() time.Duration {
	return loadDurationLimit(&l.updateUserRateLimitWindow, defaultUpdateUserRateLimitWindow)
}
func (l *engineLimits) getEncryptedHostRetention() time.Duration {
	return loadDurationLimit(&l.encryptedHostRetention, defaultEncryptedHostRetention)
}
func (l *engineLimits) getMaximumOwnerMailboxes() int {
	return loadIntLimit(&l.maximumOwnerMailboxes, defaultMaximumOwnerMailboxes)
}
func (l *engineLimits) getUntrustedEncryptedFrameStorageLimit() int64 {
	return loadInt64Limit(&l.untrustedEncryptedFrameStorageLimit, defaultUntrustedEncryptedFrameStorageLimit)
}
func (l *engineLimits) getUntrustedEncryptedFrameCountLimit() int64 {
	return loadInt64Limit(&l.untrustedEncryptedFrameCountLimit, defaultUntrustedEncryptedFrameCountLimit)
}
func (l *engineLimits) getUntrustedEncryptedFramePayloadLimit() int64 {
	return loadInt64Limit(&l.untrustedEncryptedFramePayloadLimit, defaultUntrustedEncryptedFramePayloadLimit)
}
func (l *engineLimits) getUntrustedEncryptedFrameEvictableAfter() time.Duration {
	return loadDurationLimit(&l.untrustedEncryptedFrameEvictableAfter, defaultUntrustedEncryptedFrameEvictableAfter)
}

// contactState groups per-engine peer/user caches, identity generations, and throttling state.
type contactState struct {
	peerIdentityGeneration atomic.Uint64

	blockedUsersMutex sync.Mutex
	blockedUsers      map[ID]bool

	encryptedDeviceCacheMutex sync.Mutex
	encryptedDeviceCache      map[ID]ID

	groupKeyRequestMutex sync.Mutex
	groupKeyRequestTimes map[string]int64

	// Guarded by Bounce.locks.updateUser
	updateUserRateTimestamps map[updateUserRateKey][]time.Time
}

func newContactState() contactState {
	return contactState{
		blockedUsers:             map[ID]bool{},
		encryptedDeviceCache:     map[ID]ID{},
		groupKeyRequestTimes:     map[string]int64{},
		updateUserRateTimestamps: map[updateUserRateKey][]time.Time{},
	}
}

// pairingState groups add-user and sync-device pairing windows, replay-suppression secrets,
// and sync cancellation tracking.
type pairingState struct {
	pendingAddUserRequests  *pendingRequests
	pendingSyncRequests     *pendingRequests
	pendingSyncDeviceOffers *pendingRequests

	usedSecretsMutex sync.Mutex
	usedSecrets      map[string]time.Time

	syncRequestCancelMutex sync.Mutex
	syncRequestsCancelled  int
}

func newPairingState(addUserWindow, syncDeviceWindow time.Duration) pairingState {
	return pairingState{
		pendingAddUserRequests:  newPendingRequests(addUserWindow),
		pendingSyncRequests:     newPendingRequests(syncDeviceWindow),
		pendingSyncDeviceOffers: newPendingRequests(syncDeviceWindow),
		usedSecrets:             map[string]time.Time{},
	}
}

// ephemeralState groups live UI-facing state that does not outlive an engine session:
// drafts, typing indicators, active-device reports, and notification suppression context.
type ephemeralState struct {
	draftMutex        sync.Mutex
	draftHandlerMutex sync.Mutex
	draftCache        map[ID]*draft

	typingIndicatorSeenMutex     sync.Mutex
	typingIndicatorSeen          map[ID]int64
	typingIndicatorCooldownMutex sync.Mutex
	typingIndicatorCooldown      map[ID]int64
	typingStateMutex             sync.Mutex
	typingState                  map[ID]map[ID]*typingStatus
	threadTypes                  map[ID]uint16

	lastActiveReport             atomic.Int64
	anotherDeviceIsActive        atomic.Bool
	mostRecentActiveReportsMutex sync.Mutex
	mostRecentActiveReports      map[ID]int64

	uiIsInForeground         atomic.Bool
	notificationContextMutex sync.Mutex
	activeThread             ID
	scrolledDown             map[ID]bool
	notificationIconsMutex   sync.Mutex
	notificationIcons        map[string][]byte
}

func newEphemeralState() ephemeralState {
	return ephemeralState{
		draftCache:              map[ID]*draft{},
		typingIndicatorSeen:     map[ID]int64{},
		typingIndicatorCooldown: map[ID]int64{},
		typingState:             map[ID]map[ID]*typingStatus{},
		threadTypes:             map[ID]uint16{},
		mostRecentActiveReports: map[ID]int64{},
		scrolledDown:            map[ID]bool{},
		notificationIcons:       map[string][]byte{},
	}
}

// fileState groups per-engine chunk-writing locks and in-memory download progress.
type fileState struct {
	writingChunkMutex sync.Mutex
	writingChunk      map[string]bool

	fileDataDownloadedMutex sync.Mutex
	fileDataDownloaded      map[ID]int64

	fileMutex         sync.Mutex
	fileReferrerMutex sync.Mutex
	chunkOfferMutex   sync.Mutex
	chunkMutex        sync.Mutex
	chunkWritingMutex sync.Mutex
}

func newFileState() fileState {
	return fileState{
		writingChunk:       map[string]bool{},
		fileDataDownloaded: map[ID]int64{},
	}
}

type verifiedUserKey struct {
	generation uint32
	publicKey  []byte
}

// encryptedHostState groups both encrypted-device host runtime state and client-side
// encrypted-host sealing/mailbox state.
type encryptedHostState struct {
	// One-time setup secret for an unclaimed encrypted device (guarded by managementMutex)
	setupKey        string
	managementMutex sync.Mutex

	// Wakes the loop on an encrypted device that asks peers for chunks to store
	chunkRequestWake chan struct{}

	wantToManageMutex sync.Mutex
	wantToManage      map[ID]time.Time

	referenceOfferChallengeMutex sync.Mutex
	referenceOfferChallengeMap   map[ID][]byte
	referenceOfferChallengeTime  map[ID]int64

	peerUserKeyMutex sync.Mutex
	peerUserKeys     map[ID]verifiedUserKey

	keyRollMutex sync.Mutex

	lastERORTimeMutex sync.Mutex
	lastERORTime      map[ID]int64

	blobStorageMutex sync.Mutex
	blobStorageSize  int64

	untrustedFrameStorageMutex sync.Mutex
	untrustedFrameStorageSize  int64
	untrustedFrameCount        int64

	peerMailboxLabelsMutex sync.Mutex
	peerMailboxLabels      map[ID]map[string]bool
	peerMailboxGeneration  map[ID]uint64

	ownerMailboxesMutex sync.Mutex

	uploadBatchesMutex sync.Mutex
	uploadBatches      map[ID]*encryptedUploadBatch

	sealedCopiesMutex sync.Mutex
	sealedCopies      map[ID]sealedCopy

	mailboxRequestDigestsMutex sync.Mutex
	mailboxRequestDigests      map[ID][32]byte

	frameMutex        sync.Mutex
	chunkOfferMutex   sync.Mutex
	chunkRequestMutex sync.Mutex
}

func newEncryptedHostState(isEncryptedHost bool) encryptedHostState {
	var chunkRequestWake chan struct{}
	if isEncryptedHost {
		chunkRequestWake = make(chan struct{}, 1)
	}
	return encryptedHostState{
		chunkRequestWake:            chunkRequestWake,
		wantToManage:                map[ID]time.Time{},
		referenceOfferChallengeMap:  map[ID][]byte{},
		referenceOfferChallengeTime: map[ID]int64{},
		peerUserKeys:                map[ID]verifiedUserKey{},
		lastERORTime:                map[ID]int64{},
		peerMailboxLabels:           map[ID]map[string]bool{},
		peerMailboxGeneration:       map[ID]uint64{},
		uploadBatches:               map[ID]*encryptedUploadBatch{},
		sealedCopies:                map[ID]sealedCopy{},
		mailboxRequestDigests:       map[ID][32]byte{},
	}
}

// handlerLocks groups per-engine serialization mutexes for frame handlers and DB state transitions.
type handlerLocks struct {
	addUsers          sync.Mutex
	addUserRequest    sync.Mutex
	catchUp           sync.Mutex
	currentUser       sync.Mutex
	deliveryRecord    sync.Mutex
	deliveryClearGen  atomic.Uint64
	devices           sync.Mutex
	directMessage     sync.Mutex
	dmKey             sync.Mutex
	group             sync.Mutex
	keyFile           sync.Mutex
	readReceipt       sync.Mutex
	referenceRequest  sync.Mutex
	syncDeviceRequest sync.Mutex
	updateDevice      sync.Mutex
	updateDM          sync.Mutex
	updateSettings    sync.Mutex
	updateUser        sync.Mutex
}
