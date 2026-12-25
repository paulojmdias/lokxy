package policy

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func benchEngine(b *testing.B, n int) *Engine {
	b.Helper()
	var sb strings.Builder
	sb.WriteString("rules:\n")
	for i := range n {
		fmt.Fprintf(&sb, `  - name: rule-%d
    action: require_matcher
    reason: add namespace
    when: [{name: service, values: [svc-%d]}]
    require: [{name: namespace}]
`, i, i)
	}
	var c Config
	if err := yaml.Unmarshal([]byte(sb.String()), &c); err != nil {
		b.Fatal(err)
	}
	e, err := Compile(c)
	if err != nil {
		b.Fatal(err)
	}
	return e
}

func benchHeaderEngine(b *testing.B, n int) *Engine {
	b.Helper()
	var sb strings.Builder
	sb.WriteString("rules:\n")
	for i := range n {
		fmt.Fprintf(&sb, "  - {name: rule-%d, action: block, reason: r, when: [{source: header, name: X-Forwarded-User, values: [user-%d]}]}\n", i, i)
	}
	var c Config
	if err := yaml.Unmarshal([]byte(sb.String()), &c); err != nil {
		b.Fatal(err)
	}
	e, err := Compile(c)
	if err != nil {
		b.Fatal(err)
	}
	return e
}

// BenchmarkEvaluate measures a typical query_range query against rule sets of
// 10 and 50 rules (one rule matches).
func BenchmarkEvaluate(b *testing.B) {
	req := Request{
		Pattern: EndpointQueryRange,
		Queries: []string{`sum by (level) (rate({service="svc-3", namespace="prod"} |= "error" [5m]))`},
		Header:  http.Header{"X-Forwarded-User": {"alice"}},
	}
	// header-only rules never read the query, so this measures the rule loop alone
	for _, n := range []int{10, 50} {
		b.Run(fmt.Sprintf("header-rules=%d", n), func(b *testing.B) {
			e := benchHeaderEngine(b, n)
			b.ReportAllocs()
			for b.Loop() {
				e.Evaluate(req)
			}
		})
	}
	// no rule covers the endpoint, so the query is not parsed
	b.Run("uncovered-endpoint", func(b *testing.B) {
		e := benchEngine(b, 10)
		r := req
		r.Pattern = EndpointLabels
		b.ReportAllocs()
		for b.Loop() {
			e.Evaluate(r)
		}
	})
	for _, n := range []int{10, 50} {
		b.Run(fmt.Sprintf("rules=%d", n), func(b *testing.B) {
			e := benchEngine(b, n)
			b.ReportAllocs()
			for b.Loop() {
				e.Evaluate(req)
			}
		})
	}
}
