package chat

import (
	"errors"
	"time"

	"github.com/Basekick-Labs/msgpack/v6"
	"github.com/bounce-chat/bounce/chat/internal/wire"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

type signedContentModel interface {
	contentAddressable
	GetSigner() ID
	SetSavedAt(int64)
}

func beforeCreateSignedContent(f signedContentModel, label string) error {
	if f.GetSigner() == NilID || !idMatchesContent(f) {
		return errors.New(label + " ID is not generated from its content")
	}
	f.SetSavedAt(time.Now().Unix())
	return nil
}

func afterDeleteFrame(tx *gorm.DB, id ID, frameType uint16, signed bool) error {
	if id == NilID {
		return nil
	}
	if err := tx.Where("frame_id = ? AND frame_type = ?", id, frameType).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	if signed {
		return deleteSignature(tx, id, frameType)
	}
	return nil
}

func afterDeleteMessage(tx *gorm.DB, id ID, frameType uint16) error {
	if id == NilID {
		return nil
	}
	if err := deleteEach[imageAttachment](tx, "message_id = ?", id); err != nil {
		return err
	}
	if err := deleteEach[fileAttachment](tx, "message_id = ?", id); err != nil {
		return err
	}
	if err := afterDeleteFrame(tx, id, frameType, true); err != nil {
		return err
	}
	return deleteEach[readReceipt](tx, "target = ? AND target_type = ?", id, frameType)
}

func deleteOffersForFile[T any](tx *gorm.DB, fileID ID, frameType uint16) error {
	var ids []ID
	if err := tx.Model(new(T)).Where("file_id = ?", fileID).Pluck("id", &ids).Error; err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	if err := tx.Where("frame_id IN ? AND frame_type = ?", ids, frameType).Delete(&deliveryRecord{}).Error; err != nil {
		return err
	}
	if err := deleteSignatures(tx, ids, frameType); err != nil {
		return err
	}
	return tx.Where("id IN ?", ids).Delete(new(T)).Error
}

func marshalPayload(v any) []byte {
	if rp, ok := v.(wire.RawPayloader); ok {
		return rp.RawPayload()
	}
	data, err := msgpack.Marshal(v)
	if err != nil {
		log.WithError(err).Fatal("error marshalling frame payload")
	}
	return data
}
