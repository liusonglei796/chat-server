package data

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"chat_server/app/user_service/internal/biz"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
)

type tokenStoreImpl struct {
	d *Data
}

func NewTokenStore(d *Data) biz.TokenStore {
	return &tokenStoreImpl{d: d}
}

func (r *tokenStoreImpl) db() *gorm.DB {
	if r.d == nil {
		return nil
	}
	return r.d.db
}

func (r *tokenStoreImpl) Upsert(ctx context.Context, token *biz.UserToken) error {
	po := userTokenToPO(token)
	if po == nil {
		return nil
	}
	po.UpdatedAt = time.Now()
	err := database.GetDB(ctx, r.db()).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_uuid"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"access_token",
			"refresh_token_id",
			"access_expires_at",
			"refresh_expires_at",
			"updated_at",
		}),
	}).Create(po).Error
	if err != nil {
		return dberr.WrapDBErrorf(err, "写入用户登录态 Token user_uuid=%s", token.UserUuid)
	}
	return nil
}

func (r *tokenStoreImpl) FindByUserUuid(ctx context.Context, userUuid string) (*biz.UserToken, error) {
	var po UserTokenPO
	if err := database.GetDB(ctx, r.db()).First(&po, "user_uuid = ?", userUuid).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询用户登录态 Token user_uuid=%s", userUuid)
	}
	return userTokenFromPO(&po), nil
}

func (r *tokenStoreImpl) DeleteByUserUuid(ctx context.Context, userUuid string) error {
	if err := database.GetDB(ctx, r.db()).Where("user_uuid = ?", userUuid).Delete(&UserTokenPO{}).Error; err != nil {
		return dberr.WrapDBErrorf(err, "删除用户登录态 Token user_uuid=%s", userUuid)
	}
	return nil
}

func (r *tokenStoreImpl) DeleteByUserUuidAndTokenID(ctx context.Context, userUuid, tokenID string) error {
	if err := database.GetDB(ctx, r.db()).Where("user_uuid = ? AND refresh_token_id = ?", userUuid, tokenID).Delete(&UserTokenPO{}).Error; err != nil {
		return dberr.WrapDBErrorf(err, "按会话删除用户登录态 Token user_uuid=%s", userUuid)
	}
	return nil
}
