---
name: pre-pr
description: Gets a change to this repository ready for a merge request. Runs scripts/pre-pr.sh (the same gates as our GitLab pipeline, in Docker) and fixes what fails, checks the diff against AGENTS.md's rules, does a guided security review of the diff (authorization/IDOR, input handling, secrets, injection, SSRF) with the owasp-security, security-audit and Trail of Bits semgrep skills when they are installed, and drafts the merge request description. Use when asked to "get this ready for a PR/MR", "check before I open the merge request", "run pre-pr", or before pushing a branch for review.
---

# pre-pr: get a change ready for a merge request

Work from the repository root. The change under review is the branch against `origin/main`
(`git fetch origin` first; with no remote, the uncommitted changes). Read `AGENTS.md` and
`CONTRIBUTING.md` before starting. Report each step's result to the person as you go; do not push,
open the merge request or touch anything outside this repository unless they ask.

## 1. Run the pipeline's gates

```sh
scripts/pre-pr.sh          # needs Docker; --quick while iterating, the full run at the end
```

- Fix every `FAIL`, then run it again until the result is `PASS`. A fix belongs to the change: never
  weaken a test, a gate or a scanner config to get green. If a gate fails on code the change didn't
  touch, stop and tell the person instead of fixing unrelated code.
- `INFO` findings are informative. Fix the real ones that the change introduced; for a false
  positive, annotate it in the code with the reason (`#nosec G… -- why`, `// nosemgrep: rule -- why`)
  only if the person agrees.
- Never run betterleaks or gitleaks with `-v`, `--validate` or `--validation` (in betterleaks 2,
  `-v` means validate: it sends what it found to the provider). Never print a secret you find: say
  where it is and ask the person to remove it and rotate it.
- Keep the summary the script prints at the end; it goes in the merge request.

## 2. Check the diff against AGENTS.md

`git diff origin/main...HEAD` (plus uncommitted changes). For each rule in AGENTS.md's rules
section, ask whether the change touches it; when it does, confirm the guarding test still covers
the new code, or add one. Also check:

- tests: new behaviour has a test that fails without the change;
- `CHANGELOG.md` and `VERSION` per AGENTS.md ("Releasing"); a schema or settings change says so in
  the changelog entry;
- the API contract (`openapi.yaml` or equivalent) changes with the routes, if the app has one;
- both languages for every new text, if the app has pages;
- English for code, comments and commit messages; no secrets, hostnames or tokens from someone's
  own setup.

## 3. Guided security review of the diff

Scanners don't see authorization, so this step reads the code. Limit it to the diff and the code it
calls. For each item, note "not touched", "checked: why it is fine" or a finding with file:line.

- **Authorization / IDOR**: every new route or action checks who is asking, on the server, through
  the app's existing helpers (AGENTS.md names them); ids from the URL or body are loaded through
  the scoped loader, never used raw; the API follows the same rules as the pages; tokens and
  sessions cannot stand in for each other.
- **Input handling**: size limits, types and allowed values are checked; output is escaped by the
  template engine; no inline script or style; user text cannot mention people or inject markup
  into e-mails, DMs or chat messages.
- **Secrets**: nothing secret in code, tests, fixtures, logs, error messages or the changelog;
  config comes from the environment or the config file.
- **Injection**: SQL only with placeholders; no shell (`exec.Command` with fixed arguments, no
  `sh -c` on input); paths from input are cleaned and kept inside their directory.
- **SSRF and outbound calls**: URLs built from input are limited to the hosts the app expects
  (https only), with the app's HTTP client (timeouts) and bounded response reads; redirects and
  pagination stay on the same host.
- **Abuse**: rate limits, quotas and timeouts still hold for the new path.

When these skills are installed, use them on the diff (not a full-repository audit):

- `owasp-security`: ask for a review of the diff against OWASP Top 10:2025 / ASVS 5.0.
- `security-audit`: ask for a *focused* review of the changed code, not its full audit workflow.
- `semgrep` (Trail of Bits, may be installed as `tob-semgrep`): a Semgrep scan with the rulesets
  it proposes for Go, limited to the changed files; it asks before running.

If one is missing, say so and continue with the checklist above. They are not part of this
repository; to install them from their upstream sources:

```text
# owasp-security (agamm/claude-code-owasp, MIT), as a Claude Code plugin
/plugin marketplace add agamm/claude-code-owasp
/plugin install owasp-security@agamm
# or as a plain skill:  npx degit agamm/claude-code-owasp/.claude/skills/owasp-security ~/.claude/skills/owasp-security

# security-audit (cloudflare/security-audit-skill, MIT), with the Skills CLI
npx skills add https://github.com/cloudflare/security-audit-skill --skill security-audit --global

# Trail of Bits skills (trailofbits/skills, CC-BY-SA-4.0); semgrep is in the static-analysis plugin
/plugin marketplace add trailofbits/skills
/plugin install static-analysis@trailofbits
```

Read-only mirrors of the three repositories, if GitHub is unreachable:
`https://gitlab.gutocarvalho.net/open/mirror/claude-code-owasp`, `.../security-audit-skill`,
`.../trailofbits-skills`.

A finding the change introduced gets fixed (with a test) before the merge request. A finding in
code the change didn't touch: describe it to the person and suggest reporting it privately to
contato@gutocarvalho.net, never in a public issue or merge request.

## 4. Draft the merge request description

Use the outline in CONTRIBUTING.md:

```markdown
## Summary
What changes and why (link the issue, if there is one).

## Tests
Tests added or changed, and what they prove.

## pre-pr.sh
<the summary printed at the end of the last full run of scripts/pre-pr.sh>

## Notes
CHANGELOG/VERSION, schema or settings changes, the security review (what was checked, what was
found and fixed), and that an AI agent helped.
```

Show the draft to the person. They open the merge request and remain responsible for the change.
