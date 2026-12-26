package proxy

import (
	"bytes"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/scanner"
	"time"

	"github.com/prometheus/common/model"

	cfg "github.com/paulojmdias/lokxy/pkg/config"
)

const (
	// maxTimedQuery is the longest query, in bytes, that is read to pick backends.
	maxTimedQuery = 16 << 10
	// defaultLookback is how far back a request without a start reads. Loki uses 1h.
	defaultLookback = 6 * time.Hour
	queryPath       = "/loki/api/v1/query"
	tailPath        = "/loki/api/v1/tail"
)

var offsetDuration = regexp.MustCompile(`^\s*(-?)\s*([0-9][0-9a-zµμ.]*)`)

// selectByTime leaves out the server groups whose time ranges show that they
// cannot have data for the request. In doubt, it returns all of them.
func selectByTime(groups []cfg.ServerGroup, r *http.Request, body []byte, now time.Time) []cfg.ServerGroup {
	if !slices.ContainsFunc(groups, func(sg cfg.ServerGroup) bool {
		return sg.RelativeTimeRange != nil || sg.AbsoluteTimeRange != nil
	}) {
		return groups
	}

	start, end, ok := requestPeriod(r, body, now)
	if !ok {
		return groups
	}
	var matching []cfg.ServerGroup
	for _, sg := range groups {
		if mayHaveData(sg, start, end, now) {
			matching = append(matching, sg)
		}
	}
	// No backend for this period: let the backends answer.
	if len(matching) == 0 {
		return groups
	}
	return matching
}

// mayHaveData reports whether the server group's ranges overlap the period.
func mayHaveData(sg cfg.ServerGroup, start, end, now time.Time) bool {
	if tr := sg.RelativeTimeRange; tr != nil {
		if tr.Start != nil && end.Before(now.Add(*tr.Start)) || tr.End != nil && start.After(now.Add(*tr.End)) {
			return false
		}
	}
	if tr := sg.AbsoluteTimeRange; tr != nil {
		if !tr.Start.IsZero() && end.Before(tr.Start) || !tr.End.IsZero() && start.After(tr.End) {
			return false
		}
	}
	return true
}

// requestPeriod returns the period that a request reads, including the ranges
// and offsets of its query. It reports false if it cannot tell.
func requestPeriod(r *http.Request, body []byte, now time.Time) (start, end time.Time, ok bool) {
	if r.Pattern == "/" { // Not a known endpoint, so its parameters are not known either.
		return start, end, false
	}

	// Loki reads its parameters with ParseForm too.
	form := &http.Request{Method: r.Method, URL: r.URL, Header: r.Header, Body: io.NopCloser(bytes.NewReader(body))}
	if err := form.ParseForm(); err != nil || form.Form.Get("since") != "" {
		return start, end, false
	}

	if r.Pattern == queryPath {
		if end, ok = parseTime(form.Form.Get("time"), now); !ok {
			return start, end, false
		}
		start = end
	} else {
		if end, ok = parseTime(form.Form.Get("end"), now); !ok {
			return start, end, false
		}
		latest := end
		if latest.After(now) {
			latest = now
		}
		if start, ok = parseTime(form.Form.Get("start"), latest.Add(-defaultLookback)); !ok {
			return start, end, false
		}
		if r.Pattern == tailPath { // It goes on until the client leaves.
			end = now.AddDate(100, 0, 0)
		}
	}

	lookback, offset, lookahead, ok := queryReach(form.Form.Get("query"))
	return start.Add(-lookback).Add(-offset), end.Add(lookahead), ok
}

// queryReach returns the longest range and offset of a LogQL query, and its
// longest negative offset. It reports false if it cannot tell. Loki's own
// parser takes seconds on some short queries.
func queryReach(query string) (lookback, offset, lookahead time.Duration, ok bool) {
	if len(query) > maxTimedQuery {
		return 0, 0, 0, false
	}

	var s scanner.Scanner // Loki's lexer uses it too, so strings and comments end at the same place.
	s.Init(strings.NewReader(query))
	s.Mode = scanner.GoTokens
	s.Error = func(*scanner.Scanner, string) {} // Counted in ErrorCount.

	for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
		rest := query[s.Pos().Offset:]
		switch {
		case tok == '#': // A comment in LogQL, but not for the scanner.
			return 0, 0, 0, false
		case tok == '[':
			text, _, closed := strings.Cut(rest, "]")
			d, valid := parseDuration(strings.TrimSpace(text))
			if !closed || !valid {
				return 0, 0, 0, false
			}
			lookback = max(lookback, d)
		case tok == scanner.Ident && strings.EqualFold(s.TokenText(), "offset"):
			match := offsetDuration.FindStringSubmatch(rest)
			if match == nil {
				return 0, 0, 0, false
			}
			d, valid := parseDuration(match[2])
			if !valid {
				return 0, 0, 0, false
			}
			if match[1] == "-" {
				lookahead = max(lookahead, d)
			} else {
				offset = max(offset, d)
			}
		}
	}
	return lookback, offset, lookahead, s.ErrorCount == 0
}

// parseDuration accepts the durations that LogQL does.
func parseDuration(text string) (time.Duration, bool) {
	if d, err := model.ParseDuration(text); err == nil {
		return time.Duration(d), true
	}
	d, err := time.ParseDuration(text)
	return d, err == nil
}

// parseTime accepts the times that Loki does: seconds, with or without
// decimals, nanoseconds and RFC 3339.
func parseTime(text string, missing time.Time) (time.Time, bool) {
	if text == "" {
		return missing, true
	}
	if strings.Contains(text, ".") {
		if seconds, err := strconv.ParseFloat(text, 64); err == nil {
			whole, fraction := math.Modf(seconds)
			return time.Unix(int64(whole), int64(fraction*float64(time.Second))), math.Abs(seconds) < math.MaxInt32*1000
		}
	}
	if number, err := strconv.ParseInt(text, 10, 64); err == nil {
		if len(text) <= 10 {
			return time.Unix(number, 0), true
		}
		return time.Unix(0, number), true
	}
	t, err := time.Parse(time.RFC3339Nano, text)
	return t, err == nil
}
