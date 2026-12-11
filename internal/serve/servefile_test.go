package serve

// tests/test_core.py's ServeFileTests: serving comes only from a repository's
// .tinyguy.toml or the plain rules (docs/REPO-CONFIG.md). (test_site_health is
// provision.site_health: the helper-sites unit's.)

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// repo makes a repository from {path: text} (kv pairs, in order).
func repo(t *testing.T, kv ...string) string {
	t.Helper()
	r := t.TempDir()
	for i := 0; i < len(kv); i += 2 {
		write(t, filepath.Join(r, kv[i]), kv[i+1])
	}
	return r
}

// xrepo is repo with its scripts executable.
func xrepo(t *testing.T, kv ...string) string {
	t.Helper()
	r := repo(t, kv...)
	scripts := map[string]bool{"up": true, "up.sh": true, "down": true, "down.sh": true, "migrate": true,
		"migrate.sh": true, "install": true, "install.sh": true, "composer": true}
	filepath.Walk(r, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			parent := filepath.Base(filepath.Dir(p))
			if scripts[info.Name()] || parent == "sh" || parent == "phinx" {
				os.Chmod(p, 0o755)
			}
		}
		return nil
	})
	return r
}

func eq(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("\n got %#v\nwant %#v", got, want)
	}
}

func services(kv ...any) *OMap[Service] {
	o := NewOMap[Service]()
	for i := 0; i < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1].(Service))
	}
	return o
}

func TestRule2ScriptsNextToACompose(t *testing.T) { // a web app with docker/ scripts
	r := Detect(xrepo(t, "docker/docker-compose.yml", "services: {}\n",
		"docker/up", "#!/bin/bash\n./sh/pull\ndocker compose --project-name webdev up -d\n",
		"docker/down", "#!/bin/bash\n",
		"docker/sh/pull", "doppler secrets download --project web --config dev --no-file\n"))
	eq(t, []any{r.Kind, r.Dir, r.Up, r.Down, r.ProjectName, r.Doppler},
		[]any{"scripts", "docker", "./up", "./down", "webdev", []string{"web/dev"}})
	contains(t, r.Source, "rule 2")
	r = Detect(xrepo(t, "docker-compose.yml", "services: {}\n", // a compose service with up.sh
		"up.sh", "exec doppler run \\\n  --project a --config dev_local \\\n  -- docker compose up \"$@\" -d\n"))
	eq(t, []any{r.Kind, r.Dir, r.Up, r.Down, r.Doppler}, []any{"scripts", ".", "./up.sh", "docker compose down", []string{"a/dev_local"}})
}

func TestMigrateScriptBesideUp(t *testing.T) {
	r := Detect(xrepo(t, "docker/docker-compose.yml", "services: {}\n", "docker/up", "#!/bin/bash\n",
		"docker/down", "#!/bin/bash\n", "docker/migrate", "#!/bin/bash\n"))
	eq(t, r.Migrate, "./migrate")
	r = Detect(xrepo(t, "compose.yaml", "services: {}\n", "migrate.sh", "#!/bin/bash\n"))
	eq(t, []string{r.Kind, r.Migrate}, []string{"compose", "./migrate.sh"})
	r = Detect(xrepo(t, "docker/docker-compose.yml", "services: {}\n", "docker/up", "#!/bin/bash\n",
		"docker/phinx/migrate", "#!/bin/bash\n")) // not beside up: not found
	eq(t, r.Migrate, "")
	r = Detect(xrepo(t, ".tinyguy.toml", "[serve]\nkind = \"compose\"\ncompose_files = [\"c.yml\"]\nmigrate = \"./phinx/migrate\"\n"))
	eq(t, r.Migrate, "./phinx/migrate")
}

func TestInstallScriptBesideUp(t *testing.T) {
	r := Detect(xrepo(t, "docker/docker-compose.yml", "services: {}\n", "docker/up", "#!/bin/bash\n",
		"docker/install", "#!/bin/bash\n./composer install\n"))
	eq(t, []string{r.Prepare, r.PrepareWhen}, []string{"./install", "always"})
	r = Detect(xrepo(t, "compose.yaml", "services: {}\n", "install.sh", "#!/bin/bash\n"))
	eq(t, []string{r.Kind, r.Prepare}, []string{"compose", "./install.sh"})
	eq(t, Detect(xrepo(t, "compose.yaml", "services: {}\n")).Prepare, "")
}

