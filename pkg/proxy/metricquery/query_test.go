package metricquery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/grafana/dskit/user"
	"github.com/grafana/loki/v3/pkg/loghttp"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/logql"
	"github.com/prometheus/prometheus/promql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

var now = time.Unix(1_800_000_000, 0)

const logs = `{app=~"web|db"}`

// testStreams returns the logs of each backend, and all of them together.
func testStreams(backends int) (split [][]logproto.Stream, all []logproto.Stream) {
	random := rand.New(rand.NewPCG(1, 2))
	split = make([][]logproto.Stream, backends)
	line := 0
	for b := range backends {
		apps := []string{"web", "db", fmt.Sprintf("only-%d", b)}
		for _, app := range apps {
			for _, level := range []string{"info", "error"} {
				s := logproto.Stream{Labels: fmt.Sprintf(`{app=%q, level=%q}`, app, level)}
				for i := range 40 + 25*b {
					line++
					value := ""
					if i%5 != 0 { // Some lines have no value.
						value = fmt.Sprintf(" ms=%.3f d=%dms size=%dKB big=%d", math.Exp(random.NormFloat64()+float64(b)), random.IntN(900), 1+random.IntN(900), 1_000_000_000+random.IntN(9))
					}
					s.Entries = append(s.Entries, logproto.Entry{
						Timestamp: now.Add(-time.Duration(i)*8*time.Second - time.Duration(line)*time.Millisecond),
						Line:      fmt.Sprintf("line=%d bad=%s%s", line, []string{"x", "1", "2"}[line%3], value),
					})
				}
				split[b] = append(split[b], s)
			}
		}
		all = append(all, split[b]...)
	}
	return split, all
}

// evaluate runs a query as a single Loki does.
func evaluate(streams []logproto.Stream, params url.Values) (*Result, error) {
	r := &http.Request{Form: params, URL: &url.URL{Path: "/loki/api/v1/query_range"}}
	var start, end time.Time
	var step time.Duration
	if params.Has("time") {
		q, err := loghttp.ParseInstantQuery(r)
		if err != nil {
			return nil, err
		}
		start, end = q.Ts, q.Ts
	} else {
		q, err := loghttp.ParseRangeQuery(r)
		if err != nil {
			return nil, err
		}
		start, end, step = q.Start, q.End, q.Step
	}
	literal, err := logql.NewLiteralParams(params.Get("query"), start, end, step, 0, logproto.FORWARD, 0, nil, nil)
	if err != nil {
		return nil, err
	}
	engine := logql.NewEngine(logql.EngineOpts{}, logql.NewMockQuerier(1, streams), logql.NoLimits, log.NewNopLogger())
	result, err := engine.Query(literal).Exec(user.InjectOrgID(context.Background(), "test"))
	if err != nil {
		return nil, err
	}
	switch v := result.Data.(type) {
	case promql.Vector:
		return &Result{Type: loghttp.ResultTypeVector, Value: toVector(v)}, nil
	case promql.Matrix:
		return &Result{Type: loghttp.ResultTypeMatrix, Value: toMatrix(v)}, nil
	}
	return nil, fmt.Errorf("unexpected %T", result.Data)
}

func response(name, body string) *proxyresponse.BackendResponse {
	return &proxyresponse.BackendResponse{BackendName: name, Response: &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}}
}

// fetchFrom answers like one Loki for each group of streams.
func fetchFrom(split [][]logproto.Stream, requests *atomic.Int32) Fetch {
	return func(_ context.Context, params url.Values) ([]*proxyresponse.BackendResponse, []string, error) {
		requests.Add(1)
		var responses []*proxyresponse.BackendResponse
		for b, streams := range split {
			result, err := evaluate(streams, params)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", params.Get("query"), err)
			}
			w := httptest.NewRecorder()
			if err := result.Write(w); err != nil {
				return nil, nil, err
			}
			// Backends can answer in any order.
			responses = append([]*proxyresponse.BackendResponse{response(strconv.Itoa(b), w.Body.String())}, responses...)
		}
		return responses, nil, nil
	}
}

func instantParams(query string) url.Values {
	return url.Values{"query": {query}, "time": {strconv.FormatInt(now.UnixNano(), 10)}}
}

