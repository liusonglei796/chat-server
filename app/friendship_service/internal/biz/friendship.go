package biz

import (
	"context"
	"encoding/json"
	"errors"

	"chat_server/internal/infra/connroute"
	"chat_server/internal/infra/idempotency"
	"chat_server/pkg/enum/friendship/friendship_status"
	"chat_server/pkg/event"
)

type Store interface {
	FindByUserIdAndFriendId(ctx context.Context, userId, friendId string) (*Friendship, error)
	IsFriend(ctx context.Context, userId1, userId2 string) (bool, error)
	FindFriendsByUserId(ctx context.Context, userId string, page, pageSize int) ([]Friendship, int64, error)
	CreateFriendship(ctx context.Context, fs *Friendship) error
	UpsertFriendship(ctx context.Context, fs *Friendship) error
	UpdateStatus(ctx context.Context, userId, friendId string, status int8) error
	UpdateStatusWithExpected(ctx context.Context, userId, friendId string, expectedStatus, targetStatus int8, expectedVersion int64) (bool, error)
	SoftDelete(ctx context.Context, userId, friendId string) error
	SoftDeleteByUsers(ctx context.Context, userUuids []string) error
	UpdateRemark(ctx context.Context, userId, friendId, remark string) error
}

type FriendApplyStore interface {
	FindByApplicantIdAndFriendId(ctx context.Context, applicantId, friendId string) (*FriendApply, error)
	FindByFriendIdPendingPaged(ctx context.Context, friendId string, page, pageSize int) ([]FriendApply, int64, error)
	CreateApply(ctx context.Context, apply *FriendApply) error
	Update(ctx context.Context, apply *FriendApply) error
	UpdateWithVersion(ctx context.Context, apply *FriendApply, expectedVersion int32) (bool, error)
	UpdateStatusIfPending(ctx context.Context, uuid string, toStatus int8, expectedVersion int32) (bool, error)
	SoftDelete(ctx context.Context, applicantId, friendId string) error
	SoftDeleteByUsers(ctx context.Context, userUuids []string) error
}

type FriendshipUsecase struct {
	tx         Transaction
	recorder   EventRecorder
	store      Store
	applyStore FriendApplyStore
	connRouter *connroute.Router
	idempStore idempotency.Store
}

func NewFriendshipUsecase(
	tx Transaction,
	recorder EventRecorder,
	store Store,
	applyStore FriendApplyStore,
	routeStore connroute.Store,
	idempStore idempotency.Store,
) *FriendshipUsecase {
	return &FriendshipUsecase{
		tx:         tx,
		recorder:   recorder,
		store:      store,
		applyStore: applyStore,
		connRouter: connroute.New(routeStore),
		idempStore: idempStore,
	}
}

func (uc *FriendshipUsecase) recordOutboxEvent(ctx context.Context, aggregateId, eventType string, payload []byte) error {
	if uc.recorder == nil {
		return nil
	}
	return uc.recorder.Record(ctx, aggregateId, eventType, payload)
}

func (uc *FriendshipUsecase) recordFriendDeletedEvent(ctx context.Context, userId, friendId string) error {
	payload, _ := json.Marshal(event.FriendDeletedEvent{
		UserId:   userId,
		FriendId: friendId,
	})
	return uc.recordOutboxEvent(ctx, userId, event.EventFriendDeleted, payload)
}

func (uc *FriendshipUsecase) recordFriendBlockedEvent(ctx context.Context, userId, friendId string) error {
	payload, _ := json.Marshal(event.FriendBlockedEvent{
		UserId:   userId,
		FriendId: friendId,
	})
	return uc.recordOutboxEvent(ctx, userId, event.EventFriendBlocked, payload)
}

func upsertBidirectionalFriendship(txCtx context.Context, store Store, userId, friendId string) error {
	u1, u2 := userId, friendId
	if u1 > u2 {
		u1, u2 = u2, u1
	}

	firstFriendship := Friendship{
		UserId:   u1,
		FriendId: u2,
		Status:   friendship_status.NORMAL,
		Version:  1,
	}
	if err := store.UpsertFriendship(txCtx, &firstFriendship); err != nil && !errors.Is(err, ErrDuplicateKey) {
		return err
	}

	secondFriendship := Friendship{
		UserId:   u2,
		FriendId: u1,
		Status:   friendship_status.NORMAL,
		Version:  1,
	}
	if err := store.UpsertFriendship(txCtx, &secondFriendship); err != nil && !errors.Is(err, ErrDuplicateKey) {
		return err
	}
	return nil
}

func establishBidirectionalFriendship(ctx context.Context, tx Transaction, store Store, userId, friendId string) error {
	return inTx(ctx, tx, func(txCtx context.Context) error {
		return upsertBidirectionalFriendship(txCtx, store, userId, friendId)
	})
}
