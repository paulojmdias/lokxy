package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cfg "github.com/paulojmdias/lokxy/pkg/config"
)

const (
	day        = 24 * time.Hour
	labelsPath = "/loki/api/v1/labels"
)

var testNow = time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) string { return strconv.FormatInt(testNow.Add(-d).UnixNano(), 10) }

// timedGroups has a backend for the last 30 days, one for what is older, one
// that stopped on 20 June, and one without a range.
func timedGroups() []cfg.ServerGroup {
	month := -30 * day
	return []cfg.ServerGroup{
		{Name: "recent", RelativeTimeRange: &cfg.RelativeTimeRange{Start: &month}},
		{Name: "archive", RelativeTimeRange: &cfg.RelativeTimeRange{End: &month}},
		{Name: "stopped", AbsoluteTimeRange: &cfg.AbsoluteTimeRange{End: time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)}},
		{Name: "any"},
	}
}

func selected(groups []cfg.ServerGroup) string {
	var names []string
	for _, sg := range groups {
		names = append(names, sg.Name)
	}
	return strings.Join(names, " ")
}

func TestSelectByTime(t *testing.T) {
	const (
		all    = "recent archive stopped any"
		recent = "recent any"
		old    = "archive stopped any"
		logs   = `{app="a"}`
	)
	for name, tt := range map[string]struct {
		path  string
		query string
		start string
		end   string
		time  string
		since string
		want  string
	}{
		"recent":                    {query: logs, start: ago(time.Hour), end: ago(0), want: recent},
		"old":                       {query: logs, start: ago(50 * day), end: ago(40 * day), want: old},
		"across every boundary":     {query: logs, start: ago(40 * day), end: ago(0), want: all},
		"after the stopped one":     {query: logs, start: ago(5 * day), end: ago(0), want: recent},
		"touches the stopped one":   {query: logs, start: ago(11*day + 12*time.Hour), end: ago(0), want: "recent stopped any"},
		"no times":                  {query: logs, want: recent},
		"no start":                  {query: logs, end: ago(40 * day), want: old},
		"end in the future":         {query: logs, end: ago(-60 * day), want: recent},
		"seconds":                   {query: logs, start: strconv.FormatInt(testNow.Unix()-60, 10), end: strconv.FormatInt(testNow.Unix(), 10), want: recent},
		"decimal seconds":           {query: logs, start: strconv.FormatInt(testNow.Unix()-60, 10) + ".123", end: strconv.FormatInt(testNow.Unix(), 10) + ".5", want: recent},
		"RFC 3339":                  {query: logs, start: "2026-07-01T11:00:00Z", end: "2026-07-01T14:00:00.123+02:00", want: recent},
		"since":                     {query: logs, since: "1h", want: all},
		"bad start":                 {query: logs, start: "yesterday", end: ago(0), want: all},
		"bad end":                   {query: logs, start: ago(time.Hour), end: "now", want: all},
		"huge decimal":              {query: logs, start: "1e300.0", end: "9999999999999999999999.0", want: all},
		"range":                     {query: `rate({app="a"}[35d])`, start: ago(time.Hour), end: ago(0), want: all},
		"range with spaces":         {query: `rate({app="a"}[ 35d ])`, start: ago(time.Hour), end: ago(0), want: all},
		"short range":               {query: `rate({app="a"}[5m])`, start: ago(time.Hour), end: ago(0), want: recent},
		"Go duration":               {query: `rate({app="a"}[840.5h])`, start: ago(time.Hour), end: ago(0), want: all},
		"offset":                    {query: `rate({app="a"}[5m] offset 35d)`, start: ago(time.Hour), end: ago(0), want: all},
		"OFFSET":                    {query: `rate({app="a"}[5m] OFFSET 5w)`, start: ago(time.Hour), end: ago(0), want: all},
		"range and offset add up":   {query: `rate({app="a"}[2w] offset 17d)`, start: ago(time.Hour), end: ago(0), want: all},
		"negative offset":           {query: `rate({app="a"}[5m] offset -35d)`, start: ago(50 * day), end: ago(40 * day), want: all},
		"longest of several":        {query: `rate({app="a"}[5m]) / rate({app="a"}[35d]) / rate({app="a"}[1m])`, start: ago(time.Hour), end: ago(0), want: all},
		"range in a string":         {query: `{app="a"} |= "[35d] offset 35d"`, start: ago(time.Hour), end: ago(0), want: recent},
		"range in a raw string":     {query: "{app=\"a\"} |~ `[0-9]+ offset`", start: ago(time.Hour), end: ago(0), want: recent},
		"range after a string":      {query: `count_over_time({app="a"} |= "[" [35d])`, start: ago(time.Hour), end: ago(0), want: all},
		"label called offset":       {query: `{app="a"} | offset="1"`, start: ago(time.Hour), end: ago(0), want: all},
		"bad range":                 {query: `rate({app="a"}[$__auto])`, start: ago(time.Hour), end: ago(0), want: all},
		"range never closed":        {query: `rate({app="a"}[5m`, start: ago(time.Hour), end: ago(0), want: all},
		"offset overflow":           {query: `rate({app="a"}[5m] offset 99999999h)`, start: ago(time.Hour), end: ago(0), want: all},
		"string never closed":       {query: `{app="a`, start: ago(time.Hour), end: ago(0), want: all},
		"comment":                   {query: "{app=\"a\"} # [35d]", start: ago(time.Hour), end: ago(0), want: all},
		"long query":                {query: logs + strings.Repeat(" ", maxTimedQuery), start: ago(time.Hour), end: ago(0), want: all},
		"instant":                   {path: queryPath, query: `rate({app="a"}[5m])`, time: ago(0), want: recent},
		"instant without a time":    {path: queryPath, query: `rate({app="a"}[5m])`, want: recent},
		"instant, long range":       {path: queryPath, query: `count_over_time({app="a"}[35d])`, time: ago(0), want: all},
		"old instant":               {path: queryPath, query: `rate({app="a"}[5m])`, time: ago(40 * day), want: old},
		"instant with a bad time":   {path: queryPath, query: `rate({app="a"}[5m])`, time: "x", want: all},
		"labels":                    {path: labelsPath, start: ago(time.Hour), end: ago(0), want: recent},
		"tail":                      {path: tailPath, query: logs, want: recent},
		"tail from an old start":    {path: tailPath, query: logs, start: ago(40 * day), end: ago(35 * day), want: all},
		"unknown endpoint, no time": {path: "/", want: all},
	} {
		t.Run(name, func(t *testing.T) {
			values := url.Values{}
			for key, value := range map[string]string{"query": tt.query, "start": tt.start, "end": tt.end, "time": tt.time, "since": tt.since} {
				if value != "" {
					values.Set(key, value)
				}
			}
			if tt.path == "" {
				tt.path = "/loki/api/v1/query_range"
			}

			get := httptest.NewRequest(http.MethodGet, tt.path+"?"+values.Encode(), nil)
			get.Pattern = tt.path
			assert.Equal(t, tt.want, selected(selectByTime(timedGroups(), get, nil, testNow)), "GET")

			post := httptest.NewRequest(http.MethodPost, tt.path, nil)
			post.Pattern = tt.path
			post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			assert.Equal(t, tt.want, selected(selectByTime(timedGroups(), post, []byte(values.Encode()), testNow)), "POST")
		})
	}
}

