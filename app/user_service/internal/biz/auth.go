package biz

import (
	"context"
	"errors"
	"fmt"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"

	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/jwt"
	"chat_server/internal/infra/logger"
	"chat_server/internal/infra/snowflake"
	"chat_server/pkg/constants"
	"chat_server/pkg/enum/user/user_status"
)

func (u *UserUsecase) buildLoginResponse(ctx context.Context, user *UserInfo, clientIP string) (*LoginRespond, error) {
	if user.Status == user_status.DISABLE {
		return nil, userpb.ErrorUserDisabled("该账号已被禁用，请联系管理员")
	}

	refreshToken, tokenID, err := jwt.GenerateRefreshToken(user.Uuid)
	if err != nil {
		logger.FromContext(ctx).Error("生成 Refresh Token 失败", zap.Error(err))
		return nil, userpb.ErrorServerBusy("服务繁忙")
	}

	accessToken, err := jwt.GenerateAccessTokenWithID(user.Uuid, user.IsAdmin == 1, tokenID)
	if err != nil {
		logger.FromContext(ctx).Error("生成 Access Token 失败", zap.Error(err))
		return nil, userpb.ErrorServerBusy("服务繁忙")
	}

	if u.tokenStore != nil {
		now := time.Now()
		tok := &UserToken{
			UserUuid:         user.Uuid,
			AccessToken:      accessToken,
			RefreshTokenID:   tokenID,
			AccessExpiresAt:  now.Add(time.Duration(constants.SSO_TOKEN_EXPIRY_HOURS) * time.Hour),
			RefreshExpiresAt: now.Add(time.Duration(constants.REFRESH_TOKEN_EXPIRY_HOURS) * time.Hour),
		}
		if err := u.tokenStore.Upsert(ctx, tok); err != nil {
			logger.FromContext(ctx).Error("持久化用户登录态 Token 到 MySQL 失败", zap.String("userId", user.Uuid), zap.Error(err))
			return nil, userpb.ErrorServerBusy("服务繁忙")
		}
	}

	loginRsp := &LoginRespond{
		Uuid:         user.Uuid,
		Telephone:    user.Telephone,
		Nickname:     user.Nickname,
		Email:        user.Email,
		Avatar:       user.Avatar,
		Gender:       user.Gender,
		Birthday:     user.Birthday,
		Signature:    user.Signature,
		IsAdmin:      user.IsAdmin,
		Status:       user.Status,
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
	}
	year, month, day := user.CreatedAt.Date()
	loginRsp.CreatedAt = fmt.Sprintf("%d.%d.%d", year, month, day)

	return loginRsp, nil
}

func (u *UserUsecase) Login(ctx context.Context, loginReq LoginRequest, clientIP string) (*LoginRespond, error) {
	user, err := u.store.FindByNickname(ctx, loginReq.Username)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil, userpb.ErrorUserNotFound("用户不存在")
		}
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return nil, userpb.ErrorServerBusy("服务繁忙")
	}
	if !user.CheckPassword(loginReq.Password) {
		return nil, userpb.ErrorInvalidPassword("密码不正确，请重试")
	}

	return u.buildLoginResponse(ctx, user, clientIP)
}

