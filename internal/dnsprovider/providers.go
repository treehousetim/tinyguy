package dnsprovider

// DNS providers: the certificate's DNS challenge (Caddy) and the public records.
//
// The machine config's optional [dns] table picks one (internal/config):
//
//	[dns]
//	provider = "cloudflare"        # default "digitalocean"
//
// For each built-in provider this package knows:
//   - the Caddy module the edge image is built with (edge/Dockerfile, DNS_MODULE),
//   - the `dns …` line Caddy uses for the DNS challenge (written by `dev sync` to
//     ~/.local/state/tinyguy/tls-dns.caddy, imported inside each `tls { }` block),
//   - the variables its credentials file must set,
//   - a records client, when `dev dns` and `dev mail setup` can create records through
//     the provider's API (DigitalOcean, Cloudflare, Hetzner, Porkbun, Gandi). Without one,
//     they print the records to create by hand. A records client also checks credentials
//     (Check) before they are saved.
//
// Any other Caddy DNS module: provider = "manual" (or no provider) with caddy_module and
// caddy_dns; its records are created by hand.
//
// Credentials: /etc/edge/dns.env (root, 600), KEY=value lines. A DigitalOcean machine
// without that file uses /etc/edge/do.env, the file earlier setups wrote.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// The credentials files (variables, so tests can point them elsewhere).
var (
	DNSEnv      = "/etc/edge/dns.env"
	LegacyDOEnv = "/etc/edge/do.env"
)

// TLSDNSImport is where the edge container finds the generated snippet (render's
// TLS_DNS_FILE on the host).
const TLSDNSImport = "/etc/edge-gen/tls-dns.caddy"

// Provider is one built-in DNS provider.
type Provider struct {
	Name     string
	Label    string
	Module   string   // Go module path @ an exact version, for `xcaddy build --with`
	CaddyDNS string   // what follows `dns` inside a tls { } block
	Env      []string // variables the credentials file must set
	// Records makes its records client; nil: records are created by hand.
	Records func(env map[string]string) Client
	// Credentials: what the credentials are, for the docs and messages.
	Credentials string
}

// Providers are the built-in providers, in the order of Names (which adds Manual).
var Providers = []Provider{
	{"digitalocean", "DigitalOcean", "github.com/caddy-dns/digitalocean@v0.0.0-20250606074528-04bde2867106",
		"digitalocean {env.DO_AUTH_TOKEN}", []string{"DO_AUTH_TOKEN"}, NewDigitalOcean,
		"API token with the domain scope"},
	{"cloudflare", "Cloudflare", "github.com/caddy-dns/cloudflare@v0.2.4",
		"cloudflare {env.CF_API_TOKEN}", []string{"CF_API_TOKEN"}, NewCloudflare,
		"API token with Zone:Read and DNS:Edit on the zone"},
	{"route53", "Amazon Route 53", "github.com/caddy-dns/route53@v1.6.3",
		// The region is us-east-1 unless AWS_REGION is set; Route 53 itself is global.
		"route53 {\n\taccess_key_id {env.AWS_ACCESS_KEY_ID}\n\tsecret_access_key {env.AWS_SECRET_ACCESS_KEY}\n}",
		[]string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, nil,
		"IAM access key allowed to change the hosted zone's records"},
	{"hetzner", "Hetzner", "github.com/caddy-dns/hetzner/v2@v2.0.1",
		"hetzner {env.HETZNER_API_TOKEN}", []string{"HETZNER_API_TOKEN"}, NewHetzner,
		"Hetzner Console API token (read and write), from the project that holds the zone"},
	{"porkbun", "Porkbun", "github.com/caddy-dns/porkbun@v0.3.1",
		"porkbun {\n\tapi_key {env.PORKBUN_API_KEY}\n\tapi_secret_key {env.PORKBUN_API_SECRET_KEY}\n}",
		[]string{"PORKBUN_API_KEY", "PORKBUN_API_SECRET_KEY"}, NewPorkbun,
		"API key and secret key, with API access turned on for the domain"},
	{"namecheap", "Namecheap", "github.com/caddy-dns/namecheap@v1.0.0",
		"namecheap {\n\tapi_key {env.NAMECHEAP_API_KEY}\n\tuser {env.NAMECHEAP_API_USER}\n" +
			"\tapi_endpoint https://api.namecheap.com/xml.response\n\tclient_ip {env.NAMECHEAP_CLIENT_IP}\n}",
		[]string{"NAMECHEAP_API_KEY", "NAMECHEAP_API_USER", "NAMECHEAP_CLIENT_IP"}, nil,
		"API key, account name, and the machine's public IPv4 address (allow-listed in Namecheap)"},
	{"gandi", "Gandi", "github.com/caddy-dns/gandi@v1.2.1",
		"gandi {env.GANDI_BEARER_TOKEN}", []string{"GANDI_BEARER_TOKEN"}, NewGandi,
		"personal access token with the domain's technical configuration"},
}

