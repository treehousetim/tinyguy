package dnsprovider

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// ---------------------------------------------------------------- records clients
//
// A records client works with records named relative to their zone ("@" for the zone
// itself, "*.dev" for *.dev.<zone>), whatever the provider's API uses:
//   Zones()                                  -> zone names, e.g. ["example.com"]
//   Records(zone)                            -> [{ID, Type, Name, Data}]
//   Create(zone, type, name, data, ttl, priority)
//   Update(zone, recordID, type, name, data, ttl, priority)
// Data for CNAME and MX is a host name without the trailing dot. Every error a client
// returns is an *APIError.

// Record is one record as a records client reports it. ID is the provider's id as text
// (DigitalOcean's numbers too).
type Record struct {
	ID   string
	Type string
	Name string
	Data string
}

// Client is a records client.
type Client interface {
	Label() string
	Zones() ([]string, error)
	Records(zone string) ([]Record, error)
	// Create and Update: priority nil for anything but MX.
	Create(zone, rtype, name, data string, ttl int, priority *int) error
	Update(zone, recordID, rtype, name, data string, ttl int, priority *int) error
	// Check: are the credentials accepted, and can they see the zone that holds domain?
	Check(domain string) CheckResult
}

// CheckResult is {"ok": true | false | null, "message": ...}. OK nil: nothing here can
// try the credentials. The message is short, for people, and never contains a credential.
type CheckResult struct {
	OK      *bool  `json:"ok"`
	Message string `json:"message"`
}

func result(ok bool, msg string) CheckResult { return CheckResult{OK: &ok, Message: msg} }

// ---------------------------------------------------------------- checking credentials
//
// Each records client has Check(domain): are the credentials accepted, and can they see
// the zone that holds <domain>? The message is short, for people, and never contains a
// credential.

type checks struct {
	label    string
	works    string // what an accepted credential is called in messages
	zoneHint string // how to give the credential access to a zone it can't see
}

func (c *checks) Label() string { return c.label }

func (c *checks) info() *checks { return c }

func (c *checks) refused(e *APIError) CheckResult {
	switch e.Status {
	case 401, 403:
		return result(false, fmt.Sprintf("%s refused the credentials (%s)", c.label, e.Detail))
	case 0:
		return result(false, fmt.Sprintf("couldn't reach %s: %s", c.label, e.Detail))
	}
	return result(false, fmt.Sprintf("%s refused the call: %s", c.label, e.Detail))
}

func (c *checks) recordsRefused(zone string, e *APIError) string {
	return fmt.Sprintf("%s and zone %s is there, but its records can't be read: %s", c.works, zone, c.refused(e).Message)
}

// checkable is what the shared check needs of a client (each client's own recordsRefused,
// when it has one, takes the place of the shared one).
type checkable interface {
	Zones() ([]string, error)
	Records(zone string) ([]Record, error)
	info() *checks
	recordsRefused(zone string, e *APIError) string
}

func asAPI(err error) *APIError {
	var e *APIError
	if errors.As(err, &e) {
		return e
	}
	return apiError(err.Error(), NoStatus, "")
}

func baseCheck(c checkable, domain string) CheckResult {
	ci := c.info()
	zones, err := c.Zones()
	if err != nil {
		return ci.refused(asAPI(err))
	}
	zone, ok := ZoneFor(domain, zones)
	if !ok {
		return result(false, fmt.Sprintf("%s, but it can't see %s: %s", ci.works, domain, ci.zoneHint))
	}
	if _, err := c.Records(zone); err != nil {
		return result(false, c.recordsRefused(zone, asAPI(err)))
	}
	return result(true, fmt.Sprintf("%s; zone %s found", ci.works, zone))
}

// ---------------------------------------------------------------- record sets
//
// Hetzner and Gandi keep records as record sets: one name and type, a list of values in
// zone-file form (TXT quoted, MX "10 host.", CNAME "host."). A records client lists one
// record per value; its id names the set and the value, so an update replaces that value
// and leaves the set's other values (a site verification beside SPF, say) alone.

