package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/confkit"
	"gitlab.gutocarvalho.net/open/base/goweb/lookup"
	"go.yaml.in/yaml/v3"
)

// aprova.yaml, YAML first (decisions 0007 and 0008). The file APROVA_CONFIG names always held
// the instance, the services, the profiles and the texts. Since 0.28 it also holds the settings
// that were only variables, and since 0.29 only the file does: each key below stands for one
// former APROVA_* variable and goes through the checks the variable always did. A former setting
// variable still set in the environment refuses the start (checkFormerEnv), naming the variable
// and its key, never the value: it would otherwise be silently ignored. Errors name the key,
// never the value.
//
// Secrets are never in the file. Fixed variables: APROVA_CLIENT_ID, APROVA_CLIENT_SECRET,
// APROVA_ENCRYPTION_KEY, the database (APROVA_DB_*: the file's last good copy lives there),
// APROVA_LISTEN (the healthcheck reads it) and APROVA_CONFIG. The other secrets keep their
// variable, and a *_env key may name another one: its own default or a name outside APROVA_*,
// named by no other key, and set.
//
// The modules' credentials (services.*.token_env, digest_token_env, act_token_env,
// sign_in[].client_*_env, profiles.*.mattermost_webhook_env, mastodon_dm.*_env) were always
// variable names in the file, and they live with their service or profile: a service of a
// module left out of the build (no_<name>) is refused with its keys. They may name any
// variable except aprova's own (the fixed ones, the ones the keys below stand for, and those
// the *_env keys below name): a token sent to an app must never be the encryption key or the
// SMTP password. Two of them may still share a variable (one read token for the digest and the
// DM lookup), as in 0.27.
//
// aprova reads the file again every 30 s. lang and config_source change at once; everything
// else (services, profiles, roles, quorum, checks, sign-in, mail and the settings below) is
// built at start and waits for a restart, which the log names. A file that does not load is
// refused, logged with the reason, and the last good one stays (kept in the database, so a
// restart with a broken file still starts on it).

// SMTPConfig is the smtp section: APROVA_SMTP_*.
type SMTPConfig struct {
	Host        *string `yaml:"host"`
	Port        *int    `yaml:"port"`
	TLS         *string `yaml:"tls"`
	User        *string `yaml:"user"`
	PasswordEnv *string `yaml:"password_env"`
}

// IMAPConfig is the imap section: APROVA_IMAP_* (always IMAPS).
type IMAPConfig struct {
	Host        *string `yaml:"host"`
	Port        *int    `yaml:"port"`
	User        *string `yaml:"user"`
	PasswordEnv *string `yaml:"password_env"`
}

// LookupsConfig is goweb's lookups plus the names of the variables with the paid providers' keys.
type LookupsConfig struct {
	lookup.Config   `yaml:",inline"`
	HIBPKeyEnv      *string `yaml:"hibp_key_env"`
	AbuseIPDBKeyEnv *string `yaml:"abuseipdb_key_env"`
	CleanTalkKeyEnv *string `yaml:"cleantalk_key_env"`
}

// fileKey is one key of aprova.yaml and the variable it stands for. A secret key (*_env) holds
// the name of the variable that holds the value; the others hold the value.
type fileKey struct {
	key, env string
	secret   bool
}

// fileKeys: every key that stands for a variable (a setting's former one, or a secret's
// default), in the file's order (config.example.yaml sets
// them all, TestExampleHasEveryKey).
var fileKeys = []fileKey{
	{key: "trusted_proxies", env: "APROVA_TRUSTED_PROXIES"},
	{key: "smtp.host", env: "APROVA_SMTP_HOST"},
	{key: "smtp.port", env: "APROVA_SMTP_PORT"},
	{key: "smtp.tls", env: "APROVA_SMTP_TLS"},
	{key: "smtp.user", env: "APROVA_SMTP_USER"},
	{key: "smtp.password_env", env: "APROVA_SMTP_PASSWORD", secret: true},
	{key: "imap.host", env: "APROVA_IMAP_HOST"},
	{key: "imap.port", env: "APROVA_IMAP_PORT"},
	{key: "imap.user", env: "APROVA_IMAP_USER"},
	{key: "imap.password_env", env: "APROVA_IMAP_PASSWORD", secret: true},
	{key: "team_chat_env", env: "APROVA_TEAM_CHAT", secret: true},
	{key: "lookups.hibp_key_env", env: "APROVA_HIBP_KEY", secret: true},
	{key: "lookups.abuseipdb_key_env", env: "APROVA_ABUSEIPDB_KEY", secret: true},
	{key: "lookups.cleantalk_key_env", env: "APROVA_CLEANTALK_KEY", secret: true},
}

