package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func base() map[string]any {
	return map[string]any{
		"domain": "example.com",
		"project": []map[string]any{
			{"name": "app.example", "repo": "owner/app.example", "label": "App"},
			{"name": "static-site", "repo": "owner/static-site"},
		},
	}
}

func mustParse(t *testing.T, raw map[string]any) *Config {
	t.Helper()
	c, err := Parse(raw, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTemplateConfigLoads(t *testing.T) {
	c, err := LoadWith(LoadOptions{Path: TemplateConfig})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Catalog) != 0 || c.AdminAccount != "tinyguy" || c.DashboardFQDN() != "tinyguy.example.com" {
		t.Fatalf("%+v", c)
	}
}

func TestDashboardHost(t *testing.T) {
	c := mustParse(t, base())
	if c.DashboardFQDN() != "tinyguy.example.com" || !c.DashboardInWildcard() {
		t.Fatal("default dashboard name")
	}
	c = mustParse(t, map[string]any{"domain": "tinyguy.example.com", "dashboard_host": "tinyguy.example.com"})
	if c.DashboardFQDN() != "tinyguy.example.com" || c.DashboardInWildcard() {
		t.Fatal("own name")
	}
	if mustParse(t, map[string]any{"domain": "a.com", "dashboard_host": "x.y.a.com"}).DashboardInWildcard() {
		t.Fatal("two levels down")
	}
	if _, err := Parse(map[string]any{"domain": "a.com", "dashboard_host": "Bad Name"}, nil, nil); !IsError(err) {
		t.Fatal("bad name accepted")
	}
}

func TestConfigPathSelection(t *testing.T) {
	d := t.TempDir()
	mf, mc, cdir := filepath.Join(d, "machine"), filepath.Join(d, "config.toml"), filepath.Join(d, "config")
	os.Mkdir(cdir, 0o755)
	t.Setenv("TINYGUY_CONFIG", "")
	oldDir, oldDefault := ConfigDir, DefaultConfig
	ConfigDir, DefaultConfig = cdir, filepath.Join(cdir, "projects.toml")
	defer func() { ConfigDir, DefaultConfig = oldDir, oldDefault }()
	if _, err := Path(mf, mc); err == nil || !strings.Contains(err.Error(), "TEMPLATE.toml.example") {
		t.Fatal("no config at all:", err)
	}
	os.WriteFile(DefaultConfig, []byte("domain = \"example.com\"\n"), 0o644)
	if p, _ := Path(mf, mc); p != DefaultConfig {
		t.Fatal("default", p)
	}
	os.WriteFile(mc, []byte("domain = \"example.com\"\n"), 0o644)
	if p, _ := Path(mf, mc); p != mc {
		t.Fatal("machine config first", p)
	}
	os.Remove(mc)
	os.WriteFile(filepath.Join(cdir, "office.toml"), []byte("domain = \"example.com\"\n"), 0o644)
	os.WriteFile(mf, []byte("office\n"), 0o644)
	if p, _ := Path(mf, mc); p != filepath.Join(cdir, "office.toml") {
		t.Fatal("machine file", p)
	}
	for _, wrong := range []string{"../etc/passwd\n", "nosuchmachine\n"} {
		os.WriteFile(mf, []byte(wrong), 0o644)
		if _, err := Path(mf, mc); !IsError(err) {
			t.Fatal("accepted", wrong)
		}
	}
	t.Setenv("TINYGUY_CONFIG", "/x/y.toml")
	if p, _ := Path(mf, mc); p != "/x/y.toml" {
		t.Fatal("env wins", p)
	}
}

func TestParseOK(t *testing.T) {
	c := mustParse(t, base())
	if got := []string{c.Catalog[0].Repo, c.Catalog[1].Repo}; !reflect.DeepEqual(got, []string{"owner/app.example", "owner/static-site"}) {
		t.Fatal(got)
	}
	e := c.CatalogEntryFor("OWNER/app.example", false)
	if e.Label != "App" || e.Branch != "" || !e.ReadOnly() || e.Removed() {
		t.Fatalf("%+v", e)
	}
	if c.CatalogEntryFor("owner/static-site", false).Label != "static-site" {
		t.Fatal("label default")
	}
	ps, _ := parseProjects(base()["project"])
	if ps[0].TmuxSession() != "claude-app_example" || ps[0].GitHub() != "https://github.com/owner/app.example" ||
		filepath.Base(ps[0].Path()) != "app.example" {
		t.Fatalf("%+v", ps[0])
	}
}

func TestRejections(t *testing.T) {
	cases := map[string]func(r map[string]any){
		"path in name":   func(r map[string]any) { r["project"].([]map[string]any)[0]["name"] = "../etc" },
		"space in name":  func(r map[string]any) { r["project"].([]map[string]any)[0]["name"] = "a b" },
		"duplicate name": func(r map[string]any) { r["project"].([]map[string]any)[1]["name"] = "app.example" },
		"bad repo":       func(r map[string]any) { r["project"].([]map[string]any)[0]["repo"] = "nope" },
		"bad branch":     func(r map[string]any) { r["project"].([]map[string]any)[0]["branch"] = "a..b" },
		"bad domain":     func(r map[string]any) { r["domain"] = "not a domain" },
	}
	for name, mutate := range cases {
		raw := base()
		mutate(raw)
		if _, err := Parse(raw, nil, nil); !IsError(err) {
			t.Error(name, "accepted")
		}
	}
}

func TestOldMachineSiteKeysAreIgnored(t *testing.T) {
	raw := base()
	raw["users"] = true
	p0 := raw["project"].([]map[string]any)[0]
	for k, v := range map[string]any{"host": "App Bad", "upstream": "0.0.0.0:80", "static": "../x",
		"env": map[string]any{"RC_DIR": "/"}, "build": "a\nb", "built": "/etc", "run": "x", "proxy_host": "yes"} {
		p0[k] = v
	}
	mustParse(t, raw)
	ps, err := parseProjects(raw["project"])
	if err != nil || ps[0].Name != "app.example" || ps[0].Label != "App" {
		t.Fatal(ps, err)
	}
}

func TestBranchAndSourceRules(t *testing.T) {
	for b, ok := range map[string]bool{"main": true, "feature/x": true, "-x": false, "a..b": false, "a//b": false,
		"a@{b": false, "x.lock": false, "x/": false, "x.": false, "a b": false} {
		if BranchOK(b) != ok {
			t.Error("branch", b)
		}
	}
	for s, want := range map[string]string{
		"https://GitHub.com/o/plugins.git/": "https://github.com/o/plugins",
		"file:///srv/plugins/":              "file:///srv/plugins",
	} {
		if got, err := NormalizeSource(s); err != nil || got != want {
			t.Error(s, got, err)
		}
	}
	for _, s := range []string{"https://github.com/o/../x", "ssh://x/y", "https://github.com", "file:///a/./b", "ext::sh"} {
		if _, err := NormalizeSource(s); err == nil {
			t.Error("accepted", s)
		}
	}
}

func TestAgentsTable(t *testing.T) {
	a, err := ParseAgents(map[string]any{"gemini": true, "gemini_version": "0.1", "codex_version": "1.2.3"})
	if err != nil || !a.Agy || a.CodexVersion != "1.2.3" || !reflect.DeepEqual(a.Legacy, []string{"gemini", "gemini_version"}) {
		t.Fatalf("%+v %v", a, err)
	}
	if AgentsTOML(a) != "codex = false\ngrok = false\nagy = true\nauto_update = false\ncodex_version = \"1.2.3\"\n" {
		t.Fatalf("%q", AgentsTOML(a))
	}
	if _, err := ParseAgents(map[string]any{"gemini": true, "agy": false}); err == nil {
		t.Fatal("gemini with agy")
	}
	if _, err := ParseAgents(map[string]any{"codex": "yes"}); err == nil {
		t.Fatal("not a bool")
	}
	if _, err := ParseAgents(map[string]any{"nope": true}); err == nil || !strings.Contains(err.Error(), "unknown key(s) nope") {
		t.Fatal(err)
	}
	text := "domain = \"example.com\"\n\n[agents] # mine\ngemini = true\n"
	out, ok, err := MigrateAgentsText(text)
	if err != nil || !ok || out != "domain = \"example.com\"\n\n[agents] # mine\n"+AgentsTOML(DefaultAgentsWith(func(a *AgentsConfig) { a.Agy = true })) {
		t.Fatalf("%q %v %v", out, ok, err)
	}
}

func DefaultAgentsWith(f func(*AgentsConfig)) AgentsConfig {
	a := DefaultAgents()
	f(&a)
	return a
}

func TestRebootAndUpgradeAndPlugins(t *testing.T) {
	if r, err := ParseReboot(nil); err != nil || r != DefaultReboot() {
		t.Fatal(r, err)
	}
	if _, err := ParseReboot(map[string]any{"time": "24:00"}); err == nil {
		t.Fatal("bad time")
	}
	if RebootTOML(RebootConfig{false, "mon", "03:30"}) != "auto = false\nday = \"mon\"\ntime = \"03:30\"\n" {
		t.Fatal("reboot toml")
	}
	if u, err := ParseUpgrade(map[string]any{"channel": "main", "auto": true}); err != nil || u != (Upgrade{"main", true}) {
		t.Fatal(u, err)
	}
	if _, err := ParseUpgrade(map[string]any{"x": 1}); err == nil {
		t.Fatal("unknown upgrade key")
	}
	p, err := ParsePlugins(map[string]any{"on": []any{"a-b", "a-b"}})
	if err != nil || !reflect.DeepEqual(p.On, []string{"a-b"}) || !reflect.DeepEqual(p.Sources, []string{BuiltinPluginSource}) {
		t.Fatal(p, err)
	}
	if PluginsTOML(p) != "sources = [\"https://github.com/treehousetim/tinyguy-plugins\"]\non = [\"a-b\"]\n" {
		t.Fatal(PluginsTOML(p))
	}
	if _, err := ParsePlugins(map[string]any{"sources": []any{"https://x.example.com/a", "https://X.example.com/a.git"}}); err == nil {
		t.Fatal("one source twice")
	}
}

func TestDNSTable(t *testing.T) {
	if d, err := ParseDNS(nil); err != nil || d.Provider != "digitalocean" {
		t.Fatal(d, err)
	}
	d, err := ParseDNS(map[string]any{"caddy_module": "github.com/caddy-dns/desec@v1.1.0", "caddy_dns": "desec {\n token x\n}\n"})
	if err != nil || d.Provider != "manual" || d.CaddyDNS != "desec {\n token x\n}" {
		t.Fatal(d, err)
	}
	for _, raw := range []map[string]any{{"provider": "manual"}, {"provider": "nope"}, {"caddy_module": "x"},
		{"caddy_module": "github.com/a/b", "caddy_dns": "x {"}, {"provider": "cloudflare", "caddy_module": "github.com/a/b", "caddy_dns": "x"}} {
		if _, err := ParseDNS(raw); err == nil {
			t.Error("accepted", raw)
		}
	}
}

func TestReplaceTable(t *testing.T) {
	const nw = "provider = \"cloudflare\"\n"
	text := "# My machine\ndomain = \"example.com\"\n\n[upgrade]\nauto = true  # nightly\n"
	out, err := ReplaceTable(text, "dns", nw)
	if err != nil || !strings.HasPrefix(out, text) || !strings.HasSuffix(out, "\n\n[dns]\n"+nw) {
		t.Fatalf("%q %v", out, err)
	}
	text = "domain = \"example.com\"\n\n# Who serves DNS\n[dns]  # see README\n# the old one:\n" +
		"provider = \"digitalocean\"\n\n# Upgrades\n[upgrade]\nchannel = \"main\"\n"
	out, _ = ReplaceTable(text, "dns", nw)
	if out != strings.Replace(text, "provider = \"digitalocean\"", "provider = \"cloudflare\"", 1) {
		t.Fatalf("%q", out)
	}
	text = "domain = \"example.com\"\n[[project]]\nname = \"a\"\nrepo = \"o/a\"\n[dns]\nprovider = \"manual\"\n" +
		"caddy_module = \"github.com/caddy-dns/desec@v1.1.0\"\ncaddy_dns = \"\"\"desec {\n[upgrade]\n" +
		"  token {env.DESEC_TOKEN}\n}\"\"\""
	out, _ = ReplaceTable(text, "dns", nw)
	if out != "domain = \"example.com\"\n[[project]]\nname = \"a\"\nrepo = \"o/a\"\n[dns]\n"+nw {
		t.Fatalf("%q", out)
	}
	text = "domain = \"x.org\"\nlist = [\n  \"[dns]\",\n]\n[dns]\n# later\n[upgrade]\n"
	out, _ = ReplaceTable(text, "dns", nw)
	if out != "domain = \"x.org\"\nlist = [\n  \"[dns]\",\n]\n[dns]\n"+nw+"# later\n[upgrade]\n" {
		t.Fatalf("%q", out)
	}
	for _, bad := range []string{"dns.provider = \"gandi\"\n", "dns = { provider = \"gandi\" }\n", "[dns]\na = 1\n[dns]\nb = 2\n"} {
		if _, err := ReplaceTable(bad, "dns", nw); !IsError(err) {
			t.Error("accepted", bad, err)
		}
	}
}

type catalogFixture struct {
	dir, cd string
}

func newCatalog(t *testing.T) catalogFixture {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "base.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n"), 0o644)
	return catalogFixture{d, filepath.Join(d, "catalog.d")}
}