func TestComposerProject(t *testing.T) {
	base := []string{"docker/docker-compose.yml", "services: {}\n", "docker/up", "#!/bin/bash\n", "src/composer.json", "{}"}
	r := Detect(xrepo(t, append(base, "docker/composer", "#!/bin/bash\n")...)) // like web: its own wrapper
	eq(t, []string{r.Prepare, r.PrepareWhen}, []string{"./composer install --no-interaction", "missing:src/vendor"})
	r = Detect(xrepo(t, base...)) // no wrapper: the official image
	contains(t, r.Prepare, `"$PWD/../src":/app`)
	contains(t, r.Prepare, "composer:2 install")
	r = Detect(xrepo(t, append(base, "docker/install", "#!/bin/bash\n")...)) // an install script wins
	eq(t, r.Prepare, "./install")
}

func TestRule3ComposeOnly(t *testing.T) {
	r := Detect(xrepo(t, "compose.yaml", "services: {}\n"))
	eq(t, []any{r.Kind, r.Up, r.Down, r.ComposeFiles}, []any{"compose", "docker compose up -d", "docker compose down", []string{"compose.yaml"}})
}

func TestRule4DevScript(t *testing.T) {
	pj := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	r := Detect(xrepo(t, "src/package.json", pj(map[string]any{"scripts": map[string]any{"dev": "astro dev"},
		"dependencies": map[string]any{"astro": "5"}}), "src/package-lock.json", "{}"))
	eq(t, []string{r.Kind, r.Dir, r.Prepare, r.PrepareWhen}, []string{"command", "src", "npm ci", "missing:src/node_modules"})
	eq(t, r.Command, "npm run dev -- --port $PORT --host 127.0.0.1")
	r = Detect(xrepo(t, "package.json", pj(map[string]any{"scripts": map[string]any{"dev": "next dev"},
		"dependencies": map[string]any{"next": "15"}}), "pnpm-lock.yaml", ""))
	eq(t, []string{r.Prepare, r.Command}, []string{"pnpm install --frozen-lockfile", "pnpm run dev -p $PORT -H 127.0.0.1"})
}

func TestRule5NothingToRun(t *testing.T) {
	for _, files := range [][]string{{"package.json", `{"scripts": {"start": "expo start"}}`}, // like mobile-app-react
		{"README.md", "hi"}, {"src/main.go", "package main"}} {
		r := Detect(xrepo(t, files...))
		eq(t, r.Kind, "none")
		contains(t, r.Source, "rule 5")
	}
}

func TestTheFileWinsOverTheRules(t *testing.T) {
	r := Detect(xrepo(t, "docker-compose.yml", "services: {}\n", ".tinyguy.toml", "[serve]\nkind = \"command\"\ncommand = \"make dev\"\n"))
	eq(t, []string{r.Kind, r.Source}, []string{"command", ".tinyguy.toml"})
}

func TestSiteServiceRule(t *testing.T) {
	svc := services("api", Service{"", []int{8080}}, "edge", Service{"", []int{80}}, "db", Service{"", []int{5432}},
		"worker", Service{"", []int{}})
	eq(t, SiteService(svc, ""), "edge") // publishes 80
	svc = services("api", Service{"", []int{8080}}, "db", Service{"", []int{5432}}, "worker", Service{"", []int{}})
	eq(t, SiteService(svc, ""), "api")  // first by name that publishes
	eq(t, SiteService(svc, "db"), "db") // the file's choice
	eq(t, SiteService(services("w", Service{"", []int{}}), ""), "")
}

