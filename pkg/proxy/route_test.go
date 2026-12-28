package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	cfg "github.com/paulojmdias/lokxy/pkg/config"
)

func routeConfig(urls ...string) *cfg.Config {
	config := mkConfig(urls...)
	for i, l := range []map[string][]string{
		{"cluster": {"eu-1", "eu-2"}, "env": {"prod"}},
		{"cluster": {"us-1", "both"}},
		{"cluster": {"both", ""}},
		nil,
	} {
		config.ServerGroups[i].MatchLabels = l
	}
	return config
}

func TestRouteServerGroups(t *testing.T) {
	const all = "sg1 sg2 sg3 sg4"
	for query, want := range map[string]string{
		`{cluster="eu-1"}`:                                     "sg1 sg4",
		`{cluster=~"eu-.*", app="web"} |= "x"`:                 "sg1 sg4",
		`{cluster="both"}`:                                     "sg2 sg3 sg4",
		`{cluster="us-1"}`:                                     "sg2 sg4",
		`{app="web", cluster!="us-1"}`:                         all,
		`{app="web", cluster!~"us-1|both"}`:                    "sg1 sg3 sg4",
		`{app="web", cluster=""}`:                              "sg3 sg4",
		`{cluster=~"eu.*", cluster!~".*[12]"}`:                 "sg4",
		`{cluster="eu-1", env="dev"}`:                          "sg4",
		`{app="web"}`:                                          all,
		`{app="web"} | cluster="eu-1"`:                         all,
		`{}`:                                                   all,
		`{cluster="eu-1`:                                       all,
		`{cluster="eu-1"} |= "{cluster=\"us-1\"}"`:             "sg1 sg4",
		"{cluster=`eu-1`} |= `}` | line_format `{{.app}}`":     "sg1 sg4",
		"{cluster=\"eu-1\"} # it's \"\n or {cluster=\"us-1\"}": all,
		"{cluster=\"eu-1\"} // \"\n / {cluster=\"us-1\"}":      "sg1 sg2 sg4",
		`{cluster="eu-1", app=~"x{1000}"}`:                     all,
		`{cluster=~".+"}`:                                      all,
		`{cluster=~".*", app="web"}`:                           all,
		`{app="web", cluster!~".+"}`:                           "sg3 sg4",
		`{cluster=~"eu"}`:                                      "sg4",
		`{cluster=~"eu-[12]"}`:                                 "sg1 sg4",
		`{cluster=~"(?i)EU-1"}`:                                "sg1 sg4",
		`{cluster=~"eu-1|us-1"}`:                               "sg1 sg2 sg4",
		"{cluster=~`eu-\\d`}":                                  "sg1 sg4",
		`{cluster=~"eu-("}`:                                    all,
		`{cluster=}`:                                           all,
		`{cluster="eu-1"}}`:                                    all,
		``:                                                     all,
		`vector(1)+vector(1)`:                                  all,
		`sum by (app) (rate({cluster="eu-1"}[1m]))`:            "sg1 sg4",
		`sum(rate({cluster="eu-1"}[1m])) or vector(0)`:         "sg1 sg4",
		`sum(rate({cluster="eu-1"}[1m])) / sum(rate({cluster="us-1"}[1m]))`:                       "sg1 sg2 sg4",
		`sum(rate({cluster="eu-1"}[1m])) / sum(rate({app="web"}[1m]))`:                            all,
		`variants(count_over_time({cluster="us-1"}[1m])) of ({cluster="us-1"}[1m])`:               "sg2 sg4",
		`{cluster="eu-1"} |= "` + strings.Repeat("x", maxRoutedQuery) + `"`:                       all,
		`label_replace(rate({cluster="eu-1"}[1m]), "cluster", "us-1", "app", ".*")`:               "sg1 sg4",
		`quantile_over_time(0.9, {cluster="eu-1"} | json | unwrap ms [1m]) by (cluster) > bool 1`: "sg1 sg4",
	} {
		form := "query=" + url.QueryEscape(query)
		get := httptest.NewRequest(http.MethodGet, "/loki/api/v1/query_range?"+form, nil)
		post := httptest.NewRequest(http.MethodPost, "/loki/api/v1/query_range", nil)
		groups := routeConfig("a", "b", "c", "d").ServerGroups
		require.Equal(t, want, groupNames(routeServerGroups(log.NewNopLogger(), groups, get, nil)), "GET %.100s", query)
		require.Equal(t, want, groupNames(routeServerGroups(log.NewNopLogger(), groups, post, []byte(form))), "POST %.100s", query)
	}
}

