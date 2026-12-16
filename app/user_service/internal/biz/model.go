package biz

import (
	"database/sql"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type UserInfo struct {
	Uuid string `json:"uuid"`

	CreatedAt time.Time `json:"created_at"`

	Nickname string `json:"nickname"`

	Telephone string `json:"telephone"`

	Email string `json:"email"`

	Avatar string `json:"avatar"`

	Gender int8 `json:"gender"`

	Signature string `json:"signature"`

	Password string `json:"password"`

	Birthday string `json:"birthday"`

	LastOnlineAt sql.NullTime `json:"last_online_at"`

	LastOfflineAt sql.NullTime `json:"last_offline_at"`

	IsAdmin int8 `json:"is_admin"`

	Status int8 `json:"status"`

	Version int32 `json:"version"`

	RawPassword string `json:"-"`
}

type UserToken struct {
	UserUuid         string
	AccessToken      string
	RefreshTokenID   string
	AccessExpiresAt  time.Time
	RefreshExpiresAt time.Time
}

func (u *UserInfo) SetPassword(plaintext string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(plaintext), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	u.Password = string(hash)
	u.RawPassword = ""
	return nil
}

func (u *UserInfo) CheckPassword(plaintext string) bool {
	err := bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(plaintext))
	return err == nil
}

type LoginRequest struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required"`
}

type RefreshTokenRequest struct {
	RefreshToken string `json:"refresh_token" binding:"required"`
}

type RegisterRequest struct {
	Username    string `json:"username" binding:"required"`
	Password    string `json:"password" binding:"required"`
	ClientToken string `json:"client_token"`
}

type GetUserInfoRequest struct {
	Uuid string `json:"uuid" form:"uuid" binding:"required"`
}

type UpdateUserInfoRequest struct {
	Uuid      string  `json:"uuid"`
	Email     *string `json:"email"`
	Nickname  *string `json:"nickname"`
	Birthday  *string `json:"birthday"`
	Signature *string `json:"signature"`
	Avatar    *string `json:"avatar"`
	Version   *int32  `json:"version"`
}

type LoginRespond struct {
	Uuid         string `json:"uuid"`
	Telephone    string `json:"telephone"`
	Nickname     string `json:"nickname"`
	Email        string `json:"email"`
	Avatar       string `json:"avatar"`
	Gender       int8   `json:"gender"`
	Birthday     string `json:"birthday"`
	Signature    string `json:"signature"`
	IsAdmin      int8   `json:"is_admin"`
	Status       int8   `json:"status"`
	CreatedAt    string `json:"created_at"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

type RegisterRespond struct {
	Uuid      string `json:"uuid"`
	Telephone string `json:"telephone"`
	Nickname  string `json:"nickname"`
	Email     string `json:"email"`
	Avatar    string `json:"avatar"`
	Gender    int8   `json:"gender"`
	Birthday  string `json:"birthday"`
	Signature string `json:"signature"`
	CreatedAt string `json:"created_at"`
	IsAdmin   int8   `json:"is_admin"`
	Status    int8   `json:"status"`
	Version   int32  `json:"version"`
}

type GetUserInfoRespond struct {
	Uuid      string `json:"uuid"`
	Telephone string `json:"telephone"`
	Nickname  string `json:"nickname"`
	Avatar    string `json:"avatar"`
	Birthday  string `json:"birthday"`
	Email     string `json:"email"`
	Gender    int8   `json:"gender"`
	Signature string `json:"signature"`
	CreatedAt string `json:"created_at"`
	IsAdmin   int8   `json:"is_admin"`
	Status    int8   `json:"status"`
	Version   int32  `json:"version"`
}

type PublicUserInfoRespond struct {
	Uuid      string `json:"uuid"`
	Nickname  string `json:"nickname"`
	Avatar    string `json:"avatar"`
	Gender    int8   `json:"gender"`
	Birthday  string `json:"birthday"`
	Signature string `json:"signature"`
}
