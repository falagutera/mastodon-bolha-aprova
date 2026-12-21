# 0006. aprova's own SMTP, Mattermost and DM code, not goweb notify

- Status: Accepted
- Date: 2026-12-21

## Context

The template's rule 9 is "notifications are not here": goweb `notify` with channels set on the
web, sent by the worker. aprova's messages are of two kinds. To applicants: welcome, question,
approval and rejection e-mails, whose Message-ID is recorded in `asked` in the same transaction
as the action, so a reply or a bounce read over IMAP finds its request (and the rejection is
always the standard text, rule 5). To the team: Mattermost digests per profile and Mastodon DMs
from the bot, to recipients chosen by role, each person able to turn them off.

## Decision

aprova keeps its own code: `notify.go` (SMTP, Mattermost, DMs), `inbox.go` (IMAP), `digest.go`
and `dmteam.go`. Channels are set in `aprova.yaml` and the environment, not on the web.

## Consequences

aprova owns the tests that keep e-mails and reasons out of notices and secrets out of errors
(rule 8 in AGENTS.md), and goweb notify's fixes do not reach it: notify follows a redirect
only on the channel's own host since goweb 0.26.0, while aprova's Mattermost post uses the
core's client (15 s timeout, Go's default redirects; the webhook comes from the operator's
config, not the web). Revisit for the team
notices (digests, escalations) when aprova has a worker; the applicant e-mails stay tied to the
request's transaction.
