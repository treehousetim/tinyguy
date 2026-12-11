// Package apiv1test is the account helper for the API's tests (the Python's
// api_v1.TestBackend): people, tokens (internal/apitokens's own rules) and Fake (a
// function) for every other operation; Calls and Audits record what reached it.
//
//	tb := apiv1test.New(func(p map[string]any) map[string]any { return map[string]any{"ok": true, "branches": []any{}} })
//	tb.Install()
//	defer tb.Uninstall()
//	tok := tb.Token("alice@example.com", nil, "test", "", 90)   // an active member, scopes read/control/agents
//	status, body := apiv1.Dispatch("GET", "/api/v1/me", apiv1test.Bearer(tok), nil)
package apiv1test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/treehousetim/tinyguy/internal/apitokens"
	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Person is one person on the fake user list.
type Person struct {
	Login, Unix, Role, Status string
}

// Backend is the fake helper.
type Backend struct {
	// Fake answers every operation but api_token_check; an error is the helper not
	// answering (helperclient.ErrNoHelper: not running).
	Fake   func(payload map[string]any) (map[string]any, error)
	Data   *apitokens.Data
	People []*Person

	mu     sync.Mutex
	calls  []map[string]any
	audits []string
	saved  *[2]any
}

// New is a backend whose other operations fake answers (nil: {"ok": true}).
func New(fake func(payload map[string]any) map[string]any) *Backend {
	b := &Backend{Data: apitokens.Empty()}
	b.SetFake(fake)
	return b
}

// SetFake replaces the answer to the other operations (nil: {"ok": true}).
func (b *Backend) SetFake(fake func(payload map[string]any) map[string]any) {
	if fake == nil {
		fake = func(map[string]any) map[string]any { return map[string]any{"ok": true} }
	}
	b.Fake = func(p map[string]any) (map[string]any, error) { return fake(p), nil }
}

var unixRE = regexp.MustCompile(`[^a-z0-9]`)

// AddPerson adds (or changes) a person: role "" is member, status "" is active, unix ""
// is made from the login.
func (b *Backend) AddPerson(login, role, status, unix string) *Person {
	if role == "" {
		role = "member"
	}
	if status == "" {
		status = "active"
	}
	for _, p := range b.People {
		if p.Login == login {
			p.Role, p.Status = role, status
			return p
		}
	}
	if unix == "" {
		u := unixRE.ReplaceAllString(strings.ToLower(strings.SplitN(login, "@", 2)[0]), "")
		if len(u) > 20 {
			u = u[:20]
		}
		if u == "" {
			u = "u"
		}
		unix = u
	}
	p := &Person{login, unix, role, status}
	b.People = append(b.People, p)
	return p
}

// Token makes a token for login (made an active member when not on the list; role ""
// keeps theirs, else sets it). scopes nil is read, control, agents; name "" is "test";
// days 0 is 90.
func (b *Backend) Token(login string, scopes []string, name, role string, days int) string {
	if scopes == nil {
		scopes = []string{"read", "control", "agents"}
	}
	if name == "" {
		name = "test"
	}
	if days == 0 {
		days = 90
	}
	var p *Person
	for _, x := range b.People {
		if x.Login == login {
			p = x
		}
	}
	if p == nil || role != "" {
		r := role
		if r == "" {
			r = "member"
			if p != nil {
				r = p.Role
			}
		}
		p = b.AddPerson(login, r, "active", "")
	}
	n := name
	for _, t := range b.Data.Tokens {
		if t.Name == name && t.Account == p.Unix {
			n = fmt.Sprintf("%s %d", name, len(b.Data.Tokens))
		}
	}
	tok, _, err := apitokens.Create(b.Data, p.Login, p.Unix, p.Role == "admin", n, scopes, days, nil)
	if err != nil {
		panic(err)
	}
	return tok
}

// Helper is the fake helper: api_token_check by the token rules, the rest by Fake.
func (b *Backend) Helper(payload map[string]any) (map[string]any, error) {
	b.mu.Lock()
	cp := map[string]any{}
	for k, v := range payload {
		cp[k] = v
	}
	b.calls = append(b.calls, cp)
	b.mu.Unlock()
	if payload["op"] != "api_token_check" {
		return b.Fake(payload)
	}
	people := make([]apitokens.Person, 0, len(b.People))
	for _, p := range b.People {
		people = append(people, apitokens.Person{Login: p.Login, Unix: p.Unix, Role: p.Role, Status: p.Status})
	}
	actAs := ""
	if v := payload["act_as"]; pystr.Truthy(v) {
		actAs = pystr.Str(v)
	}
	b.mu.Lock()
	out, rec, err := apitokens.Check(b.Data, payload["token"], people, actAs, nil, nil)
	b.mu.Unlock()
	if err != nil {
		if r, ok := err.(*apitokens.Refusal); ok {
			return map[string]any{"ok": false, "code": r.Code, "error": r.Message}, nil
		}
		return nil, err
	}
	b.mu.Lock()
	apitokens.Touch(rec, nil)
	what := ""
	if v, ok := payload["what"]; ok {
		what = pystr.Str(v)
	}
	if out.ActingAs != nil {
		apitokens.NoteActed(b.Data, out.ActingAs.Account, out.Login, what, rec.Name, nil)
	}
	b.mu.Unlock()
	if out.ActingAs != nil {
		b.Audit(fmt.Sprintf("as=%s op=%s by=%s via token %s", out.ActingAs.Login, what, out.Login, rec.Name))
	}
	raw, _ := json.Marshal(out)
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	m["ok"] = true
	return m, nil
}

// Audit records an audit line.
func (b *Backend) Audit(text string) {
	b.mu.Lock()
	b.audits = append(b.audits, text)
	b.mu.Unlock()
}

// Calls is every request that reached the helper.
func (b *Backend) Calls() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]map[string]any(nil), b.calls...)
}

// Ops is the operations that reached the helper, but the token checks.
func (b *Backend) Ops() []string {
	var out []string
	for _, c := range b.Calls() {
		if c["op"] != "api_token_check" {
			out = append(out, pystr.Str(c["op"]))
		}
	}
	return out
}

// Audits is the audit lines written.
func (b *Backend) Audits() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.audits...)
}

// ClearAudits forgets the audit lines.
func (b *Backend) ClearAudits() {
	b.mu.Lock()
	b.audits = nil
	b.mu.Unlock()
}

// Install puts the backend in place of the helper and the audit log.
func (b *Backend) Install() *Backend {
	b.saved = &[2]any{apiv1.Helper, apiv1.Audit}
	apiv1.Helper, apiv1.Audit = b.Helper, b.Audit
	return b
}

// Uninstall puts the real ones back.
func (b *Backend) Uninstall() {
	if b.saved != nil {
		apiv1.Helper = b.saved[0].(func(map[string]any) (map[string]any, error))
		apiv1.Audit = b.saved[1].(func(string))
		b.saved = nil
	}
}

// Bearer is the headers of a call with this token (and more, as name, value pairs).
func Bearer(tok string, more ...string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+tok)
	for i := 0; i+1 < len(more); i += 2 {
		h.Set(more[i], more[i+1])
	}
	return h
}
