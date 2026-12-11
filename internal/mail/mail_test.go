package mail

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	r := testenv.Root
	MailEnv = filepath.Join(r, "mail.env")
	MSMTPRC = filepath.Join(r, "etc", "msmtprc")
	Aliases = filepath.Join(r, "etc", "aliases")
	AptConf = filepath.Join(r, "etc", "apt", "52tinyguy-mail")
	UnitDir = filepath.Join(r, "systemd")
	StampDir = filepath.Join(r, "run", "tinyguy-alert")
	dnsprovider.DNSEnv = filepath.Join(r, "dns.env")
	dnsprovider.LegacyDOEnv = filepath.Join(r, "do.env")
	FQDN = func() string { return "box.example.com" }
	Command = func(time.Duration, []byte, string, ...string) (int, []byte, []byte, error) {
		return 0, nil, nil, nil
	}
	code := m.Run()
	done()
	os.Exit(code)
}

func eq(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("\n got %#v\nwant %#v", got, want)
	}
}

type m = map[string]any

var env = map[string]string{"RESEND_API_KEY": "re_x", "MAIL_FROM": "tinyguy@example.com",
	"MAIL_NAME": "tinyguy (tinyguy.example.com)", "ALERTS_TO": "a@x.com, b@y.com"}

func TestRecordNames(t *testing.T) {
	eq(t, RecordFQDN("send", "example.com"), "send.example.com")
	eq(t, RecordFQDN("resend._domainkey.example.com", "example.com"), "resend._domainkey.example.com")
	eq(t, RecordFQDN("@", "example.com"), "example.com")
	eq(t, RecordFQDN("X.Example.NET.", "example.com"), "x.example.net")
}

