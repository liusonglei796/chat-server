package service

import (
	"context"

	"github.com/google/wire"

	"chat_server/internal/middleware"
)

var ProviderSet = wire.NewSet(NewUserService, NewAuthService)

func extractTrustedUserID(ctx context.Context) string {
	return middleware.ExtractTrustedUserID(ctx)
}

func extractTrustedTokenID(ctx context.Context) string {
	return middleware.ExtractTrustedTokenID(ctx)
}

func extractClientIP(ctx context.Context) string {
	return middleware.ExtractClientIP(ctx)
}
