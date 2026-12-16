package logger

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	kratoszap "github.com/go-kratos/kratos/contrib/log/zap/v2"
	klog "github.com/go-kratos/kratos/v2/log"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	envAppEnv   = "APP_ENV"
	envLogLevel = "LOG_LEVEL"
)

var loggerOnce sync.Once

func init() {
	Init()
}

func Init() {
	loggerOnce.Do(func() {
		bizLogger, kratosLogger := buildLoggers(
			os.Getenv(envAppEnv),
			os.Getenv(envLogLevel),
			zapcore.Lock(os.Stdout),
		)
		zap.ReplaceGlobals(bizLogger)
		klog.SetLogger(kratosLogger)
	})
}

func FromContext(_ context.Context) *zap.Logger {
	return zap.L()
}

func isProdEnv(env string) bool {
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "prod", "production":
		return true
	default:
		return false
	}
}

func parseLevel(levelStr string, fallback zapcore.Level) zapcore.Level {
	raw := strings.TrimSpace(levelStr)
	if raw == "" {
		return fallback
	}
	parsed, err := zapcore.ParseLevel(raw)
	if err != nil {
		return fallback
	}
	return parsed
}

func buildLoggers(env, levelStr string, ws zapcore.WriteSyncer) (*zap.Logger, klog.Logger) {
	prod := isProdEnv(env)

	var (
		encoder      zapcore.Encoder
		defaultLevel zapcore.Level
		stackLevel   zapcore.Level
	)

	if prod {
		encCfg := zap.NewProductionEncoderConfig()
		encCfg.TimeKey = "time"
		encCfg.EncodeTime = zapcore.ISO8601TimeEncoder
		encoder = zapcore.NewJSONEncoder(encCfg)
		defaultLevel = zapcore.InfoLevel
		stackLevel = zapcore.DPanicLevel
	} else {
		encCfg := zap.NewDevelopmentEncoderConfig()
		encCfg.EncodeTime = zapcore.ISO8601TimeEncoder
		encCfg.EncodeLevel = zapcore.CapitalLevelEncoder
		encoder = zapcore.NewConsoleEncoder(encCfg)
		defaultLevel = zapcore.DebugLevel
		stackLevel = zapcore.ErrorLevel
	}

	level := parseLevel(levelStr, defaultLevel)
	baseCore := zapcore.NewCore(encoder, ws, level)

	bizCore := baseCore
	if prod {
		bizCore = zapcore.NewSamplerWithOptions(baseCore, time.Second, 100, 100)
	}

	bizLogger := zap.New(bizCore, zap.AddCaller(), zap.AddStacktrace(stackLevel))

	kratosZap := zap.New(baseCore, zap.AddStacktrace(zapcore.DPanicLevel))
	kratosLogger := klog.With(
		kratoszap.NewLogger(kratosZap),
		"caller", klog.DefaultCaller,
	)

	return bizLogger, kratosLogger
}
