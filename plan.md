# Lokxy feature plan

## Context

Plan for all 10 options, with a draft issue for each one that needs it. Two problems drive the order: some merged metric results are wrong, and every query reaches every backend.

## Overview

| # | Feature | Order | Size | RFC | Issue |
|---|---|---|---|---|---|
| 1 | Query-aware merging | 1 | L | yes | new, draft below |
| 2 | Global `limit` | 1 | M | with 1 | new, draft below |
| 3 | Label routing | 3 | M | yes | new, draft below |
| 4 | Virtual labels | 8 | L | with 3 | **none: #15 covers it** |
| 5 | Time-range routing | 5 | S | with 3 | new, draft below |
| 6 | Query policies | 4 | M | 0001 | new, draft below (tracking) |
| 7 | Read-only by default | 2 | S | yes, short | new, draft below; includes #55 |
| 8 | HA replicas | 7 | M | yes | new, draft below |
| 9 | Circuit breaking | 6 | M | with 8 | new, draft below |
| 10 | Mixin and ServiceMonitor | any | S | no | new, draft below |

RFCs to write: **0002** (1, 2), **0003** (3, 4, 5), **0004** (8, 9), and a short one for 7.

**Before starting**
- Merge #259, #260, #261, #263, #265 and #266 (#263 and #265 are still drafts), then the e2e suite in #257.
- Search for duplicates before filing. None of the current open issues matches these drafts, except where noted.
- CONTRIBUTING mentions a `needs-rfc` label, but the repo does not have it. Create it, or drop it from the docs.
- The drafts follow `feature_request.yml`. Edit them into your own words and tick the confirmation box yourself.

---

## 1. Query-aware merging

**Plan**
- Pass the query to the merge step. `transformFn` does not receive it today.
- Parse it with Loki's `logql/syntax`, and use one strategy for both vector and matrix.
- Decide from the whole expression, not just its root. `max(max_over_time(...))` merges with max. `max(sum by (app) (...))` does not merge correctly if both backends hold part of the same `app`.
- Add a `warnings[]` entry when the result cannot be merged exactly.

**Files:** `pkg/proxy/proxy.go`, `pkg/proxy/handler/query.go` (reuse `sumMergeSamplePairs`), `docs/overview.md`
**Related:** replaces #241
**Done when:** e2e tests split one dataset over two Lokis and get the same answer as a single Loki, for instant and range queries.

### Issue draft
**Title:** `feat: merge metric queries according to the LogQL expression`

**Problem / use case**
When two backends return a series with the same labels, Lokxy merges it without looking at the query:

- Range queries always add the values, so `max`, `min`, `avg` and `quantile_over_time` are wrong.
- Instant queries keep the value of whichever backend is processed first, so `sum` is wrong and can change between requests.

The same expression can show different numbers in a graph and in a stat panel.

**Proposed solution**
Choose the merge from the parsed query, for instant and range queries alike:

- `sum`, `rate`, `count_over_time`, `bytes_over_time`, `sum_over_time`: add
- `max` and `min`: max and min
- `topk` and `bottomk`: merge, then rank again
- `avg`: query sum and count, then divide
- Anything that cannot be merged exactly, such as quantiles and ratios: keep today's behaviour and return a warning

Series that exist on only one backend are not affected.

