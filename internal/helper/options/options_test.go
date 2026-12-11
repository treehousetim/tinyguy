package options

// tests/test_core.py's OptionTests: the helper's half (options_set, options_get,
// write_options_env) and effective_options' precedence. The option rules and
// declared_options are the serve section's (internal/serve).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	acc := filepath.Join(testenv.Root, "passwd")
	os.WriteFile(acc, []byte("bob:x:1002:1002::/home/bob:/bin/bash\nalice:x:1003:1003::/home/alice:/bin/bash\n"), 0o644)
	pwd.PasswdFile = acc
	code := m.Run()
	done()
	os.Exit(code)
}

var originRE = regexp.MustCompile(`github\.com[:/]([A-Za-z0-9-]+/[A-Za-z0-9._-]+?)(?:\.git)?\s*$`)

// u_copy_facts (the serve section's), answered from the test's copies: the origin from
// .git/config, the branch from .git/HEAD, and what their .tinyguy.toml declares
// ([options.PHP_DEPRECATIONS] choices on/off, default on; [options.NODE_OPTIONS], which
// declared_options refuses).
func fakeRunAs(t *testing.T) {
	old := person.RunAs
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		if fn != "provision.u_copy_facts" {
			return person.Inline(unix, fn, args, timeout)
		}
		c := args[0].(string)
		if st, err := os.Stat(filepath.Join(c, ".git")); err != nil || !st.IsDir() {
			return json.Marshal(map[string]any{"git": false})
		}
		repo := ""
		if b, err := os.ReadFile(filepath.Join(c, ".git", "config")); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if m := originRE.FindStringSubmatch(line); m != nil {
					repo = m[1]
				}
			}
		}
		head, _ := os.ReadFile(filepath.Join(c, ".git", "HEAD"))
		branch := strings.TrimPrefix(strings.TrimSpace(string(head)), "ref: refs/heads/")
		return json.Marshal(pyjson.NewOrdered("git", true, "repo", repo, "branch", branch,
			"declared", pyjson.NewOrdered("PHP_DEPRECATIONS", pyjson.NewOrdered("label", "PHP_DEPRECATIONS", "help", "",
				"type", "choice", "choices", []string{"on", "off"}, "default", "on", "restart", "")),
			"error", "options.NODE_OPTIONS: changes how programs start (a loader, hook or tool setting): not an option (set it in [env])"))
	}
	t.Cleanup(func() { person.RunAs = old })
}

func TestPrecedence(t *testing.T) {
	declared := map[string]any{"A": map[string]any{"default": "on"}, "B": map[string]any{"default": "1"}}
	eff := effectiveOptions([]string{"A", "B"}, declared, []level{{"repository", map[string]any{"A": "off", "FREE": "x"}},
		{"branch PROJ-297", map[string]any{"A": "on"}}, {"copy", map[string]any{"B": "2"}}})
	get := func(k string) effective {
		v, _ := eff.Get(k)
		return *v.(*effective)
	}
	if get("A") != (effective{"on", "branch PROJ-297"}) || get("B") != (effective{"2", "copy"}) {
		t.Fatal(get("A"), get("B"))
	}
	if get("FREE").Source != "repository" { // undeclared names work too
		t.Fatal(get("FREE"))
	}
}

