package policy

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

const rfcYAML = `
enabled: true
default_action: allow
default_reason: ""
on_parse_error: allow
unrouted_paths: allow
log_headers: [X-Forwarded-User, X-Scope-OrgID]
rules:
  - name: allow-sre-bot
    action: allow
    when:
      - source: header
        name: X-Forwarded-User
        values: ["sre-bot"]
  - name: block-empty-selector
    action: block
    enforcement: enforce
    reason: Queries must select at least one specific stream, e.g. {namespace="prod", app="api"}
    when:
      - empty_selector: true
  - name: require-namespace-for-payments
    action: require_matcher
    reason: >
      Queries on the payments service must specify namespace,
      e.g. {service="payments", namespace="prod"}
    docs_url: https://wiki.example.com/logging/query-guidelines
    when:
      - name: service
        values: ["payments", "payments-worker"]
    require:
      - name: namespace
  - name: allow-drilldown-metadata
    action: allow
    endpoints: ["/loki/api/v1/patterns", "/loki/api/v1/detected_fields"]
    when:
      - source: query_tag
        name: Source
        values: ["grafana-lokiexplore-app"]
`

const rfcInject = `
  - name: inject-default-cluster
    action: inject_matcher
    endpoints:
      - /loki/api/v1/query
    inject:
      name: cluster
      value: eu-prod
      type: "="
      if_absent: true
`

func parseCfg(t *testing.T, s string) Config {
	t.Helper()
	var c Config
	require.NoError(t, yaml.Unmarshal([]byte(s), &c))
	return c
}

func TestRFCExample(t *testing.T) {
	c := parseCfg(t, rfcYAML)
	require.NoError(t, c.Validate())
	require.Len(t, c.Rules, 4)
	require.Equal(t, []string{"sre-bot"}, c.Rules[0].When[0].Values)
	require.Equal(t, defaultEndpoints, c.Rules[0].Endpoints)
	require.Equal(t, DefaultRequireTypes, c.Rules[2].Require[0].Types)
	require.Equal(t, EnforcementWarn, c.Rules[2].Enforcement)
	require.Equal(t, SourceQuery, c.Rules[1].When[0].Source)
	require.Equal(t, DefaultReason, c.DefaultReason)
	require.NotContains(t, c.Rules[2].Reason, "\n", "folded reason: > must not keep a trailing newline")
	require.Equal(t, `Queries on the payments service must specify namespace, e.g. {service="payments", namespace="prod"}`, c.Rules[2].Reason)

	_, err := Compile(parseCfg(t, rfcYAML))
	require.NoError(t, err)
}

func TestRFCExampleWithInjectFails(t *testing.T) {
	c := parseCfg(t, rfcYAML+rfcInject)
	err := c.Validate()
	require.ErrorContains(t, err, `rule[4] "inject-default-cluster"`)
	require.ErrorContains(t, err, "inject_matcher")
	_, err = Compile(parseCfg(t, rfcYAML+rfcInject))
	require.Error(t, err)
}

func TestDefaults(t *testing.T) {
	c := Config{}
	require.NoError(t, c.Validate())
	require.Equal(t, ModeAllow, c.DefaultAction)
	require.Equal(t, ModeAllow, c.OnParseError)
	require.Equal(t, ModeAllow, c.UnroutedPaths)
	require.Equal(t, DefaultReason, c.DefaultReason)
}

func TestValueShorthand(t *testing.T) {
	var c Condition
	require.NoError(t, yaml.Unmarshal([]byte("name: service\nvalue: payments\n"), &c))
	require.Equal(t, []string{"payments"}, c.Values)
	require.Equal(t, "service", c.Name)

	require.Error(t, yaml.Unmarshal([]byte("name: s\nvalue: a\nvalues: [b]\n"), &c))
	require.Error(t, yaml.Unmarshal([]byte("name: [1]\n"), &c))
}

