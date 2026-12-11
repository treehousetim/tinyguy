package mail

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dns"
	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// ---------------------------------------------------------------- Resend API

// HTTPDo makes one HTTP call to Resend (tests: a fake); the same contract as
// dnsprovider.HTTPDo.
var HTTPDo = func(method, url string, header map[string]string, body []byte, timeout time.Duration) (int, []byte, error) {
	return dnsprovider.HTTPDo(method, url, header, body, timeout)
}

// Resend is Resend's API with one key.
type Resend struct{ Key string }

// Call is one call; body nil sends none. An HTTP error status is an *Error.
func (r *Resend) Call(method, path string, body any) (map[string]any, error) {
	var data []byte
	if body != nil {
		var err error
		if data, err = pyjson.Dumps(body, pyjson.Default); err != nil {
			return nil, err
		}
	}
	header := map[string]string{"Authorization": "Bearer " + r.Key, "Content-Type": "application/json", "User-Agent": UA}
	status, raw, err := HTTPDo(method, API+path, header, data, 30*time.Second)
	if err != nil {
		return nil, fmt.Errorf("<urlopen error %s>", err)
	}
	if status < 200 || status > 299 {
		detail := pystr.Head(strings.ToValidUTF8(string(raw), "�"), 300)
		return nil, mailErr("Resend %s %s: HTTP %d %s", method, path, status, detail)
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("Resend %s %s: the answer isn't JSON", method, path)
	}
	m, _ := v.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

// Domain finds the domain in Resend, or adds it. Returns it with its records.
func (r *Resend) Domain(name string) (map[string]any, error) {
	list, err := r.Call("GET", "/domains", nil)
	if err != nil {
		return nil, err
	}
	data, _ := list["data"].([]any)
	for _, x := range data {
		d, _ := x.(map[string]any)
		if d != nil && d["name"] == name {
			return r.Call("GET", "/domains/"+pystr.Str(d["id"]), nil)
		}
	}
	return r.Call("POST", "/domains", pyjson.NewOrdered("name", name))
}

// ---------------------------------------------------------------- the sending records

// RecordFQDN: Resend gives record names relative to the domain it sends for ("send",
// "resend._domainkey"); some come back fully qualified. Either way: a full name.
func RecordFQDN(name, domain string) string {
	absolute := strings.HasSuffix(name, ".") // "x.example.com." is already a full name
	name = strings.ToLower(strings.TrimRight(name, "."))
	domain = strings.ToLower(domain)
	switch {
	case absolute:
		return name
	case name == "" || name == "@" || name == domain:
		return domain
	case strings.HasSuffix(name, "."+domain):
		return name
	}
	return name + "." + domain
}

// Wanted is one record Resend asks for. Priority 0: none given (MX records then use 10).
type Wanted struct {
	Type, FQDN, Value string
	Priority          int
}

// prio is the record's MX priority, or nil for any other type.
func (w Wanted) prio() *int {
	if w.Type != "MX" {
		return nil
	}
	p := w.Priority
	if p == 0 {
		p = 10
	}
	return &p
}

func toInt(v any) int {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
		if f, err := x.Float64(); err == nil {
			return int(f)
		}
	case string: // int("20") in the Python
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
	case float64:
		return int(x)
	case int:
		return x
	}
	return 0
}

// DNSWanted are Resend's sending records (DKIM, SPF: TXT + MX) as full names. Tracking
// and receiving records are skipped: tinyguy only sends.
func DNSWanted(records []any, domain string) ([]Wanted, error) {
	out := []Wanted{}
	for _, x := range records {
		r, _ := x.(map[string]any)
		kind, _ := r["record"].(string)
		rtype, _ := r["type"].(string)
		if (kind != "DKIM" && kind != "SPF") || (rtype != "TXT" && rtype != "MX" && rtype != "CNAME") {
			continue
		}
		name := ""
		if v, ok := r["name"]; ok {
			name = pystr.Str(v)
		}
		fqdn := RecordFQDN(name, domain)
		if fqdn != domain && !strings.HasSuffix(fqdn, "."+domain) {
			return nil, mailErr("Resend asked for a record outside %s: %s", domain, fqdn)
		}
		value := ""
		if v, ok := r["value"]; ok {
			value = pystr.Str(v)
		}
		value = pystr.Strip(value)
		if rtype == "TXT" {
			value = strings.Trim(value, `"`)
		}
		out = append(out, Wanted{Type: rtype, FQDN: fqdn, Value: value, Priority: toInt(r["priority"])})
	}
	return out, nil
}

func norm(rtype, data string) string {
	data = pystr.Strip(data)
	if rtype == "TXT" {
		return strings.Trim(data, `"`)
	}
	return strings.ToLower(strings.TrimRight(data, "."))
}

// PlanStep is one wanted record's action: ok, create, update, conflict; ID the existing
// record's (ok, update).
type PlanStep struct {
	Action string
	W      Wanted
	ID     string
}

