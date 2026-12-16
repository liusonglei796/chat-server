package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"

	messagepb "chat_server/api/gen/message"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/connroute"
	grpcinfra "chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/logger"
	snowflakeinfra "chat_server/internal/infra/snowflake"
	msgtype "chat_server/pkg/enum/message/message_type"
	"chat_server/pkg/enum/user/user_status"
	"chat_server/pkg/interceptor"
)

const (
	defaultGroupFanoutConcurrency = 200
	groupMemberLookupConcurrency  = 10
)

type MessageUsecase struct {
	messageStore     MessageStore
	sessionStore     SessionStore
	connRouter       *connroute.Router
	idempStore       idempotency.Store
	groupFanout      *GroupFanout
	pushRecallNotify func(messageUuid, receiveId string)
	pushToConnector  func(ctx context.Context, connAddr, targetUserId, messageUuid string, payload []byte) error
}

func NewMessageUsecase(
	messageStore MessageStore,
	sessionStore SessionStore,
	routeStore connroute.Store,
	idempStore idempotency.Store,
) *MessageUsecase {
	m := &MessageUsecase{
		messageStore: messageStore,
		sessionStore: sessionStore,
		connRouter:   connroute.New(routeStore),
		idempStore:   idempStore,
		groupFanout:  NewGroupFanout(routeStore),
	}
	m.pushRecallNotify = m.PushRecallNotify
	return m
}

func (m *MessageUsecase) SetPushRecallNotify(notify func(messageUuid, receiveId string)) {
	m.pushRecallNotify = notify
}

func (m *MessageUsecase) ensureGroupFanout() *GroupFanout {
	if m.groupFanout == nil {
		f := NewGroupFanout(nil)
		if m.connRouter != nil {
			f.connRouter = m.connRouter
		}
		m.groupFanout = f
	}
	return m.groupFanout
}

func ResolveNextCursor(messages []Message) string {
	if len(messages) == 0 {
		return ""
	}
	lastMsg := messages[len(messages)-1]
	if lastMsg.SeqId > 0 {
		return strconv.FormatInt(lastMsg.SeqId, 10)
	}
	return ""
}

func (m *MessageUsecase) GetMessageList(ctx context.Context, requesterId, partnerId string, page, pageSize int) ([]GetMessageListRespond, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	fsStatus, err := grpcinfra.CheckFriendshipStatus(ctx, requesterId, partnerId)
	if err != nil {
		logger.FromContext(ctx).Error("check friendship via grpc error", zap.Error(err))
		return nil, 0, messagepb.ErrorServerBusy("服务繁忙")
	}
	if fsStatus != 1 {
		return nil, 0, messagepb.ErrorForbidden("你们不是好友，无法查看聊天记录")
	}

	userOneId := requesterId
	if userOneId > partnerId {
		userOneId, partnerId = partnerId, userOneId
	}

	messageList, total, err := m.messageStore.FindByUserIdsPaged(ctx, userOneId, partnerId, page, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("find messages by user ids error", zap.Error(err))
		return nil, 0, messagepb.ErrorServerBusy("服务繁忙")
	}

	return m.hydrateMessages(ctx, messageList), total, nil
}

func (m *MessageUsecase) GetGroupMessageList(ctx context.Context, userId, groupId string, page, pageSize int) ([]GetMessageListRespond, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	_, err := m.sessionStore.FindBySendIdAndReceiveId(ctx, userId, groupId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil, 0, messagepb.ErrorForbidden("您没有该群的会话记录")
		}
		logger.FromContext(ctx).Error("Find session error", zap.Error(err))
		return nil, 0, messagepb.ErrorServerBusy("服务繁忙")
	}

	messageList, total, err := m.messageStore.FindByGroupIdPaged(ctx, groupId, page, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("find group messages error", zap.Error(err))
		return nil, 0, messagepb.ErrorServerBusy("服务繁忙")
	}

	return m.hydrateMessages(ctx, messageList), total, nil
}

func ResolveSessionId(sendId, receiveId string) string {
	if strings.HasPrefix(receiveId, "G") {
		return receiveId
	}
	if sendId > receiveId {
		sendId, receiveId = receiveId, sendId
	}
	return fmt.Sprintf("P_%s_%s", sendId, receiveId)
}

