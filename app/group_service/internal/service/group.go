package service

import (
	"context"

	"github.com/go-kratos/kratos/v2/transport"

	grouppb "chat_server/api/gen/group"
	"chat_server/app/group_service/internal/biz"
	"chat_server/internal/middleware"
	"chat_server/pkg/interceptor"
)

type GroupService struct {
	grouppb.UnimplementedGroupServiceServer
	uc *biz.GroupUsecase
}

func NewGroupService(uc *biz.GroupUsecase) *GroupService {
	return &GroupService{uc: uc}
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
		return "", grouppb.ErrorUnauthorized("登录状态无效，请重新登录")
	}
	if trusted == "" {
		return "", grouppb.ErrorUnauthorized("请先登录")
	}
	return trusted, nil
}

func resolveUserID(ctx context.Context, explicit string) (string, error) {
	hasAuthorization := requestHeader(ctx, "Authorization") != ""
	trusted := extractTrustedUserID(ctx)
	if hasAuthorization && trusted == "" {
		return "", grouppb.ErrorUnauthorized("登录状态无效，请重新登录")
	}
	if trusted != "" {
		if explicit != "" && explicit != trusted {
			return "", grouppb.ErrorForbidden("操作者身份与登录用户不一致")
		}
		return trusted, nil
	}
	if isHTTPTransport(ctx) || explicit == "" {
		return "", grouppb.ErrorUnauthorized("请先登录")
	}
	return explicit, nil
}

func normalizePagination(reqPage, reqPageSize int32) (int, int) {
	page := int(reqPage)
	if page < 1 {
		page = 1
	}
	pageSize := int(reqPageSize)
	if pageSize < 1 {
		pageSize = 20
	}
	return page, pageSize
}

func mapGroupListRespond(list []biz.MyGroupListRespond) []*grouppb.MyGroupListRespond {
	rspList := make([]*grouppb.MyGroupListRespond, 0, len(list))
	for _, v := range list {
		rspList = append(rspList, &grouppb.MyGroupListRespond{
			GroupId:   v.GroupId,
			GroupName: v.GroupName,
			Avatar:    v.Avatar,
		})
	}
	return rspList
}

func (s *GroupService) CreateGroup(ctx context.Context, req *grouppb.CreateGroupRequest) (*grouppb.CreateGroupResponse, error) {
	ownerId, err := resolveUserID(ctx, req.OwnerId)
	if err != nil {
		return nil, err
	}

	clientToken := req.ClientToken
	if clientToken == "" {
		clientToken = interceptor.GetIdempotencyKeyFromContext(ctx)
	}

	groupID, err := s.uc.CreateGroup(ctx, ownerId, biz.CreateGroupRequest{
		Name:        req.Name,
		Notice:      req.Notice,
		AddMode:     int8(req.AddMode),
		Avatar:      req.Avatar,
		ClientToken: clientToken,
	})
	if err != nil {
		return nil, err
	}
	return &grouppb.CreateGroupResponse{GroupId: groupID}, nil
}

func (s *GroupService) LoadMyGroup(ctx context.Context, req *grouppb.LoadMyGroupRequest) (*grouppb.LoadMyGroupResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	page, pageSize := normalizePagination(req.Page, req.PageSize)
	list, total, err := s.uc.LoadMyGroup(ctx, userId, page, pageSize)
	if err != nil {
		return nil, err
	}

	return &grouppb.LoadMyGroupResponse{Total: total, List: mapGroupListRespond(list)}, nil
}

func (s *GroupService) GetGroupListByMember(ctx context.Context, req *grouppb.GetGroupListByMemberRequest) (*grouppb.GetGroupListByMemberResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	page, pageSize := normalizePagination(req.Page, req.PageSize)
	list, total, err := s.uc.GetGroupListByMember(ctx, userId, page, pageSize)
	if err != nil {
		return nil, err
	}

	return &grouppb.GetGroupListByMemberResponse{Total: total, List: mapGroupListRespond(list)}, nil
}

