package dnsmail

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dns"
	"github.com/treehousetim/tinyguy/internal/dnsjob"
	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/mail"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

func init() {
	helper.Register("mail_status", helper.ReadOnly, opMailStatus)
	helper.Register("mail_test", helper.Changes, opMailTest)
	helper.Register("dns_get", helper.ReadOnly, opDNSGet)
	helper.Register("dns_check", helper.Changes, opDNSCheck)
	helper.Register("dns_set", helper.Changes, opDNSSet)
	helper.Register("dns_apply", helper.Changes, opDNSApply)
	helper.Register("dns_records", helper.Changes, opDNSRecords)
}

// CertDir is where Caddy keeps the certificates (the edge container's /data).
var CertDir = func() string {
	if v := os.Getenv("TINYGUY_CERT_DIR"); v != "" {
		return v
	}
	return "/var/lib/edge-caddy/data/caddy/certificates"
}()

// The seams the tests replace.
var (
	// CheckCredentials is dnsprovider.Check.
	CheckCredentials = dnsprovider.Check
	// UpgradeRunning says whether an upgrade is running (upgrade.json).
	UpgradeRunning = upgrade.Running
	// SystemdRun starts the DNS job's transient unit: its exit status and its stderr.
	SystemdRun = func(args ...string) (int, string, error) {
		cmd := exec.Command("systemd-run", args...)
		var errb strings.Builder
		cmd.Stderr = &errb
		done := make(chan error, 1)
		if err := cmd.Start(); err != nil {
			return -1, "", err
		}
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			cmd.Process.Kill()
			<-done
			return -1, errb.String(), fmt.Errorf("systemd-run timed out after 30 seconds")
		}
		return cmd.ProcessState.ExitCode(), errb.String(), nil
	}
)

// The paths, the Helper's fields or the owning packages' defaults.
func dnsEnv(h *helper.Helper) string {
	if h.DNSEnv != "" {
		return h.DNSEnv
	}
	return dnsprovider.DNSEnv
}

func dnsLegacy(h *helper.Helper) string {
	if h.DNSLegacy != "" {
		return h.DNSLegacy
	}
	return dnsprovider.LegacyDOEnv
}

func dnsState(h *helper.Helper) string {
	if h.DNSState != "" {
		return h.DNSState
	}
	return dnsjob.State
}

func mailEnv(h *helper.Helper) string {
	if h.MailEnv != "" {
		return h.MailEnv
	}
	return mail.MailEnv
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// ---------------------------------------------------------------- mail

// opMailStatus is what `dev mail status` reports, without the key and without asking DNS
// or the journal.
func opMailStatus(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	env := mail.ReadEnv(mailEnv(h))
	ready := mail.Configured(env)
	out := helper.Ok("configured", ready, "mail_domain", c.MailDomain, "from", env["MAIL_FROM"], "name", env["MAIL_NAME"])
	if ready {
		out.Set("recipients", mail.Recipients(env))
		out.Set("recipients_from", "ALERTS_TO")
		stale := []string{}
		if !h.DryRun {
			stale = mail.Stale(env)
		}
		out.Set("system_files", stale)
	} else {
		reg, err := h.Registry()
		if err != nil {
			return nil, err
		}
		admins := []string{}
		for _, u := range reg.Users {
			if u.Role == "admin" && u.Status == "active" && strings.Contains(u.Login, "@") {
				admins = append(admins, u.Login)
			}
		}
		out.Set("recipients", admins)
		out.Set("recipients_from", "admins")
	}
	return out, nil
}

func opMailTest(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	env := mail.ReadEnv(mailEnv(h))
	to := mail.Recipients(env)
	if !mail.Configured(env) {
		return nil, helper.Refused("this machine doesn't send mail yet; set it up with `dev mail setup` as the machine account")
	}
	if !h.DryRun {
		err := mail.Send(to, fmt.Sprintf("[%s] test message", mail.FQDN()),
			fmt.Sprintf("This is a test from %s, sent from the Settings page by %s.\n", c.DashboardFQDN(), actor)+
				"Alerts (failed services, disk, certificate) and invitations come from this address.\n", env)
		if err != nil {
			if mail.IsError(err) {
				return nil, helper.Refused("the test message wasn't sent: " + err.Error())
			}
			return nil, err
		}
	}
	audit.Log("mail", "test to="+strings.Join(to, ","), actor)
	return helper.Ok("to", to), nil
}

// ---------------------------------------------------------------- DNS provider
// (the Settings page's DNS section) Credentials come in, are checked or written to
// /etc/edge/dns.env (root, 600), and never go back out: answers and the audit log name
// variables, never values.

// dnsSaved is the saved credentials, for the provider in the config.
func dnsSaved(h *helper.Helper, c *config.Config) map[string]string {
	env, err := dnsprovider.ReadEnv(dnsprovider.EnvFile(dnsprovider.DNS(c.DNS), dnsEnv(h), dnsLegacy(h)))
	if err != nil {
		return map[string]string{}
	}
	return env
}

var varNameRE = regexp.MustCompile(`^[A-Z0-9_]{1,40}$`)

// dnsValueOK: a DNS credential is printable, has no spaces, and nothing that a KEY=value
// line, docker compose's env_file (which expands $) or a shell would read differently.
func dnsValueOK(v string) bool {
	if v == "" || len(v) > 512 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e || strings.IndexByte("=\"'`\\$#", v[i]) >= 0 {
			return false
		}
	}
	return true
}

