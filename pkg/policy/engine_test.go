package policy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	reqNS = `
  - name: require-ns
    action: require_matcher
    enforcement: enforce
    reason: must set namespace
    docs_url: https://docs.example/ns
    when:
      - {name: service, values: [payments]}
    require:
      - name: namespace
`
	emptySel = `
  - name: no-empty
    action: block
    enforcement: enforce
    reason: too broad
    docs_url: https://docs.example/empty
    when:
      - empty_selector: true
`
)

func engine(t *testing.T, top, rules string) *Engine {
	t.Helper()
	c := parseCfg(t, top+"\nrules:"+rules)
	e, err := Compile(c)
	require.NoError(t, err)
	return e
}

func qr(queries ...string) Request {
	return Request{Pattern: EndpointQueryRange, Queries: queries}
}

func TestEvaluateRequire(t *testing.T) {
	tests := []struct {
		name  string
		rules string
		query string
		want  Result
	}{
		{"missing", reqNS, `{service="payments"}`, ResultReject},
		{"present", reqNS, `{service="payments", namespace="prod"}`, ResultPass},
		{"present regex", reqNS, `{service="payments", namespace=~"prod.*"}`, ResultPass},
		{"catch-all does not satisfy", reqNS, `{service="payments", namespace=~".+"}`, ResultReject},
		{"grouped catch-all does not satisfy", reqNS, `{service="payments", namespace=~"(.+)"}`, ResultReject},
		{"counted catch-all does not satisfy", reqNS, `{service="payments", namespace=~".{1,}"}`, ResultReject},
		{"word-class catch-all does not satisfy", reqNS, `{service="payments", namespace=~"[a-z0-9-]+"}`, ResultReject},
		{"narrow regex satisfies", reqNS, `{service="payments", namespace=~"prod-.+"}`, ResultPass},
		{"negative does not satisfy", reqNS, `{service="payments", namespace!="x"}`, ResultReject},
		{"rule not matched", reqNS, `{service="other"}`, ResultPass},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := engine(t, "", tc.rules).Evaluate(qr(tc.query))
			require.Equal(t, tc.want, d.Result)
		})
	}
}

func TestRequireRejectsEmptyAcceptingMatchers(t *testing.T) {
	e := engine(t, "", reqNS)
	for _, q := range []string{
		`{service="payments", namespace=""}`,
		`{service="payments", namespace=~"a*"}`,
		`{service="payments", namespace=~"a?"}`,
	} {
		require.Equal(t, ResultReject, e.Evaluate(qr(q)).Result, q)
	}
	require.Equal(t, ResultPass, e.Evaluate(qr(`{service="payments", namespace="a"}`)).Result)

	rules := `
  - {name: r, action: require_matcher, enforcement: enforce, reason: x, require: [{name: ns, allow_catch_all: true}]}
`
	e = engine(t, "", rules)
	require.Equal(t, ResultPass, e.Evaluate(qr(`{ns=~".*"}`)).Result, "catch-all allowed on request")
	require.Equal(t, ResultReject, e.Evaluate(qr(`{ns=""}`)).Result)
}

func TestAllowCatchAll(t *testing.T) {
	rules := `
  - name: r
    action: require_matcher
    enforcement: enforce
    reason: x
    when: [{name: service, values: [payments]}]
    require: [{name: namespace, allow_catch_all: true}]
`
	d := engine(t, "", rules).Evaluate(qr(`{service="payments", namespace=~".+"}`))
	require.Equal(t, ResultPass, d.Result)
}

func TestRequireCustomTypes(t *testing.T) {
	rules := `
  - name: r
    action: require_matcher
    enforcement: enforce
    reason: x
    require: [{name: ns, types: ["!="]}]
`
	e := engine(t, "", rules)
	require.Equal(t, ResultPass, e.Evaluate(qr(`{a="b", ns!="x"}`)).Result)
	require.Equal(t, ResultReject, e.Evaluate(qr(`{a="b", ns="x"}`)).Result)
}

func TestMissingCollectsAll(t *testing.T) {
	rules := `
  - name: r
    action: require_matcher
    enforcement: enforce
    reason: need labels
    docs_url: https://d.example
    require: [{name: namespace}, {name: cluster}, {name: app}]
`
	d := engine(t, "", rules).Evaluate(qr(`{app="x"}`))
	require.Equal(t, ResultReject, d.Result)
	require.Len(t, d.Violations, 1)
	require.Equal(t, []string{"namespace", "cluster"}, d.Violations[0].Missing)
	require.Equal(t,
		"query rejected by lokxy policy:\n- r: need labels (missing: namespace, cluster). See https://d.example",
		d.Message())
}

func TestMissingFollowsRequirementOrder(t *testing.T) {
	rules := `
  - name: r
    action: require_matcher
    enforcement: enforce
    reason: need labels
    require: [{name: cluster}, {name: namespace}, {name: app}]
`
	// first selector lacks namespace, second lacks cluster: requirement order wins
	d := engine(t, "", rules).Evaluate(qr(`rate({cluster="c", app="a"}[5m]) / rate({namespace="n", app="a"}[5m])`))
	require.Equal(t, ResultReject, d.Result)
	require.Equal(t, []string{"cluster", "namespace"}, d.Violations[0].Missing)

	// a label listed twice is reported once
	dup := `
  - {name: r, action: require_matcher, enforcement: enforce, reason: x, require: [{name: ns}, {name: ns, types: ["="]}]}
`
	d = engine(t, "", dup).Evaluate(qr(`{a="b"}`))
	require.Equal(t, []string{"ns"}, d.Violations[0].Missing)
}

