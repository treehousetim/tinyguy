package dnsprovider

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// ---------------------------------------------------------------- the HTTP fake
// (the Python tests' urlopen replacement: each call takes the next answer, a JSON value
// or an error)

type sent struct {
	method, url string
	body        any // decoded; nil: no body
	auth        string
}

type httpErr struct {
	code int
	body string
}

type netErr string

func (e netErr) Error() string { return string(e) }

type api struct {
	sent    []sent
	answers []any
}

func fakeAPI(t *testing.T) *api {
	a := &api{}
	old := HTTPDo
	HTTPDo = func(method, url string, header map[string]string, body []byte, timeout time.Duration) (int, []byte, error) {
		var b any
		if body != nil {
			b = js(t, string(body))
		}
		a.sent = append(a.sent, sent{method, url, b, header["Authorization"]})
		if len(a.answers) == 0 {
			t.Fatalf("no answer left for %s %s", method, url)
		}
		ans := a.answers[0]
		a.answers = a.answers[1:]
		switch x := ans.(type) {
		case httpErr:
			return x.code, []byte(x.body), nil
		case error:
			return 0, nil, x
		}
		return 200, pyjson.MustDumps(ans, pyjson.Default), nil
	}
	t.Cleanup(func() { HTTPDo = old })
	return a
}

func httpError(code int, body ...string) httpErr {
	if len(body) == 0 {
		return httpErr{code, `{"message": "no"}`}
	}
	return httpErr{code, body[0]}
}

// js decodes JSON (numbers as json.Number), for comparing bodies.
func js(t *testing.T, s string) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader([]byte(s)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("bad JSON %q: %v", s, err)
	}
	return v
}

func sameJSON(t *testing.T, got any, want string) {
	t.Helper()
	if !reflect.DeepEqual(got, js(t, want)) {
		g, _ := json.Marshal(got)
		t.Errorf("body\n got %s\nwant %s", g, want)
	}
}

// m is a JSON object answer.
type m = map[string]any
type l = []any

func methodsURLs(a *api) [][2]string {
	out := [][2]string{}
	for _, s := range a.sent {
		out = append(out, [2]string{s.method, s.url})
	}
	return out
}

func eq(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("\n got %#v\nwant %#v", got, want)
	}
}

func ip(n int) *int { return &n }

func okOf(r CheckResult) any {
	if r.OK == nil {
		return nil
	}
	return *r.OK
}

// ---------------------------------------------------------------- Hetzner

const hAPI = "https://api.hetzner.cloud/v1"

func TestHetznerZonesPagesAndRecords(t *testing.T) {
	a := fakeAPI(t)
	h := NewHetzner(map[string]string{"HETZNER_API_TOKEN": "htok"})
	a.answers = []any{
		m{"zones": l{m{"id": 1, "name": "example.com"}}, "meta": m{"pagination": m{"next_page": 2}}},
		m{"zones": l{m{"id": 2, "name": "example.org"}}, "meta": m{"pagination": m{"next_page": nil}}},
		m{"rrsets": l{
			m{"id": "*.dev/A", "name": "*.dev", "type": "A", "records": l{m{"value": "100.64.0.1"}}},
			m{"id": "@/TXT", "name": "@", "type": "TXT",
				"records": l{m{"value": `"v=spf1 -all"`}, m{"value": `"google-site-verification=x"`}}},
			m{"id": "send/MX", "name": "send", "type": "MX", "records": l{m{"value": "10 mx.example.net."}}},
			m{"id": "k/TXT", "name": "k", "type": "TXT", "records": l{m{"value": `"p=AB" "CD"`}}}},
			"meta": m{"pagination": m{"next_page": nil}}},
	}
	zones, err := h.Zones()
	eq(t, zones, []string{"example.com", "example.org"})
	recs, err2 := h.Records("example.com")
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	got := [][3]string{}
	for _, r := range recs {
		got = append(got, [3]string{r.Type, r.Name, r.Data})
	}
	eq(t, got, [][3]string{{"A", "*.dev", "100.64.0.1"}, {"TXT", "@", "v=spf1 -all"}, {"TXT", "@", "google-site-verification=x"},
		{"MX", "send", "mx.example.net"}, {"TXT", "k", "p=ABCD"}})
	eq(t, methodsURLs(a), [][2]string{{"GET", hAPI + "/zones?per_page=50&page=1"}, {"GET", hAPI + "/zones?per_page=50&page=2"},
		{"GET", hAPI + "/zones/example.com/rrsets?per_page=50&page=1"}})
	for _, s := range a.sent {
		if s.auth != "Bearer htok" {
			t.Error(s.auth)
		}
	}
}

