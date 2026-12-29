package chat

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Basekick-Labs/msgpack/v6"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var errPostingRestricted = errors.New("only admins may post in this group")

// A group message is sent from a member of a group to a group
type groupMessage struct {
	Signer           ID `msgpack:"-" gorm:"not null"`
	ID               ID `gorm:"primary_key;"`
	Nonce            nonce
	SavedAt          int64 `gorm:"index" msgpack:"-"`
	WrittenAt        int64
	DeleteAt         int64
	Seen             bool `msgpack:"-"`
	Delivered        bool `msgpack:"-"` // Cached flag: at least one delivery_record exists for this message
	Undeliverable    bool `msgpack:"-"` // The message was never delivered to another device and is beyond when we give up including it in reference offers
	Author           ID
	Destination      ID
	Text             string
	FileAttachments  []fileAttachment  `gorm:"foreignKey:MessageID"`
	ImageAttachments []imageAttachment `gorm:"foreignKey:MessageID"`
}

func (gm *groupMessage) getNonce() nonce {
	return gm.Nonce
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
	if gm.Signer == NilID || !idMatchesContent(gm) {
		return errors.New("group message ID is not generated from its content")
	}
	if err := validMessageAttachments(gm.ImageAttachments, gm.FileAttachments); err != nil {
		return err
	}
	gm.SavedAt = time.Now().Unix()
	return nil
}

func (gm *groupMessage) AfterDelete(tx *gorm.DB) error {
	if gm.ID == NilID {
		return nil
	}
	err := deleteEach[imageAttachment](tx, "message_id = ?", gm.ID)
	if err != nil {
		return err
	}
	err = deleteEach[fileAttachment](tx, "message_id = ?", gm.ID)
	if err != nil {
		return err
	}
	err = tx.Where("frame_id = ? AND frame_type = ?", gm.ID, typeGroupMessage).Delete(&deliveryRecord{}).Error
	if err != nil {
		return err
	}
	err = deleteSignature(tx, gm.ID, typeGroupMessage)
	if err != nil {
		return err
	}
	return deleteEach[readReceipt](tx, "target = ? AND target_type = ?", gm.ID, typeGroupMessage)
}

func (gm *groupMessage) getID() ID {
	return gm.ID
}

func (gm *groupMessage) getScope(_ ID) int {
	return scopeGroup
}

func (gm *groupMessage) getDestination(_ ID) ID {
	return gm.Destination
}

func (gm *groupMessage) getType() uint16 {
	return typeGroupMessage
}

func (gm *groupMessage) getPayload() []byte {
	bytes, err := msgpack.Marshal(gm)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling group message")
	}

	return bytes
}

func (gm *groupMessage) getAuthor() ID {
	return gm.Author
}

func (gm *groupMessage) getTimestamp() int64 {
	return gm.WrittenAt
}

func (gm *groupMessage) getSavedAt() int64 {
	return gm.SavedAt
}

func (gm *groupMessage) empty() bool {
	return strings.TrimSpace(gm.Text) == "" && len(gm.ImageAttachments) == 0 && len(gm.FileAttachments) == 0
}

