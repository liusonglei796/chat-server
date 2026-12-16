package biz

import (
	"context"
	"errors"

	"github.com/google/wire"

	"chat_server/internal/infra/idempotency"
)

var ErrDuplicateKey = errors.New("duplicate key")

type Transaction interface {
	InTx(ctx context.Context, fn func(ctx context.Context) error) error
}

type Store interface {
	FindByUuid(ctx context.Context, uuid string) (*UserInfo, error)
	FindByTelephone(ctx context.Context, telephone string) (*UserInfo, error)
	FindByNickname(ctx context.Context, nickname string) (*UserInfo, error)
	FindByUuids(ctx context.Context, uuids []string) ([]UserInfo, error)
	CreateUser(ctx context.Context, user *UserInfo) error
	UpdateUserInfo(ctx context.Context, user *UserInfo) error
	UpdateUserInfoWithVersion(ctx context.Context, user *UserInfo, expectedVersion int32) (bool, error)
	UpdateUserStatusByUuids(ctx context.Context, uuids []string, status int8) error
	UpdateUserIsAdminByUuids(ctx context.Context, uuids []string, isAdmin int8) error
	SoftDeleteUserByUuids(ctx context.Context, uuids []string) error
	FindAllPaged(ctx context.Context, page, pageSize int, keyword string, status *int8) ([]UserInfo, int64, error)
}

type TokenStore interface {
	Upsert(ctx context.Context, token *UserToken) error
	FindByUserUuid(ctx context.Context, userUuid string) (*UserToken, error)
	DeleteByUserUuid(ctx context.Context, userUuid string) error
	DeleteByUserUuidAndTokenID(ctx context.Context, userUuid, tokenID string) error
}

var ProviderSet = wire.NewSet(NewUserUsecase, NewAuthUsecase)

type UserUsecase struct {
	tx         Transaction
	store      Store
	tokenStore TokenStore
	idempStore idempotency.Store
}

func NewUserUsecase(tx Transaction, store Store, tokenStore TokenStore, idempStore idempotency.Store) *UserUsecase {
	return &UserUsecase{
		tx:         tx,
		store:      store,
		tokenStore: tokenStore,
		idempStore: idempStore,
	}
}