**Alternatives considered**
- A per-config merge mode (#241). It cannot be right for every query.
- Adding a distinct label per backend and keeping it in `by (...)`. It works, but every dashboard author has to know.
- Reusing Loki's own shard-mapping engine. Worth evaluating in the RFC.

**Additional context**
Needs an RFC because it changes how results are merged. Related: #241.

---

## 2. Global `limit`

**Plan**
- Merge entries by timestamp in the requested `direction`, then cut to `limit`. Use Loki's default when the client sends none.
- Combine streams with identical labels.
- Do not deduplicate: identical lines at the same timestamp can be genuine. Dedup belongs to item 8.

**Files:** `pkg/proxy/handler/query.go`, `pkg/proxy/proxy.go`, `docs/overview.md`
**Related:** #232 does this but also deduplicates. Either adapt it or replace it.
**Done when:** `limit=100` over three backends returns the right 100 lines, both forward and backward.

### Issue draft
**Title:** `feat: apply limit to the merged log result`

**Problem / use case**
Each backend applies `limit` on its own and Lokxy joins the results. A query with `limit=1000` over three backends can return 3000 lines. A single Loki never returns more than `limit`.

**Proposed solution**
Merge the entries of all backends by timestamp, following `direction`, and return the first `limit` entries. Combine streams that have the same labels.

**Alternatives considered**
Dividing `limit` by the number of backends. This loses lines when the logs are not spread evenly.

**Additional context**
This behaviour is documented today, so clients may see fewer lines after the change. Related: #232.

---

## 3. Label routing

**Plan**
- `labels` on a server group declares labels its logs **already have** in Loki. The query is forwarded unchanged.
- Skip a backend only if *every* selector in the query excludes it.
- If no backend matches, return an empty result in the right shape.
- Apply it to every endpoint that takes a selector, including tail.
- Share the LogQL parsing with item 6. It is in `pkg/policy/logql.go` in #253.

**Files:** `pkg/config/config.go`, `pkg/proxy/proxy.go`, `pkg/proxy/handler/tail.go`, `docs/configuration.md`
**Done when:** `{cluster="eu"}` reaches one backend, and `=~`, `!=` and multi-selector queries route correctly.

### Issue draft
**Title:** `feat: send queries only to backends that match the label selector`

**Problem / use case**
Every query goes to every backend, even if only one can have the data. `{cluster="eu"}` also loads the US Loki, waits for it, and fails if it is down.

**Proposed solution**
Let a server group declare the labels its logs carry:

```yaml
server_groups:
  - name: loki-eu
    url: http://loki-eu:3100
    labels:
      cluster: eu
```

Lokxy skips a backend when the selectors in the query cannot match its labels. The query itself is not changed. A query without a `cluster` matcher still goes everywhere.

**Alternatives considered**
One Grafana data source per Loki, which is what Lokxy is meant to avoid.

**Additional context**
Needs an RFC. A wrong label in the config would hide logs, so the docs must say so clearly. #15 also proposes labels per server group, but to identify results rather than to route.

---

## 4. Virtual labels

**Plan**
- Add a label that Loki does not store to streams, series and label endpoints.
- Remove its matchers before forwarding.
- To settle in RFC 0003:
  - `sum by (cluster)` needs the label filled in after the query
  - removing the only matcher leaves a selector that Loki rejects
  - what happens when the label already exists in the logs
- Use a separate config key from item 3, because one is a claim about stored data and the other changes results.

**Files:** as item 3, plus `query.go`, `series.go` and `labels.go` in `pkg/proxy/handler/`
**Issue:** none. #15 already asks for this; link RFC 0003 to it.

---

## 5. Time-range routing

**Plan**
- Relative (`max_age`, `min_age`) and absolute (`from`, `to`) bounds per server group.
- Skip a backend when the query range does not overlap its bounds. Never change the client's range.
- Include the lookback: `[24h]` and `offset` reach further back than `start`.
- When adjacent backends both hold data around the boundary, metrics are counted twice. Document it.

**Files:** `pkg/config/config.go`, `pkg/proxy/proxy.go`, `docs/configuration.md`
**Done when:** queries inside, outside and across the boundary reach the right backends, including range vectors that cross it.

### Issue draft
**Title:** `feat: limit a backend to a time range`

**Problem / use case**
With a recent Loki and an archive, or during a migration, each backend only has logs for a known period. Lokxy still sends every query to both, so a "last 15 minutes" query waits for the archive.

**Proposed solution**
Optional time bounds per server group:

```yaml
server_groups:
  - name: recent
    url: http://loki-recent:3100
    time_range:
      max_age: 720h
  - name: archive
    url: http://loki-archive:3100
    time_range:
      min_age: 720h
```

Lokxy skips a backend whose bounds do not overlap the query, counting range selectors and `offset`. Absolute dates would cover migrations.

**Alternatives considered**
`ignore_error` on the archive. It hides failures but still waits for the archive.

**Additional context**
Needs an RFC, shared with label routing. Promxy has similar relative and absolute time-range options.

---

## 6. Query policies

**Plan**
- Merge #253, which has the engine but no wiring.
- Then follow RFC 0001 in separate PRs: config and reload, evaluation before fan-out, tail, telemetry, dry-run flags.
- `inject_matcher` is RFC phase 2 and comes later.

**Files:** as listed under "Implementation" in `docs/rfcs/0001-query-policies.md`
**Done when:** the RFC's "Test cases that must exist" pass.

### Issue draft
**Title:** `feat: enforce query policies in the proxy (RFC 0001)`

**Problem / use case**
One broad query such as `{app=~".+"}` scans every backend at once. Operators who do not control the Loki configuration have no way to warn about or reject it.

**Proposed solution**
Implement phase 1 of RFC 0001 on top of the engine in #253:

- [ ] `query_policies` in the config, with validation and reload
- [ ] Evaluate before the fan-out; reject with 400 or add a warning
- [ ] Reject tail requests before the WebSocket upgrade
- [ ] Metrics, logs and trace attributes
- [ ] `-check-config` and the policy dry-run flags
- [ ] Documentation

`inject_matcher` is phase 2 and not part of this issue.

**Alternatives considered**
Loki's own query blocking, compared in the RFC.

**Additional context**
RFC: `docs/rfcs/0001-query-policies.md`. Its status is still Draft and should be Accepted first.

---

## 7. Read-only by default

**Plan**
- Unmatched paths: forward only `GET` and `HEAD`. Reject other methods, with an opt-out.
- Known query routes keep `POST`, which Grafana can use for queries.
- Return 404 for `/metrics` on the proxy port.
- Define this together with `unrouted_paths` from RFC 0001, so there is one setting and not two.

**Files:** `pkg/proxy/proxy.go` (the `/` route and `forwardFirstResponse`), `pkg/proxy/mux.go`, `docs/api.md`
**Done when:** a push or delete request reaches no backend, and `POST` queries still work.

### Issue draft
**Title:** `feat!: do not forward writes to the backends by default`

**Problem / use case**
Lokxy sends any path it does not know to every backend and returns the first response. This includes writes: a push stores the logs in every Loki, and a log deletion request is sent to all of them. The client sees only one of the responses.

`/metrics` on the proxy port has the same problem: it returns the metrics of one of the Lokis (#55).

**Proposed solution**
- Forward unknown paths only for `GET` and `HEAD`, and reject other methods.
- Return 404 for `/metrics` on the proxy port.
- Add an option to restore today's behaviour.

**Alternatives considered**
Blocking these paths in an ingress. Every operator would have to know about the problem first.

**Additional context**
Breaking change for anyone who writes through Lokxy. The docs already advise against it. Fixes #55.

---

## 8. HA replicas

**Plan**
- `urls` as an alternative to `url`; setting both is an error.
- Try one replica, and use the next on a connection error, timeout or 5xx. Do not retry on 4xx.
- The group's `timeout` covers all attempts together.
- `ignore_error` and `downgrade_error` apply only when every replica has failed.
- Leave merging and deduplicating replicas with gaps as an open question in the RFC.

**Files:** `pkg/config/config.go`, `pkg/proxy/proxy.go`, `pkg/proxy/handler/tail.go`
**Done when:** stopping one replica causes no failed query and no doubled metrics.

### Issue draft
**Title:** `feat: support several replicas in one server group`

**Problem / use case**
A server group is one URL. If two Lokis hold the same logs, adding both as server groups returns every line twice and doubles metrics in range queries. Adding only one leaves no failover.

**Proposed solution**
Accept several URLs that hold the same data:

```yaml
server_groups:
  - name: loki-eu
    urls:
      - http://loki-eu-a:3100
      - http://loki-eu-b:3100
```

Lokxy queries one of them, and tries the next if it cannot be reached, times out or returns a 5xx.

**Alternatives considered**
- A load balancer in front of the replicas. It works, but is one more component to run.
- Querying all replicas and removing duplicates. It fills gaps, but costs more, and identical lines can be genuine.

**Additional context**
Needs an RFC.

---

## 9. Circuit breaking

**Plan**
- Off by default. After N consecutive failures, skip the backend for a cool-down, then let one request test it.
- Count connection errors, timeouts and 5xx. Do not count 4xx or cancelled requests.
- A skipped backend is a failure like any other: a required one fails the query at once, and an optional one follows its `ignore_error` or `downgrade_error`.
- State is per Lokxy replica and starts fresh on reload.
- Declare the state metric in `weaver/`.

**Files:** `pkg/proxy/proxy.go`, `pkg/config/config.go`, `pkg/o11y/metrics/metrics.go`, `weaver/registry/`
**Done when:** with a hung optional backend, only the first queries wait for the timeout, and the backend returns by itself.

### Issue draft
**Title:** `feat: stop querying a backend that keeps failing`

**Problem / use case**
Lokxy waits for every backend. If an optional backend hangs, every query takes its full `timeout`, even with `ignore_error` or `downgrade_error`. With `timeout: 30`, each dashboard panel takes 30 seconds until someone fixes the backend or edits the config.

**Proposed solution**
An optional circuit breaker per server group. After several failures in a row, Lokxy skips the backend for a short time, then tries it again with one request.

- Skipped optional backends still produce the usual warning.
- Skipped required backends fail the query immediately.
- A metric shows which backends are being skipped.

**Alternatives considered**
A short `timeout`. It also cuts off slow queries that would have succeeded.

**Additional context**
Needs an RFC, shared with replicas.

---

## 10. Mixin and ServiceMonitor

**Plan**
- Dashboard: requests, latency, failures and degraded responses per `server_group`, plus reload status.
- Alerts: failing backend, degraded backend, failed config reload.
- An optional ServiceMonitor in the chart, off by default.
- **Metric gap:** `lokxy_request_failures_total` does not count error responses such as a 500 from a backend. An alert on it misses those, so fix this first in its own PR.

**Files:** `mixin/`, `deployment/helm/lokxy/` (template, `values.yaml`, version bump, `make helm-docs`), `docs/metrics.md`
**Done when:** `promtool check rules` passes, the dashboard has data in the `mixin/play` stack, and `ct lint` passes.

### Issue draft
**Title:** `feat: add a Grafana dashboard, alerts and a ServiceMonitor`

**Problem / use case**
Lokxy exposes metrics, but every operator has to build the dashboard, alerts and scrape config. The `mixin/` directory only has the demo stack, and the Helm chart cannot create a ServiceMonitor.

**Proposed solution**
- [ ] A dashboard with requests, latency, failures and partial results per backend
- [ ] Alerts for a failing backend, a degraded backend and a failed config reload
- [ ] An optional ServiceMonitor in the Helm chart, disabled by default
- [ ] Count backend error responses in a metric; today `lokxy_request_failures_total` leaves them out

**Alternatives considered**
Example queries in the docs, which exist today. Everyone still has to build the rest.

**Additional context**
No RFC needed. Can be split into separate PRs.
