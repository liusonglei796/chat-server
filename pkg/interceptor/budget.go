package interceptor

import (
	"context"
	"time"

	"github.com/go-kratos/kratos/v2/middleware"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"chat_server/internal/infra/logger"
)

const (
	DefaultServerMinBudget      = 100 * time.Millisecond
	DefaultClientRPCRetryBudget = 150 * time.Millisecond
	DefaultDBCriticalBudget     = 200 * time.Millisecond
)

func CheckRemainingBudget(ctx context.Context, minBudget time.Duration) error {
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < minBudget {
			logger.FromContext(ctx).Warn("context deadline remaining budget insufficient, aborting early",
				zap.Duration("remaining", remaining),
				zap.Duration("minBudget", minBudget),
			)
			return status.Errorf(codes.DeadlineExceeded,
				"context deadline remaining budget (%v) is less than required min budget (%v)",
				remaining, minBudget,
			)
		}
	}
	return nil
}

func ServerDeadlineBudgetMiddleware(minBudget time.Duration) middleware.Middleware {
	if minBudget <= 0 {
		minBudget = DefaultServerMinBudget
	}
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if err := CheckRemainingBudget(ctx, minBudget); err != nil {
				return nil, err
			}
			return handler(ctx, req)
		}
	}
}

func ServerDeadlineBudgetInterceptor(minBudget time.Duration) grpc.UnaryServerInterceptor {
	if minBudget <= 0 {
		minBudget = DefaultServerMinBudget
	}
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		if err := CheckRemainingBudget(ctx, minBudget); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

func RetryBudgetInterceptor(minBudget time.Duration) grpc.UnaryClientInterceptor {
	if minBudget <= 0 {
		minBudget = DefaultClientRPCRetryBudget
	}
	return func(ctx context.Context, method string, req, reply interface{}, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if err := CheckRemainingBudget(ctx, minBudget); err != nil {
			return err
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
