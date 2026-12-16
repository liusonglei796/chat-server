package data

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	grouppb "chat_server/api/gen/group"
	"chat_server/app/group_service/internal/biz"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
	"chat_server/pkg/enum/group/group_status"
)

type groupStoreImpl struct {
	data *Data
}

func NewGroupStore(d *Data) biz.GroupStore {
	return &groupStoreImpl{data: d}
}

func (r *groupStoreImpl) db(ctx context.Context) *gorm.DB {
	var base *gorm.DB
	if r.data != nil {
		base = r.data.db
	}
	return database.GetDB(ctx, base)
}

func (r *groupStoreImpl) FindByUuid(ctx context.Context, uuid string) (*biz.GroupInfo, error) {
	var po GroupInfoPO
	if err := r.db(ctx).First(&po, "uuid = ?", uuid).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询群组 uuid=%s", uuid)
	}
	return toGroupInfoDO(&po), nil
}

func (r *groupStoreImpl) FindByOwnerIdPaged(ctx context.Context, ownerId string, page, pageSize int) ([]biz.GroupInfo, int64, error) {
	var poList []GroupInfoPO
	var total int64

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	if err := r.db(ctx).Model(&GroupInfoPO{}).Where("owner_id = ?", ownerId).Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "统计群组数量 owner_id=%s", ownerId)
	}

	offset := (page - 1) * pageSize
	if err := r.db(ctx).Where("owner_id = ?", ownerId).
		Order("created_at DESC").
		Offset(offset).
		Limit(pageSize).
		Find(&poList).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "分页查询群组 owner_id=%s", ownerId)
	}

	return toGroupInfoSliceDO(poList), total, nil
}

func (r *groupStoreImpl) FindByOwnerIdAndName(ctx context.Context, ownerId, name string) (*biz.GroupInfo, error) {
	var po GroupInfoPO
	if err := r.db(ctx).Where("owner_id = ? AND name = ? AND status = 0", ownerId, name).First(&po).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询群组 owner_id=%s name=%s", ownerId, name)
	}
	return toGroupInfoDO(&po), nil
}

func (r *groupStoreImpl) GetGroupList(ctx context.Context, page, pageSize int) ([]biz.GroupInfo, int64, error) {
	var poList []GroupInfoPO
	var total int64

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	offset := (page - 1) * pageSize

	if err := r.db(ctx).Model(&GroupInfoPO{}).Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBError(err, "查询群组总数")
	}

	if err := r.db(ctx).Model(&GroupInfoPO{}).Offset(offset).Limit(pageSize).Find(&poList).Error; err != nil {
		return nil, 0, dberr.WrapDBError(err, "分页查询群组")
	}

	return toGroupInfoSliceDO(poList), total, nil
}

func (r *groupStoreImpl) FindByUuids(ctx context.Context, uuids []string) ([]biz.GroupInfo, error) {
	var poList []GroupInfoPO
	if err := r.db(ctx).Where("uuid IN ?", uuids).Find(&poList).Error; err != nil {
		return nil, dberr.WrapDBError(err, "批量查询群组")
	}
	return toGroupInfoSliceDO(poList), nil
}

func (r *groupStoreImpl) CreateGroup(ctx context.Context, group *biz.GroupInfo) error {
	po := toGroupInfoPO(group)
	if err := r.db(ctx).Create(po).Error; err != nil {
		return wrapWriteErr(err, "创建群组")
	}
	if group != nil {
		group.CreatedAt = po.CreatedAt
	}
	return nil
}

func (r *groupStoreImpl) Update(ctx context.Context, group *biz.GroupInfo) error {
	if err := r.db(ctx).Save(toGroupInfoPO(group)).Error; err != nil {
		return wrapWriteErr(err, "更新群组")
	}
	return nil
}

func (r *groupStoreImpl) UpdateWithVersion(ctx context.Context, uuid string, expectedVersion int32, updates map[string]interface{}) error {
	if len(updates) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(updates)+1)
	for k, v := range updates {
		cloned[k] = v
	}
	cloned["version"] = gorm.Expr("version + ?", 1)
	result := r.db(ctx).Model(&GroupInfoPO{}).
		Where("uuid = ? AND version = ?", uuid, expectedVersion).
		Updates(cloned)
	if result.Error != nil {
		return dberr.WrapDBErrorf(result.Error, "乐观锁更新群组 uuid=%s version=%d", uuid, expectedVersion)
	}
	if result.RowsAffected == 0 {
		return grouppb.ErrorGroupConflict("群资料已被他人修改，请刷新后重试")
	}
	return nil
}

func (r *groupStoreImpl) UpdateStatusByUuids(ctx context.Context, uuids []string, status int8) error {
	if len(uuids) == 0 {
		return nil
	}
	if err := r.db(ctx).Model(&GroupInfoPO{}).Where("uuid IN ?", uuids).Update("status", status).Error; err != nil {
		return dberr.WrapDBError(err, "批量更新群组状态")
	}
	return nil
}

