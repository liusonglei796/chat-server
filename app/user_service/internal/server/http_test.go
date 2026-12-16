package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chat_server/app/user_service/internal/biz"
	"chat_server/app/user_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/jwt"
	"chat_server/pkg/constants"
)

func init() {
	jwt.Init("test-secret-key-1234567890123456", 60, 24)
}

type fakeUserStore struct {
	biz.Store
	users       map[string]biz.UserInfo
	createCalls int
}

func (f *fakeUserStore) FindByUuid(_ context.Context, uuid string) (*biz.UserInfo, error) {
	u, ok := f.users[uuid]
	if !ok {
		return nil, kerrors.NotFound("USER_NOT_FOUND", "用户不存在")
	}
	cpy := u
	return &cpy, nil
}

func (f *fakeUserStore) FindByNickname(_ context.Context, nickname string) (*biz.UserInfo, error) {
	for _, u := range f.users {
		if u.Nickname == nickname {
			cpy := u
			return &cpy, nil
		}
	}
	return nil, kerrors.NotFound("USER_NOT_FOUND", "用户不存在")
}

func (f *fakeUserStore) CreateUser(_ context.Context, user *biz.UserInfo) error {
	f.createCalls++
	if f.users == nil {
		f.users = make(map[string]biz.UserInfo)
	}
	f.users[user.Uuid] = *user
	return nil
}

