// Package metricquery evaluates metric queries over several Loki backends.
//
// Every backend only has part of the logs, so its answer to a query such as
// sum(...) / sum(...) or topk(...) cannot be merged. This package splits the
// query into parts that can, fetches each part from all the backends, merges it,
// and lets Loki's own engine evaluate the rest.
package metricquery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/scanner"
	"time"

	"github.com/go-kit/log"
	"github.com/grafana/dskit/user"
	"github.com/grafana/loki/v3/pkg/loghttp"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/logql"
	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/grafana/loki/v3/pkg/logqlmodel"
	"github.com/grafana/loki/v3/pkg/logqlmodel/stats"
	"github.com/grafana/loki/v3/pkg/util/validation"
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"golang.org/x/sync/errgroup"

	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

const (
	// Parsing gets slow for long queries, so the longer ones are not evaluated.
	maxQuerySize = 2 << 10
	// Plain strings are cheap to parse and long in practice, such as a list of
	// pods, so they have their own limit.
	maxQuerySizeWithStrings = 32 << 10
	longString              = 64
)

// Fetch sends a query with these parameters to all the backends. It returns
// their responses, and the warnings about the backends that failed.
type Fetch func(ctx context.Context, params url.Values) ([]*proxyresponse.BackendResponse, []string, error)

// Query is a metric query to evaluate over several backends.
type Query struct {
	text       string
	expr       syntax.SampleExpr
	instant    bool
	start, end time.Time
	step       time.Duration
	params     url.Values
}

// Result is the response to a query.
type Result struct {
	Type     loghttp.ResultType
	Value    any
	Stats    stats.Result
	Warnings []string
}

// Parse returns the query in the parameters of an instant or a range request,
// or nil if it is not a metric query that this package can evaluate.
func Parse(params url.Values, instant bool) *Query {
	text := params.Get("query")
	if tooLong(text) {
		return nil
	}
	parsed, err := syntax.ParseExpr(text)
	if err != nil {
		return nil
	}
	if _, ok := parsed.(syntax.VariantsExpr); ok {
		return nil
	}
	expr, ok := parsed.(syntax.SampleExpr)
	if !ok {
		return nil
	}
	if _, ok := expr.(*syntax.LiteralExpr); ok {
		return nil
	}

	q := &Query{text: text, expr: split(expr), instant: instant, params: maps.Clone(params)}
	// Without a path, Loki takes a range query for one of its legacy API.
	r := &http.Request{Form: params, URL: &url.URL{Path: "/loki/api/v1/query_range"}}
	if instant {
		parsed, err := loghttp.ParseInstantQuery(r)
		if err != nil {
			return nil
		}
		// Without a time, each backend would use its own clock.
		q.params.Set("time", strconv.FormatInt(parsed.Ts.UnixNano(), 10))
		q.start = parsed.Ts.Truncate(time.Millisecond)
		q.end = q.start
		return q
	}

	parsedRange, err := loghttp.ParseRangeQuery(r)
	if err != nil || parsedRange.Step < time.Millisecond || parsedRange.Step%time.Millisecond != 0 {
		return nil
	}
	// Loki moves the start back and the end forward to a multiple of the step.
	// The parts and the engine have to agree on the times.
	q.step = parsedRange.Step
	step := int64(q.step)
	q.start = time.Unix(0, parsedRange.Start.UnixNano()/step*step)
	q.end = time.Unix(0, (parsedRange.End.UnixNano()+step-1)/step*step)
	q.params.Set("start", strconv.FormatInt(q.start.UnixNano(), 10))
	q.params.Set("end", strconv.FormatInt(q.end.UnixNano(), 10))
	q.params.Set("step", q.step.String())
	q.params.Del("since")
	return q
}

// tooLong reports whether a query can be slow to parse.
func tooLong(query string) bool {
	if len(query) <= maxQuerySize {
		return false
	}
	if len(query) > maxQuerySizeWithStrings {
		return true
	}
	size := len(query)
	var s scanner.Scanner
	s.Init(strings.NewReader(query))
	s.Error = func(*scanner.Scanner, string) {}
	for token := s.Scan(); token != scanner.EOF; token = s.Scan() {
		if token != scanner.String && token != scanner.RawString {
			continue
		}
		// A repetition such as x{1000} makes a short regex expensive.
		if text := s.TokenText(); len(text) > longString && !strings.Contains(text, "{") {
			size -= len(text)
		}
	}
	return size > maxQuerySize
}

