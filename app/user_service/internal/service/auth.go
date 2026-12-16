package service

import (
	"context"

	authpb "chat_server/api/gen/auth"
	userpb "chat_server/api/gen/user"
	"chat_server/app/user_service/internal/biz"
	"chat_server/pkg/interceptor"
)

type AuthService struct {
	authpb.UnimplementedAuthServiceServer
	uc     *biz.AuthUsecase
	userUc *biz.UserUsecase
}

func NewAuthService(uc *biz.AuthUsecase, userUc *biz.UserUsecase) *AuthService {
	return &AuthService{uc: uc, userUc: userUc}
}

func (s *AuthService) Login(ctx context.Context, req *authpb.LoginRequest) (*authpb.LoginResponse, error) {
	clientIp := req.ClientIp
	if clientIp == "" {
		clientIp = extractClientIP(ctx)
	}

	loginReq := biz.LoginRequest{
		Username: req.Username,
		Password: req.Password,
	}

	rsp, err := s.userUc.Login(ctx, loginReq, clientIp)
	if err != nil {
		return nil, err
	}

	return buildLoginResponse(rsp), nil
}

func (s *AuthService) Register(ctx context.Context, req *authpb.RegisterRequest) (*authpb.RegisterResponse, error) {
	clientIp := req.ClientIp
	if clientIp == "" {
		clientIp = extractClientIP(ctx)
	}

	clientToken := req.ClientToken
	if clientToken == "" {
		clientToken = interceptor.GetIdempotencyKeyFromContext(ctx)
	}

	regReq := biz.RegisterRequest{
		Username:    req.Username,
		Password:    req.Password,
		ClientToken: clientToken,
	}

	rsp, err := s.userUc.Register(ctx, regReq, clientIp)
	if err != nil {
		return nil, err
	}

	return buildRegisterResponse(rsp), nil
}

func (s *AuthService) Logout(ctx context.Context, req *authpb.LogoutRequest) (*authpb.LogoutResponse, error) {
	userId := req.UserId
	if userId == "" {
		userId = extractTrustedUserID(ctx)
	}
	if userId == "" {
		return nil, userpb.ErrorUnauthorized("请先登录")
	}

	if err := s.userUc.LogoutSession(ctx, userId, extractTrustedTokenID(ctx)); err != nil {
		return nil, err
	}
	return &authpb.LogoutResponse{}, nil
}

func (s *AuthService) ValidateTokenID(ctx context.Context, req *authpb.ValidateTokenIDRequest) (*authpb.ValidateTokenIDResponse, error) {
	valid, err := s.uc.ValidateTokenID(ctx, req.UserId, req.TokenId)
	if err != nil {
		return nil, err
	}
	return &authpb.ValidateTokenIDResponse{IsValid: valid}, nil
}

func (s *AuthService) GetUserIsAdmin(ctx context.Context, req *authpb.GetUserIsAdminRequest) (*authpb.GetUserIsAdminResponse, error) {
	isAdmin, err := s.uc.GetUserIsAdmin(ctx, req.UserId)
	if err != nil {
		return nil, err
	}
	return &authpb.GetUserIsAdminResponse{IsAdmin: isAdmin}, nil
}

func buildLoginResponse(rsp *biz.LoginRespond) *authpb.LoginResponse {
	return &authpb.LoginResponse{
		Uuid:         rsp.Uuid,
		Telephone:    rsp.Telephone,
		Nickname:     rsp.Nickname,
		Email:        rsp.Email,
		Avatar:       rsp.Avatar,
		Gender:       int32(rsp.Gender),
		Birthday:     rsp.Birthday,
		Signature:    rsp.Signature,
		IsAdmin:      int32(rsp.IsAdmin),
		Status:       int32(rsp.Status),
		AccessToken:  rsp.AccessToken,
		RefreshToken: rsp.RefreshToken,
		CreatedAt:    rsp.CreatedAt,
	}
}

func buildRegisterResponse(rsp *biz.RegisterRespond) *authpb.RegisterResponse {
	return &authpb.RegisterResponse{
		Uuid:      rsp.Uuid,
		Telephone: rsp.Telephone,
		Nickname:  rsp.Nickname,
		Email:     rsp.Email,
		Avatar:    rsp.Avatar,
		Gender:    int32(rsp.Gender),
		Birthday:  rsp.Birthday,
		Signature: rsp.Signature,
		IsAdmin:   int32(rsp.IsAdmin),
		Status:    int32(rsp.Status),
		CreatedAt: rsp.CreatedAt,
	}
}
