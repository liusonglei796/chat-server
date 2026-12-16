package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	grouppb "chat_server/api/gen/group"
	messagepb "chat_server/api/gen/message"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/connroute"
	grpcinfra "chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/logger"
	snowflakeinfra "chat_server/internal/infra/snowflake"
	"chat_server/pkg/enum/user/user_status"
	"chat_server/pkg/event"
)

type SessionUsecase struct {
	sessionStore SessionStore
	messageStore MessageStore
	idempStore   idempotency.Store
}

func NewSessionUsecase(
	sessionStore SessionStore,
	messageStore MessageStore,
	idempStore idempotency.Store,
) *SessionUsecase {
	return &SessionUsecase{
		sessionStore: sessionStore,
		messageStore: messageStore,
		idempStore:   idempStore,
	}
}

func (s *SessionUsecase) CreateSession(ctx context.Context, sendId, receiveId string) (string, error) {
	existingSession, err := s.sessionStore.FindBySendIdAndReceiveId(ctx, sendId, receiveId)
	if err != nil {
		if !kerrors.IsNotFound(err) && !messagepb.IsSessionNotFound(err) {
			logger.FromContext(ctx).Error("查询已有会话失败",
				zap.String("send_id", sendId),
				zap.String("receive_id", receiveId),
				zap.Error(err),
			)
			return "", messagepb.ErrorServerBusy("服务繁忙")
		}
	} else {
		logger.FromContext(ctx).Info("会话已存在，返回已有会话",
			zap.String("send_id", sendId),
			zap.String("receive_id", receiveId),
			zap.String("session_id", existingSession.Uuid),
		)
		return existingSession.Uuid, nil
	}

	sendStatus, err := grpcinfra.GetUserStatus(ctx, sendId)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			logger.FromContext(ctx).Warn("发送用户不存在",
				zap.String("send_id", sendId),
				zap.String("operation", "create_session"),
			)
			return "", messagepb.ErrorUserNotFound("发送用户不存在")
		}
		logger.FromContext(ctx).Error("查询发送用户失败",
			zap.String("send_id", sendId),
			zap.Error(err),
		)
		return "", messagepb.ErrorServerBusy("服务繁忙")
	}
	if sendStatus == user_status.DISABLE {
		logger.FromContext(ctx).Warn("发送用户已被禁用",
			zap.String("send_id", sendId),
			zap.String("operation", "create_session"),
		)
		return "", messagepb.ErrorForbidden("您的账号已被禁用，无法发起会话")
	}

	var session Session
	session.Uuid = fmt.Sprintf("S%s", snowflakeinfra.GenerateIDString())
	session.SendId = sendId
	session.ReceiveId = receiveId
	session.CreatedAt = time.Now()

	if receiveId[0] == 'U' {
		recvStatus, err := grpcinfra.GetUserStatus(ctx, receiveId)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				logger.FromContext(ctx).Warn("接收用户不存在",
					zap.String("send_id", sendId),
					zap.String("receive_id", receiveId),
					zap.String("operation", "create_session"),
				)
				return "", messagepb.ErrorUserNotFound("接收用户不存在")
			}
			logger.FromContext(ctx).Error("查询接收用户失败",
				zap.String("send_id", sendId),
				zap.String("receive_id", receiveId),
				zap.Error(err),
			)
			return "", messagepb.ErrorServerBusy("服务繁忙")
		}
		if recvStatus == user_status.DISABLE {
			logger.FromContext(ctx).Warn("接收用户已被禁用",
				zap.String("send_id", sendId),
				zap.String("receive_id", receiveId),
			)
			return "", messagepb.ErrorForbidden("该用户已被禁用，无法发起会话")
		}

		isFriend, err := grpcinfra.CheckFriendshipStatus(ctx, sendId, receiveId)
		if err != nil {
			logger.FromContext(ctx).Error("Check friend relationship error", zap.Error(err))
			return "", messagepb.ErrorServerBusy("服务繁忙")
		}
		if isFriend != 1 {
			return "", messagepb.ErrorForbidden("你们还不是好友")
		}
	} else {
		_, err := grpcinfra.GetGroupDetail(ctx, sendId, receiveId)
		if err != nil {
			logger.FromContext(ctx).Error("query group via grpc error", zap.Error(err))
			return "", err
		}
	}

	if err = s.sessionStore.CreateSession(ctx, &session); err != nil {
		if isDuplicateKeyError(err) {
			if existing, queryErr := s.sessionStore.FindBySendIdAndReceiveIdUnscoped(ctx, sendId, receiveId); queryErr == nil && existing != nil {
				return existing.Uuid, nil
			}
		}
		logger.FromContext(ctx).Error("创建会话失败",
			zap.String("send_id", sendId),
			zap.String("receive_id", receiveId),
			zap.String("session_id", session.Uuid),
			zap.Error(err),
		)
		return "", messagepb.ErrorServerBusy("服务繁忙")
	}

	logger.FromContext(ctx).Info("会话创建成功",
		zap.String("send_id", sendId),
		zap.String("receive_id", receiveId),
		zap.String("session_id", session.Uuid),
	)

	return session.Uuid, nil
}

