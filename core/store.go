package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type store struct {
	pool *pgxpool.Pool
}

func openStore(ctx context.Context, c *Config) (*store, error) {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.DBUser, c.DBPassword),
		Host:     net.JoinHostPort(c.DBHost, c.DBPort),
		Path:     "/" + c.DBName,
		RawQuery: url.Values{"sslmode": {c.DBSSLMode}}.Encode(),
	}
	cfg, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		return nil, fmt.Errorf("database settings: %w", err)
	}
	cfg.MaxConns = 4
	// Simple protocol, so it also works behind pgbouncer in transaction mode.
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	s := &store{pool: pool}
	var n int
	err = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM sessions WHERE false) + (SELECT count(*) FROM requests WHERE false)
		+ (SELECT count(*) FROM reviews WHERE false) + (SELECT count(*) FROM comments WHERE false)
		+ (SELECT count(*) FROM audit_log WHERE false) + (SELECT count(*) FROM digests WHERE false)
		+ (SELECT count(*) FROM prefs WHERE false)
		+ (SELECT count(*) FROM sessions WHERE instance = '' AND false) + (SELECT count(*) FROM reviews WHERE reviewer_instance = '' AND false)
		+ (SELECT count(*) FROM comments WHERE author_instance = '' AND false) + (SELECT count(*) FROM audit_log WHERE actor_instance = '' AND false)`).Scan(&n)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: %w (was schema.sql applied?)", err)
	}
	return s, nil
}

// ---- sessions

// ident is a person: an account id on one sign-in instance. Inst is the instance's
// key: "" for the primary, its host for the others (SignIn.key). Account ids are
// per instance, so two instances may both have an account 5: they are two people.
type ident struct {
	Inst string
	ID   string
}

// mapKey keys a person in a map; the NUL can't be in a host.
func (i ident) mapKey() string { return i.Inst + "\x00" + i.ID }

type session struct {
	IDHash      string
	Who         ident
	Acct        string // the username, "username@host" for someone from another instance than the primary
	Role        string // the role key (roleKey): "host:Name" for another instance than the primary
	RoleChecked time.Time
	Token       string // decrypted
	TokenHash   string
	CSRF        string
	Expires     time.Time
	Kind        string // web (a browser) or api (a token made on /api-docs)
	Name        string // api: what the person called it
	// Scopes are what an api token may do: always "read", plus scopeAct when the person
	// ticked it. A row with none (NULL) reads only. Unused for web sessions.
	Scopes []string
}

const (
	kindWeb = "web"
	kindAPI = "api"
	// scopeAct lets a token vote, decide, escalate, answer and comment: every API route
	// other than GET needs it.
	scopeAct  = "requests:act"
	scopeRead = "read"
)

// via is what the audit log records about how the session acts: "api:<token id>" for an
// API token, "" for the panel.
func (sess session) via() string {
	if sess.Kind == kindAPI && len(sess.IDHash) >= 16 {
		return "api:" + sess.IDHash[:16]
	}
	return ""
}

// can says whether the session may use scope. A browser session does what its role does.
func (sess session) can(scope string) bool {
	return sess.Kind == kindWeb || slices.Contains(sess.Scopes, scope)
}

func (s *store) createSession(ctx context.Context, b *box, sess session) error {
	sealed := b.seal([]byte(sess.Token), []byte(sess.IDHash))
	kind := sess.Kind
	if kind == "" {
		kind = kindWeb
	}
	var scopes any // NULL for a browser session
	if kind == kindAPI {
		// Never NULL for a token: schema.sql gives NULL api rows (made by an older aprova)
		// read and act, so a read token stored as NULL would gain act on the next apply.
		list := []string{scopeRead}
		for _, sc := range sess.Scopes {
			if sc != scopeRead && !slices.Contains(list, sc) {
				list = append(list, sc)
			}
		}
		scopes = scopesLiteral(list)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO sessions (id_hash, instance, account_id, acct, role, role_checked, token, token_hash, csrf, expires, kind, name, scopes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::text[])`,
		sess.IDHash, sess.Who.Inst, sess.Who.ID, sess.Acct, sess.Role, sess.RoleChecked, sealed, sess.TokenHash, sess.CSRF, sess.Expires, kind, sess.Name, scopes)
	return err
}

// scopesLiteral writes scopes as a PostgreSQL array literal; scopes are fixed words
// (read, requests:act) with no quote, comma or brace.
func scopesLiteral(list []string) string { return "{" + strings.Join(list, ",") + "}" }

var errNoSession = errors.New("no session")

