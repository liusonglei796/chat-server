package middleware

import (
	"context"
	"strings"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	klog "github.com/go-kratos/kratos/v2/log"
	kmetadata "github.com/go-kratos/kratos/v2/metadata"
	"github.com/go-kratos/kratos/v2/middleware"
	kjwt "github.com/go-kratos/kratos/v2/middleware/auth/jwt"
	"github.com/go-kratos/kratos/v2/middleware/logging"
	mdmiddleware "github.com/go-kratos/kratos/v2/middleware/metadata"
	"github.com/go-kratos/kratos/v2/middleware/ratelimit"
	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/middleware/selector"
	"github.com/go-kratos/kratos/v2/transport"
	jwtv5 "github.com/golang-jwt/jwt/v5"

	authpb "chat_server/api/gen/auth"
	grpcinfra "chat_server/internal/infra/grpc_client"
	infrajwt "chat_server/internal/infra/jwt"
	_ "chat_server/internal/infra/logger"
	"chat_server/pkg/constants"
	"chat_server/pkg/interceptor"
)

const (
	authLoginOperation    = "/auth.AuthService/Login"
	authRegisterOperation = "/auth.AuthService/Register"
)

// TokenValidatorFunc checks whether the user's TokenID is still active.
type TokenValidatorFunc func(ctx context.Context, userID, tokenID string) (bool, error)

// ServerOption configures optional behavior on DefaultServerMiddlewares.
type ServerOption func(*serverOptions)

type serverOptions struct {
	tokenValidator TokenValidatorFunc
}

// WithTokenValidator overrides the default TokenID session validator.
func WithTokenValidator(fn TokenValidatorFunc) ServerOption {
	return func(o *serverOptions) {
		o.tokenValidator = fn
	}
}

func defaultTokenValidator(ctx context.Context, userID, tokenID string) (bool, error) {
	if grpcinfra.AuthClient == nil {
		return true, nil
	}
	rsp, err := grpcinfra.AuthClient.ValidateTokenID(ctx, &authpb.ValidateTokenIDRequest{
		UserId:  userID,
		TokenId: tokenID,
	})
	if err != nil {
		return false, err
	}
	if rsp == nil {
		return false, nil
	}
	return rsp.IsValid, nil
}

// TokenSessionMiddleware rejects requests carrying a revoked or superseded JWT TokenID.
func TokenSessionMiddleware(validator TokenValidatorFunc) middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if validator == nil {
				return handler(ctx, req)
			}
			claims, ok := kjwt.FromContext(ctx)
			if !ok || claims == nil {
				return handler(ctx, req)
			}
			customClaims, ok := claims.(*infrajwt.Claims)
			if !ok || customClaims == nil || customClaims.UserID == "" || customClaims.TokenID == "" {
				return handler(ctx, req)
			}
			valid, err := validator(ctx, customClaims.UserID, customClaims.TokenID)
			if err != nil {
				return nil, kerrors.ServiceUnavailable("SERVER_BUSY", "会话校验失败，请稍后重试").WithCause(err)
			}
			if !valid {
				return nil, kerrors.Unauthorized("UNAUTHORIZED", constants.WSKickReasonDuplicateLogin)
			}
			return handler(ctx, req)
		}
	}
}

func DefaultServerMiddlewares(jwtSecret string, opts ...ServerOption) []middleware.Middleware {
	var cfg serverOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	validator := cfg.tokenValidator
	if validator == nil {
		validator = defaultTokenValidator
	}

	middlewares := []middleware.Middleware{
		recovery.Recovery(),
		logging.Server(klog.GetLogger()),
		ratelimit.Server(),
		mdmiddleware.Server(mdmiddleware.WithPropagatedPrefix("x-user-id", "x-idempotency-key", "x-md-")),
		IdempotencyKeyMiddleware(),
	}

	if jwtSecret != "" {
		middlewares = append(middlewares,
			selector.Server(
				kjwt.Server(
					func(token *jwtv5.Token) (any, error) {
						return []byte(jwtSecret), nil
					},
					kjwt.WithClaims(func() jwtv5.Claims {
						return &infrajwt.Claims{}
					}),
				),
				TokenSessionMiddleware(validator),
			).Match(matchBearerProtected).Build(),
		)
	}

	middlewares = append(middlewares,
		interceptor.ServerDeadlineBudgetMiddleware(interceptor.DefaultServerMinBudget),
	)

	return middlewares
}

