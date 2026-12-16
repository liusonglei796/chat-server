package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	friendshippb "chat_server/api/gen/friendship"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/logger"
	"chat_server/internal/infra/snowflake"
	"chat_server/pkg/applysm"
	"chat_server/pkg/enum/apply/apply_status"
	"chat_server/pkg/enum/user/user_status"
)

var pushToConnectorFn = grpc_client.PushToConnector

func (uc *FriendshipUsecase) ApplyFriend(ctx context.Context, userId string, req ApplyFriendRequest) error {
	action := func(execCtx context.Context) (struct{}, error) {
		if len(req.FriendId) == 0 {
			return struct{}{}, friendshippb.ErrorInvalidParam("好友ID不能为空")
		}
		if userId == req.FriendId {
			return struct{}{}, friendshippb.ErrorCannotApplySelf("不能添加自己为好友")
		}

		userStatus, err := grpc_client.GetUserStatus(execCtx, req.FriendId)
		if err != nil {
			if userpb.IsUserNotFound(err) || status.Code(err) == codes.NotFound {
				return struct{}{}, friendshippb.ErrorUserNotFound("该用户不存在")
			}
			return struct{}{}, friendshippb.ErrorServerBusy("服务繁忙")
		}
		if userStatus == user_status.DISABLE {
			return struct{}{}, friendshippb.ErrorInvalidParam("该用户已被禁用")
		}

		statusVal, err := uc.GetFriendshipStatus(execCtx, userId, req.FriendId)
		if err != nil {
			return struct{}{}, err
		}
		if statusVal == 1 {
			return struct{}{}, friendshippb.ErrorAlreadyFriends("你们已经是好友")
		}
		if statusVal == 3 {
			return struct{}{}, friendshippb.ErrorBlockedByUser("对方已将你拉黑，无法发送申请")
		}

		reverseStatus, err := uc.GetFriendshipStatus(execCtx, req.FriendId, userId)
		if err != nil {
			return struct{}{}, err
		}
		if reverseStatus == 4 {
			if estErr := uc.EstablishFriendship(execCtx, userId, req.FriendId); estErr != nil {
				return struct{}{}, estErr
			}
			return struct{}{}, nil
		}

		err = inTx(execCtx, uc.tx, func(txCtx context.Context) error {
			return uc.upsertFriendApply(txCtx, userId, req)
		})
		if err != nil {
			var kerr *kerrors.Error
			if errors.As(err, &kerr) {
				return struct{}{}, err
			}
			logger.FromContext(execCtx).Error("ApplyFriend transaction error", zap.Error(err))
			return struct{}{}, friendshippb.ErrorServerBusy("服务繁忙")
		}
		return struct{}{}, nil
	}

	if req.ClientToken != "" && uc.idempStore != nil {
		type applyFriendResp struct {
			Status string `json:"status"`
		}
		_, _, err := idempotency.ExecuteJSON(ctx, uc.idempStore, userId, "ApplyFriend", req.ClientToken, func(execCtx context.Context) (*applyFriendResp, error) {
			if _, aErr := action(execCtx); aErr != nil {
				return nil, aErr
			}
			return &applyFriendResp{Status: "ok"}, nil
		})
		return err
	}

	_, err := action(ctx)
	return err
}

