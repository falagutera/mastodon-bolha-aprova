# Decisions

One short file per decision that would be expensive to change later: sign-in, the database,
grants, what runs where, what aprova does differently from the template
([open/base/go-app-template](https://gitlab.gutocarvalho.net/open/base/go-app-template)) and goweb.
Small choices that the code and its tests already explain don't need one.

- Name: `NNNN-short-title.md`, numbered in order. Never renumber.
- Copy [`0000-template.md`](0000-template.md). Keep it to one screen.
- A decision is never edited to say something else: write a new one that supersedes it and
  set the old one's status to `Superseded by NNNN`.
- Write it in the same commit as the change it explains, or before it.

| # | Decision |
|---|---|
| [0001](0001-record-decisions.md) | Record expensive decisions here |
| [0002](0002-own-mastodon-sign-in.md) | aprova's own Mastodon sign-in, not goweb auth |
| [0003](0003-postgresql-only-schema-by-owner.md) | PostgreSQL only, through pgx; `schema.sql` applied by the owner |
| [0004](0004-background-work-in-the-panel.md) | Background work as tickers inside the panel |
| [0005](0005-web-tokens-that-act.md) | Web tokens that can act (`requests:act`) |
| [0006](0006-own-notification-code.md) | aprova's own SMTP, Mattermost and DM code, not goweb notify |
| [0007](0007-config-yaml-first.md) | Every setting in `aprova.yaml`, over the environment for 0.x |
| [0008](0008-settings-only-in-the-file.md) | Settings only in `aprova.yaml`; the environment holds only secrets (supersedes 0007's fallback) |