func newTestUserHTTPServer(t *testing.T) (http.Handler, *fakeUserStore) {
	t.Helper()
	u := biz.UserInfo{
		Uuid:      "U100",
		Nickname:  "alice",
		Telephone: "13800138000",
		Avatar:    "avatar.png",
		Birthday:  "20000101",
		Signature: "hello",
		CreatedAt: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	require.NoError(t, u.SetPassword("password123"))

	store := &fakeUserStore{
		users: map[string]biz.UserInfo{
			"U100": u,
		},
	}
	userUC := biz.NewUserUsecase(nil, store, nil, idempotency.NewMemoryStore())
	authUC := biz.NewAuthUsecase(nil, store)
	userSvc := service.NewUserService(userUC)
	authSvc := service.NewAuthService(authUC, userUC)

	return NewHTTPServer(userSvc, authSvc, &config.Config{
		JWTConfig: config.JWTConfig{Secret: "test-secret-key-1234567890123456"},
	}), store
}

func TestNewHTTPServer_UserAndAuthRoutes(t *testing.T) {
	srv, store := newTestUserHTTPServer(t)

	loginBody := bytes.NewBufferString(`{"username":"alice","password":"password123"}`)
	reqLogin := httptest.NewRequest(http.MethodPost, "/auth/login", loginBody)
	reqLogin.Header.Set("Content-Type", "application/json")
	wLogin := httptest.NewRecorder()
	srv.ServeHTTP(wLogin, reqLogin)

	require.Equal(t, http.StatusOK, wLogin.Code)
	assert.Empty(t, wLogin.Header().Get("Access-Control-Allow-Origin"))

	var loginResp map[string]any
	require.NoError(t, json.Unmarshal(wLogin.Body.Bytes(), &loginResp))
	assert.Equal(t, "U100", loginResp["uuid"])
	assert.NotEmpty(t, loginResp["accessToken"])
	assert.NotEmpty(t, loginResp["refreshToken"])
	assert.Nil(t, loginResp["access_token"])

	reqUnauth := httptest.NewRequest(http.MethodGet, "/user/info", nil)
	wUnauth := httptest.NewRecorder()
	srv.ServeHTTP(wUnauth, reqUnauth)
	assert.Equal(t, http.StatusUnauthorized, wUnauth.Code)

	reqInfo := httptest.NewRequest(http.MethodGet, "/user/info", nil)
	reqInfo.Header.Set("X-User-Id", "U100")
	wInfo := httptest.NewRecorder()
	srv.ServeHTTP(wInfo, reqInfo)

	require.Equal(t, http.StatusOK, wInfo.Code)
	assert.Empty(t, wInfo.Header().Get("Access-Control-Allow-Origin"))

	var infoResp map[string]any
	require.NoError(t, json.Unmarshal(wInfo.Body.Bytes(), &infoResp))
	assert.Equal(t, "U100", infoResp["uuid"])
	assert.Equal(t, "alice", infoResp["nickname"])
	assert.Equal(t, "2025-01-02 03:04:05", infoResp["createdAt"])

	accessToken, ok := loginResp["accessToken"].(string)
	require.True(t, ok)
	reqBearer := httptest.NewRequest(http.MethodGet, "/user/info?targetId=U100", nil)
	reqBearer.Header.Set("Authorization", "Bearer "+accessToken)
	wBearer := httptest.NewRecorder()
	srv.ServeHTTP(wBearer, reqBearer)
	require.Equal(t, http.StatusOK, wBearer.Code)

	var bearerResp map[string]any
	require.NoError(t, json.Unmarshal(wBearer.Body.Bytes(), &bearerResp))
	assert.Equal(t, "U100", bearerResp["uuid"])

	reqBadBearer := httptest.NewRequest(http.MethodGet, "/user/info", nil)
	reqBadBearer.Header.Set("Authorization", "Bearer invalid-token")
	reqBadBearer.Header.Set("X-User-Id", "U100")
	wBadBearer := httptest.NewRecorder()
	srv.ServeHTTP(wBadBearer, reqBadBearer)
	assert.Equal(t, http.StatusUnauthorized, wBadBearer.Code)

	regBody1 := bytes.NewBufferString(`{"username":"bob_idem","password":"password123"}`)
	reqReg1 := httptest.NewRequest(http.MethodPost, "/auth/register", regBody1)
	reqReg1.Header.Set("Content-Type", "application/json")
	reqReg1.Header.Set("Idempotency-Key", "reg-idem-001")
	wReg1 := httptest.NewRecorder()
	srv.ServeHTTP(wReg1, reqReg1)
	require.Equal(t, http.StatusOK, wReg1.Code)
	assert.Equal(t, 1, store.createCalls)

	regBody2 := bytes.NewBufferString(`{"username":"bob_idem","password":"password123"}`)
	reqReg2 := httptest.NewRequest(http.MethodPost, "/auth/register", regBody2)
	reqReg2.Header.Set("Content-Type", "application/json")
	reqReg2.Header.Set("Idempotency-Key", "reg-idem-001")
	wReg2 := httptest.NewRecorder()
	srv.ServeHTTP(wReg2, reqReg2)
	require.Equal(t, http.StatusOK, wReg2.Code)
	assert.Equal(t, 1, store.createCalls, "idempotent replay must not call CreateUser twice")

	expiredCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	reqExpired := httptest.NewRequest(http.MethodGet, "/user/public-info?targetId=U100", nil).WithContext(expiredCtx)
	wExpired := httptest.NewRecorder()
	srv.ServeHTTP(wExpired, reqExpired)
	assert.NotEqual(t, http.StatusOK, wExpired.Code)
}

type fakeHTTPTestTokenStore struct {
	mu     sync.Mutex
	tokens map[string]biz.UserToken
}

func (f *fakeHTTPTestTokenStore) Upsert(_ context.Context, token *biz.UserToken) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tokens == nil {
		f.tokens = make(map[string]biz.UserToken)
	}
	f.tokens[token.UserUuid] = *token
	return nil
}

func (f *fakeHTTPTestTokenStore) FindByUserUuid(_ context.Context, userUuid string) (*biz.UserToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tok, ok := f.tokens[userUuid]
	if !ok {
		return nil, kerrors.NotFound("DB_NOT_FOUND", "token not found")
	}
	return &tok, nil
}

func (f *fakeHTTPTestTokenStore) DeleteByUserUuid(_ context.Context, userUuid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.tokens, userUuid)
	return nil
}

func (f *fakeHTTPTestTokenStore) DeleteByUserUuidAndTokenID(_ context.Context, userUuid, tokenID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cur, ok := f.tokens[userUuid]; ok && cur.RefreshTokenID == tokenID {
		delete(f.tokens, userUuid)
	}
	return nil
}

