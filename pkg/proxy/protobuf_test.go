package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-kit/log"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/querier/queryrange/queryrangebase"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/paulojmdias/lokxy/pkg/featuregates"
	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

const (
	metricQuery = `sum by (app) (rate({app="a"}[1m]))`
	matrixJSON  = `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"app":"a"},"values":[[1,"3"]]}],"stats":{}}}`
)

func setBackendProtobuf(t testing.TB, enabled bool) {
	t.Helper()
	gate := featuregates.BackendProtobuf
	before := gate.IsEnabled()
	require.NoError(t, featuregates.Registry.Set(gate.ID(), enabled))
	t.Cleanup(func() { require.NoError(t, featuregates.Registry.Set(gate.ID(), before)) })
}

// protobufBackend answers with the value 2 in protobuf when asked to, with the
// field number of Loki 3 (5) or 2.9 (4), and with the value 3 in JSON.
func protobufBackend(t *testing.T, outer protowire.Number, jsonStatus int) (server *httptest.Server, protobuf, json *atomic.Int32) {
	t.Helper()
	response, err := (&queryrangebase.PrometheusResponse{Status: "success", Data: queryrangebase.PrometheusData{
		ResultType: "matrix",
		Result:     []queryrangebase.SampleStream{{Labels: []logproto.LabelAdapter{{Name: "app", Value: "a"}}, Samples: []logproto.LegacySample{{Value: 2, TimestampMs: 1000}}}},
	}}).Marshal()
	require.NoError(t, err)
	body := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), response)
	body = protowire.AppendBytes(protowire.AppendTag(nil, outer, protowire.BytesType), body)

	protobuf, json = &atomic.Int32{}, &atomic.Int32{}
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NotEmpty(t, r.FormValue("query"))
		if r.Header.Get("Accept") == proxyresponse.ProtobufType {
			protobuf.Add(1)
			w.Header().Set("Content-Type", proxyresponse.ProtobufType)
			_, _ = w.Write(body)
			return
		}
		json.Add(1)
		w.WriteHeader(jsonStatus)
		_, _ = io.WriteString(w, matrixJSON)
	}))
	t.Cleanup(server.Close)
	return server, protobuf, json
}

func rangeQuery(query string) *http.Request {
	return httptest.NewRequest(http.MethodGet, "/loki/api/v1/query_range?"+url.Values{"query": {query}}.Encode(), nil)
}

func TestProxy_Protobuf(t *testing.T) {
	post := func(query string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/loki/api/v1/query", strings.NewReader(url.Values{"query": {query}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	for name, tt := range map[string]struct {
		gate    bool
		request *http.Request
		want    string
	}{
		"off by default":   {false, rangeQuery(metricQuery), `"6"`},
		"metric query":     {true, rangeQuery(metricQuery), `"4"`},
		"in the body":      {true, post(metricQuery), `"4"`},
		"log query":        {true, rangeQuery(`{app="a"}`), `"6"`},
		"query with error": {true, rangeQuery(`rate({`), `"6"`},
	} {
		t.Run(name, func(t *testing.T) {
			if tt.gate {
				setBackendProtobuf(t, true)
			}
			first, protobuf, json := protobufBackend(t, 5, http.StatusOK)
			second, _, _ := protobufBackend(t, 5, http.StatusOK)
			w := httptest.NewRecorder()
			mustMux(t, log.NewNopLogger(), mkConfig(first.URL, second.URL)).ServeHTTP(w, tt.request)

			require.Equal(t, http.StatusOK, w.Code)
			assert.Contains(t, w.Body.String(), tt.want)
			assert.Equal(t, int32(1), protobuf.Load()+json.Load())
		})
	}
}

