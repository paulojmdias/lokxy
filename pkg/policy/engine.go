package policy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/prometheus/prometheus/model/labels"
)

// Result is the overall outcome of an evaluation.
type Result string

// Evaluation results.
const (
	ResultPass       Result = "pass"
	ResultWarn       Result = "warn"
	ResultReject     Result = "reject"
	ResultParseError Result = "parse_error"
	ResultUnrouted   Result = "unrouted"
)

// Outcomes recorded in FiredRule.
const (
	OutcomeViolation = "violation"
	OutcomeAllowed   = "allowed"
)

const queryTagsHeader = "X-Query-Tags"

// Request is the input of Evaluate.
type Request struct {
	// Pattern is the inner ServeMux route pattern; "/" means unrouted.
	Pattern string
	// Path is the raw URL path. Optional; only used to name unrouted paths in
	// messages.
	Path string
	// Queries are the LogQL strings extracted from the request (see ExtractQueries).
	Queries []string
	Header  http.Header
}

// Violation is a rule (or default/parse/unrouted policy) that objected to a request.
type Violation struct {
	// Rule is empty for default_action, on_parse_error and unrouted_paths.
	Rule        string
	Enforcement string
	Reason      string
	Missing     []string
	DocsURL     string
}

// FiredRule records a rule that matched the request.
type FiredRule struct {
	Name        string
	Action      string
	Enforcement string
	Outcome     string
}

// Decision is the result of evaluating a request.
type Decision struct {
	Result     Result
	Violations []Violation
	// Warnings are ready-to-send messages for every warn-mode violation.
	Warnings   []string
	FiredRules []FiredRule
	// ParseErr is set when a query failed to parse, whatever on_parse_error says.
	ParseErr error
}

// Rejected reports whether the request must not be forwarded.
func (d Decision) Rejected() bool { return d.Result == ResultReject }

// Message is the rejection body: every enforced violation, one per line.
func (d Decision) Message() string {
	var sb strings.Builder
	sb.WriteString("query rejected by lokxy policy:")
	for _, v := range d.Violations {
		if v.Enforcement != EnforcementEnforce {
			continue
		}
		sb.WriteString("\n- ")
		if v.Rule != "" {
			sb.WriteString(v.Rule + ": ")
		}
		sb.WriteString(v.text())
	}
	return sb.String()
}

// text is the part shared by rejections and warnings: reason, missing labels, docs link.
func (v Violation) text() string {
	s := v.Reason
	if len(v.Missing) > 0 {
		s += " (missing: " + strings.Join(v.Missing, ", ") + ")"
	}
	if v.DocsURL != "" {
		s += ". See " + v.DocsURL
	}
	return s
}

func (v Violation) warning() string {
	return fmt.Sprintf("lokxy policy %s (warn): %s", v.Rule, v.text())
}

// WriteError writes d.Message() as a Loki-style JSON error.
func WriteError(w http.ResponseWriter, status int, d Decision) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}{"error", d.Message()})
}

type compiledCond struct {
	Condition
	header string // canonical header name
	tag    string // lower-cased tag key
	// contained (allow rules with values): the selector must stay within Values, not just overlap.
	contained bool
}

type compiledRule struct {
	Rule
	when     []compiledCond
	hasQuery bool
}

// Engine is an immutable compiled rule set; Evaluate is safe for concurrent use.
type Engine struct {
	cfg    Config
	rules  []compiledRule
	hasTag bool
	// needsQuery marks the endpoints where the parsed query matters: a rule reads it,
	// or default_action: block applies there (it only applies to queries that parse).
	needsQuery map[string]bool
}

