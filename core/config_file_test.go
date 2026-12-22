package core

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// prodYAML has the shape of production's aprova.yaml (k8s-config apps/aprova/configmap.yaml):
// two sign-in instances, an auth: moderator service with digest and act tokens, token services
// of every module it runs, two agents, three profiles, the bot's DMs by role with the digest
// token as the lookup token, the lookups. Hosts and texts are fake.
const prodYAML = `instance: https://bolha.example
base_url: https://aprova.example
sign_in:
  - url: https://jorn.example
    name: jorn.example
    client_id_env: APROVA_JORNALISMO_CLIENT_ID
    client_secret_env: APROVA_JORNALISMO_CLIENT_SECRET
internal_routes:
  bolha.example: http://web.bolha.svc.cluster.local:3000
lang: pt-BR
config_source: https://git.example/k8s-config/-/blob/main/apps/aprova/configmap.yaml
modules: [mastodon, lemmy, forgejo, peertube, gitlab, agent]
services:
  bolha-us:
    module: mastodon
    name: bolha.example
    url: https://bolha.example
    auth: moderator
    digest_token_env: APROVA_BOLHAUS_TOKEN
    act_token_env: APROVA_BOLHAUS_ACT_TOKEN
  bolha-forum:
    module: lemmy
    url: https://forum.example
    auth: token
    token_env: APROVA_FORUM_TOKEN
  bolha-dev:
    module: forgejo
    url: https://dev.example
    auth: token
    token_env: APROVA_DEV_TOKEN
  bolha-tube:
    module: peertube
    url: https://tube.example
    auth: token
    token_env: APROVA_TUBE_TOKEN
  gitlab-gcn:
    module: gitlab
    url: https://gitlab.example
    auth: token
    token_env: APROVA_GITLAB_TOKEN
  jornalismo-social:
    module: mastodon
    url: https://jorn.example
    auth: token
    token_env: APROVA_JORNALISMO_TOKEN
  bolha-review:
    module: agent
    public_url: https://review.example
    url: http://aprova-agent.review.svc.cluster.local:8090
    auth: token
    token_env: APROVA_REVIEW_AGENT_SECRET
  bolha-network:
    module: agent
    public_url: https://network.example
    url: http://aprova-agent.network.svc.cluster.local:8090
    auth: token
    token_env: APROVA_NETWORK_AGENT_SECRET
profiles:
  bolha:
    services: [bolha-us, bolha-forum, bolha-dev, bolha-tube, bolha-review, bolha-network]
    approve: [Guardians, Elders, Wizards, Founder]
    bulk_reject: [Elders, Founder]
    escalate_to: [Elders, Founder]
    mastodon_dm:
      token_env: APROVA_BOT_TOKEN
      recipient_role_ids: [2, 7, 4]
      escalation_role_ids: [7, 4]
      lookup_token_env: APROVA_BOLHAUS_TOKEN
      digest_hours: [8, 18]
    review: {quorum: 2, on_conflict: escalate, reset_on_new_info: true, required_checks: [bot_signal, disposable_email], reject_unanswered_hours: 24}
    mail: {from: "bolha <aprova@bolha.example>", reply_to: cadastro@bolha.example, lang: pt-BR, welcome: true}
  jornalismo:
    services: [jornalismo-social]
    approve: [Elders, Founder, "jorn.example:Owner", "jorn.example:Admin", "jorn.example:Moderator"]
    bulk_reject: [Elders, Founder, "jorn.example:Owner", "jorn.example:Admin"]
    escalate_to: [Elders, Founder, "jorn.example:Owner", "jorn.example:Admin"]
    mail: {from: "jorn <aprova@bolha.example>", reply_to: cadastro@bolha.example, lang: pt-BR, welcome: true}
  gcn:
    services: [gitlab-gcn]
    approve: [Elders, Founder]
    bulk_reject: [Elders, Founder]
    escalate_to: [Elders, Founder]
checks:
  disposable_domains: [tinyhost.shop]
  info_stale_days: 7
lookups:
  ip_info: https://ip.example
  breaches: [hibp, xon]
  reputation: [sfs, abuseipdb, cleantalk]
  domains: [iptools]
`

