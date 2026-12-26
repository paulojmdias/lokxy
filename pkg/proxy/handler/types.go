package handler

import (
	"time"

	"github.com/grafana/loki/v3/pkg/loghttp"
)

// Custom type that wraps []loghttp.Stream and implements ResultValue
type StreamResult []loghttp.Stream

func (sr StreamResult) Type() loghttp.ResultType {
	return loghttp.ResultTypeStream
}

// lokiResponse is the JSON envelope of a merged response.
type lokiResponse struct {
	Data   any    `json:"data"`
	Status string `json:"status"`
}

type Entry struct {
	Timestamp time.Time `json:"ts"`
	Line      string    `json:"line"`
}

// LokiMetricStream represents a matrix or vector result for metrics queries
type LokiMetricStream struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value"`  // For vector results (single value per metric)
	Values [][]any           `json:"values"` // For matrix results (multiple values over time)
}

// LokiMatrixStream represents a single matrix stream in Loki (used for range queries)
type LokiMatrixStream struct {
	Metric map[string]string `json:"metric"`
	Values [][]any           `json:"values"` // Array of [timestamp, value] pairs
}