func TestRouteServerGroups_Parameters(t *testing.T) {
	eu, us := url.QueryEscape(`{cluster="eu-1"}`), url.QueryEscape(`{cluster="us-1"}`)
	for target, want := range map[string]string{
		"/loki/api/v1/series?match[]=" + eu:                     "sg1 sg4",
		"/loki/api/v1/series?match[]=" + eu + "&match=" + us:    "sg1 sg2 sg4",
		"/loki/api/v1/series":                                   "sg1 sg2 sg3 sg4",
		"/loki/api/v1/labels":                                   "sg1 sg2 sg3 sg4",
		"/loki/api/v1/labels?query=" + eu:                       "sg1 sg4",
		"/loki/api/v1/labels?match[]=" + eu:                     "sg1 sg2 sg3 sg4",
		"/loki/api/v1/labels?query=&query=" + eu:                "sg1 sg2 sg3 sg4",
		"/loki/api/v1/query?query=" + eu + "&query=" + us:       "sg1 sg2 sg4",
		"/loki/api/v1/query?query=" + eu + "&x=%zz":             "sg1 sg2 sg3 sg4",
		"/loki/api/v1/label/cluster/values?start=1&query=" + us: "sg2 sg4",
	} {
		groups := routeConfig("a", "b", "c", "d").ServerGroups
		require.Equal(t, want, groupNames(routeServerGroups(log.NewNopLogger(), groups, httptest.NewRequest(http.MethodGet, target, nil), nil)), target)
	}

	// Without match_labels, and when only other backends match, nothing changes.
	groups := mkConfig("a", "b").ServerGroups
	r := httptest.NewRequest(http.MethodGet, "/loki/api/v1/query?query="+eu, nil)
	require.Equal(t, "sg1 sg2", groupNames(routeServerGroups(log.NewNopLogger(), groups, r, nil)))
	groups[0].MatchLabels = map[string][]string{"cluster": {"x"}}
	groups[1].MatchLabels = map[string][]string{"cluster": {"y"}}
	require.Equal(t, "sg1 sg2", groupNames(routeServerGroups(log.NewNopLogger(), groups, r, nil)))
}

func TestRouteServerGroups_LogsSkipped(t *testing.T) {
	for query, want := range map[string]string{
		`{cluster="eu-1"}`: "level=info msg=\"Skipped backends\" path=/loki/api/v1/query skipped=sg2,sg3\n",
		`{app="web"}`:      "",
	} {
		var logs strings.Builder
		r := httptest.NewRequest(http.MethodGet, "/loki/api/v1/query?query="+url.QueryEscape(query), nil)
		routeServerGroups(log.NewLogfmtLogger(&logs), routeConfig("a", "b", "c", "d").ServerGroups, r, nil)
		require.Equal(t, want, logs.String(), query)
	}
}

func groupNames(groups []cfg.ServerGroup) string {
	names := make([]string, 0, len(groups))
	for _, sg := range groups {
		names = append(names, sg.Name)
	}
	return strings.Join(names, " ")
}

func TestProxy_SkipsBackendsByLabel(t *testing.T) {
	var mu sync.Mutex
	got := map[string]int{}
	backend := func(name string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got[name]++
			mu.Unlock()
			if websocket.IsWebSocketUpgrade(r) {
				up := websocket.Upgrader{}
				if c, err := up.Upgrade(w, r, nil); err == nil {
					defer c.Close()
					_ = c.WriteMessage(websocket.TextMessage, []byte(`{"streams":[{"stream":{"app":"web"},"values":[["1","`+name+`"]]}]}`))
					_, _, _ = c.ReadMessage()
				}
				return
			}
			_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"streams","result":[]}}`)
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	config := mkConfig(backend("eu"), "http://127.0.0.1:1") // The second backend is down.
	config.ServerGroups[0].MatchLabels = map[string][]string{"cluster": {"eu"}}
	config.ServerGroups[1].MatchLabels = map[string][]string{"cluster": {"us"}}
	lokxy := httptest.NewServer(mustMux(t, log.NewNopLogger(), config))
	defer lokxy.Close()
	form := url.Values{"query": {`{cluster="eu"}`}}

	resp, err := http.Get(lokxy.URL + "/loki/api/v1/query_range?" + form.Encode())
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	resp, err = http.PostForm(lokxy.URL+"/loki/api/v1/query_range", form)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	resp, err = http.Get(lokxy.URL + "/loki/api/v1/query_range?query=" + url.QueryEscape(`{app="web"}`))
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusBadGateway, resp.StatusCode, "a query for every backend still fails")

	// A tail for the backend that is down must not reach the other one.
	mu.Lock()
	clear(got)
	mu.Unlock()
	tail := "ws" + strings.TrimPrefix(lokxy.URL, "http") + "/loki/api/v1/tail?query="
	if c, resp, err := websocket.DefaultDialer.Dial(tail+url.QueryEscape(`{cluster="us"}`), nil); err == nil {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _, _ = c.ReadMessage() // Lokxy closes the tail once no backend is left.
		c.Close()
		resp.Body.Close()
	}
	mu.Lock()
	require.Zero(t, got["eu"])
	mu.Unlock()

	c, resp, err := websocket.DefaultDialer.Dial(tail+url.QueryEscape(`{cluster="eu"}`), nil)
	require.NoError(t, err)
	defer resp.Body.Close()
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, msg, err := c.ReadMessage()
	require.NoError(t, err)
	require.Contains(t, string(msg), `"eu"`)
}

func BenchmarkRouteServerGroups(b *testing.B) {
	groups := routeConfig("a", "b", "c", "d").ServerGroups
	for name, query := range map[string]string{
		"typical": `sum by (app) (rate({cluster="eu-1", app=~"web|db"} |= "error" | json | status >= 500 [5m]))`,
		"regexes": `{cluster=~"` + strings.Repeat("x{1000}", (maxRoutedQuery-20)/7) + `"}`,
		"longest": `{cluster="eu-1"} | ` + strings.Repeat("duration>1 or ", (maxRoutedQuery-40)/14) + "duration>1",
	} {
		b.Run(name, func(b *testing.B) {
			r := httptest.NewRequest(http.MethodGet, "/loki/api/v1/query_range?query="+url.QueryEscape(query), nil)
			for b.Loop() {
				routeServerGroups(log.NewNopLogger(), groups, r, nil)
			}
		})
	}
}
