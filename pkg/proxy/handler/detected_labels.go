package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sort"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"

	"github.com/paulojmdias/lokxy/pkg/o11y/metrics"
	traces "github.com/paulojmdias/lokxy/pkg/o11y/tracing"
	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

// DetectedLabel represents a single detected label entry from Loki
type DetectedLabel struct {
	Label       string `json:"label"`
	Cardinality int    `json:"cardinality"`
}

// LokiDetectedLabelsResponse represents the structure of the detected labels response from Loki
type LokiDetectedLabelsResponse struct {
	DetectedLabels []DetectedLabel `json:"detectedLabels"`
}

// HandleLokiDetectedLabels aggregates detected labels from multiple Loki instances
func HandleLokiDetectedLabels(ctx context.Context, w http.ResponseWriter, results <-chan *proxyresponse.BackendResponse, _ []string, logger *slog.Logger) {
	ctx, span := traces.CreateSpan(ctx, "handle_detected_labels")
	defer span.End()

	mergedLabels := make(map[string]int)

	for backendResp := range results {
		resp := backendResp.Response
		if resp == nil || resp.Body == nil {
			_, responseSpan := traces.CreateSpan(ctx, "detected_labels.nil_response")
			responseSpan.RecordError(io.ErrUnexpectedEOF)
			responseSpan.SetStatus(codes.Error, "nil upstream response/body")
			if metrics.RequestFailures != nil {
				metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/detected_labels"),
					attribute.String("method", "GET"),
					attribute.String("error_type", "nil_response"),
				))
			}
			responseSpan.End()

			logger.Error("Nil upstream response/body for detected labels")
			continue
		}

		bodyBytes, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			_, responseSpan := traces.CreateSpan(ctx, "detected_labels.read_body")
			responseSpan.RecordError(err)
			responseSpan.SetStatus(codes.Error, "Failed to read response body")
			if metrics.RequestFailures != nil {
				metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/detected_labels"),
					attribute.String("method", "GET"),
					attribute.String("error_type", "read_body_failed"),
				))
			}
			responseSpan.End()

			logger.Error("Failed to read response body", "err", err)
			continue
		}

		logger.Debug("Received body for detected labels", "body", string(bodyBytes))

		var lokiResponse LokiDetectedLabelsResponse
		if err := json.Unmarshal(bodyBytes, &lokiResponse); err != nil {
			_, responseSpan := traces.CreateSpan(ctx, "detected_labels.unmarshal")
			responseSpan.RecordError(err)
			responseSpan.SetStatus(codes.Error, "Failed to unmarshal detected labels response")
			if metrics.RequestFailures != nil {
				metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/detected_labels"),
					attribute.String("method", "GET"),
					attribute.String("error_type", "json_unmarshal_failed"),
				))
			}
			responseSpan.End()

			logger.Error("Failed to unmarshal detected labels response", "err", err)
			continue
		}

		// Merge the detected labels - sum cardinalities
		for _, labelData := range lokiResponse.DetectedLabels {
			mergedLabels[labelData.Label] += labelData.Cardinality
		}
	}

	// Convert merged data to response format
	finalDetectedLabels := make([]DetectedLabel, 0, len(mergedLabels))
	for label, cardinality := range mergedLabels {
		finalDetectedLabels = append(finalDetectedLabels, DetectedLabel{
			Label:       label,
			Cardinality: cardinality,
		})
	}

	// Sort labels for consistency
	sort.Slice(finalDetectedLabels, func(i, j int) bool {
		return finalDetectedLabels[i].Label < finalDetectedLabels[j].Label
	})

	// Prepare the final response in Loki format
	finalResponse := LokiDetectedLabelsResponse{
		DetectedLabels: finalDetectedLabels,
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(finalResponse); err != nil {
		_, encSpan := traces.CreateSpan(ctx, "detected_labels.encode_response")
		encSpan.RecordError(err)
		encSpan.SetStatus(codes.Error, "Failed to encode final detected labels response")
		encSpan.End()

		logger.Error("Failed to encode final detected labels response", "err", err)
	}
}