// checkFormerEnv refuses an environment that still sets a former setting variable (a non-secret
// fileKey's): since 0.29 aprova reads those settings only from aprova.yaml. The error names each
// variable and its key, never the value.
func checkFormerEnv(getenv func(string) string) error {
	var set []string
	for _, k := range fileKeys {
		if !k.secret && getenv(k.env) != "" {
			set = append(set, fmt.Sprintf("%s (now %s)", k.env, k.key))
		}
	}
	if len(set) == 0 {
		return nil
	}
	return fmt.Errorf("config: the environment sets %s: since 0.29 these settings come only from aprova.yaml; move each to its key and remove the variable", strings.Join(set, ", "))
}

// envOnly are aprova's variables no key stands for: where it runs, the database and the
// fixed secrets.
var envOnly = []string{"APROVA_CONFIG", "APROVA_LISTEN", "APROVA_CLIENT_ID", "APROVA_CLIENT_SECRET", "APROVA_ENCRYPTION_KEY",
	"APROVA_DB_HOST", "APROVA_DB_PORT", "APROVA_DB_USER", "APROVA_DB_PASSWORD", "APROVA_DB_NAME", "APROVA_DB_SSLMODE"}

// liveKeys change without a restart.
var liveKeys = []string{"lang", "config_source"}

func keyOf(env string) (fileKey, bool) {
	for _, k := range fileKeys {
		if k.env == env {
			return k, true
		}
	}
	return fileKey{}, false
}

// fileSettings is what the file's keys set: values by variable name, and for secrets the name
// of the variable that holds them (alias). No secret value is ever held here.
type fileSettings struct {
	vals  map[string]string // APROVA_SMTP_HOST → "smtp.example"
	alias map[string]string // APROVA_SMTP_PASSWORD → MAIL_PASSWORD
}

func (f fileSettings) has(env string) bool {
	_, v := f.vals[env]
	_, a := f.alias[env]
	return v || a
}

// name is how an error calls a setting: always its key (the file is the only place for it); a
// secret by its key when the file names its variable, else by the variable.
func (f fileSettings) name(env string) string {
	if k, ok := keyOf(env); ok && (!k.secret || f.has(env)) {
		return k.key
	}
	return env
}

// envName is the variable that holds a secret: the one the file names, else its default.
func (f fileSettings) envName(env string) string {
	if n, ok := f.alias[env]; ok {
		return n
	}
	return env
}

// over is getenv with the file in front: the settings only from the file (a key it leaves out
// reads as unset, never the former variable), its secrets from the variables it names (or their
// defaults); the environment for everything else.
func (f fileSettings) over(getenv func(string) string) func(string) string {
	return func(k string) string {
		if v, ok := f.vals[k]; ok {
			return v
		}
		if n, ok := f.alias[k]; ok {
			return getenv(n)
		}
		if fk, ok := keyOf(k); ok && !fk.secret {
			return ""
		}
		return getenv(k)
	}
}

// keys are the file keys it sets, in the file's order.
func (f fileSettings) keys() []string {
	var out []string
	for _, k := range fileKeys {
		if f.has(k.env) {
			out = append(out, k.key)
		}
	}
	return out
}

