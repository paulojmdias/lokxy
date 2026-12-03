package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"

	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

func HandleLokiSeries(_ context.Context, w http.ResponseWriter, results <-chan *proxyresponse.BackendResponse, _ []string, logger *slog.Logger) {
	var mergedSeries []map[string]string // Assuming series is a map of labels

	for backendResp := range results {
		resp := backendResp.Response
		// Read the entire body
		bodyBytes, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			logger.Error("Failed to read response body", "err", err)
			continue
		}

		// Decode the response body into the expected series format
		var queryResult struct {
			Data   []map[string]string `json:"data"`
			Status string              `json:"status"`
		}
		if err := json.Unmarshal(bodyBytes, &queryResult); err != nil {
			logger.Error("Failed to unmarshal Loki series response", "err", err)
			continue
		}

		// Append the series from this response to the mergedSeries
		mergedSeries = append(mergedSeries, queryResult.Data...)
	}

	// Log the merged series for debugging purposes
	logger.Debug("Merged series", "series", mergedSeries)

	// Prepare final response
	finalResponse := map[string]any{
		"status": "success",
		"data":   mergedSeries,
	}

	// Log the answer series for debugging purposes
	logger.Debug("Grafana Answer", "series", finalResponse)

	if err := json.NewEncoder(w).Encode(finalResponse); err != nil {
		logger.Error("Failed to encode final response", "err", err)
	}
}
