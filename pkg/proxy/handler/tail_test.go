package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	cfg "github.com/paulojmdias/lokxy/pkg/config"
	"github.com/paulojmdias/lokxy/pkg/o11y/metrics"
)

func TestCreateWebSocketDialer_WithoutTLS(t *testing.T) {
	logger := log.NewNopLogger()

	instance := cfg.ServerGroup{
		Name: "test-instance",
		URL:  "http://localhost:3100",
	}
	instance.HTTPClientConfig.TLSConfig.InsecureSkipVerify = false

	dialer, err := createWebSocketDialer(instance, logger)
	require.NoError(t, err)
	require.NotNil(t, dialer)

	require.False(t, dialer.TLSClientConfig.InsecureSkipVerify)
}

func TestCreateWebSocketDialer_InsecureSkipVerify(t *testing.T) {
	logger := log.NewNopLogger()

	instance := cfg.ServerGroup{
		Name: "test-instance",
		URL:  "https://localhost:3100",
	}
	instance.HTTPClientConfig.TLSConfig.InsecureSkipVerify = true

	dialer, err := createWebSocketDialer(instance, logger)
	require.NoError(t, err)
	require.NotNil(t, dialer)

	require.True(t, dialer.TLSClientConfig.InsecureSkipVerify)
}

func TestCreateWebSocketDialer_InvalidCAFile(t *testing.T) {
	logger := log.NewNopLogger()

	instance := cfg.ServerGroup{
		Name: "test-instance",
		URL:  "https://localhost:3100",
	}
	instance.HTTPClientConfig.TLSConfig.CAFile = "/nonexistent/ca.pem"

	dialer, err := createWebSocketDialer(instance, logger)
	require.Error(t, err)
	require.Nil(t, dialer)
}

func TestCreateWebSocketDialer_InvalidCertFile(t *testing.T) {
	logger := log.NewNopLogger()

	instance := cfg.ServerGroup{
		Name: "test-instance",
		URL:  "https://localhost:3100",
	}
	instance.HTTPClientConfig.TLSConfig.CertFile = "/nonexistent/cert.pem"
	instance.HTTPClientConfig.TLSConfig.KeyFile = "/nonexistent/key.pem"

	dialer, err := createWebSocketDialer(instance, logger)
	require.Error(t, err)
	require.Nil(t, dialer)
}

func TestHandleTailWebSocket_UpgradeFailure(t *testing.T) {
	logger := log.NewNopLogger()
	config := &cfg.Config{
		ServerGroups: []cfg.ServerGroup{},
	}

	// Create a regular HTTP request (not a WebSocket upgrade request)
	req := httptest.NewRequest("GET", "/loki/api/v1/tail", nil)
	w := httptest.NewRecorder()

	HandleTailWebSocket(context.Background(), w, req, config, logger)

	// Should fail to upgrade
	require.NotEqual(t, http.StatusSwitchingProtocols, w.Code)
}

func TestHandleTailWebSocket_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	logger := log.NewNopLogger()

	// Create a mock Loki backend WebSocket server
	mockLokiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{
			CheckOrigin: func(_ *http.Request) bool { return true },
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		// Send a test message
		message := map[string]any{
			"streams": []map[string]any{
				{
					"stream": map[string]string{"app": "test"},
					"values": [][]string{
						{"1609459200000000000", "test log line"},
					},
				},
			},
		}
		_ = conn.WriteJSON(message)

		// Keep connection open briefly
		time.Sleep(100 * time.Millisecond)
	}))
	defer mockLokiServer.Close()

	// Convert http:// to ws://
	wsURL := "ws" + strings.TrimPrefix(mockLokiServer.URL, "http")

	serverGroup := cfg.ServerGroup{
		Name:    "test-backend",
		URL:     wsURL,
		Headers: map[string]string{},
	}
	serverGroup.HTTPClientConfig.DialTimeout = 5 * time.Second
	serverGroup.HTTPClientConfig.TLSConfig.InsecureSkipVerify = false

	config := &cfg.Config{
		ServerGroups: []cfg.ServerGroup{serverGroup},
	}

	// Create test server for the proxy
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		HandleTailWebSocket(context.Background(), w, r, config, logger)
	}))
	defer proxyServer.Close()

	// Connect to proxy as a WebSocket client
	proxyWSURL := "ws" + strings.TrimPrefix(proxyServer.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(proxyWSURL, nil)
	require.NoError(t, err)
	defer client.Close()

	// Set read deadline
	client.SetReadDeadline(time.Now().Add(2 * time.Second))

	// Try to read a message
	var response map[string]any
	err = client.ReadJSON(&response)

	require.NoError(t, err)
}