// fileSettings checks the shape of the keys that stand for variables: empty values, list
// entries, ports, variable names. Their values are checked as the variables always were.
func (c *Config) fileSettings() (fileSettings, error) {
	f := fileSettings{vals: map[string]string{}, alias: map[string]string{}}
	var errs []error
	fail := func(env, why string) {
		k, _ := keyOf(env)
		errs = append(errs, fmt.Errorf("%s: %s", k.key, why))
	}
	str := func(env string, v *string) {
		if v == nil {
			return
		}
		if strings.TrimSpace(*v) == "" {
			fail(env, "empty (leave the key out instead)")
			return
		}
		f.vals[env] = strings.TrimSpace(*v)
	}
	port := func(env string, v *int) {
		if v == nil {
			return
		}
		if *v < 1 || *v > 65535 {
			fail(env, "a port, 1-65535")
			return
		}
		f.vals[env] = strconv.Itoa(*v)
	}
	secret := func(env string, v *string) {
		if v == nil {
			return
		}
		k, _ := keyOf(env)
		if err := confkit.CheckEnvName(k.key, *v); err != nil {
			errs = append(errs, err)
			return
		}
		if *v == "" {
			fail(env, "empty (leave the key out to read "+env+")")
			return
		}
		// a key reads its own variable or one outside aprova's: never another APROVA_* (the
		// database password, the encryption key or a module's token would go where this one's
		// goes: an SMTP server, a lookup provider)
		if *v != env && strings.HasPrefix(*v, "APROVA_") {
			errs = append(errs, fmt.Errorf("%s: %s is aprova's own variable for something else; name %s or a variable outside APROVA_*", k.key, *v, env))
			return
		}
		for _, other := range fileKeys {
			if name, ok := f.alias[other.env]; ok && name == *v {
				errs = append(errs, fmt.Errorf("%s: %s is already named by %s; each secret needs its own variable", k.key, *v, other.key))
				return
			}
		}
		f.alias[env] = *v
	}
	if c.TrustedProxies != nil {
		for _, e := range c.TrustedProxies {
			if strings.TrimSpace(e) == "" || strings.Contains(e, ",") {
				fail("APROVA_TRUSTED_PROXIES", "one address or CIDR per entry, none empty")
				break
			}
		}
		// [] is "none", as the variable left empty
		f.vals["APROVA_TRUSTED_PROXIES"] = strings.Join(c.TrustedProxies, ",")
	}
	if s := c.SMTP; s != nil {
		str("APROVA_SMTP_HOST", s.Host)
		port("APROVA_SMTP_PORT", s.Port)
		str("APROVA_SMTP_TLS", s.TLS)
		str("APROVA_SMTP_USER", s.User)
		secret("APROVA_SMTP_PASSWORD", s.PasswordEnv)
	}
	if s := c.IMAP; s != nil {
		str("APROVA_IMAP_HOST", s.Host)
		port("APROVA_IMAP_PORT", s.Port)
		str("APROVA_IMAP_USER", s.User)
		secret("APROVA_IMAP_PASSWORD", s.PasswordEnv)
	}
	secret("APROVA_TEAM_CHAT", c.TeamChatEnv)
	secret("APROVA_HIBP_KEY", c.Lookups.HIBPKeyEnv)
	secret("APROVA_ABUSEIPDB_KEY", c.Lookups.AbuseIPDBKeyEnv)
	secret("APROVA_CLEANTALK_KEY", c.Lookups.CleanTalkKeyEnv)
	if len(errs) > 0 {
		return fileSettings{}, errs[0]
	}
	return f, nil
}

// checkAliases: each variable a *_env key names must be set (the error names the variable,
// never a value).
func (f fileSettings) checkAliases(getenv func(string) string) error {
	for _, k := range fileKeys {
		if n, ok := f.alias[k.env]; ok {
			if _, err := confkit.Env(k.key, n, getenv); err != nil {
				return err
			}
		}
	}
	return nil
}

// moduleEnvKey is a variable name a module's service, a sign-in instance or a profile reads.
type moduleEnvKey struct{ key, name string }

