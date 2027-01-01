# Getting help

swarmwatch is a community project maintained by volunteers. There is no paid
support. Help happens in public, on GitHub, so the answer is there for the
next person too.

## Where to go

| You have | Go to |
|---|---|
| A question: how to set something up, whether a runtime or server is supported, how to read a view | [GitHub Discussions](https://github.com/langstroth-ai/swarmwatch/discussions) |
| A bug: something broken in ingest, the run graph, cost, the UI, the CLI or a deployment | [a bug report](https://github.com/langstroth-ai/swarmwatch/issues/new?template=bug_report.md) |
| An idea or a missing feature | [a feature request](https://github.com/langstroth-ai/swarmwatch/issues/new?template=feature_request.md) |
| A security vulnerability | a private report, as [SECURITY.md](SECURITY.md) describes. Never a public issue. |
| A conduct concern | the maintainers, privately, as the [Code of Conduct](CODE_OF_CONDUCT.md#enforcement) describes |

## Before you ask

- Check the docs: [README.md](README.md), [docs/install.md](docs/install.md),
  [docs/deploy/README.md](docs/deploy/README.md),
  [docs/operations.md](docs/operations.md) and
  [docs/connecting-agents.md](docs/connecting-agents.md).
- The CLI documents itself: `swarmwatch help` lists the commands and
  guides, `swarmwatch help troubleshooting` covers common problems, and
  `swarmwatch <command> --help` gives a command's flags.
- Search existing issues and discussions.

## What to include

The version (`swarmwatch version`) or commit, how you run it (binary,
container or the Helm chart, and the OS), the telemetry source and its
version, and the relevant log lines. Remove tokens, host names, IP
addresses and paths first, and never paste prompt or response text.
