package biz

import (
	"context"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	friendshippb "chat_server/api/gen/friendship"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/logger"
	"chat_server/pkg/enum/friendship/friendship_status"
	"chat_server/pkg/enum/user/user_status"
)

func (uc *FriendshipUsecase) GetFriendList(ctx context.Context, userId string, page, pageSize int) ([]FriendItem, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	friendships, total, err := uc.store.FindFriendsByUserId(ctx, userId, page, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("Find friendship list error", zap.Error(err))
		return nil, 0, friendshippb.ErrorServerBusy("服务繁忙")
	}

	if len(friendships) == 0 {
		return []FriendItem{}, total, nil
	}

	friendIds := make([]string, 0, len(friendships))
	for _, fs := range friendships {
		friendIds = append(friendIds, fs.FriendId)
	}
	userList, err := grpc_client.BatchGetPublicUserInfo(ctx, friendIds)
	if err != nil {
		logger.FromContext(ctx).Error("batch get friends info via grpc error", zap.Error(err))
		return []FriendItem{}, total, friendshippb.ErrorServerBusy("服务繁忙")
	}
	userMap := make(map[string]*userpb.PublicUserInfo, len(userList))
	for _, u := range userList {
		userMap[u.Uuid] = u
	}

	userListRsp := make([]FriendItem, 0, len(friendships))
	for _, fs := range friendships {
		if u, ok := userMap[fs.FriendId]; ok {
			userListRsp = append(userListRsp, FriendItem{
				UserId:   fs.FriendId,
				UserName: u.Nickname,
				Avatar:   u.Avatar,
			})
		}
	}

	return userListRsp, total, nil
}

func (uc *FriendshipUsecase) GetFriendInfo(ctx context.Context, userId, friendId string) (FriendInfo, error) {
	if len(friendId) == 0 {
		return FriendInfo{}, friendshippb.ErrorInvalidParam("好友ID不能为空")
	}

	isFriend, err := uc.store.IsFriend(ctx, userId, friendId)
	if err != nil {
		logger.FromContext(ctx).Error("Check friend relationship error", zap.Error(err))
		return FriendInfo{}, friendshippb.ErrorServerBusy("服务繁忙")
	}
	if !isFriend {
		return FriendInfo{}, friendshippb.ErrorNotFriends("你们还不是好友")
	}

	friendStatusRsp, err := grpc_client.UserClient.GetUserStatus(ctx, &userpb.GetUserStatusRequest{UserId: friendId})
	if err != nil {
		if userpb.IsUserNotFound(err) || status.Code(err) == codes.NotFound {
			return FriendInfo{}, friendshippb.ErrorUserNotFound("该用户不存在")
		}
		logger.FromContext(ctx).Error("Get friend status error", zap.String("friendId", friendId), zap.Error(err))
		return FriendInfo{}, friendshippb.ErrorServerBusy("服务繁忙")
	}
	if int8(friendStatusRsp.Status) == user_status.DISABLE {
		return FriendInfo{}, friendshippb.ErrorInvalidParam("该用户处于禁用状态")
	}

	userInfo, err := grpc_client.GetPublicUserInfo(ctx, friendId)
	if err != nil {
		if userpb.IsUserNotFound(err) || status.Code(err) == codes.NotFound {
			return FriendInfo{}, friendshippb.ErrorUserNotFound("该用户不存在")
		}
		logger.FromContext(ctx).Error("get friend info via grpc error", zap.String("friendId", friendId), zap.Error(err))
		return FriendInfo{}, friendshippb.ErrorServerBusy("服务繁忙")
	}

	var remark string
	fs, err := uc.store.FindByUserIdAndFriendId(ctx, userId, friendId)
	if err == nil {
		remark = fs.Remark
	}

	return FriendInfo{
		FriendId:        userInfo.Uuid,
		FriendName:      userInfo.Nickname,
		FriendAvatar:    userInfo.Avatar,
		FriendBirthday:  userInfo.Birthday,
		FriendGender:    int8(userInfo.Gender),
		FriendSignature: userInfo.Signature,
		Remark:          remark,
	}, nil
}

func (uc *FriendshipUsecase) GetFriendshipStatus(ctx context.Context, userId, friendId string) (int8, error) {
	senderFs, err := uc.store.FindByUserIdAndFriendId(ctx, userId, friendId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return 0, nil
		}
		logger.FromContext(ctx).Error("query sender friendship error", zap.Error(err))
		return 0, friendshippb.ErrorServerBusy("服务繁忙")
	}

	recipientFs, err := uc.store.FindByUserIdAndFriendId(ctx, friendId, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return 4, nil
		}
		logger.FromContext(ctx).Error("query recipient friendship error", zap.Error(err))
		return 0, friendshippb.ErrorServerBusy("服务繁忙")
	}

	if recipientFs.Status == friendship_status.BLOCKED || senderFs.Status == friendship_status.BLOCKED_BY {
		return 3, nil
	}

	if senderFs.Status == friendship_status.BLOCKED {
		return 2, nil
	}

	return 1, nil
}
