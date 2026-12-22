---
title: "Reload the Lokxy configuration without a restart"
description: "Reload Lokxy at runtime with the /-/reload endpoint, a SIGHUP or --config.watch, what a reload does not change, and how it works on Kubernetes."
---
# Reloading

> **Requires Lokxy v0.10.0 or newer.** In v0.9.0 the two flags below stop Lokxy at startup, and a
> `SIGHUP` ends the process.

Lokxy can reload its configuration file while it runs. The new file is checked first. If it is
invalid, or a TLS file cannot be read, the reload fails and the previous configuration stays active.
Requests in progress finish with the configuration they started with.

## Trigger a reload

### HTTP endpoint

Off by default. Start Lokxy with `--enable-lifecycle`, then send a `POST` or a `PUT`:

```sh
curl -X POST http://localhost:3100/-/reload
```

| Status | Meaning |
|---|---|
| `200` | Reloaded |
| `403` | Lokxy runs without `--enable-lifecycle` |
| `405` | Wrong method |
| `500` | The new configuration is invalid; the body says why |

The endpoint is on the proxy port and has no authentication: anyone who can query Lokxy can call it.

### SIGHUP

Always on:

```sh
kill -HUP "$(pidof lokxy)"
```

### File watching

Start Lokxy with `--config.watch` to reload when the file changes. Lokxy waits until the file has been
quiet for half a second, so one save causes one reload.

## What is not reloaded

- **The `logging` section.** Lokxy logs a warning when it changes. Restart to apply it.
- **Command-line flags**, such as the addresses.
- **Environment variables**, such as the ones for [tracing](tracing.md).
- **TLS files on their own.** Certificates are read again on every reload, but `--config.watch` looks
  at the configuration file only. After rotating a certificate, trigger a reload.

## Check the result

Two [metrics](metrics.md#configuration-reload) report the last reload. Alert when it failed:

```text
lokxy_config_last_reload_successful == 0
```

## On Kubernetes

- **ConfigMap and Secret volumes work with `--config.watch`.** Kubernetes swaps the whole volume at
  once, and Lokxy watches the directory to follow that. An update can take about a minute to reach the
  pod.
- **`subPath` mounts do not.** Kubernetes never updates them in a running pod.
- **The Helm chart** mounts the directory, so it works. It also restarts the pods on every
  configuration change unless you turn that off: see [hot reload in the chart](helm.md#hot-reload).