func (m *MessageUsecase) getMessagesBySessionIdCursor(ctx context.Context, sessionId, cursor string, pageSize int) ([]GetMessageListRespond, string, bool, error) {
	result, err := m.messageStore.FindBySessionIdCursor(ctx, sessionId, cursor, pageSize)
	if err != nil {
		logger.FromContext(ctx).Error("find messages by session id cursor error", zap.String("sessionId", sessionId), zap.Error(err))
		return nil, "", false, messagepb.ErrorServerBusy("服务繁忙")
	}
	return m.hydrateMessages(ctx, result.Messages), result.NextCursor, result.HasMore, nil
}

func (m *MessageUsecase) GetMessageListCursor(ctx context.Context, requesterId, partnerId, cursor string, pageSize int) ([]GetMessageListRespond, string, bool, error) {
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	fsStatus, err := grpcinfra.CheckFriendshipStatus(ctx, requesterId, partnerId)
	if err != nil {
		logger.FromContext(ctx).Error("check friendship via grpc error", zap.Error(err))
		return nil, "", false, messagepb.ErrorServerBusy("服务繁忙")
	}
	if fsStatus != 1 {
		return nil, "", false, messagepb.ErrorForbidden("你们不是好友，无法查看聊天记录")
	}

	sessionId := ResolveSessionId(requesterId, partnerId)
	return m.getMessagesBySessionIdCursor(ctx, sessionId, cursor, pageSize)
}

func (m *MessageUsecase) GetGroupMessageListCursor(ctx context.Context, userId, groupId, cursor string, pageSize int) ([]GetMessageListRespond, string, bool, error) {
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	_, err := m.sessionStore.FindBySendIdAndReceiveId(ctx, userId, groupId)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil, "", false, messagepb.ErrorForbidden("您没有该群的会话记录")
		}
		logger.FromContext(ctx).Error("Find session error", zap.Error(err))
		return nil, "", false, messagepb.ErrorServerBusy("服务繁忙")
	}

	sessionId := groupId
	return m.getMessagesBySessionIdCursor(ctx, sessionId, cursor, pageSize)
}

func (m *MessageUsecase) RecallMessage(ctx context.Context, userId string, req RecallMessageRequest) error {
	msg, err := m.messageStore.FindByUuid(ctx, req.MessageUuid)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return messagepb.ErrorMessageNotFound("消息不存在")
		}
		logger.FromContext(ctx).Error("查询消息失败", zap.Error(err))
		return messagepb.ErrorServerBusy("服务繁忙")
	}

	if msg.SendId != userId {
		return messagepb.ErrorNotMessageSender("只能撤回自己发送的消息")
	}

	if msg.Type == int8(msgtype.Recall) {
		return nil
	}

	if time.Since(msg.CreatedAt) > 2*time.Minute {
		return messagepb.ErrorRecallTimeout("消息发送超过2分钟，无法撤回")
	}

	ok, err := m.messageStore.UpdateContent(ctx, req.MessageUuid, "", int8(msgtype.Recall))
	if err != nil {
		logger.FromContext(ctx).Error("撤回消息失败", zap.Error(err))
		return messagepb.ErrorServerBusy("服务繁忙")
	}
	if !ok {
		cur, queryErr := m.messageStore.FindByUuid(ctx, req.MessageUuid)
		if queryErr != nil || cur == nil {
			return messagepb.ErrorMessageNotFound("消息不存在")
		}
		if cur.SendId != userId {
			return messagepb.ErrorNotMessageSender("只能撤回自己发送的消息")
		}
		if time.Since(cur.CreatedAt) > 2*time.Minute {
			return messagepb.ErrorRecallTimeout("消息发送超过2分钟，无法撤回")
		}
		if cur.Type == int8(msgtype.Recall) {
			return nil
		}
		return messagepb.ErrorMessageAlreadyRecalled("该消息已被撤回")
	}

	m.updateSessionLastMessage(ctx, msg, "[一条消息已被撤回]")

	if m.pushRecallNotify != nil {
		m.pushRecallNotify(req.MessageUuid, msg.ReceiveId)
		if len(msg.ReceiveId) > 0 && msg.ReceiveId[0] == 'U' && msg.SendId != "" {
			recallMsg := map[string]interface{}{
				"type":         msgtype.Recall,
				"message_uuid": req.MessageUuid,
			}
			if jsonMsg, err := json.Marshal(recallMsg); err == nil {
				m.trySendBack(ctx, msg.SendId, "", jsonMsg)
			}
		}
	}

	return nil
}

