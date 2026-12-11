package dnsprovider_test

// The [dns] table as config reads it (an external test: config imports this package).

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	. "github.com/treehousetim/tinyguy/internal/dnsprovider"
)

func eq(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("\n got %#v\nwant %#v", got, want)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- the registry and [dns]

func dnsOf(t *testing.T, table any) DNS {
	t.Helper()
	raw := map[string]any{"domain": "example.com"}
	if table != nil {
		raw["dns"] = table
	}
	c, err := config.Parse(raw, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return DNS(c.DNS)
}

func TestNamesFollowProviders(t *testing.T) {
	// names.go (the foundation's, which config reads) and this table name the same
	// providers in the same order.
	var got []string
	for _, p := range Providers {
		got = append(got, p.Name)
	}
	eq(t, append(got, Manual), Names)
	eq(t, Providers[0].Name, DefaultProvider)
}

func TestDefaultIsDigitalOcean(t *testing.T) {
	d := dnsOf(t, nil)
	eq(t, d, DNS{"digitalocean", "", ""})
	if !strings.HasPrefix(Module(d), "github.com/caddy-dns/digitalocean@v") {
		t.Error(Module(d))
	}
	eq(t, CaddyDNSLine(d), "digitalocean {env.DO_AUTH_TOKEN}")
	eq(t, EnvVars(d), []string{"DO_AUTH_TOKEN"})
	eq(t, dnsOf(t, map[string]any{}).Provider, "digitalocean")
}

func TestBuiltinAndCustom(t *testing.T) {
	d := dnsOf(t, map[string]any{"provider": "cloudflare"})
	if !strings.HasPrefix(Module(d), "github.com/caddy-dns/cloudflare@v") {
		t.Error(Module(d))
	}
	eq(t, EnvVars(d), []string{"CF_API_TOKEN"})
	d = dnsOf(t, map[string]any{"caddy_module": "github.com/caddy-dns/porkbun@v0.3.1",
		"caddy_dns": "porkbun {\n api_key {env.PORKBUN_API_KEY}\n api_secret_key {$PORKBUN_API_SECRET_KEY}\n}"})
	eq(t, d.Provider, "manual")
	eq(t, Module(d), "github.com/caddy-dns/porkbun@v0.3.1")
	eq(t, EnvVars(d), []string{"PORKBUN_API_KEY", "PORKBUN_API_SECRET_KEY"})
	if c, err := RecordsClient(d, ""); c != nil || err != nil {
		t.Error(c, err)
	}
	eq(t, dnsOf(t, map[string]any{"provider": "manual", "caddy_module": "example.com/dns/x", "caddy_dns": "x"}).Provider, "manual")
}

// test_core's DnsProviderTests.test_errors: every one of these [dns] tables is refused.
func TestErrors(t *testing.T) {
	for _, table := range []any{
		"cloudflare",
		map[string]any{"provider": "bind9"},
		map[string]any{"provider": "digitalocean", "token": "x"},
		map[string]any{"provider": "manual"},
		map[string]any{"caddy_module": "github.com/caddy-dns/porkbun"},
		map[string]any{"caddy_dns": "porkbun {env.X}"},
		map[string]any{"provider": "cloudflare", "caddy_module": "github.com/caddy-dns/x", "caddy_dns": "x"},
		map[string]any{"caddy_module": "github.com/caddy-dns/x; rm -rf /", "caddy_dns": "x"},
		map[string]any{"caddy_module": "github.com/caddy-dns/x", "caddy_dns": "x {env.A"},
		map[string]any{"caddy_module": "github.com/caddy-dns/x", "caddy_dns": "x }\n}"},
		map[string]any{"caddy_module": "github.com/caddy-dns/x", "caddy_dns": "{env.A}"},
	} {
		_, err := config.Parse(map[string]any{"domain": "example.com", "dns": table}, nil, nil)
		if !config.IsError(err) {
			t.Errorf("accepted %#v (%v)", table, err)
		}
	}
}

func TestRegistry(t *testing.T) {
	if len(Providers) < 6 {
		t.Fatal(len(Providers))
	}
	for _, p := range Providers {
		if !ModuleRE.MatchString(p.Module) {
			t.Error(p.Name, p.Module)
		}
		if why := CheckCaddyDNS(p.CaddyDNS); why != "" {
			t.Error(p.Name, why)
		}
		if !strings.HasPrefix(p.CaddyDNS, p.Name) {
			t.Error(p.Name)
		}
		if len(p.Env) == 0 || p.Label == "" || p.Credentials == "" {
			t.Error(p.Name)
		}
		// Every variable the dns line names is one the credentials file must set.
		for _, mm := range PlaceholderRE.FindAllStringSubmatch(p.CaddyDNS, -1) {
			if !contains(p.Env, mm[1]) {
				t.Error(p.Name, mm[1])
			}
		}
	}
	var withRecords []string
	for _, p := range Providers {
		if p.Records != nil {
			withRecords = append(withRecords, p.Name)
		}
	}
	eq(t, withRecords, []string{"digitalocean", "cloudflare", "hetzner", "porkbun", "gandi"})
}

func TestTLSSnippet(t *testing.T) {
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(TLSSnippet(dnsOf(t, nil), ""), "\n"), "\n") {
		if !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	eq(t, lines, []string{"dns digitalocean {env.DO_AUTH_TOKEN}"})
	text := TLSSnippet(dnsOf(t, map[string]any{"provider": "porkbun"}), "# header\n")
	if !strings.Contains(text, "dns porkbun {\n\tapi_key {env.PORKBUN_API_KEY}\n") ||
		strings.Count(text, "{") != strings.Count(text, "}") || !strings.HasPrefix(text, "# header\n") {
		t.Error(text)
	}
}

func TestEnvFile(t *testing.T) {
	d := t.TempDir()
	newF, old := filepath.Join(d, "dns.env"), filepath.Join(d, "do.env")
	do, cf := dnsOf(t, nil), dnsOf(t, map[string]any{"provider": "cloudflare"})
	eq(t, EnvFile(do, newF, old), newF) // neither: the file to create
	os.WriteFile(old, []byte("DO_AUTH_TOKEN=x\n"), 0o600)
	eq(t, EnvFile(do, newF, old), old) // a DigitalOcean machine's do.env
	eq(t, EnvFile(cf, newF, old), newF)
	os.WriteFile(newF, []byte("DO_AUTH_TOKEN=y\n"), 0o600)
	eq(t, EnvFile(do, newF, old), newF)
	c, err := RecordsClient(do, newF)
	if err != nil {
		t.Fatal(err)
	}
	if dc, ok := c.(*DigitalOcean); !ok || dc.Token != "y" {
		t.Error(c)
	}
	_, err = RecordsClient(cf, newF) // no CF_API_TOKEN in it
	var ex *Exit
	if !errors.As(err, &ex) || ex.Msg != newF+" doesn't set CF_API_TOKEN (Cloudflare)." {
		t.Error(err)
	}
	_, err = RecordsClient(cf, filepath.Join(d, "none.env"))
	if !errors.As(err, &ex) || !regexp.MustCompile(`^Can't read .*none\.env \(No such file or directory\): the Cloudflare credentials\.$`).MatchString(ex.Msg) {
		t.Error(err)
	}
}
