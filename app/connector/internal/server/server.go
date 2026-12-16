package server

import (
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/google/wire"

	"chat_server/app/connector/internal/biz"
)

var _ transport.Server = (*biz.ConnectorServer)(nil)

var ProviderSet = wire.NewSet(ProvideHTTPServer, NewGRPCServer)