func (b *Bounce) handleGroupMessage(peer ID, payload []byte, sig *signature, catchUp bool) (broadcastable, bool) {
	b.locks.group.Lock()
	defer b.locks.group.Unlock()
	b.locks.readReceipt.Lock()
	defer b.locks.readReceipt.Unlock()

	if sig == nil || !sig.Verified {
		return nil, false
	}
	var gm groupMessage
	err := unmarshalMsgpack(payload, &gm)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error unmarshalling group message")
		return nil, false
	}
	gm.Signer = sig.DeviceID

	// Make sure the ID is generated from the content
	if !idMatchesContent(&gm) {
		log.WithFields(log.Fields{
			"peer":       peer,
			"id":         gm.getID(),
			"content_id": gm.generateID(),
		}).Error("rejecting group message with an ID not generated from its content")
		return nil, false
	}

	// Ignore empty messages
	if gm.empty() {
		log.WithFields(log.Fields{
			"id": gm.ID,
		}).Warn("ignoring empty group message")
		b.rejectMessage(peer, typeGroupMessage, gm.ID)
		return nil, false
	}

	// Ignore messages that are too long
	if utf8.RuneCountInString(gm.Text) > MaximumMessageCharacters {
		log.WithFields(log.Fields{
			"id": gm.ID,
		}).Warn("ignoring group message that is too long")
		b.rejectMessage(peer, typeGroupMessage, gm.ID)
		return nil, false
	}

	if err := validMessageAttachments(gm.ImageAttachments, gm.FileAttachments); err != nil {
		log.WithFields(log.Fields{
			"id":    gm.ID,
			"error": err.Error(),
		}).Warn("ignoring group message with invalid attachments")
		b.rejectMessage(peer, typeGroupMessage, gm.ID)
		return nil, false
	}

	// Make sure the signing device was not revoked before creating this
	var signerDevice device
	err = b.database.Select("revoked_at").Where("id = ?", gm.Signer).First(&signerDevice).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.WithFields(log.Fields{
				"signer": gm.Signer,
			}).Error("signer device not found for group message")
			return nil, false
		} else {
			log.WithFields(log.Fields{
				"signer": gm.Signer,
				"error":  err.Error(),
			}).Fatal("database error looking up signing device")
		}
	}
	if b.rejectRevokedSigner(peer, signerDevice, gm.WrittenAt) {
		log.WithFields(log.Fields{
			"id":     gm.ID,
			"signer": gm.Signer,
		}).Warn("ignoring group message signed by revoked device")
		b.rejectMessage(peer, typeGroupMessage, gm.ID)
		return nil, false
	}

	// Make sure the device that signed this message belongs to the author
	if !sig.signedByUser(gm.Author) {
		log.WithFields(log.Fields{
			"id":     gm.ID,
			"group":  gm.Destination,
			"signer": sig.DeviceID,
			"author": gm.Author,
		}).Warn("received group message signed by a different user than the author, ignoring")
		return nil, false
	}

	// Ignore anything from a blocked user
	if b.blockedUser(gm.getAuthor()) {
		log.WithFields(log.Fields{
			"id":     gm.ID,
			"author": gm.getAuthor(),
		}).Warn("ignoring group message from blocked user")

		if peerDev, ok := b.getDeviceByID(peer); ok {
			if !b.blockedUser(peerDev.UserID) {
				b.rejectMessage(peer, typeGroupMessage, gm.ID)
			}
		}
		return nil, false
	}

	// If we have already seen this message, all we need to do is mark that this peer has the message and ack it
	var existingGM groupMessage
	err = b.database.Where("id = ?", gm.ID).First(&existingGM).Error
	if err == nil {
		return &existingGM, false
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("database error looking up group message")
	}

	// Get the current state of the group
	gs, err := b.currentGroupState(gm.Destination)
	if err != nil {
		log.WithFields(log.Fields{
			"group_id": gm.Destination,
			"error":    err.Error(),
		}).Error("error getting group state while handling group message")
		return nil, false
	}

	// Ignore messages for groups we have not joined (such as unaccepted invites)
	if !gs.isMember(b.currentUserID()) {
		return nil, false
	}

	// Make sure the author is in the group
	if !gs.isMember(gm.Author) {
		log.WithFields(log.Fields{
			"user":  gm.Author,
			"group": gm.Destination,
		}).Warn("user sent message to a group they are not in, ignoring")
		b.rejectMessage(peer, typeGroupMessage, gm.ID)
		return nil, false
	}

	// If the message is older than the group's ClearBefore, don't process it
	if gm.WrittenAt < gs.clearBefore {
		log.WithFields(log.Fields{
			"user":       gm.Author,
			"group":      gm.Destination,
			"written_at": gm.WrittenAt,
		}).Debug("ignoring a group message that was written before the history was cleared")
		b.rejectMessage(peer, typeGroupMessage, gm.ID)
		return nil, false
	}

	// Ignore messages that should have already been deleted
	if gm.DeleteAt != 0 && gm.DeleteAt <= time.Now().Unix() {
		log.WithFields(log.Fields{
			"id":          gm.ID,
			"author":      gm.Author,
			"destination": gm.getDestination(b.currentUserID()),
			"delete_at":   gm.DeleteAt,
		}).Debug("ignoring a group message that has delete time that occurred before now")
		b.rejectMessage(peer, typeGroupMessage, gm.ID)
		return nil, false
	}

	// Make sure the user has permission to post
	if gs.postingRestricted && !gs.isAdmin(gm.Author) {
		log.WithFields(log.Fields{
			"user_id": gm.Author,
		}).Warn("user attempted to post in a group without permission")
		return nil, false
	}

	// If this message created before we joined the group, mark it as already seen
	if gm.Author == b.currentUserID() || (gs.acceptedAt != 0 && gm.WrittenAt < gs.acceptedAt) {
		gm.Seen = true
	}
	// It arrived from a peer, so at least one peer already holds it
	gm.Delivered = true

	// Make sure the user interface isn't still displaying that the user is typing
	b.clearUserTypingIndicator(gm.Author, gm.Destination, typeGroupMessage)

	// Save the new group message and its signature atomically
	err = b.database.Transaction(func(tx *gorm.DB) error {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&gm)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			return saveSignature(tx, sig, gm.ID)
		}
		return nil
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error saving group message")
	}
	b.activateReferencedAttachments(gm.ImageAttachments, gm.FileAttachments)

	// Expire the message on time if it has a retention
	if gm.DeleteAt != 0 {
		b.wakeMessageTimers()
	}

	uiImageAttachments := []ImageAttachment{}
	for _, ia := range gm.ImageAttachments {
		uiImageAttachments = append(uiImageAttachments, ImageAttachment{
			ID:       ia.FileID,
			Name:     ia.Name,
			Size:     ia.Size,
			Width:    ia.Width,
			Height:   ia.Height,
			BlurHash: ia.BlurHash,
		})
	}
	uiFileAttachments := []FileAttachment{}
	for _, fa := range gm.FileAttachments {
		uiFileAttachments = append(uiFileAttachments, FileAttachment{
			ID:   fa.FileID,
			Name: fa.Name,
			Size: fa.Size,
		})
	}

	// Inform the UI about the new message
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
			ImageAttachments: uiImageAttachments,
			FileAttachments:  uiFileAttachments,
		}})

		if b.shouldNotifyGM(&gm) {
			if notification, ok := b.buildGMNotification(&gm); ok {
				b.emit(notification)
			}
		}

		if owner, ok := b.peerOwner(peer); ok {
			b.emit(MessageDelivered{MessageID: gm.ID, UserID: owner})
		} else {
			log.WithFields(log.Fields{
				"peer": peer,
			}).Warn("group message received from unknown peer")
		}

		// Find any read receipts for this message that came early, add missing data, broadcast and send to the UI
		b.processEarlyReadReceipts(gm.ID, typeGroupMessage, true)

		// Update the activity timestamp on the group model
		b.updateLastGroupActivity(gm.Destination, gm.SavedAt)
	}

	return &gm, true
}

