package biz

import (
	"context"
	"errors"
	"fmt"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"

	grouppb "chat_server/api/gen/group"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/logger"
	"chat_server/internal/infra/snowflake"
	"chat_server/pkg/applysm"
	"chat_server/pkg/enum/apply/apply_status"
	"chat_server/pkg/enum/group/add_mode"
	"chat_server/pkg/enum/group/group_status"
)

func (uc *GroupUsecase) ApplyGroup(ctx context.Context, userId string, req ApplyGroupRequest) error {
	action := func(execCtx context.Context) (struct{}, error) {
		if len(req.GroupId) == 0 {
			return struct{}{}, grouppb.ErrorInvalidParam("群组ID不能为空")
		}

		grp, err := uc.groupStore.FindByUuid(execCtx, req.GroupId)
		if err != nil {
			if kerrors.IsNotFound(err) {
				return struct{}{}, grouppb.ErrorGroupNotFound("该群聊不存在")
			}
			logger.FromContext(execCtx).Error("Find group error", zap.String("groupId", req.GroupId), zap.Error(err))
			return struct{}{}, grouppb.ErrorServerBusy("服务繁忙")
		}
		if grp.Status == group_status.DISMISS {
			return struct{}{}, grouppb.ErrorGroupNotFound("该群聊已解散")
		}
		if grp.Status == group_status.DISABLE {
			return struct{}{}, grouppb.ErrorInvalidParam("该群聊处于禁用状态")
		}

		_, err = uc.memberStore.FindByGroupAndUser(execCtx, req.GroupId, userId)
		if err == nil {
			return struct{}{}, grouppb.ErrorAlreadyInGroup("你已在该群中")
		}
		if !kerrors.IsNotFound(err) {
			logger.FromContext(execCtx).Error("Check group membership error", zap.String("groupId", req.GroupId), zap.Error(err))
			return struct{}{}, grouppb.ErrorServerBusy("服务繁忙")
		}

		apply, err := uc.applyStore.FindByApplicantIdAndGroupId(execCtx, userId, req.GroupId)
		if err != nil {
			if !kerrors.IsNotFound(err) {
				logger.FromContext(execCtx).Error("Find group apply error", zap.Error(err))
				return struct{}{}, grouppb.ErrorServerBusy("服务繁忙")
			}

			apply = &GroupApply{
				Uuid:        fmt.Sprintf("A%s", snowflake.GenerateIDString()),
				ApplicantId: userId,
				GroupId:     req.GroupId,
				Status:      apply_status.PENDING,
				Message:     req.Message,
				LastApplyAt: time.Now(),
				Version:     1,
			}

			if grp.AddMode == add_mode.DIRECT {
				apply.Status = apply_status.AGREE
				err = inTx(execCtx, uc.tx, func(txCtx context.Context) error {
					if err := uc.applyStore.CreateApply(txCtx, apply); err != nil {
						if errors.Is(err, ErrDuplicateKey) {
							existing, getErr := uc.applyStore.FindByApplicantIdAndGroupId(txCtx, userId, req.GroupId)
							if getErr != nil {
								return getErr
							}
							if existing.Status == apply_status.BLOCKED {
								return grouppb.ErrorBlockedByUser("你已被该群拉黑，无法申请加入")
							}
							oldVer := existing.Version
							existing.Uuid = fmt.Sprintf("A%s", snowflake.GenerateIDString())
							existing.LastApplyAt = time.Now()
							existing.Status = apply_status.AGREE
							existing.Message = req.Message
							existing.Version = oldVer + 1
							ok, uErr := uc.applyStore.UpdateWithVersion(txCtx, existing, oldVer)
							if uErr != nil {
								return uErr
							}
							if !ok {
								return grouppb.ErrorApplyConflict("申请状态发生变化，请刷新重试")
							}
						} else {
							return err
						}
					}
					return uc.joinGroupMemberInTx(txCtx, grp, req.GroupId, userId, 1, true)
				})
				if err != nil {
					var kerr *kerrors.Error
					if errors.As(err, &kerr) {
						return struct{}{}, err
					}
					logger.FromContext(execCtx).Error("Direct join group error", zap.Error(err))
					return struct{}{}, grouppb.ErrorServerBusy("服务繁忙")
				}
				return struct{}{}, nil
			}

			if err := uc.applyStore.CreateApply(execCtx, apply); err != nil {
				if errors.Is(err, ErrDuplicateKey) {
					if existing, getErr := uc.applyStore.FindByApplicantIdAndGroupId(execCtx, userId, req.GroupId); getErr == nil {
						if existing.Status == apply_status.BLOCKED {
							return struct{}{}, grouppb.ErrorBlockedByUser("你已被该群拉黑，无法申请加入")
						}
						oldVer := existing.Version
						existing.Uuid = fmt.Sprintf("A%s", snowflake.GenerateIDString())
						existing.LastApplyAt = time.Now()
						existing.Status = apply_status.PENDING
						existing.Message = req.Message
						existing.Version = oldVer + 1
						ok, uErr := uc.applyStore.UpdateWithVersion(execCtx, existing, oldVer)
						if uErr != nil {
							logger.FromContext(execCtx).Error("Update duplicate group apply error", zap.Error(uErr))
							return struct{}{}, grouppb.ErrorServerBusy("服务繁忙")
						}
						if !ok {
							return struct{}{}, grouppb.ErrorApplyConflict("申请状态发生变化，请刷新重试")
						}
						return struct{}{}, nil
					}
				}
				logger.FromContext(execCtx).Error("Create group apply error", zap.Error(err))
				return struct{}{}, grouppb.ErrorServerBusy("服务繁忙")
			}
			return struct{}{}, nil
		}

		if apply.Status == apply_status.BLOCKED {
			return struct{}{}, grouppb.ErrorBlockedByUser("你已被该群拉黑，无法申请加入")
		}

		if grp.AddMode == add_mode.DIRECT {
			oldVersion := apply.Version
			apply.Uuid = fmt.Sprintf("A%s", snowflake.GenerateIDString())
			apply.LastApplyAt = time.Now()
			apply.Status = apply_status.AGREE
			apply.Message = req.Message
			apply.Version = oldVersion + 1

			err = inTx(execCtx, uc.tx, func(txCtx context.Context) error {
				ok, uErr := uc.applyStore.UpdateWithVersion(txCtx, apply, oldVersion)
				if uErr != nil {
					return uErr
				}
				if !ok {
					return grouppb.ErrorApplyConflict("申请状态发生变化，请刷新重试")
				}
				return uc.joinGroupMemberInTx(txCtx, grp, req.GroupId, userId, 1, true)
			})
			if err != nil {
				var kerr *kerrors.Error
				if errors.As(err, &kerr) {
					return struct{}{}, err
				}
				logger.FromContext(execCtx).Error("Direct join group error", zap.Error(err))
				return struct{}{}, grouppb.ErrorServerBusy("服务繁忙")
			}
			return struct{}{}, nil
		}

		oldVersion := apply.Version
		apply.Uuid = fmt.Sprintf("A%s", snowflake.GenerateIDString())
		apply.LastApplyAt = time.Now()
		apply.Status = apply_status.PENDING
		apply.Message = req.Message
		apply.Version = oldVersion + 1

		ok, err := uc.applyStore.UpdateWithVersion(execCtx, apply, oldVersion)
		if err != nil {
			logger.FromContext(execCtx).Error("Update group apply error", zap.Error(err))
			return struct{}{}, grouppb.ErrorServerBusy("服务繁忙")
		}
		if !ok {
			return struct{}{}, grouppb.ErrorApplyConflict("申请状态发生变化，请刷新重试")
		}
		return struct{}{}, nil
	}

	if req.ClientToken != "" && uc.idempStore != nil {
		type applyGroupResp struct {
			Status string `json:"status"`
		}
		_, _, err := idempotency.ExecuteJSON(ctx, uc.idempStore, userId, "ApplyGroup", req.ClientToken, func(execCtx context.Context) (*applyGroupResp, error) {
			if _, aErr := action(execCtx); aErr != nil {
				return nil, aErr
			}
			return &applyGroupResp{Status: "ok"}, nil
		})
		return err
	}

	_, err := action(ctx)
	return err
}