func TestScriptsKind(t *testing.T) { // the scripts example from the spec
	r := Detect(repo(t, ".tinyguy.toml", "[serve]\nkind = \"scripts\"\ndir = \"docker\"\nup = \"./up\"\ndown = \"./down\"\n"+
		"compose_files = [\"docker/docker-compose.yml\"]\nproject_name = \"webdev\"\n"+
		"site_service = \"web\"\nneeds = [\"docker\"]\ndoppler = [\"web/dev\"]\n"))
	eq(t, []string{r.Kind, r.Dir, r.Up, r.Down, r.SiteService, r.ProjectName}, []string{"scripts", "docker", "./up", "./down", "web", "webdev"})
	eq(t, r.Needs, []string{"docker", "doppler"}) // doppler implies the need
	eq(t, r.Doppler, []string{"web/dev"})
}

func TestCommandKindAndDefaults(t *testing.T) {
	r := Detect(repo(t, ".tinyguy.toml", "[serve]\nkind = \"command\"\ndir = \"src\"\nprepare = \"npm ci\"\n"+
		"command = \"npm run dev -- --port $PORT\"\nproxy_host = true\n"))
	eq(t, []any{r.Kind, r.PrepareWhen, r.ProxyHost}, []any{"command", "always", true})
	r = Detect(repo(t, ".tinyguy.toml", "[serve]\nkind = \"compose\"\ncompose_files = [\"c.yml\"]\nsite_service = \"nginx\"\n"))
	eq(t, []string{r.Up, r.Down}, []string{"docker compose up -d", "docker compose down"})
}

func TestMistakesAreRefusedNotGuessed(t *testing.T) {
	bad := map[string]string{
		"unknown key":             "kind = \"command\"\ncommand = \"x\"\ncomand = \"typo\"\n",
		"scripts without up":      "down = \"./down\"\ncompose_files = [\"c.yml\"]\n",
		"no compose file":         "up = \"./up\"\n",
		"bad health":              "command = \"x\"\nhealth = \"health\"\n",
		"bad kind":                "kind = \"magic\"\n",
		"command without command": "kind = \"command\"\n",
		"outside path":            "kind = \"compose\"\ncompose_files = [\"../c.yml\"]\nsite_service = \"w\"\n",
		"absolute dir":            "kind = \"command\"\ncommand = \"x\"\ndir = \"/etc\"\n",
		"wrong type":              "kind = \"command\"\ncommand = \"x\"\nproxy_host = \"yes\"\n",
		"bad need":                "kind = \"command\"\ncommand = \"x\"\nneeds = [\"magic\"]\n",
		"bad doppler":             "kind = \"command\"\ncommand = \"x\"\ndoppler = [\"nope\"]\n",
		"bad prepare_when":        "kind = \"command\"\ncommand = \"x\"\nprepare = \"y\"\nprepare_when = \"sometimes\"\n",
	}
	for name, body := range bad {
		r := Detect(repo(t, ".tinyguy.toml", "[serve]\n"+body))
		if r.Kind != "none" || !strings.HasPrefix(r.Source, ".tinyguy.toml:") {
			t.Errorf("%s: %q %q", name, r.Kind, r.Source)
		}
	}
	eq(t, Detect(repo(t, ".tinyguy.toml", "[other]\n")).Kind, "none")
	contains(t, Detect(repo(t, ".tinyguy.toml", "[serve\n")).Source, "doesn't parse")
}

