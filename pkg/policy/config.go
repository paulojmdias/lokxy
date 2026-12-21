// Package policy implements the lokxy query policy engine (RFC 0001).
//
// It is a pure library: it parses LogQL, evaluates operator-defined rules
// against stream selectors and request headers, and returns a Decision. It
// does not touch the proxy, the HTTP server or the metrics pipeline.
package policy

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"

	logsyntax "github.com/grafana/loki/v3/pkg/logql/syntax"
)

// Rule actions.
const (
	ActionAllow          = "allow"
	ActionBlock          = "block"
	ActionRequireMatcher = "require_matcher"
	ActionInjectMatcher  = "inject_matcher"
)

// Enforcement modes and top-level settings.
const (
	EnforcementWarn    = "warn"
	EnforcementEnforce = "enforce"

	// ModeAllow and ModeBlock are the values of default_action,
	// on_parse_error and unrouted_paths.
	ModeAllow = "allow"
	ModeBlock = "block"
)

// Condition sources.
const (
	SourceQuery    = "query"
	SourceHeader   = "header"
	SourceQueryTag = "query_tag"
)

// DefaultReason is used when default_action is block and no reason is set.
const DefaultReason = "Query rejected by default policy"

// Config is the query_policies section of the lokxy configuration.
type Config struct {
	// Enabled is checked by the caller; Compile and Evaluate ignore it.
	Enabled       bool     `yaml:"enabled,omitempty"`
	DefaultAction string   `yaml:"default_action,omitempty"`
	DefaultReason string   `yaml:"default_reason,omitempty"`
	OnParseError  string   `yaml:"on_parse_error,omitempty"`
	UnroutedPaths string   `yaml:"unrouted_paths,omitempty"`
	LogHeaders    []string `yaml:"log_headers,omitempty"`
	Rules         []Rule   `yaml:"rules,omitempty"`
}

// Rule is a single policy rule.
type Rule struct {
	Name        string        `yaml:"name,omitempty"`
	Action      string        `yaml:"action,omitempty"`
	Enforcement string        `yaml:"enforcement,omitempty"`
	Reason      string        `yaml:"reason,omitempty"`
	DocsURL     string        `yaml:"docs_url,omitempty"`
	Endpoints   []string      `yaml:"endpoints,omitempty"`
	When        []Condition   `yaml:"when,omitempty"`
	Require     []Requirement `yaml:"require,omitempty"`
	Inject      *Injection    `yaml:"inject,omitempty"`
}

// Condition is one entry of a rule's when list. All conditions of a rule must
// match.
type Condition struct {
	Source        string   `yaml:"source,omitempty"`
	Name          string   `yaml:"name,omitempty"`
	Values        []string `yaml:"values,omitempty"`
	Regex         string   `yaml:"regex,omitempty"`
	Types         []string `yaml:"types,omitempty"`
	Absent        bool     `yaml:"absent,omitempty"`
	EmptySelector bool     `yaml:"empty_selector,omitempty"`

	re *regexp.Regexp // Regex, anchored; compiled by Validate and reused by Compile
}

// UnmarshalYAML accepts `value: x` as shorthand for `values: [x]`.
func (c *Condition) UnmarshalYAML(unmarshal func(any) error) error {
	raw, err := checkKeys(unmarshal, Condition{}, "value")
	if err != nil {
		return err
	}
	if err := checkPresent(raw); err != nil {
		return err
	}
	type plain Condition // drops the method set to avoid recursion
	aux := struct {
		plain `yaml:",inline"`
		Value *string `yaml:"value,omitempty"`
	}{}
	if err := unmarshal(&aux); err != nil {
		return err
	}
	*c = Condition(aux.plain)
	if aux.Value != nil {
		if len(c.Values) > 0 {
			return errors.New("condition sets both value and values")
		}
		c.Values = []string{*aux.Value}
	}
	return nil
}