func (q *Query) steps() steps {
	if q.instant {
		return steps{start: model.TimeFromUnixNano(q.start.UnixNano()), step: 1, count: 1}
	}
	return steps{
		start: model.TimeFromUnixNano(q.start.UnixNano()),
		step:  model.Time(q.step / time.Millisecond),
		count: int(q.end.Sub(q.start)/q.step) + 1,
	}
}

// Run evaluates the query.
func (q *Query) Run(ctx context.Context, fetch Fetch) (*Result, error) {
	params, err := logql.NewLiteralParams(q.text, q.start, q.end, q.step, 0, logproto.FORWARD, 0, nil, nil)
	if err != nil {
		return nil, err
	}
	// The engine wants a tenant to look up its limits. It is not sent anywhere.
	ctx = user.InjectOrgID(ctx, "lokxy")
	run := &run{Query: q, ctx: ctx, fetch: fetch, parts: map[string]func() (promql.Matrix, error){}, warnings: map[string]struct{}{}}
	engine := logql.NewDownstreamEngine(logql.EngineOpts{}, run, noLimits{}, log.NewNopLogger())
	evaluated, err := engine.Query(ctx, logql.ParamsWithExpressionOverride{Params: params, ExpressionOverride: q.expr}).Exec(ctx)
	if err != nil {
		return nil, err
	}

	result := &Result{Stats: run.stats, Warnings: slices.Sorted(maps.Keys(run.warnings))}
	switch v := evaluated.Data.(type) {
	case promql.Vector:
		result.Type = loghttp.ResultTypeVector
		result.Value = toVector(v)
	case promql.Matrix:
		result.Type = loghttp.ResultTypeMatrix
		result.Value = toMatrix(v)
	default:
		return nil, fmt.Errorf("unexpected result type %T", v)
	}
	return result, nil
}