func TestWarnBlockBeforeEnforceStillRejects(t *testing.T) {
	rules := `
  - name: soft
    action: block
    reason: soft block
` + reqNS
	d := engine(t, "", rules).Evaluate(qr(`{service="payments"}`))
	require.Equal(t, ResultReject, d.Result)
	require.Len(t, d.Violations, 2)
	require.Empty(t, d.Warnings, "warnings are dropped when rejecting")
	require.Contains(t, d.Message(), "require-ns")
	require.NotContains(t, d.Message(), "soft")
}

func TestWarnMode(t *testing.T) {
	rules := `
  - name: soft
    action: require_matcher
    reason: please add namespace
    require: [{name: namespace}]
`
	d := engine(t, "", rules).Evaluate(qr(`{a="b"}`))
	require.Equal(t, ResultWarn, d.Result)
	require.Equal(t, []string{"lokxy policy soft (warn): please add namespace (missing: namespace)"}, d.Warnings)

	rules = `
  - {name: docs, action: block, reason: why, docs_url: "https://d.example"}
`
	d = engine(t, "", rules).Evaluate(qr(`{a="b"}`))
	require.Equal(t, []string{"lokxy policy docs (warn): why. See https://d.example"}, d.Warnings)
	require.False(t, d.Rejected())
}

func TestAllowAfterViolationDoesNotClear(t *testing.T) {
	rules := reqNS + `
  - name: late-allow
    action: allow
`
	d := engine(t, "", rules).Evaluate(qr(`{service="payments"}`))
	require.Equal(t, ResultReject, d.Result)
}

func TestAllowFirstBypasses(t *testing.T) {
	rules := `
  - name: bypass
    action: allow
    when:
      - {source: header, name: x-user, values: [sre-bot]}
` + reqNS + emptySel
	e := engine(t, "default_action: block", rules)
	h := http.Header{}
	h.Set("X-User", "sre-bot")
	d := e.Evaluate(Request{Pattern: EndpointQueryRange, Queries: []string{`{service="payments"}`, `{}`}, Header: h})
	require.Equal(t, ResultPass, d.Result)
	require.Equal(t, "bypass", d.FiredRules[0].Name)

	d = e.Evaluate(qr(`{service="payments"}`))
	require.Equal(t, ResultReject, d.Result)
}

func TestAllowMustCoverEverySelector(t *testing.T) {
	rules := `
  - name: allow-app
    action: allow
    when: [{name: app, values: [a]}]
` + emptySel
	e := engine(t, "", rules)
	d := e.Evaluate(qr(`rate({app="a"}[5m]) / rate({}[5m])`))
	require.Equal(t, ResultReject, d.Result)
	require.Len(t, d.FiredRules, 1, "the partial allow does not fire")

	d = e.Evaluate(qr(`rate({app="a"}[5m]) / rate({app="a", b="c"}[5m])`))
	require.Equal(t, ResultPass, d.Result)
	require.Equal(t, "allow-app", d.FiredRules[0].Name)
}

func TestDuplicateQueryCannotHideBroadQuery(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/loki/api/v1/query?query=%7B%7D&query=%7Ba%3D", nil)
	qs, err := ExtractQueries(r, EndpointQuery)
	require.NoError(t, err)
	d := engine(t, "", emptySel).Evaluate(Request{Pattern: EndpointQuery, Queries: qs})
	require.Equal(t, ResultReject, d.Result)
}

func TestAllowQueryConditionMustStayWithinValues(t *testing.T) {
	rules := `
  - name: ok-payments
    action: allow
    when: [{name: service, values: [payments, payments-worker]}]
` + emptySel
	e := engine(t, "default_action: block", rules)
	tests := []struct {
		q    string
		want Result
	}{
		{`{service="payments"}`, ResultPass},
		{`{service=~"payments|payments-worker"}`, ResultPass},
		{`{service=~"payments", app="x"}`, ResultPass},
		{`{app="x", service="payments"}`, ResultPass},
		{`{service=~".+"}`, ResultReject},
		{`{service=~"pay.*"}`, ResultReject},
		{`{service=~"payments|checkout"}`, ResultReject},
		{`{service=~"payments|"}`, ResultReject},
		{`{service!="checkout"}`, ResultReject},
		{`{service="checkout"}`, ResultReject},
		{`{service=~"payments.*"}`, ResultReject},
		{`rate({service="payments"}[5m]) / rate({service=~".+"}[5m])`, ResultReject},
	}
	for _, tc := range tests {
		require.Equal(t, tc.want, e.Evaluate(qr(tc.q)).Result, tc.q)
	}
}

func TestPerGroup(t *testing.T) {
	e := engine(t, "", reqNS)
	// second selector matches the rule's condition and lacks namespace
	d := e.Evaluate(qr(`rate({service="payments", namespace="p"}[5m]) / rate({service="payments"}[5m])`))
	require.Equal(t, ResultReject, d.Result)
	// only the non-payments group lacks namespace: rule not matched for it
	d = e.Evaluate(qr(`rate({service="payments", namespace="p"}[5m]) / rate({app="x"}[5m])`))
	require.Equal(t, ResultPass, d.Result)
	// the issue example: payments group lacks namespace
	d = e.Evaluate(qr(`rate({service="payments"}[5m]) / rate({app="x"}[5m])`))
	require.Equal(t, ResultReject, d.Result)
	require.Equal(t, []string{"namespace"}, d.Violations[0].Missing)
}

