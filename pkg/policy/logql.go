package policy

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"

	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/prometheus/prometheus/model/labels"
)

// Route patterns of the inner ServeMux that the engine knows about.
const (
	EndpointQuery          = "/loki/api/v1/query"
	EndpointQueryRange     = "/loki/api/v1/query_range"
	EndpointTail           = "/loki/api/v1/tail"
	EndpointSeries         = "/loki/api/v1/series"
	EndpointIndexStats     = "/loki/api/v1/index/stats"
	EndpointIndexVolume    = "/loki/api/v1/index/volume"
	EndpointIndexVolumeRng = "/loki/api/v1/index/volume_range"
	EndpointPatterns       = "/loki/api/v1/patterns"
	EndpointDetectedLabels = "/loki/api/v1/detected_labels"
	EndpointDetectedFields = "/loki/api/v1/detected_fields"
	EndpointDetectedValues = "/loki/api/v1/detected_field/{name}/values"
	EndpointLabels         = "/loki/api/v1/labels"
	EndpointLabelValues    = "/loki/api/v1/label/{name}/values"

	// PatternUnrouted is the inner mux pattern for paths with no route.
	PatternUnrouted = "/"
)

// DefaultEndpoints is the endpoint set of a rule that lists none.
var DefaultEndpoints = []string{
	EndpointQuery, EndpointQueryRange, EndpointTail, EndpointSeries, EndpointIndexStats,
}

// KnownEndpoints lists every route pattern a rule may name.
var KnownEndpoints = []string{
	EndpointQuery, EndpointQueryRange, EndpointTail, EndpointSeries, EndpointIndexStats,
	EndpointIndexVolume, EndpointIndexVolumeRng, EndpointPatterns, EndpointDetectedLabels,
	EndpointDetectedFields, EndpointDetectedValues, EndpointLabels, EndpointLabelValues,
}

// group is the set of matchers of one stream selector.
type group []*labels.Matcher

// isCatchAll reports whether m selects every stream: =~ with .* .+ .*? .+?,
// !="" or !~"". This is a heuristic, not regex equivalence.
func isCatchAll(m *labels.Matcher) bool {
	switch m.Type {
	case labels.MatchRegexp:
		switch m.Value {
		case ".*", ".+", ".*?", ".+?":
			return true
		}
	case labels.MatchNotEqual:
		return m.Value == ""
	case labels.MatchNotRegexp:
		return m.Value == ""
	}
	return false
}

// parseGroups parses a query without validation (so broad selectors parse)
// and returns its selector groups. syntax.MatcherGroups drops empty `{}`
// selectors, so those are added back by walking the AST.
func parseGroups(query string) ([]group, error) {
	expr, err := syntax.ParseExprWithoutValidation(query)
	if err != nil {
		return nil, err
	}
	ranges, err := syntax.MatcherGroups(expr)
	if err != nil {
		return nil, err
	}
	groups := make([]group, 0, len(ranges))
	for _, mr := range ranges {
		groups = append(groups, mr.Matchers)
	}
	expr.Walk(func(e syntax.Expr) bool {
		if me, ok := e.(*syntax.MatchersExpr); ok && len(me.Mts) == 0 {
			groups = append(groups, nil)
		}
		return true
	})
	return groups, nil
}

// isFormBody mirrors net/http's ParseForm: only urlencoded bodies are read.
func isFormBody(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt == "application/x-www-form-urlencoded"
}

// ExtractQueries returns the LogQL strings carried by r for the route
// pattern: every match[] value for /series, otherwise query. GET reads the
// URL; for /series both match[] and match are read, and no match means `{}`,
// as in Loki. POST also reads an application/x-www-form-urlencoded body, which is
// restored on r.Body (other bodies are left untouched). An absent
// parameter yields no queries.
func ExtractQueries(r *http.Request, pattern string) ([]string, error) {
	vals := r.URL.Query()
	if r.Method == http.MethodPost && isFormBody(r) {
		body, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("reading request body: %w", err)
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, fmt.Errorf("parsing form body: %w", err)
		}
		for k, v := range form {
			vals[k] = append(vals[k], v...)
		}
	}

	keys := []string{"query"}
	if pattern == EndpointSeries {
		keys = []string{"match[]", "match"} // Loki accepts both
	}
	var out []string
	for _, k := range keys {
		for _, q := range vals[k] {
			if q != "" {
				out = append(out, q)
			}
		}
	}
	if pattern == EndpointSeries && len(out) == 0 {
		out = []string{"{}"} // Loki reads a series call with no match as {}
	}
	return out, nil
}
