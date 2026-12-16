package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-kratos/kratos/v2"
	klog "github.com/go-kratos/kratos/v2/log"
	"github.com/go-kratos/kratos/v2/transport"
	kgrpc "github.com/go-kratos/kratos/v2/transport/grpc"
	khttp "github.com/go-kratos/kratos/v2/transport/http"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	connectorpb "chat_server/api/gen/connector"
	"chat_server/app/connector/internal/biz"
	"chat_server/app/connector/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/connroute"
	"chat_server/internal/infra/jwt"
	"chat_server/pkg/constants"
)

func init() {
	jwt.Init("test-secret-key-1234567890123456", 60, 24)
}

func TestHttpServer_HealthCheck(t *testing.T) {
	httpServer := NewHTTPServer(":0", nil)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	httpServer.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "OK", w.Body.String())

	reqPing := httptest.NewRequest(http.MethodGet, "/ping", nil)
	wPing := httptest.NewRecorder()
	httpServer.ServeHTTP(wPing, reqPing)

	assert.Equal(t, http.StatusOK, wPing.Code)
	assert.Equal(t, "OK", wPing.Body.String())
}

func TestHttpServer_ExtractWsUserID(t *testing.T) {
	req1 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req1.Header.Set("X-User-Id", "u1001")
	assert.Equal(t, "u1001", extractWsUserID(req1))

	tokenStr, err := jwt.GenerateAccessToken("u1002", false)
	assert.NoError(t, err)
	req2 := httptest.NewRequest(http.MethodGet, "/ws?token="+tokenStr, nil)
	assert.Equal(t, "u1002", extractWsUserID(req2))

	tokenStr3, err := jwt.GenerateAccessToken("u1003", false)
	assert.NoError(t, err)
	req3 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req3.Header.Set("Authorization", "Bearer "+tokenStr3)
	assert.Equal(t, "u1003", extractWsUserID(req3))

	tokenStr4, err := jwt.GenerateAccessToken("u1004", false)
	assert.NoError(t, err)
	req4 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req4.Header.Set("Sec-WebSocket-Protocol", "Bearer, "+tokenStr4)
	assert.Equal(t, "u1004", extractWsUserID(req4))

	tokenStr5, err := jwt.GenerateAccessToken("u1005", false)
	assert.NoError(t, err)
	req5 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req5.Header.Set("Sec-WebSocket-Protocol", "Bearer "+tokenStr5)
	assert.Equal(t, "u1005", extractWsUserID(req5))

	req6 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	assert.Equal(t, "", extractWsUserID(req6))
}

func TestHttpServer_UnauthorizedWs(t *testing.T) {
	httpServer := NewHTTPServer(":0", nil)

	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	w := httptest.NewRecorder()
	httpServer.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	var resp map[string]interface{}
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	assert.NoError(t, err)
	assert.Equal(t, float64(http.StatusUnauthorized), resp["code"])
	assert.Equal(t, "UNAUTHORIZED", resp["reason"])
}

func TestHttpServer_Logout(t *testing.T) {
	httpServer := NewHTTPServer(":0", nil)

	reqGet := httptest.NewRequest(http.MethodGet, "/ws/logout", nil)
	wGet := httptest.NewRecorder()
	httpServer.ServeHTTP(wGet, reqGet)
	assert.Equal(t, http.StatusMethodNotAllowed, wGet.Code)

	reqPostUnauth := httptest.NewRequest(http.MethodPost, "/ws/logout", nil)
	wPostUnauth := httptest.NewRecorder()
	httpServer.ServeHTTP(wPostUnauth, reqPostUnauth)
	assert.Equal(t, http.StatusUnauthorized, wPostUnauth.Code)
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(wPostUnauth.Body.Bytes(), &resp))
	assert.Equal(t, float64(http.StatusUnauthorized), resp["code"])
	assert.Equal(t, "UNAUTHORIZED", resp["reason"])
}

