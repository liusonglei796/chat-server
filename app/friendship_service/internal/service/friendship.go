package service

import (
	"context"

	"github.com/go-kratos/kratos/v2/transport"

	friendshippb "chat_server/api/gen/friendship"
	"chat_server/app/friendship_service/internal/biz"
	"chat_server/internal/middleware"
	"chat_server/pkg/interceptor"
)

type FriendshipService struct {
	friendshippb.UnimplementedFriendshipServiceServer
	uc *biz.FriendshipUsecase
}

func NewFriendshipService(uc *biz.FriendshipUsecase) *FriendshipService {
	return &FriendshipService{uc: uc}
}

func requestHeader(ctx context.Context, key string) string {
	if tr, ok := transport.FromServerContext(ctx); ok && tr != nil {
		return tr.RequestHeader().Get(key)
	}
	return ""
}

func isHTTPTransport(ctx context.Context) bool {
	tr, ok := transport.FromServerContext(ctx)
	return ok && tr != nil && tr.Kind() == transport.KindHTTP
}

func extractTrustedUserID(ctx context.Context) string {
	return middleware.ExtractTrustedUserID(ctx)
}

func requireTrustedUserID(ctx context.Context) (string, error) {
	hasAuthorization := requestHeader(ctx, "Authorization") != ""
	trusted := extractTrustedUserID(ctx)
	if hasAuthorization && trusted == "" {
		return "", friendshippb.ErrorUnauthorized("登录状态无效，请重新登录")
	}
	if trusted == "" {
		return "", friendshippb.ErrorUnauthorized("请先登录")
	}
	return trusted, nil
}

func resolveUserID(ctx context.Context, explicit string) (string, error) {
	hasAuthorization := requestHeader(ctx, "Authorization") != ""
	trusted := extractTrustedUserID(ctx)
	if hasAuthorization && trusted == "" {
		return "", friendshippb.ErrorUnauthorized("登录状态无效，请重新登录")
	}
	if trusted != "" {
		if explicit != "" && explicit != trusted {
			return "", friendshippb.ErrorForbidden("操作者身份与登录用户不一致")
		}
		return trusted, nil
	}
	if isHTTPTransport(ctx) || explicit == "" {
		return "", friendshippb.ErrorUnauthorized("请先登录")
	}
	return explicit, nil
}

func (s *FriendshipService) GetFriendList(ctx context.Context, req *friendshippb.GetFriendListRequest) (*friendshippb.GetFriendListResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	page := int(req.Page)
	if page < 1 {
		page = 1
	}
	pageSize := int(req.PageSize)
	if pageSize < 1 {
		pageSize = 20
	}

	list, total, err := s.uc.GetFriendList(ctx, userId, page, pageSize)
	if err != nil {
		return nil, err
	}

	var rspList []*friendshippb.MyUserListRespond
	for _, v := range list {
		rspList = append(rspList, &friendshippb.MyUserListRespond{
			UserId:   v.UserId,
			UserName: v.UserName,
			Avatar:   v.Avatar,
		})
	}
	return &friendshippb.GetFriendListResponse{Total: total, List: rspList}, nil
}

func (s *FriendshipService) GetFriendInfo(ctx context.Context, req *friendshippb.GetFriendInfoRequest) (*friendshippb.GetFriendInfoResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	info, err := s.uc.GetFriendInfo(ctx, userId, req.FriendId)
	if err != nil {
		return nil, err
	}

	return &friendshippb.GetFriendInfoResponse{
		FriendId:        info.FriendId,
		FriendName:      info.FriendName,
		FriendAvatar:    info.FriendAvatar,
		FriendBirthday:  info.FriendBirthday,
		FriendEmail:     info.FriendEmail,
		FriendPhone:     info.FriendPhone,
		FriendGender:    int32(info.FriendGender),
		FriendSignature: info.FriendSignature,
		Remark:          info.Remark,
	}, nil
}

func (s *FriendshipService) DeleteFriend(ctx context.Context, req *friendshippb.DeleteFriendRequest) (*friendshippb.DeleteFriendResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	err = s.uc.DeleteFriend(ctx, userId, req.FriendId)
	return &friendshippb.DeleteFriendResponse{}, err
}