func TestWantedSkipsReceivingAndTracking(t *testing.T) {
	recs := []any{m{"record": "DKIM", "name": "resend._domainkey", "type": "TXT", "value": "p=ABC"},
		m{"record": "SPF", "name": "send", "type": "CNAME", "value": "send.forge.rmta.net"},
		m{"record": "Receiving", "name": "@", "type": "MX", "value": "receive.forge.rmta.net", "priority": 10},
		m{"record": "Tracking", "name": "links", "type": "CNAME", "value": "links1.resend-dns.com"}}
	got, err := DNSWanted(recs, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	var tf [][2]string
	for _, w := range got {
		tf = append(tf, [2]string{w.Type, w.FQDN})
	}
	eq(t, tf, [][2]string{{"TXT", "resend._domainkey.example.com"}, {"CNAME", "send.example.com"}})
}

func TestWantedRefusesNamesOutsideTheDomain(t *testing.T) {
	_, err := DNSWanted([]any{m{"record": "SPF", "name": "evil.example.net.", "type": "TXT", "value": "x"}}, "example.com")
	if !IsError(err) || err.Error() != "Resend asked for a record outside example.com: evil.example.net" {
		t.Fatal(err)
	}
}

func TestDNSPlan(t *testing.T) {
	want, _ := DNSWanted([]any{
		m{"record": "DKIM", "name": "resend._domainkey", "type": "TXT", "value": "p=ABC"},
		m{"record": "SPF", "name": "send", "type": "CNAME", "value": "send.forge.rmta.net"},
		m{"record": "SPF", "name": "rsend", "type": "CNAME", "value": "rsend.forge.rmta.net"}}, "example.com")
	existing := []dnsprovider.Record{{ID: "1", Type: "TXT", Name: "resend._domainkey", Data: "p=ABC"},
		{ID: "2", Type: "CNAME", Name: "send", Data: "old.example.net."},
		{ID: "3", Type: "TXT", Name: "resend._domainkey", Data: "v=spf1 -all"}}
	plan := map[string][2]string{}
	for _, s := range DNSPlan(want, "example.com", existing) {
		plan[s.W.FQDN] = [2]string{s.Action, s.ID}
	}
	eq(t, plan["resend._domainkey.example.com"], [2]string{"ok", "1"}) // the unrelated SPF TXT is ignored
	eq(t, plan["send.example.com"], [2]string{"update", "2"})
	eq(t, plan["rsend.example.com"], [2]string{"create", ""})
}

func TestMessageAndSystemFiles(t *testing.T) {
	if !Configured(env) {
		t.Fatal("configured")
	}
	eq(t, Recipients(env), []string{"a@x.com", "b@y.com"})
	msg := Build(env, []string{"a@x.com"}, "hi", "body")
	if !strings.Contains(msg.Get("From"), "tinyguy@example.com") {
		t.Error(msg.Get("From"))
	}
	eq(t, msg.Get("From"), `"tinyguy (tinyguy.example.com)" <tinyguy@example.com>`)
	eq(t, msg.Get("Auto-Submitted"), "auto-generated")
	if !strings.HasSuffix(msg.Get("Message-ID"), "@example.com>") {
		t.Error(msg.Get("Message-ID"))
	}
	eq(t, msg.Body, "body\n")
	files := map[string]SystemFile{}
	for _, f := range SystemFiles(env) {
		files[f.Path] = f
	}
	if strings.Contains(files[MSMTPRC].Text, "re_x") { // the key stays in mail.env
		t.Error("the key is in msmtprc")
	}
	eq(t, files[MSMTPRC].Mode, os.FileMode(0o600))
	if !strings.Contains(files[Aliases].Text, "root: a@x.com, b@y.com") {
		t.Error(files[Aliases].Text)
	}
	if !strings.Contains(files[filepath.Join(UnitDir, "ifup@.service.d", DropinName)].Text, "OnFailure=tinyguy-alert@%n.service") {
		t.Error("drop-in")
	}
	alert := files[filepath.Join(UnitDir, AlertUnit)].Text
	if !strings.Contains(alert, "ExecStart="+filepath.Join(config.RepoRoot, "bin", "tinyguy")+" mail alert %i\n") ||
		strings.Contains(alert, "python") {
		t.Error(alert)
	}
	if !strings.HasPrefix(files[AptConf].Text, "// Written by Tiny Guy") {
		t.Error(files[AptConf].Text)
	}
	eq(t, len(SystemFiles(env)), 6+len(Watched))
}

func TestMessageEncodings(t *testing.T) {
	msg := Build(map[string]string{"MAIL_FROM": "x@example.com"}, []string{"a@x.com"}, "Grüße", "line one\r\nline two")
	eq(t, msg.Get("From"), "tinyguy <x@example.com>")
	eq(t, msg.Body, "line one\nline two\n")
	eq(t, msg.Get("Content-Transfer-Encoding"), "7bit")
	if !strings.HasPrefix(msg.Get("Subject"), "=?utf-8?q?") {
		t.Error(msg.Get("Subject"))
	}
	eq(t, Build(map[string]string{"MAIL_FROM": "x@example.com", "MAIL_NAME": ""}, nil, "s", "").Get("From"), "x@example.com")
	eq(t, Build(env, nil, "s", "café").Get("Content-Transfer-Encoding"), "8bit")
	long := Build(env, nil, "s", strings.Repeat("x", 100))
	eq(t, long.Get("Content-Transfer-Encoding"), "quoted-printable")
}

func TestMailRecordsByHand(t *testing.T) {
	d := dnsprovider.DNS{Provider: "namecheap"}
	want, _ := DNSWanted([]any{m{"record": "DKIM", "name": "resend._domainkey", "type": "TXT", "value": "p=ABC"},
		m{"record": "SPF", "name": "send", "type": "MX", "value": "mx.example.net", "priority": 10}}, "example.com")
	var lines []string
	ok, err := ApplyDNS(want, true, func(s string) { lines = append(lines, s) }, &d)
	if ok || err != nil {
		t.Fatal(ok, err)
	}
	eq(t, lines[1:], []string{"  resend._domainkey.example.com  TXT  p=ABC  TTL 300",
		"  send.example.com  MX  mx.example.net  TTL 300  priority 10"})
	if !strings.Contains(lines[0], "Namecheap") {
		t.Error(lines[0])
	}
}

func TestApplyDNSThroughTheAPI(t *testing.T) {
	os.WriteFile(dnsprovider.DNSEnv, []byte("DO_AUTH_TOKEN=tok\n"), 0o600)
	defer os.Remove(dnsprovider.DNSEnv)
	var calls []string
	old := dnsprovider.HTTPDo
	defer func() { dnsprovider.HTTPDo = old }()
	dnsprovider.HTTPDo = func(method, url string, h map[string]string, body []byte, _ time.Duration) (int, []byte, error) {
		calls = append(calls, method+" "+url+" "+string(body))
		switch {
		case strings.HasSuffix(url, "/domains?per_page=200"):
			return 200, []byte(`{"domains": [{"name": "example.com"}]}`), nil
		case strings.HasSuffix(url, "/records?per_page=200"):
			return 200, []byte(`{"domain_records": [{"id": 4, "type": "TXT", "name": "resend._domainkey", "data": "p=OLD"}]}`), nil
		}
		return 200, []byte(`{}`), nil
	}
	want, _ := DNSWanted([]any{m{"record": "DKIM", "name": "resend._domainkey", "type": "TXT", "value": "p=" + strings.Repeat("A", 70)},
		m{"record": "SPF", "name": "send", "type": "MX", "value": "mx.example.net"},
		m{"record": "SPF", "name": "send.other.example.com", "type": "TXT", "value": "v=spf1 -all"}}, "example.com")
	d := dnsprovider.DNS{Provider: "digitalocean"}
	var lines []string
	ok, err := ApplyDNS(want, false, func(s string) { lines = append(lines, s) }, &d)
	if !ok || err != nil {
		t.Fatal(ok, err, lines)
	}
	eq(t, lines, []string{"• would update: TXT   resend._domainkey.example.com -> p=" + strings.Repeat("A", 58) + "…",
		"• would create: MX    send.example.com -> mx.example.net",
		"• would create: TXT   send.other.example.com -> v=spf1 -all"})
	calls, lines = nil, nil
	ApplyDNS(want, true, func(s string) { lines = append(lines, s) }, &d)
	if len(calls) != 5 || !strings.HasPrefix(calls[2], "PUT https://api.digitalocean.com/v2/domains/example.com/records/4 ") ||
		!strings.Contains(calls[3], `"priority": 10`) {
		t.Error(calls)
	}
	if !strings.HasPrefix(lines[0], "✓ updated: TXT ") {
		t.Error(lines)
	}
}

func TestEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mail.env")
	eq(t, ReadEnv(path), map[string]string{})
	if Configured(map[string]string{}) {
		t.Error("nothing set")
	}
	if err := WriteEnv(map[string]string{"RESEND_API_KEY": "re_1", "ALERTS_TO": "a@x.com", "MAIL_NAME": "", "OTHER": "x"}, path); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	eq(t, string(b), Mark+"RESEND_API_KEY=re_1\nALERTS_TO=a@x.com\n")
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Error(fi.Mode())
	}
	os.WriteFile(path, []byte("# c\nMAIL_FROM = \"x@example.com\"\nnothing\n"), 0o600)
	eq(t, ReadEnv(path), map[string]string{"MAIL_FROM": "x@example.com"})
}

