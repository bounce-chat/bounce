package chat

import (
	"bytes"
	"errors"
	"io"
	"os"
	"unicode/utf8"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const MaximumImageAttachments = 32
const MaximumFileAttachments = 32
const maximumAttachmentNameLength = 255
const maximumBlurHashLength = 166
const maximumAttachmentDimension = 65535

var errInvalidMessageAttachments = errors.New("invalid message attachments")

type fileAttachment struct {
	ID        ID `gorm:"primary_key;" msgpack:"-"`
	FileID    ID
	MessageID ID `gorm:"index" msgpack:"-"`
	Name      string
	Size      int64
}

func (fa *fileAttachment) BeforeCreate(tx *gorm.DB) error {
	fa.ID = NewID()
	return nil
}

func (fa *fileAttachment) AfterDelete(tx *gorm.DB) error {
	if fa.ID == NilID {
		return nil
	}
	return deleteMessageAttachmentFile(tx, fa.FileID, fa.MessageID)
}

type imageAttachment struct {
	ID        ID `gorm:"primary_key;" msgpack:"-"`
	FileID    ID
	MessageID ID `gorm:"index" msgpack:"-"`
	Name      string
	Size      int64
	Width     int
	Height    int
	BlurHash  string
}

func (ia *imageAttachment) BeforeCreate(tx *gorm.DB) error {
	ia.ID = NewID()
	return nil
}

func (ia *imageAttachment) AfterDelete(tx *gorm.DB) error {
	if ia.ID == NilID {
		return nil
	}
	return deleteMessageAttachmentFile(tx, ia.FileID, ia.MessageID)
}

func deleteMessageAttachmentFile(tx *gorm.DB, fileID ID, messageID ID) error {
	return deleteEach[file](tx, "id = ? AND attached_to = ? AND type = ?", fileID, messageID, fileTypeMessageAttachment)
}

func exportImageAttachments(src []imageAttachment) []ImageAttachment {
	out := make([]ImageAttachment, len(src))
	for i, ia := range src {
		out[i] = ImageAttachment{
			ID:       ia.FileID,
			Name:     ia.Name,
			Size:     ia.Size,
			Width:    ia.Width,
			Height:   ia.Height,
			BlurHash: ia.BlurHash,
		}
	}
	return out
}

func exportFileAttachments(src []fileAttachment) []FileAttachment {
	out := make([]FileAttachment, len(src))
	for i, fa := range src {
		out[i] = FileAttachment{
			ID:   fa.FileID,
			Name: fa.Name,
			Size: fa.Size,
		}
	}
	return out
}

// Attachment file IDs and metadata are part of a message's content, so they are packed into its ID.  Database row IDs
// and parent message IDs are assigned locally and are not content.
func packImageAttachments(ch *contentHasher, attachments []imageAttachment) *contentHasher {
	ch.int64(int64(len(attachments)))
	for _, ia := range attachments {
		ch.id(ia.FileID).
			bytes([]byte(ia.Name)).
			int64(ia.Size).
			int64(int64(ia.Width)).
			int64(int64(ia.Height)).
			bytes([]byte(ia.BlurHash))
	}
	return ch
}

func packFileAttachments(ch *contentHasher, attachments []fileAttachment) *contentHasher {
	ch.int64(int64(len(attachments)))
	for _, fa := range attachments {
		ch.id(fa.FileID).
			bytes([]byte(fa.Name)).
			int64(fa.Size)
	}
	return ch
}

// Attachment row IDs and parent IDs are assigned locally, so only signed attachment content is validated here.
func validMessageAttachments(images []imageAttachment, files []fileAttachment) error {
	if len(images) > MaximumImageAttachments || len(files) > MaximumFileAttachments {
		return errInvalidMessageAttachments
	}
	fileIDs := make(map[ID]bool, len(images)+len(files))
	for _, ia := range images {
		if ia.FileID == NilID || ia.Size < 0 || utf8.RuneCountInString(ia.Name) > maximumAttachmentNameLength ||
			len(ia.BlurHash) > maximumBlurHashLength || ia.Width < 0 || ia.Width > maximumAttachmentDimension ||
			ia.Height < 0 || ia.Height > maximumAttachmentDimension || fileIDs[ia.FileID] {
			return errInvalidMessageAttachments
		}
		fileIDs[ia.FileID] = true
	}
	for _, fa := range files {
		if fa.FileID == NilID || fa.Size < 0 || utf8.RuneCountInString(fa.Name) > maximumAttachmentNameLength || fileIDs[fa.FileID] {
			return errInvalidMessageAttachments
		}
		fileIDs[fa.FileID] = true
	}
	return nil
}

// messageAttachments is everything the engine makes of the attachments the UI asked for on one message: the rows
// that become part of the message's content, the prepared files waiting to be published once the message has its
// ID, and what to show the UI afterwards
type messageAttachments struct {
	images    []imageAttachment
	files     []fileAttachment
	prepared  []*file
	imageDTOs []ImageAttachment
	fileDTOs  []FileAttachment
}

// prepareMessageAttachments reads and hashes files for a message's attachments, before the message exists.  An
// attachment that cannot be read, is too large to embed and has no source, or cannot be prepared is left out and
// the rest of the message still goes.  Images too large to embed travel as plain file attachments, seeded.
func (b *Bounce) prepareMessageAttachments(attachments []OutgoingAttachment, scope int) messageAttachments {
	result := messageAttachments{}
	for _, a := range attachments {
		f, err := b.prepareAttachment(a, scope)
		if err != nil {
			log.WithFields(log.Fields{
				"name":  a.Name,
				"error": err.Error(),
			}).Error("leaving attachment out of message")
			continue
		}
		result.prepared = append(result.prepared, f)

		if a.Image != nil && a.Size <= EmbeddedFileLimit {
			result.images = append(result.images, imageAttachment{
				FileID:   f.ID,
				Name:     a.Name,
				Size:     f.Size,
				Width:    a.Image.Width,
				Height:   a.Image.Height,
				BlurHash: a.Image.BlurHash,
			})
			result.imageDTOs = append(result.imageDTOs, ImageAttachment{
				ID:       f.ID,
				Name:     a.Name,
				Size:     f.Size,
				Width:    a.Image.Width,
				Height:   a.Image.Height,
				BlurHash: a.Image.BlurHash,
			})
		} else {
			result.files = append(result.files, fileAttachment{
				FileID: f.ID,
				Name:   a.Name,
				Size:   f.Size,
			})
			result.fileDTOs = append(result.fileDTOs, FileAttachment{
				ID:   f.ID,
				Name: a.Name,
				Size: f.Size,
			})
		}
	}
	return result
}

// prepareAttachment prepares one attachment's file: embedded from its reader when small enough, otherwise served from
// its source or copied in.  The reader is always closed.
func (b *Bounce) prepareAttachment(a OutgoingAttachment, scope int) (*file, error) {
	if a.Reader != nil {
		defer a.Reader.Close()
	}

	if a.Size > EmbeddedFileLimit {
		return b.prepareLargeAttachment(a, a.Reader, scope)
	}

	if a.Reader == nil {
		if a.Source == "" {
			return nil, io.ErrUnexpectedEOF
		}
		return b.prepareSeededFile(a.Source, scope, fileTypeMessageAttachment)
	}

	// The size given is not trusted to bound what is held in memory: one byte past the limit shows it was wrong
	data, err := io.ReadAll(io.LimitReader(a.Reader, EmbeddedFileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > EmbeddedFileLimit {
		// What was read finding that out is still the start of the file
		return b.prepareLargeAttachment(a, io.MultiReader(bytes.NewReader(data), a.Reader), scope)
	}
	return b.prepareEmbeddedFile(data, scope, fileTypeMessageAttachment)
}

// prepareLargeAttachment prepares an attachment that is too large to embed.  It is copied into the blobs directory
// from data when the UI asked for that, and otherwise served from its source, where it stays.
func (b *Bounce) prepareLargeAttachment(a OutgoingAttachment, data io.Reader, scope int) (*file, error) {
	if a.CopyIn {
		if data == nil {
			return nil, io.ErrUnexpectedEOF
		}
		return b.prepareCopiedFile(data, scope, fileTypeMessageAttachment)
	}
	if a.Source == "" {
		return nil, ErrFileTooBig
	}
	return b.prepareSeededFile(a.Source, scope, fileTypeMessageAttachment)
}

// discardPreparedAttachments removes what preparing the attachments left on disk when the message is not going to be
// sent after all: the blob written for each embedded or copied file that was never published.  Seeded files point
// at the user's own copy and are left alone, as is anything already published.
func (b *Bounce) discardPreparedAttachments(ma messageAttachments) {
	for _, f := range ma.prepared {
		if !b.platform.IsBlobPath(f.Path) {
			continue
		}
		var published int64
		b.database.Model(&file{}).Where("id = ?", f.ID).Count(&published)
		if published > 0 {
			continue
		}
		if err := os.Remove(f.Path); err != nil && !os.IsNotExist(err) {
			log.WithFields(log.Fields{
				"path":  f.Path,
				"error": err.Error(),
			}).Warn("error removing the blob of an attachment that was not sent")
		}
	}
}

// stampMessageID fills in the message every attachment row belongs to, once the message has its ID
func (ma *messageAttachments) stampMessageID(messageID ID) {
	for i := range ma.images {
		ma.images[i].MessageID = messageID
	}
	for i := range ma.files {
		ma.files[i].MessageID = messageID
	}
}

// publish sends every prepared file as attached to the message.  Everything that could be wrong with an attachment
// was found while preparing it, so a failure here is a database problem and the caller does not send the message:
// its ID commits to this attachment list, so none can be dropped now.
func (b *Bounce) publishMessageAttachments(ma messageAttachments, destination ID, messageID ID) error {
	for _, f := range ma.prepared {
		err := b.publishFile(f, destination, messageID)
		if err != nil {
			log.WithFields(log.Fields{
				"file":  f.ID,
				"error": err.Error(),
			}).Error("error publishing attachment, not sending message")
			return errAttachmentNotDistributed
		}
	}
	return nil
}

// closeAttachments releases the readers of attachments that will not be sent
func closeAttachments(attachments []OutgoingAttachment) {
	for _, a := range attachments {
		if a.Reader != nil {
			a.Reader.Close()
		}
	}
}