// Write sends the result in the format of Loki's API.
func (r *Result) Write(w http.ResponseWriter) error {
	response := map[string]any{
		"status": "success",
		"data":   map[string]any{"resultType": r.Type, "result": r.Value, "stats": r.Stats},
	}
	if len(r.Warnings) > 0 {
		response["warnings"] = r.Warnings
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(response)
}

// run fetches the parts of one query. Loki's engine calls it, from several
// goroutines, for the parts that split marked.
type run struct {
	*Query
	ctx   context.Context
	fetch Fetch

	mu       sync.Mutex
	parts    map[string]func() (promql.Matrix, error)
	warnings map[string]struct{}
	stats    stats.Result
}

func (r *run) Downstreamer(context.Context) logql.Downstreamer { return r }

// Downstream uses the context of the whole query, because parts are shared.
func (r *run) Downstream(_ context.Context, queries []logql.DownstreamQuery, _ logql.Accumulator) ([]logqlmodel.Result, error) {
	results := make([]logqlmodel.Result, len(queries))
	for i, query := range queries {
		expr, ok := query.Params.GetExpression().(syntax.SampleExpr)
		if !ok {
			return nil, fmt.Errorf("unexpected expression %T", query.Params.GetExpression())
		}
		matrix, err := r.once(expr)
		if err != nil {
			return nil, err
		}
		// The engine changes the matrix that it reads.
		results[i].Data = toValue(slices.Clone(matrix), r.instant)
	}
	return results, nil
}

// once fetches a part a single time, even if the query has it twice.
func (r *run) once(expr syntax.SampleExpr) (promql.Matrix, error) {
	key := expr.String()
	r.mu.Lock()
	get, ok := r.parts[key]
	if !ok {
		get = sync.OnceValues(func() (promql.Matrix, error) { return r.evaluate(expr) })
		r.parts[key] = get
	}
	r.mu.Unlock()
	return get()
}

func (r *run) evaluate(expr syntax.SampleExpr) (promql.Matrix, error) {
	text := expr.String()
	merge := directMerge(expr)
	if e, ok := expr.(*syntax.RangeAggregationExpr); ok && merge == nil {
		u := newUnwrapped(e)
		switch {
		case e.Operation == syntax.OpRangeTypeAbsent:
			parts, err := r.get(text)
			if err != nil {
				return nil, err
			}
			return parts[0].inAll(), nil
		case u == nil:
		case e.Operation == syntax.OpRangeTypeStddev, e.Operation == syntax.OpRangeTypeStdvar:
			parts, err := r.get(u.variance(), u.sum(), u.count())
			if err != nil {
				return nil, err
			}
			return deviation(parts[0], parts[1], parts[2], e.Operation), nil
		case e.Operation == syntax.OpRangeTypeFirst, e.Operation == syntax.OpRangeTypeLast:
			parts, err := r.get(text, u.lineTime())
			if err != nil {
				return nil, err
			}
			return edge(parts[0], parts[1], e.Operation), nil
		}
	}

	parts, err := r.get(text)
	if err != nil {
		return nil, err
	}
	if merge != nil {
		return parts[0].merge(merge), nil
	}
	return parts[0].merge(func(values []float64) float64 {
		if len(values) > 1 {
			r.warn("several backends have the same series, and their values cannot be merged. Showing the value of one backend for: " + text)
		}
		return values[0]
	}), nil
}

func (r *run) warn(warnings ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range warnings {
		r.warnings[w] = struct{}{}
	}
}

// get fetches queries at the same time.
func (r *run) get(queries ...string) ([]*part, error) {
	parts := make([]*part, len(queries))
	var group errgroup.Group
	for i, query := range queries {
		group.Go(func() error {
			var err error
			parts[i], err = r.getOne(query)
			return err
		})
	}
	return parts, group.Wait()
}

func (r *run) getOne(query string) (*part, error) {
	params := maps.Clone(r.params)
	params.Set("query", query)
	responses, warnings, err := r.fetch(r.ctx, params)
	if err != nil {
		return nil, err
	}
	r.warn(warnings...)

	// The same order every time, so that a result does not change on refresh.
	slices.SortFunc(responses, func(a, b *proxyresponse.BackendResponse) int {
		return cmp.Compare(a.BackendName, b.BackendName)
	})
	results := make([]loghttp.ResultValue, len(responses))
	for i, response := range responses {
		body, err := io.ReadAll(response.Response.Body)
		_ = response.Response.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("reading the response of %s: %w", response.BackendName, err)
		}
		var decoded loghttp.QueryResponse
		if err := json.Unmarshal(body, &decoded); err != nil {
			return nil, fmt.Errorf("decoding the response of %s: %w", response.BackendName, err)
		}
		r.warn(decoded.Warnings...)
		r.mu.Lock()
		r.stats.Merge(decoded.Data.Statistics)
		r.mu.Unlock()
		results[i] = decoded.Data.Result
	}
	return newPart(r.steps(), results)
}

func toVector(v promql.Vector) loghttp.Vector {
	vector := make(loghttp.Vector, len(v))
	for i, s := range v {
		vector[i] = model.Sample{Metric: toMetric(s.Metric), Timestamp: model.Time(s.T), Value: model.SampleValue(s.F)}
	}
	return vector
}

func toMatrix(m promql.Matrix) loghttp.Matrix {
	matrix := make(loghttp.Matrix, len(m))
	for i, s := range m {
		values := make([]model.SamplePair, len(s.Floats))
		for j, p := range s.Floats {
			values[j] = model.SamplePair{Timestamp: model.Time(p.T), Value: model.SampleValue(p.F)}
		}
		matrix[i] = model.SampleStream{Metric: toMetric(s.Metric), Values: values}
	}
	return matrix
}

func toMetric(l labels.Labels) model.Metric {
	pairs := l.Map()
	metric := make(model.Metric, len(pairs))
	for name, v := range pairs {
		metric[model.LabelName(name)] = model.LabelValue(v)
	}
	return metric
}

// noLimits turns off the engine's limits. Each backend applies its own.
type noLimits struct{}

func (noLimits) MaxQuerySeries(context.Context, string) int          { return math.MaxInt32 }
func (noLimits) MaxQueryRange(context.Context, string) time.Duration { return 0 }

// QueryTimeout cannot be zero. The timeouts of the backends end a query before.
func (noLimits) QueryTimeout(context.Context, string) time.Duration { return 24 * time.Hour }

func (noLimits) BlockedQueries(context.Context, string) []*validation.BlockedQuery {
	return nil
}
func (noLimits) EnableMultiVariantQueries(string) bool { return false }
func (noLimits) MaxScanTaskParallelism(string) int     { return 0 }
func (noLimits) DebugEngineTasks(string) bool          { return false }
func (noLimits) DebugEngineStreams(string) bool        { return false }