func TestSetAndClear(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n"), 0o644)
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: "bob@example.com", Unix: "bob", Role: "member", Status: "active"},
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	ld := filepath.Join(root, "lists")
	homes := map[string]string{}
	for _, who := range []string{"bob", "alice"} { // each has their own web, a copy of O/web
		if _, err := lists.Save(lists.PersonalList{Unix: who, Copies: []config.Project{{Name: "web", Repo: "O/web", Label: "web"}}}, ld); err != nil {
			t.Fatal(err)
		}
		c := filepath.Join(root, who, "projects", "web")
		os.MkdirAll(filepath.Join(c, ".git"), 0o755)
		os.WriteFile(filepath.Join(c, ".git", "HEAD"), []byte("ref: refs/heads/PROJ-297\n"), 0o644)
		os.WriteFile(filepath.Join(c, ".git", "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/O/web.git\n"), 0o644)
		homes[who] = filepath.Join(root, who)
	}
	oldDB := OptionsDB
	OptionsDB = filepath.Join(root, "options.json")
	var audits []string
	restore := audit.Capture(func(line string) { audits = append(audits, line) })
	t.Cleanup(func() { OptionsDB = oldDB; restore() })
	fakeRunAs(t)
	h := helper.New()
	mt := filepath.Join(root, "m.toml")
	h.LoadConfig = func() (*config.Config, error) { return config.LoadWith(config.LoadOptions{Path: mt}) }
	h.RegistryPath, h.ListsDir, h.CatalogD = reg.Path, ld, filepath.Join(root, "catalog.d")
	h.HomeOf = func(unix string) (string, error) { return filepath.Join(root, unix), nil }

	set := func(who string, kw map[string]any) error {
		req := helper.Request{"op": "options_set", "login": who + "@example.com", "name": "web"}
		for k, v := range kw {
			req[k] = v
		}
		_, err := h.Handle(req)
		return err
	}
	mustSet := func(who string, kw map[string]any) {
		t.Helper()
		if err := set(who, kw); err != nil {
			t.Fatal(kw, err)
		}
	}
	refusedSet := func(who string, kw map[string]any) {
		t.Helper()
		if _, ok := refused.As(set(who, kw)); !ok {
			t.Fatal("want a refusal", who, kw)
		}
	}
	env := func(who string) string {
		b, _ := os.ReadFile(filepath.Join(homes[who], ".config/tinyguy/serve/web/options.env"))
		return string(b)
	}
	for _, bad := range []map[string]any{{"level": "everyone", "key": "A"}, {"level": "copy", "key": "PORT"},
		{"level": "copy", "key": "A", "value": "x\ny"},
		{"level": "copy", "key": "NODE_OPTIONS", "value": "--require /tmp/x.js"},
		{"level": "copy", "key": "PROMPT_COMMAND"}, {"level": "copy", "key": "GIT_CONFIG_COUNT"}} {
		kw := map[string]any{"value": "1"}
		for k, v := range bad {
			kw[k] = v
		}
		refusedSet("bob", kw)
	}
	// your own copy: any allowed name, declared or not
	mustSet("bob", map[string]any{"level": "copy", "key": "PHP_DEPRECATIONS", "value": "off"})
	mustSet("bob", map[string]any{"level": "copy", "key": "FREE", "value": "secret-value"})
	if !strings.Contains(env("bob"), "FREE=secret-value") {
		t.Fatal(env("bob"))
	}
	mustSet("bob", map[string]any{"level": "copy", "key": "COMPOSE_PROFILES", "value": "search"}) // the one COMPOSE_ name
	if !strings.Contains(env("bob"), "COMPOSE_PROFILES=search") {
		t.Fatal(env("bob"))
	}
	for _, name := range []string{"COMPOSE_FILE", "COMPOSE_PROJECT_NAME"} {
		refusedSet("bob", map[string]any{"level": "copy", "key": name, "value": "x"})
	}
	mustSet("bob", map[string]any{"level": "copy", "key": "COMPOSE_PROFILES", "value": nil})
	if strings.Contains(strings.Join(audits, "\n"), "secret-value") {
		t.Fatal("values aren't logged, only keys")
	}
	// everyone's copies (repository, branch): a member who didn't add the project can't
	for _, lvl := range []string{"repo", "branch"} {
		refusedSet("bob", map[string]any{"level": lvl, "key": "PHP_DEPRECATIONS", "value": "off"})
	}
	// an admin can, for declared names only
	refusedSet("alice", map[string]any{"level": "repo", "key": "FREE", "value": "1"})
	mustSet("alice", map[string]any{"level": "branch", "key": "PHP_DEPRECATIONS", "value": "off"})
	if !strings.Contains(env("bob"), "PHP_DEPRECATIONS=off") { // bob's copy is on that branch too
		t.Fatal(env("bob"))
	}
	if strings.Contains(env("bob"), "NODE_OPTIONS") { // declared, but never an option
		t.Fatal(env("bob"))
	}
	// a list entry for O/web whose folder is a clone of another repository gets none of
	// O/web's repository or branch values; its own copy values still apply
	mustSet("bob", map[string]any{"level": "copy", "key": "PHP_DEPRECATIONS", "value": nil})
	if !strings.Contains(env("bob"), "PHP_DEPRECATIONS=off") { // alice's branch value
		t.Fatal(env("bob"))
	}
	bobGit := filepath.Join(homes["bob"], "projects/web/.git/config")
	os.WriteFile(bobGit, []byte("[remote \"origin\"]\n\turl = https://github.com/other/thing\n"), 0o644)
	bob := &users.User{Login: "bob@example.com", Unix: "bob", Role: "member", Status: "active"}
	l, _ := lists.Load("bob", ld)
	p, _ := l.Copy("web")
	if _, err := WriteOptionsEnv(h, bob, p, filepath.Join(homes["bob"], "projects/web"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(env("bob"), "PHP_DEPRECATIONS=off") || !strings.Contains(env("bob"), "FREE=secret-value") {
		t.Fatal(env("bob"))
	}
	os.WriteFile(bobGit, []byte("[remote \"origin\"]\n\turl = https://github.com/o/WEB.git\n"), 0o644) // its spelling: either
	if _, err := WriteOptionsEnv(h, bob, p, filepath.Join(homes["bob"], "projects/web"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env("bob"), "PHP_DEPRECATIONS=off") {
		t.Fatal(env("bob"))
	}
	// the copy must be a clone of the project's repository
	os.WriteFile(filepath.Join(homes["alice"], "projects/web/.git/config"), []byte("[remote \"origin\"]\n\turl = https://github.com/evil/x\n"), 0o644)
	refusedSet("alice", map[string]any{"level": "repo", "key": "PHP_DEPRECATIONS", "value": "on"})
	mustSet("bob", map[string]any{"level": "copy", "key": "PHP_DEPRECATIONS", "value": nil})
	resp, err := h.Handle(helper.Request{"op": "options_get", "login": "bob@example.com", "name": "web"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	json.Unmarshal(pyjson.MustDumps(resp, pyjson.Default), &got)
	levels := got["levels"].(map[string]any)
	if len(levels) != 3 || levels["repo"] == nil { // the names the dashboard uses
		t.Fatal(levels)
	}
	if !reflect.DeepEqual(levels["branch"], map[string]any{"PHP_DEPRECATIONS": "off"}) ||
		!reflect.DeepEqual(levels["copy"], map[string]any{"FREE": "secret-value"}) {
		t.Fatal(levels)
	}
	if got["may_set_shared"] != false {
		t.Fatal(got)
	}
	if _, ok := got["declared"].(map[string]any)["NODE_OPTIONS"]; ok {
		t.Fatal(got["declared"])
	}
	if !strings.Contains(got["error"].(string), "options.NODE_OPTIONS") {
		t.Fatal(got["error"])
	}
	// adding the project (again, under another name) doesn't make a member able to set
	// values that reach everyone's copies of the repository
	added := p
	added.Origin = "github"
	if maySetShared(bob, added) {
		t.Fatal("a member")
	}
}
