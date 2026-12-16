package data

import (
	"context"

	"github.com/google/wire"
	"gorm.io/gorm"

	"chat_server/app/user_service/internal/biz"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/outbox"
	"chat_server/internal/infra/snowflake"
)

var ProviderSet = wire.NewSet(
	NewData,
	NewTransaction,
	NewIdempotencyStore,
	NewStore,
	NewTokenStore,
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

func NewData(conf *config.Config) (*Data, func(), error) {
	db, err := database.Open(&conf.MysqlConfig, "chat_user")
	if err != nil {
		return nil, nil, err
	}
	closeDB := func() {
		if sqlDB, sqlErr := db.DB(); sqlErr == nil && sqlDB != nil {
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

func AutoMigrate(db *gorm.DB) error {
	return database.AutoMigrate(db, &UserInfoPO{}, &UserTokenPO{}, &outbox.Outbox{}, &idempotency.Record{}, &snowflake.WorkerNode{})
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
	return database.ExecTx(ctx, t.db, fn)
}

func NewIdempotencyStore(d *Data) idempotency.Store {
	if d == nil || d.db == nil {
		return nil
	}
	return idempotency.NewGormStore(d.db)
}