func (b *Bounce) shouldNotifyGM(gm *groupMessage) bool {
	if gm.Author == b.currentUserID() {
		return false
	}

	var g group
	err := b.database.Take(&g, "id = ?", gm.Destination).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error getting group for group message")
		return false
	}

	if g.MutedUntil == MutedForever {
		return false
	}

	if g.MutedUntil > time.Now().Unix() {
		return false
	}

	if b.waitingForInitialSyncFrom() != NilID {
		return false
	}

	if b.ephemeral.anotherDeviceIsActive.Load() && !b.ephemeral.uiIsInForeground.Load() {
		return false
	}

	if b.ephemeral.uiIsInForeground.Load() && b.autoscrolling(gm.Destination) {
		return false
	}

	return true
}

func (b *Bounce) buildGMNotification(gm *groupMessage) (PostNotification, bool) {
	var g group
	err := b.database.Take(&g, "id = ?", gm.Destination).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error getting group for group message")
		return PostNotification{}, false
	}

	var author user
	err = b.database.Take(&author, "id = ?", gm.Author).Error
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("error getting the author of a group message")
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
		log.WithFields(log.Fields{
			"group_id": thread,
			"error":    err.Error(),
		}).Error("error getting group state while sending group message")
		closeAttachments(attachments)
		return err
	}

	if !gs.isMember(b.currentUserID()) {
		log.WithFields(log.Fields{
			"group_id": thread,
		}).Warn("refusing to send a message to a group we are not in")
		closeAttachments(attachments)
		return errUserNotInGroup
	}
	if gs.postingRestricted && !gs.isAdmin(b.currentUserID()) {
		log.WithFields(log.Fields{
			"group_id": thread,
		}).Warn("refusing to send a message to a group where posting is restricted to admins")
		closeAttachments(attachments)
		return errPostingRestricted
	}

	now := time.Now()
	deleteAt := int64(0)
	retentionSeconds := gs.retention
	if retentionSeconds > 0 {
		deleteAt = now.Unix() + retentionSeconds
	}
	gm := &groupMessage{
		Nonce:       newNonce(),
		WrittenAt:   now.Unix(),
		Seen:        true,
		Author:      b.currentUserID(),
		Destination: thread,
		DeleteAt:    deleteAt,
		Text:        text,
	}

	// Attachments are part of the message's content, and publishing one sends a file that names the message, so
	// the attachments are prepared first, the message gets its ID, and only then are the files published
	scope, destination := scopeGroup, thread
	attached := b.prepareMessageAttachments(attachments, scope)
	gm.ImageAttachments = attached.images
	gm.FileAttachments = attached.files

	if err := validMessageAttachments(gm.ImageAttachments, gm.FileAttachments); err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Error("refusing to send group message with invalid attachments")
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
	err = b.publishMessageAttachments(attached, destination, gm.ID)
	if err != nil {
		b.discardPreparedAttachments(attached)
		return err
	}

	wirePayload, err := msgpack.Marshal(gm)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error marshalling group message")
	}
	sig := b.signFrame(typeGroupMessage, wirePayload)

	err = b.database.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(gm).Error; err != nil {
			return err
		}
		return saveSignature(tx, sig, gm.ID)
	})
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Fatal("error saving group message")
	}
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
