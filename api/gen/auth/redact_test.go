package auth

import (
	"bytes"
	"context"
	"testing"

	klog "github.com/go-kratos/kratos/v2/log"
	"github.com/go-kratos/kratos/v2/middleware/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuthRequests_RedactInLoggingMiddleware(t *testing.T) {
	var buf bytes.Buffer
	mw := logging.Server(klog.NewStdLogger(&buf))
	h := mw(func(ctx context.Context, req any) (any, error) {
		return "ok", nil
	})

	_, err := h(context.Background(), &LoginRequest{
		Username: "alice",
		Password: "SuperSecretPassword!123",
		ClientIp: "10.0.0.1",
	})
	require.NoError(t, err)

	_, err = h(context.Background(), &RegisterRequest{
		Username:    "bob",
		Password:    "AnotherSecret!456",
		ClientIp:    "10.0.0.2",
		ClientToken: "tok-1",
	})
	require.NoError(t, err)

	_, err = h(context.Background(), &ValidateTokenIDRequest{
		UserId:  "U100",
		TokenId: "raw-refresh-token-id",
	})
	require.NoError(t, err)

	logged := buf.String()
	assert.Contains(t, logged, `username:"alice"`)
	assert.Contains(t, logged, `username:"bob"`)
	assert.Contains(t, logged, `user_id:"U100"`)
	assert.Contains(t, logged, `[REDACTED]`)
	assert.NotContains(t, logged, "SuperSecretPassword!123")
	assert.NotContains(t, logged, "AnotherSecret!456")
	assert.NotContains(t, logged, "raw-refresh-token-id")
}
