package grpc_client

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/middleware"
	"github.com/go-kratos/kratos/v2/middleware/circuitbreaker"
	kmetadata "github.com/go-kratos/kratos/v2/middleware/metadata"
	"github.com/go-kratos/kratos/v2/transport"
	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/retry"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"

	authpb "chat_server/api/gen/auth"
	connectorpb "chat_server/api/gen/connector"
	friendshippb "chat_server/api/gen/friendship"
	grouppb "chat_server/api/gen/group"
	messagepb "chat_server/api/gen/message"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/logger"
	"chat_server/pkg/interceptor"
)

const (
	defaultUserServiceGRPCAddr       = "user-service:50051"
	defaultFriendshipServiceGRPCAddr = "friendship-service:50054"
	defaultGroupServiceGRPCAddr      = "group-service:50055"
	defaultMessageServiceGRPCAddr    = "message-service:50056"
)

var (
	UserClient       userpb.UserServiceClient
	AuthClient       authpb.AuthServiceClient
	FriendshipClient friendshippb.FriendshipServiceClient
	GroupClient      grouppb.GroupServiceClient
	MessageClient    messagepb.MessageServiceClient
	once             sync.Once
)

func contextMetadataBridgeMiddleware() middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if tr, ok := transport.FromClientContext(ctx); ok {
				if userID := interceptor.GetUserIDFromContext(ctx); userID != "" {
					tr.RequestHeader().Set(string(interceptor.UserIDKey), userID)
				}
				if idempKey := interceptor.GetIdempotencyKeyFromContext(ctx); idempKey != "" {
					tr.RequestHeader().Set(string(interceptor.IdempotencyKey), idempKey)
				}
			}
			return handler(ctx, req)
		}
	}
}

func defaultClientMiddlewares() []middleware.Middleware {
	return []middleware.Middleware{
		circuitbreaker.Client(),
		kmetadata.Client(kmetadata.WithPropagatedPrefix("x-user-id", "x-idempotency-key", "x-md-")),
		contextMetadataBridgeMiddleware(),
	}
}

func resolveServiceAddr(envKey, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
		return v
	}
	return fallback
}

func dialEndpoint(endpoint string, retryOpts []retry.CallOption) (*grpc.ClientConn, error) {
	return kgrpc.DialInsecure(
		context.Background(),
		kgrpc.WithEndpoint(endpoint),
		kgrpc.WithTimeout(15*time.Second),
		kgrpc.WithMiddleware(defaultClientMiddlewares()...),
		kgrpc.WithUnaryInterceptor(
			retry.UnaryClientInterceptor(retryOpts...),
			interceptor.RetryBudgetInterceptor(interceptor.DefaultClientRPCRetryBudget),
		),
	)
}

func Init() {
	once.Do(func() {
		retryOpts := []retry.CallOption{
			retry.WithMax(3),
			retry.WithPerRetryTimeout(5 * time.Second),
			retry.WithBackoff(retry.BackoffExponentialWithJitter(50*time.Millisecond, 0.1)),
			retry.WithCodes(codes.Unavailable, codes.ResourceExhausted),
			retry.WithOnRetryCallback(func(ctx context.Context, attempt uint, err error) {
				logger.FromContext(ctx).Warn("gRPC 客户端临时错误自动重试",
					zap.Uint("attempt", attempt),
					zap.Error(err),
				)
			}),
		}

		mustDial := func(name, envKey, fallback string) *grpc.ClientConn {
			addr := resolveServiceAddr(envKey, fallback)
			conn, err := dialEndpoint(addr, retryOpts)
			if err != nil {
				log.Fatalf("failed to connect %s (%s): %v", name, addr, err)
			}
			return conn
		}

		userConn := mustDial("user_service", "USER_SERVICE_GRPC_ADDR", defaultUserServiceGRPCAddr)
		UserClient = userpb.NewUserServiceClient(userConn)
		AuthClient = authpb.NewAuthServiceClient(userConn)

		FriendshipClient = friendshippb.NewFriendshipServiceClient(
			mustDial("friendship_service", "FRIENDSHIP_SERVICE_GRPC_ADDR", defaultFriendshipServiceGRPCAddr),
		)
		GroupClient = grouppb.NewGroupServiceClient(
			mustDial("group_service", "GROUP_SERVICE_GRPC_ADDR", defaultGroupServiceGRPCAddr),
		)
		MessageClient = messagepb.NewMessageServiceClient(
			mustDial("message_service", "MESSAGE_SERVICE_GRPC_ADDR", defaultMessageServiceGRPCAddr),
		)
	})
}