func TestSeriesPooling(t *testing.T) {
	e := engine(t, "", emptySel)
	d := e.Evaluate(Request{Pattern: EndpointSeries, Queries: []string{`{a="b"}`, `{c=~".*"}`}})
	require.Equal(t, ResultReject, d.Result)
	d = e.Evaluate(Request{Pattern: EndpointSeries, Queries: []string{`{a="b"}`, `{c="d"}`}})
	require.Equal(t, ResultPass, d.Result)
}

func TestSeriesWithoutMatchIsEmptySelector(t *testing.T) {
	e := engine(t, "", emptySel)
	r := httptest.NewRequest(http.MethodGet, "/loki/api/v1/series", nil)
	qs, err := ExtractQueries(r, EndpointSeries)
	require.NoError(t, err)
	require.Equal(t, ResultReject, e.Evaluate(Request{Pattern: EndpointSeries, Queries: qs}).Result)

	r = httptest.NewRequest(http.MethodGet, "/loki/api/v1/series?match=%7B%7D", nil)
	qs, err = ExtractQueries(r, EndpointSeries)
	require.NoError(t, err)
	require.Equal(t, ResultReject, e.Evaluate(Request{Pattern: EndpointSeries, Queries: qs}).Result)
}

func TestEmptySelector(t *testing.T) {
	e := engine(t, "", emptySel)
	tests := []struct {
		q    string
		want Result
	}{
		{`vector(1)+vector(1)`, ResultPass},
		{`{}`, ResultReject},
		{`{app=~".*", ns!=""}`, ResultReject},
		{`{app=~".*", ns="x"}`, ResultPass},
		{`{app="x"}`, ResultPass},
		{`rate({}[5m])`, ResultReject},
	}
	for _, tc := range tests {
		require.Equal(t, tc.want, e.Evaluate(qr(tc.q)).Result, tc.q)
	}
}

func TestZeroGroupsHeaderRuleStillApplies(t *testing.T) {
	rules := `
  - name: hdr
    action: block
    enforcement: enforce
    reason: nope
    when: [{source: header, name: X-Bad}]
`
	h := http.Header{"X-Bad": {"1"}}
	d := engine(t, "", rules).Evaluate(Request{Pattern: EndpointQuery, Queries: []string{`vector(1)`}, Header: h})
	require.Equal(t, ResultReject, d.Result)
}

func TestValuesMatching(t *testing.T) {
	rules := `
  - name: pay
    action: block
    enforcement: enforce
    reason: x
    when: [{name: service, values: [payments]}]
`
	e := engine(t, "", rules)
	tests := []struct {
		q    string
		want Result
	}{
		{`{service="payments"}`, ResultReject},
		{`{service=~"pay.*"}`, ResultReject},
		{`{service!="checkout"}`, ResultReject},
		{`{service="checkout"}`, ResultPass},
		{`{service!~"pay.*"}`, ResultPass},
		{`{other="payments"}`, ResultPass},
		{`{service=~"pay.*", service!="payments"}`, ResultPass},
		{`{service=~"pay.*", service!="checkout"}`, ResultReject},
		{`{service=~"pay.*", service="checkout"}`, ResultPass},
	}
	for _, tc := range tests {
		require.Equal(t, tc.want, e.Evaluate(qr(tc.q)).Result, tc.q)
	}
}

func TestConditionTypesRegexAbsent(t *testing.T) {
	rules := `
  - name: eq-only
    action: block
    enforcement: enforce
    reason: x
    when: [{name: a, types: ["="]}]
  - name: re
    action: block
    enforcement: enforce
    reason: y
    when: [{name: b, regex: "pr.*"}]
  - name: abs
    action: block
    enforcement: enforce
    reason: z
    when: [{name: c, absent: true}, {name: d}]
`
	e := engine(t, "", rules)
	require.Equal(t, "eq-only", e.Evaluate(qr(`{a="1", c="x"}`)).Violations[0].Rule)
	require.Equal(t, ResultPass, e.Evaluate(qr(`{a=~"1", c="x"}`)).Result)
	require.Equal(t, "re", e.Evaluate(qr(`{b="prod", c="x"}`)).Violations[0].Rule)
	require.Equal(t, "re", e.Evaluate(qr(`{b=~"prod|dev", c="x"}`)).Violations[0].Rule)
	require.Equal(t, ResultPass, e.Evaluate(qr(`{b="xprod", c="x"}`)).Result, "regex is anchored")
	require.Equal(t, "abs", e.Evaluate(qr(`{d="1"}`)).Violations[0].Rule)
	require.Equal(t, ResultPass, e.Evaluate(qr(`{d="1", c="1"}`)).Result)
}

func TestHeaderConditions(t *testing.T) {
	rules := `
  - name: h
    action: block
    enforcement: enforce
    reason: x
    when: [{source: header, name: x-forwarded-user, values: [alice]}]
  - name: hre
    action: block
    enforcement: enforce
    reason: y
    when: [{source: header, name: X-Scope-OrgID, regex: "t-.*"}]
`
	e := engine(t, "", rules)
	ev := func(h http.Header) Decision {
		return e.Evaluate(Request{Pattern: EndpointQuery, Queries: []string{`{a="b"}`}, Header: h})
	}
	require.Equal(t, ResultPass, ev(nil).Result)
	require.Equal(t, ResultReject, ev(http.Header{"X-Forwarded-User": {"alice"}}).Result)
	require.Equal(t, ResultPass, ev(http.Header{"X-Forwarded-User": {"bob"}}).Result)
	require.Equal(t, ResultReject, ev(http.Header{"X-Forwarded-User": {"bob", "alice"}}).Result, "multi-value")
	require.Equal(t, "hre", ev(http.Header{"X-Scope-Orgid": {"t-1"}}).Violations[0].Rule)
	require.Equal(t, ResultPass, ev(http.Header{"X-Scope-Orgid": {"xt-1"}}).Result)

	// header presence only
	e2 := engine(t, "", "\n  - {name: p, action: block, enforcement: enforce, reason: r, when: [{source: header, name: X-Any}]}\n")
	require.Equal(t, ResultReject, e2.Evaluate(Request{Pattern: EndpointQuery, Header: http.Header{"X-Any": {""}}}).Result)
}