func TestHttpServer_TransportLifecycle(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()

	httpServer := NewHTTPServer(addr, nil, khttp.Listener(lis))
	var _ transport.Server = httpServer

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpServer.Start(context.Background())
	}()

	var resp *http.Response
	require.Eventually(t, func() bool {
		resp, err = http.Get("http://" + addr + "/health")
		if err != nil {
			return false
		}
		return true
	}, 2*time.Second, 10*time.Millisecond)
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "OK", string(body))

	tok, err := jwt.GenerateAccessToken("u_khttp_ws", false)
	require.NoError(t, err)
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer dialCancel()
	wsConn, _, err := websocket.Dial(dialCtx, "ws://"+addr+"/ws?token="+tok, nil)
	require.NoError(t, err)
	defer func() { _ = wsConn.CloseNow() }()

	require.NoError(t, wsConn.Write(dialCtx, websocket.MessageText, []byte(`{"action":"ping"}`)))
	msgType, pongBytes, err := wsConn.Read(dialCtx)
	require.NoError(t, err)
	assert.Equal(t, websocket.MessageText, msgType)
	assert.Equal(t, `{"action":"pong"}`, string(pongBytes))
	_ = wsConn.Close(websocket.StatusNormalClosure, "test done")

	require.NoError(t, httpServer.Stop(context.Background()))
	select {
	case err := <-errCh:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for Kratos HTTP Server Start to exit after Stop")
	}
}

func TestConnectorServer_TransportLifecycle(t *testing.T) {
	connSrv := biz.NewConnectorServer(nil, "127.0.0.1:0")
	var _ transport.Server = connSrv

	require.NoError(t, connSrv.Start(context.Background()))
	require.NoError(t, connSrv.Stop(context.Background()))
	require.NoError(t, connSrv.Stop(context.Background()))
}

