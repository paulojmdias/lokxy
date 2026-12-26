package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/grafana/loki/v3/pkg/loghttp"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/logqlmodel/stats"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"
)

// encodeWithMaps is the reference: the same response from encoding/json.
func encodeWithMaps(t *testing.T, r queryResponse) string {
	t.Helper()
	result := []any{}
	switch r.resultType {
	case loghttp.ResultTypeStream:
		_, categorized := r.encodingFlags["categorize-labels"]
		for _, stream := range r.streams {
			values := [][]any{}
			for _, entry := range stream.Entries {
				value := []any{strconv.FormatInt(entry.Timestamp.UnixNano(), 10), entry.Line}
				metadata := map[string]any{}
				if entry.StructuredMetadata.Len() > 0 {
					metadata["structuredMetadata"] = entry.StructuredMetadata
				}
				if entry.Parsed.Len() > 0 {
					metadata["parsed"] = entry.Parsed
				}
				if categorized || len(metadata) > 0 {
					value = append(value, metadata)
				}
				values = append(values, value)
			}
			result = append(result, map[string]any{"stream": stream.Labels, "values": values})
		}
	case loghttp.ResultTypeMatrix:
		for _, series := range r.matrix {
			values := [][]any{}
			for _, v := range series.Values {
				values = append(values, []any{v.Timestamp, v.Value})
			}
			result = append(result, map[string]any{"metric": series.Metric, "values": values})
		}
	case loghttp.ResultTypeVector:
		for _, s := range r.vector {
			result = append(result, map[string]any{"metric": s.Metric, "value": []any{s.Timestamp, s.Value}})
		}
	}
	data := map[string]any{"resultType": r.resultType, "result": result, "stats": r.stats}
	if len(r.encodingFlags) > 0 {
		data["encodingFlags"] = slices.Sorted(maps.Keys(r.encodingFlags))
	}
	response := map[string]any{"status": "success", "data": data}
	if len(r.warnings) > 0 {
		response["warnings"] = r.warnings
	}
	var buf bytes.Buffer
	require.NoError(t, json.NewEncoder(&buf).Encode(response))
	return buf.String()
}

func TestWriteQueryResponse_SameAsEncodingJSON(t *testing.T) {
	const odd = "bad \ufffd \xff q\"\\\n\t\b\f\r\x01\x7f <é&> \u2028 \U0001F600"
	full := queryResponse{
		streams: []loghttp.Stream{
			{
				Labels: map[string]string{"b": odd, "a": "", odd: "x"},
				Entries: []loghttp.Entry{
					{Timestamp: time.Unix(1, 5), Line: odd},
					{Timestamp: time.Unix(-1, 0), StructuredMetadata: logproto.FromLabelAdaptersToLabels([]logproto.LabelAdapter{{Name: "k", Value: odd}}), Parsed: logproto.FromLabelAdaptersToLabels([]logproto.LabelAdapter{{Name: "a", Value: "2"}, {Name: "z", Value: "1"}})},
					{Line: "metadata", StructuredMetadata: logproto.FromLabelAdaptersToLabels([]logproto.LabelAdapter{{Name: "k", Value: "v"}})},
					{Line: "parsed", Parsed: logproto.FromLabelAdaptersToLabels([]logproto.LabelAdapter{{Name: "k", Value: "v"}})},
				},
			},
			{Labels: map[string]string{}},
			{},
			{Entries: slices.Repeat([]loghttp.Entry{{Line: strings.Repeat("x", 1000)}}, 100)}, // more than one piece
		},
		matrix: loghttp.Matrix{
			{Metric: model.Metric{"b": odd, "a": ""}, Values: []model.SamplePair{
				{Timestamp: 1500, Value: 0.1},
				{Timestamp: 2000, Value: model.SampleValue(math.NaN())},
				{Timestamp: -1, Value: model.SampleValue(math.Inf(1))},
				{Timestamp: -1500, Value: model.SampleValue(math.Inf(-1))},
				{Timestamp: 1700000000001, Value: 1e30},
				{Timestamp: 0, Value: -1e-9},
			}},
			{Metric: model.Metric{}},
			{},
			{Values: slices.Repeat([]model.SamplePair{{Timestamp: 1700000000001, Value: 1.5}}, 5000)}, // more than one piece
		},
		vector:   loghttp.Vector{{Metric: model.Metric{"a": "x"}, Timestamp: 1001, Value: -0.5}, {}},
		stats:    stats.Result{Summary: stats.Summary{ExecTime: 0.123456789, TotalBytesProcessed: 42}},
		warnings: []string{odd, "second"},
	}

	for _, resultType := range []loghttp.ResultType{loghttp.ResultTypeStream, loghttp.ResultTypeMatrix, loghttp.ResultTypeVector, loghttp.ResultTypeScalar, ""} {
		for name, flags := range map[string]map[string]struct{}{"plain": nil, "flags": {"other": {}, "categorize-labels": {}}} {
			for content, r := range map[string]queryResponse{"full": full, "empty": {}} {
				t.Run(string(resultType)+"/"+name+"/"+content, func(t *testing.T) {
					r.resultType, r.encodingFlags = resultType, flags
					var buf bytes.Buffer
					require.NoError(t, writeQueryResponse(&buf, r))
					// Not JSONEq: the bytes must match too. The type is shown instead of a huge diff.
					require.True(t, encodeWithMaps(t, r) == buf.String(), "output differs from encoding/json") //nolint:testifylint
				})
			}
		}
	}
}

func FuzzAppendJSONString(f *testing.F) {
	for c := range 256 {
		f.Add("a" + string([]byte{byte(c)}) + "b")
	}
	for _, s := range []string{"", "\ufffd", "\u2028\u2029", "\U0001F600", "\xed\xa0\x80", "é\n\"", "\n\"é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		want, err := json.Marshal(s)
		require.NoError(t, err)
		require.Equal(t, "x"+string(want), string(appendJSONString([]byte("x"), s)))
	})
}

// goneClient fails every write, like a client that closed its connection.
type goneClient struct {
	http.ResponseWriter
	writes int
}

func (g *goneClient) Write([]byte) (int, error) {
	g.writes++
	return 0, errors.New("client gone")
}

func TestHandleLokiQueries_ClientGone(t *testing.T) {
	var logs bytes.Buffer
	client := &goneClient{ResponseWriter: httptest.NewRecorder()}
	HandleLokiQueries(t.Context(), client, makeResults(1, largeStreamsBody(1000)), nil, log.NewLogfmtLogger(&logs))
	require.Equal(t, 1, client.writes, "kept writing after an error")
	require.Equal(t, 1, strings.Count(logs.String(), "client gone"))
}

func TestWriteQueryResponse_StatsErrorWritesNothing(t *testing.T) {
	var buf bytes.Buffer
	r := queryResponse{stats: stats.Result{Summary: stats.Summary{ExecTime: math.NaN()}}}
	require.Error(t, writeQueryResponse(&buf, r))
	require.Zero(t, buf.Len())
}