func rangeParams(query string) url.Values {
	return url.Values{
		"query": {query},
		"start": {strconv.FormatInt(now.Add(-6*time.Minute).UnixNano(), 10)},
		"end":   {strconv.FormatInt(now.UnixNano(), 10)},
		"step":  {"30"},
	}
}

// samples returns every value of a result by series and time.
func samples(t *testing.T, r *Result) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	switch v := r.Value.(type) {
	case loghttp.Vector:
		for _, s := range v {
			out[fmt.Sprintf("%s@%d", s.Metric, s.Timestamp)] = float64(s.Value)
		}
	case loghttp.Matrix:
		for _, s := range v {
			for _, p := range s.Values {
				out[fmt.Sprintf("%s@%d", s.Metric, p.Timestamp)] = float64(p.Value)
			}
		}
	default:
		require.Failf(t, "unexpected result", "%T", v)
	}
	return out
}

func assertSameSamples(t *testing.T, want, got *Result) {
	t.Helper()
	assert.Equal(t, want.Type, got.Type)
	wantSamples, gotSamples := samples(t, want), samples(t, got)
	assert.Len(t, gotSamples, len(wantSamples))
	for key, value := range wantSamples {
		if assert.Contains(t, gotSamples, key) {
			assert.InDelta(t, value, gotSamples[key], 1e-6*math.Max(1, math.Abs(value)), key)
		}
	}
}

const countAll = `count_over_time(` + logs + `[2m])`

// The answer has to be the one of a single Loki with all the logs. The number
// is how many requests each backend gets.
var exactQueries = map[string]int32{
	countAll:                                                                                       1,
	`sum(` + countAll + `)`:                                                                        1,
	`sum by (app) (` + countAll + `)`:                                                              1,
	`sum without (level) (` + countAll + `)`:                                                       1,
	`sum(sum by (app) (` + countAll + `))`:                                                         1,
	`sum by (app) (rate(` + logs + `[2m]))`:                                                        1,
	`sum(bytes_over_time(` + logs + `[2m]))`:                                                       1,
	`sum(bytes_rate(` + logs + `[2m] offset 1m))`:                                                  1,
	`sum by (bad) (count_over_time(` + logs + ` | logfmt [2m]))`:                                   1,
	`sum(sum_over_time(` + logs + ` | logfmt | unwrap ms [2m]))`:                                   1,
	`max_over_time(` + logs + ` | logfmt | unwrap ms [2m]) by (app)`:                               1,
	`min by (app) (min_over_time(` + logs + ` | logfmt | unwrap ms [2m]))`:                         1,
	`max by (app) (` + countAll + `)`:                                                              1,
	`min by (app) (` + countAll + `)`:                                                              1,
	`max(sum by (app) (` + countAll + `))`:                                                         1,
	`avg by (app) (` + countAll + `)`:                                                              1,
	`count(count_over_time({app=~".+"}[2m]))`:                                                      1,
	`stddev(` + countAll + `)`:                                                                     1,
	`topk(1, sum by (app) (bytes_over_time({app=~".+"}[2m])))`:                                     1,
	`bottomk(2, sum by (app) (bytes_over_time({app=~".+"}[2m])))`:                                  1,
	`sort_desc(sum by (app) (` + countAll + `))`:                                                   1,
	`sum(` + countAll + `) * 2`:                                                                    1,
	`100 / sum(` + countAll + `)`:                                                                  1,
	`sum(` + countAll + `) > 50`:                                                                   1,
	`sum(` + countAll + `) > bool 50`:                                                              1,
	`sum(count_over_time({app="none"}[2m])) or vector(0)`:                                          1,
	`sum(count_over_time(` + logs + ` |= "bad=x" [2m])) / sum(` + countAll + `)`:                   2,
	`sum by (app) (` + countAll + `) > 10 and sum by (app) (` + countAll + `) < 1000`:              1,
	`sum by (app) (` + countAll + `) unless sum by (app) (count_over_time({app="db"}[2m]))`:        2,
	`sum by (app, level) (` + countAll + `) / on (app) group_left sum by (app) (` + countAll + `)`: 2,
	`label_replace(sum by (app) (` + countAll + `), "x", "$1", "app", "(.*)")`:                     1,
	`avg_over_time(` + logs + ` | logfmt | unwrap ms [2m]) by (app)`:                               2,
	`avg_over_time(` + logs + ` | logfmt | unwrap ms [2m]) without (line, bad, d, size, big)`:      2,
	`avg_over_time(` + logs + ` | logfmt | unwrap ms [2m])`:                                        2,
	`avg_over_time(` + logs + ` | logfmt | unwrap ms | ms > 3 [2m]) by (app)`:                      2,
	`avg_over_time(` + logs + ` | logfmt | unwrap duration(d) [2m] offset 1m) by (app)`:            2,
	`avg_over_time(` + logs + ` | logfmt | unwrap bytes(size) [2m]) by (app)`:                      2,
	`avg_over_time(` + logs + ` | logfmt | unwrap bad | __error__="" [2m]) by (app)`:               2,
	`stddev_over_time(` + logs + ` | logfmt | unwrap ms [2m]) by (app)`:                            3,
	`stdvar_over_time(` + logs + ` | logfmt | unwrap duration_seconds(d) [2m]) by (app)`:           3,
	`stddev_over_time(` + logs + ` | logfmt | unwrap big [2m]) by (app)`:                           3,
	`stddev_over_time(` + logs + ` | logfmt | unwrap bad | __error__="" [2m]) by (app)`:            3,
	`first_over_time(` + logs + ` | logfmt | unwrap ms [2m]) by (app)`:                             2,
	`last_over_time(` + logs + ` | logfmt | unwrap bytes(size) [2m]) by (app)`:                     2,
	`sum(last_over_time(` + logs + ` | logfmt | unwrap ms [2m]) by (app))`:                         2,
	`last_over_time(` + logs + ` | logfmt | unwrap bad | __error__="" [2m]) by (app)`:              2,
	`absent_over_time({app="only-0"}[2m])`:                                                         1,
	`absent_over_time({app="none"}[2m])`:                                                           1,
	// Only one backend has the series, so its value is right.
	`quantile_over_time(0.9, {app="only-1"} | logfmt | unwrap ms [2m]) by (app)`: 1,
	`vector(1)`: 0,
}

