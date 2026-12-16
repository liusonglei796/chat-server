package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/go-kratos/kratos/v2/transport"

	messagepb "chat_server/api/gen/message"
	"chat_server/app/message_service/internal/biz"
	"chat_server/internal/middleware"
	"chat_server/pkg/interceptor"
)

func requestHeader(ctx context.Context, key string) string {
	if tr, ok := transport.FromServerContext(ctx); ok {
		return tr.RequestHeader().Get(key)
	}
	return ""
}

func extractTrustedUserID(ctx context.Context) string {
	return middleware.ExtractTrustedUserID(ctx)
}

const (
	defaultPageSize int32 = 20
	maxPageSize     int32 = 100
)

func normalizePageSize(pageSize int32) int32 {
	if pageSize < 1 || pageSize > maxPageSize {
		return defaultPageSize
	}
	return pageSize
}

func resolveSendID(ctx context.Context, requested string) (string, error) {
	hasAuthorization := requestHeader(ctx, "Authorization") != ""
	trusted := extractTrustedUserID(ctx)
	if hasAuthorization && trusted == "" {
		return "", messagepb.ErrorUnauthorized("登录状态无效，请重新登录")
	}
	if trusted != "" {
		if requested != "" && requested != trusted {
			return "", messagepb.ErrorForbidden("发送者身份与登录用户不一致")
		}
		return trusted, nil
	}
	if requested == "" {
		return "", messagepb.ErrorUnauthorized("请先登录")
	}
	return requested, nil
}

type MessageService struct {
	messagepb.UnimplementedMessageServiceServer
	msgUC     *biz.MessageUsecase
	sessionUC *biz.SessionUsecase
}

func NewMessageService(msgUC *biz.MessageUsecase, sessionUC *biz.SessionUsecase) *MessageService {
	return &MessageService{
		msgUC:     msgUC,
		sessionUC: sessionUC,
	}
}

func boolToInt32(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

func toPBUserSessionList(list []biz.UserSessionListRespond) []*messagepb.UserSessionListRespond {
	rspList := make([]*messagepb.UserSessionListRespond, 0, len(list))
	for _, v := range list {
		rspList = append(rspList, &messagepb.UserSessionListRespond{
			SessionId:       v.SessionId,
			Avatar:          v.Avatar,
			UserId:          v.UserId,
			Username:        v.Username,
			LastMessage:     v.LastMessage,
			LastMessageTime: v.LastMessageTime,
			LastMessageType: int32(v.LastMessageType),
			IsPinned:        boolToInt32(v.IsPinned),
		})
	}
	return rspList
}

func toPBGroupSessionList(list []biz.GroupSessionListRespond) []*messagepb.GroupSessionListRespond {
	rspList := make([]*messagepb.GroupSessionListRespond, 0, len(list))
	for _, v := range list {
		rspList = append(rspList, &messagepb.GroupSessionListRespond{
			SessionId:       v.SessionId,
			Avatar:          v.Avatar,
			GroupId:         v.GroupId,
			GroupName:       v.GroupName,
			LastMessage:     v.LastMessage,
			LastMessageTime: v.LastMessageTime,
			LastMessageType: int32(v.LastMessageType),
			IsPinned:        boolToInt32(v.IsPinned),
		})
	}
	return rspList
}

func toPBMessageList(list []biz.GetMessageListRespond, includeSeq bool) []*messagepb.GetMessageListRespond {
	rspList := make([]*messagepb.GetMessageListRespond, 0, len(list))
	for _, v := range list {
		fileSize, _ := strconv.ParseInt(v.FileSize, 10, 64)
		item := &messagepb.GetMessageListRespond{
			SendId:     v.SendId,
			SendName:   v.SendName,
			SendAvatar: v.SendAvatar,
			ReceiveId:  v.ReceiveId,
			Content:    v.Content,
			Url:        v.Url,
			Type:       int32(v.Type),
			FileType:   v.FileType,
			FileName:   v.FileName,
			FileSize:   fileSize,
			CreatedAt:  v.CreatedAt,
		}
		if includeSeq {
			item.SeqId = v.SeqId
		}
		rspList = append(rspList, item)
	}
	return rspList
}

func (s *MessageService) CheckOpenSessionAllowed(ctx context.Context, req *messagepb.CheckOpenSessionAllowedRequest) (*messagepb.CheckOpenSessionAllowedResponse, error) {
	sendId := req.SendId
	if sendId == "" {
		sendId = extractTrustedUserID(ctx)
	}
	if sendId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	receiveId := req.ReceiveId
	if receiveId == "" {
		receiveId = req.TargetId
	}
	if receiveId == "" {
		return nil, messagepb.ErrorInvalidParam("目标ID不能为空")
	}

	allowed, err := s.sessionUC.CheckOpenSessionAllowed(ctx, sendId, receiveId)
	return &messagepb.CheckOpenSessionAllowedResponse{Allowed: allowed}, err
}

func (s *MessageService) OpenSession(ctx context.Context, req *messagepb.OpenSessionRequest) (*messagepb.OpenSessionResponse, error) {
	sendId := req.SendId
	if sendId == "" {
		sendId = extractTrustedUserID(ctx)
	}
	if sendId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	allowed, err := s.sessionUC.CheckOpenSessionAllowed(ctx, sendId, req.ReceiveId)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, messagepb.ErrorForbidden("不允许发起会话")
	}

	clientToken := req.ClientToken
	if clientToken == "" {
		clientToken = interceptor.GetIdempotencyKeyFromContext(ctx)
	}

	sid, err := s.sessionUC.OpenSession(ctx, sendId, biz.OpenSessionRequest{
		ReceiveId:   req.ReceiveId,
		ClientToken: clientToken,
	})
	return &messagepb.OpenSessionResponse{SessionId: sid}, err
}

