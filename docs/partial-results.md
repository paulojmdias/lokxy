---
title: "Partial results when a Loki backend is down"
description: "Keep Loki queries working when one backend fails: how ignore_error and downgrade_error return partial results, and what the client sees."
---
# Partial results

By default every backend is required: if one fails, the whole query fails. You never mistake an
incomplete result for a full one, but one Loki that is down stops all queries.

Two options on a [server group](configuration.md#server_groups) make a backend optional:

| Option | When this backend fails | What the client sees |
|---|---|---|
| neither (default) | The query fails | The error of that backend |
| `ignore_error: true` | The others' results are returned | Nothing about the failure |
| `downgrade_error: true` | The others' results are returned | A warning, on log and metric queries |

```yaml
server_groups:
  - name: primary
    url: http://loki-primary:3100
    timeout: 30
    # Required: a query fails without it.

  - name: secondary
    url: http://loki-secondary:3100
    timeout: 30
    downgrade_error: true # Optional: a failure becomes a warning.

  - name: archive
    url: http://loki-archive:3100
    timeout: 30
    ignore_error: true # Optional: a failure is silent.
```

Setting both options on one backend is a configuration error.

A failure is a connection error, a timeout, any response outside the 2xx range, or a successful
response that is not valid JSON, such as the login page of an auth proxy.

## Which one to use

Prefer `downgrade_error`. People reading a dashboard should know that data is missing. Keep
`ignore_error` for a backend whose absence does not matter to them, such as an archive or a test
cluster.

Set a `timeout` on optional backends too. Lokxy waits for every backend, so one that hangs
delays the query until its timeout.

## Where the warning shows up

For `query` and `query_range`, `downgrade_error` adds to the `warnings` field of the Loki response:

```json
{
  "status": "success",
  "warnings": ["server group \"secondary\" error downgraded to warning: status 500: ..."],
  "data": {}
}
```

The other endpoints (labels, series, index stats and volume, patterns, detected labels and fields)
have no such field, so the client gets partial results without a warning.

On every endpoint, Lokxy logs a downgraded error at `warn` level and an ignored one at `debug`, and
counts both in [`lokxy_request_degraded_total`](metrics.md#lokxy_request_degraded_total). Alert on that
metric to notice a backend that stays down.

## When every backend fails

If all the backends are optional and all of them fail, Lokxy returns an error, not an empty success.
Partial results need at least one backend that answers.

## What an error looks like

When a query fails, Lokxy returns the status code of the failed backend, or `502` if it could not be
reached or its response is not valid JSON. The `Failed-Backend` header names it, and so does the body:

```text
HTTP/1.1 502 Bad Gateway
Failed-Backend: primary

primary: Get "http://loki-primary:3100/loki/api/v1/labels": dial tcp: connection refused
```

## Live tail

[Live tail](api.md#live-tail) does not use these options. A backend that cannot be reached is skipped,
and the others keep streaming.
