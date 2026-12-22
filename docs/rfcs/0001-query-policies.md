# RFC 0001: Query Policies

| Field       | Value         |
|-------------|---------------|
| Status      | Draft         |
| Author      | paulojmdias   |
| Created     | 2026-04-09    |
| Updated     | 2026-12-21    |

> Earlier drafts called this feature "Query ACL". Lokxy does not authenticate callers, so
> "access control" overstates what it does. The feature is a set of **query policies**:
> structural guardrails on LogQL. The config key is `query_policies`.

## Overview

Lokxy is a fan-out proxy for Loki. It forwards every query to every configured backend
with no filtering, rewriting or access control. Security today depends entirely on the
network layer.

This RFC proposes a **query policy engine**. It intercepts Loki queries, evaluates
operator-defined rules against LogQL stream selectors and request headers, and either
rejects the query or forwards it with a warning, before the fan-out. The goal is to teach
users to write well-scoped, efficient queries, not to block them arbitrarily. Every
rejection and warning tells the user which rule fired and how to fix the query.

### Prior art: Loki's built-in query blocking

Loki supports [blocking unwanted queries][loki-blocking] through per-tenant runtime
overrides. That mechanism runs server-side and needs access to Loki's configuration. It
matches queries by pattern, regex, hash, query type and `X-Query-Tags`.

Lokxy query policies serve a different use case:

- **Proxy-side enforcement.** Operators who do not control Loki's configuration (shared
  clusters, managed services) can still enforce policies at the proxy.
- **Structural rules.** Instead of matching query strings, policies reason about LogQL
  stream selectors: they can require labels, detect empty or catch-all selectors, and
  inject default matchers into the AST.
- **Fan-out protection.** A broad query that is expensive on one Loki is N times as
  expensive through a fan-out proxy. Policies run before the fan-out.
- **Warn mode.** Rules can run in `warn` mode, which forwards the query and shows the user
  a warning in Grafana, so operators can observe impact before enforcing.

The two mechanisms are complementary: Loki's blocking is the last line of defence on the
server, Lokxy's policies are the first line at the proxy. Policies deliberately reuse
Loki's `X-Query-Tags` header as a match source so both can key on the same signals.

## Motivation

Without query-level enforcement, anyone with network access to Lokxy can:

1. Run `{app=~".*"}` and trigger a full index scan across all backends at once.
2. Omit labels such as `namespace` when querying high-volume services, making backends
   scan orders of magnitude more data than intended.
3. Query production logs from automation or scripts with broad selectors.

These are **operational** problems, not attacks. The engine is a guardrail: it explains
what is wrong with a query and how to fix it. Rules default to `warn` so they can be
introduced gradually and switched to `enforce` once their impact is understood.

## Scope

### In scope

- Evaluating LogQL queries at the HTTP layer, before fan-out.
- Rules matching on stream selectors, request headers and `X-Query-Tags`.
- Four rule actions: `allow`, `block`, `require_matcher`, `inject_matcher`.
- `warn` and `enforce` modes, with warnings surfaced in Loki's native `warnings[]` field.
- Per-rule endpoint scoping.
- Observable decisions: metrics, structured logs, trace attributes, response headers.
- Validation on load and reload, and a dry-run mode for testing rules offline.

### Out of scope

