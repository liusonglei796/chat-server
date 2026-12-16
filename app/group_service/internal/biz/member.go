package biz

import (
	"context"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"

	grouppb "chat_server/api/gen/group"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/logger"
	"chat_server/pkg/enum/group/group_status"
)

const maxGroupMembers = 500

func (uc *GroupUsecase) LeaveGroup(ctx context.Context, userId string, groupId string) error {
	member, err := uc.memberStore.FindByGroupAndUser(ctx, groupId, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		logger.FromContext(ctx).Error("Check group membership error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	if member.Role == 3 {
		return grouppb.ErrorInvalidParam("群主不能退群，请先转让群主或解散群聊")
	}

	err = inTx(ctx, uc.tx, func(txCtx context.Context) error {
		ok, err := uc.memberStore.DeleteMemberIfNotOwner(txCtx, groupId, userId)
		if err != nil {
			logger.FromContext(txCtx).Error("service error", zap.Error(err))
			return grouppb.ErrorServerBusy("服务繁忙")
		}

		if ok {
			if err := uc.groupStore.DecrementMemberCountBy(txCtx, groupId, 1); err != nil {
				logger.FromContext(txCtx).Error("service error", zap.Error(err))
				return grouppb.ErrorServerBusy("服务繁忙")
			}

			return uc.recordGroupMemberLeftEvent(txCtx, groupId, userId)
		}
		return nil
	})

	if err != nil {
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (uc *GroupUsecase) GetGroupMemberList(ctx context.Context, userId, groupId string, page, pageSize int) ([]GetGroupMemberListRespond, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	_, err := uc.memberStore.FindByGroupAndUser(ctx, groupId, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil, 0, grouppb.ErrorForbidden("你不是该群成员")
		}
		logger.FromContext(ctx).Error("Find group member error", zap.Error(err))
		return nil, 0, grouppb.ErrorServerBusy("服务繁忙")
	}

	members, err := uc.memberStore.FindByGroupUuid(ctx, groupId)
	if err != nil {
		logger.FromContext(ctx).Error("Find group members error", zap.Error(err))
		return nil, 0, grouppb.ErrorServerBusy("服务繁忙")
	}

	total := int64(len(members))

	userIds := make([]string, 0, len(members))
	for _, m := range members {
		userIds = append(userIds, m.UserUuid)
	}
	userList, err := grpc_client.BatchGetPublicUserInfo(ctx, userIds)
	if err != nil {
		logger.FromContext(ctx).Error("batch get group members info via grpc error", zap.Error(err))
		return nil, 0, grouppb.ErrorServerBusy("服务繁忙")
	}
	userMap := make(map[string]*userpb.PublicUserInfo, len(userList))
	for _, u := range userList {
		userMap[u.Uuid] = u
	}

	start := (page - 1) * pageSize
	if start >= len(members) {
		return []GetGroupMemberListRespond{}, total, nil
	}
	end := start + pageSize
	if end > len(members) {
		end = len(members)
	}

	rspList := make([]GetGroupMemberListRespond, 0, end-start)
	for _, m := range members[start:end] {
		u, ok := userMap[m.UserUuid]
		if !ok {
			continue
		}
		rspList = append(rspList, GetGroupMemberListRespond{
			UserId:   u.Uuid,
			Nickname: u.Nickname,
			Avatar:   u.Avatar,
		})
	}

	return rspList, total, nil
}

func (uc *GroupUsecase) RemoveGroupMembers(ctx context.Context, operatorId string, req RemoveGroupMembersRequest) error {
	if len(req.UuidList) == 0 {
		return nil
	}

	member, err := uc.memberStore.FindByGroupAndUser(ctx, req.GroupId, operatorId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return grouppb.ErrorForbidden("你不是该群成员")
		}
		logger.FromContext(ctx).Error("Find group member error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	if member.Role < 2 {
		return grouppb.ErrorForbidden("你没有移除成员的权限")
	}

	group, err := uc.groupStore.FindByUuid(ctx, req.GroupId)
	if err != nil {
		logger.FromContext(ctx).Error("Find group error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	for _, uuid := range req.UuidList {
		if group.OwnerId == uuid {
			return grouppb.ErrorInvalidParam("不能移除群主")
		}
	}

	err = inTx(ctx, uc.tx, func(txCtx context.Context) error {
		deletedCount, err := uc.memberStore.DeleteByUserUuids(txCtx, req.GroupId, req.UuidList)
		if err != nil {
			logger.FromContext(txCtx).Error("Delete group members error", zap.Error(err))
			return grouppb.ErrorServerBusy("服务繁忙")
		}

		if deletedCount > 0 {
			if err := uc.groupStore.DecrementMemberCountBy(txCtx, req.GroupId, int(deletedCount)); err != nil {
				logger.FromContext(txCtx).Error("Decrement member count error", zap.Error(err))
				return grouppb.ErrorServerBusy("服务繁忙")
			}

			return uc.recordGroupMemberRemovedEvent(txCtx, req.GroupId, operatorId, req.UuidList)
		}
		return nil
	})

	if err != nil {
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (uc *GroupUsecase) MuteMember(ctx context.Context, operatorId string, req MuteMemberRequest) error {
	operator, err := uc.memberStore.FindByGroupAndUser(ctx, req.GroupId, operatorId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return grouppb.ErrorForbidden("你不是该群成员")
		}
		logger.FromContext(ctx).Error("Find group member error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	if operator.Role < 2 {
		return grouppb.ErrorForbidden("你没有禁言成员的权限")
	}

	grp, err := uc.groupStore.FindByUuid(ctx, req.GroupId)
	if err != nil {
		logger.FromContext(ctx).Error("Find group error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	if grp.OwnerId == req.UserId {
		return grouppb.ErrorInvalidParam("不能禁言群主")
	}

	_, err = uc.memberStore.FindByGroupAndUser(ctx, req.GroupId, req.UserId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return grouppb.ErrorMemberNotFound("该用户不是群成员")
		}
		logger.FromContext(ctx).Error("Find target member error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	var muteUntil *time.Time
	if req.Duration > 0 {
		t := time.Now().Add(time.Duration(req.Duration) * time.Minute)
		muteUntil = &t
	}

	if err := uc.memberStore.UpdateMuteUntil(ctx, req.GroupId, req.UserId, muteUntil); err != nil {
		logger.FromContext(ctx).Error("Update mute until error",
			zap.String("group_id", req.GroupId),
			zap.String("user_id", req.UserId),
			zap.Error(err),
		)
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (uc *GroupUsecase) IsGroupMember(ctx context.Context, groupId, userId string) (bool, error) {
	_, err := uc.memberStore.FindByGroupAndUser(ctx, groupId, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return false, nil
		}
		logger.FromContext(ctx).Error("query group member error", zap.Error(err))
		return false, grouppb.ErrorServerBusy("服务繁忙")
	}
	return true, nil
}

func (uc *GroupUsecase) GetGroupMemberRole(ctx context.Context, groupId, userId string) (int8, error) {
	member, err := uc.memberStore.FindByGroupAndUser(ctx, groupId, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return 0, grouppb.ErrorMemberNotFound("该用户不是群成员")
		}
		logger.FromContext(ctx).Error("find group member error", zap.Error(err))
		return 0, grouppb.ErrorServerBusy("服务繁忙")
	}
	return member.Role, nil
}

func (uc *GroupUsecase) ListGroupMemberIds(ctx context.Context, groupId string) ([]string, error) {
	members, err := uc.memberStore.FindByGroupUuid(ctx, groupId)
	if err != nil {
		logger.FromContext(ctx).Error("query group members error", zap.Error(err))
		return nil, grouppb.ErrorServerBusy("服务繁忙")
	}
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.UserUuid)
	}
	return ids, nil
}

func (uc *GroupUsecase) joinGroupMemberInTx(txCtx context.Context, grp *GroupInfo, groupId, userId string, role int8, emitJoinedEvent bool) error {
	if emitJoinedEvent {
		if grp == nil {
			var err error
			grp, err = uc.groupStore.FindByUuid(txCtx, groupId)
			if err != nil {
				if kerrors.IsNotFound(err) {
					return grouppb.ErrorGroupNotFound("该群聊不存在")
				}
				logger.FromContext(txCtx).Error("Find group for joined event error", zap.Error(err))
				return grouppb.ErrorServerBusy("服务繁忙")
			}
		}
		if grp.Status == group_status.DISMISS {
			return grouppb.ErrorGroupNotFound("该群聊已解散")
		}
		if grp.Status == group_status.DISABLE {
			return grouppb.ErrorInvalidParam("该群聊处于禁用状态")
		}
	}

	newMember := GroupMember{
		GroupUuid: groupId,
		UserUuid:  userId,
		Role:      role,
	}
	inserted, err := uc.memberStore.CreateGroupMemberOrIgnore(txCtx, &newMember)
	if err != nil {
		logger.FromContext(txCtx).Error("CreateGroupMemberOrIgnore error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	if !inserted {
		return nil
	}

	ok, err := uc.groupStore.IncrementMemberCountWithLimit(txCtx, groupId, maxGroupMembers)
	if err != nil {
		logger.FromContext(txCtx).Error("IncrementMemberCountWithLimit error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	if !ok {
		return grouppb.ErrorGroupLimitExceeded("群成员已达到人数上限")
	}

	if !emitJoinedEvent {
		return nil
	}
	return uc.recordGroupJoinedEvent(txCtx, groupId, userId, grp.Name, grp.Avatar)
}

func (uc *GroupUsecase) AddGroupMember(ctx context.Context, groupId, userId string, role int8) error {
	return inTx(ctx, uc.tx, func(txCtx context.Context) error {
		return uc.joinGroupMemberInTx(txCtx, nil, groupId, userId, role, false)
	})
}
