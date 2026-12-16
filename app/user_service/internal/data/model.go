package data

import (
	"database/sql"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"chat_server/app/user_service/internal/biz"
)

type UserInfoPO struct {
	Uuid string `gorm:"column:uuid;primaryKey;type:char(20);not null;comment:用户唯一id" json:"uuid"`

	CreatedAt time.Time `gorm:"column:created_at;not null" json:"created_at"`

	Nickname string `gorm:"column:nickname;uniqueIndex;type:varchar(20);not null;comment:昵称"`

	Telephone string `gorm:"column:telephone;index;not null;type:char(11);comment:电话"`

	Email string `gorm:"column:email;type:char(30);comment:邮箱"`

	Avatar string `gorm:"column:avatar;type:char(255);default:https://cube.elemecdn.com/0/88/03b0d39583f48206768a7534e55bcpng.png;not null;comment:头像"`

	Gender int8 `gorm:"column:gender;comment:性别，0.男，1.女"`

	Signature string `gorm:"column:signature;type:varchar(100);comment:个性签名"`

	Password string `gorm:"column:password;type:varchar(100);not null;comment:密码"`

	Birthday string `gorm:"column:birthday;type:char(8);comment:生日"`

	LastOnlineAt sql.NullTime `gorm:"column:last_online_at;type:datetime;comment:上次登录时间"`

	LastOfflineAt sql.NullTime `gorm:"column:last_offline_at;type:datetime;comment:最近离线时间"`

	IsAdmin int8 `gorm:"column:is_admin;not null;comment:是否是管理员，0.不是，1.是"`

	Status int8 `gorm:"column:status;index;not null;comment:状态，0.正常，1.禁用"`

	Version int32 `gorm:"column:version;default:1;not null;comment:乐观锁版本号"`

	RawPassword string `gorm:"-" json:"-"`
}

func (UserInfoPO) TableName() string {
	return "user_info"
}

func (u *UserInfoPO) BeforeSave(tx *gorm.DB) (err error) {
	if u.RawPassword != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(u.RawPassword), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		u.Password = string(hash)
		u.RawPassword = ""
	}
	return nil
}

func userToPO(u *biz.UserInfo) *UserInfoPO {
	if u == nil {
		return nil
	}
	return &UserInfoPO{
		Uuid:          u.Uuid,
		CreatedAt:     u.CreatedAt,
		Nickname:      u.Nickname,
		Telephone:     u.Telephone,
		Email:         u.Email,
		Avatar:        u.Avatar,
		Gender:        u.Gender,
		Signature:     u.Signature,
		Password:      u.Password,
		Birthday:      u.Birthday,
		LastOnlineAt:  u.LastOnlineAt,
		LastOfflineAt: u.LastOfflineAt,
		IsAdmin:       u.IsAdmin,
		Status:        u.Status,
		Version:       u.Version,
		RawPassword:   u.RawPassword,
	}
}

func userFromPO(po *UserInfoPO) *biz.UserInfo {
	if po == nil {
		return nil
	}
	return &biz.UserInfo{
		Uuid:          po.Uuid,
		CreatedAt:     po.CreatedAt,
		Nickname:      po.Nickname,
		Telephone:     po.Telephone,
		Email:         po.Email,
		Avatar:        po.Avatar,
		Gender:        po.Gender,
		Signature:     po.Signature,
		Password:      po.Password,
		Birthday:      po.Birthday,
		LastOnlineAt:  po.LastOnlineAt,
		LastOfflineAt: po.LastOfflineAt,
		IsAdmin:       po.IsAdmin,
		Status:        po.Status,
		Version:       po.Version,
		RawPassword:   po.RawPassword,
	}
}

type UserTokenPO struct {
	UserUuid         string    `gorm:"column:user_uuid;primaryKey;type:char(20);not null;comment:用户唯一id"`
	AccessToken      string    `gorm:"column:access_token;type:varchar(1024);not null;comment:当前有效SSO Access Token"`
	RefreshTokenID   string    `gorm:"column:refresh_token_id;type:varchar(128);not null;comment:当前有效Refresh Token ID"`
	AccessExpiresAt  time.Time `gorm:"column:access_expires_at;type:datetime;not null;comment:Access Token过期时间"`
	RefreshExpiresAt time.Time `gorm:"column:refresh_expires_at;type:datetime;not null;index:idx_refresh_expires_at;comment:Refresh Token过期时间"`
	UpdatedAt        time.Time `gorm:"column:updated_at;not null;autoUpdateTime"`
}

func (UserTokenPO) TableName() string {
	return "user_token"
}

func userTokenToPO(t *biz.UserToken) *UserTokenPO {
	if t == nil {
		return nil
	}
	return &UserTokenPO{
		UserUuid:         t.UserUuid,
		AccessToken:      t.AccessToken,
		RefreshTokenID:   t.RefreshTokenID,
		AccessExpiresAt:  t.AccessExpiresAt,
		RefreshExpiresAt: t.RefreshExpiresAt,
	}
}

func userTokenFromPO(po *UserTokenPO) *biz.UserToken {
	if po == nil {
		return nil
	}
	return &biz.UserToken{
		UserUuid:         po.UserUuid,
		AccessToken:      po.AccessToken,
		RefreshTokenID:   po.RefreshTokenID,
		AccessExpiresAt:  po.AccessExpiresAt,
		RefreshExpiresAt: po.RefreshExpiresAt,
	}
}