func TestHandleTailWebSocket_NoBackends(t *testing.T) {
	logger := log.NewNopLogger()
	config := &cfg.Config{
		ServerGroups: []cfg.ServerGroup{},
	}

	// Create a mock WebSocket server
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		HandleTailWebSocket(context.Background(), w, r, config, logger)
	}))
	defer testServer.Close()

	// Connect as WebSocket client
	wsURL := "ws" + strings.TrimPrefix(testServer.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer client.Close()

	// With no backends, connection should establish but receive no messages
	client.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	var response map[string]any
	err = client.ReadJSON(&response)

	// Should timeout or get EOF since no backends send data
	require.Error(t, err)
}

func TestUpgrader_CheckOrigin(t *testing.T) {
	// Verify that the upgrader allows all origins
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Origin", "https://evil.example.com")

	result := upgrader.CheckOrigin(req)

	// Current implementation allows all origins (security issue)
	require.True(t, result, "upgrader should currently allow all origins (this is a known security issue)")
}

func TestHandleTailWebSocket_URLSchemeRewrite_HTTP(t *testing.T) {
	// The handler rewrites http:// → ws:// when dialing backends.
	// We verify this by pointing a backend config at an http:// URL; the
	// handler will try to dial ws://<same-host>, which will fail since there
	// is no WS listener there — but we can observe the behaviour via the
	// integration server (upgrade succeeds on the client side, backend fails
	// silently). Here we just assert the config URL starts with http://.
	logger := log.NewNopLogger()

	serverGroup := cfg.ServerGroup{
		Name: "http-backend",
		URL:  "http://127.0.0.1:1", // unreachable, but has http:// prefix
	}
	serverGroup.HTTPClientConfig.DialTimeout = 50 * time.Millisecond

	config := &cfg.Config{
		ServerGroups: []cfg.ServerGroup{serverGroup},
	}

	// Proxy server that uses the handler
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		HandleTailWebSocket(context.Background(), w, r, config, logger)
	}))
	defer proxyServer.Close()

	// Connect as a WS client — upgrade should succeed even if the backend fails
	wsURL := "ws" + strings.TrimPrefix(proxyServer.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer client.Close()

	// Backend connection will fail (port 1 unreachable), so no messages arrive
	client.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	var msg map[string]any
	err = client.ReadJSON(&msg)
	require.Error(t, err) // timeout or EOF expected
}

func TestHandleTailWebSocket_URLSchemeRewrite_HTTPS(t *testing.T) {
	logger := log.NewNopLogger()

	serverGroup := cfg.ServerGroup{
		Name: "https-backend",
		URL:  "https://127.0.0.1:1", // unreachable, but has https:// prefix
	}
	serverGroup.HTTPClientConfig.DialTimeout = 50 * time.Millisecond
	serverGroup.HTTPClientConfig.TLSConfig.InsecureSkipVerify = true

	config := &cfg.Config{
		ServerGroups: []cfg.ServerGroup{serverGroup},
	}

	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		HandleTailWebSocket(context.Background(), w, r, config, logger)
	}))
	defer proxyServer.Close()

	wsURL := "ws" + strings.TrimPrefix(proxyServer.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer client.Close()

	client.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	var msg map[string]any
	err = client.ReadJSON(&msg)
	require.Error(t, err)
}

