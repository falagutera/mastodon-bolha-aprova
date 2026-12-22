// Package core is aprova without any app: sign-in, profiles, permissions, the
// queue, reviews, discussion and the audit log. Apps come in as modules.
package core

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/confkit"
	"gitlab.gutocarvalho.net/open/base/goweb/metrics"
	"gitlab.gutocarvalho.net/open/bolha/aprova/module"
)

// Config is the YAML file plus secrets from the environment. The keys of
// config_file.go (trusted_proxies, smtp, imap, team_chat_env, lookups.*_key_env)
// stand for one APROVA_* variable each and win over it (decision 0007).
type Config struct {
	Instance string `yaml:"instance"` // the primary sign-in instance (Mastodon)
	// SignIn lists more Mastodon instances people may sign in with, each with its own
	// OAuth app. Their roles count only where a profile names them qualified, as
	// "host:Role"; bare role names are roles on the primary instance.
	SignIn   []*SignIn                 `yaml:"sign_in"`
	BaseURL  string                    `yaml:"base_url"`
	Lang     string                    `yaml:"lang"`
	Modules  []string                  `yaml:"modules"`
	Services map[string]*ServiceConfig `yaml:"services"`
	Profiles map[string]*Profile       `yaml:"profiles"`
	Checks   ChecksConfig              `yaml:"checks"`
	Lookups  LookupsConfig             `yaml:"lookups"`
	// Settings that stand for one APROVA_* variable each (config_file.go).
	TrustedProxies []string    `yaml:"trusted_proxies"`
	SMTP           *SMTPConfig `yaml:"smtp"`
	IMAP           *IMAPConfig `yaml:"imap"`
	// TeamChatEnv names the variable with the team chat link (APROVA_TEAM_CHAT by default):
	// an invite, so it never goes in a config repo.
	TeamChatEnv *string `yaml:"team_chat_env"`
	// AutoRejectOnBounce rejects a request on its own when the question e-mail
	// bounces (undeliverable). Off by default: a bounce only flags the request.
	// Never applies to auth: moderator services (no system token to act with).
	AutoRejectOnBounce bool `yaml:"auto_reject_on_bounce"`
	// ConfigSource tells moderators where this file is edited: a label such as
	// "k8s-config: apps/aprova/configmap.yaml", or an https link to it. The "How
	// it works" page shows it next to the applicant e-mails. Default: the path of
	// the file aprova read.
	ConfigSource string `yaml:"config_source"`
	// Metrics is the /metrics listener for Prometheus, on a port of its own; off when empty.
	Metrics metrics.Config `yaml:"metrics"`
	// Timezone the panel shows times in (IANA name). Default America/Sao_Paulo.
	Timezone string `yaml:"timezone"`
	loc      *time.Location
	// InternalRoutes sends requests for a public host to a URL inside the
	// cluster instead of through the edge, e.g. bolha.us: http://web.bolha-us.svc:3000.
	InternalRoutes map[string]string `yaml:"internal_routes"`
	routes         map[string]*url.URL

	// Built at start: secrets and the database from the environment, the rest from the
	// file's keys (smtp.*, imap.*, trusted_proxies) or their defaults.
	ClientID, ClientSecret, EncryptionKey  string
	DBHost, DBPort, DBUser, DBPassword     string
	DBName, DBSSLMode                      string
	SMTPHost, SMTPPort, SMTPUser, SMTPPass string
	// The reply-to mailbox, read over IMAPS for the applicants' answers. Off when empty.
	IMAPHost, IMAPPort, IMAPUser, IMAPPass string
	// TeamChat is an optional https link to the moderators' chat (e.g. a group
	// invite), shown in the panel only to signed-in moderators. It comes from the
	// environment, not the YAML, so a public config repo never carries the invite.
	TeamChat string
	// trustedProxies (trusted_proxies, e.g. [10.42.0.0/16, 127.0.0.1]): the proxies
	// in front of aprova whose X-Forwarded-For names the client, for the sign-in rate
	// limit. Empty: the peer address counts, so behind a proxy every client shares one.
	trustedProxies []netip.Prefix
	SMTPTLS        string
	Listen         string
	instanceHost   string
	signIns        []*SignIn // the primary first, then sign_in in order
	enabled        []string
	serviceProfile map[string]string
	file           fileSettings // what the file's APROVA_* keys set
}

