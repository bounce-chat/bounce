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

var errPostingRestricted = errors.New("only admins may post in this group")

// A group message is sent from a member of a group to a group
type groupMessage struct {
	wire.SignedContentFrame `msgpack:",inline" gorm:"embedded"`
	WrittenAt               int64
	DeleteAt                int64
	Seen                    bool `msgpack:"-"`
	Delivered               bool `msgpack:"-"` // Cached flag: at least one delivery_record exists for this message
	Undeliverable           bool `msgpack:"-"` // The message was never delivered to another device and is beyond when we give up including it in reference offers
	Author                  ID
	Destination             ID
	Text                    string
	FileAttachments         []fileAttachment  `gorm:"foreignKey:MessageID"`
	ImageAttachments        []imageAttachment `gorm:"foreignKey:MessageID"`
}

func (gm *groupMessage) generateID() ID {
	ch := newContentHasher(typeGroupMessage, gm.Nonce).
		id(gm.Author).
		id(gm.Destination).
		int64(gm.WrittenAt).
		int64(gm.DeleteAt).
		bytes([]byte(gm.Text))
	packImageAttachments(ch, gm.ImageAttachments)
	packFileAttachments(ch, gm.FileAttachments)
	return ch.id(gm.Signer).generate()
}

func (gm *groupMessage) BeforeCreate(tx *gorm.DB) error {
	if err := beforeCreateSignedContent(gm, "group message"); err != nil {
		return err
	}
	return validMessageAttachments(gm.ImageAttachments, gm.FileAttachments)
}

func (gm *groupMessage) AfterDelete(tx *gorm.DB) error {
	return afterDeleteMessage(tx, gm.ID, typeGroupMessage)
}

func (gm *groupMessage) getScope(_ ID) int      { return scopeGroup }
func (gm *groupMessage) getDestination(_ ID) ID { return gm.Destination }
func (gm *groupMessage) FrameType() uint16      { return typeGroupMessage }
func (gm *groupMessage) getAuthor() ID          { return gm.Author }
func (gm *groupMessage) getTimestamp() int64    { return gm.WrittenAt }

func (gm *groupMessage) empty() bool {
	return strings.TrimSpace(gm.Text) == "" && len(gm.ImageAttachments) == 0 && len(gm.FileAttachments) == 0
}

func (b *Bounce) handleGroupMessage(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	b.locks.group.Lock()
	defer b.locks.group.Unlock()
	b.locks.readReceipt.Lock()
	defer b.locks.readReceipt.Unlock()

	return ingestSignedFrame[groupMessage](b, peer, payload, sig, signedIngestOpts[groupMessage]{
		name:                "group message",
		frameType:           typeGroupMessage,
		useRejectMessage:    true,
		checkAuthor:         func(gm *groupMessage) ID { return gm.Author },
		onConflictDoNothing: true,
		preAuthValidate: func(gm *groupMessage) ingestAction {
			if gm.empty() || utf8.RuneCountInString(gm.Text) > MaximumMessageCharacters {
				return ingestReject
			}
			if err := validMessageAttachments(gm.ImageAttachments, gm.FileAttachments); err != nil {
				log.WithFields(log.Fields{"id": gm.ID, "error": err.Error()}).Warn("ignoring group message with invalid attachments")
				return ingestReject
			}
			return ingestAccept
		},
		validate: func(gm *groupMessage) ingestAction {
			gs, err := b.currentGroupState(gm.Destination)
			if err != nil {
				log.WithFields(log.Fields{"group_id": gm.Destination, "error": err.Error()}).Error("error getting group state while handling group message")
				return ingestDrop
			}
			if !gs.isMember(b.currentUserID()) {
				return ingestDrop
			}
			if !gs.isMember(gm.Author) {
				log.WithFields(log.Fields{"user": gm.Author, "group": gm.Destination}).Warn("user sent message to a group they are not in, ignoring")
				return ingestReject
			}
			if gm.WrittenAt < gs.clearBefore {
				return ingestReject
			}
			if gm.DeleteAt != 0 && gm.DeleteAt <= time.Now().Unix() {
				return ingestReject
			}
			if gs.postingRestricted && !gs.isAdmin(gm.Author) {
				log.WithField("user_id", gm.Author).Warn("user attempted to post in a group without permission")
				return ingestDrop
			}
			if gm.Author == b.currentUserID() || (gs.acceptedAt != 0 && gm.WrittenAt < gs.acceptedAt) {
				gm.Seen = true
			}
			gm.Delivered = true
			b.clearUserTypingIndicator(gm.Author, gm.Destination, typeGroupMessage)
			return ingestAccept
		},
		onSaved: func(gm *groupMessage) {
			b.activateReferencedAttachments(gm.ImageAttachments, gm.FileAttachments)
			if gm.DeleteAt != 0 {
				b.wakeMessageTimers()
			}
			if !catchUp {
				b.emit(DisplayGroupMessage{GroupMessage: GroupMessage{
					ID:               gm.ID,
					Author:           gm.Author,
					Thread:           gm.Destination,
					WrittenAt:        gm.WrittenAt,
					SavedAt:          gm.SavedAt,
					ExpiresAt:        gm.DeleteAt,
					Seen:             gm.Seen,
					Text:             gm.Text,
					ImageAttachments: exportImageAttachments(gm.ImageAttachments),
					FileAttachments:  exportFileAttachments(gm.FileAttachments),
				}})
				if b.shouldNotifyGM(gm) {
					if notification, ok := b.buildGMNotification(gm); ok {
						b.emit(notification)
					}
				}
				if owner, ok := b.peerOwner(peer); ok {
					b.emit(MessageDelivered{MessageID: gm.ID, UserID: owner})
				} else {
					log.WithField("peer", peer).Warn("group message received from unknown peer")
				}
				b.processEarlyReadReceipts(gm.ID, typeGroupMessage, true)
				b.updateLastGroupActivity(gm.Destination, gm.SavedAt)
			}
		},
	})
}