func TestHandleTailWebSocket_InvalidJSONFromBackend(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	logger := log.NewNopLogger()

	// Backend sends raw non-JSON bytes, causing the JSON decode goroutine to exit.
	mockBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{CheckOrigin: func(_ *http.Request) bool { return true }}
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		// Send non-JSON binary data
		_ = conn.WriteMessage(websocket.TextMessage, []byte("not valid json !!!"))
		time.Sleep(100 * time.Millisecond)
	}))
	defer mockBackend.Close()

	wsURL := "ws" + strings.TrimPrefix(mockBackend.URL, "http")
	serverGroup := cfg.ServerGroup{Name: "bad-json-backend", URL: wsURL}
	serverGroup.HTTPClientConfig.DialTimeout = 5 * time.Second

	config := &cfg.Config{ServerGroups: []cfg.ServerGroup{serverGroup}}

	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		HandleTailWebSocket(context.Background(), w, r, config, logger)
	}))
	defer proxyServer.Close()

	wsProxyURL := "ws" + strings.TrimPrefix(proxyServer.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(wsProxyURL, nil)
	require.NoError(t, err)
	defer client.Close()

	// No valid JSON will be forwarded; the goroutine exits silently.
	client.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	var msg map[string]any
	err = client.ReadJSON(&msg)
	require.Error(t, err) // timeout or EOF expected
}

func TestHandleTailWebSocket_ContextCancellation(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	logger := log.NewNopLogger()

	// Create a mock backend that stays open
	mockBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{
			CheckOrigin: func(_ *http.Request) bool { return true },
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		// Keep connection open
		time.Sleep(5 * time.Second)
	}))
	defer mockBackend.Close()

	wsURL := "ws" + strings.TrimPrefix(mockBackend.URL, "http")

	serverGroup := cfg.ServerGroup{
		Name: "test-backend",
		URL:  wsURL,
	}
	serverGroup.HTTPClientConfig.DialTimeout = 5 * time.Second

	config := &cfg.Config{
		ServerGroups: []cfg.ServerGroup{serverGroup},
	}

	// Create cancellable context
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	req := httptest.NewRequest("GET", "/loki/api/v1/tail", nil)
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	// This should handle context cancellation gracefully
	HandleTailWebSocket(ctx, w, req, config, logger)
}

var metricReader = sdkmetric.NewManualReader()

// TestMain sets up the metrics once: doing it in a test would race with
// handlers that earlier tests left running.
func TestMain(m *testing.M) {
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader)))
	if err := metrics.Reinitialize(); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// startTail runs the tail handler in front of one backend and connects a
// client to it. The returned channel is closed when the handler returns, after
// which the logs can be read.
func startTail(t *testing.T, backend http.HandlerFunc) (*websocket.Conn, <-chan struct{}, *bytes.Buffer) {
	t.Helper()
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)

	logs := &bytes.Buffer{}
	logger := log.NewLogfmtLogger(log.NewSyncWriter(logs))
	done := make(chan struct{})
	config := &cfg.Config{ServerGroups: []cfg.ServerGroup{{Name: "disconnect-backend", URL: upstream.URL}}}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		HandleTailWebSocket(r.Context(), w, r, config, logger)
	}))
	t.Cleanup(proxy.Close)

	client, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
	require.NoError(t, err)
	resp.Body.Close()
	t.Cleanup(func() { client.Close() })
	return client, done, logs
}

func waitClosed(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		require.Fail(t, msg)
	}
}

