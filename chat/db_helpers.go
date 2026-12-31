package chat

import (
	"errors"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func mustDB(err error, msg string) {
	if err != nil {
		log.WithError(err).Fatal(msg)
	}
}

func findOne[T any](db *gorm.DB, query string, args ...any) (T, bool) {
	var row T
	err := db.Where(query, args...).First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return row, false
		}
		log.WithError(err).Fatal("database error loading record")
	}
	return row, true
}

func findOnePreload[T any](db *gorm.DB, query string, args ...any) (T, bool) {
	var row T
	err := db.Preload(clause.Associations).Where(query, args...).First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return row, false
		}
		log.WithError(err).Fatal("database error loading record")
	}
	return row, true
}

func findAll[T any](db *gorm.DB, query string, args ...any) []T {
	var rows []T
	tx := db
	if query != "" {
		tx = tx.Where(query, args...)
	}
	if err := tx.Find(&rows).Error; err != nil {
		log.WithError(err).Fatal("database error querying records")
	}
	return rows
}

func countRows[T any](db *gorm.DB, query string, args ...any) int64 {
	var count int64
	if err := db.Model(new(T)).Where(query, args...).Count(&count).Error; err != nil {
		log.WithError(err).Fatal("database error counting records")
	}
	return count
}

func saveWithSignature(db *gorm.DB, record any, sig *signature, frameID ID, doNothing bool, extra func(*gorm.DB) error) (bool, error) {
	inserted := false
	err := db.Transaction(func(tx *gorm.DB) error {
		q := tx
		if doNothing {
			q = q.Clauses(clause.OnConflict{DoNothing: true})
		}
		res := q.Create(record)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			inserted = true
			if err := saveSignature(tx, sig, frameID); err != nil {
				return err
			}
			if extra != nil {
				return extra(tx)
			}
		}
		return nil
	})
	return inserted, err
}

func forEachBatch[T any](items []T, batchSize int, fn func(batch []T)) {
	for start := 0; start < len(items); start += batchSize {
		fn(items[start:min(start+batchSize, len(items))])
	}
}