func (s *SessionUsecase) CheckOpenSessionAllowed(ctx context.Context, sendId, receiveId string) (bool, error) {
	if len(receiveId) == 0 {
		return false, messagepb.ErrorInvalidParam("接收方ID不能为空")
	}

	if receiveId[0] == 'U' {
		fsStatus, err := grpcinfra.CheckFriendshipStatus(ctx, sendId, receiveId)
		if err != nil {
			logger.FromContext(ctx).Error("查询好友关系失败",
				zap.String("send_id", sendId),
				zap.String("receive_id", receiveId),
				zap.Error(err),
			)
			return false, messagepb.ErrorServerBusy("服务繁忙")
		}
		switch fsStatus {
		case 0:
			return false, messagepb.ErrorForbidden("你们还不是好友，无法发起会话")
		case 2:
			return false, messagepb.ErrorInvalidParam("已拉黑对方，先解除拉黑状态才能发起会话")
		case 3:
			return false, messagepb.ErrorInvalidParam("已被对方拉黑，无法发起会话")
		case 4:
			return false, messagepb.ErrorForbidden("对方开启了朋友验证，你还不是他（她）朋友")
		}
	} else if receiveId[0] == 'G' {
		isMember, err := grpcinfra.CheckGroupMember(ctx, receiveId, sendId)
		if err != nil {
			logger.FromContext(ctx).Error("查询群成员关系失败",
				zap.String("send_id", sendId),
				zap.String("receive_id", receiveId),
				zap.Error(err),
			)
			return false, messagepb.ErrorServerBusy("服务繁忙")
		}
		if !isMember {
			return false, messagepb.ErrorForbidden("你不是该群成员，无法发起会话")
		}
	} else {
		return false, messagepb.ErrorInvalidParam("无效的接收方ID格式")
	}

	if err := s.checkTargetStatus(ctx, sendId, receiveId); err != nil {
		logger.FromContext(ctx).Warn("接收方状态不可用",
			zap.String("send_id", sendId),
			zap.String("receive_id", receiveId),
			zap.Error(err),
		)
		return false, err
	}

	return true, nil
}

func (s *SessionUsecase) checkTargetStatus(ctx context.Context, sendId, targetId string) error {
	if len(targetId) == 0 {
		return messagepb.ErrorInvalidParam("目标ID为空")
	}

	if targetId[0] == 'U' {
		userStatus, err := grpcinfra.GetUserStatus(ctx, targetId)
		if err != nil {
			if kerrors.IsNotFound(err) || status.Code(err) == codes.NotFound {
				return messagepb.ErrorUserNotFound("对方用户不存在")
			}
			return messagepb.ErrorServerBusy("服务繁忙")
		}
		if userStatus == user_status.DISABLE {
			return messagepb.ErrorForbidden("对方已被禁用，无法发起会话")
		}
		return nil
	}

	if targetId[0] == 'G' {
		if _, err := grpcinfra.GetGroupDetail(ctx, sendId, targetId); err != nil {
			return err
		}
		return nil
	}

	return messagepb.ErrorInvalidParam("无效的目标ID格式")
}