func (r *groupStoreImpl) IncrementMemberCount(ctx context.Context, uuid string) error {
	if err := r.db(ctx).Model(&GroupInfoPO{}).Where("uuid = ?", uuid).UpdateColumn("member_cnt", gorm.Expr("member_cnt + ?", 1)).Error; err != nil {
		return dberr.WrapDBErrorf(err, "增加群成员数 uuid=%s", uuid)
	}
	return nil
}

func (r *groupStoreImpl) IncrementMemberCountWithLimit(ctx context.Context, uuid string, maxLimit int) (bool, error) {
	result := r.db(ctx).Model(&GroupInfoPO{}).
		Where("uuid = ? AND member_cnt < ?", uuid, maxLimit).
		UpdateColumn("member_cnt", gorm.Expr("member_cnt + ?", 1))
	if result.Error != nil {
		return false, dberr.WrapDBErrorf(result.Error, "增加群成员数(限额) uuid=%s max=%d", uuid, maxLimit)
	}
	return result.RowsAffected > 0, nil
}

func (r *groupStoreImpl) DecrementMemberCountBy(ctx context.Context, uuid string, count int) error {
	if count <= 0 {
		return nil
	}
	if err := r.db(ctx).Model(&GroupInfoPO{}).Where("uuid = ?", uuid).UpdateColumn("member_cnt", gorm.Expr("GREATEST(0, member_cnt - ?)", count)).Error; err != nil {
		return dberr.WrapDBErrorf(err, "减少群成员数 uuid=%s count=%d", uuid, count)
	}
	return nil
}

func (r *groupStoreImpl) SoftDeleteByUuids(ctx context.Context, uuids []string) error {
	if len(uuids) == 0 {
		return nil
	}
	if err := r.db(ctx).Where("uuid IN ?", uuids).Delete(&GroupInfoPO{}).Error; err != nil {
		return dberr.WrapDBError(err, "批量删除群组")
	}
	return nil
}

func (r *groupStoreImpl) DismissGroupWithCAS(ctx context.Context, uuid, ownerId string) (bool, error) {
	result := r.db(ctx).Model(&GroupInfoPO{}).
		Where("uuid = ? AND owner_id = ? AND status = ?", uuid, ownerId, group_status.NORMAL).
		Updates(map[string]interface{}{
			"status":  group_status.DISMISS,
			"version": gorm.Expr("version + 1"),
		})
	if result.Error != nil {
		return false, dberr.WrapDBErrorf(result.Error, "CAS解散群组 uuid=%s owner_id=%s", uuid, ownerId)
	}
	return result.RowsAffected > 0, nil
}

type groupMemberStoreImpl struct {
	data *Data
}

func NewGroupMemberStore(d *Data) biz.GroupMemberStore {
	return &groupMemberStoreImpl{data: d}
}

func (r *groupMemberStoreImpl) db(ctx context.Context) *gorm.DB {
	var base *gorm.DB
	if r.data != nil {
		base = r.data.db
	}
	return database.GetDB(ctx, base)
}

func (r *groupMemberStoreImpl) FindByGroupUuid(ctx context.Context, groupUuid string) ([]biz.GroupMember, error) {
	var poList []GroupMemberPO
	if err := r.db(ctx).Where("group_uuid = ?", groupUuid).Find(&poList).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询群成员 group_uuid=%s", groupUuid)
	}
	members := make([]biz.GroupMember, 0, len(poList))
	for i := range poList {
		members = append(members, *toGroupMemberDO(&poList[i]))
	}
	return members, nil
}

func (r *groupMemberStoreImpl) FindMembersWithUserInfoPaged(ctx context.Context, groupUuid string, page, pageSize int) ([]biz.GroupMemberWithUserInfo, int64, error) {
	var members []biz.GroupMemberWithUserInfo
	var total int64

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	if err := r.db(ctx).Table("group_member").
		Where("group_uuid = ?", groupUuid).
		Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "统计群成员数量 group_uuid=%s", groupUuid)
	}

	offset := (page - 1) * pageSize
	if err := r.db(ctx).Table("group_member").
		Select("user_info.uuid as user_id, user_info.nickname, user_info.avatar").
		Joins("LEFT JOIN user_info ON group_member.user_uuid = user_info.uuid").
		Where("group_member.group_uuid = ?", groupUuid).
		Offset(offset).
		Limit(pageSize).
		Scan(&members).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "分页查询群成员详情 group_uuid=%s", groupUuid)
	}
	return members, total, nil
}

func (r *groupMemberStoreImpl) FindByGroupAndUser(ctx context.Context, groupUuid, userUuid string) (*biz.GroupMember, error) {
	var po GroupMemberPO
	if err := r.db(ctx).Where("group_uuid = ? AND user_uuid = ?", groupUuid, userUuid).First(&po).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询群成员 group_uuid=%s user_uuid=%s", groupUuid, userUuid)
	}
	return toGroupMemberDO(&po), nil
}

