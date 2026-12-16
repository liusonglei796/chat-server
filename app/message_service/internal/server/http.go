package server

import (
	"fmt"
	"time"

	khttp "github.com/go-kratos/kratos/v2/transport/http"

	messagepb "chat_server/api/gen/message"
	"chat_server/app/message_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/middleware"
)

func NewHTTPServer(messageServer *service.MessageService, conf *config.Config) *khttp.Server {
	jwtSecret := ""
	if conf != nil {
		jwtSecret = conf.JWTConfig.Secret
	}
	httpPort := 8006
	httpAddr := fmt.Sprintf("0.0.0.0:%d", httpPort)
	httpSrv := khttp.NewServer(
		khttp.Address(httpAddr),
		khttp.Timeout(15*time.Second),
		khttp.Middleware(
			middleware.DefaultServerMiddlewares(jwtSecret)...,
		),
	)
	messagepb.RegisterMessageServiceHTTPServer(httpSrv, messageServer)
	return httpSrv
}
