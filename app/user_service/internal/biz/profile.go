package biz

import (
	"context"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"

	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/logger"
)

func (u *UserUsecase) UpdateUserInfo(ctx context.Context, userId string, updateReq UpdateUserInfoRequest) error {
	user, err := u.store.FindByUuid(ctx, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return userpb.ErrorUserNotFound("用户不存在")
		}
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return userpb.ErrorServerBusy("服务繁忙")
	}
	expectedVersion := user.Version
	if updateReq.Version != nil && *updateReq.Version > 0 {
		if user.Version != *updateReq.Version {
			return userpb.ErrorUserConflict("用户信息已被修改，请刷新后重试")
		}
		expectedVersion = *updateReq.Version
	}

	if updateReq.Email != nil {
		user.Email = *updateReq.Email
	}
	if updateReq.Nickname != nil {
		user.Nickname = *updateReq.Nickname
	}
	if updateReq.Birthday != nil {
		user.Birthday = *updateReq.Birthday
	}
	if updateReq.Signature != nil {
		user.Signature = *updateReq.Signature
	}
	if updateReq.Avatar != nil {
		user.Avatar = *updateReq.Avatar
	}

	ok, err := u.store.UpdateUserInfoWithVersion(ctx, user, expectedVersion)
	if err != nil {
		logger.FromContext(ctx).Error("更新用户信息事务失败", zap.String("userId", userId), zap.Error(err))
		return userpb.ErrorServerBusy("服务繁忙")
	}
	if !ok {
		return userpb.ErrorUserConflict("用户信息已被修改，请刷新后重试")
	}

	return nil
}

func (u *UserUsecase) GetUserInfo(ctx context.Context, requesterId, targetId string) (*GetUserInfoRespond, error) {
	if requesterId != targetId {
		return nil, userpb.ErrorForbidden("无权查看他人详细信息")
	}

	user, err := u.store.FindByUuid(ctx, targetId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil, userpb.ErrorUserNotFound("用户不存在")
		}
		return nil, err
	}
	return &GetUserInfoRespond{
		Uuid:      user.Uuid,
		Telephone: user.Telephone,
		Nickname:  user.Nickname,
		Avatar:    user.Avatar,
		Birthday:  user.Birthday,
		Email:     user.Email,
		Gender:    user.Gender,
		Signature: user.Signature,
		CreatedAt: user.CreatedAt.Format("2006-01-02 15:04:05"),
		IsAdmin:   user.IsAdmin,
		Status:    user.Status,
		Version:   user.Version,
	}, nil
}

func (u *UserUsecase) GetPublicUserInfo(ctx context.Context, targetId string) (*PublicUserInfoRespond, error) {
	user, err := u.store.FindByUuid(ctx, targetId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil, userpb.ErrorUserNotFound("用户不存在")
		}
		return nil, err
	}
	return &PublicUserInfoRespond{
		Uuid:      user.Uuid,
		Nickname:  user.Nickname,
		Avatar:    user.Avatar,
		Gender:    user.Gender,
		Birthday:  user.Birthday,
		Signature: user.Signature,
	}, nil
}

func (u *UserUsecase) BatchGetPublicUserInfo(ctx context.Context, userIds []string) ([]PublicUserInfoRespond, error) {
	if len(userIds) == 0 {
		return []PublicUserInfoRespond{}, nil
	}
	userList, err := u.store.FindByUuids(ctx, userIds)
	if err != nil {
		logger.FromContext(ctx).Error("batch find users error", zap.Error(err))
		return nil, userpb.ErrorServerBusy("服务繁忙")
	}
	rsp := make([]PublicUserInfoRespond, 0, len(userList))
	for _, usr := range userList {
		rsp = append(rsp, PublicUserInfoRespond{
			Uuid:      usr.Uuid,
			Nickname:  usr.Nickname,
			Avatar:    usr.Avatar,
			Gender:    usr.Gender,
			Birthday:  usr.Birthday,
			Signature: usr.Signature,
		})
	}
	return rsp, nil
}

func (u *UserUsecase) GetUserStatus(ctx context.Context, userId string) (int8, error) {
	user, err := u.store.FindByUuid(ctx, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return 0, userpb.ErrorUserNotFound("用户不存在")
		}
		return 0, userpb.ErrorServerBusy("服务繁忙")
	}
	return user.Status, nil
}