func TestSelectByTime_BodyBeforeURL(t *testing.T) {
	// Loki takes the value in the body when both have it.
	r := httptest.NewRequest(http.MethodPost, labelsPath+"?start="+ago(50*day)+"&end="+ago(40*day), nil)
	r.Pattern = labelsPath
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body := []byte("start=" + ago(time.Hour) + "&end=" + ago(0))
	assert.Equal(t, "recent any", selected(selectByTime(timedGroups(), r, body, testNow)))

	r.URL.RawQuery = "start=%zz"
	assert.Equal(t, "recent archive stopped any", selected(selectByTime(timedGroups(), r, body, testNow)))
}

func TestSelectByTime_NoBackendForThePeriod(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, labelsPath+"?start="+ago(50*day)+"&end="+ago(40*day), nil)
	r.Pattern = labelsPath
	assert.Equal(t, "recent", selected(selectByTime(timedGroups()[:1], r, nil, testNow)))
}

func TestMayHaveData_BothRanges(t *testing.T) {
	month := -30 * day
	sg := cfg.ServerGroup{
		RelativeTimeRange: &cfg.RelativeTimeRange{Start: &month},
		AbsoluteTimeRange: &cfg.AbsoluteTimeRange{Start: testNow.Add(-10 * day)},
	}
	assert.True(t, mayHaveData(sg, testNow.Add(-day), testNow, testNow))
	assert.False(t, mayHaveData(sg, testNow.Add(-20*day), testNow.Add(-15*day), testNow))
	assert.False(t, mayHaveData(sg, testNow.Add(-50*day), testNow.Add(-40*day), testNow))
}

// TestProxy_TimeRange checks the routes, a reload, and that the request does not change.
func TestProxy_TimeRange(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	backend := func(name string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			asked = append(asked, name+" "+r.URL.RawQuery+string(body))
			mu.Unlock()
			if name == "archive" || r.URL.Path == tailPath {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":["a"]}`))
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		defer func() { asked = nil }()
		return asked
	}

	config := mkConfig(backend("recent"), backend("archive"))
	without := *config
	without.ServerGroups = append([]cfg.ServerGroup(nil), config.ServerGroups...)
	month := -30 * day
	config.ServerGroups[0].RelativeTimeRange = &cfg.RelativeTimeRange{Start: &month}
	config.ServerGroups[1].RelativeTimeRange = &cfg.RelativeTimeRange{End: &month}

	p, err := New(log.NewNopLogger(), config)
	require.NoError(t, err)
	lokxy := httptest.NewServer(http.HandlerFunc(p.Handler()))
	t.Cleanup(lokxy.Close)
	params := "start=" + strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)

	get := func() int {
		resp, err := http.Get(lokxy.URL + labelsPath + "?" + params)
		require.NoError(t, err)
		defer resp.Body.Close()
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusOK, get(), "the archive is down, but not needed")
	assert.Equal(t, []string{"recent " + params}, take())

	resp, err := http.PostForm(lokxy.URL+labelsPath, url.Values{"start": {strings.TrimPrefix(params, "start=")}})
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, []string{"recent " + params}, take())

	conn, tailResp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(lokxy.URL, "http")+tailPath+"?query=%7Ba%3D%22b%22%7D", nil)
	require.NoError(t, err)
	defer tailResp.Body.Close()
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, _ = conn.ReadMessage() // Lokxy has tried its backends by then.
	for _, request := range take() {
		assert.NotContains(t, request, "archive")
	}

	require.NoError(t, p.ApplyConfig(&without))
	assert.NotEqual(t, http.StatusOK, get(), "without ranges, the archive is needed again")
}

func FuzzQueryReach(f *testing.F) {
	for _, seed := range []string{`rate({app="a"}[5m] offset 1d)`, `{a="b"} |~ "[0-9]"`, `[`, `offset -`, "`", `{a='b'}`, `[5m]#`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, query string) {
		lookback, offset, lookahead, ok := queryReach(query)
		if ok && (lookback < 0 || offset < 0 || lookahead < 0) {
			t.Fatalf("negative reach for %q: %v %v %v", query, lookback, offset, lookahead)
		}
	})
}
