package serve

// tests/test_core.py's SeedTests: seed, reset and [seed_files] (docs/REPO-CONFIG.md, Seed
// data): the runner's side.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const seedFile = "[serve]\nup = \"./up\"\nmigrate = \"./migrate\"\nseed = \"./seed\"\nreset = \"./reset\"\n\n" +
	"[seed_files]\n\"accounts.sql.gz\" = \"Anonymized accounts\"\n"

type seedEnv struct{ home, seedRoot string }

func newSeedEnv(t *testing.T) *seedEnv {
	d := t.TempDir()
	s := &seedEnv{home: filepath.Join(d, "home"), seedRoot: filepath.Join(d, "seed")}
	old := SeedRoot
	SeedRoot = s.seedRoot
	t.Cleanup(func() { SeedRoot = old })
	return s
}

func (s *seedEnv) copy(t *testing.T, name, toml string, kv ...string) string {
	c := filepath.Join(s.home, "projects", name)
	files := append([]string{"compose.yaml", "services: {}\n", ".tinyguy.toml", toml,
		".git/config", "[remote \"origin\"]\n\turl = https://github.com/Acme/Shop.git\n"}, kv...)
	for i := 0; i < len(files); i += 2 {
		write(t, filepath.Join(c, files[i]), files[i+1])
	}
	write(t, filepath.Join(StateDir(s.home, name), "ports.env"), "PORT=20000\n")
	return c
}

func (s *seedEnv) upload(t *testing.T) {
	write(t, filepath.Join(s.seedRoot, "acme__shop", "accounts.sql.gz"), "data")
}

// runIt runs fn with Docker and the commands left out: (what it said, the commands it ran
// (bash -lc ...), the environment of the logs or the command, the exit's message or "").
func (s *seedEnv) runIt(t *testing.T, fn func() error, fail string) (string, []string, map[string]string, string) {
	var calls []string
	final := map[string]string{}
	fakeRun(t, func(x Cmd) (Result, error) {
		if x.Args[0] == "bash" && x.Args[1] == "-lc" {
			calls = append(calls, x.Args[2])
			for k, v := range x.Env {
				final[k] = v
			}
		}
		code := 0
		if x.Args[len(x.Args)-1] == fail {
			code = 1
		}
		return Result{Code: code}, nil
	})
	atHome(t, s.home)
	out := quiet(t)
	t.Setenv("USER", "pat")
	oN, oG, oC, oS, oE := CheckTools, GrantContainers, ComposeServices, StartedHere, Exec
	CheckTools = func(Recipe, map[string]string) error { return nil }
	GrantContainers = func(string, string, int) bool { return false }
	ComposeServices = func(string, Recipe) ComposeInfo {
		return ComposeInfo{Services: services("web", Service{"", []int{80}}), ExternalNetworks: []string{}}
	}
	StartedHere = func(string, string, map[string]string) map[string]bool { return map[string]bool{} }
	Exec = func(dir, prog string, argv []string, env map[string]string) error { // the process would become the logs or the command
		final = map[string]string{}
		for k, v := range env {
			final[k] = v
		}
		return errExec
	}
	defer func() { CheckTools, GrantContainers, ComposeServices, StartedHere, Exec = oN, oG, oC, oS, oE }()
	err := fn()
	code := ""
	var ex *exitError
	switch {
	case errors.As(err, &ex):
		code = ex.msg
	case err != nil && !errors.Is(err, errExec):
		t.Fatal(err)
	}
	return out.String(), calls, final, code
}

func (s *seedEnv) state(t *testing.T, name string) string {
	return strings.TrimSpace(readFile(t, filepath.Join(StateDir(s.home, name), StartState)))
}

func doStart(name string) func() error { return func() error { return Start(name) } }
func doReset(name string, wait bool) func() error {
	return func() error { _, err := Reset(name, wait); return err }
}

func TestAMissingSeedFileFailsTheStartBeforeAnythingRuns(t *testing.T) {
	s := newSeedEnv(t)
	s.copy(t, "shop", seedFile)
	_, calls, _, code := s.runIt(t, doStart("shop"), "")
	eq(t, code, "seed files missing: accounts.sql.gz (Anonymized accounts). An admin uploads them on "+
		"the Settings page (Machine, Seed files).")
	eq(t, len(calls), 0)
	if Seeded(s.home, "shop") || !strings.HasPrefix(s.state(t, "shop"), "failed seed files missing: accounts.sql.gz") {
		t.Fatal(s.state(t, "shop"))
	}
}

func TestSeedRunsAfterMigrateOnce(t *testing.T) {
	s := newSeedEnv(t)
	s.copy(t, "shop", seedFile)
	s.upload(t)
	_, calls, env, _ := s.runIt(t, doStart("shop"), "")
	eq(t, calls, []string{"./up", "./migrate", "./seed"})
	eq(t, env["SEED_DIR"], filepath.Join(s.seedRoot, "acme__shop"))
	if !Seeded(s.home, "shop") || s.state(t, "shop") != "ready" {
		t.Fatal(s.state(t, "shop"))
	}
	os.Remove(filepath.Join(s.seedRoot, "acme__shop", "accounts.sql.gz")) // a seeded copy doesn't need the files
	_, calls, _, _ = s.runIt(t, doStart("shop"), "")
	eq(t, calls, []string{"./up", "./migrate"})
	eq(t, s.state(t, "shop"), "ready")
}

func TestSeedRunsAfterUpWithoutMigrate(t *testing.T) {
	s := newSeedEnv(t)
	s.copy(t, "shop", "[serve]\nup = \"./up\"\nseed = \"./seed\"\n")
	_, calls, env, _ := s.runIt(t, doStart("shop"), "")
	eq(t, calls, []string{"./up", "./seed"})
	if _, ok := env["SEED_DIR"]; ok { // only with [seed_files]
		t.Fatal(env["SEED_DIR"])
	}
}

