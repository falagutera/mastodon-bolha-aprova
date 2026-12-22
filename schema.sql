-- Run once as the database owner, not as the app user. See README.md.
-- The app can't alter its own schema, and can only add to the audit log.

-- Moderator sessions. The token is the moderator's own, encrypted, and revoked
-- when the session ends. token_hash finds sessions sharing one token: the
-- instance gives the same token to every sign-in of an account in one app.
CREATE TABLE IF NOT EXISTS sessions (
  id_hash      text PRIMARY KEY,
  account_id   text NOT NULL,
  acct         text NOT NULL,
  role         text NOT NULL,
  role_checked timestamptz NOT NULL,
  token        bytea NOT NULL,
  token_hash   text NOT NULL,
  csrf         text NOT NULL,
  expires      timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_expires ON sessions (expires);
CREATE INDEX IF NOT EXISTS sessions_token ON sessions (token_hash);

-- What aprova keeps on top of a request; the request itself lives in the app.
CREATE TABLE IF NOT EXISTS requests (
  service        text NOT NULL,
  request_id     text NOT NULL,
  username       text NOT NULL DEFAULT '',
  round          integer NOT NULL DEFAULT 1, -- a new round starts when the applicant answers
  escalated      boolean NOT NULL DEFAULT false,
  awaiting_since timestamptz,                -- asked the applicant, no answer recorded yet
  decision       text NOT NULL DEFAULT '',   -- approved, rejected or gone
  decided_by     text NOT NULL DEFAULT '',
  decided_at     timestamptz,
  updated_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (service, request_id)
);

-- One vote per moderator per round; the last one counts.
CREATE TABLE IF NOT EXISTS reviews (
  service       text NOT NULL,
  request_id    text NOT NULL,
  round         integer NOT NULL,
  reviewer_id   text NOT NULL,
  reviewer_acct text NOT NULL,
  reviewer_role text NOT NULL,
  verdict       text NOT NULL CHECK (verdict IN ('approve', 'reject', 'info')),
  at            timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (service, request_id, round, reviewer_id)
);

-- The moderators' discussion. Never shown to the applicant.
CREATE TABLE IF NOT EXISTS comments (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  service     text NOT NULL,
  request_id  text NOT NULL,
  round       integer NOT NULL,
  author_id   text NOT NULL,
  author_acct text NOT NULL,
  kind        text NOT NULL,
  body        text NOT NULL,
  at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS comments_request ON comments (service, request_id, id);

CREATE TABLE IF NOT EXISTS audit_log (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  at         timestamptz NOT NULL DEFAULT now(),
  actor_id   text NOT NULL,
  actor_acct text NOT NULL,
  profile    text NOT NULL,
  service    text NOT NULL,
  request_id text NOT NULL,
  username   text NOT NULL,
  action     text NOT NULL,
  detail     text NOT NULL DEFAULT '',
  result     text NOT NULL
);
CREATE INDEX IF NOT EXISTS audit_log_profile ON audit_log (profile, id DESC);

-- Last digest posted per profile, so replicas don't repeat it.
CREATE TABLE IF NOT EXISTS digests (
  profile     text PRIMARY KEY,
  fingerprint text NOT NULL,
  sent_at     timestamptz NOT NULL
);

-- Moderators who turned off the bot's direct messages.
CREATE TABLE IF NOT EXISTS prefs (
  acct    text PRIMARY KEY, -- lowercase username on the sign-in instance
  dm_off  boolean NOT NULL DEFAULT false,
  updated timestamptz NOT NULL DEFAULT now()
);

-- Replace aprova with your app user if it has another name.
GRANT SELECT, INSERT, UPDATE, DELETE ON sessions, requests, reviews, digests, prefs TO aprova;
GRANT SELECT, INSERT ON comments, audit_log TO aprova;

-- 0.3.0: authors fix their own comments. Only the text changes; the old text
-- goes to the audit log, which stays append-only.
ALTER TABLE comments ADD COLUMN IF NOT EXISTS edited_at timestamptz;

-- 0.24.0: API tokens are sessions of kind 'api', with a name, so /api-docs lists and revokes
-- a person's own tokens.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT 'web';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS name text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS created timestamptz NOT NULL DEFAULT now();
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS last_used timestamptz;
CREATE INDEX IF NOT EXISTS sessions_account ON sessions (account_id, kind);
GRANT UPDATE (body, edited_at) ON comments TO aprova;

-- 0.4.0: answers read from the reply-to mailbox. asked remembers each question
-- e-mailed (its Message-ID, and the applicant's address only as a hash);
-- inbound keeps each message from being taken twice by two replicas.
CREATE TABLE IF NOT EXISTS asked (
  message_id text PRIMARY KEY,
  email_hash text NOT NULL,
  service    text NOT NULL,
  request_id text NOT NULL,
  username   text NOT NULL,
  round      integer NOT NULL,
  at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS asked_email ON asked (email_hash, at DESC);
CREATE TABLE IF NOT EXISTS inbound (
  message_id text PRIMARY KEY,
  at         timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, DELETE ON asked, inbound TO aprova;

-- 0.25.0: API tokens carry their scopes: read always, requests:act (vote, decide,
-- comment) only when the person ticked it. NULL reads only, and the app never writes NULL
-- for a token.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS scopes text[];
-- Tokens made on the old /api-token page (0.18.0 to 0.23.x) were stored as kind 'web', so
-- /api-docs didn't list them and nobody could revoke them. A browser session lasts 8
-- hours (expires = created + 8 h), a token 1 to 30 days. For rows older than 0.24.0,
-- created is when that version's ALTER ran, which only makes them look younger: any row
-- still alive more than 9 hours after it is a token. Matches nothing on a second run.
UPDATE sessions SET kind = 'api', name = COALESCE(NULLIF(name, ''), 'old token')
  WHERE kind = 'web' AND expires > created + interval '9 hours';
-- Tokens made before 0.25.0 could read and act. They keep both, so no integration stops.
-- Re-apply this file after the new image is out: a token the old image made meanwhile has
-- NULL scopes until then (it only reads).
UPDATE sessions SET scopes = ARRAY['read', 'requests:act'] WHERE kind = 'api' AND scopes IS NULL;

-- 0.25.0: the audit log says how an action came: '' from the panel, 'api:<token id>'
-- through an API token (the id /api-docs shows).
ALTER TABLE audit_log ADD COLUMN IF NOT EXISTS via text NOT NULL DEFAULT '';

-- 0.26.0: people sign in from more than one Mastodon instance, and an account id is only
-- unique on its own instance. Every identity carries its instance: '' is the primary one
-- (`instance:` in the config), so every row from before is the primary's; another sign-in
-- instance is stored as its host. Votes are one per account per instance per round.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS instance text NOT NULL DEFAULT '';
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS reviewer_instance text NOT NULL DEFAULT '';
ALTER TABLE comments ADD COLUMN IF NOT EXISTS author_instance text NOT NULL DEFAULT '';
ALTER TABLE audit_log ADD COLUMN IF NOT EXISTS actor_instance text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS sessions_instance_account ON sessions (instance, account_id, kind);
-- The vote key gains the instance. Runs once: a second apply finds the new key and skips.
DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint c JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
    WHERE c.conrelid = 'reviews'::regclass AND c.contype = 'p' AND a.attname = 'reviewer_instance'
  ) THEN
    ALTER TABLE reviews DROP CONSTRAINT IF EXISTS reviews_pkey;
    ALTER TABLE reviews ADD CONSTRAINT reviews_pkey PRIMARY KEY (service, request_id, round, reviewer_instance, reviewer_id);
  END IF;
END
$$;

-- 0.28.0: the last good aprova.yaml (goweb confkit's table), so a restart with a broken file
-- starts on the last one aprova accepted. One row; it holds the file, never a secret (they
-- stay in the environment). Without this table aprova still runs, without the copy.
CREATE TABLE IF NOT EXISTS confkit_last_good (
  id       integer PRIMARY KEY CHECK (id = 1),
  body     text NOT NULL,
  saved_at timestamptz NOT NULL
);
GRANT SELECT, INSERT, UPDATE ON confkit_last_good TO aprova;
