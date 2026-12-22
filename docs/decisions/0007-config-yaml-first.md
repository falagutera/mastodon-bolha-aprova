# 0007. Every setting in aprova.yaml, over the environment for 0.x

- Status: Accepted; the environment fallback superseded by [0008](0008-settings-only-in-the-file.md) (0.29.0)
- Date: 2026-12-21

## Context

The template's rule 2 (goweb 0011) is YAML first: the settings in one file the pipeline writes,
decoded strictly and read again while the app runs, with the environment holding only where the
app runs and its secrets. aprova always had a file (`APROVA_CONFIG`, required): the instance, the
services, the profiles and their texts. But the mail servers, the proxies and the lookup keys were
variables only, so production sets nine plain `env` entries in its Deployment besides the Secret.
The file was read once, at start. ajuda (its 0010) and vigia (its 0009) made the same move this
wave. 0.28.0 must start unchanged on production's file and environment.

## Decision

- **New keys in the same file**, each standing for one `APROVA_*` variable: `trusted_proxies`,
  `smtp.{host,port,tls,user}`, `imap.{host,port,user}`. They go through the checks the variables
  always did (the file in front of `getenv` in `ParseConfig`). A key the file sets wins; the
  environment fills what it leaves out until 1.0, and the start log lists what still comes from
  there. The whole file is decoded strictly with goweb confkit (unknown keys, a second document
  refused), and an error names the key, never a value (quoted values read "a value").
- **Secrets stay in variables.** Fixed: `APROVA_CLIENT_ID`, `APROVA_CLIENT_SECRET`,
  `APROVA_ENCRYPTION_KEY`, and the database, `APROVA_DB_*` (the last good copy lives in it, so it
  is opened before the file is read). `APROVA_LISTEN` (the healthcheck reads it) and
  `APROVA_CONFIG` too. The SMTP and IMAP passwords, the team chat invite and the three lookup
  keys keep their variable, and `smtp.password_env`, `imap.password_env`, `team_chat_env` and
  `lookups.{hibp,abuseipdb,cleantalk}_key_env` may name another: its own default or one outside
  `APROVA_*`, named by no other key, and set.
- **Module credentials stay with their service.** `services.*.token_env` (and `digest_`/`act_`),
  `sign_in[].client_*_env`, `profiles.*.mattermost_webhook_env` and `mastodon_dm.*_env` were
  always free names, and stay so (production's names are all `APROVA_*`, and its digest token is
  also its DM lookup token). New: they are refused when they name one of aprova's own variables
  or one a key above names, so a token sent to an app is never the encryption key or the SMTP
  password. A module has no keys outside its service block: a build without it (`no_<name>`)
  refuses a service of that module, and nothing else of it is left in the file.
- **Profiles stay as they are**: per profile, the roles, review rules, mail texts, Mattermost
  and DMs (`profiles.<id>`); a profile per community (bolha.us, jornalismo.social, ...).
- **Reload every 30 s** (goweb confkit's `Reloader`). `lang` and `config_source` change at once.
  Everything else is built at start (modules and their tokens, sign-in, roles, quorum, checks,
  mail servers, routes, proxies) and waits for a restart; the log names those keys (the file's
  dotted paths, never values). With two replicas each reads the ConfigMap when the kubelet
  updates it, so a live change of roles could apply on one and not the other: only words change
  live. A profile's `mail.lang` falls back to `lang` at start only.
- **Last good copy in aprova's database**: `confkit_last_good`, appended to `schema.sql` with
  `SELECT, INSERT, UPDATE` for the app's role (0003). A restart with a broken file starts on it
  and says so. Without the table aprova still starts; the copy is just not kept, and the log says
  so. The copy holds no secret.

## Consequences

- Production can drop its plain `env` entries for the mail servers and the proxies (CHANGELOG
  0.28.0, "Adopting the file"); a setting changes by a commit to the ConfigMap.
- A new setting: a field in `Config` (or a section of it), a `fileKeys` entry when it stands for
  a variable, and a line in `aprova.example.yaml` (`TestExampleHasEveryKey`).
- At 1.0: drop the variables the file replaces.
- `aprova-agent` is out of this: it runs next to another app and keeps its `APROVA_AGENT_*`.
