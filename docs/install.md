---
title: "Install Lokxy: binary, Docker, Helm or source"
description: "Install the Lokxy proxy for Loki from a release binary, the lokxy/lokxy container image, the Helm chart, or build it from source with Go."
---
# Install

Lokxy is one static binary with one YAML file. Pick the form that fits where you run it.

## Container image

```sh
docker pull lokxy/lokxy:latest
```

The [`lokxy/lokxy`](https://hub.docker.com/r/lokxy/lokxy) image on Docker Hub is built for
`linux/amd64` and `linux/arm64`. It is distroless and runs as a non-root user.

| Tag | Points to |
|---|---|
| `v0.9.0` | One release |
| `v0.9`, `v0` | The newest release of that minor or major |
| `latest` | The newest release |
| `main` | The latest build of the `main` branch, not a release |

Pin a full version in production. To run the image, see
[run the container](getting-started.md#run-the-container).

## Helm

```sh
helm repo add lokxy https://helm.lokxy.paulodias.xyz
helm repo update
helm install lokxy lokxy/lokxy --values values.yaml
```

Your `values.yaml` needs at least the Lokxy configuration: see [Helm chart](helm.md).

## Release binaries

Download the archive for your platform from the
[releases](https://github.com/paulojmdias/lokxy/releases). Archives are named
`lokxy_v<version>_<os>_<arch>.tar.gz`.

| OS | Architectures |
|---|---|
| Linux | `amd64`, `arm64`, `386`, `ppc64` |
| macOS (`darwin`) | `amd64`, `arm64` |
| Windows | `amd64`, `arm64`, `386` |

For example, on Linux:

```sh
curl -LO https://github.com/paulojmdias/lokxy/releases/download/v0.9.0/lokxy_v0.9.0_linux_amd64.tar.gz
tar xzf lokxy_v0.9.0_linux_amd64.tar.gz lokxy
sudo install lokxy /usr/local/bin/lokxy
```

Each release also has a checksums file to verify the download with `sha256sum`.

## Build from source

You need Git and the Go version in
[`go.mod`](https://github.com/paulojmdias/lokxy/blob/main/go.mod) (1.27 or newer).

```sh
git clone https://github.com/paulojmdias/lokxy.git
cd lokxy
go build -o lokxy ./cmd/
```

`make build` does the same and also stamps the version and revision that Lokxy logs at startup. To
build a container image from your checkout, use `make testlocal-build`: it tags the result
`lokxy:latest`, on your machine only.

## Next

[Getting started](getting-started.md) runs Lokxy with a first configuration.
