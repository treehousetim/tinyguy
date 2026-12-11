package dnsmail

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dns"
	"github.com/treehousetim/tinyguy/internal/dnsjob"
	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/mail"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	r := testenv.Root
	dnsprovider.DNSEnv = filepath.Join(r, "dns.env")
	dnsprovider.LegacyDOEnv = filepath.Join(r, "do.env")
	dnsjob.State = filepath.Join(r, "dns-apply.json")
	mail.MailEnv = filepath.Join(r, "mail.env")
	CertDir = filepath.Join(r, "certificates")
	UpgradeRunning = func() bool { return false }
	dns.TailnetIPs = func() ([]dns.Addr, error) { return []dns.Addr{{Type: "A", IP: "100.64.0.1"}}, nil }
	code := m.Run()
	done()
	os.Exit(code)
}

var admin = helper.Request{"actor": "alice@example.com", "role": "admin"}
var member = helper.Request{"actor": "pat@example.com", "role": "member"}

const cfToken = "cf-token-value-0123456789"

func req(base helper.Request, kv ...any) helper.Request {
	r := helper.Request{}
	for k, v := range base {
		r[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		r[kv[i].(string)] = kv[i+1]
	}
	return r
}

type fixture struct {
	h                   *helper.Helper
	conf, env, mailFile string
	regPath             string
	mu                  sync.Mutex
	logged              []string
}

func (f *fixture) log() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.logged, " ")
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// newFixture is the Python tests' Helper with dns_files: temporary files that dns_set
// writes even in dry_run.
func newFixture(t *testing.T, conf string) *fixture {
	root := t.TempDir()
	f := &fixture{conf: filepath.Join(root, "config.toml"), env: filepath.Join(root, "dns.env"),
		mailFile: filepath.Join(root, "mail.env"), regPath: filepath.Join(root, "users.json")}
	os.WriteFile(f.conf, []byte(conf), 0o644)
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) { return config.LoadWith(config.LoadOptions{Path: f.conf}) }
	h.RegistryPath = f.regPath
	h.DryRun = true
	h.DNSConfig, h.DNSEnv, h.DNSLegacy = f.conf, f.env, filepath.Join(root, "do.env")
	h.DNSState, h.MailEnv = filepath.Join(root, "dns-apply.json"), f.mailFile
	h.DNSWrites = true
	f.h = h
	t.Cleanup(audit.Capture(func(line string) {
		f.mu.Lock()
		f.logged = append(f.logged, line)
		f.mu.Unlock()
	}))
	return f
}

func handle(t *testing.T, f *fixture, r helper.Request) (*pyjson.Ordered, error) {
	t.Helper()
	resp, err := f.h.Handle(r)
	if err != nil {
		return nil, err
	}
	return resp.(*pyjson.Ordered), nil
}

func get(o *pyjson.Ordered, k string) any {
	v, _ := o.Get(k)
	return v
}

func isRefused(err error) bool {
	_, ok := refused.As(err)
	return ok
}

const dnsConf = "# This machine\ndomain = \"example.com\"\n\n[dns]\nprovider = \"digitalocean\"\n\n[upgrade]\nchannel = \"release\"\n"

func dnsFixture(t *testing.T) *fixture {
	f := newFixture(t, dnsConf)
	os.WriteFile(f.env, []byte("DO_AUTH_TOKEN=do-old-token-123\n"), 0o600)
	return f
}

// ---------------------------------------------------------------- DnsHelperTests

func TestDNSAdminsOnly(t *testing.T) {
	f := dnsFixture(t)
	for _, op := range []string{"dns_get", "dns_check", "dns_set", "dns_apply", "dns_records"} {
		_, err := handle(t, f, req(member, "op", op, "provider", "cloudflare", "values", map[string]any{"CF_API_TOKEN": cfToken}))
		if !isRefused(err) {
			t.Error(op, err)
		}
	}
	if read(t, f.env) != "DO_AUTH_TOKEN=do-old-token-123\n" {
		t.Error("changed")
	}
}