func (b *Bounce) shouldNotifyGM(gm *groupMessage) bool {
	if gm.Author == b.currentUserID() {
		return false
	}
	var g group
	if err := b.database.Take(&g, "id = ?", gm.Destination).Error; err != nil {
		log.WithError(err).Error("error getting group for group message")
		return false
	}
	return b.shouldNotifyThread(gm.Author, g.MutedUntil, gm.Destination)
}

func (b *Bounce) buildGMNotification(gm *groupMessage) (PostNotification, bool) {
	var g group
	if err := b.database.Take(&g, "id = ?", gm.Destination).Error; err != nil {
		log.WithError(err).Error("error getting group for group message")
		return PostNotification{}, false
	}
	var author user
	if err := b.database.Take(&author, "id = ?", gm.Author).Error; err != nil {
		log.WithError(err).Error("error getting the author of a group message")
		return PostNotification{}, false
	}
	thread := gm.Destination.String()
	return PostNotification{
		ID:         gm.ID.String(),
		Kind:       NotificationGroupMessage,
		OpenThread: thread,
		Icon:       b.getNotificationIcon(thread),
		GroupName:  g.Name,
		AuthorID:   gm.Author,
		AuthorName: author.Name,
		Text:       gm.Text,
		ImageCount: len(gm.ImageAttachments),
		FileCount:  len(gm.FileAttachments),
	}, true
}

// SendGroupMessage sends a message to a group asynchronously.  Attachments that cannot be read or are too large to
// embed are left out and the rest of the message is still sent; an ActionResult with OK=false means nothing was sent.
func (b *Bounce) SendGroupMessage(thread ID, text string, attachments []OutgoingAttachment, actionID ID) {
	cloned := slices.Clone(attachments)
	if !b.enqueueAction(func() {
		b.emitActionResult(actionID, b.sendGroupMessage(thread, text, cloned, actionID))
	}) {
		closeAttachments(cloned)
	}
}

func (b *Bounce) sendGroupMessage(thread ID, text string, attachments []OutgoingAttachment, actionID ID) error {
	if utf8.RuneCountInString(text) > MaximumMessageCharacters {
		log.Error("refusing to send message that is too long")
		closeAttachments(attachments)
		return errMessageTooLong
	}
	gs, err := b.currentGroupState(thread)
	if err != nil {
		log.WithFields(log.Fields{"group_id": thread, "error": err.Error()}).Error("error getting group state while sending group message")
		closeAttachments(attachments)
		return err
	}
	if !gs.isMember(b.currentUserID()) {
		log.WithField("group_id", thread).Warn("refusing to send a message to a group we are not in")
		closeAttachments(attachments)
		return errUserNotInGroup
	}
	if gs.postingRestricted && !gs.isAdmin(b.currentUserID()) {
		log.WithField("group_id", thread).Warn("refusing to send a message to a group where posting is restricted to admins")
		closeAttachments(attachments)
		return errPostingRestricted
	}

	now := time.Now().Unix()
	deleteAt := int64(0)
	if gs.retention > 0 {
		deleteAt = now + gs.retention
	}
	gm := &groupMessage{
		SignedContentFrame: wire.SignedContentFrame{Nonce: newNonce()},
		WrittenAt:          now,
		Seen:               true,
		Author:             b.currentUserID(),
		Destination:        thread,
		DeleteAt:           deleteAt,
		Text:               text,
	}

	attached := b.prepareMessageAttachments(attachments, scopeGroup)
	gm.ImageAttachments = attached.images
	gm.FileAttachments = attached.files

	if err := validMessageAttachments(gm.ImageAttachments, gm.FileAttachments); err != nil {
		log.WithError(err).Error("refusing to send group message with invalid attachments")
		b.discardPreparedAttachments(attached)
		return err
	}
	if gm.empty() {
		log.Error("refusing to send empty group message")
		return errMessageEmpty
	}

	gm.Signer = b.localDeviceID
	gm.ID = gm.generateID()
	attached.stampMessageID(gm.ID)
	if err := b.publishMessageAttachments(attached, thread, gm.ID); err != nil {
		b.discardPreparedAttachments(attached)
		return err
	}

	sig := b.signFrame(typeGroupMessage, marshalPayload(gm))
	_, err = saveWithSignature(b.database, gm, sig, gm.ID, false, nil)
	mustDB(err, "error saving group message")
	b.updateLastGroupActivity(gm.Destination, gm.SavedAt)
	b.wakeMessageTimers()

	b.emit(DisplaySentGroupMessage{GroupMessage: GroupMessage{
		ID:               gm.ID,
		Author:           gm.Author,
		Thread:           gm.getDestination(b.currentUserID()),
		WrittenAt:        gm.WrittenAt,
		SavedAt:          gm.SavedAt,
		ExpiresAt:        gm.DeleteAt,
		Text:             gm.Text,
		Seen:             gm.Seen,
		Undeliverable:    gm.Undeliverable,
		ImageAttachments: attached.imageDTOs,
		FileAttachments:  attached.fileDTOs,
		ActionID:         actionID,
	}})

	b.background(func() { b.broadcast(gm) })
	return nil
}