func TestSend(t *testing.T) {
	if err := Send([]string{"a@x.com"}, "s", "b", map[string]string{}); !IsError(err) ||
		err.Error() != "mail isn't set up on this machine (dev mail setup)" {
		t.Error(err)
	}
	if err := Send(nil, "s", "b", env); !IsError(err) || err.Error() != "no recipient" {
		t.Error(err)
	}
	old := Command
	defer func() { Command = old }()
	var got []string
	var input []byte
	Command = func(_ time.Duration, stdin []byte, name string, args ...string) (int, []byte, []byte, error) {
		got, input = append([]string{name}, args...), stdin
		return 0, nil, nil, nil
	}
	if err := Send([]string{"a@x.com", "b@y.com"}, "hello", "the body", env); err != nil {
		t.Fatal(err)
	}
	eq(t, got, []string{Sendmail, "-i", "-f", "tinyguy@example.com", "--", "a@x.com", "b@y.com"})
	if !bytes.Contains(input, []byte("\nSubject: hello\n")) || !bytes.HasSuffix(input, []byte("\n\nthe body\n")) {
		t.Errorf("%s", input)
	}
	Command = func(time.Duration, []byte, string, ...string) (int, []byte, []byte, error) {
		return 75, nil, []byte("  relay said no \n"), nil
	}
	if err := Send([]string{"a@x.com"}, "s", "b", env); !IsError(err) || err.Error() != "relay said no" {
		t.Error(err)
	}
	Command = func(time.Duration, []byte, string, ...string) (int, []byte, []byte, error) { return 3, nil, nil, nil }
	if err := Send([]string{"a@x.com"}, "s", "b", env); err == nil || err.Error() != "sendmail exit 3" {
		t.Error(err)
	}
}

