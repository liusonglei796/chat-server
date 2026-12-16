//go:build wireinject
// +build wireinject

package main

import (
	"github.com/go-kratos/kratos/v2"
	klog "github.com/go-kratos/kratos/v2/log"
	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	khttp "github.com/go-kratos/kratos/v2/transport/http"
	"github.com/google/wire"

	"chat_server/app/user_service/internal/biz"
	"chat_server/app/user_service/internal/data"
	"chat_server/app/user_service/internal/server"
	"chat_server/app/user_service/internal/service"
	"chat_server/internal/infra/config"
)

func newApp(grpcSrv *kgrpc.Server, httpSrv *khttp.Server) *kratos.App {
	return kratos.New(
		kratos.Name("user_service"),
		kratos.Version("v1.0.0"),
		kratos.Logger(klog.GetLogger()),
		kratos.Server(grpcSrv, httpSrv),
	)
}

func wireApp(conf *config.Config) (*kratos.App, func(), error) {
	panic(wire.Build(
		server.ProviderSet,
		service.ProviderSet,
		biz.ProviderSet,
		data.ProviderSet,
		newApp,
	))
}
