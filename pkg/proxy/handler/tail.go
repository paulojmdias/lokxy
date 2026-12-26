package handler

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/gorilla/websocket"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"

	cfg "github.com/paulojmdias/lokxy/pkg/config"
	"github.com/paulojmdias/lokxy/pkg/o11y/metrics"
	traces "github.com/paulojmdias/lokxy/pkg/o11y/tracing"
)

// WebSocket upgrader to upgrade the HTTP connection to a WebSocket connection.
// Without a CheckOrigin it only accepts requests from the same host or without an
// Origin header, such as those from Grafana and LogCLI.
var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
}

// clientWriteTimeout is how long a tail client may take to accept a message
// before it is disconnected.
var clientWriteTimeout = 10 * time.Second

// createWebSocketDialer creates a WebSocket dialer with the appropriate TLS configuration
func createWebSocketDialer(instance cfg.ServerGroup, logger log.Logger) (*websocket.Dialer, error) {
	tlsConfig := &tls.Config{
		InsecureSkipVerify: instance.HTTPClientConfig.TLSConfig.InsecureSkipVerify,
	}

	// Load CA certificate if provided
	if instance.HTTPClientConfig.TLSConfig.CAFile != "" {
		caCert, err := os.ReadFile(instance.HTTPClientConfig.TLSConfig.CAFile)
		if err != nil {
			level.Error(logger).Log("msg", "Failed to load CA certificate", "file", instance.HTTPClientConfig.TLSConfig.CAFile, "err", err)
			return nil, err
		}
		caCertPool := x509.NewCertPool()
		caCertPool.AppendCertsFromPEM(caCert)
		tlsConfig.RootCAs = caCertPool
	}

	// Load client certificate for mutual TLS if provided
	if instance.HTTPClientConfig.TLSConfig.CertFile != "" && instance.HTTPClientConfig.TLSConfig.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(instance.HTTPClientConfig.TLSConfig.CertFile, instance.HTTPClientConfig.TLSConfig.KeyFile)
		if err != nil {
			level.Error(logger).Log("msg", "Failed to load client certificate and key", "certFile", instance.HTTPClientConfig.TLSConfig.CertFile, "keyFile", instance.HTTPClientConfig.TLSConfig.KeyFile, "err", err)
			return nil, err
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}

	dialer := &websocket.Dialer{
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: instance.HTTPClientConfig.DialTimeout,
		TLSClientConfig:  tlsConfig,
	}

	return dialer, nil
}