func TestApplySystem(t *testing.T) {
	var lines []string
	out := func(s string) { lines = append(lines, s) }
	os.Remove(MailEnv)
	if ApplySystem(false, out) || lines[0] != "  • mail not set up (dev mail setup): no alerts are emailed" {
		t.Fatal(lines)
	}
	WriteEnv(env, "")
	defer os.Remove(MailEnv)
	var ran []string
	old := Command
	defer func() { Command = old }()
	Command = func(_ time.Duration, _ []byte, name string, args ...string) (int, []byte, []byte, error) {
		ran = append(ran, name+" "+strings.Join(args, " "))
		if len(args) > 0 && args[0] == "is-enabled" {
			return 1, nil, nil, nil
		}
		return 0, nil, nil, nil
	}
	lines = nil
	if ApplySystem(true, out) {
		t.Error("check changes nothing")
	}
	eq(t, len(lines), len(SystemFiles(env)))
	if _, err := os.Stat(MSMTPRC); err == nil {
		t.Error("check wrote a file")
	}
	lines = nil
	if !ApplySystem(false, out) {
		t.Error("changed")
	}
	if fi, err := os.Stat(MSMTPRC); err != nil || fi.Mode().Perm() != 0o600 {
		t.Error(fi, err)
	}
	eq(t, ran, []string{"systemctl daemon-reload", "systemctl is-enabled -q tinyguy-mail-daily.timer",
		"systemctl enable --now -q tinyguy-mail-daily.timer"})
	eq(t, Stale(env), []string{})
	// Everything in place, the timer on: one summary line.
	Command = func(time.Duration, []byte, string, ...string) (int, []byte, []byte, error) { return 0, nil, nil, nil }
	lines = nil
	if ApplySystem(false, out) {
		t.Error("nothing to change")
	}
	eq(t, lines, []string{"  ✓ mail: tinyguy@example.com → a@x.com, b@y.com (msmtp, aliases, alerts on 9 services)"})
}

