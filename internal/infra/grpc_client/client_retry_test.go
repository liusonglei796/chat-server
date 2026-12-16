package grpc_client

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	kratosmd "github.com/go-kratos/kratos/v2/metadata"
	"github.com/go-kratos/kratos/v2/middleware/circuitbreaker"
	kmetadata "github.com/go-kratos/kratos/v2/middleware/metadata"
	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/retry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	connectorpb "chat_server/api/gen/connector"
	"chat_server/pkg/interceptor"
)

type comprehensiveMockServer struct {
	connectorpb.UnimplementedConnectorServiceServer
	callCount      int32
	failBeforeCall int32
	receivedKeys   []string
	receivedUsers  []string
	receivedCustom []string
	mu             sync.Mutex
	returnErr      error
}

func (s *comprehensiveMockServer) PushMessage(ctx context.Context, req *connectorpb.PushMessageRequest) (*connectorpb.PushMessageResponse, error) {
	current := atomic.AddInt32(&s.callCount, 1)

	md, ok := metadata.FromIncomingContext(ctx)
	s.mu.Lock()
	if ok {
		if keys := md.Get(string(interceptor.IdempotencyKey)); len(keys) > 0 {
			s.receivedKeys = append(s.receivedKeys, keys[0])
		}
		if users := md.Get(string(interceptor.UserIDKey)); len(users) > 0 {
			s.receivedUsers = append(s.receivedUsers, users[0])
		}
	}
	if kmd, kok := kratosmd.FromServerContext(ctx); kok {
		if tenant := kmd.Get("x-md-tenant"); tenant != "" {
			s.receivedCustom = append(s.receivedCustom, tenant)
		}
	}
	s.mu.Unlock()

	if s.returnErr != nil {
		return nil, s.returnErr
	}

	threshold := s.failBeforeCall
	if threshold == 0 {
		threshold = 3
	}
	if current < threshold {
		return nil, status.Error(codes.Unavailable, "temporary connection reset")
	}
	return &connectorpb.PushMessageResponse{Success: true}, nil
}

func startRetryMockServer(t *testing.T, mockSvc *comprehensiveMockServer) (string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	s := kgrpc.NewServer(
		kgrpc.Listener(lis),
		kgrpc.Middleware(
			kmetadata.Server(kmetadata.WithPropagatedPrefix("x-user-id", "x-idempotency-key", "x-md-")),
		),
	)
	connectorpb.RegisterConnectorServiceServer(s, mockSvc)

	go func() {
		_ = s.Start(context.Background())
	}()

	cleanup := func() {
		_ = s.Stop(context.Background())
	}
	return lis.Addr().String(), cleanup
}

