package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	authpb "chat_server/api/gen/auth"
	"chat_server/internal/infra/connroute"
	grpcinfra "chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/logger"
	"chat_server/pkg/constants"
)

type TokenValidatorFunc func(ctx context.Context, userID, tokenID string) (bool, error)

type RemoteKickFunc func(ctx context.Context, connectorAddr, userID, reason, kickerConnAddr string) (bool, error)

type ConnHub struct {
	Clients          *ConnManager
	connRouter       *connroute.Router
	connGrpcAddr     string
	incomingProducer IncomingMessageProducer
	tokenValidator   TokenValidatorFunc
	remoteKick       RemoteKickFunc
	validatingTokens atomic.Bool
	stopCh           chan struct{}
	closeOnce        sync.Once
}

func (h *ConnHub) SetIncomingProducer(p IncomingMessageProducer) {
	h.incomingProducer = p
}

func (h *ConnHub) IncomingProducer() IncomingMessageProducer {
	if h == nil {
		return nil
	}
	return h.incomingProducer
}

func (h *ConnHub) SetTokenValidator(fn TokenValidatorFunc) {
	if h != nil {
		h.tokenValidator = fn
	}
}

func (h *ConnHub) SetRemoteKickFunc(fn RemoteKickFunc) {
	if h != nil {
		h.remoteKick = fn
	}
}

func (h *ConnHub) HasTokenValidator() bool {
	return h != nil && (h.tokenValidator != nil || grpcinfra.AuthClient != nil)
}

// CheckAndKickIfInvalidToken validates the connection's TokenID and kicks superseded connections.
func (h *ConnHub) CheckAndKickIfInvalidToken(client *UserConn) bool {
	if h == nil || client == nil || client.TokenID == "" || !h.HasTokenValidator() {
		return true
	}
	baseCtx := client.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	valCtx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
	valid, err := h.ValidateToken(valCtx, client.Uuid, client.TokenID)
	cancel()
	if err != nil {
		logger.FromContext(baseCtx).Warn("ws token validation failed",
			zap.String("userId", client.Uuid),
			zap.Error(err),
		)
		return true
	}
	if !valid {
		logger.FromContext(baseCtx).Info("kicking superseded ws connection",
			zap.String("userId", client.Uuid),
		)
		client.Kick(constants.WSKickReasonDuplicateLogin)
		return false
	}
	return true
}

func (h *ConnHub) ValidateToken(ctx context.Context, userID, tokenID string) (bool, error) {
	if tokenID == "" {
		return true, nil
	}
	if h != nil && h.tokenValidator != nil {
		return h.tokenValidator(ctx, userID, tokenID)
	}
	if grpcinfra.AuthClient == nil {
		return true, nil
	}
	rsp, err := grpcinfra.AuthClient.ValidateTokenID(ctx, &authpb.ValidateTokenIDRequest{
		UserId:  userID,
		TokenId: tokenID,
	})
	if err != nil {
		return false, err
	}
	if rsp == nil {
		return false, nil
	}
	return rsp.IsValid, nil
}

func NewConnHub(routeStore connroute.Store, connGrpcAddr string, opts ...connroute.Option) *ConnHub {
	clients := NewConnManager()
	routerOpts := make([]connroute.Option, 0, len(opts)+1)
	routerOpts = append(routerOpts, connroute.WithUnbindGuard(func(userId string) bool {
		return clients.Get(userId) == nil && !clients.HasPendingRegister(userId)
	}))
	routerOpts = append(routerOpts, opts...)
	router := connroute.New(routeStore, routerOpts...)
	return &ConnHub{
		Clients:      clients,
		connRouter:   router,
		connGrpcAddr: connGrpcAddr,
		remoteKick:   grpcinfra.KickConnectorClient,
		stopCh:       make(chan struct{}),
	}
}

func (h *ConnHub) RenewUserLocation(userId string) {
	if h != nil && h.connGrpcAddr != "" {
		h.connRouter.RenewAsync(userId)
	}
}

func (h *ConnHub) Start() {
	zap.L().Info("ConnHub started")
	go h.startHeartbeatLoop()
}

func (h *ConnHub) startHeartbeatLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-h.stopCh:
			return
		case <-ticker.C:
			now := time.Now().Unix()
			timeoutThreshold := int64(pongWait / time.Second)
			var expired []*UserConn
			var checkTokens []*UserConn
			checkEnabled := h.HasTokenValidator()
			h.Clients.Range(func(userId string, conn *UserConn) bool {
				last := conn.lastActive.Load()
				if last > 0 && (now-last) > timeoutThreshold {
					logger.FromContext(conn.ctx).Warn("reactor idle timeout, closing dead connection",
						zap.String("userId", userId),
						zap.Int64("idleSec", now-last),
					)
					expired = append(expired, conn)
					return true
				}
				if checkEnabled && conn.TokenID != "" {
					checkTokens = append(checkTokens, conn)
				}
				return true
			})
			for _, conn := range expired {
				conn.cleanup()
			}
			if len(checkTokens) > 0 {
				h.validateActiveConnectionsAsync(checkTokens)
			}
		}
	}
}