func (s *MessageService) CreateSession(ctx context.Context, req *messagepb.CreateSessionRequest) (*messagepb.CreateSessionResponse, error) {
	sid, err := s.sessionUC.CreateSession(ctx, req.SendId, req.ReceiveId)
	return &messagepb.CreateSessionResponse{SessionId: sid}, err
}

func (s *MessageService) CreateGroupSession(ctx context.Context, req *messagepb.CreateGroupSessionRequest) (*messagepb.CreateGroupSessionResponse, error) {
	sid, err := s.sessionUC.CreateGroupSession(ctx, req.GroupId, req.UserId, req.GroupName, req.GroupAvatar)
	if err != nil {
		return nil, err
	}
	return &messagepb.CreateGroupSessionResponse{SessionId: sid}, nil
}

func (s *MessageService) GetUserSessionListCursor(ctx context.Context, req *messagepb.GetUserSessionListCursorRequest) (*messagepb.GetUserSessionListCursorResponse, error) {
	ownerId := req.OwnerId
	if ownerId == "" {
		ownerId = extractTrustedUserID(ctx)
	}
	if ownerId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	pageSize := int(normalizePageSize(req.PageSize))

	list, next, more, err := s.sessionUC.GetUserSessionListCursor(ctx, ownerId, req.Cursor, pageSize)
	if err != nil {
		return nil, err
	}
	return &messagepb.GetUserSessionListCursorResponse{
		List:       toPBUserSessionList(list),
		NextCursor: next,
		HasMore:    more,
	}, nil
}

func (s *MessageService) GetGroupSessionListCursor(ctx context.Context, req *messagepb.GetGroupSessionListCursorRequest) (*messagepb.GetGroupSessionListCursorResponse, error) {
	ownerId := req.OwnerId
	if ownerId == "" {
		ownerId = extractTrustedUserID(ctx)
	}
	if ownerId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	pageSize := int(normalizePageSize(req.PageSize))

	list, next, more, err := s.sessionUC.GetGroupSessionListCursor(ctx, ownerId, req.Cursor, pageSize)
	if err != nil {
		return nil, err
	}
	return &messagepb.GetGroupSessionListCursorResponse{
		List:       toPBGroupSessionList(list),
		NextCursor: next,
		HasMore:    more,
	}, nil
}

func (s *MessageService) GetUserSessionList(ctx context.Context, req *messagepb.GetUserSessionListRequest) (*messagepb.GetUserSessionListResponse, error) {
	ownerId := req.OwnerId
	if ownerId == "" {
		ownerId = extractTrustedUserID(ctx)
	}
	if ownerId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}
	list, total, err := s.sessionUC.GetUserSessionList(ctx, ownerId, int(req.Page), int(req.PageSize))
	if err != nil {
		return nil, err
	}
	return &messagepb.GetUserSessionListResponse{
		Total: total,
		List:  toPBUserSessionList(list),
	}, nil
}

