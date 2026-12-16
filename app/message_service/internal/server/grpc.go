package server

import (
	"fmt"
	"time"

	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"

	messagepb "chat_server/api/gen/message"
	"chat_server/app/message_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/middleware"
)

func NewGRPCServer(messageServer *service.MessageService, conf *config.Config) *kgrpc.Server {
	jwtSecret := ""
	if conf != nil {
		jwtSecret = conf.JWTConfig.Secret
	}
	grpcPort := 50056
	grpcAddr := fmt.Sprintf("0.0.0.0:%d", grpcPort)
	grpcSrv := kgrpc.NewServer(
		kgrpc.Address(grpcAddr),
		kgrpc.Timeout(15*time.Second),
		kgrpc.Middleware(
			middleware.DefaultServerMiddlewares(jwtSecret)...,
		),
	)
	messagepb.RegisterMessageServiceServer(grpcSrv, messageServer)
	return grpcSrv
}
