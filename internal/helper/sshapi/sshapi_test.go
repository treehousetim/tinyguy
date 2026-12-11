package sshapi

// tests/test_ssh.py's HelperTests (revoke's part is internal/helper/accounts's) and
// tests/test_api_v1.py's HelperOps (the same), with a stand-in sshd.

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/treehousetim/tinyguy/internal/apitokens"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/sshkeys"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	sshkeys.KeysDir = filepath.Join(testenv.Root, "ssh")
	sshkeys.SettingsFile = filepath.Join(testenv.Root, "ssh.json")
	sshkeys.PeopleConf = filepath.Join(testenv.Root, "sshd_config.d", "30-tinyguy-people.conf")
	apitokens.Store = filepath.Join(testenv.Root, "api", "tokens.json")
	code := m.Run()
	done()
	os.Exit(code)
}

// ---------------------------------------------------------------- keys

func s(b []byte) []byte {
	out := make([]byte, 4, 4+len(b))
	binary.BigEndian.PutUint32(out, uint32(len(b)))
	return append(out, b...)
}

func rep(b byte, n int) []byte { return []byte(strings.Repeat(string([]byte{b}), n)) }

func blob(ktype string, seed byte) []byte {
	if ktype == "ssh-rsa" {
		return append(append(s([]byte("ssh-rsa")), s([]byte{1, 0, 1})...), s(append([]byte{0}, rep(seed, 256)...))...)
	}
	t := sshkeys.Types[ktype]
	out := s([]byte(ktype))
	if t.Curve != "" {
		out = append(out, s([]byte(t.Curve))...)
		out = append(out, s(append([]byte{4}, rep(seed, sshkeys.PointSize[t.Curve]-1)...))...)
	} else {
		out = append(out, s(rep(seed, 32))...)
	}
	if t.SK {
		out = append(out, s([]byte("ssh:"))...)
	}
	return out
}

func line(ktype string, seed byte, comment string) string {
	l := ktype + " " + base64.StdEncoding.EncodeToString(blob(ktype, seed))
	if comment != "" {
		l += " " + comment
	}
	return l
}

func ed(seed byte) string { return line("ssh-ed25519", seed, "pat@laptop") }

// ---------------------------------------------------------------- the fixture

type fixture struct {
	h      *helper.Helper
	sshd   *sshkeys.FakeSshd
	mu     sync.Mutex
	audits [][3]string // action, detail, actor
	lines  []string
}

func newFixture(t *testing.T, people ...*users.User) *fixture {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n"), 0o644)
	if len(people) == 0 {
		people = []*users.User{
			{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
			{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
			{Login: "bob@example.com", Unix: "bob", Role: "member", Status: "revoked"}}
	}
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: people}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: filepath.Join(root, "m.toml"), CatalogD: filepath.Join(root, "catalog.d")})
	}
	h.RegistryPath, h.CatalogD, h.ListsDir = reg.Path, filepath.Join(root, "catalog.d"), filepath.Join(root, "lists")
	h.DryRun = true
	h.SSHKeysDir, h.SSHSettings = filepath.Join(root, "keys"), filepath.Join(root, "ssh.json")
	h.SSHConf = filepath.Join(root, "sshd_config.d", "30-tinyguy-people.conf")
	h.APITokens = filepath.Join(root, "api", "tokens.json")
	f := &fixture{h: h, sshd: sshkeys.NewFakeSshd(h.SSHConf, h.SSHKeysDir, "tinyguy")}
	h.Sshd = f.sshd
	t.Cleanup(audit.Capture(func(l string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.lines = append(f.lines, l)
		// "<action> <detail> by=<actor>"
		if i := strings.LastIndex(l, " by="); i > 0 {
			action, detail, _ := strings.Cut(l[:i], " ")
			f.audits = append(f.audits, [3]string{action, detail, l[i+4:]})
		}
	}))
	return f
}

// answer is the socket's answer, as decoded JSON.
func (f *fixture) do(t *testing.T, req helper.Request) map[string]any {
	t.Helper()
	b, err := pyjson.Dumps(helper.Answer(f.h.Handle(req)), pyjson.Default)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *fixture) ask(t *testing.T, op, login string, kw ...any) map[string]any {
	t.Helper()
	req := helper.Request{"op": op, "login": login}
	for i := 0; i < len(kw); i += 2 {
		req[kw[i].(string)] = kw[i+1]
	}
	return f.do(t, req)
}