func TestRun_SameAsOneLoki(t *testing.T) {
	for _, backends := range []int{2, 3} {
		streams, all := testStreams(backends)
		for query, wantRequests := range exactQueries {
			for _, instant := range []bool{true, false} {
				t.Run(fmt.Sprintf("%d backends/instant=%t/%s", backends, instant, query), func(t *testing.T) {
					params := rangeParams(query)
					if instant {
						params = instantParams(query)
					}
					want, err := evaluate(all, params)
					require.NoError(t, err)

					q := Parse(params, instant)
					require.NotNil(t, q)
					var requests atomic.Int32
					got, err := q.Run(t.Context(), fetchFrom(streams, &requests))
					require.NoError(t, err)

					assertSameSamples(t, want, got)
					assert.Empty(t, got.Warnings)
					assert.Equal(t, wantRequests, requests.Load())
				})
			}
		}
	}
}

func TestRun_WarnsWhenValuesCannotBeMerged(t *testing.T) {
	streams, _ := testStreams(2)
	query := `quantile_over_time(0.9, {app="web"} | logfmt | unwrap ms [2m]) by (app)`
	want, err := evaluate(streams[0], instantParams(query))
	require.NoError(t, err)

	for range 3 {
		got, err := Parse(instantParams(query), true).Run(t.Context(), fetchFrom(streams, new(atomic.Int32)))
		require.NoError(t, err)
		assertSameSamples(t, want, got) // Always the same backend.
		require.Len(t, got.Warnings, 1)
		assert.Contains(t, got.Warnings[0], "cannot be merged")
	}
}

func TestRun_AlignsRangeToStep(t *testing.T) {
	params := rangeParams(`sum(` + countAll + `)`)
	params.Set("start", strconv.FormatInt(now.Add(-61*time.Second).UnixNano(), 10))
	params.Set("end", strconv.FormatInt(now.Add(time.Second).UnixNano(), 10))
	params.Set("since", "1h")

	var sent url.Values
	_, err := Parse(params, false).Run(t.Context(), func(_ context.Context, p url.Values) ([]*proxyresponse.BackendResponse, []string, error) {
		sent = p
		return nil, nil, nil
	})
	require.NoError(t, err)
	assert.Equal(t, strconv.FormatInt(now.Add(-90*time.Second).UnixNano(), 10), sent.Get("start"))
	assert.Equal(t, strconv.FormatInt(now.Add(30*time.Second).UnixNano(), 10), sent.Get("end"))
	assert.Equal(t, "30s", sent.Get("step"))
	assert.False(t, sent.Has("since"))
	assert.True(t, params.Has("since"), "the parameters of the request must not change")
}

