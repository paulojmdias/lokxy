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
| Patterns | Counts with the same pattern and timestamp are added up |

Three things to know:

- **Give each backend a label of its own**, such as `cluster` or `region`, when it ingests logs. You
  can then tell where a line comes from.
- **Instant metric queries do not add up across backends.** If two backends return a series with the
  same labels, the response has the value of only one of them. A label that differs per backend, kept
  in the query with `sum by (cluster)`, avoids the overlap. The
  feature gate [`query.awareMerge`](#metric-queries-with-queryawaremerge) changes this.
- **`limit` applies to each backend.** A log query with `limit=100` over three backends can return up
  to 300 lines.

### Metric queries with query.awareMerge

> **Only with the [feature gate](configuration.md#feature-gates) `query.awareMerge`, which is off by
> default.** Without it, Lokxy merges metric queries as the table above says.

Without the gate, an average, a ranking or a ratio is wrong when several backends return the same
series. Turn the gate on to get the result of the query over the logs of all the backends:

```text
--feature-gates=query.awareMerge
```

Values in existing panels and alerts can change, so turn it on in one replica first and compare. Do
not use it if two backends hold the same logs, because metric queries count them twice.

Each backend only has part of the logs, so the answers to a query such as an average or a ranking
cannot be merged. Lokxy splits the query into parts that can be, such as `sum by (app) (rate(...))`,
sends them to every backend, merges the answers, and calculates the rest itself.

Some queries need more than one request to each backend. For example, an average over time needs a
sum and a count, and a standard deviation over time needs three requests.

In these cases the values can be wrong, and the response has a warning that Grafana shows on the
panel:

- **`quantile_over_time` when two backends return the same series.** The response has the value of
  one of them. Keep a label that differs per backend, with `by (cluster)`, to get a right value for
  each one.
- **A backend refuses a part of the query**, for example `count(count_over_time(...))` over more
  series than its `max_query_series`. Lokxy then sends the whole query. For series that several
  backends return, it adds up the values of a range query, and keeps one value of an instant query.

The same happens, without a warning, for queries over 2 KB. Strings of more than 64 characters, such
as a long list of pods, do not count.

`avg_over_time` with a grouping can differ from a single Loki. When Loki splits that query, it also
counts the lines that have no value, which makes the average too low. Lokxy does not count them.

## Inspired by Promxy

[Promxy](https://github.com/jacksontj/promxy) puts many Prometheus servers behind one endpoint. Lokxy
brings that idea to logs, and borrows the names `server_groups`, `ignore_error` and
`downgrade_error`. It is a separate project with its own code. In Lokxy, a server group is one Loki
URL.