func (f catalogFixture) load(t *testing.T) (*Config, error) {
	return LoadWith(LoadOptions{Path: filepath.Join(f.dir, "base.toml"), CatalogD: f.cd})
}

func (f catalogFixture) write(t *testing.T, e CatalogEntry) {
	if err := WriteFile(CatalogFile(e.Repo, f.cd), CatalogTOML(e), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogEntriesFromFiles(t *testing.T) {
	f := newCatalog(t)
	f.write(t, CatalogEntry{Repo: "Example-Org/Web", Label: "Web app", AddedBy: "alice@example.com", Added: 5})
	f.write(t, CatalogEntry{Repo: "o/old", Label: "Old", Branch: "main", AddedBy: "alice@example.com", RemovedAt: 9, RemovedBy: "bob@x"})
	st, err := os.Stat(filepath.Join(f.cd, "example-org__web.toml"))
	if err != nil || st.Mode().Perm() != 0o644 {
		t.Fatal("one file per repository, in lower case, 644", err)
	}
	c, err := f.load(t)
	if err != nil {
		t.Fatal(err)
	}
	e := c.CatalogEntryFor("example-org/WEB", false)
	if e.Repo != "Example-Org/Web" || e.Label != "Web app" || e.AddedBy != "alice@example.com" || e.Added != 5 || e.ReadOnly() {
		t.Fatalf("%+v", e)
	}
	if c.CatalogEntryFor("o/old", false) != nil {
		t.Fatal("a removed entry isn't offered")
	}
	old := c.CatalogEntryFor("o/old", true)
	if !old.Removed() || old.RemovedBy != "bob@x" || old.Branch != "main" {
		t.Fatalf("%+v", old)
	}
	if !reflect.DeepEqual(c.CatalogRepos(), []string{"Example-Org/Web"}) {
		t.Fatal(c.CatalogRepos())
	}
	// An explicit path alone ignores the machine's catalog.
	c, _ = LoadWith(LoadOptions{Path: filepath.Join(f.dir, "base.toml")})
	if len(c.Catalog) != 0 {
		t.Fatal("explicit path read the catalog")
	}
}

func TestTheConfigAndTheFiles(t *testing.T) {
	f := newCatalog(t)
	os.WriteFile(filepath.Join(f.dir, "base.toml"), []byte("domain = \"example.com\"\n[[project]]\nname = \"web\"\nrepo = \"O/web\"\n"+
		"label = \"Config label\"\n[[project]]\nname = \"api\"\nrepo = \"O/api\"\n"), 0o644)
	f.write(t, CatalogEntry{Repo: "o/WEB", Label: "File label"})
	c, err := f.load(t)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range c.Catalog {
		got = append(got, e.Repo+"|"+e.Label+"|"+map[bool]string{true: "ro", false: "rw"}[e.ReadOnly()])
	}
	if !reflect.DeepEqual(got, []string{"o/WEB|File label|rw", "O/api|api|ro"}) {
		t.Fatal(got)
	}
}

func TestCatalogFromProjects(t *testing.T) {
	P := func(name, repo, label, branch string) Project {
		return Project{Name: name, Repo: repo, Label: label, Branch: branch}
	}
	es := CatalogFromProjects([]Project{P("web-x", "O/web", "Web X", "x"), P("web", "O/web", "Web app", ""),
		P("web-2", "o/WEB", "Web 2", ""), P("api-m", "O/api", "API", "main"), P("api-m2", "O/api", "API 2", "main"),
		P("m", "O/m", "M1", "a"), P("m2", "O/m", "M2", "b")}, "")
	var got []string
	for _, e := range es {
		got = append(got, e.Repo+"|"+e.Label+"|"+e.Branch)
	}
	if !reflect.DeepEqual(got, []string{"O/web|Web app|", "O/api|api|main", "O/m|m|"}) {
		t.Fatal(got)
	}
}

func TestBadCatalogFilesAreRefused(t *testing.T) {
	f := newCatalog(t)
	os.MkdirAll(f.cd, 0o755)
	for _, body := range []string{"repo = \"nope\"\n", "repo = \"O/x\"\nbranch = \"a..b\"\n", "repo = \"O/x\"\nremoved_at = \"soon\"\n", "repo = = broken"} {
		os.WriteFile(filepath.Join(f.cd, "o__x.toml"), []byte(body), 0o644)
		if _, err := f.load(t); !IsError(err) {
			t.Error("accepted", body, err)
		}
	}
	os.WriteFile(filepath.Join(f.cd, "o__x.toml"), []byte("repo = \"O/x\"\nlater_key = 1\n"), 0o644)
	c, err := f.load(t)
	if err != nil || c.CatalogEntryFor("O/x", false).Label != "x" {
		t.Fatal("a later release's key", err)
	}
}

func TestGroupsFromWorkspaces(t *testing.T) {
	raw := map[string]any{"domain": "example.com",
		"project":   []map[string]any{{"name": "a", "repo": "O/A"}, {"name": "b", "repo": "O/b"}, {"name": "c", "repo": "o/a"}},
		"workspace": []map[string]any{{"name": "shop", "projects": []any{"a", "b", "c"}, "label": "Shop"}}}
	c := mustParse(t, raw)
	if g := c.CatalogGroupFor("shop"); g == nil || !reflect.DeepEqual(g.Repos, []string{"O/b", "O/A"}) || g.Label != "Shop" {
		t.Fatalf("%+v", g)
	}
}

const removeText = "# My machine\ndomain = \"example.com\"\nadmin_account = \"tinyguy\"\n\n[agents]\ncodex = true # on\n\n" +
	"# the repositories\n[[project]]\nname = \"web\"   # the web\nrepo = \"Org/web\"\nlabel = \"\"\"Web\napp\"\"\"\n\n" +
	"[project.env]\nOLD = \"1\"\n\n[[project]]\nname = \"api\"\nrepo = \"Org/api\"\nenv = { A = \"1\" }\n\n" +
	"[reboot]\nauto = false\n\n[[workspace]]\nname = \"shop\"\nprojects = [\"web\",\n  \"api\"]\n# trailing note\n"

func TestMigrateCatalog(t *testing.T) {
	d := t.TempDir()
	conf, cd, cgd := filepath.Join(d, "config.toml"), filepath.Join(d, "catalog.d"), filepath.Join(d, "catalog-groups.d")
	os.WriteFile(conf, []byte(removeText), 0o644)
	note, err := MigrateCatalog(conf, true, cd, cgd)
	if err != nil || !strings.Contains(note, "not in the catalog yet: Org/web, Org/api, group shop") {
		t.Fatal(note, err)
	}
	if _, err := MigrateCatalog(conf, false, cd, cgd); err == nil || !strings.Contains(err.Error(), "not in the catalog yet") {
		t.Fatal(err)
	}
	for _, repo := range []string{"org/WEB", "Org/api"} {
		WriteFile(CatalogFile(repo, cd), CatalogTOML(CatalogEntry{Repo: repo, Label: "x"}), 0o644)
	}
	WriteFile(CatalogGroupFile("shop", cgd), CatalogGroupTOML(CatalogGroup{Name: "shop", Label: "Shop", Repos: []string{"Org/web"}}), 0o644)
	if note, _ := MigrateCatalog(conf, true, cd, cgd); !strings.Contains(note, "would remove") {
		t.Fatal(note)
	}
	if note, err := MigrateCatalog(conf, false, cd, cgd); err != nil || !strings.Contains(note, "removed [[project]] and [[workspace]]") {
		t.Fatal(note, err)
	}
	b, _ := os.ReadFile(conf)
	want := "# My machine\ndomain = \"example.com\"\nadmin_account = \"tinyguy\"\n\n[agents]\ncodex = true # on\n\n" +
		"# the repositories\n\n\n\n[reboot]\nauto = false\n\n# trailing note\n"
	if string(b) != want {
		t.Fatalf("%q", b)
	}
	bak, _ := os.ReadFile(conf + ".lists.bak")
	st, _ := os.Stat(conf + ".lists.bak")
	if string(bak) != removeText || st.Mode().Perm() != 0o600 {
		t.Fatal("backup")
	}
	if note, err := MigrateCatalog(conf, false, cd, cgd); note != "" || err != nil {
		t.Fatal("again:", note, err)
	}
}