// checkPresent guards against YAML that silently changes a rule. A key that is
// omitted gets its documented default, but a key that is present must say
// something. YAML would otherwise turn these into that default:
//   - null (absent: ~ becomes false, enforcement: ~ becomes warn),
//   - an empty list (an allow rule's when: [] becomes allow-everything),
//   - a null list entry (dropped when decoding into a slice),
//   - an empty string on an enum or regex key (enforcement: "" becomes warn).
//
// Keys in nullable may be null or empty, meaning the same as omitting them.
func checkPresent(raw map[string]any, nullable ...string) error {
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		if slices.Contains(nullable, k) {
			continue
		}
		v := raw[k]
		list, isList := v.([]any)
		if v == nil || (isList && len(list) == 0) || (v == "" && slices.Contains(noEmptyString, k)) {
			return fmt.Errorf("%s is present but empty: omit it instead", k)
		}
		if slices.ContainsFunc(list, func(e any) bool { return e == nil }) {
			return fmt.Errorf("%s has a null entry", k)
		}
	}
	for _, k := range nullable {
		if list, _ := raw[k].([]any); slices.ContainsFunc(list, func(e any) bool { return e == nil }) {
			return fmt.Errorf("%s has a null entry", k)
		}
	}
	return nil
}

// noEmptyString are keys where "" would silently mean the default.
var noEmptyString = []string{"regex", "source", "enforcement", "default_action", "on_parse_error", "unrouted_paths"}

// UnmarshalYAML rejects unknown keys, so a misspelled `when` cannot turn an
// allow rule into allow-everything under a non-strict YAML loader.
func (c *Config) UnmarshalYAML(unmarshal func(any) error) error {
	type plain Config
	raw, err := checkKeys(unmarshal, Config{})
	if err != nil {
		return err
	}
	if err := checkPresent(raw, "rules", "log_headers"); err != nil {
		return err
	}
	return unmarshal((*plain)(c))
}

// UnmarshalYAML rejects unknown keys and present but empty lists (see checkPresent).
func (r *Rule) UnmarshalYAML(unmarshal func(any) error) error {
	type plain Rule
	raw, err := checkKeys(unmarshal, Rule{})
	if err != nil {
		return err
	}
	if err := checkPresent(raw); err != nil {
		return err
	}
	return unmarshal((*plain)(r))
}

// UnmarshalYAML rejects unknown keys and present but empty lists (see checkPresent).
func (q *Requirement) UnmarshalYAML(unmarshal func(any) error) error {
	type plain Requirement
	raw, err := checkKeys(unmarshal, Requirement{})
	if err != nil {
		return err
	}
	if err := checkPresent(raw); err != nil {
		return err
	}
	return unmarshal((*plain)(q))
}

// checkKeys fails if the YAML mapping has a key that is not a yaml tag of v's
// type (or in extra). It returns the decoded mapping.
func checkKeys(unmarshal func(any) error, v any, extra ...string) (map[string]any, error) {
	var raw map[string]any
	if err := unmarshal(&raw); err != nil {
		return nil, err
	}
	t := reflect.TypeOf(v)
	known := slices.Clone(extra)
	for f := range t.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("yaml"), ","); name != "" && name != "-" {
			known = append(known, name)
		}
	}
	var unknown []string
	for k := range raw {
		if !slices.Contains(known, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) == 0 {
		return raw, nil
	}
	slices.Sort(unknown)
	slices.Sort(known)
	return nil, fmt.Errorf("unknown key %q in %s (known: %s)", unknown[0], t.Name(), strings.Join(known, ", "))
}

// Requirement is one entry of a require_matcher rule's require list.
type Requirement struct {
	Name          string   `yaml:"name,omitempty"`
	Types         []string `yaml:"types,omitempty"`
	AllowCatchAll bool     `yaml:"allow_catch_all,omitempty"`
}

// Injection describes the matcher added by an inject_matcher rule. It is not
// supported yet; Validate rejects inject_matcher rules.
type Injection struct {
	Name     string `yaml:"name,omitempty"`
	Value    string `yaml:"value,omitempty"`
	Type     string `yaml:"type,omitempty"`
	IfAbsent bool   `yaml:"if_absent,omitempty"`
}