func (m *MessageUsecase) GetMessageByUuid(ctx context.Context, messageId string) (*Message, error) {
	return m.messageStore.FindByUuid(ctx, messageId)
}

func (m *MessageUsecase) checkSendPermission(ctx context.Context, sendId, receiveId string) error {
	if len(receiveId) == 0 {
		return messagepb.ErrorInvalidParam("接收者ID不能为空")
	}
	if receiveId[0] != 'U' && receiveId[0] != 'G' {
		return messagepb.ErrorInvalidParam("无效的接收者ID格式")
	}
	if sendId == receiveId {
		return messagepb.ErrorInvalidParam("不能给自己发送消息")
	}

	senderStatus, err := grpcinfra.GetUserStatus(ctx, sendId)
	if err != nil {
		logger.FromContext(ctx).Error("查询发送者状态失败，拒绝发送", zap.String("sendId", sendId), zap.Error(err))
		return messagepb.ErrorServerBusy("服务繁忙")
	}
	if senderStatus == user_status.DISABLE {
		logger.FromContext(ctx).Warn("被禁用的用户尝试发送消息", zap.String("sendId", sendId))
		return messagepb.ErrorForbidden("您的账号已被禁用，无法发送消息")
	}

	if receiveId[0] == 'U' {
		fsStatus, err := grpcinfra.CheckFriendshipStatus(ctx, sendId, receiveId)
		if err != nil {
			logger.FromContext(ctx).Error("查询好友关系失败，拒绝发送",
				zap.String("sendId", sendId),
				zap.String("receiveId", receiveId),
				zap.Error(err),
			)
			return messagepb.ErrorServerBusy("服务繁忙")
		}
		switch fsStatus {
		case 1, 2:
		case 3:
			return messagepb.ErrorForbidden("消息已发出，但被对方拒收了")
		case 4:
			return messagepb.ErrorForbidden("开启了朋友验证，你还不是他（她）朋友")
		default:
			return messagepb.ErrorForbidden("你们不是好友，请先添加好友")
		}
	} else if receiveId[0] == 'G' {
		isMember, err := grpcinfra.CheckGroupMember(ctx, receiveId, sendId)
		if err != nil {
			logger.FromContext(ctx).Error("查询群成员关系失败，拒绝发送",
				zap.String("groupId", receiveId),
				zap.String("sendId", sendId),
				zap.Error(err),
			)
			return messagepb.ErrorServerBusy("服务繁忙")
		}
		if !isMember {
			return messagepb.ErrorForbidden("你不是该群成员，无法发送消息")
		}
	}

	return nil
}

func normalizeSessionId(sendId, receiveId, requested string) (string, error) {
	expected := ResolveSessionId(sendId, receiveId)
	if requested == "" || (!strings.HasPrefix(requested, "P_") && !strings.HasPrefix(requested, "G")) {
		return expected, nil
	}
	if requested != expected {
		return "", messagepb.ErrorInvalidParam("会话ID与收发双方不匹配")
	}
	return expected, nil
}

func (m *MessageUsecase) buildMessageFromRequest(req ChatMessageRequest) (Message, error) {
	sessionId, err := normalizeSessionId(req.SendId, req.ReceiveId, req.SessionId)
	if err != nil {
		return Message{}, err
	}
	return Message{
		Uuid:        "M" + snowflakeinfra.GenerateIDString(),
		ClientMsgId: req.ClientMsgId,
		SessionId:   sessionId,
		Type:        req.Type,
		Content:     req.Content,
		Url:         req.Url,
		SendId:      req.SendId,
		ReceiveId:   req.ReceiveId,
		FileSize:    req.FileSize,
		FileType:    req.FileType,
		FileName:    req.FileName,
	}, nil
}

func (m *MessageUsecase) TrySendBack(targetUserId string, messageUuid string, payload []byte) {
	m.trySendBack(context.Background(), targetUserId, messageUuid, payload)
}