func (u *UserUsecase) Register(ctx context.Context, registerReq RegisterRequest, clientIP string) (*RegisterRespond, error) {
	action := func(c context.Context) (*RegisterRespond, error) {
		existing, err := u.store.FindByNickname(c, registerReq.Username)
		if err == nil && existing != nil {
			return nil, userpb.ErrorUserAlreadyExists("用户名已被占用")
		}

		uuid := "U" + snowflake.GenerateIDString()

		user := &UserInfo{
			Uuid:      uuid,
			Nickname:  registerReq.Username,
			Telephone: "",
			IsAdmin:   0,
			Status:    0,
		}
		if err := user.SetPassword(registerReq.Password); err != nil {
			logger.FromContext(c).Error("密码加密失败", zap.Error(err))
			return nil, userpb.ErrorServerBusy("服务繁忙")
		}

		if err := u.store.CreateUser(c, user); err != nil {
			if errors.Is(err, ErrDuplicateKey) {
				return nil, userpb.ErrorUserAlreadyExists("用户名已被占用")
			}
			logger.FromContext(c).Error("创建用户失败", zap.Error(err))
			return nil, userpb.ErrorServerBusy("服务繁忙")
		}

		return &RegisterRespond{
			Uuid:      user.Uuid,
			Nickname:  user.Nickname,
			Telephone: user.Telephone,
			Avatar:    user.Avatar,
			Email:     user.Email,
			Gender:    user.Gender,
			Birthday:  user.Birthday,
			Signature: user.Signature,
			CreatedAt: user.CreatedAt.Format("2006-01-02 15:04:05"),
			IsAdmin:   user.IsAdmin,
			Status:    user.Status,
		}, nil
	}

	if registerReq.ClientToken != "" && u.idempStore != nil {
		rsp, isReplay, err := idempotency.ExecuteJSON(ctx, u.idempStore, registerReq.Username, "Register", registerReq.ClientToken, action)
		if isReplay && rsp != nil {
			logger.FromContext(ctx).Info("命中用户注册持久化幂等表回放，直接返回已创建用户实体", zap.String("userId", rsp.Uuid), zap.String("username", registerReq.Username))
		}
		return rsp, err
	}

	return action(ctx)
}

func (u *UserUsecase) Logout(ctx context.Context, userId string) error {
	return u.LogoutSession(ctx, userId, "")
}

func (u *UserUsecase) LogoutSession(ctx context.Context, userId, tokenID string) error {
	if u.tokenStore != nil {
		var err error
		if tokenID != "" {
			err = u.tokenStore.DeleteByUserUuidAndTokenID(ctx, userId, tokenID)
		} else {
			err = u.tokenStore.DeleteByUserUuid(ctx, userId)
		}
		if err != nil {
			logger.FromContext(ctx).Error("删除用户登录态 Token 记录失败", zap.String("userId", userId), zap.Error(err))
			return userpb.ErrorServerBusy("服务繁忙")
		}
	}
	return nil
}

func (u *UserUsecase) KickUser(ctx context.Context, userId string) error {
	_, err := u.store.FindByUuid(ctx, userId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return userpb.ErrorUserNotFound("用户不存在")
		}
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return userpb.ErrorServerBusy("服务繁忙")
	}

	if u.tokenStore != nil {
		if err := u.tokenStore.DeleteByUserUuid(ctx, userId); err != nil {
			logger.FromContext(ctx).Error("删除用户登录态 Token 记录失败", zap.String("userId", userId), zap.Error(err))
			return userpb.ErrorServerBusy("服务繁忙")
		}
	}

	return nil
}

type AuthUsecase struct {
	tokenStore TokenStore
	userStore  Store
}

func NewAuthUsecase(tokenStore TokenStore, userStore Store) *AuthUsecase {
	return &AuthUsecase{
		tokenStore: tokenStore,
		userStore:  userStore,
	}
}

func (s *AuthUsecase) ValidateTokenID(ctx context.Context, userID, tokenID string) (bool, error) {
	if s.tokenStore == nil {
		return true, nil
	}
	tok, err := s.tokenStore.FindByUserUuid(ctx, userID)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if tok == nil || tok.RefreshTokenID == "" {
		return false, nil
	}
	if !tok.RefreshExpiresAt.IsZero() && time.Now().After(tok.RefreshExpiresAt) {
		return false, nil
	}
	return tok.RefreshTokenID == tokenID, nil
}

func (s *AuthUsecase) GetUserIsAdmin(ctx context.Context, userID string) (bool, error) {
	user, err := s.userStore.FindByUuid(ctx, userID)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return false, userpb.ErrorUserNotFound("用户不存在")
		}
		return false, err
	}
	return user.IsAdmin == 1, nil
}