// Compile validates cfg and compiles every regex and condition once.
func Compile(cfg Config) (*Engine, error) {
	// Deep copy every slice so the caller can reuse or mutate its config after Compile.
	cfg.LogHeaders = slices.Clone(cfg.LogHeaders)
	cfg.Rules = slices.Clone(cfg.Rules)
	for i := range cfg.Rules {
		r := &cfg.Rules[i]
		r.Endpoints = slices.Clone(r.Endpoints)
		r.When = slices.Clone(r.When)
		for j := range r.When {
			r.When[j].Values = slices.Clone(r.When[j].Values)
			r.When[j].Types = slices.Clone(r.When[j].Types)
		}
		r.Require = slices.Clone(r.Require)
		for j := range r.Require {
			r.Require[j].Types = slices.Clone(r.Require[j].Types)
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	e := &Engine{
		cfg:        cfg,
		rules:      make([]compiledRule, 0, len(cfg.Rules)),
		needsQuery: map[string]bool{},
	}
	for _, r := range cfg.Rules {
		cr := compiledRule{Rule: r}
		for _, c := range r.When {
			cc := compiledCond{Condition: c}
			cc.contained = r.Action == ActionAllow && c.Source == SourceQuery && len(c.Values) > 0
			switch c.Source {
			case SourceHeader:
				cc.header = http.CanonicalHeaderKey(c.Name)
			case SourceQueryTag:
				cc.tag = strings.ToLower(c.Name)
				e.hasTag = true
			default:
				cr.hasQuery = true
			}
			cr.when = append(cr.when, cc)
		}
		if cr.hasQuery || r.Action == ActionRequireMatcher {
			for _, ep := range r.Endpoints {
				e.needsQuery[ep] = true
			}
		}
		e.rules = append(e.rules, cr)
	}
	if cfg.DefaultAction == ModeBlock {
		for _, ep := range defaultEndpoints {
			e.needsQuery[ep] = true
		}
	}
	return e, nil
}

// Evaluate runs the rules in declaration order (RFC 0001 "Evaluation model").
func (e *Engine) Evaluate(req Request) Decision {
	if req.Pattern == PatternUnrouted {
		if e.cfg.UnroutedPaths == ModeBlock {
			reason := "path is not routed and unrouted_paths is block"
			if req.Path != "" {
				reason = fmt.Sprintf("path %s is not routed and unrouted_paths is block", req.Path)
			}
			return Decision{Result: ResultReject, Violations: []Violation{{Enforcement: EnforcementEnforce, Reason: reason}}}
		}
		return Decision{Result: ResultUnrouted}
	}

	// Parsing dominates the cost of an evaluation, so only parse when a rule reads the
	// query here or a parse error must be rejected.
	queries := req.Queries
	if e.cfg.OnParseError != ModeBlock && !e.needsQuery[req.Pattern] {
		queries = nil
	}
	var groups []group
	var parseErr error
	// Budget the whole request before parsing: a bad selector stops parsing, not the check.
	budget := maxParseCost // per request, so many /series selectors cannot add up
	for _, q := range queries {
		if budget -= parseCost(q, budget); budget < 0 {
			// Always enforced: as a parse error, on_parse_error: allow would forward it past every query rule.
			return Decision{Result: ResultReject, Violations: []Violation{{Enforcement: EnforcementEnforce, Reason: tooCostly}}}
		}
	}
	for _, q := range queries {
		g, err := parseGroups(q)
		if err != nil {
			// No groups: query conditions cannot match, header and query_tag rules still run.
			parseErr, groups = err, nil
			break
		}
		groups = append(groups, g...)
	}

	var tags map[string][]string
	if e.hasTag {
		tags = parseQueryTags(req.Header)
	}

	d := Decision{ParseErr: parseErr}
	accepted := false // a rule let the whole query through, so default_action does not apply
	stopped := false  // an enforced block ended evaluation
rules:
	for i := range e.rules {
		r := &e.rules[i]
		if !slices.Contains(r.Endpoints, req.Pattern) {
			continue
		}
		if parseErr != nil && r.Action == ActionRequireMatcher {
			continue // no selector was checked, so there is nothing to record
		}
		var matchedGroups []group
		if !r.matches(req.Header, tags, groups, &matchedGroups) {
			continue
		}
		coversAll := len(matchedGroups) == len(groups)
		if r.Action == ActionAllow && !coversAll {
			continue // allowing one selector must not exempt the others
		}
		fired := FiredRule{Name: r.Name, Action: r.Action, Enforcement: r.Enforcement, Outcome: OutcomeAllowed}

		switch r.Action {
		case ActionAllow:
			d.FiredRules = append(d.FiredRules, fired)
			accepted = true
			break rules
		case ActionBlock:
			d.violate(r, nil)
			fired.Outcome = OutcomeViolation
			d.FiredRules = append(d.FiredRules, fired)
			if r.Enforcement == EnforcementEnforce {
				stopped = true
				break rules
			}
		case ActionRequireMatcher:
			if missing := r.missing(matchedGroups); len(missing) > 0 {
				d.violate(r, missing)
				fired.Outcome = OutcomeViolation
			} else if coversAll && len(groups) > 0 && r.contains(groups) {
				accepted = true // zero groups (no query) checked nothing
			}
			d.FiredRules = append(d.FiredRules, fired)
		}
	}

	// on_parse_error: block is an implicit last rule, so an allow before it (escape hatch) bypasses it.
	if parseErr != nil && e.cfg.OnParseError == ModeBlock && !accepted && !stopped {
		d.Violations = append(d.Violations, Violation{Enforcement: EnforcementEnforce, Reason: "cannot parse query: " + parseErr.Error()})
	}

	// default_action only covers the default endpoint set so metadata endpoints (Drilldown) keep working.
	// A query that parsed to no selector (vector(1)) reads no logs, so there is nothing to deny.
	readsNoLogs := len(queries) > 0 && len(groups) == 0
	if parseErr == nil && !accepted && !readsNoLogs && e.cfg.DefaultAction == ModeBlock && slices.Contains(defaultEndpoints, req.Pattern) {
		d.Violations = append(d.Violations, Violation{Enforcement: EnforcementEnforce, Reason: e.cfg.DefaultReason})
	}

	d.Result = ResultPass
	for _, v := range d.Violations {
		if v.Enforcement == EnforcementEnforce {
			d.Result = ResultReject
			break
		}
		d.Result = ResultWarn
	}
	if d.Result == ResultReject {
		d.Warnings = nil
	} else if parseErr != nil {
		d.Result = ResultParseError
	}
	return d
}

func (d *Decision) violate(r *compiledRule, missing []string) {
	v := Violation{Rule: r.Name, Enforcement: r.Enforcement, Reason: r.Reason, Missing: missing, DocsURL: r.DocsURL}
	d.Violations = append(d.Violations, v)
	if v.Enforcement == EnforcementWarn {
		d.Warnings = append(d.Warnings, v.warning())
	}
}

// matches reports whether every condition holds. Header and tag conditions
// are checked once; query conditions per group. matchedGroups receives the
// groups on which all query conditions held (every group if there are none).
func (r *compiledRule) matches(h http.Header, tags map[string][]string, groups []group, matchedGroups *[]group) bool {
	for i := range r.when {
		c := &r.when[i]
		switch c.Source {
		case SourceHeader:
			if !c.matchStrings(h.Values(c.header)) {
				return false
			}
		case SourceQueryTag:
			if !c.matchStrings(tags[c.tag]) {
				return false
			}
		}
	}
	if !r.hasQuery {
		*matchedGroups = groups
		return true
	}
	for _, g := range groups {
		ok := true
		for i := range r.when {
			if c := &r.when[i]; c.Source == SourceQuery && !c.matchGroup(g) {
				ok = false
				break
			}
		}
		if ok {
			*matchedGroups = append(*matchedGroups, g)
		}
	}
	return len(*matchedGroups) > 0
}

// matchStrings tests header or tag values: any value may satisfy the condition.
func (c *compiledCond) matchStrings(vals []string) bool {
	if len(vals) == 0 {
		return false
	}
	if len(c.Values) == 0 && c.re == nil {
		return true
	}
	for _, v := range vals {
		if c.re != nil && c.re.MatchString(v) {
			return true
		}
		if slices.Contains(c.Values, v) {
			return true
		}
	}
	return false
}

func (c *compiledCond) matchGroup(g group) bool {
	if c.EmptySelector {
		return !slices.ContainsFunc(g, narrows)
	}
	if c.Absent {
		return slices.IndexFunc(g, func(m *labels.Matcher) bool { return m.Name == c.Name }) < 0
	}
	if c.contained {
		return slices.ContainsFunc(g, c.within)
	}
	if len(c.Values) > 0 {
		// types decides whether the label is eligible; every matcher on it decides overlap.
		return slices.ContainsFunc(g, c.applies) && slices.ContainsFunc(c.Values, func(v string) bool { return c.allAccept(g, v) })
	}
	for _, m := range g {
		if c.applies(m) && (c.re == nil || c.re.MatchString(m.Value)) {
			return true
		}
	}
	return false
}

// applies reports whether m is a matcher this condition looks at.
func (c *compiledCond) applies(m *labels.Matcher) bool {
	return m.Name == c.Name && (len(c.Types) == 0 || slices.Contains(c.Types, m.Type.String()))
}

// contains reports whether every group stays inside the rule's query
// conditions, as an allow requires, so the rule may stand in for an allow and
// suppress default_action: block. empty_selector and absent describe the
// selector itself, so matching them is enough.
func (r *compiledRule) contains(groups []group) bool {
	for _, g := range groups {
		for i := range r.when {
			c := &r.when[i]
			if c.Source == SourceQuery && !c.EmptySelector && !c.Absent && !slices.ContainsFunc(g, c.within) {
				return false
			}
		}
	}
	return true
}

// within reports whether m can only select values c accepts: = with such a
// value, or =~ made only of such literals (a|b). Anything else may select more.
func (c *compiledCond) within(m *labels.Matcher) bool {
	if !c.applies(m) {
		return false
	}
	switch m.Type {
	case labels.MatchEqual:
		return c.accepts(m.Value)
	case labels.MatchRegexp:
		for part := range strings.SplitSeq(m.Value, "|") {
			if regexp.QuoteMeta(part) != part || !c.accepts(part) {
				return false
			}
		}
		return true
	}
	return false
}

// accepts reports whether a stream with label value v is inside c: a listed
// value, or else a non-empty value (the label is present) matching the regex.
func (c *compiledCond) accepts(v string) bool {
	if len(c.Values) > 0 {
		return slices.Contains(c.Values, v)
	}
	return v != "" && (c.re == nil || c.re.MatchString(v))
}

// allAccept reports whether every matcher on the label, whatever its type, accepts v.
func (c *compiledCond) allAccept(g group, v string) bool {
	for _, m := range g {
		if m.Name == c.Name && !m.Matches(v) {
			return false
		}
	}
	return true
}

// missing returns the required labels not satisfied by every matched group,
// in requirement order and without duplicates.
func (r *compiledRule) missing(groups []group) []string {
	var out []string
	for _, q := range r.Require {
		if slices.Contains(out, q.Name) {
			continue
		}
		if slices.ContainsFunc(groups, func(g group) bool { return !satisfies(g, q) }) {
			out = append(out, q.Name)
		}
	}
	return out
}

func satisfies(g group, q Requirement) bool {
	for _, m := range g {
		if m.Name != q.Name || !slices.Contains(q.Types, m.Type.String()) {
			continue
		}
		if isCatchAll(m) {
			if q.AllowCatchAll {
				return true
			}
			continue
		}
		if acceptsEmpty(m) {
			continue
		}
		return true
	}
	return false
}

// acceptsEmpty reports whether a positive matcher (=, =~) also selects streams
// without the label (namespace="", namespace=~"a*"). It does not narrow the
// query: Loki only filters on it after fetching chunks.
func acceptsEmpty(m *labels.Matcher) bool {
	return (m.Type == labels.MatchEqual || m.Type == labels.MatchRegexp) && m.Matches("")
}

// narrows reports whether m restricts which streams are read: a positive
// matcher (=, =~) that is not a catch-all and does not accept "". Negative
// matchers never narrow, they only exclude from everything else.
func narrows(m *labels.Matcher) bool {
	return (m.Type == labels.MatchEqual || m.Type == labels.MatchRegexp) && !isCatchAll(m) && !acceptsEmpty(m)
}

// parseQueryTags parses X-Query-Tags ("k=v,k2=v2") into lower-cased keys.
func parseQueryTags(h http.Header) map[string][]string {
	var tags map[string][]string
	for _, line := range h.Values(queryTagsHeader) {
		for pair := range strings.SplitSeq(line, ",") {
			k, v, ok := strings.Cut(pair, "=")
			if !ok {
				continue
			}
			if tags == nil {
				tags = map[string][]string{}
			}
			k = strings.ToLower(strings.TrimSpace(k))
			tags[k] = append(tags[k], strings.TrimSpace(v))
		}
	}
	return tags
}
