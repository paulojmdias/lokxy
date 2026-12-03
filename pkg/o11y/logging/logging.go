// Package logging configures the lokxy logger.
//
// Logs are written through the standard library slog API. Every record is
// emitted to stdout (in JSON or logfmt-style text, per the configuration) and,
// when an OpenTelemetry LoggerProvider has been initialized, to the
// OpenTelemetry logs pipeline via the otelslog bridge, so logs can be exported
// over OTLP alongside traces and metrics.
package logging

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/otel"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"

	"github.com/paulojmdias/lokxy/pkg/config"
)

// instrumentationName identifies lokxy as the scope of the emitted log records.
const instrumentationName = "lokxy"

// InitLoggerProvider builds the OpenTelemetry LoggerProvider used to export
// log records and registers it as the global provider.
//
// The exporter is selected through the standard OTEL_LOGS_EXPORTER variable
// (otlp by default, "none" disables export, "console" writes OTLP-shaped JSON
// to stdout). Transport settings follow the same OTEL_EXPORTER_OTLP_*
// variables used for traces.
func InitLoggerProvider(ctx context.Context) (*sdklog.LoggerProvider, error) {
	exporter, err := autoexport.NewLogExporter(ctx)
	if err != nil {
		return nil, err
	}

	provider := sdklog.NewLoggerProvider(
		sdklog.WithProcessor(sdklog.NewBatchProcessor(exporter)),
		sdklog.WithResource(resource.NewWithAttributes(
			semconv.SchemaURL,
			semconv.ServiceNameKey.String(instrumentationName),
		)),
	)
	otel.SetLoggerProvider(provider)

	return provider, nil
}

// ConfigureLogger builds the application logger from the configuration.
//
// Records are written to stdout in the configured format and level, and
// forwarded to the global OpenTelemetry LoggerProvider. Call
// InitLoggerProvider first to export them; without it the bridge is a no-op.
func ConfigureLogger(cfg config.LoggerConfig) *slog.Logger {
	return slog.New(NewHandler(cfg, os.Stdout))
}

// NewHandler returns the slog.Handler ConfigureLogger uses, writing the
// stdout stream to w. It is exported so tests can capture the output.
func NewHandler(cfg config.LoggerConfig, w io.Writer) slog.Handler {
	level := ParseLevel(cfg.Level)
	opts := &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: replaceAttr,
	}

	var stdout slog.Handler
	if cfg.Format == "json" {
		stdout = slog.NewJSONHandler(w, opts)
	} else {
		stdout = slog.NewTextHandler(w, opts)
	}

	otel := otelslog.NewHandler(instrumentationName)

	return multiHandler{
		level:    level,
		handlers: []slog.Handler{stdout, otel},
	}
}

// ParseLevel maps the configured level name to a slog.Level. Unknown values
// fall back to info.
func ParseLevel(level string) slog.Level {
	switch strings.ToLower(level) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// replaceAttr keeps the stdout field names used by previous lokxy releases:
// the timestamp is "ts" and the level is lower case.
func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return a
	}
	switch a.Key {
	case slog.TimeKey:
		a.Key = "ts"
		a.Value = slog.StringValue(a.Value.Time().UTC().Format("2006-01-02T15:04:05.000000Z07:00"))
	case slog.LevelKey:
		if lvl, ok := a.Value.Any().(slog.Level); ok {
			a.Value = slog.StringValue(strings.ToLower(lvl.String()))
		}
	}
	return a
}

// multiHandler fans each record out to every wrapped handler. The configured
// level applies to all of them so OTLP export honours the same threshold as
// stdout.
type multiHandler struct {
	level    slog.Level
	handlers []slog.Handler
}

func (m multiHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= m.level
}

func (m multiHandler) Handle(ctx context.Context, record slog.Record) error {
	var firstErr error
	for _, h := range m.handlers {
		if !h.Enabled(ctx, record.Level) {
			continue
		}
		if err := h.Handle(ctx, record.Clone()); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	handlers := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		handlers[i] = h.WithAttrs(attrs)
	}
	return multiHandler{level: m.level, handlers: handlers}
}

func (m multiHandler) WithGroup(name string) slog.Handler {
	handlers := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		handlers[i] = h.WithGroup(name)
	}
	return multiHandler{level: m.level, handlers: handlers}
}
