package biz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"go.uber.org/zap"

	messagepb "chat_server/api/gen/message"
	grpcinfra "chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/logger"
	"chat_server/pkg/constants"
	"chat_server/pkg/interceptor"
)

const (
	pongWait   = 60 * time.Second
	pingPeriod = (pongWait * 9) / 10
	writeWait  = 10 * time.Second
)

var defaultPongBytes = []byte(`{"action":"pong"}`)

func isPingPayload(data []byte) bool {
	if len(data) > 64 {
		return false
	}
	return bytes.Contains(data, []byte(`"action":"ping"`)) ||
		bytes.Contains(data, []byte(`"action": "ping"`)) ||
		bytes.Contains(data, []byte(`"action":"PING"`))
}

type UserConn struct {
	Conn        *websocket.Conn
	Uuid        string
	TokenID     string
	sendQueue   chan []byte
	kickCh      chan []byte
	OnClose     func(c *UserConn)
	cleanupOnce sync.Once
	kickOnce    sync.Once

	ctx    context.Context
	cancel context.CancelFunc

	lastActive atomic.Int64
}

func (c *UserConn) TrySend(payload []byte, msgUuid ...string) (ok bool) {
	if c.ctx != nil && c.ctx.Err() != nil {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			logger.FromContext(c.ctx).Warn("send to closed user conn recovered", zap.String("userId", c.Uuid))
			ok = false
		}
	}()

	select {
	case c.sendQueue <- payload:
	default:
		uuid := ""
		if len(msgUuid) > 0 {
			uuid = msgUuid[0]
		}
		logger.FromContext(c.ctx).Warn("user conn send queue full (backpressure), dropping message",
			zap.String("userId", c.Uuid),
			zap.String("msgUuid", uuid),
		)
		return false
	}

	c.lastActive.Store(time.Now().Unix())
	return true
}

func (c *UserConn) SafeSend(payload []byte, msgUuid ...string) {
	_ = c.TrySend(payload, msgUuid...)
}

func (c *UserConn) SendQueue() <-chan []byte {
	return c.sendQueue
}

func (c *UserConn) writePump() {
	defer c.cleanup()
	for {
		if c.kickCh != nil {
			select {
			case payload := <-c.kickCh:
				c.flushKickAndClose(payload)
				return
			default:
			}
		}
		select {
		case <-c.ctx.Done():
			return
		case payload := <-c.kickCh:
			c.flushKickAndClose(payload)
			return
		case payload, ok := <-c.sendQueue:
			if !ok {
				return
			}
			if c.Conn != nil {
				writeCtx, cancel := context.WithTimeout(c.ctx, writeWait)
				err := c.Conn.Write(writeCtx, websocket.MessageText, payload)
				if err != nil {
					logger.FromContext(writeCtx).Warn("ws write error", zap.String("userId", c.Uuid), zap.Error(err))
					cancel()
					return
				}
				cancel()
			}
		}
	}
}

func (c *UserConn) Kick(reason string) {
	if c == nil {
		return
	}
	c.kickOnce.Do(func() {
		if reason == "" {
			reason = constants.WSKickReasonDuplicateLogin
		}
		kickPayload, _ := json.Marshal(map[string]string{
			"type":   "kick",
			"reason": reason,
		})
		if c.Conn == nil {
			c.SafeSend(kickPayload, "")
			c.cleanupWithClose(websocket.StatusCode(constants.WSCloseCodeKicked), reason)
			return
		}
		if c.ctx != nil && c.ctx.Err() != nil {
			return
		}
		if c.kickCh != nil {
			select {
			case c.kickCh <- kickPayload:
			default:
			}
		}
	})
}

func (c *UserConn) flushKickAndClose(kickPayload []byte) {
	if c.Conn != nil {
		writeCtx, cancel := context.WithTimeout(c.ctx, 2*time.Second)
		_ = c.Conn.Write(writeCtx, websocket.MessageText, kickPayload)
		cancel()
	}
	c.cleanupWithClose(websocket.StatusCode(constants.WSCloseCodeKicked), "kicked")
}

