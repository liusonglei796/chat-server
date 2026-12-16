package middleware

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	klog "github.com/go-kratos/kratos/v2/log"
	kmetadata "github.com/go-kratos/kratos/v2/metadata"
	"github.com/go-kratos/kratos/v2/middleware"
	kjwt "github.com/go-kratos/kratos/v2/middleware/auth/jwt"
	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport"
	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	infrajwt "chat_server/internal/infra/jwt"
	"chat_server/internal/infra/logger"
	"chat_server/pkg/constants"
	"chat_server/pkg/interceptor"
)

const testJWTSecret = "kratos-middleware-test-secret-key-123456"

type mockPayload struct {
	Name string `json:"name"`
}

type testHeader struct {
	h http.Header
}

func (th *testHeader) Get(key string) string      { return th.h.Get(key) }
func (th *testHeader) Set(key, value string)      { th.h.Set(key, value) }
func (th *testHeader) Add(key, value string)      { th.h.Add(key, value) }
func (th *testHeader) Values(key string) []string { return th.h.Values(key) }
func (th *testHeader) Keys() []string {
	keys := make([]string, 0, len(th.h))
	for k := range th.h {
		keys = append(keys, k)
	}
	return keys
}

type testTransport struct {
	kind      transport.Kind
	operation string
	header    http.Header
}

func (tt *testTransport) Kind() transport.Kind {
	if tt.kind == "" {
		return transport.KindHTTP
	}
	return tt.kind
}
func (tt *testTransport) Endpoint() string  { return "127.0.0.1:8000" }
func (tt *testTransport) Operation() string { return tt.operation }
func (tt *testTransport) RequestHeader() transport.Header {
	if tt.header == nil {
		tt.header = make(http.Header)
	}
	return &testHeader{h: tt.header}
}
func (tt *testTransport) ReplyHeader() transport.Header {
	return &testHeader{h: make(http.Header)}
}

func newServerContext(operation string, headers map[string]string) context.Context {
	h := make(http.Header, len(headers))
	for k, v := range headers {
		h.Set(k, v)
	}
	return transport.NewServerContext(context.Background(), &testTransport{
		kind:      transport.KindHTTP,
		operation: operation,
		header:    h,
	})
}

func signTestToken(t *testing.T, secret, userID string, expOffset time.Duration) string {
	t.Helper()
	claims := infrajwt.Claims{
		UserID: userID,
		RegisteredClaims: jwtv5.RegisteredClaims{
			ExpiresAt: jwtv5.NewNumericDate(time.Now().Add(expOffset)),
			IssuedAt:  jwtv5.NewNumericDate(time.Now()),
			Issuer:    "chat",
			Subject:   "access_token",
		},
	}
	tok := jwtv5.NewWithClaims(jwtv5.SigningMethodHS256, claims)
	signed, err := tok.SignedString([]byte(secret))
	require.NoError(t, err)
	return signed
}

func TestKratosStdLoggerAndInit(t *testing.T) {
	assert.True(t, zap.L().Core().Enabled(zap.InfoLevel))
	logger.Init()
	assert.True(t, zap.L().Core().Enabled(zap.InfoLevel))

	var buf bytes.Buffer
	kl := klog.NewStdLogger(&buf)
	require.NoError(t, kl.Log(klog.LevelInfo, "msg", "info-line", "code", 200))
	require.NoError(t, kl.Log(klog.LevelInfo, "dangling"))
	require.NoError(t, kl.Log(klog.LevelInfo))

	out := buf.String()
	assert.Contains(t, out, "INFO msg=info-line code=200")
	assert.Contains(t, out, "KEYVALS UNPAIRED")
}