// prodSettings are the deployment's plain env entries (deployment.yaml, besides APROVA_CONFIG),
// with fake values.
var prodSettings = []struct{ k, v string }{
	{"APROVA_DB_HOST", "db.example"}, {"APROVA_DB_PORT", "6543"},
}

// formerSettings are the variables 0.27 read the settings from (0.28 still did, under the file),
// with fake values: since 0.29 each one in the environment refuses the start.
var formerSettings = []struct{ k, key, v string }{
	{"APROVA_TRUSTED_PROXIES", "trusted_proxies", "192.0.2.0/24"},
	{"APROVA_SMTP_HOST", "smtp.host", "old-smtp.example"}, {"APROVA_SMTP_PORT", "smtp.port", "2525"},
	{"APROVA_SMTP_TLS", "smtp.tls", "starttls"}, {"APROVA_SMTP_USER", "smtp.user", "old@bolha.example"},
	{"APROVA_IMAP_HOST", "imap.host", "old-imap.example"}, {"APROVA_IMAP_PORT", "imap.port", "1993"},
	{"APROVA_IMAP_USER", "imap.user", "old-cadastro@bolha.example"},
}

// prodSecrets are the keys of the aprova-env Secret (secret.yaml), with fake values.
var prodSecrets = []string{"APROVA_CLIENT_ID", "APROVA_CLIENT_SECRET", "APROVA_DB_PASSWORD", "APROVA_SMTP_PASSWORD",
	"APROVA_IMAP_PASSWORD", "APROVA_REVIEW_AGENT_SECRET", "APROVA_NETWORK_AGENT_SECRET", "APROVA_FORUM_TOKEN", "APROVA_DEV_TOKEN",
	"APROVA_TUBE_TOKEN", "APROVA_GITLAB_TOKEN", "APROVA_JORNALISMO_CLIENT_ID", "APROVA_JORNALISMO_CLIENT_SECRET",
	"APROVA_JORNALISMO_TOKEN", "APROVA_BOLHAUS_TOKEN", "APROVA_BOLHAUS_ACT_TOKEN", "APROVA_BOT_TOKEN", "APROVA_HIBP_KEY",
	"APROVA_ABUSEIPDB_KEY", "APROVA_CLEANTALK_KEY"}

// prodFileKeys are the settings production's file holds since 0.28.0 ("Adopting the file").
const prodFileKeys = `trusted_proxies: [192.0.2.0/24, 198.51.100.0/24]
smtp:
  host: smtp.example
  port: 587
  tls: starttls
  user: aprova@bolha.example
imap:
  host: imap.example
  user: cadastro@bolha.example
`

func prodEnv() map[string]string {
	env := map[string]string{}
	for _, k := range prodSecrets {
		env[k] = "fake-" + strings.ToLower(k)
	}
	env["APROVA_ENCRYPTION_KEY"] = strings.Repeat("e", 64)
	env["APROVA_TEAM_CHAT"] = "https://chat.example/invite/x"
	for _, s := range prodSettings {
		env[s.k] = s.v
	}
	return env
}

func getter(env map[string]string) func(string) string {
	return func(k string) string { return env[k] }
}

// withoutFileKeys clears what only says where a setting came from, so two configs built from
// the same settings compare equal.
func withoutFileKeys(c *Config) *Config {
	d := *c
	d.file, d.TrustedProxies, d.SMTP, d.IMAP, d.TeamChatEnv = fileSettings{}, nil, nil, nil, nil
	d.Lookups.HIBPKeyEnv, d.Lookups.AbuseIPDBKeyEnv, d.Lookups.CleanTalkKeyEnv = nil, nil, nil
	return &d
}