func TestQueryTags(t *testing.T) {
	rules := `
  - name: drilldown
    action: allow
    when: [{source: query_tag, name: source, values: [grafana-lokiexplore-app]}]
  - name: feat
    action: block
    enforcement: enforce
    reason: x
    when: [{source: query_tag, name: FEATURE}]
` + emptySel
	e := engine(t, "", rules)
	ev := func(tag, q string) Decision {
		h := http.Header{}
		if tag != "" {
			h.Set("X-Query-Tags", tag)
		}
		return e.Evaluate(Request{Pattern: EndpointQuery, Queries: []string{q}, Header: h})
	}
	d := ev("Source=grafana-lokiexplore-app,Feature=x", `{}`)
	require.Equal(t, ResultPass, d.Result, "allow fires first")
	require.Equal(t, "drilldown", d.FiredRules[0].Name)
	d = ev("other=1, Feature = x", `{a="b"}`)
	require.Equal(t, "feat", d.Violations[0].Rule)
	require.Equal(t, ResultReject, ev("garbage,Source=nope", `{}`).Result)
	require.Equal(t, ResultReject, ev("", `{}`).Result)
}

func TestEndpointScoping(t *testing.T) {
	e := engine(t, "", emptySel)
	for _, p := range defaultEndpoints {
		require.Equal(t, ResultReject, e.Evaluate(Request{Pattern: p, Queries: []string{`{}`}}).Result, p)
	}
	require.Equal(t, ResultPass, e.Evaluate(Request{Pattern: EndpointLabels, Queries: []string{`{}`}}).Result)

	rules := `
  - {name: vol, action: block, enforcement: enforce, reason: r, endpoints: ["/loki/api/v1/index/volume"], when: [{empty_selector: true}]}
`
	e = engine(t, "", rules)
	require.Equal(t, ResultReject, e.Evaluate(Request{Pattern: EndpointIndexVolume, Queries: []string{`{}`}}).Result)
	require.Equal(t, ResultPass, e.Evaluate(qr(`{}`)).Result)
}

func TestMissingQueryParam(t *testing.T) {
	e := engine(t, "", emptySel)
	require.Equal(t, ResultPass, e.Evaluate(Request{Pattern: EndpointQuery}).Result)
}

func TestParseError(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want Result
	}{{"allow", ResultParseError}, {"block", ResultReject}} {
		d := engine(t, "on_parse_error: "+tc.mode, emptySel).Evaluate(qr(`{a=`))
		require.Equal(t, tc.want, d.Result, tc.mode)
		require.Error(t, d.ParseErr)
		if tc.want == ResultReject {
			require.Contains(t, d.Message(), "cannot parse query")
			require.Contains(t, d.Message(), d.ParseErr.Error())
		}
	}
}

func TestParseErrorStillRunsHeaderRules(t *testing.T) {
	rules := `
  - {name: blocked-user, action: block, enforcement: enforce, reason: nope, when: [{source: header, name: X-User, values: [mallory]}]}
  - {name: warn-tag, action: block, reason: soft, when: [{source: query_tag, name: src}]}
` + emptySel
	e := engine(t, "default_action: block", rules)
	req := func(user, tags string) Request {
		h := http.Header{}
		if user != "" {
			h.Set("X-User", user)
		}
		if tags != "" {
			h.Set("X-Query-Tags", tags)
		}
		return Request{Pattern: EndpointQueryRange, Queries: []string{`{a=`}, Header: h}
	}
	d := e.Evaluate(req("mallory", ""))
	require.Equal(t, ResultReject, d.Result)
	require.Error(t, d.ParseErr)
	require.Contains(t, d.Message(), "blocked-user")

	d = e.Evaluate(req("alice", "src=x"))
	require.Equal(t, ResultParseError, d.Result, "warn only: forwarded")
	require.Len(t, d.Warnings, 1)

	d = e.Evaluate(req("alice", ""))
	require.Equal(t, ResultParseError, d.Result, "query rules skipped, default_action not applied")
	require.Empty(t, d.Violations)
}

func TestParseErrorSkipsRequireWithoutQueryConditions(t *testing.T) {
	rules := `
  - {name: req, action: require_matcher, reason: r, require: [{name: ns}]}
`
	d := engine(t, "", rules).Evaluate(qr(`{a=`))
	require.Equal(t, ResultParseError, d.Result)
	require.Empty(t, d.FiredRules)
}

func TestParseErrorBlockAllowsEscapeHatch(t *testing.T) {
	rules := `
  - {name: sre, action: allow, when: [{source: header, name: X-User, values: [sre-bot]}]}
  - {name: hdr, action: block, enforcement: enforce, reason: nope, when: [{source: header, name: X-Bad}]}
`
	e := engine(t, "on_parse_error: block", rules)
	ev := func(h http.Header) Decision {
		return e.Evaluate(Request{Pattern: EndpointQuery, Queries: []string{`{a=`}, Header: h})
	}
	d := ev(http.Header{"X-User": {"sre-bot"}})
	require.Equal(t, ResultParseError, d.Result, "escape hatch bypasses the parse block")
	require.Error(t, d.ParseErr)

	d = ev(nil)
	require.Equal(t, ResultReject, d.Result)
	require.Contains(t, d.Message(), "cannot parse query")

	// an enforced block ends evaluation before the implicit parse rule
	d = ev(http.Header{"X-Bad": {"1"}})
	require.Equal(t, ResultReject, d.Result)
	require.Len(t, d.Violations, 1)
	require.Equal(t, "hdr", d.Violations[0].Rule)
	require.Error(t, d.ParseErr)
}

