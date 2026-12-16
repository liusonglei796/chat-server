package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	klog "github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestBuildLoggers_DevDefaults(t *testing.T) {
	var buf bytes.Buffer
	bizLog, kratosLog := buildLoggers("", "", zapcore.AddSync(&buf))

	assert.True(t, bizLog.Core().Enabled(zapcore.DebugLevel))

	bizLog.Debug("dev debug message")
	bizLog.Error("dev error message")
	require.NoError(t, kratosLog.Log(klog.LevelInfo, "kind", "server", "code", 200))

	out := buf.String()
	assert.False(t, strings.HasPrefix(strings.TrimSpace(out), "{"))
	assert.Contains(t, out, "DEBUG")
	assert.Contains(t, out, "dev debug message")
	assert.Contains(t, out, "dev error message")
	assert.Contains(t, out, "TestBuildLoggers_DevDefaults")
	assert.Contains(t, out, `"kind": "server"`)
}

func TestBuildLoggers_ProdJSONNoErrorStack(t *testing.T) {
	var buf bytes.Buffer
	bizLog, kratosLog := buildLoggers("prod", "", zapcore.AddSync(&buf))

	assert.False(t, bizLog.Core().Enabled(zapcore.DebugLevel))
	assert.True(t, bizLog.Core().Enabled(zapcore.InfoLevel))

	bizLog.Debug("should be filtered")
	bizLog.Error("prod error without stack", zap.String("op", "query"))

	require.NoError(t, klog.WithContext(context.Background(), kratosLog).Log(klog.LevelInfo, "kind", "server", "code", 200))

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	require.Len(t, lines, 2)

	var bizEntry map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &bizEntry))
	assert.Equal(t, "error", bizEntry["level"])
	assert.Equal(t, "prod error without stack", bizEntry["msg"])
	assert.NotEmpty(t, bizEntry["time"])
	assert.NotEmpty(t, bizEntry["caller"])
	_, hasStack := bizEntry["stacktrace"]
	assert.False(t, hasStack)

	var kratosEntry map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &kratosEntry))
	assert.Equal(t, "info", kratosEntry["level"])
	assert.Equal(t, "server", kratosEntry["kind"])
	assert.NotEmpty(t, kratosEntry["caller"])
}

func TestBuildLoggers_ProdDPanicPrintsStackAndSamples(t *testing.T) {
	var buf bytes.Buffer
	bizLog, _ := buildLoggers("production", "", zapcore.AddSync(&buf))

	bizLog.DPanic("invariant broken")
	var dpanicEntry map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(buf.String())), &dpanicEntry))
	assert.Equal(t, "dpanic", dpanicEntry["level"])
	assert.NotEmpty(t, dpanicEntry["stacktrace"])

	buf.Reset()
	for i := 0; i < 150; i++ {
		bizLog.Info("storm message")
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	assert.Equal(t, 100, len(lines))
}

func TestBuildLoggers_LogLevelOverride(t *testing.T) {
	var buf bytes.Buffer
	bizLog, _ := buildLoggers("prod", "debug", zapcore.AddSync(&buf))
	assert.True(t, bizLog.Core().Enabled(zapcore.DebugLevel))

	bizLogWarn, _ := buildLoggers("dev", "warn", zapcore.AddSync(&buf))
	assert.False(t, bizLogWarn.Core().Enabled(zapcore.InfoLevel))
	assert.True(t, bizLogWarn.Core().Enabled(zapcore.WarnLevel))
}

func TestFromContext_ReturnsGlobalLogger(t *testing.T) {
	var buf bytes.Buffer
	bizLog, _ := buildLoggers("prod", "info", zapcore.AddSync(&buf))
	prev := zap.L()
	zap.ReplaceGlobals(bizLog)
	t.Cleanup(func() { zap.ReplaceGlobals(prev) })

	assert.Same(t, bizLog, FromContext(context.Background()))
	assert.Same(t, bizLog, FromContext(nil))
}