// TestFileOnly: production's file and environment build the config 0.28 built, the settings
// read only from the file; a key the file leaves out takes its default, never a variable; the
// secrets come from their default variables or the ones the file names.
func TestFileOnly(t *testing.T) {
	c, err := ParseConfig([]byte(prodYAML+prodFileKeys), getter(prodEnv()))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ got, want string }{
		{c.SMTPHost, "smtp.example"}, {c.SMTPPort, "587"}, {c.SMTPTLS, "starttls"}, {c.SMTPUser, "aprova@bolha.example"},
		{c.SMTPPass, "fake-aprova_smtp_password"}, {c.IMAPHost, "imap.example"}, {c.IMAPPort, "993"},
		{c.IMAPUser, "cadastro@bolha.example"}, {c.IMAPPass, "fake-aprova_imap_password"}, {c.DBHost, "db.example"},
		{c.DBPort, "6543"}, {c.DBUser, "aprova"}, {c.DBName, "aprova"}, {c.DBSSLMode, "prefer"}, {c.Listen, ":8080"},
		{c.TeamChat, "https://chat.example/invite/x"}, {c.Lookups.HIBPKey, "fake-aprova_hibp_key"},
		{c.Lookups.CleanTalkKey, "fake-aprova_cleantalk_key"}, {c.Services["bolha-us"].digestToken, "fake-aprova_bolhaus_token"},
		{c.Profiles["bolha"].MastodonDM.lookupToken, "fake-aprova_bolhaus_token"},
	} {
		if tc.got != tc.want {
			t.Errorf("production: got %q, want %q", tc.got, tc.want)
		}
	}
	if len(c.trustedProxies) != 2 || len(c.file.keys()) != 7 {
		t.Errorf("production: proxies %v, file keys %v", c.trustedProxies, c.file.keys())
	}

	// the keys left out: defaults (no mail, no trusted proxy)
	bare, err := ParseConfig([]byte(prodYAML), getter(prodEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if bare.SMTPHost != "" || bare.SMTPPort != "587" || bare.SMTPTLS != "starttls" || bare.IMAPHost != "" || bare.IMAPPort != "993" || len(bare.trustedProxies) != 0 {
		t.Errorf("defaults: smtp %q:%q %q, imap %q:%q, proxies %v", bare.SMTPHost, bare.SMTPPort, bare.SMTPTLS, bare.IMAPHost, bare.IMAPPort, bare.trustedProxies)
	}
	// trusted_proxies: [] is none
	none, err := ParseConfig([]byte(prodYAML+"trusted_proxies: []\n"), getter(prodEnv()))
	if err != nil || len(none.trustedProxies) != 0 {
		t.Errorf("trusted_proxies []: %v, %v", none.trustedProxies, err)
	}
	// a secret renamed: read from the variable the file names
	env := prodEnv()
	env["MAIL_PASSWORD"], env["HIBP"] = "renamed-smtp", "renamed-hibp"
	renamed, err := ParseConfig([]byte(prodYAML+"smtp:\n  password_env: MAIL_PASSWORD\nteam_chat_env: APROVA_TEAM_CHAT\n"), getter(env))
	if err != nil || renamed.SMTPPass != "renamed-smtp" || renamed.TeamChat != "https://chat.example/invite/x" {
		t.Errorf("smtp.password_env: %v", err)
	}
	lk, err := ParseConfig([]byte(strings.Replace(prodYAML, "  domains: [iptools]\n", "  domains: [iptools]\n  hibp_key_env: HIBP\n", 1)), getter(env))
	if err != nil || lk.Lookups.HIBPKey != "renamed-hibp" || lk.Lookups.CleanTalkKey != "fake-aprova_cleantalk_key" {
		t.Errorf("lookups.hibp_key_env: %v", err)
	}
}

// TestFormerEnvRefused: each former setting variable in the environment refuses the config and
// the start (even with a last good copy), the error naming the variable and its key, never the
// value; with or without the key in the file.
func TestFormerEnvRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aprova.yaml")
	if err := os.WriteFile(path, []byte(prodYAML+prodFileKeys), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range formerSettings {
		env := prodEnv()
		env[f.k] = f.v
		for _, doc := range []string{prodYAML, prodYAML + prodFileKeys} {
			_, err := ParseConfig([]byte(doc), getter(env))
			if err == nil || !strings.Contains(err.Error(), f.k+" (now "+f.key+")") || !strings.Contains(err.Error(), "aprova.yaml") {
				t.Errorf("%s: %v", f.k, err)
				continue
			}
			if strings.Contains(err.Error(), f.v) {
				t.Errorf("%s: the error shows the value: %v", f.k, err)
			}
		}
		lg := &memLastGood{body: []byte(prodYAML + prodFileKeys)}
		if _, err := openConfigFile(path, getter(env), lg); err == nil || !strings.Contains(err.Error(), f.k) {
			t.Errorf("%s: the start went on: %v", f.k, err)
		}
	}
	// all of them: one error names each
	env := prodEnv()
	for _, f := range formerSettings {
		env[f.k] = f.v
	}
	_, err := ParseConfig([]byte(prodYAML), getter(env))
	for _, f := range formerSettings {
		if err == nil || !strings.Contains(err.Error(), f.k+" (now "+f.key+")") {
			t.Errorf("all set, %s not named: %v", f.k, err)
		}
	}
	// set but empty is not set; the secrets' default variables stay
	env = prodEnv()
	env["APROVA_SMTP_HOST"] = ""
	if _, err := ParseConfig([]byte(prodYAML+prodFileKeys), getter(env)); err != nil {
		t.Errorf("empty variable, or a secret's default: %v", err)
	}
}

// TestEnvAliasRefused: a *_env key for one of aprova's secrets names its own variable or a fresh
// one outside APROVA_*, never the database password, the encryption key or another key's
// secret, and two keys never share one; a module's credential never names aprova's own.
func TestEnvAliasRefused(t *testing.T) {
	env := prodEnv()
	env["SHARED"], env["FRESH"] = "x", "y"
	for _, tc := range []struct{ doc, want string }{
		{"smtp:\n  password_env: APROVA_DB_PASSWORD\n", "smtp.password_env: APROVA_DB_PASSWORD is aprova's own"},
		{"smtp:\n  password_env: APROVA_BOT_TOKEN\n", "smtp.password_env: APROVA_BOT_TOKEN"},
		{"imap:\n  password_env: APROVA_ENCRYPTION_KEY\n", "imap.password_env: APROVA_ENCRYPTION_KEY"},
		{"team_chat_env: APROVA_CLIENT_SECRET\n", "team_chat_env: APROVA_CLIENT_SECRET"},
		{"smtp:\n  password_env: APROVA_IMAP_PASSWORD\n", "smtp.password_env: APROVA_IMAP_PASSWORD"}, // another key's default
		{"smtp:\n  password_env: SHARED\nimap:\n  password_env: SHARED\n", "already named by smtp.password_env"},
		{"smtp:\n  password_env: hunter2 secret\n", "smtp.password_env: not a variable name"},
		{"smtp:\n  password_env: NOT_SET_ANYWHERE\n", "NOT_SET_ANYWHERE is not set"},
	} {
		_, err := ParseConfig([]byte(prodYAML+tc.doc), getter(env))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: %v, want %q", tc.doc, err, tc.want)
		}
	}
	// a module's credential: never aprova's own variable, nor one an alias names
	for _, tc := range []struct{ old, new, want string }{
		{"token_env: APROVA_GITLAB_TOKEN", "token_env: APROVA_ENCRYPTION_KEY", "services.gitlab-gcn.token_env: APROVA_ENCRYPTION_KEY is aprova's own"},
		{"token_env: APROVA_FORUM_TOKEN", "token_env: APROVA_DB_PASSWORD", "services.bolha-forum.token_env: APROVA_DB_PASSWORD"},
		{"digest_token_env: APROVA_BOLHAUS_TOKEN", "digest_token_env: APROVA_SMTP_PASSWORD", "services.bolha-us.digest_token_env: APROVA_SMTP_PASSWORD"},
		{"token_env: APROVA_BOT_TOKEN", "token_env: APROVA_HIBP_KEY", "profiles.bolha.mastodon_dm.token_env: APROVA_HIBP_KEY"},
		{"client_secret_env: APROVA_JORNALISMO_CLIENT_SECRET", "client_secret_env: APROVA_CLIENT_SECRET", "sign_in[0].client_secret_env: APROVA_CLIENT_SECRET"},
		{"token_env: APROVA_DEV_TOKEN", "token_env: SHARED", "services.bolha-dev.token_env: SHARED is already named by smtp.password_env"},
	} {
		doc := strings.Replace(prodYAML, tc.old, tc.new, 1) + "smtp:\n  password_env: SHARED\n"
		_, err := ParseConfig([]byte(doc), getter(env))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.new, err, tc.want)
		}
	}
	// its own default, or a fresh name, is fine and is what gets read
	c, err := ParseConfig([]byte(prodYAML+"smtp:\n  password_env: APROVA_SMTP_PASSWORD\nimap:\n  password_env: FRESH\n"), getter(env))
	if err != nil || c.SMTPPass != "fake-aprova_smtp_password" || c.IMAPPass != "y" {
		t.Fatalf("own default and fresh name: %v", err)
	}
}