func TestEmptySelectorIgnoresEmptyAcceptingMatchers(t *testing.T) {
	e := engine(t, "", emptySel)
	for q, want := range map[string]Result{
		`{app=~".+", foo=""}`:     ResultReject,
		`{foo=""}`:                ResultReject,
		`{foo=~"a*"}`:             ResultReject,
		`{app="x", foo=""}`:       ResultPass,
		`{app=~"x.+", foo=~".*"}`: ResultPass,
		`{app!="x", foo=""}`:      ResultReject, // negatives never narrow
		`{app=~".+", foo!="x"}`:   ResultReject,
		`{app!="x"}`:              ResultReject,
		`{foo!~"a|b"}`:            ResultReject,
		`{app="x", foo!="y"}`:     ResultPass,
		`{app=~"x.+", foo!="y"}`:  ResultPass,
		`{app=~"[\\s\\S]*"}`:      ResultReject, // accepts "", so it does not narrow
		`{app=~"[\\s\\S]+"}`:      ResultReject, // matches a probe value
		`{app=~"(.+)"}`:           ResultReject,
		`{app=~"\\w{1,}"}`:        ResultReject,
		`{app=~"prod-.+"}`:        ResultPass,
		`{app=~"[^q\\x00].*"}`:    ResultPass, // known limitation: misses both probes
		`{app=~".*probe.*"}`:      ResultPass, // probes hold no readable word
		`{app=~".*lokxy.*"}`:      ResultPass,
	} {
		require.Equal(t, want, e.Evaluate(qr(q)).Result, q)
	}
}

func TestTypesDecideEligibilityNotOverlap(t *testing.T) {
	rules := `
  - name: re-only
    action: block
    enforcement: enforce
    reason: x
    when: [{name: service, values: [payments], types: ["=~"]}]
`
	e := engine(t, "", rules)
	for q, want := range map[string]Result{
		`{service=~"pay.*"}`:                      ResultReject,
		`{service=~"pay.*", service!="checkout"}`: ResultReject,
		`{service=~"pay.*", service!="payments"}`: ResultPass,
		`{service!="checkout"}`:                   ResultPass,
		`{service="payments"}`:                    ResultPass,
	} {
		require.Equal(t, want, e.Evaluate(qr(q)).Result, q)
	}
}

func TestRequireOnOptionalQueryEndpoint(t *testing.T) {
	rules := `
  - name: ns
    action: require_matcher
    enforcement: enforce
    reason: add namespace
    endpoints: ["/loki/api/v1/labels"]
    require: [{name: namespace}]
`
	e := engine(t, "", rules)
	r := httptest.NewRequest(http.MethodGet, "/loki/api/v1/labels", nil)
	qs, err := ExtractQueries(r, EndpointLabels)
	require.NoError(t, err)
	require.Equal(t, ResultReject, e.Evaluate(Request{Pattern: EndpointLabels, Queries: qs}).Result)
	require.Equal(t, ResultReject, e.Evaluate(Request{Pattern: EndpointLabels, Queries: []string{`{app="x"}`}}).Result)
	require.Equal(t, ResultPass, e.Evaluate(Request{Pattern: EndpointLabels, Queries: []string{`{namespace="p"}`}}).Result)
}

func TestWarningAndMessageShareText(t *testing.T) {
	v := Violation{Rule: "r", Enforcement: EnforcementEnforce, Reason: "why", Missing: []string{"a", "b"}, DocsURL: "https://d.example"}
	require.Equal(t, "why (missing: a, b). See https://d.example", v.text())
	require.Equal(t, "lokxy policy r (warn): "+v.text(), v.warning())
	require.Equal(t, "query rejected by lokxy policy:\n- r: "+v.text(), Decision{Violations: []Violation{v}}.Message())
}

func TestCompileIsolatedFromCaller(t *testing.T) {
	c := parseCfg(t, `
log_headers: [X-A]
rules:
  - name: r
    action: block
    enforcement: enforce
    reason: x
    endpoints: ["/loki/api/v1/query_range"]
    when: [{name: service, values: [payments], types: ["="]}]
`)
	e, err := Compile(c)
	require.NoError(t, err)
	c.LogHeaders[0] = "X-Z"
	c.Rules[0].Endpoints[0] = EndpointLabels
	c.Rules[0].When[0].Values[0] = "other"
	c.Rules[0].When[0].Types[0] = "!="

	require.Equal(t, ResultReject, e.Evaluate(qr(`{service="payments"}`)).Result)
	require.Equal(t, ResultPass, e.Evaluate(Request{Pattern: EndpointLabels, Queries: []string{`{service="payments"}`}}).Result)
}

