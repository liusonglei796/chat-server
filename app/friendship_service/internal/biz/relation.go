package biz

import (
	"context"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"

	friendshippb "chat_server/api/gen/friendship"
	"chat_server/internal/infra/logger"
	"chat_server/pkg/enum/friendship/friendship_status"
)

type statusTransitionSpec struct {
	selfExpected  int8
	selfTarget    int8
	otherExpected int8
	otherTarget   int8
	notFoundErr   func() error
	invalidCurErr func(cur *Friendship) error
	otherInvalid  string
	txErrLabel    string
	afterUpdate   func(txCtx context.Context) error
}

func (uc *FriendshipUsecase) DeleteFriend(ctx context.Context, userId, friendId string) error {
	if userId == friendId {
		return friendshippb.ErrorCannotOperateSelf("不能删除自己")
	}

	fs, err := uc.store.FindByUserIdAndFriendId(ctx, userId, friendId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		logger.FromContext(ctx).Error("Check friend relationship error", zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}
	if fs == nil {
		return nil
	}

	err = inTx(ctx, uc.tx, func(txCtx context.Context) error {
		if err := uc.store.SoftDelete(txCtx, userId, friendId); err != nil {
			logger.FromContext(txCtx).Error("Delete friendship error", zap.Error(err))
			return friendshippb.ErrorServerBusy("服务繁忙")
		}

		return uc.recordFriendDeletedEvent(txCtx, userId, friendId)
	})

	if err != nil {
		if kerrors.FromError(err).Code != 500 {
			return err
		}
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (uc *FriendshipUsecase) BlockFriend(ctx context.Context, userId string, friendId string, expectedVersion ...int64) error {
	if userId == friendId {
		return friendshippb.ErrorCannotOperateSelf("不能拉黑自己")
	}

	return uc.casTransitionStatus(ctx, userId, friendId, statusTransitionSpec{
		selfExpected:  friendship_status.NORMAL,
		selfTarget:    friendship_status.BLOCKED,
		otherExpected: friendship_status.NORMAL,
		otherTarget:   friendship_status.BLOCKED_BY,
		notFoundErr: func() error {
			return friendshippb.ErrorNotFriends("你们还不是好友，无法拉黑")
		},
		invalidCurErr: func(cur *Friendship) error {
			if cur.Status == friendship_status.BLOCKED_BY {
				return friendshippb.ErrorAlreadyBlocked("已被对方拉黑，无法重复拉黑")
			}
			return friendshippb.ErrorInvalidParam("当前状态不允许拉黑")
		},
		otherInvalid: "好友关系状态异常",
		txErrLabel:   "BlockFriend transaction error",
		afterUpdate: func(txCtx context.Context) error {
			return uc.recordFriendBlockedEvent(txCtx, userId, friendId)
		},
	}, expectedVersion...)
}

func (uc *FriendshipUsecase) UnblockFriend(ctx context.Context, userId string, friendId string, expectedVersion ...int64) error {
	if userId == friendId {
		return friendshippb.ErrorCannotOperateSelf("参数错误")
	}

	return uc.casTransitionStatus(ctx, userId, friendId, statusTransitionSpec{
		selfExpected:  friendship_status.BLOCKED,
		selfTarget:    friendship_status.NORMAL,
		otherExpected: friendship_status.BLOCKED_BY,
		otherTarget:   friendship_status.NORMAL,
		notFoundErr: func() error {
			return friendshippb.ErrorFriendNotFound("好友关系不存在")
		},
		invalidCurErr: func(cur *Friendship) error {
			if cur.Status != friendship_status.BLOCKED {
				return friendshippb.ErrorNotBlocked("未拉黑该好友，无需解除拉黑")
			}
			return friendshippb.ErrorInvalidParam("好友关系状态已变更，无需重复操作")
		},
		otherInvalid: "数据状态异常，请联系管理员",
		txErrLabel:   "UnblockFriend transaction error",
	}, expectedVersion...)
}

func (uc *FriendshipUsecase) casTransitionStatus(
	ctx context.Context,
	userId, friendId string,
	spec statusTransitionSpec,
	expectedVersion ...int64,
) error {
	err := inTx(ctx, uc.tx, func(txCtx context.Context) error {
		firstUser, secondUser := userId, friendId
		firstExpected, firstTarget := spec.selfExpected, spec.selfTarget
		secondExpected, secondTarget := spec.otherExpected, spec.otherTarget
		var firstExpectedVersion, secondExpectedVersion int64
		if len(expectedVersion) > 0 && expectedVersion[0] > 0 {
			firstExpectedVersion = expectedVersion[0]
		}
		if firstUser > secondUser {
			firstUser, secondUser = friendId, userId
			firstExpected, firstTarget = spec.otherExpected, spec.otherTarget
			secondExpected, secondTarget = spec.selfExpected, spec.selfTarget
			firstExpectedVersion = 0
			if len(expectedVersion) > 0 && expectedVersion[0] > 0 {
				secondExpectedVersion = expectedVersion[0]
			}
		}

		ok1, err := uc.store.UpdateStatusWithExpected(txCtx, firstUser, secondUser, firstExpected, firstTarget, firstExpectedVersion)
		if err != nil {
			logger.FromContext(txCtx).Error("UpdateStatusWithExpected first error", zap.Error(err))
			return friendshippb.ErrorServerBusy("服务繁忙")
		}
		if !ok1 {
			cur, queryErr := uc.store.FindByUserIdAndFriendId(txCtx, userId, friendId)
			if queryErr != nil || cur == nil {
				return spec.notFoundErr()
			}
			if len(expectedVersion) > 0 && expectedVersion[0] > 0 && cur.Version != expectedVersion[0] {
				return friendshippb.ErrorFriendshipConflict("好友状态已被并发修改或请求已过期")
			}
			return spec.invalidCurErr(cur)
		}

		ok2, err := uc.store.UpdateStatusWithExpected(txCtx, secondUser, firstUser, secondExpected, secondTarget, secondExpectedVersion)
		if err != nil {
			logger.FromContext(txCtx).Error("UpdateStatusWithExpected second error", zap.Error(err))
			return friendshippb.ErrorServerBusy("服务繁忙")
		}
		if !ok2 {
			theirFs, queryErr := uc.store.FindByUserIdAndFriendId(txCtx, friendId, userId)
			if queryErr != nil || theirFs == nil {
				return friendshippb.ErrorFriendNotFound("对方好友关系不存在")
			}
			return friendshippb.ErrorInvalidParam("%s", spec.otherInvalid)
		}

		if spec.afterUpdate != nil {
			return spec.afterUpdate(txCtx)
		}
		return nil
	})

	if err != nil {
		if kerrors.FromError(err).Code != 500 {
			return err
		}
		logger.FromContext(ctx).Error(spec.txErrLabel, zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (uc *FriendshipUsecase) UpdateRemark(ctx context.Context, userId, friendId, remark string) error {
	if userId == friendId {
		return friendshippb.ErrorCannotOperateSelf("不能给自己设置备注")
	}

	isFriend, err := uc.store.IsFriend(ctx, userId, friendId)
	if err != nil {
		logger.FromContext(ctx).Error("Check friend relationship error", zap.Error(err))
		return friendshippb.ErrorServerBusy("服务繁忙")
	}
	if !isFriend {
		return friendshippb.ErrorNotFriends("你们还不是好友")
	}

	if err := uc.store.UpdateRemark(ctx, userId, friendId, remark); err != nil {
		logger.FromContext(ctx).Error("Update remark error",
			zap.String("user_id", userId),
			zap.String("friend_id", friendId),
			zap.Error(err),
		)
		return friendshippb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (uc *FriendshipUsecase) EstablishFriendship(ctx context.Context, userId, friendId string) error {
	if userId == "" || friendId == "" || userId == friendId {
		return friendshippb.ErrorInvalidParam("参数错误")
	}

	if err := establishBidirectionalFriendship(ctx, uc.tx, uc.store, userId, friendId); err != nil {
		logger.FromContext(ctx).Error("EstablishFriendship transaction failed",
			zap.String("userId", userId),
			zap.String("friendId", friendId),
			zap.Error(err),
		)
		return friendshippb.ErrorServerBusy("服务繁忙")
	}

	return nil
}
