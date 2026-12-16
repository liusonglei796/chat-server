package testkit

import (
	"gorm.io/gorm"

	"chat_server/app/message_service/internal/biz"
	"chat_server/app/message_service/internal/data"
	"chat_server/internal/infra/connroute"
	"chat_server/internal/infra/idempotency"
)

type (
	Data           = data.Data
	MessageStore   = biz.MessageStore
	SessionStore   = biz.SessionStore
	MessageUsecase = biz.MessageUsecase
	SessionUsecase = biz.SessionUsecase
	Message        = biz.Message
	Session        = biz.Session
	MessagePO      = data.MessagePO
	SessionPO      = data.SessionPO
	SessionSeqPO   = data.SessionSeqPO
)

type Harness struct {
	Data           *Data
	MessageStore   MessageStore
	SessionStore   SessionStore
	MessageUsecase *MessageUsecase
	SessionUsecase *SessionUsecase
}

func AutoMigrate(db *gorm.DB) error {
	return data.AutoMigrate(db)
}

func NewDataFromDB(db *gorm.DB) *Data {
	return data.NewDataFromDB(db)
}

func NewIdempotencyStore(d *Data) idempotency.Store {
	return data.NewIdempotencyStore(d)
}

func NewMessageStore(d *Data) MessageStore {
	return data.NewMessageStore(d)
}

func NewSessionStore(d *Data) SessionStore {
	return data.NewSessionStore(d)
}

func NewMessageUsecase(messageStore MessageStore, sessionStore SessionStore, routeStore connroute.Store, idempStore idempotency.Store) *MessageUsecase {
	return biz.NewMessageUsecase(messageStore, sessionStore, routeStore, idempStore)
}

func NewSessionUsecase(sessionStore SessionStore, messageStore MessageStore, idempStore idempotency.Store) *SessionUsecase {
	return biz.NewSessionUsecase(sessionStore, messageStore, idempStore)
}

func NewHarness(db *gorm.DB, routeStore connroute.Store) *Harness {
	d := NewDataFromDB(db)
	msgStore := NewMessageStore(d)
	sessStore := NewSessionStore(d)
	idempStore := NewIdempotencyStore(d)
	msgUC := NewMessageUsecase(msgStore, sessStore, routeStore, idempStore)
	sessUC := NewSessionUsecase(sessStore, msgStore, idempStore)
	return &Harness{
		Data:           d,
		MessageStore:   msgStore,
		SessionStore:   sessStore,
		MessageUsecase: msgUC,
		SessionUsecase: sessUC,
	}
}
