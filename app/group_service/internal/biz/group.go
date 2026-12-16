package biz

import (
	"context"
	"errors"
	"fmt"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"

	grouppb "chat_server/api/gen/group"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/logger"
	"chat_server/internal/infra/snowflake"
	"chat_server/pkg/enum/group/group_status"
)

func (uc *GroupUsecase) CreateGroup(ctx context.Context, ownerId string, groupReq CreateGroupRequest) (string, error) {
	action := func(c context.Context) (string, error) {
		newGroup := GroupInfo{
			Uuid:      fmt.Sprintf("G%s", snowflake.GenerateIDString()),
			Name:      groupReq.Name,
			Notice:    groupReq.Notice,
			OwnerId:   ownerId,
			MemberCnt: 1,
			AddMode:   groupReq.AddMode,
			Avatar:    groupReq.Avatar,
			Status:    group_status.NORMAL,
		}

		err := inTx(c, uc.tx, func(txCtx context.Context) error {
			existing, err := uc.groupStore.FindByOwnerIdAndName(txCtx, ownerId, newGroup.Name)
			if err == nil && existing != nil {
				return grouppb.ErrorInvalidParam("您已拥有同名的正常群聊，请勿重复创建")
			}

			if err := uc.groupStore.CreateGroup(txCtx, &newGroup); err != nil {
				if errors.Is(err, ErrDuplicateKey) {
					return grouppb.ErrorInvalidParam("您已拥有同名的正常群聊，请勿重复创建")
				}
				logger.FromContext(txCtx).Error("service error", zap.Error(err))
				return grouppb.ErrorServerBusy("服务繁忙")
			}

			member := GroupMember{
				GroupUuid: newGroup.Uuid,
				UserUuid:  ownerId,
				Role:      3,
			}
			if err := uc.memberStore.CreateGroupMember(txCtx, &member); err != nil {
				logger.FromContext(txCtx).Error("service error", zap.Error(err))
				return grouppb.ErrorServerBusy("服务繁忙")
			}

			return uc.recordGroupCreatedEvent(txCtx, &newGroup)
		})

		if err != nil {
			var kerr *kerrors.Error
			if errors.As(err, &kerr) {
				return "", err
			}
			logger.FromContext(c).Error("service error", zap.Error(err))
			return "", grouppb.ErrorServerBusy("服务繁忙")
		}
		return newGroup.Uuid, nil
	}

	if groupReq.ClientToken != "" && uc.idempStore != nil {
		type createGroupResp struct {
			GroupID string `json:"group_id"`
		}
		res, isReplay, err := idempotency.ExecuteJSON(ctx, uc.idempStore, ownerId, "CreateGroup", groupReq.ClientToken, func(execCtx context.Context) (*createGroupResp, error) {
			gid, aErr := action(execCtx)
			if aErr != nil {
				return nil, aErr
			}
			return &createGroupResp{GroupID: gid}, nil
		})
		if err != nil {
			return "", err
		}
		if res == nil {
			return "", grouppb.ErrorServerBusy("服务繁忙")
		}
		if isReplay {
			logger.FromContext(ctx).Info("命中建群持久化幂等表回放，直接返回群号", zap.String("groupId", res.GroupID), zap.String("ownerId", ownerId))
		}
		return res.GroupID, nil
	}

	return action(ctx)
}

func (uc *GroupUsecase) LoadMyGroup(ctx context.Context, userId string, page, pageSize int) ([]MyGroupListRespond, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	groups, total, err := uc.groupStore.FindByOwnerIdPaged(ctx, userId, page, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("Find my groups by owner id error", zap.Error(err))
		return nil, 0, grouppb.ErrorServerBusy("服务繁忙")
	}

	myGroups := make([]MyGroupListRespond, 0, len(groups))
	for _, grp := range groups {
		myGroups = append(myGroups, MyGroupListRespond{
			GroupId:   grp.Uuid,
			GroupName: grp.Name,
			Avatar:    grp.Avatar,
		})
	}

	return myGroups, total, nil
}

func (uc *GroupUsecase) GetGroupListByMember(ctx context.Context, userId string, page, pageSize int) ([]MyGroupListRespond, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	groupUuids, total, err := uc.memberStore.FindGroupUuidsByUserPaged(ctx, userId, page, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("Find group uuids by user paged error", zap.Error(err))
		return nil, 0, grouppb.ErrorServerBusy("服务繁忙")
	}

	if len(groupUuids) == 0 {
		return []MyGroupListRespond{}, total, nil
	}

	groups, err := uc.groupStore.FindByUuids(ctx, groupUuids)
	if err != nil {
		logger.FromContext(ctx).Error("Batch find groups error", zap.Error(err))
		return nil, 0, grouppb.ErrorServerBusy("服务繁忙")
	}

	groupListRsp := make([]MyGroupListRespond, 0, len(groups))
	for _, grp := range groups {
		groupListRsp = append(groupListRsp, MyGroupListRespond{
			GroupId:   grp.Uuid,
			GroupName: grp.Name,
			Avatar:    grp.Avatar,
		})
	}

	return groupListRsp, total, nil
}

func toGroupInfoRespond(grp *GroupInfo) GetGroupInfoRespond {
	return GetGroupInfoRespond{
		Uuid:      grp.Uuid,
		Name:      grp.Name,
		Notice:    grp.Notice,
		MemberCnt: grp.MemberCnt,
		OwnerId:   grp.OwnerId,
		AddMode:   grp.AddMode,
		Status:    grp.Status,
		Avatar:    grp.Avatar,
		IsDeleted: grp.Status == group_status.DISMISS,
		Version:   grp.Version,
	}
}