func TestNewHTTPServer_SingleSessionInvalidatesPreviousHTTPRequests(t *testing.T) {
	u := biz.UserInfo{
		Uuid:      "U_SSO_1",
		Nickname:  "sso_alice",
		CreatedAt: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	require.NoError(t, u.SetPassword("password123"))

	store := &fakeUserStore{users: map[string]biz.UserInfo{"U_SSO_1": u}}
	tokenStore := &fakeHTTPTestTokenStore{tokens: make(map[string]biz.UserToken)}
	userUC := biz.NewUserUsecase(nil, store, tokenStore, idempotency.NewMemoryStore())
	authUC := biz.NewAuthUsecase(tokenStore, store)
	srv := NewHTTPServer(
		service.NewUserService(userUC),
		service.NewAuthService(authUC, userUC),
		&config.Config{JWTConfig: config.JWTConfig{Secret: "test-secret-key-1234567890123456"}},
	)

	doLogin := func() string {
		body := bytes.NewBufferString(`{"username":"sso_alice","password":"password123"}`)
		req := httptest.NewRequest(http.MethodPost, "/auth/login", body)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		tok, ok := resp["accessToken"].(string)
		require.True(t, ok)
		return tok
	}

	tok1 := doLogin()
	req1 := httptest.NewRequest(http.MethodGet, "/user/info", nil)
	req1.Header.Set("Authorization", "Bearer "+tok1)
	w1 := httptest.NewRecorder()
	srv.ServeHTTP(w1, req1)
	require.Equal(t, http.StatusOK, w1.Code)

	tok2 := doLogin()

	// Old token must immediately be rejected on protected HTTP endpoints and /auth/logout.
	reqStale := httptest.NewRequest(http.MethodGet, "/user/info", nil)
	reqStale.Header.Set("Authorization", "Bearer "+tok1)
	wStale := httptest.NewRecorder()
	srv.ServeHTTP(wStale, reqStale)
	assert.Equal(t, http.StatusUnauthorized, wStale.Code)
	var errResp map[string]any
	require.NoError(t, json.Unmarshal(wStale.Body.Bytes(), &errResp))
	assert.Equal(t, constants.WSKickReasonDuplicateLogin, errResp["message"])

	reqStaleLogout := httptest.NewRequest(http.MethodPost, "/auth/logout", bytes.NewBufferString(`{}`))
	reqStaleLogout.Header.Set("Content-Type", "application/json")
	reqStaleLogout.Header.Set("Authorization", "Bearer "+tok1)
	wStaleLogout := httptest.NewRecorder()
	srv.ServeHTTP(wStaleLogout, reqStaleLogout)
	assert.Equal(t, http.StatusUnauthorized, wStaleLogout.Code)

	// New token remains valid until logged out.
	reqCur := httptest.NewRequest(http.MethodGet, "/user/info", nil)
	reqCur.Header.Set("Authorization", "Bearer "+tok2)
	wCur := httptest.NewRecorder()
	srv.ServeHTTP(wCur, reqCur)
	assert.Equal(t, http.StatusOK, wCur.Code)

	reqLogout := httptest.NewRequest(http.MethodPost, "/auth/logout", bytes.NewBufferString(`{}`))
	reqLogout.Header.Set("Content-Type", "application/json")
	reqLogout.Header.Set("Authorization", "Bearer "+tok2)
	wLogout := httptest.NewRecorder()
	srv.ServeHTTP(wLogout, reqLogout)
	assert.Equal(t, http.StatusOK, wLogout.Code)

	reqAfterLogout := httptest.NewRequest(http.MethodGet, "/user/info", nil)
	reqAfterLogout.Header.Set("Authorization", "Bearer "+tok2)
	wAfterLogout := httptest.NewRecorder()
	srv.ServeHTTP(wAfterLogout, reqAfterLogout)
	assert.Equal(t, http.StatusUnauthorized, wAfterLogout.Code)
}