// session loads a live session of the kind asked for: a browser cookie only finds web
// sessions, a bearer token only api ones.
func (s *store) session(ctx context.Context, b *box, idHash, kind string) (session, error) {
	sess := session{IDHash: idHash, Kind: kind}
	var sealed []byte
	var scopes string
	err := s.pool.QueryRow(ctx, `SELECT instance, account_id, acct, role, role_checked, token, token_hash, csrf, expires, coalesce(array_to_string(scopes, ' '), '')
		FROM sessions WHERE id_hash = $1 AND kind = $2`, idHash, kind).
		Scan(&sess.Who.Inst, &sess.Who.ID, &sess.Acct, &sess.Role, &sess.RoleChecked, &sealed, &sess.TokenHash, &sess.CSRF, &sess.Expires, &scopes)
	sess.Scopes = strings.Fields(scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return sess, errNoSession
	}
	if err != nil {
		return sess, err
	}
	if time.Now().After(sess.Expires) {
		return sess, errNoSession
	}
	token, err := b.open(sealed, []byte(idHash))
	if err != nil {
		return sess, errNoSession // encrypted with another key
	}
	sess.Token = string(token)
	return sess, nil
}

// apiToken is one of a person's live API tokens, as /api-docs lists it.
type apiToken struct {
	ID       string // the first 16 characters of id_hash: shown and used to revoke
	Name     string
	Created  time.Time
	Expires  time.Time
	LastUsed time.Time
	Scopes   []string
}

// maxAPITokens is how many live API tokens one person may hold.
const maxAPITokens = 10

func (s *store) apiTokens(ctx context.Context, who ident) ([]apiToken, error) {
	rows, err := s.pool.Query(ctx, `SELECT left(id_hash, 16), name, created, expires, coalesce(last_used, 'epoch'),
		coalesce(array_to_string(scopes, ' '), '')
		FROM sessions WHERE instance = $1 AND account_id = $2 AND kind = 'api' AND expires > now() ORDER BY created DESC`, who.Inst, who.ID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (apiToken, error) {
		var t apiToken
		var scopes string
		err := r.Scan(&t.ID, &t.Name, &t.Created, &t.Expires, &t.LastUsed, &scopes)
		t.Scopes = strings.Fields(scopes)
		if t.LastUsed.Unix() == 0 {
			t.LastUsed = time.Time{}
		}
		return t, err
	})
}

