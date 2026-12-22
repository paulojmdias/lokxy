---
title: "Get started with Lokxy: query two Loki instances"
description: "Run Lokxy locally or in a container, query two Loki instances through one endpoint, and try the Docker Compose demo with Grafana."
---
# Getting started

You need at least one running Loki to query. If you have none, start with the
[demo](#try-the-demo).

## Run locally

[Install the binary](install.md#release-binaries), then create `config.yaml` with your Loki
instances:

```yaml
server_groups:
  - name: loki-eu
    url: http://localhost:3101
    timeout: 30
  - name: loki-us
    url: http://localhost:3102
    timeout: 30

logging:
  level: info
  format: logfmt
```

Start Lokxy:

```sh
lokxy --config config.yaml
```

It serves the Loki API on port 3100 and Prometheus metrics on port 9091. A Loki on the same machine
may already use 3100. If so, move Lokxy with `--bind-addr=:3110`.

Check that it is up, then query it like a Loki:

```sh
curl http://localhost:3100/ready
curl http://localhost:3100/loki/api/v1/labels
curl -G http://localhost:3100/loki/api/v1/query_range --data-urlencode 'query={job="myapp"}'
```

The response holds the results of both instances.

## Run the container

Mount the configuration and publish the port:

```sh
docker run --rm -p 3100:3100 \
  -v "$PWD/config.yaml:/etc/lokxy/config.yaml:ro" \
  lokxy/lokxy:latest lokxy --config /etc/lokxy/config.yaml
```

Inside the container, `localhost` is the container itself. Use backend URLs that it can reach, such as
`http://host.docker.internal:3101` with Docker Desktop. Add `-p 9091:9091` to reach the
[metrics](metrics.md).

## Try the demo

The repository has a Docker Compose demo with two Loki instances, sample logs, Lokxy and Grafana:

```sh
git clone https://github.com/paulojmdias/lokxy.git
cd lokxy/mixin/play
docker compose up
```

The first start builds Lokxy from source, so it takes longer. Then open Grafana at
[http://localhost:3000](http://localhost:3000), go to **Explore**, and compare the data sources:

| Data source | What it queries |
|---|---|
| `loki1` | The first Loki, with the logs of `service1` |
| `loki2` | The second Loki, with the logs of `service2` |
| `lokxy` | Both, through Lokxy |

Run `{service_name=~".+"}` in each. The demo also starts an OpenTelemetry Collector and Tempo, so
you can see the [traces](tracing.md) of your queries in the `Tempo` data source.

Stop it with `docker compose down`. Add `-v` to delete its volumes too.

## Next

- [Connect your own Grafana](api.md#grafana-data-source).
- [Set headers, tenants and TLS](configuration.md).
- [Decide what happens when a backend is down](partial-results.md).
