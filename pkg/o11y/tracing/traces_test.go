package traces

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

func TestInitTracer(t *testing.T) {
	originalEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	defer func() {
		if originalEndpoint == "" {
			os.Unsetenv("OTEL_EXPORTER_OTLP_ENDPOINT")
		} else {
			os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", originalEndpoint)
		}
	}()

	os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "localhost:4317")

	ctx := context.Background()
	tracerProvider, err := InitTracer(ctx)
	if err != nil {
		t.Logf("InitTracer failed (expected in test env): %v", err)

		require.Contains(t, err.Error(), "connection")
		return
	}

	require.NotNil(t, tracerProvider)

	globalProvider := otel.GetTracerProvider()
	require.NotNil(t, globalProvider)

	propagator := otel.GetTextMapPropagator()
	require.NotNil(t, propagator)

	defer func() {
		if tracerProvider != nil {
			tracerProvider.Shutdown(ctx)
		}
	}()
}

func TestInitTracerWithInvalidEndpoint(t *testing.T) {
	originalEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	defer func() {
		if originalEndpoint == "" {
			os.Unsetenv("OTEL_EXPORTER_OTLP_ENDPOINT")
		} else {
			os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", originalEndpoint)
		}
	}()

	os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "://invalid-scheme")

	ctx := context.Background()
	tracerProvider, err := InitTracer(ctx)

	if err != nil {
		t.Logf("Got expected error with malformed endpoint: %v", err)
		require.Error(t, err)
	} else {
		t.Log("OTLP exporter was lenient with malformed endpoint")
		if tracerProvider != nil {
			tracerProvider.Shutdown(ctx)
		}
	}
}

func TestInitTracerWithEmptyEndpoint(t *testing.T) {
	originalEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	defer func() {
		if originalEndpoint == "" {
			os.Unsetenv("OTEL_EXPORTER_OTLP_ENDPOINT")
		} else {
			os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", originalEndpoint)
		}
	}()
	os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")

	ctx := context.Background()
	tracerProvider, err := InitTracer(ctx)

	if err != nil {
		t.Logf("Empty endpoint caused error: %v", err)
	} else {
		t.Log("OTLP exporter handled empty endpoint gracefully (using defaults)")
		require.NotNil(t, tracerProvider)

		globalProvider := otel.GetTracerProvider()
		require.NotNil(t, globalProvider)

		tracerProvider.Shutdown(ctx)
	}
}

func TestInitTracerConfiguration(t *testing.T) {
	originalEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	defer func() {
		if originalEndpoint == "" {
			os.Unsetenv("OTEL_EXPORTER_OTLP_ENDPOINT")
		} else {
			os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", originalEndpoint)
		}
	}()

	os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "dummy:4317")

	ctx := context.Background()

	// Store original global state
	originalProvider := otel.GetTracerProvider()
	originalPropagator := otel.GetTextMapPropagator()

	defer func() {
		// Restore original state
		otel.SetTracerProvider(originalProvider)
		otel.SetTextMapPropagator(originalPropagator)
	}()

	tracerProvider, err := InitTracer(ctx)

	if err != nil {
		// Expected - connection will fail
		t.Logf("Connection failed as expected: %v", err)
	} else {
		// If it succeeds, clean up
		defer tracerProvider.Shutdown(ctx)
	}

	propagator := otel.GetTextMapPropagator()
	require.NotNil(t, propagator)

	// Test that propagator works (basic smoke test)
	ctx2 := context.Background()
	headers := make(map[string]string)
	propagator.Inject(ctx2, propagation.MapCarrier(headers))

	extractedCtx := propagator.Extract(ctx2, propagation.MapCarrier(headers))
	require.NotNil(t, extractedCtx)
}

func TestCreateSpan(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSyncer(exporter),
		sdktrace.WithResource(testResource()),
	)
	otel.SetTracerProvider(tp)
	defer tp.Shutdown(context.Background())

	ctx := context.Background()
	spanName := "test-span"

	newCtx, span := CreateSpan(ctx, spanName)

	require.NotNil(t, span)
	require.NotEqual(t, ctx, newCtx)
	span.End()

	spans := exporter.GetSpans()
	require.Len(t, spans, 1)

	recordedSpan := spans[0]
	require.Equal(t, spanName, recordedSpan.Name)
	require.Equal(t, "lokxy", recordedSpan.InstrumentationScope.Name)
}

func TestExtractTraceFromHTTPRequest(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	otel.SetTracerProvider(tp)
	defer tp.Shutdown(context.Background())

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	ctx := context.Background()
	_, span := otel.Tracer("test").Start(ctx, "parent-span")
	spanCtx := span.SpanContext()

	req := httptest.NewRequest("GET", "/test", nil)
	propagator := otel.GetTextMapPropagator()
	propagator.Inject(trace.ContextWithSpan(ctx, span), propagation.HeaderCarrier(req.Header))

	extractedCtx := ExtractTraceFromHTTPRequest(req)

	extractedSpanCtx := trace.SpanContextFromContext(extractedCtx)
	require.True(t, extractedSpanCtx.IsValid())
	require.Equal(t, spanCtx.TraceID(), extractedSpanCtx.TraceID())

	span.End()
}

