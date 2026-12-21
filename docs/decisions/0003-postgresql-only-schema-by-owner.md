# 0003. PostgreSQL only, through pgx; schema.sql applied by the owner

- Status: Accepted
- Date: 2026-12-21

## Context

The template's rule 3 is "both databases" (SQLite or PostgreSQL behind one DSN, goweb 0010),
with the app applying its own schema. aprova decides who gets into several apps and keeps an
audit log that must not be rewritten, even by aprova itself if it is compromised. Votes and
decisions rely on row locks (`SELECT ... FOR UPDATE`, `SKIP LOCKED`) so that two moderators or
two replicas never act on one request at once.

## Decision

PostgreSQL only, through pgx, with plain SQL and no ORM. `schema.sql` is applied by the
database owner (it is safe to run again, `IF NOT EXISTS` or a `DO` block that checks first)
and holds every grant to the `aprova` role. That role cannot alter the schema, can never
change or delete a row of `audit_log`, and in `comments` may only add rows and fix a body
(`edited_at`). There is no SQLite.

## Consequences

The log is append-only for the app itself, and the tests prove the grants: they connect as
`aprova` (`TestSchemaMigrationIsIdempotent` builds a database from 0.25 and applies the file
twice). An install needs a PostgreSQL and one manual step per schema change, which the
CHANGELOG announces. A small install cannot run on a file. Revisit only if the app must run
without a PostgreSQL; even then the owner/app split stays.