func (m *MessageUsecase) trySendBack(parentCtx context.Context, targetUserId string, messageUuid string, payload []byte) {
	if !m.connRouter.Enabled() {
		return
	}
	baseCtx := context.Background()
	if parentCtx != nil {
		baseCtx = context.WithoutCancel(parentCtx)
	}
	ctx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	defer cancel()

	connAddr, err := m.connRouter.Lookup(ctx, targetUserId)
	if err != nil || connAddr == "" {
		return
	}

	pushFn := m.pushToConnector
	if pushFn == nil {
		pushFn = grpcinfra.PushToConnector
	}
	if err := pushFn(ctx, connAddr, targetUserId, messageUuid, payload); err != nil {
		logger.FromContext(ctx).Warn("push to connector failed",
			zap.String("userId", targetUserId),
			zap.String("connAddr", connAddr),
			zap.Error(err),
		)
		m.connRouter.UnbindIfMatchAsync(targetUserId, connAddr)
		return
	}
}

func (m *MessageUsecase) PushRecallNotify(messageUuid, receiveId string) {
	recallMsg := map[string]interface{}{
		"type":         msgtype.Recall,
		"message_uuid": messageUuid,
	}
	jsonMsg, err := json.Marshal(recallMsg)
	if err != nil {
		zap.L().Error("序列化撤回通知失败", zap.Error(err))
		return
	}

	if len(receiveId) > 0 && receiveId[0] == 'G' {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		memberIds, err := m.getGroupMemberIds(ctx, receiveId)
		if err != nil {
			logger.FromContext(ctx).Error("get group members via grpc for recall error", zap.Error(err))
			return
		}
		for _, uid := range memberIds {
			m.trySendBack(ctx, uid, "", jsonMsg)
		}
		return
	}

	m.TrySendBack(receiveId, "", jsonMsg)
}

func (m *MessageUsecase) updateSessionLastMessage(ctx context.Context, message *Message, content string) {
	if m.sessionStore == nil {
		return
	}

	updateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()

	m.updateOneSessionLastMessage(updateCtx, message.SendId, message.ReceiveId, message, content, "发送者")
	if len(message.ReceiveId) > 0 && message.ReceiveId[0] == 'U' {
		m.updateOneSessionLastMessage(updateCtx, message.ReceiveId, message.SendId, message, content, "接收者")
	}
}

func (m *MessageUsecase) updateOneSessionLastMessage(ctx context.Context, sendId, receiveId string, message *Message, content, role string) {
	updated, err := m.sessionStore.UpdateLastMessage(ctx,
		sendId,
		receiveId,
		content,
		message.Type,
		message.CreatedAt,
		message.SeqId,
	)
	if err != nil {
		logger.FromContext(ctx).Error("更新"+role+"会话最后消息失败",
			zap.String("sendId", sendId),
			zap.String("receiveId", receiveId),
			zap.Error(err),
		)
		return
	}
	if updated || !m.ensureDirectSession(ctx, sendId, receiveId) {
		return
	}

	if _, err := m.sessionStore.UpdateLastMessage(ctx,
		sendId,
		receiveId,
		content,
		message.Type,
		message.CreatedAt,
		message.SeqId,
	); err != nil {
		logger.FromContext(ctx).Error("补建会话后更新"+role+"最后消息失败",
			zap.String("sendId", sendId),
			zap.String("receiveId", receiveId),
			zap.Error(err),
		)
	}
}

func (m *MessageUsecase) ensureDirectSession(ctx context.Context, ownerId, peerId string) bool {
	if m.sessionStore == nil || !strings.HasPrefix(ownerId, "U") || !strings.HasPrefix(peerId, "U") {
		return false
	}

	existing, err := m.sessionStore.FindBySendIdAndReceiveId(ctx, ownerId, peerId)
	if err == nil && existing != nil {
		return true
	}
	if err != nil && !kerrors.IsNotFound(err) && !messagepb.IsSessionNotFound(err) {
		logger.FromContext(ctx).Warn("查询会话失败，跳过补建",
			zap.String("ownerId", ownerId),
			zap.String("peerId", peerId),
			zap.Error(err),
		)
		return false
	}

	session := &Session{
		Uuid:      "S" + snowflakeinfra.GenerateIDString(),
		SendId:    ownerId,
		ReceiveId: peerId,
	}
	if err := m.sessionStore.CreateSession(ctx, session); err != nil {
		logger.FromContext(ctx).Warn("补建单聊会话失败",
			zap.String("ownerId", ownerId),
			zap.String("peerId", peerId),
			zap.Error(err),
		)
		return false
	}
	return true
}

