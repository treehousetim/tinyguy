package apitokens

// tests/test_api_v1.py's TokenRules (the helper's operations are internal/helper/sshapi's
// tests; the API's own are internal/apiv1's).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	Store = filepath.Join(testenv.Root, "api", "tokens.json")
	code := m.Run()
	done()
	os.Exit(code)
}

var people = []Person{
	{"alice@example.com", "alice", "admin", "active"},
	{"pat@example.com", "pat", "member", "active"},
	{"bob@example.com", "bob", "admin", "active"},
	{"gone@example.com", "gone", "member", "revoked"},
	{"new@example.com", "newbie", "member", "invited"},
}

type args struct {
	name, scopes, days any
}

func make1(d *Data, login, account string, admin bool, a args) (string, *Token, error) {
	if a.name == nil {
		a.name = "laptop"
	}
	if a.scopes == nil {
		a.scopes = []any{"read"}
	}
	return Create(d, login, account, admin, a.name, a.scopes, a.days, nil)
}

func f(v float64) *float64 { return &v }

func TestCreateKeepsOnlyAHash(t *testing.T) {
	d := Empty()
	tok, rec, err := make1(d, "pat@example.com", "pat", false, args{})
	if err != nil {
		t.Fatal(err)
	}
	if !TokenRE.MatchString(tok) {
		t.Error(tok)
	}
	b, _ := json.Marshal(d)
	if strings.Contains(string(b), tok) || rec.Hash != HashToken(tok) || rec.Expires-rec.Created != 90*86400 {
		t.Error(rec)
	}
	pb, _ := json.Marshal(Public(rec))
	if strings.Contains(string(pb), "hash") {
		t.Error(string(pb))
	}
	if !IDRE.MatchString(rec.ID) {
		t.Error(rec.ID)
	}
}

func code(err error) string {
	if r, ok := err.(*Refusal); ok {
		return r.Code
	}
	return fmt.Sprint(err)
}