// Handle WebSocket connections for the Loki Tail API
func HandleTailWebSocket(ctx context.Context, w http.ResponseWriter, r *http.Request, config *cfg.Config, logger log.Logger) {
	ctx, span := traces.CreateSpan(ctx, "websocket_tail_handler")
	defer span.End()

	span.SetAttributes(
		attribute.Int("lokxy.server_groups", len(config.ServerGroups)),
	)

	// Upgrade the HTTP connection to a WebSocket connection
	clientConn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to upgrade connection")
		level.Error(logger).Log("msg", "Failed to upgrade connection", "origin", r.Header.Get("Origin"), "err", err)
		return
	}
	defer clientConn.Close()

	span.SetAttributes(attribute.Bool("websocket.upgraded", true))

	// Closes the backend connections once the client is gone.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Tail clients send no data, but only reading reveals that they disconnected.
	go func() {
		defer clientConn.Close() // unblocks a pending write
		defer cancel()
		for {
			if _, _, err := clientConn.NextReader(); err != nil {
				return
			}
		}
	}()

	// Create a WaitGroup to handle multiple WebSocket connections
	var wg sync.WaitGroup
	mergedResponses := make(chan map[string]any)

	var connectedBackend int
	var backendMutex sync.Mutex

	// Loop through each Loki instance and create WebSocket connections
	for _, instance := range config.ServerGroups {
		wg.Add(1)

		go func(instance cfg.ServerGroup) {
			defer wg.Done()

			upstreamCtx, backendSpan := traces.CreateSpan(ctx, "websocket_backend_connection")
			defer backendSpan.End()

			backendSpan.SetAttributes(
				attribute.String("upstream.name", instance.Name),
				attribute.String("upstream.base_url", instance.URL),
			)

			// Build the WebSocket target URL
			targetURL := instance.URL
			if after, ok := strings.CutPrefix(targetURL, "http://"); ok {
				targetURL = "ws://" + after
			} else if after, ok := strings.CutPrefix(targetURL, "https://"); ok {
				targetURL = "wss://" + after
			}

			targetURL += r.URL.Path
			if r.URL.RawQuery != "" {
				targetURL += "?" + r.URL.RawQuery
			}

			backendSpan.SetAttributes(attribute.String("upstream.target_url", targetURL))
			level.Info(logger).Log("msg", "Connecting to Loki WebSocket instance", "url", targetURL)

			// Create WebSocket dialer with TLS config
			dialer, err := createWebSocketDialer(instance, logger)
			if err != nil {
				backendSpan.RecordError(err)
				backendSpan.SetStatus(codes.Error, "Failed to create WebSocket dialer")
				metrics.RequestFailures.Add(upstreamCtx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/tail"),
					attribute.String("method", "GET"),
					attribute.String("server_group", instance.Name),
				))
				level.Error(logger).Log("msg", "Failed to create WebSocket dialer", "instance", instance.Name, "err", err)
				return
			}

			// Record the request
			metrics.RequestCount.Add(upstreamCtx, 1, metric.WithAttributes(
				attribute.String("path", "/loki/api/v1/tail"),
				attribute.String("method", "GET"),
				attribute.String("server_group", instance.Name),
			))

			// Create WebSocket connection to Loki instance
			headers := http.Header{}
			for key, value := range instance.Headers {
				headers.Set(key, value)
			}

			traces.InjectTraceToHTTPRequest(upstreamCtx, &http.Request{Header: headers})

			// The dialer ignores cancellation while it waits for the handshake
			// response, so close the connection under it.
			stopAbort := func() bool { return true }
			dialer.NetDialContext = func(dialCtx context.Context, network, addr string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(dialCtx, network, addr)
				if err == nil {
					stopAbort = context.AfterFunc(ctx, func() { conn.Close() })
				}
				return conn, err
			}
			backendConn, resp, err := dialer.DialContext(ctx, targetURL, headers)
			stopAbort()
			if err != nil {
				if ctx.Err() != nil {
					return // the client left while connecting
				}
				backendSpan.RecordError(err)
				backendSpan.SetStatus(codes.Error, "Failed to connect to Loki WebSocket")
				// Record error count
				metrics.RequestFailures.Add(upstreamCtx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/tail"),
					attribute.String("method", "GET"),
					attribute.String("server_group", instance.Name),
				))
				level.Error(logger).Log("msg", "Failed to connect to Loki WebSocket", "instance", instance.Name, "err", err)
				if resp != nil {
					backendSpan.SetAttributes(attribute.Int("upstream.handshake_status", resp.StatusCode))
					// Record error count
					metrics.RequestFailures.Add(upstreamCtx, 1, metric.WithAttributes(
						attribute.String("path", "/loki/api/v1/tail"),
						attribute.String("method", "GET"),
						attribute.String("server_group", instance.Name),
					))
					body, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					level.Error(logger).Log("msg", "Handshake response", "status", resp.StatusCode, "body", string(body))
				}
				return
			}
			closeBackend := func() {
				// Loki logs an error for tails that end without a close frame.
				_ = backendConn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
				backendConn.Close()
			}
			defer closeBackend()
			// Unblocks ReadMessage below when the client leaves.
			defer context.AfterFunc(ctx, closeBackend)()

			backendMutex.Lock()
			connectedBackend++
			backendMutex.Unlock()

			backendSpan.SetAttributes(
				attribute.Bool("upstream.connected", true),
				attribute.Int("upstream.handshake_status", 101),
			)

			messageCount := 0
			defer func() {
				backendSpan.SetAttributes(attribute.Int("upstream.messages_received", messageCount))
			}()

			// Listen for messages from Loki instance WebSocket
			for {
				_, message, err := backendConn.ReadMessage()
				if err != nil {
					if ctx.Err() != nil {
						return // closed because the client left
					}
					backendSpan.RecordError(err)
					backendSpan.SetStatus(codes.Error, "Error reading WebSocket message")
					metrics.RequestFailures.Add(upstreamCtx, 1, metric.WithAttributes(
						attribute.String("path", "/loki/api/v1/tail"),
						attribute.String("method", "GET"),
						attribute.String("server_group", instance.Name),
					))
					level.Error(logger).Log("msg", "Error reading WebSocket message", "instance", instance.Name, "err", err)
					return
				}

				messageCount++

				// Parse and forward the message to the merged response channel
				var result map[string]any
				if err := json.Unmarshal(message, &result); err != nil {
					backendSpan.RecordError(err)
					// Record error count
					metrics.RequestFailures.Add(upstreamCtx, 1, metric.WithAttributes(
						attribute.String("path", "/loki/api/v1/tail"),
						attribute.String("method", "GET"),
						attribute.String("server_group", instance.Name),
					))
					level.Error(logger).Log("msg", "Failed to decode WebSocket message", "instance", instance.Name, "err", err)
					return
				}

				select {
				case mergedResponses <- result:
				case <-ctx.Done():
					return
				}

				if messageCount%100 == 0 {
					backendSpan.SetAttributes(attribute.Int("upstream.messages_received", messageCount))
				}
			}
		}(instance)
	}

	_, forwardSpan := traces.CreateSpan(ctx, "websocket_client_forward")
	forwardedMessages := 0

	// Goroutine to forward merged responses to the client WebSocket
	forwardDone := make(chan struct{})
	go func() {
		defer close(forwardDone)
		defer forwardSpan.End()

		for response := range mergedResponses {
			_ = clientConn.SetWriteDeadline(time.Now().Add(clientWriteTimeout))
			if err := clientConn.WriteJSON(response); err != nil {
				// Any other error means the client left, which is normal.
				if errors.Is(err, os.ErrDeadlineExceeded) {
					forwardSpan.RecordError(err)
					forwardSpan.SetStatus(codes.Error, "Error writing to client WebSocket")
					level.Error(logger).Log("msg", "Error writing to client WebSocket", "err", err)
				}
				forwardSpan.SetAttributes(attribute.Int("client.messages_forwarded", forwardedMessages))
				cancel()
				return
			}
			forwardedMessages++

			// Update forwarded count periodically
			if forwardedMessages%100 == 0 {
				forwardSpan.SetAttributes(attribute.Int("client.messages_forwarded", forwardedMessages))
			}
		}

		forwardSpan.SetAttributes(
			attribute.Int("client.messages_forwarded", forwardedMessages),
			attribute.Bool("client.forwarding_complete", true),
		)
	}()

	// Wait for all goroutines to finish
	wg.Wait()
	close(mergedResponses)
	<-forwardDone // clientConn must stay open until the last message is written

	backendMutex.Lock()
	span.SetAttributes(
		attribute.Int("websocket.connected_upstreams", connectedBackend),
		attribute.Bool("websocket.completed", true),
	)
	backendMutex.Unlock()
}