func (uc *GroupUsecase) loadGroupInfo(ctx context.Context, groupId, notFoundMsg string, rejectDisabled bool) (GetGroupInfoRespond, error) {
	grp, err := uc.groupStore.FindByUuid(ctx, groupId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return GetGroupInfoRespond{}, grouppb.ErrorGroupNotFound("%s", notFoundMsg)
		}
		return GetGroupInfoRespond{}, err
	}
	groupInfo := toGroupInfoRespond(grp)
	if rejectDisabled && groupInfo.Status == group_status.DISABLE {
		return GetGroupInfoRespond{}, grouppb.ErrorInvalidParam("该群聊处于禁用状态")
	}
	return groupInfo, nil
}

func (uc *GroupUsecase) CheckGroupAddMode(ctx context.Context, groupId string) (int8, error) {
	groupInfo, err := uc.loadGroupInfo(ctx, groupId, "群组不存在", false)
	if err != nil {
		return -1, err
	}
	return groupInfo.AddMode, nil
}

func (uc *GroupUsecase) DismissGroup(ctx context.Context, operatorId, groupId string) error {
	group, err := uc.groupStore.FindByUuid(ctx, groupId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		logger.FromContext(ctx).Error("Find group error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	if group.OwnerId != operatorId {
		return grouppb.ErrorForbidden("只有群主才能解散群聊")
	}
	if group.Status == group_status.DISMISS {
		return nil
	}

	err = inTx(ctx, uc.tx, func(txCtx context.Context) error {
		ok, err := uc.groupStore.DismissGroupWithCAS(txCtx, groupId, operatorId)
		if err != nil {
			logger.FromContext(txCtx).Error("Dismiss group with CAS error", zap.Error(err))
			return grouppb.ErrorServerBusy("服务繁忙")
		}
		if !ok {
			return nil
		}

		if err := uc.memberStore.DeleteByGroupUuid(txCtx, groupId); err != nil {
			logger.FromContext(txCtx).Error("Delete members error", zap.Error(err))
			return grouppb.ErrorServerBusy("服务繁忙")
		}

		return uc.recordGroupDismissedEvent(txCtx, groupId)
	})

	if err != nil {
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (uc *GroupUsecase) UpdateGroupInfo(ctx context.Context, operatorId string, req UpdateGroupInfoRequest) error {
	member, err := uc.memberStore.FindByGroupAndUser(ctx, req.Uuid, operatorId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return grouppb.ErrorForbidden("你不是该群成员")
		}
		logger.FromContext(ctx).Error("Find group member error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	if member.Role < 2 {
		return grouppb.ErrorForbidden("你没有修改权限")
	}

	if req.Version == nil {
		return grouppb.ErrorInvalidParam("缺少版本号")
	}

	updates := make(map[string]interface{})
	if req.Name != nil {
		updates["name"] = *req.Name
	}
	if req.AddMode != nil {
		updates["add_mode"] = *req.AddMode
	}
	if req.Notice != nil {
		updates["notice"] = *req.Notice
	}
	if req.Avatar != nil {
		updates["avatar"] = *req.Avatar
	}

	if len(updates) == 0 {
		return nil
	}

	if err := uc.groupStore.UpdateWithVersion(ctx, req.Uuid, *req.Version, updates); err != nil {
		if grouppb.IsGroupConflict(err) || kerrors.IsConflict(err) {
			currentGroup, queryErr := uc.groupStore.FindByUuid(ctx, req.Uuid)
			if queryErr == nil && currentGroup != nil {
				matched := true
				if req.Name != nil && currentGroup.Name != *req.Name {
					matched = false
				}
				if req.AddMode != nil && currentGroup.AddMode != *req.AddMode {
					matched = false
				}
				if req.Notice != nil && currentGroup.Notice != *req.Notice {
					matched = false
				}
				if req.Avatar != nil && currentGroup.Avatar != *req.Avatar {
					matched = false
				}
				if matched {
					logger.FromContext(ctx).Info("UpdateGroupInfo 命中乐观锁版本变更但字段内容完全一致，幂等自愈返回成功",
						zap.String("groupId", req.Uuid),
						zap.Int32("expectedVersion", *req.Version),
						zap.Int32("currentVersion", currentGroup.Version),
					)
					return nil
				}
			}
			return err
		}
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (uc *GroupUsecase) GetGroupDetail(ctx context.Context, userId, groupId string) (PublicGroupInfoRespond, error) {
	if len(groupId) == 0 {
		return PublicGroupInfoRespond{}, grouppb.ErrorInvalidParam("群聊ID不能为空")
	}

	_, err := uc.memberStore.FindByGroupAndUser(ctx, groupId, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return PublicGroupInfoRespond{}, grouppb.ErrorForbidden("你不是该群成员")
		}
		logger.FromContext(ctx).Error("Check group membership error", zap.Error(err))
		return PublicGroupInfoRespond{}, grouppb.ErrorServerBusy("服务繁忙")
	}

	groupInfo, err := uc.loadGroupInfo(ctx, groupId, "该群聊不存在", true)
	if err != nil {
		return PublicGroupInfoRespond{}, err
	}

	return PublicGroupInfoRespond{
		GroupId:     groupInfo.Uuid,
		GroupName:   groupInfo.Name,
		GroupAvatar: groupInfo.Avatar,
		GroupNotice: groupInfo.Notice,
		MemberCnt:   groupInfo.MemberCnt,
		OwnerId:     groupInfo.OwnerId,
		AddMode:     groupInfo.AddMode,
	}, nil
}
