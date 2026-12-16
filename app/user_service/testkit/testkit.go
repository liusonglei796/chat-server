package testkit

import (
	"gorm.io/gorm"

	"chat_server/app/user_service/internal/biz"
	"chat_server/app/user_service/internal/data"
	"chat_server/internal/infra/idempotency"
)

type (
	Data                  = data.Data
	Transaction           = biz.Transaction
	Store                 = biz.Store
	TokenStore            = biz.TokenStore
	UserUsecase           = biz.UserUsecase
	AuthUsecase           = biz.AuthUsecase
	UserInfo              = biz.UserInfo
	UserToken             = biz.UserToken
	UserInfoPO            = data.UserInfoPO
	UserTokenPO           = data.UserTokenPO
	RegisterRequest       = biz.RegisterRequest
	UpdateUserInfoRequest = biz.UpdateUserInfoRequest
)

type Harness struct {
	Data        *Data
	Store       Store
	TokenStore  TokenStore
	Usecase     *UserUsecase
	AuthUsecase *AuthUsecase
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

func NewIdempotencyStore(d *Data) idempotency.Store {
	return data.NewIdempotencyStore(d)
}

func NewStore(d *Data) Store {
	return data.NewStore(d)
}

func NewTokenStore(d *Data) TokenStore {
	return data.NewTokenStore(d)
}

func NewUserUsecase(tx Transaction, store Store, tokenStore TokenStore, idempStore idempotency.Store) *UserUsecase {
	return biz.NewUserUsecase(tx, store, tokenStore, idempStore)
}

func NewAuthUsecase(tokenStore TokenStore, store Store) *AuthUsecase {
	return biz.NewAuthUsecase(tokenStore, store)
}

func NewHarness(db *gorm.DB) *Harness {
	d := NewDataFromDB(db)
	store := NewStore(d)
	tokenStore := NewTokenStore(d)
	uc := NewUserUsecase(NewTransaction(d), store, tokenStore, NewIdempotencyStore(d))
	authUC := NewAuthUsecase(tokenStore, store)
	return &Harness{
		Data:        d,
		Store:       store,
		TokenStore:  tokenStore,
		Usecase:     uc,
		AuthUsecase: authUC,
	}
}