func TestAFailingSeedFailsTheStartWithoutAMarker(t *testing.T) {
	s := newSeedEnv(t)
	s.copy(t, "shop", seedFile)
	s.upload(t)
	_, _, _, code := s.runIt(t, doStart("shop"), "./seed")
	contains(t, code, "`./seed` failed (exit 1)")
	if Seeded(s.home, "shop") {
		t.Fatal("seeded")
	}
	_, calls, _, _ := s.runIt(t, doStart("shop"), "")
	eq(t, calls, []string{"./up", "./migrate", "./seed"}) // the next start runs it again
	if !Seeded(s.home, "shop") {
		t.Fatal("not seeded")
	}
}

func TestWithoutASeedCommandTheFirstStartSetsTheMarker(t *testing.T) {
	s := newSeedEnv(t)
	s.copy(t, "shop", "[seed_files]\n\"accounts.sql.gz\" = \"Anonymized accounts\"\n") // a database image loads them
	s.upload(t)
	_, calls, _, _ := s.runIt(t, doStart("shop"), "")
	eq(t, calls, []string{"docker compose up -d"})
	if !Seeded(s.home, "shop") || !strings.HasPrefix(readFile(t, filepath.Join(StateDir(s.home, "shop"), SeedMarker)), "start ") {
		t.Fatal("marker")
	}
}

func TestADevServerSeedsBeforeItsCommand(t *testing.T) {
	s := newSeedEnv(t)
	s.copy(t, "site", "[serve]\ncommand = \"npm run dev\"\nseed = \"npm run seed\"\n")
	_, calls, _, _ := s.runIt(t, doStart("site"), "")
	eq(t, calls, []string{"npm run seed"})
	if !Seeded(s.home, "site") {
		t.Fatal("not seeded")
	}
}

func TestSeedAndResetKeepTheRules(t *testing.T) {
	s := newSeedEnv(t)
	r := Detect(s.copy(t, "shop", "[serve]\nseed = \"./seed\"\nreset = \"./reset\"\nhealth = \"/\"\n"))
	eq(t, []string{r.Kind, r.Source, r.Seed, r.Reset}, []string{"compose", "rule 3: compose.yaml", "./seed", "./reset"})
}

func TestReset(t *testing.T) {
	s := newSeedEnv(t)
	s.copy(t, "shop", seedFile)
	s.upload(t)
	_, calls, env, code := s.runIt(t, doReset("shop", false), "")
	eq(t, code, "")
	eq(t, calls, []string{"./reset"})
	eq(t, env["SEED_DIR"], filepath.Join(s.seedRoot, "acme__shop"))
	eq(t, env["COMPOSE_PROJECT_NAME"], "shop")
	if !strings.HasPrefix(readFile(t, filepath.Join(StateDir(s.home, "shop"), SeedMarker)), "reset ") {
		t.Fatal("marker")
	}
	_, _, _, code = s.runIt(t, doReset("shop", false), "./reset")
	contains(t, code, "`./reset` failed (exit 1)")
}

func TestResetRefusals(t *testing.T) {
	s := newSeedEnv(t)
	s.copy(t, "shop", seedFile)
	_, calls, _, code := s.runIt(t, doReset("shop", false), "")
	if !strings.HasPrefix(code, "seed files missing: accounts.sql.gz") || len(calls) != 0 {
		t.Fatal(code, calls)
	}
	s.copy(t, "only", "[serve]\nseed = \"./seed\"\n") // seed without reset: no reset
	_, _, _, code = s.runIt(t, doReset("only", false), "")
	eq(t, code, "This repository's .tinyguy.toml has no reset command.")
}

func TestResetWaitsForTheStart(t *testing.T) {
	s := newSeedEnv(t)
	s.copy(t, "shop", "[serve]\nreset = \"./reset\"\n")
	write(t, filepath.Join(StateDir(s.home, "shop"), StartState), "failed `./up` failed (exit 2)\n")
	_, calls, _, code := s.runIt(t, doReset("shop", true), "")
	eq(t, code, "The copy didn't start: `./up` failed (exit 2)")
	eq(t, len(calls), 0)
	write(t, filepath.Join(StateDir(s.home, "shop"), StartState), "ready\n")
	_, calls, _, code = s.runIt(t, doReset("shop", true), "")
	eq(t, []any{calls, code}, []any{[]string{"./reset"}, ""})
}

func TestSeedDirIsntAnOptionOrEnvName(t *testing.T) {
	if OptionAllowed("SEED_DIR") || !ReservedOptions["SEED_DIR"] {
		t.Fatal("SEED_DIR")
	}
}

func TestSeedDescribeAndToTOML(t *testing.T) {
	s := newSeedEnv(t)
	c := s.copy(t, "shop", seedFile)
	atHome(t, s.home)
	old := ComposeServices
	ComposeServices = func(string, Recipe) ComposeInfo { return ComposeInfo{} }
	defer func() { ComposeServices = old }()
	d := describeJSON(t, c)
	eq(t, d["seed"], map[string]any{"dir": filepath.Join(s.seedRoot, "acme__shop"), "seeded": false})
	eq(t, d["recipe"].(map[string]any)["seed_files"], []any{[]any{"accounts.sql.gz", "Anonymized accounts"}})
	contains(t, d["toml"].(string), "seed = \"./seed\"\nreset = \"./reset\"")
	contains(t, d["toml"].(string), "[seed_files]\n\"accounts.sql.gz\" = \"Anonymized accounts\"")
}