func TestKratosConnector_AppAndGRPCServer(t *testing.T) {
	grpcLis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	grpcPort := grpcLis.Addr().(*net.TCPAddr).Port
	require.NoError(t, grpcLis.Close())

	httpLis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	httpPort := httpLis.Addr().(*net.TCPAddr).Port
	require.NoError(t, httpLis.Close())

	conf := &config.Config{
		MainConfig: config.MainConfig{
			Host:     "127.0.0.1",
			Port:     httpPort,
			GrpcPort: grpcPort,
		},
	}

	connSrv := biz.NewConnectorServer(nil, fmt.Sprintf("127.0.0.1:%d", grpcPort))
	svcImpl := service.NewConnectorService(connSrv.GetHub())
	grpcSrv := NewGRPCServer(conf, svcImpl)
	httpSrv := ProvideHTTPServer(connSrv, conf)
	httpAddr := fmt.Sprintf("127.0.0.1:%d", httpPort)

	app := kratos.New(
		kratos.Name("connector"),
		kratos.Version("v1.0.0"),
		kratos.Logger(klog.GetLogger()),
		kratos.StopTimeout(5*time.Second),
		kratos.Server(grpcSrv, httpSrv, connSrv),
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- app.Run()
	}()
	defer func() {
		_ = app.Stop()
	}()

	require.Eventually(t, func() bool {
		resp, err := http.Get("http://" + httpAddr + "/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 3*time.Second, 20*time.Millisecond)

	onlineClient := biz.NewUserConn(nil, "u_kratos_online")
	connSrv.GetHub().Clients.Store(onlineClient.Uuid, onlineClient)

	conn, err := kgrpc.DialInsecure(
		context.Background(),
		kgrpc.WithEndpoint(fmt.Sprintf("127.0.0.1:%d", grpcPort)),
		kgrpc.WithTimeout(3*time.Second),
	)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	grpcClient := connectorpb.NewConnectorServiceClient(conn)
	var pushResp *connectorpb.PushMessageResponse
	require.Eventually(t, func() bool {
		pushResp, err = grpcClient.PushMessage(context.Background(), &connectorpb.PushMessageRequest{
			TargetUserId: "u_kratos_online",
			MessageUuid:  "msg-kratos-1",
			Payload:      []byte(`{"hello":"kratos"}`),
		})
		return err == nil && pushResp != nil && pushResp.Success
	}, 3*time.Second, 20*time.Millisecond)

	select {
	case msg := <-onlineClient.SendQueue():
		assert.Equal(t, `{"hello":"kratos"}`, string(msg))
	case <-time.After(time.Second):
		t.Fatal("expected pushed payload in client send queue")
	}

	shortCtx, shortCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer shortCancel()
	_, budgetErr := grpcClient.PushMessage(shortCtx, &connectorpb.PushMessageRequest{
		TargetUserId: "u_kratos_online",
		MessageUuid:  "msg-kratos-budget",
		Payload:      []byte("short"),
	})
	require.Error(t, budgetErr)
	assert.Equal(t, codes.DeadlineExceeded, status.Code(budgetErr))

	require.NoError(t, app.Stop())
	select {
	case runErr := <-errCh:
		assert.NoError(t, runErr)
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for kratos.App.Run to stop")
	}
}

func TestHttpServer_MessageTooBigClosesWith1009(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()

	httpServer := NewHTTPServer(addr, nil, khttp.Listener(lis))
	errCh := make(chan error, 1)
	go func() {
		errCh <- httpServer.Start(context.Background())
	}()
	defer func() {
		_ = httpServer.Stop(context.Background())
		<-errCh
	}()

	require.Eventually(t, func() bool {
		resp, err := http.Get("http://" + addr + "/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Second, 10*time.Millisecond)

	tok, err := jwt.GenerateAccessToken("u_oversized_ws", false)
	require.NoError(t, err)
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer dialCancel()
	wsConn, _, err := websocket.Dial(dialCtx, "ws://"+addr+"/ws?token="+tok, nil)
	require.NoError(t, err)
	defer func() { _ = wsConn.CloseNow() }()

	oversized := strings.Repeat("a", 33*1024)
	require.NoError(t, wsConn.Write(dialCtx, websocket.MessageText, []byte(oversized)))

	_, _, readErr := wsConn.Read(dialCtx)
	require.Error(t, readErr)
	assert.Equal(t, websocket.StatusMessageTooBig, websocket.CloseStatus(readErr))
}

type testRouteStore struct {
	mu sync.Mutex
	kv map[string]string
}

var _ connroute.Store = (*testRouteStore)(nil)

func newTestRouteStore() *testRouteStore {
	return &testRouteStore{kv: make(map[string]string)}
}

func (s *testRouteStore) Get(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kv[key], nil
}

func (s *testRouteStore) Set(_ context.Context, key, value string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kv[key] = value
	return nil
}

func (s *testRouteStore) Expire(_ context.Context, _ string, _ time.Duration) error {
	return nil
}

func (s *testRouteStore) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(keys) == 0 || len(args) == 0 {
		return int64(0), nil
	}
	key := keys[0]
	if strings.Contains(script, `"SET"`) {
		newVal, _ := args[0].(string)
		prev := s.kv[key]
		s.kv[key] = newVal
		return prev, nil
	}
	expected, _ := args[0].(string)
	if cur, ok := s.kv[key]; ok && cur == expected {
		delete(s.kv, key)
		return int64(1), nil
	}
	return int64(0), nil
}

func (s *testRouteStore) SubmitTask(action func()) {
	if action != nil {
		action()
	}
}

func startTestHTTPConnector(t *testing.T, routeStore connroute.Store, grpcAddr string) (*biz.ConnHub, string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()

	hub := biz.NewConnHub(routeStore, grpcAddr)
	httpServer := NewHTTPServer(addr, hub, khttp.Listener(lis))
	errCh := make(chan error, 1)
	go func() {
		errCh <- httpServer.Start(context.Background())
	}()

	require.Eventually(t, func() bool {
		resp, err := http.Get("http://" + addr + "/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Second, 10*time.Millisecond)

	cleanup := func() {
		_ = httpServer.Stop(context.Background())
		<-errCh
		hub.Close()
	}
	return hub, addr, cleanup
}

func TestHttpServer_SingleSessionMutualKickSameInstanceAndGuards(t *testing.T) {
	routeStore := newTestRouteStore()
	hub, addr, cleanup := startTestHTTPConnector(t, routeStore, "127.0.0.1:18001")
	defer cleanup()

	var validMu sync.Mutex
	activeTokenID := "tok-session-1"
	hub.SetTokenValidator(func(_ context.Context, userID, tokenID string) (bool, error) {
		validMu.Lock()
		defer validMu.Unlock()
		return userID == "u_kick_same" && tokenID == activeTokenID, nil
	})

	tok1, err := jwt.GenerateAccessTokenWithID("u_kick_same", false, "tok-session-1")
	require.NoError(t, err)
	tok2, err := jwt.GenerateAccessTokenWithID("u_kick_same", false, "tok-session-2")
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsA, _, err := websocket.Dial(ctx, "ws://"+addr+"/ws?token="+tok1, nil)
	require.NoError(t, err)
	defer func() { _ = wsA.CloseNow() }()

	_, welcomeA, err := wsA.Read(ctx)
	require.NoError(t, err)
	assert.Contains(t, string(welcomeA), "欢迎来到聊天服务器")

	validMu.Lock()
	activeTokenID = "tok-session-2"
	validMu.Unlock()

	wsB, _, err := websocket.Dial(ctx, "ws://"+addr+"/ws?token="+tok2, nil)
	require.NoError(t, err)
	defer func() { _ = wsB.CloseNow() }()

	_, welcomeB, err := wsB.Read(ctx)
	require.NoError(t, err)
	assert.Contains(t, string(welcomeB), "欢迎来到聊天服务器")

	_, kickBytes, err := wsA.Read(ctx)
	require.NoError(t, err)
	var kickPayload map[string]string
	require.NoError(t, json.Unmarshal(kickBytes, &kickPayload))
	assert.Equal(t, "kick", kickPayload["type"])
	assert.Equal(t, constants.WSKickReasonDuplicateLogin, kickPayload["reason"])

	_, _, closeErr := wsA.Read(ctx)
	require.Error(t, closeErr)
	assert.Equal(t, websocket.StatusCode(constants.WSCloseCodeKicked), websocket.CloseStatus(closeErr))

	assert.Equal(t, int64(1), hub.GetOnlineCount())
	curClient := hub.GetClient("u_kick_same")
	require.NotNil(t, curClient)
	assert.Equal(t, "tok-session-2", curClient.TokenID)

	routeVal, err := routeStore.Get(ctx, connroute.Key("u_kick_same"))
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:18001", routeVal)

	_, dialResp, err := websocket.Dial(ctx, "ws://"+addr+"/ws?token="+tok1, nil)
	require.Error(t, err)
	require.NotNil(t, dialResp)
	assert.Equal(t, http.StatusUnauthorized, dialResp.StatusCode)

	staleLogoutReq, err := http.NewRequest(http.MethodPost, "http://"+addr+"/ws/logout", nil)
	require.NoError(t, err)
	staleLogoutReq.Header.Set("Authorization", "Bearer "+tok1)
	staleLogoutResp, err := http.DefaultClient.Do(staleLogoutReq)
	require.NoError(t, err)
	_ = staleLogoutResp.Body.Close()
	assert.Equal(t, http.StatusOK, staleLogoutResp.StatusCode)
	assert.NotNil(t, hub.GetClient("u_kick_same"))

	require.NoError(t, wsB.Write(ctx, websocket.MessageText, []byte(`{"action":"ping"}`)))
	_, pongB, err := wsB.Read(ctx)
	require.NoError(t, err)
	assert.Equal(t, `{"action":"pong"}`, string(pongB))

	curLogoutReq, err := http.NewRequest(http.MethodPost, "http://"+addr+"/ws/logout", nil)
	require.NoError(t, err)
	curLogoutReq.Header.Set("Authorization", "Bearer "+tok2)
	curLogoutResp, err := http.DefaultClient.Do(curLogoutReq)
	require.NoError(t, err)
	_ = curLogoutResp.Body.Close()
	assert.Equal(t, http.StatusOK, curLogoutResp.StatusCode)

	require.Eventually(t, func() bool {
		return hub.GetClient("u_kick_same") == nil && hub.GetOnlineCount() == 0
	}, 2*time.Second, 20*time.Millisecond)
}

func TestHttpServer_CrossInstanceMutualKick(t *testing.T) {
	routeStore := newTestRouteStore()

	startFullNode := func() (*biz.ConnHub, string, string, func()) {
		grpcLis, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		grpcPort := grpcLis.Addr().(*net.TCPAddr).Port
		require.NoError(t, grpcLis.Close())
		grpcAddr := fmt.Sprintf("127.0.0.1:%d", grpcPort)

		httpLis, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		httpPort := httpLis.Addr().(*net.TCPAddr).Port
		require.NoError(t, httpLis.Close())
		httpAddr := fmt.Sprintf("127.0.0.1:%d", httpPort)

		conf := &config.Config{
			MainConfig: config.MainConfig{
				Host:     "127.0.0.1",
				Port:     httpPort,
				GrpcPort: grpcPort,
				GrpcAddr: grpcAddr,
			},
		}
		hub := biz.NewConnHub(routeStore, grpcAddr)
		svcImpl := service.NewConnectorService(hub)
		grpcSrv := NewGRPCServer(conf, svcImpl)
		httpSrv := NewHTTPServer(httpAddr, hub)

		app := kratos.New(
			kratos.Name("connector"),
			kratos.Version("v1.0.0"),
			kratos.Logger(klog.GetLogger()),
			kratos.StopTimeout(5*time.Second),
			kratos.Server(grpcSrv, httpSrv),
		)
		errCh := make(chan error, 1)
		go func() {
			errCh <- app.Run()
		}()

		require.Eventually(t, func() bool {
			resp, err := http.Get("http://" + httpAddr + "/health")
			if err != nil {
				return false
			}
			_ = resp.Body.Close()
			return resp.StatusCode == http.StatusOK
		}, 3*time.Second, 20*time.Millisecond)

		return hub, httpAddr, grpcAddr, func() {
			_ = app.Stop()
			<-errCh
			hub.Close()
		}
	}

	hub1, httpAddr1, grpcAddr1, cleanup1 := startFullNode()
	defer cleanup1()
	hub2, httpAddr2, grpcAddr2, cleanup2 := startFullNode()
	defer cleanup2()

	tok1, err := jwt.GenerateAccessTokenWithID("u_cross_kick", false, "tok-cross-1")
	require.NoError(t, err)
	tok2, err := jwt.GenerateAccessTokenWithID("u_cross_kick", false, "tok-cross-2")
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsA, _, err := websocket.Dial(ctx, "ws://"+httpAddr1+"/ws?token="+tok1, nil)
	require.NoError(t, err)
	defer func() { _ = wsA.CloseNow() }()

	_, welcomeA, err := wsA.Read(ctx)
	require.NoError(t, err)
	assert.Contains(t, string(welcomeA), "欢迎来到聊天服务器")

	owner1, err := routeStore.Get(ctx, connroute.Key("u_cross_kick"))
	require.NoError(t, err)
	assert.Equal(t, grpcAddr1, owner1)

	wsB, _, err := websocket.Dial(ctx, "ws://"+httpAddr2+"/ws?token="+tok2, nil)
	require.NoError(t, err)
	defer func() { _ = wsB.CloseNow() }()

	_, welcomeB, err := wsB.Read(ctx)
	require.NoError(t, err)
	assert.Contains(t, string(welcomeB), "欢迎来到聊天服务器")

	_, kickBytes, err := wsA.Read(ctx)
	require.NoError(t, err)
	var kickPayload map[string]string
	require.NoError(t, json.Unmarshal(kickBytes, &kickPayload))
	assert.Equal(t, "kick", kickPayload["type"])
	assert.Equal(t, constants.WSKickReasonDuplicateLogin, kickPayload["reason"])

	_, _, closeErr := wsA.Read(ctx)
	require.Error(t, closeErr)
	assert.Equal(t, websocket.StatusCode(constants.WSCloseCodeKicked), websocket.CloseStatus(closeErr))

	require.Eventually(t, func() bool {
		return hub1.GetClient("u_cross_kick") == nil && hub1.GetOnlineCount() == 0
	}, 2*time.Second, 20*time.Millisecond)

	assert.Equal(t, int64(1), hub2.GetOnlineCount())
	require.NotNil(t, hub2.GetClient("u_cross_kick"))

	owner2, err := routeStore.Get(ctx, connroute.Key("u_cross_kick"))
	require.NoError(t, err)
	assert.Equal(t, grpcAddr2, owner2)

	kickedStale, err := hub2.KickLocalClientIfNotOwner(ctx, "u_cross_kick", "stale kick", grpcAddr1)
	require.NoError(t, err)
	assert.False(t, kickedStale)
	assert.NotNil(t, hub2.GetClient("u_cross_kick"))
}

func TestHttpServer_ActiveConnectionKickedWhenTokenSuperseded(t *testing.T) {
	routeStore := newTestRouteStore()
	hub, addr, cleanup := startTestHTTPConnector(t, routeStore, "127.0.0.1:18002")
	defer cleanup()

	var mu sync.Mutex
	activeTokenID := "tok-live-1"
	var validatorErr error
	hub.SetTokenValidator(func(_ context.Context, userID, tokenID string) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if validatorErr != nil {
			return false, validatorErr
		}
		return userID == "u_superseded_ws" && tokenID == activeTokenID, nil
	})

	tok1, err := jwt.GenerateAccessTokenWithID("u_superseded_ws", false, "tok-live-1")
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsConn, _, err := websocket.Dial(ctx, "ws://"+addr+"/ws?token="+tok1, nil)
	require.NoError(t, err)
	defer func() { _ = wsConn.CloseNow() }()

	_, welcome, err := wsConn.Read(ctx)
	require.NoError(t, err)
	assert.Contains(t, string(welcome), "欢迎来到聊天服务器")

	// Transient validation errors keep the live connection intact.
	mu.Lock()
	validatorErr = errors.New("temporary rpc error")
	mu.Unlock()
	require.NoError(t, wsConn.Write(ctx, websocket.MessageText, []byte(`{"action":"ping"}`)))
	_, pong, err := wsConn.Read(ctx)
	require.NoError(t, err)
	assert.Equal(t, `{"action":"pong"}`, string(pong))

	// Once another login supersedes tok-live-1, the existing WS is kicked on activity.
	mu.Lock()
	validatorErr = nil
	activeTokenID = "tok-live-2"
	mu.Unlock()

	require.NoError(t, wsConn.Write(ctx, websocket.MessageText, []byte(`{"action":"ping"}`)))
	_, kickBytes, err := wsConn.Read(ctx)
	require.NoError(t, err)
	var kickPayload map[string]string
	require.NoError(t, json.Unmarshal(kickBytes, &kickPayload))
	assert.Equal(t, "kick", kickPayload["type"])
	assert.Equal(t, constants.WSKickReasonDuplicateLogin, kickPayload["reason"])

	_, _, closeErr := wsConn.Read(ctx)
	require.Error(t, closeErr)
	assert.Equal(t, websocket.StatusCode(constants.WSCloseCodeKicked), websocket.CloseStatus(closeErr))

	require.Eventually(t, func() bool {
		return hub.GetClient("u_superseded_ws") == nil && hub.GetOnlineCount() == 0
	}, 2*time.Second, 20*time.Millisecond)
}