func (uc *FriendshipUsecase) upsertFriendApply(ctx context.Context, userId string, req ApplyFriendRequest) error {
	apply, err := uc.applyStore.FindByApplicantIdAndFriendId(ctx, userId, req.FriendId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			apply = &FriendApply{
				Uuid:        fmt.Sprintf("A%s", snowflake.GenerateIDString()),
				ApplicantId: userId,
				FriendId:    req.FriendId,
				Status:      apply_status.PENDING,
				Message:     req.Message,
				LastApplyAt: time.Now(),
				Version:     1,
			}
			if err := uc.applyStore.CreateApply(ctx, apply); err != nil {
				if errors.Is(err, ErrDuplicateKey) {
					if existing, getErr := uc.applyStore.FindByApplicantIdAndFriendId(ctx, userId, req.FriendId); getErr == nil {
						if existing.Status == apply_status.BLOCKED {
							return friendshippb.ErrorBlockedByUser("对方已将你拉黑，无法发送申请")
						}
						oldVer := existing.Version
						existing.Uuid = fmt.Sprintf("A%s", snowflake.GenerateIDString())
						existing.LastApplyAt = time.Now()
						existing.Status = apply_status.PENDING
						existing.Message = req.Message
						existing.Version = oldVer + 1
						ok, uErr := uc.applyStore.UpdateWithVersion(ctx, existing, oldVer)
						if uErr != nil {
							logger.FromContext(ctx).Error("Update duplicate friend apply error", zap.Error(uErr))
							return friendshippb.ErrorServerBusy("服务繁忙")
						}
						if !ok {
							return friendshippb.ErrorApplyConflict("申请状态发生变化，请刷新重试")
						}
						return nil
					}
				}
				logger.FromContext(ctx).Error("Create friend apply error", zap.Error(err))
				return friendshippb.ErrorServerBusy("服务繁忙")
			}
			return nil
		}
		logger.FromContext(ctx).Error("Find friend apply error", zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}

	if apply.Status == apply_status.BLOCKED {
		return friendshippb.ErrorBlockedByUser("对方已将你拉黑，无法发送申请")
	}

	oldVersion := apply.Version
	apply.Uuid = fmt.Sprintf("A%s", snowflake.GenerateIDString())
	apply.LastApplyAt = time.Now()
	apply.Status = apply_status.PENDING
	apply.Message = req.Message
	apply.Version = oldVersion + 1

	ok, err := uc.applyStore.UpdateWithVersion(ctx, apply, oldVersion)
	if err != nil {
		logger.FromContext(ctx).Error("Update friend apply error", zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}
	if !ok {
		return friendshippb.ErrorApplyConflict("申请状态发生变化，请刷新重试")
	}
	return nil
}

func (uc *FriendshipUsecase) GetFriendApplyList(ctx context.Context, userId string, page, pageSize int) (*PagedFriendApplyListRespond, error) {
	page, pageSize = applysm.NormalizePagination(page, pageSize)

	applyList, total, err := uc.applyStore.FindByFriendIdPendingPaged(ctx, userId, page, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("Find pending applies error", zap.Error(err))
		return nil, friendshippb.ErrorServerBusy("服务繁忙")
	}

	if total == 0 || len(applyList) == 0 {
		return &PagedFriendApplyListRespond{
			Total: total,
			List:  []FriendApplyListRespond{},
		}, nil
	}

	userUuids := make([]string, 0, len(applyList))
	for _, apply := range applyList {
		userUuids = append(userUuids, apply.ApplicantId)
	}

	userList, err := grpc_client.BatchGetPublicUserInfo(ctx, userUuids)
	if err != nil {
		logger.FromContext(ctx).Error("batch get applicants via grpc error", zap.Error(err))
		return nil, friendshippb.ErrorServerBusy("服务繁忙")
	}

	userMap := make(map[string]*userpb.PublicUserInfo, len(userList))
	for _, user := range userList {
		userMap[user.Uuid] = user
	}

	rsp := make([]FriendApplyListRespond, 0, len(applyList))
	for _, apply := range applyList {
		user, ok := userMap[apply.ApplicantId]
		if !ok {
			continue
		}
		rsp = append(rsp, FriendApplyListRespond{
			ApplicantId:     user.Uuid,
			ApplicantName:   user.Nickname,
			ApplicantAvatar: user.Avatar,
			Message:         apply.Message,
		})
	}

	return &PagedFriendApplyListRespond{
		Total: total,
		List:  rsp,
	}, nil
}

func (uc *FriendshipUsecase) PassFriendApply(ctx context.Context, userId, applicantId string) error {
	apply, err := uc.applyStore.FindByApplicantIdAndFriendId(ctx, applicantId, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return friendshippb.ErrorApplyNotFound("申请记录不存在")
		}
		logger.FromContext(ctx).Error("Find friend apply error", zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}

	switch applysm.CheckTransition(apply.Status, apply_status.AGREE) {
	case applysm.DecisionIdempotentOK:
		return nil
	case applysm.DecisionAlreadyProcessed:
		return friendshippb.ErrorApplyAlreadyProcessed("该申请已被处理，无法重复操作")
	}

	applicantStatus, err := grpc_client.GetUserStatus(ctx, applicantId)
	if err != nil {
		if userpb.IsUserNotFound(err) || status.Code(err) == codes.NotFound {
			return friendshippb.ErrorUserNotFound("该用户不存在")
		}
		logger.FromContext(ctx).Error("Get applicant status error", zap.String("applicantId", applicantId), zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}
	if applicantStatus == user_status.DISABLE {
		return friendshippb.ErrorInvalidParam("该用户已被禁用")
	}

	var alreadyAgreed bool
	err = inTx(ctx, uc.tx, func(txCtx context.Context) error {
		ok, err := uc.applyStore.UpdateStatusIfPending(txCtx, apply.Uuid, apply_status.AGREE, apply.Version)
		if err != nil {
			logger.FromContext(txCtx).Error("UpdateStatusIfPending error", zap.Error(err))
			return friendshippb.ErrorServerBusy("服务繁忙")
		}
		if !ok {
			resolved, resolveErr := uc.resolveFriendApplyCASConflict(txCtx, applicantId, userId, apply_status.AGREE)
			if resolveErr != nil {
				return resolveErr
			}
			alreadyAgreed = resolved
			return nil
		}

		return upsertBidirectionalFriendship(txCtx, uc.store, userId, applicantId)
	})
	if err != nil {
		var kerr *kerrors.Error
		if errors.As(err, &kerr) {
			return err
		}
		logger.FromContext(ctx).Error("PassFriendApply transaction error", zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}

	if alreadyAgreed {
		return nil
	}

	uc.notifyFriendApplyPassed(ctx, userId, applicantId)
	return nil
}

func (uc *FriendshipUsecase) notifyFriendApplyPassed(ctx context.Context, userId, applicantId string) {
	connAddr, err := uc.connRouter.Lookup(ctx, applicantId)
	if err != nil || connAddr == "" {
		return
	}
	notice, _ := json.Marshal(map[string]interface{}{
		"type":      "system",
		"event":     "friend_apply_passed",
		"user_id":   userId,
		"friend_id": applicantId,
	})
	msgUuid := "FRND_PASS_" + snowflake.GenerateIDString()
	_ = pushToConnectorFn(ctx, connAddr, applicantId, msgUuid, notice)
}

func (uc *FriendshipUsecase) RefuseFriendApply(ctx context.Context, userId, applicantId string) error {
	return uc.transitionFriendApplyWithoutEstablish(ctx, userId, applicantId, apply_status.REFUSE)
}

func (uc *FriendshipUsecase) BlockFriendApply(ctx context.Context, userId, applicantId string) error {
	return uc.transitionFriendApplyWithoutEstablish(ctx, userId, applicantId, apply_status.BLOCKED)
}

func (uc *FriendshipUsecase) transitionFriendApplyWithoutEstablish(ctx context.Context, userId, applicantId string, targetStatus int8) error {
	apply, err := uc.applyStore.FindByApplicantIdAndFriendId(ctx, applicantId, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return friendshippb.ErrorApplyNotFound("申请记录不存在")
		}
		logger.FromContext(ctx).Error("Find friend apply error", zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}

	switch applysm.CheckTransition(apply.Status, targetStatus) {
	case applysm.DecisionIdempotentOK:
		return nil
	case applysm.DecisionAlreadyProcessed:
		return friendshippb.ErrorApplyAlreadyProcessed("该申请已被处理，无法重复操作")
	}

	ok, err := uc.applyStore.UpdateStatusIfPending(ctx, apply.Uuid, targetStatus, apply.Version)
	if err != nil {
		logger.FromContext(ctx).Error("Update friend apply status error", zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}
	if !ok {
		_, resolveErr := uc.resolveFriendApplyCASConflict(ctx, applicantId, userId, targetStatus)
		return resolveErr
	}
	return nil
}

func (uc *FriendshipUsecase) resolveFriendApplyCASConflict(ctx context.Context, applicantId, userId string, targetStatus int8) (bool, error) {
	cur, queryErr := uc.applyStore.FindByApplicantIdAndFriendId(ctx, applicantId, userId)
	if queryErr != nil && !kerrors.IsNotFound(queryErr) {
		logger.FromContext(ctx).Error("Find friend apply on CAS conflict error", zap.Error(queryErr))
		return false, friendshippb.ErrorServerBusy("服务繁忙")
	}
	exists := queryErr == nil && cur != nil
	var actualFriendId string
	var actualStatus int8
	if exists {
		actualFriendId = cur.FriendId
		actualStatus = cur.Status
	}
	res := applysm.ResolveCASConflict(exists, actualFriendId, userId, actualStatus, targetStatus)
	switch res.Kind {
	case applysm.ResolutionIdempotentOK:
		return true, nil
	case applysm.ResolutionNotFound:
		return false, friendshippb.ErrorApplyNotFound("%s", res.Message)
	case applysm.ResolutionTargetMismatch:
		return false, friendshippb.ErrorNoPermission("无权处理该好友申请")
	case applysm.ResolutionAlreadyProcessed:
		return false, friendshippb.ErrorApplyAlreadyProcessed("%s", res.Message)
	default:
		return false, friendshippb.ErrorServerBusy("服务繁忙")
	}
}