func TestQueryParsedOnlyWhenNeeded(t *testing.T) {
	hdr := `
  - {name: hdr, action: block, enforcement: enforce, reason: nope, when: [{source: header, name: X-Bad}]}
`
	bad := qr(`{a=`)

	// a header-only rule never reads the query, so it is not parsed
	d := engine(t, "", hdr).Evaluate(bad)
	require.Equal(t, ResultPass, d.Result)
	require.NoError(t, d.ParseErr)

	// on_parse_error: block always parses
	d = engine(t, "on_parse_error: block", hdr).Evaluate(bad)
	require.Equal(t, ResultReject, d.Result)
	require.Error(t, d.ParseErr)

	// a query rule on another endpoint does not make this one parse
	other := `
  - {name: lab, action: block, enforcement: enforce, reason: r, endpoints: ["/loki/api/v1/labels"], when: [{empty_selector: true}]}
`
	e := engine(t, "", other)
	require.NoError(t, e.Evaluate(bad).ParseErr)
	require.Error(t, e.Evaluate(Request{Pattern: EndpointLabels, Queries: []string{`{a=`}}).ParseErr)

	// require_matcher and query conditions parse
	d = engine(t, "", reqNS).Evaluate(bad)
	require.Equal(t, ResultParseError, d.Result)
}

func TestDefaultBlockForcesParsing(t *testing.T) {
	bad := qr(`{a=`)
	// no rule reads the query, but default_action: block only applies to queries that parse
	d := engine(t, "default_action: block", "").Evaluate(bad)
	require.Equal(t, ResultParseError, d.Result)
	require.Error(t, d.ParseErr)

	// same outcome once a query rule covers the endpoint
	d = engine(t, "default_action: block", emptySel).Evaluate(bad)
	require.Equal(t, ResultParseError, d.Result)

	// metadata endpoints are outside the default set: still not parsed
	d = engine(t, "default_action: block", "").Evaluate(Request{Pattern: EndpointLabels, Queries: []string{`{a=`}})
	require.Equal(t, ResultPass, d.Result)
	require.NoError(t, d.ParseErr)
}

func TestRegexConditionMatchesFully(t *testing.T) {
	rules := `
  - {name: lit, action: block, enforcement: enforce, reason: r, when: [{name: b, regex: '\Qa.b\E'}]}
`
	e := engine(t, "", rules)
	require.Equal(t, ResultReject, e.Evaluate(qr(`{b="a.b"}`)).Result)
	require.Equal(t, ResultPass, e.Evaluate(qr(`{b="axb"}`)).Result, "\\Q quotes the dot")
	require.Equal(t, ResultPass, e.Evaluate(qr(`{b="a.bc"}`)).Result, "anchored")
}

func TestCompileRejectsUnterminatedQuote(t *testing.T) {
	cfg := Config{Rules: []Rule{{Name: "r", Action: ActionBlock, Reason: "x", When: []Condition{{Name: "b", Regex: `\Qfoo`}}}}}
	require.NotPanics(t, func() {
		_, err := Compile(cfg)
		require.ErrorContains(t, err, "invalid regex")
	})
}

func TestEmptyQueryFollowsOnParseError(t *testing.T) {
	for _, tc := range []struct {
		url, pattern string
	}{
		{"/loki/api/v1/series?match[]=", EndpointSeries},
		{"/loki/api/v1/series?match[]=&match[]=%7Ba%3D%22b%22%7D", EndpointSeries},
		{"/loki/api/v1/query_range?query=", EndpointQueryRange},
	} {
		qs, err := ExtractQueries(httptest.NewRequest(http.MethodGet, tc.url, nil), tc.pattern)
		require.NoError(t, err)
		req := Request{Pattern: tc.pattern, Queries: qs}

		d := engine(t, "on_parse_error: block", emptySel).Evaluate(req)
		require.Equal(t, ResultReject, d.Result, tc.url)
		require.Error(t, d.ParseErr, tc.url)

		d = engine(t, "on_parse_error: allow", emptySel).Evaluate(req)
		require.Equal(t, ResultParseError, d.Result, tc.url)
	}

	// an absent query on a required endpoint is not a parse error
	qs, err := ExtractQueries(httptest.NewRequest(http.MethodGet, "/loki/api/v1/query_range", nil), EndpointQueryRange)
	require.NoError(t, err)
	d := engine(t, "on_parse_error: block", emptySel).Evaluate(Request{Pattern: EndpointQueryRange, Queries: qs})
	require.Equal(t, ResultPass, d.Result)
}

func TestValidateRebuildsRegex(t *testing.T) {
	c := parseCfg(t, "rules:\n  - {name: r, action: block, enforcement: enforce, reason: x, when: [{name: b, regex: 'pro.*'}]}\n")
	require.NoError(t, c.Validate())

	// a regex changed after an earlier Validate is recompiled, not served stale
	c.Rules[0].When[0].Regex = "dev"
	e, err := Compile(c)
	require.NoError(t, err)
	require.Equal(t, ResultReject, e.Evaluate(qr(`{b="dev"}`)).Result)
	require.Equal(t, ResultPass, e.Evaluate(qr(`{b="prod"}`)).Result)

	// a changed regex that no longer compiles fails instead of keeping the old one
	c.Rules[0].When[0].Regex = "("
	require.ErrorContains(t, c.Validate(), "invalid regex")
	require.Nil(t, c.Rules[0].When[0].re)

	// clearing the regex clears the cache
	c.Rules[0].When[0].Regex = ""
	require.NoError(t, c.Validate())
	require.Nil(t, c.Rules[0].When[0].re)
}

func TestSeriesMatchDeduplicated(t *testing.T) {
	q := url.QueryEscape(`{a="b"}`)
	r := httptest.NewRequest(http.MethodGet, "/x?match[]="+q+"&match="+q+"&match[]="+q+"&match[]=", nil)
	qs, err := ExtractQueries(r, EndpointSeries)
	require.NoError(t, err)
	require.Equal(t, []string{`{a="b"}`, ""}, qs)
}

