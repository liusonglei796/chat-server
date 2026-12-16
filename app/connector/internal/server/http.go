package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	kerrors "github.com/go-kratos/kratos/v2/errors"
	khttp "github.com/go-kratos/kratos/v2/transport/http"
	"go.uber.org/zap"

	"chat_server/app/connector/internal/biz"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/jwt"
	"chat_server/internal/infra/logger"
	"chat_server/pkg/constants"
)

func ProvideHTTPServer(server *biz.ConnectorServer, conf *config.Config) *khttp.Server {
	httpAddr := ":8000"
	if conf != nil {
		httpAddr = fmt.Sprintf("%s:%d", conf.MainConfig.Host, conf.MainConfig.Port)
	}
	var hub *biz.ConnHub
	if server != nil {
		hub = server.GetHub()
	}
	return NewHTTPServer(httpAddr, hub)
}

func NewHTTPServer(addr string, hub *biz.ConnHub, opts ...khttp.ServerOption) *khttp.Server {
	baseOpts := []khttp.ServerOption{
		khttp.Address(addr),
		khttp.Timeout(10 * time.Second),
	}
	srv := khttp.NewServer(append(baseOpts, opts...)...)
	srv.ReadHeaderTimeout = 10 * time.Second
	srv.IdleTimeout = 120 * time.Second

	srv.HandleFunc("/ws", handleWebSocket(hub))
	srv.HandleFunc("/ws/logout", handleLogout(hub))
	srv.HandleFunc("/health", handleHealth)
	srv.HandleFunc("/ping", handleHealth)

	return srv
}

func extractBearerIdentity(tokenStr string) (string, string) {
	if tokenStr == "" {
		return "", ""
	}
	if claims, err := jwt.ParseToken(tokenStr); err == nil && claims != nil {
		return claims.UserID, claims.TokenID
	}
	return "", ""
}

func extractWsUserID(r *http.Request) string {
	uid, _ := extractWsIdentity(r)
	return uid
}

func extractWsIdentity(r *http.Request) (string, string) {
	if authHeader := r.Header.Get("Authorization"); authHeader != "" {
		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			if uid, tid := extractBearerIdentity(parts[1]); uid != "" {
				return uid, tid
			}
		}
	}

	protocols := strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",")
	for i, protocol := range protocols {
		protocol = strings.TrimSpace(protocol)
		if strings.EqualFold(protocol, "Bearer") && i+1 < len(protocols) {
			if uid, tid := extractBearerIdentity(strings.TrimSpace(protocols[i+1])); uid != "" {
				return uid, tid
			}
		}
		if strings.HasPrefix(strings.ToLower(protocol), "bearer ") {
			if uid, tid := extractBearerIdentity(strings.TrimSpace(protocol[len("bearer "):])); uid != "" {
				return uid, tid
			}
		}
	}

	if uid, tid := extractBearerIdentity(r.URL.Query().Get("token")); uid != "" {
		return uid, tid
	}

	return r.Header.Get("X-User-Id"), ""
}

func handleWebSocket(hub *biz.ConnHub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userId, tokenID := extractWsIdentity(r)
		if userId == "" {
			logger.FromContext(r.Context()).Warn("unauthorized websocket connection attempt", zap.String("remoteAddr", r.RemoteAddr))
			khttp.DefaultErrorEncoder(w, r, kerrors.Unauthorized("UNAUTHORIZED", "请先登录"))
			return
		}
		if tokenID != "" && hub != nil {
			valid, err := hub.ValidateToken(r.Context(), userId, tokenID)
			if err != nil {
				logger.FromContext(r.Context()).Warn("validate ws token failed", zap.String("userId", userId), zap.Error(err))
				khttp.DefaultErrorEncoder(w, r, kerrors.ServiceUnavailable("SERVER_BUSY", "会话校验失败，请稍后重试"))
				return
			}
			if !valid {
				logger.FromContext(r.Context()).Warn("rejected superseded ws connection", zap.String("userId", userId))
				khttp.DefaultErrorEncoder(w, r, kerrors.Unauthorized("UNAUTHORIZED", constants.WSKickReasonDuplicateLogin))
				return
			}
		}

		opts := &websocket.AcceptOptions{
			OriginPatterns: []string{"*"},
		}
		if secProto := r.Header.Get("Sec-WebSocket-Protocol"); secProto != "" {
			for _, p := range strings.Split(secProto, ",") {
				if trimmed := strings.TrimSpace(p); trimmed != "" {
					opts.Subprotocols = []string{trimmed}
					break
				}
			}
		}

		conn, err := websocket.Accept(w, r, opts)
		if err != nil {
			logger.FromContext(r.Context()).Error("websocket upgrade error", zap.Error(err))
			return
		}

		client := biz.NewUserConn(conn, userId)
		client.TokenID = tokenID
		if hub != nil {
			hub.RegisterClient(client)
		}
		go client.ReadPump(hub)
	}
}

func handleLogout(hub *biz.ConnHub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}

		userId, tokenID := extractWsIdentity(r)
		if userId == "" {
			khttp.DefaultErrorEncoder(w, r, kerrors.Unauthorized("UNAUTHORIZED", "请先登录"))
			return
		}

		if err := biz.ClientLogoutSession(userId, tokenID, hub); err != nil {
			khttp.DefaultErrorEncoder(w, r, kerrors.ServiceUnavailable("SERVER_BUSY", err.Error()).WithCause(err))
			return
		}

		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status": "ok",
		})
	}
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
