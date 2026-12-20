# Contributing to aprova

Thanks for helping. This page is the short path from a change on your machine to a merge request
that passes review on the first round. What aprova does and how to run it: [README](README.md). How
to change it without breaking anything: [AGENTS.md](AGENTS.md). What changed in each version:
[CHANGELOG](CHANGELOG.md).

## Opening a merge request

The project lives on our GitLab: <https://gitlab.gutocarvalho.net/open/bolha/aprova>.

1. Sign in, fork the project and create a branch from `main`.
2. Make the change, with a test that fails without it.
3. Run `scripts/pre-pr.sh` (below) until it passes.
4. Push the branch to your fork and open a merge request against `main`, using the description
   outline at the end of this page.

If you can't get an account on our GitLab, write to contato@gutocarvalho.net and we'll find a way.
Small, focused merge requests are reviewed faster than large ones. For a large change, open an
issue first so we can agree on the approach.

## House rules

[AGENTS.md](AGENTS.md) is the reference; read it before changing code. In short:

- every rule under "Rules that must hold" has the tests that guard it; a change that weakens one
  is a bug even when no test catches it (no data about accounts that aren't pending, ids checked
  before they reach an app, pending checked right before acting, least privilege on each app,
  aprova as the only voice on rejection, the same authorization for pages and API, quorum
  semantics, no script or inline style, both languages, bounded work);
- `gofmt`, `go vet`, the tests against a real PostgreSQL and the build with each module left out
  (`-tags no_<name>`) must pass; without a database most policy tests skip, so run them with one;
- adding a module or a recipe follows the checklist in AGENTS.md ("Adding a module");
- code, comments, commits and the README in English; the pages in English and Portuguese;
- small commits, with a message that says why.

## Changelog and version

A change people will notice needs an entry in [CHANGELOG.md](CHANGELOG.md) (it is also the
panel's release notes page) and a `VERSION` bump; `TestChangelogHasVersion` fails when `VERSION`
has no entry. Work not released yet can wait under `## Unreleased`. Docs, tests or CI alone need
neither. **A change to `schema.sql` must say so in the changelog entry**, in bold at the top:
installs apply it as the database owner before upgrading, and the tests don't migrate (recreate
your test database). If you are unsure about the bump, leave it to us and say so in the merge
request.

## Check it locally: `scripts/pre-pr.sh`

```sh
scripts/pre-pr.sh           # everything CI runs (needs Docker and git, nothing else)
scripts/pre-pr.sh --quick   # gofmt, go vet, the tests and betterleaks only
scripts/pre-pr.sh --help
```

It runs the same checks as our pipeline, each in the container image CI uses: gofmt, go vet, the
tests with a throwaway PostgreSQL, govulncheck, betterleaks (secrets, on the working tree and on
your branch's commits), trivy, and the informative scanners (gosec, semgrep, shellcheck, hadolint,
yamllint, poutine). It removes its containers and network when it ends. Blocking checks must pass;
informative findings are worth a look, and a false positive can be annotated in the code with the
reason. **Paste the summary it prints at the end into the merge request.**

## Security review with an AI agent (optional)

Scanners don't see authorization. If your change touches a module, the agent, sign-in or what a page
shows (who sees which account, with which token), a review of the diff for those is welcome:

- with Claude Code, the project skill [`.claude/skills/pre-pr`](.claude/skills/pre-pr/SKILL.md)
  runs `scripts/pre-pr.sh`, checks the diff against AGENTS.md, reviews it for security and drafts
  the merge request description;
- or by hand, with the community skills we use: [owasp-security](https://github.com/agamm/claude-code-owasp),
  [security-audit](https://github.com/cloudflare/security-audit-skill) and Trail of Bits'
  [semgrep](https://github.com/trailofbits/skills) skill. Install them from their own repositories;
  this repo doesn't carry copies.

## AI-assisted contributions

Welcome. You are responsible for the change as if you wrote every line: read it, understand it,
test it, and be ready to explain it in review. Say in the merge request that an AI agent helped.

## Reporting a vulnerability

Please don't open a public issue or merge request for it. Write to contato@gutocarvalho.net.

## Merge request description

```markdown
## Summary
What changes and why (link the issue, if there is one).

## Tests
Tests added or changed, and what they prove.

## pre-pr.sh
<the summary printed at the end of scripts/pre-pr.sh>

## Notes
CHANGELOG/VERSION, schema or settings changes, AI assistance, anything the reviewer should know.
```
