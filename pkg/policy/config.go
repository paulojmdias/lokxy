// Package policy implements the lokxy query policy engine (RFC 0001).
//
// It is a pure library: it parses LogQL, evaluates operator-defined rules
// against stream selectors and request headers, and returns a Decision. It
// does not touch the proxy, the HTTP server or the metrics pipeline.
package policy

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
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
	Enabled       bool     `yaml:"enabled"`
	DefaultAction string   `yaml:"default_action"`
	DefaultReason string   `yaml:"default_reason"`
	OnParseError  string   `yaml:"on_parse_error"`
	UnroutedPaths string   `yaml:"unrouted_paths"`
	LogHeaders    []string `yaml:"log_headers"`
	Rules         []Rule   `yaml:"rules"`
}

// Rule is a single policy rule.
type Rule struct {
	Name        string        `yaml:"name"`
	Action      string        `yaml:"action"`
	Enforcement string        `yaml:"enforcement"`
	Reason      string        `yaml:"reason"`
	DocsURL     string        `yaml:"docs_url"`
	Endpoints   []string      `yaml:"endpoints"`
	When        []Condition   `yaml:"when"`
	Require     []Requirement `yaml:"require"`
	Inject      *Injection    `yaml:"inject"`
}

// Condition is one entry of a rule's when list. All conditions of a rule must
// match.
type Condition struct {
	Source        string   `yaml:"source"`
	Name          string   `yaml:"name"`
	Values        []string `yaml:"values"`
	Regex         string   `yaml:"regex"`
	Types         []string `yaml:"types"`
	Absent        bool     `yaml:"absent"`
	EmptySelector bool     `yaml:"empty_selector"`

	re *regexp.Regexp // Regex, anchored; set by Validate so Compile does not compile it again
}

// UnmarshalYAML accepts `value: x` as shorthand for `values: [x]`.
func (c *Condition) UnmarshalYAML(unmarshal func(any) error) error {
	raw, err := checkKeys(unmarshal, Condition{}, "value")
	if err != nil {
		return err
	}
	if err := checkPresent(raw, false, "values", "types", "value", "regex"); err != nil {
		return err
	}
	if raw["regex"] == "" {
		return errors.New("regex is present but empty: omit it instead")
	}
	type plain Condition // drops the method set to avoid recursion
	aux := struct {
		plain `yaml:",inline"`
		Value *string `yaml:"value"`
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

// checkPresent guards against YAML that silently widens a rule. A key that is
// omitted gets its documented default, but a key that is present must say
// something: null or an empty list (unless allowEmpty, where they mean the same
// as omitting the key) or a null entry (YAML drops those when decoding into a
// slice) would quietly turn into that default, for example an allow rule's
// `when: []` into allow-everything.
func checkPresent(raw map[string]any, allowEmpty bool, keys ...string) error {
	for _, k := range keys {
		v, ok := raw[k]
		if !ok {
			continue
		}
		list, isList := v.([]any)
		if !allowEmpty && (v == nil || (isList && len(list) == 0)) {
			return fmt.Errorf("%s is present but empty: omit it instead", k)
		}
		if slices.ContainsFunc(list, func(e any) bool { return e == nil }) {
			return fmt.Errorf("%s has a null entry", k)
		}
	}
	return nil
}

// UnmarshalYAML rejects unknown keys, so a misspelled `when` cannot turn an
// allow rule into allow-everything under a non-strict YAML loader.
func (c *Config) UnmarshalYAML(unmarshal func(any) error) error {
	type plain Config
	raw, err := checkKeys(unmarshal, Config{})
	if err != nil {
		return err
	}
	if err := checkPresent(raw, true, "rules", "log_headers"); err != nil {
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
	if err := checkPresent(raw, false, "when", "endpoints", "require"); err != nil {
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
	if err := checkPresent(raw, false, "types"); err != nil {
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
	Name          string   `yaml:"name"`
	Types         []string `yaml:"types"`
	AllowCatchAll bool     `yaml:"allow_catch_all"`
}

// Injection describes the matcher added by an inject_matcher rule. It is not
// supported yet; Validate rejects inject_matcher rules.
type Injection struct {
	Name     string `yaml:"name"`
	Value    string `yaml:"value"`
	Type     string `yaml:"type"`
	IfAbsent bool   `yaml:"if_absent"`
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
	if len(c.Values) > 0 && c.Regex != "" {
		return errors.New("values and regex are mutually exclusive")
	}
	// Reuse the regex compiled by an earlier Validate only if it came from the
	// current Regex, so config.Validate then Compile compiles it once, never stale.
	switch {
	case c.Regex == "":
		c.re = nil
	case c.re == nil || c.re.String() != anchored(c.Regex):
		c.re = nil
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

// compileAnchored compiles expr as a full match. The pattern must compile both
// alone and wrapped: alone catches a stray paren that wrapping would balance
// (foo)|(bar would become ^(?:foo)|(bar)$ and match partially), wrapped catches
// a \Q with no \E, which would swallow the closing )$ as literal text.
func compileAnchored(expr string) (*regexp.Regexp, error) {
	// Parsing is enough to reject the stray paren; only the anchored form is compiled.
	if _, err := syntax.Parse(expr, syntax.Perl); err != nil {
		return nil, err
	}
	return regexp.Compile(anchored(expr))
}

func anchored(expr string) string { return "^(?:" + expr + ")$" }

func checkTypes(types []string) error {
	for _, t := range types {
		if !slices.Contains(matcherTypes, t) {
			return fmt.Errorf("invalid matcher type %q (want =, !=, =~ or !~)", t)
		}
	}
	return nil
}