func (f *fixture) admin(t *testing.T, op, role string, kw ...any) map[string]any {
	t.Helper()
	req := helper.Request{"op": op, "actor": "alice@example.com", "role": role}
	for i := 0; i < len(kw); i += 2 {
		req[kw[i].(string)] = kw[i+1]
	}
	return f.do(t, req)
}

func (f *fixture) allowed(t *testing.T) []string {
	got, err := sshkeys.Current(f.h.SSHConf)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (f *fixture) last() [3]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.audits[len(f.audits)-1]
}

func ok(m map[string]any) bool { return m["ok"] == true }

func errText(m map[string]any) string { s, _ := m["error"].(string); return s }

func keysOf(m map[string]any) []map[string]any {
	var out []map[string]any
	for _, k := range m["keys"].([]any) {
		out = append(out, k.(map[string]any))
	}
	return out
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// ---------------------------------------------------------------- SSH

func TestAPersonAddsAndRemovesKeys(t *testing.T) {
	f := newFixture(t)
	pat := "pat@example.com"
	r := f.ask(t, "ssh_keys", pat)
	if want := `{"ok": true, "enabled": false, "login": {"account": "pat", "host": "tinyguy.example.com"}, "keys": []}`; pyjson.String(helper.Answer(f.h.Handle(helper.Request{"op": "ssh_keys", "login": pat}))) != want {
		t.Error(r)
	}
	r = f.ask(t, "ssh_key_add", pat, "key", ed(1)+"\n")
	if !ok(r) {
		t.Fatal(r)
	}
	key := r["key"].(map[string]any)
	if len(key) != 5 || key["type"] != "ssh-ed25519" || key["comment"] != "pat@laptop" {
		t.Error(key)
	}
	fp := key["fingerprint"].(string)
	if strings.HasPrefix(fp, "SHA256:SHA256") || key["id"] != strings.TrimPrefix(fp, "SHA256:") {
		t.Error(key)
	}
	file := filepath.Join(f.h.SSHKeysDir, "pat")
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), ed(1)+"\n") {
		t.Error(string(b))
	}
	if len(f.allowed(t)) != 0 || exists(f.h.SSHConf) { // the switch is off: sshd's list is unchanged
		t.Error(f.allowed(t))
	}
	if a := f.last(); a[0] != "ssh-key" || !strings.Contains(a[1], "add account=pat "+fp+" type=ssh-ed25519") {
		t.Error(a)
	}
	if got := keysOf(f.ask(t, "ssh_keys", pat)); !reflect.DeepEqual(got, []map[string]any{key}) {
		t.Error(got)
	}
	// the same key again, with another comment
	if again := f.ask(t, "ssh_key_add", pat, "key", line("ssh-ed25519", 1, "other")); ok(again) ||
		!strings.Contains(errText(again), "You added this key already") {
		t.Error(again)
	}
	// someone else's: refused without saying whose
	theirs := f.ask(t, "ssh_key_add", "alice@example.com", "key", line("ssh-ed25519", 1, "alice"))
	if ok(theirs) || !strings.Contains(errText(theirs), "another person's account") || strings.Contains(errText(theirs), "pat") {
		t.Error(theirs)
	}
	// a refusal from the rules comes back as it is
	if rsa := f.ask(t, "ssh_key_add", pat, "key", line("ssh-rsa", 1, "x")); !strings.Contains(errText(rsa), "RSA keys aren't accepted") {
		t.Error(rsa)
	}
	if bad := f.ask(t, "ssh_key_add", pat, "key", 5); errText(bad) != sshkeys.How {
		t.Error(bad)
	}
	r2 := f.ask(t, "ssh_key_add", pat, "key", line("ecdsa-sha2-nistp256", 5, "phone"))
	var comments []string
	for _, k := range keysOf(f.ask(t, "ssh_keys", pat)) {
		comments = append(comments, k["comment"].(string))
	}
	if !reflect.DeepEqual(comments, []string{"pat@laptop", "phone"}) {
		t.Error(comments)
	}
	if !ok(f.ask(t, "ssh_key_remove", pat, "id", key["id"])) {
		t.Error("not removed")
	}
	id2 := r2["key"].(map[string]any)["id"]
	if got := keysOf(f.ask(t, "ssh_keys", pat)); len(got) != 1 || got[0]["id"] != id2 {
		t.Error(got)
	}
	if r := f.ask(t, "ssh_key_remove", pat, "id", key["id"]); !strings.Contains(errText(r), "isn't there") {
		t.Error(r)
	}
	if !ok(f.ask(t, "ssh_key_remove", pat, "id", id2)) || exists(file) {
		t.Error("last key")
	}
}

