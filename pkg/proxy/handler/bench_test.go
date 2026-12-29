package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-kit/log"

	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

// Realistic payloads representative of production Loki responses.
var (
	benchLabelsBody = `{"status":"success","data":["app","cluster","environment","instance","job","namespace","pod","region","service","team"]}`

	benchStreamsBody = `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"app":"nginx","env":"prod","region":"us-east-1"},"values":[["1700000000000000000","GET /api/v1/users 200 12ms"],["1700000001000000000","POST /api/v1/orders 201 45ms"]]},{"stream":{"app":"api","env":"prod","region":"us-east-1"},"values":[["1700000002000000000","INFO starting handler"],["1700000003000000000","ERROR db timeout"]]}],"stats":{"summary":{"bytesProcessedPerSecond":102400,"linesProcessedPerSecond":1000,"totalBytesProcessed":512000,"totalLinesProcessed":5000,"execTime":0.05}}}}`

	benchSeriesBody = `{"status":"success","data":[` +
		`{"__name__":"logs","app":"nginx","environment":"prod","region":"us-east-1","instance":"i-aabbccdd"},` +
		`{"__name__":"logs","app":"api","environment":"prod","region":"us-east-1","instance":"i-11223344"},` +
		`{"__name__":"logs","app":"worker","environment":"staging","region":"us-west-2","instance":"i-55667788"}` +
		`]}`

	benchStreamsWithFlags = `{
		"status": "success",
		"data": {
			"resultType": "streams",
			"result": [
				{"stream": {"app":"nginx","env":"prod","region":"us-east-1"},
					"values": [["1700000000000000000","GET /api/v1/users 200 12ms"],
						["1700000001000000000","POST /api/v1/orders 201 45ms"]]},
				{"stream": {"app":"api","env":"prod","region":"us-east-1"},
					"values": [["1700000002000000000","INFO starting handler"],
						["1700000003000000000","ERROR db timeout"]]}
			],
			"stats": {"summary": {"bytesProcessedPerSecond":102400}},
			"encodingFlags": ["categorize-labels"]
		}
	}`
)

// makeResults builds a closed, buffered channel of n BackendResponse items, each
// carrying the given JSON body. Callers must consume all items (handlers do this
// automatically via range).
func makeResults(n int, body string) <-chan *proxyresponse.BackendResponse {
	ch := make(chan *proxyresponse.BackendResponse, n)
	for range n {
		rec := httptest.NewRecorder()
		rec.WriteString(body)
		ch <- &proxyresponse.BackendResponse{
			Response:    rec.Result(),
			BackendName: "bench-backend",
			BackendURL:  "http://bench:3100",
		}
	}
	close(ch)
	return ch
}

func BenchmarkHandleLokiLabels(b *testing.B) {
	logger := log.NewNopLogger()
	for _, tc := range []struct {
		name string
		n    int
	}{
		{"1backend", 1},
		{"2backends", 2},
		{"5backends", 5},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				b.StopTimer()
				results := makeResults(tc.n, benchLabelsBody)
				w := httptest.NewRecorder()
				b.StartTimer()

				HandleLokiLabels(b.Context(), w, results, nil, logger)
			}
		})
	}
}

func BenchmarkHandleLokiQueries(b *testing.B) {
	logger := log.NewNopLogger()
	for _, payload := range []struct {
		name string
		body string
	}{
		{"streams", benchStreamsBody},
		{"streams_with_flags", benchStreamsWithFlags},
	} {
		for _, tc := range []struct {
			name string
			n    int
		}{
			{"1backend", 1},
			{"2backends", 2},
			{"5backends", 5},
		} {
			b.Run(payload.name+"/"+tc.name, func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					b.StopTimer()
					results := makeResults(tc.n, payload.body)
					w := httptest.NewRecorder()
					b.StartTimer()

					HandleLokiQueries(b.Context(), w, results, nil, logger)
				}
			})
		}
	}
}

func BenchmarkHandleLokiSeries(b *testing.B) {
	logger := log.NewNopLogger()
	for _, tc := range []struct {
		name string
		n    int
	}{
		{"1backend", 1},
		{"2backends", 2},
		{"5backends", 5},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				b.StopTimer()
				results := makeResults(tc.n, benchSeriesBody)
				w := httptest.NewRecorder()
				b.StartTimer()

				HandleLokiSeries(b.Context(), w, results, nil, logger)
			}
		})
	}
}

// largeStreamsBody is a categorized log response with the given number of lines.
func largeStreamsBody(lines int) string {
	var b strings.Builder
	b.WriteString(`{"status":"success","data":{"resultType":"streams","encodingFlags":["categorize-labels"],"result":[{"stream":{"app":"nginx","env":"prod","region":"us-east-1"},"values":[`)
	for i := range lines {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `["%d","{\"level\":\"info\",\"msg\":\"GET /api/v1/users?page=1&size=50\",\"status\":200,\"duration\":\"12ms\",\"user_agent\":\"Mozilla/5.0 (X11; Linux x86_64)\"}",{"structuredMetadata":{"trace_id":"%032d"}}]`, 1700000000000000000+i, i)
	}
	b.WriteString(`]}],"stats":{}}}`)
	return b.String()
}

// largeMatrixBody is a metric response with the given number of series and
// points per series.
func largeMatrixBody(series, points int) string {
	var b strings.Builder
	b.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	for i := range series {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"metric":{"app":"app-%d","env":"prod"},"values":[`, i)
		for j := range points {
			if j > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `[%d,"%f"]`, 1700000000+j*15, float64(i+j)*1.234567)
		}
		b.WriteString(`]}`)
	}
	b.WriteString(`],"stats":{}}}`)
	return b.String()
}

// discardResponse drops the body, so that only the handler is measured.
type discardResponse struct{ header http.Header }

func (d discardResponse) Header() http.Header         { return d.header }
func (d discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (d discardResponse) WriteHeader(int)             {}

func BenchmarkHandleLokiQueries_Large(b *testing.B) {
	logger := log.NewNopLogger()
	for _, payload := range []struct {
		name string
		body string
	}{
		{"streams", largeStreamsBody(5000)},
		{"matrix", largeMatrixBody(300, 240)},
	} {
		b.Run(payload.name+"/3backends", func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				b.StopTimer()
				results := makeResults(3, payload.body)
				b.StartTimer()

				HandleLokiQueries(b.Context(), discardResponse{http.Header{}}, results, nil, logger)
			}
		})
	}
}