func (s *FriendshipService) BlockFriend(ctx context.Context, req *friendshippb.BlockFriendRequest) (*friendshippb.BlockFriendResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	err = s.uc.BlockFriend(ctx, userId, req.FriendId)
	return &friendshippb.BlockFriendResponse{}, err
}

func (s *FriendshipService) UnblockFriend(ctx context.Context, req *friendshippb.UnblockFriendRequest) (*friendshippb.UnblockFriendResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	err = s.uc.UnblockFriend(ctx, userId, req.FriendId)
	return &friendshippb.UnblockFriendResponse{}, err
}

func (s *FriendshipService) UpdateRemark(ctx context.Context, req *friendshippb.UpdateRemarkRequest) (*friendshippb.UpdateRemarkResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	err = s.uc.UpdateRemark(ctx, userId, req.FriendId, req.Remark)
	return &friendshippb.UpdateRemarkResponse{}, err
}

func (s *FriendshipService) CheckFriendship(ctx context.Context, req *friendshippb.CheckFriendshipRequest) (*friendshippb.CheckFriendshipResponse, error) {
	fs, err := s.uc.GetFriendshipStatus(ctx, req.UserId, req.FriendId)
	if err != nil {
		return nil, err
	}
	return &friendshippb.CheckFriendshipResponse{Status: int32(fs)}, nil
}

func (s *FriendshipService) ApplyFriend(ctx context.Context, req *friendshippb.ApplyFriendRequest) (*friendshippb.ApplyFriendResponse, error) {
	userId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	clientToken := req.ClientToken
	if clientToken == "" {
		clientToken = interceptor.GetIdempotencyKeyFromContext(ctx)
	}

	err = s.uc.ApplyFriend(ctx, userId, biz.ApplyFriendRequest{
		FriendId:    req.FriendId,
		Message:     req.Message,
		ClientToken: clientToken,
	})
	return &friendshippb.ApplyFriendResponse{}, err
}

func (s *FriendshipService) GetFriendApplyList(ctx context.Context, req *friendshippb.GetFriendApplyListRequest) (*friendshippb.GetFriendApplyListResponse, error) {
	userId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	page := int(req.Page)
	if page < 1 {
		page = 1
	}
	pageSize := int(req.PageSize)
	if pageSize < 1 {
		pageSize = 20
	}

	rsp, err := s.uc.GetFriendApplyList(ctx, userId, page, pageSize)
	if err != nil {
		return nil, err
	}

	var list []*friendshippb.FriendApplyListRespond
	for _, v := range rsp.List {
		list = append(list, &friendshippb.FriendApplyListRespond{
			ApplicantId:     v.ApplicantId,
			ApplicantName:   v.ApplicantName,
			ApplicantAvatar: v.ApplicantAvatar,
			Message:         v.Message,
		})
	}
	return &friendshippb.GetFriendApplyListResponse{Total: rsp.Total, List: list}, nil
}

func (s *FriendshipService) PassFriendApply(ctx context.Context, req *friendshippb.PassFriendApplyRequest) (*friendshippb.PassFriendApplyResponse, error) {
	userId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	err = s.uc.PassFriendApply(ctx, userId, req.ApplicantId)
	return &friendshippb.PassFriendApplyResponse{}, err
}

func (s *FriendshipService) RefuseFriendApply(ctx context.Context, req *friendshippb.RefuseFriendApplyRequest) (*friendshippb.RefuseFriendApplyResponse, error) {
	userId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	err = s.uc.RefuseFriendApply(ctx, userId, req.ApplicantId)
	return &friendshippb.RefuseFriendApplyResponse{}, err
}

func (s *FriendshipService) BlockFriendApply(ctx context.Context, req *friendshippb.BlockFriendApplyRequest) (*friendshippb.BlockFriendApplyResponse, error) {
	userId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	err = s.uc.BlockFriendApply(ctx, userId, req.ApplicantId)
	return &friendshippb.BlockFriendApplyResponse{}, err
}