func TestTheMostKeys(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < sshkeys.MaxKeys; i++ {
		if r := f.ask(t, "ssh_key_add", "pat@example.com", "key", ed(byte(i+1))); !ok(r) {
			t.Fatal(r)
		}
	}
	if r := f.ask(t, "ssh_key_add", "pat@example.com", "key", ed(99)); !strings.Contains(errText(r), "the most one person can have") {
		t.Error(r)
	}
}

func TestOnlyActivePeople(t *testing.T) {
	f := newFixture(t)
	if ok(f.ask(t, "ssh_keys", "bob@example.com")) || ok(f.ask(t, "ssh_key_add", "bob@example.com", "key", ed(1))) ||
		ok(f.ask(t, "ssh_keys", "nobody@example.com")) {
		t.Error("not refused")
	}
}

func TestTheSwitchLetsInActivePeopleWithAKey(t *testing.T) {
	f := newFixture(t)
	f.ask(t, "ssh_key_add", "pat@example.com", "key", ed(1))
	if r := f.admin(t, "ssh_settings", "member", "enabled", true); !strings.Contains(errText(r), "admins only") {
		t.Error(r)
	}
	// "admin" in the request isn't enough: the user list says pat is a member
	for _, req := range []helper.Request{{"op": "ssh_settings", "enabled": true}, {"op": "ssh_get"},
		{"op": "ssh_remove", "account": "pat", "id": "x"}} {
		req["actor"], req["role"] = "pat@example.com", "admin"
		if r := f.do(t, req); ok(r) {
			t.Error(req)
		}
	}
	if r := f.admin(t, "ssh_settings", "admin", "enabled", "yes"); !strings.Contains(errText(r), "true or false") {
		t.Error(r)
	}
	r := f.admin(t, "ssh_settings", "admin", "enabled", true)
	if pyjson.String(r) != `{"allowed": ["pat"], "enabled": true, "ok": true}` {
		t.Error(r)
	}
	if f.sshd.Reloads != 1 {
		t.Error(f.sshd.Reloads)
	}
	if a := f.last(); a[0] != "ssh-settings" || a[1] != "people=True" {
		t.Error(a)
	}
	found := false
	for _, a := range f.audits {
		found = found || (a[0] == "ssh-allow" && strings.Contains(a[1], "accounts=pat before=-"))
	}
	if !found {
		t.Error(f.audits)
	}
	if f.ask(t, "ssh_keys", "pat@example.com")["enabled"] != true {
		t.Error("not enabled")
	}
	// alice's first key lets her in; her second changes nothing
	a1 := f.ask(t, "ssh_key_add", "alice@example.com", "key", ed(2))["key"].(map[string]any)
	if !reflect.DeepEqual(f.allowed(t), []string{"alice", "pat"}) {
		t.Error(f.allowed(t))
	}
	f.ask(t, "ssh_key_add", "alice@example.com", "key", ed(3))
	if f.sshd.Reloads != 2 {
		t.Error(f.sshd.Reloads)
	}
	// a revoked person's key file (from before) doesn't let them in
	k4, _ := sshkeys.Parse(ed(4), 0)
	sshkeys.WriteKeys("bob", []sshkeys.Key{k4}, f.h.SSHKeysDir)
	SSHSync(f.h, "test")
	if !reflect.DeepEqual(f.allowed(t), []string{"alice", "pat"}) {
		t.Error(f.allowed(t))
	}
	// an admin sees everyone's keys, and removes one
	g := f.admin(t, "ssh_get", "admin")
	if g["enabled"] != true || pyjson.String(g["allowed"]) != `["alice", "pat"]` || g["problem"] != nil {
		t.Error(g)
	}
	var seen []string
	for _, p := range g["people"].([]any) {
		m := p.(map[string]any)
		seen = append(seen, pyjson.String([]any{m["account"], m["status"], m["allowed"], len(m["keys"].([]any))}))
	}
	if strings.Join(seen, " ") != `["alice", "active", true, 2] ["bob", "revoked", false, 1] ["pat", "active", true, 1]` {
		t.Error(seen)
	}
	if r := f.admin(t, "ssh_get", "member"); !strings.Contains(errText(r), "admins only") {
		t.Error(r)
	}
	if !ok(f.admin(t, "ssh_remove", "admin", "account", "alice", "id", a1["id"])) {
		t.Error("not removed")
	}
	if a := f.last(); a[0] != "ssh-key" || !strings.Contains(a[1], "remove account=alice "+a1["fingerprint"].(string)) ||
		a[2] != "alice@example.com" {
		t.Error(a)
	}
	if r := f.admin(t, "ssh_remove", "member", "account", "pat", "id", "x"); !strings.Contains(errText(r), "admins only") {
		t.Error(r)
	}
	if r := f.admin(t, "ssh_remove", "admin", "account", "../etc", "id", "x"); !strings.Contains(errText(r), "no such account") {
		t.Error(r)
	}
	// pat's last key out: pat is off sshd's list
	pid := keysOf(f.ask(t, "ssh_keys", "pat@example.com"))[0]["id"]
	f.admin(t, "ssh_remove", "admin", "account", "pat", "id", pid)
	if !reflect.DeepEqual(f.allowed(t), []string{"alice"}) {
		t.Error(f.allowed(t))
	}
	// off: nobody, and the file is gone
	if r := f.admin(t, "ssh_settings", "admin", "enabled", false); pyjson.String(r["allowed"]) != "[]" {
		t.Error(r)
	}
	if exists(f.h.SSHConf) {
		t.Error("file left")
	}
	if a := f.last(); a[0] != "ssh-settings" || a[1] != "people=False" {
		t.Error(a)
	}
}

