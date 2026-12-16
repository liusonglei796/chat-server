package server

import (
	"fmt"
	"time"

	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"

	authpb "chat_server/api/gen/auth"
	userpb "chat_server/api/gen/user"
	"chat_server/app/user_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/middleware"
)

func NewGRPCServer(userServer *service.UserService, authServer *service.AuthService, conf *config.Config) *kgrpc.Server {
	jwtSecret := ""
	if conf != nil {
		jwtSecret = conf.JWTConfig.Secret
	}
	grpcPort := 50051
	grpcAddr := fmt.Sprintf("0.0.0.0:%d", grpcPort)
	grpcSrv := kgrpc.NewServer(
		kgrpc.Address(grpcAddr),
		kgrpc.Timeout(15*time.Second),
		kgrpc.Middleware(middleware.DefaultServerMiddlewares(
			jwtSecret,
			middleware.WithTokenValidator(newSessionTokenValidator(authServer)),
		)...),
	)
	userpb.RegisterUserServiceServer(grpcSrv, userServer)
	authpb.RegisterAuthServiceServer(grpcSrv, authServer)
	return grpcSrv
}