func TestValidateErrors(t *testing.T) {
	rule := func(extra string) string {
		return "rules:\n  - name: r1\n    action: block\n    reason: why\n" + extra
	}
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"bad default_action", "default_action: nope", "default_action"},
		{"bad on_parse_error", "on_parse_error: nope", "on_parse_error"},
		{"bad unrouted_paths", "unrouted_paths: nope", "unrouted_paths"},
		{"missing name", "rules:\n  - action: allow\n", "name is required"},
		{"duplicate name", "rules:\n  - {name: a, action: allow}\n  - {name: a, action: allow}\n", `rule[1] "a": duplicate`},
		{"bad action", "rules:\n  - {name: a, action: nope}\n", "invalid action"},
		{"inject rejected", "rules:\n  - {name: a, action: inject_matcher}\n", "not supported"},
		{"bad enforcement", rule("    enforcement: nope\n"), "invalid enforcement"},
		{"block no reason", "rules:\n  - {name: a, action: block}\n", "reason is required"},
		{"require no reason", "rules:\n  - {name: a, action: require_matcher, require: [{name: x}]}\n", "reason is required"},
		{"unknown endpoint", rule("    endpoints: [/nope]\n"), "unknown endpoint"},
		{"bad source", rule("    when: [{source: nope, name: x}]\n"), "invalid source"},
		{"values and regex", rule("    when: [{name: x, values: [a], regex: b}]\n"), "mutually exclusive"},
		{"bad regex", rule("    when: [{name: x, regex: '('}]\n"), "invalid regex"},
		{"regex balanced only by anchoring", rule("    when: [{name: x, regex: 'foo)|(bar'}]\n"), "invalid regex"},
		{"regex with unterminated \\Q", rule("    when: [{name: x, regex: '\\Qfoo'}]\n"), "invalid regex"},
		{"types on header", rule("    when: [{source: header, name: x, types: ['=']}]\n"), "only valid with source query"},
		{"absent on tag", rule("    when: [{source: query_tag, name: x, absent: true}]\n"), "only valid with source query"},
		{"empty_selector on header", rule("    when: [{source: header, empty_selector: true}]\n"), "only valid with source query"},
		{"bad condition type", rule("    when: [{name: x, types: ['<']}]\n"), "invalid matcher type"},
		{"empty_selector with name", rule("    when: [{name: x, empty_selector: true}]\n"), "empty_selector cannot"},
		{"empty_selector with absent", rule("    when: [{absent: true, empty_selector: true}]\n"), "empty_selector cannot"},
		{"condition no name", rule("    when: [{values: [a]}]\n"), "name is required"},
		{"condition blank name", rule("    when: [{name: '  ', values: [a]}]\n"), "name is required"},
		{"condition padded name", rule("    when: [{name: ' service', values: [a]}]\n"), "surrounding whitespace"},
		{"header padded name", rule("    when: [{source: header, name: 'X-User ', values: [a]}]\n"), "surrounding whitespace"},
		{"tag blank name", rule("    when: [{source: query_tag, name: ' '}]\n"), "name is required"},
		{"label name with a space", rule("    when: [{name: 'service name', values: [a]}]\n"), "can never appear in a LogQL selector"},
		{"label name starting with a digit", rule("    when: [{name: 1app, absent: true}]\n"), "can never appear in a LogQL selector"},
		{"label name with a dash", rule("    when: [{name: my-app}]\n"), "can never appear in a LogQL selector"},
		{"label name is a reserved word", rule("    when: [{name: json, absent: true}]\n"), "label name \"json\" can never appear"},
		{"label name is a reserved word in any case", rule("    when: [{name: By, values: [a]}]\n"), "label name \"By\" can never appear"},
		{"requirement label is a reserved word", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [{name: pattern}]}\n", "require[0]: label name \"pattern\""},
		{"header name with a space", rule("    when: [{source: header, name: 'X-Forwarded User'}]\n"), "not a valid HTTP header name"},
		{"header name with non-ASCII", rule("    when: [{source: header, name: 'X-Größe'}]\n"), "not a valid HTTP header name"},
		{"tag name with =", rule("    when: [{source: query_tag, name: 'a=b'}]\n"), "cannot contain"},
		{"tag value with comma", rule("    when: [{source: query_tag, name: src, values: ['a,b']}]\n"), "cannot contain"},
		{"header value padded", rule("    when: [{source: header, name: X-User, values: [' alice']}]\n"), "surrounding whitespace"},
		{"tag value padded", rule("    when: [{source: query_tag, name: src, values: ['x ']}]\n"), "surrounding whitespace"},
		{"requirement label name invalid", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [{name: k8s-ns}]}\n", "require[0]: label name \"k8s-ns\""},
		{"requirement blank name", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [{name: ' '}]}\n", "require[0]: name is required"},
		{"requirement padded name", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [{name: 'namespace '}]}\n", "require[0]: name \"namespace \" has surrounding whitespace"},
		{"absent with values", rule("    when: [{name: x, absent: true, values: [a]}]\n"), "absent cannot"},
		{"allow with regex", "rules:\n  - {name: a, action: allow, when: [{name: x, regex: pay}]}\n", "allow rule's query condition"},
		{"allow with negative types only", "rules:\n  - {name: a, action: allow, when: [{name: x, values: [a], types: ['!=', '!~']}]}\n", "needs = or =~ in types"},
		{"header Host", rule("    when: [{source: header, name: host, values: [a]}]\n"), "not visible to header conditions"},
		{"header Transfer-Encoding", rule("    when: [{source: header, name: Transfer-Encoding}]\n"), "not visible to header conditions"},
		{"allow with bare name", "rules:\n  - {name: a, action: allow, when: [{name: x}]}\n", "allow rule's query condition"},
		{"require empty", "rules:\n  - {name: a, action: require_matcher, reason: r}\n", "at least one"},
		{"require no name", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [{types: ['=']}]}\n", "require[0]: name is required"},
		{"require bad type", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [{name: x, types: ['<']}]}\n", "invalid matcher type"},
		{"require on block", rule("    require: [{name: x}]\n"), "require is only valid"},
		{"inject on block", rule("    inject: {name: x, value: y, type: '='}\n"), "inject is only valid"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := parseCfg(t, tc.yaml)
			err := c.Validate()
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestUnknownKeysRejected(t *testing.T) {
	tests := []struct {
		name, yaml, key string
	}{
		{"top level", "enabld: true\n", "enabld"},
		{"rule", "rules:\n  - {name: a, action: allow, wen: []}\n", "wen"},
		{"condition", "rules:\n  - {name: a, action: allow, when: [{name: x, valuess: [a]}]}\n", "valuess"},
		{"require", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [{name: x, allow_catchall: true}]}\n", "allow_catchall"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var c Config
			err := yaml.Unmarshal([]byte(tc.yaml), &c)
			require.ErrorContains(t, err, "unknown key")
			require.ErrorContains(t, err, tc.key)
		})
	}

	// scalar where a mapping is expected still errors
	var c Config
	require.Error(t, yaml.Unmarshal([]byte("rules: [1]\n"), &c))
}

