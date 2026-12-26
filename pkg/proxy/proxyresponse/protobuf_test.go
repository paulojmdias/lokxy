package proxyresponse

import (
	"math"
	"testing"

	"github.com/grafana/loki/v3/pkg/loghttp"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/logqlmodel/stats"
	"github.com/grafana/loki/v3/pkg/querier/queryrange/queryrangebase"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
)

// encode builds a response like Loki does. The number of the outer field is 5
// in Loki 3, and 4 in Loki 2.9.
func encode(tb testing.TB, outer protowire.Number, resultType string, series ...queryrangebase.SampleStream) []byte {
	tb.Helper()
	response, err := (&queryrangebase.PrometheusResponse{
		Status:   "success",
		Data:     queryrangebase.PrometheusData{ResultType: resultType, Result: series},
		Warnings: []string{"careful"},
	}).Marshal()
	require.NoError(tb, err)
	statistics, err := (&stats.Result{Summary: stats.Summary{TotalLinesProcessed: 7}}).Marshal()
	require.NoError(tb, err)

	inner := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), response)
	inner = protowire.AppendBytes(protowire.AppendTag(inner, 2, protowire.BytesType), statistics)
	return protowire.AppendBytes(protowire.AppendTag(nil, outer, protowire.BytesType), inner)
}

func series(app string, samples ...logproto.LegacySample) queryrangebase.SampleStream {
	return queryrangebase.SampleStream{Labels: []logproto.LabelAdapter{{Name: "app", Value: app}, {Name: "empty"}}, Samples: samples}
}

func TestDecodeProtobuf(t *testing.T) {
	metric := model.Metric{"app": "a", "empty": ""}

	t.Run("matrix", func(t *testing.T) {
		response, err := DecodeProtobuf(encode(t, 5, "matrix",
			series("a", logproto.LegacySample{Value: 1.5, TimestampMs: 1000}, logproto.LegacySample{TimestampMs: 2000}, logproto.LegacySample{Value: math.Inf(-1), TimestampMs: -3000}),
			series("b")))
		require.NoError(t, err)
		assert.Equal(t, "success", response.Status)
		assert.Equal(t, []string{"careful"}, response.Warnings)
		assert.Equal(t, int64(7), response.Data.Statistics.Summary.TotalLinesProcessed)
		assert.Equal(t, loghttp.ResultType(loghttp.ResultTypeMatrix), response.Data.ResultType)
		assert.Equal(t, loghttp.Matrix{
			{Metric: metric, Values: []model.SamplePair{{Timestamp: 1000, Value: 1.5}, {Timestamp: 2000}, {Timestamp: -3000, Value: model.SampleValue(math.Inf(-1))}}},
			{Metric: model.Metric{"app": "b", "empty": ""}, Values: []model.SamplePair{}},
		}, response.Data.Result)
	})

	t.Run("vector", func(t *testing.T) {
		response, err := DecodeProtobuf(encode(t, 5, "vector", series("a", logproto.LegacySample{Value: math.NaN(), TimestampMs: 1000})))
		require.NoError(t, err)
		vector, ok := response.Data.Result.(loghttp.Vector)
		require.True(t, ok)
		require.Len(t, vector, 1)
		assert.Equal(t, metric, vector[0].Metric)
		assert.Equal(t, model.Time(1000), vector[0].Timestamp)
		assert.True(t, math.IsNaN(float64(vector[0].Value)))
	})

	t.Run("scalar", func(t *testing.T) {
		response, err := DecodeProtobuf(encode(t, 5, "scalar", queryrangebase.SampleStream{Samples: []logproto.LegacySample{{Value: 2, TimestampMs: 1000}}}))
		require.NoError(t, err)
		assert.Equal(t, loghttp.Scalar{Value: 2, Timestamp: 1000}, response.Data.Result)
	})

	for _, resultType := range []string{"matrix", "vector"} {
		t.Run("empty "+resultType, func(t *testing.T) {
			response, err := DecodeProtobuf(encode(t, 5, resultType))
			require.NoError(t, err)
			assert.Empty(t, response.Data.Result)
		})
	}
}

func TestDecodeProtobuf_Error(t *testing.T) {
	sample := series("a", logproto.LegacySample{Value: 1, TimestampMs: 1000})
	valid := encode(t, 5, "matrix", sample)
	badSample := append(protowire.AppendTag(nil, 2, protowire.BytesType), 2, 1<<3, 1) // a varint as the value

	for name, body := range map[string][]byte{
		"empty body":             nil,
		"JSON":                   []byte(`{"status":"success"}`),
		"Loki 2.9":               encode(t, 4, "matrix", sample),
		"streams":                encode(t, 5, "streams"),
		"scalar without a value": encode(t, 5, "scalar", series("a")),
		"vector without a value": encode(t, 5, "vector", series("a")),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeProtobuf(body)
			require.Error(t, err)
		})
	}
	for i := range valid {
		_, err := DecodeProtobuf(valid[:i])
		require.Error(t, err, "cut after %d bytes", i)
	}
	_, err := decodeSeries(badSample)
	require.ErrorIs(t, err, errLayout)
}

func FuzzDecodeProtobuf(f *testing.F) {
	f.Add(encode(f, 5, "matrix", series("a", logproto.LegacySample{Value: 1, TimestampMs: 1000})))
	f.Add(encode(f, 5, "vector", series("a", logproto.LegacySample{Value: 1, TimestampMs: 1000})))
	f.Fuzz(func(_ *testing.T, body []byte) {
		_, _ = DecodeProtobuf(body) // must not panic
	})
}