func TestGrpcClient_RetryAndPassSameIdempotencyKey(t *testing.T) {
	mockSvc := &comprehensiveMockServer{}
	addr, cleanup := startRetryMockServer(t, mockSvc)
	defer cleanup()

	retryOpts := []retry.CallOption{
		retry.WithMax(3),
		retry.WithPerRetryTimeout(2 * time.Second),
		retry.WithBackoff(retry.BackoffExponentialWithJitter(10*time.Millisecond, 0.1)),
		retry.WithCodes(codes.Unavailable, codes.ResourceExhausted),
	}

	conn, err := kgrpc.DialInsecure(
		context.Background(),
		kgrpc.WithEndpoint(addr),
		kgrpc.WithTimeout(15*time.Second),
		kgrpc.WithMiddleware(defaultClientMiddlewares()...),
		kgrpc.WithUnaryInterceptor(
			retry.UnaryClientInterceptor(retryOpts...),
			interceptor.RetryBudgetInterceptor(100*time.Millisecond),
		),
	)
	require.NoError(t, err)
	defer conn.Close()

	client := connectorpb.NewConnectorServiceClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const expectedIdempKey = "biz-idemp-key-99999"
	const expectedUserID = "U_retry_sender"
	ctx = interceptor.ContextWithIdempotencyKey(ctx, expectedIdempKey)
	ctx = context.WithValue(ctx, interceptor.UserIDKey, expectedUserID)
	ctx = kratosmd.NewServerContext(ctx, kratosmd.Metadata{
		"x-md-tenant": []string{"tenant-alpha"},
	})

	resp, err := client.PushMessage(ctx, &connectorpb.PushMessageRequest{
		TargetUserId: "U_retry_test",
		MessageUuid:  "msg-123",
	})

	assert.NoError(t, err)
	require.NotNil(t, resp)
	assert.True(t, resp.Success)
	assert.Equal(t, int32(3), atomic.LoadInt32(&mockSvc.callCount), "临时错误应重试直到第 3 次成功")

	mockSvc.mu.Lock()
	assert.Len(t, mockSvc.receivedKeys, 3, "每次重试都应携带业务幂等键")
	assert.Len(t, mockSvc.receivedUsers, 3, "每次重试都应携带 x-user-id")
	assert.Len(t, mockSvc.receivedCustom, 3, "每次重试都应传播 x-md-* 元数据")
	for i := 0; i < 3; i++ {
		assert.Equal(t, expectedIdempKey, mockSvc.receivedKeys[i], "第 %d 次重试的业务幂等键必须一致", i+1)
		assert.Equal(t, expectedUserID, mockSvc.receivedUsers[i], "第 %d 次重试的用户身份必须一致", i+1)
		assert.Equal(t, "tenant-alpha", mockSvc.receivedCustom[i], "第 %d 次重试的 x-md-tenant 必须一致", i+1)
	}
	mockSvc.mu.Unlock()
}

func TestGrpcClient_AbortRetryWhenBudgetExhausted(t *testing.T) {
	mockSvc := &comprehensiveMockServer{}
	addr, cleanup := startRetryMockServer(t, mockSvc)
	defer cleanup()

	retryOpts := []retry.CallOption{
		retry.WithMax(3),
		retry.WithBackoff(retry.BackoffLinear(50 * time.Millisecond)),
		retry.WithCodes(codes.Unavailable),
	}

	conn, err := kgrpc.DialInsecure(
		context.Background(),
		kgrpc.WithEndpoint(addr),
		kgrpc.WithTimeout(15*time.Second),
		kgrpc.WithMiddleware(defaultClientMiddlewares()...),
		kgrpc.WithUnaryInterceptor(
			retry.UnaryClientInterceptor(retryOpts...),
			interceptor.RetryBudgetInterceptor(100*time.Millisecond),
		),
	)
	require.NoError(t, err)
	defer conn.Close()

	client := connectorpb.NewConnectorServiceClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_, err = client.PushMessage(ctx, &connectorpb.PushMessageRequest{
		TargetUserId: "U_retry_test",
	})

	assert.Error(t, err)
	assert.Equal(t, codes.DeadlineExceeded, status.Code(err), "预算不足时应主动返回 DeadlineExceeded 终止请求")
	assert.Equal(t, int32(0), atomic.LoadInt32(&mockSvc.callCount), "预算不足时服务端不应收到任何调用")
}

func TestGrpcClient_DoNotRetryBusinessErrors(t *testing.T) {
	mockSvc := &comprehensiveMockServer{
		returnErr: kerrors.BadRequest("INVALID_ARG", "invalid argument error"),
	}
	addr, cleanup := startRetryMockServer(t, mockSvc)
	defer cleanup()

	retryOpts := []retry.CallOption{
		retry.WithMax(3),
		retry.WithCodes(codes.Unavailable, codes.ResourceExhausted),
	}

	conn, err := kgrpc.DialInsecure(
		context.Background(),
		kgrpc.WithEndpoint(addr),
		kgrpc.WithTimeout(15*time.Second),
		kgrpc.WithMiddleware(defaultClientMiddlewares()...),
		kgrpc.WithUnaryInterceptor(
			retry.UnaryClientInterceptor(retryOpts...),
			interceptor.RetryBudgetInterceptor(100*time.Millisecond),
		),
	)
	require.NoError(t, err)
	defer conn.Close()

	client := connectorpb.NewConnectorServiceClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, err = client.PushMessage(ctx, &connectorpb.PushMessageRequest{
		TargetUserId: "U_retry_test",
	})

	assert.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.True(t, kerrors.IsBadRequest(err))
	assert.Equal(t, int32(1), atomic.LoadInt32(&mockSvc.callCount), "业务错误只能执行 1 次，绝对不可重试")
}