func (m *MessageUsecase) hydrateMessages(ctx context.Context, messages []Message) []GetMessageListRespond {
	sendIds := make([]string, 0, len(messages))
	for _, msg := range messages {
		sendIds = append(sendIds, msg.SendId)
	}

	userMap := make(map[string]*userpb.PublicUserInfo)
	if len(sendIds) > 0 {
		if users, err := grpcinfra.BatchGetPublicUserInfo(ctx, sendIds); err == nil {
			for _, u := range users {
				userMap[u.Uuid] = u
			}
		} else {
			logger.FromContext(ctx).Warn("hydrateMessages: BatchGetPublicUserInfo failed", zap.Error(err))
		}
	}

	rspList := make([]GetMessageListRespond, 0, len(messages))
	for _, msg := range messages {
		var sendName, sendAvatar string
		if u, ok := userMap[msg.SendId]; ok {
			sendName = u.Nickname
			sendAvatar = u.Avatar
		}

		rspList = append(rspList, GetMessageListRespond{
			MessageUuid: msg.Uuid,
			ClientMsgId: msg.ClientMsgId,
			SendId:      msg.SendId,
			SendName:    sendName,
			SendAvatar:  sendAvatar,
			ReceiveId:   msg.ReceiveId,
			Content:     msg.Content,
			Url:         msg.Url,
			Type:        msg.Type,
			FileType:    msg.FileType,
			FileName:    msg.FileName,
			FileSize:    msg.FileSize,
			SeqId:       msg.SeqId,
			CreatedAt:   msg.CreatedAt.Format("2006-01-02 15:04:05"),
		})
	}
	return rspList
}

func (m *MessageUsecase) dispatchToUser(ctx context.Context, message Message, sendName, originalAvatar string) {
	messageRsp := GetMessageListRespond{
		MessageUuid: message.Uuid,
		ClientMsgId: message.ClientMsgId,
		SendId:      message.SendId,
		SendName:    sendName,
		SendAvatar:  originalAvatar,
		ReceiveId:   message.ReceiveId,
		Type:        message.Type,
		Content:     message.Content,
		Url:         message.Url,
		FileSize:    message.FileSize,
		FileName:    message.FileName,
		FileType:    message.FileType,
		SeqId:       message.SeqId,
		CreatedAt:   message.CreatedAt.Format("2006-01-02 15:04:05"),
	}
	jsonMessage, _ := json.Marshal(messageRsp)

	m.trySendBack(ctx, message.SendId, message.Uuid, jsonMessage)
	m.trySendBack(ctx, message.ReceiveId, message.Uuid, jsonMessage)
}

