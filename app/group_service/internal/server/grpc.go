package server

import (
	"fmt"
	"time"

	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"

	grouppb "chat_server/api/gen/group"
	"chat_server/app/group_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/middleware"
)

func NewGRPCServer(groupSvc *service.GroupService, conf *config.Config) *kgrpc.Server {
	jwtSecret := ""
	if conf != nil {
		jwtSecret = conf.JWTConfig.Secret
	}
	grpcPort := 50055
	grpcAddr := fmt.Sprintf("0.0.0.0:%d", grpcPort)
	grpcSrv := kgrpc.NewServer(
		kgrpc.Address(grpcAddr),
		kgrpc.Timeout(15*time.Second),
		kgrpc.Middleware(
			middleware.DefaultServerMiddlewares(jwtSecret)...,
		),
	)
	grouppb.RegisterGroupServiceServer(grpcSrv, groupSvc)
	return grpcSrv
}