type ServiceConfig struct {
	Module         string `yaml:"module"`
	Name           string `yaml:"name"` // shown to moderators, e.g. bolha.us
	URL            string `yaml:"url"`
	PublicURL      string `yaml:"public_url"` // for e-mails, when url is internal (an agent); default url
	Auth           string `yaml:"auth"`       // moderator or token
	TokenEnv       string `yaml:"token_env"`
	DigestTokenEnv string `yaml:"digest_token_env"` // read-only token for the digest, with auth: moderator
	// ActTokenEnv names a token that may approve and reject (admin:read:accounts and
	// admin:write:accounts on Mastodon) for aprova's own decisions on an auth:
	// moderator service: the unanswered-question deadline and auto_reject_on_bounce.
	// Moderators' decisions still use their own token.
	ActTokenEnv string `yaml:"act_token_env"`

	token, digestToken, actToken string
	// signIn is the sign-in instance an auth: moderator service is on: only people
	// signed in there have a token it takes.
	signIn *SignIn
}

// SignIn is one Mastodon instance people sign in with. The primary comes from
// instance and APROVA_CLIENT_ID / APROVA_CLIENT_SECRET; the others from sign_in.
type SignIn struct {
	URL             string `yaml:"url"`
	Name            string `yaml:"name"` // on the sign-in button; default the host
	ClientIDEnv     string `yaml:"client_id_env"`
	ClientSecretEnv string `yaml:"client_secret_env"`

	// key is how aprova stores the instance with an identity and qualifies its
	// roles: "" for the primary (so rows from before 0.26 are the primary's), the
	// host (with the port, if any) for the others.
	key                    string
	host                   string
	clientID, clientSecret string
}

// Host is the instance's host name, as /login?instance= takes it.
func (si *SignIn) Host() string { return si.host }

// publicURL is the address people use: public_url, or url when that is public.
func (c ServiceConfig) publicURL() string {
	if c.PublicURL != "" {
		return c.PublicURL
	}
	return c.URL
}

// Profile groups services and says who may do what. Roles are role names on
// the primary sign-in instance, or "host:Role" for a role on another sign-in
// instance (validate turns them into role keys, see roleKey).
type Profile struct {
	Name       string       `yaml:"name"`
	Services   []string     `yaml:"services"`
	Approve    []string     `yaml:"approve"`     // review, decide one by one
	BulkReject []string     `yaml:"bulk_reject"` // reject many at once
	EscalateTo []string     `yaml:"escalate_to"` // decide escalated requests
	Review     ReviewConfig `yaml:"review"`
	Mail       ProfileMail  `yaml:"mail"`
	// Mattermost incoming webhook, from this environment variable. Off when unset.
	MattermostWebhookEnv string `yaml:"mattermost_webhook_env"`
	// Direct messages from a bot account on the sign-in instance. Off when unset.
	MastodonDM *MastodonDM `yaml:"mastodon_dm"`

	id         string
	mattermost string
}

// MastodonDM sends the digest and escalations as direct messages from a bot
// account. Its token only needs write:statuses. Each person can turn it off in
// the panel.
type MastodonDM struct {
	TokenEnv             string   `yaml:"token_env"`
	Recipients           []string `yaml:"recipients"`            // get the digest of pending sign-ups
	EscalationRecipients []string `yaml:"escalation_recipients"` // get escalations
	// Role ids on the instance: every active local account holding one gets the
	// messages too, looked up with LookupTokenEnv (admin:read:accounts).
	RecipientRoleIDs  []int  `yaml:"recipient_role_ids"`
	EscalationRoleIDs []int  `yaml:"escalation_role_ids"`
	LookupTokenEnv    string `yaml:"lookup_token_env"`
	// Hours (in timezone) when the digest DM goes out, if anything is waiting.
	// Unset: a DM every time the set of pending requests changes.
	DigestHours []int `yaml:"digest_hours"`

	token       string
	lookupToken string
	roster      dmRoster
}

type ReviewConfig struct {
	Quorum         int      `yaml:"quorum"`
	OnConflict     string   `yaml:"on_conflict"` // escalate or block
	ResetOnNewInfo *bool    `yaml:"reset_on_new_info"`
	RequiredChecks []string `yaml:"required_checks"`
	// RejectUnansweredHours rejects a request on its own when a question to the
	// applicant has had no answer for this many hours (0 = off). Only on services
	// aprova can act on alone: auth token, or auth moderator with act_token_env.
	RejectUnansweredHours int `yaml:"reject_unanswered_hours"`
}