func (uc *GroupUsecase) GetGroupApplyList(ctx context.Context, operatorId, groupId string, page, pageSize int) (*PagedGroupApplyListRespond, error) {
	page, pageSize = applysm.NormalizePagination(page, pageSize)

	member, err := uc.memberStore.FindByGroupAndUser(ctx, groupId, operatorId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil, grouppb.ErrorForbidden("你不是该群成员")
		}
		logger.FromContext(ctx).Error("Find group member error", zap.Error(err))
		return nil, grouppb.ErrorServerBusy("服务繁忙")
	}
	if member.Role < 2 {
		return nil, grouppb.ErrorForbidden("你没有查看加群申请的权限")
	}

	applyList, total, err := uc.applyStore.FindByGroupIdPendingPaged(ctx, groupId, page, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("Find pending applies error", zap.Error(err))
		return nil, grouppb.ErrorServerBusy("服务繁忙")
	}

	if total == 0 || len(applyList) == 0 {
		return &PagedGroupApplyListRespond{
			Total: total,
			List:  []GroupApplyListRespond{},
		}, nil
	}

	userUuids := make([]string, 0, len(applyList))
	for _, apply := range applyList {
		userUuids = append(userUuids, apply.ApplicantId)
	}

	userList, err := grpc_client.BatchGetPublicUserInfo(ctx, userUuids)
	if err != nil {
		logger.FromContext(ctx).Error("batch get applicants via grpc error", zap.Error(err))
		return nil, grouppb.ErrorServerBusy("服务繁忙")
	}

	userMap := make(map[string]*userpb.PublicUserInfo, len(userList))
	for _, user := range userList {
		userMap[user.Uuid] = user
	}

	rsp := make([]GroupApplyListRespond, 0, len(applyList))
	for _, apply := range applyList {
		user, ok := userMap[apply.ApplicantId]
		if !ok {
			continue
		}
		rsp = append(rsp, GroupApplyListRespond{
			ApplicantId:     user.Uuid,
			ApplicantName:   user.Nickname,
			ApplicantAvatar: user.Avatar,
			Message:         apply.Message,
		})
	}

	return &PagedGroupApplyListRespond{
		Total: total,
		List:  rsp,
	}, nil
}

