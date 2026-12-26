# Contributing to Lokxy

Thanks for your interest in Lokxy. Bug reports, fixes, features, docs and
questions are all welcome. This guide explains how the project works so your
contribution lands smoothly.

## Table of contents

- [Code of conduct](#code-of-conduct)
- [Ways to contribute](#ways-to-contribute)
- [Before you start](#before-you-start)
- [Development setup](#development-setup)
- [Making changes](#making-changes)
- [Pull requests](#pull-requests)
- [AI-assisted contributions](#ai-assisted-contributions)
- [Code guidelines](#code-guidelines)
- [Documentation](#documentation)
- [Helm chart](#helm-chart)
- [Proposing larger changes (RFCs)](#proposing-larger-changes-rfcs)
- [Issue triage](#issue-triage)
- [Releases](#releases)
- [Security](#security)
- [Maintainers](#maintainers)

## Code of conduct

Be respectful and constructive. We follow the
[Contributor Covenant](https://www.contributor-covenant.org/version/2/1/code_of_conduct/).
Report unacceptable behavior to the maintainers listed in
[CODEOWNERS](.github/CODEOWNERS).

## Ways to contribute

- **Report a bug** with the
  [bug report template](https://github.com/paulojmdias/lokxy/issues/new?template=bug_report.yml).
  Include your Lokxy version, a redacted config and the request that fails.
- **Request a feature** with the
  [feature request template](https://github.com/paulojmdias/lokxy/issues/new?template=feature_request.yml).
- **Ask a question** in
  [Discussions](https://github.com/paulojmdias/lokxy/discussions), not in issues.
- **Improve the docs.** The site at [lokxy.io](https://lokxy.io) is built from
  [`docs/`](docs) in this repository.
- **Fix something.** Issues labeled `good first issue` and `help wanted` are a
  good place to start.

## Before you start

- **Small fixes** (typos, obvious bugs, test gaps) can go straight to a pull
  request.
- **Anything larger** should start as an issue so we can agree on the approach
  before you invest time. Comment on an existing issue to claim it.
- **New config options, new endpoints, or changes to how results are merged**
  need an RFC. See [Proposing larger changes](#proposing-larger-changes-rfcs).

## Development setup

You need:

- Go (the version in [`go.mod`](go.mod); CI uses the same one)
- `make`
- Docker or Podman for the demo stack and integration tests
- `golangci-lint`, `gofumpt` and `goimports`:

```sh
make lint-install
make fmt-install
```

Clone, build and run:

```sh
git clone https://github.com/<you>/lokxy.git
cd lokxy
make build          # produces ./lokxy
make run            # go run with version info injected
```

To run against real Loki backends without your own, use the demo stack in
[`mixin/play`](mixin/play):

```sh
docker compose -f mixin/play/docker-compose.yml up
```

It starts Loki instances, Lokxy, Grafana and an OpenTelemetry Collector.
See [Getting started](https://lokxy.io/getting-started/#try-the-demo).

## Making changes

1. Fork the repository and create a branch from `main`.
2. Make your change, with tests.
3. Run the same checks CI runs:

   ```sh
   make fmt           # gofumpt + goimports
   make lint          # golangci-lint, config in .golangci.yaml
   make test          # unit tests with -race and coverage
   make tidy-check    # go.mod/go.sum are tidy
   make govulncheck   # known vulnerabilities in dependencies
   ```

4. If you touched the proxy or merging logic, run the integration smoke tests
   against the demo stack:

   ```sh
   docker compose -f mixin/play/docker-compose.telemetry-check.yml up -d --build
   make integration-test
   ```

5. If you touched a hot path, compare benchmarks against `main`:

   ```sh
   make benchmark-compare
   ```

   CI also runs this on pull requests and posts the result.

6. Push and open a pull request.

## Pull requests

### Title

Pull requests are **squash-merged**, so the PR title becomes the commit message
on `main` and drives the changelog and the next version number. Titles must
follow [Conventional Commits](https://www.conventionalcommits.org/) and CI
checks this:

```
<type>(<optional scope>): <description>
```

| Type | Use for | Release effect |
|---|---|---|
| `feat` | New user-facing behavior | Minor version bump |
| `fix` | Bug fix | Patch version bump |
| `perf` | Performance improvement | Patch version bump |
| `docs` | Documentation only | No release |
| `test` | Tests only | No release |
| `ci`, `build`, `chore` | Tooling, dependencies, CI | No release |
| `refactor` | Code change with no behavior change | No release |

Common scopes are `proxy`, `config`, `o11y`, `tracing`, `helm` and `docs`.
Examples from the history:

```
fix(proxy): close backend tail connections when the client disconnects
feat(config): add per-backend TLS settings
docs: add website docs
```

A breaking change adds `!` after the type or scope (`feat(config)!: ...`) and a
`BREAKING CHANGE:` paragraph in the PR description.

### Description

Fill in the [pull request template](.github/pull_request_template.md). In
particular:

- Say **what** changed and **why**, not just how.
- Link issues with `Fixes #123` or `Relates to #456`.
- Describe how you tested it: unit tests, manual queries against Loki
  backends, Helm install, etc.
- Check the authorship box yourself. See
  [AI-assisted contributions](#ai-assisted-contributions).

### Scope

- One logical change per PR. Split unrelated fixes or refactors into separate
  PRs so each can be reviewed and reverted on its own.
- Keep refactoring that is not needed for the change out of the PR.
- Do not bump dependencies by hand. Dependabot opens grouped update PRs and
  they are auto-merged when CI passes.

### Review

- All CI checks must pass. The `test` job is the single required check and it
  only passes when every other job did.
- A maintainer from [CODEOWNERS](.github/CODEOWNERS) reviews and approves.
- Respond to review comments by pushing new commits rather than force-pushing,
  so reviewers can see what changed. Commits are squashed on merge anyway.
- If a PR goes quiet for a few weeks we may close it. Reopen it when you are
  ready to continue.

## AI-assisted contributions

You may use AI tools (code assistants, agents, chat models) to help with a
contribution. The rules below exist so that reviewers always talk to a person
who understands and stands behind the change.

**You are the author.** Whatever tool you used, you are responsible for the
code, the tests, the PR description and every comment posted under your
account. Read and understand every line before you submit it. Run the checks
in [Making changes](#making-changes) yourself.

**Disclose substantial help.** If an AI tool wrote a meaningful part of the
change, add a trailer to the commit message or PR description:

```
Assisted-by: <tool> <model>
```

For example `Assisted-by: Claude Code claude-fable-5-1`. Do not use
`Co-authored-by:` for an AI tool. That trailer is for people.

**Write the description yourself.** The PR template asks what changed, why,
and how you tested it. Those answers must be yours, in your words. An agent
that opens a PR on your behalf must ask you for each section and use your
answers verbatim. Sections you leave empty stay empty.

**Check the authorship box yourself.** The PR template has a checkbox that
says you have reviewed the change and take responsibility for it. Only a
human may check it.

**No AI-generated comments.** Do not post AI-written comments, reviews or
issue replies. Reviewers want to discuss the change with you. Using a tool to
help you find a bug or draft a reply is fine; pasting its output as a comment
is not.

**Agree on direction first.** Agents are good at producing code quickly, which
makes it easy to submit a large PR nobody asked for. For anything beyond a
small fix, open or comment on an issue and wait for a maintainer to agree on
the approach before you (or your agent) start.

**Quality bar is unchanged.** AI-assisted PRs are held to the same standard as
any other. Maintainers may close without detailed review a PR that:

- has an obviously generated description that does not match the diff,
- includes unrelated changes, mass refactors or style churn,
- adds tests that do not exercise the change,
- has not been run locally, or
- does not disclose AI assistance when it is plainly present.

The rules agents are expected to read live in [`AGENTS.md`](AGENTS.md).
Point your tool at that file when working in this repository.

## Code guidelines

- **Formatting** is `gofumpt -extra` and `goimports` with
  `github.com/paulojmdias/lokxy` as the local prefix. Run `make fmt`.
- **Linting** is `golangci-lint` with the config in
  [`.golangci.yaml`](.golangci.yaml). Fix findings rather than adding
  `//nolint`. If you must suppress one, explain why in the comment.
- **Tests** go next to the code they test. New behavior needs tests, and bug
  fixes need a test that fails without the fix. Tests must pass under `-race`.
- **Errors** are wrapped with context using `fmt.Errorf("...: %w", err)`.
- **Dependencies**: prefer the standard library. Adding a module needs a good
  reason stated in the PR.
- **Loki compatibility**: Lokxy should answer exactly like a single Loki.
  Match Loki's response shapes, status codes and content types. Return empty
  lists rather than `null`, keep sub-second timestamps, and preserve streaming
  and websocket behavior for tail.
- **Observability**: new metrics and trace attributes follow the OpenTelemetry
  semantic conventions and must be declared in the Weaver registry under
  [`weaver/`](weaver). CI validates the registry and live-checks emitted
  telemetry against it.
- **Portability**: binaries are built for Linux, macOS and Windows. Use
  `path/filepath`, avoid hardcoded paths, and gate OS-specific tests with
  build tags or `t.Skip`.
- **Config changes**: every new option needs a default, validation, a test,
  and an entry in [`docs/configuration.md`](docs/configuration.md).

## Documentation

- Source lives in [`docs/`](docs) and is published to
  [lokxy.io](https://lokxy.io) from `main`, **before** the next release.
  A page describing an unreleased feature must say
  `Requires Lokxy vX.Y.Z or newer`.
- Spelling is checked in CI with cspell. Add legitimate terms to
  [`.github/workflows/cspell.json`](.github/workflows/cspell.json).
- Update the README only for things that belong on the landing page. Details
  go in `docs/`.

## Helm chart

The chart lives in [`deployment/helm/lokxy`](deployment/helm/lokxy) and is
released separately from the binary.

- Bump `version` in `Chart.yaml` in the same PR as the chart change.
- Regenerate the chart README with `make helm-docs` after changing
  `values.yaml`.
- Chart CI runs `ct lint` and `ct install`; run them locally if you can.

## Proposing larger changes (RFCs)

Features that add configuration, change the API surface or alter how results
are merged start with an RFC in [`docs/rfcs/`](docs/rfcs). Copy the structure
of [RFC 0001](docs/rfcs/0001-query-policies.md): a status table, the problem,
prior art, the proposed design, alternatives considered and open questions.

Open the RFC as a `chore(docs): RFC for ...` pull request. Discussion happens
on the PR. Once it is merged as `Accepted`, implementation PRs can follow and
should link back to it.

## Issue triage

Maintainers label issues as they come in:

| Label | Meaning |
|---|---|
| `bug`, `enhancement`, `documentation` | Kind of issue |
| `needs-info` | Waiting on the reporter; closed after a few weeks without reply |
| `good first issue` | Small, well-scoped, a good first contribution |
| `help wanted` | Agreed on, nobody is working on it |
| `needs-rfc` | Needs a design discussion before implementation |

If you want to work on an issue, comment on it so others know.

## Releases

Maintainers cut releases. [release-please](https://github.com/googleapis/release-please)
keeps a release PR open that collects merged Conventional Commits into
[`CHANGELOG.md`](CHANGELOG.md) and proposes the next version. Merging that PR
tags the release, and goreleaser builds, signs and publishes the binaries and
the container image. You do not need to edit the changelog or version numbers
in your PR.

## Security

Do not report vulnerabilities in public issues. Use
[GitHub private vulnerability reporting](https://github.com/paulojmdias/lokxy/security/advisories/new)
so we can fix the issue before it is disclosed.

## Maintainers

Lokxy is maintained by the people in [CODEOWNERS](.github/CODEOWNERS).
Regular contributors who review PRs and triage issues over time may be invited
to join. If you are interested, say so; there is no formal application.

Thanks for contributing!
