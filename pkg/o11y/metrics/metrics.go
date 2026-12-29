package metrics //nolint:revive

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

var (
	// RequestCount counts the total number of requests processed by the proxy.
	// It is incremented once for every incoming request.
	RequestCount metric.Int64Counter = noop.Int64Counter{}

	// RequestDuration records the duration of each proxy request, measured
	// in seconds. It is observed once per completed request.
	RequestDuration metric.Float64Histogram = noop.Float64Histogram{}

	// RequestFailures counts backend requests that got no usable response. See
	// [IsFailureStatus] for the error responses it includes.
	RequestFailures metric.Int64Counter = noop.Int64Counter{}

	// RequestDegraded counts upstream failures that did not fail the overall
	// query because the server group was configured with ignore_error or
	// downgrade_error. The "outcome" attribute distinguishes the two.
	RequestDegraded metric.Int64Counter = noop.Int64Counter{}

	// ConnectionRetries counts failed backend connections that were tried again.
	ConnectionRetries metric.Int64Counter = noop.Int64Counter{}

	// ConfigReloadSuccessful reports whether the last configuration load or
	// reload attempt succeeded (1) or failed (0).
	ConfigReloadSuccessful metric.Int64Gauge = noop.Int64Gauge{}

	// ConfigReloadSuccessTime holds the Unix timestamp of the last successful
	// configuration load or reload.
	ConfigReloadSuccessTime metric.Float64Gauge = noop.Float64Gauge{}
)

// IsFailureStatus reports whether a backend response with this status counts as
// a failure of the backend. Most 4xx do not: they come from a bad query, or
// from an endpoint that the backend does not have.
func IsFailureStatus(code int) bool {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return true
	}
	return (code < 200 || code >= 300) && (code < 400 || code >= 500)
}

// RecordConfigReload records the outcome of a configuration load or reload
// attempt on the config reload gauges.
func RecordConfigReload(ctx context.Context, success bool) {
	if success {
		ConfigReloadSuccessful.Record(ctx, 1)
		ConfigReloadSuccessTime.Record(ctx, float64(time.Now().UnixNano())/1e9)
	} else {
		ConfigReloadSuccessful.Record(ctx, 0)
	}
}

// Initialize prepares the OpenTelemetry metric pipeline for the service.
// It configures a Prometheus exporter, sets up a [sdkmetric.MeterProvider] with the
// appropriate resource information, and registers all metric instruments
// used by the application.
//
// If instrument initialization fails, the function returns a error describing
// both the initialization failure and any cleanup error.
//
// On success, it returns the configured MeterProvider, which the caller
// may shutdown during application shutdown.
//
// This function should be called during application startup before any
// metrics are recorded.
func Initialize(ctx context.Context) (*sdkmetric.MeterProvider, error) {
	promExporter, err := prometheus.New()
	if err != nil {
		return nil, err
	}

	// Use NewSchemaless to avoid schema version conflicts
	lokxyResource := resource.NewSchemaless(
		semconv.ServiceNameKey.String("lokxy"),
	)

	meterProvider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(promExporter),
		sdkmetric.WithResource(lokxyResource),
	)

	otel.SetMeterProvider(meterProvider)

	err = createMetrics()
	if err != nil {
		shutdownErr := meterProvider.Shutdown(ctx)
		if shutdownErr != nil {
			err = fmt.Errorf("%w (meter shutdown error: %v)", err, shutdownErr)
		}
		return nil, err
	}

	return meterProvider, nil
}

// createMetrics initializes all meter instruments used to observe proxy
// behavior, including request volume, latency, and failure counts.
//
// If any metric instrument fails to initialize, the function returns
// an error describing which metric failed to be created. On success, all
// metric variables are populated and the function returns nil.
func createMetrics() error {
	var err error
	meter := otel.Meter("lokxy")
	RequestCount, err = meter.Int64Counter("lokxy_request_count_total",
		metric.WithDescription("Total number of requests processed by the proxy"),
	)
	if err != nil {
		return fmt.Errorf("failed to create RequestCount metric: %w", err)
	}

	RequestDuration, err = meter.Float64Histogram("lokxy_request_duration_seconds",
		metric.WithDescription("Duration of proxy requests in seconds"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return fmt.Errorf("failed to create RequestDuration metric: %w", err)
	}

	RequestFailures, err = meter.Int64Counter("lokxy_request_failures_total",
		metric.WithDescription("Total number of failed requests"),
	)
	if err != nil {
		return fmt.Errorf("failed to create RequestFailures metric: %w", err)
	}

	RequestDegraded, err = meter.Int64Counter("lokxy_request_degraded_total",
		metric.WithDescription("Total number of upstream failures tolerated via ignore_error or downgrade_error"),
	)
	if err != nil {
		return fmt.Errorf("failed to create RequestDegraded metric: %w", err)
	}

	ConnectionRetries, err = meter.Int64Counter("lokxy_connection_retries_total",
		metric.WithDescription("Total number of backend connections retried after a failed attempt"),
	)
	if err != nil {
		return fmt.Errorf("failed to create ConnectionRetries metric: %w", err)
	}

	ConfigReloadSuccessful, err = meter.Int64Gauge("lokxy_config_last_reload_successful",
		metric.WithDescription("Whether the last configuration reload attempt was successful"),
	)
	if err != nil {
		return fmt.Errorf("failed to create ConfigReloadSuccessful metric: %w", err)
	}

	ConfigReloadSuccessTime, err = meter.Float64Gauge("lokxy_config_last_reload_success_timestamp_seconds",
		metric.WithDescription("Timestamp of the last successful configuration reload"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return fmt.Errorf("failed to create ConfigReloadSuccessTime metric: %w", err)
	}
	return nil
}

// Reinitialize re-creates all metric instruments using the current global
// [otel.MeterProvider]. This is intended for tests that replace the provider
// (e.g. with a ManualReader) and need the package-level counters and histograms
// to point at the new provider.
func Reinitialize() error {
	return createMetrics()
}

// NewServeMux returns an [http.ServeMux] preconfigured with a Prometheus
// metrics handler.
//
// This function is typically used to mount a dedicated metrics server
// or to integrate metrics into an existing HTTP server.
func NewServeMux() *http.ServeMux {
	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", promhttp.Handler())
	return metricsMux
}
