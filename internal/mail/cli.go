package mail

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	cli.Register(cli.Command{Name: "mail", Help: "email from this machine: alerts and invitations (dev mail)", Run: Main})
}

// ---------------------------------------------------------------- setup

// DefaultAlertsTo is the active admins' logins (those that are email addresses).
func DefaultAlertsTo() string {
	reg, err := users.Load("")
	if err != nil {
		return ""
	}
	var out []string
	for _, u := range reg.Users {
		if u.Role == "admin" && u.Status == "active" && strings.Contains(u.Login, "@") {
			out = append(out, u.Login)
		}
	}
	return strings.Join(out, ",")
}

// Sleep waits between Resend's verification checks (tests: none).
var Sleep = time.Sleep

// ReadSecret reads a line without showing it (getpass; tests: a fake).
var ReadSecret = func(prompt string, in *bufio.Reader, stderr io.Writer) (string, error) {
	fmt.Fprint(stderr, prompt)
	off := exec.Command("stty", "-echo")
	off.Stdin = os.Stdin
	hidden := off.Run() == nil
	line, err := in.ReadString('\n')
	if hidden {
		on := exec.Command("stty", "echo")
		on.Stdin = os.Stdin
		on.Run()
		fmt.Fprintln(stderr)
	}
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// Setup is `dev mail setup`: the Resend domain, its DNS records, a sending-only key, and
// the system side. A failure of Resend's is an *Error; of the credentials file an
// *dnsprovider.Exit.
func Setup(c *config.Config, alertsTo string, newKey bool, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	p := func(a ...any) { fmt.Fprintln(stdout, a...) }
	if c.MailDomain == "" {
		path, _ := config.Path("", "")
		p(fmt.Sprintf("No mail_domain in %s. Add e.g. mail_domain = \"%s\" first.", filepath.Base(path), c.Domain))
		return 2, nil
	}
	in := bufio.NewReader(stdin)
	env := ReadEnv("")
	p(fmt.Sprintf("Sending domain: %s   (from tinyguy@%s)\n", c.MailDomain, c.MailDomain))
	p("Paste a Resend API key with FULL access (resend.com → API Keys → Create, Full access).")
	p("It's used once, to add the domain and make a sending-only key. It isn't stored;")
	p("you can delete it in Resend afterwards.")
	full, err := ReadSecret("Resend full-access key: ", in, stderr)
	if err != nil {
		return 1, err
	}
	full = pystr.Strip(full)
	if !strings.HasPrefix(full, "re_") {
		p("That doesn't look like a Resend key (re_…).")
		return 2, nil
	}
	rs := &Resend{Key: full}
	d, err := rs.Domain(c.MailDomain)
	if err != nil {
		return 1, err
	}
	get := func(k, def string) string {
		if v, ok := d[k]; ok {
			return pystr.Str(v)
		}
		return def
	}
	id := get("id", "")
	p(fmt.Sprintf("\n✓ Resend domain %s (%s, region %s)", get("name", ""), get("status", "?"), get("region", "?")))

	dnsCfg := dnsprovider.DNS(c.DNS)
	p(fmt.Sprintf("\nDNS (%s):", dnsprovider.Label(dnsCfg)))
	records, _ := d["records"].([]any)
	wanted, err := DNSWanted(records, c.MailDomain)
	if err != nil {
		return 1, err
	}
	ok, err := ApplyDNS(wanted, true, func(s string) { p(s) }, &dnsCfg)
	if err != nil {
		return 1, err
	}
	if !ok {
		p("Some records need fixing by hand (above); run setup again after.")
	}
	if _, err := rs.Call("POST", "/domains/"+id+"/verify", nil); err != nil {
		return 1, err
	}
	st := ""
	for i := 0; i < 12; i++ {
		Sleep(5 * time.Second)
		r, err := rs.Call("GET", "/domains/"+id, nil)
		if err != nil {
			return 1, err
		}
		st = pystr.Str(r["status"])
		if r["status"] == nil {
			st = "None"
		}
		if st == "verified" {
			break
		}
	}
	if st == "verified" {
		p("✓ Resend verification: " + st)
	} else {
		p("• Resend verification: " + st + " (DNS can take a few minutes; `dev mail status` shows it later)")
	}

	if env["RESEND_API_KEY"] != "" && !newKey {
		p("✓ keeping the sending key already in mail.env (--new-key to replace it)")
	} else {
		k, err := rs.Call("POST", "/api-keys", orderedKey(pystr.Head("tinyguy "+Hostname()+" sending", 50), id))
		if err != nil {
			return 1, err
		}
		env["RESEND_API_KEY"] = pystr.Str(k["token"])
		p("✓ made a sending-only key for this domain")
	}
	env["MAIL_FROM"] = "tinyguy@" + c.MailDomain
	env["MAIL_NAME"] = "tinyguy (" + c.DashboardFQDN() + ")"
	to := alertsTo
	if to == "" {
		to = env["ALERTS_TO"]
	}
	if to == "" {
		to = DefaultAlertsTo()
	}
	if to == "" {
		fmt.Fprint(stdout, "Send alerts to (comma-separated addresses): ")
		line, _ := in.ReadString('\n')
		to = pystr.Strip(line)
	}
	env["ALERTS_TO"] = to
	for _, a := range Recipients(env) {
		if !strings.Contains(a, "@") {
			p("Not an address list: " + pystr.Repr(to))
			return 2, nil
		}
	}
	if err := WriteEnv(env, ""); err != nil {
		return 1, err
	}
	p(fmt.Sprintf("✓ wrote %s (root, 600): alerts go to %s", MailEnv, to))
	p("\nSystem side:")
	ApplySystem(false, func(s string) { p(s) })
	p(fmt.Sprintf("\nNext: dev mail test   (sends one message to %s)", to))
	return 0, nil
}

func orderedKey(name, domainID string) *pyjson.Ordered {
	return pyjson.NewOrdered("name", name, "permission", "sending_access", "domain_id", domainID)
}

// Status is `dev mail status`.
func Status(c *config.Config, stdout io.Writer) int {
	p := func(s string) { fmt.Fprintln(stdout, s) }
	env := ReadEnv("")
	md := c.MailDomain
	if md == "" {
		md = "(not set in config)"
	}
	p("mail_domain:  " + md)
	if !Configured(env) {
		p("mail.env:     not set up (dev mail setup)")
		return 1
	}
	p(fmt.Sprintf("from:         %s <%s>", env["MAIL_NAME"], env["MAIL_FROM"]))
	p("alerts to:    " + env["ALERTS_TO"])
	p("sending key:  " + pystr.Head(env["RESEND_API_KEY"], 6) + "… (sending only)")
	if stale := Stale(env); len(stale) == 0 {
		p("system files: all in place")
	} else {
		p("system files: out of date: " + strings.Join(stale, ", ") + " (dev upgrade)")
	}
	if c.MailDomain != "" {
		if _, out, _, err := Command(10*time.Second, nil, "dig", "+short", "TXT", "resend._domainkey."+c.MailDomain); err == nil {
			yes := "not visible yet"
			if strings.TrimSpace(string(out)) != "" {
				yes = "yes"
			}
			p("DKIM in DNS:  " + yes)
		}
	}
	_, out, _, _ := Command(0, nil, "journalctl", "-t", "msmtp", "-n", "5", "--no-pager", "-o", "short-iso")
	log := strings.TrimSpace(string(out))
	if log == "" {
		log = "  (none)"
	}
	p("last sends:\n" + log)
	return 0
}

// ---------------------------------------------------------------- the command

var mailCmds = []string{"setup", "status", "test", "apply", "alert", "daily"}

// Geteuid is os.Geteuid (tests: root).
var Geteuid = os.Geteuid

// Main is `tinyguy mail setup|status|test|apply|alert|daily` (dev mail).
func Main(args []string, stdout, stderr io.Writer) int {
	const prog = "dev mail"
	if len(args) == 0 {
		fmt.Fprintf(stderr, "%s: error: the following arguments are required: cmd\n", prog)
		return 2
	}
	cmd := args[0]
	if !cli.Choice(stderr, prog, "cmd", cmd, mailCmds...) {
		return 2
	}
	fs := cli.NewFlags("mail "+cmd, stderr)
	alertsTo := fs.String("alerts-to", "", "comma-separated addresses (default: the active admins)")
	newKey := fs.Bool("new-key", false, "replace the stored sending key")
	check := fs.Bool("check", false, "")
	pos, err := cli.Parse(fs, args[1:])
	if err != nil {
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	allowed := map[string][]string{"setup": {"alerts-to", "new-key"}, "apply": {"check"}}
	for name := range set {
		if !contains(allowed[cmd], name) {
			fmt.Fprintf(stderr, "%s: error: unrecognized arguments: --%s\n", prog, name)
			return 2
		}
	}
	maxPos := map[string]int{"test": 1, "alert": 1}[cmd]
	if cmd == "alert" && len(pos) == 0 {
		fmt.Fprintf(stderr, "%s alert: error: the following arguments are required: unit\n", prog)
		return 2
	}
	if len(pos) > maxPos {
		fmt.Fprintf(stderr, "%s: error: unrecognized arguments: %s\n", prog, strings.Join(pos[maxPos:], " "))
		return 2
	}

	if Geteuid() != 0 {
		fmt.Fprintln(stderr, "dev mail runs as root (it reads /etc/tinyguy/mail.env).")
		return 2
	}
	rc, err := run(cmd, pos, *alertsTo, *newKey, *check, stdout, stderr)
	if err != nil {
		if IsError(err) {
			fmt.Fprintf(stderr, "✗ %s\n", err)
			return 1
		}
		// SystemExit(message) and the rest: the message, exit 1.
		fmt.Fprintln(stderr, err)
		return 1
	}
	return rc
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func run(cmd string, pos []string, alertsTo string, newKey, check bool, stdout, stderr io.Writer) (int, error) {
	out := func(s string) { fmt.Fprintln(stdout, s) }
	switch cmd {
	case "apply":
		ApplySystem(check, out)
		return 0, nil
	case "alert":
		return 0, Alert(pos[0], time.Now())
	}
	c, err := config.Load()
	if err != nil {
		return 1, err
	}
	switch cmd {
	case "setup":
		return Setup(c, alertsTo, newKey, os.Stdin, stdout, stderr)
	case "status":
		return Status(c, stdout), nil
	case "test":
		env := ReadEnv("")
		to := Recipients(env)
		if len(pos) == 1 && pos[0] != "" {
			to = []string{pos[0]}
		}
		err := Send(to, fmt.Sprintf("[%s] test message", FQDN()),
			fmt.Sprintf("This is a test from %s, sent with `dev mail test`.\n", c.DashboardFQDN())+
				"Alerts (failed services, disk, certificate) and invitations come from this address.\n", env)
		if err != nil {
			return 1, err
		}
		out("✓ sent to " + strings.Join(to, ", "))
		return 0, nil
	case "daily":
		problems := DailyProblems(c)
		if len(problems) > 0 {
			env := ReadEnv("")
			err := Send(Recipients(env), fmt.Sprintf("[%s] daily check: %d problem(s)", FQDN(), len(problems)),
				strings.Join(problems, "\n\n")+"\n", env)
			if err != nil {
				return 1, err
			}
		}
		out(fmt.Sprintf("%d problem(s)", len(problems)))
		return 0, nil
	}
	return 0, errors.New("unknown command " + cmd)
}