// invisibleHeaders are removed from Request.Header by net/http's server (Host
// moves to Request.Host, Transfer-Encoding to Request.TransferEncoding), so a
// condition on them could never match.
var invisibleHeaders = []string{"Host", "Transfer-Encoding"}

var (
	matcherTypes = []string{"=", "!=", "=~", "!~"}
	// DefaultRequireTypes are the matcher types that satisfy a requirement.
	DefaultRequireTypes = []string{"=", "=~"}
)

// applyDefaults fills unset fields in place.
func (c *Config) applyDefaults() {
	if c.DefaultAction == "" {
		c.DefaultAction = ModeAllow
	}
	if c.DefaultReason == "" {
		c.DefaultReason = DefaultReason
	}
	if c.OnParseError == "" {
		c.OnParseError = ModeAllow
	}
	if c.UnroutedPaths == "" {
		c.UnroutedPaths = ModeAllow
	}
	for i := range c.Rules {
		r := &c.Rules[i]
		r.Reason = strings.TrimSpace(r.Reason) // YAML `reason: >` keeps a trailing newline
		if r.Enforcement == "" {
			r.Enforcement = EnforcementWarn
		}
		if len(r.Endpoints) == 0 {
			r.Endpoints = slices.Clone(defaultEndpoints)
		}
		for j := range r.When {
			if r.When[j].Source == "" {
				r.When[j].Source = SourceQuery
			}
		}
		for j := range r.Require {
			if len(r.Require[j].Types) == 0 {
				r.Require[j].Types = slices.Clone(DefaultRequireTypes)
			}
		}
	}
}

// Validate applies defaults and checks every rule described in the RFC
// "Validation" section. Errors name the rule index and name.
func (c *Config) Validate() error {
	c.applyDefaults()

	for _, f := range []struct{ field, val string }{
		{"default_action", c.DefaultAction},
		{"on_parse_error", c.OnParseError},
		{"unrouted_paths", c.UnroutedPaths},
	} {
		if f.val != ModeAllow && f.val != ModeBlock {
			return fmt.Errorf("%s: invalid value %q (want allow or block)", f.field, f.val)
		}
	}

	seen := make(map[string]int, len(c.Rules))
	for i := range c.Rules {
		r := &c.Rules[i]
		if err := r.validate(); err != nil {
			return fmt.Errorf("rule[%d] %q: %w", i, r.Name, err)
		}
		if prev, dup := seen[r.Name]; dup {
			return fmt.Errorf("rule[%d] %q: duplicate name (first used by rule[%d])", i, r.Name, prev)
		}
		seen[r.Name] = i
	}
	return nil
}