func TestHetznerCreateNewSetAndAddToSet(t *testing.T) {
	a := fakeAPI(t)
	h := NewHetzner(map[string]string{"HETZNER_API_TOKEN": "htok"})
	a.answers = []any{httpError(404), m{"rrset": m{}},
		m{"rrset": m{"records": l{m{"value": `"google-site-verification=x"`}}}}, m{"action": m{}}}
	if err := h.Create("example.com", "A", "*.dev", "100.64.0.1", 300, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.Create("example.com", "TXT", "@", "v=spf1 include:x -all", 300, nil); err != nil {
		t.Fatal(err)
	}
	eq(t, methodsURLs(a)[0], [2]string{"GET", hAPI + "/zones/example.com/rrsets/*.dev/A"})
	eq(t, methodsURLs(a)[1], [2]string{"POST", hAPI + "/zones/example.com/rrsets"})
	sameJSON(t, a.sent[1].body, `{"name": "*.dev", "type": "A", "ttl": 300, "records": [{"value": "100.64.0.1"}]}`)
	eq(t, methodsURLs(a)[3], [2]string{"POST", hAPI + "/zones/example.com/rrsets/@/TXT/actions/set_records"})
	sameJSON(t, a.sent[3].body, `{"records": [{"value": "\"google-site-verification=x\""}, {"value": "\"v=spf1 include:x -all\""}]}`)
}

func TestHetznerUpdateReplacesOnlyThatValue(t *testing.T) {
	a := fakeAPI(t)
	h := NewHetzner(map[string]string{"HETZNER_API_TOKEN": "htok"})
	a.answers = []any{m{"rrsets": l{m{"name": "@", "type": "TXT", "records": l{m{"value": `"v=spf1 -all"`}, m{"value": `"other"`}}}}},
		m{"rrset": m{"records": l{m{"value": `"v=spf1 -all"`}, m{"value": `"other"`}}}}, m{"action": m{}}}
	recs, _ := h.Records("example.com")
	var spf Record
	for _, r := range recs {
		if strings.HasPrefix(r.Data, "v=spf1") {
			spf = r
			break
		}
	}
	if err := h.Update("example.com", spf.ID, "TXT", "@", "v=spf1 include:x -all", 300, nil); err != nil {
		t.Fatal(err)
	}
	sameJSON(t, a.sent[len(a.sent)-1].body, `{"records": [{"value": "\"v=spf1 include:x -all\""}, {"value": "\"other\""}]}`)
}

func TestHetznerMXAndCNAMEValues(t *testing.T) {
	a := fakeAPI(t)
	h := NewHetzner(map[string]string{"HETZNER_API_TOKEN": "htok"})
	a.answers = []any{httpError(404), m{}, httpError(404), m{}}
	h.Create("example.com", "MX", "send", "mx.example.net", 300, ip(10))
	h.Create("example.com", "CNAME", "www", "example.net", 300, nil)
	sameJSON(t, a.sent[1].body.(map[string]any)["records"], `[{"value": "10 mx.example.net."}]`)
	sameJSON(t, a.sent[3].body.(map[string]any)["records"], `[{"value": "example.net."}]`)
}

func TestHetznerCheck(t *testing.T) {
	a := fakeAPI(t)
	h := NewHetzner(map[string]string{"HETZNER_API_TOKEN": "htok"})
	a.answers = []any{m{"zones": l{m{"name": "example.com"}}}, m{"rrsets": l{}}}
	eq(t, h.Check("tinyguy.example.com"), result(true, "Token works; zone example.com found"))
	a.answers = []any{m{"zones": l{m{"name": "example.org"}}}}
	r := h.Check("example.com")
	if *r.OK || !strings.Contains(r.Message, "can't see example.com") {
		t.Error(r)
	}
	a.answers = []any{httpError(401)}
	eq(t, h.Check("example.com"), result(false, "Hetzner refused the credentials (HTTP 401: no)"))
	a.answers = []any{httpError(401, `{"error": {"code": "unauthorized", "message": "token invalid"}}`)}
	eq(t, h.Check("example.com").Message, "Hetzner refused the credentials (HTTP 401: token invalid)")
}

// ---------------------------------------------------------------- Porkbun

const pAPI = "https://api.porkbun.com/api/json/v3"
const pKeys = `"apikey": "pk1_key", "secretapikey": "sk1_secret"`

func newPorkbun() Client {
	return NewPorkbun(map[string]string{"PORKBUN_API_KEY": "pk1_key", "PORKBUN_API_SECRET_KEY": "sk1_secret"})
}

func TestPorkbunZonesAndRecords(t *testing.T) {
	a := fakeAPI(t)
	p := newPorkbun()
	a.answers = []any{m{"status": "SUCCESS", "domains": l{m{"domain": "example.com"}, m{"domain": "example.org"}}},
		m{"status": "SUCCESS", "records": l{
			m{"id": "11", "name": "example.com", "type": "A", "content": "1.2.3.4", "ttl": "600"},
			m{"id": "12", "name": "*.dev.example.com", "type": "A", "content": "100.64.0.1"},
			m{"id": "13", "name": "send.example.com", "type": "MX", "content": "mx.example.net", "prio": "10"}}}}
	zones, _ := p.Zones()
	eq(t, zones, []string{"example.com", "example.org"})
	recs, _ := p.Records("example.com")
	got := [][3]string{}
	for _, r := range recs {
		got = append(got, [3]string{r.ID, r.Name, r.Data})
	}
	eq(t, got, [][3]string{{"11", "@", "1.2.3.4"}, {"12", "*.dev", "100.64.0.1"}, {"13", "send", "mx.example.net"}})
	eq(t, methodsURLs(a), [][2]string{{"POST", pAPI + "/domain/listAll"}, {"POST", pAPI + "/dns/retrieve/example.com"}})
	sameJSON(t, a.sent[0].body, `{`+pKeys+`, "start": "0"}`)
	sameJSON(t, a.sent[1].body, `{`+pKeys+`}`)
	if a.sent[0].auth != "" || a.sent[1].auth != "" {
		t.Error("Porkbun sends no Authorization header")
	}
}

func TestPorkbunCreateAndEdit(t *testing.T) {
	a := fakeAPI(t)
	p := newPorkbun()
	a.answers = []any{m{"status": "SUCCESS", "id": 99}, m{"status": "SUCCESS"}, m{"status": "SUCCESS"}}
	p.Create("example.com", "A", "*.dev", "100.64.0.1", 300, nil)
	p.Update("example.com", "12", "A", "@", "100.64.0.2", 300, nil)
	p.Create("example.com", "MX", "send", "mx.example.net.", 300, ip(10))
	eq(t, methodsURLs(a)[:2], [][2]string{{"POST", pAPI + "/dns/create/example.com"}, {"POST", pAPI + "/dns/edit/example.com/12"}})
	sameJSON(t, a.sent[0].body, `{`+pKeys+`, "name": "*.dev", "type": "A", "content": "100.64.0.1", "ttl": 600}`)
	sameJSON(t, a.sent[1].body, `{`+pKeys+`, "name": "", "type": "A", "content": "100.64.0.2", "ttl": 600}`)
	sameJSON(t, a.sent[2].body, `{`+pKeys+`, "name": "send", "type": "MX", "content": "mx.example.net", "ttl": 600, "prio": 10}`)
}

func TestPorkbunErrorStatus(t *testing.T) {
	a := fakeAPI(t)
	a.answers = []any{m{"status": "ERROR", "message": "Invalid API key."}}
	_, err := newPorkbun().Zones()
	var e *APIError
	if !errors.As(err, &e) {
		t.Fatal(err)
	}
}

func TestPorkbunCheck(t *testing.T) {
	a := fakeAPI(t)
	p := newPorkbun()
	a.answers = []any{m{"status": "SUCCESS", "domains": l{m{"domain": "example.com"}}}, m{"status": "SUCCESS", "records": l{}}}
	eq(t, p.Check("example.com"), result(true, "API keys work; zone example.com found"))
	a.answers = []any{m{"status": "SUCCESS", "domains": l{m{"domain": "example.com"}}},
		httpError(400, `{"status": "ERROR", "message": "Domain is not opted in to API access."}`)}
	r := p.Check("example.com")
	if *r.OK || !strings.Contains(r.Message, "turn on API access") {
		t.Error(r)
	}
}

// ---------------------------------------------------------------- Gandi

const gAPI = "https://api.gandi.net/v5/livedns"

func TestGandiZonesAndRecords(t *testing.T) {
	a := fakeAPI(t)
	g := NewGandi(map[string]string{"GANDI_BEARER_TOKEN": "pat_x"})
	a.answers = []any{l{m{"fqdn": "example.com"}},
		l{m{"rrset_name": "*.dev", "rrset_type": "A", "rrset_values": l{"100.64.0.1"}},
			m{"rrset_name": "@", "rrset_type": "MX", "rrset_values": l{"10 spool.mail.gandi.net."}}}}
	zones, _ := g.Zones()
	eq(t, zones, []string{"example.com"})
	recs, _ := g.Records("example.com")
	got := [][3]string{}
	for _, r := range recs {
		got = append(got, [3]string{r.Type, r.Name, r.Data})
	}
	eq(t, got, [][3]string{{"A", "*.dev", "100.64.0.1"}, {"MX", "@", "spool.mail.gandi.net"}})
	eq(t, []string{a.sent[0].url, a.sent[1].url}, []string{gAPI + "/domains?per_page=100&page=1", gAPI + "/domains/example.com/records"})
	eq(t, a.sent[0].auth, "Bearer pat_x")
}

func TestGandiCreateAndUpdatePutTheSet(t *testing.T) {
	a := fakeAPI(t)
	g := NewGandi(map[string]string{"GANDI_BEARER_TOKEN": "pat_x"})
	a.answers = []any{httpError(404), m{"message": "created"}, m{"rrset_values": l{"100.64.0.9"}}, m{"message": "ok"}}
	g.Create("example.com", "A", "*.dev", "100.64.0.1", 300, nil)
	g.Update("example.com", pyjson.String([]string{"*.dev", "A", "100.64.0.9"}), "A", "*.dev", "100.64.0.1", 300, nil)
	eq(t, methodsURLs(a)[0], [2]string{"GET", gAPI + "/domains/example.com/records/*.dev/A"})
	eq(t, methodsURLs(a)[1], [2]string{"PUT", gAPI + "/domains/example.com/records/*.dev/A"})
	sameJSON(t, a.sent[1].body, `{"rrset_values": ["100.64.0.1"], "rrset_ttl": 300}`)
	sameJSON(t, a.sent[3].body, `{"rrset_values": ["100.64.0.1"], "rrset_ttl": 300}`)
}

func TestGandiCheck(t *testing.T) {
	a := fakeAPI(t)
	a.answers = []any{l{m{"fqdn": "example.org"}}}
	r := NewGandi(map[string]string{"GANDI_BEARER_TOKEN": "pat_x"}).Check("example.com")
	if *r.OK || !strings.Contains(r.Message, "Token works, but it can't see example.com") {
		t.Error(r)
	}
}

// ---------------------------------------------------------------- Check

func TestCheckCloudflareVerifyThenZone(t *testing.T) {
	a := fakeAPI(t)
	a.answers = []any{m{"success": true, "result": m{"status": "active"}},
		m{"success": true, "result": l{m{"id": "z", "name": "example.com"}}, "result_info": m{"total_pages": 1}},
		m{"success": true, "result": l{}, "result_info": m{"total_pages": 1}}}
	eq(t, Check("cloudflare", map[string]string{"CF_API_TOKEN": "cftoken1"}, "example.com"),
		result(true, "Token works; zone example.com found"))
	eq(t, a.sent[0].url, "https://api.cloudflare.com/client/v4/user/tokens/verify")
}

func TestCheckCloudflareWithoutZone(t *testing.T) {
	a := fakeAPI(t)
	a.answers = []any{m{"success": true, "result": m{"status": "active"}},
		m{"success": true, "result": l{}, "result_info": m{"total_pages": 1}}}
	eq(t, Check("cloudflare", map[string]string{"CF_API_TOKEN": "cftoken1"}, "example.com").Message,
		"Token works, but it can't see example.com: give it Zone:Read and DNS:Edit on that zone")
}

func TestCheckCloudflareRefused(t *testing.T) {
	a := fakeAPI(t)
	body := `{"success": false, "errors": [{"code": 1000, "message": "Invalid API Token"}]}`
	a.answers = []any{httpError(401, body), httpError(401, body)}
	eq(t, Check("cloudflare", map[string]string{"CF_API_TOKEN": "cftoken1"}, "example.com"),
		result(false, "Cloudflare refused the credentials (HTTP 401: Invalid API Token)"))
}

func TestCheckPorkbunBadKeysAreRefusedCredentials(t *testing.T) {
	a := fakeAPI(t)
	a.answers = []any{httpError(400, `{"status": "ERROR", "message": "Invalid API key. (001)", "code": "INVALID_API_KEYS_001"}`)}
	r := Check("porkbun", map[string]string{"PORKBUN_API_KEY": "pk1_x", "PORKBUN_API_SECRET_KEY": "sk1_x"}, "example.com")
	eq(t, r.Message, "Porkbun refused the credentials (HTTP 400: Invalid API key. (001))")
}

func TestCheckDigitalOcean(t *testing.T) {
	a := fakeAPI(t)
	a.answers = []any{m{"domains": l{m{"name": "example.com"}}}, m{"domain_records": l{}}}
	if r := Check("digitalocean", map[string]string{"DO_AUTH_TOKEN": "dotoken"}, "example.com"); !*r.OK {
		t.Error(r)
	}
}

func TestCheckUnreachable(t *testing.T) {
	a := fakeAPI(t)
	a.answers = []any{netErr("Name or service not known")}
	eq(t, Check("digitalocean", map[string]string{"DO_AUTH_TOKEN": "dotoken"}, "example.com"),
		result(false, "couldn't reach DigitalOcean: Name or service not known"))
}

func TestCheckNoRecordsClientAndMissing(t *testing.T) {
	a := fakeAPI(t)
	eq(t, Check("route53", map[string]string{}, "example.com"), CheckResult{nil, Unchecked})
	eq(t, Check("porkbun", map[string]string{"PORKBUN_API_KEY": "k"}, "example.com"),
		result(false, "PORKBUN_API_SECRET_KEY not set"))
	if len(a.sent) != 0 {
		t.Error(a.sent)
	}
}

func TestCheckMessageNeverHasTheSecret(t *testing.T) {
	// A provider that echoes what it was sent.
	a := fakeAPI(t)
	a.answers = []any{httpError(400, `{"message": "bad token sekrit-123456"}`)}
	r := Check("digitalocean", map[string]string{"DO_AUTH_TOKEN": "sekrit-123456"}, "example.com")
	if strings.Contains(r.Message, "sekrit-123456") || !strings.Contains(r.Message, "[hidden]") {
		t.Error(r.Message)
	}
}

func TestCheckResultJSON(t *testing.T) {
	eq(t, pyjson.String(CheckResult{nil, "x"}), `{"ok": null, "message": "x"}`)
	eq(t, pyjson.String(result(true, "y")), `{"ok": true, "message": "y"}`)
}

// ---------------------------------------------------------------- record set values

func TestTXTLongValuesSplitAndJoin(t *testing.T) {
	long := "p=" + strings.Repeat("A", 400)
	v := RRValue("TXT", long, nil)
	eq(t, strings.Count(v, `"`), 4)
	eq(t, RRData("TXT", v), long)
	eq(t, RRData("TXT", RRValue("TXT", `say "hi"`, nil)), `say "hi"`)
	eq(t, RRValue("MX", "mx.example.net.", nil), "10 mx.example.net.")
}

// ---------------------------------------------------------------- Cloudflare (test_core)

const cAPI = "https://api.cloudflare.com/client/v4"

func TestCloudflareZonesPagesAndRecords(t *testing.T) {
	a := fakeAPI(t)
	cf := NewCloudflare(map[string]string{"CF_API_TOKEN": "tok"})
	a.answers = []any{
		m{"success": true, "result": l{m{"id": "z1", "name": "example.com"}}, "result_info": m{"total_pages": 2}},
		m{"success": true, "result": l{m{"id": "z2", "name": "example.org"}}, "result_info": m{"total_pages": 2}},
		m{"success": true, "result_info": m{"total_pages": 1}, "result": l{
			m{"id": "r1", "type": "A", "name": "dev.example.com", "content": "100.64.0.1"},
			m{"id": "r2", "type": "A", "name": "*.dev.example.com", "content": "100.64.0.1"},
			m{"id": "r3", "type": "TXT", "name": "example.com", "content": `"v=spf1 -all"`}}},
	}
	zones, _ := cf.Zones()
	eq(t, zones, []string{"example.com", "example.org"})
	recs, _ := cf.Records("example.com")
	got := [][2]string{}
	for _, r := range recs {
		got = append(got, [2]string{r.ID, r.Name})
	}
	eq(t, got, [][2]string{{"r1", "dev"}, {"r2", "*.dev"}, {"r3", "@"}})
	eq(t, methodsURLs(a), [][2]string{{"GET", cAPI + "/zones?per_page=100&page=1"}, {"GET", cAPI + "/zones?per_page=100&page=2"},
		{"GET", cAPI + "/zones/z1/dns_records?per_page=100&page=1"}})
	for _, s := range a.sent {
		if s.auth != "Bearer tok" {
			t.Error(s.auth)
		}
	}
}

func TestCloudflareCreateUpdateAndZoneLookup(t *testing.T) {
	a := fakeAPI(t)
	cf := NewCloudflare(map[string]string{"CF_API_TOKEN": "tok"})
	a.answers = []any{m{"success": true, "result": l{m{"id": "z9", "name": "example.com"}}},
		m{"success": true, "result": m{}}, m{"success": true, "result": m{}}, m{"success": true, "result": m{}}}
	cf.Create("example.com", "A", "*.dev", "100.64.0.1", 300, nil)
	cf.Update("example.com", "r7", "CNAME", "send", "feedback.example.net.", 300, nil)
	cf.Create("example.com", "MX", "send", "mx.example.net", 300, ip(10))
	eq(t, methodsURLs(a), [][2]string{{"GET", cAPI + "/zones?name=example.com"}, {"POST", cAPI + "/zones/z9/dns_records"},
		{"PUT", cAPI + "/zones/z9/dns_records/r7"}, {"POST", cAPI + "/zones/z9/dns_records"}})
	sameJSON(t, a.sent[1].body, `{"type": "A", "name": "*.dev.example.com", "content": "100.64.0.1", "ttl": 300, "proxied": false}`)
	sameJSON(t, a.sent[2].body, `{"type": "CNAME", "name": "send.example.com", "content": "feedback.example.net", "ttl": 300, "proxied": false}`)
	sameJSON(t, a.sent[3].body, `{"type": "MX", "name": "send.example.com", "content": "mx.example.net", "ttl": 300, "priority": 10}`)
}

func TestCloudflareAPIError(t *testing.T) {
	a := fakeAPI(t)
	a.answers = []any{m{"success": false, "errors": l{m{"code": 9109, "message": "Invalid access token"}}}}
	_, err := NewCloudflare(map[string]string{"CF_API_TOKEN": "tok"}).Zones()
	var e *APIError
	if !errors.As(err, &e) || e.Detail != "Invalid access token" {
		t.Fatal(err)
	}
}

func TestDigitalOceanBodies(t *testing.T) {
	a := fakeAPI(t)
	do := NewDigitalOcean(map[string]string{"DO_AUTH_TOKEN": "t"})
	a.answers = []any{m{}, m{}}
	do.Create("example.com", "MX", "send", "mx.example.net", 300, ip(10))
	do.Update("example.com", "5", "A", "*.dev", "100.64.0.1", 300, nil)
	eq(t, methodsURLs(a), [][2]string{{"POST", "https://api.digitalocean.com/v2/domains/example.com/records"},
		{"PUT", "https://api.digitalocean.com/v2/domains/example.com/records/5"}})
	sameJSON(t, a.sent[0].body, `{"type": "MX", "name": "send", "data": "mx.example.net.", "ttl": 300, "priority": 10}`)
	sameJSON(t, a.sent[1].body, `{"type": "A", "name": "*.dev", "data": "100.64.0.1", "ttl": 300}`)
}

func TestReadEnv(t *testing.T) {
	f := filepath.Join(t.TempDir(), "x.env")
	os.WriteFile(f, []byte("# comment\nA = \"one\"\nB='two'\n  # C=3\nnothing\nD=x=y\n"), 0o600)
	env, err := ReadEnv(f)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, env, map[string]string{"A": "one", "B": "two", "D": "x=y"})
}

