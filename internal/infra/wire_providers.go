package infra

import (
	"chat_server/internal/infra/connroute"
	redisinfra "chat_server/internal/infra/redis"
)

func ProvideRouteStore() (connroute.Store, func(), error) {
	store := redisinfra.InitRouteStore()
	cleanup := func() {
		store.Close()
	}
	return store, cleanup, nil
}
