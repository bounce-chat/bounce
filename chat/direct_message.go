package chat

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// A direct message is a chat message from one user to another
type directMessage struct {
	wire.SignedContentFrame `msgpack:",inline" gorm:"embedded"`
	WrittenAt               int64
	DeleteAt                int64
	Seen                    bool `msgpack:"-"`
	Delivered               bool `msgpack:"-"` // Cached flag: at least one delivery_record exists for this message
	Undeliverable           bool `msgpack:"-"` // The message was never delivered to another device and is beyond when we give up including it in reference offers
	Author                  ID
	Xor                     ID // XOR of the two users in the DM
	Text                    string
	FileAttachments         []fileAttachment  `gorm:"foreignKey:MessageID"`
	ImageAttachments        []imageAttachment `gorm:"foreignKey:MessageID"`
}

func (dm *directMessage) generateID() ID {
	ch := newContentHasher(typeDirectMessage, dm.Nonce).
		id(dm.Author).
		id(dm.Xor).
		int64(dm.WrittenAt).
		int64(dm.DeleteAt).
		bytes([]byte(dm.Text))
	packImageAttachments(ch, dm.ImageAttachments)
	packFileAttachments(ch, dm.FileAttachments)
	return ch.id(dm.Signer).generate()
}

func (dm *directMessage) BeforeCreate(tx *gorm.DB) error {
	if err := beforeCreateSignedContent(dm, "direct message"); err != nil {
		return err
	}
	return validMessageAttachments(dm.ImageAttachments, dm.FileAttachments)
}

func (dm *directMessage) AfterDelete(tx *gorm.DB) error {
	return afterDeleteMessage(tx, dm.ID, typeDirectMessage)
}

func (dm *directMessage) getScope(_ ID) int {
	if dm.Xor == NilID {
		return scopeSync
	}
	return scopeUser
}

func (dm *directMessage) getDestination(myID ID) ID { return xor(dm.Xor, myID) }
func (dm *directMessage) FrameType() uint16         { return typeDirectMessage }
func (dm *directMessage) getAuthor() ID             { return dm.Author }
func (dm *directMessage) getTimestamp() int64       { return dm.WrittenAt }

func (dm *directMessage) empty() bool {
	return strings.TrimSpace(dm.Text) == "" && len(dm.ImageAttachments) == 0 && len(dm.FileAttachments) == 0
}

func (b *Bounce) handleDirectMessage(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	b.locks.directMessage.Lock()
	defer b.locks.directMessage.Unlock()
	b.locks.readReceipt.Lock()
	defer b.locks.readReceipt.Unlock()

	return ingestSignedFrame[directMessage](b, peer, payload, sig, signedIngestOpts[directMessage]{
		name:                "direct message",
		frameType:           typeDirectMessage,
		useRejectMessage:    true,
		checkAuthor:         func(dm *directMessage) ID { return dm.Author },
		onConflictDoNothing: true,
		preAuthValidate: func(dm *directMessage) ingestAction {
			if !(dm.Author == b.currentUserID() || xor(dm.Xor, dm.Author) == b.currentUserID()) {
				log.WithFields(log.Fields{"id": dm.ID, "author": dm.Author}).Error("reject DM with author that does not line up with xor")
				return ingestDrop
			}
			if dm.empty() || utf8.RuneCountInString(dm.Text) > MaximumMessageCharacters {
				return ingestReject
			}
			if err := validMessageAttachments(dm.ImageAttachments, dm.FileAttachments); err != nil {
				log.WithFields(log.Fields{"id": dm.ID, "error": err.Error()}).Warn("ignoring direct message with invalid attachments")
				return ingestReject
			}
			return ingestAccept
		},
		validate: func(dm *directMessage) ingestAction {
			if b.directMessageWrittenBeforeHistoryCleared(dm.getDestination(b.currentUserID()), dm.WrittenAt) {
				return ingestReject
			}
			if dm.DeleteAt != 0 && dm.DeleteAt <= time.Now().Unix() {
				return ingestReject
			}
			dm.Seen = dm.Author == b.currentUserID()
			dm.Delivered = true
			return ingestAccept
		},
		onSaved: func(dm *directMessage) {
			b.activateReferencedAttachments(dm.ImageAttachments, dm.FileAttachments)
			if dm.DeleteAt != 0 {
				b.wakeMessageTimers()
			}
			dest := dm.getDestination(b.currentUserID())
			b.updateLastUserActivity(dest, dm.SavedAt)
			b.clearUserTypingIndicator(dm.Author, dest, typeDirectMessage)

			if !catchUp {
				b.emit(DisplayDirectMessage{DirectMessage: DirectMessage{
					ID:               dm.ID,
					Author:           dm.Author,
					Thread:           dest,
					WrittenAt:        dm.WrittenAt,
					SavedAt:          dm.SavedAt,
					ExpiresAt:        dm.DeleteAt,
					Seen:             dm.Seen,
					Text:             dm.Text,
					ImageAttachments: exportImageAttachments(dm.ImageAttachments),
					FileAttachments:  exportFileAttachments(dm.FileAttachments),
				}})
				if b.shouldNotifyDM(dm) {
					if notification, ok := b.buildDMNotification(dm); ok {
						b.emit(notification)
					}
				}
				if owner, ok := b.peerOwner(peer); ok {
					b.emit(MessageDelivered{MessageID: dm.ID, UserID: owner})
				} else {
					log.WithField("peer", peer).Warn("direct message received from unknown peer")
				}
				b.processEarlyReadReceipts(dm.ID, typeDirectMessage, true)
			}
		},
	})
}

