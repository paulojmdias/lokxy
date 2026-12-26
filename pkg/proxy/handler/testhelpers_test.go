package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-kit/log"
	"github.com/grafana/loki/v3/pkg/loghttp"
	"github.com/stretchr/testify/require"

	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

// Values shared by the tests.
const (
	testBackend  = "test-backend"
	testBackend1 = "loki1"

	labelApp = "app"
	labelEnv = "env"
	labelJob = "job"
	appNginx = "nginx"

	keyStreams = "streams"
	parserJSON = "json"
)

// Helper to wrap http.Response in BackendResponse for tests
func wrapResponse(resp *http.Response) *proxyresponse.BackendResponse {
	return &proxyresponse.BackendResponse{
		Response:    resp,
		BackendName: testBackend,
		BackendURL:  "http://test-backend:3100",
	}
}

func TestStreamResultType(t *testing.T) {
	var sr StreamResult
	// ResultTypeStream is loghttp.ResultType("streams"); verify the method returns it.
	require.EqualValues(t, loghttp.ResultTypeStream, sr.Type())
}

func TestHandlersSetJSONContentType(t *testing.T) {
	for name, handle := range map[string]func(context.Context, http.ResponseWriter, <-chan *proxyresponse.BackendResponse, []string, log.Logger){
		"queries":      HandleLokiQueries,
		"labels":       HandleLokiLabels,
		"series":       HandleLokiSeries,
		"stats":        HandleLokiStats,
		"volume":       HandleLokiVolume,
		"volume_range": HandleLokiVolumeRange,
	} {
		t.Run(name, func(t *testing.T) {
			results := make(chan *proxyresponse.BackendResponse)
			close(results)
			w := httptest.NewRecorder()
			handle(t.Context(), w, results, nil, log.NewNopLogger())
			require.Equal(t, "application/json", w.Header().Get("Content-Type"))
		})
	}
}
