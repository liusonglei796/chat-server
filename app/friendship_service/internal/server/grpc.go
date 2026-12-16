package server

import (
	"fmt"
	"time"

	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"

	friendshippb "chat_server/api/gen/friendship"
	"chat_server/app/friendship_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/middleware"
)

func NewGRPCServer(friendshipSvc *service.FriendshipService, conf *config.Config) *kgrpc.Server {
	jwtSecret := ""
	if conf != nil {
		jwtSecret = conf.JWTConfig.Secret
	}
	grpcPort := 50054
	grpcAddr := fmt.Sprintf("0.0.0.0:%d", grpcPort)
	grpcSrv := kgrpc.NewServer(
		kgrpc.Address(grpcAddr),
		kgrpc.Timeout(15*time.Second),
		kgrpc.Middleware(middleware.DefaultServerMiddlewares(jwtSecret)...),
	)
	friendshippb.RegisterFriendshipServiceServer(grpcSrv, friendshipSvc)
	return grpcSrv
}