func TestProxy_Protobuf_FallsBackToJSON(t *testing.T) {
	setBackendProtobuf(t, true)
	old, protobuf, json := protobufBackend(t, 4, http.StatusOK)
	current, currentProtobuf, _ := protobufBackend(t, 5, http.StatusOK)
	var logs bytes.Buffer
	mux := mustMux(t, log.NewSyncLogger(log.NewLogfmtLogger(&logs)), mkConfig(old.URL, current.URL))

	for range 3 {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, rangeQuery(metricQuery))
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), `"5"`, "3 in JSON plus 2 in protobuf")
	}
	assert.Equal(t, int32(1), protobuf.Load(), "asked for protobuf only once")
	assert.Equal(t, int32(3), json.Load())
	assert.Equal(t, int32(3), currentProtobuf.Load())
	assert.Equal(t, 1, strings.Count(logs.String(), "Failed to decode protobuf response"))
}

func TestProxy_Protobuf_FallbackFails(t *testing.T) {
	setBackendProtobuf(t, true)
	old, _, _ := protobufBackend(t, 4, http.StatusInternalServerError)
	current, _, _ := protobufBackend(t, 5, http.StatusOK)

	config := mkConfig(old.URL, current.URL)
	w := httptest.NewRecorder()
	mustMux(t, log.NewNopLogger(), config).ServeHTTP(w, rangeQuery(metricQuery))
	assert.Equal(t, http.StatusInternalServerError, w.Code)

	config.ServerGroups[0].DowngradeError = true
	w = httptest.NewRecorder()
	mustMux(t, log.NewNopLogger(), config).ServeHTTP(w, rangeQuery(metricQuery))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"2"`)
	assert.Contains(t, w.Body.String(), "downgraded to warning")
}

// BenchmarkProxy_MetricQuery compares JSON (gate off) with protobuf (gate on),
// for three backends that return the same series, with 240 points each.
func BenchmarkProxy_MetricQuery(b *testing.B) {
	for _, series := range []int{1, 20, 300} {
		response := queryrangebase.PrometheusResponse{Status: "success", Data: queryrangebase.PrometheusData{ResultType: "matrix"}}
		for i := range series {
			stream := queryrangebase.SampleStream{Labels: []logproto.LabelAdapter{
				{Name: "container", Value: "app"},
				{Name: "namespace", Value: fmt.Sprintf("team-%d", i%20)},
				{Name: "pod", Value: fmt.Sprintf("checkout-7d9f8b6c5-%05d", i)},
			}}
			for j := range 240 {
				stream.Samples = append(stream.Samples, logproto.LegacySample{Value: float64(i+j) / 7, TimestampMs: 1_700_000_000_000 + int64(j)*15_000})
			}
			response.Data.Result = append(response.Data.Result, stream)
		}
		jsonBody, err := json.Marshal(&response)
		require.NoError(b, err)
		protobufBody, err := response.Marshal()
		require.NoError(b, err)
		for _, field := range []protowire.Number{1, 5} {
			protobufBody = protowire.AppendBytes(protowire.AppendTag(nil, field, protowire.BytesType), protobufBody)
		}

		urls := make([]string, 3)
		for i := range urls {
			urls[i] = mkUpstreamServerB(b, map[string]http.HandlerFunc{"/loki/api/v1/query_range": func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Accept") == proxyresponse.ProtobufType {
					w.Header().Set("Content-Type", proxyresponse.ProtobufType)
					_, _ = w.Write(protobufBody)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(jsonBody)
			}}).URL
		}
		for _, format := range []string{"json", "protobuf"} {
			b.Run(fmt.Sprintf("series=%d/format=%s", series, format), func(b *testing.B) {
				setBackendProtobuf(b, format == "protobuf")
				mux := mustMux(b, log.NewNopLogger(), mkConfig(urls...))
				b.ReportAllocs()
				for b.Loop() {
					w := httptest.NewRecorder()
					mux.ServeHTTP(w, rangeQuery(metricQuery))
					if w.Code != http.StatusOK || w.Body.Len() < series*240 {
						b.Fatalf("status %d, %d bytes", w.Code, w.Body.Len())
					}
				}
			})
		}
	}
}