type WsFrame struct {
	Action    string `json:"action,omitempty"`
	TimeoutMs int64  `json:"timeout_ms,omitempty"`

	TargetId string `json:"target_id,omitempty"`
	AfterSeq int64  `json:"after_seq,omitempty"`
	Limit    int32  `json:"limit,omitempty"`

	SessionId   string `json:"session_id,omitempty"`
	Type        int32  `json:"type,omitempty"`
	Content     string `json:"content,omitempty"`
	Url         string `json:"url,omitempty"`
	SendName    string `json:"send_name,omitempty"`
	SendAvatar  string `json:"send_avatar,omitempty"`
	ReceiveId   string `json:"receive_id,omitempty"`
	FileSize    string `json:"file_size,omitempty"`
	FileType    string `json:"file_type,omitempty"`
	FileName    string `json:"file_name,omitempty"`
	ClientMsgId string `json:"client_msg_id,omitempty"`
}

func (f *WsFrame) IsAction(action string) bool {
	if f == nil {
		return false
	}
	return strings.EqualFold(f.Action, action)
}

func (f *WsFrame) ToSendMessageRequest(userId string) *messagepb.SendMessageRequest {
	return &messagepb.SendMessageRequest{
		SessionId:   f.SessionId,
		Type:        f.Type,
		Content:     f.Content,
		Url:         f.Url,
		SendId:      userId,
		SendName:    f.SendName,
		SendAvatar:  f.SendAvatar,
		ReceiveId:   f.ReceiveId,
		FileSize:    f.FileSize,
		FileType:    f.FileType,
		FileName:    f.FileName,
		ClientMsgId: f.ClientMsgId,
	}
}

func (c *UserConn) ReadPump(hub *ConnHub) {
	defer c.cleanup()
	for {
		typ, data, err := c.Conn.Read(c.ctx)
		if err != nil {
			if errors.Is(err, websocket.ErrMessageTooBig) {
				logger.FromContext(c.ctx).Warn("ws message exceeded read limit, closing connection",
					zap.String("userId", c.Uuid),
					zap.Error(err),
				)
			}
			return
		}
		if typ != websocket.MessageText && typ != websocket.MessageBinary {
			continue
		}

		c.lastActive.Store(time.Now().Unix())
		if hub != nil {
			hub.RenewUserLocation(c.Uuid)
		}

		if isPingPayload(data) {
			if hub != nil && !hub.CheckAndKickIfInvalidToken(c) {
				c.waitForKickClose()
				return
			}
			c.SafeSend(defaultPongBytes, "")
			continue
		}

		if hub != nil && !hub.CheckAndKickIfInvalidToken(c) {
			c.waitForKickClose()
			return
		}

		var producer IncomingMessageProducer
		if hub != nil {
			producer = hub.IncomingProducer()
		}
		HandleUserMessageTaskWithProducer(c, data, producer)
	}
}

func (c *UserConn) SendPing() error {
	if (c.ctx != nil && c.ctx.Err() != nil) || c.Conn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	err := c.Conn.Ping(ctx)
	if err != nil {
		logger.FromContext(ctx).Info("ws ping failed, closing", zap.String("userId", c.Uuid), zap.Error(err))
		c.cleanup()
		return err
	}
	return nil
}

func (c *UserConn) waitForKickClose() {
	if c == nil || c.ctx == nil {
		return
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-c.ctx.Done():
	case <-timer.C:
	}
}

func (c *UserConn) cleanup() {
	c.cleanupWithClose(websocket.StatusNormalClosure, "connection cleanup")
}

func (c *UserConn) cleanupWithClose(closeCode websocket.StatusCode, closeReason string) {
	c.cleanupOnce.Do(func() {
		logger.FromContext(c.ctx).Info("ws cleanup start", zap.String("userId", c.Uuid))

		if c.OnClose != nil {
			c.OnClose(c)
		}

		isKicked := closeCode == websocket.StatusCode(constants.WSCloseCodeKicked)
		if isKicked && c.Conn != nil {
			_ = c.Conn.Close(closeCode, closeReason)
		}
		if c.cancel != nil {
			c.cancel()
		}
		close(c.sendQueue)
		if !isKicked && c.Conn != nil {
			_ = c.Conn.Close(closeCode, closeReason)
		}

		logger.FromContext(c.ctx).Info("ws cleanup done", zap.String("userId", c.Uuid))
	})
}

func HandleUserMessageTask(c *UserConn, data []byte) {
	HandleUserMessageTaskWithProducer(c, data, nil)
}