func (h *ConnHub) validateActiveConnectionsAsync(conns []*UserConn) {
	if !h.validatingTokens.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer h.validatingTokens.Store(false)
		sem := make(chan struct{}, 16)
		var wg sync.WaitGroup
		for _, conn := range conns {
			select {
			case <-h.stopCh:
				wg.Wait()
				return
			case sem <- struct{}{}:
			}
			wg.Add(1)
			go func(c *UserConn) {
				defer wg.Done()
				defer func() { <-sem }()
				h.CheckAndKickIfInvalidToken(c)
			}(conn)
		}
		wg.Wait()
	}()
}

func (h *ConnHub) Close() {
	h.closeOnce.Do(func() {
		close(h.stopCh)
		zap.L().Info("ConnHub closed")
	})
}

func (h *ConnHub) GetClient(userId string) *UserConn {
	return h.Clients.Get(userId)
}

func (h *ConnHub) GetOnlineCount() int64 {
	return h.Clients.Count()
}

func (h *ConnHub) RegisterClient(client *UserConn) {
	if h == nil || client == nil {
		return
	}
	userId := client.Uuid
	client.OnClose = func(c *UserConn) {
		h.UnregisterClient(c)
	}

	h.Clients.BeginRegister(userId)
	var prevAddr string
	if h.connGrpcAddr != "" && h.connRouter.Enabled() {
		var err error
		prevAddr, err = h.connRouter.BindAndSwap(context.Background(), userId, h.connGrpcAddr)
		if err != nil {
			logger.FromContext(client.ctx).Warn("failed to register user conn location in redis", zap.String("userId", userId), zap.Error(err))
		}
	}
	prevLocal := h.Clients.Swap(userId, client)
	h.Clients.EndRegister(userId)

	if prevLocal != nil && prevLocal != client {
		logger.FromContext(client.ctx).Info("kicking previous local ws connection", zap.String("userId", userId))
		prevLocal.Kick(constants.WSKickReasonDuplicateLogin)
	}

	if prevAddr != "" && prevAddr != h.connGrpcAddr {
		targetAddr := prevAddr
		newOwnerAddr := h.connGrpcAddr
		go h.kickRemoteClient(targetAddr, userId, constants.WSKickReasonDuplicateLogin, newOwnerAddr)
	}

	logger.FromContext(client.ctx).Debug(fmt.Sprintf("欢迎来到聊天服务器，亲爱的用户%s\n", client.Uuid))
	welcomeMsg, _ := json.Marshal(map[string]interface{}{
		"type":    "system",
		"content": "欢迎来到聊天服务器",
	})
	client.SafeSend(welcomeMsg, "")
}

func (h *ConnHub) kickRemoteClient(targetAddr, userId, reason, newOwnerAddr string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	kickFn := h.remoteKick
	if kickFn == nil {
		kickFn = grpcinfra.KickConnectorClient
	}
	kicked, err := kickFn(ctx, targetAddr, userId, reason, newOwnerAddr)
	if err != nil {
		zap.L().Warn("failed to kick remote ws connection",
			zap.String("userId", userId),
			zap.String("targetAddr", targetAddr),
			zap.Error(err),
		)
		return
	}
	if kicked {
		zap.L().Info("kicked previous remote ws connection",
			zap.String("userId", userId),
			zap.String("targetAddr", targetAddr),
		)
	}
}

func (h *ConnHub) KickLocalClientIfNotOwner(ctx context.Context, userId, reason, kickerConnAddr string) (bool, error) {
	if h == nil || userId == "" {
		return false, nil
	}
	if h.Clients.HasPendingRegister(userId) {
		return false, nil
	}
	if h.connRouter.Enabled() && h.connGrpcAddr != "" {
		ownerAddr, err := h.connRouter.Lookup(ctx, userId)
		if err != nil {
			return false, err
		}
		if ownerAddr == h.connGrpcAddr {
			return false, nil
		}
	}
	local := h.Clients.Get(userId)
	if local == nil {
		return false, nil
	}
	if !h.Clients.DeleteIfMatch(userId, local) {
		return false, nil
	}
	if reason == "" {
		reason = constants.WSKickReasonDuplicateLogin
	}
	local.Kick(reason)
	return true, nil
}

func (h *ConnHub) UnregisterClient(client *UserConn) {
	if h == nil || client == nil {
		return
	}
	userId := client.Uuid
	removed := h.Clients.DeleteIfMatch(userId, client)
	if !removed {
		return
	}
	if h.Clients.Get(userId) == nil && h.connGrpcAddr != "" {
		h.connRouter.UnbindIfMatchAsync(userId, h.connGrpcAddr)
	}
	logger.FromContext(client.ctx).Info(fmt.Sprintf("用户%s退出登录\n", userId))
	logoutMsg, _ := json.Marshal(map[string]interface{}{
		"type":    "system",
		"content": "已退出登录",
	})
	client.SafeSend(logoutMsg, "")
}