func TestDefaultServerMiddlewares_AuthAndBypass(t *testing.T) {
	chain := middleware.Chain(DefaultServerMiddlewares(testJWTSecret)...)

	t.Run("valid Bearer JWT succeeds and populates JWT claims", func(t *testing.T) {
		token := signTestToken(t, testJWTSecret, "U1001", time.Hour)
		called := 0
		h := chain(func(ctx context.Context, req any) (any, error) {
			called++
			assert.Equal(t, "U1001", ExtractTrustedUserID(ctx))
			claims, ok := kjwt.FromContext(ctx)
			require.True(t, ok)
			custom, ok := claims.(*infrajwt.Claims)
			require.True(t, ok)
			assert.Equal(t, "U1001", custom.UserID)
			return "ok", nil
		})

		ctx := newServerContext("/message.MessageService/SendMessage", map[string]string{
			"Authorization": "Bearer " + token,
		})
		res, err := h(ctx, &mockPayload{Name: "same"})
		require.NoError(t, err)
		assert.Equal(t, "ok", res)
		assert.Equal(t, 1, called)

		res2, err2 := h(ctx, &mockPayload{Name: "same"})
		require.NoError(t, err2)
		assert.Equal(t, "ok", res2)
		assert.Equal(t, 2, called)
	})

	t.Run("invalid Bearer JWT returns 401 and blocks handler even with X-User-Id", func(t *testing.T) {
		called := false
		h := chain(func(ctx context.Context, req any) (any, error) {
			called = true
			return "ok", nil
		})

		badCases := []struct {
			name string
			auth string
		}{
			{name: "malformed token", auth: "Bearer not-a-jwt"},
			{name: "wrong secret", auth: "Bearer " + signTestToken(t, "wrong-secret", "U1001", time.Hour)},
			{name: "expired token", auth: "Bearer " + signTestToken(t, testJWTSecret, "U1001", -time.Minute)},
			{name: "non-bearer scheme", auth: "Basic dXNlcjpwYXNz"},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				called = false
				ctx := newServerContext("/user.UserService/GetUserInfo", map[string]string{
					"Authorization": tc.auth,
					"X-User-Id":     "U9999",
				})
				res, err := h(ctx, &mockPayload{Name: tc.name})
				require.Error(t, err)
				assert.Nil(t, res)
				assert.False(t, called)

				ke := kerrors.FromError(err)
				require.NotNil(t, ke)
				assert.Equal(t, int32(http.StatusUnauthorized), ke.Code)
			})
		}
	})

	t.Run("Login and Register bypass JWT validation even with Authorization header", func(t *testing.T) {
		for _, op := range []string{"/auth.AuthService/Login", "/auth.AuthService/Register"} {
			called := false
			h := chain(func(ctx context.Context, req any) (any, error) {
				called = true
				return "ok", nil
			})
			ctx := newServerContext(op, map[string]string{
				"Authorization": "Bearer invalid.jwt.token",
			})
			res, err := h(ctx, &mockPayload{Name: op})
			require.NoError(t, err)
			assert.Equal(t, "ok", res)
			assert.True(t, called)
		}
	})

	t.Run("internal X-User-Id without Authorization bypasses JWT and propagates metadata and idempotency key", func(t *testing.T) {
		called := false
		h := chain(func(ctx context.Context, req any) (any, error) {
			called = true
			assert.Equal(t, "U2002", ExtractTrustedUserID(ctx))
			assert.Equal(t, "idem-123", interceptor.GetIdempotencyKeyFromContext(ctx))
			md, ok := kmetadata.FromServerContext(ctx)
			require.True(t, ok)
			assert.Equal(t, "U2002", md.Get("x-user-id"))
			assert.Equal(t, "idem-123", md.Get("x-idempotency-key"))
			assert.Equal(t, "global-val", md.Get("x-md-global-key"))
			return "ok", nil
		})
		ctx := newServerContext("/friendship.FriendshipService/ApplyFriend", map[string]string{
			"X-User-Id":         "U2002",
			"X-Idempotency-Key": "idem-123",
			"X-Md-Global-Key":   "global-val",
		})
		res, err := h(ctx, &mockPayload{Name: "internal"})
		require.NoError(t, err)
		assert.Equal(t, "ok", res)
		assert.True(t, called)
	})
}

