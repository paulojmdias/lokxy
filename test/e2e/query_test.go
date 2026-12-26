//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const allLogs = `{job="e2e"}`

// queryResponse covers the stream, matrix and vector shapes of Loki's query
// and volume endpoints.
type queryResponse struct {
	Status   string   `json:"status"`
	Warnings []string `json:"warnings"`
	Data     struct {
		ResultType    string   `json:"resultType"`
		EncodingFlags []string `json:"encodingFlags"`
		Result        []struct {
			Stream map[string]string `json:"stream"`
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"`
			Values [][]any           `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

type listResponse struct {
	Status string   `json:"status"`
	Data   []string `json:"data"`
}

// dataset is one tenant with logs in both Lokis:
//
//	         loki1                              loki2
//	shared   base: info/200, base+1m: error/500  base+1m: warn/404
//	one      base: info/200                      -
//	two      -                                   base: info/200
type dataset struct {
	tenant string
	base   time.Time
}

func pushDataset(t *testing.T) dataset {
	t.Helper()
	d := dataset{tenant: newTenant(t), base: baseTime()}
	later := d.base.Add(time.Minute)
	push(t, loki1, d.tenant, labels("shared"),
		entry{ts: d.base, line: "level=info status=200", metadata: map[string]string{"trace_id": "abc"}},
		entry{ts: later, line: "level=error status=500"})
	push(t, loki1, d.tenant, labels("one"), entry{ts: d.base, line: "level=info status=200"})
	push(t, loki2, d.tenant, labels("shared"), entry{ts: later, line: "level=warn status=404"})
	push(t, loki2, d.tenant, labels("two"), entry{ts: d.base, line: "level=info status=200"})
	return d
}

func labels(app string) map[string]string { return map[string]string{"job": "e2e", "app": app} }

func (d dataset) config() string {
	return config(group("one", loki1, d.tenant), group("two", loki2, d.tenant))
}

// span returns start and end parameters that cover the whole dataset.
func (d dataset) span(kv ...string) []string {
	return append([]string{"start", nanos(d.base.Add(-time.Minute)), "end", nanos(d.base.Add(2 * time.Minute))}, kv...)
}

// direct queries one Loki without lokxy.
func (d dataset) direct(t *testing.T, loki, path string, kv ...string) response {
	t.Helper()
	return request(t, http.MethodGet, loki+path+"?"+params(kv...), http.Header{"X-Scope-OrgID": {d.tenant}}, nil)
}

func TestLogQuery(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	got := decode[queryResponse](t, l.get(t, "/loki/api/v1/query_range", d.span("query", allLogs)...))
	require.Equal(t, "success", got.Status)
	require.Equal(t, "streams", got.Data.ResultType)
	require.Empty(t, got.Warnings)

	var lines []string
	for _, s := range got.Data.Result {
		for _, v := range s.Values {
			lines = append(lines, fmt.Sprintf("%s %s %s", s.Stream["app"], v[0], v[1]))
		}
	}
	base, later := nanos(d.base), nanos(d.base.Add(time.Minute))
	require.ElementsMatch(t, []string{
		"shared " + base + " level=info status=200",
		"shared " + later + " level=error status=500",
		"shared " + later + " level=warn status=404",
		"one " + base + " level=info status=200",
		"two " + base + " level=info status=200",
	}, lines)
}

// Grafana sends this header to get structured metadata apart from the stream labels.
func TestLogQueryCategorizeLabels(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	got := decode[queryResponse](t, request(t, http.MethodGet,
		l.url+"/loki/api/v1/query_range?"+params(d.span("query", `{app="shared"} |= "status=200"`)...),
		http.Header{"X-Loki-Response-Encoding-Flags": {"categorize-labels"}}, nil))

	require.Equal(t, []string{"categorize-labels"}, got.Data.EncodingFlags)
	require.Len(t, got.Data.Result, 1)
	require.Equal(t, labels("shared"), got.Data.Result[0].Stream)
	require.Equal(t, [][]any{{
		nanos(d.base), "level=info status=200",
		map[string]any{"structuredMetadata": map[string]any{"trace_id": "abc"}},
	}}, got.Data.Result[0].Values)
}

func TestRangeMetricQuery(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	series := func(t *testing.T, end time.Time, step, query string) map[string][][]any {
		t.Helper()
		got := decode[queryResponse](t, l.get(t, "/loki/api/v1/query_range",
			"query", query, "start", nanos(d.base), "end", nanos(end), "step", step))
		require.Equal(t, "matrix", got.Data.ResultType)
		out := map[string][][]any{}
		for _, s := range got.Data.Result {
			require.NotContains(t, out, s.Metric["app"], "duplicate series")
			out[s.Metric["app"]] = s.Values
		}
		return out
	}
	base := float64(d.base.Unix())

	t.Run("shared series are summed", func(t *testing.T) {
		require.Equal(t, map[string][][]any{
			"shared": {{base, "1"}, {base + 60, "2"}},
			"one":    {{base, "1"}},
			"two":    {{base, "1"}},
		}, series(t, d.base.Add(time.Minute), "60", `sum by (app) (count_over_time({job="e2e"}[1m]))`))
	})

	t.Run("sub-second step", func(t *testing.T) {
		require.Equal(t, map[string][][]any{
			"one": {{base, "1"}, {base + 0.5, "1"}, {base + 1, "1"}},
		}, series(t, d.base.Add(time.Second), "0.5", `sum by (app) (count_over_time({app="one"}[1m]))`))
	})
}

// Instant queries keep one backend's value for a series that several backends
// return, unlike range queries, which sum them (#177).
func TestInstantMetricQuery(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	at := d.base.Add(time.Minute)
	got := decode[queryResponse](t, l.get(t, "/loki/api/v1/query",
		"query", `sum by (app) (count_over_time({job="e2e"}[5m]))`, "time", nanos(at)))
	require.Equal(t, "vector", got.Data.ResultType)

	values := map[string]any{}
	for _, s := range got.Data.Result {
		require.NotContains(t, values, s.Metric["app"], "duplicate series")
		require.Len(t, s.Value, 2)
		require.InDelta(t, float64(at.Unix()), s.Value[0], 0)
		values[s.Metric["app"]] = s.Value[1]
	}
	require.Len(t, values, 3)
	require.Equal(t, "1", values["one"])
	require.Equal(t, "1", values["two"])
	require.Contains(t, []any{"1", "2"}, values["shared"])
}

func TestLabels(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	require.Equal(t, listResponse{Status: "success", Data: []string{"app", "job"}},
		decode[listResponse](t, l.get(t, "/loki/api/v1/labels", d.span()...)))
	require.Equal(t, listResponse{Status: "success", Data: []string{"one", "shared", "two"}},
		decode[listResponse](t, l.get(t, "/loki/api/v1/label/app/values", d.span()...)))
}

func TestSeries(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	got := decode[struct {
		Data []map[string]string `json:"data"`
	}](t, l.get(t, "/loki/api/v1/series", d.span("match[]", allLogs)...))
	// A series present in both Lokis is listed twice, so compare the distinct ones.
	apps := map[string]bool{}
	for _, s := range got.Data {
		require.Equal(t, labels(s["app"]), s)
		apps[s["app"]] = true
	}
	require.Equal(t, map[string]bool{"shared": true, "one": true, "two": true}, apps)
}

func TestIndexStats(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	const path = "/loki/api/v1/index/stats"
	args := d.span("query", allLogs)
	// Loki counts only flushed chunks.
	for loki, entries := range map[string]int{loki1: 3, loki2: 2} {
		require.Equal(t, http.StatusNoContent, request(t, http.MethodPost, loki+"/flush", nil, nil).status)
		require.Eventually(t, func() bool {
			return decode[map[string]int](t, d.direct(t, loki, path, args...))["entries"] == entries
		}, 30*time.Second, 200*time.Millisecond, "chunks were not flushed")
	}

	want := decode[map[string]int](t, d.direct(t, loki1, path, args...))
	for k, v := range decode[map[string]int](t, d.direct(t, loki2, path, args...)) {
		want[k] += v
	}
	require.Equal(t, want, decode[map[string]int](t, l.get(t, path, args...)))
}

// volumes flattens a volume response to bytes per app and timestamp.
func volumes(t *testing.T, resp response) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, s := range decode[queryResponse](t, resp).Data.Result {
		points := s.Values
		if s.Value != nil {
			points = append(points, s.Value)
		}
		for _, p := range points {
			var n int
			_, err := fmt.Sscan(fmt.Sprint(p[1]), &n)
			require.NoError(t, err)
			out[fmt.Sprintf("%s@%.3f", s.Metric["app"], p[0])] += n
		}
	}
	return out
}

func TestIndexVolume(t *testing.T) {
	d := pushDataset(t)
	// Gives loki2 a series with several steps, so it answers volume_range with a matrix as loki1 does.
	push(t, loki2, d.tenant, labels("shared"), entry{ts: d.base, line: "level=info status=200"})
	l := startLokxy(t, d.config())

	args := d.span("query", allLogs, "targetLabels", "app")
	for name, tc := range map[string]struct {
		path string
		args []string
	}{
		"volume":       {"/loki/api/v1/index/volume", args},
		"volume_range": {"/loki/api/v1/index/volume_range", append(args, "step", "60")},
		// Loki answers with a vector instead of a matrix when each series has one sample.
		"volume_range with a single step": {"/loki/api/v1/index/volume_range", append(args, "step", "3600")},
	} {
		t.Run(name, func(t *testing.T) {
			want := volumes(t, d.direct(t, loki1, tc.path, tc.args...))
			for k, v := range volumes(t, d.direct(t, loki2, tc.path, tc.args...)) {
				want[k] += v
			}
			require.NotEmpty(t, want)
			require.Equal(t, want, volumes(t, l.get(t, tc.path, tc.args...)))
		})
	}
}

func TestDetectedLabels(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	type label struct {
		Label       string `json:"label"`
		Cardinality int    `json:"cardinality"`
	}
	got := decode[struct {
		DetectedLabels []label `json:"detectedLabels"`
	}](t, l.get(t, "/loki/api/v1/detected_labels", d.span("query", allLogs)...))
	// Cardinalities are summed, so values present in both Lokis count twice.
	require.Equal(t, []label{{"app", 4}, {"job", 2}}, got.DetectedLabels)
}

func TestDetectedFields(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	type field struct {
		Label       string   `json:"label"`
		Type        string   `json:"type"`
		Cardinality int      `json:"cardinality"`
		Parsers     []string `json:"parsers"`
	}
	got := decode[struct {
		Fields []field `json:"fields"`
	}](t, l.get(t, "/loki/api/v1/detected_fields", d.span("query", allLogs)...))
	// Cardinalities are summed, so values present in both Lokis count twice.
	require.Equal(t, []field{
		{"level", "string", 4, []string{"logfmt"}},
		{"status", "int", 4, []string{"logfmt"}},
		{"trace_id", "string", 1, nil},
	}, got.Fields)
}

func TestDetectedFieldValues(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	// Loki returns the values as plain strings.
	got := decode[map[string]any](t, l.get(t, "/loki/api/v1/detected_field/level/values", d.span("query", allLogs)...))
	require.ElementsMatch(t, []any{"error", "info", "warn"}, got["values"])
}

func TestPatterns(t *testing.T) {
	d := dataset{tenant: newTenant(t), base: baseTime()}
	for _, loki := range []string{loki1, loki2} {
		var entries []entry
		for i := range 30 {
			entries = append(entries, entry{ts: d.base.Add(time.Duration(i) * time.Second), line: fmt.Sprintf("level=info status=200 msg=hello user=%d", i)})
		}
		push(t, loki, d.tenant, labels("shared"), entries...)
	}
	l := startLokxy(t, d.config())

	const path = "/loki/api/v1/patterns"
	args := d.span("query", allLogs)
	type pattern struct {
		Pattern string     `json:"pattern"`
		Level   string     `json:"level"`
		Samples [][2]int64 `json:"samples"`
	}
	patterns := func(resp response) []pattern {
		return decode[struct {
			Data []pattern `json:"data"`
		}](t, resp).Data
	}

	// Loki extracts patterns in the background.
	var one, two []pattern
	require.Eventually(t, func() bool {
		one, two = patterns(d.direct(t, loki1, path, args...)), patterns(d.direct(t, loki2, path, args...))
		return len(one) == 1 && len(two) == 1
	}, 30*time.Second, 200*time.Millisecond, "loki did not detect one pattern")
	require.Equal(t, one[0].Pattern, two[0].Pattern)

	// Counts are summed per pattern and level. Loki before 3.6 returns no level, so next to a
	// newer Loki its patterns stay separate.
	counts := func(patterns []pattern) map[string]int64 {
		out := map[string]int64{}
		for _, p := range patterns {
			for _, s := range p.Samples {
				out[fmt.Sprintf("%s level=%q @%d", p.Pattern, p.Level, s[0])] += s[1]
			}
		}
		return out
	}
	got := patterns(l.get(t, path, args...))
	require.Equal(t, counts(append(one, two...)), counts(got))
	if one[0].Level == two[0].Level {
		require.Len(t, got, 1, "the same pattern was not merged")
	}
}

func TestContentType(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	for _, path := range []string{
		"query_range", "query", "labels", "label/app/values", "series", "index/stats", "index/volume", "index/volume_range",
		"detected_labels", "detected_fields", "detected_field/level/values", "patterns",
	} {
		t.Run(path, func(t *testing.T) {
			resp := l.get(t, "/loki/api/v1/"+path, d.span("query", `count_over_time({job="e2e"}[1m])`, "match[]", allLogs)...)
			if resp.status != http.StatusOK { // endpoints that accept only a log selector
				resp = l.get(t, "/loki/api/v1/"+path, d.span("query", allLogs)...)
			}
			require.Equal(t, http.StatusOK, resp.status, resp.body)
			require.Contains(t, resp.header.Get("Content-Type"), "application/json")
		})
	}
}
