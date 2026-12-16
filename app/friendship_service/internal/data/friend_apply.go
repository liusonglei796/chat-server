package data

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"

	"chat_server/app/friendship_service/internal/biz"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
	"chat_server/pkg/applysm"
	"chat_server/pkg/enum/apply/apply_status"
)

type FriendApplyPO struct {
	Uuid string `gorm:"column:uuid;primaryKey;type:char(20);not null;comment:申请id" json:"uuid"`

	ApplicantId string `gorm:"column:applicant_id;index;uniqueIndex:idx_applicant_friend;type:char(20);not null;comment:申请人ID"`

	FriendId string `gorm:"column:friend_id;index;uniqueIndex:idx_applicant_friend;type:char(20);not null;comment:目标好友ID"`

	Status int8 `gorm:"column:status;not null;comment:申请状态，0.申请中，1.通过，2.拒绝，3.拉黑"`

	Message string `gorm:"column:message;type:varchar(100);comment:申请信息"`

	LastApplyAt time.Time `gorm:"column:last_apply_at;type:datetime;not null;comment:最后申请时间"`

	Version int32 `gorm:"column:version;default:1;not null;comment:乐观锁版本号"`
}

func (FriendApplyPO) TableName() string {
	return "friend_apply"
}

func toFriendApplyDO(po *FriendApplyPO) *biz.FriendApply {
	if po == nil {
		return nil
	}
	return &biz.FriendApply{
		Uuid:        po.Uuid,
		ApplicantId: po.ApplicantId,
		FriendId:    po.FriendId,
		Status:      po.Status,
		Message:     po.Message,
		LastApplyAt: po.LastApplyAt,
		Version:     po.Version,
	}
}

func toFriendApplyPO(do *biz.FriendApply) *FriendApplyPO {
	if do == nil {
		return nil
	}
	return &FriendApplyPO{
		Uuid:        do.Uuid,
		ApplicantId: do.ApplicantId,
		FriendId:    do.FriendId,
		Status:      do.Status,
		Message:     do.Message,
		LastApplyAt: do.LastApplyAt,
		Version:     do.Version,
	}
}

type friendApplyStoreImpl struct {
	data *Data
}

func NewFriendApplyStore(d *Data) biz.FriendApplyStore {
	return &friendApplyStoreImpl{data: d}
}

func (r *friendApplyStoreImpl) db(ctx context.Context) *gorm.DB {
	var base *gorm.DB
	if r.data != nil {
		base = r.data.db
	}
	return database.GetDB(ctx, base)
}

func (r *friendApplyStoreImpl) FindByApplicantIdAndFriendId(ctx context.Context, applicantId, friendId string) (*biz.FriendApply, error) {
	var po FriendApplyPO
	if err := r.db(ctx).Where("applicant_id = ? AND friend_id = ?", applicantId, friendId).First(&po).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询好友申请 applicant_id=%s friend_id=%s", applicantId, friendId)
	}
	return toFriendApplyDO(&po), nil
}

func (r *friendApplyStoreImpl) FindByFriendIdPendingPaged(ctx context.Context, friendId string, page, pageSize int) ([]biz.FriendApply, int64, error) {
	var pos []FriendApplyPO
	var total int64

	page, pageSize = applysm.NormalizePagination(page, pageSize)

	query := r.db(ctx).Model(&FriendApplyPO{}).Where("friend_id = ? AND status = ?", friendId, apply_status.PENDING)
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "统计待处理好友申请数量 friend_id=%s", friendId)
	}

	offset := (page - 1) * pageSize
	if err := query.Order("last_apply_at DESC").Offset(offset).Limit(pageSize).Find(&pos).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "分页查询待处理好友申请 friend_id=%s", friendId)
	}
	applies := make([]biz.FriendApply, 0, len(pos))
	for i := range pos {
		applies = append(applies, *toFriendApplyDO(&pos[i]))
	}
	return applies, total, nil
}

func (r *friendApplyStoreImpl) CreateApply(ctx context.Context, apply *biz.FriendApply) error {
	po := toFriendApplyPO(apply)
	if err := r.db(ctx).Create(po).Error; err != nil {
		return wrapWriteErr(err, fmt.Sprintf("创建好友申请 applicant_id=%s friend_id=%s", apply.ApplicantId, apply.FriendId))
	}
	*apply = *toFriendApplyDO(po)
	return nil
}

func (r *friendApplyStoreImpl) Update(ctx context.Context, apply *biz.FriendApply) error {
	if err := r.db(ctx).Model(&FriendApplyPO{}).
		Where("applicant_id = ? AND friend_id = ?", apply.ApplicantId, apply.FriendId).
		Updates(map[string]interface{}{
			"uuid":          apply.Uuid,
			"last_apply_at": apply.LastApplyAt,
			"status":        apply.Status,
			"message":       apply.Message,
			"version":       apply.Version,
		}).Error; err != nil {
		return dberr.WrapDBErrorf(err, "更新好友申请 applicant_id=%s friend_id=%s", apply.ApplicantId, apply.FriendId)
	}
	return nil
}

func (r *friendApplyStoreImpl) UpdateWithVersion(ctx context.Context, apply *biz.FriendApply, expectedVersion int32) (bool, error) {
	res := r.db(ctx).Model(&FriendApplyPO{}).
		Where("applicant_id = ? AND friend_id = ? AND version = ?", apply.ApplicantId, apply.FriendId, expectedVersion).
		Updates(map[string]interface{}{
			"uuid":          apply.Uuid,
			"last_apply_at": apply.LastApplyAt,
			"status":        apply.Status,
			"message":       apply.Message,
			"version":       expectedVersion + 1,
		})
	if res.Error != nil {
		return false, dberr.WrapDBErrorf(res.Error, "CAS 更新好友申请 applicant_id=%s friend_id=%s", apply.ApplicantId, apply.FriendId)
	}
	return res.RowsAffected > 0, nil
}

func (r *friendApplyStoreImpl) UpdateStatusIfPending(ctx context.Context, uuid string, toStatus int8, expectedVersion int32) (bool, error) {
	res := r.db(ctx).Model(&FriendApplyPO{}).
		Where("uuid = ? AND status = ? AND version = ?", uuid, apply_status.PENDING, expectedVersion).
		Updates(map[string]interface{}{
			"status":  toStatus,
			"version": expectedVersion + 1,
		})
	if res.Error != nil {
		return false, dberr.WrapDBErrorf(res.Error, "CAS 更新好友申请状态 uuid=%s", uuid)
	}
	return res.RowsAffected > 0, nil
}

func (r *friendApplyStoreImpl) SoftDelete(ctx context.Context, applicantId, friendId string) error {
	if err := r.db(ctx).Where("applicant_id = ? AND friend_id = ?", applicantId, friendId).Delete(&FriendApplyPO{}).Error; err != nil {
		return dberr.WrapDBErrorf(err, "删除好友申请 applicant_id=%s friend_id=%s", applicantId, friendId)
	}
	return nil
}

func (r *friendApplyStoreImpl) SoftDeleteByUsers(ctx context.Context, userUuids []string) error {
	if len(userUuids) == 0 {
		return nil
	}
	if err := r.db(ctx).Where("applicant_id IN ? OR friend_id IN ?", userUuids, userUuids).Delete(&FriendApplyPO{}).Error; err != nil {
		return dberr.WrapDBErrorf(err, "批量删除好友申请 user_count=%d", len(userUuids))
	}
	return nil
}
