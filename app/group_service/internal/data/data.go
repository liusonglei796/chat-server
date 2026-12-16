package data

import (
	"context"
	"errors"

	"github.com/google/wire"
	"gorm.io/gorm"

	"chat_server/app/group_service/internal/biz"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/outbox"
	"chat_server/internal/infra/snowflake"
)

var ProviderSet = wire.NewSet(
	NewData,
	NewTransaction,
	NewEventRecorder,
	NewIdempotencyStore,
	NewGroupStore,
	NewGroupMemberStore,
	NewGroupApplyStore,
)

type Data struct {
	db *gorm.DB
}

func (d *Data) DB() *gorm.DB {
	if d == nil {
		return nil
	}
	return d.db
}

func AutoMigrate(db *gorm.DB) error {
	return database.AutoMigrate(db, &GroupInfoPO{}, &GroupMemberPO{}, &GroupApplyPO{}, &outbox.Outbox{}, &idempotency.Record{}, &snowflake.WorkerNode{})
}

func NewData(conf *config.Config) (*Data, func(), error) {
	db, err := database.Open(&conf.MysqlConfig, "chat_group")
	if err != nil {
		return nil, nil, err
	}
	closeDB := func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}
	if err := AutoMigrate(db); err != nil {
		closeDB()
		return nil, nil, err
	}
	releaseWorker, err := snowflake.InitFromDB(db)
	if err != nil {
		closeDB()
		return nil, nil, err
	}
	cleanup := func() {
		releaseWorker()
		closeDB()
	}
	return &Data{db: db}, cleanup, nil
}

func NewDataFromDB(db *gorm.DB) *Data {
	return &Data{db: db}
}

type txImpl struct {
	db *gorm.DB
}

func NewTransaction(d *Data) biz.Transaction {
	var db *gorm.DB
	if d != nil {
		db = d.db
	}
	return &txImpl{db: db}
}

func (t *txImpl) InTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if t == nil || t.db == nil {
		return fn(ctx)
	}
	return database.ExecTx(ctx, t.db, fn)
}

type eventRecorderImpl struct {
	db *gorm.DB
}

func NewEventRecorder(d *Data) biz.EventRecorder {
	var db *gorm.DB
	if d != nil {
		db = d.db
	}
	return &eventRecorderImpl{db: db}
}

func (r *eventRecorderImpl) Record(ctx context.Context, aggregateId, eventType string, payload []byte) error {
	db := database.GetDB(ctx, r.db)
	if db == nil {
		return nil
	}
	return outbox.RecordOutboxEvent(ctx, db, aggregateId, eventType, payload)
}

func NewIdempotencyStore(d *Data) idempotency.Store {
	if d == nil || d.db == nil {
		return nil
	}
	return idempotency.NewGormStore(d.db)
}

func wrapWriteErr(err error, msg string) error {
	wrapped := dberr.WrapDBError(err, msg)
	if dberr.IsDuplicateKey(err) || dberr.IsDuplicateKey(wrapped) {
		return errors.Join(biz.ErrDuplicateKey, wrapped)
	}
	return wrapped
}