func GetUserStatus(ctx context.Context, userId string) (int8, error) {
	if UserClient == nil {
		return 0, kerrors.ServiceUnavailable("SERVER_BUSY", "user grpc client not initialized")
	}
	rsp, err := UserClient.GetUserStatus(ctx, &userpb.GetUserStatusRequest{UserId: userId})
	if err != nil {
		return 0, err
	}
	return int8(rsp.Status), nil
}

func CheckFriendshipStatus(ctx context.Context, userId, friendId string) (int8, error) {
	if FriendshipClient == nil {
		return 0, kerrors.ServiceUnavailable("SERVER_BUSY", "relation grpc client not initialized")
	}
	rsp, err := FriendshipClient.CheckFriendship(ctx, &friendshippb.CheckFriendshipRequest{UserId: userId, FriendId: friendId})
	if err != nil {
		return 0, err
	}
	return int8(rsp.Status), nil
}

func CheckGroupMember(ctx context.Context, groupId, userId string) (bool, error) {
	if GroupClient == nil {
		return false, kerrors.ServiceUnavailable("SERVER_BUSY", "grpc client not initialized")
	}
	rsp, err := GroupClient.CheckGroupMember(ctx, &grouppb.CheckGroupMemberRequest{GroupId: groupId, UserId: userId})
	if err != nil {
		return false, err
	}
	return rsp.IsMember, nil
}

func GetGroupDetail(ctx context.Context, userId, groupId string) (*grouppb.GetGroupDetailResponse, error) {
	if GroupClient == nil {
		return nil, kerrors.ServiceUnavailable("SERVER_BUSY", "grpc client not initialized")
	}
	rsp, err := GroupClient.GetGroupDetail(ctx, &grouppb.GetGroupDetailRequest{UserId: userId, GroupId: groupId})
	if err != nil {
		return nil, err
	}
	return rsp, nil
}

func ListGroupMemberIds(ctx context.Context, groupId string) ([]string, error) {
	if GroupClient == nil {
		return nil, kerrors.ServiceUnavailable("SERVER_BUSY", "grpc client not initialized")
	}
	rsp, err := GroupClient.ListGroupMemberIds(ctx, &grouppb.ListGroupMemberIdsRequest{GroupId: groupId})
	if err != nil {
		return nil, err
	}
	return rsp.UserIds, nil
}

func BatchGetPublicUserInfo(ctx context.Context, userIds []string) ([]*userpb.PublicUserInfo, error) {
	if UserClient == nil {
		return nil, kerrors.ServiceUnavailable("SERVER_BUSY", "user grpc client not initialized")
	}
	if len(userIds) == 0 {
		return []*userpb.PublicUserInfo{}, nil
	}
	rsp, err := UserClient.BatchGetPublicUserInfo(ctx, &userpb.BatchGetPublicUserInfoRequest{UserIds: userIds})
	if err != nil {
		return nil, err
	}
	return rsp.Users, nil
}

func GetPublicUserInfo(ctx context.Context, userId string) (*userpb.PublicUserInfo, error) {
	if UserClient == nil {
		return nil, kerrors.ServiceUnavailable("SERVER_BUSY", "user grpc client not initialized")
	}
	rsp, err := UserClient.GetPublicUserInfo(ctx, &userpb.GetPublicUserInfoRequest{TargetId: userId})
	if err != nil {
		return nil, err
	}
	return &userpb.PublicUserInfo{
		Uuid:      rsp.Uuid,
		Nickname:  rsp.Nickname,
		Avatar:    rsp.Avatar,
		Gender:    rsp.Gender,
		Birthday:  rsp.Birthday,
		Signature: rsp.Signature,
	}, nil
}

func SendMessage(ctx context.Context, req *messagepb.SendMessageRequest) (*messagepb.SendMessageResponse, error) {
	if MessageClient == nil {
		return nil, kerrors.ServiceUnavailable("SERVER_BUSY", "message grpc client not initialized")
	}
	return MessageClient.SendMessage(ctx, req)
}

func GetMessages(ctx context.Context, req *messagepb.GetMessagesRequest) (*messagepb.GetMessagesResponse, error) {
	if MessageClient == nil {
		return nil, kerrors.ServiceUnavailable("SERVER_BUSY", "message grpc client not initialized")
	}
	return MessageClient.GetMessages(ctx, req)
}

const defaultConnectorClientIdleTTL = 15 * time.Minute

type connectorClientEntry struct {
	client   connectorpb.ConnectorServiceClient
	conn     *grpc.ClientConn
	lastUsed atomic.Int64
}