func TestInjectTraceToHTTPRequest(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	otel.SetTracerProvider(tp)
	defer tp.Shutdown(context.Background())

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	ctx := context.Background()
	_, span := otel.Tracer("test").Start(ctx, "test-span")
	spanCtx := trace.ContextWithSpan(ctx, span)

	req := httptest.NewRequest("GET", "/test", nil)
	InjectTraceToHTTPRequest(spanCtx, req)

	traceParent := req.Header.Get("traceparent")
	require.NotEmpty(t, traceParent)

	span.End()
}

func TestHTTPTracesHandler(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	otel.SetTracerProvider(tp)
	defer tp.Shutdown(context.Background())

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	logger := slog.New(slog.DiscardHandler)

	testHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})

	tracedHandler := HTTPTracesHandler(logger)(testHandler)

	req := httptest.NewRequest("GET", "/api/test", nil)
	req.Header.Set("X-Request-ID", "test-request-123")
	req.Header.Set("User-Agent", "test-agent")

	rr := httptest.NewRecorder()
	tracedHandler.ServeHTTP(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "OK", rr.Body.String())

	spans := exporter.GetSpans()
	require.Len(t, spans, 1)

	span := spans[0]
	require.Equal(t, "GET /api/test", span.Name)
	require.Equal(t, codes.Ok, span.Status.Code)

	attrs := span.Attributes
	attrMap := make(map[string]any)
	for _, attr := range attrs {
		attrMap[string(attr.Key)] = attr.Value.AsInterface()
	}

	require.Equal(t, "GET", attrMap["http.request.method"])
	require.Contains(t, attrMap["url.full"], "/api/test")
	require.Equal(t, "test-agent", attrMap["user_agent.original"])
	require.Equal(t, int64(200), attrMap["http.response.status_code"])
	require.Equal(t, []string{"test-request-123"}, attrMap["http.request.header.x_request_id"])
}

func TestHTTPTracesHandlerWithError(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	otel.SetTracerProvider(tp)
	defer tp.Shutdown(context.Background())

	logger := slog.New(slog.DiscardHandler)

	errorHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("Internal Server Error"))
	})

	tracedHandler := HTTPTracesHandler(logger)(errorHandler)

	req := httptest.NewRequest("POST", "/api/error", nil)
	rr := httptest.NewRecorder()

	tracedHandler.ServeHTTP(rr, req)

	require.Equal(t, http.StatusInternalServerError, rr.Code)

	spans := exporter.GetSpans()
	require.Len(t, spans, 1)

	span := spans[0]
	require.Equal(t, "POST /api/error", span.Name)
	require.Equal(t, codes.Error, span.Status.Code)
	require.Equal(t, "HTTP 500", span.Status.Description)
}

func TestResponseWriter(t *testing.T) {
	rr := httptest.NewRecorder()
	rw := &responseWriter{ResponseWriter: rr, statusCode: http.StatusOK}

	rw.WriteHeader(http.StatusCreated)
	require.Equal(t, http.StatusCreated, rw.statusCode)
	require.Equal(t, http.StatusCreated, rr.Code)

	data := []byte("test response")
	n, err := rw.Write(data)

	require.NoError(t, err)
	require.Equal(t, len(data), n)
	require.Equal(t, string(data), rr.Body.String())
}

func TestResponseWriterUnwrapsForHijacking(t *testing.T) {
	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()
	defer clientConn.Close()

	underlying := &hijackableResponseWriter{
		ResponseRecorder: httptest.NewRecorder(),
		conn:             serverConn,
		buf:              bufio.NewReadWriter(bufio.NewReader(serverConn), bufio.NewWriter(serverConn)),
	}
	rw := &responseWriter{ResponseWriter: underlying, statusCode: http.StatusOK}

	conn, buf, err := http.NewResponseController(rw).Hijack()

	require.NoError(t, err)
	require.Same(t, serverConn, conn)
	require.Same(t, underlying.buf, buf)
}

type hijackableResponseWriter struct {
	*httptest.ResponseRecorder
	conn net.Conn
	buf  *bufio.ReadWriter
}

func (w *hijackableResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, w.buf, nil
}

func TestResponseWriterDefaultStatusCode(t *testing.T) {
	rr := httptest.NewRecorder()
	rw := &responseWriter{ResponseWriter: rr, statusCode: http.StatusOK}
	data := []byte("test")
	rw.Write(data)

	require.Equal(t, http.StatusOK, rw.statusCode)
}

func testResource() *resource.Resource {
	return resource.NewWithAttributes(
		semconv.SchemaURL,
		semconv.ServiceNameKey.String("lokxy"),
	)
}

// Benchmark tests
func BenchmarkCreateSpan(b *testing.B) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	otel.SetTracerProvider(tp)
	defer tp.Shutdown(context.Background())

	ctx := context.Background()

	for b.Loop() {
		_, span := CreateSpan(ctx, "benchmark-span")
		span.End()
	}
}

func BenchmarkHTTPTracesHandler(b *testing.B) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	otel.SetTracerProvider(tp)
	defer tp.Shutdown(context.Background())

	logger := slog.New(slog.DiscardHandler)

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	tracedHandler := HTTPTracesHandler(logger)(handler)

	for b.Loop() {
		req := httptest.NewRequest("GET", "/benchmark", nil)
		rr := httptest.NewRecorder()
		tracedHandler.ServeHTTP(rr, req)
	}
}