var (
	txtPartRE = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
	txtEscRE  = regexp.MustCompile(`\\(.)`)
)

// txtText is a TXT value's text: its quoted strings joined ("a" "b" -> ab), or the value
// itself.
func txtText(value string) string {
	if !strings.HasPrefix(value, `"`) {
		return value
	}
	var b strings.Builder
	for _, m := range txtPartRE.FindAllStringSubmatch(value, -1) {
		b.WriteString(txtEscRE.ReplaceAllString(m[1], "$1"))
	}
	return b.String()
}

// txtValue is text as a TXT value: quoted strings of at most 255 characters each.
func txtValue(text string) string {
	if strings.HasPrefix(text, `"`) && strings.HasSuffix(text, `"`) && pystr.Len(text) > 1 {
		return text
	}
	r := []rune(text)
	var chunks []string
	for i := 0; i < len(r); i += 255 {
		chunks = append(chunks, string(r[i:min(i+255, len(r))]))
	}
	if len(chunks) == 0 {
		chunks = []string{""}
	}
	for i, c := range chunks {
		chunks[i] = `"` + strings.ReplaceAll(strings.ReplaceAll(c, `\`, `\\`), `"`, `\"`) + `"`
	}
	return strings.Join(chunks, " ")
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// RRData is a zone-file value as records clients report it (see the interface above).
func RRData(rtype, value string) string {
	switch rtype {
	case "TXT":
		return txtText(value)
	case "MX":
		// value.split(None, 1)
		rest := pystr.LStrip(value)
		first, after := rest, ""
		if i := strings.IndexFunc(rest, pystr.IsSpace); i >= 0 {
			first, after = rest[:i], pystr.LStrip(rest[i:])
		}
		if after != "" && isDigits(first) {
			return strings.TrimRight(after, ".")
		}
		return strings.TrimRight(value, ".")
	case "CNAME", "NS":
		return strings.TrimRight(value, ".")
	}
	return value
}

// RRValue is record data in zone-file form, for a record set.
func RRValue(rtype, data string, priority *int) string {
	switch rtype {
	case "TXT":
		return txtValue(data)
	case "MX":
		p := 10
		if priority != nil {
			p = *priority
		}
		return fmt.Sprintf("%d %s.", p, strings.TrimRight(data, "."))
	case "CNAME", "NS":
		return strings.TrimRight(data, ".") + "."
	}
	return data
}

type rrset struct {
	name, rtype string
	values      []string
}

// setAPI is what a record-set provider implements: its sets, one set (exists false: none
// by that name and type), and writing one.
type setAPI interface {
	rrsets(zone string) ([]rrset, error)
	getSet(zone, name, rtype string) (values []string, exists bool, err error)
	putSet(zone, name, rtype string, values []string, ttl int, exists bool) error
}

func setRecords(s setAPI, zone string) ([]Record, error) {
	sets, err := s.rrsets(zone)
	if err != nil {
		return nil, err
	}
	out := []Record{}
	for _, r := range sets {
		for _, v := range r.values {
			id := pyjson.String([]string{r.name, r.rtype, v})
			out = append(out, Record{ID: id, Type: r.rtype, Name: r.name, Data: RRData(r.rtype, v)})
		}
	}
	return out, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func setCreate(s setAPI, zone, rtype, name, data string, ttl int, priority *int) error {
	val := RRValue(rtype, data, priority)
	have, exists, err := s.getSet(zone, name, rtype)
	if err != nil {
		return err
	}
	if !exists {
		return s.putSet(zone, name, rtype, []string{val}, ttl, false)
	}
	if !contains(have, val) {
		return s.putSet(zone, name, rtype, append(append([]string{}, have...), val), ttl, true)
	}
	return nil
}

func setUpdate(s setAPI, zone, recordID, rtype, name, data string, ttl int, priority *int) error {
	var id []any
	if err := json.Unmarshal([]byte(recordID), &id); err != nil || len(id) < 3 {
		return apiError(fmt.Sprintf("not a record id: %s", recordID), NoStatus, "")
	}
	old, _ := id[2].(string)
	val := RRValue(rtype, data, priority)
	have, exists, err := s.getSet(zone, name, rtype)
	if err != nil {
		return err
	}
	values := []string{}
	for _, v := range have {
		if v == old {
			v = val
		}
		values = append(values, v)
	}
	if !contains(values, val) {
		values = append(values, val)
	}
	seen := map[string]bool{}
	uniq := []string{}
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			uniq = append(uniq, v)
		}
	}
	return s.putSet(zone, name, rtype, uniq, ttl, exists)
}

// ---------------------------------------------------------------- DigitalOcean

// DigitalOcean is DigitalOcean's API v2 (token with the domain scope).
type DigitalOcean struct {
	checks
	Token string
}

const doAPI = "https://api.digitalocean.com/v2"

// NewDigitalOcean is a DigitalOcean client with DO_AUTH_TOKEN.
func NewDigitalOcean(env map[string]string) Client {
	return &DigitalOcean{checks{"DigitalOcean", "Token works",
		"add the domain in DigitalOcean (Networking → Domains), in the team the token belongs to"}, env["DO_AUTH_TOKEN"]}
}

func (d *DigitalOcean) call(method, path string, body any) (any, error) {
	return request(doAPI+path, method, d.Token, false, body, d.label)
}

func (d *DigitalOcean) Zones() ([]string, error) {
	r, err := d.call("GET", "/domains?per_page=200", nil)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, x := range arr(obj(r)["domains"]) {
		out = append(out, str(obj(x)["name"]))
	}
	return out, nil
}

func (d *DigitalOcean) Records(zone string) ([]Record, error) {
	r, err := d.call("GET", "/domains/"+zone+"/records?per_page=200", nil)
	if err != nil {
		return nil, err
	}
	out := []Record{}
	for _, x := range arr(obj(r)["domain_records"]) {
		m := obj(x)
		out = append(out, Record{str(m["id"]), str(m["type"]), str(m["name"]), str(m["data"])})
	}
	return out, nil
}

func (d *DigitalOcean) body(rtype, name, data string, ttl int, priority *int) *pyjson.Ordered {
	// DigitalOcean takes CNAME and MX targets as absolute names (trailing dot).
	if (rtype == "MX" || rtype == "CNAME") && !strings.HasSuffix(data, ".") {
		data += "."
	}
	b := pyjson.NewOrdered("type", rtype, "name", name, "ttl", ttl, "data", data)
	if priority != nil {
		b.Set("priority", *priority)
	}
	return b
}

func (d *DigitalOcean) Create(zone, rtype, name, data string, ttl int, priority *int) error {
	_, err := d.call("POST", "/domains/"+zone+"/records", d.body(rtype, name, data, ttl, priority))
	return err
}

func (d *DigitalOcean) Update(zone, recordID, rtype, name, data string, ttl int, priority *int) error {
	_, err := d.call("PUT", "/domains/"+zone+"/records/"+recordID, d.body(rtype, name, data, ttl, priority))
	return err
}

func (d *DigitalOcean) Check(domain string) CheckResult { return baseCheck(d, domain) }

// ---------------------------------------------------------------- Cloudflare

// Cloudflare is Cloudflare's API v4 (API token with Zone:Read and DNS:Edit).
type Cloudflare struct {
	checks
	Token string
	ids   map[string]string
}

const cfAPI = "https://api.cloudflare.com/client/v4"

// NewCloudflare is a Cloudflare client with CF_API_TOKEN.
func NewCloudflare(env map[string]string) Client {
	return &Cloudflare{checks{"Cloudflare", "Token works", "give it Zone:Read and DNS:Edit on that zone"},
		env["CF_API_TOKEN"], map[string]string{}}
}

func (c *Cloudflare) call(method, path string, body any) (map[string]any, error) {
	r, err := request(cfAPI+path, method, c.Token, false, body, c.label)
	if err != nil {
		return nil, err
	}
	out := obj(r)
	if !pystr.Truthy(out["success"]) {
		var why []string
		for _, x := range arr(out["errors"]) {
			if m, ok := x.(map[string]any); ok {
				if msg, has := m["message"]; has {
					why = append(why, pystr.Str(msg))
				} else {
					why = append(why, pystr.ReprAny(m))
				}
			} else {
				why = append(why, pystr.Str(x))
			}
		}
		w := strings.Join(why, "; ")
		if w == "" {
			w = "no success"
		}
		return nil, apiError(fmt.Sprintf("%s %s %s: %s", c.label, method, path, pystr.ReprAny(out["errors"])), NoStatus,
			pystr.Head(w, 200))
	}
	return out, nil
}

func (c *Cloudflare) pages(path string) ([]map[string]any, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	out := []map[string]any{}
	for page := 1; ; page++ {
		r, err := c.call("GET", fmt.Sprintf("%s%sper_page=100&page=%d", path, sep, page), nil)
		if err != nil {
			return nil, err
		}
		for _, x := range arr(r["result"]) {
			out = append(out, obj(x))
		}
		total := obj(r["result_info"])["total_pages"]
		n := 1
		if pystr.Truthy(total) {
			n = toInt(total, 1)
		}
		if page >= n {
			return out, nil
		}
	}
}

func (c *Cloudflare) Zones() ([]string, error) {
	zs, err := c.pages("/zones")
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, z := range zs {
		c.ids[str(z["name"])] = str(z["id"])
		out = append(out, str(z["name"]))
	}
	return out, nil
}

func (c *Cloudflare) zoneID(zone string) (string, error) {
	if id, ok := c.ids[zone]; ok {
		return id, nil
	}
	r, err := c.call("GET", "/zones?name="+quote(zone, "/"), nil)
	if err != nil {
		return "", err
	}
	found := arr(r["result"])
	if len(found) == 0 {
		return "", apiError(fmt.Sprintf("%s: no zone %s", c.label, zone), NoStatus, "")
	}
	c.ids[zone] = str(obj(found[0])["id"])
	return c.ids[zone], nil
}

func fqdnOf(name, zone string) string {
	if name == "@" {
		return zone
	}
	return name + "." + zone
}

func (c *Cloudflare) Records(zone string) ([]Record, error) {
	id, err := c.zoneID(zone)
	if err != nil {
		return nil, err
	}
	rs, err := c.pages("/zones/" + id + "/dns_records")
	if err != nil {
		return nil, err
	}
	out := []Record{}
	for _, r := range rs {
		out = append(out, Record{str(r["id"]), str(r["type"]), relativeName(str(r["name"]), zone), str(r["content"])})
	}
	return out, nil
}

func (c *Cloudflare) body(zone, rtype, name, data string, ttl int, priority *int) *pyjson.Ordered {
	b := pyjson.NewOrdered("type", rtype, "name", fqdnOf(name, zone), "content", strings.TrimRight(data, "."), "ttl", ttl)
	if rtype == "A" || rtype == "AAAA" || rtype == "CNAME" {
		// The names point at tailnet addresses, which Cloudflare's proxy can't reach.
		b.Set("proxied", false)
	}
	if priority != nil {
		b.Set("priority", *priority)
	}
	return b
}

func (c *Cloudflare) Create(zone, rtype, name, data string, ttl int, priority *int) error {
	id, err := c.zoneID(zone)
	if err == nil {
		_, err = c.call("POST", "/zones/"+id+"/dns_records", c.body(zone, rtype, name, data, ttl, priority))
	}
	return err
}

func (c *Cloudflare) Update(zone, recordID, rtype, name, data string, ttl int, priority *int) error {
	id, err := c.zoneID(zone)
	if err == nil {
		_, err = c.call("PUT", "/zones/"+id+"/dns_records/"+recordID, c.body(zone, rtype, name, data, ttl, priority))
	}
	return err
}

func (c *Cloudflare) Check(domain string) CheckResult {
	// A user token answers /user/tokens/verify; an account token doesn't (it has its own
	// verify call under the account), so a failed verify falls through to the zone list.
	r, err := c.call("GET", "/user/tokens/verify", nil)
	if err != nil {
		out := baseCheck(c, domain)
		if (out.OK != nil && *out.OK) || !strings.Contains(out.Message, "refused") {
			return out
		}
		return c.refused(asAPI(err))
	}
	status := "active"
	if v, ok := obj(r["result"])["status"]; ok {
		status = pystr.Str(v) // a null status reads "None", as the Python's f-string shows it
	}
	if status != "active" {
		return result(false, "Cloudflare says the token is "+status)
	}
	return baseCheck(c, domain)
}

// ---------------------------------------------------------------- Hetzner

// Hetzner is Hetzner's Cloud API (DNS zones in the Hetzner Console), with the same API
// token the Caddy module (caddy-dns/hetzner/v2, libdns/hetzner/v2) uses.
type Hetzner struct {
	checks
	Token string
}

const hetznerAPI = "https://api.hetzner.cloud/v1"

// NewHetzner is a Hetzner client with HETZNER_API_TOKEN.
func NewHetzner(env map[string]string) Client {
	return &Hetzner{checks{"Hetzner", "Token works", "the zone must be in the Hetzner Console project the token was made in"},
		env["HETZNER_API_TOKEN"]}
}

func (h *Hetzner) call(method, path string, body any) (map[string]any, error) {
	r, err := request(hetznerAPI+path, method, h.Token, false, body, h.label)
	return obj(r), err
}

func (h *Hetzner) pages(path, key string) ([]map[string]any, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	out := []map[string]any{}
	page := 1
	for {
		r, err := h.call("GET", fmt.Sprintf("%s%sper_page=50&page=%d", path, sep, page), nil)
		if err != nil {
			return nil, err
		}
		for _, x := range arr(r[key]) {
			out = append(out, obj(x))
		}
		next := obj(obj(r["meta"])["pagination"])["next_page"]
		if !pystr.Truthy(next) {
			return out, nil
		}
		page = toInt(next, page+1)
	}
}

func q(s string) string { return quote(s, "@*") }

func (h *Hetzner) Zones() ([]string, error) {
	zs, err := h.pages("/zones", "zones")
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, z := range zs {
		out = append(out, str(z["name"]))
	}
	return out, nil
}

func values(records any, key string) []string {
	out := []string{}
	for _, x := range arr(records) {
		out = append(out, str(obj(x)[key]))
	}
	return out
}

func (h *Hetzner) rrsets(zone string) ([]rrset, error) {
	rs, err := h.pages("/zones/"+q(zone)+"/rrsets", "rrsets")
	if err != nil {
		return nil, err
	}
	out := []rrset{}
	for _, r := range rs {
		out = append(out, rrset{str(r["name"]), str(r["type"]), values(r["records"], "value")})
	}
	return out, nil
}

func (h *Hetzner) getSet(zone, name, rtype string) ([]string, bool, error) {
	r, err := h.call("GET", "/zones/"+q(zone)+"/rrsets/"+q(name)+"/"+rtype, nil)
	if err != nil {
		if e := asAPI(err); e.Status == 404 {
			return nil, false, nil
		}
		return nil, false, err
	}
	return values(obj(r["rrset"])["records"], "value"), true, nil
}

func (h *Hetzner) putSet(zone, name, rtype string, vals []string, ttl int, exists bool) error {
	records := []any{}
	for _, v := range vals {
		records = append(records, pyjson.NewOrdered("value", v))
	}
	var err error
	if exists {
		_, err = h.call("POST", "/zones/"+q(zone)+"/rrsets/"+q(name)+"/"+rtype+"/actions/set_records",
			pyjson.NewOrdered("records", records))
	} else {
		_, err = h.call("POST", "/zones/"+q(zone)+"/rrsets",
			pyjson.NewOrdered("name", name, "type", rtype, "ttl", max(ttl, 60), "records", records))
	}
	return err
}

func (h *Hetzner) Records(zone string) ([]Record, error) { return setRecords(h, zone) }

func (h *Hetzner) Create(zone, rtype, name, data string, ttl int, priority *int) error {
	return setCreate(h, zone, rtype, name, data, ttl, priority)
}

func (h *Hetzner) Update(zone, recordID, rtype, name, data string, ttl int, priority *int) error {
	return setUpdate(h, zone, recordID, rtype, name, data, ttl, priority)
}

func (h *Hetzner) Check(domain string) CheckResult { return baseCheck(h, domain) }

// ---------------------------------------------------------------- Porkbun

// Porkbun is Porkbun's API v3: POST with the API key and secret key in the JSON body.
// Porkbun has no list of DNS zones: the zones are the account's domains (/domain/listAll).
type Porkbun struct {
	checks
	APIKey, SecretKey string
}

const (
	porkbunAPI = "https://api.porkbun.com/api/json/v3"
	porkbunTTL = 600 // Porkbun's usual minimum
)

// NewPorkbun is a Porkbun client with PORKBUN_API_KEY and PORKBUN_API_SECRET_KEY.
func NewPorkbun(env map[string]string) Client {
	return &Porkbun{checks{"Porkbun", "API keys work", "the domain must be in this Porkbun account"},
		env["PORKBUN_API_KEY"], env["PORKBUN_API_SECRET_KEY"]}
}

// call posts body (pairs of key, value) after the keys.
func (p *Porkbun) call(path string, kv ...any) (map[string]any, error) {
	body := pyjson.NewOrdered(append([]any{"apikey", p.APIKey, "secretapikey", p.SecretKey}, kv...)...)
	r, err := request(porkbunAPI+path, "POST", "", true, body, p.label)
	if err != nil {
		return nil, err
	}
	out := obj(r)
	if str(out["status"]) != "SUCCESS" || out["status"] == nil {
		why := out["message"]
		if !pystr.Truthy(why) {
			why = out["status"]
		}
		w := pystr.Head(pystr.Str(why), 200)
		return nil, apiError(fmt.Sprintf("%s %s: %s", p.label, path, w), NoStatus, w)
	}
	return out, nil
}

func (p *Porkbun) Zones() ([]string, error) {
	out := []string{}
	start := 0
	for {
		r, err := p.call("/domain/listAll", "start", fmt.Sprint(start))
		if err != nil {
			return nil, err
		}
		got := arr(r["domains"])
		for _, d := range got {
			out = append(out, str(obj(d)["domain"]))
		}
		if len(got) < 1000 { // Porkbun answers at most 1000 per call
			return out, nil
		}
		start += len(got)
	}
}

func (p *Porkbun) Records(zone string) ([]Record, error) {
	r, err := p.call("/dns/retrieve/" + quote(zone, "/"))
	if err != nil {
		return nil, err
	}
	out := []Record{}
	for _, x := range arr(r["records"]) {
		m := obj(x)
		out = append(out, Record{str(m["id"]), str(m["type"]), relativeName(str(m["name"]), zone), str(m["content"])})
	}
	return out, nil
}

func (p *Porkbun) body(rtype, name, data string, ttl int, priority *int) []any {
	if name == "@" {
		name = ""
	}
	if rtype == "CNAME" || rtype == "MX" {
		data = strings.TrimRight(data, ".")
	}
	kv := []any{"name", name, "type", rtype, "content", data, "ttl", max(ttl, porkbunTTL)}
	if priority != nil {
		kv = append(kv, "prio", *priority)
	}
	return kv
}

func (p *Porkbun) Create(zone, rtype, name, data string, ttl int, priority *int) error {
	_, err := p.call("/dns/create/"+quote(zone, "/"), p.body(rtype, name, data, ttl, priority)...)
	return err
}

func (p *Porkbun) Update(zone, recordID, rtype, name, data string, ttl int, priority *int) error {
	_, err := p.call("/dns/edit/"+quote(zone, "/")+"/"+quote(recordID, "/"), p.body(rtype, name, data, ttl, priority)...)
	return err
}

func (p *Porkbun) recordsRefused(zone string, e *APIError) string {
	return fmt.Sprintf("%s and %s is in the account, but its records can't be read (%s): "+
		"turn on API access for the domain (Domain Management → the domain → Details)", p.works, zone, e.Detail)
}

func (p *Porkbun) Check(domain string) CheckResult { return baseCheck(p, domain) }

// ---------------------------------------------------------------- Gandi

// Gandi is Gandi's LiveDNS API v5, with a personal access token (Bearer).
type Gandi struct {
	checks
	Token string
}

const gandiAPI = "https://api.gandi.net/v5/livedns"

// NewGandi is a Gandi client with GANDI_BEARER_TOKEN.
func NewGandi(env map[string]string) Client {
	return &Gandi{checks{"Gandi", "Token works",
		"give the token the domain's technical configuration (or all domains) in the organization"}, env["GANDI_BEARER_TOKEN"]}
}

func (g *Gandi) call(method, path string, body any) (any, error) {
	return request(gandiAPI+path, method, g.Token, false, body, g.label)
}

func (g *Gandi) Zones() ([]string, error) {
	out := []string{}
	for page := 1; ; page++ {
		r, err := g.call("GET", fmt.Sprintf("/domains?per_page=100&page=%d", page), nil)
		if err != nil {
			return nil, err
		}
		got := arr(r)
		for _, d := range got {
			out = append(out, str(obj(d)["fqdn"]))
		}
		if len(got) < 100 {
			return out, nil
		}
	}
}

func strs(v any) []string {
	out := []string{}
	for _, x := range arr(v) {
		out = append(out, str(x))
	}
	return out
}

func (g *Gandi) rrsets(zone string) ([]rrset, error) {
	r, err := g.call("GET", "/domains/"+q(zone)+"/records", nil)
	if err != nil {
		return nil, err
	}
	out := []rrset{}
	for _, x := range arr(r) {
		m := obj(x)
		out = append(out, rrset{str(m["rrset_name"]), str(m["rrset_type"]), strs(m["rrset_values"])})
	}
	return out, nil
}

func (g *Gandi) getSet(zone, name, rtype string) ([]string, bool, error) {
	r, err := g.call("GET", "/domains/"+q(zone)+"/records/"+q(name)+"/"+rtype, nil)
	if err != nil {
		if e := asAPI(err); e.Status == 404 {
			return nil, false, nil
		}
		return nil, false, err
	}
	return strs(obj(r)["rrset_values"]), true, nil
}

func (g *Gandi) putSet(zone, name, rtype string, vals []string, ttl int, exists bool) error {
	// PUT creates the set or replaces its values.
	_, err := g.call("PUT", "/domains/"+q(zone)+"/records/"+q(name)+"/"+rtype,
		pyjson.NewOrdered("rrset_values", vals, "rrset_ttl", max(ttl, 300)))
	return err
}

func (g *Gandi) Records(zone string) ([]Record, error) { return setRecords(g, zone) }

func (g *Gandi) Create(zone, rtype, name, data string, ttl int, priority *int) error {
	return setCreate(g, zone, rtype, name, data, ttl, priority)
}

func (g *Gandi) Update(zone, recordID, rtype, name, data string, ttl int, priority *int) error {
	return setUpdate(g, zone, recordID, rtype, name, data, ttl, priority)
}

func (g *Gandi) Check(domain string) CheckResult { return baseCheck(g, domain) }