func TestDefaultBlockSkipsQueriesWithoutSelectors(t *testing.T) {
	e := engine(t, "default_action: block", "")
	require.Equal(t, ResultPass, e.Evaluate(qr(`vector(1)`)).Result, "reads no logs")
	require.Equal(t, ResultPass, e.Evaluate(qr(`vector(1)+vector(1)`)).Result)
	require.Equal(t, ResultReject, e.Evaluate(qr(`vector(1) or rate({a="b"}[5m])`)).Result)
	require.Equal(t, ResultReject, e.Evaluate(qr(`{a="b"}`)).Result)
	// no query at all is not "reads no logs": the default still applies
	require.Equal(t, ResultReject, e.Evaluate(Request{Pattern: EndpointQueryRange}).Result)
}

func TestTooCostlyQueryAlwaysRejected(t *testing.T) {
	tail := strings.Repeat("a", 40000)
	allowAdmin := `
  - name: admin
    action: allow
    when: [{source: header, name: X-Admin, values: ["1"]}]`
	// on_parse_error: allow (the default) and an allow rule must not let it through
	e := engine(t, "", allowAdmin+emptySel)
	for _, q := range []string{
		`{} | duration > 0s # ` + tail,
		"{" + strings.TrimSuffix(strings.Repeat(`rate="x",`, 2000), ",") + "}",
		"{'\\\n=\"x\"," + strings.TrimSuffix(strings.Repeat(`rate="x",`, 2000), ",") + "}",
		`{} | x > 5mrate # ` + tail,
		"{" + strings.Repeat(`a=~"(error|warn|info|debug|trace){500}",`, 1000) + `b="c"}`,
	} {
		start := time.Now()
		d := e.Evaluate(Request{Pattern: EndpointQueryRange, Queries: []string{q}, Header: http.Header{"X-Admin": {"1"}}})
		require.Equal(t, ResultReject, d.Result)
		require.Contains(t, d.Message(), "too costly to parse")
		require.NoError(t, d.ParseErr)
		require.Less(t, time.Since(start), time.Second)
	}
	// a long ordinary query still parses
	require.Equal(t, ResultPass, e.Evaluate(qr(`sum by (level) (rate({app="x"} |= "`+strings.Repeat("a", 100000)+`" [5m]))`)).Result)
}

func TestLexBudgetIsPerRequest(t *testing.T) {
	e := engine(t, "", emptySel+"    endpoints: [/loki/api/v1/series]\n")
	// each selector costs about (20 KB)^2, under the budget alone but not together
	sel := func(i int) string {
		return fmt.Sprintf(`{app="%d"} | duration > 0s # %s`, i, strings.Repeat("a", 20000))
	}
	require.Equal(t, ResultPass, e.Evaluate(Request{Pattern: EndpointSeries, Queries: []string{sel(0)}}).Result)
	d := e.Evaluate(Request{Pattern: EndpointSeries, Queries: []string{sel(0), sel(1), sel(2)}})
	require.Equal(t, ResultReject, d.Result)
	require.Contains(t, d.Message(), "too costly to parse")
}

func TestLexBudgetCoversSelectorsAfterAParseError(t *testing.T) {
	e := engine(t, "", emptySel+"    endpoints: [/loki/api/v1/series]\n") // on_parse_error: allow
	costly := `{app="x"} | duration > 0s # ` + strings.Repeat("a", 40000)
	d := e.Evaluate(Request{Pattern: EndpointSeries, Queries: []string{`{app=`, costly}})
	require.Equal(t, ResultReject, d.Result)
	require.Contains(t, d.Message(), "too costly to parse")
}

func TestRequireOnNoQueryDoesNotSuppressDefault(t *testing.T) {
	e := engine(t, "default_action: block", `
  - name: ns
    action: require_matcher
    reason: r
    require: [{name: namespace}]`)
	// zero groups means nothing was checked, so the default still applies
	require.Equal(t, ResultReject, e.Evaluate(Request{Pattern: EndpointQueryRange}).Result)
	require.Equal(t, ResultPass, e.Evaluate(qr(`{namespace="a"}`)).Result)
}

func TestUnrouted(t *testing.T) {
	d := engine(t, "unrouted_paths: allow", emptySel).Evaluate(Request{Pattern: "/", Path: "/prometheus/api/v1/query"})
	require.Equal(t, ResultUnrouted, d.Result)

	e := engine(t, "unrouted_paths: block", emptySel)
	d = e.Evaluate(Request{Pattern: "/", Path: "/prometheus/api/v1/query"})
	require.Equal(t, ResultReject, d.Result)
	require.Contains(t, d.Message(), "/prometheus/api/v1/query")
	d = e.Evaluate(Request{Pattern: "/"})
	require.Equal(t, ResultReject, d.Result)
}