func (m *MessageUsecase) SendMessage(ctx context.Context, req ChatMessageRequest) (*SendMessageRespond, error) {
	execFn := func(execCtx context.Context) (*SendMessageRespond, error) {
		if err := interceptor.CheckRemainingBudget(execCtx, interceptor.DefaultDBCriticalBudget); err != nil {
			return nil, err
		}

		if err := m.checkSendPermission(execCtx, req.SendId, req.ReceiveId); err != nil {
			return nil, err
		}

		message, err := m.buildMessageFromRequest(req)
		if err != nil {
			return nil, err
		}

		seqId, err := m.messageStore.NextSeq(execCtx, message.SessionId)
		if err != nil {
			logger.FromContext(execCtx).Error("生成会话 SeqID 失败", zap.String("sessionId", message.SessionId), zap.Error(err))
			return nil, messagepb.ErrorServerBusy("服务繁忙")
		}
		message.SeqId = seqId

		var lastMsgContent string
		switch req.Type {
		case int8(msgtype.Text):
			message.Url = ""
			message.FileSize = "0B"
			message.FileType = ""
			message.FileName = ""
			if err := m.messageStore.Create(execCtx, &message); err != nil {
				logger.FromContext(execCtx).Error("创建文本消息失败", zap.Error(err))
				return nil, messagepb.ErrorServerBusy("服务繁忙")
			}
			lastMsgContent = message.Content

		case int8(msgtype.File):
			message.Content = ""
			if err := m.messageStore.Create(execCtx, &message); err != nil {
				logger.FromContext(execCtx).Error("创建文件消息失败", zap.Error(err))
				return nil, messagepb.ErrorServerBusy("服务繁忙")
			}
			lastMsgContent = "[文件] " + req.FileName

		default:
			return nil, messagepb.ErrorInvalidParam("不支持的消息类型")
		}

		m.updateSessionLastMessage(execCtx, &message, lastMsgContent)
		if len(message.ReceiveId) > 0 && message.ReceiveId[0] == 'U' {
			m.dispatchToUser(execCtx, message, req.SendName, req.SendAvatar)
		} else if len(message.ReceiveId) > 0 && message.ReceiveId[0] == 'G' {
			m.dispatchToGroup(execCtx, message, req.SendName, req.SendAvatar)
		}

		return &SendMessageRespond{
			MessageUuid: message.Uuid,
			SeqId:       message.SeqId,
			CreatedAt:   message.CreatedAt.Format("2006-01-02 15:04:05"),
		}, nil
	}

	if req.ClientMsgId != "" && m.idempStore != nil {
		rsp, isReplay, err := idempotency.ExecuteJSON(ctx, m.idempStore, req.SendId, "SendMessage", req.ClientMsgId, execFn)
		if err != nil {
			return nil, err
		}
		if isReplay && rsp != nil {
			logger.FromContext(ctx).Info("命中消息持久化幂等表回放，补发回声确认并返回已发送记录",
				zap.String("client_msg_id", req.ClientMsgId),
				zap.String("message_uuid", rsp.MessageUuid),
			)
			m.echoReplayToSender(ctx, req, rsp)
		}
		return rsp, nil
	}

	return execFn(ctx)
}

func (m *MessageUsecase) echoReplayToSender(ctx context.Context, req ChatMessageRequest, rsp *SendMessageRespond) {
	if req.SendId == "" || rsp == nil {
		return
	}
	echoRsp := GetMessageListRespond{
		MessageUuid: rsp.MessageUuid,
		ClientMsgId: req.ClientMsgId,
		SendId:      req.SendId,
		SendName:    req.SendName,
		SendAvatar:  req.SendAvatar,
		ReceiveId:   req.ReceiveId,
		Type:        req.Type,
		Content:     req.Content,
		Url:         req.Url,
		FileSize:    req.FileSize,
		FileName:    req.FileName,
		FileType:    req.FileType,
		SeqId:       rsp.SeqId,
		CreatedAt:   rsp.CreatedAt,
	}
	if jsonMsg, err := json.Marshal(echoRsp); err == nil {
		m.trySendBack(ctx, req.SendId, rsp.MessageUuid, jsonMsg)
	}
}

func (m *MessageUsecase) SyncMessages(ctx context.Context, requesterId, sessionId string, afterSeq int64, limit int) ([]GetMessageListRespond, error) {
	if strings.HasPrefix(sessionId, "G") {
		if _, err := m.sessionStore.FindBySendIdAndReceiveId(ctx, requesterId, sessionId); err != nil {
			if kerrors.IsNotFound(err) {
				return nil, messagepb.ErrorForbidden("您没有该群的会话记录")
			}
			return nil, messagepb.ErrorServerBusy("服务繁忙")
		}
	} else if strings.HasPrefix(sessionId, "P_") {
		parts := strings.Split(sessionId, "_")
		if len(parts) != 3 || (parts[1] != requesterId && parts[2] != requesterId) {
			return nil, messagepb.ErrorForbidden("您无权访问该单聊会话")
		}
	}

	messages, err := m.messageStore.FindBySessionIdSync(ctx, sessionId, afterSeq, limit)
	if err != nil {
		logger.FromContext(ctx).Error("SyncMessages 增量同步失败", zap.String("sessionId", sessionId), zap.Int64("afterSeq", afterSeq), zap.Error(err))
		return nil, messagepb.ErrorServerBusy("服务繁忙")
	}

	return m.hydrateMessages(ctx, messages), nil
}
