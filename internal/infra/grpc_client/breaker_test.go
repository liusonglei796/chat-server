package grpc_client_test

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/middleware/circuitbreaker"
	kmetadata "github.com/go-kratos/kratos/v2/middleware/metadata"
	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	connectorpb "chat_server/api/gen/connector"
)

type mockConnectorServiceForBreaker struct {
	connectorpb.UnimplementedConnectorServiceServer

	pushCallCount        int32
	pushToUsersCallCount int32

	pushErrHandler func(count int) error
}

func (s *mockConnectorServiceForBreaker) PushMessage(ctx context.Context, req *connectorpb.PushMessageRequest) (*connectorpb.PushMessageResponse, error) {
	cnt := int(atomic.AddInt32(&s.pushCallCount, 1))
	if s.pushErrHandler != nil {
		if err := s.pushErrHandler(cnt); err != nil {
			return nil, err
		}
	}
	return &connectorpb.PushMessageResponse{Success: true}, nil
}

func (s *mockConnectorServiceForBreaker) PushMessageToUsers(ctx context.Context, req *connectorpb.PushMessageToUsersRequest) (*connectorpb.PushMessageToUsersResponse, error) {
	atomic.AddInt32(&s.pushToUsersCallCount, 1)
	return &connectorpb.PushMessageToUsersResponse{}, nil
}

func startMockBreakerServer(t *testing.T, svc *mockConnectorServiceForBreaker) (string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	s := kgrpc.NewServer(
		kgrpc.Listener(lis),
		kgrpc.Middleware(
			kmetadata.Server(kmetadata.WithPropagatedPrefix("x-user-id", "x-idempotency-key", "x-md-")),
		),
	)
	connectorpb.RegisterConnectorServiceServer(s, svc)

	go func() {
		_ = s.Start(context.Background())
	}()

	cleanup := func() {
		_ = s.Stop(context.Background())
	}
	return lis.Addr().String(), cleanup
}

func dialTestConnectorClient(t *testing.T, addr string) connectorpb.ConnectorServiceClient {
	t.Helper()
	conn, err := kgrpc.DialInsecure(
		context.Background(),
		kgrpc.WithEndpoint(addr),
		kgrpc.WithTimeout(5*time.Second),
		kgrpc.WithMiddleware(
			circuitbreaker.Client(),
			kmetadata.Client(kmetadata.WithPropagatedPrefix("x-user-id", "x-idempotency-key", "x-md-")),
		),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return connectorpb.NewConnectorServiceClient(conn)
}

func TestCircuitBreaker_MethodLevelIsolation(t *testing.T) {
	mockSvc := &mockConnectorServiceForBreaker{
		pushErrHandler: func(count int) error {
			return kerrors.ServiceUnavailable("CONNECTOR_UNAVAILABLE", "connector connection timeout")
		},
	}

	addr, cleanup := startMockBreakerServer(t, mockSvc)
	defer cleanup()

	client := dialTestConnectorClient(t, addr)
	ctx := context.Background()

	var breakerBlocked int
	for i := 0; i < 150; i++ {
		_, err := client.PushMessage(ctx, &connectorpb.PushMessageRequest{TargetUserId: "u1"})
		assert.Error(t, err)
		if errors.Is(err, circuitbreaker.ErrNotAllowed) {
			breakerBlocked++
		}
	}

	assert.Greater(t, breakerBlocked, 0, "重复 503 错误应触发 SRE 熔断并返回 circuitbreaker.ErrNotAllowed")
	assert.Less(t, atomic.LoadInt32(&mockSvc.pushCallCount), int32(150), "熔断触发后客户端应本地快速失败")

	pushUsersResp, err := client.PushMessageToUsers(ctx, &connectorpb.PushMessageToUsersRequest{TargetUserIds: []string{"u1"}})
	assert.NoError(t, err, "Method-level 熔断隔离：PushMessageToUsers 不应被 PushMessage 熔断株连")
	assert.NotNil(t, pushUsersResp)
	assert.Equal(t, int32(1), atomic.LoadInt32(&mockSvc.pushToUsersCallCount))
}

func TestCircuitBreaker_Exclude4xxBusinessErrors(t *testing.T) {
	mockSvc := &mockConnectorServiceForBreaker{
		pushErrHandler: func(count int) error {
			if count%2 == 0 {
				return kerrors.NotFound("USER_NOT_FOUND", "user not found")
			}
			return kerrors.BadRequest("INVALID_USER_ID", "invalid user id")
		},
	}

	addr, cleanup := startMockBreakerServer(t, mockSvc)
	defer cleanup()

	client := dialTestConnectorClient(t, addr)
	ctx := context.Background()

	for i := 0; i < 150; i++ {
		_, err := client.PushMessage(ctx, &connectorpb.PushMessageRequest{TargetUserId: "bad_user"})
		assert.Error(t, err)
		assert.False(t, errors.Is(err, circuitbreaker.ErrNotAllowed), "4xx 错误不应触发熔断")
		assert.True(t, kerrors.IsBadRequest(err) || kerrors.IsNotFound(err), "应保留 4xx 语义错误: %v", err)
	}

	assert.Equal(t, int32(150), atomic.LoadInt32(&mockSvc.pushCallCount))
	_, err := client.PushMessage(ctx, &connectorpb.PushMessageRequest{TargetUserId: "bad_user"})
	assert.Error(t, err)
	assert.False(t, errors.Is(err, circuitbreaker.ErrNotAllowed))
	assert.Equal(t, int32(151), atomic.LoadInt32(&mockSvc.pushCallCount))
}

func TestCircuitBreaker_TripOn5xxAndRecover(t *testing.T) {
	var failSwitch int32 = 1

	mockSvc := &mockConnectorServiceForBreaker{
		pushErrHandler: func(count int) error {
			if atomic.LoadInt32(&failSwitch) == 1 {
				if count%2 == 0 {
					return kerrors.InternalServer("INTERNAL_ERR", "internal server error")
				}
				return kerrors.ServiceUnavailable("DOWNSTREAM_CRASH", "downstream crash")
			}
			return nil
		},
	}

	addr, cleanup := startMockBreakerServer(t, mockSvc)
	defer cleanup()

	client := dialTestConnectorClient(t, addr)
	ctx := context.Background()

	var notAllowedCount int
	for i := 0; i < 150; i++ {
		_, err := client.PushMessage(ctx, &connectorpb.PushMessageRequest{TargetUserId: "u1"})
		assert.Error(t, err)
		if errors.Is(err, circuitbreaker.ErrNotAllowed) {
			notAllowedCount++
		}
	}
	assert.Greater(t, notAllowedCount, 20, "连续 500/503 错误应使 SRE 熔断器打开并返回 circuitbreaker.ErrNotAllowed")

	atomic.StoreInt32(&failSwitch, 0)
	time.Sleep(3200 * time.Millisecond)

	resp, err := client.PushMessage(ctx, &connectorpb.PushMessageRequest{TargetUserId: "u1"})
	assert.NoError(t, err, "窗口过期后 SRE 熔断器应恢复放行")
	assert.True(t, resp.Success)

	resp2, err := client.PushMessage(ctx, &connectorpb.PushMessageRequest{TargetUserId: "u1"})
	assert.NoError(t, err)
	assert.True(t, resp2.Success)
}