func TestAlertOncePerHour(t *testing.T) {
	WriteEnv(env, "")
	defer os.Remove(MailEnv)
	old := Send
	defer func() { Send = old }()
	var subjects []string
	var body string
	Send = func(to []string, subject, b string, e map[string]string) error {
		subjects, body = append(subjects, subject), b
		eq(t, to, []string{"a@x.com", "b@y.com"})
		return nil
	}
	now := time.Now()
	if err := Alert("docker.service", now); err != nil {
		t.Fatal(err)
	}
	if err := Alert("docker.service", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	eq(t, subjects, []string{"[box.example.com] docker.service failed"})
	if !strings.HasPrefix(body, "docker.service failed on box.example.com at ") {
		t.Error(body)
	}
	Alert("docker.service", now.Add(2*time.Hour))
	eq(t, len(subjects), 2)
	Alert("tinyguy-term@x/y.service", now)
	if _, err := os.Stat(filepath.Join(StampDir, "tinyguy-term@x_y.service")); err != nil {
		t.Error(err)
	}
}

func TestDailyProblems(t *testing.T) {
	c, _ := config.Parse(map[string]any{"domain": "example.com"}, nil, nil)
	oldCert, oldDisk, oldCmd := CertDaysLeft, DiskUsage, Command
	defer func() { CertDaysLeft, DiskUsage, Command = oldCert, oldDisk, oldCmd }()
	CertDaysLeft = func(string, int) (float64, error) { return 60, nil }
	DiskUsage = func(string) (uint64, uint64, uint64, error) { return 100 << 30, 10 << 30, 90 << 30, nil }
	eq(t, DailyProblems(c), []string{})
	CertDaysLeft = func(string, int) (float64, error) { return 9.6, nil }
	DiskUsage = func(string) (uint64, uint64, uint64, error) { return 100 << 30, 95 << 30, 5 << 30, nil }
	Command = func(time.Duration, []byte, string, ...string) (int, []byte, []byte, error) {
		return 0, []byte("docker.service loaded failed failed Docker\nfoo.timer loaded failed failed Foo\n"), nil, nil
	}
	p := DailyProblems(c)
	if !strings.HasPrefix(p[0], "The HTTPS certificate for tinyguy.example.com expires in 10 days. ") {
		t.Error(p[0])
	}
	eq(t, p[1], "/ is 95% full (5.0 GB free). Try: docker system prune, and du -xh --max-depth=2 / | sort -h | tail")
	eq(t, p[len(p)-1], "Failed services:\n  docker.service\n  foo.timer")
	CertDaysLeft = func(string, int) (float64, error) { return 0, errors.New("connection refused") }
	if p := DailyProblems(c); p[0] != "Couldn't check the certificate for tinyguy.example.com: connection refused" {
		t.Error(p[0])
	}
}

func TestMainArguments(t *testing.T) {
	var out, errb bytes.Buffer
	eq(t, Main(nil, &out, &errb), 2)
	eq(t, Main([]string{"nope"}, &out, &errb), 2)
	if !strings.Contains(errb.String(), "invalid choice: 'nope'") {
		t.Error(errb.String())
	}
	eq(t, Main([]string{"status", "--check"}, &out, &errb), 2)
	eq(t, Main([]string{"alert"}, &out, &errb), 2)
	old := Geteuid
	defer func() { Geteuid = old }()
	Geteuid = func() int { return 1000 }
	errb.Reset()
	eq(t, Main([]string{"status"}, &out, &errb), 2)
	eq(t, errb.String(), "dev mail runs as root (it reads /etc/tinyguy/mail.env).\n")
	Geteuid = func() int { return 0 }
	out.Reset()
	eq(t, Main([]string{"apply", "--check"}, &out, &errb), 0)
	eq(t, out.String(), "  • mail not set up (dev mail setup): no alerts are emailed\n")
	errb.Reset()
	eq(t, Main([]string{"test", "x@example.com"}, &out, &errb), 1)
	eq(t, errb.String(), "✗ mail isn't set up on this machine (dev mail setup)\n")
}

// ---------------------------------------------------------------- the config's mail_domain
// (test_core's MailTests.test_config_mail_domain and test_config_names_the_sending_domain)

func TestConfigMailDomain(t *testing.T) {
	c, err := config.Parse(map[string]any{"domain": "example.com", "mail_domain": "example.org"}, nil, nil)
	if err != nil || c.MailDomain != "example.org" {
		t.Fatal(c, err)
	}
	c, err = config.Parse(map[string]any{"domain": "example.com"}, nil, nil)
	if err != nil || c.MailDomain != "" {
		t.Fatal(c, err)
	}
	if _, err := config.Parse(map[string]any{"domain": "example.com", "mail_domain": "not a domain"}, nil, nil); !config.IsError(err) {
		t.Fatal("accepted a mail_domain that isn't a domain", err)
	}
}

func TestConfigNamesTheSendingDomain(t *testing.T) {
	c, err := config.Parse(map[string]any{"domain": "tinyguy.example.com", "dashboard_host": "tinyguy.example.com",
		"users": true, "admin_account": "tinyguy", "mail_domain": "example.com"}, nil, nil)
	if err != nil || c.MailDomain != "example.com" {
		t.Fatal(c, err)
	}
}
