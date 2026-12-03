package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdklog "go.opentelemetry.io/otel/sdk/log"

	"github.com/paulojmdias/lokxy/pkg/config"
)

// jsonInfo is the most common logger configuration under test.
var jsonInfo = config.LoggerConfig{Level: "info", Format: "json"}

func TestConfigureLogger(t *testing.T) {
	logger := ConfigureLogger(jsonInfo)
	require.NotNil(t, logger)
}

func TestParseLevel(t *testing.T) {
	tests := map[string]slog.Level{
		"debug":   slog.LevelDebug,
		"warn":    slog.LevelWarn,
		"warning": slog.LevelWarn,
		"error":   slog.LevelError,
		"":        slog.LevelInfo,
		"bogus":   slog.LevelInfo,
		"DEBUG":   slog.LevelDebug,
	}
	for in, want := range tests {
		require.Equal(t, want, ParseLevel(in), "level %q", in)
	}
}

func TestNewHandler_JSONKeepsLegacyFieldNames(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(jsonInfo, &buf))

	logger.Info("hello", "k", "v")

	var rec map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rec), "output: %s", buf.String())
	require.Equal(t, "hello", rec["msg"])
	require.Equal(t, "info", rec["level"])
	require.Equal(t, "v", rec["k"])
	require.Contains(t, rec, "ts")
	require.NotContains(t, rec, "time")
}

func TestNewHandler_LogfmtFormat(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(config.LoggerConfig{Level: jsonInfo.Level, Format: "logfmt"}, &buf))

	logger.Warn("hello", "k", "v")

	out := buf.String()
	require.Contains(t, out, "level=warn")
	require.Contains(t, out, `msg=hello`)
	require.Contains(t, out, "k=v")
	require.True(t, strings.HasPrefix(out, "ts="), "output: %s", out)
}

func TestNewHandler_LevelFiltering(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(config.LoggerConfig{Level: "warn", Format: "json"}, &buf))

	logger.Debug("debug")
	logger.Info("info")
	logger.Warn("warn")
	logger.Error("error")

	out := buf.String()
	require.NotContains(t, out, `"msg":"debug"`)
	require.NotContains(t, out, `"msg":"info"`)
	require.Contains(t, out, `"msg":"warn"`)
	require.Contains(t, out, `"msg":"error"`)
	require.False(t, logger.Enabled(context.Background(), slog.LevelInfo))
	require.True(t, logger.Enabled(context.Background(), slog.LevelWarn))
}

// recordingExporter captures exported OTel log records in memory.
type recordingExporter struct {
	records []sdklog.Record
}

func (e *recordingExporter) Export(_ context.Context, records []sdklog.Record) error {
	e.records = append(e.records, records...)
	return nil
}
func (e *recordingExporter) Shutdown(context.Context) error   { return nil }
func (e *recordingExporter) ForceFlush(context.Context) error { return nil }

func TestNewHandler_ForwardsToOpenTelemetry(t *testing.T) {
	exp := &recordingExporter{}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)))
	prev := otel.GetLoggerProvider()
	otel.SetLoggerProvider(provider)
	t.Cleanup(func() {
		otel.SetLoggerProvider(prev)
		_ = provider.Shutdown(context.Background())
	})

	var buf bytes.Buffer
	logger := slog.New(NewHandler(jsonInfo, &buf))
	logger.Debug("filtered out")
	logger.Info("exported", "k", "v")

	require.Len(t, exp.records, 1)
	require.Equal(t, "exported", exp.records[0].Body().AsString())
	require.Contains(t, buf.String(), `"msg":"exported"`)
}

func TestInitLoggerProvider(t *testing.T) {
	t.Setenv("OTEL_LOGS_EXPORTER", "none")
	prev := otel.GetLoggerProvider()
	t.Cleanup(func() { otel.SetLoggerProvider(prev) })

	provider, err := InitLoggerProvider(context.Background())
	require.NoError(t, err)
	require.NotNil(t, provider)
	require.NoError(t, provider.Shutdown(context.Background()))
}
