package connroute

import (
	"context"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"go.uber.org/zap"

	"chat_server/pkg/constants"
)

const (
	DefaultTTL              = 120 * time.Second
	DefaultOpTimeout        = 2 * time.Second
	DefaultUnbindMaxRetries = 3
	DefaultUnbindRetryBase  = 100 * time.Millisecond
	DefaultUnbindRetryMax   = 2 * time.Second
)

const deleteIfEqualsScript = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("UNLINK", KEYS[1]) else return 0 end`

const bindAndSwapScript = `local prev = redis.call("GET", KEYS[1]); redis.call("SET", KEYS[1], ARGV[1], "PX", tonumber(ARGV[2])); if not prev then return "" end; return prev`

type Store interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	Expire(ctx context.Context, key string, ttl time.Duration) error
	Eval(ctx context.Context, script string, keys []string, args ...any) (any, error)
	SubmitTask(action func())
}

type AfterFunc func(d time.Duration, fn func())

func Key(userId string) string {
	return constants.CacheKeyUserConn + userId
}

type Option func(*Router)

func WithTTL(ttl time.Duration) Option {
	return func(r *Router) {
		if ttl > 0 {
			r.ttl = ttl
		}
	}
}

func WithOpTimeout(timeout time.Duration) Option {
	return func(r *Router) {
		if timeout > 0 {
			r.opTimeout = timeout
		}
	}
}

func WithUnbindGuard(guard func(userId string) bool) Option {
	return func(r *Router) {
		r.unbindGuard = guard
	}
}

func WithAfterFunc(fn AfterFunc) Option {
	return func(r *Router) {
		if fn != nil {
			r.afterFunc = fn
		}
	}
}

func WithUnbindRetry(maxRetries int, baseDelay, maxDelay time.Duration) Option {
	return func(r *Router) {
		if maxRetries >= 0 {
			r.unbindMaxRetries = maxRetries
		}
		if baseDelay > 0 {
			r.unbindRetryBase = baseDelay
		}
		if maxDelay > 0 {
			r.unbindRetryMax = maxDelay
		}
		if r.unbindRetryMax < r.unbindRetryBase {
			r.unbindRetryMax = r.unbindRetryBase
		}
	}
}

type Router struct {
	store            Store
	ttl              time.Duration
	opTimeout        time.Duration
	unbindGuard      func(userId string) bool
	unbindMaxRetries int
	unbindRetryBase  time.Duration
	unbindRetryMax   time.Duration
	afterFunc        AfterFunc
}

func New(store Store, opts ...Option) *Router {
	r := &Router{
		store:            store,
		ttl:              DefaultTTL,
		opTimeout:        DefaultOpTimeout,
		unbindMaxRetries: DefaultUnbindMaxRetries,
		unbindRetryBase:  DefaultUnbindRetryBase,
		unbindRetryMax:   DefaultUnbindRetryMax,
		afterFunc: func(d time.Duration, fn func()) {
			time.AfterFunc(d, fn)
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r
}

func (r *Router) Enabled() bool {
	return r != nil && r.store != nil
}

func (r *Router) withOpTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && r.opTimeout > 0 {
		return context.WithTimeout(ctx, r.opTimeout)
	}
	return ctx, func() {}
}

func (r *Router) Bind(ctx context.Context, userId, connAddr string) error {
	if !r.Enabled() || userId == "" || connAddr == "" {
		return nil
	}
	opCtx, cancel := r.withOpTimeout(ctx)
	defer cancel()
	if err := r.store.Set(opCtx, Key(userId), connAddr, r.ttl); err != nil {
		return err
	}
	return nil
}

func (r *Router) BindAndSwap(ctx context.Context, userId, connAddr string) (string, error) {
	if !r.Enabled() || userId == "" || connAddr == "" {
		return "", nil
	}
	ttlMs := r.ttl.Milliseconds()
	if ttlMs <= 0 {
		ttlMs = DefaultTTL.Milliseconds()
	}
	opCtx, cancel := r.withOpTimeout(ctx)
	defer cancel()
	res, err := r.store.Eval(opCtx, bindAndSwapScript, []string{Key(userId)}, connAddr, ttlMs)
	if err != nil {
		return "", err
	}
	switch v := res.(type) {
	case string:
		return v, nil
	case []byte:
		return string(v), nil
	default:
		return "", nil
	}
}

func (r *Router) RenewAsync(userId string) {
	if !r.Enabled() || userId == "" {
		return
	}
	ttl := r.ttl
	key := Key(userId)
	r.store.SubmitTask(func() {
		opCtx, cancel := r.withOpTimeout(context.Background())
		defer cancel()
		_ = r.store.Expire(opCtx, key, ttl)
	})
}

func (r *Router) Lookup(ctx context.Context, userId string) (string, error) {
	if !r.Enabled() || userId == "" {
		return "", nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	addr, err := r.store.Get(ctx, Key(userId))
	if err != nil {
		return "", err
	}
	return addr, nil
}

func (r *Router) UnbindIfMatch(ctx context.Context, userId, expectedAddr string) (bool, error) {
	if !r.Enabled() || userId == "" || expectedAddr == "" {
		return false, nil
	}
	if r.unbindGuard != nil && !r.unbindGuard(userId) {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	deleted, err := r.evalDeleteIfEquals(ctx, Key(userId), expectedAddr)
	if err != nil {
		return false, kerrors.InternalServer("ROUTE_ERROR", "条件注销在线路由失败").WithCause(err)
	}
	return deleted, nil
}

func (r *Router) UnbindIfMatchAsync(userId, expectedAddr string) {
	if !r.Enabled() || userId == "" || expectedAddr == "" {
		return
	}
	if r.unbindGuard != nil && !r.unbindGuard(userId) {
		return
	}
	r.store.SubmitTask(func() {
		r.runUnbindAttempt(userId, expectedAddr, 0)
	})
}

func (r *Router) UnbindBatchIfMatchAsync(expectedAddr string, userIds []string) {
	if !r.Enabled() || expectedAddr == "" || len(userIds) == 0 {
		return
	}
	for _, uid := range userIds {
		if uid == "" {
			continue
		}
		r.UnbindIfMatchAsync(uid, expectedAddr)
	}
}

func (r *Router) runUnbindAttempt(userId, expectedAddr string, failedAttempt int) {
	if r.unbindGuard != nil && !r.unbindGuard(userId) {
		return
	}
	key := Key(userId)
	opCtx, cancel := r.withOpTimeout(context.Background())
	_, err := r.evalDeleteIfEquals(opCtx, key, expectedAddr)
	cancel()
	if err == nil {
		return
	}

	nextRetry := failedAttempt + 1
	if nextRetry > r.unbindMaxRetries {
		zap.L().Error("connroute CAS unbind exhausted retries",
			zap.String("key", key),
			zap.String("expected_addr", expectedAddr),
			zap.Int("attempts", failedAttempt+1),
			zap.Error(err),
		)
		return
	}

	backoff := r.retryDelay(nextRetry)
	zap.L().Warn("connroute CAS unbind failed, scheduling async retry",
		zap.String("key", key),
		zap.String("expected_addr", expectedAddr),
		zap.Int("retry", nextRetry),
		zap.Int("max_retries", r.unbindMaxRetries),
		zap.Duration("backoff", backoff),
		zap.Error(err),
	)

	r.afterFunc(backoff, func() {
		r.store.SubmitTask(func() {
			r.runUnbindAttempt(userId, expectedAddr, nextRetry)
		})
	})
}

func (r *Router) evalDeleteIfEquals(ctx context.Context, key, expectedVal string) (bool, error) {
	res, err := r.store.Eval(ctx, deleteIfEqualsScript, []string{key}, expectedVal)
	if err != nil {
		return false, err
	}
	return evalDeleted(res), nil
}

func evalDeleted(res any) bool {
	switch v := res.(type) {
	case int64:
		return v > 0
	case int:
		return v > 0
	case uint64:
		return v > 0
	case bool:
		return v
	default:
		return false
	}
}

func (r *Router) retryDelay(retryAttempt int) time.Duration {
	delay := r.unbindRetryBase
	if delay <= 0 {
		delay = DefaultUnbindRetryBase
	}
	maxDelay := r.unbindRetryMax
	if maxDelay <= 0 {
		maxDelay = DefaultUnbindRetryMax
	}
	if maxDelay < delay {
		maxDelay = delay
	}
	for i := 1; i < retryAttempt; i++ {
		if delay >= maxDelay/2 {
			return maxDelay
		}
		delay *= 2
	}
	if delay > maxDelay {
		return maxDelay
	}
	return delay
}