func TestDefaultServerMiddlewares_IdempotencyKeyExtraction(t *testing.T) {
	chain := middleware.Chain(DefaultServerMiddlewares("")...)

	t.Run("Idempotency-Key takes precedence over X-Idempotency-Key and metadata", func(t *testing.T) {
		var gotKey string
		h := chain(func(ctx context.Context, req any) (any, error) {
			gotKey = interceptor.GetIdempotencyKeyFromContext(ctx)
			return "ok", nil
		})
		ctx := newServerContext("/group.GroupService/CreateGroup", map[string]string{
			"Idempotency-Key":   "  primary-key  ",
			"X-Idempotency-Key": "secondary-key",
		})
		ctx = kmetadata.NewServerContext(ctx, kmetadata.New(map[string][]string{
			"x-idempotency-key": {"metadata-key"},
		}))
		_, err := h(ctx, &mockPayload{Name: "prec"})
		require.NoError(t, err)
		assert.Equal(t, "primary-key", gotKey)
	})

	t.Run("falls back to X-Idempotency-Key when Idempotency-Key absent", func(t *testing.T) {
		var gotKey string
		h := chain(func(ctx context.Context, req any) (any, error) {
			gotKey = interceptor.GetIdempotencyKeyFromContext(ctx)
			return "ok", nil
		})
		ctx := newServerContext("/group.GroupService/CreateGroup", map[string]string{
			"X-Idempotency-Key": "  header-fallback-key  ",
		})
		_, err := h(ctx, &mockPayload{Name: "x-header"})
		require.NoError(t, err)
		assert.Equal(t, "header-fallback-key", gotKey)
	})

	t.Run("falls back to Kratos server metadata x-idempotency-key when headers absent", func(t *testing.T) {
		var gotKey string
		h := chain(func(ctx context.Context, req any) (any, error) {
			gotKey = interceptor.GetIdempotencyKeyFromContext(ctx)
			return "ok", nil
		})
		ctx := kmetadata.NewServerContext(context.Background(), kmetadata.New(map[string][]string{
			"x-idempotency-key": {"  md-fallback-key  "},
		}))
		_, err := h(ctx, &mockPayload{Name: "md-only"})
		require.NoError(t, err)
		assert.Equal(t, "md-fallback-key", gotKey)
	})

	t.Run("empty or whitespace headers leave context key empty", func(t *testing.T) {
		var gotKey string
		h := chain(func(ctx context.Context, req any) (any, error) {
			gotKey = interceptor.GetIdempotencyKeyFromContext(ctx)
			return "ok", nil
		})
		ctx := newServerContext("/group.GroupService/CreateGroup", map[string]string{
			"Idempotency-Key":   "   ",
			"X-Idempotency-Key": "\t",
		})
		_, err := h(ctx, &mockPayload{Name: "blank"})
		require.NoError(t, err)
		assert.Empty(t, gotKey)
	})
}

func TestDefaultServerMiddlewares_SafetyAndNilConfigs(t *testing.T) {
	t.Run("empty jwtSecret is safe", func(t *testing.T) {
		chain := middleware.Chain(DefaultServerMiddlewares("")...)
		called := false
		h := chain(func(ctx context.Context, req any) (any, error) {
			called = true
			return "ok", nil
		})
		ctx := newServerContext("/user.UserService/GetUserInfo", map[string]string{
			"Authorization": "Bearer anything",
		})
		res, err := h(ctx, &mockPayload{Name: "nil-cfg"})
		require.NoError(t, err)
		assert.Equal(t, "ok", res)
		assert.True(t, called)
	})

	t.Run("panic is recovered and deadline budget aborts early", func(t *testing.T) {
		chain := middleware.Chain(DefaultServerMiddlewares(testJWTSecret)...)

		panicHandler := chain(func(ctx context.Context, req any) (any, error) {
			panic("unexpected boom")
		})
		res, err := panicHandler(newServerContext("/group.GroupService/CreateGroup", nil), "req")
		require.Error(t, err)
		assert.Nil(t, res)
		assert.ErrorIs(t, err, recovery.ErrUnknownRequest)

		budgetCalled := false
		budgetHandler := chain(func(ctx context.Context, req any) (any, error) {
			budgetCalled = true
			return "ok", nil
		})
		ctx, cancel := context.WithTimeout(newServerContext("/group.GroupService/CreateGroup", nil), 10*time.Millisecond)
		defer cancel()
		res, err = budgetHandler(ctx, "req")
		require.Error(t, err)
		assert.Nil(t, res)
		assert.False(t, budgetCalled)
		st, ok := status.FromError(err)
		require.True(t, ok)
		assert.Equal(t, codes.DeadlineExceeded, st.Code())
	})
}

