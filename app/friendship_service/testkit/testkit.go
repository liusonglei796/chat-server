package testkit

import (
	"gorm.io/gorm"

	"chat_server/app/friendship_service/internal/biz"
	"chat_server/app/friendship_service/internal/data"
	"chat_server/internal/infra/connroute"
	"chat_server/internal/infra/idempotency"
)

type (
	Data               = data.Data
	Transaction        = biz.Transaction
	EventRecorder      = biz.EventRecorder
	Store              = biz.Store
	FriendApplyStore   = biz.FriendApplyStore
	FriendshipUsecase  = biz.FriendshipUsecase
	Friendship         = biz.Friendship
	FriendApply        = biz.FriendApply
	FriendshipPO       = data.FriendshipPO
	FriendApplyPO      = data.FriendApplyPO
	ApplyFriendRequest = biz.ApplyFriendRequest
)

type Harness struct {
	Data       *Data
	Store      Store
	ApplyStore FriendApplyStore
	Usecase    *FriendshipUsecase
}

func AutoMigrate(db *gorm.DB) error {
	return data.AutoMigrate(db)
}

func NewDataFromDB(db *gorm.DB) *Data {
	return data.NewDataFromDB(db)
}

func NewTransaction(d *Data) Transaction {
	return data.NewTransaction(d)
}

func NewEventRecorder(d *Data) EventRecorder {
	return data.NewEventRecorder(d)
}

func NewIdempotencyStore(d *Data) idempotency.Store {
	return data.NewIdempotencyStore(d)
}

func NewStore(d *Data) Store {
	return data.NewStore(d)
}

func NewFriendApplyStore(d *Data) FriendApplyStore {
	return data.NewFriendApplyStore(d)
}

func NewFriendshipUsecase(
	tx Transaction,
	recorder EventRecorder,
	store Store,
	applyStore FriendApplyStore,
	routeStore connroute.Store,
	idempStore idempotency.Store,
) *FriendshipUsecase {
	return biz.NewFriendshipUsecase(tx, recorder, store, applyStore, routeStore, idempStore)
}

func NewHarness(db *gorm.DB, routeStore connroute.Store) *Harness {
	d := NewDataFromDB(db)
	store := NewStore(d)
	applyStore := NewFriendApplyStore(d)
	uc := NewFriendshipUsecase(NewTransaction(d), NewEventRecorder(d), store, applyStore, routeStore, NewIdempotencyStore(d))
	return &Harness{
		Data:       d,
		Store:      store,
		ApplyStore: applyStore,
		Usecase:    uc,
	}
}