func (s *SessionUsecase) OpenSession(ctx context.Context, sendId string, req OpenSessionRequest) (string, error) {
	action := func(execCtx context.Context) (string, error) {
		session, err := s.sessionStore.FindBySendIdAndReceiveId(execCtx, sendId, req.ReceiveId)
		if err != nil {
			if kerrors.IsNotFound(err) || messagepb.IsSessionNotFound(err) {
				logger.FromContext(execCtx).Info("会话没有找到，将新建会话")
				return s.CreateSession(execCtx, sendId, req.ReceiveId)
			}
			logger.FromContext(execCtx).Error("service error", zap.Error(err))
			return "", messagepb.ErrorServerBusy("服务繁忙")
		}

		return session.Uuid, nil
	}

	if req.ClientToken != "" && s.idempStore != nil {
		type openSessionResp struct {
			SessionID string `json:"session_id"`
		}
		res, isReplay, err := idempotency.ExecuteJSON(ctx, s.idempStore, sendId, "OpenSession", req.ClientToken, func(execCtx context.Context) (*openSessionResp, error) {
			sid, aErr := action(execCtx)
			if aErr != nil {
				return nil, aErr
			}
			return &openSessionResp{SessionID: sid}, nil
		})
		if err != nil {
			return "", err
		}
		if res == nil {
			return "", messagepb.ErrorServerBusy("服务繁忙")
		}
		if isReplay {
			logger.FromContext(ctx).Info("命中打开会话持久化幂等表回放，直接返回会话ID",
				zap.String("send_id", sendId),
				zap.String("receive_id", req.ReceiveId),
				zap.String("session_id", res.SessionID),
			)
		}
		return res.SessionID, nil
	}

	return action(ctx)
}

func (s *SessionUsecase) GetUserSessionList(ctx context.Context, ownerId string, page, pageSize int) ([]UserSessionListRespond, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	sessionList, total, err := s.sessionStore.FindBySendIdAndTypePaged(ctx, ownerId, "U", page, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return nil, 0, messagepb.ErrorServerBusy("服务繁忙")
	}

	return s.hydrateUserSessions(ctx, sessionList), total, nil
}

func (s *SessionUsecase) GetGroupSessionList(ctx context.Context, ownerId string, page, pageSize int) ([]GroupSessionListRespond, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	sessionList, total, err := s.sessionStore.FindBySendIdAndTypePaged(ctx, ownerId, "G", page, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return nil, 0, messagepb.ErrorServerBusy("服务繁忙")
	}

	return s.hydrateGroupSessions(ctx, ownerId, sessionList), total, nil
}

func (s *SessionUsecase) GetUserSessionListCursor(ctx context.Context, ownerId, cursor string, pageSize int) ([]UserSessionListRespond, string, bool, error) {
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	result, err := s.sessionStore.FindBySendIdAndTypeCursor(ctx, ownerId, "U", cursor, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return nil, "", false, messagepb.ErrorServerBusy("服务繁忙")
	}

	return s.hydrateUserSessions(ctx, result.Sessions), result.NextCursor, result.HasMore, nil
}

func (s *SessionUsecase) GetGroupSessionListCursor(ctx context.Context, ownerId, cursor string, pageSize int) ([]GroupSessionListRespond, string, bool, error) {
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	result, err := s.sessionStore.FindBySendIdAndTypeCursor(ctx, ownerId, "G", cursor, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("service error", zap.Error(err))
		return nil, "", false, messagepb.ErrorServerBusy("服务繁忙")
	}

	return s.hydrateGroupSessions(ctx, ownerId, result.Sessions), result.NextCursor, result.HasMore, nil
}