func TestGrpcClient_CircuitBreakerWrapsRetries(t *testing.T) {
	mockSvc := &comprehensiveMockServer{
		returnErr: kerrors.ServiceUnavailable("UNAVAILABLE", "downstream unavailable"),
	}
	addr, cleanup := startRetryMockServer(t, mockSvc)
	defer cleanup()

	retryOpts := []retry.CallOption{
		retry.WithMax(2),
		retry.WithBackoff(retry.BackoffLinear(1 * time.Millisecond)),
		retry.WithCodes(codes.Unavailable, codes.ResourceExhausted),
	}

	conn, err := kgrpc.DialInsecure(
		context.Background(),
		kgrpc.WithEndpoint(addr),
		kgrpc.WithTimeout(15*time.Second),
		kgrpc.WithMiddleware(defaultClientMiddlewares()...),
		kgrpc.WithUnaryInterceptor(
			retry.UnaryClientInterceptor(retryOpts...),
			interceptor.RetryBudgetInterceptor(100*time.Millisecond),
		),
	)
	require.NoError(t, err)
	defer conn.Close()

	client := connectorpb.NewConnectorServiceClient(conn)
	ctx := context.Background()

	var tripped int
	for i := 0; i < 150; i++ {
		_, err := client.PushMessage(ctx, &connectorpb.PushMessageRequest{TargetUserId: "U_cb_retry"})
		assert.Error(t, err)
		if errors.Is(err, circuitbreaker.ErrNotAllowed) {
			tripped++
		}
	}

	assert.Greater(t, tripped, 20, "SRE 熔断器应触发并返回 circuitbreaker.ErrNotAllowed")
	assert.Less(t, atomic.LoadInt32(&mockSvc.callCount), int32(340), "熔断后不应继续进入重试链")
}

func TestGetConnectorClient_PushAndPoolReuse(t *testing.T) {
	mockSvc := &comprehensiveMockServer{failBeforeCall: 2}
	addr, cleanup := startRetryMockServer(t, mockSvc)
	defer cleanup()

	c1, err := GetConnectorClient(addr)
	require.NoError(t, err)
	c2, err := GetConnectorClient(addr)
	require.NoError(t, err)
	assert.Same(t, c1, c2, "同一 addr 应复用缓存的 ConnectorServiceClient")

	ctx := interceptor.ContextWithIdempotencyKey(context.Background(), "conn-idemp-1")
	err = PushToConnector(ctx, addr, "U_target", "msg-conn-1", []byte(`{"ok":true}`))
	require.NoError(t, err)
	assert.Equal(t, int32(2), atomic.LoadInt32(&mockSvc.callCount))
	mockSvc.mu.Lock()
	assert.Equal(t, []string{"conn-idemp-1", "conn-idemp-1"}, mockSvc.receivedKeys)
	mockSvc.mu.Unlock()
}

