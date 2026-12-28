package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sort"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"

	"github.com/paulojmdias/lokxy/pkg/o11y/metrics"
	traces "github.com/paulojmdias/lokxy/pkg/o11y/tracing"
	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

// LokiPatternEntry represents a single pattern block from Loki.
type LokiPatternEntry struct {
	Pattern string    `json:"pattern"`
	Level   string    `json:"level,omitempty"` // set by Loki 3.6 and later
	Samples [][]int64 `json:"samples"`         // [[timestamp, count], ...]
}

// LokiPatternsResponse mirrors Loki's response for /loki/api/v1/patterns.
type LokiPatternsResponse struct {
	Status string             `json:"status,omitempty"`
	Data   []LokiPatternEntry `json:"data"`
}

// HandleLokiPatterns aggregates /patterns responses from multiple Loki instances.
func HandleLokiPatterns(ctx context.Context, w http.ResponseWriter, results <-chan *proxyresponse.BackendResponse, _ []string, logger log.Logger) {
	ctx, span := traces.CreateSpan(ctx, "handle_patterns")
	defer span.End()

	// Loki returns the same pattern once per level.
	type patternKey struct{ pattern, level string }
	// merged[key][timestamp] = count
	merged := make(map[patternKey]map[int64]int64)

	for backendResp := range results {
		resp := backendResp.Response
		if resp == nil || resp.Body == nil {
			_, errSpan := traces.CreateSpan(ctx, "patterns.nil_response")
			errSpan.RecordError(io.ErrUnexpectedEOF)
			errSpan.SetStatus(codes.Error, "nil upstream response/body")
			errSpan.End()

			if metrics.RequestFailures != nil {
				metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/patterns"),
					attribute.String("method", "GET"),
					attribute.String("error_type", "nil_response"),
				))
			}

			level.Warn(logger).Log("msg", "nil response or body received for patterns")
			continue
		}

		func() {
			defer resp.Body.Close()

			body, err := io.ReadAll(resp.Body)
			if err != nil {
				_, errSpan := traces.CreateSpan(ctx, "patterns.read_body")
				errSpan.RecordError(err)
				errSpan.SetStatus(codes.Error, "failed to read response body")
				errSpan.End()

				if metrics.RequestFailures != nil {
					metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
						attribute.String("path", "/loki/api/v1/patterns"),
						attribute.String("method", "GET"),
						attribute.String("error_type", "read_body_failed"),
					))
				}

				level.Error(logger).Log("msg", "failed to read patterns response body", "err", err)
				return
			}

			level.Debug(logger).Log("msg", "received body for patterns", "body", string(body))

			var patternsResp LokiPatternsResponse
			if err := json.Unmarshal(body, &patternsResp); err != nil {
				_, errSpan := traces.CreateSpan(ctx, "patterns.unmarshal")
				errSpan.RecordError(err)
				errSpan.SetStatus(codes.Error, "failed to unmarshal patterns response")
				errSpan.End()

				if metrics.RequestFailures != nil {
					metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
						attribute.String("path", "/loki/api/v1/patterns"),
						attribute.String("method", "GET"),
						attribute.String("error_type", "json_unmarshal_failed"),
					))
				}

				level.Error(logger).Log("msg", "failed to unmarshal patterns response", "err", err)
				return
			}

			for _, entry := range patternsResp.Data {
				key := patternKey{entry.Pattern, entry.Level}
				if _, ok := merged[key]; !ok {
					merged[key] = make(map[int64]int64)
				}
				for _, pair := range entry.Samples {
					// Defensive parsing: accept [ts,count] of len>=2, ignore bad shapes.
					if len(pair) < 2 {
						continue
					}
					ts := pair[0]
					cnt := pair[1]
					merged[key][ts] += cnt
				}
			}
		}()
	}

	// Rebuild final response: sort timestamps within each pattern; sort patterns, then levels.
	out := make([]LokiPatternEntry, 0, len(merged))
	for key, tsMap := range merged {
		// Collect and sort timestamps.
		timestamps := make([]int64, 0, len(tsMap))
		for ts := range tsMap {
			timestamps = append(timestamps, ts)
		}
		slices.Sort(timestamps)

		samples := make([][]int64, 0, len(timestamps))
		for _, ts := range timestamps {
			samples = append(samples, []int64{ts, tsMap[ts]})
		}

		out = append(out, LokiPatternEntry{
			Pattern: key.pattern,
			Level:   key.level,
			Samples: samples,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Pattern != out[j].Pattern {
			return out[i].Pattern < out[j].Pattern
		}
		return out[i].Level < out[j].Level
	})

	final := LokiPatternsResponse{
		Status: statusSuccess,
		Data:   out,
	}

	w.Header().Set("Content-Type", "application/json")

	// Encode span so serialization errors are visible
	_, encSpan := traces.CreateSpan(ctx, "patterns.encode_response")
	if err := json.NewEncoder(w).Encode(final); err != nil {
		encSpan.RecordError(err)
		encSpan.SetStatus(codes.Error, "failed to encode final patterns response")
		level.Error(logger).Log("msg", "failed to encode final patterns response", "err", err)
	}
	encSpan.End()
}