func TestRun_StatsAndWarningsOfBackends(t *testing.T) {
	body := `{"status":"success","warnings":["from loki"],"data":{"resultType":"vector","result":[],"stats":{"ingester":{"store":{"chunk":{"decompressedLines":5}}}}}}`
	got, err := Parse(instantParams(`sum(`+countAll+`)`), true).Run(t.Context(), func(context.Context, url.Values) ([]*proxyresponse.BackendResponse, []string, error) {
		return []*proxyresponse.BackendResponse{response("a", body), response("b", body)}, []string{"c is down"}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"c is down", "from loki"}, got.Warnings)
	assert.Equal(t, int64(10), got.Stats.Summary.TotalLinesProcessed)

	w := httptest.NewRecorder()
	require.NoError(t, got.Write(w))
	var decoded struct {
		Data struct{ Result json.RawMessage }
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &decoded))
	assert.JSONEq(t, `[]`, string(decoded.Data.Result))
}

func TestRun_Errors(t *testing.T) {
	offGrid := `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]}}`
	errDown := errors.New("down")
	for name, fetch := range map[string]Fetch{
		"backend": func(context.Context, url.Values) ([]*proxyresponse.BackendResponse, []string, error) {
			return nil, nil, errDown
		},
		"not JSON": func(context.Context, url.Values) ([]*proxyresponse.BackendResponse, []string, error) {
			return []*proxyresponse.BackendResponse{response("a", "<html>")}, nil, nil
		},
		"unexpected time": func(context.Context, url.Values) ([]*proxyresponse.BackendResponse, []string, error) {
			return []*proxyresponse.BackendResponse{response("a", offGrid)}, nil, nil
		},
		"log lines": func(context.Context, url.Values) ([]*proxyresponse.BackendResponse, []string, error) {
			return []*proxyresponse.BackendResponse{response("a", `{"status":"success","data":{"resultType":"streams","result":[]}}`)}, nil, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, query := range []string{`sum(` + countAll + `)`, `absent_over_time(` + logs + `[2m])`, `stddev_over_time(` + logs + ` | unwrap ms [2m])`, `last_over_time(` + logs + ` | unwrap ms [2m])`} {
				_, err := Parse(instantParams(query), true).Run(t.Context(), fetch)
				require.Error(t, err)
				if name == "backend" {
					require.ErrorIs(t, err, errDown)
				}
			}
		})
	}
}

func TestParse_LeavesOtherQueriesAlone(t *testing.T) {
	for name, query := range map[string]string{
		"logs":           logs,
		"invalid":        `sum(`,
		"empty":          ``,
		"number":         `1 + 1`,
		"variants":       `variants(count_over_time({app="web"}[1m])) of ({app="web"}[1m])`,
		"long":           countAll + strings.Repeat(" + 1", 1000),
		"very long":      `count_over_time({app=~"` + strings.Repeat("web|", 10_000) + `web"}[1m])`,
		"long and heavy": `count_over_time({app=~"` + strings.Repeat("x{1000}", 400) + `"}[1m])`,
	} {
		t.Run(name, func(t *testing.T) {
			assert.Nil(t, Parse(instantParams(query), true))
			assert.Nil(t, Parse(rangeParams(query), false))
		})
	}

	manyPods := `count_over_time({pod=~"` + strings.Repeat("some-pod-name|", 1000) + `x"}[1m])`
	assert.NotNil(t, Parse(instantParams(manyPods), true), "a long list of names is common")

	bad := rangeParams(countAll)
	bad.Set("step", "0.0001")
	assert.Nil(t, Parse(bad, false))
	bad.Set("step", "x")
	assert.Nil(t, Parse(bad, false))
	badTime := instantParams(countAll)
	badTime.Set("time", "x")
	assert.Nil(t, Parse(badTime, true))
}