- Authentication or identity. Header conditions rely on headers set by a trusted upstream
  (see [Header trust](#header-trust)). Lokxy does not verify identity.
- Per-backend routing or selective fan-out. Every query still goes to every backend.
- Rate limiting or quotas. Policies evaluate query shape, not volume.
- Log content filtering or response redaction.

## Background

### Lokxy request path

```
Client -> HTTPTracesHandler -> NewServeMux (/healthy, /ready, /-/reload, /)
       -> Proxy.Handler() outer func  (span, logging)
       -> inner ServeMux              (per-route handlers, Grafana health check intercept)
       -> Proxy.fanoutRequest         (all server groups)
```

Properties that matter for this design:

- **Configuration is an atomic snapshot.** `Proxy` holds an `atomic.Pointer[proxyState]`
  with the loaded `*config.Config` and the HTTP clients built from it. `Proxy.ApplyConfig`
  swaps it on reload (`/-/reload` with `-enable-lifecycle`, or `-config.watch`). If building
  the new state fails, the previous snapshot stays live.
- **Routes are fixed; config is per request.** `Proxy.Handler()` builds the inner mux once
  and reads `p.state.Load()` per request.
- **POST bodies are buffered** by `fanoutRequest` (`io.ReadAll`) and replayed for each
  backend.
- **Warnings already have a path to the client.** `fanoutRequest` passes a `warnings`
  slice to the response transform; `handler.HandleLokiQueries` merges it into Loki's
  native `warnings[]` field, which Grafana displays above the results. Downgraded
  server-group errors use this today.
- **Unrouted paths are forwarded.** The inner mux's `/` route sends any other request to
  all backends and returns the first response (`forwardFirstResponse`).
- **Tail is a WebSocket.** `handler.HandleTailWebSocket` upgrades the connection and then
  dials every backend with the original query string.

### LogQL syntax package

Lokxy depends on Loki v3.7.x (currently v3.7.9). The `logql/syntax` package provides:

| Need | API |
|---|---|
| Parse any query | `syntax.ParseExprWithoutValidation(q)` |
| Extract selector groups | `syntax.MatcherGroups(expr)` |
| Walk the AST | `expr.Walk(fn)` |
| Append matchers | `(*MatchersExpr).AppendMatchers(...)` |
| Clone before mutation | `syntax.MustClone[syntax.Expr](expr)` |
| Re-serialize | `expr.String()` |
| Match a value | `(*labels.Matcher).Matches(v)` |

Use `ParseExprWithoutValidation`, not `ParseExpr`: the latter rejects broad selectors such
as `{app=~".*"}`, which are exactly what policies need to see.

## Design

### Where evaluation happens

The engine runs in the outer function returned by `Proxy.Handler()`, after the request
span is created and before the inner mux dispatches:

1. Load the snapshot once: `st := p.state.Load()`. Store it in the request context so
   `fanoutRequest` and the tail handler use the **same** snapshot the policy decision was
   made against. Without this, a reload between evaluation and fan-out could apply a
   decision from one config to a request served by another.
2. Classify the request with `mux.Handler(r)`, which returns the matched route pattern
   (for example `/loki/api/v1/query_range` or `/loki/api/v1/label/{name}/values`). The
   pattern `/` means the path is unrouted.
3. Skip evaluation for the Grafana datasource health check
   (`handler.IsGrafanaHealthCheck`). It is answered locally and never reaches a backend.
4. Extract the query parameter(s) for the endpoint from the URL and, for POST, from the
   form body. The body is read into a buffer and restored on `r.Body` so `fanoutRequest`
   can read it again.
5. Evaluate (below). Reject with HTTP 400, or continue with the recorded warnings and
   injections in the request context.

For `/loki/api/v1/tail` this is before `upgrader.Upgrade`, so a rejected tail gets a plain
HTTP 400 with a readable message instead of a WebSocket close.

`pkg/proxy/mux.go` does not change. There is no middleware adapter: the engine lives in
`proxyState`, so it is replaced atomically with the rest of the config on reload.

### Selector groups

A query can contain several independent stream selectors, for example
`rate({app="a"}[5m]) / rate({app="b"}[5m])`. `syntax.MatcherGroups(expr)` returns one
group per selector. **Query conditions and requirements are evaluated per group.** A rule
whose query conditions match any group fires; a `require_matcher` rule must be satisfied
by every group it matched. An `allow` rule with query conditions is the exception: it fires
only when **every** group matches. This prevents bypassing a rule by splitting a query
across selectors.

A query with **zero** selector groups (for example `vector(1)` or `vector(1)+vector(1)`)
reads no logs. Query conditions never match it, including `empty_selector`. Rules that
only have header or query-tag conditions still apply.

For `/series`, every `match[]` and `match` value is parsed separately and its groups are
pooled; all of them must pass. Repeated values are evaluated once, as Loki deduplicates them.

### Evaluation model

Rules are evaluated in a **single pass, top to bottom, in declaration order**:

```
if the request's parse cost is over budget:   # see "Parse errors"
  -> HTTP 400, whatever the rules and on_parse_error say

violations  = []   # (rule, enforcement, message)
injections  = []
accepted    = false
for each rule in declaration order:
  if the request's endpoint is not in rule.endpoints: continue
  if rule.when does not match: continue
  switch rule.action:
    allow           -> if the rule matched only some groups: continue (it did not fire)
                       accepted = true; stop evaluating further rules
    block           -> record violation
                       if enforcement == enforce: stop evaluating further rules
    require_matcher -> for each group the rule matched, check rule.require;
                       record one violation listing every missing label
                       if none is missing, the rule matched every group (at least one)
                       and each group stays within rule.when: accepted = true
    inject_matcher  -> record injection (applied after evaluation)

if not accepted, the query parsed, the endpoint is in the default endpoint set,
default_action == block, and the request is not a query without selectors (vector(1)):
  record violation(default_reason, enforce)

if any violation has enforcement == enforce:
  -> HTTP 400 listing every enforce violation
otherwise:
  -> apply injections in declaration order
  -> forward; every warn violation becomes a warning
```

Properties:

1. **Declaration order is precedence.** The engine does not sort or group rules. An
   `allow` rule only skips the rules **after** it; violations and injections recorded
   before it still apply. Put escape hatches first to bypass everything.
2. **An enforced `block` short-circuits.** Nothing after it can change the outcome.
3. **`warn` never short-circuits.** A rule in `warn` mode records a warning and evaluation
   continues, so a `warn` rule placed first cannot disable the `enforce` rules below it.
4. **Violations accumulate.** The user sees every missing label and every enforced rule in
   one response, not through trial and error.
5. **Decisions use the original query.** Injections are applied after evaluation, so an
   injected matcher can never satisfy a requirement.
6. **Only a full pass suppresses `default_action: block`.** That means an `allow` that
   fired, or a satisfied `require_matcher` that matched every group and keeps each one
   inside its `when` the way an `allow` must (see "Conditions"): with `when` on
   `service: [payments]`, `{service="payments", namespace="p"}` is accepted, while
   `{service=~".+", namespace="p"}` passes the rule but is still default-blocked. Violations, including
   `warn` ones, do not. If two `require_matcher` rules each cover a different selector of
   one query, the default still blocks it. A query with no selector (`vector(1)`) reads no
   logs, so the default does not apply to it. A request with no query at all is still
   default-blocked, even when an unconditional `require_matcher` matches it: zero groups
   means nothing was checked, and Loki would reject the request anyway.

#### Alternative considered: grouped evaluation

Evaluating all `allow` rules first, then `block`, then `require_matcher`, then
`inject_matcher` was rejected. It removes operator control over precedence between action
types, and it makes it hard to see which rule wins. Declaration order is simpler to
reason about and to debug with the dry-run tool.

### Conditions (`when`)

A rule with no `when` fires on every request to its endpoints. All conditions in a `when`
list must match (AND). To express OR, write several rules.

| Field | Meaning |
|---|---|
| `source` | `query` (default), `header` or `query_tag` |
| `name` | Label name (`query`), header name (`header`) or tag key (`query_tag`) |
| `values` | List of literal values; the condition matches if any value matches. `value` is accepted as shorthand for a one-item list |
| `regex` | RE2 pattern, fully anchored, as an alternative to `values` |
| `types` | `query` only: restrict to matcher types (`=`, `!=`, `=~`, `!~`); empty means any |
| `absent` | `query` only: matches when the group has no matcher on `name` |
| `empty_selector` | `query` only: matches when no matcher in the group narrows it (see below) |

**Query conditions.** For each group, `types` decides whether the label is eligible: the
group needs at least one matcher on `name` of an allowed type. Then, for each matcher on
`name`:

- With `values`: the condition matches if some `v` is accepted by **every** matcher in the
  group on `name`, whatever its type (`m.Matches(v)`), so `types` never hides an exclusion. This uses Loki's own matcher semantics, including regex
  anchoring, so `service=~"pay.*"` matches `values: ["payments"]`. Negative matchers follow
  the same logic: `service!="checkout"` matches `values: ["payments"]`, because that query
  does select the payments streams, while `service=~"pay.*", service!="payments"` does not.
  **`allow` rules are stricter:** overlap would let `{service=~".+"}` use an `allow` written
  for `service: payments` and skip every later rule. For `allow`, a group matches only if it
  has a `=` matcher on `name` with a listed value, or a `=~` matcher made only of listed
  literals (`payments|payments-worker`).
  The same containment decides whether a satisfied `require_matcher` suppresses
  `default_action: block`. There it extends to `regex` conditions (a `=` value or `=~`
  literals that match the pattern) and to name-only conditions (a non-empty `=` value or
  `=~` literals).
- With `regex`: the pattern is tested against the matcher's value string (the literal for
  `=`/`!=`, the pattern text for `=~`/`!~`).
- With neither: any matcher on `name` matches.

Matchers are compiled once per rule when the config loads. Per request, only the user's
matchers are built (by the parser).

**Catch-all matchers** are `!=""`, `!~""`, and any `=~` that matches one of two probe values
no real stream carries, chosen to hold no readable word: `"\x00\x7f"` and `"qzx0jvq9wkz"`.
That covers `.*`, `.+`, `(.+)`,
`.{1,}`, `[\s\S]+`, `\S+`, `\w+` and `[a-z0-9-]+`, while `prod-.+` and `.*lokxy.*` still narrow. The same
test applies to `empty_selector` and to requirements.
`empty_selector` matches a group with no matcher that narrows it. Only a positive matcher
(`=`, `=~`) that is not a catch-all and does not accept the empty string narrows. Catch-alls,
matchers accepting `""` (`foo=""`, `foo=~"a*"`) and every negative matcher (`!=`, `!~`) do
not: they read every stream or only exclude from all of them. So `{}`,
`{app=~".+", foo!="x"}` and `{app!="x"}` match, while `{app="x", foo!="y"}` does not. This is a heuristic, not general regex equivalence (see
[Known limitations](#known-limitations)).

**Header conditions** compare against request headers. Names are case-insensitive
(canonicalized). If a header has several values, the condition matches if any of them
matches.

**Query-tag conditions** parse `X-Query-Tags`, which Loki and Grafana use as a
comma-separated list of `key=value` pairs (for example `Source=grafana-lokiexplore-app`).
Keys are case-insensitive. This lets operators target or exempt traffic from Grafana
Logs Drilldown, alerting or scripts using the same tags Loki's own blocking uses.

### Requirements (`require`)

Used by `require_matcher`. Each entry names a label that every matched group must
constrain:

| Field | Default | Meaning |
|---|---|---|
| `name` | required | Label that must be present |
| `types` | `["=", "=~"]` | Matcher types that count. Negative matchers do not narrow a query, so they are excluded by default |
| `allow_catch_all` | `false` | When false, a catch-all matcher (`namespace=~".+"`) does **not** satisfy the requirement |

Without `allow_catch_all: false`, `{service="payments", namespace=~".+"}` would satisfy
"require namespace" while scanning every namespace.

A matcher that accepts the empty string (`namespace=""`, `namespace=~"a*"`) never satisfies a
requirement either: it does not narrow the query, and Loki only filters on it after fetching
chunks. This applies to positive matchers (`=`, `=~`) only; a negative matcher such as
`namespace!="x"` is judged by `types` alone, so it satisfies a requirement that lists `!=`.
(With `allow_catch_all: true`, catch-all matchers still count.)

### Injections (`inject`)

Used by `inject_matcher` (Phase 2):

| Field | Meaning |
|---|---|
| `name`, `value`, `type` | The matcher to add (`=`, `!=`, `=~`, `!~`) |
| `if_absent` | Only add it to groups with no matcher on `name` |

The matcher is added to **every** selector group in the query. The AST is cloned before
mutation and re-serialized only when at least one group actually changed; an unchanged
query is forwarded byte-for-byte. GET requests get a rewritten query string; POST requests
get a re-encoded form body with an updated `Content-Length`. The injected matcher is sent
to every backend alike.

### Enforcement

| Value | Behavior |
|---|---|
| `warn` (default) | Forward the query and surface a warning |
| `enforce` | Reject the query with HTTP 400 |

`warn` is the default so that adding a rule never breaks queries by accident. Operators
opt into rejection per rule. `allow` and `inject_matcher` ignore `enforcement`.

### What the user sees

**Rejections** use Loki's JSON error format, so Grafana shows them inline:

```json
{"status": "error", "error": "query rejected by lokxy policy:\n- require-namespace-for-payments: Queries on the payments service must specify namespace, e.g. {service=\"payments\", namespace=\"prod\"} (missing: namespace). See https://wiki.example.com/logging/query-guidelines"}
```

Each line starts with the rule name, then `reason`, then for `require_matcher` the
missing labels in `require` order, then `docs_url` when set.

**Warnings** are added to the `warnings[]` field of the merged response, using the same
path as downgraded server-group errors, so Grafana shows them above the results:

```json
{"status": "success", "data": {...}, "warnings": ["lokxy policy require-namespace-for-payments (warn): Queries on the payments service must specify namespace (missing: namespace)"]}
```

Only `/query` and `/query_range` responses carry `warnings[]`. For every endpoint,
including those, Lokxy also sets an `X-Lokxy-Policy-Warning` response header (one value
per warning) for clients that do not read `warnings[]`. For tail, the header is set on the
`101 Switching Protocols` response.

When a query was rewritten, `X-Lokxy-Policy-Injected` lists the injected matchers.

### Endpoints

Each rule applies to the endpoints in its `endpoints` list. If the list is omitted, it
defaults to the endpoints that return log content or run arbitrary queries:

| Endpoint (route pattern) | Query parameter | In default set |
|---|---|---|
| `/loki/api/v1/query` | `query` | yes |
| `/loki/api/v1/query_range` | `query` | yes |
| `/loki/api/v1/tail` | `query` | yes |
| `/loki/api/v1/series` | `match[]` or `match` (repeatable) | yes |
| `/loki/api/v1/index/stats` | `query` | yes |
| `/loki/api/v1/index/volume` | `query` | no |
| `/loki/api/v1/index/volume_range` | `query` | no |
| `/loki/api/v1/patterns` | `query` | no |
| `/loki/api/v1/detected_labels` | `query` (optional) | no |
| `/loki/api/v1/detected_fields` | `query` | no |
| `/loki/api/v1/detected_field/{name}/values` | `query` | no |
| `/loki/api/v1/labels` | `query` (optional) | no |
| `/loki/api/v1/label/{name}/values` | `query` (optional) | no |

The endpoints outside the default set return metadata, not log lines. Grafana Logs
Drilldown calls them with broad selectors such as `{service_name=~".+"}` on its landing
page, so enforcing on them by default would break it. Operators can still list them
explicitly. This matters most for `inject_matcher`: if a rule injects
`cluster="eu-prod"` into log queries but not into `index/volume`, Drilldown's volume
counts will not match the logs it then shows. Inject rules should usually list the
metadata endpoints too.

When an endpoint's query parameter is missing (for example `/labels` without `query`),
query conditions do not match. The exceptions are `/series`, `/labels`,
`/label/{name}/values` and `/detected_labels`: Loki reads a call with no `match` or `query` as every stream, so
Lokxy evaluates it as `{}` and `empty_selector` or a requirement fires. Header and query-tag
conditions still apply either way.

Absent and explicitly empty differ, as in Loki. On the optional endpoints above, an empty
`query` also means every stream. Elsewhere an absent `query` is not evaluated, but an
explicitly empty one (`?query=`, or an empty `match[]` value on `/series`) is kept: Loki
parses it and fails, so Lokxy treats it as a parse error and `on_parse_error` applies.

If `query` is repeated, only the first value is evaluated, with POST body values ahead of
URL values. That is the one Loki runs. `/series` evaluates every value.

`endpoints` only accepts the route patterns above; unknown values fail validation.

**Unrouted paths.** Requests that match no route (inner mux pattern `/`) are forwarded
to all backends by `forwardFirstResponse`. They may include query endpoints Lokxy does not
model, such as `/prometheus/api/v1/*` or future Loki APIs. The top-level
`unrouted_paths` setting controls them:

- `allow` (default): forward without evaluation, as today. This is a known bypass and is
  logged at debug level and counted in metrics.
- `block`: reject with HTTP 404 and a message naming the path. Use this when policies
  must not be bypassed.

### Parse errors

A query that Lokxy cannot parse is handled by `on_parse_error`. Lokxy parses a query only
when it is needed: an applicable rule has a query condition or is a `require_matcher`,
`on_parse_error` is `block`, or `default_action` is `block` on a default endpoint (it only
applies to queries that parse, so a malformed query gets the same outcome whether or not a
rule reads that endpoint). A request whose endpoint no rule reads is forwarded without
parsing, because parsing dominates the cost of an evaluation.

- `allow` (default): forward, log a warning, count it in metrics. Lokxy's vendored parser
  can be older than the backends' Loki, and a guardrail must not break valid queries that
  use new syntax. The query is not evaluated: query conditions never match and
  `default_action` is not applied. Rules with only `header` or `query_tag` conditions
  still run, so an enforced header `block` still rejects a query that fails to parse.
- `block`: reject with HTTP 400 and the parser's error. This is an implicit last rule: the
  rules above still run, so an `allow` placed first (an escape hatch) bypasses it, and an
  enforced `block` that fires earlier ends evaluation before it.

Queries over Loki's 128 KB parser limit fail to parse in Lokxy and would also be rejected
by Loki, so they need no special handling.

Within that limit, parsing can still be expensive in two ways:

- **Loki's lexer is quadratic** in one case: an identifier spelled like a function (`rate`,
  `count`, `bytes`, `ip`, ...) that is not followed by `(`, `by` or `without` makes it read
  to the end of the query. Each one costs about the square of the bytes after it, so a
  selector with 2,000 labels named `rate` (18 KB) takes about 90 seconds to parse, and a
  single `| duration > 10s` before a 120 KB regex alternation takes about 4 seconds. After
  a number, Loki takes the duration or bytes units and lexes the rest as an identifier, so
  `rate` written straight after `5m` costs the same as a bare `rate`.
- **Regexes are compiled while parsing**, and counted repetitions expand: 1,000 matchers
  `=~"(error|warn|info|debug|trace){500}"` (40 KB) take 390 ms and allocate 3.2 GB; 500
  of them peak at about 460 MB of heap and keep 280 MB while the query is held.

Before parsing, Lokxy estimates the cost in one linear pass. It follows Loki's scanner on
strings, char literals and comments, and errs high where they differ. It charges a fixed
cost per selector, a cost per byte, the lexer's quadratic term, and the expanded size of
every string that may be compiled as a regex, with weights measured against Loki's
parser. A string after `=` (`=`, `!=`, `|=`, `==`) is a literal and is not charged as a
regex. Regexes are weighted for memory, not only CPU: the regex term alone caps a request
at about one million expanded units, about 60 MB of heap. The budget (about
300 ms of parsing) is per request: every selector of a `/series` call is checked against the shared
budget before any of them is parsed, so a malformed first selector cannot hide a costly
one. A request over budget is always rejected, before any rule runs. It is not treated as a parse error:
with `on_parse_error: allow`, that would forward it past every query rule, and every
backend would pay the same cost. In practice, one uncalled function name fits with up to
about 30 KB of query after it, about 60 matchers like the one above fit, and a 100 KB
query with neither uses well under a tenth of the budget. Moving such filters to the end
of the query (`|~ "long regex" | duration > 10s`) makes them cheap.

### Header trust

Any client can set any header. A rule such as "`allow` if `X-Forwarded-User` is
`sre-bot`" is only safe when Lokxy is reachable **only** through a proxy that strips that
header from incoming requests and sets it from an authenticated identity (for example
oauth2-proxy or an ingress with external auth). Without that, header-based `allow` rules
are trivially bypassed. `X-Query-Tags` is set by clients and must never be used as an
`allow` condition for anything security-relevant; use it to target or exempt traffic for
convenience only.

`X-Scope-OrgID` is a natural tenant key, under the same trust caveat. Header values are
compared exactly, and with multi-tenant queries enabled Loki reads `X-Scope-OrgID: prod|dev`
as both tenants, so `values: [prod]` does not match it. To target a tenant wherever it
appears, use `regex: '(.*\|)?prod(\|.*)?'`. To forbid multi-tenant queries, block
`regex: '.*\|.*'`.

## Configuration

Policies live in the existing `config.yaml` under `query_policies`:

```yaml
query_policies:
  enabled: true
  default_action: allow      # allow | block: applies when no rule accepted the query, only on the
                             # default endpoint set (metadata endpoints are never default-blocked)
  default_reason: ""         # message when default_action is block;
                             # defaults to "Query rejected by default policy"
  on_parse_error: allow      # allow | block
  unrouted_paths: allow      # allow | block
  log_headers:               # header values added to decision logs
    - X-Forwarded-User
    - X-Scope-OrgID

  rules:
    # Escape hatches first: they skip every rule below.
    # Only safe if an auth proxy sets this header (see "Header trust").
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

    # New rules start in warn mode (the default) and are promoted later.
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

    # Exempt Logs Drilldown traffic from a rule by query tag.
    - name: allow-drilldown-metadata
      action: allow
      endpoints: ["/loki/api/v1/patterns", "/loki/api/v1/detected_fields"]
      when:
        - source: query_tag
          name: Source
          values: ["grafana-lokiexplore-app"]

    # Phase 2. Listed endpoints include metadata so Drilldown volumes stay consistent.
    - name: inject-default-cluster
      action: inject_matcher
      endpoints:
        - /loki/api/v1/query
        - /loki/api/v1/query_range
        - /loki/api/v1/series
        - /loki/api/v1/index/stats
        - /loki/api/v1/index/volume
        - /loki/api/v1/index/volume_range
      inject:
        name: cluster
        value: eu-prod
        type: "="
        if_absent: true
```

### Schema

```
QueryPolicies
  enabled          bool
  default_action   enum      -- allow (default) | block
  default_reason   string
  on_parse_error   enum      -- allow (default) | block
  unrouted_paths   enum      -- allow (default) | block
  log_headers      []string
  rules            []Rule

Rule
  name          string          -- required, unique; used in messages, logs, metrics
  action        enum            -- allow | block | require_matcher | inject_matcher
  enforcement   enum            -- warn (default) | enforce
  reason        string          -- user-facing message; required for block and require_matcher
  docs_url      string          -- optional link appended to messages
  endpoints     []string        -- route patterns; default: query, query_range, tail, series, index/stats
  when          []Condition
    source          enum        -- query (default) | header | query_tag
    name            string
    values          []string    -- `value: x` accepted as shorthand
    regex           string      -- mutually exclusive with values
    types           []string    -- query only
    absent          bool        -- query only
    empty_selector  bool        -- query only; excludes name/values/regex/absent
  require       []Requirement   -- require_matcher only, at least one
    name            string
    types           []string    -- default ["=", "=~"]
    allow_catch_all bool        -- default false
  inject        Injection       -- inject_matcher only
    name            string
    value           string
    type            string      -- =, !=, =~, !~
    if_absent       bool
```

### Validation

Validation runs inside `config.Validate()`, so it applies to startup, `/-/reload` and
`-config.watch` alike. An invalid policy fails the load or reload and the previous
snapshot stays active. Checks:

- Unknown keys anywhere in `query_policies` are rejected, even under a non-strict YAML
  loader, so a misspelled `when` cannot turn an `allow` rule into allow-everything.
- Rule names are present and unique. Condition and requirement names are not blank and have
  no surrounding whitespace, since such a name can never equal a real label, header or tag
  and the rule would silently never match.
- `action`, `enforcement`, `source`, `types`, `default_action`, `on_parse_error` and
  `unrouted_paths` have valid values.
- `regex` values and injected `=~`/`!~` values compile, both alone and fully anchored
  (`^(?:...)$`). Alone rejects a stray `)` that anchoring would balance (`foo)|(bar`);
  anchored rejects a `\Q` without a closing `\E`, which would swallow the anchor.
- `values` and `regex` are not both set; `empty_selector` is not combined with other
  query fields; `types`, `absent` and `empty_selector` are only used with `source: query`.
- Query conditions of `allow` rules use `values`, `absent` or `empty_selector`; `regex` or a
  bare `name` would also match broader selectors and skip every later rule. `absent` in an
  `allow` rule needs another query condition with `values`, since `absent` alone also fires
  on `{}` and `{app=~".+"}`. A `values` condition in an `allow` rule whose `types` lists
  only `!=`/`!~` is rejected: negative matchers never stay within `values`, so the rule could
  never fire. `values` in an `allow` rule cannot include `""`: `team=""` selects streams
  without `team`, so `{team="", app=~".+"}` would skip every later rule.
- Header conditions on `Host` or `Transfer-Encoding` are rejected: Go's HTTP server moves
  them out of the request headers, so the condition could never match.
- Names and values that no request can carry are rejected, since the rule would silently
  never match:
  - a query or requirement label name that Loki's parser does not accept in a selector
    (`{name=""}`): anything but a letter or `_` followed by letters, digits or `_`, and
    reserved words such as `json`, `by`, `on` or `pattern`, in any case;
  - a header name outside the HTTP token grammar;
  - a `query_tag` name containing `,` or `=`, or a value containing `,` (the
    `X-Query-Tags` separators);
  - header or tag values with surrounding whitespace (trimmed on the way in).
- A key is either omitted, and gets its documented default, or says something. Every key
  rejects null, every list rejects an empty list and null entries (which YAML would drop),
  and `regex`, `source`, `enforcement`, `default_action`, `on_parse_error` and
  `unrouted_paths` reject an empty string. Otherwise `when: []` or `when: [null]` would
  silently make an `allow` rule unconditional, `values: []` would turn a header condition
  into a presence check, `endpoints: []` would fall back to the default set, `absent: ~`
  would become `false`, and `enforcement: ""` would become `warn`. `rules` and
  `log_headers` may be null or empty. Marshalling omits empty fields, so a loaded config
  round-trips.
- `require` is set only, and always, on `require_matcher`; `inject` likewise for
  `inject_matcher`.
- `endpoints` only contains known route patterns.
- While Phase 2 is not implemented, `inject_matcher` rules are **rejected** with an
  explicit error rather than silently ignored.

## Implementation

### Package layout

```
pkg/policy/
  config.go     -- structs, yaml tags, validation
  engine.go     -- compiled rule set, single-pass evaluation, Decision type
  logql.go      -- parsing, parameter extraction (GET + POST), matcher groups,
                   catch-all detection, injection and re-serialization
  *_test.go
```

Changes to existing code:

| File | Change |
|---|---|
| `pkg/config/config.go` | Add `QueryPolicies policy.Config` to `Config`; call its validation from `Validate()` |
| `pkg/proxy/proxy.go` | Compile the engine in `buildState()` and store it in `proxyState`; evaluate in the `Handler()` outer func; put the snapshot and decision in the request context; pass decision warnings into `fanoutRequest`'s `warnings` slice; set response headers |
| `pkg/proxy/handler/tail.go` | Use the snapshot from the context; pass warning headers to `upgrader.Upgrade` |
| `weaver/registry/metrics.yaml`, `attributes.yaml` | Register the new metrics and attributes |
| `pkg/o11y/metrics/metrics.go` | Create the instruments |
| `cmd/main.go` | `-check-config` and policy test flags |

### Observability

**Metrics** (declared in the Weaver registry like the existing `lokxy_request_*` metrics):

- `lokxy_query_policy_decisions_total{rule, action, enforcement, outcome}`: one increment
  per rule that fired. `outcome` is `violation`, `allowed` or `injected`. The `rule` label
  is bounded by operator configuration (tens of rules, not thousands).
- `lokxy_query_policy_evaluations_total{path, result}`: one increment per evaluated
  request. `path` is the route pattern (as in `lokxy_request_count_total`); `result` is
  `pass`, `warn`, `reject`, `parse_error`, `skipped` (health check) or `unrouted`.

**Logs.** One structured line per request that has at least one violation, injection or
parse error, at `warn` for rejections and `info` otherwise. It includes the rule names,
outcome, route pattern and the headers listed in `log_headers`. The query text is
included **only at debug level**: line filters can contain tokens, emails or other
sensitive strings.

```json
{"level":"warn","msg":"query rejected by policy","rules":"require-namespace-for-payments","path":"/loki/api/v1/query_range","result":"reject","X-Forwarded-User":"alice"}
```

**Traces.** The `lokxy_proxy_handler` span gets `lokxy.policy.result` and
`lokxy.policy.rules`, plus a span event per fired rule.

### Testing rules: `-check-config` and dry run

- `lokxy -config config.yaml -check-config` loads and validates the config (including
  policies) and exits non-zero on error. Use it in CI before a ConfigMap is rolled out.
- `lokxy -config config.yaml -policy.test-query '{service="payments"}'
  [-policy.test-path /loki/api/v1/query_range] [-policy.test-header 'X-Forwarded-User=alice']`
  evaluates one query offline and prints a trace: each rule, whether it matched, why, and
  the final decision, warnings and rewritten query. It reuses the engine directly, with
  no backends involved.

### Phased delivery

#### Phase 1: `allow`, `block`, `require_matcher`

> **Status:** the engine in `pkg/policy` is implemented, but nothing calls it yet. The config and proxy
> wiring, metrics, logs, traces and CLI flags are still to come, so `query_policies` has no effect.

Everything needed to roll out guardrails safely:

- Config structs, validation (rejecting `inject_matcher`), reload integration through
  `proxyState`.
- Conditions on `query`, `header` and `query_tag`; `values`, `regex`, `types`, `absent`,
  `empty_selector`; per-group evaluation.
- `allow`, `block` and `require_matcher`, including catch-all rejection in requirements.
- `warn` and `enforce`; warnings in `warnings[]` and `X-Lokxy-Policy-Warning`.
- Endpoint scoping, `unrouted_paths`, `on_parse_error`, health-check skip, tail rejection
  before upgrade.
- Metrics, logs, trace attributes; `-check-config` and the dry-run flags.
- Unit tests for the engine and integration tests through `NewServeMux`.

`allow` is in Phase 1 because escape hatches are what make a staged rollout safe.

#### Phase 2: `inject_matcher`

- Recording and applying injections after evaluation, per selector group.
- Rewriting GET query strings and POST form bodies; re-serializing only on change.
- `X-Lokxy-Policy-Injected` header.
- Tests proving an injection never satisfies a requirement.

#### Future work

- Conditions on time range and `limit` (for example: warn on `query_range` over 24h
  without `namespace`). Range is the main cost driver in a fan-out and a natural next
  guardrail.
- Per-server-group injection (for example a different `cluster` per backend).

### Test cases that must exist

- Grafana health check (`vector(1)+vector(1)`) passes with `empty_selector` enforced.
- `{service="payments", namespace=~".+"}` violates "require namespace".
- A `warn` `block` rule placed before an `enforce` rule does not stop enforcement.
- An `allow` rule placed after a violated `require_matcher` does not clear the violation.
- `rate({service="payments"}[5m]) / rate({app="x"}[5m])` is checked per group.
- `/series` with several `match[]` values: one broad value fails the request.
- POST `query_range` with a form body is evaluated and still forwarded intact.
- A rejected tail returns HTTP 400 without upgrading.
- A config reload with an invalid rule keeps the previous rules active.
- Warn-mode violations appear in `warnings[]` of the merged response.

## Known limitations

- **Byte-literal round trip.** Loki's `syntax` package does not round-trip byte literals
  such as `2.5KiB` through `String()`. Only queries that an injection actually changes are
  re-serialized, which limits exposure to metric queries that contain byte literals and
  get a matcher injected.
- **Catch-all detection is a heuristic**, for both `empty_selector` and requirements. A
  regex that misses both probe values but still matches nearly everything, such as
  `=~"[^q\\x00].*"`, is not detected. Operators can add `block` rules with `regex`
  conditions for such patterns.
- **Parser version skew.** Lokxy's vendored parser can lag the backends. With
  `on_parse_error: allow`, queries using newer syntax are forwarded unevaluated.
- **The parse-cost guard mirrors Loki's parser.** It copies Loki's table of function names;
  a function added in a newer Loki is not counted until the table is updated. Its weights
  were measured on one laptop with Loki v3.7.9, so the budget is about 300 ms there, not
  everywhere. It runs only
  when Lokxy parses the query, that is when a rule or setting needs it; otherwise a costly
  query is forwarded and each backend Loki parses it at full cost. A long query with an
  uncalled function name early on (see "Parse errors") is rejected even if it is
  legitimate.
- **Unrouted paths bypass policies** unless `unrouted_paths: block`.
- **Header conditions are only as trustworthy as the proxy in front of Lokxy.**
- **Warnings in the response body** are limited to `/query` and `/query_range`; other
  endpoints only get the response header.

## References

- [Loki: Block unwanted queries][loki-blocking]: Loki's built-in per-tenant blocking,
  the server-side complement to proxy-side policies
- [Loki LogQL documentation](https://grafana.com/docs/loki/latest/query/)
- [Loki HTTP API](https://grafana.com/docs/loki/latest/reference/loki-http-api/)
- [Grafana Logs Drilldown](https://grafana.com/docs/grafana/latest/explore/simplified-exploration/logs/)
- [paulojmdias/lokxy#21](https://github.com/paulojmdias/lokxy/issues/21): configuration
  reload, now implemented (`-config.watch`, `/-/reload`)

[loki-blocking]: https://grafana.com/docs/loki/latest/operations/blocking-queries/