func (r *Rule) validate() error {
	if strings.TrimSpace(r.Name) == "" {
		return errors.New("name is required")
	}
	switch r.Action {
	case ActionAllow, ActionBlock, ActionRequireMatcher:
	case ActionInjectMatcher:
		return errors.New("action inject_matcher is not supported yet (RFC 0001 phase 2)")
	default:
		return fmt.Errorf("invalid action %q (want allow, block or require_matcher)", r.Action)
	}
	if r.Enforcement != EnforcementWarn && r.Enforcement != EnforcementEnforce {
		return fmt.Errorf("invalid enforcement %q (want warn or enforce)", r.Enforcement)
	}
	if (r.Action == ActionBlock || r.Action == ActionRequireMatcher) && strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("reason is required for action %s", r.Action)
	}
	for _, e := range r.Endpoints {
		if !slices.Contains(knownEndpoints, e) {
			return fmt.Errorf("unknown endpoint %q", e)
		}
	}
	for j := range r.When {
		if err := r.When[j].validate(); err != nil {
			return fmt.Errorf("when[%d]: %w", j, err)
		}
		if r.Action == ActionAllow && r.When[j].Source == SourceQuery && !r.When[j].allowSafe() {
			return fmt.Errorf("when[%d]: an allow rule's query condition must use values, absent or empty_selector; "+
				"regex or a bare name also matches broader selectors such as {%s=~\".+\"} or {%s!=\"x\"}",
				j, r.When[j].Name, r.When[j].Name)
		}
		if c := r.When[j]; r.Action == ActionAllow && c.Source == SourceQuery && len(c.Values) > 0 &&
			len(c.Types) > 0 && !slices.Contains(c.Types, "=") && !slices.Contains(c.Types, "=~") {
			return fmt.Errorf("when[%d]: an allow rule's values condition needs = or =~ in types: "+
				"negative matchers never stay within values, so the rule could never fire", j)
		}
		if c := r.When[j]; r.Action == ActionAllow && c.Source == SourceQuery && slices.Contains(c.Values, "") {
			return fmt.Errorf("when[%d]: an allow rule's values cannot include \"\": %s=\"\" selects streams without %s, "+
				"so {%s=\"\", app=~\".+\"} would skip every later rule", j, c.Name, c.Name, c.Name)
		}
	}
	if r.Action == ActionAllow && hasAbsent(r.When) && !hasQueryValues(r.When) {
		return errors.New("an allow rule using absent needs another query condition with values: " +
			"absent alone also fires on {} and {app=~\".+\"} and would skip every later rule")
	}

	if r.Action == ActionRequireMatcher {
		if len(r.Require) == 0 {
			return errors.New("require must list at least one label for action require_matcher")
		}
		for j, q := range r.Require {
			if err := checkName(q.Name); err != nil {
				return fmt.Errorf("require[%d]: %w", j, err)
			}
			if !isLabelName(q.Name) {
				return fmt.Errorf("require[%d]: label name %q can never appear in a LogQL selector", j, q.Name)
			}
			if err := checkTypes(q.Types); err != nil {
				return fmt.Errorf("require[%d]: %w", j, err)
			}
		}
	} else if len(r.Require) > 0 {
		return fmt.Errorf("require is only valid with action require_matcher, not %s", r.Action)
	}
	if r.Inject != nil {
		return fmt.Errorf("inject is only valid with action inject_matcher, not %s", r.Action)
	}
	return nil
}

func (c *Condition) validate() error {
	switch c.Source {
	case SourceQuery, SourceHeader, SourceQueryTag:
	default:
		return fmt.Errorf("invalid source %q (want query, header or query_tag)", c.Source)
	}
	if c.Source == SourceHeader && slices.Contains(invisibleHeaders, http.CanonicalHeaderKey(c.Name)) {
		return fmt.Errorf("header %s is not visible to header conditions: Go's HTTP server moves it out of the request headers", c.Name)
	}
	if err := c.checkCanMatch(); err != nil {
		return err
	}
	if len(c.Values) > 0 && c.Regex != "" {
		return errors.New("values and regex are mutually exclusive")
	}
	c.re = nil // always rebuilt from the current Regex; Compile reuses it
	if c.Regex != "" {
		re, err := compileAnchored(c.Regex)
		if err != nil {
			return fmt.Errorf("invalid regex: %w", err)
		}
		c.re = re
	}
	if c.Source != SourceQuery && (len(c.Types) > 0 || c.Absent || c.EmptySelector) {
		return fmt.Errorf("types, absent and empty_selector are only valid with source query, not %s", c.Source)
	}
	if err := checkTypes(c.Types); err != nil {
		return err
	}
	if c.EmptySelector {
		if c.Name != "" || len(c.Values) > 0 || c.Regex != "" || c.Absent || len(c.Types) > 0 {
			return errors.New("empty_selector cannot be combined with name, values, regex, types or absent")
		}
		return nil
	}
	if err := checkName(c.Name); err != nil {
		return err
	}
	if c.Absent && (len(c.Values) > 0 || c.Regex != "" || len(c.Types) > 0) {
		return errors.New("absent cannot be combined with values, regex or types")
	}
	return nil
}

