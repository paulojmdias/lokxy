<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/brand/lokxy-logo-dark.svg">
    <img src="docs/assets/brand/lokxy-logo.svg" alt="Lokxy" width="320">
  </picture>
</p>

# Lokxy

**Query many Loki backends through one endpoint.**

Lokxy is a proxy that sits in front of several Loki instances. It sends each query to all of them,
merges the results, and answers like a single Loki, so Grafana needs only one data source. It is
inspired by [Promxy](https://github.com/jacksontj/promxy), which does this for Prometheus.

- Merges logs, metrics, labels, series, volumes, patterns and live tail
- Returns [partial results](https://lokxy.io/partial-results/) when an optional backend is down
- Sets headers, tenants, timeouts and TLS for each backend
- [Reloads its configuration](https://lokxy.io/reloading/) without a restart
- Exposes Prometheus [metrics](https://lokxy.io/metrics/) and OpenTelemetry [traces](https://lokxy.io/tracing/)

## Quick start

Create `config.yaml` with your Loki instances:

```yaml
server_groups:
  - name: loki-eu
    url: http://loki-eu.example.com:3100
    timeout: 30
  - name: loki-us
    url: http://loki-us.example.com:3100
    timeout: 30
```

Run Lokxy:

```sh
docker run --rm -p 3100:3100 \
  -v "$PWD/config.yaml:/etc/lokxy/config.yaml:ro" \
  lokxy/lokxy:latest lokxy --config /etc/lokxy/config.yaml
```

Then add `http://localhost:3100` to Grafana as a Loki data source, or query it directly:

```sh
curl -G http://localhost:3100/loki/api/v1/query_range --data-urlencode 'query={job="myapp"}'
```

To try it without a Loki of your own, run the
[Docker Compose demo](https://lokxy.io/getting-started/#try-the-demo).

## Documentation

The documentation is at [lokxy.io](https://lokxy.io). Its source is in [`docs/`](docs).

| Topic | Page |
|---|---|
| How queries are merged | [Overview](https://lokxy.io/overview/) |
| Binaries, container image, Helm, source | [Install](https://lokxy.io/install/) |
| First steps and the demo | [Getting started](https://lokxy.io/getting-started/) |
| Every option and flag | [Configuration](https://lokxy.io/configuration/) |
| Kubernetes | [Helm chart](https://lokxy.io/helm/) |
| Endpoints and Grafana | [API](https://lokxy.io/api/) |

## Development

```sh
make test              # unit tests
make integration-test  # smoke tests against a running Lokxy (LOKXY_ADDR)
make e2e-test          # Lokxy binary against two real Loki containers
make e2e-k8s-test      # Helm chart on a temporary kind cluster

E2E_LOKI=3.6 make e2e-test          # Another Loki version, or "latest"
E2E_LOKI="3.5 3.7" make e2e-test    # Two versions behind one Lokxy
```

Both e2e suites need Docker. `make e2e-k8s-test` also needs kind, helm and kubectl.

## License

[GPLv3](LICENSE)

## Star History

[![Star History Chart](https://api.star-history.com/svg?repos=paulojmdias/lokxy&type=Date)](https://www.star-history.com/#paulojmdias/lokxy&Date)