// revokeAPIToken ends one of the person's own API tokens (never a browser session).
func (s *store) revokeAPIToken(ctx context.Context, who ident, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE sessions SET expires = now() - interval '1 second'
		WHERE instance = $1 AND account_id = $2 AND kind = 'api' AND left(id_hash, 16) = $3 AND expires > now()`, who.Inst, who.ID, id)
	return err
}

// touchAPIToken records a token's use, at most once a minute.
func (s *store) touchAPIToken(ctx context.Context, idHash string) {
	if _, err := s.pool.Exec(ctx, `UPDATE sessions SET last_used = now()
		WHERE id_hash = $1 AND (last_used IS NULL OR last_used < now() - interval '1 minute')`, idHash); err != nil {
		log.Printf("api token use: %v", err)
	}
}

func (s *store) updateRole(ctx context.Context, idHash, role string) error {
	_, err := s.pool.Exec(ctx, `UPDATE sessions SET role = $2, role_checked = now() WHERE id_hash = $1`, idHash, role)
	return err
}

func (s *store) expireSession(ctx context.Context, idHash string) error {
	_, err := s.pool.Exec(ctx, `UPDATE sessions SET expires = now() - interval '1 second' WHERE id_hash = $1`, idHash)
	return err
}

// finishSessions revokes the tokens of expired sessions and forgets them, each on
// its own instance. A token still used by a live session is kept. A failed revoke
// is tried again later.
func (s *store) finishSessions(ctx context.Context, b *box, revoke func(inst, token string) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id_hash, instance, token, token_hash FROM sessions WHERE expires < now()
		ORDER BY expires LIMIT 50 FOR UPDATE SKIP LOCKED`)
	if err != nil {
		return err
	}
	type dead struct {
		id, inst, hash string
		sealed         []byte
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (dead, error) {
		var d dead
		return d, r.Scan(&d.id, &d.inst, &d.sealed, &d.hash)
	})
	if err != nil {
		return err
	}
	for _, d := range list {
		var live int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE instance = $1 AND token_hash = $2 AND expires >= now()`, d.inst, d.hash).Scan(&live); err != nil {
			return err
		}
		if live == 0 {
			if token, err := b.open(d.sealed, []byte(d.id)); err == nil {
				if err := revoke(d.inst, string(token)); err != nil {
					continue // keep the row, try again on the next sweep
				}
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE id_hash = $1`, d.id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ---- request state

type reqState struct {
	Service       string
	RequestID     string
	Username      string
	Round         int
	Escalated     bool
	AwaitingSince *time.Time
	Decision      string
	DecidedBy     string
	DecidedAt     *time.Time
	Undeliverable bool // the question e-mail bounced in the current round
}

// bounceExists is a correlated subquery: did the question e-mail bounce in the
// request's current round? Kept out of the schema; a "bounce" comment carries it.
const bounceExists = `EXISTS (SELECT 1 FROM comments c WHERE c.service = requests.service
	AND c.request_id = requests.request_id AND c.round = requests.round AND c.kind = 'bounce')`

func (s *store) state(ctx context.Context, service, id string) (reqState, error) {
	st := reqState{Service: service, RequestID: id, Round: 1}
	err := s.pool.QueryRow(ctx, `SELECT username, round, escalated, awaiting_since, decision, decided_by, decided_at, `+bounceExists+`
		FROM requests WHERE service = $1 AND request_id = $2`, service, id).
		Scan(&st.Username, &st.Round, &st.Escalated, &st.AwaitingSince, &st.Decision, &st.DecidedBy, &st.DecidedAt, &st.Undeliverable)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	return st, err
}

// states loads many at once, for the queue.
func (s *store) states(ctx context.Context, service string, ids []string) (map[string]reqState, error) {
	out := map[string]reqState{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT request_id, username, round, escalated, awaiting_since, decision, `+bounceExists+`
		FROM requests WHERE service = $1 AND request_id = ANY($2)`, service, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		st := reqState{Service: service}
		if err := rows.Scan(&st.RequestID, &st.Username, &st.Round, &st.Escalated, &st.AwaitingSince, &st.Decision, &st.Undeliverable); err != nil {
			return nil, err
		}
		out[st.RequestID] = st
	}
	return out, rows.Err()
}

func (s *store) ensure(ctx context.Context, q pgx.Tx, service, id, username string) error {
	_, err := q.Exec(ctx, `INSERT INTO requests (service, request_id, username) VALUES ($1, $2, $3)
		ON CONFLICT (service, request_id) DO UPDATE SET username = EXCLUDED.username WHERE requests.username = ''`, service, id, username)
	return err
}

// withRequest runs fn with the request's row locked, so two moderators or two
// replicas never act on the same request at once.
func (s *store) withRequest(ctx context.Context, service, id, username string, fn func(tx pgx.Tx, st reqState) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := s.ensure(ctx, tx, service, id, username); err != nil {
		return err
	}
	st := reqState{Service: service, RequestID: id}
	if err := tx.QueryRow(ctx, `SELECT username, round, escalated, awaiting_since, decision, decided_by, decided_at
		FROM requests WHERE service = $1 AND request_id = $2 FOR UPDATE`, service, id).
		Scan(&st.Username, &st.Round, &st.Escalated, &st.AwaitingSince, &st.Decision, &st.DecidedBy, &st.DecidedAt); err != nil {
		return err
	}
	if err := fn(tx, st); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func setDecision(ctx context.Context, tx pgx.Tx, st reqState, decision, by string) error {
	_, err := tx.Exec(ctx, `UPDATE requests SET decision = $3, decided_by = $4, decided_at = now(), updated_at = now()
		WHERE service = $1 AND request_id = $2`, st.Service, st.RequestID, decision, by)
	return err
}

func setEscalated(ctx context.Context, tx pgx.Tx, st reqState, on bool) error {
	_, err := tx.Exec(ctx, `UPDATE requests SET escalated = $3, updated_at = now() WHERE service = $1 AND request_id = $2`, st.Service, st.RequestID, on)
	return err
}

func setAwaiting(ctx context.Context, tx pgx.Tx, st reqState, on bool) error {
	_, err := tx.Exec(ctx, `UPDATE requests SET awaiting_since = CASE WHEN $3 THEN now() ELSE NULL END, updated_at = now()
		WHERE service = $1 AND request_id = $2`, st.Service, st.RequestID, on)
	return err
}

func newRound(ctx context.Context, tx pgx.Tx, st reqState) error {
	_, err := tx.Exec(ctx, `UPDATE requests SET round = round + 1, updated_at = now() WHERE service = $1 AND request_id = $2`, st.Service, st.RequestID)
	return err
}

// ---- reviews and comments

func putReview(ctx context.Context, tx pgx.Tx, st reqState, r review) error {
	_, err := tx.Exec(ctx, `INSERT INTO reviews (service, request_id, round, reviewer_instance, reviewer_id, reviewer_acct, reviewer_role, verdict)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (service, request_id, round, reviewer_instance, reviewer_id) DO UPDATE SET verdict = EXCLUDED.verdict, reviewer_role = EXCLUDED.reviewer_role, at = now()`,
		st.Service, st.RequestID, st.Round, r.Reviewer.Inst, r.Reviewer.ID, r.ReviewerAcct, r.ReviewerRole, r.Verdict)
	return err
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func reviewsOf(ctx context.Context, q querier, service, id string, round int) ([]review, error) {
	rows, err := q.Query(ctx, `SELECT reviewer_instance, reviewer_id, reviewer_acct, reviewer_role, verdict FROM reviews
		WHERE service = $1 AND request_id = $2 AND round = $3 ORDER BY at`, service, id, round)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (review, error) {
		var v review
		return v, r.Scan(&v.Reviewer.Inst, &v.Reviewer.ID, &v.ReviewerAcct, &v.ReviewerRole, &v.Verdict)
	})
}

// reviewCounts gives approvals and rejects of the current round per request, for the queue.
func (s *store) reviewCounts(ctx context.Context, service string, rounds map[string]int) (map[string][2]int, error) {
	out := map[string][2]int{}
	if len(rounds) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(rounds))
	for id := range rounds {
		ids = append(ids, id)
	}
	rows, err := s.pool.Query(ctx, `SELECT request_id, round, verdict, count(*) FROM reviews
		WHERE service = $1 AND request_id = ANY($2) GROUP BY request_id, round, verdict`, service, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, verdict string
		var round, n int
		if err := rows.Scan(&id, &round, &verdict, &n); err != nil {
			return nil, err
		}
		if round != rounds[id] {
			continue
		}
		c := out[id]
		switch verdict {
		case verdictApprove:
			c[0] += n
		case verdictReject:
			c[1] += n
		}
		out[id] = c
	}
	return out, rows.Err()
}

type comment struct {
	ID       int64      `json:"id"`
	Round    int        `json:"round"`
	By       ident      `json:"-"` // who wrote it
	Author   string     `json:"author"`
	Kind     string     `json:"kind"`
	Body     string     `json:"body"`
	At       time.Time  `json:"at"`
	EditedAt *time.Time `json:"edited_at,omitempty"`
	// Mine: the viewer wrote it and may fix it.
	Mine bool `json:"mine"`
}

// editableKinds are the texts an author may fix later. A question already went
// out by e-mail, and system lines aren't anyone's.
var editableKinds = []string{kindComment, kindReview + "_" + verdictApprove, kindReview + "_" + verdictReject, kindEscalate, kindRejectReason, kindApproveNote, kindInfoAnswer}

// Comment kinds. The applicant never sees any of them.
const (
	kindComment      = "comment"
	kindReview       = "review"
	kindEscalate     = "escalate"
	kindDeescalate   = "deescalate"
	kindInfoQuestion = "info_question"
	kindInfoAnswer   = "info_answer"
	kindRejectReason = "reject_reason"
	kindApproveNote  = "approve_note"
	kindSystem       = "system"
	kindBounce       = "bounce"  // the question e-mail came back undeliverable
	kindWelcome      = "welcome" // the automatic first e-mail to a new applicant
)

func addComment(ctx context.Context, tx pgx.Tx, st reqState, author ident, authorAcct, kind, body string) error {
	_, err := tx.Exec(ctx, `INSERT INTO comments (service, request_id, round, author_instance, author_id, author_acct, kind, body)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, st.Service, st.RequestID, st.Round, author.Inst, author.ID, authorAcct, kind, body)
	return err
}

func (s *store) comments(ctx context.Context, service, id string) ([]comment, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, round, author_instance, author_id, author_acct, kind, body, at, edited_at FROM comments
		WHERE service = $1 AND request_id = $2 ORDER BY id`, service, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (comment, error) {
		var c comment
		return c, r.Scan(&c.ID, &c.Round, &c.By.Inst, &c.By.ID, &c.Author, &c.Kind, &c.Body, &c.At, &c.EditedAt)
	})
}

var errNotYours = errors.New("not your comment")

// editComment changes the text of a comment its author wrote, and keeps the old
// text in the audit log.
func (s *store) editComment(ctx context.Context, e auditEntry, commentID int64, body string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var old, kind, username string
	var author ident
	err = tx.QueryRow(ctx, `SELECT c.body, c.author_instance, c.author_id, c.kind, r.username FROM comments c
		JOIN requests r ON r.service = c.service AND r.request_id = c.request_id
		WHERE c.id = $1 AND c.service = $2 AND c.request_id = $3 FOR UPDATE OF c`, commentID, e.Service, e.RequestID).
		Scan(&old, &author.Inst, &author.ID, &kind, &username)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotYours
	} else if err != nil {
		return err
	}
	if author != e.Actor || !slices.Contains(editableKinds, kind) {
		return errNotYours
	}
	if old == body {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE comments SET body = $2, edited_at = now() WHERE id = $1`, commentID, body); err != nil {
		return err
	}
	e.Username, e.Action, e.Detail, e.Result = username, "comment_edit", old, "ok"
	if err := audit(ctx, tx, e); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ---- preferences

func (s *store) dmOff(ctx context.Context, accts []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(accts) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT acct FROM prefs WHERE dm_off AND acct = ANY($1)`, accts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out[a] = true
	}
	return out, rows.Err()
}

func (s *store) setDMOff(ctx context.Context, acct string, off bool) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO prefs (acct, dm_off) VALUES ($1, $2)
		ON CONFLICT (acct) DO UPDATE SET dm_off = $2, updated = now()`, strings.ToLower(acct), off)
	return err
}