func (s *MessageService) GetGroupSessionList(ctx context.Context, req *messagepb.GetGroupSessionListRequest) (*messagepb.GetGroupSessionListResponse, error) {
	ownerId := req.OwnerId
	if ownerId == "" {
		ownerId = extractTrustedUserID(ctx)
	}
	if ownerId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}
	list, total, err := s.sessionUC.GetGroupSessionList(ctx, ownerId, int(req.Page), int(req.PageSize))
	if err != nil {
		return nil, err
	}
	return &messagepb.GetGroupSessionListResponse{
		Total: total,
		List:  toPBGroupSessionList(list),
	}, nil
}

func (s *MessageService) PinSession(ctx context.Context, req *messagepb.PinSessionRequest) (*messagepb.PinSessionResponse, error) {
	userId := req.UserId
	if userId == "" {
		userId = extractTrustedUserID(ctx)
	}
	if userId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	err := s.sessionUC.PinSession(ctx, userId, req.SessionId, req.IsPinned)
	return &messagepb.PinSessionResponse{}, err
}

func (s *MessageService) DeleteSession(ctx context.Context, req *messagepb.DeleteSessionRequest) (*messagepb.DeleteSessionResponse, error) {
	ownerId := req.OwnerId
	if ownerId == "" {
		ownerId = extractTrustedUserID(ctx)
	}
	if ownerId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	err := s.sessionUC.DeleteSession(ctx, ownerId, req.SessionId)
	return &messagepb.DeleteSessionResponse{}, err
}

func (s *MessageService) DeleteGroupMemberSessions(ctx context.Context, req *messagepb.DeleteGroupMemberSessionsRequest) (*messagepb.DeleteGroupMemberSessionsResponse, error) {
	err := s.sessionUC.DeleteGroupMemberSessions(ctx, req.GroupId, req.UserIds)
	return &messagepb.DeleteGroupMemberSessionsResponse{}, err
}

func (s *MessageService) DeleteFriendSessions(ctx context.Context, req *messagepb.DeleteFriendSessionsRequest) (*messagepb.DeleteFriendSessionsResponse, error) {
	err := s.sessionUC.DeleteFriendSessions(ctx, req.UserOneId, req.UserTwoId)
	return &messagepb.DeleteFriendSessionsResponse{}, err
}

func (s *MessageService) SendMessage(ctx context.Context, req *messagepb.SendMessageRequest) (*messagepb.SendMessageResponse, error) {
	clientMsgId := req.ClientMsgId
	if clientMsgId == "" {
		clientMsgId = interceptor.GetIdempotencyKeyFromContext(ctx)
	}

	sendId, err := resolveSendID(ctx, req.SendId)
	if err != nil {
		return nil, err
	}

	chatReq := biz.ChatMessageRequest{
		SessionId:   req.SessionId,
		Type:        int8(req.Type),
		Content:     req.Content,
		Url:         req.Url,
		SendId:      sendId,
		SendName:    req.SendName,
		SendAvatar:  req.SendAvatar,
		ReceiveId:   req.ReceiveId,
		FileSize:    req.FileSize,
		FileType:    req.FileType,
		FileName:    req.FileName,
		ClientMsgId: clientMsgId,
	}

	rsp, err := s.msgUC.SendMessage(ctx, chatReq)
	if err != nil {
		return nil, err
	}
	return &messagepb.SendMessageResponse{
		MessageUuid: rsp.MessageUuid,
		CreatedAt:   rsp.CreatedAt,
	}, nil
}