// ProfileMail is what the applicant receives. Empty texts use the built-in ones.
type ProfileMail struct {
	From          string `yaml:"from"`
	ReplyTo       string `yaml:"reply_to"`
	Lang          string `yaml:"lang"`
	RejectSubject string `yaml:"reject_subject"`
	RejectBody    string `yaml:"reject_body"`
	InfoSubject   string `yaml:"info_subject"`
	InfoBody      string `yaml:"info_body"`
	// Welcome e-mails every new applicant right away, asking who they are and
	// what they will post. It is tracked like a question: the reply lands in the
	// request and a bounce flags it as "e-mail not delivered". Off by default.
	Welcome        bool   `yaml:"welcome"`
	WelcomeSubject string `yaml:"welcome_subject"`
	WelcomeBody    string `yaml:"welcome_body"`
	// Approve e-mails the person once approved, besides whatever the app sends:
	// where to sign in, the rules and the rest of the community. Off by default.
	Approve        bool   `yaml:"approve"`
	ApproveSubject string `yaml:"approve_subject"`
	ApproveBody    string `yaml:"approve_body"`
}

type ChecksConfig struct {
	DisposableDomains []string `yaml:"disposable_domains"` // also matched against MX hosts
	InfoStaleDays     int      `yaml:"info_stale_days"`
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// LoadConfig reads the file and the environment, and refuses anything unclear.
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- the operator's -config / APROVA_CONFIG file
	if err != nil {
		return nil, err
	}
	c, err := ParseConfig(raw, os.Getenv)
	if c != nil && c.ConfigSource == "" {
		c.ConfigSource = path
	}
	return c, err
}

// ParseConfig is LoadConfig without the file system, for tests. Its errors never
// echo a value from the file or the environment (it could be a secret pasted under
// the wrong key): quoted values read "a value".
func ParseConfig(raw []byte, getenv func(string) string) (*Config, error) {
	c, err := parseConfig(raw, getenv)
	if err != nil {
		return c, scrub(err)
	}
	return c, nil
}

func parseConfig(raw []byte, getenv func(string) string) (*Config, error) {
	if err := checkFormerEnv(getenv); err != nil {
		return nil, err
	}
	c := &Config{}
	if err := confkit.Decode(raw, c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	f, err := c.fileSettings()
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if err := f.checkAliases(getenv); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.file = f
	if err := c.checkModuleEnvNames(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	getenv = f.over(getenv)
	get := func(k, fallback string) string {
		if v := getenv(k); v != "" {
			return v
		}
		return fallback
	}
	c.ClientID, c.ClientSecret, c.EncryptionKey = getenv("APROVA_CLIENT_ID"), getenv("APROVA_CLIENT_SECRET"), getenv("APROVA_ENCRYPTION_KEY")
	c.readDBEnv(getenv)
	c.SMTPHost, c.SMTPPort, c.SMTPUser, c.SMTPPass = getenv("APROVA_SMTP_HOST"), get("APROVA_SMTP_PORT", "587"), getenv("APROVA_SMTP_USER"), getenv("APROVA_SMTP_PASSWORD")
	c.SMTPTLS = get("APROVA_SMTP_TLS", "starttls")
	c.IMAPHost, c.IMAPPort, c.IMAPUser, c.IMAPPass = getenv("APROVA_IMAP_HOST"), get("APROVA_IMAP_PORT", "993"), getenv("APROVA_IMAP_USER"), getenv("APROVA_IMAP_PASSWORD")
	c.TeamChat = getenv("APROVA_TEAM_CHAT")
	if c.trustedProxies, err = auth.ParseProxies(getenv("APROVA_TRUSTED_PROXIES")); err != nil {
		return nil, fmt.Errorf("%s: %w", f.name("APROVA_TRUSTED_PROXIES"), err)
	}
	c.Listen = get("APROVA_LISTEN", ":8080")
	if c.Timezone == "" {
		c.Timezone = "America/Sao_Paulo"
	}
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return nil, errors.New("config: timezone: not an IANA time zone name, e.g. America/Sao_Paulo")
	}
	c.loc = loc
	if c.routes, err = parseRoutes(c.InternalRoutes); err != nil {
		return nil, err
	}
	if c.Lang == "" {
		c.Lang = "en"
	}
	if c.Checks.InfoStaleDays == 0 {
		c.Checks.InfoStaleDays = 7
	}
	if err := c.validate(getenv); err != nil {
		return c, f.inFileWords(err)
	}
	return c, nil
}

// readDBEnv reads the database settings, which only the environment holds: the file's
// last good copy lives in that database (decision 0007).
func (c *Config) readDBEnv(getenv func(string) string) {
	get := func(k, fallback string) string {
		if v := getenv(k); v != "" {
			return v
		}
		return fallback
	}
	c.DBHost, c.DBPort, c.DBUser = getenv("APROVA_DB_HOST"), get("APROVA_DB_PORT", "5432"), get("APROVA_DB_USER", "aprova")
	c.DBPassword, c.DBName, c.DBSSLMode = getenv("APROVA_DB_PASSWORD"), get("APROVA_DB_NAME", "aprova"), get("APROVA_DB_SSLMODE", "prefer")
}

// httpsURL accepts a bare https origin. Plain http only on 127.0.0.1, for local
// development and tests.
func httpsURL(s string) (*url.URL, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return u, false
	}
	return u, u.Scheme == "https" || (u.Scheme == "http" && u.Hostname() == "127.0.0.1")
}

