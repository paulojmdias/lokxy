---
title: "Trace Loki queries with Lokxy and OpenTelemetry"
description: "Send Lokxy's OpenTelemetry traces to a Collector or to Tempo: the OTEL_* variables, their defaults in Lokxy, and a multi-tenant Tempo example."
---
# Tracing

Lokxy creates an OpenTelemetry trace for each request, with a span for each backend. A slow query shows
you which Loki was slow. Lokxy continues the trace of the client, if there is one, and passes it on to
the backends.

Traces are on by default and go over OTLP to `localhost:4317`. Set the destination with the
standard environment variables:

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4317
lokxy --config config.yaml
```

To turn exporting off, set `OTEL_TRACES_EXPORTER=none`.

## Environment variables

| Variable | Default in Lokxy | Description |
|---|---|---|
| `OTEL_TRACES_EXPORTER` | `otlp` | `otlp`, `console` or `none` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` for gRPC | Where to send traces |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | none | Same, for traces only. Takes precedence. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` | `grpc` or `http/protobuf` |
| `OTEL_EXPORTER_OTLP_INSECURE` | `true` | Send without TLS |
| `OTEL_EXPORTER_OTLP_HEADERS` | none | Extra headers, as `key=value` pairs separated by commas |

Two defaults differ from the OpenTelemetry ones: Lokxy uses gRPC, and it does not use TLS unless you ask
for it. To send traces over TLS, set both an `https://` endpoint and `OTEL_EXPORTER_OTLP_INSECURE=false`:

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT=https://otel-collector.example.com:4317
export OTEL_EXPORTER_OTLP_INSECURE=false
```

In Lokxy v0.9.0 an `https://` endpoint alone is not enough: traces and their headers are sent
unencrypted. From v0.10.0 the scheme of the endpoint decides.

Lokxy records every request. It ignores `OTEL_TRACES_SAMPLER`, so sample in your Collector if you need
fewer traces.

The rest is in the
[OpenTelemetry documentation](https://opentelemetry.io/docs/languages/sdk-configuration/otlp-exporter/).

## Send traces to a multi-tenant Tempo

Set the tenant with a header. With the [Helm chart](helm.md):

```yaml
deployment:
  env:
    - name: OTEL_EXPORTER_OTLP_ENDPOINT
      value: http://tempo-distributor.tracing.svc.cluster.local:4317
    - name: OTEL_EXPORTER_OTLP_PROTOCOL
      value: grpc
    - name: OTEL_EXPORTER_OTLP_HEADERS
      value: X-Scope-OrgID=my-tenant
```

## Try it

The [demo](getting-started.md#try-the-demo) sends Lokxy's traces through a Collector to Tempo. Run a
query on the `lokxy` data source, then search for the service `lokxy` in the `Tempo` one.
