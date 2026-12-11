package dns

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// TTL is the records' time to live.
const TTL = 300

func init() {
	cli.Register(cli.Command{Name: "dns", Help: "public DNS for this machine's names (dev dns)", Run: Main})
}

// WantedNames are the names that point at this machine.
func WantedNames(c *config.Config) []string {
	names := []string{"*." + c.Domain}
	if !c.DashboardInWildcard() {
		names = append(names, c.DashboardFQDN())
	}
	return names
}

// ZoneFor is the longest zone (a domain at the DNS provider) that name is in.
func ZoneFor(name string, zones []string) (string, bool) { return dnsprovider.ZoneFor(name, zones) }

// Relative is a record name relative to the zone ("@" for the zone itself), as records
// clients use them.
func Relative(name, zone string) string { return dnsprovider.Relative(name, zone) }

// Key is a wanted record: its type and its name (relative to the zone).
type Key struct{ Type, Name string }

// Step is one line of a plan. Action: "ok", "create", "update", or "conflict" (several
// records: left alone). ID: the existing record's ("" for create and conflict).
type Step struct {
	Action, Type, Name, Data, ID string
}

// Plan is a step for each wanted (type, name) -> data, in (type, name) order.
func Plan(wanted map[Key]string, existing []dnsprovider.Record) []Step {
	keys := make([]Key, 0, len(wanted))
	for k := range wanted {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Type != keys[j].Type {
			return keys[i].Type < keys[j].Type
		}
		return keys[i].Name < keys[j].Name
	})
	out := []Step{}
	for _, k := range keys {
		data := wanted[k]
		var have []dnsprovider.Record
		for _, r := range existing {
			if r.Type == k.Type && r.Name == k.Name {
				have = append(have, r)
			}
		}
		switch {
		case len(have) == 0:
			out = append(out, Step{"create", k.Type, k.Name, data, ""})
		case len(have) > 1:
			out = append(out, Step{"conflict", k.Type, k.Name, data, ""})
		case have[0].Data == data:
			out = append(out, Step{"ok", k.Type, k.Name, data, have[0].ID})
		default:
			out = append(out, Step{"update", k.Type, k.Name, data, have[0].ID})
		}
	}
	return out
}

// Addr is one of the machine's tailnet addresses: its record type (A, AAAA) and address.
type Addr struct{ Type, IP string }

// TailnetIPs are the machine's tailnet addresses, IPv4 first (tests: a fake). None is an
// *dnsprovider.Exit.
var TailnetIPs = func() ([]Addr, error) {
	var ips []Addr
	for _, f := range [][2]string{{"A", "-4"}, {"AAAA", "-6"}} {
		out, _ := exec.Command("tailscale", "ip", f[1]).Output()
		if fields := pystr.Split(string(out)); len(fields) > 0 {
			ips = append(ips, Addr{f[0], fields[0]})
		}
	}
	if len(ips) == 0 {
		return nil, &dnsprovider.Exit{Msg: "Tailscale isn't up: no tailnet address to point the names at."}
	}
	return ips, nil
}

// Check is dnsprovider.Check for this machine's provider, with its credentials file (or
// path, when not "").
func Check(c *config.Config, path string) dnsprovider.CheckResult {
	d := dnsprovider.DNS(c.DNS)
	p := dnsprovider.ProviderOf(d)
	if p == nil || p.Records == nil || c.DNS.CaddyDNS != "" {
		return dnsprovider.CheckResult{OK: nil, Message: dnsprovider.Unchecked}
	}
	if path == "" {
		path = dnsprovider.EnvFile(d, "", "")
	}
	env, err := dnsprovider.ReadEnv(path)
	if err != nil {
		f := false
		return dnsprovider.CheckResult{OK: &f, Message: fmt.Sprintf("can't read %s (%s)", path, dnsprovider.Strerror(err))}
	}
	return dnsprovider.Check(p.Name, env, c.Domain)
}