func (c *Config) validate(getenv func(string) string) error {
	c.Instance, c.BaseURL = strings.TrimRight(c.Instance, "/"), strings.TrimRight(c.BaseURL, "/")
	u, ok := httpsURL(c.Instance)
	if !ok {
		return errors.New("config: instance must be an https URL like https://example.social")
	}
	c.instanceHost = strings.ToLower(u.Host)
	if _, ok := httpsURL(c.BaseURL); !ok {
		return errors.New("config: base_url must be an https URL")
	}
	if !slices.Contains(supportedLangs, c.Lang) {
		return fmt.Errorf("config: lang must be one of %v", supportedLangs)
	}
	switch {
	case c.ClientID == "" || c.ClientSecret == "":
		return errors.New("APROVA_CLIENT_ID and APROVA_CLIENT_SECRET are required")
	case len(c.EncryptionKey) < 32:
		return errors.New("APROVA_ENCRYPTION_KEY must have at least 32 characters")
	case c.DBHost == "" || c.DBPassword == "":
		return errors.New("APROVA_DB_HOST and APROVA_DB_PASSWORD are required")
	}
	if err := c.validateSignIn(getenv); err != nil {
		return err
	}
	if c.SMTPTLS != "starttls" && c.SMTPTLS != "tls" {
		return errors.New("APROVA_SMTP_TLS must be starttls or tls")
	}
	c.Lookups.HIBPKey, c.Lookups.AbuseIPDBKey, c.Lookups.CleanTalkKey = getenv("APROVA_HIBP_KEY"), getenv("APROVA_ABUSEIPDB_KEY"), getenv("APROVA_CLEANTALK_KEY")
	if err := c.Lookups.Validate(); err != nil {
		return err
	}
	if c.Metrics.Check() != nil {
		return errors.New("config: metrics.listen must be host:port or :port, e.g. :9090")
	}
	if strings.Contains(c.ConfigSource, "://") && !strings.HasPrefix(c.ConfigSource, "https://") {
		return errors.New("config: config_source must be a label or an https link")
	}
	if c.TeamChat != "" {
		if u, err := url.Parse(c.TeamChat); err != nil || u.Scheme != "https" || u.Host == "" {
			return errors.New("team_chat must be an https URL")
		}
	}

	// Modules: nothing is on unless listed.
	if len(c.Modules) == 0 {
		return fmt.Errorf("config: modules is empty, so nothing would be approved; list some of %v, or all", module.Names())
	}
	if slices.Equal(c.Modules, []string{"all"}) {
		c.enabled = module.Names()
	} else {
		for _, m := range c.Modules {
			if _, ok := module.Lookup(m); !ok {
				return fmt.Errorf("config: module %q is not in this build (it has %v)", m, module.Names())
			}
		}
		c.enabled = slices.Clone(c.Modules)
	}

	if len(c.Services) == 0 {
		return errors.New("config: no services")
	}
	for id, s := range c.Services {
		if !validID(id) {
			return fmt.Errorf("config: service id %q: use lowercase letters, digits and dashes", id)
		}
		if !slices.Contains(c.enabled, s.Module) {
			return fmt.Errorf("config: service %s uses module %q, which is not in modules", id, s.Module)
		}
		su, ok := httpsURL(strings.TrimRight(s.URL, "/"))
		// An agent may be on plain http inside a private network: its requests
		// are signed, and it holds nothing the app doesn't.
		if !ok && s.Module == "agent" && su != nil && su.Scheme == "http" && su.Host != "" && su.User == nil && su.RawQuery == "" && (su.Path == "" || su.Path == "/") {
			ok = true
		}
		if !ok {
			return fmt.Errorf("config: service %s: url must be https", id)
		}
		s.URL = strings.TrimRight(s.URL, "/")
		if s.Name == "" {
			s.Name = su.Host
		}
		switch s.Auth {
		case "moderator":
			// The moderator's own token acts, so the service must be on a sign-in
			// instance, and only people signed in there can use it (see the profile check).
			s.signIn = c.signInByHost(su.Host)
			if s.signIn == nil {
				return fmt.Errorf("config: service %s: auth moderator only works on a sign-in instance (instance, or a sign_in url)", id)
			}
			if s.DigestTokenEnv != "" {
				s.digestToken = getenv(s.DigestTokenEnv)
				if s.digestToken == "" {
					return fmt.Errorf("config: service %s: %s is empty", id, s.DigestTokenEnv)
				}
			}
			if s.ActTokenEnv != "" {
				s.actToken = getenv(s.ActTokenEnv)
				if s.actToken == "" {
					return fmt.Errorf("config: service %s: %s is empty", id, s.ActTokenEnv)
				}
			}
		case "token":
			if s.ActTokenEnv != "" {
				return fmt.Errorf("config: service %s: act_token_env is only for auth: moderator (auth token already acts with token_env)", id)
			}
			if s.TokenEnv == "" || getenv(s.TokenEnv) == "" {
				return fmt.Errorf("config: service %s: auth token needs token_env set to a non-empty variable", id)
			}
			s.token = getenv(s.TokenEnv)
			s.digestToken = s.token
		default:
			return fmt.Errorf("config: service %s: auth must be moderator or token", id)
		}
	}

	if len(c.Profiles) == 0 {
		return errors.New("config: no profiles")
	}
	c.serviceProfile = map[string]string{}
	for id, p := range c.Profiles {
		if !validID(id) {
			return fmt.Errorf("config: profile id %q: use lowercase letters, digits and dashes", id)
		}
		p.id = id
		if p.Name == "" {
			p.Name = id
		}
		if len(p.Services) == 0 || len(p.Approve) == 0 || len(p.EscalateTo) == 0 {
			return fmt.Errorf("config: profile %s needs services, approve and escalate_to", id)
		}
		for _, list := range []*[]string{&p.Approve, &p.BulkReject, &p.EscalateTo} {
			for i, r := range *list {
				k, err := c.parseRole(r)
				if err != nil {
					return fmt.Errorf("config: profile %s: %w", id, err)
				}
				(*list)[i] = k
			}
		}
		for _, s := range p.Services {
			if _, ok := c.Services[s]; !ok {
				return fmt.Errorf("config: profile %s: services lists one that is not under services", id)
			}
			if other, dup := c.serviceProfile[s]; dup {
				return fmt.Errorf("config: service %s is in profiles %s and %s; use one", s, other, id)
			}
			c.serviceProfile[s] = id
			// An auth: moderator service acts with the token of whoever is signed in, which
			// works only on that person's own instance: every role of its profile must be
			// one of that instance, so nobody signed in elsewhere sees it.
			if si := c.Services[s].signIn; si != nil {
				for _, r := range slices.Concat(p.Approve, p.BulkReject, p.EscalateTo) {
					if roleInstance(r) != si.key {
						return fmt.Errorf("config: profile %s: service %s uses auth moderator on %s, so every role of the profile must be a role there (%q is not)", id, s, si.host, r)
					}
				}
			}
			// The approval e-mail links to the service: never an internal address.
			if sc := c.Services[s]; p.Mail.Approve && !strings.HasPrefix(sc.publicURL(), "https://") {
				return fmt.Errorf("config: profile %s: approve e-mail on, but service %s has no https address; set public_url", id, s)
			}
		}
		r := &p.Review
		if r.Quorum == 0 {
			r.Quorum = 2 // a majority of a panel of three: the third vote can't change it
		}
		if r.Quorum < 1 || r.Quorum > 10 {
			return fmt.Errorf("config: profile %s: quorum must be 1 to 10", id)
		}
		if r.OnConflict == "" {
			r.OnConflict = "escalate"
		}
		if r.OnConflict != "escalate" && r.OnConflict != "block" {
			return fmt.Errorf("config: profile %s: on_conflict must be escalate or block", id)
		}
		if r.RejectUnansweredHours < 0 || r.RejectUnansweredHours > 24*30 {
			return fmt.Errorf("config: profile %s: reject_unanswered_hours must be 0 (off) to 720", id)
		}
		if r.ResetOnNewInfo == nil {
			yes := true
			r.ResetOnNewInfo = &yes
		}
		for _, chk := range r.RequiredChecks {
			if !slices.Contains(coreChecks, chk) {
				return fmt.Errorf("config: profile %s: unknown check %q (known: %v)", id, chk, coreChecks)
			}
		}
		if p.Mail.Lang == "" {
			p.Mail.Lang = c.Lang
		}
		if !slices.Contains(supportedLangs, p.Mail.Lang) {
			return fmt.Errorf("config: profile %s: mail lang must be one of %v", id, supportedLangs)
		}
		if d := p.MastodonDM; d != nil {
			if d.TokenEnv == "" || getenv(d.TokenEnv) == "" {
				return fmt.Errorf("config: profile %s: mastodon_dm needs token_env set to a non-empty variable", id)
			}
			d.token = getenv(d.TokenEnv)
			for _, list := range []*[]string{&d.Recipients, &d.EscalationRecipients} {
				for i, h := range *list {
					h = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@"))
					if !localHandle.MatchString(h) {
						return fmt.Errorf("config: profile %s: mastodon_dm recipient %q must be a local username", id, (*list)[i])
					}
					(*list)[i] = h
				}
			}
			if len(d.RecipientRoleIDs)+len(d.EscalationRoleIDs) > 0 {
				if d.LookupTokenEnv == "" || getenv(d.LookupTokenEnv) == "" {
					return fmt.Errorf("config: profile %s: mastodon_dm role ids need lookup_token_env set to a non-empty variable", id)
				}
				d.lookupToken = getenv(d.LookupTokenEnv)
			}
			if len(d.Recipients)+len(d.EscalationRecipients)+len(d.RecipientRoleIDs)+len(d.EscalationRoleIDs) == 0 {
				return fmt.Errorf("config: profile %s: mastodon_dm has no recipients", id)
			}
			for _, h := range d.DigestHours {
				if h < 0 || h > 23 {
					return fmt.Errorf("config: profile %s: mastodon_dm digest_hours must be 0-23", id)
				}
			}
		}
		if p.MattermostWebhookEnv != "" {
			p.mattermost = getenv(p.MattermostWebhookEnv)
			if _, ok := webhookURL(p.mattermost); !ok {
				return fmt.Errorf("config: profile %s: %s must be an https webhook URL", id, p.MattermostWebhookEnv)
			}
		}
	}
	for id := range c.Services {
		if _, ok := c.serviceProfile[id]; !ok {
			return fmt.Errorf("config: service %s is in no profile", id)
		}
	}
	return nil
}