func (s *GroupService) CheckGroupAddMode(ctx context.Context, req *grouppb.CheckGroupAddModeRequest) (*grouppb.CheckGroupAddModeResponse, error) {
	addMode, err := s.uc.CheckGroupAddMode(ctx, req.GroupId)
	if err != nil {
		return nil, err
	}
	return &grouppb.CheckGroupAddModeResponse{AddMode: int32(addMode)}, nil
}

func (s *GroupService) LeaveGroup(ctx context.Context, req *grouppb.LeaveGroupRequest) (*grouppb.LeaveGroupResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	err = s.uc.LeaveGroup(ctx, userId, req.GroupId)
	return &grouppb.LeaveGroupResponse{}, err
}

func (s *GroupService) DismissGroup(ctx context.Context, req *grouppb.DismissGroupRequest) (*grouppb.DismissGroupResponse, error) {
	operatorId, err := resolveUserID(ctx, req.OperatorId)
	if err != nil {
		return nil, err
	}

	err = s.uc.DismissGroup(ctx, operatorId, req.GroupId)
	return &grouppb.DismissGroupResponse{}, err
}

func (s *GroupService) UpdateGroupInfo(ctx context.Context, req *grouppb.UpdateGroupInfoRequest) (*grouppb.UpdateGroupInfoResponse, error) {
	operatorId, err := resolveUserID(ctx, req.OperatorId)
	if err != nil {
		return nil, err
	}

	updateReq := biz.UpdateGroupInfoRequest{
		Uuid: req.Uuid,
	}
	if req.Name != nil {
		updateReq.Name = req.Name
	}
	if req.Notice != nil {
		updateReq.Notice = req.Notice
	}
	if req.AddMode != nil {
		v := int8(*req.AddMode)
		updateReq.AddMode = &v
	}
	if req.Avatar != nil {
		updateReq.Avatar = req.Avatar
	}

	err = s.uc.UpdateGroupInfo(ctx, operatorId, updateReq)
	return &grouppb.UpdateGroupInfoResponse{}, err
}

func (s *GroupService) GetGroupMemberList(ctx context.Context, req *grouppb.GetGroupMemberListRequest) (*grouppb.GetGroupMemberListResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	page, pageSize := normalizePagination(req.Page, req.PageSize)
	list, total, err := s.uc.GetGroupMemberList(ctx, userId, req.GroupId, page, pageSize)
	if err != nil {
		return nil, err
	}

	var rspList []*grouppb.GetGroupMemberListRespond
	for _, v := range list {
		rspList = append(rspList, &grouppb.GetGroupMemberListRespond{
			UserId:   v.UserId,
			Nickname: v.Nickname,
			Avatar:   v.Avatar,
		})
	}
	return &grouppb.GetGroupMemberListResponse{Total: total, List: rspList}, nil
}

func (s *GroupService) RemoveGroupMembers(ctx context.Context, req *grouppb.RemoveGroupMembersRequest) (*grouppb.RemoveGroupMembersResponse, error) {
	operatorId, err := resolveUserID(ctx, req.OperatorId)
	if err != nil {
		return nil, err
	}

	err = s.uc.RemoveGroupMembers(ctx, operatorId, biz.RemoveGroupMembersRequest{
		GroupId:  req.GroupId,
		UuidList: req.UuidList,
	})
	return &grouppb.RemoveGroupMembersResponse{}, err
}

func (s *GroupService) GetGroupDetail(ctx context.Context, req *grouppb.GetGroupDetailRequest) (*grouppb.GetGroupDetailResponse, error) {
	userId, err := resolveUserID(ctx, req.UserId)
	if err != nil {
		return nil, err
	}

	detail, err := s.uc.GetGroupDetail(ctx, userId, req.GroupId)
	if err != nil {
		return nil, err
	}

	return &grouppb.GetGroupDetailResponse{
		GroupId:     detail.GroupId,
		GroupName:   detail.GroupName,
		GroupAvatar: detail.GroupAvatar,
		GroupNotice: detail.GroupNotice,
		MemberCnt:   int32(detail.MemberCnt),
		OwnerId:     detail.OwnerId,
		AddMode:     int32(detail.AddMode),
	}, nil
}