func (uc *GroupUsecase) PassGroupApply(ctx context.Context, operatorId, groupId, applicantId string) error {
	if err := uc.requireApplyApprover(ctx, groupId, operatorId); err != nil {
		return err
	}

	apply, err := uc.applyStore.FindByApplicantIdAndGroupId(ctx, applicantId, groupId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return grouppb.ErrorApplyNotFound("申请记录不存在")
		}
		logger.FromContext(ctx).Error("Find group apply error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	switch applysm.CheckTransition(apply.Status, apply_status.AGREE) {
	case applysm.DecisionIdempotentOK:
		return nil
	case applysm.DecisionAlreadyProcessed:
		return grouppb.ErrorApplyAlreadyProcessed("该申请已被处理，无法重复操作")
	}

	isMember, err := uc.IsGroupMember(ctx, groupId, applicantId)
	if err != nil {
		return err
	}
	if isMember {
		if latest, qErr := uc.applyStore.FindByApplicantIdAndGroupId(ctx, applicantId, groupId); qErr == nil && latest != nil && latest.Status == apply_status.AGREE {
			return nil
		}
		return grouppb.ErrorAlreadyInGroup("该用户已在该群中")
	}

	err = inTx(ctx, uc.tx, func(txCtx context.Context) error {
		ok, err := uc.applyStore.UpdateStatusIfPending(txCtx, apply.Uuid, apply_status.AGREE, apply.Version)
		if err != nil {
			logger.FromContext(txCtx).Error("UpdateStatusIfPending error", zap.Error(err))
			return grouppb.ErrorServerBusy("服务繁忙")
		}
		if !ok {
			_, resolveErr := uc.resolveGroupApplyCASConflict(txCtx, applicantId, groupId, apply_status.AGREE)
			return resolveErr
		}

		return uc.joinGroupMemberInTx(txCtx, nil, groupId, applicantId, 1, true)
	})
	if err != nil {
		var kerr *kerrors.Error
		if errors.As(err, &kerr) {
			return err
		}
		logger.FromContext(ctx).Error("PassGroupApply transaction error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (uc *GroupUsecase) RefuseGroupApply(ctx context.Context, operatorId, groupId, applicantId string) error {
	return uc.transitionGroupApplyWithoutJoin(ctx, operatorId, groupId, applicantId, apply_status.REFUSE)
}

func (uc *GroupUsecase) BlockGroupApply(ctx context.Context, operatorId, groupId, applicantId string) error {
	return uc.transitionGroupApplyWithoutJoin(ctx, operatorId, groupId, applicantId, apply_status.BLOCKED)
}

func (uc *GroupUsecase) transitionGroupApplyWithoutJoin(ctx context.Context, operatorId, groupId, applicantId string, targetStatus int8) error {
	if err := uc.requireApplyApprover(ctx, groupId, operatorId); err != nil {
		return err
	}

	apply, err := uc.applyStore.FindByApplicantIdAndGroupId(ctx, applicantId, groupId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return grouppb.ErrorApplyNotFound("申请记录不存在")
		}
		logger.FromContext(ctx).Error("Find group apply error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}

	switch applysm.CheckTransition(apply.Status, targetStatus) {
	case applysm.DecisionIdempotentOK:
		return nil
	case applysm.DecisionAlreadyProcessed:
		return grouppb.ErrorApplyAlreadyProcessed("该申请已被处理，无法重复操作")
	}

	ok, err := uc.applyStore.UpdateStatusIfPending(ctx, apply.Uuid, targetStatus, apply.Version)
	if err != nil {
		logger.FromContext(ctx).Error("Update group apply status error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	if !ok {
		_, resolveErr := uc.resolveGroupApplyCASConflict(ctx, applicantId, groupId, targetStatus)
		return resolveErr
	}
	return nil
}

func (uc *GroupUsecase) requireApplyApprover(ctx context.Context, groupId, operatorId string) error {
	member, err := uc.memberStore.FindByGroupAndUser(ctx, groupId, operatorId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return grouppb.ErrorForbidden("你不是该群成员")
		}
		logger.FromContext(ctx).Error("Find group member error", zap.Error(err))
		return grouppb.ErrorServerBusy("服务繁忙")
	}
	if member.Role < 2 {
		return grouppb.ErrorNoPermission("你没有审批权限")
	}
	return nil
}

func (uc *GroupUsecase) resolveGroupApplyCASConflict(ctx context.Context, applicantId, groupId string, targetStatus int8) (bool, error) {
	cur, queryErr := uc.applyStore.FindByApplicantIdAndGroupId(ctx, applicantId, groupId)
	if queryErr != nil && !kerrors.IsNotFound(queryErr) {
		logger.FromContext(ctx).Error("Find group apply on CAS conflict error", zap.Error(queryErr))
		return false, grouppb.ErrorServerBusy("服务繁忙")
	}
	exists := queryErr == nil && cur != nil
	var actualGroupId string
	var actualStatus int8
	if exists {
		actualGroupId = cur.GroupId
		actualStatus = cur.Status
	}
	res := applysm.ResolveCASConflict(exists, actualGroupId, groupId, actualStatus, targetStatus)
	switch res.Kind {
	case applysm.ResolutionIdempotentOK:
		return true, nil
	case applysm.ResolutionNotFound:
		return false, grouppb.ErrorApplyNotFound("%s", res.Message)
	case applysm.ResolutionTargetMismatch:
		return false, grouppb.ErrorForbidden("目标群组不匹配")
	case applysm.ResolutionAlreadyProcessed:
		return false, grouppb.ErrorApplyAlreadyProcessed("%s", res.Message)
	default:
		return false, grouppb.ErrorServerBusy("服务繁忙")
	}
}
