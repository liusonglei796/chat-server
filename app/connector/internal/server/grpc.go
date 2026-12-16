package server

import (
	"fmt"
	"time"

	klog "github.com/go-kratos/kratos/v2/log"
	"github.com/go-kratos/kratos/v2/middleware/logging"
	"github.com/go-kratos/kratos/v2/middleware/metadata"
	"github.com/go-kratos/kratos/v2/middleware/ratelimit"
	"github.com/go-kratos/kratos/v2/middleware/recovery"
	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"

	connectorpb "chat_server/api/gen/connector"
	"chat_server/app/connector/internal/service"
	"chat_server/internal/infra/config"
	_ "chat_server/internal/infra/logger"
	"chat_server/pkg/interceptor"
)

func NewGRPCServer(conf *config.Config, srvImpl *service.ConnectorService) *kgrpc.Server {
	grpcPort := 8001
	if conf != nil && conf.MainConfig.GrpcPort != 0 {
		grpcPort = conf.MainConfig.GrpcPort
	}
	grpcAddr := fmt.Sprintf("0.0.0.0:%d", grpcPort)

	grpcSrv := kgrpc.NewServer(
		kgrpc.Address(grpcAddr),
		kgrpc.Timeout(15*time.Second),
		kgrpc.Middleware(
			recovery.Recovery(),
			logging.Server(klog.GetLogger()),
			ratelimit.Server(),
			metadata.Server(metadata.WithPropagatedPrefix("x-user-id", "x-idempotency-key", "x-md-")),
			interceptor.ServerDeadlineBudgetMiddleware(interceptor.DefaultServerMinBudget),
		),
	)
	connectorpb.RegisterConnectorServiceServer(grpcSrv, srvImpl)
	return grpcSrv
}