func TestManualLines(t *testing.T) {
	eq(t, ManualLines([]ManualRecord{{"*.example.com", "A", "100.64.0.1", 300, nil},
		{"example.com", "MX", "mx.example.net", 300, ip(10)}}),
		[]string{"  *.example.com  A  100.64.0.1  TTL 300", "  example.com  MX  mx.example.net  TTL 300  priority 10"})
}

func TestZoneForAndRelative(t *testing.T) {
	zones := []string{"example.org", "media.example.net", "example.net"}
	if z, ok := ZoneFor("*.tinyguy.example.org", zones); !ok || z != "example.org" {
		t.Error(z)
	}
	if z, _ := ZoneFor("a.media.example.net", zones); z != "media.example.net" {
		t.Error(z) // the longest
	}
	if _, ok := ZoneFor("tinyguy.example.com", zones); ok {
		t.Error("no zone")
	}
	eq(t, Relative("tinyguy.example.org", "example.org"), "tinyguy")
	eq(t, Relative("*.tinyguy.example.org", "example.org"), "*.tinyguy")
	eq(t, Relative("example.org", "example.org"), "@")
	eq(t, quote("*.dev@x/y z", "@*"), "*.dev@x%2Fy%20z")
}

func TestHTTPDoAnswerLargerThanMaxAnswer(t *testing.T) {
	size := MaxAnswer + 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(bytes.Repeat([]byte(" "), size))
	}))
	defer srv.Close()
	if _, _, err := HTTPDo("GET", srv.URL, nil, nil, 10*time.Second); err == nil || err.Error() != "the answer is larger than 4 MB" {
		t.Fatal(err)
	}
	size = MaxAnswer
	if status, b, err := HTTPDo("GET", srv.URL, nil, nil, 10*time.Second); err != nil || status != 200 || len(b) != MaxAnswer {
		t.Fatal(status, len(b), err)
	}
}
