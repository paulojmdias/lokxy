package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

func TestHandleLokiDetectedLabels(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	tests := []struct {
		name           string
		responses      []string
		expectedLabels int
	}{
		{
			name: "single response",
			responses: []string{`{
				"detectedLabels": [
					{ "label": "job", "cardinality": 2 },
					{ "label": "instance", "cardinality": 1 }
				]
			}`},
			expectedLabels: 2,
		},
		{
			name: "multiple responses with overlapping labels",
			responses: []string{
				`{
					"detectedLabels": [
						{ "label": "job", "cardinality": 2 },
						{ "label": "instance", "cardinality": 1 }
					]
				}`,
				`{
					"detectedLabels": [
						{ "label": "job", "cardinality": 3 },
						{ "label": "service", "cardinality": 1 }
					]
				}`,
			},
			expectedLabels: 3,
		},
		{
			name:           "empty response",
			responses:      []string{`{ "detectedLabels": [] }`},
			expectedLabels: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results := make(chan *proxyresponse.BackendResponse, len(tt.responses))
			for _, body := range tt.responses {
				rec := httptest.NewRecorder()
				rec.WriteString(body)
				results <- wrapResponse(rec.Result())
			}
			close(results)

			w := httptest.NewRecorder()
			HandleLokiDetectedLabels(t.Context(), w, results, nil, logger)

			var resp LokiDetectedLabelsResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

			require.Len(t, resp.DetectedLabels, tt.expectedLabels)

			// ensure sorting order
			for i := 1; i < len(resp.DetectedLabels); i++ {
				require.LessOrEqualf(t,
					resp.DetectedLabels[i-1].Label,
					resp.DetectedLabels[i].Label,
					"Labels not sorted: %s > %s",
					resp.DetectedLabels[i-1].Label,
					resp.DetectedLabels[i].Label)
			}
		})
	}
}

func TestHandleLokiDetectedLabelsWithMerging(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	responses := []string{
		`{ "detectedLabels": [ { "label": "job", "cardinality": 2 } ] }`,
		`{ "detectedLabels": [ { "label": "job", "cardinality": 3 } ] }`,
	}

	results := make(chan *proxyresponse.BackendResponse, len(responses))
	for _, body := range responses {
		rec := httptest.NewRecorder()
		rec.WriteString(body)
		results <- wrapResponse(rec.Result())
	}
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedLabels(t.Context(), w, results, nil, logger)

	var resp LokiDetectedLabelsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	require.Len(t, resp.DetectedLabels, 1)
	label := resp.DetectedLabels[0]
	require.Equal(t, "job", label.Label)
	require.Equal(t, 5, label.Cardinality)
}

func TestHandleLokiDetectedLabelsWithInvalidJSON(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	results := make(chan *proxyresponse.BackendResponse, 1)
	rec := httptest.NewRecorder()
	rec.WriteString("invalid json")
	results <- wrapResponse(rec.Result())
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedLabels(t.Context(), w, results, nil, logger)

	var resp LokiDetectedLabelsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	require.Empty(t, resp.DetectedLabels)
}

func TestHandleLokiDetectedLabelsResponseReaderError(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	results := make(chan *proxyresponse.BackendResponse, 1)
	resp := &http.Response{
		StatusCode: 200,
		Body:       &failingDetectedLabelsReader{},
	}
	results <- wrapResponse(resp)
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedLabels(t.Context(), w, results, nil, logger)

	var out LokiDetectedLabelsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))

	require.Empty(t, out.DetectedLabels)
}

func TestHandleLokiDetectedLabels_NilResponse(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	results := make(chan *proxyresponse.BackendResponse, 1)
	results <- &proxyresponse.BackendResponse{Response: nil, BackendName: "loki1"}
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedLabels(t.Context(), w, results, nil, logger)

	var out LokiDetectedLabelsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Empty(t, out.DetectedLabels)
}

// failingDetectedLabelsReader always fails on Read
type failingDetectedLabelsReader struct{}

func (f *failingDetectedLabelsReader) Read([]byte) (int, error) {
	return 0, errors.New("read error")
}

func (f *failingDetectedLabelsReader) Close() error {
	return nil
}