func (s *GroupService) MuteMember(ctx context.Context, req *grouppb.MuteMemberRequest) (*grouppb.MuteMemberResponse, error) {
	operatorId, err := resolveUserID(ctx, req.OperatorId)
	if err != nil {
		return nil, err
	}

	err = s.uc.MuteMember(ctx, operatorId, biz.MuteMemberRequest{
		GroupId:  req.GroupId,
		UserId:   req.UserId,
		Duration: int(req.Duration),
	})
	return &grouppb.MuteMemberResponse{}, err
}

func (s *GroupService) CheckGroupMember(ctx context.Context, req *grouppb.CheckGroupMemberRequest) (*grouppb.CheckGroupMemberResponse, error) {
	isMember, err := s.uc.IsGroupMember(ctx, req.GroupId, req.UserId)
	if err != nil {
		return nil, err
	}
	return &grouppb.CheckGroupMemberResponse{IsMember: isMember}, nil
}

func (s *GroupService) ListGroupMemberIds(ctx context.Context, req *grouppb.ListGroupMemberIdsRequest) (*grouppb.ListGroupMemberIdsResponse, error) {
	ids, err := s.uc.ListGroupMemberIds(ctx, req.GroupId)
	if err != nil {
		return nil, err
	}
	return &grouppb.ListGroupMemberIdsResponse{UserIds: ids}, nil
}

func (s *GroupService) ApplyGroup(ctx context.Context, req *grouppb.ApplyGroupRequest) (*grouppb.ApplyGroupResponse, error) {
	userId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	clientToken := req.ClientToken
	if clientToken == "" {
		clientToken = interceptor.GetIdempotencyKeyFromContext(ctx)
	}

	err = s.uc.ApplyGroup(ctx, userId, biz.ApplyGroupRequest{
		GroupId:     req.GroupId,
		Message:     req.Message,
		ClientToken: clientToken,
	})
	return &grouppb.ApplyGroupResponse{}, err
}

func (s *GroupService) GetGroupApplyList(ctx context.Context, req *grouppb.GetGroupApplyListRequest) (*grouppb.GetGroupApplyListResponse, error) {
	operatorId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	page, pageSize := normalizePagination(req.Page, req.PageSize)
	rsp, err := s.uc.GetGroupApplyList(ctx, operatorId, req.GroupId, page, pageSize)
	if err != nil {
		return nil, err
	}

	var list []*grouppb.GroupApplyListRespond
	for _, v := range rsp.List {
		list = append(list, &grouppb.GroupApplyListRespond{
			ApplicantId:     v.ApplicantId,
			ApplicantName:   v.ApplicantName,
			ApplicantAvatar: v.ApplicantAvatar,
			Message:         v.Message,
		})
	}
	return &grouppb.GetGroupApplyListResponse{Total: rsp.Total, List: list}, nil
}

func (s *GroupService) PassGroupApply(ctx context.Context, req *grouppb.PassGroupApplyRequest) (*grouppb.PassGroupApplyResponse, error) {
	operatorId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	err = s.uc.PassGroupApply(ctx, operatorId, req.GroupId, req.ApplicantId)
	return &grouppb.PassGroupApplyResponse{}, err
}

func (s *GroupService) RefuseGroupApply(ctx context.Context, req *grouppb.RefuseGroupApplyRequest) (*grouppb.RefuseGroupApplyResponse, error) {
	operatorId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	err = s.uc.RefuseGroupApply(ctx, operatorId, req.GroupId, req.ApplicantId)
	return &grouppb.RefuseGroupApplyResponse{}, err
}

func (s *GroupService) BlockGroupApply(ctx context.Context, req *grouppb.BlockGroupApplyRequest) (*grouppb.BlockGroupApplyResponse, error) {
	operatorId, err := requireTrustedUserID(ctx)
	if err != nil {
		return nil, err
	}

	err = s.uc.BlockGroupApply(ctx, operatorId, req.GroupId, req.ApplicantId)
	return &grouppb.BlockGroupApplyResponse{}, err
}
