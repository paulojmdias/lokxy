package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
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

// ===================== Common output types =====================

// DetectedFieldOut is the unified output for /detected_fields
type DetectedFieldOut struct {
	Label       string   `json:"label"`
	Type        string   `json:"type,omitempty"`
	Cardinality int      `json:"cardinality"`
	Parsers     []string `json:"parsers,omitempty"`
	JSONPath    []string `json:"jsonPath,omitempty"`
}

// LokiDetectedFieldsOut mirrors Loki's modern response (fields + optional limit).
type LokiDetectedFieldsOut struct {
	Fields []DetectedFieldOut `json:"fields"`
	Limit  *int               `json:"limit,omitempty"`
}

// LokiDetectedFieldValuesResponse represents the detected_field/{name}/values
// response. Field is added by lokxy; Loki returns only the values and the limit.
type LokiDetectedFieldValuesResponse struct {
	Field  string   `json:"field"`
	Values []string `json:"values"`
	Limit  *int     `json:"limit,omitempty"`
}

// ===================== Input variants we accept =====================

// Variant A (your cluster shows this)
type detectedFieldsInA struct {
	Fields []struct {
		Label       string   `json:"label"`
		Type        string   `json:"type"`
		Cardinality int      `json:"cardinality"`
		Parsers     []string `json:"parsers"`
		JSONPath    []string `json:"jsonPath"`
	} `json:"fields"`
	Limit *int `json:"limit,omitempty"`
}

// Variant B (alternative/older shape)
type detectedFieldsInB struct {
	DetectedFields []struct {
		// Some builds say "field", others might say "label"
		Field       string `json:"field"`
		Label       string `json:"label"`
		Cardinality int    `json:"cardinality"`
	} `json:"detectedFields"`
}

// fieldAgg accumulates cardinality, first non-empty type and JSON path, and a set of parsers.
type fieldAgg struct {
	cardinality int
	typ         string
	pset        map[string]struct{}
	jsonPath    []string
}

func addDetectedField(merged map[string]*fieldAgg, label, typ string, cardinality int, parsers, jsonPath []string) {
	if label == "" {
		return
	}
	m, ok := merged[label]
	if !ok {
		m = &fieldAgg{pset: make(map[string]struct{})}
		merged[label] = m
	}
	m.cardinality += cardinality
	if m.typ == "" && typ != "" {
		m.typ = typ
	}
	if len(m.jsonPath) == 0 {
		m.jsonPath = jsonPath
	}
	for _, p := range parsers {
		if p == "" {
			continue
		}
		m.pset[p] = struct{}{}
	}
}

// HandleLokiDetectedFields aggregates detected fields from multiple Loki instances.
// Accepts both "fields" and "detectedFields" input envelopes and emits the "fields" envelope.
func HandleLokiDetectedFields(ctx context.Context, w http.ResponseWriter, results <-chan *proxyresponse.BackendResponse, _ []string, logger log.Logger) {
	ctx, span := traces.CreateSpan(ctx, "handle_detected_fields")
	defer span.End()

	// merged[label] => accumulator
	merged := make(map[string]*fieldAgg)
	var limit *int // keep the first non-nil limit we see

	for backendResp := range results {
		resp := backendResp.Response
		if resp == nil || resp.Body == nil {
			_, errSpan := traces.CreateSpan(ctx, "detected_fields.nil_response")
			errSpan.RecordError(io.ErrUnexpectedEOF)
			errSpan.SetStatus(codes.Error, "nil upstream response/body")
			if metrics.RequestFailures != nil {
				metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/detected_fields"),
					attribute.String("method", "GET"),
					attribute.String("error_type", "nil_response"),
				))
			}
			errSpan.End()
			level.Warn(logger).Log("msg", "nil response/body for detected_fields")
			continue
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			_, errSpan := traces.CreateSpan(ctx, "detected_fields.read_body")
			errSpan.RecordError(err)
			errSpan.SetStatus(codes.Error, "failed to read response body")
			if metrics.RequestFailures != nil {
				metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/detected_fields"),
					attribute.String("method", "GET"),
					attribute.String("error_type", "read_body_failed"),
				))
			}
			errSpan.End()
			level.Error(logger).Log("msg", "failed to read detected_fields body", "err", err)
			continue
		}
		level.Debug(logger).Log("msg", "received detected_fields body", "body", string(body))

		// Try variant A first
		var a detectedFieldsInA
		if json.Unmarshal(body, &a) == nil && (a.Fields != nil || a.Limit != nil) {
			for _, f := range a.Fields {
				addDetectedField(merged, f.Label, f.Type, f.Cardinality, f.Parsers, f.JSONPath)
			}
			// keep first non-nil limit
			if limit == nil && a.Limit != nil {
				limit = a.Limit
			}
			continue
		}

		// Try variant B
		var b detectedFieldsInB
		if json.Unmarshal(body, &b) == nil && b.DetectedFields != nil {
			for _, f := range b.DetectedFields {
				label := f.Label
				if label == "" {
					label = f.Field
				}
				addDetectedField(merged, label, "", f.Cardinality, nil, nil)
			}
			continue
		}

		// If neither shape matched, ignore this backend (already debug-logged above)
	}

	// Build output
	out := make([]DetectedFieldOut, 0, len(merged))
	for label, a := range merged {
		parsers := make([]string, 0, len(a.pset))
		for p := range a.pset {
			parsers = append(parsers, p)
		}
		sort.Strings(parsers)
		out = append(out, DetectedFieldOut{
			Label:       label,
			Type:        a.typ,
			Cardinality: a.cardinality,
			Parsers:     parsers,
			JSONPath:    a.jsonPath,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })

	resp := LokiDetectedFieldsOut{Fields: applyLimit(out, limit), Limit: limit}
	w.Header().Set("Content-Type", "application/json")

	_, encSpan := traces.CreateSpan(ctx, "detected_fields.encode_response")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		encSpan.RecordError(err)
		encSpan.SetStatus(codes.Error, "failed to encode detected_fields response")
		level.Error(logger).Log("msg", "failed to encode detected_fields response", "err", err)
	}
	encSpan.End()
}