func (c *Config) moduleEnvKeys() []moduleEnvKey {
	var out []moduleEnvKey
	add := func(key, name string) {
		if name != "" {
			out = append(out, moduleEnvKey{key, name})
		}
	}
	for i, si := range c.SignIn {
		if si != nil {
			add(fmt.Sprintf("sign_in[%d].client_id_env", i), si.ClientIDEnv)
			add(fmt.Sprintf("sign_in[%d].client_secret_env", i), si.ClientSecretEnv)
		}
	}
	for _, id := range sortedKeys(c.Services) {
		s := c.Services[id]
		if s == nil {
			continue
		}
		add("services."+id+".token_env", s.TokenEnv)
		add("services."+id+".digest_token_env", s.DigestTokenEnv)
		add("services."+id+".act_token_env", s.ActTokenEnv)
	}
	for _, id := range sortedKeys(c.Profiles) {
		p := c.Profiles[id]
		if p == nil {
			continue
		}
		add("profiles."+id+".mattermost_webhook_env", p.MattermostWebhookEnv)
		if d := p.MastodonDM; d != nil {
			add("profiles."+id+".mastodon_dm.token_env", d.TokenEnv)
			add("profiles."+id+".mastodon_dm.lookup_token_env", d.LookupTokenEnv)
		}
	}
	return out
}

// checkModuleEnvNames refuses a module's credential that names one of aprova's own variables:
// its value would be sent to that app.
func (c *Config) checkModuleEnvNames() error {
	own := map[string]string{} // variable → why it is aprova's
	for _, v := range envOnly {
		own[v] = v
	}
	for _, k := range fileKeys {
		own[k.env] = k.env
		if n, ok := c.file.alias[k.env]; ok {
			own[n] = k.key
		}
	}
	for _, m := range c.moduleEnvKeys() {
		if why, ok := own[m.name]; ok {
			if why == m.name {
				return fmt.Errorf("%s: %s is aprova's own variable; name a variable of its own", m.key, m.name)
			}
			return fmt.Errorf("%s: %s is already named by %s; each secret needs its own variable", m.key, m.name, why)
		}
	}
	return nil
}

var (
	varName = regexp.MustCompile(`\bAPROVA_[A-Z0-9_]+\b`)
	// a quoted value in an error ("got %q"): never echoed, it could be a secret pasted under the
	// wrong key
	quotedValue = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
)

// inFileWords says an error in the file's words for the keys the file sets
// ("APROVA_SMTP_TLS must be starttls or tls" → "smtp.tls must be starttls or tls").
func (f fileSettings) inFileWords(err error) error {
	return errors.New(varName.ReplaceAllStringFunc(err.Error(), f.name))
}

// scrub drops quoted values from an error.
func scrub(err error) error {
	return errors.New(quotedValue.ReplaceAllString(err.Error(), "a value"))
}

// flatten lists the file's keys as dotted paths with a fingerprint of each value (a list is one
// value), to name the keys a new file changes. Values stay in memory, never in a log.
func flatten(raw []byte) map[string]string {
	out := map[string]string{}
	var n yaml.Node
	if yaml.Unmarshal(raw, &n) != nil || n.Kind != yaml.DocumentNode || len(n.Content) != 1 {
		return out
	}
	var walk func(prefix string, n *yaml.Node)
	walk = func(prefix string, n *yaml.Node) {
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i].Value
				if prefix != "" {
					k = prefix + "." + k
				}
				walk(k, n.Content[i+1])
			}
			return
		}
		b, _ := yaml.Marshal(n)
		out[prefix] = string(b)
	}
	walk("", n.Content[0])
	return out
}

// loaded is one accepted aprova.yaml: the config built from it and its keys, for the diff.
type loaded struct {
	cfg  *Config
	keys map[string]string
}

// ConfigFile is aprova.yaml while the server runs: the reloader, what the process started with
// (the keys that differ from it, outside the live ones, wait for a restart) and the database
// that keeps the last good copy.
type ConfigFile struct {
	path    string
	rl      *confkit.Reloader[*loaded]
	started *loaded
	db      *store
}

// configEvery is how often the file is read again; configSettle is confkit's wait before
// reading a changed file a second time (0: its default, 1 s; the tests turn it off).
var (
	configEvery  = 30 * time.Second
	configSettle time.Duration
)