func TestHandleTailWebSocket_ClientDisconnect(t *testing.T) {
	t.Run("while the backend is connecting", func(t *testing.T) {
		connecting, aborted := make(chan struct{}), make(chan struct{})
		client, done, logs := startTail(t, func(_ http.ResponseWriter, r *http.Request) {
			close(connecting)
			<-r.Context().Done() // never answers the handshake
			close(aborted)
		})
		waitClosed(t, connecting, "backend was not contacted")
		require.NoError(t, client.Close())
		waitClosed(t, aborted, "connection attempt was not aborted")
		waitClosed(t, done, "handler did not return")
		require.NotContains(t, logs.String(), "level=error")
	})

	t.Run("while the backend is idle", func(t *testing.T) {
		closeErr := make(chan error, 1)
		client, done, logs := startTail(t, func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.WriteJSON(map[string]any{"streams": []any{}})
			_, _, err = conn.ReadMessage()
			closeErr <- err
		})
		_, _, err := client.ReadMessage() // the tail is established
		require.NoError(t, err)
		require.NoError(t, client.Close())
		waitClosed(t, done, "handler did not return")
		require.NotContains(t, logs.String(), "level=error")
		require.True(t, websocket.IsCloseError(<-closeErr, websocket.CloseNormalClosure), "backend did not get a normal close")
	})

	t.Run("while lines are flowing", func(t *testing.T) {
		closed := make(chan struct{})
		client, done, logs := startTail(t, func(w http.ResponseWriter, r *http.Request) {
			defer close(closed)
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			for { // without pause, so the client leaves during a write
				if conn.WriteJSON(map[string]any{"streams": []any{}}) != nil {
					return
				}
			}
		})
		_, _, err := client.ReadMessage()
		require.NoError(t, err)
		require.NoError(t, client.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")))
		waitClosed(t, closed, "backend connection was not closed")
		waitClosed(t, done, "handler did not return")
		require.NotContains(t, logs.String(), "level=error")
	})

	var rm metricdata.ResourceMetrics
	require.NoError(t, metricReader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "lokxy_request_failures_total" {
				continue
			}
			// Handlers left over from other tests may still report their own backends.
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				backend, _ := dp.Attributes.Value("server_group")
				require.NotEqual(t, "disconnect-backend", backend.AsString(), "disconnect was counted as a backend failure")
			}
		}
	}
}

func TestHandleTailWebSocket_StalledClient(t *testing.T) {
	timeout := clientWriteTimeout
	clientWriteTimeout = 100 * time.Millisecond
	t.Cleanup(func() { clientWriteTimeout = timeout })

	// The client never reads, so the buffers between it and lokxy fill up.
	_, done, logs := startTail(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		line := map[string]string{"line": strings.Repeat("x", 1<<20)}
		for {
			if conn.WriteJSON(line) != nil {
				return
			}
		}
	})
	waitClosed(t, done, "handler did not return")
	require.Contains(t, logs.String(), "Error writing to client WebSocket")
}

func TestHandleTailWebSocket_RefusedHandshake(t *testing.T) {
	for name, tt := range map[string]struct {
		status int
		want   int64
	}{
		"refused-500": {http.StatusInternalServerError, 1},
		"refused-400": {http.StatusBadRequest, 0},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
			}))
			t.Cleanup(upstream.Close)
			config := &cfg.Config{ServerGroups: []cfg.ServerGroup{{Name: name, URL: upstream.URL}}}
			done := make(chan struct{})
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				HandleTailWebSocket(r.Context(), w, r, config, log.NewNopLogger())
			}))
			t.Cleanup(proxy.Close)

			client, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
			if err == nil {
				resp.Body.Close()
				t.Cleanup(func() { client.Close() })
			}
			waitClosed(t, done, "handler did not return")

			var rm metricdata.ResourceMetrics
			require.NoError(t, metricReader.Collect(context.Background(), &rm))
			var got int64
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					if m.Name != "lokxy_request_failures_total" {
						continue
					}
					for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
						if backend, _ := dp.Attributes.Value("server_group"); backend.AsString() == name {
							got += dp.Value
						}
					}
				}
			}
			require.Equal(t, tt.want, got)
		})
	}
}
