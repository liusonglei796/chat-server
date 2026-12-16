package server

import (
	"fmt"
	"time"

	khttp "github.com/go-kratos/kratos/v2/transport/http"

	grouppb "chat_server/api/gen/group"
	"chat_server/app/group_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/middleware"
)

func NewHTTPServer(groupSvc *service.GroupService, conf *config.Config) *khttp.Server {
	jwtSecret := ""
	if conf != nil {
		jwtSecret = conf.JWTConfig.Secret
	}
	httpPort := 8005
	httpAddr := fmt.Sprintf("0.0.0.0:%d", httpPort)
	httpSrv := khttp.NewServer(
		khttp.Address(httpAddr),
		khttp.Timeout(15*time.Second),
		khttp.Middleware(
			middleware.DefaultServerMiddlewares(jwtSecret)...,
		),
	)
	grouppb.RegisterGroupServiceHTTPServer(httpSrv, groupSvc)
	return httpSrv
}