func TestExtractTrustedUserID(t *testing.T) {
	infrajwt.Init(testJWTSecret, 60, 24)
	validToken, err := infrajwt.GenerateAccessToken("U-parsed", false)
	require.NoError(t, err)

	t.Run("priority 1: kjwt.FromContext takes precedence", func(t *testing.T) {
		ctx := newServerContext("/test/Op", map[string]string{
			"Authorization": "Bearer " + validToken,
			"X-User-Id":     "U-header",
		})
		ctx = kmetadata.NewServerContext(ctx, kmetadata.New(map[string][]string{"x-user-id": {"U-md"}}))
		ctx = context.WithValue(ctx, interceptor.UserIDKey, "U-interceptor")
		ctx = context.WithValue(ctx, "user_id", "U-raw")
		ctx = kjwt.NewContext(ctx, &infrajwt.Claims{UserID: "U-kjwt"})

		assert.Equal(t, "U-kjwt", ExtractTrustedUserID(ctx))
	})

	t.Run("priority 1 empty UserID in kjwt claims does not fall back", func(t *testing.T) {
		ctx := newServerContext("/test/Op", map[string]string{
			"X-User-Id": "U-header",
		})
		ctx = kjwt.NewContext(ctx, &infrajwt.Claims{UserID: ""})
		assert.Equal(t, "", ExtractTrustedUserID(ctx))
	})

	t.Run("priority 2: valid Authorization header without middleware", func(t *testing.T) {
		ctx := newServerContext("/test/Op", map[string]string{
			"Authorization": "Bearer " + validToken,
			"X-User-Id":     "U-header",
		})
		assert.Equal(t, "U-parsed", ExtractTrustedUserID(ctx))
	})

	t.Run("priority 2: invalid Authorization header returns empty without fallback", func(t *testing.T) {
		ctx := newServerContext("/test/Op", map[string]string{
			"Authorization": "Bearer invalid-token",
			"X-User-Id":     "U-header",
		})
		ctx = kmetadata.NewServerContext(ctx, kmetadata.New(map[string][]string{"x-user-id": {"U-md"}}))
		ctx = context.WithValue(ctx, interceptor.UserIDKey, "U-interceptor")
		ctx = context.WithValue(ctx, "user_id", "U-raw")

		assert.Equal(t, "", ExtractTrustedUserID(ctx))
	})

	t.Run("priority 3: X-User-Id header", func(t *testing.T) {
		ctx := newServerContext("/test/Op", map[string]string{
			"X-User-Id": "U-header",
		})
		ctx = kmetadata.NewServerContext(ctx, kmetadata.New(map[string][]string{"x-user-id": {"U-md"}}))
		assert.Equal(t, "U-header", ExtractTrustedUserID(ctx))
	})

	t.Run("priority 4: kmetadata.FromServerContext x-user-id", func(t *testing.T) {
		ctx := kmetadata.NewServerContext(context.Background(), kmetadata.New(map[string][]string{"x-user-id": {"U-md"}}))
		ctx = context.WithValue(ctx, interceptor.UserIDKey, "U-interceptor")
		assert.Equal(t, "U-md", ExtractTrustedUserID(ctx))
	})

	t.Run("priority 5: interceptor UserIDKey and user_id fallback", func(t *testing.T) {
		ctx1 := context.WithValue(context.Background(), interceptor.UserIDKey, "U-interceptor")
		ctx1 = context.WithValue(ctx1, "user_id", "U-raw")
		assert.Equal(t, "U-interceptor", ExtractTrustedUserID(ctx1))

		ctx2 := context.WithValue(context.Background(), "user_id", "U-raw")
		assert.Equal(t, "U-raw", ExtractTrustedUserID(ctx2))

		assert.Equal(t, "", ExtractTrustedUserID(context.Background()))
	})
}