func (s *MessageService) GetMessages(ctx context.Context, req *messagepb.GetMessagesRequest) (*messagepb.GetMessagesResponse, error) {
	userId := req.RequesterId
	if userId == "" {
		userId = extractTrustedUserID(ctx)
	}
	if userId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	pageSize := normalizePageSize(req.PageSize)

	if strings.HasPrefix(req.Cursor, "after_seq:") {
		afterSeq, _ := strconv.ParseInt(strings.TrimPrefix(req.Cursor, "after_seq:"), 10, 64)
		sessionId := req.TargetId
		if !strings.HasPrefix(req.TargetId, "G") {
			sessionId = biz.ResolveSessionId(userId, req.TargetId)
		}
		list, err := s.msgUC.SyncMessages(ctx, userId, sessionId, afterSeq, int(pageSize))
		if err != nil {
			return nil, err
		}
		maxSeq := afterSeq
		for _, v := range list {
			if v.SeqId > maxSeq {
				maxSeq = v.SeqId
			}
		}
		rspList := toPBMessageList(list, true)
		return &messagepb.GetMessagesResponse{
			List:       rspList,
			NextCursor: fmt.Sprintf("after_seq:%d", maxSeq),
			HasMore:    len(rspList) >= int(pageSize),
		}, nil
	}

	if strings.HasPrefix(req.TargetId, "G") {
		rsp, err := s.GetGroupMessageListCursor(ctx, &messagepb.GetGroupMessageListCursorRequest{
			UserId:   userId,
			GroupId:  req.TargetId,
			Cursor:   req.Cursor,
			PageSize: pageSize,
		})
		if err != nil {
			return nil, err
		}
		return &messagepb.GetMessagesResponse{
			List:       rsp.List,
			NextCursor: rsp.NextCursor,
			HasMore:    rsp.HasMore,
		}, nil
	}

	rsp, err := s.GetMessageListCursor(ctx, &messagepb.GetMessageListCursorRequest{
		RequesterId: userId,
		PartnerId:   req.TargetId,
		Cursor:      req.Cursor,
		PageSize:    pageSize,
	})
	if err != nil {
		return nil, err
	}
	return &messagepb.GetMessagesResponse{
		List:       rsp.List,
		NextCursor: rsp.NextCursor,
		HasMore:    rsp.HasMore,
	}, nil
}

func (s *MessageService) GetMessageListCursor(ctx context.Context, req *messagepb.GetMessageListCursorRequest) (*messagepb.GetMessageListCursorResponse, error) {
	requesterId := req.RequesterId
	if requesterId == "" {
		requesterId = extractTrustedUserID(ctx)
	}
	if requesterId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	pageSize := int(normalizePageSize(req.PageSize))

	list, next, more, err := s.msgUC.GetMessageListCursor(ctx, requesterId, req.PartnerId, req.Cursor, pageSize)
	if err != nil {
		return nil, err
	}
	return &messagepb.GetMessageListCursorResponse{
		List:       toPBMessageList(list, true),
		NextCursor: next,
		HasMore:    more,
	}, nil
}

func (s *MessageService) GetGroupMessageListCursor(ctx context.Context, req *messagepb.GetGroupMessageListCursorRequest) (*messagepb.GetGroupMessageListCursorResponse, error) {
	userId := req.UserId
	if userId == "" {
		userId = extractTrustedUserID(ctx)
	}
	if userId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	pageSize := int(normalizePageSize(req.PageSize))

	list, next, more, err := s.msgUC.GetGroupMessageListCursor(ctx, userId, req.GroupId, req.Cursor, pageSize)
	if err != nil {
		return nil, err
	}
	return &messagepb.GetGroupMessageListCursorResponse{
		List:       toPBMessageList(list, true),
		NextCursor: next,
		HasMore:    more,
	}, nil
}

func (s *MessageService) GetMessageList(ctx context.Context, req *messagepb.GetMessageListRequest) (*messagepb.GetMessageListResponse, error) {
	list, total, err := s.msgUC.GetMessageList(ctx, req.RequesterId, req.PartnerId, int(req.Page), int(req.PageSize))
	if err != nil {
		return nil, err
	}
	return &messagepb.GetMessageListResponse{
		Total: total,
		List:  toPBMessageList(list, false),
	}, nil
}

func (s *MessageService) GetGroupMessageList(ctx context.Context, req *messagepb.GetGroupMessageListRequest) (*messagepb.GetGroupMessageListResponse, error) {
	list, total, err := s.msgUC.GetGroupMessageList(ctx, req.UserId, req.GroupId, int(req.Page), int(req.PageSize))
	if err != nil {
		return nil, err
	}
	return &messagepb.GetGroupMessageListResponse{
		Total: total,
		List:  toPBMessageList(list, false),
	}, nil
}

func (s *MessageService) RecallMessage(ctx context.Context, req *messagepb.RecallMessageRequest) (*messagepb.RecallMessageResponse, error) {
	userId := req.UserId
	if userId == "" {
		userId = extractTrustedUserID(ctx)
	}
	if userId == "" {
		return nil, messagepb.ErrorUnauthorized("请先登录")
	}

	err := s.msgUC.RecallMessage(ctx, userId, biz.RecallMessageRequest{MessageUuid: req.MessageUuid})
	return &messagepb.RecallMessageResponse{}, err
}
