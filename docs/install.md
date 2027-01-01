<!--
Finalise after the first release (v0.1.0), then delete this comment:
- [ ] Drop "Available from v0.1.0" from this page and the "no release yet" wording from README.md and docs/deploy/; keep "From source" but stop calling it the only option.
- [ ] brew install langstroth-ai/ligus/swarmwatch works on macOS arm64/amd64 and Linux, and `swarmwatch version` prints 0.1.0.
- [ ] The release has swarmwatch_0.1.0_{darwin_arm64,darwin_amd64,linux_amd64,linux_arm64}.tar.gz and SHA256SUMS; the download snippet's checksum check passes; macOS binaries pass `spctl -a -vv -t install` / `codesign -dv` as ai.langstroth.swarmwatch.
- [ ] ghcr.io/langstroth-ai/swarmwatch:0.1.0 and oci://ghcr.io/langstroth-ai/charts/swarmwatch are public packages linked to the repo; `docker pull` and `helm show chart --version 0.1.0` work without login.
- [ ] The Docker Compose and Kubernetes snippets run as written on a clean machine/cluster, and `swarmwatch verify --json` exits 0 for laptop, hub, compose and helm.
- [ ] The clone URL in "From source" and the releases link point at the public repository.
- [ ] Bump the pinned 0.1.0 in the snippets when a newer release ships (or switch to a version variable).
-->
# Installing swarmwatch

swarmwatch is one binary with the web UI embedded. You can build it from
source today. The Homebrew formula, the release archives, the container
image and the Helm chart are published by the release pipeline, and there
has been no release yet: **they arrive with the first release, v0.1.0.**
Until then, build from source.

