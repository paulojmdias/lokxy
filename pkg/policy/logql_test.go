package policy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/stretchr/testify/require"
)

func TestIsCatchAll(t *testing.T) {
	tests := []struct {
		t    labels.MatchType
		v    string
		want bool
	}{
		{labels.MatchRegexp, ".*", true},
		{labels.MatchRegexp, ".+", true},
		{labels.MatchRegexp, ".*?", true},
		{labels.MatchRegexp, ".+?", true},
		{labels.MatchRegexp, "pay.*", false},
		{labels.MatchNotEqual, "", true},
		{labels.MatchNotEqual, "x", false},
		{labels.MatchNotRegexp, "", true},
		{labels.MatchNotRegexp, "x", false},
		{labels.MatchEqual, "", false},
		{labels.MatchEqual, ".*", false},
	}
	for _, tc := range tests {
		m, err := labels.NewMatcher(tc.t, "l", tc.v)
		require.NoError(t, err)
		require.Equal(t, tc.want, isCatchAll(m), "%s%q", tc.t, tc.v)
	}
}

func TestParseGroups(t *testing.T) {
	tests := []struct {
		q    string
		want int
		err  bool
	}{
		{`{a="b"}`, 1, false},
		{`{}`, 1, false},
		{`{app=~".*", ns!=""}`, 1, false},
		{`vector(1)+vector(1)`, 0, false},
		{`rate({a="b"}[5m]) / rate({c="d"}[5m])`, 2, false},
		{`sum(rate({a="b"}[5m])) / rate({}[1m])`, 2, false},
		{`{a="b"} |= "x"`, 1, false},
		{`{a=`, 0, true},
		// parse fine, but MatcherGroups reports the deferred AST error
		{`quantile_over_time({a="b"}[5m])`, 0, true},
		{`rate({a="b"}[5m]) + 1e999`, 0, true},
	}
	for _, tc := range tests {
		g, err := parseGroups(tc.q)
		if tc.err {
			require.Error(t, err, tc.q)
			continue
		}
		require.NoError(t, err, tc.q)
		require.Len(t, g, tc.want, tc.q)
	}
}

func TestLexCost(t *testing.T) {
	long := strings.Repeat("a", 40000) // (40 KB)^2 alone exceeds maxLexCost
	tests := []struct {
		name string
		q    string
		over bool
	}{
		{"function-named label before a long tail", `{rate="x"} |= "` + long + `"`, true},
		{"uppercase is matched too", `{RATE="x"} |= "` + long + `"`, true},
		{"non-function label", `{app="x"} |= "` + long + `"`, false},
		{"real calls", `sum by (level) (rate({app="x"} |= "` + long + `" [5m]))`, false},
		{"uncalled conversion name", `{app="x"} | logfmt | duration > 10s |~ "` + long + `"`, true},
		{"same filter at the end is cheap", `{app="x"} | logfmt |~ "` + long + `" | duration > 10s`, false},
		{"BY and WITHOUT in any case", `SUM BY (a) (COUNT_OVER_TIME({app="x"}[5m])) or sum Without (b) (vector(0)) # ` + long, false},
		{"call after spaces", `count_over_time  ({app="x"} |= "` + long + `" [5m])`, false},
		{"without clause", `sum without (pod) (rate({app="x"}[5m])) or vector(0) # ` + long, false},
		{"name only inside a string", `{app="x"} |= "rate rate rate ` + long + `"`, false},
		{"name inside a raw string", "{app=\"x\"} |= `rate " + long + "`", false},
		{"name inside a char literal", `{app="x"} |= 'rate' |= "` + long + `"`, false},
		{"escaped quote stays in the string", `{app="x"} |= "a\" rate \"" |= "` + long + `"`, false},
		{"name in a hash comment", "{app=\"x\"} # rate\n |= \"" + long + `"`, false},
		{"name in a line comment", "{app=\"x\"} // rate\n |= \"" + long + `"`, false},
		{"name in a block comment", `{app="x"} /* rate */ |= "` + long + `"`, false},
		{"unterminated string is scanned as code", `{app="x"} |= "rate` + "\n" + long, true},
		{"unterminated raw string is scanned as code", "{app=\"x\"} |= `rate " + long, true},
		{"unterminated block comment is scanned as code", `{app="x"} /* rate ` + long, true},
		{"line comment at end", `{rate="x"} |= "` + long + `" // done`, true},
		{"unicode identifiers", `{größe="x", ip="1"} |= "` + long + `"`, true},
		{"digits split identifiers", `{app="x"} |= "y" [5m]` + long, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.over, lexCost(tc.q, maxLexCost) > maxLexCost, "cost %d", lexCost(tc.q, maxLexCost))
		})
	}
}