func TestDNSGetNamesNeverValues(t *testing.T) {
	f := dnsFixture(t)
	r, err := handle(t, f, req(admin, "op", "dns_get"))
	if err != nil {
		t.Fatal(err)
	}
	if get(r, "provider") != "digitalocean" || get(r, "label") != "DigitalOcean" || get(r, "records") != "api" {
		t.Error(pyjson.String(r))
	}
	if s := pyjson.String(get(r, "variables")); s != `[{"name": "DO_AUTH_TOKEN", "set": true}]` {
		t.Error(s)
	}
	s := pyjson.String(r)
	if strings.Contains(s, "do-old-token-123") {
		t.Error("a value in the answer")
	}
	if !strings.Contains(s, `{"name": "cloudflare", "label": "Cloudflare", "env": ["CF_API_TOKEN"], `) ||
		!strings.Contains(s, `"name": "namecheap", "label": "Namecheap", "env": ["NAMECHEAP_API_KEY", "NAMECHEAP_API_USER", "NAMECHEAP_CLIENT_IP"], "credentials": "API key, account name, and the machine's public IPv4 address (allow-listed in Namecheap)", "records": "manual"}`) {
		t.Error(s)
	}
	if !reflect.DeepEqual(r.Keys(), []string{"ok", "provider", "label", "custom", "records", "variables", "domain",
		"dashboard", "certificate", "job", "upgrading", "providers"}) {
		t.Error(r.Keys())
	}
	if get(r, "certificate") != nil || get(r, "upgrading") != false {
		t.Error("dry run: no certificate, not upgrading")
	}
}

