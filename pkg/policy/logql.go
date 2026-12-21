package policy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"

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

// defaultEndpoints is the endpoint set of a rule that lists none. Unexported so
// nothing outside the package can change it under a compiled engine.
var defaultEndpoints = []string{
	EndpointQuery, EndpointQueryRange, EndpointTail, EndpointSeries, EndpointIndexStats,
}

// knownEndpoints lists every route pattern a rule may name.
var knownEndpoints = []string{
	EndpointQuery, EndpointQueryRange, EndpointTail, EndpointSeries, EndpointIndexStats,
	EndpointIndexVolume, EndpointIndexVolumeRng, EndpointPatterns, EndpointDetectedLabels,
	EndpointDetectedFields, EndpointDetectedValues, EndpointLabels, EndpointLabelValues,
}

// maxFormSize matches net/http's ParseForm limit for form bodies.
const maxFormSize = 10 << 20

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

// ExtractQueries returns the LogQL strings Loki would run for the route
// pattern: every match[] and match value for /series, otherwise only the first
// query value, as Loki uses r.Form.Get. GET reads the URL. POST also reads, ahead
// of the URL as in net/http, an application/x-www-form-urlencoded body, which is
// restored on r.Body (other bodies are left untouched).
//
// Absent and empty differ, as in Loki. Where the query is optional (/series,
// /labels, /label/{name}/values, /detected_labels), none means every stream and
// yields `{}`. Otherwise an absent query yields nothing, while an explicitly
// empty one (including an empty match[] value) is kept: Loki parses it and
// fails, so on_parse_error applies.
func ExtractQueries(r *http.Request, pattern string) ([]string, error) {
	vals := r.URL.Query()
	if r.Method == http.MethodPost && isFormBody(r) {
		orig := r.Body
		body, err := io.ReadAll(io.LimitReader(orig, maxFormSize+1))
		// Put back everything read plus whatever is left, even when erroring.
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), orig), orig}
		if err != nil {
			return nil, fmt.Errorf("reading request body: %w", err)
		}
		if len(body) > maxFormSize {
			return nil, errors.New("request body too large")
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, fmt.Errorf("parsing form body: %w", err)
		}
		for k, v := range vals {
			form[k] = append(form[k], v...)
		}
		vals = form
	}

	if pattern != EndpointSeries {
		qs := vals["query"]
		switch {
		case len(qs) > 0 && qs[0] != "":
			return qs[:1], nil
		case pattern == EndpointLabels || pattern == EndpointLabelValues || pattern == EndpointDetectedLabels:
			return []string{"{}"}, nil // optional: Loki treats no or empty query as every stream
		case len(qs) > 0:
			return []string{""}, nil
		}
		return nil, nil
	}
	var out []string
	for _, k := range []string{"match[]", "match"} { // Loki accepts both and deduplicates them
		for _, q := range vals[k] {
			if !slices.Contains(out, q) {
				out = append(out, q)
			}
		}
	}
	if len(out) == 0 {
		out = []string{"{}"} // Loki reads a series call with no match as {}
	}
	return out, nil
}