func TestRequireSuppressesDefaultOnlyWhenContained(t *testing.T) {
	cases := map[string]struct {
		when  string
		query string
		want  Result
	}{
		"values, exact":         {`{name: service, values: [payments]}`, `{service="payments", namespace="p"}`, ResultPass},
		"values, listed regex":  {`{name: service, values: [payments, billing]}`, `{service=~"payments|billing", namespace="p"}`, ResultPass},
		"values, catch-all":     {`{name: service, values: [payments]}`, `{service=~".+", namespace="prod"}`, ResultReject},
		"values, extra literal": {`{name: service, values: [payments]}`, `{service=~"payments|billing", namespace="p"}`, ResultReject},
		"regex, literal":        {`{name: service, regex: "pay.*"}`, `{service="payments", namespace="p"}`, ResultPass},
		"regex, open regex":     {`{name: service, regex: "pay.*"}`, `{service=~"pay.*", namespace="p"}`, ResultReject},
		"presence, literal":     {`{name: service}`, `{service="a", namespace="p"}`, ResultPass},
		"presence, catch-all":   {`{name: service}`, `{service=~".+", namespace="p"}`, ResultReject},
		"presence, empty value": {`{name: service}`, `{service="", namespace="p"}`, ResultReject},
		"absent":                {`{name: team, absent: true}`, `{namespace="p"}`, ResultPass},
	}
	for name, tc := range cases {
		e := engine(t, "default_action: block", `
  - name: ns
    action: require_matcher
    reason: r
    when: [`+tc.when+`]
    require: [{name: namespace}]`)
		d := e.Evaluate(qr(tc.query))
		require.Equal(t, tc.want, d.Result, name)
		require.Empty(t, d.Warnings, name) // the requirement itself held; only the default may reject
	}
}

func TestTenantListRegex(t *testing.T) {
	// the RFC's pattern for X-Scope-OrgID lists (multi-tenant queries)
	e := engine(t, "", `
  - name: prod
    action: block
    enforcement: enforce
    reason: r
    when: [{source: header, name: X-Scope-OrgID, regex: '(.*\|)?prod(\|.*)?'}]`)
	for v, want := range map[string]Result{"prod": ResultReject, "prod|dev": ResultReject, "dev|prod": ResultReject, "a|prod|b": ResultReject, "dev": ResultPass, "production": ResultPass} {
		require.Equal(t, want, e.Evaluate(Request{Pattern: EndpointQueryRange, Queries: []string{`{a="b"}`}, Header: http.Header{"X-Scope-Orgid": {v}}}).Result, v)
	}
}

func TestDefaultAction(t *testing.T) {
	e := engine(t, "default_action: block\ndefault_reason: nothing matched", reqNS)
	d := e.Evaluate(qr(`{app="x"}`))
	require.Equal(t, ResultReject, d.Result)
	require.Equal(t, "query rejected by lokxy policy:\n- nothing matched", d.Message())

	// a matching rule (even one that passes) suppresses the default
	require.Equal(t, ResultPass, e.Evaluate(qr(`{service="payments", namespace="p"}`)).Result)

	// metadata endpoints are outside the default set and are never default-blocked
	for _, p := range []string{EndpointLabels, EndpointIndexVolume, EndpointDetectedFields, EndpointPatterns} {
		require.Equal(t, ResultPass, e.Evaluate(Request{Pattern: p, Queries: []string{`{app="x"}`}}).Result, p)
	}

	// satisfied on one selector only: the other is still default-blocked
	d = e.Evaluate(qr(`rate({service="payments", namespace="p"}[5m]) / rate({app="x"}[5m])`))
	require.Equal(t, ResultReject, d.Result)

	// a warn violation does not suppress the default
	d = engine(t, "default_action: block", "\n  - {name: soft, action: block, reason: r}\n").Evaluate(qr(`{a="b"}`))
	require.Equal(t, ResultReject, d.Result)
	require.Len(t, d.Violations, 2)

	// default reason fallback
	d = engine(t, "default_action: block", "").Evaluate(qr(`{a="b"}`))
	require.Contains(t, d.Message(), DefaultReason)
}

func TestMessagesContainRuleAndDocs(t *testing.T) {
	e := engine(t, "", reqNS+emptySel)
	d := e.Evaluate(qr(`{service="payments"}`, `{}`))
	require.Equal(t, ResultReject, d.Result)
	msg := d.Message()
	for _, s := range []string{"require-ns", "https://docs.example/ns", "no-empty", "https://docs.example/empty", "(missing: namespace)", "too broad"} {
		require.Contains(t, msg, s)
	}
	require.Len(t, d.FiredRules, 2)
	require.Equal(t, OutcomeViolation, d.FiredRules[0].Outcome)
}

func TestFiredRuleAllowedOutcome(t *testing.T) {
	d := engine(t, "", reqNS).Evaluate(qr(`{service="payments", namespace="p"}`))
	require.Equal(t, []FiredRule{{Name: "require-ns", Action: ActionRequireMatcher, Enforcement: EnforcementEnforce, Outcome: OutcomeAllowed}}, d.FiredRules)
}

func TestWriteError(t *testing.T) {
	d := engine(t, "", emptySel).Evaluate(qr(`{}`))
	w := httptest.NewRecorder()
	WriteError(w, http.StatusBadRequest, d)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "application/json", w.Header().Get("Content-Type"))
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, "error", body["status"])
	require.Equal(t, d.Message(), body["error"])
}

func TestCompileInvalid(t *testing.T) {
	_, err := Compile(Config{Rules: []Rule{{Name: "a", Action: "nope"}}})
	require.Error(t, err)
}

func TestCompileDoesNotMutateInput(t *testing.T) {
	c := parseCfg(t, "rules:"+reqNS)
	_, err := Compile(c)
	require.NoError(t, err)
	require.Empty(t, c.Rules[0].When[0].Source)
	require.Empty(t, c.Rules[0].Require[0].Types)
	require.Empty(t, c.Rules[0].Endpoints)
}

func TestConcurrentEvaluate(t *testing.T) {
	e := engine(t, "", reqNS+emptySel)
	done := make(chan struct{})
	for range 8 {
		go func() {
			defer func() { done <- struct{}{} }()
			for range 100 {
				e.Evaluate(qr(`{service="payments"}`, `{}`))
			}
		}()
	}
	for range 8 {
		<-done
	}
}