| Method | Available | Use it for |
|---|---|---|
| [From source](#from-source) | now | any machine with Go and Node |
| [Homebrew](#homebrew) | from v0.1.0 | macOS and Linux |
| [Binary download](#binary-download) | from v0.1.0 | macOS and Linux, no package manager |
| [Container image](#container-image) | from v0.1.0 | Docker, Podman, Kubernetes |
| [Helm chart](#helm-chart) | from v0.1.0 | Kubernetes |

After installing, pick a deployment shape in [deploy/](deploy/README.md).

## Versions

Each release ships one version four ways, all from one tag `v<version>`:
the archives, the image `ghcr.io/langstroth-ai/swarmwatch:<version>` (no
leading `v`), the chart `oci://ghcr.io/langstroth-ai/charts/swarmwatch`
(chart version = app version = image tag) and the Homebrew formula.
Releases are published as GitHub prereleases while the version is 0.x.
No `latest` image tag is pushed by the release pipeline, so pin a version.

swarmwatch is pre-1.0: flags, the API and the SQLite schema can change
between minor versions. See [operations.md](operations.md#upgrading) before
you upgrade.

## From source

Requirements:

- Go, at the version in [go.mod](../go.mod) (the `toolchain` line downloads
  it if your Go is older).
- Node 22.22+, 24.15+ or 26+ with npm, for the embedded web UI. CI and the
  image use Node 26.
- make.

```sh
git clone https://github.com/langstroth-ai/swarmwatch
cd swarmwatch
make all                                     # builds ui/dist, then bin/swarmwatch with the UI embedded
install -m 0755 bin/swarmwatch ~/.local/bin/swarmwatch   # or anywhere on PATH
swarmwatch version
```

`make build` alone builds the binary without rebuilding the UI. Without a
UI build in `ui/dist` the binary serves the API only.
`hack/deploy/local.sh build` runs `make all` when npm is present and falls
back to `make build` when it is not.

The version printed is `git describe --tags --always --dirty`, or `dev`
outside a git checkout.

To build the container image from a checkout:

```sh
docker build -t swarmwatch:dev .
docker buildx build --platform linux/amd64,linux/arm64 -t <registry>/swarmwatch:<version> --push .
```

## Homebrew

Available from v0.1.0.

```sh
brew install langstroth-ai/ligus/swarmwatch
swarmwatch version
```

The formula lives in the `langstroth-ai/homebrew-ligus` tap and is updated
by the release pipeline after each release is published. Upgrade with
`brew upgrade swarmwatch`.

## Binary download

Available from v0.1.0.

Each [GitHub release](https://github.com/langstroth-ai/swarmwatch/releases)
has one archive per target and a checksum file:

| File | Contents |
|---|---|
| `swarmwatch_<version>_darwin_arm64.tar.gz` | macOS, Apple silicon |
| `swarmwatch_<version>_darwin_amd64.tar.gz` | macOS, Intel |
| `swarmwatch_<version>_linux_amd64.tar.gz` | Linux, x86-64 (static) |
| `swarmwatch_<version>_linux_arm64.tar.gz` | Linux, arm64 (static) |
| `SHA256SUMS` | SHA-256 of every archive |

Each archive holds the `swarmwatch` binary (UI embedded), `LICENSE`,
`NOTICE` and `README.md`.

1. Download the archive for your target and `SHA256SUMS`:

   ```sh
   version=0.1.0
   target=darwin_arm64   # or darwin_amd64, linux_amd64, linux_arm64
   base=https://github.com/langstroth-ai/swarmwatch/releases/download/v$version
   curl -fLO "$base/swarmwatch_${version}_${target}.tar.gz" -O "$base/SHA256SUMS"
   ```

2. Check the checksum before you unpack:

   ```sh
   shasum -a 256 --ignore-missing -c SHA256SUMS      # macOS
   sha256sum --ignore-missing -c SHA256SUMS          # Linux
   ```

3. Unpack and install:

   ```sh
   tar -xzf "swarmwatch_${version}_${target}.tar.gz" swarmwatch
   install -m 0755 swarmwatch ~/.local/bin/swarmwatch
   swarmwatch version
   ```

### Verifying the macOS signature

When the project's Apple signing credentials are configured for a
release, the macOS binaries are signed with a Developer ID, the hardened
runtime and the identifier `ai.langstroth.swarmwatch`, and notarized.
Without those credentials they ship unsigned. Check which you have:

```sh
codesign -dv ~/.local/bin/swarmwatch 2>&1 | grep -E 'Identifier|Authority'
spctl -a -vv -t install ~/.local/bin/swarmwatch
```

A bare binary cannot carry a stapled notarization ticket, so Gatekeeper
checks it online on first run.

The release pipeline publishes SHA-256 checksums only. It does not publish
detached signatures, SBOMs or provenance attestations.

## Container image

Available from v0.1.0.

```
ghcr.io/langstroth-ai/swarmwatch:<version>
```

- Platforms: linux/amd64 and linux/arm64.
- Base: distroless `static-debian13:nonroot`. It runs as UID/GID 65532 and
  has no shell.
- Data directory: `/var/lib/swarmwatch` (`SWARMWATCH_DATA_DIR`), owned by
  65532, so a new named volume inherits that ownership.
- Ports: 7317 (UI, API and `/metrics`), 4317 (OTLP/gRPC), 4318 (OTLP/HTTP).
- Default command: `serve -listen 0.0.0.0:7317 -otlp-grpc 0.0.0.0:4317
  -otlp-http 0.0.0.0:4318`.

Because the container binds `0.0.0.0`, `serve` treats every port as a
network address and refuses to start until you choose protection for it.
[deploy/docker.md](deploy/docker.md) shows a safe single-machine setup.

To pin by digest instead of tag:

```sh
docker buildx imagetools inspect ghcr.io/langstroth-ai/swarmwatch:<version>
```

## Helm chart

Available from v0.1.0.

```sh
helm show chart  oci://ghcr.io/langstroth-ai/charts/swarmwatch --version <version>
helm show values oci://ghcr.io/langstroth-ai/charts/swarmwatch --version <version>
```

Needs Helm 3.8+ (OCI registries) and Kubernetes 1.27+. The chart's
version always equals its `appVersion`, and it deploys the image of the
same version unless you set `image.tag` or `image.digest`. Before the
first release you can install the chart from a checkout
(`deploy/helm/swarmwatch`) with a locally built image. Both are covered in
[deploy/kubernetes.md](deploy/kubernetes.md).

## Shell help

Everything in these docs is also in the binary:

```sh
swarmwatch help              # commands and topics
swarmwatch <command> -h      # flags, environment, examples, exit codes
swarmwatch help all          # everything in one page
```