func TestLexCostIsLinear(t *testing.T) {
	// 2000 labels named rate take Loki's parser about 90 s; the estimate stops at the limit
	q := "{" + strings.TrimSuffix(strings.Repeat(`rate="x",`, 2000), ",") + "}"
	start := time.Now()
	require.Greater(t, lexCost(q, maxLexCost), maxLexCost)
	// 25k calls cost nothing, and checking each one must not rescan the rest of the query
	calls := strings.Repeat("Rate(", 25000)
	require.Zero(t, lexCost(calls, maxLexCost))
	require.Less(t, time.Since(start), time.Second)
}

func TestExtractQueries(t *testing.T) {
	form := url.Values{"query": {`{a="b"}`}}.Encode()
	tests := []struct {
		name    string
		req     func() *http.Request
		pattern string
		want    []string
	}{
		{"get query", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?query="+url.QueryEscape(`{a="b"}`), nil)
		}, EndpointQuery, []string{`{a="b"}`}},
		{"absent", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x", nil)
		}, EndpointQuery, nil},
		{"labels without query is {}", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x", nil)
		}, EndpointLabels, []string{"{}"}},
		{"label values without query is {}", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?query=", nil)
		}, EndpointLabelValues, []string{"{}"}},
		{"detected_labels without query is {}", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x", nil)
		}, EndpointDetectedLabels, []string{"{}"}},
		{"detected_fields without query stays empty", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x", nil)
		}, EndpointDetectedFields, nil},
		{"labels with query", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?query=%7Ba%3D%22b%22%7D", nil)
		}, EndpointLabels, []string{`{a="b"}`}},
		{"explicit empty query is kept", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?query=", nil)
		}, EndpointQuery, []string{""}},
		{"series empty match[] is kept", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?match[]=", nil)
		}, EndpointSeries, []string{""}},
		{"series empty among values", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?match[]=&match[]="+url.QueryEscape(`{a="b"}`), nil)
		}, EndpointSeries, []string{"", `{a="b"}`}},
		{"series match[]", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?match[]="+url.QueryEscape(`{a="b"}`)+"&match[]="+url.QueryEscape(`{c=~".+"}`), nil)
		}, EndpointSeries, []string{`{a="b"}`, `{c=~".+"}`}},
		{"series ignores query, no match is {}", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?query=%7Ba%3D%22b%22%7D", nil)
		}, EndpointSeries, []string{"{}"}},
		{"series match without brackets", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?match="+url.QueryEscape(`{a="b"}`)+"&match[]="+url.QueryEscape(`{c="d"}`), nil)
		}, EndpointSeries, []string{`{c="d"}`, `{a="b"}`}},
		{"post form", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(form))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return r
		}, EndpointQueryRange, []string{`{a="b"}`}},
		{"post with url and body", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/x?match[]="+url.QueryEscape(`{u="1"}`),
				strings.NewReader(url.Values{"match[]": {`{b="2"}`}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
			return r
		}, EndpointSeries, []string{`{b="2"}`, `{u="1"}`}},
		{"duplicate query uses the first", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?query=%7B%7D&query=%7Ba%3D", nil)
		}, EndpointQuery, []string{"{}"}},
		{"empty first query wins", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/x?query=&query=%7B%7D", nil)
		}, EndpointQuery, []string{""}},
		{"post body query wins over url", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/x?query=%7Ba%3D", strings.NewReader(form))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return r
		}, EndpointQueryRange, []string{`{a="b"}`}},
		{"post json body ignored", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/x?query="+url.QueryEscape(`{a="b"}`), strings.NewReader(`{"query":"100%"}`))
			r.Header.Set("Content-Type", "application/json")
			return r
		}, EndpointQuery, []string{`{a="b"}`}},
		{"post no content type ignored", func() *http.Request {
			return httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(form))
		}, EndpointQuery, nil},
		{"post no body", func() *http.Request {
			return httptest.NewRequest(http.MethodPost, "/x?query="+url.QueryEscape(`{a="b"}`), nil)
		}, EndpointQuery, []string{`{a="b"}`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExtractQueries(tc.req(), tc.pattern)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestExtractQueriesRestoresBody(t *testing.T) {
	form := url.Values{"query": {`{a="b"}`}, "start": {"1"}}.Encode()
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(form))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, err := ExtractQueries(r, EndpointQueryRange)
	require.NoError(t, err)
	b, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	require.Equal(t, form, string(b))
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestExtractQueriesErrors(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/x", errReader{})
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, err := ExtractQueries(r, EndpointQuery)
	require.Error(t, err)

	big := "query=" + strings.Repeat("a", maxFormSize)
	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(big))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, err = ExtractQueries(r, EndpointQuery)
	require.ErrorContains(t, err, "too large")
	rest, rerr := io.ReadAll(r.Body)
	require.NoError(t, rerr)
	require.Equal(t, big, string(rest), "body is still fully readable")

	r = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("query=%zz"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, err = ExtractQueries(r, EndpointQuery)
	require.Error(t, err)
}
