# Releasing

Releases are cut from GitHub by a repository admin, never from a laptop.
Each version ships from one tag `v<version>`:

| What | Where |
|---|---|
| Archives | `swarmwatch_<version>_{darwin_arm64,darwin_amd64,linux_amd64,linux_arm64}.tar.gz` on the [GitHub release](https://github.com/langstroth-ai/swarmwatch/releases) (the binary with the UI embedded, `LICENSE`, `NOTICE`, `README.md`) |
| Checksums | `SHA256SUMS` on the same release |
| Image | `ghcr.io/langstroth-ai/swarmwatch:<version>` (linux/amd64, linux/arm64) |
| Chart | `oci://ghcr.io/langstroth-ai/charts/swarmwatch`, version `<version>` (appVersion `<version>`) |
| Formula | `Formula/swarmwatch.rb` in the [langstroth-ai/homebrew-ligus](https://github.com/langstroth-ai/homebrew-ligus) tap (`brew install langstroth-ai/ligus/swarmwatch`) |

## One-time setup (repository admin)

### macOS signing

Repository secrets (Settings → Secrets and variables → Actions):

| Secret | Value |
|---|---|
| `APPLE_CERTIFICATE` | base64 of the Developer ID Application `.p12` |
| `APPLE_CERTIFICATE_PASSWORD` | the `.p12` password |
| `APPLE_SIGNING_IDENTITY` | `Developer ID Application: <name> (<TEAMID>)` |
| `APPLE_TEAM_ID` | the 10-character team id |
| `APPLE_API_KEY` | App Store Connect API key id (notarization) |
| `APPLE_API_ISSUER` | its issuer id |
| `APPLE_API_KEY_P8` | the `.p8` key text |

With none of the `APPLE_*` secrets, the macOS binaries ship unsigned. With
`APPLE_CERTIFICATE` set but any other one missing, the release fails
(`scripts/macos-sign.sh`). Binaries are signed with the identifier
`ai.langstroth.swarmwatch` and the hardened runtime, and notarized (a bare
binary can't be stapled; Gatekeeper checks the ticket online).

### Homebrew tap

`HOMEBREW_TAP_TOKEN` is an organization secret: a fine-grained personal
access token with Contents: write on `langstroth-ai/homebrew-ligus`, limited
to selected repositories. Add `swarmwatch` to its repository list
(Organization settings → Secrets and variables → Actions →
`HOMEBREW_TAP_TOKEN` → Repository access). Without it the `formula` job
skips and the release is otherwise complete. The job also skips if this
repository is private (or its visibility can't be read), because the tap is
public and its download URLs would 404.

### GHCR packages

The image and chart jobs push with `GITHUB_TOKEN` (`packages: write`,
granted in the workflow), so no secret is needed. The first release creates
the packages `swarmwatch` and `charts/swarmwatch`. After it, for each
package (Organization → Packages → the package → Package settings): link it
to this repository if it isn't already (the image carries an
`org.opencontainers.image.source` label; the chart doesn't), and make sure
its visibility is **public**, so `docker pull` and `helm install` work
without logging in. If the organization restricts package creation, allow
public packages for members or the push fails.

## Cutting a release

1. In a normal pull request: set `version` and `appVersion` in
   `deploy/helm/swarmwatch/Chart.yaml` to the new version (they are always
   equal; the render tests check), and mark the CHANGELOG section released:
   `## v0.1.0 (unreleased)` becomes `## v0.1.0 (YYYY-MM-DD)` (or drop the
   marker). Its body becomes the release notes. Merge it and wait for
   `ci-ok` on `main`.
2. Run:

   ```sh
   gh workflow run cut-release.yml -R langstroth-ai/swarmwatch -f version=0.1.0
   # optional: -f ref=<sha or branch>; the default is release/v<version> if that branch exists, else main
   ```

   [`cut-release.yml`](../.github/workflows/cut-release.yml) checks that
   whoever started it (and whoever re-runs it) is a repository admin, that
   `ci-ok` passed on that exact commit, that Chart.yaml and CHANGELOG.md
   match the version (`scripts/check-release-config.sh`) and that the tag
   doesn't exist yet. Then it pushes the annotated tag and calls
   [`release.yml`](../.github/workflows/release.yml):

   ```
   release ─> ui ─> build (x4) ─┬─> checksums ──────────┐
                                └─> image ─> chart ─────┴─> publish ─> formula
   ```

   Every job re-checks the tag against Chart.yaml first. The archives and
   `SHA256SUMS` go into a **draft** release. `publish` checks that the draft
   holds every archive and a matching `SHA256SUMS`
   (`scripts/check-release-assets.py`) and publishes it as a **prerelease**
   (never Latest). The formula is updated after that.

3. A failed job leaves an unpublished draft: rerun the failed jobs, or
   `gh workflow run release.yml -R langstroth-ai/swarmwatch -f tag=v0.1.0`.
   The image and chart pushes are idempotent.

Pushing a tag by hand (`git push origin v0.1.0`) also runs `release.yml`,
but skips the CI check. Use `cut-release.yml`.

## Promoting

Releases publish as prereleases, and no `latest` image tag is pushed. A
maintainer promotes one when it has been tried:

```sh
gh release edit v0.1.0 -R langstroth-ai/swarmwatch --prerelease=false --latest
docker buildx imagetools create -t ghcr.io/langstroth-ai/swarmwatch:latest \
  ghcr.io/langstroth-ai/swarmwatch:0.1.0
```

## Re-cutting

Delete the release and the tag
(`gh release delete v0.1.0 -R langstroth-ai/swarmwatch --cleanup-tag`), fix,
then cut again. The new run overwrites the image and chart tags. Re-cut only
a release nobody has installed yet; otherwise release a new version.

## Testing the pipeline

`make release-test` runs what CI's `release-tooling` job runs: actionlint,
shellcheck, `ruby scripts/test-release-workflow.rb` (workflow structure,
pinned actions, executable scripts, the version, asset and notes checks,
the formula job against a local tap) and `bash scripts/test-tap-push.sh`.
It also runs `scripts/check-release-config.sh` on the current Chart.yaml
version with `SW_ALLOW_UNRELEASED=1`.