// TestFileErrorsNeverEchoValues: an error names the key, never what it holds (a secret pasted
// under the wrong key).
func TestFileErrorsNeverEchoValues(t *testing.T) {
	const secret = "hunter2SECRET"
	env := prodEnv()
	for _, tc := range []struct{ doc, want string }{
		{prodYAML + "smtp:\n  tls: " + secret + "\n", "smtp.tls must be starttls or tls"},
		{prodYAML + "smtp:\n  port: " + secret + "\n", "cannot unmarshal"},
		{prodYAML + "smtp:\n  port: 70000\n", "smtp.port: a port"},
		{prodYAML + "smtp:\n  host: ' '\n", "smtp.host: empty"},
		{prodYAML + "trusted_proxies: [" + secret + "]\n", "trusted_proxies"},
		{prodYAML + "trusted_proxies: ['10.0.0.0/8,10.1.0.0/16']\n", "trusted_proxies: one address"},
		{prodYAML + "smtp:\n  password: " + secret + "\n", "password"}, // a secret is not a key
		{prodYAML + "imap:\n  tls: tls\n", "tls"},                      // imap is always IMAPS
		{strings.Replace(prodYAML, "lang: pt-BR\nconfig", "lang: pt-BR\ntimezone: "+secret+"\nconfig", 1), "timezone"},
		{strings.Replace(prodYAML, "[Guardians,", "["+secret+":x,", 1), "role"},
		{strings.Replace(prodYAML, "modules: [mastodon,", "modules: ["+secret+", mastodon,", 1), "module"},
		{strings.Replace(prodYAML, "info_stale_days: 7", "info_stale_days: "+secret, 1), "cannot unmarshal"},
		{prodYAML + "---\nlang: en\n", "more than one"},
		{strings.Replace(prodYAML, "services: [gitlab-gcn]", "services: ["+secret+"]", 1), "services lists one"},
		{strings.Replace(prodYAML, "url: https://jorn.example\n    name", "url: https://"+strings.ToLower(secret)+".example\n    name", 1), "role"},
		{strings.Replace(prodYAML, "url: https://jorn.example\n    name", "url: https://bolha.example\n    name", 1), "sign_in 1: listed twice"},
		{strings.Replace(prodYAML, "bolha.example: http://web", secret+"/x: http://web", 1), "internal_routes"},
		{strings.Replace(prodYAML, ": http://web.bolha.svc.cluster.local:3000", ": ftp://"+secret, 1), "internal_routes"},
		{strings.Replace(prodYAML, "breaches: [hibp, xon]", "breaches: ["+secret+"]", 1), "breaches"},
		{strings.Replace(prodYAML, "reputation: [sfs,", "reputation: ["+secret+",", 1), "reputation"},
		{strings.Replace(prodYAML, "domains: [iptools]", "domains: ["+secret+"]", 1), "domains"},
		{strings.Replace(prodYAML, "ip_info: https://ip.example", "ip_info: http://"+secret, 1), "ip_info"},
		{strings.Replace(prodYAML, "digest_hours: [8,", "digest_hours: [99,", 1), "digest_hours"},
		{strings.Replace(prodYAML, "url: https://gitlab.example\n    auth: token", "url: https://"+secret+".example\n    auth: moderator", 1), "auth moderator only works"},
	} {
		_, err := ParseConfig([]byte(tc.doc), getter(env))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: %v, want %q", tc.want, err, tc.want)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%q: the error shows the value: %v", tc.want, err)
		}
	}
}