func TestEmptyMatchKeysRejected(t *testing.T) {
	for name, cond := range map[string]string{
		"empty values":  "{source: header, name: X-U, values: []}",
		"null values":   "{source: header, name: X-U, values: }",
		"null value":    "{source: query_tag, name: src, value: }",
		"empty regex":   "{source: header, name: X-U, regex: ''}",
		"null regex":    "{source: header, name: X-U, regex: }",
		"empty in rule": "{name: x, values: []}",
	} {
		t.Run(name, func(t *testing.T) {
			var c Config
			err := yaml.Unmarshal([]byte("rules:\n  - {name: a, action: allow, when: ["+cond+"]}\n"), &c)
			require.ErrorContains(t, err, "present but empty")
		})
	}

	// YAML drops null entries from []string, so [null] must not become a presence check
	for _, vals := range []string{"[null]", "[a, null]"} {
		var c Config
		err := yaml.Unmarshal([]byte("rules:\n  - {name: a, action: allow, when: [{source: header, name: X-U, values: "+vals+"}]}\n"), &c)
		require.ErrorContains(t, err, "values has a null entry", vals)
	}

	// omitted stays a presence check, an explicit empty string value stays a literal
	var c Config
	require.NoError(t, yaml.Unmarshal([]byte("rules:\n  - {name: a, action: block, reason: r, when: [{source: header, name: X-U}]}\n"), &c))
	require.NoError(t, c.Validate())
	require.NoError(t, yaml.Unmarshal([]byte("rules:\n  - {name: b, action: allow, when: [{source: header, name: X-U, value: ''}]}\n"), &c))
	require.Equal(t, []string{""}, c.Rules[0].When[0].Values)
}

