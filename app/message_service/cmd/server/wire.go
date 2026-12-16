//go:build wireinject
// +build wireinject

package main

import (
	"github.com/go-kratos/kratos/v2"
	klog "github.com/go-kratos/kratos/v2/log"
	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	khttp "github.com/go-kratos/kratos/v2/transport/http"
	"github.com/google/wire"

	"chat_server/app/message_service/internal/biz"
	"chat_server/app/message_service/internal/data"
	"chat_server/app/message_service/internal/server"
	"chat_server/app/message_service/internal/service"
	"chat_server/internal/infra"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/grpc_client"
)

func newApp(
	grpcSrv *kgrpc.Server,
	httpSrv *khttp.Server,
	_ *service.DomainEventConsumer,
	_ *service.IncomingMessageConsumer,
) *kratos.App {
	grpc_client.Init()

	return kratos.New(
		kratos.Name("message_service"),
		kratos.Version("v1.0.0"),
		kratos.Logger(klog.GetLogger()),
		kratos.Server(grpcSrv, httpSrv),
	)
}

func wireApp(conf *config.Config) (*kratos.App, func(), error) {
	panic(wire.Build(
		infra.ProvideRouteStore,
		data.ProviderSet,
		biz.ProviderSet,
		service.ProviderSet,
		server.ProviderSet,
		newApp,
	))
}
