package proxy

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/scanner"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"

	cfg "github.com/paulojmdias/lokxy/pkg/config"
)

// maxRoutedQuery is the longest query, in bytes, that is read to pick backends.
const maxRoutedQuery = 16 << 10

var selectorParser = parser.NewParser(parser.Options{})

// routeServerGroups leaves out the server groups whose match_labels show that
// they cannot have data for the request. In doubt, it returns all of them.
func routeServerGroups(logger log.Logger, groups []cfg.ServerGroup, r *http.Request, body []byte) []cfg.ServerGroup {
	if !slices.ContainsFunc(groups, func(sg cfg.ServerGroup) bool { return len(sg.MatchLabels) > 0 }) {
		return groups
	}

	selectors := requestSelectors(r, body)
	var matching []cfg.ServerGroup
	var skipped []string
	for _, sg := range groups {
		if slices.ContainsFunc(selectors, func(s []*labels.Matcher) bool { return mayMatch(sg.MatchLabels, s) }) {
			matching = append(matching, sg)
		} else {
			skipped = append(skipped, sg.Name)
		}
	}
	// No selector, or no backend for it: let the backends answer.
	if len(matching) == 0 {
		return groups
	}
	if len(skipped) > 0 {
		level.Info(logger).Log("msg", "Skipped backends", "path", r.URL.Path, "skipped", strings.Join(skipped, ","))
	}
	return matching
}

// requestSelectors returns the stream selectors of the request, or nil if they
// are not all known.
func requestSelectors(r *http.Request, body []byte) [][]*labels.Matcher {
	params := []string{"query"}
	if strings.HasSuffix(r.URL.Path, "/series") {
		params = []string{"match[]", "match"}
	}

	var queries []string
	for _, raw := range []string{string(body), r.URL.RawQuery} {
		values, err := url.ParseQuery(raw)
		if err != nil {
			return nil
		}
		for _, param := range params {
			queries = append(queries, values[param]...)
		}
	}

	var selectors [][]*labels.Matcher
	size := 0
	for _, query := range queries {
		if size += len(query); size > maxRoutedQuery {
			return nil
		}
		found := streamSelectors(query)
		if found == nil {
			return nil
		}
		selectors = append(selectors, found...)
	}
	return selectors
}

// streamSelectors returns the {...} parts of a LogQL query, or nil if it has
// none or cannot be read. Loki's own parser takes seconds on some short queries.
func streamSelectors(query string) [][]*labels.Matcher {
	var s scanner.Scanner // Loki's lexer uses it too, so strings and comments end at the same place.
	s.Init(strings.NewReader(query))
	s.Mode = scanner.GoTokens
	s.Error = func(*scanner.Scanner, string) {} // Counted in ErrorCount.

	var selectors [][]*labels.Matcher
	start := -1
	for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
		switch tok {
		case '#': // A comment in LogQL, but not for the scanner.
			return nil
		case '{':
			start = s.Offset
		case '}':
			if start < 0 {
				return nil
			}
			text := query[start : s.Offset+1]
			// Repetitions such as x{1000} can take a lot of memory to compile.
			if strings.Count(text, "{") > 1 {
				return nil
			}
			selector, err := selectorParser.ParseMetricSelector(text)
			if err != nil {
				return nil
			}
			selectors = append(selectors, selector)
			start = -1
		}
	}
	if start >= 0 || s.ErrorCount > 0 {
		return nil
	}
	return selectors
}

// mayMatch reports whether a stream with the declared labels can match the
// selector. Labels that are not declared can have any value.
func mayMatch(declared map[string][]string, selector []*labels.Matcher) bool {
	for name, values := range declared {
		if !slices.ContainsFunc(values, func(value string) bool { return valueMatches(name, value, selector) }) {
			return false
		}
	}
	return true
}

func valueMatches(name, value string, selector []*labels.Matcher) bool {
	for _, m := range selector {
		if m.Name == name && !m.Matches(value) {
			return false
		}
	}
	return true
}
