# Changelog

All notable changes to aprova. Versions follow [SemVer](https://semver.org/); images are
published as `registry.gutocarvalho.net/images/aprova:<version>-<build>`.

## 0.32.0 — 2026-12-22

### Added
- `/metrics` for Prometheus (requests by route, whether the database answers), on a port of its own:
  `metrics.listen` in `aprova.yaml`, off when left out.

### Changed
- The log is one JSON object per line, plain text on a terminal.

## 0.31.0 — 2026-12-22

### Added
- `/livez` and `/readyz`, for Kubernetes: the first says the process answers, the second that it
  can take requests (its database answers and it is not stopping). `/healthz` still answers 503 when the database is down.

### Fixed
- Stopping or updating the app no longer cuts the requests it was still answering.

## 0.30.0 — 2026-12-22

The files follow the template's decision 0004 (one name per app). Nothing in the code changes:
`APROVA_CONFIG` has no default, the prefix stays `APROVA_`, and a Kubernetes install already reads
`/config/aprova.yaml`.

- `aprova.example.yaml` is now `config.example.yaml` (back to the template's name), copied to
  `config/aprova.yaml`.
- `.env.example` is now `panel.env.example`: the panel's secrets and its database variables. A new,
  short `.env.example` holds only what the bundled compose needs (`APROVA_DB_PASSWORD`,
  `POSTGRES_SUPERUSER_PASSWORD`, `APROVA_IMAGE`, `APROVA_DB_NAME`), so the Postgres superuser
  password no longer reaches the aprova container.
- `docker-compose.yml` reads `panel.env`, sets `APROVA_CONFIG=/config/aprova.yaml`, `APROVA_DB_HOST`,
  `APROVA_DB_NAME` and `APROVA_DB_PASSWORD` itself, and mounts the folder `./config` read-only at
  `/config` instead of the single file `./aprova.yaml` (an editor that saves by renaming is now seen
  by the 30-second reload).
- README and AGENTS name the layout: on a Docker host `/etc/aprova/config/aprova.yaml` mounted as a
  folder at `/config`, the secrets in `/etc/aprova/panel.env`, the container `aprova`.
- No schema change.

### Upgrading

- **Kubernetes:** nothing to do. The ConfigMap is mounted as a folder at `/config` and
  `APROVA_CONFIG=/config/aprova.yaml` already.
- **The bundled compose:** `mkdir -p config && mv aprova.yaml config/aprova.yaml`, then split `.env`:
  keep `APROVA_DB_PASSWORD`, `POSTGRES_SUPERUSER_PASSWORD` (and `APROVA_IMAGE`, `APROVA_DB_NAME` if
  set) in `.env`, move everything else to `panel.env` (see `panel.env.example`), and you may drop
  `APROVA_CONFIG` and `APROVA_DB_HOST` from it (the compose sets them). `docker compose up -d`.
  The database and its data are untouched.

## 0.29.0 — 2026-12-21

### Breaking

- **The settings come only from `aprova.yaml`** (decision 0008, superseding 0007's fallback). `trusted_proxies`, `smtp` (`host`, `port`, `tls`, `user`) and `imap` (`host`, `port`, `user`) no longer fall back to their variables: a key the file leaves out takes its default (no SMTP or IMAP host, ports 587 and 993, `starttls`, no trusted proxy).
- **A former setting variable in the environment stops the start:** `APROVA_TRUSTED_PROXIES`, `APROVA_SMTP_HOST`, `APROVA_SMTP_PORT`, `APROVA_SMTP_TLS`, `APROVA_SMTP_USER`, `APROVA_IMAP_HOST`, `APROVA_IMAP_PORT` or `APROVA_IMAP_USER`, set and not empty. The error names each one and the key that replaces it (`APROVA_SMTP_HOST (now smtp.host)`), never the value. The check runs before the file, so not even the last good copy from the database starts with one of them set.
- The environment holds only `APROVA_LISTEN`, `APROVA_CONFIG`, `APROVA_DB_*`, `APROVA_CLIENT_ID`, `APROVA_CLIENT_SECRET`, `APROVA_ENCRYPTION_KEY` and the other secrets, under their default names (`APROVA_SMTP_PASSWORD`, `APROVA_IMAP_PASSWORD`, `APROVA_TEAM_CHAT`, `APROVA_HIBP_KEY`, `APROVA_ABUSEIPDB_KEY`, `APROVA_CLEANTALK_KEY`) or the names a `*_env` key chooses. Those rules are unchanged.
- The start log no longer has the "still read from the environment" line; "from the file:" still lists the keys the file sets.
- No schema change.

### Upgrading

- **Move any former setting variable into the file first**, as in 0.28.0's "Adopting the file": `APROVA_TRUSTED_PROXIES` as the list `trusted_proxies`, `APROVA_SMTP_*` as `smtp.host`/`port` (a number)/`tls`/`user`, `APROVA_IMAP_*` as `imap.host`/`port`/`user`. Then remove the variables (plain `env` entries and any key of an `envFrom` Secret or ConfigMap). 0.28.0 runs fine on that, so do it before deploying 0.29.0.
- An install that already did 0.28.0's adoption needs nothing: its Deployment sets only `APROVA_CONFIG`, `APROVA_DB_HOST`, `APROVA_DB_PORT` and the Secret with the secrets.
- A pod that refuses to start logs `config: the environment sets APROVA_… (now …)`: move that one and roll out again.
- Rolling back to 0.28.0 needs no change: it reads the same file.

## 0.28.0 — 2026-12-21

- **Every setting can be in `aprova.yaml`** (decision 0007). New keys: `trusted_proxies`, `smtp` (`host`, `port`, `tls`, `user`) and `imap` (`host`, `port`, `user`), each standing for its `APROVA_*` variable. A key the file sets wins; the variable still counts when the file leaves the key out (until 1.0), and the start log lists those. Nothing changes for a file and environment that worked on 0.27.0.
- **Secrets stay in the environment.** `smtp.password_env`, `imap.password_env`, `team_chat_env` and `lookups.hibp_key_env` / `abuseipdb_key_env` / `cleantalk_key_env` may name another variable for one, outside `APROVA_*` and not shared. The database (`APROVA_DB_*`), `APROVA_LISTEN`, `APROVA_CLIENT_ID`, `APROVA_CLIENT_SECRET` and `APROVA_ENCRYPTION_KEY` are variables only.
- **A module's credential can no longer name one of aprova's own variables** (`token_env: APROVA_ENCRYPTION_KEY` would send the key to that app); two services may still share a token, as the digest and the DM lookup do.
- **aprova reads the file again every 30 seconds.** `lang` and `config_source` change at once; any other change is logged as `restart to apply <keys>`. A file that doesn't load is refused, the reason logged, and the last good one stays, also across a restart.
- **Errors name the key, never the value:** a value quoted in an error reads "a value", and a second YAML document in the file is refused.
- `config.example.yaml` is now `aprova.example.yaml` and sets every key.
- **Apply `schema.sql` as the database owner before starting this version.** It adds `confkit_last_good` (one row, the last good file; no secret) with `SELECT, INSERT, UPDATE` for `aprova`. Safe to run again. Without it 0.28.0 still starts, but keeps no copy, and the log says so at every start.

### Adopting the file

- **First the file.** In k8s-config `apps/aprova/configmap.yaml`, add to `aprova.yaml` (top level) the values the Deployment's plain `env` entries hold today: `APROVA_TRUSTED_PROXIES` as the list `trusted_proxies` (one CIDR per entry), `APROVA_SMTP_HOST`, `APROVA_SMTP_PORT`, `APROVA_SMTP_TLS`, `APROVA_SMTP_USER` as `smtp.host`, `smtp.port` (a number), `smtp.tls`, `smtp.user`, and `APROVA_IMAP_HOST`, `APROVA_IMAP_USER` as `imap.host`, `imap.user`. Roll it out and check a pod's log for `config: from the file: trusted_proxies, smtp.host, smtp.port, smtp.tls, smtp.user, imap.host, imap.user`.
- **Then the environment.** In `apps/aprova/deployment.yaml`, drop those seven `env` entries. Not before the file: a pod that starts without them and without the keys runs with no SMTP host and no trusted proxies, and no error says so. Afterwards the start log no longer has a "still read from the environment" line.
- **Keep** `APROVA_CONFIG` (`/config/aprova.yaml`), `APROVA_DB_HOST`, `APROVA_DB_PORT` and `envFrom` the `aprova-env` Secret as they are: the passwords, tokens and keys stay there, under the names the file already uses.
- The ConfigMap is already mounted as a directory (`/config`, no `subPath`), so later edits reach the pods without a restart; only `lang` and `config_source` apply that way, and the log names the keys that need a rollout.
- **Rolling back to 0.27.0:** it refuses a file with the new keys (unknown fields), so put the `env` entries back and remove the keys from the ConfigMap first. The `confkit_last_good` table can stay.
- Order: apply `schema.sql` as the owner, deploy 0.28.0 with today's ConfigMap and Deployment (nothing changes), then the two steps above.

## 0.27.0 — 2026-12-21

- **The queue and the decision log come a page at a time.** The panel shows 50 rows per page with "← Previous · Showing 51–100 of 230 · page 2 of 5 · Next →" under the list (pills, both languages). The queue's links keep the profile tab and the status filter; the cards on top and each service's "N pending" still count the whole queue, and a service whose requests are all on other pages says so on page 1. A page number past the end (the queue shrank while the tab was open) shows the last page. The log used to stop at the latest 300 entries; now every entry is reachable.
- **API: `GET /api/v1/queue`, `/search` and `/audit` take `?limit=` (1–200, default 50) and `?offset=`** and answer `total`, `limit` and `offset` next to `profiles`, `requests` and `entries`, which keep their names and shapes; each service in the queue gains `total`. Out of range is `400 bad_parameter`.
- **Changed for API clients:** without `limit`, `/queue` returns the first 50 requests (it returned all) and `/audit` the latest 50 (it returned 300, and the most a page holds is 200); read on with `offset` until it reaches `total`. The queue's `counts` are still over all of it. An empty `/search` or `/audit` answers `[]`, not `null`.
- Requests created in the same second are ordered by id too, so a page keeps the same rows from one view to the next.
- No schema change (the log's paging uses the existing `audit_log_profile` index); no configuration change.

## 0.26.2 — 2026-12-21

- **A crash in one request no longer takes the panel down with it.** The request gets the error page ("Something failed on our side"), or `{"error": "internal"}` on the API, and the details stay in the log. A crash in the background work (session sweep, IMAP, welcome e-mails, unanswered requests, digests) is logged and that piece runs again the next minute; before, it stopped the process.
- **API tokens last 1, 7 or 30 days**, the lifetimes every app of ours offers; 14 days is no longer listed. Tokens already made keep their date.
- Every response also says `X-Frame-Options: DENY`, `Cross-Origin-Opener-Policy: same-origin` and a `Permissions-Policy` that turns off camera, microphone and location. The bolha-bar keeps working.
- The panel reads at most 64 KiB of request headers and the agent 16 KiB (Go's default was 1 MiB); the agent closes idle connections after a minute.
- Built on goweb 0.28.0, now at `open/base/goweb`. No schema change; no configuration change.

## 0.26.1 — 2026-12-20

- **A role name with a colon counts for nothing on any instance** (0.26.0 refused it only on the primary). An admin of a sign-in instance could name a role `x:Admin`; it now never matches a qualified role, so no (instance, role) pair can pose as another. `sign_in` URLs must have a plain host name. No schema change beyond 0.26.0; use this version, not 0.26.0.

## 0.26.0 — 2026-12-20

- **Apply `schema.sql` as the database owner right before starting this version.** It adds `sessions.instance`, `reviews.reviewer_instance`, `comments.author_instance` and `audit_log.actor_instance` (existing rows are the primary instance's), and the vote key becomes one vote per account *per instance* per round. Safe to run again. Between applying it and the new version running, votes from the old version fail; apply it right before the rollout.
- **Sign in from more than one Mastodon instance.** `instance:` stays the primary; `sign_in:` lists more instances, each with its own OAuth app (`client_id_env`, `client_secret_env`) and the same redirect URI, `<base_url>/auth/callback`: the sealed sign-in state says which instance the code is from, so nobody can switch instances in the middle (an `iss` from another instance is refused too). The login page has one button per instance ("Sign in with …").
- **Roles of another instance are named with its host**, e.g. `jornalismo.social:Admin`; bare names stay roles on the primary. Someone signed in elsewhere sees and acts on a profile only through such a role, so a role named `Sábios` on another instance opens nothing. The role is checked every minute on the person's own instance.
- **Identity carries the instance everywhere** (sessions, API tokens, votes, comments, the log): account 5 on two instances is two people, and each counts toward the quorum. People from another instance show as `user@host`; `GET /api/v1/me` gains `instance`.
- `auth: moderator` works on any sign-in instance, only for people signed in there: the config refuses a profile that mixes such a service with roles of another instance. The bot's DMs and their on/off preference are for primary accounts only.
- Sign-in on an instance asks for the admin scopes only where an `auth: moderator` service lives; elsewhere just `profile`.

## 0.25.2 — 2026-12-20

- goweb v0.26.0 (tokens and notify hardening in goweb; aprova uses neither path, so nothing changes in its behaviour). No schema change, no new setting.
- bolha.photos left aprova's bolha profile: its sign-up is only through the bolha.us account now (deployment config, not code).

## 0.25.1 — 2026-12-20

goweb v0.25.0. No schema change and no new setting.

- **The lookups skip more addresses that are not on the public internet:** CGNAT (100.64.0.0/10), benchmarking (198.18.0.0/15), reserved, documentation and IETF ranges, and on IPv6 NAT64, 6to4, Teredo and anything outside 2000::/3. A sign-up from such an address gets no origin, "same IP" count or reputation card; the e-mail checks still run. The site check of the e-mail's domain refuses to dial them too.
- aprova keeps its own sessions in PostgreSQL (sign-out already ends them on the server), so goweb's new session revocation changes nothing here.

## 0.25.0 — 2026-12-20

- **Apply `schema.sql` as the database owner before starting this version, and once more after it is running.** It adds `sessions.scopes` and `audit_log.via`, turns tokens made on the old `/api-token` page into listed API tokens, and gives every existing API token `read` and `requests:act`. The second run catches tokens the old version made during the rollout.
- **API tokens have scopes, and they are enforced.** A token always reads (`read`); it votes, decides, escalates, answers and comments only if you tick `requests:act` when making it on `/api-docs`. Every `POST` and `PATCH` route checks it and answers 403 `forbidden` without it. The list on `/api-docs` shows each token's scopes. **Tokens made before 0.25.0 keep `read` and `requests:act`**, so no integration stops; make a read-only token for anything that only reads, and revoke the old one.
- **Tokens made before 0.24.0** (on the old `/api-token` page) now show on `/api-docs` as "old token" and can be revoked; they count toward the 10 tokens. A bearer token only finds API tokens, and a browser cookie only browser sessions.
- **Request ids must be canonical.** Mastodon, GitLab and Lemmy read `0123` as account 123, while aprova keeps a request's votes and escalation under the id it was given, so a moderator could decide an escalated sign-up through such an alias. Every module refuses ids with a leading zero (the agent protocol too), and aprova refuses an answer from the app about another account.
- **The sign-in is rate-limited per client IP:** `/login` and `/auth/callback` take a burst of 20 requests, then one every 15 seconds, and answer 429 past that, so nobody can make aprova flood the instance's `/oauth/token`. Behind a proxy, set **`APROVA_TRUSTED_PROXIES`** (e.g. `10.42.0.0/16`) so the limit counts each client, not the proxy.
- **Questions to the applicant go out after they are saved.** If the e-mail fails, aprova no longer waits for an answer (so the unanswered deadline can't reject someone who was never asked), says so, and logs it.
- Comments, reasons and answers refuse control characters other than newline and tab (`bad_text`), on the pages and in the API.
- **The log shows actions taken with an API token** (`via`: `api:<token id>`, the id `/api-docs` lists), on the log page and in `GET /api/v1/audit`.
- The API page no longer says signing out on the instance ends a token: it doesn't. To end one, revoke it on `/api-docs`, or revoke aprova under Preferences → Authorized apps on the instance.

## 0.24.1 — 2026-12-20

- **The API page reads better** (goweb v0.23.1, open/gcn/ui 0.5.0): the routes legend is its own card (methods and scope, with `public`), scopes and errors have color (each scope with a short name and a read or write tag, each error colored by family, the error body as a real example), the examples are syntax-highlighted on the server, and the errors card follows the page's language.

## 0.24.0 — 2026-12-20

- **Apply `schema.sql` as the database owner before upgrading**: the sessions table gets `kind`, `name`, `created` and `last_used` (API tokens made before this version still work until they end, but don't show in the list).
- **The API follows goweb's API standard**, without breaking clients: the contract at `/api/v1/openapi.json` (public, checked against the routes by a test), `GET /api/v1/health`, `version` in every answer, errors as `{"error", "message"}` with the same codes as before, and a JSON 404/405 for unknown paths under `/api/` (behind the token).
- **The API page is `/api-docs`**, in the look every app shares (goweb apidocs): the docs are always there, signed in or not, so someone who already has a token can read them again; signed in, the same page makes (with a name), lists (made, ends, last use) and revokes your own tokens (1, 7, 14 or 30 days, up to 10 live). API is in the menu; `/api-token` redirects to it.
- The look follows open/gcn/ui 0.4.1: the Ubuntu font of the Bolha UI, served by aprova itself (`font-src 'self'`).

## 0.23.0 — 2026-12-20

- **"How it works" shows the e-mails the applicant gets.** Under each profile, a box per message (on sign-up, when we approve, when we reject) says whether it is sent and shows its subject and text as the config has them, with the template variables, plus the keys that change it (`profiles.<id>.mail.welcome_subject`, `…_body`) and, when it is off, the key that turns it on. A part left empty in the config shows aprova's built-in text, and says so.
- **`config_source`** (optional, top level): where moderators change the config, a label or an https link, shown in that box. Default: the path of the file aprova read.

## 0.22.0 — 2026-12-19

- A **Domain** card on the page of a pending request, with `lookups.domains: [iptools]`: the e-mail's domain, its registration (date, age, registrar, statuses, abuse contact, asked by iptools at the registry), where it is hosted and whether a site answers on it. "Not registered" only when the registry says so. Big e-mail providers are not looked up. The idea and first version are Victor's (MR !1).
- The lookups (where it came from, e-mail history, reputation) moved to goweb's `lookup` package, shared with ajuda; nothing changes on the page or in the config.

## 0.21.0 — 2026-12-19

- **The queue looks like the other bolha dashboards (vigia, ajuda).** The header shows who is signed in with the role as a badge, next to Queue, Log, Release notes and Sign out. The queue has one button per profile (`/queue?p=<id>`, kept with the filter; none when the role sees one profile), cards that count pending sign-ups as All, New, In review, Waiting for answer and Escalated (each card is the filter it names), and one table per service, under a line with its color and how many are pending: account with e-mail and reason, failed checks, state with votes, and how long ago it arrived.
- The bot's direct messages switch, the API token, "How it works" and the team chat moved to one line under the title.
- Rejecting in bulk works as before: tick rows in the service's table, then open the bulk reject under it.

## 0.20.0 — 2026-11-27

- **"How it works" has one tab per profile.** Instead of every profile in one long list, the page shows a tab for each profile the role can see (with its number of services) and one profile at a time; `/how-it-works?profile=<id>` opens a tab directly, so it can be linked. A role that sees one profile gets no tabs. Plain links, no script.
- The profile's services show as tags under its name.
- Texts: one service now reads in the singular ("gitlab also sends its own welcome e-mail"), and the "E-mail not delivered" line lost its dash.

## 0.19.1 — 2026-11-24

- **Lemmy: a rejected request leaves the list.** Rejecting purges the applicant, and Lemmy keeps the purged person (deleted and banned) with its application still undecided, so the request stayed in the queue after the rejection. An application whose account is deleted now counts as decided; rejecting it again does nothing.

## 0.19.0 — 2026-11-22

- **CleanTalk in the Reputation card:** `cleantalk` in `lookups.reputation` (key in `APROVA_CLEANTALK_KEY`, from the Block Lists / spam check plan) checks the IP and the e-mail's SHA-256, never the address. It adds the network type (hosting, paid VPN, public proxy, Tor) and marks throwaway e-mail services.
- **Unavailable sources never break the page:** any lookup that fails (outage, rate limit, a paid plan unpaid or expired, an unexpected answer) shows as "unavailable right now" on its card and source pill; the rest of the page and the other sources are unaffected. When a paid provider turns its key down, the log says so, at most once an hour per provider.

## 0.18.0 — 2026-11-22

- **API tokens last as long as you pick:** 1, 7, 14 or 30 days, instead of 8 hours. The token page asks first and shows the expiry date with the token. The role is still checked on the instance every minute, so signing out there or losing the role ends a token sooner.

## 0.17.0 — 2026-11-22

- **New option `lookups.reputation`:** a "Reputation" card on the request page says whether the sign-up IP and the e-mail were reported to spam and abuse databases: StopForumSpam (`sfs`, no key; the IP and the e-mail's MD5, never the address itself) and AbuseIPDB (`abuseipdb`, IP only, key in `APROVA_ABUSEIPDB_KEY`). Each line gives the number of reports, the provider's confidence, the date of the last one, and, for the IP, its use (e.g. data center) and whether it is a Tor exit. It is context, never a check: home and mobile IPs are shared, so a report may be about someone else. Sources show with the same ✓/⚠/– pills; without the key, abuseipdb shows as off.

## 0.16.1 — 2026-11-22

- The "where it came from" and "e-mail history" cards list their sources with a status pill: ✓ answered, ⚠ didn't answer, – off (a breach provider listed without its API key). Labels and values sit side by side, so the cards take half the height.

## 0.16.0 — 2026-11-22

- **Where the sign-up came from:** on Mastodon services, the request page shows the sign-up IP and how many other accounts the instance saw at it, by status (suspended, disabled, limited, pending, active), with a link to the instance's admin search. Counts only: aprova never shows who the other accounts are. A new alert, "IP used by accounts the instance acted against", is shown when one of them was suspended, disabled or limited; it never blocks the quorum.
- **New option `lookups.ip_info`:** the place, network (ASN) and reverse DNS of the IP, from an ip-info service such as ip.gutocarvalho.net.
- **New option `lookups.breaches`:** the e-mail's history in public breaches, from Have I Been Pwned (`hibp`, key in `APROVA_HIBP_KEY`) and XposedOrNot (`xon`). Shown as context: an address in old breaches is old and real.
- Lookups run only on the page of a pending request, in parallel and within 3 seconds, and are kept in memory for a day; aprova still stores no IP addresses. Both options are off by default.

## 0.15.0 — 2026-11-18

- **New option, off by default: `review.reject_unanswered_hours`.** When a question to the applicant has had no answer for that many hours, aprova rejects the request on its own and sends the standard rejection e-mail; the team sees the reason ("no answer to the question within N hours") on the request. The "How it works" page shows the rule.
- **New option `act_token_env` for `auth: moderator` services:** a service-account token (admin:read:accounts, admin:write:accounts) that aprova uses only for its own decisions, the answer deadline and `auto_reject_on_bounce`. Without it, those skip the service, as before.

## 0.14.2 — 2026-11-18

- The welcome e-mail is no longer skipped because the team commented on the request. Only a review or an e-mail already sent to the applicant count now: comments are internal, and when the mail server refused us for a while, a comment left in the meantime meant the person never got the welcome. Requests from the last 72 hours that missed it get it on the next pass.

## 0.14.1 — 2026-11-12

- The API token page now explains how to use the token: the endpoints, the actions and what each one needs, and copy-ready examples with your token (list the queue, open a request, vote to approve or reject), plus a link to the full reference.
- README: the API section documents getting a token, every endpoint (including editing your own comment), the actions and who may use them, the results, the error codes and examples.

## 0.14.0 — 2026-11-09

- The bolha.io look: every page follows the shared stylesheet of the bolha apps (light and dark, header with the PT · EN switch, cards, pills, standard footer), with system fonts instead of the bundled web fonts.
- The sections (queue, log, how it works, team chat, API token) and the queue filters are pills; the one you are on is highlighted. Release notes and sign out moved to the top right.
- Status labels, comments and alerts use the shared colors, so they read the same in light and dark. Behavior is unchanged.

## 0.13.1 — 2026-11-09

- The comment edit redirect is annotated for gosec (G710, open redirect): the target is always a `/r/` path on this host, with the service from the config and the id path-escaped, so it can't leave the site. No behavior change.

## 0.13.0 — 2026-11-09

Two matching votes decide, in either direction.

- The reject quorum is now the profile's `review.quorum`, the same number that approves, instead of a fixed 3. With a panel of three, two matching votes are already a majority and the third can't change the outcome, so the request no longer waits for it.
- `review.quorum` defaults to 2 (was 3). A single reject still blocks an automatic approval, and approve and reject in the same round still go to `on_conflict`.
- The "How it works" page shows the new numbers on its own (it reads the running config).

## 0.12.2 — 2026-11-08

- The bolha menu (the floating “● bolha” button with the other services) now works on these pages: the security policy allows the menu's script, served from this same site, and nothing else.

## 0.12.1 — 2026-11-07

- Queue page: the bot DM notice and its button sit on their own row, instead of overlapping the flash message and the filters.
- Stylesheet links carry the version (`?v=`), so a new release isn't hidden behind a cached stylesheet.

## 0.12.0 — 2026-11-07

The bot's direct messages, ready for a real team.

- `mastodon_dm.recipient_role_ids` / `escalation_role_ids`: every active local account holding one of those roles on the instance gets the digest / the escalations, besides any names in `recipients`. Looked up through the admin API with `lookup_token_env` (a token with `admin:read:accounts`, such as the `digest_token_env` one), at most every 30 minutes; a failed lookup keeps the last good list. Someone who joins the team gets the messages with no config change.
- `mastodon_dm.digest_hours`: the digest DM goes out once in each of those hours (in `timezone`), and only when something is waiting, instead of every time the queue changes. Without it, nothing changes. Mattermost keeps posting on changes.

## 0.11.1 — 2026-11-07

Hardening from the updated linters (gosec, semgrep).

- The image runs as the distroless non-root user (`USER 65532:65532`).
- `-healthcheck` (aprova and aprova-agent) takes only the port from the listen address and always asks 127.0.0.1, with a timeout; a listen address like `0.0.0.0:8080` now works too.
- The agent writes its recipe file read-only for its own user (0400) inside its private temporary directory, through `os.Root`.
- Form handlers read the form the `action` wrapper already parsed under its 64 KiB limit (`r.PostForm`), instead of `PostFormValue`.
- The remaining gosec and semgrep warnings (operator-set config path, interpreter and `-install` target) are annotated with the reason.

## 0.11.0 — 2026-11-07

- Approval e-mail (`mail.approve`, off by default): once a request is approved, by a moderator or by the quorum, aprova e-mails the person besides whatever the app sends — where to sign in, and whatever the profile wants to add (rules, code of conduct, the community's other services). Texts with `approve_subject` / `approve_body`; new field `{{.URL}}`, the service's address (`public_url` when `url` is internal, as for an agent; the config refuses an approval e-mail that would link to a non-https address). Logged as `approve_mail`; a failure doesn't undo the approval.
- The "How it works" page says when the approval e-mail is on.

## 0.10.0 — 2026-11-07

- The rejection e-mail is always aprova's: every rejection (by a moderator or by the reject quorum) sends the standard message, configurable with `reject_subject` / `reject_body`, never the reason.
- lemmy and gitlab now reject silently: Lemmy purges the applicant instead of denying (deny always e-mails), GitLab deletes the pending user instead of `POST /reject` (which e-mails). Both check the request is still pending right before; Lemmy never purges an accepted or admin account, GitLab deletes without `hard_delete`.
- The "How it works" page says what the applicant gets on rejection and on approval (which apps send their own welcome, which send nothing).

## 0.9.2 — 2026-11-07

- `internal_routes`: requests for a public host (e.g. the sign-in instance) can go straight to a URL inside the cluster, with the public Host and `X-Forwarded-Proto: https`, instead of out and back in through the edge proxy and WAF — a burst of fake logins can no longer get the panel's egress IP banned there.

## 0.9.1 — 2026-11-06

- Times in the panel (requests, discussion, log) are shown in the configured `timezone` (default America/Sao_Paulo) instead of UTC; the footer says which zone.

## 0.9.0 — 2026-11-06

- Welcome e-mail (`mail.welcome`, off by default): every new request gets an e-mail right away, in Portuguese and English, asking who the person is, what they do and what they will post. It shows as the first item of the discussion, the reply is attached to the request, and a bounce flags it "e-mail not delivered". Texts configurable with `welcome_subject` / `welcome_body`.
- "How it works" page in the top menu: the automatic approval and rejection rules (three reviews), blocks, escalation and rounds, per profile, read from the running config.

## 0.8.3 — 2026-11-06

- Release notes now come from `CHANGELOG.md` in the repo (shared [relnotes](https://gitlab.gutocarvalho.net/open/gcn/relnotes) package), and are also served as `/release-notes.json`.

## 0.8.2 — 2026-11-06

- Release notes page, reached from the top menu.
- Optional team-chat link (env APROVA_TEAM_CHAT) shown in the panel to signed-in moderators only — kept out of the config file so a public repo never carries the invite.

## 0.8.0 — 2026-11-05

- Bounce detection: when the question e-mail to an applicant is undeliverable, the request is flagged "e-mail not delivered", so a fake sign-up is easy to reject. Optional auto_reject_on_bounce rejects it on its own.

## 0.7.2 — 2026-11-05

- Forgejo reject: purge only an account that never signed in; one that did is deleted without purge, so an established account that owns content is protected rather than erased.

## 0.7.1 — 2026-11-05

- Forgejo reject now deletes a pending account even if it signed in before approval — bots that log in first can finally be rejected from the panel.

## 0.7.0 — 2026-11-05

- A reject quorum, and the approval quorum raised to three.

## 0.6.4 — 2026-11-05

- Security fixes: API-token replay and NUL-byte reply poisoning.

## 0.6.3 — 2026-11-05

- Skip the reason check for apps whose sign-up form has no reason field.

## 0.6.2 — 2026-11-04

- The discussion is split by round.

## 0.6.1 — 2026-11-04

- Approve: the note is internal, required only after a reject or a failed check.

## 0.6.0 — 2026-11-04

- WriteFreely module, approving through the approval patch's registrations API.

## 0.5.0 — 2026-11-03

- Lemmy, PeerTube and Forgejo modules; BookWyrm and Friendica agent recipes.

## 0.4.0 — 2026-11-03

- Applicants' answers are read from the reply-to mailbox and attached on their own.

## 0.3.0 — 2026-11-03

- Review and question in separate boxes; authors fix their own comments.

## 0.2.0 — 2026-11-03

- Agent module and aprova-agent, with a Pixelfed recipe for apps without an API.

## 0.1.0 — 2026-11-03

- Sign-up approval panel with the Mastodon and GitLab modules.
