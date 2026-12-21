package policy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	resyntax "regexp/syntax"
	"slices"
	"strconv"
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

// catchAllProbes are values no real stream carries, with no readable word in
// them: a regex matching one reads (nearly) every stream. One catches .+ (.+)
// .{1,} \S+ [^x]+, the other \w+ [a-z0-9]+.
var catchAllProbes = []string{"\x00\x7f", "qzx0jvq9wkz"}

// isCatchAll reports whether m selects (nearly) every stream: =~ matching a
// probe, !="" or !~"". This is a heuristic, not regex equivalence.
func isCatchAll(m *labels.Matcher) bool {
	switch m.Type {
	case labels.MatchRegexp:
		return slices.ContainsFunc(catchAllProbes, m.Matches)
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

// Parse cost is counted in units of one lexer step, about 0.27 ns on a laptop.
// The weights come from timing Loki's parser (RFC 0001 "Parse errors").
const (
	// maxParseCost bounds the parse work of one request: about 300 ms. One
	// uncalled function name (| duration > 10s) fits with up to ~30 KB after it.
	maxParseCost = 1_000_000_000
	queryCost    = 5_000 // fixed cost of one parse, ~1.3 us
	byteCost     = 16    // per byte of query, ~4 ns
	// per unit of expanded regex size. CPU alone (~25 ns) would be ~100, but each
	// unit also holds ~60 B of heap, so this caps a request at ~1M units (~60 MB).
	regexCost = 1000
)

// tooCostly is the rejection reason for a request over maxParseCost.
const tooCostly = "query too costly to parse safely: identifiers named like a LogQL function " +
	"(duration, bytes, count, rate, ...) and not called make Loki's lexer read to the end of the query once each, " +
	"and counted regex repetitions (x{1000}) expand when compiled; move such filters to the end of the query, " +
	"rename the label, or simplify the query"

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

// maxFuncName is the length of the longest name in functionNames.
var maxFuncName = len(slices.MaxFunc(slices.Collect(maps.Keys(functionNames)), func(a, b string) int { return len(a) - len(b) }))

// parseCost estimates the work Loki's parser does on q, returning early once
// over limit. Besides a fixed and a per-byte cost, two things grow faster:
//   - An identifier spelled like a function and not followed by "(", "by" or
//     "without" makes Loki's isFunction read to the end of the query,
//     lowercasing a growing buffer on every rune: about (bytes left)^2.
//   - Every string may be compiled as a regex, and counted repetitions expand.
//
// Strings, char literals and comments are skipped the way Loki's scanner (a
// copy of text/scanner) skips them, so the estimate can only err high.
func parseCost(q string, limit int) int {
	cost := queryCost + len(q)*byteCost
	for i := 0; i < len(q) && cost <= limit; {
		switch c := q[i]; {
		case c == '"' || c == '\'' || c == '`':
			end, closed := skipQuoted(q, i)
			// '...' is a char literal, and a string after = (=, !=, |=, ==) is a literal
			if closed && c != '\'' && !strings.HasSuffix(strings.TrimRightFunc(q[:i], unicode.IsSpace), "=") {
				cost += regexSize(q[i:end], (limit-cost)/regexCost+1) * regexCost
			}
			i = end
		case c == '#' || strings.HasPrefix(q[i:], "//"):
			i = skipPast(q, i, "\n")
		case strings.HasPrefix(q[i:], "/*"):
			i = skipPast(q, i+2, "*/")
		default:
			r, size := utf8.DecodeRuneInString(q[i:])
			if !isIdentRune(r) {
				i += size
				continue
			}
			j := i + size
			for j < len(q) {
				r, size := utf8.DecodeRuneInString(q[j:])
				if !isIdentRune(r) {
					break
				}
				j += size
			}
			if isFunctionName(q[i:j], unicode.IsDigit(r)) && !callFollows(q[j:]) {
				left := min(len(q)-j, 1<<15) // squared, already over maxParseCost; keeps a 32-bit int from overflowing
				cost += left * left
			}
			i = j
		}
	}
	return cost
}

func isIdentRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// isFunctionName reports whether Loki may lex the end of word as a function
// name. After a number Loki takes duration or bytes units (5m, 1KB) and lexes
// the rest as an identifier (5mrate is 5m then rate), so any suffix counts.
func isFunctionName(word string, afterNumber bool) bool {
	if !afterNumber {
		return functionNames[strings.ToLower(word)]
	}
	for k := max(len(word)-maxFuncName, 1); k < len(word); k++ {
		if functionNames[strings.ToLower(word[k:])] {
			return true
		}
	}
	return false
}

// regexSize estimates the compiled size of a quoted string as a regex, up to
// limit. Only counted repetitions ({n}) grow faster than the string itself.
func regexSize(quoted string, limit int) int {
	s, err := strconv.Unquote(quoted)
	if err != nil {
		s = quoted // erring high: the raw text is at least as long
	}
	if !strings.Contains(s, "{") {
		return min(len(s), limit)
	}
	re, err := resyntax.Parse(s, resyntax.Perl)
	if err != nil {
		return min(len(s), limit) // never compiled
	}
	return expandedSize(re, limit)
}

// expandedSize counts the nodes of re with repetitions expanded, saturating at limit.
func expandedSize(re *resyntax.Regexp, limit int) int {
	n := 1 + len(re.Rune)
	for _, sub := range re.Sub {
		n += expandedSize(sub, limit)
	}
	if re.Op != resyntax.OpRepeat {
		return min(n, limit)
	}
	times := max(re.Min, re.Max, 1)
	if n > limit/times {
		return limit
	}
	return min(n*times, limit)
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

// skipQuoted returns the index after the quoted literal starting at i and
// whether it was closed. Escapes apply except in backquoted raw strings. The
// scanner ends a non-raw literal at a newline, even an escaped one, and keeps
// lexing after it (Loki stops after a broken "..." but not after a broken '...').
func skipQuoted(q string, i int) (int, bool) {
	quote := q[i]
	for k := i + 1; k < len(q); k++ {
		switch {
		case q[k] == quote:
			return k + 1, true
		case quote != '`' && q[k] == '\\' && k+1 < len(q) && q[k+1] != '\n':
			k++
		case quote != '`' && q[k] == '\n':
			return k + 1, false
		}
	}
	return len(q), false
}

// skipPast returns the index after the first end at or after i, or len(q):
// a line comment runs to EOF, an unterminated block comment ends lexing.
func skipPast(q string, i int, end string) int {
	if k := strings.Index(q[i:], end); k >= 0 {
		return i + k + len(end)
	}
	return len(q)
}
