//go:build wireinject
// +build wireinject

package main

import (
	"time"

	"github.com/go-kratos/kratos/v2"
	klog "github.com/go-kratos/kratos/v2/log"
	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	khttp "github.com/go-kratos/kratos/v2/transport/http"
	"github.com/google/wire"

	"chat_server/app/connector/internal/biz"
	"chat_server/app/connector/internal/data"
	"chat_server/app/connector/internal/server"
	"chat_server/app/connector/internal/service"
	"chat_server/internal/infra"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/grpc_client"
)

func newApp(
	grpcSrv *kgrpc.Server,
	httpSrv *khttp.Server,
	connSrv *biz.ConnectorServer,
) *kratos.App {
	grpc_client.Init()

	return kratos.New(
		kratos.Name("connector"),
		kratos.Version("v1.0.0"),
		kratos.Logger(klog.GetLogger()),
		kratos.StopTimeout(5*time.Second),
		kratos.Server(grpcSrv, httpSrv, connSrv),
	)
}

func wireApp(conf *config.Config) (*kratos.App, func(), error) {
	panic(wire.Build(
		server.ProviderSet,
		service.ProviderSet,
		biz.ProviderSet,
		data.ProviderSet,
		infra.ProvideRouteStore,
		newApp,
	))
}