func TestEmptyWhenRejected(t *testing.T) {
	for name, rule := range map[string]string{
		"allow null":  "{name: a, action: allow, when: }",
		"allow empty": "{name: a, action: allow, when: []}",
		"block empty": "{name: a, action: block, reason: r, when: []}",
	} {
		t.Run(name, func(t *testing.T) {
			var c Config
			err := yaml.Unmarshal([]byte("rules:\n  - "+rule+"\n"), &c)
			require.ErrorContains(t, err, "when is present but empty")
		})
	}

	// YAML drops null entries, so a null condition must not become a match-all either
	for _, when := range []string{"[null]", "[null, {source: header, name: X, values: [y]}]"} {
		var c Config
		err := yaml.Unmarshal([]byte("rules:\n  - {name: a, action: allow, when: "+when+"}\n"), &c)
		require.ErrorContains(t, err, "when has a null entry", when)
	}

	// omitting when is still an intentional unconditional rule
	c := parseCfg(t, "rules:\n  - {name: a, action: allow}\n")
	require.NoError(t, c.Validate())
}

func TestPresentButEmptyListsRejected(t *testing.T) {
	tests := []struct {
		name, yaml, want string
	}{
		{"endpoints empty", "rules:\n  - {name: a, action: allow, endpoints: []}\n", "endpoints is present but empty"},
		{"endpoints null entry", "rules:\n  - {name: a, action: allow, endpoints: [null]}\n", "endpoints has a null entry"},
		{"require null", "rules:\n  - {name: a, action: require_matcher, reason: r, require: }\n", "require is present but empty"},
		{"require null entry", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [null, {name: x}]}\n", "require has a null entry"},
		{"condition types empty", "rules:\n  - {name: a, action: block, reason: r, when: [{name: x, types: []}]}\n", "types is present but empty"},
		{"requirement types null entry", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [{name: x, types: [null]}]}\n", "types has a null entry"},
		{"rules null entry", "rules: [null]\n", "rules has a null entry"},
		{"log_headers null entry", "log_headers: [X-A, null]\n", "log_headers has a null entry"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var c Config
			require.ErrorContains(t, yaml.Unmarshal([]byte(tc.yaml), &c), tc.want)
		})
	}

	// an empty or null rules or log_headers list is a valid "nothing yet"
	var c Config
	require.NoError(t, yaml.Unmarshal([]byte("rules: []\nlog_headers: []\n"), &c))
	require.NoError(t, yaml.Unmarshal([]byte("rules:\nlog_headers:\n"), &c))
}

func TestNullAndEmptyScalarsRejected(t *testing.T) {
	tests := []struct {
		name, yaml, want string
	}{
		{"null absent", "rules:\n  - {name: a, action: block, reason: r, when: [{name: team, absent: }]}\n", "absent is present but empty"},
		{"null empty_selector", "rules:\n  - {name: a, action: block, reason: r, when: [{empty_selector: ~}]}\n", "empty_selector is present but empty"},
		{"null enforcement", "rules:\n  - {name: a, action: block, reason: r, enforcement: }\n", "enforcement is present but empty"},
		{"empty enforcement", "rules:\n  - {name: a, action: block, reason: r, enforcement: ''}\n", "enforcement is present but empty"},
		{"empty source", "rules:\n  - {name: a, action: block, reason: r, when: [{source: '', name: x}]}\n", "source is present but empty"},
		{"null inject", "rules:\n  - {name: a, action: allow, inject: }\n", "inject is present but empty"},
		{"null allow_catch_all", "rules:\n  - {name: a, action: require_matcher, reason: r, require: [{name: x, allow_catch_all: }]}\n", "allow_catch_all is present but empty"},
		{"null default_action", "default_action:\n", "default_action is present but empty"},
		{"empty on_parse_error", "on_parse_error: ''\n", "on_parse_error is present but empty"},
		{"null unrouted_paths", "unrouted_paths: ~\n", "unrouted_paths is present but empty"},
		{"null enabled", "enabled:\n", "enabled is present but empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var c Config
			require.ErrorContains(t, yaml.Unmarshal([]byte(tc.yaml), &c), tc.want)
		})
	}

	// an explicit empty default_reason, docs_url or value is a real value, as in the RFC example
	var c Config
	require.NoError(t, yaml.Unmarshal([]byte("default_reason: ''\nrules:\n  - {name: a, action: block, reason: r, docs_url: '', when: [{source: header, name: X, value: ''}]}\n"), &c))
}

