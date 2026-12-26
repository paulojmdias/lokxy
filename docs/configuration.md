---
title: "Lokxy configuration reference"
description: "Every Lokxy option: server_groups, headers and tenants, timeouts, TLS, HTTP transport tuning, logging, and the command-line flags with their defaults."
---
# Configuration

Lokxy reads one YAML file, `config.yaml` in the working directory by default. Use `--config` for
another path.

```yaml
server_groups:
  - name: loki-eu
    url: https://loki-eu.example.com
    timeout: 30
    headers:
      Authorization: Bearer my-token
      X-Scope-OrgID: team-a

  - name: loki-us
    url: https://loki-us.example.com
    timeout: 60
    headers:
      X-Scope-OrgID: team-b
    downgrade_error: true
    http_client_config:
      dial_timeout: 1s
      tls_config:
        ca_file: /etc/lokxy/tls/ca.crt

logging:
  level: info
  format: json
```

The file is read as is: environment variables in it are not expanded, and unknown keys are ignored
without an error, so check the spelling of a setting that seems to have no effect.

## server_groups

A list with one entry per Loki instance. At least one is required.

| Option | Type | Default | Description |
|---|---|---|---|
| `name` | string | required | Name of the backend in logs, metrics and errors. Must be unique. |
| `url` | string | required | Base URL of the Loki instance, without `/loki/api/v1` |
| `timeout` | integer | none | Limit in seconds for a whole request to this backend. Without it, there is no limit. |
| `headers` | map | none | Headers set on every request to this backend |
| `ignore_error` | boolean | `false` | Leave this backend out of the result when it fails |
| `downgrade_error` | boolean | `false` | Same, and report the failure as a warning |
| `relative_time_range` | map | none | Period this backend has data for, relative to now. See [skip backends by time](#skip-backends-by-time). |
| `absolute_time_range` | map | none | Same, with fixed dates |
| `http_client_config` | map | see below | [Connection settings](#http_client_config) |

Lokxy does not check that names are unique. Two groups with the same name share one HTTP client, so one
of them would get the other's timeout and TLS settings.

`ignore_error` and `downgrade_error` cannot both be set on one backend. See
[partial results](partial-results.md).

### Skip backends by time

By default, every query goes to every backend. If your backends have logs for different periods, such
as a recent one and an archive, say which period each one has:

```yaml
server_groups:
  - name: loki-recent
    url: http://loki-recent:3100
    relative_time_range:
      start: -744h # keeps 30 days, plus one day of margin
  - name: loki-archive
    url: http://loki-archive:3100
    relative_time_range:
      end: -696h # has what is older than 30 days, with one day of margin
  - name: loki-old-cluster
    url: http://loki-old-cluster:3100
    absolute_time_range:
      end: 2026-06-01T00:00:00Z # stopped receiving logs
```

A query for the last hour now goes only to `loki-recent`, so it also works while the archive is slow or
down. A query that crosses a boundary goes to the backends on both sides.

> **Leave a margin.** Lokxy does not check the range against Loki. If it is too short, queries can skip
> this backend, and its logs are missing without a warning.

- `start` and `end` are both optional. Without one, that side has no limit.
- Relative values are negative or `0`, in Go notation, which has no days: 30 days is `-720h`.
- Absolute values are dates in RFC 3339 format, such as `2026-06-01T00:00:00Z`.
- With both settings on one backend, a query must overlap both.
- A skipped backend is not a failure, so there is no error or warning, even if it is down.
- The `[24h]` and `offset` of a query count: `count_over_time({app="web"}[24h])` reads the last 24 hours,
  even as an instant query.
- Lokxy asks every backend when it cannot tell: for a time or duration it cannot read, a `since`
  parameter, a query with a comment (`#`) or over 16 KB, and a period that no backend has.
- If two backends have the same logs around a boundary, metrics count them twice. Lokxy never changes
  the times of a query, so Promxy's `truncate` is not supported.

This applies to every endpoint that takes a time range, and to live tail.

### Headers and tenants

Lokxy passes the client's headers on to every backend, then applies `headers` on top. A header set
here replaces the client's value. Use it to pick the tenant of each backend with `X-Scope-OrgID`, or
to give Lokxy its own credentials.

[Live tail](api.md#live-tail) sends only the headers configured here, not the client's.

Lokxy does not authenticate its clients. Anyone who can reach it can query with the credentials you
configure, so keep it on a private network or behind an authenticating proxy.

## http_client_config

| Option | Type | Default | Description |
|---|---|---|---|
| `dial_timeout` | duration | `200ms` | Limit for opening a connection. Raise it for a distant backend. |
| `tls_config` | map | none | [TLS settings](#tls_config) |
| `transport` | map | see below | [Transport tuning](#transport) |

Durations use Go notation, such as `500ms`, `30s` or `2m`. `timeout` is the exception: it is a number
of seconds.

### tls_config

| Option | Type | Default | Description |
|---|---|---|---|
| `ca_file` | string | system CAs | CA certificate that verifies the backend |
| `cert_file` | string | none | Client certificate for mutual TLS |
| `key_file` | string | none | Client key for mutual TLS |
| `insecure_skip_verify` | boolean | `false` | Skip the check of the backend's certificate. For tests only. |

Mutual TLS needs both `cert_file` and `key_file`. With only one of them, Lokxy sends no client
certificate. A file that cannot be read stops Lokxy at startup.

```yaml
server_groups:
  - name: loki-mtls
    url: https://loki.example.com
    timeout: 30
    http_client_config:
      tls_config:
        ca_file: /etc/lokxy/tls/ca.crt
        cert_file: /etc/lokxy/tls/tls.crt
        key_file: /etc/lokxy/tls/tls.key
```

### transport

The defaults suit most setups.

| Option | Type | Default | Description |
|---|---|---|---|
| `disable_keep_alives` | boolean | `false` | Open a new connection for every request |
| `max_idle_conns` | integer | `100` | Idle connections kept open in total |
| `max_idle_conns_per_host` | integer | `20` | Idle connections kept open per host |
| `idle_conn_timeout` | duration | `90s` | How long an idle connection stays open |
| `expect_continue_timeout` | duration | `1s` | Wait for a `100 Continue` response |
| `response_header_timeout` | duration | value of `timeout` | Wait for the response headers once the request is sent |
| `force_attempt_http2` | boolean | `true` | Try HTTP/2 |

```yaml
server_groups:
  - name: loki-busy
    url: http://loki.example.com:3100
    timeout: 60
    http_client_config:
      transport:
        max_idle_conns: 200
        max_idle_conns_per_host: 50
        idle_conn_timeout: 120s
        response_header_timeout: 25s
```

## logging

| Option | Values | Default |
|---|---|---|
| `level` | `debug`, `info`, `warn`, `error` | `info` |
| `format` | `json`, `logfmt` | `logfmt` |

Logs go to standard output. `debug` logs request headers, with common credential headers redacted, and
whole response bodies. Your log lines end up in Lokxy's own logs, so use it only while you debug.

## Command-line flags

| Flag | Default | Description |
|---|---|---|
| `--config` | `config.yaml` | Path to the configuration file |
| `--bind-addr` | `:3100` | Address of the proxy |
| `--metrics-addr` | `:9091` | Address of the [metrics](metrics.md) server |
| `--enable-lifecycle` | `false` | Turn on the `/-/reload` endpoint |
| `--config.watch` | `false` | Reload when the configuration file changes |

`--enable-lifecycle` and `--config.watch` require Lokxy v0.10.0 or newer. See
[reloading](reloading.md).

Tracing is set up with [environment variables](tracing.md).