// Run reports on (or, with apply, creates and corrects) the machine's records; or, for a
// provider without a records client, prints the records to create by hand. ips nil: the
// machine's (TailnetIPs); path "": the credentials file. The error is an
// *dnsprovider.Exit (no tailnet address; the credentials file unreadable or incomplete).
func Run(c *config.Config, apply bool, out func(string), ips []Addr, path string) (int, error) {
	if ips == nil {
		var err error
		if ips, err = TailnetIPs(); err != nil {
			return 0, err
		}
	}
	d := dnsprovider.DNS(c.DNS)
	client, err := dnsprovider.RecordsClient(d, path)
	if err != nil {
		return 0, err
	}
	if client == nil {
		who := dnsprovider.Label(d)
		out(fmt.Sprintf("Records at %s are created by hand (tinyguy has no records client for it). Create these:", who))
		var recs []dnsprovider.ManualRecord
		for _, n := range WantedNames(c) {
			for _, a := range ips {
				recs = append(recs, dnsprovider.ManualRecord{FQDN: n, Type: a.Type, Value: a.IP, TTL: TTL})
			}
		}
		for _, line := range dnsprovider.ManualLines(recs) {
			out(line)
		}
		if apply {
			out("(--apply changes nothing here: create the records above in the provider's control panel)")
		}
		return 0, nil
	}
	rc, err := ReportOrApply(c, client, ips, apply, out)
	var apiErr *dnsprovider.APIError
	if errors.As(err, &apiErr) {
		out("✗ " + apiErr.Error())
		return 1, nil
	}
	return rc, err
}

// ReportOrApply compares the machine's names with the zone's records and, with apply,
// creates and corrects them.
func ReportOrApply(c *config.Config, client dnsprovider.Client, ips []Addr, apply bool, out func(string)) (int, error) {
	zones, err := client.Zones()
	if err != nil {
		return 0, err
	}
	rc := 0
	for _, name := range WantedNames(c) {
		zone, ok := ZoneFor(name, zones)
		if !ok {
			out(fmt.Sprintf("✗ %s: no %s zone holds it (zones: %s)", name, client.Label(), strings.Join(zones, ", ")))
			rc = 1
			continue
		}
		rel := Relative(name, zone)
		wanted := map[Key]string{}
		for _, a := range ips {
			wanted[Key{a.Type, rel}] = a.IP
		}
		existing, err := client.Records(zone)
		if err != nil {
			return rc, err
		}
		for _, s := range Plan(wanted, existing) {
			label := fmt.Sprintf("%-4s %s -> %s", s.Type, name, s.Data)
			switch {
			case s.Action == "ok":
				out("✓ " + label)
			case s.Action == "conflict":
				out(fmt.Sprintf("• %s: several %s records exist; fix by hand in %s", label, s.Type, client.Label()))
				rc = 1
			case !apply:
				out(fmt.Sprintf("• would %s: %s", s.Action, label))
			default:
				if s.Action == "create" {
					err = client.Create(zone, s.Type, s.Name, s.Data, TTL, nil)
				} else {
					err = client.Update(zone, s.ID, s.Type, s.Name, s.Data, TTL, nil)
				}
				if err != nil {
					return rc, err
				}
				out(fmt.Sprintf("✓ %sd: %s", s.Action, label))
			}
		}
	}
	if !apply {
		out("(report only; `dev dns --apply` makes the changes)")
	}
	return rc, nil
}

// Main is `tinyguy dns [check] [--apply] [--env-file PATH]` (dev dns).
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("dns", stderr)
	apply := fs.Bool("apply", false, "make the changes (default: report only)")
	envFile := fs.String("env-file", "", "check: the credentials file to try")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 1 {
		fmt.Fprintf(stderr, "dev dns: error: unrecognized arguments: %s\n", strings.Join(pos[1:], " "))
		return 2
	}
	what := ""
	if len(pos) == 1 {
		if !cli.Choice(stderr, "dev dns", "what", pos[0], "check") {
			return 2
		}
		what = pos[0]
	}
	c, err := config.Load()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if what == "check" {
		r := Check(c, *envFile)
		mark, code := "•", 3
		if r.OK != nil && *r.OK {
			mark, code = "✓", 0
		} else if r.OK != nil {
			mark, code = "✗", 1
		}
		fmt.Fprintf(stdout, "%s %s: %s\n", mark, dnsprovider.Label(dnsprovider.DNS(c.DNS)), r.Message)
		return code
	}
	rc, err := Run(c, *apply, func(s string) { fmt.Fprintln(stdout, s) }, nil, "")
	if err != nil {
		// SystemExit(message): the message on stderr, exit 1.
		fmt.Fprintln(stderr, err)
		return 1
	}
	return rc
}
