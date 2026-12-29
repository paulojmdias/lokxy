---
title: "Lokxy Prometheus metrics"
description: "The lokxy_* Prometheus metrics with their labels: requests, latency and failures per Loki backend, partial results and configuration reloads."
---
# Metrics

Lokxy serves Prometheus metrics at `/metrics` on its own port: `:9091` by default, set with
`--metrics-addr`. The [Helm chart](helm.md) uses `3101`.

```yaml
scrape_configs:
  - job_name: lokxy
    static_configs:
      - targets: ["lokxy:9091"]
```

## Requests

| Metric | Type | Description |
|---|---|---|
| `lokxy_request_count_total` | counter | Requests sent to backends |
| `lokxy_request_duration_seconds` | histogram | Time until a backend's response headers arrive |
| `lokxy_request_failures_total` | counter | Requests that got no usable response, such as connection errors, timeouts and bodies Lokxy cannot read |
| `lokxy_request_degraded_total` | counter | Failures that did not fail the query |

They count requests to backends, not requests from clients: one query over three backends adds three.
Each one has these labels:

| Label | Value |
|---|---|
| `server_group` | The `name` of the backend |
| `path` | The route, such as `/loki/api/v1/label/{name}/values`. `/` is any path without a [route of its own](api.md#other-paths). |
| `method` | The HTTP method |

On the patterns, index volume, detected labels and detected fields endpoints, a response that arrives
but cannot be used also raises `lokxy_request_failures_total`, with an extra `error_type` label:
`nil_response`, `read_body_failed` or `json_unmarshal_failed`. Other failures, such as connection
errors, do not have this label.

`lokxy_request_failures_total` does not count error responses. A backend that answers with a `500` does
not raise it. For a required backend, look at the `Backend returned error response` line in the Lokxy
log.

### lokxy_request_degraded_total

This one counts every failure of an [optional backend](partial-results.md), error responses included.
Its extra `outcome` label is `ignored` for `ignore_error` and `downgraded` for `downgrade_error`.

## Connections

> **Requires Lokxy v0.10.0 or newer.**

| Metric | Type | Description |
|---|---|---|
| `lokxy_connection_retries_total` | counter | Failed connections to a backend that Lokxy tried again. Timeouts are not retried. |

Its only label is `server_group`. It rises even when the retry works and the query succeeds, so it shows
a backend whose pods come and go.

## Configuration reload

> **Requires Lokxy v0.10.0 or newer.**

| Metric | Type | Description |
|---|---|---|
| `lokxy_config_last_reload_successful` | gauge | `1` if the last [reload](reloading.md) worked, `0` if it failed |
| `lokxy_config_last_reload_success_timestamp_seconds` | gauge | Unix time of the last successful load |

## Useful queries

Slowest backends, 95th percentile:

```text
histogram_quantile(0.95, sum by (server_group, le) (rate(lokxy_request_duration_seconds_bucket[5m])))
```

Backends that Lokxy cannot reach:

```text
sum by (server_group) (rate(lokxy_request_failures_total[5m])) > 0
```

Queries with missing data:

```text
sum by (server_group, outcome) (rate(lokxy_request_degraded_total[5m])) > 0
```

The endpoint also has the usual `go_*` and `process_*` metrics.