func (s *SessionUsecase) hydrateUserSessions(ctx context.Context, sessions []Session) []UserSessionListRespond {
	userIds := make([]string, 0, len(sessions))
	for _, sess := range sessions {
		userIds = append(userIds, sess.ReceiveId)
	}

	userMap := make(map[string]*userpb.PublicUserInfo)
	if len(userIds) > 0 {
		if users, err := grpcinfra.BatchGetPublicUserInfo(ctx, userIds); err == nil {
			for _, u := range users {
				userMap[u.Uuid] = u
			}
		} else {
			logger.FromContext(ctx).Warn("hydrateUserSessions: BatchGetPublicUserInfo failed", zap.Error(err))
		}
	}

	rsp := make([]UserSessionListRespond, 0, len(sessions))
	for _, sess := range sessions {
		var lastMessageTime string
		if sess.LastMessageAt.Valid {
			lastMessageTime = sess.LastMessageAt.Time.Format("2006-01-02 15:04:05")
		}

		var username, avatar string
		if u, ok := userMap[sess.ReceiveId]; ok {
			username = u.Nickname
			avatar = u.Avatar
		}

		rsp = append(rsp, UserSessionListRespond{
			SessionId:       sess.Uuid,
			Avatar:          avatar,
			UserId:          sess.ReceiveId,
			Username:        username,
			LastMessage:     sess.LastMessage,
			LastMessageTime: lastMessageTime,
			LastMessageType: sess.LastMessageType,
			LastSeqId:       sess.LastSeqId,
			IsPinned:        sess.IsPinned,
		})
	}
	return rsp
}

func (s *SessionUsecase) hydrateGroupSessions(ctx context.Context, ownerId string, sessions []Session) []GroupSessionListRespond {
	groupMap := make(map[string]*grouppb.GetGroupDetailResponse)
	for _, sess := range sessions {
		if _, exists := groupMap[sess.ReceiveId]; !exists {
			if gDetail, err := grpcinfra.GetGroupDetail(ctx, ownerId, sess.ReceiveId); err == nil && gDetail != nil {
				groupMap[sess.ReceiveId] = gDetail
			} else {
				logger.FromContext(ctx).Warn("hydrateGroupSessions: GetGroupDetail failed", zap.String("groupId", sess.ReceiveId), zap.Error(err))
			}
		}
	}

	rsp := make([]GroupSessionListRespond, 0, len(sessions))
	for _, sess := range sessions {
		var lastMessageTime string
		if sess.LastMessageAt.Valid {
			lastMessageTime = sess.LastMessageAt.Time.Format("2006-01-02 15:04:05")
		}

		var groupName, avatar string
		if g, ok := groupMap[sess.ReceiveId]; ok {
			groupName = g.GroupName
			avatar = g.GroupAvatar
		}

		rsp = append(rsp, GroupSessionListRespond{
			SessionId:       sess.Uuid,
			Avatar:          avatar,
			GroupId:         sess.ReceiveId,
			GroupName:       groupName,
			LastMessage:     sess.LastMessage,
			LastMessageTime: lastMessageTime,
			LastMessageType: sess.LastMessageType,
			LastSeqId:       sess.LastSeqId,
			IsPinned:        sess.IsPinned,
		})
	}
	return rsp
}

