package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"

	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

func HandleLokiStats(_ context.Context, w http.ResponseWriter, results <-chan *proxyresponse.BackendResponse, _ []string, logger *slog.Logger) {
	var totalStreams, totalChunks, totalBytes, totalEntries int

	for backendResp := range results {
		resp := backendResp.Response
		// Read the entire body
		bodyBytes, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			logger.Error("Failed to read response body", "err", err)
			continue
		}

		// Parse the stats response
		var statsResponse struct {
			Streams int `json:"streams"`
			Chunks  int `json:"chunks"`
			Bytes   int `json:"bytes"`
			Entries int `json:"entries"`
		}
		if err := json.Unmarshal(bodyBytes, &statsResponse); err != nil {
			logger.Error("Failed to unmarshal stats response", "err", err)
			continue
		}

		// Sum stats from each endpoint
		totalStreams += statsResponse.Streams
		totalChunks += statsResponse.Chunks
		totalBytes += statsResponse.Bytes
		totalEntries += statsResponse.Entries
	}

	// Prepare final merged stats response
	finalStatsResponse := map[string]any{
		"streams": totalStreams,
		"chunks":  totalChunks,
		"bytes":   totalBytes,
		"entries": totalEntries,
	}

	// Send the merged stats response back to the client
	if err := json.NewEncoder(w).Encode(finalStatsResponse); err != nil {
		logger.Error("Failed to encode final response", "err", err)
	}
}
