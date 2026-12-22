# 0008. Settings only in aprova.yaml; the environment holds only secrets

- Status: Accepted
- Date: 2026-12-21
- Supersedes: the environment fallback of [0007](0007-config-yaml-first.md)

## Context

0007 (0.28.0) put every setting in `aprova.yaml` but let the environment fill `trusted_proxies`,
`smtp.{host,port,tls,user}` and `imap.{host,port,user}` when the file left them out, "until 1.0".
Production moved those values into its ConfigMap and dropped the plain `env` entries the same
day; its Deployment now sets only `APROVA_CONFIG`, `APROVA_DB_HOST`, `APROVA_DB_PORT` and
`envFrom` the `aprova-env` Secret, whose keys are all secrets. Two places for one setting means a
reader can't tell from the file what runs, and the owner decided the environment is for secrets
(and where aprova runs) only. 0.x allows the break now.

## Decision

- **The settings come only from the file.** A key the file leaves out takes its default (no SMTP
  host, port 587, `starttls`, no IMAP host, port 993, no trusted proxy), never a variable.
- **A former setting variable refuses the start**: `APROVA_TRUSTED_PROXIES`,
  `APROVA_SMTP_HOST`, `APROVA_SMTP_PORT`, `APROVA_SMTP_TLS`, `APROVA_SMTP_USER`,
  `APROVA_IMAP_HOST`, `APROVA_IMAP_PORT`, `APROVA_IMAP_USER` set (non-empty) in the
  environment is an error naming each variable and the key that replaces it, never the value.
  Ignoring it silently would start a pod without mail or proxies that its operator thinks it has.
  The check runs before the file is read, so not even the last good copy starts with one set.
- **The environment keeps** `APROVA_LISTEN`, `APROVA_CONFIG`, `APROVA_DB_*` (host, port, user,
  password, name, sslmode: the last good copy lives in that database), `APROVA_CLIENT_ID`,
  `APROVA_CLIENT_SECRET`, `APROVA_ENCRYPTION_KEY`, the other secrets under their default names
  (`APROVA_SMTP_PASSWORD`, `APROVA_IMAP_PASSWORD`, `APROVA_TEAM_CHAT`, the lookup keys) and the
  names any `*_env` key chooses. 0007's rules for those names are unchanged.

## Consequences

- An install still setting the former variables must move them to the file before upgrading
  (CHANGELOG 0.29.0, "Upgrading"); the error says which.
- 0007's "at 1.0: drop the variables the file replaces" is done.
- A new setting goes only in the file; `fileKeys` lists a key that stands for a former variable
  (refused in the environment) or a secret's default name.