func TestDNSValidation(t *testing.T) {
	f := dnsFixture(t)
	bad := []helper.Request{
		{"provider": "bind9", "values": map[string]any{}},
		{"provider": "manual", "values": map[string]any{}},
		{"provider": "cloudflare", "values": "CF_API_TOKEN=x"},
		{"provider": "cloudflare", "values": map[string]any{}}, // needed: not saved
		{"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": "a=b"}},
		{"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": "abc\nX=1"}},
		{"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": `ab"c`}},
		{"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": "ab c"}},
		{"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": "ab$HOME"}},
		{"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": strings.Repeat("x", 513)}},
		{"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": 12345}},
		{"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": "tok", "EXTRA": "1"}},
		{"provider": "porkbun", "values": map[string]any{"PORKBUN_API_KEY": "k"}},
	}
	for _, b := range bad {
		for _, op := range []string{"dns_check", "dns_set"} {
			r := req(admin, "op", op)
			for k, v := range b {
				r[k] = v
			}
			_, err := handle(t, f, r)
			if !isRefused(err) {
				t.Errorf("%s %v: %v", op, b, err)
			} else if strings.Contains(err.Error(), "a=b") {
				t.Error(err)
			}
		}
	}
	if !strings.Contains(read(t, f.conf), `provider = "digitalocean"`) {
		t.Error("changed")
	}
	// The messages, word for word.
	for want, b := range map[string]helper.Request{
		"pick one of the built-in DNS providers": {"provider": "bind9"},
		"values must name each variable":         {"provider": "cloudflare", "values": []any{}},
		"Cloudflare doesn't use EXTRA, X_1":      {"provider": "cloudflare", "values": map[string]any{"X_1": "", "EXTRA": "1", "lower": "x"}},
		"Cloudflare doesn't use those variables": {"provider": "cloudflare", "values": map[string]any{"lower": "x"}},
		"CF_API_TOKEN must be text":              {"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": 1}},
		"CF_API_TOKEN is needed":                 {"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": "  "}},
		"CF_API_TOKEN is longer than 512 characters": {"provider": "cloudflare",
			"values": map[string]any{"CF_API_TOKEN": strings.Repeat("x", 513)}},
		"CF_API_TOKEN may contain only printable characters, without spaces, quotes, backslashes, =, $ or #": {
			"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": "é"}},
	} {
		r := req(admin, "op", "dns_check")
		for k, v := range b {
			r[k] = v
		}
		if _, err := handle(t, f, r); err == nil || err.Error() != want {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestDNSSetWritesConfigAndEnv(t *testing.T) {
	f := dnsFixture(t)
	before := read(t, f.conf)
	r, err := handle(t, f, req(admin, "op", "dns_set", "provider", "cloudflare", "values", map[string]any{"CF_API_TOKEN": cfToken}))
	if err != nil {
		t.Fatal(err)
	}
	if s := pyjson.String(r); s != `{"ok": true, "provider": "cloudflare", "label": "Cloudflare", "changed": true}` {
		t.Error(s)
	}
	if read(t, f.conf) != strings.Replace(before, `provider = "digitalocean"`, `provider = "cloudflare"`, 1) {
		t.Error(read(t, f.conf))
	}
	c, err := config.LoadWith(config.LoadOptions{Path: f.conf})
	if err != nil || c.DNS.Provider != "cloudflare" {
		t.Error(c, err)
	}
	if read(t, f.env) != "CF_API_TOKEN="+cfToken+"\n" || mode(t, f.env) != 0o600 {
		t.Error(read(t, f.env))
	}
	if read(t, f.env+".bak") != "DO_AUTH_TOKEN=do-old-token-123\n" || read(t, f.conf+".bak") != before {
		t.Error("backups")
	}
	if mode(t, f.env+".bak") != 0o600 || mode(t, f.conf+".bak") != 0o600 || mode(t, f.conf) != 0o644 {
		t.Error("modes")
	}
	if strings.Contains(f.log(), cfToken) || !strings.Contains(f.log(), "set provider=cloudflare (was digitalocean)") {
		t.Error(f.log())
	}
}

func TestDNSEmptyKeepsTheSavedValue(t *testing.T) {
	f := dnsFixture(t)
	os.WriteFile(f.env, []byte("AWS_ACCESS_KEY_ID=AKIA1234\nAWS_SECRET_ACCESS_KEY=old-secret\nAWS_REGION=eu-west-1\n"), 0o600)
	os.WriteFile(f.conf, []byte(strings.Replace(dnsConf, "digitalocean", "route53", 1)), 0o644)
	if _, err := handle(t, f, req(admin, "op", "dns_set", "provider", "route53",
		"values", map[string]any{"AWS_ACCESS_KEY_ID": "", "AWS_SECRET_ACCESS_KEY": "new-secret"})); err != nil {
		t.Fatal(err)
	}
	if got := read(t, f.env); got != "AWS_ACCESS_KEY_ID=AKIA1234\nAWS_SECRET_ACCESS_KEY=new-secret\nAWS_REGION=eu-west-1\n" {
		t.Error(got)
	}
	// Another provider: nothing is kept, so every value is needed.
	if _, err := handle(t, f, req(admin, "op", "dns_set", "provider", "cloudflare", "values", map[string]any{"CF_API_TOKEN": ""})); !isRefused(err) {
		t.Error(err)
	}
}

func TestDNSSetWithoutDNSTable(t *testing.T) {
	f := dnsFixture(t)
	os.WriteFile(f.conf, []byte("domain = \"example.com\"\n"), 0o644)
	if _, err := handle(t, f, req(admin, "op", "dns_set", "provider", "gandi", "values", map[string]any{"GANDI_BEARER_TOKEN": "pat_abc"})); err != nil {
		t.Fatal(err)
	}
	if got := read(t, f.conf); got != "domain = \"example.com\"\n\n[dns]\nprovider = \"gandi\"\n" {
		t.Errorf("%q", got)
	}
}

func TestDNSSetRefusals(t *testing.T) {
	f := dnsFixture(t)
	os.WriteFile(f.conf, []byte("domain = \"example.com\"\ndns = { provider = \"gandi\" }\n"), 0o644)
	_, err := handle(t, f, req(admin, "op", "dns_set", "provider", "gandi", "values", map[string]any{"GANDI_BEARER_TOKEN": "pat_abc"}))
	if !isRefused(err) || !strings.HasPrefix(err.Error(), f.conf+": ") {
		t.Error(err)
	}
	// The config loads (from elsewhere), but there is no machine config to change.
	os.WriteFile(f.conf, []byte(dnsConf), 0o644)
	f.h.DNSConfig = filepath.Join(t.TempDir(), "config.toml")
	_, err = handle(t, f, req(admin, "op", "dns_set", "provider", "gandi", "values", map[string]any{"GANDI_BEARER_TOKEN": "pat_abc"}))
	if err == nil || err.Error() != "this machine has no "+f.h.DNSConfig+"; run install.sh once first" {
		t.Error(err)
	}
}

func TestDNSSetRefusedWhileApplying(t *testing.T) {
	f := dnsFixture(t)
	dnsjob.WriteState(pyjson.NewOrdered("running", true), f.h.DNSState)
	_, err := handle(t, f, req(admin, "op", "dns_set", "provider", "cloudflare", "values", map[string]any{"CF_API_TOKEN": cfToken}))
	if err == nil || err.Error() != "an upgrade or a DNS change is running; try again when it has finished" {
		t.Error(err)
	}
	if mode(t, f.h.DNSState) != 0o644 {
		t.Error(mode(t, f.h.DNSState))
	}
}

func TestDNSCheckSavesNothing(t *testing.T) {
	f := dnsFixture(t)
	var args []any
	old := CheckCredentials
	defer func() { CheckCredentials = old }()
	yes := true
	CheckCredentials = func(name string, env map[string]string, domain string) dnsprovider.CheckResult {
		args = []any{name, env, domain}
		return dnsprovider.CheckResult{OK: &yes, Message: "Token works; zone example.com found"}
	}
	r, err := handle(t, f, req(admin, "op", "dns_check", "provider", "cloudflare", "values", map[string]any{"CF_API_TOKEN": cfToken}))
	if err != nil {
		t.Fatal(err)
	}
	if s := pyjson.String(r); s != `{"ok": true, "result": true, "message": "Token works; zone example.com found"}` {
		t.Error(s)
	}
	if !reflect.DeepEqual(args, []any{"cloudflare", map[string]string{"CF_API_TOKEN": cfToken}, "example.com"}) {
		t.Error(args)
	}
	if read(t, f.env) != "DO_AUTH_TOKEN=do-old-token-123\n" || strings.Contains(f.log(), cfToken) {
		t.Error("saved or logged")
	}
	if !strings.Contains(f.log(), "dns check provider=cloudflare ok=True by=alice@example.com") {
		t.Error(f.log())
	}
	// The saved value stands in for an empty one (same provider).
	handle(t, f, req(admin, "op", "dns_check", "provider", "digitalocean", "values", map[string]any{}))
	if !reflect.DeepEqual(args[1], map[string]string{"DO_AUTH_TOKEN": "do-old-token-123"}) {
		t.Error(args)
	}
	// A provider nothing here can check: null.
	CheckCredentials = old
	r, _ = handle(t, f, req(admin, "op", "dns_check", "provider", "route53",
		"values", map[string]any{"AWS_ACCESS_KEY_ID": "AKIA1234", "AWS_SECRET_ACCESS_KEY": "secret-1"}))
	if s := pyjson.String(r); s != `{"ok": true, "result": null, "message": "`+dnsprovider.Unchecked+`"}` {
		t.Error(s)
	}
}

func TestDNSApplyAndRecordsDryRun(t *testing.T) {
	f := dnsFixture(t)
	r, err := handle(t, f, req(admin, "op", "dns_apply"))
	if err != nil || pyjson.String(r) != `{"ok": true}` {
		t.Error(r, err)
	}
	r, err = handle(t, f, req(admin, "op", "dns_records"))
	if err != nil || pyjson.String(r) != `{"ok": true, "records": "api", "problems": false, "lines": []}` {
		t.Error(pyjson.String(r), err)
	}
}

func TestDNSApplyStartsTheUnit(t *testing.T) {
	f := dnsFixture(t)
	f.h.DryRun = false
	oldRun, oldActive := SystemdRun, dnsjob.UnitActive
	defer func() { SystemdRun, dnsjob.UnitActive = oldRun, oldActive }()
	dnsjob.UnitActive = func() bool { return false }
	var got []string
	SystemdRun = func(args ...string) (int, string, error) { got = args; return 0, "", nil }
	if _, err := handle(t, f, req(admin, "op", "dns_apply")); err != nil {
		t.Fatal(err)
	}
	if len(got) != 7 || got[2] != "--unit=tinyguy-dns-apply" || got[5] != "dnsjob" || got[6] != "run" ||
		!strings.HasSuffix(got[4], "/bin/tinyguy") {
		t.Error(got)
	}
	if v, _ := dnsjob.ReadState(f.h.DNSState).Get("running"); v != true {
		t.Error("marked running before the unit starts")
	}
	SystemdRun = func(args ...string) (int, string, error) { return 1, "Failed to start\nUnit exists already\n", nil }
	_, err := handle(t, f, req(admin, "op", "dns_apply"))
	if err == nil || err.Error() != "couldn't start applying the DNS change: Unit exists already" {
		t.Error(err)
	}
	if v, _ := dnsjob.ReadState(f.h.DNSState).Get("error"); v != "couldn't start: Unit exists already" {
		t.Error(v)
	}
	dnsjob.UnitActive = func() bool { return true }
	dnsjob.WriteState(pyjson.NewOrdered("running", true), f.h.DNSState)
	if _, err := handle(t, f, req(admin, "op", "dns_apply")); err == nil || err.Error() != "a DNS change is already being applied" {
		t.Error(err)
	}
	UpgradeRunning = func() bool { return true }
	defer func() { UpgradeRunning = func() bool { return false } }()
	if _, err := handle(t, f, req(admin, "op", "dns_apply")); err == nil ||
		err.Error() != "an upgrade is running; apply the DNS change after it finishes" {
		t.Error(err)
	}
}

func TestDNSRecordsRefusesWithoutCredentials(t *testing.T) {
	f := dnsFixture(t)
	f.h.DryRun = false
	os.Remove(f.env)
	_, err := handle(t, f, req(admin, "op", "dns_records"))
	if !isRefused(err) || !strings.HasPrefix(err.Error(), "Can't read "+f.env+" (No such file or directory)") {
		t.Error(err)
	}
}

func TestDefaultDryRunWritesNothing(t *testing.T) {
	// helper.New() writes; a test Helper without DNS files sets DNSWrites false, as the
	// Python's dry_run without dns_files does.
	if !helper.New().DNSWrites {
		t.Error("New writes")
	}
}

// ---------------------------------------------------------------- SystemAndMailTests (mail)

const sysConf = "# This machine\ndomain = \"example.com\"\nmail_domain = \"example.com\"\n\n" +
	"[upgrade]\n# which line to follow\nchannel = \"release\"\n\n[dns]\nprovider = \"digitalocean\"\n"

func TestMailAdminsOnly(t *testing.T) {
	f := newFixture(t, sysConf)
	for _, op := range []string{"mail_status", "mail_test"} {
		if _, err := handle(t, f, req(member, "op", op)); !isRefused(err) {
			t.Error(op, err)
		}
	}
}

func TestMailNotSetUp(t *testing.T) {
	f := newFixture(t, sysConf)
	reg := &users.Registry{Path: f.regPath, Users: []*users.User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "carol@example.com", Unix: "carol", Role: "admin", Status: "invited"},
		{Login: "bob@example.com", Unix: "bob", Role: "member", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	r, err := handle(t, f, req(admin, "op", "mail_status"))
	if err != nil {
		t.Fatal(err)
	}
	if get(r, "configured") != false || !reflect.DeepEqual(get(r, "recipients"), []string{"alice@example.com"}) ||
		get(r, "recipients_from") != "admins" {
		t.Error(pyjson.String(r))
	}
	_, err = handle(t, f, req(admin, "op", "mail_test"))
	if err == nil || err.Error() != "this machine doesn't send mail yet; set it up with `dev mail setup` as the machine account" {
		t.Error(err)
	}
}

func TestMailSetUpNeverShowsTheKey(t *testing.T) {
	f := newFixture(t, sysConf)
	os.WriteFile(f.mailFile, []byte("RESEND_API_KEY=re_secret_123456\nMAIL_FROM=tinyguy@example.com\n"+
		"MAIL_NAME=tinyguy (tinyguy.example.com)\nALERTS_TO=a@example.com,b@example.com\n"), 0o600)
	r, err := handle(t, f, req(admin, "op", "mail_status"))
	if err != nil {
		t.Fatal(err)
	}
	if s := pyjson.String(r); s != `{"ok": true, "configured": true, "mail_domain": "example.com", "from": "tinyguy@example.com", `+
		`"name": "tinyguy (tinyguy.example.com)", "recipients": ["a@example.com", "b@example.com"], "recipients_from": "ALERTS_TO", `+
		`"system_files": []}` {
		t.Error(s)
	}
	tr, err := handle(t, f, req(admin, "op", "mail_test"))
	if err != nil || pyjson.String(tr) != `{"ok": true, "to": ["a@example.com", "b@example.com"]}` {
		t.Error(tr, err)
	}
	if !strings.Contains(f.log(), "test to=a@example.com,b@example.com") || strings.Contains(f.log(), "re_secret") {
		t.Error(f.log())
	}
}

func TestMailTestSends(t *testing.T) {
	f := newFixture(t, sysConf)
	f.h.DryRun = false
	os.WriteFile(f.mailFile, []byte("RESEND_API_KEY=re_1\nMAIL_FROM=tinyguy@example.com\nALERTS_TO=a@example.com\n"), 0o600)
	old, oldFQDN := mail.Send, mail.FQDN
	defer func() { mail.Send, mail.FQDN = old, oldFQDN }()
	mail.FQDN = func() string { return "box.example.com" }
	var subject, body string
	mail.Send = func(to []string, s, b string, env map[string]string) error {
		subject, body = s, b
		return nil
	}
	if _, err := handle(t, f, req(admin, "op", "mail_test")); err != nil {
		t.Fatal(err)
	}
	if subject != "[box.example.com] test message" ||
		!strings.HasPrefix(body, "This is a test from tinyguy.example.com, sent from the Settings page by alice@example.com.\n") {
		t.Error(subject, body)
	}
	mail.Send = func([]string, string, string, map[string]string) error { return &mail.Error{Msg: "relay said no"} }
	if _, err := handle(t, f, req(admin, "op", "mail_test")); err == nil || err.Error() != "the test message wasn't sent: relay said no" {
		t.Error(err)
	}
}

func TestModes(t *testing.T) {
	// mail_test runs under the change lock; dns_get and mail_status only read.
	for op, want := range map[string]helper.Mode{"mail_status": helper.ReadOnly, "dns_get": helper.ReadOnly,
		"mail_test": helper.Changes, "dns_set": helper.Changes, "dns_check": helper.Changes,
		"dns_apply": helper.Changes, "dns_records": helper.Changes} {
		if m, ok := helper.ModeOf(op); !ok || m != want {
			t.Error(op, m, ok)
		}
	}
}

func TestCertStatus(t *testing.T) {
	c, _ := config.Parse(map[string]any{"domain": "example.com"}, nil, nil)
	if s := pyjson.String(certStatus(c)); s != `{"name": "*.example.com", "found": false}` {
		t.Error(s)
	}
	dir := filepath.Join(CertDir, "acme", "wildcard_.example.com")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "wildcard_.example.com.crt"), []byte("not a certificate"), 0o644)
	if s := pyjson.String(certStatus(c)); s != `{"name": "*.example.com", "found": true}` {
		t.Error(s)
	}
}