var localHandle = regexp.MustCompile(`^[a-z0-9_]{1,30}$`)

// hostName is a sign-in host: DNS labels, and a port only when the URL has one.
var hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?)*(:[0-9]{1,5})?$`)

func webhookURL(s string) (*url.URL, bool) {
	u, err := url.Parse(s)
	return u, err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http" && u.Hostname() == "127.0.0.1")
}

func validID(s string) bool {
	if s == "" || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// moderatorScopes reports whether sign-in on si must ask for the admin scopes:
// only where an auth: moderator service lives.
func (c *Config) moderatorScopes(si *SignIn) bool {
	for _, s := range c.Services {
		if s.Auth == "moderator" && s.signIn == si {
			return true
		}
	}
	return false
}

// validateSignIn builds the list of sign-in instances: the primary (instance,
// APROVA_CLIENT_ID, APROVA_CLIENT_SECRET) and each sign_in entry with its own app.
func (c *Config) validateSignIn(getenv func(string) string) error {
	c.signIns = []*SignIn{{URL: c.Instance, Name: c.instanceHost, key: "", host: c.instanceHost, clientID: c.ClientID, clientSecret: c.ClientSecret}}
	for i, si := range c.SignIn {
		if si == nil {
			return fmt.Errorf("config: sign_in %d is empty", i+1)
		}
		si.URL = strings.TrimRight(si.URL, "/")
		u, ok := httpsURL(si.URL)
		if !ok {
			return fmt.Errorf("config: sign_in %d: url must be an https URL like https://example.social", i+1)
		}
		si.host = strings.ToLower(u.Host)
		if !hostName.MatchString(si.host) {
			return fmt.Errorf("config: sign_in %d: %q is not a host name", i+1, si.host)
		}
		if c.signInByHost(si.host) != nil {
			return fmt.Errorf("config: sign_in %d: listed twice, or it is the primary instance", i+1)
		}
		if si.ClientIDEnv == "" || si.ClientSecretEnv == "" {
			return fmt.Errorf("config: sign_in %d needs client_id_env and client_secret_env", i+1)
		}
		si.clientID, si.clientSecret = getenv(si.ClientIDEnv), getenv(si.ClientSecretEnv)
		if si.clientID == "" || si.clientSecret == "" {
			return fmt.Errorf("config: sign_in %d: %s and %s must be set", i+1, si.ClientIDEnv, si.ClientSecretEnv)
		}
		if si.Name == "" {
			si.Name = si.host
		}
		si.key = si.host
		c.signIns = append(c.signIns, si)
	}
	return nil
}

func (c *Config) signInByHost(host string) *SignIn {
	host = strings.ToLower(host)
	for _, si := range c.signIns {
		if si.host == host {
			return si
		}
	}
	return nil
}

// signInByKey finds the instance an identity belongs to; nil when it is no longer
// configured, and then the session ends: it never falls back to the primary.
func (c *Config) signInByKey(key string) *SignIn {
	for _, si := range c.signIns {
		if si.key == key {
			return si
		}
	}
	return nil
}

func (c *Config) signInHosts() []string {
	var out []string
	for _, si := range c.signIns {
		out = append(out, si.host)
	}
	return out
}

// SignIns lists the instances people sign in with, the primary first.
func (c *Config) SignIns() []*SignIn { return c.signIns }

// parseRole turns a role as the config writes it into a role key: "Sábios" (a role
// on the primary) stays "Sábios", "host:Admin" becomes "host:Admin" for another
// sign-in instance, and "primary-host:Sábios" becomes "Sábios". A colon in any other
// place is an error: a role name with a colon can't be named.
func (c *Config) parseRole(r string) (string, error) {
	r = strings.TrimSpace(r)
	var best *SignIn
	for _, si := range c.signIns {
		if strings.HasPrefix(strings.ToLower(r), si.host+":") && (best == nil || len(si.host) > len(best.host)) {
			best = si
		}
	}
	name := r
	if best != nil {
		name = r[len(best.host)+1:]
	}
	switch {
	case name == "":
		return "", fmt.Errorf("role %q has no name", r)
	case strings.Contains(name, ":"):
		return "", fmt.Errorf("role %q: unknown instance; qualify a role with the host of the instance or a sign_in entry", r)
	case best == nil:
		return name, nil
	}
	return roleKey(best.key, name), nil
}

// roleKey is how a role is matched against the profiles: the bare name on the
// primary (key ""), "host:Name" on another instance. A role whose name has a colon
// gets no key at all, on any instance: with no colon in the name, a key splits back
// into exactly one (instance, role) pair at its last colon, so a crafted name
// ("x:Admin") can never pose as another instance's role.
func roleKey(key, name string) string {
	if name == "" || strings.Contains(name, ":") {
		return ""
	}
	if key == "" {
		return name
	}
	return key + ":" + name
}

// roleInstance is the instance key of a role key.
func roleInstance(k string) string {
	if i := strings.LastIndex(k, ":"); i >= 0 {
		return k[:i]
	}
	return ""
}

// SMTPEnabled reports whether aprova can e-mail applicants.
func (c *Config) SMTPEnabled() bool { return c.SMTPHost != "" }

// Enabled lists the modules turned on.
func (c *Config) Enabled() []string { return c.enabled }