func TestAllowValuesRejectEmptyString(t *testing.T) {
	c := parseCfg(t, "rules:\n  - {name: a, action: allow, when: [{name: team, values: ['', core]}]}\n")
	require.ErrorContains(t, c.Validate(), `values cannot include ""`)

	// block and require rules may match the empty value
	c = parseCfg(t, "rules:\n  - {name: a, action: block, reason: r, when: [{name: team, values: ['']}]}\n")
	require.NoError(t, c.Validate())
}

func TestYAMLRoundTrip(t *testing.T) {
	for name, src := range map[string]string{
		"rfc example":         rfcYAML,
		"unconditional allow": "rules:\n  - {name: a, action: allow}\n",
		"empty":               "enabled: true\n",
	} {
		t.Run(name, func(t *testing.T) {
			orig := parseCfg(t, src)
			out, err := yaml.Marshal(orig)
			require.NoError(t, err)
			again := parseCfg(t, string(out))
			require.Equal(t, orig, again, string(out))

			// after defaults are applied the output still loads and validates
			require.NoError(t, orig.Validate())
			out, err = yaml.Marshal(orig)
			require.NoError(t, err)
			again = parseCfg(t, string(out))
			require.NoError(t, again.Validate(), string(out))
		})
	}
}

func TestAllowAbsentNeedsCompanion(t *testing.T) {
	c := parseCfg(t, "rules:\n  - {name: a, action: allow, when: [{name: team, absent: true}]}\n")
	require.ErrorContains(t, c.Validate(), "absent needs another query condition with values")

	c = parseCfg(t, "rules:\n  - {name: a, action: allow, when: [{name: team, absent: true}, {source: header, name: X, values: [y]}]}\n")
	require.ErrorContains(t, c.Validate(), "absent needs", "a header condition is not a query narrowing")

	c = parseCfg(t, "rules:\n  - {name: a, action: allow, when: [{name: team, absent: true}, {name: service, values: [payments]}]}\n")
	require.NoError(t, c.Validate())

	// an allow values condition with a positive type stays valid
	c = parseCfg(t, "rules:\n  - {name: a, action: allow, when: [{name: x, values: [a], types: ['=', '!=']}]}\n")
	require.NoError(t, c.Validate())

	// block and require rules may use absent alone
	c = parseCfg(t, "rules:\n  - {name: a, action: block, reason: r, when: [{name: team, absent: true}]}\n")
	require.NoError(t, c.Validate())
}

func TestValidNamesAccepted(t *testing.T) {
	c := parseCfg(t, `rules:
  - name: a
    action: block
    reason: r
    when:
      - {name: _private, values: ["x"]}
      - {name: größe, absent: true}
      - {name: app2, values: ["  padded label values are fine "]}
      - {name: duration, values: ["function names are labels"]}
      - {source: header, name: "X-Forwarded-User", values: ["alice"]}
      - {source: header, name: "x!#$%&'*+-.^_|~0", values: [""]}
      - {source: query_tag, name: Source, values: ["grafana-lokiexplore-app"]}
`)
	require.NoError(t, c.Validate())
}

func TestValidErrorNamesRule(t *testing.T) {
	c := parseCfg(t, "rules:\n  - {name: ok, action: allow}\n  - {name: bad, action: nope}\n")
	require.ErrorContains(t, c.Validate(), `rule[1] "bad"`)
}