func (r *groupMemberStoreImpl) CreateGroupMember(ctx context.Context, member *biz.GroupMember) error {
	if err := r.db(ctx).Create(toGroupMemberPO(member)).Error; err != nil {
		return wrapWriteErr(err, "创建群成员")
	}
	return nil
}

func (r *groupMemberStoreImpl) CreateGroupMemberOrIgnore(ctx context.Context, member *biz.GroupMember) (bool, error) {
	result := r.db(ctx).Clauses(clause.Insert{Modifier: "IGNORE"}).Create(toGroupMemberPO(member))
	if result.Error != nil {
		return false, wrapWriteErr(result.Error, "创建群成员")
	}
	return result.RowsAffected > 0, nil
}

func (r *groupMemberStoreImpl) DeleteByGroupUuid(ctx context.Context, groupUuid string) error {
	if err := r.db(ctx).Where("group_uuid = ?", groupUuid).Delete(&GroupMemberPO{}).Error; err != nil {
		return dberr.WrapDBErrorf(err, "删除群所有成员 group_uuid=%s", groupUuid)
	}
	return nil
}

func (r *groupMemberStoreImpl) DeleteByUserUuids(ctx context.Context, groupUuid string, userUuids []string) (int64, error) {
	if len(userUuids) == 0 {
		return 0, nil
	}
	res := r.db(ctx).Where("group_uuid = ? AND user_uuid IN ?", groupUuid, userUuids).Delete(&GroupMemberPO{})
	if err := res.Error; err != nil {
		return 0, dberr.WrapDBErrorf(err, "批量删除群成员 group_uuid=%s", groupUuid)
	}
	return res.RowsAffected, nil
}

func (r *groupMemberStoreImpl) DeleteByGroupUuids(ctx context.Context, groupUuids []string) error {
	if len(groupUuids) == 0 {
		return nil
	}
	if err := r.db(ctx).Where("group_uuid IN ?", groupUuids).Delete(&GroupMemberPO{}).Error; err != nil {
		return dberr.WrapDBError(err, "批量删除群所有成员")
	}
	return nil
}

func (r *groupMemberStoreImpl) GetMemberIdsByGroupUuids(ctx context.Context, groupUuids []string) ([]string, error) {
	var members []string
	if len(groupUuids) == 0 {
		return members, nil
	}
	if err := r.db(ctx).Model(&GroupMemberPO{}).Distinct("user_uuid").Where("group_uuid IN ?", groupUuids).Pluck("user_uuid", &members).Error; err != nil {
		return nil, dberr.WrapDBError(err, "批量查询群成员ID")
	}
	return members, nil
}

func (r *groupMemberStoreImpl) FindGroupUuidsByUserPaged(ctx context.Context, userUuid string, page, pageSize int) ([]string, int64, error) {
	var total int64

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	if err := r.db(ctx).Model(&GroupMemberPO{}).
		Where("user_uuid = ?", userUuid).
		Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "统计用户群组数量 user_uuid=%s", userUuid)
	}

	offset := (page - 1) * pageSize
	var groupUuids []string
	if err := r.db(ctx).Model(&GroupMemberPO{}).
		Where("user_uuid = ?", userUuid).
		Offset(offset).
		Limit(pageSize).
		Pluck("group_uuid", &groupUuids).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "分页查询用户群组 user_uuid=%s", userUuid)
	}
	return groupUuids, total, nil
}

func (r *groupMemberStoreImpl) DeleteMemberIfNotOwner(ctx context.Context, groupUuid, userUuid string) (bool, error) {
	result := r.db(ctx).
		Where("group_uuid = ? AND user_uuid = ? AND role != ?", groupUuid, userUuid, 3).
		Delete(&GroupMemberPO{})
	if result.Error != nil {
		return false, dberr.WrapDBErrorf(result.Error, "原子退群 group_uuid=%s user_uuid=%s", groupUuid, userUuid)
	}
	return result.RowsAffected > 0, nil
}

func (r *groupMemberStoreImpl) UpdateMuteUntil(ctx context.Context, groupUuid, userUuid string, muteUntil *time.Time) error {
	query := r.db(ctx).Model(&GroupMemberPO{}).
		Where("group_uuid = ? AND user_uuid = ? AND role != ?", groupUuid, userUuid, 3)
	if muteUntil != nil {
		query = query.Where("mute_until IS NULL OR mute_until < ?", *muteUntil)
	}
	if err := query.Update("mute_until", muteUntil).Error; err != nil {
		return dberr.WrapDBErrorf(err, "更新群成员禁言时间 group_uuid=%s user_uuid=%s", groupUuid, userUuid)
	}
	return nil
}