// dnsRequest is the provider and its values (in the provider's order), validated. An
// empty value keeps the saved one when the provider is the one in the config.
func dnsRequest(h *helper.Helper, req helper.Request, c *config.Config) (*dnsprovider.Provider, []string, map[string]string, error) {
	p := dnsprovider.ByName(req.Str("provider"))
	if p == nil {
		return nil, nil, nil, helper.Refused("pick one of the built-in DNS providers")
	}
	vals, ok := req.Map("values")
	if !ok {
		return nil, nil, nil, helper.Refused("values must name each variable")
	}
	var unknown []string
	for k := range vals {
		if !contains(p.Env, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		shown := []string{}
		for _, k := range unknown {
			if varNameRE.MatchString(k) && len(shown) < 5 {
				shown = append(shown, k)
			}
		}
		names := strings.Join(shown, ", ")
		if names == "" {
			names = "those variables"
		}
		return nil, nil, nil, helper.Refusedf("%s doesn't use %s", p.Label, names)
	}
	keep := map[string]string{}
	if p.Name == c.DNS.Provider && c.DNS.CaddyDNS == "" {
		keep = dnsSaved(h, c)
	}
	out := map[string]string{}
	for _, k := range p.Env {
		raw, has := vals[k]
		if !has {
			raw = ""
		}
		v, isStr := raw.(string)
		if !isStr {
			return nil, nil, nil, helper.Refusedf("%s must be text", k)
		}
		v = pystr.Strip(v)
		if v == "" {
			if keep[k] != "" {
				out[k] = keep[k]
				continue
			}
			return nil, nil, nil, helper.Refusedf("%s is needed", k)
		}
		if pystr.Len(v) > 512 {
			return nil, nil, nil, helper.Refusedf("%s is longer than 512 characters", k)
		}
		if !dnsValueOK(v) {
			return nil, nil, nil, helper.Refusedf("%s may contain only printable characters, without spaces, quotes, "+
				"backslashes, =, $ or #", k)
		}
		out[k] = v
	}
	return p, p.Env, out, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// certStatus is the wildcard certificate Caddy holds for *.<domain>: when it expires.
func certStatus(c *config.Config) *pyjson.Ordered {
	name := "wildcard_." + c.Domain
	shown := "*." + c.Domain
	found, _ := filepath.Glob(filepath.Join(CertDir, "*", name, name+".crt"))
	if len(found) == 0 {
		return pyjson.NewOrdered("name", shown, "found", false)
	}
	sort.Strings(found)
	b, err := os.ReadFile(found[len(found)-1])
	if err != nil {
		return pyjson.NewOrdered("name", shown, "found", true)
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return pyjson.NewOrdered("name", shown, "found", true)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return pyjson.NewOrdered("name", shown, "found", true)
	}
	expires := cert.NotAfter.Unix()
	return pyjson.NewOrdered("name", shown, "found", true, "expires", expires, "valid", expires > time.Now().Unix())
}

func recordsKind(c *config.Config) string {
	p := dnsprovider.ProviderOf(dnsprovider.DNS(c.DNS))
	if p != nil && p.Records != nil && c.DNS.CaddyDNS == "" {
		return "api"
	}
	return "manual"
}

func opDNSGet(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	d := dnsprovider.DNS(c.DNS)
	saved := dnsSaved(h, c)
	vars := []any{}
	for _, v := range dnsprovider.EnvVars(d) {
		vars = append(vars, pyjson.NewOrdered("name", v, "set", saved[v] != ""))
	}
	var cert any
	if !h.DryRun {
		cert = certStatus(c)
	}
	providers := []any{}
	for _, x := range dnsprovider.Providers {
		kind := "manual"
		if x.Records != nil {
			kind = "api"
		}
		providers = append(providers, pyjson.NewOrdered("name", x.Name, "label", x.Label, "env", x.Env,
			"credentials", x.Credentials, "records", kind))
	}
	return helper.Ok("provider", c.DNS.Provider, "label", dnsprovider.Label(d), "custom", c.DNS.CaddyDNS != "",
		"records", recordsKind(c), "variables", vars, "domain", c.Domain, "dashboard", c.DashboardFQDN(),
		"certificate", cert, "job", dnsjob.ReadState(dnsState(h)),
		"upgrading", !h.DryRun && UpgradeRunning(), "providers", providers), nil
}

func pyBool(b *bool) string {
	switch {
	case b == nil:
		return "None"
	case *b:
		return "True"
	}
	return "False"
}

func opDNSCheck(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	p, _, env, err := dnsRequest(h, req, c)
	if err != nil {
		return nil, err
	}
	r := CheckCredentials(p.Name, env, c.Domain)
	audit.Log("dns", fmt.Sprintf("check provider=%s ok=%s", p.Name, pyBool(r.OK)), actor)
	var ok any
	if r.OK != nil {
		ok = *r.OK
	}
	return helper.Ok("result", ok, "message", r.Message), nil
}

func opDNSSet(h *helper.Helper, req helper.Request) (any, error) {
	return h.WithConfigLock(func() (any, error) { return dnsSet(h, req) })
}

func dnsSet(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	p, order, env, err := dnsRequest(h, req, c)
	if err != nil {
		return nil, err
	}
	active := dnsjob.UnitActive
	if h.DryRun {
		active = func() bool { return true }
	}
	if (!h.DryRun && UpgradeRunning()) || dnsjob.Running(dnsState(h), active) {
		return nil, helper.Refused("an upgrade or a DNS change is running; try again when it has finished")
	}
	confPath := h.ConfigPath()
	if !isFile(confPath) {
		return nil, helper.Refusedf("this machine has no %s; run install.sh once first", confPath)
	}
	b, err := os.ReadFile(confPath)
	if err != nil {
		return nil, err
	}
	oldConf := string(b)
	newConf, err := config.ReplaceTable(oldConf, "dns", "provider = "+helper.TOMLStr(p.Name)+"\n")
	if err == nil {
		var raw map[string]any
		if raw, err = config.LoadsTOML(newConf); err == nil {
			_, err = config.ParseDNS(raw["dns"])
		}
	}
	if err != nil {
		return nil, helper.Refusedf("%s: %s", confPath, err)
	}
	// Other lines of the credentials file (AWS_REGION beside Route 53's keys, say) stay
	// while the provider does.
	envPath := dnsEnv(h)
	var extra strings.Builder
	if p.Name == c.DNS.Provider && isFile(envPath) {
		old, err := os.ReadFile(envPath)
		if err != nil {
			return nil, err
		}
		for _, line := range pystr.SplitLines(string(old), false) {
			key, _, _ := strings.Cut(line, "=")
			if pystr.Strip(line) != "" && !contains(p.Env, pystr.Strip(key)) {
				extra.WriteString(line + "\n")
			}
		}
	}
	var envText strings.Builder
	for _, k := range order {
		envText.WriteString(k + "=" + env[k] + "\n")
	}
	envText.WriteString(extra.String())
	if h.DNSWrites {
		for _, f := range []string{confPath, envPath} {
			if isFile(f) { // one step back: <file>.bak (root, 600)
				old, err := os.ReadFile(f)
				if err != nil {
					return nil, err
				}
				if err := helper.WriteRootFile(f+".bak", string(old), 0o600); err != nil {
					return nil, err
				}
			}
		}
		if err := helper.WriteRootFile(envPath, envText.String(), 0o600); err != nil {
			return nil, err
		}
		if newConf != oldConf {
			if err := helper.WriteRootFile(confPath, newConf, 0o644); err != nil {
				return nil, err
			}
		}
	}
	audit.Log("dns", fmt.Sprintf("set provider=%s (was %s)", p.Name, c.DNS.Provider), actor)
	return helper.Ok("provider", p.Name, "label", p.Label, "changed", p.Name != c.DNS.Provider), nil
}

// opDNSApply runs install.sh as its own background job (a transient unit), so it carries
// on while install.sh restarts this helper and the dashboard.
func opDNSApply(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	if UpgradeRunning() {
		return nil, helper.Refused("an upgrade is running; apply the DNS change after it finishes")
	}
	state := dnsState(h)
	if dnsjob.Running(state, nil) {
		return nil, helper.Refused("a DNS change is already being applied")
	}
	// Marked running before the unit starts, so the page that follows it never reads the
	// previous job's end.
	dnsjob.WriteState(pyjson.NewOrdered("running", true, "started", time.Now().Unix(), "finished", 0, "error", "",
		"output", ""), state)
	code, stderr, err := SystemdRun("--quiet", "--collect", "--unit="+dnsjob.Unit, "--property=TimeoutStartSec=1800",
		filepath.Join(config.RepoRoot, "bin", "tinyguy"), "dnsjob", "run")
	if err != nil || code != 0 {
		why := "?"
		if lines := pystr.SplitLines(pystr.Strip(stderr), false); len(lines) > 0 {
			why = lines[len(lines)-1]
		} else if err != nil {
			why = err.Error()
		}
		why = pystr.Head(why, 200)
		dnsjob.WriteState(pyjson.NewOrdered("running", false, "finished", time.Now().Unix(),
			"error", "couldn't start: "+why, "output", ""), state)
		return nil, helper.Refused("couldn't start applying the DNS change: " + why)
	}
	audit.Log("dns", "apply start", actor)
	return helper.Ok(), nil
}

func opDNSRecords(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	kind := recordsKind(c)
	if h.DryRun {
		return helper.Ok("records", kind, "problems", false, "lines", []string{}), nil
	}
	lines := []string{}
	rc, err := dns.Run(c, true, func(s string) { lines = append(lines, s) }, nil,
		dnsprovider.EnvFile(dnsprovider.DNS(c.DNS), dnsEnv(h), dnsLegacy(h)))
	var exit *dnsprovider.Exit
	if errors.As(err, &exit) { // no tailnet address, or no credentials
		return nil, helper.Refused(exit.Msg)
	}
	if err != nil {
		return nil, err
	}
	audit.Log("dns", fmt.Sprintf("records provider=%s rc=%d", c.DNS.Provider, rc), actor)
	return helper.Ok("records", kind, "problems", rc != 0, "lines", lines), nil
}