func (s *SessionUsecase) DeleteSession(ctx context.Context, ownerId, sessionId string) error {
	session, err := s.sessionStore.FindByUuid(ctx, sessionId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		logger.FromContext(ctx).Error("查询会话失败", zap.String("session_id", sessionId), zap.Error(err))
		return messagepb.ErrorServerBusy("服务繁忙")
	}
	if session.SendId != ownerId {
		return messagepb.ErrorForbidden("无权删除该会话")
	}

	if err := s.sessionStore.SoftDeleteByUuids(ctx, []string{sessionId}); err != nil {
		logger.FromContext(ctx).Error("删除会话失败",
			zap.String("owner_id", ownerId),
			zap.String("session_id", sessionId),
			zap.Error(err),
		)
		return messagepb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func (s *SessionUsecase) PinSession(ctx context.Context, userId, sessionId string, isPinned bool) error {
	session, err := s.sessionStore.FindByUuid(ctx, sessionId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return messagepb.ErrorSessionNotFound("会话不存在")
		}
		logger.FromContext(ctx).Error("查询会话失败", zap.String("session_id", sessionId), zap.Error(err))
		return messagepb.ErrorServerBusy("服务繁忙")
	}
	if session.SendId != userId {
		return messagepb.ErrorForbidden("无权操作该会话")
	}

	if err := s.sessionStore.UpdatePinStatus(ctx, sessionId, isPinned); err != nil {
		logger.FromContext(ctx).Error("更新会话置顶状态失败",
			zap.String("session_id", sessionId),
			zap.Bool("is_pinned", isPinned),
			zap.Error(err),
		)
		return messagepb.ErrorServerBusy("服务繁忙")
	}

	return nil
}

func deleteGroupMemberSessions(ctx context.Context, store SessionStore, groupId string, userIds []string) error {
	if len(userIds) == 0 {
		return nil
	}
	uuids := make([]string, 0, len(userIds))
	for _, uid := range userIds {
		if sess, err := store.FindBySendIdAndReceiveId(ctx, uid, groupId); err == nil && sess != nil {
			uuids = append(uuids, sess.Uuid)
		}
	}
	if len(uuids) == 0 {
		return nil
	}
	return store.SoftDeleteByUuids(ctx, uuids)
}

func deleteFriendSessions(ctx context.Context, store SessionStore, userOneId, userTwoId string) error {
	uuids := make([]string, 0, 2)
	if sess, err := store.FindBySendIdAndReceiveId(ctx, userOneId, userTwoId); err == nil && sess != nil {
		uuids = append(uuids, sess.Uuid)
	}
	if sess, err := store.FindBySendIdAndReceiveId(ctx, userTwoId, userOneId); err == nil && sess != nil {
		uuids = append(uuids, sess.Uuid)
	}
	if len(uuids) == 0 {
		return nil
	}
	return store.SoftDeleteByUuids(ctx, uuids)
}

func (s *SessionUsecase) DeleteGroupMemberSessions(ctx context.Context, groupId string, userIds []string) error {
	return deleteGroupMemberSessions(ctx, s.sessionStore, groupId, userIds)
}

func (s *SessionUsecase) CreateGroupSession(ctx context.Context, groupId, userId, groupName, groupAvatar string) (string, error) {
	existing, err := s.sessionStore.FindBySendIdAndReceiveId(ctx, userId, groupId)
	if err == nil && existing != nil {
		return existing.Uuid, nil
	}
	sess := Session{
		Uuid:      "S" + snowflakeinfra.GenerateIDString(),
		SendId:    userId,
		ReceiveId: groupId,
	}
	if err := s.sessionStore.CreateSession(ctx, &sess); err != nil {
		if isDuplicateKeyError(err) {
			if existing, qErr := s.sessionStore.FindBySendIdAndReceiveIdUnscoped(ctx, userId, groupId); qErr == nil && existing != nil {
				return existing.Uuid, nil
			}
		}
		return "", err
	}
	return sess.Uuid, nil
}

func (s *SessionUsecase) DeleteFriendSessions(ctx context.Context, userOneId, userTwoId string) error {
	return deleteFriendSessions(ctx, s.sessionStore, userOneId, userTwoId)
}

type SessionEventHandler struct {
	sessionStore SessionStore
	connRouter   *connroute.Router
}

func NewSessionEventHandler(sessionStore SessionStore, routeStore connroute.Store) *SessionEventHandler {
	return &SessionEventHandler{
		sessionStore: sessionStore,
		connRouter:   connroute.New(routeStore),
	}
}

func (h *SessionEventHandler) pushNotice(ctx context.Context, userId, prefix string, noticeData map[string]interface{}) {
	if !h.connRouter.Enabled() {
		return
	}
	connAddr, err := h.connRouter.Lookup(ctx, userId)
	if err != nil || connAddr == "" {
		return
	}
	msgUuid := prefix + "_" + snowflakeinfra.GenerateIDString()
	noticeBytes, _ := json.Marshal(noticeData)
	_ = grpcinfra.PushToConnector(ctx, connAddr, userId, msgUuid, noticeBytes)
}

func (h *SessionEventHandler) Handle(ctx context.Context, eventType string, payload []byte) error {
	switch eventType {
	case event.EventGroupCreated:
		var e event.GroupCreatedEvent
		if err := json.Unmarshal(payload, &e); err != nil {
			return err
		}
		if err := h.createGroupSession(ctx, e.GroupId, e.OwnerId); err != nil {
			return err
		}
		h.pushNotice(ctx, e.OwnerId, "GRP_CREATE", map[string]interface{}{
			"type":       "system",
			"event":      "group_created",
			"group_id":   e.GroupId,
			"group_name": e.GroupName,
		})
		return nil

	case event.EventGroupJoined:
		var e event.GroupJoinedEvent
		if err := json.Unmarshal(payload, &e); err != nil {
			return err
		}
		if err := h.createGroupSession(ctx, e.GroupId, e.UserId); err != nil {
			return err
		}
		h.pushNotice(ctx, e.UserId, "GRP_JOIN", map[string]interface{}{
			"type":       "system",
			"event":      "group_joined",
			"group_id":   e.GroupId,
			"group_name": e.GroupName,
		})
		return nil

	case event.EventGroupDismissed:
		var e event.GroupDismissedEvent
		if err := json.Unmarshal(payload, &e); err != nil {
			return err
		}
		if err := h.sessionStore.SoftDeleteByUsers(ctx, []string{e.GroupId}); err != nil {
			return err
		}
		return nil

	case event.EventFriendBlocked:
		var e event.FriendBlockedEvent
		if err := json.Unmarshal(payload, &e); err != nil {
			return err
		}
		if err := deleteFriendSessions(ctx, h.sessionStore, e.UserId, e.FriendId); err != nil {
			return err
		}
		h.pushNotice(ctx, e.FriendId, "BLOCK", map[string]interface{}{
			"type":      "system",
			"event":     "friend_blocked",
			"user_id":   e.UserId,
			"friend_id": e.FriendId,
		})
		return nil

	case event.EventFriendDeleted:
		var e event.FriendDeletedEvent
		if err := json.Unmarshal(payload, &e); err != nil {
			return err
		}
		return h.softDeleteSingleFriendSession(ctx, e.UserId, e.FriendId)

	case event.EventGroupMemberRemoved:
		var e event.GroupMemberRemovedEvent
		if err := json.Unmarshal(payload, &e); err != nil {
			return err
		}
		if err := deleteGroupMemberSessions(ctx, h.sessionStore, e.GroupId, e.MemberUuids); err != nil {
			return err
		}
		for _, uid := range e.MemberUuids {
			h.pushNotice(ctx, uid, "KICK", map[string]interface{}{
				"type":     "system",
				"event":    "kicked_from_group",
				"group_id": e.GroupId,
				"content":  "你已被管理员移出该群",
			})
		}
		return nil

	case event.EventGroupMemberLeft:
		var e event.GroupMemberLeftEvent
		if err := json.Unmarshal(payload, &e); err != nil {
			return err
		}
		if err := deleteGroupMemberSessions(ctx, h.sessionStore, e.GroupId, []string{e.UserId}); err != nil {
			return err
		}
		h.pushNotice(ctx, e.UserId, "LEFT", map[string]interface{}{
			"type":     "system",
			"event":    "left_group",
			"group_id": e.GroupId,
			"content":  "你已退出该群",
		})
		return nil
	}
	return nil
}

func (h *SessionEventHandler) softDeleteSingleFriendSession(ctx context.Context, userId, friendId string) error {
	if sess, err := h.sessionStore.FindBySendIdAndReceiveId(ctx, userId, friendId); err == nil && sess != nil {
		return h.sessionStore.SoftDeleteByUuids(ctx, []string{sess.Uuid})
	}
	return nil
}

func (h *SessionEventHandler) createGroupSession(ctx context.Context, groupId, userId string) error {
	existing, err := h.sessionStore.FindBySendIdAndReceiveId(ctx, userId, groupId)
	if err == nil && existing != nil {
		return nil
	}
	if !strings.HasPrefix(groupId, "G") {
		return nil
	}
	sess := Session{
		Uuid:      "S" + snowflakeinfra.GenerateIDString(),
		SendId:    userId,
		ReceiveId: groupId,
	}
	return h.sessionStore.CreateSession(ctx, &sess)
}
