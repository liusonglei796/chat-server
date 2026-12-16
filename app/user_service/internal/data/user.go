package data

import (
	"context"
	"fmt"

	"gorm.io/gorm"

	"chat_server/app/user_service/internal/biz"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
)

type storeImpl struct {
	d *Data
}

func NewStore(d *Data) biz.Store {
	return &storeImpl{d: d}
}

func (r *storeImpl) db() *gorm.DB {
	if r.d == nil {
		return nil
	}
	return r.d.db
}

func (r *storeImpl) FindByUuid(ctx context.Context, uuid string) (*biz.UserInfo, error) {
	var po UserInfoPO
	if err := database.GetDB(ctx, r.db()).First(&po, "uuid = ?", uuid).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询用户 uuid=%s", uuid)
	}
	return userFromPO(&po), nil
}

func (r *storeImpl) FindByTelephone(ctx context.Context, telephone string) (*biz.UserInfo, error) {
	var po UserInfoPO
	if err := database.GetDB(ctx, r.db()).First(&po, "telephone = ?", telephone).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询用户 telephone=%s", telephone)
	}
	return userFromPO(&po), nil
}

func (r *storeImpl) FindByNickname(ctx context.Context, nickname string) (*biz.UserInfo, error) {
	var po UserInfoPO
	if err := database.GetDB(ctx, r.db()).First(&po, "nickname = ?", nickname).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询用户 nickname=%s", nickname)
	}
	return userFromPO(&po), nil
}

func (r *storeImpl) FindByUuids(ctx context.Context, uuids []string) ([]biz.UserInfo, error) {
	var pos []UserInfoPO
	if err := database.GetDB(ctx, r.db()).Where("uuid IN ?", uuids).Find(&pos).Error; err != nil {
		return nil, dberr.WrapDBError(err, "批量查询用户")
	}
	users := make([]biz.UserInfo, 0, len(pos))
	for i := range pos {
		users = append(users, *userFromPO(&pos[i]))
	}
	return users, nil
}

func (r *storeImpl) CreateUser(ctx context.Context, user *biz.UserInfo) error {
	po := userToPO(user)
	if err := database.GetDB(ctx, r.db()).Create(po).Error; err != nil {
		wrapped := dberr.WrapDBError(err, "创建用户")
		if dberr.IsDuplicateKey(err) || dberr.IsDuplicateKey(wrapped) {
			return fmt.Errorf("%w: %w", biz.ErrDuplicateKey, wrapped)
		}
		return wrapped
	}
	*user = *userFromPO(po)
	return nil
}

func (r *storeImpl) UpdateUserInfo(ctx context.Context, user *biz.UserInfo) error {
	po := userToPO(user)
	if err := database.GetDB(ctx, r.db()).Save(po).Error; err != nil {
		return dberr.WrapDBError(err, "更新用户信息")
	}
	*user = *userFromPO(po)
	return nil
}

func (r *storeImpl) UpdateUserInfoWithVersion(ctx context.Context, user *biz.UserInfo, expectedVersion int32) (bool, error) {
	updates := map[string]interface{}{
		"email":     user.Email,
		"nickname":  user.Nickname,
		"birthday":  user.Birthday,
		"signature": user.Signature,
		"avatar":    user.Avatar,
		"gender":    user.Gender,
		"version":   gorm.Expr("version + 1"),
	}
	result := database.GetDB(ctx, r.db()).Model(&UserInfoPO{}).
		Where("uuid = ? AND version = ?", user.Uuid, expectedVersion).
		Updates(updates)
	if result.Error != nil {
		return false, dberr.WrapDBError(result.Error, "乐观锁更新用户信息")
	}
	return result.RowsAffected > 0, nil
}

func (r *storeImpl) UpdateUserStatusByUuids(ctx context.Context, uuids []string, status int8) error {
	if len(uuids) == 0 {
		return nil
	}
	if err := database.GetDB(ctx, r.db()).Model(&UserInfoPO{}).Where("uuid IN ?", uuids).Update("status", status).Error; err != nil {
		return dberr.WrapDBError(err, "批量更新用户状态")
	}
	return nil
}

func (r *storeImpl) UpdateUserIsAdminByUuids(ctx context.Context, uuids []string, isAdmin int8) error {
	if len(uuids) == 0 {
		return nil
	}
	if err := database.GetDB(ctx, r.db()).Model(&UserInfoPO{}).Where("uuid IN ?", uuids).Update("is_admin", isAdmin).Error; err != nil {
		return dberr.WrapDBError(err, "批量更新用户管理员状态")
	}
	return nil
}

func (r *storeImpl) SoftDeleteUserByUuids(ctx context.Context, uuids []string) error {
	if len(uuids) == 0 {
		return nil
	}
	if err := database.GetDB(ctx, r.db()).Where("uuid IN ?", uuids).Delete(&UserInfoPO{}).Error; err != nil {
		return dberr.WrapDBError(err, "批量删除用户")
	}
	return nil
}

func (r *storeImpl) FindAllPaged(ctx context.Context, page, pageSize int, keyword string, status *int8) ([]biz.UserInfo, int64, error) {
	var pos []UserInfoPO
	var total int64

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	query := database.GetDB(ctx, r.db()).Model(&UserInfoPO{})
	if keyword != "" {
		query = query.Where("nickname LIKE ? OR telephone LIKE ?", "%"+keyword+"%", "%"+keyword+"%")
	}
	if status != nil {
		query = query.Where("status = ?", *status)
	}

	if err := query.Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBError(err, "统计用户数量")
	}

	offset := (page - 1) * pageSize
	if err := query.Offset(offset).Limit(pageSize).Order("created_at DESC").Find(&pos).Error; err != nil {
		return nil, 0, dberr.WrapDBError(err, "分页查询用户")
	}

	users := make([]biz.UserInfo, 0, len(pos))
	for i := range pos {
		users = append(users, *userFromPO(&pos[i]))
	}
	return users, total, nil
}
