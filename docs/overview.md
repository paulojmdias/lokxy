---
title: "Lokxy overview: one endpoint for many Loki instances"
description: "What Lokxy does, how it fans Loki queries out to several backends, how it merges logs, metrics and labels, and how it relates to Promxy."
---
# Overview

Lokxy is an open-source proxy that sits in front of several Loki instances and gives you one
queryable endpoint. It speaks the Loki HTTP API, so Grafana and other Loki clients use it like a
single Loki.

- New here: [install Lokxy](install.md), then follow [getting started](getting-started.md).
- Every option: [configuration](configuration.md).
- Backends that may be down: [partial results](partial-results.md).
- On Kubernetes: [the Helm chart](helm.md).

## Why Lokxy

Logs often end up in more than one Loki: one per region, cluster, team or environment. To search
them all you then need one data source per instance, and you repeat the same query in each.

With Lokxy you configure the instances once. A query goes to all of them, and one merged response
comes back. Your Loki instances do not change, and Lokxy stores no logs.

## How a query works

1. A client sends a request to Lokxy, for example `/loki/api/v1/query_range`.
2. Lokxy sends the same path, query string and body to every backend in `server_groups`, at the same
   time. Each backend gets its own [headers](configuration.md#server_groups), such as the tenant
   ID or credentials.
3. Lokxy waits for all the backends. If a required one fails, the query fails. A backend can be made
   optional: see [partial results](partial-results.md).
4. Lokxy merges the responses and returns one in the Loki format.

A query is therefore as slow as its slowest backend. Set a `timeout` on each one.

## How results are merged

| Response | Merge |
|---|---|
| Log streams | The streams of all backends, one after the other |
| Range query metrics (matrix) | Series with the same labels are added up at each timestamp |
| Instant query metrics (vector) | For series with the same labels, one backend's value is kept |
| Labels and label values | Union, sorted, without duplicates |
| Series | The series of all backends, one after the other |
| Index stats, index volume | Added up |
| Detected labels and detected fields | Union, with cardinalities added up |
| Detected field values | Union, sorted, without duplicates |
| Patterns | Counts with the same pattern and timestamp are added up |

Four things to know:

- **Give each backend a label of its own**, such as `cluster` or `region`, when it ingests logs. You
  can then tell where a line comes from.
- **Instant metric queries do not add up across backends.** If two backends return a series with the
  same labels, the response has the value of only one of them. A label that differs per backend, kept
  in the query with `sum by (cluster)`, avoids the overlap.
- **Every query goes to every backend**, unless you
  [list the label values of each one](configuration.md#send-queries-only-where-the-data-is).
- **`limit` applies to each backend.** A log query with `limit=100` over three backends can return up
  to 300 lines. Detected fields and their values are the exception: from Lokxy v0.10.0, the merged list
  is cut to `limit` again.

## Inspired by Promxy

[Promxy](https://github.com/jacksontj/promxy) puts many Prometheus servers behind one endpoint. Lokxy
brings that idea to logs, and borrows the names `server_groups`, `ignore_error` and
`downgrade_error`. It is a separate project with its own code. In Lokxy, a server group is one Loki
URL.
