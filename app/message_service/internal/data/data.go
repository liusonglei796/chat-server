package data

import (
	"fmt"

	"github.com/google/wire"
	"gorm.io/gorm"

	"chat_server/internal/infra/config"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/snowflake"
)

var ProviderSet = wire.NewSet(
	NewData,
	NewMessageStore,
	NewSessionStore,
	NewIdempotencyStore,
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
	db, err := database.Open(&conf.MysqlConfig, "chat_message")
	if err != nil {
		return nil, nil, err
	}
	closeDB := func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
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
	if db == nil {
		return fmt.Errorf("nil gorm db")
	}
	migrator := db.Migrator()
	if migrator.HasTable(&MessagePO{}) {
		for _, idx := range []string{"idx_session_seq", "uk_session_seq"} {
			if migrator.HasIndex(&MessagePO{}, idx) {
				_ = migrator.DropIndex(&MessagePO{}, idx)
			}
		}
	}
	return database.AutoMigrate(db, &MessagePO{}, &SessionPO{}, &SessionSeqPO{}, &idempotency.Record{}, &snowflake.WorkerNode{})
}

func NewIdempotencyStore(d *Data) idempotency.Store {
	if d == nil || d.db == nil {
		return nil
	}
	return idempotency.NewGormStore(d.db)
}
