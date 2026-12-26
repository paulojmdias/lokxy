package proxyresponse

import (
	"fmt"
	"net/http"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/grafana/loki/v3/pkg/loghttp"
)

// BackendResponse wraps an HTTP response with metadata about the backend
type BackendResponse struct {
	Response    *http.Response
	BackendName string
	BackendURL  string
	// Query is the decoded response of a backend that answered in protobuf. The
	// body is then empty.
	Query *loghttp.QueryResponse
}

var _ error = (*BackendError)(nil)

// BackendError wraps an error with metadata about which backend caused it.
type BackendError struct {
	Err         error
	BackendName string
	BackendURL  string
	StatusCode  int
	Data        []byte
}

// Error implements error interface.
func (b *BackendError) Error() string {
	if b.Err == nil {
		return fmt.Sprintf("error in upstream %s", b.BackendName)
	}
	return b.Err.Error()
}

// Unwrap allows access to the original error, if any.
func (b *BackendError) Unwrap() error {
	return b.Err
}

// ForwardBackendError sends a simple error response: {backend}: {error}
func ForwardBackendError(w http.ResponseWriter, backendName string, statusCode int, bodyBytes []byte, logger log.Logger) {
	level.Error(logger).Log(
		"msg", "Forwarding backend error to client",
		"backend", backendName,
		"status", statusCode,
	)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Failed-Backend", backendName)
	w.WriteHeader(statusCode)

	errorMessage := fmt.Sprintf("%s: %s", backendName, string(bodyBytes))
	if _, err := w.Write([]byte(errorMessage)); err != nil {
		level.Error(logger).Log("msg", "Failed to write error response", "err", err)
	}
}

// ForwardConnectionError sends a connection error response: {backend}: {error}
// Uses 502 Bad Gateway to indicate the backend was unreachable
func ForwardConnectionError(w http.ResponseWriter, backendErr *BackendError, logger log.Logger) {
	level.Error(logger).Log(
		"msg", "Forwarding connection error to client",
		"backend", backendErr.BackendName,
		"err", backendErr.Err,
	)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Failed-Backend", backendErr.BackendName)
	w.WriteHeader(http.StatusBadGateway)

	errorMessage := fmt.Sprintf("%s: %s", backendErr.BackendName, backendErr.Err.Error())
	if _, err := w.Write([]byte(errorMessage)); err != nil {
		level.Error(logger).Log("msg", "Failed to write error response", "err", err)
	}
}