func (b *Bounce) shouldNotifyThread(author ID, mutedUntil int64, thread ID) bool {
	if author == b.currentUserID() {
		return false
	}
	if mutedUntil == MutedForever || mutedUntil > time.Now().Unix() {
		return false
	}
	if b.waitingForInitialSyncFrom() != NilID {
		return false
	}
	if b.ephemeral.anotherDeviceIsActive.Load() && !b.ephemeral.uiIsInForeground.Load() {
		return false
	}
	if b.ephemeral.uiIsInForeground.Load() && b.autoscrolling(thread) {
		return false
	}
	return true
}

func (b *Bounce) shouldNotifyDM(dm *directMessage) bool {
	if dm.Author == b.currentUserID() {
		return false
	}
	var author user
	if err := b.database.Take(&author, "id = ?", dm.Author).Error; err != nil {
		log.WithError(err).Error("error getting the author of a direct message")
		return false
	}
	return b.shouldNotifyThread(dm.Author, author.MutedUntil, dm.getDestination(b.currentUserID()))
}

func (b *Bounce) buildDMNotification(dm *directMessage) (PostNotification, bool) {
	var author user
	if err := b.database.Take(&author, "id = ?", dm.Author).Error; err != nil {
		log.WithError(err).Error("error getting the author of a direct message")
		return PostNotification{}, false
	}
	thread := dm.getDestination(b.currentUserID()).String()
	return PostNotification{
		ID:         dm.ID.String(),
		Kind:       NotificationDirectMessage,
		OpenThread: thread,
		Icon:       b.getNotificationIcon(thread),
		AuthorID:   dm.Author,
		AuthorName: author.Name,
		Text:       dm.Text,
		ImageCount: len(dm.ImageAttachments),
		FileCount:  len(dm.FileAttachments),
	}, true
}

var errMessageTooLong = errors.New("message is too long")
var errMessageEmpty = errors.New("message has no text or attachments")
var errRecipientBlocked = errors.New("cannot send a message to a blocked user")
var errAttachmentNotDistributed = errors.New("an attachment could not be distributed")

// SendDirectMessage sends a message to a user asynchronously.  Attachments that cannot be read or are too large to
// embed are left out and the rest of the message is still sent; an ActionResult with OK=false means nothing was sent.
func (b *Bounce) SendDirectMessage(thread ID, text string, attachments []OutgoingAttachment, actionID ID) {
	cloned := slices.Clone(attachments)
	if !b.enqueueAction(func() {
		b.emitActionResult(actionID, b.sendDirectMessage(thread, text, cloned, actionID))
	}) {
		closeAttachments(cloned)
	}
}

func (b *Bounce) sendDirectMessage(thread ID, text string, attachments []OutgoingAttachment, actionID ID) error {
	if utf8.RuneCountInString(text) > MaximumMessageCharacters {
		log.Error("refusing to send message that is too long")
		closeAttachments(attachments)
		return errMessageTooLong
	}
	if b.blockedUser(thread) {
		log.WithField("user_id", thread).Warn("refusing to send DM to blocked user")
		closeAttachments(attachments)
		return errRecipientBlocked
	}

	now := time.Now().Unix()
	deleteAt := int64(0)
	if retentionSeconds := b.getDMRetention(thread); retentionSeconds > 0 {
		deleteAt = now + retentionSeconds
	}
	dm := &directMessage{
		SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()},
		WrittenAt:          now,
		Seen:               true,
		Author:             b.currentUserID(),
		Xor:                xor(b.currentUserID(), thread),
		DeleteAt:           deleteAt,
		Text:               text,
	}

	scope, destination := scopeUser, xor(thread, b.currentUserID())
	if thread == b.currentUserID() {
		scope, destination = scopeSync, NilID
	}
	attached := b.prepareMessageAttachments(attachments, scope)
	dm.ImageAttachments = attached.images
	dm.FileAttachments = attached.files

	if err := validMessageAttachments(dm.ImageAttachments, dm.FileAttachments); err != nil {
		log.WithError(err).Error("refusing to send direct message with invalid attachments")
		b.discardPreparedAttachments(attached)
		return err
	}
	if dm.empty() {
		log.Error("refusing to send empty direct message")
		return errMessageEmpty
	}

	dm.Signer = b.localDeviceID
	dm.ID = dm.generateID()
	attached.stampMessageID(dm.ID)
	if err := b.publishMessageAttachments(attached, destination, dm.ID); err != nil {
		b.discardPreparedAttachments(attached)
		return err
	}

	sig := b.signFrame(typeDirectMessage, marshalPayload(dm))
	_, err := saveWithSignature(b.database, dm, sig, dm.ID, false, nil)
	mustDB(err, "error saving direct message to the database")
	b.updateLastUserActivity(thread, dm.SavedAt)
	b.wakeMessageTimers()

	b.emit(DisplaySentDirectMessage{DirectMessage: DirectMessage{
		ID:               dm.ID,
		Author:           dm.Author,
		Thread:           dm.getDestination(b.currentUserID()),
		WrittenAt:        dm.WrittenAt,
		SavedAt:          dm.SavedAt,
		ExpiresAt:        dm.DeleteAt,
		Text:             dm.Text,
		Seen:             dm.Seen,
		Undeliverable:    dm.Undeliverable,
		ImageAttachments: attached.imageDTOs,
		FileAttachments:  attached.fileDTOs,
		ActionID:         actionID,
	}})

	b.background(func() { b.broadcast(dm) })
	return nil
}
