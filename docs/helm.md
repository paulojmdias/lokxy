---
title: "Lokxy Helm chart: deploy on Kubernetes"
description: "Install Lokxy on Kubernetes with its Helm chart: the configuration, credentials in a Secret, TLS files, scaling, ingress and hot reload values."
---
# Helm chart

The chart needs Kubernetes 1.23 or newer.

## Install

Write the Lokxy [configuration](configuration.md) in `values.yaml`, as a string under `config`:

```yaml
config: |
  server_groups:
    - name: loki-eu
      url: http://loki-gateway.loki-eu.svc.cluster.local
      timeout: 30
    - name: loki-us
      url: https://loki-us.example.com
      timeout: 30
      downgrade_error: true
  logging:
    level: info
    format: json
```

Always set `config`. The default is a placeholder that points at `localhost`.

```sh
helm repo add lokxy https://helm.lokxy.paulodias.xyz
helm repo update
helm install lokxy lokxy/lokxy --namespace lokxy --create-namespace --values values.yaml
```

With this release name, Lokxy is at `http://lokxy.lokxy.svc.cluster.local:3100` inside the cluster.
[Add that URL to Grafana](api.md#grafana-data-source).

## Important values

| Value | Default | Description |
|---|---|---|
| `config` | placeholder | The Lokxy configuration |
| `configStorageType` | `ConfigMap` | `ConfigMap` or `Secret` |
| `image.tag` | the chart's Lokxy version | Lokxy version to run |
| `deployment.replicaCount` | `2` | Number of pods |
| `deployment.resources` | 0.1 CPU and 128Mi requested, 1 CPU and 512Mi limit | Requests and limits |
| `deployment.env` | `[]` | Environment variables, for example for [tracing](tracing.md) |
| `ports.service` | `3100` | Proxy port |
| `ports.metrics` | `3101` | Metrics port |
| `service.type` | `ClusterIP` | Service type |
| `ingress.enabled` | `false` | Create an Ingress |
| `horizontalPodAutoscaler.enabled` | `false` | Scale on CPU, from 2 to 5 pods |
| `podDisruptionBudget.enabled` | `true` | Keep at least one pod available |
| `lifecycle.enabled` | `false` | Turn on `/-/reload` |
| `configWatch.enabled` | `false` | Reload when the configuration changes |
| `rollOnConfigChange` | `true` | Restart the pods when the configuration changes |

The metrics port of the chart is `3101`, not the `9091` that the binary uses on its own.

All the values are in the
[chart README](https://github.com/paulojmdias/lokxy/blob/main/deployment/helm/lokxy/README.md).

## Credentials

Keep tokens in a Secret of your own and load them as
[environment variables](configuration.md#environment-variables). With a Secret `lokxy-credentials`
that has the key `LOKI_TOKEN`:

```yaml
deployment:
  extraEnvFrom:
    - secretRef:
        name: lokxy-credentials

config: |
  server_groups:
    - name: loki
      url: https://loki.example.com
      timeout: 30
      headers:
        Authorization: Bearer ${LOKI_TOKEN}
```

Restart the pods after you change that Secret.

> **Requires Lokxy v0.10.0 or newer.** Check `image.tag` first.

With older versions, the token has to be in the configuration itself. Store all of it in a Secret:

```yaml
configStorageType: Secret
```

## TLS files

Mount certificates from a Secret, then use their paths in
[`tls_config`](configuration.md#tls_config):

```yaml
deployment:
  extraVolumes:
    - name: loki-tls
      secret:
        secretName: loki-client-tls
  extraVolumeMounts:
    - name: loki-tls
      mountPath: /etc/lokxy-tls
      readOnly: true
```

## Hot reload

> **Requires Lokxy v0.10.0 or newer.** Check `image.tag` first: with v0.9.0, `lifecycle.enabled` and
> `configWatch.enabled` stop the pods from starting.

By default the chart restarts the pods when the configuration changes. To reload in place:

```yaml
configWatch:
  enabled: true
rollOnConfigChange: false
```

See [reloading](reloading.md) for how it works and what it does not cover.
