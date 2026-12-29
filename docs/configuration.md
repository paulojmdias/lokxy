---
title: "Lokxy configuration reference"
description: "Every Lokxy option: server_groups, headers and tenants, timeouts, TLS, HTTP transport tuning, logging, and the command-line flags with their defaults."
---
# Configuration

Lokxy reads one YAML file, `config.yaml` in the working directory by default. Use `--config` for
another path.

```yaml
# yaml-language-server: $schema=https://lokxy.io/assets/config.schema.json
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

The file is read as is: environment variables in it are not expanded.

From v0.10.0, an unknown key is an error that names the key and its line. Lokxy does not start, and a
[reload](reloading.md) keeps the previous configuration. Before that, unknown keys are ignored, so
check for leftover or misspelled ones when you upgrade.

## Editor support

The first line of the example points to the
[JSON Schema](https://lokxy.io/assets/config.schema.json) of the file. Editors that use the YAML
language server, such as VS Code with the YAML extension, then complete the options and mark
mistakes as you type. The schema cannot check that names are unique.

## server_groups

A list with one entry per Loki instance. At least one is required.

| Option | Type | Default | Description |
|---|---|---|---|
| `name` | string | required | Name of the backend in logs, metrics and errors. Must be unique. |
| `url` | string | required | Base URL of the Loki instance, without `/loki/api/v1` |
| `timeout` | integer | none | Limit in seconds for a whole request to this backend. Without it, there is no limit, and Lokxy logs a warning. |
| `headers` | map | none | Headers set on every request to this backend |
| `ignore_error` | boolean | `false` | Leave this backend out of the result when it fails |
| `downgrade_error` | boolean | `false` | Same, and report the failure as a warning |
| `match_labels` | map | none | Label values this backend has. See [send queries only where the data is](#send-queries-only-where-the-data-is). |
| `http_client_config` | map | see below | [Connection settings](#http_client_config) |

From v0.10.0, two groups with the same name are an error. Before that, they share one HTTP client, so
one of them gets the other's timeout and TLS settings.

`ignore_error` and `downgrade_error` cannot both be set on one backend. See
[partial results](partial-results.md).

### Send queries only where the data is

By default, every query goes to every backend. If a label such as `cluster` tells your backends apart,
list the values it has in each one:

```yaml
server_groups:
  - name: loki-eu
    url: http://loki-eu:3100
    match_labels:
      cluster: [eu-west, eu-north]
  - name: loki-us
    url: http://loki-us:3100
    match_labels:
      cluster: [us-east]
```

`{cluster="eu-west"}` now goes only to `loki-eu`, so it also works while `loki-us` is slow or down.
`{app="web"}` can match logs in both, so it still goes to both.

> **List every value.** Lokxy does not check them against Loki. If a value is missing here, a query for
> it can skip this backend, and its logs are missing without a warning. To see the values, use the
> `labels cluster` command of LogCLI against that Loki, over a long enough time range.

- Values are exact, not regular expressions. For a backend that can have any value, leave the label out.
- The logs must already have the label. `match_labels` does not add it.
- The same value can be in several backends. List it in each one, and queries for it go to all of them.
- If some logs do not have the label, add an empty value: `cluster: [eu-west, ""]`.
- With several labels, a query must be able to match all of them.
- Skipped backends add nothing to the result. This matters for queries that return a value when there
  are no logs, such as `absent_over_time` or `... or vector(1)`. With the example above,
  `absent_over_time({cluster="eu-west"}[5m])` returns a value only when `loki-eu` has no such logs.
  Without `match_labels`, it always returns one, because `loki-us` never has them.
- Lokxy asks every backend when it cannot tell: for a backend without `match_labels`, a query without a
  stream selector, one with a comment (`#`) or a repetition such as `x{3}` in its selector, one over
  16 KB, and one that matches no backend.

This applies to every endpoint that takes a selector, including live tail.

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
| `dial_timeout` | duration | `200ms` | Limit for each attempt to open a connection. Lokxy retries a failed connection once after a short pause, but not after a timeout. Raise it for a distant backend. |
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