// DNSPlan: TXT records are matched by their kind (DKIM key / SPF) so an unrelated TXT on
// the same name (a site verification, say) is never touched.
func DNSPlan(wanted []Wanted, zone string, existing []dnsprovider.Record) []PlanStep {
	out := []PlanStep{}
	for _, w := range wanted {
		rel := dns.Relative(w.FQDN, zone)
		var same []dnsprovider.Record
		for _, e := range existing {
			if e.Type == w.Type && e.Name == rel {
				same = append(same, e)
			}
		}
		if w.Type == "TXT" {
			spf := strings.HasPrefix(w.Value, "v=spf1")
			var kept []dnsprovider.Record
			for _, e := range same {
				if strings.HasPrefix(strings.Trim(e.Data, `"`), "v=spf1") == spf {
					kept = append(kept, e)
				}
			}
			same = kept
		}
		var match []dnsprovider.Record
		for _, e := range same {
			if norm(w.Type, e.Data) == norm(w.Type, w.Value) {
				match = append(match, e)
			}
		}
		switch {
		case len(match) > 0:
			out = append(out, PlanStep{"ok", w, match[0].ID})
		case len(same) == 0:
			out = append(out, PlanStep{"create", w, ""})
		case len(same) == 1 && w.Type != "MX":
			out = append(out, PlanStep{"update", w, same[0].ID})
		default:
			out = append(out, PlanStep{"conflict", w, ""})
		}
	}
	return out
}

// ApplyDNS puts the records in DNS through the [dns] provider's records client; with a
// provider that has none, it prints them to create by hand (and returns false). d nil:
// the machine's config's [dns]. The error is an *dnsprovider.Exit (the credentials file)
// or the config's.
func ApplyDNS(wanted []Wanted, apply bool, out func(string), d *dnsprovider.DNS) (bool, error) {
	if d == nil {
		c, err := config.Load()
		if err != nil {
			return false, err
		}
		x := dnsprovider.DNS(c.DNS)
		d = &x
	}
	client, err := dnsprovider.RecordsClient(*d, "")
	if err != nil {
		return false, err
	}
	if client == nil {
		out(fmt.Sprintf("  Records at %s are created by hand. Create these:", dnsprovider.Label(*d)))
		var recs []dnsprovider.ManualRecord
		for _, w := range wanted {
			recs = append(recs, dnsprovider.ManualRecord{FQDN: w.FQDN, Type: w.Type, Value: w.Value, TTL: dns.TTL, Priority: w.prio()})
		}
		for _, line := range dnsprovider.ManualLines(recs) {
			out(line)
		}
		return false, nil
	}
	ok, err := applyWith(client, wanted, apply, out)
	if e, isAPI := err.(*dnsprovider.APIError); isAPI {
		out("✗ " + e.Error())
		return false, nil
	}
	return ok, err
}

func applyWith(client dnsprovider.Client, wanted []Wanted, apply bool, out func(string)) (bool, error) {
	zones, err := client.Zones()
	if err != nil {
		return false, err
	}
	zoneOf := func(w Wanted) string {
		z, _ := dns.ZoneFor(w.FQDN, zones)
		return z
	}
	set := map[string]bool{}
	for _, w := range wanted {
		set[zoneOf(w)] = true
	}
	var names []string
	for z := range set {
		names = append(names, z)
	}
	sortStrings(names)
	ok := true
	for _, zone := range names {
		var mine []Wanted
		for _, w := range wanted {
			if zoneOf(w) == zone {
				mine = append(mine, w)
			}
		}
		if zone == "" {
			for _, w := range mine {
				out(fmt.Sprintf("✗ %s: no %s zone holds it", w.FQDN, client.Label()))
			}
			ok = false
			continue
		}
		existing, err := client.Records(zone)
		if err != nil {
			return false, err
		}
		for _, s := range DNSPlan(mine, zone, existing) {
			w := s.W
			more := ""
			if pystr.Len(w.Value) > 60 {
				more = "…"
			}
			label := fmt.Sprintf("%-5s %s -> %s%s", w.Type, w.FQDN, pystr.Head(w.Value, 60), more)
			switch {
			case s.Action == "ok":
				out("✓ " + label)
			case s.Action == "conflict":
				out(fmt.Sprintf("• %s: a different %s record is there; fix by hand in %s", label, w.Type, client.Label()))
				ok = false
			case !apply:
				out(fmt.Sprintf("• would %s: %s", s.Action, label))
			default:
				name := dns.Relative(w.FQDN, zone)
				if s.Action == "create" {
					err = client.Create(zone, w.Type, name, w.Value, dns.TTL, w.prio())
				} else {
					err = client.Update(zone, s.ID, w.Type, name, w.Value, dns.TTL, w.prio())
				}
				if err != nil {
					return false, err
				}
				out(fmt.Sprintf("✓ %sd: %s", s.Action, label))
			}
		}
	}
	return ok, nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// fqdnOf is socket.getfqdn(host): the first of the host's names (from its addresses) that
// has a dot, else host.
func fqdnOf(host string) string {
	if strings.Contains(host, ".") {
		return host
	}
	addrs, err := net.LookupHost(host)
	if err != nil {
		return host
	}
	for _, a := range addrs {
		names, _ := net.LookupAddr(a)
		for _, n := range names {
			if n = strings.TrimSuffix(n, "."); strings.Contains(n, ".") {
				return n
			}
		}
	}
	return host
}