func TestTurningItOnIsRefusedWhenSshdSaysNo(t *testing.T) {
	f := newFixture(t)
	f.ask(t, "ssh_key_add", "pat@example.com", "key", ed(1))
	f.sshd.BaseAllow = nil // a hand-written base file with no AllowUsers
	r := f.admin(t, "ssh_settings", "admin", "enabled", true)
	if ok(r) || !strings.Contains(errText(r), "SSH for people stays off") || !strings.Contains(errText(r), "no AllowUsers line of its own") {
		t.Error(r)
	}
	if sshkeys.ReadSettings(f.h.SSHSettings).People || exists(f.h.SSHConf) || f.sshd.Reloads != 0 {
		t.Error("left on")
	}
	if a := f.last(); !strings.Contains(a[1], "refused") {
		t.Error(a)
	}
}

func TestAProblemShowsToAdmins(t *testing.T) {
	f := newFixture(t)
	f.ask(t, "ssh_key_add", "pat@example.com", "key", ed(1))
	sshkeys.WriteSettings(sshkeys.Settings{People: true}, f.h.SSHSettings) // sshd's file not written yet
	g := f.admin(t, "ssh_get", "admin")
	if p, _ := g["problem"].(string); !strings.Contains(p, "sshd lets in none of the people; it should let in pat") {
		t.Error(g)
	}
}

// ---------------------------------------------------------------- API tokens

func apiPeople() []*users.User {
	return []*users.User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "bob@example.com", Unix: "bob", Role: "admin", Status: "active"},
		{Login: "gone@example.com", Unix: "gone", Role: "member", Status: "revoked"},
		{Login: "new@example.com", Unix: "newbie", Role: "member", Status: "invited"}}
}

