package data

import (
	"context"
	"fmt"

	"gorm.io/gorm"

	"chat_server/app/group_service/internal/biz"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
	"chat_server/pkg/applysm"
	"chat_server/pkg/enum/apply/apply_status"
)

type groupApplyStoreImpl struct {
	data *Data
}

func NewGroupApplyStore(d *Data) biz.GroupApplyStore {
	return &groupApplyStoreImpl{data: d}
}

func (r *groupApplyStoreImpl) db(ctx context.Context) *gorm.DB {
	var base *gorm.DB
	if r.data != nil {
		base = r.data.db
	}
	return database.GetDB(ctx, base)
}

func (r *groupApplyStoreImpl) FindByApplicantIdAndGroupId(ctx context.Context, applicantId, groupId string) (*biz.GroupApply, error) {
	var po GroupApplyPO
	if err := r.db(ctx).Where("applicant_id = ? AND group_id = ?", applicantId, groupId).First(&po).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询入群申请 applicant_id=%s group_id=%s", applicantId, groupId)
	}
	return toGroupApplyDO(&po), nil
}

func (r *groupApplyStoreImpl) FindByGroupIdPendingPaged(ctx context.Context, groupId string, page, pageSize int) ([]biz.GroupApply, int64, error) {
	var pos []GroupApplyPO
	var total int64

	page, pageSize = applysm.NormalizePagination(page, pageSize)

	query := r.db(ctx).Model(&GroupApplyPO{}).Where("group_id = ? AND status = ?", groupId, apply_status.PENDING)
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "统计待处理入群申请数量 group_id=%s", groupId)
	}

	offset := (page - 1) * pageSize
	if err := query.Order("last_apply_at DESC").Offset(offset).Limit(pageSize).Find(&pos).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "分页查询待处理入群申请 group_id=%s", groupId)
	}
	applies := make([]biz.GroupApply, 0, len(pos))
	for i := range pos {
		applies = append(applies, *toGroupApplyDO(&pos[i]))
	}
	return applies, total, nil
}

func (r *groupApplyStoreImpl) CreateApply(ctx context.Context, apply *biz.GroupApply) error {
	po := toGroupApplyPO(apply)
	if err := r.db(ctx).Create(po).Error; err != nil {
		return wrapWriteErr(err, fmt.Sprintf("创建入群申请 applicant_id=%s group_id=%s", apply.ApplicantId, apply.GroupId))
	}
	*apply = *toGroupApplyDO(po)
	return nil
}

func (r *groupApplyStoreImpl) Update(ctx context.Context, apply *biz.GroupApply) error {
	if err := r.db(ctx).Model(&GroupApplyPO{}).
		Where("applicant_id = ? AND group_id = ?", apply.ApplicantId, apply.GroupId).
		Updates(map[string]interface{}{
			"uuid":          apply.Uuid,
			"last_apply_at": apply.LastApplyAt,
			"status":        apply.Status,
			"message":       apply.Message,
			"version":       apply.Version,
		}).Error; err != nil {
		return dberr.WrapDBErrorf(err, "更新入群申请 applicant_id=%s group_id=%s", apply.ApplicantId, apply.GroupId)
	}
	return nil
}

func (r *groupApplyStoreImpl) UpdateWithVersion(ctx context.Context, apply *biz.GroupApply, expectedVersion int32) (bool, error) {
	res := r.db(ctx).Model(&GroupApplyPO{}).
		Where("applicant_id = ? AND group_id = ? AND version = ?", apply.ApplicantId, apply.GroupId, expectedVersion).
		Updates(map[string]interface{}{
			"uuid":          apply.Uuid,
			"last_apply_at": apply.LastApplyAt,
			"status":        apply.Status,
			"message":       apply.Message,
			"version":       expectedVersion + 1,
		})
	if res.Error != nil {
		return false, dberr.WrapDBErrorf(res.Error, "CAS 更新入群申请 applicant_id=%s group_id=%s", apply.ApplicantId, apply.GroupId)
	}
	return res.RowsAffected > 0, nil
}

func (r *groupApplyStoreImpl) UpdateStatusIfPending(ctx context.Context, uuid string, toStatus int8, expectedVersion int32) (bool, error) {
	res := r.db(ctx).Model(&GroupApplyPO{}).
		Where("uuid = ? AND status = ? AND version = ?", uuid, apply_status.PENDING, expectedVersion).
		Updates(map[string]interface{}{
			"status":  toStatus,
			"version": expectedVersion + 1,
		})
	if res.Error != nil {
		return false, dberr.WrapDBErrorf(res.Error, "CAS 更新入群申请状态 uuid=%s", uuid)
	}
	return res.RowsAffected > 0, nil
}
