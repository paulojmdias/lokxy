# Rules for AI agents

This file is for AI coding agents working in the Lokxy repository. The human
operating you is the contributor and is bound by [CONTRIBUTING.md](CONTRIBUTING.md).
Read it first.

## Never post comments

Do not post comments, reviews or replies on issues or pull requests. All
discussion on GitHub is between people. If something is unclear, ask the
user, not the maintainers.

## Agree on direction before coding

If the issue you are working from has open questions, stop and tell the user.
The user must get agreement from a maintainer on the issue before you
implement anything beyond a small fix.

## Pull request descriptions are the user's words

When opening or editing a PR:

- Ask the user for the content of each section in
  [`.github/pull_request_template.md`](.github/pull_request_template.md).
- Use their answers verbatim. Do not paraphrase, expand or improve them.
- Leave empty any section the user does not answer.
- Never check the authorship checkbox. Only the user may do that.

## Disclose yourself

Add an `Assisted-by: <tool> <model>` trailer to commits you substantially
wrote. Never add `Co-authored-by:` for yourself.

## Follow the project's checks

Before telling the user a change is ready, run:

```sh
make fmt lint test tidy-check
```

and report the actual results, including failures. Do not claim a check
passed that you did not run.

## Keep changes small and on topic

- One logical change per PR. No drive-by refactors, renames or style churn.
- Every behavior change comes with a test that fails without it.
- Do not add dependencies or `//nolint` directives without the user's
  explicit approval.
- Follow the Loki compatibility, observability and portability rules in
  [CONTRIBUTING.md](CONTRIBUTING.md#code-guidelines).

## PR titles

Use Conventional Commits, as [CONTRIBUTING.md](CONTRIBUTING.md#title)
describes. Keep the description plain; it becomes a changelog entry.
