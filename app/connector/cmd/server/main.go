package main

import (
	"go.uber.org/zap"

	"chat_server/internal/infra/config"
	"chat_server/internal/infra/jwt"
	_ "chat_server/internal/infra/logger"
)

func main() {
	conf := config.GetConfig()

	jwt.Init(conf.JWTConfig.Secret, conf.JWTConfig.AccessTokenExpiry, conf.JWTConfig.RefreshTokenExpiry)

	app, cleanup, err := wireApp(conf)
	if err != nil {
		zap.L().Fatal("wire app failed", zap.Error(err))
	}
	defer cleanup()

	zap.L().Info("Connector Service (HTTP/WebSocket + gRPC + ConnHub) starting via Kratos...")

	if err := app.Run(); err != nil {
		zap.L().Fatal("connector service exited with error", zap.Error(err))
	}

	zap.L().Info("连接服务已安全关闭")
}