func HandleUserMessageTaskWithProducer(c *UserConn, data []byte, producer IncomingMessageProducer) {
	if c.ctx != nil && c.ctx.Err() != nil {
		return
	}

	var frame WsFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		logger.FromContext(c.ctx).Error("unmarshal ws frame error", zap.String("userId", c.Uuid), zap.Error(err))
		return
	}

	if frame.IsAction("ping") {
		c.SafeSend(defaultPongBytes, "")
		return
	}

	timeout := 6 * time.Second
	if frame.TimeoutMs > 0 {
		timeout = time.Duration(frame.TimeoutMs) * time.Millisecond
	}
	if timeout > 15*time.Second {
		timeout = 15 * time.Second
	}

	baseCtx := c.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx := context.WithValue(baseCtx, interceptor.UserIDKey, c.Uuid)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if frame.IsAction("sync") {
		limit := frame.Limit
		if limit <= 0 {
			limit = 50
		}
		syncResp, syncErr := grpcinfra.GetMessages(ctx, &messagepb.GetMessagesRequest{
			TargetId:    frame.TargetId,
			Cursor:      "after_seq:" + strconv.FormatInt(frame.AfterSeq, 10),
			PageSize:    limit,
			RequesterId: c.Uuid,
		})
		if syncErr != nil {
			logger.FromContext(ctx).Warn("ws sync messages failed", zap.String("userId", c.Uuid), zap.Error(syncErr))
			errMsg, _ := json.Marshal(map[string]interface{}{
				"type":    "error",
				"message": syncErr.Error(),
			})
			c.SafeSend(errMsg, "")
			return
		}
		respPayload, _ := json.Marshal(map[string]interface{}{
			"type":      "sync_resp",
			"target_id": frame.TargetId,
			"messages":  syncResp.List,
			"has_more":  syncResp.HasMore,
		})
		c.SafeSend(respPayload, "")
		return
	}

	req := frame.ToSendMessageRequest(c.Uuid)

	if producer != nil {
		if err := producer.PublishIncomingMessage(ctx, req); err != nil {
			logger.FromContext(ctx).Warn("publish incoming message to kafka failed (fail-fast)",
				zap.String("userId", c.Uuid),
				zap.String("clientMsgId", req.ClientMsgId),
				zap.Error(err),
			)
			errMsg, _ := json.Marshal(map[string]interface{}{
				"type":          "error",
				"client_msg_id": req.ClientMsgId,
				"message":       err.Error(),
			})
			c.SafeSend(errMsg, "")
		}
		return
	}

	resp, err := grpcinfra.SendMessage(ctx, req)
	if err != nil {
		logger.FromContext(ctx).Warn("send message failed", zap.String("userId", c.Uuid), zap.Error(err))
		errMsg, _ := json.Marshal(map[string]interface{}{
			"type":          "error",
			"client_msg_id": req.ClientMsgId,
			"message":       err.Error(),
		})
		c.SafeSend(errMsg, "")
		return
	}

	ackMsg, _ := json.Marshal(map[string]interface{}{
		"type":          "ack",
		"message_uuid":  resp.MessageUuid,
		"created_at":    resp.CreatedAt,
		"client_msg_id": req.ClientMsgId,
	})
	c.SafeSend(ackMsg, resp.MessageUuid)
}

func NewUserConn(conn *websocket.Conn, clientId string) *UserConn {
	ctx, cancel := context.WithCancel(context.Background())
	client := &UserConn{
		Conn:      conn,
		Uuid:      clientId,
		sendQueue: make(chan []byte, constants.CHANNEL_SIZE),
		kickCh:    make(chan []byte, 1),
		ctx:       ctx,
		cancel:    cancel,
	}
	client.lastActive.Store(time.Now().Unix())

	if conn != nil {
		go client.writePump()
	}

	logger.FromContext(ctx).Info("WebSocket 连接创建成功", zap.String("userId", clientId))
	return client
}

func ClientLogout(clientId string, hub *ConnHub) error {
	return ClientLogoutSession(clientId, "", hub)
}

func ClientLogoutSession(clientId, tokenID string, hub *ConnHub) error {
	if hub == nil {
		return nil
	}
	client := hub.GetClient(clientId)
	if client != nil {
		if tokenID != "" && client.TokenID != "" && client.TokenID != tokenID {
			return nil
		}
		client.cleanup()
	}
	return nil
}
