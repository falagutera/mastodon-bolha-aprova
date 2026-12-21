# 0004. Background work as tickers inside the panel

- Status: Accepted (current state; a worker on goweb jobs is a later step)
- Date: 2026-12-21

## Context

The template's rule 8 puts background work in a worker, scheduled in the database (goweb
`jobs`). aprova predates that: `Server.Run` starts two tickers in the panel process. Every
minute: the session sweep, IMAP replies and bounces, welcome e-mails, rejecting unanswered
requests. Every ten minutes: the Mattermost and DM digests. With several replicas each one
runs all of it.

## Decision

Keep the tickers for now. What makes several replicas safe today (read in the code, 0.26.1):

- **sweep**: `finishSessions` takes up to 50 expired sessions `FOR UPDATE SKIP LOCKED`, so two
  replicas take different rows; a token is revoked only when no live session shares it.
- **welcome**: under the request's row lock (`withRequest`), it skips a request that is decided
  or has a review or an `asked` row; sending inserts the `asked` row in the same transaction,
  so the second replica sees it and does nothing. The `welcomed` map is only a per-replica cache.
- **unanswered**: the candidates are read without a lock, then each is re-checked under the
  row lock (decided, answered or asked again meanwhile) before rejecting: one replica rejects.
- **IMAP**: every message is claimed with `INSERT INTO inbound ... ON CONFLICT DO NOTHING`.
- **digest**: a row lock on `digests` and the fingerprint make one replica post.

The e-mail goes out inside the transaction, before the commit: if the commit fails after the
send, the next tick sends again. That is at-least-once, the same with one replica.

Since 0.26.2 each piece of ticker work recovers from a panic on its own (`Server.background`):
it is logged and tried again at the next tick.

## Consequences

No extra container and no job tables; every replica does the work, and the locks keep it
single. The cost: the panel's replicas all poll IMAP and the apps every minute, a slow app
delays the next pieces of the same tick, and there is no "run now" or job history. Revisit
when aprova moves to a `aprova worker` on goweb jobs (template rule 8); the locks above stay.