// TestExampleHasEveryKey: aprova.example.yaml sets every key the config knows, so it is the
// full reference (and TestExampleConfigLoads proves it loads).
func TestExampleHasEveryKey(t *testing.T) {
	raw, err := os.ReadFile("../aprova.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var n yaml.Node
	if err := yaml.Unmarshal(raw, &n); err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	docPaths(n.Content[0], reflect.TypeOf(Config{}), "", have)
	want := map[string]bool{}
	schemaPaths(reflect.TypeOf(Config{}), "", want)
	var missing []string
	for k := range want {
		if !have[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("aprova.example.yaml lacks %v", missing)
	}
	for _, k := range fileKeys {
		if !want[k.key] {
			t.Errorf("fileKeys has %s, the config has no such key", k.key)
		}
	}
	// every module of this build has a service in the example
	for _, m := range []string{"mastodon", "gitlab", "lemmy", "forgejo", "peertube", "writefreely", "agent"} {
		if !bytes.Contains(raw, []byte("module: "+m+"\n")) {
			t.Errorf("no service of module %s in the example", m)
		}
	}
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func join(prefix, k string) string {
	if prefix == "" {
		return k
	}
	return prefix + "." + k
}

// fieldsOf maps a struct's yaml keys to their types, inline fields included.
func fieldsOf(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("yaml")
		if tag == "" || tag == "-" || !f.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if opts == "inline" {
			for k, v := range fieldsOf(f.Type) {
				out[k] = v
			}
			continue
		}
		out[name] = f.Type
	}
	return out
}

func schemaPaths(t reflect.Type, prefix string, out map[string]bool) {
	t = deref(t)
	switch {
	case t.Kind() == reflect.Struct:
		for k, ft := range fieldsOf(t) {
			schemaPaths(ft, join(prefix, k), out)
		}
	case t.Kind() == reflect.Map && deref(t.Elem()).Kind() == reflect.Struct:
		schemaPaths(t.Elem(), prefix+".*", out)
	case t.Kind() == reflect.Slice && deref(t.Elem()).Kind() == reflect.Struct:
		schemaPaths(t.Elem(), prefix+"[]", out)
	default:
		out[prefix] = true
	}
}

func docPaths(n *yaml.Node, t reflect.Type, prefix string, out map[string]bool) {
	t = deref(t)
	switch {
	case t.Kind() == reflect.Struct && n.Kind == yaml.MappingNode:
		fs := fieldsOf(t)
		for i := 0; i+1 < len(n.Content); i += 2 {
			if ft, ok := fs[n.Content[i].Value]; ok {
				docPaths(n.Content[i+1], ft, join(prefix, n.Content[i].Value), out)
			}
		}
	case t.Kind() == reflect.Map && deref(t.Elem()).Kind() == reflect.Struct && n.Kind == yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			docPaths(n.Content[i], t.Elem(), prefix+".*", out)
		}
	case t.Kind() == reflect.Slice && deref(t.Elem()).Kind() == reflect.Struct && n.Kind == yaml.SequenceNode:
		for _, e := range n.Content {
			docPaths(e, t.Elem(), prefix+"[]", out)
		}
	default:
		out[prefix] = true
	}
}

// memLastGood is confkit's last good copy in memory, standing in for confkit_last_good.
type memLastGood struct{ body []byte }

func (m *memLastGood) LoadLastGood() ([]byte, error) { return m.body, nil }
func (m *memLastGood) SaveLastGood(b []byte) error   { m.body = slices.Clone(b); return nil }

// TestReload: a changed file is read again; lang and config_source change at once and the log
// names the rest as waiting for a restart; a broken file is refused and the last good one stays,
// also across a restart.
func TestReload(t *testing.T) {
	old := configSettle
	configSettle = -1
	t.Cleanup(func() { configSettle = old })
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	path := filepath.Join(t.TempDir(), "aprova.yaml")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := getter(prodEnv())
	write(prodYAML)
	lg := &memLastGood{}
	cf, err := openConfigFile(path, env, lg)
	if err != nil {
		t.Fatal(err)
	}
	if string(lg.body) != prodYAML || cf.Config().ConfigSource == "" {
		t.Fatal("the accepted file was not kept as the last good copy")
	}
	s := &Server{cfg: cf.Config(), file: cf}
	if got := s.liveCfg(); got.lang != "pt-BR" || !strings.HasPrefix(got.configSource, "https://git.example/") {
		t.Fatalf("start: %+v", got)
	}

	// live keys at once, the rest named for a restart
	next := strings.Replace(strings.Replace(prodYAML, "lang: pt-BR\n", "lang: en\n", 1), "quorum: 2,", "quorum: 3,", 1) +
		"smtp:\n  host: smtp2.example\n"
	next = strings.Replace(next, "config_source: https://git.example/", "config_source: https://git2.example/", 1)
	write(next)
	changed, err := cf.rl.Check()
	if err != nil || !changed {
		t.Fatalf("new file: %v %v", changed, err)
	}
	l, _ := cf.rl.Current()
	s.applyConfig(l)
	if got := s.liveCfg(); got.lang != "en" || !strings.HasPrefix(got.configSource, "https://git2.example/") {
		t.Errorf("live keys not applied: %+v", got)
	}
	if s.cfg.Profiles["bolha"].Review.Quorum != 2 || s.cfg.SMTPHost != "" {
		t.Error("a restart-only key changed the running config")
	}
	msg := logs.String()
	if !strings.Contains(msg, "applied: lang en; restart to apply profiles.bolha.review.quorum, smtp.host") {
		t.Errorf("log: %s", msg)
	}
	if strings.Contains(msg, "smtp2.example") {
		t.Error("the log shows a value")
	}

	// a broken file is refused; the last good one stays
	write(prodYAML + "smtp:\n  tls: nope\n")
	if _, err := cf.rl.Check(); err == nil || !strings.Contains(err.Error(), "smtp.tls") {
		t.Fatalf("broken file: %v", err)
	}
	if l2, _ := cf.rl.Current(); l2 != l {
		t.Error("a refused file replaced the config")
	}
	// a file the environment can't complete is refused too
	write(prodYAML + "smtp:\n  password_env: NOT_SET_ANYWHERE\n")
	if _, err := cf.rl.Check(); err == nil || !strings.Contains(err.Error(), "NOT_SET_ANYWHERE") {
		t.Fatalf("file naming an unset variable: %v", err)
	}

	// a restart on a broken file starts on the last good copy, and says so
	cf2, err := openConfigFile(path, env, lg)
	if err != nil {
		t.Fatal(err)
	}
	_, st := cf2.rl.Current()
	if !st.FromLastGood || cf2.Config().Lang != "en" {
		t.Errorf("restart on a broken file: %+v", st)
	}
	logs.Reset()
	cf2.logStart()
	if !strings.Contains(logs.String(), "started on the last good copy") {
		t.Errorf("start log: %s", logs.String())
	}
	// without a copy, a broken file stops the start
	if _, err := openConfigFile(path, env, &memLastGood{}); err == nil {
		t.Error("broken file with no copy accepted")
	}
	// the start log names the settings the file holds
	write(prodYAML + prodFileKeys)
	cf3, err := openConfigFile(path, env, &memLastGood{})
	if err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	cf3.logStart()
	if !strings.Contains(logs.String(), "from the file: trusted_proxies, smtp.host, smtp.port, smtp.tls, smtp.user, imap.host, imap.user") {
		t.Errorf("start log: %s", logs.String())
	}
}

// TestLastGoodInDatabase: the copy round-trips through confkit_last_good as the app's role,
// which proves the table and its grants in schema.sql.
func TestLastGoodInDatabase(t *testing.T) {
	if os.Getenv("APROVA_TEST_DB_HOST") == "" {
		t.Skip("APROVA_TEST_DB_HOST not set")
	}
	mustBeTestDB(t)
	var c Config
	c.readDBEnv(testEnv(nil))
	db, err := openStore(context.Background(), &c)
	if err != nil {
		t.Fatal(err)
	}
	defer db.pool.Close()
	lg := pgLastGood{db}
	for _, body := range []string{"lang: en\n", "lang: pt-BR\n"} {
		if err := lg.SaveLastGood([]byte(body)); err != nil {
			t.Fatal(err)
		}
		got, err := lg.LoadLastGood()
		if err != nil || string(got) != body {
			t.Fatalf("copy: %q, %v", got, err)
		}
	}
}
