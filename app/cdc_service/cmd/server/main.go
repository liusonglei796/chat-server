package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"go.uber.org/zap"

	"chat_server/app/cdc_service/internal/biz"
	"chat_server/app/cdc_service/internal/data"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/kafka"
	_ "chat_server/internal/infra/logger"
)

const defaultCDCDBName = "chat_cdc"

func main() {
	conf := config.GetConfig()

	if err := kafka.EnsureTopic(context.Background(), kafka.TopicDomainEvents); err != nil {
		zap.L().Warn("ensure kafka topic error", zap.Error(err))
	}

	mysqlHost := os.Getenv("MYSQL_HOST")
	if mysqlHost == "" {
		mysqlHost = conf.MysqlConfig.Host
	}
	mysqlPortStr := os.Getenv("MYSQL_PORT")
	mysqlPort := conf.MysqlConfig.Port
	if mysqlPortStr != "" {
		if p, err := strconv.Atoi(mysqlPortStr); err == nil {
			mysqlPort = p
		}
	}
	mysqlUser := os.Getenv("MYSQL_USER")
	if mysqlUser == "" {
		mysqlUser = conf.MysqlConfig.User
	}
	mysqlPassword := os.Getenv("MYSQL_PASSWORD")
	if mysqlPassword == "" {
		mysqlPassword = conf.MysqlConfig.Password
	}
	dbName := os.Getenv("DB_NAME")
	if dbName == "" {
		dbName = defaultCDCDBName
	}

	cdcMysqlCfg := config.MysqlConfig{
		Host:         mysqlHost,
		Port:         mysqlPort,
		User:         mysqlUser,
		Password:     mysqlPassword,
		DatabaseName: dbName,
	}
	db, err := database.Open(&cdcMysqlCfg, dbName)
	if err != nil {
		zap.L().Fatal("open cdc checkpoint database failed",
			zap.String("db", dbName),
			zap.Error(err),
		)
	}
	sqlDB, err := db.DB()
	if err != nil {
		zap.L().Fatal("get sql.DB for cdc checkpoint failed", zap.Error(err))
	}
	gtidStore, err := data.NewMySQLGTIDStore(db, "outbox")
	if err != nil {
		_ = sqlDB.Close()
		zap.L().Fatal("initialize MySQL GTID store failed", zap.Error(err))
	}

	kafkaProducer, err := kafka.NewProducer(kafka.TopicDomainEvents)
	if err != nil {
		_ = sqlDB.Close()
		zap.L().Fatal("initialize Kafka producer failed", zap.Error(err))
	}
	publishFn := data.MakeKafkaPublishFunc(kafkaProducer)

	syncerCfg := biz.SyncerConfig{
		Addr:              net.JoinHostPort(mysqlHost, strconv.Itoa(mysqlPort)),
		User:              mysqlUser,
		Password:          mysqlPassword,
		ServerID:          1001,
		IncludeTableRegex: []string{`^chat_.*\.outbox$`},
		GTIDStore:         gtidStore,
		PublishFn:         publishFn,
	}

	syncer, err := biz.NewCDCSyncer(syncerCfg)
	if err != nil {
		kafkaProducer.Close()
		_ = sqlDB.Close()
		zap.L().Fatal("initialize CDC syncer failed", zap.Error(err))
	}

	ctx, cancel := context.WithCancel(context.Background())
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		zap.L().Info("CDC Syncer service starting...",
			zap.String("mysqlAddr", syncerCfg.Addr),
			zap.String("mysqlUser", syncerCfg.User),
			zap.String("checkpointDB", dbName),
		)
		if err := syncer.Start(ctx); err != nil {
			zap.L().Error("CDC Syncer stopped with error", zap.Error(err))
		}
	}()

	sig := <-quit
	zap.L().Info(fmt.Sprintf("received signal %v, shutting down CDC service...", sig))
	cancel()
	syncer.Close()
	kafkaProducer.Close()
	if err := sqlDB.Close(); err != nil {
		zap.L().Warn("close cdc checkpoint sql.DB failed", zap.Error(err))
	}
	zap.L().Info("CDC service exited cleanly")
}
