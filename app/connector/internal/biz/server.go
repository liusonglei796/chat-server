package biz

import (
	"context"
	"fmt"

	"chat_server/internal/infra/config"
	"chat_server/internal/infra/connroute"
)

type ConnectorServer struct {
	Hub *ConnHub
}

func NewConnectorServer(routeStore connroute.Store, connGrpcAddr string) *ConnectorServer {
	return &ConnectorServer{
		Hub: NewConnHub(routeStore, connGrpcAddr),
	}
}

func ProvideConnectorServer(routeStore connroute.Store, conf *config.Config, incomingProducer IncomingMessageProducer) *ConnectorServer {
	grpcPort := conf.MainConfig.GrpcPort
	if grpcPort == 0 {
		grpcPort = 8001
	}
	grpcAddr := conf.MainConfig.GrpcAddr
	if grpcAddr == "" {
		grpcAddr = fmt.Sprintf("127.0.0.1:%d", grpcPort)
	}
	srv := NewConnectorServer(routeStore, grpcAddr)
	srv.GetHub().SetIncomingProducer(incomingProducer)
	return srv
}

func ProvideConnHub(cs *ConnectorServer) *ConnHub {
	return cs.GetHub()
}

func (cs *ConnectorServer) Start(ctx context.Context) error {
	if cs == nil || cs.Hub == nil {
		return nil
	}
	cs.Hub.Start()
	return nil
}

func (cs *ConnectorServer) Stop(ctx context.Context) error {
	if cs == nil || cs.Hub == nil {
		return nil
	}
	cs.Hub.Close()
	return nil
}

func (cs *ConnectorServer) GetHub() *ConnHub {
	return cs.Hub
}