func TestExtractClientIP(t *testing.T) {
	t.Run("X-Forwarded-For single and multi-hop", func(t *testing.T) {
		ctxSingle := newServerContext("/auth.AuthService/Login", map[string]string{
			"X-Forwarded-For": "203.0.113.10",
			"X-Real-IP":       "10.0.0.2",
		})
		assert.Equal(t, "203.0.113.10", ExtractClientIP(ctxSingle))

		ctxMulti := newServerContext("/auth.AuthService/Login", map[string]string{
			"X-Forwarded-For": " 203.0.113.10 , 10.0.0.1, 10.0.0.2 ",
			"X-Real-IP":       "10.0.0.2",
		})
		assert.Equal(t, "203.0.113.10", ExtractClientIP(ctxMulti))
	})

	t.Run("fallback to X-Real-IP and empty when missing", func(t *testing.T) {
		ctxReal := newServerContext("/auth.AuthService/Login", map[string]string{
			"X-Real-IP": " 198.51.100.42 ",
		})
		assert.Equal(t, "198.51.100.42", ExtractClientIP(ctxReal))

		assert.Equal(t, "", ExtractClientIP(newServerContext("/auth.AuthService/Login", nil)))
		assert.Equal(t, "", ExtractClientIP(context.Background()))
	})
}

func TestDefaultServerMiddlewares_TokenSessionValidation(t *testing.T) {
	infrajwt.Init(testJWTSecret, 60, 24)
	tokActive, err := infrajwt.GenerateAccessTokenWithID("U500", false, "tid-active")
	require.NoError(t, err)
	tokSuperseded, err := infrajwt.GenerateAccessTokenWithID("U500", false, "tid-old")
	require.NoError(t, err)
	tokLegacy, err := infrajwt.GenerateAccessToken("U500", false)
	require.NoError(t, err)

	var validatorErr error
	validator := func(_ context.Context, userID, tokenID string) (bool, error) {
		if validatorErr != nil {
			return false, validatorErr
		}
		return userID == "U500" && tokenID == "tid-active", nil
	}
	chain := middleware.Chain(DefaultServerMiddlewares(testJWTSecret, WithTokenValidator(validator))...)

	t.Run("active TokenID passes", func(t *testing.T) {
		called := false
		h := chain(func(ctx context.Context, req any) (any, error) {
			called = true
			return "ok", nil
		})
		res, err := h(newServerContext("/user.UserService/GetUserInfo", map[string]string{
			"Authorization": "Bearer " + tokActive,
		}), &mockPayload{})
		require.NoError(t, err)
		assert.Equal(t, "ok", res)
		assert.True(t, called)
	})

	t.Run("superseded TokenID is rejected with 401 duplicate login message", func(t *testing.T) {
		called := false
		h := chain(func(ctx context.Context, req any) (any, error) {
			called = true
			return "ok", nil
		})
		res, err := h(newServerContext("/message.MessageService/SendMessage", map[string]string{
			"Authorization": "Bearer " + tokSuperseded,
		}), &mockPayload{})
		require.Error(t, err)
		assert.Nil(t, res)
		assert.False(t, called)
		ke := kerrors.FromError(err)
		require.NotNil(t, ke)
		assert.Equal(t, int32(http.StatusUnauthorized), ke.Code)
		assert.Equal(t, constants.WSKickReasonDuplicateLogin, ke.Message)
	})

	t.Run("validator backend error returns 503", func(t *testing.T) {
		validatorErr = errors.New("auth rpc down")
		defer func() { validatorErr = nil }()
		called := false
		h := chain(func(ctx context.Context, req any) (any, error) {
			called = true
			return "ok", nil
		})
		res, err := h(newServerContext("/user.UserService/GetUserInfo", map[string]string{
			"Authorization": "Bearer " + tokActive,
		}), &mockPayload{})
		require.Error(t, err)
		assert.Nil(t, res)
		assert.False(t, called)
		ke := kerrors.FromError(err)
		require.NotNil(t, ke)
		assert.Equal(t, int32(http.StatusServiceUnavailable), ke.Code)
	})

	t.Run("legacy token without TokenID skips validator", func(t *testing.T) {
		called := false
		h := chain(func(ctx context.Context, req any) (any, error) {
			called = true
			return "ok", nil
		})
		res, err := h(newServerContext("/user.UserService/GetUserInfo", map[string]string{
			"Authorization": "Bearer " + tokLegacy,
		}), &mockPayload{})
		require.NoError(t, err)
		assert.Equal(t, "ok", res)
		assert.True(t, called)
	})
}
