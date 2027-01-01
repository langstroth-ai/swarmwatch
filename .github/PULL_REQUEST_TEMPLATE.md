<!-- One logical change per pull request. Security fixes: report privately
first (SECURITY.md), don't open a public pull request. -->

## What and why

<!-- What does this change, and what problem does it solve? Link the issue
(e.g. "Fixes #123"). -->

## How it was tested

<!-- Check what applies and add anything you tried by hand. -->

- [ ] `make race` and `make lint`
- [ ] `make ui-test` (if `ui/` changed)
- [ ] `make chart-test` (if the chart changed)
- [ ] `make release-test` (if `.github/workflows/` or `scripts/` changed)
- [ ] A new or updated fixture, sanitized with `tools/sanitize` and read
      line by line; `make fixtures-check` passes

## Checklist

- [ ] No prompt or response text, real host names, IPs, emails, usernames,
      paths or tokens in code, fixtures, logs or screenshots
- [ ] Docs updated (`--help`, `cmd/swarmwatch/help/`, README or `docs/`)
- [ ] `CHANGELOG.md` updated for user-visible changes
- [ ] An ADR in `docs/adr/` for a decision that is hard to reverse

## Notes for reviewers

<!-- Tricky spots, trade-offs, follow-ups you're leaving for later,
screenshots for UI changes (light and dark). -->
