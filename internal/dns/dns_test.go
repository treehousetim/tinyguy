package dns

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	dnsprovider.DNSEnv = filepath.Join(testenv.Root, "dns.env")
	dnsprovider.LegacyDOEnv = filepath.Join(testenv.Root, "do.env")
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

func parse(t *testing.T, raw map[string]any) *config.Config {
	t.Helper()
	c, err := config.Parse(raw, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNamesZoneRelative(t *testing.T) {
	own := parse(t, map[string]any{"domain": "tinyguy.example.org", "dashboard_host": "tinyguy.example.org"})
	eq(t, WantedNames(own), []string{"*.tinyguy.example.org", "tinyguy.example.org"})
	eq(t, WantedNames(parse(t, map[string]any{"domain": "example.com"})), []string{"*.example.com"}) // dashboard inside
	zones := []string{"example.org", "media.example.net"}
	if z, ok := ZoneFor("*.tinyguy.example.org", zones); !ok || z != "example.org" {
		t.Error(z, ok)
	}
	if _, ok := ZoneFor("tinyguy.example.com", zones); ok {
		t.Error("no zone holds it")
	}
	eq(t, Relative("tinyguy.example.org", "example.org"), "tinyguy")
	eq(t, Relative("*.tinyguy.example.org", "example.org"), "*.tinyguy")
	eq(t, Relative("example.org", "example.org"), "@")
}

func TestPlan(t *testing.T) {
	existing := []dnsprovider.Record{
		{ID: "1", Type: "A", Name: "tinyguy", Data: "100.1.1.1"},
		{ID: "2", Type: "A", Name: "*.tinyguy", Data: "100.9.9.9"},
		{ID: "3", Type: "A", Name: "dup", Data: "1"}, {ID: "4", Type: "A", Name: "dup", Data: "2"},
		{ID: "5", Type: "A", Name: "www", Data: "165.1.1.1"}, // someone else's: untouched
	}
	wanted := map[Key]string{{"A", "tinyguy"}: "100.1.1.1", {"A", "*.tinyguy"}: "100.1.1.1",
		{"AAAA", "tinyguy"}: "fd7a::1", {"A", "dup"}: "1"}
	got := map[Key][2]string{}
	var order []Key
	for _, s := range Plan(wanted, existing) {
		got[Key{s.Type, s.Name}] = [2]string{s.Action, s.ID}
		order = append(order, Key{s.Type, s.Name})
	}
	eq(t, got[Key{"A", "tinyguy"}], [2]string{"ok", "1"})
	eq(t, got[Key{"A", "*.tinyguy"}], [2]string{"update", "2"})
	eq(t, got[Key{"AAAA", "tinyguy"}], [2]string{"create", ""})
	eq(t, got[Key{"A", "dup"}], [2]string{"conflict", ""})
	if _, ok := got[Key{"A", "www"}]; ok {
		t.Error("www planned")
	}
	eq(t, order, []Key{{"A", "*.tinyguy"}, {"A", "dup"}, {"A", "tinyguy"}, {"AAAA", "tinyguy"}})
}

// fakeClient is a records client over a list of records.
type fakeClient struct {
	zones   []string
	records []dnsprovider.Record
	calls   []string
}

func (f *fakeClient) Label() string                                     { return "Fake" }
func (f *fakeClient) Zones() ([]string, error)                          { return f.zones, nil }
func (f *fakeClient) Records(zone string) ([]dnsprovider.Record, error) { return f.records, nil }
func (f *fakeClient) Create(zone, rtype, name, data string, ttl int, p *int) error {
	f.calls = append(f.calls, "create "+zone+" "+rtype+" "+name+" "+data)
	return nil
}
func (f *fakeClient) Update(zone, id, rtype, name, data string, ttl int, p *int) error {
	f.calls = append(f.calls, "update "+zone+" "+id+" "+rtype+" "+name+" "+data)
	return nil
}
func (f *fakeClient) Check(domain string) dnsprovider.CheckResult { return dnsprovider.CheckResult{} }

var ips = []Addr{{"A", "100.64.0.1"}, {"AAAA", "fd7a::1"}}

func TestReportOrApply(t *testing.T) {
	c := parse(t, map[string]any{"domain": "dev.example.com", "dashboard_host": "tinyguy.example.com"})
	f := &fakeClient{zones: []string{"example.com"}, records: []dnsprovider.Record{
		{ID: "7", Type: "A", Name: "*.dev", Data: "100.64.0.9"},
		{ID: "8", Type: "AAAA", Name: "*.dev", Data: "fd7a::1"}}}
	var lines []string
	rc, err := ReportOrApply(c, f, ips, false, func(s string) { lines = append(lines, s) })
	if err != nil || rc != 0 {
		t.Fatal(rc, err)
	}
	eq(t, lines, []string{
		"• would update: A    *.dev.example.com -> 100.64.0.1",
		"✓ AAAA *.dev.example.com -> fd7a::1",
		"• would create: A    tinyguy.example.com -> 100.64.0.1",
		"• would create: AAAA tinyguy.example.com -> fd7a::1",
		"(report only; `dev dns --apply` makes the changes)"})
	if len(f.calls) != 0 {
		t.Error(f.calls)
	}
	lines = nil
	ReportOrApply(c, f, ips, true, func(s string) { lines = append(lines, s) })
	eq(t, f.calls, []string{"update example.com 7 A *.dev 100.64.0.1", "create example.com A tinyguy 100.64.0.1",
		"create example.com AAAA tinyguy fd7a::1"})
	eq(t, lines[0], "✓ updated: A    *.dev.example.com -> 100.64.0.1")
	// A name no zone holds.
	lines = nil
	f = &fakeClient{zones: []string{"example.org"}}
	rc, _ = ReportOrApply(c, f, ips, false, func(s string) { lines = append(lines, s) })
	eq(t, rc, 1)
	eq(t, lines[0], "✗ *.dev.example.com: no Fake zone holds it (zones: example.org)")
}

func TestRunByHand(t *testing.T) {
	c := parse(t, map[string]any{"domain": "example.com", "dns": map[string]any{"provider": "namecheap"}})
	var lines []string
	rc, err := Run(c, true, func(s string) { lines = append(lines, s) }, ips, "")
	if err != nil || rc != 0 {
		t.Fatal(rc, err)
	}
	eq(t, lines, []string{
		"Records at Namecheap are created by hand (tinyguy has no records client for it). Create these:",
		"  *.example.com  A  100.64.0.1  TTL 300",
		"  *.example.com  AAAA  fd7a::1  TTL 300",
		"(--apply changes nothing here: create the records above in the provider's control panel)"})
}

func TestRunWithoutCredentials(t *testing.T) {
	c := parse(t, map[string]any{"domain": "example.com"})
	_, err := Run(c, false, func(string) {}, ips, filepath.Join(testenv.Root, "missing.env"))
	if err == nil || !strings.Contains(err.Error(), "the DigitalOcean credentials.") {
		t.Fatal(err)
	}
	old := TailnetIPs
	TailnetIPs = func() ([]Addr, error) {
		return nil, &dnsprovider.Exit{Msg: "Tailscale isn't up: no tailnet address to point the names at."}
	}
	defer func() { TailnetIPs = old }()
	if _, err := Run(c, false, func(string) {}, nil, ""); err == nil || !strings.HasPrefix(err.Error(), "Tailscale isn't up") {
		t.Fatal(err)
	}
}

func TestCheck(t *testing.T) {
	c := parse(t, map[string]any{"domain": "example.com", "dns": map[string]any{"provider": "route53"}})
	r := Check(c, "")
	if r.OK != nil || r.Message != dnsprovider.Unchecked {
		t.Error(r)
	}
	c = parse(t, map[string]any{"domain": "example.com"})
	r = Check(c, filepath.Join(testenv.Root, "none.env"))
	if r.OK == nil || *r.OK || !strings.HasSuffix(r.Message, "none.env (No such file or directory)") {
		t.Error(r)
	}
}

func TestMainCheckExitCodes(t *testing.T) {
	conf := filepath.Join(testenv.Root, "check.toml")
	os.WriteFile(conf, []byte("domain = \"example.com\"\n[dns]\nprovider = \"route53\"\n"), 0o644)
	t.Setenv("TINYGUY_CONFIG", conf)
	var out, errb bytes.Buffer
	eq(t, Main([]string{"check"}, &out, &errb), 3)
	eq(t, out.String(), "• Amazon Route 53: "+dnsprovider.Unchecked+"\n")
	eq(t, Main([]string{"nope"}, &out, &errb), 2)
	if !strings.Contains(errb.String(), "invalid choice: 'nope'") {
		t.Error(errb.String())
	}
}