// allowSafe reports whether a query condition can sit in an allow rule: values
// (matched by containment), absent, or empty_selector. regex and a bare name
// also fire on broader selectors and would skip every later rule.
func (c *Condition) allowSafe() bool {
	return c.EmptySelector || c.Absent || len(c.Values) > 0
}

func hasAbsent(when []Condition) bool {
	return slices.ContainsFunc(when, func(c Condition) bool { return c.Source == SourceQuery && c.Absent })
}

func hasQueryValues(when []Condition) bool {
	return slices.ContainsFunc(when, func(c Condition) bool { return c.Source == SourceQuery && len(c.Values) > 0 })
}

// checkName rejects a blank label, header or tag name, and one with surrounding
// whitespace: neither can ever equal a real name, so the rule would silently
// never match.
func checkName(name string) error {
	switch trimmed := strings.TrimSpace(name); {
	case trimmed == "":
		return errors.New("name is required")
	case trimmed != name:
		return fmt.Errorf("name %q has surrounding whitespace", name)
	}
	return nil
}

// checkCanMatch rejects names and values that no request can ever carry, which
// would silently disable the rule: a label name Loki's parser rejects,
// a header name outside the HTTP token grammar, a tag key or value with "," or
// "=" (the X-Query-Tags separators), and header or tag values with surrounding
// whitespace (both are trimmed on the way in).
func (c *Condition) checkCanMatch() error {
	if c.EmptySelector || c.Name == "" || strings.TrimSpace(c.Name) != c.Name {
		return nil // blank or padded names get checkName's clearer error
	}
	switch c.Source {
	case SourceQuery:
		if !isLabelName(c.Name) {
			return fmt.Errorf("label name %q can never appear in a LogQL selector", c.Name)
		}
	case SourceHeader:
		if !isHeaderName(c.Name) {
			return fmt.Errorf("header name %q is not a valid HTTP header name", c.Name)
		}
	case SourceQueryTag:
		if strings.ContainsAny(c.Name, ",=") {
			return fmt.Errorf("query_tag name %q cannot contain \",\" or \"=\"", c.Name)
		}
	}
	if c.Source == SourceQuery {
		return nil
	}
	for _, v := range c.Values {
		if strings.TrimSpace(v) != v {
			return fmt.Errorf("value %q has surrounding whitespace, which is trimmed from %s values", v, c.Source)
		}
		if c.Source == SourceQueryTag && strings.ContainsAny(v, ",") {
			return fmt.Errorf("query_tag value %q cannot contain \",\"", v)
		}
	}
	return nil
}

// isLabelName reports whether Loki's parser reads name as a selector label.
// Reserved words (json, by, on, pattern, ...) are not, in any case.
func isLabelName(name string) bool {
	m, err := logsyntax.ParseMatchers("{"+name+`=""}`, false)
	return err == nil && len(m) == 1 && m[0].Name == name
}

// isHeaderName reports whether name is an RFC 9110 token, as
// golang.org/x/net/http/httpguts.ValidHeaderFieldName checks.
func isHeaderName(name string) bool {
	for _, r := range name {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if !alnum && !strings.ContainsRune("!#$%&'*+-.^_`|~", r) {
			return false
		}
	}
	return name != ""
}

// compileAnchored compiles expr as a full match. The pattern must compile both
// alone and wrapped: alone catches a stray paren that wrapping would balance
// (foo)|(bar would become ^(?:foo)|(bar)$ and match partially), wrapped catches
// a \Q with no \E, which would swallow the closing )$ as literal text.
func compileAnchored(expr string) (*regexp.Regexp, error) {
	// Parsing is enough to reject the stray paren; only the anchored form is compiled.
	if _, err := syntax.Parse(expr, syntax.Perl); err != nil {
		return nil, err
	}
	return regexp.Compile("^(?:" + expr + ")$")
}

func checkTypes(types []string) error {
	for _, t := range types {
		if !slices.Contains(matcherTypes, t) {
			return fmt.Errorf("invalid matcher type %q (want =, !=, =~ or !~)", t)
		}
	}
	return nil
}
