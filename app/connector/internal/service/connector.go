package service

import (
	"context"

	connectorpb "chat_server/api/gen/connector"
	"chat_server/app/connector/internal/biz"
)

var _ connectorpb.ConnectorServiceServer = (*ConnectorService)(nil)

type ConnectorService struct {
	connectorpb.UnimplementedConnectorServiceServer
	hub *biz.ConnHub
}

type ConnectorGrpcServer = ConnectorService

func NewConnectorService(hub *biz.ConnHub) *ConnectorService {
	return &ConnectorService{
		hub: hub,
	}
}

func NewConnectorGrpcServer(hub *biz.ConnHub) *ConnectorService {
	return NewConnectorService(hub)
}

func (s *ConnectorService) PushMessage(ctx context.Context, req *connectorpb.PushMessageRequest) (*connectorpb.PushMessageResponse, error) {
	if req.TargetUserId == "" {
		return &connectorpb.PushMessageResponse{
			Success:  false,
			ErrorMsg: "target_user_id is empty",
		}, nil
	}

	client := s.hub.GetClient(req.TargetUserId)
	if client == nil {
		return &connectorpb.PushMessageResponse{
			Success:  false,
			ErrorMsg: "user not online on this connector",
		}, nil
	}

	if !client.TrySend(req.Payload, req.MessageUuid) {
		return &connectorpb.PushMessageResponse{
			Success:  false,
			ErrorMsg: "user not reachable (connection closed or send queue full)",
		}, nil
	}
	return &connectorpb.PushMessageResponse{
		Success: true,
	}, nil
}

func (s *ConnectorService) PushMessageToUsers(ctx context.Context, req *connectorpb.PushMessageToUsersRequest) (*connectorpb.PushMessageToUsersResponse, error) {
	var failedUserIds []string
	for _, uid := range req.TargetUserIds {
		client := s.hub.GetClient(uid)
		if client == nil {
			failedUserIds = append(failedUserIds, uid)
			continue
		}

		if !client.TrySend(req.Payload, req.MessageUuid) {
			failedUserIds = append(failedUserIds, uid)
		}
	}
	return &connectorpb.PushMessageToUsersResponse{
		FailedUserIds: failedUserIds,
	}, nil
}

func (s *ConnectorService) KickConnection(ctx context.Context, req *connectorpb.KickConnectionRequest) (*connectorpb.KickConnectionResponse, error) {
	if req.TargetUserId == "" {
		return &connectorpb.KickConnectionResponse{Kicked: false}, nil
	}
	kicked, err := s.hub.KickLocalClientIfNotOwner(ctx, req.TargetUserId, req.Reason, req.KickerConnAddr)
	if err != nil {
		return nil, err
	}
	return &connectorpb.KickConnectionResponse{Kicked: kicked}, nil
}