func TestWorkedOut(t *testing.T) { // what a short file leaves to Tiny Guy
	r := Detect(repo(t, ".tinyguy.toml", "[serve]\nup = \"./up.sh\"\ndown = \"./down.sh\"\nprepare = \"./build\"\n"+
		"doppler = [\"a/dev\"]\nhealth = \"/api/health\"\n\n[links]\n\"/api/docs/\" = \"API docs\"\n"+
		"\"/admin/\" = \"Admin\"\n", "docker-compose.yml", "services: {}\n"))
	eq(t, []any{r.Kind, r.ComposeFiles, r.PrepareWhen, r.Health}, []any{"scripts", []string{"docker-compose.yml"}, "always", "/api/health"})
	eq(t, r.Needs, []string{"docker", "doppler"})
	eq(t, r.Links, [][]string{{"/api/docs/", "API docs"}, {"/admin/", "Admin"}}) // in the file's order
	r = Detect(repo(t, ".tinyguy.toml", "[serve]\ncommand = \"npm run dev\"\nprepare = \"npm ci\"\n", "package.json", "{}"))
	eq(t, []any{r.Kind, r.Needs, r.PrepareWhen}, []any{"command", []string{"node"}, "missing:node_modules"})
	r = Detect(repo(t, ".tinyguy.toml", "[serve]\nsite_service = \"web\"\n", "compose.yaml", "services: {}\n"))
	eq(t, []any{r.Kind, r.Up, r.ComposeFiles}, []any{"compose", "docker compose up -d", []string{"compose.yaml"}})
	shown := r.ToTOML()
	if strings.Contains(shown, "kind") || strings.Contains(shown, "compose_files") { // found, so not written
		t.Fatal(shown)
	}
	contains(t, shown, `health = "/"`) // standard: always offered
	// links work without [serve] too (the rules decide how it's served)
	r = Detect(repo(t, ".tinyguy.toml", "[links]\n\"/docs\" = \"Docs\"\n", "docker-compose.yml", "services: {}\n"))
	eq(t, []any{r.Kind, r.Links}, []any{"compose", [][]string{{"/docs", "Docs"}}})
	// a [serve] with only health / notes: the rules still decide how it runs
	r = Detect(repo(t, ".tinyguy.toml", "[serve]\nhealth = \"/healthz\"\nnotes = [\"hi\"]\n", "compose.yml", "services: {}\n"))
	eq(t, []any{r.Kind, r.Source, r.Health, r.Notes}, []any{"compose", "rule 3: compose.yml", "/healthz", []string{"hi"}})
	eq(t, Detect(repo(t, ".tinyguy.toml", "[serve]\nhealth = \"nope\"\n", "compose.yml", "x")).Kind, "none")
	for _, bad := range []string{"[links]\n\"docs\" = \"x\"\n", "[links]\n\"/x\" = \"\"\n", "[links]\n\"/x\" = 3\n"} {
		if k := Detect(repo(t, ".tinyguy.toml", bad)).Kind; k != "none" {
			t.Error(bad)
		}
	}
}

func TestShownFileRoundTrips(t *testing.T) {
	r := Detect(repo(t, ".tinyguy.toml", "[serve]\nkind = \"command\"\ncommand = \"make dev PORT=$PORT\"\n"))
	again := Detect(repo(t, ".tinyguy.toml", r.ToTOML()))
	eq(t, []string{again.Kind, again.Command}, []string{r.Kind, r.Command})
}

func TestPortsAndOverride(t *testing.T) {
	svc := services("web", Service{"nginx", []int{80}}, "db_app", Service{"dbapp", []int{3306}}, "php", Service{"php", []int{}})
	site := SiteService(svc, "web")
	eq(t, site, "web")
	eq(t, SiteService(svc, "nope"), "") // the file's name, or nothing
	plan := PortPlan(svc, site, 20000)
	eq(t, plan, []PortMap{{"web", 80, 20000}, {"db_app", 3306, 20001}})
	y := OverrideYAML(plan, nil, true)
	contains(t, y, "ports: !override\n      - \"127.0.0.1:20000:80\"")
	if strings.Contains(y, "php") {
		t.Fatal(y)
	}
	y = OverrideYAML(plan, svc, true) // container names reset, php too
	contains(t, y, "  php:\n    container_name: !reset null\n")
	contains(t, y, "  web:\n    container_name: !reset null\n    ports: !override\n      - \"127.0.0.1:20000:80\"")
}

func TestSiteNamesFitDNS(t *testing.T) {
	eq(t, HostLabel("web", "alice"), "web-alice")
	long := HostLabel("web-PROJ-116-remove-old-card-payment-form-registration-code-path", "alice")
	if len(long) > 63 || !strings.HasSuffix(long, "-alice") || !strings.HasPrefix(long, "web-proj-116") {
		t.Fatal(long)
	}
	if long == HostLabel("web-PROJ-116-remove-old-card-payment-form-registration-code-path-2", "alice") {
		t.Fatal("same label")
	}
}