func TestCreateListCheckRevoke(t *testing.T) {
	f := newFixture(t, apiPeople()...)
	r := f.ask(t, "api_token_create", "pat@example.com", "name", "laptop", "scopes", []any{"read", "agents"})
	tok, _ := r["token"].(string)
	info := r["info"].(map[string]any)
	if pyjson.String(info["scopes"]) != `["read", "agents"]` {
		t.Error(info)
	}
	st, _ := os.Stat(f.h.APITokens)
	dst, _ := os.Stat(filepath.Dir(f.h.APITokens))
	if st.Mode().Perm() != 0o600 || dst.Mode().Perm() != 0o700 {
		t.Error(st.Mode(), dst.Mode())
	}
	if b, _ := os.ReadFile(f.h.APITokens); strings.Contains(string(b), tok) {
		t.Error("token kept")
	}
	if bad := f.ask(t, "api_token_create", "pat@example.com", "name", "x", "scopes", []any{"admin"}); ok(bad) || bad["code"] != "forbidden" {
		t.Error(bad)
	}
	c := f.do(t, helper.Request{"op": "api_token_check", "token": tok, "what": "GET /me"})
	if !ok(c) || c["login"] != "pat@example.com" || c["token"].(map[string]any)["name"] != "laptop" {
		t.Error(c)
	}
	lst := f.ask(t, "api_tokens", "pat@example.com")
	if pyjson.String(lst["scopes"]) != `["read", "control", "agents"]` {
		t.Error(lst["scopes"])
	}
	first := lst["tokens"].([]any)[0].(map[string]any)
	if n, _ := first["last_used"].(json.Number).Int64(); n <= 0 {
		t.Error(first)
	}
	if _, has := first["hash"]; has {
		t.Error(first)
	}
	if !ok(f.ask(t, "api_token_revoke", "pat@example.com", "id", info["id"])) {
		t.Error("not revoked")
	}
	if c := f.do(t, helper.Request{"op": "api_token_check", "token": tok}); ok(c) || c["code"] != "unauthorized" {
		t.Error(c)
	}
	// not active: no tokens
	if r := f.ask(t, "api_token_create", "gone@example.com", "name", "x", "scopes", []any{"read"}); ok(r) || r["code"] != nil {
		t.Error(r)
	}
	if a := f.last(); a[0] != "api-token" || !strings.HasPrefix(a[1], "revoke account=pat id=") {
		t.Error(a)
	}
}

func TestActAsIsRecorded(t *testing.T) {
	f := newFixture(t, apiPeople()...)
	tok := f.ask(t, "api_token_create", "alice@example.com", "name", "ops", "scopes", []any{"read", "admin"})["token"]
	c := f.do(t, helper.Request{"op": "api_token_check", "token": tok, "act_as": "pat@example.com", "what": "GET /copies"})
	if c["acting_as"].(map[string]any)["login"] != "pat@example.com" {
		t.Error(c)
	}
	found := false
	for _, l := range f.lines {
		found = found || l == "api as=pat@example.com op=GET /copies by=alice@example.com via token ops"
	}
	if !found {
		t.Error(f.lines)
	}
	acted := f.ask(t, "api_tokens", "pat@example.com")["acted"].([]any)[0].(map[string]any)
	if acted["by"] != "alice@example.com" || acted["what"] != "GET /copies" || acted["token"] != "ops" {
		t.Error(acted)
	}
	if c := f.do(t, helper.Request{"op": "api_token_check", "token": tok, "act_as": "bob@example.com"}); ok(c) || c["code"] != "forbidden" {
		t.Error(c)
	}
}

func TestOpModes(t *testing.T) {
	for name, want := range map[string]helper.Mode{"api_token_check": helper.Unlocked, "api_tokens": helper.Unlocked,
		"api_token_create": helper.Unlocked, "api_token_revoke": helper.Unlocked, "ssh_keys": helper.ReadOnly,
		"ssh_get": helper.ReadOnly, "ssh_key_add": helper.Changes, "ssh_key_remove": helper.Changes,
		"ssh_settings": helper.Changes, "ssh_remove": helper.Changes} {
		if m, ok := helper.ModeOf(name); !ok || m != want {
			t.Errorf("%s: %v", name, m)
		}
	}
}
