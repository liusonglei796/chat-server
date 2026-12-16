package server

import (
	"fmt"
	"time"

	khttp "github.com/go-kratos/kratos/v2/transport/http"

	friendshippb "chat_server/api/gen/friendship"
	"chat_server/app/friendship_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/middleware"
)

func NewHTTPServer(friendshipSvc *service.FriendshipService, conf *config.Config) *khttp.Server {
	jwtSecret := ""
	if conf != nil {
		jwtSecret = conf.JWTConfig.Secret
	}
	httpPort := 8004
	httpAddr := fmt.Sprintf("0.0.0.0:%d", httpPort)
	httpSrv := khttp.NewServer(
		khttp.Address(httpAddr),
		khttp.Timeout(15*time.Second),
		khttp.Middleware(middleware.DefaultServerMiddlewares(jwtSecret)...),
	)
	friendshippb.RegisterFriendshipServiceHTTPServer(httpSrv, friendshipSvc)
	return httpSrv
}