func TestCreateRefusals(t *testing.T) {
	d := Empty()
	for _, c := range []struct {
		a    args
		code string
	}{
		{args{name: ""}, "bad_request"}, {args{name: strings.Repeat("x", 61)}, "bad_request"},
		{args{scopes: []any{}}, "bad_request"}, {args{scopes: []any{"root"}}, "bad_request"},
		{args{scopes: []any{"admin"}}, "forbidden"}, {args{days: json.Number("366")}, "bad_request"},
		{args{days: json.Number("0")}, "bad_request"}, {args{days: true}, "bad_request"},
		{args{days: json.Number("90.0")}, "bad_request"}, {args{scopes: []any{"read", 1}}, "bad_request"},
	} {
		if _, _, err := make1(d, "pat@example.com", "pat", false, c.a); code(err) != c.code {
			t.Errorf("%+v: %v", c.a, err)
		}
	}
	if _, _, err := make1(d, "pat@example.com", "pat", false, args{scopes: []any{"root"}}); err.Error() !=
		"Unknown scope 'root': the scopes are read, control, agents, admin." {
		t.Error(err)
	}
	if _, _, err := make1(d, "pat@example.com", "pat", false, args{name: "one"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := make1(d, "pat@example.com", "pat", false, args{name: "ONE"}); code(err) != "conflict" { // names are the person's, case aside
		t.Error(err)
	}
	_, rec, err := make1(d, "pat@example.com", "pat", true, args{name: "adm", scopes: []any{"admin", "read"}, days: json.Number("365")})
	if err != nil || !reflect.DeepEqual(rec.Scopes, []string{"read", "admin"}) {
		t.Fatal(err, rec)
	}
	for i := 0; i < MaxTokens-2; i++ {
		if _, _, err := make1(d, "pat@example.com", "pat", false, args{name: fmt.Sprintf("t%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := make1(d, "pat@example.com", "pat", false, args{name: "one too many"}); code(err) != "conflict" {
		t.Error(err)
	}
}

func TestCheck(t *testing.T) {
	d := Empty()
	tok, rec, _ := make1(d, "pat@example.com", "pat", false, args{})
	out, _, err := Check(d, tok, people, "", nil, nil)
	if err != nil || out.Login != "pat@example.com" || out.Account != "pat" || out.Role != "member" {
		t.Fatal(out, err)
	}
	for _, bad := range []any{"", "tg_short", "ghp_" + strings.Repeat("a", 40), nil, NewToken()} {
		if _, _, err := Check(d, bad, people, "", nil, nil); code(err) != "unauthorized" {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if _, _, err := Check(d, tok, people, "", f(float64(rec.Expires)), nil); err == nil { // expired
		t.Error("expired")
	}
	revoked := []Person{{"pat@example.com", "pat", "member", "revoked"}}
	if _, _, err := Check(d, tok, revoked, "", nil, nil); err == nil { // its person is revoked
		t.Error("revoked")
	}
	Revoke(d, "pat", rec.ID)
	if _, _, err := Check(d, tok, people, "", nil, nil); err == nil {
		t.Error("revoked token")
	}
	if _, err := Revoke(d, "pat", rec.ID); code(err) != "not_found" {
		t.Error(err)
	}
}

func TestActAs(t *testing.T) {
	d := Empty()
	adm, _, _ := make1(d, "alice@example.com", "alice", true, args{name: "a"})
	mem, _, _ := make1(d, "pat@example.com", "pat", false, args{name: "p"})
	out, _, err := Check(d, adm, people, "pat@example.com", nil, nil)
	if err != nil || !reflect.DeepEqual(out.ActingAs, &Who{"pat@example.com", "pat", "member"}) {
		t.Fatal(out, err)
	}
	if out, _, _ := Check(d, adm, people, "PAT", nil, nil); out.ActingAs.Login != "pat@example.com" { // an account name too
		t.Error(out)
	}
	self, _, _ := Check(d, adm, people, "alice@example.com", nil, nil)
	if self.ActingAs != nil { // themselves: no Act-As
		t.Error(self)
	}
	b, _ := json.Marshal(self)
	if strings.Contains(string(b), "acting_as") {
		t.Error(string(b))
	}
	for _, c := range [][2]string{{mem, "alice@example.com"}, {adm, "bob@example.com"}, {adm, "gone@example.com"},
		{adm, "new@example.com"}, {adm, "nobody@example.com"}} {
		if _, _, err := Check(d, c[0], people, c[1], nil, nil); code(err) != "forbidden" {
			t.Errorf("%s: %v", c[1], err)
		}
	}
	if _, _, err := Check(d, adm, people, "pat", nil, func(string) bool { return false }); err == nil {
		t.Error("no account")
	}
	// The role comes from the user list at each check, not the token: demoted, refused.
	demoted := append([]Person{{"alice@example.com", "alice", "member", "active"}}, people[1:]...)
	if _, _, err := Check(d, adm, demoted, "pat", nil, nil); err == nil {
		t.Error("demoted")
	}
}

func TestActedAndTouch(t *testing.T) {
	d := Empty()
	for i := 0; i < ActedKeep+3; i++ {
		NoteActed(d, "pat", "alice@example.com", fmt.Sprintf("GET /x%d", i), "a", f(float64(i)))
	}
	acted := ActedOn(d, "pat")
	if len(acted) != ActedKeep || acted[0].What != fmt.Sprintf("GET /x%d", ActedKeep+2) {
		t.Error(acted)
	}
	rec := &Token{}
	if !Touch(rec, f(1000)) || Touch(rec, f(1030)) || !Touch(rec, f(1061)) {
		t.Error("touch")
	}
}

func TestTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "api", "tokens.json")
	d, err := Load(p)
	if err != nil || len(d.Tokens) != 0 {
		t.Fatal(d, err)
	}
	tok, _, _ := make1(d, "pat@example.com", "pat", false, args{})
	NoteActed(d, "pat", "alice@example.com", "GET /x", "a", f(5))
	if err := Save(d, p); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	dst, _ := os.Stat(filepath.Dir(p))
	if st.Mode().Perm() != 0o600 || dst.Mode().Perm() != 0o700 {
		t.Error(st.Mode(), dst.Mode())
	}
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), tok) || !strings.HasPrefix(string(b), "{\n \"acted\": {\n  \"pat\": [\n   {\n    \"at\": 5,") {
		t.Errorf("%s", b)
	}
	back, err := Load(p)
	if err != nil || !reflect.DeepEqual(back.Tokens, d.Tokens) || !reflect.DeepEqual(back.Acted, d.Acted) {
		t.Error(back, err)
	}
	// a key of the file this release doesn't know stays
	os.WriteFile(p, []byte(`{"tokens": [], "acted": {}, "later": [1]}`), 0o600)
	back, _ = Load(p)
	Save(back, p)
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), `"later": [`) {
		t.Errorf("%s", b)
	}
	os.WriteFile(p, []byte("not json"), 0o600)
	if _, err := Load(p); code(err) != "unavailable" {
		t.Error(err)
	}
	os.WriteFile(p, []byte("[]"), 0o600)
	if d, err := Load(p); err != nil || len(d.Tokens) != 0 {
		t.Error(err)
	}
	gone := ForgetPerson(back, "pat")
	if len(gone) != 0 {
		t.Error(gone)
	}
}

// Locked takes the flock beside the file: while another process holds it (here, another
// open of the lock file), Locked waits.
func TestLockedWaitsForAnotherHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api", "tokens.json")
	unlock, err := Locked(path)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	other, err := config.FileLock(filepath.Join(filepath.Dir(path), ".tokens.lock"))
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan struct{})
	go func() {
		if unlock, err := Locked(path); err != nil {
			t.Error(err)
		} else {
			unlock()
		}
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("taken while another holds it")
	case <-time.After(100 * time.Millisecond):
	}
	other.Unlock()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("never taken")
	}
}