// applyLimit cuts a merged list to the limit, which each backend applied only to its own results.
func applyLimit[T any](items []T, limit *int) []T {
	if limit != nil && *limit >= 0 && len(items) > *limit {
		return items[:*limit]
	}
	return items
}

// HandleLokiDetectedFieldValues merges the distinct values of a given detected field.
func HandleLokiDetectedFieldValues(ctx context.Context, w http.ResponseWriter, results <-chan *proxyresponse.BackendResponse, fieldName string, logger log.Logger) {
	ctx, span := traces.CreateSpan(ctx, "handle_detected_field_values")
	defer span.End()

	merged := make(map[string]struct{})
	var limit *int // keep the first non-nil limit we see

	for backendResp := range results {
		resp := backendResp.Response
		if resp == nil || resp.Body == nil {
			_, errSpan := traces.CreateSpan(ctx, "detected_field_values.nil_response")
			errSpan.RecordError(io.ErrUnexpectedEOF)
			errSpan.SetStatus(codes.Error, "nil upstream response/body")
			if metrics.RequestFailures != nil {
				metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/detected_field/{name}/values"),
					attribute.String("method", "GET"),
					attribute.String("error_type", "nil_response"),
				))
			}
			errSpan.End()
			level.Warn(logger).Log("msg", "nil response/body for detected_field values")
			continue
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			_, errSpan := traces.CreateSpan(ctx, "detected_field_values.read_body")
			errSpan.RecordError(err)
			errSpan.SetStatus(codes.Error, "failed to read response body")
			if metrics.RequestFailures != nil {
				metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/detected_field/{name}/values"),
					attribute.String("method", "GET"),
					attribute.String("error_type", "read_body_failed"),
				))
			}
			errSpan.End()
			level.Error(logger).Log("msg", "failed to read detected_field values body", "err", err)
			continue
		}
		level.Debug(logger).Log("msg", "received detected_field values body", "body", string(body))

		var in LokiDetectedFieldValuesResponse
		if err := json.Unmarshal(body, &in); err != nil {
			_, errSpan := traces.CreateSpan(ctx, "detected_field_values.unmarshal")
			errSpan.RecordError(err)
			errSpan.SetStatus(codes.Error, "failed to unmarshal detected_field values")
			if metrics.RequestFailures != nil {
				metrics.RequestFailures.Add(ctx, 1, metric.WithAttributes(
					attribute.String("path", "/loki/api/v1/detected_field/{name}/values"),
					attribute.String("method", "GET"),
					attribute.String("error_type", "json_unmarshal_failed"),
				))
			}
			errSpan.End()
			level.Error(logger).Log("msg", "failed to unmarshal detected_field values", "err", err)
			continue
		}

		for _, v := range in.Values {
			merged[v] = struct{}{}
		}
		if limit == nil {
			limit = in.Limit
		}
	}

	values := make([]string, 0, len(merged))
	for v := range merged {
		values = append(values, v)
	}
	sort.Strings(values)

	// Use the field name from the URL/router (fieldName) for the output
	resp := LokiDetectedFieldValuesResponse{Field: fieldName, Values: applyLimit(values, limit), Limit: limit}
	w.Header().Set("Content-Type", "application/json")

	_, encSpan := traces.CreateSpan(ctx, "detected_field_values.encode_response")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		encSpan.RecordError(err)
		encSpan.SetStatus(codes.Error, "failed to encode detected_field values response")
		level.Error(logger).Log("msg", "failed to encode detected_field values response", "err", err)
	}
	encSpan.End()
}
