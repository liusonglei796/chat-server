package service

import (
	"context"

	userpb "chat_server/api/gen/user"
	"chat_server/app/user_service/internal/biz"
)

type UserService struct {
	userpb.UnimplementedUserServiceServer
	uc *biz.UserUsecase
}

func NewUserService(uc *biz.UserUsecase) *UserService {
	return &UserService{uc: uc}
}

func (s *UserService) UpdateUserInfo(ctx context.Context, req *userpb.UpdateUserInfoRequest) (*userpb.UpdateUserInfoResponse, error) {
	userId := req.UserId
	if userId == "" {
		userId = extractTrustedUserID(ctx)
	}
	if userId == "" {
		return nil, userpb.ErrorUnauthorized("请先登录")
	}

	updateReq := biz.UpdateUserInfoRequest{
		Email:     req.Email,
		Nickname:  req.Nickname,
		Birthday:  req.Birthday,
		Signature: req.Signature,
		Avatar:    req.Avatar,
	}

	if err := s.uc.UpdateUserInfo(ctx, userId, updateReq); err != nil {
		return nil, err
	}
	return &userpb.UpdateUserInfoResponse{}, nil
}

func (s *UserService) GetUserInfo(ctx context.Context, req *userpb.GetUserInfoRequest) (*userpb.GetUserInfoResponse, error) {
	requesterId := req.RequesterId
	if requesterId == "" {
		requesterId = extractTrustedUserID(ctx)
	}
	if requesterId == "" {
		return nil, userpb.ErrorUnauthorized("请先登录")
	}

	targetId := req.TargetId
	if targetId == "" {
		targetId = requesterId
	}

	info, err := s.uc.GetUserInfo(ctx, requesterId, targetId)
	if err != nil {
		return nil, err
	}

	return &userpb.GetUserInfoResponse{
		Uuid:      info.Uuid,
		Telephone: info.Telephone,
		Nickname:  info.Nickname,
		Avatar:    info.Avatar,
		Birthday:  info.Birthday,
		Email:     info.Email,
		Gender:    int32(info.Gender),
		Signature: info.Signature,
		CreatedAt: info.CreatedAt,
		IsAdmin:   int32(info.IsAdmin),
		Status:    int32(info.Status),
	}, nil
}

func (s *UserService) GetPublicUserInfo(ctx context.Context, req *userpb.GetPublicUserInfoRequest) (*userpb.GetPublicUserInfoResponse, error) {
	info, err := s.uc.GetPublicUserInfo(ctx, req.TargetId)
	if err != nil {
		return nil, err
	}
	return &userpb.GetPublicUserInfoResponse{
		Uuid:      info.Uuid,
		Nickname:  info.Nickname,
		Avatar:    info.Avatar,
		Gender:    int32(info.Gender),
		Birthday:  info.Birthday,
		Signature: info.Signature,
	}, nil
}

func (s *UserService) BatchGetPublicUserInfo(ctx context.Context, req *userpb.BatchGetPublicUserInfoRequest) (*userpb.BatchGetPublicUserInfoResponse, error) {
	infoList, err := s.uc.BatchGetPublicUserInfo(ctx, req.UserIds)
	if err != nil {
		return nil, err
	}
	users := make([]*userpb.PublicUserInfo, 0, len(infoList))
	for _, info := range infoList {
		users = append(users, &userpb.PublicUserInfo{
			Uuid:      info.Uuid,
			Nickname:  info.Nickname,
			Avatar:    info.Avatar,
			Gender:    int32(info.Gender),
			Birthday:  info.Birthday,
			Signature: info.Signature,
		})
	}
	return &userpb.BatchGetPublicUserInfoResponse{Users: users}, nil
}

func (s *UserService) GetUserStatus(ctx context.Context, req *userpb.GetUserStatusRequest) (*userpb.GetUserStatusResponse, error) {
	userStatus, err := s.uc.GetUserStatus(ctx, req.UserId)
	if err != nil {
		return nil, err
	}
	return &userpb.GetUserStatusResponse{Status: int32(userStatus)}, nil
}

func (s *UserService) KickUser(ctx context.Context, req *userpb.KickUserRequest) (*userpb.KickUserResponse, error) {
	if err := s.uc.KickUser(ctx, req.UserId); err != nil {
		return nil, err
	}
	return &userpb.KickUserResponse{}, nil
}