// ---- audit

type auditEntry struct {
	Actor     ident  `json:"-"`
	ActorAcct string `json:"actor_acct"`
	Profile   string `json:"profile"`
	Service   string `json:"service"`
	RequestID string `json:"request_id"`
	Username  string `json:"username"`
	Action    string `json:"action"`
	Detail    string `json:"detail"`
	Result    string `json:"result"`
	// Via is how the action came: "" from the panel, "api:<token id>" through an API
	// token (the id /api-docs shows), so a leaked token's actions can be found.
	Via string    `json:"via"`
	At  time.Time `json:"at"`
}

func audit(ctx context.Context, tx pgx.Tx, e auditEntry) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit_log (actor_instance, actor_id, actor_acct, profile, service, request_id, username, action, detail, result, via)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		e.Actor.Inst, e.Actor.ID, e.ActorAcct, e.Profile, e.Service, e.RequestID, e.Username, e.Action, e.Detail, e.Result, e.Via)
	return err
}

// auditCount is how many entries the log holds for these profiles.
func (s *store) auditCount(ctx context.Context, profiles []string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE profile = ANY($1)`, profiles).Scan(&n)
	return n, err
}

// auditLog is one page of the log of these profiles, newest first (paging.go says why
// OFFSET is safe here).
func (s *store) auditLog(ctx context.Context, profiles []string, limit, offset int) ([]auditEntry, error) {
	rows, err := s.pool.Query(ctx, `SELECT at, actor_acct, profile, service, request_id, username, action, detail, result, via
		FROM audit_log WHERE profile = ANY($1) ORDER BY id DESC LIMIT $2 OFFSET $3`, profiles, limit, offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (auditEntry, error) {
		var e auditEntry
		return e, r.Scan(&e.At, &e.ActorAcct, &e.Profile, &e.Service, &e.RequestID, &e.Username, &e.Action, &e.Detail, &e.Result, &e.Via)
	})
}

// ---- the last good copy of aprova.yaml

// pgLastGood keeps the last accepted aprova.yaml in confkit_last_good (schema.sql), goweb
// confkit's table, through aprova's pool. A missing table (schema.sql not applied yet) reads as
// no copy, and saving then fails: the file still takes effect, and the log says so.
type pgLastGood struct{ s *store }

func (l pgLastGood) LoadLastGood() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var body string
	err := l.s.pool.QueryRow(ctx, `SELECT body FROM confkit_last_good WHERE id = 1`).Scan(&body)
	var pe *pgconn.PgError
	if errors.Is(err, pgx.ErrNoRows) || errors.As(err, &pe) && pe.Code == "42P01" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []byte(body), nil
}

func (l pgLastGood) SaveLastGood(body []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := l.s.pool.Exec(ctx, `INSERT INTO confkit_last_good (id, body, saved_at) VALUES (1, $1, now())
		ON CONFLICT (id) DO UPDATE SET body = excluded.body, saved_at = excluded.saved_at`, string(body))
	if err != nil {
		return fmt.Errorf("confkit_last_good: %w", err)
	}
	return nil
}
