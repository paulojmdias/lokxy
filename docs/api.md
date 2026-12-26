---
title: "Loki API endpoints supported by Lokxy"
description: "The Loki HTTP API endpoints that Lokxy merges across backends, its health endpoints, live tail, and how to add it to Grafana as a Loki data source."
---
# API

Lokxy serves the Loki HTTP API on its proxy port, `:3100` by default. Point any Loki client at it.

## Loki endpoints

Lokxy sends these to every backend and [merges the responses](overview.md#how-results-are-merged):

| Endpoint | Path |
|---|---|
| Instant query | `/loki/api/v1/query` |
| Range query | `/loki/api/v1/query_range` |
| Labels | `/loki/api/v1/labels` |
| Label values | `/loki/api/v1/label/{name}/values` |
| Series | `/loki/api/v1/series` |
| Index stats | `/loki/api/v1/index/stats` |
| Index volume | `/loki/api/v1/index/volume` |
| Index volume range | `/loki/api/v1/index/volume_range` |
| Patterns | `/loki/api/v1/patterns` |
| Detected labels | `/loki/api/v1/detected_labels` |
| Detected fields | `/loki/api/v1/detected_fields` |
| Detected field values | `/loki/api/v1/detected_field/{name}/values` |
| Live tail (WebSocket) | `/loki/api/v1/tail` |

```sh
curl -G http://localhost:3100/loki/api/v1/query_range \
  --data-urlencode 'query={job="myapp"} |= "error"' \
  --data-urlencode 'limit=100'
```

### Other paths

Lokxy sends any other path to every backend too, but returns only the first response. That includes
writes: a push to `/loki/api/v1/push` would reach all the backends. Lokxy is made for queries, so send
your logs straight to each Loki.

## Live tail

> **Requires Lokxy v0.10.0 or newer.** In v0.9.0 the WebSocket upgrade fails with a `500`.

`/loki/api/v1/tail` opens a WebSocket to every backend and forwards their messages on one connection.
A backend that cannot be reached is skipped. Lokxy sends each backend only the
[headers you configured](configuration.md#headers-and-tenants), not the ones of the client.

Browsers can only open a live tail from a page on the same host as Lokxy. Other pages get a `403`,
which stops websites from reading your logs through a visitor's browser. Grafana and LogCLI are not
affected, because they send no `Origin` header.

If your own page is on another host, or your reverse proxy changes the `Host` header, the proxy can
remove the `Origin` header. It then has to check the origin itself, because Lokxy no longer can.

## Health endpoints

| Path | Response |
|---|---|
| `/healthy` | `200` while the process runs |
| `/ready` | `200` once Lokxy serves requests, `503` while it starts or stops |

Both are about Lokxy only: they do not check the backends.

`/-/reload` reloads the configuration: see [reloading](reloading.md#http-endpoint).

## Grafana data source

Add Lokxy to Grafana with the built-in **Loki** data source type:

1. In Grafana, open **Connections**, **Data sources**, and add a **Loki** data source.
2. Set the URL to Lokxy, for example `http://lokxy:3100`.
3. Select **Save & test**.

Or provision it from a file:

```yaml
apiVersion: 1
datasources:
  - name: Lokxy
    type: loki
    access: proxy
    url: http://lokxy:3100
```

Set the tenant and credentials of each Loki in Lokxy, not in Grafana, because they can differ per
backend.

Lokxy answers the query behind **Save & test** itself. A green result means that Grafana reaches Lokxy,
not that Lokxy reaches your backends. Run a query in **Explore** to check those.
