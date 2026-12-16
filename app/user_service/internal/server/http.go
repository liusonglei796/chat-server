package server

import (
	"fmt"
	"time"

	khttp "github.com/go-kratos/kratos/v2/transport/http"

	authpb "chat_server/api/gen/auth"
	userpb "chat_server/api/gen/user"
	"chat_server/app/user_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/middleware"
)

func NewHTTPServer(userServer *service.UserService, authServer *service.AuthService, conf *config.Config) *khttp.Server {
	jwtSecret := ""
	if conf != nil {
		jwtSecret = conf.JWTConfig.Secret
	}
	httpPort := 8002
	httpAddr := fmt.Sprintf("0.0.0.0:%d", httpPort)
	httpSrv := khttp.NewServer(
		khttp.Address(httpAddr),
		khttp.Timeout(15*time.Second),
		khttp.Middleware(middleware.DefaultServerMiddlewares(
			jwtSecret,
			middleware.WithTokenValidator(newSessionTokenValidator(authServer)),
		)...),
	)
	userpb.RegisterUserServiceHTTPServer(httpSrv, userServer)
	authpb.RegisterAuthServiceHTTPServer(httpSrv, authServer)
	return httpSrv
}