func IdempotencyKeyMiddleware() middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			var key string
			if tr, ok := transport.FromServerContext(ctx); ok && tr != nil {
				if v := strings.TrimSpace(tr.RequestHeader().Get("Idempotency-Key")); v != "" {
					key = v
				} else if v := strings.TrimSpace(tr.RequestHeader().Get("X-Idempotency-Key")); v != "" {
					key = v
				}
			}
			if key == "" {
				if md, ok := kmetadata.FromServerContext(ctx); ok {
					key = strings.TrimSpace(md.Get("x-idempotency-key"))
				}
			}
			if key != "" {
				ctx = interceptor.ContextWithIdempotencyKey(ctx, key)
			}
			return handler(ctx, req)
		}
	}
}

func matchBearerProtected(ctx context.Context, operation string) bool {
	if operation == authLoginOperation || operation == authRegisterOperation {
		return false
	}
	tr, ok := transport.FromServerContext(ctx)
	if !ok || tr == nil {
		return false
	}
	return tr.RequestHeader().Get("Authorization") != ""
}

func ExtractTrustedUserID(ctx context.Context) string {
	if claims, ok := kjwt.FromContext(ctx); ok {
		if customClaims, ok := claims.(*infrajwt.Claims); ok && customClaims != nil {
			return customClaims.UserID
		}
	}

	if tr, ok := transport.FromServerContext(ctx); ok && tr != nil {
		if auth := tr.RequestHeader().Get("Authorization"); auth != "" {
			parts := strings.SplitN(auth, " ", 2)
			if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
				if claims, err := infrajwt.ParseToken(parts[1]); err == nil && claims != nil {
					return claims.UserID
				}
			}
			return ""
		}
		if uid := tr.RequestHeader().Get("X-User-Id"); uid != "" {
			return uid
		}
	}

	if md, ok := kmetadata.FromServerContext(ctx); ok {
		if uid := md.Get("x-user-id"); uid != "" {
			return uid
		}
	}

	if uid := interceptor.GetUserIDFromContext(ctx); uid != "" {
		return uid
	}
	if val := ctx.Value("user_id"); val != nil {
		if uid, ok := val.(string); ok {
			return uid
		}
	}
	return ""
}

func ExtractTrustedTokenID(ctx context.Context) string {
	if claims, ok := kjwt.FromContext(ctx); ok {
		if customClaims, ok := claims.(*infrajwt.Claims); ok && customClaims != nil {
			return customClaims.TokenID
		}
	}

	if tr, ok := transport.FromServerContext(ctx); ok && tr != nil {
		if auth := tr.RequestHeader().Get("Authorization"); auth != "" {
			parts := strings.SplitN(auth, " ", 2)
			if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
				if claims, err := infrajwt.ParseToken(parts[1]); err == nil && claims != nil {
					return claims.TokenID
				}
			}
		}
	}

	return ""
}

func ExtractClientIP(ctx context.Context) string {
	tr, ok := transport.FromServerContext(ctx)
	if !ok || tr == nil {
		return ""
	}
	if xff := strings.TrimSpace(tr.RequestHeader().Get("X-Forwarded-For")); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx >= 0 {
			xff = strings.TrimSpace(xff[:idx])
		}
		if xff != "" {
			return xff
		}
	}
	if realIP := strings.TrimSpace(tr.RequestHeader().Get("X-Real-IP")); realIP != "" {
		return realIP
	}
	return strings.TrimSpace(tr.RequestHeader().Get("X-Real-Ip"))
}
