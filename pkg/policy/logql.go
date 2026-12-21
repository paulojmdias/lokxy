package policy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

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
	seen := map[string]bool{}
	for _, k := range []string{"match[]", "match"} { // Loki accepts both and deduplicates them
		for _, q := range vals[k] {
			if !seen[q] {
				seen[q] = true
				out = append(out, q)
			}
		}
	}
	if len(out) == 0 {
		out = []string{"{}"} // Loki reads a series call with no match as {}
	}
	return out, nil
}

// maxLexCost bounds the lexer work of one request: about 300 ms on a laptop.
// One uncalled function name (| duration > 10s) fits with up to ~30 KB after it.
const maxLexCost = 1_000_000_000

// tooCostly is the rejection reason for a request over maxLexCost.
const tooCostly = "query too costly to parse safely: an identifier named like a LogQL function " +
	"(duration, bytes, count, rate, ...) and not called makes Loki's lexer read to the end of the query, " +
	"once per occurrence; move such filters to the end of the query, rename the label, or shorten the query"

// functionNames is Loki's lexer table of identifiers that may start a function
// call (functionTokens in pkg/logql/syntax/lex.go).
// shortcut: copied from Loki v3.7.9; a function added in a newer Loki is not counted until listed here.
var functionNames = map[string]bool{
	syntax.OpRangeTypeRate: true, syntax.OpRangeTypeRateCounter: true, syntax.OpRangeTypeCount: true,
	syntax.OpRangeTypeBytesRate: true, syntax.OpRangeTypeBytes: true, syntax.OpRangeTypeAvg: true,
	syntax.OpRangeTypeSum: true, syntax.OpRangeTypeMin: true, syntax.OpRangeTypeMax: true,
	syntax.OpRangeTypeStdvar: true, syntax.OpRangeTypeStddev: true, syntax.OpRangeTypeQuantile: true,
	syntax.OpRangeTypeFirst: true, syntax.OpRangeTypeLast: true, syntax.OpRangeTypeAbsent: true,
	syntax.OpTypeVector: true, syntax.OpTypeSum: true, syntax.OpTypeAvg: true, syntax.OpTypeMax: true,
	syntax.OpTypeMin: true, syntax.OpTypeCount: true, syntax.OpTypeStddev: true, syntax.OpTypeStdvar: true,
	syntax.OpTypeBottomK: true, syntax.OpTypeTopK: true, syntax.OpTypeSort: true, syntax.OpTypeSortDesc: true,
	syntax.OpLabelReplace: true, syntax.OpTypeApproxTopK: true, syntax.OpConvBytes: true,
	syntax.OpConvDuration: true, syntax.OpConvDurationSeconds: true, syntax.OpFilterIP: true,
}

// lexCost estimates the work Loki's lexer does on q. For an identifier spelled
// like a function and not followed by "(", "by" or "without", Loki's isFunction
// reads to the end of the query and lowercases a growing buffer on every rune:
// about (bytes left)^2, so many such labels make parsing cubic. Strings, char
// literals and comments are skipped the way Go's text/scanner (which Loki uses
// with default settings) skips them; anything unterminated is scanned as code,
// so the estimate can only err high. It returns early once over limit.
func lexCost(q string, limit int) int {
	cost := 0
	for i := 0; i < len(q); {
		switch c := q[i]; {
		case c == '"' || c == '\'' || c == '`':
			i = skipQuoted(q, i)
		case c == '#' || strings.HasPrefix(q[i:], "//"):
			i = skipPast(q, i, "\n")
		case strings.HasPrefix(q[i:], "/*"):
			i = skipPast(q, i+2, "*/")
		default:
			r, size := utf8.DecodeRuneInString(q[i:])
			if r != '_' && !unicode.IsLetter(r) {
				i += size
				continue
			}
			j := i + size
			for j < len(q) {
				r, size := utf8.DecodeRuneInString(q[j:])
				if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
					break
				}
				j += size
			}
			if functionNames[strings.ToLower(q[i:j])] && !callFollows(q[j:]) {
				left := len(q) - j
				if cost += left * left; cost > limit {
					return cost
				}
			}
			i = j
		}
	}
	return cost
}

// callFollows mirrors isFunction's quick exits: after spaces, "(" or a "by" or
// "without" prefix ends its scan at once.
func callFollows(rest string) bool {
	rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
	return strings.HasPrefix(rest, "(") || hasPrefixFold(rest, "by") || hasPrefixFold(rest, "without")
}

// hasPrefixFold is a case-insensitive HasPrefix that reads only len(prefix) bytes.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// skipQuoted returns the index after the quoted literal starting at i. Escapes
// apply except in backquoted raw strings. An unterminated literal (or a
// newline inside a non-raw one, where text/scanner stops) skips only the quote.
func skipQuoted(q string, i int) int {
	quote := q[i]
	for k := i + 1; k < len(q); k++ {
		switch {
		case q[k] == quote:
			return k + 1
		case quote != '`' && q[k] == '\\':
			k++
		case quote != '`' && q[k] == '\n':
			return i + 1
		}
	}
	return i + 1
}

// skipPast returns the index after the first end at or after i, or i+1 when
// there is none (scan the rest as code, erring high).
func skipPast(q string, i int, end string) int {
	if k := strings.Index(q[i:], end); k >= 0 {
		return i + k + len(end)
	}
	return i + 1
}
