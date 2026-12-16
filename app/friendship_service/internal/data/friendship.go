package data

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"chat_server/app/friendship_service/internal/biz"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
)

type FriendshipPO struct {
	UserId string `gorm:"column:user_id;primaryKey;type:char(20);not null;comment:用户唯一id" json:"user_id"`

	FriendId string `gorm:"column:friend_id;primaryKey;type:char(20);not null;comment:好友ID" json:"friend_id"`

	Status int8 `gorm:"column:status;not null;comment:好友状态，0.正常，1.拉黑，2.被拉黑"`

	Remark string `gorm:"column:remark;type:varchar(50);default:'';comment:好友备注"`

	Version int64 `gorm:"column:version;default:1;not null;comment:乐观锁版本号"`
}

func (FriendshipPO) TableName() string {
	return "user_friendship"
}

func toFriendshipDO(po *FriendshipPO) *biz.Friendship {
	if po == nil {
		return nil
	}
	return &biz.Friendship{
		UserId:   po.UserId,
		FriendId: po.FriendId,
		Status:   po.Status,
		Remark:   po.Remark,
		Version:  po.Version,
	}
}

func toFriendshipPO(do *biz.Friendship) *FriendshipPO {
	if do == nil {
		return nil
	}
	return &FriendshipPO{
		UserId:   do.UserId,
		FriendId: do.FriendId,
		Status:   do.Status,
		Remark:   do.Remark,
		Version:  do.Version,
	}
}

type friendshipRepo struct {
	data *Data
}

func NewStore(d *Data) biz.Store {
	return &friendshipRepo{data: d}
}

func (r *friendshipRepo) db(ctx context.Context) *gorm.DB {
	var base *gorm.DB
	if r.data != nil {
		base = r.data.db
	}
	return database.GetDB(ctx, base)
}

func (r *friendshipRepo) FindByUserIdAndFriendId(ctx context.Context, userId, friendId string) (*biz.Friendship, error) {
	var po FriendshipPO
	if err := r.db(ctx).Where("user_id = ? AND friend_id = ?", userId, friendId).First(&po).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询好友关系 user_id=%s friend_id=%s", userId, friendId)
	}
	return toFriendshipDO(&po), nil
}

func (r *friendshipRepo) IsFriend(ctx context.Context, userId1, userId2 string) (bool, error) {
	var count int64
	if err := r.db(ctx).Model(&FriendshipPO{}).
		Where("((user_id = ? AND friend_id = ?) OR (user_id = ? AND friend_id = ?)) AND status = ?",
			userId1, userId2, userId2, userId1, 0).
		Count(&count).Error; err != nil {
		return false, dberr.WrapDBError(err, "查询好友关系")
	}
	return count == 2, nil
}

func (r *friendshipRepo) FindFriendsByUserId(ctx context.Context, userId string, page, pageSize int) ([]biz.Friendship, int64, error) {
	var poList []FriendshipPO
	var total int64

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	query := r.db(ctx).Model(&FriendshipPO{}).
		Where("user_id = ?", userId)

	if err := query.Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "查询好友总数 user_id=%s", userId)
	}

	offset := (page - 1) * pageSize
	if err := query.Offset(offset).Limit(pageSize).Find(&poList).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "查询好友列表 user_id=%s", userId)
	}

	list := make([]biz.Friendship, 0, len(poList))
	for i := range poList {
		list = append(list, *toFriendshipDO(&poList[i]))
	}
	return list, total, nil
}

func (r *friendshipRepo) CreateFriendship(ctx context.Context, fs *biz.Friendship) error {
	if err := r.db(ctx).Create(toFriendshipPO(fs)).Error; err != nil {
		return wrapWriteErr(err, "创建好友关系")
	}
	return nil
}

func (r *friendshipRepo) UpsertFriendship(ctx context.Context, fs *biz.Friendship) error {
	err := r.db(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}, {Name: "friend_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"status":  fs.Status,
			"version": gorm.Expr("version + 1"),
		}),
	}).Create(toFriendshipPO(fs)).Error
	if err != nil {
		return wrapWriteErr(err, "更新或创建好友关系")
	}
	return nil
}

func (r *friendshipRepo) UpdateStatus(ctx context.Context, userId, friendId string, status int8) error {
	if err := r.db(ctx).Model(&FriendshipPO{}).
		Where("user_id = ? AND friend_id = ?", userId, friendId).
		Update("status", status).Error; err != nil {
		return dberr.WrapDBErrorf(err, "更新好友状态 user_id=%s friend_id=%s", userId, friendId)
	}
	return nil
}

func (r *friendshipRepo) UpdateStatusWithExpected(ctx context.Context, userId, friendId string, expectedStatus, targetStatus int8, expectedVersion int64) (bool, error) {
	updates := map[string]interface{}{
		"status":  targetStatus,
		"version": gorm.Expr("version + 1"),
	}

	query := r.db(ctx).Model(&FriendshipPO{}).
		Where("user_id = ? AND friend_id = ? AND status = ?", userId, friendId, expectedStatus)
	if expectedVersion > 0 {
		query = query.Where("version = ?", expectedVersion)
	}

	result := query.Updates(updates)
	if result.Error != nil {
		return false, dberr.WrapDBErrorf(result.Error, "状态机与版本号更新好友状态 user_id=%s friend_id=%s expected=%d target=%d version=%d", userId, friendId, expectedStatus, targetStatus, expectedVersion)
	}
	return result.RowsAffected > 0, nil
}

func (r *friendshipRepo) SoftDelete(ctx context.Context, userId, friendId string) error {
	if err := r.db(ctx).Where(
		"user_id = ? AND friend_id = ?",
		userId, friendId,
	).Delete(&FriendshipPO{}).Error; err != nil {
		return dberr.WrapDBErrorf(err, "删除单向好友关系 user_id=%s friend_id=%s", userId, friendId)
	}
	return nil
}

func (r *friendshipRepo) SoftDeleteByUsers(ctx context.Context, userUuids []string) error {
	if len(userUuids) == 0 {
		return nil
	}
	if err := r.db(ctx).Where("user_id IN ? OR friend_id IN ?", userUuids, userUuids).Delete(&FriendshipPO{}).Error; err != nil {
		return dberr.WrapDBError(err, "批量删除好友关系")
	}
	return nil
}

func (r *friendshipRepo) UpdateRemark(ctx context.Context, userId, friendId, remark string) error {
	if err := r.db(ctx).Model(&FriendshipPO{}).
		Where("user_id = ? AND friend_id = ?", userId, friendId).
		Update("remark", remark).Error; err != nil {
		return dberr.WrapDBErrorf(err, "更新好友备注 user_id=%s friend_id=%s", userId, friendId)
	}
	return nil
}
