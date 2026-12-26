package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-kit/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cfg "github.com/paulojmdias/lokxy/pkg/config"
	"github.com/paulojmdias/lokxy/pkg/featuregates"
)

// metricBackend answers count_over_time with a vector, and refuses the queries
// that contain one of the refused strings.
func metricBackend(t *testing.T, value, status int, refused ...string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := mkUpstreamServer(t, map[string]http.HandlerFunc{
		"/loki/api/v1/query": func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			query := r.FormValue("query")
			for _, s := range refused {
				if strings.Contains(query, s) && !strings.HasPrefix(query, "topk") {
					http.Error(w, "maximum number of series (500) reached", status)
					return
				}
			}
			ns, err := strconv.ParseInt(r.FormValue("time"), 10, 64)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"app":"a"},"value":[%d,"%d"]}],"stats":{}}}`, ns/1e9, value)
		},
	})
	return srv, &requests
}

func queryValues(t *testing.T, w *httptest.ResponseRecorder) (values, warnings []string) {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var response struct {
		Warnings []string
		Data     struct {
			Result []struct{ Value []any }
		}
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	for _, r := range response.Data.Result {
		values = append(values, fmt.Sprint(r.Value[1]))
	}
	return values, response.Warnings
}

func setQueryAwareMerge(t *testing.T, enabled bool) {
	t.Helper()
	gate := featuregates.QueryAwareMerge
	before := gate.IsEnabled()
	require.NoError(t, featuregates.Registry.Set(gate.ID(), enabled))
	t.Cleanup(func() { require.NoError(t, featuregates.Registry.Set(gate.ID(), before)) })
}

func TestProxy_MetricQuery_GateIsOffByDefault(t *testing.T) {
	assert.False(t, featuregates.QueryAwareMerge.IsEnabled())

	first, requests := metricBackend(t, 3, http.StatusOK)
	second, _ := metricBackend(t, 4, http.StatusOK)
	mux := mustMux(t, log.NewNopLogger(), mkConfig(first.URL, second.URL))
	params := url.Values{"query": {`sum by (app) (count_over_time({app="a"}[5m])) > 6`}, "time": {"1800000000000000000"}}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/loki/api/v1/query?"+params.Encode(), nil))

	values, warnings := queryValues(t, w)
	require.Len(t, values, 1)
	assert.Contains(t, []string{"3", "4"}, values[0])
	assert.Empty(t, warnings)
	assert.Equal(t, int32(1), requests.Load())
}

func TestProxy_MetricQuery(t *testing.T) {
	setQueryAwareMerge(t, true)
	const total = `sum by (app) (count_over_time({app="a"}[5m]))`
	const top = `topk(1, sum by (app) (count_over_time({app="a"}[5m])))`
	for name, tt := range map[string]struct {
		query    string
		method   string
		status   int
		refused  []string
		edit     func(*cfg.Config)
		values   []string
		warning  string
		wantCode int
		requests int32
	}{
		"GET":             {query: total, values: []string{"7"}, requests: 1},
		"POST":            {query: total, method: http.MethodPost, values: []string{"7"}, requests: 1},
		"evaluated":       {query: total + ` > 6`, values: []string{"7"}, requests: 1},
		"evaluated, none": {query: total + ` > 7`, requests: 1},
		"one backend": {
			query: total, edit: func(c *cfg.Config) { c.ServerGroups = c.ServerGroups[:1] },
			values: []string{"3"}, requests: 1,
		},
		"part refused": {
			query: top, status: http.StatusBadRequest, refused: []string{"count_over_time"},
			values: []string{"3"}, warning: "could not be evaluated", requests: 2,
		},
		// Ignoring the backend here would hide its data without a warning.
		"part refused by an optional backend": {
			query: top, status: http.StatusBadRequest, refused: []string{"count_over_time"},
			edit:   func(c *cfg.Config) { c.ServerGroups[0].IgnoreError = true; c.ServerGroups[1].IgnoreError = true },
			values: []string{"3"}, warning: "could not be evaluated", requests: 2,
		},
		"backend fails": {
			query: top, status: http.StatusServiceUnavailable, refused: []string{"count_over_time"},
			wantCode: http.StatusServiceUnavailable, requests: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			first, requests := metricBackend(t, 3, tt.status, tt.refused...)
			second, _ := metricBackend(t, 4, http.StatusOK)
			config := mkConfig(first.URL, second.URL)
			if tt.edit != nil {
				tt.edit(config)
			}
			mux := mustMux(t, log.NewNopLogger(), config)

			params := url.Values{"query": {tt.query}, "time": {"1800000000000000000"}}
			req := httptest.NewRequest(http.MethodGet, "/loki/api/v1/query?"+params.Encode(), nil)
			if tt.method == http.MethodPost {
				req = httptest.NewRequest(http.MethodPost, "/loki/api/v1/query", strings.NewReader(params.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			assert.Equal(t, tt.requests, requests.Load())
			if tt.wantCode != 0 {
				assert.Equal(t, tt.wantCode, w.Code)
				return
			}
			values, warnings := queryValues(t, w)
			if tt.warning == "" {
				assert.Equal(t, tt.values, values)
				assert.Empty(t, warnings)
				return
			}
			// The merge without evaluating keeps the first answer that arrives.
			require.Len(t, values, 1)
			assert.Contains(t, []string{"3", "4"}, values[0])
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], tt.warning)
			assert.Contains(t, warnings[0], "maximum number of series")
		})
	}
}