func TestResolveServiceAddrAndDialEndpoint(t *testing.T) {
	assert.Equal(t, defaultUserServiceGRPCAddr, resolveServiceAddr("USER_SERVICE_GRPC_ADDR", defaultUserServiceGRPCAddr))
	assert.Equal(t, defaultFriendshipServiceGRPCAddr, resolveServiceAddr("FRIENDSHIP_SERVICE_GRPC_ADDR", defaultFriendshipServiceGRPCAddr))
	assert.Equal(t, defaultGroupServiceGRPCAddr, resolveServiceAddr("GROUP_SERVICE_GRPC_ADDR", defaultGroupServiceGRPCAddr))
	assert.Equal(t, defaultMessageServiceGRPCAddr, resolveServiceAddr("MESSAGE_SERVICE_GRPC_ADDR", defaultMessageServiceGRPCAddr))

	t.Setenv("USER_SERVICE_GRPC_ADDR", "  127.0.0.1:15051 ")
	assert.Equal(t, "127.0.0.1:15051", resolveServiceAddr("USER_SERVICE_GRPC_ADDR", defaultUserServiceGRPCAddr))

	t.Setenv("USER_SERVICE_GRPC_ADDR", "   ")
	assert.Equal(t, defaultUserServiceGRPCAddr, resolveServiceAddr("USER_SERVICE_GRPC_ADDR", defaultUserServiceGRPCAddr))

	mockSvc := &comprehensiveMockServer{failBeforeCall: 2}
	addr, cleanup := startRetryMockServer(t, mockSvc)
	defer cleanup()

	conn, err := dialEndpoint(addr, []retry.CallOption{
		retry.WithMax(2),
		retry.WithCodes(codes.Unavailable),
	})
	require.NoError(t, err)
	defer conn.Close()

	client := connectorpb.NewConnectorServiceClient(conn)
	resp, err := client.PushMessage(context.Background(), &connectorpb.PushMessageRequest{
		TargetUserId: "U_dns",
		MessageUuid:  "msg-dns-1",
	})
	require.NoError(t, err)
	assert.True(t, resp.Success)
	assert.Equal(t, int32(2), atomic.LoadInt32(&mockSvc.callCount))
}

func TestGetConnectorClient_EvictsStaleIdleEntry(t *testing.T) {
	mockSvc1 := &comprehensiveMockServer{failBeforeCall: 1}
	addr1, cleanup1 := startRetryMockServer(t, mockSvc1)
	defer cleanup1()

	mockSvc2 := &comprehensiveMockServer{failBeforeCall: 1}
	addr2, cleanup2 := startRetryMockServer(t, mockSvc2)
	defer cleanup2()

	connectorMu.Lock()
	origTTL := connectorClientIdleTTL
	origNow := connectorNow
	curNow := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	connectorClientIdleTTL = 1 * time.Minute
	connectorNow = func() time.Time { return curNow }
	connectorMu.Unlock()

	t.Cleanup(func() {
		connectorMu.Lock()
		connectorClientIdleTTL = origTTL
		connectorNow = origNow
		pruneStaleConnectorClientsLocked(time.Now().Add(24*time.Hour), "")
		for _, addr := range []string{addr1, addr2} {
			if val, ok := connectorClients.LoadAndDelete(addr); ok {
				if e, ok := val.(*connectorClientEntry); ok && e != nil && e.conn != nil {
					_ = e.conn.Close()
				}
			}
		}
		connectorMu.Unlock()
	})

	c1, err := GetConnectorClient(addr1)
	require.NoError(t, err)

	val, ok := connectorClients.Load(addr1)
	require.True(t, ok)
	entry1 := val.(*connectorClientEntry)

	connectorMu.Lock()
	curNow = curNow.Add(2 * time.Minute)
	connectorMu.Unlock()

	_, err = GetConnectorClient(addr2)
	require.NoError(t, err)

	_, stillCached := connectorClients.Load(addr1)
	assert.False(t, stillCached, "stale idle pod entry should be evicted")
	assert.Equal(t, "SHUTDOWN", entry1.conn.GetState().String())

	c1New, err := GetConnectorClient(addr1)
	require.NoError(t, err)
	assert.NotSame(t, c1, c1New, "re-dialing evicted addr should allocate a new client")
}