// ByName is the built-in provider called name, or nil (PROVIDERS.get(name)).
func ByName(name string) *Provider {
	for i := range Providers {
		if Providers[i].Name == name {
			return &Providers[i]
		}
	}
	return nil
}

// PlaceholderRE is a {env.X} or {$X} placeholder in caddy_dns.
var PlaceholderRE = regexp.MustCompile(`\{(?:env\.|\$)([A-Za-z_][A-Za-z0-9_]*)(?::[^}]*)?\}`)

// ---------------------------------------------------------------- for a machine's [dns]

// DNS is a machine's [dns] table, the fields of config.DNSConfig (this package can't
// import config, which imports it): callers pass dnsprovider.DNS(c.DNS).
type DNS struct {
	Provider    string
	CaddyModule string
	CaddyDNS    string
}

// ProviderOf is the built-in provider, or nil for "manual".
func ProviderOf(d DNS) *Provider { return ByName(d.Provider) }

// Label is the provider's name for people.
func Label(d DNS) string {
	if p := ProviderOf(d); p != nil {
		return p.Label
	}
	return "your DNS provider"
}

// Module is the Caddy module the edge image is built with.
func Module(d DNS) string {
	if d.CaddyModule != "" {
		return d.CaddyModule
	}
	if p := ProviderOf(d); p != nil {
		return p.Module
	}
	return ""
}

// CaddyDNSLine is what follows `dns` in the tls blocks.
func CaddyDNSLine(d DNS) string {
	if d.CaddyDNS != "" {
		return d.CaddyDNS
	}
	if p := ProviderOf(d); p != nil {
		return p.CaddyDNS
	}
	return ""
}