// OpenConfigFile opens aprova's database from APROVA_DB_* and reads path with its last good
// copy there (confkit_last_good, schema.sql): a restart on a broken file starts on that copy,
// and says so. A file is accepted only when it passes every check together with the environment.
func OpenConfigFile(ctx context.Context, path string) (*ConfigFile, error) {
	if err := checkFormerEnv(os.Getenv); err != nil {
		return nil, err
	}
	var dbc Config
	dbc.readDBEnv(os.Getenv)
	if dbc.DBHost == "" || dbc.DBPassword == "" {
		return nil, errors.New("APROVA_DB_HOST and APROVA_DB_PASSWORD are required")
	}
	db, err := openStore(ctx, &dbc)
	if err != nil {
		return nil, err
	}
	cf, err := openConfigFile(path, os.Getenv, pgLastGood{db})
	if err != nil {
		db.pool.Close()
		return nil, err
	}
	cf.db = db
	cf.logStart()
	return cf, nil
}

func openConfigFile(path string, getenv func(string) string, lg confkit.LastGood) (*ConfigFile, error) {
	// before the file: no copy of it, the last good one included, can start with these set
	if err := checkFormerEnv(getenv); err != nil {
		return nil, err
	}
	parse := func(b []byte) (*loaded, error) {
		c, err := ParseConfig(b, getenv)
		if err != nil {
			return nil, err
		}
		if c.ConfigSource == "" {
			c.ConfigSource = path
		}
		return &loaded{cfg: c, keys: flatten(b)}, nil
	}
	rl, err := confkit.NewReloader(path, confkit.Options{LastGood: lg, Settle: configSettle}, parse)
	if err != nil {
		return nil, fmt.Errorf("APROVA_CONFIG %s: %v", path, err)
	}
	l, _ := rl.Current()
	return &ConfigFile{path: path, rl: rl, started: l}, nil
}

// Config is the configuration the process started with.
func (cf *ConfigFile) Config() *Config { return cf.started.cfg }

func (cf *ConfigFile) logStart() {
	_, st := cf.rl.Current()
	switch {
	case st.FromLastGood:
		log.Printf("config: %s refused (%v); started on the last good copy from the database", cf.path, st.Err)
	case st.Err != nil:
		log.Printf("config: %s (%s) loaded; %v (apply schema.sql as the owner)", cf.path, st.Digest, st.Err)
	default:
		log.Printf("config: %s (%s) loaded", cf.path, st.Digest)
	}
	f := cf.started.cfg.file
	if keys := f.keys(); len(keys) > 0 {
		log.Printf("config: from the file: %s", strings.Join(keys, ", "))
	}
}

// restartOnly are the keys, outside the live ones, where l differs from what the process
// started with.
func (cf *ConfigFile) restartOnly(l *loaded) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range []map[string]string{cf.started.keys, l.keys} {
		for k := range m {
			if seen[k] || slices.Contains(liveKeys, k) {
				continue
			}
			seen[k] = true
			a, inA := cf.started.keys[k]
			b, inB := l.keys[k]
			if a != b || inA != inB {
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// liveSettings are the settings a new file changes at once (liveKeys).
type liveSettings struct {
	lang, configSource string
}

// liveCfg is what the pages read: the live settings in force (the start's until a file
// changes them).
func (s *Server) liveCfg() liveSettings {
	if l := s.live.Load(); l != nil {
		return *l
	}
	return liveSettings{lang: s.cfg.Lang, configSource: s.cfg.ConfigSource}
}

// applyConfig takes a new aprova.yaml while running: lang and config_source at once, the rest
// named in the log as waiting for a restart. The reloader only hands over a file that passed
// every check.
func (s *Server) applyConfig(l *loaded) {
	s.live.Store(&liveSettings{lang: l.cfg.Lang, configSource: l.cfg.ConfigSource})
	_, st := s.file.rl.Current()
	msg := fmt.Sprintf("config: %s (%s) applied: lang %s", st.Path, st.Digest, l.cfg.Lang)
	if p := s.file.restartOnly(l); len(p) > 0 {
		msg += "; restart to apply " + strings.Join(p, ", ")
	}
	log.Print(msg)
}

// watchConfig reads aprova.yaml again every configEvery until ctx ends.
func (s *Server) watchConfig(ctx context.Context) {
	s.file.rl.Run(ctx, configEvery, s.applyConfig, func(err error) {
		log.Printf("config: %s refused, still on the last good one: %v", s.file.path, err)
	})
}