var (
	connectorClients       sync.Map
	connectorMu            sync.Mutex
	connectorClientIdleTTL = defaultConnectorClientIdleTTL
	connectorNow           = time.Now
)

func pruneStaleConnectorClientsLocked(now time.Time, keepAddr string) {
	var toClose []*grpc.ClientConn
	connectorClients.Range(func(k, v any) bool {
		addr, _ := k.(string)
		if addr == keepAddr {
			return true
		}
		entry, ok := v.(*connectorClientEntry)
		if !ok || entry == nil || entry.conn == nil {
			connectorClients.Delete(k)
			return true
		}
		state := entry.conn.GetState()
		if state == connectivity.Shutdown {
			connectorClients.Delete(k)
			return true
		}
		if connectorClientIdleTTL > 0 && now.Sub(time.Unix(0, entry.lastUsed.Load())) >= connectorClientIdleTTL {
			connectorClients.Delete(k)
			toClose = append(toClose, entry.conn)
		}
		return true
	})
	for _, conn := range toClose {
		_ = conn.Close()
	}
}

func GetConnectorClient(addr string) (connectorpb.ConnectorServiceClient, error) {
	now := connectorNow()
	if val, ok := connectorClients.Load(addr); ok {
		entry := val.(*connectorClientEntry)
		if entry != nil && entry.conn != nil && entry.conn.GetState() != connectivity.Shutdown {
			entry.lastUsed.Store(now.UnixNano())
			return entry.client, nil
		}
	}
	connectorMu.Lock()
	defer connectorMu.Unlock()
	now = connectorNow()
	pruneStaleConnectorClientsLocked(now, addr)

	if val, ok := connectorClients.Load(addr); ok {
		entry := val.(*connectorClientEntry)
		if entry != nil && entry.conn != nil && entry.conn.GetState() != connectivity.Shutdown {
			entry.lastUsed.Store(now.UnixNano())
			return entry.client, nil
		}
	}

	retryOpts := []retry.CallOption{
		retry.WithMax(2),
		retry.WithPerRetryTimeout(2 * time.Second),
		retry.WithBackoff(retry.BackoffExponentialWithJitter(50*time.Millisecond, 0.1)),
		retry.WithCodes(codes.Unavailable, codes.ResourceExhausted),
	}

	conn, err := dialEndpoint(addr, retryOpts)
	if err != nil {
		return nil, err
	}
	entry := &connectorClientEntry{
		client: connectorpb.NewConnectorServiceClient(conn),
		conn:   conn,
	}
	entry.lastUsed.Store(now.UnixNano())
	connectorClients.Store(addr, entry)
	return entry.client, nil
}

func PushToConnector(ctx context.Context, connectorAddr string, targetUserId string, messageUuid string, payload []byte) error {
	client, err := GetConnectorClient(connectorAddr)
	if err != nil {
		return err
	}
	rsp, err := client.PushMessage(ctx, &connectorpb.PushMessageRequest{
		TargetUserId: targetUserId,
		MessageUuid:  messageUuid,
		Payload:      payload,
	})
	if err != nil {
		return err
	}
	if !rsp.Success {
		return fmt.Errorf("connector push failed: %s", rsp.ErrorMsg)
	}
	return nil
}

func PushToConnectorUsers(ctx context.Context, connectorAddr string, targetUserIds []string, messageUuid string, payload []byte) ([]string, error) {
	client, err := GetConnectorClient(connectorAddr)
	if err != nil {
		return nil, err
	}
	rsp, err := client.PushMessageToUsers(ctx, &connectorpb.PushMessageToUsersRequest{
		TargetUserIds: targetUserIds,
		MessageUuid:   messageUuid,
		Payload:       payload,
	})
	if err != nil {
		return nil, err
	}
	if rsp == nil {
		return nil, fmt.Errorf("connector push to users returned empty response")
	}
	return rsp.FailedUserIds, nil
}

func KickConnectorClient(ctx context.Context, connectorAddr, targetUserId, reason, kickerConnAddr string) (bool, error) {
	client, err := GetConnectorClient(connectorAddr)
	if err != nil {
		return false, err
	}
	rsp, err := client.KickConnection(ctx, &connectorpb.KickConnectionRequest{
		TargetUserId:   targetUserId,
		Reason:         reason,
		KickerConnAddr: kickerConnAddr,
	})
	if err != nil {
		return false, err
	}
	if rsp == nil {
		return false, nil
	}
	return rsp.Kicked, nil
}