// EnvVars are the variables the credentials file must set: the built-in's, or every
// {env.X} / {$X} in caddy_dns.
func EnvVars(d DNS) []string {
	if d.CaddyDNS != "" {
		out := []string{}
		seen := map[string]bool{}
		for _, m := range PlaceholderRE.FindAllStringSubmatch(d.CaddyDNS, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
		return out
	}
	if p := ProviderOf(d); p != nil {
		return append([]string{}, p.Env...)
	}
	return []string{}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// EnvFile is the credentials file: /etc/edge/dns.env, or /etc/edge/do.env on a
// DigitalOcean machine that has only that one. dnsEnv and legacy "" are DNSEnv and
// LegacyDOEnv.
func EnvFile(d DNS, dnsEnv, legacy string) string {
	if dnsEnv == "" {
		dnsEnv = DNSEnv
	}
	if legacy == "" {
		legacy = LegacyDOEnv
	}
	if d.Provider == "digitalocean" && d.CaddyDNS == "" && !exists(dnsEnv) && exists(legacy) {
		return legacy
	}
	return dnsEnv
}

// TLSSnippet is the generated tls-dns.caddy, imported inside the edge Caddyfile's
// `tls { }` blocks.
func TLSSnippet(d DNS, header string) string {
	return header + fmt.Sprintf("# The DNS challenge for the certificates (%s). Imported inside tls { }.\n", d.Provider) +
		"dns " + CaddyDNSLine(d) + "\n"
}

// ReadEnv reads a KEY=value file (comments and lines without "=" skipped; quotes around a
// value dropped). The error is the file's (missing, not readable).
func ReadEnv(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range pystr.SplitLines(string(b), false) {
		if strings.Contains(line, "=") && !strings.HasPrefix(pystr.LStrip(line), "#") {
			k, v, _ := strings.Cut(line, "=")
			out[pystr.Strip(k)] = strings.Trim(strings.Trim(pystr.Strip(v), `"`), "'")
		}
	}
	return out, nil
}

// Strerror is an OS error's strerror, as Python shows it ("No such file or directory").
func Strerror(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		s := errno.Error()
		r, n := utf8.DecodeRuneInString(s)
		return string(unicode.ToUpper(r)) + s[n:]
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// RecordsClient is a records client for the machine's provider, or nil when its records
// are made by hand. Reads the credentials file (path "" = EnvFile(d, "", "")): root only.
// A file that can't be read or misses a variable is an *Exit.
func RecordsClient(d DNS, path string) (Client, error) {
	p := ProviderOf(d)
	if p == nil || p.Records == nil {
		return nil, nil
	}
	if path == "" {
		path = EnvFile(d, "", "")
	}
	env, err := ReadEnv(path)
	if err != nil {
		return nil, &Exit{fmt.Sprintf("Can't read %s (%s): the %s credentials.", path, Strerror(err), p.Label)}
	}
	var missing []string
	for _, k := range p.Env {
		if env[k] == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, &Exit{fmt.Sprintf("%s doesn't set %s (%s).", path, strings.Join(missing, ", "), p.Label)}
	}
	return p.Records(env), nil
}

// Unchecked is the message for a provider without a records client.
const Unchecked = "can't be checked before the certificate is requested"

// Check tries a provider's credentials (saved or not) against domain's zone. OK nil: the
// provider has no records client, so nothing here can try them. The message never
// contains a credential.
func Check(name string, env map[string]string, domain string) CheckResult {
	p := ByName(name)
	if p == nil || p.Records == nil {
		return CheckResult{OK: nil, Message: Unchecked}
	}
	var missing []string
	for _, k := range p.Env {
		if env[k] == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return result(false, strings.Join(missing, ", ")+" not set")
	}
	out := p.Records(env).Check(domain)
	msg := out.Message
	for _, v := range env {
		if pystr.Len(v) >= 4 {
			msg = strings.ReplaceAll(msg, v, "[hidden]")
		}
	}
	return CheckResult{OK: out.OK, Message: msg}
}

// ManualRecord is one record to create by hand. Priority nil: none (anything but MX).
type ManualRecord struct {
	FQDN, Type, Value string
	TTL               int
	Priority          *int
}

// ManualLines are records as lines to copy into the provider's control panel.
func ManualLines(records []ManualRecord) []string {
	out := []string{}
	for _, r := range records {
		extra := ""
		if r.Priority != nil {
			extra = fmt.Sprintf("  priority %d", *r.Priority)
		}
		out = append(out, fmt.Sprintf("  %s  %s  %s  TTL %d%s", r.FQDN, r.Type, r.Value, r.TTL, extra))
	}
	return out
}

// ---------------------------------------------------------------- names and zones
// (the Python's dns.zone_for and dns.relative; here, because the records clients' checks
// use them and internal/dns imports this package)

// ZoneFor is the longest zone (a domain at the DNS provider) that name is in; ok false
// when none holds it.
func ZoneFor(name string, zones []string) (string, bool) {
	bare := strings.TrimPrefix(name, "*.")
	best, found := "", false
	for _, z := range zones {
		if (bare == z || strings.HasSuffix(bare, "."+z)) && (!found || pystr.Len(z) > pystr.Len(best)) {
			best, found = z, true
		}
	}
	return best, found
}

// Relative is a record name relative to the zone ("@" for the zone itself), as records
// clients use them. name is in zone (ZoneFor).
func Relative(name, zone string) string {
	if name == zone {
		return "@"
	}
	if len(name) <= len(zone) {
		return ""
	}
	return name[:len(name)-len(zone)-1]
}
