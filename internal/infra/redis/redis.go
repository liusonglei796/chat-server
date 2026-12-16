package redis

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/panjf2000/ants/v2"
	goredis "github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"chat_server/internal/infra/config"
	"chat_server/internal/infra/connroute"
)

const defaultRoutePoolSize = 35

type RouteStore struct {
	client *goredis.Client
	pool   *ants.Pool
}

var _ connroute.Store = (*RouteStore)(nil)

func newRedisOptions(conf *config.RedisConfig) *goredis.Options {
	addr := conf.Host + ":" + strconv.Itoa(conf.Port)
	return &goredis.Options{
		Addr:         addr,
		Password:     conf.Password,
		DB:           conf.Db,
		PoolSize:     defaultRoutePoolSize,
		MinIdleConns: defaultRoutePoolSize,
	}
}

func InitRouteStore() *RouteStore {
	conf := config.GetConfig()
	client := goredis.NewClient(newRedisOptions(&conf.RedisConfig))
	return NewRouteStore(client, defaultRoutePoolSize)
}

func NewRouteStore(client *goredis.Client, poolSize int) *RouteStore {
	if poolSize <= 0 {
		poolSize = defaultRoutePoolSize
	}
	pool, err := ants.NewPool(poolSize,
		ants.WithNonblocking(true),
		ants.WithPanicHandler(func(p any) {
			zap.L().Error("Redis route store task panic", zap.Any("panic", p))
		}),
	)
	if err != nil {
		zap.L().Fatal("create route store ants pool failed", zap.Error(err))
	}
	zap.L().Info("Redis route store ants pool started", zap.Int("workers", poolSize))
	return &RouteStore{client: client, pool: pool}
}

func wrapRouteStoreError(err error, format string, args ...any) error {
	return kerrors.New(http.StatusInternalServerError, "ROUTE_STORE_ERROR", fmt.Sprintf(format, args...)).WithCause(err)
}

func (s *RouteStore) Get(ctx context.Context, key string) (string, error) {
	val, err := s.client.Get(ctx, key).Result()
	if err != nil {
		if errors.Is(err, goredis.Nil) {
			return "", nil
		}
		return "", wrapRouteStoreError(err, "redis get key %s", key)
	}
	return val, nil
}

func (s *RouteStore) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if err := s.client.Set(ctx, key, value, ttl).Err(); err != nil {
		return wrapRouteStoreError(err, "redis set key %s", key)
	}
	return nil
}

func (s *RouteStore) Expire(ctx context.Context, key string, ttl time.Duration) error {
	if err := s.client.Expire(ctx, key, ttl).Err(); err != nil {
		return wrapRouteStoreError(err, "redis expire key %s", key)
	}
	return nil
}

func (s *RouteStore) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	val, err := s.client.Eval(ctx, script, keys, args...).Result()
	if err != nil {
		if errors.Is(err, goredis.Nil) {
			return nil, nil
		}
		return nil, wrapRouteStoreError(err, "redis eval keys=%v", keys)
	}
	return val, nil
}

func (s *RouteStore) SubmitTask(action func()) {
	if action == nil {
		return
	}
	if s.pool == nil {
		action()
		return
	}
	if err := s.pool.Submit(action); err != nil {
		if errors.Is(err, ants.ErrPoolOverload) {
			zap.L().Warn("Redis route store pool overloaded, executing synchronously")
			action()
		}
	}
}

func (s *RouteStore) Close() {
	if s == nil {
		return
	}
	if s.pool != nil {
		s.pool.Release()
	}
	if s.client != nil {
		_ = s.client.Close()
	}
}
