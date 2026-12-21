package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-kit/log"
	"github.com/stretchr/testify/require"

	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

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
