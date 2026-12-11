package serve

// tests/test_core.py's CopyComposeProjectTests: two copies of one repository on one
// Docker: their own container names and project names.

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type projEnv struct{ home string }

func (p projEnv) copy(t *testing.T, name string, kv ...string) string {
	c := filepath.Join(p.home, "projects", name)
	for i := 0; i < len(kv); i += 2 {
		f := filepath.Join(c, kv[i])
		write(t, f, kv[i+1])
		switch filepath.Base(f) {
		case "up", "up.sh", "down", "down.sh":
			os.Chmod(f, 0o755)
		}
	}
	mkdir(t, StateDir(p.home, name))
	return c
}

func TestOverrideResetsEveryContainerName(t *testing.T) {
	svc := services("web", Service{"web-nginx", []int{80}}, "php", Service{"web-php", []int{}},
		"db", Service{"", []int{3306}}, "cron", Service{"", []int{}})
	plan := PortPlan(svc, "web", 20000)
	y := OverrideYAML(plan, svc, true)
	contains(t, y, "  web:\n    container_name: !reset null\n    ports: !override\n      - \"127.0.0.1:20000:80\"\n")
	contains(t, y, "  php:\n    container_name: !reset null\n") // publishes no port: listed for the name
	contains(t, y, "  db:\n    ports: !override\n      - \"127.0.0.1:20001:3306\"\n")
	if strings.Contains(y, "cron") || strings.Count(y, "container_name") != 2 { // no name, no port: not listed
		t.Fatal(y)
	}
	shared := OverrideYAML(plan, svc, false) // a project name every copy shares
	if strings.Contains(shared, "container_name") || strings.Contains(shared, "php") {
		t.Fatal(shared)
	}
}

func dockerCompose() bool {
	return exec.Command("docker", "compose", "version").Run() == nil
}

func TestComposeReadsTheOverride(t *testing.T) {
	if !dockerCompose() {
		t.Skip("needs docker compose")
	}
	p := projEnv{t.TempDir()}
	c := p.copy(t, "web", "docker/compose.yml", "services:\n  web:\n    image: nginx\n    container_name: web-nginx\n"+
		"    ports: [\"8080:80\"]\n  php:\n    image: php\n    container_name: web-php\n")
	svc := services("web", Service{"web-nginx", []int{80}}, "php", Service{"web-php", []int{}})
	ov := filepath.Join(p.home, "ov.yml")
	write(t, ov, OverrideYAML(PortPlan(svc, "web", 20000), svc, true))
	cmd := exec.Command("docker", "compose", "-f", filepath.Join(c, "docker/compose.yml"), "-f", ov, "config", "--format", "json")
	cmd.Env = append(os.Environ(), "COMPOSE_PROJECT_NAME=web-proj-1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Name     string                    `json:"name"`
		Services map[string]map[string]any `json:"services"`
	}
	json.Unmarshal(out, &data)
	if data.Name != "web-proj-1" || data.Services["web"]["container_name"] != nil || data.Services["php"]["container_name"] != nil {
		t.Fatal(string(out))
	}
	ports := data.Services["web"]["ports"].([]any)
	p0 := ports[0].(map[string]any)
	if len(ports) != 1 || p0["host_ip"] != "127.0.0.1" || pyStr(p0["published"]) != "20000" || p0["target"] != 80.0 {
		t.Fatal(ports)
	}
}

func pyStr(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.Itoa(int(f))
	}
	s, _ := v.(string)
	return s
}

func TestEachCopyItsOwnProjectName(t *testing.T) {
	p := projEnv{t.TempDir()}
	a := p.copy(t, "web", "docker/docker-compose.yml", "services: {}\n")
	b := p.copy(t, "web-PROJ-116", "docker/docker-compose.yml", "services: {}\n")
	n, w := ProjectName(p.home, "web", a, Detect(a), nil)
	eq(t, []string{n, w}, []string{"web", ""})
	n, w = ProjectName(p.home, "web-PROJ-116", b, Detect(b), nil)
	eq(t, []string{n, w}, []string{"web-proj-116", ""})
	eq(t, CopyProject("_My.Copy-2"), "mycopy-2") // compose's form
	eq(t, CopyProject("..."), "copy")
}

func TestComposeEnvCarriesTheCopysProject(t *testing.T) {
	p := projEnv{t.TempDir()}
	c := p.copy(t, "web-b", "compose.yaml", "services: {}\n")
	write(t, filepath.Join(StateDir(p.home, "web-b"), "ports.env"), "PORT=20010\n")
	old := StartedHere
	StartedHere = func(string, string, map[string]string) map[string]bool { return map[string]bool{} }
	defer func() { StartedHere = old }()
	env, err := composeEnv(p.home, "web-b", c, Detect(c), true)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, env["COMPOSE_PROJECT_NAME"], "web-b")
}

type call struct {
	args    []string
	project string
}

func TestAnEarlierReleasesStackKeepsItsName(t *testing.T) {
	// A copy started before each copy had its own project: Stop finds its containers by the
	// copy's override file, stops them under that name, and the copy keeps the name.
	p := projEnv{t.TempDir()}
	c := p.copy(t, "web", "docker/docker-compose.yml", "services: {}\n")
	ov := filepath.Join(StateDir(p.home, "web"), "compose.override.yml")
	write(t, ov, "services: {}\n")
	other := filepath.Join(StateDir(p.home, "web-b"), "compose.override.yml")
	ps := "docker\t" + c + "/docker/docker-compose.yml," + ov + "\n" + // this copy's
		"docker\t" + c + "/docker/docker-compose.yml," + ov + "\n" +
		"webb\t/x/compose.yml," + other + "\n" + // another copy's
		"tg-test\t/elsewhere/compose.yml\n"
	var calls []call
	fakeRun(t, func(x Cmd) (Result, error) {
		calls = append(calls, call{x.Args, x.Env["COMPOSE_PROJECT_NAME"]})
		if x.Args[0] == "docker" && x.Args[1] == "ps" {
			return Result{Stdout: []byte(ps)}, nil
		}
		return Result{}, nil
	})
	atHome(t, p.home)
	quiet(t)
	eq(t, StartedHere(p.home, "web", map[string]string{}), map[string]bool{"docker": true})
	if rc, err := Stop("web"); rc != 0 || err != nil {
		t.Fatal(rc, err)
	}
	var down []call
	for _, x := range calls {
		if x.args[0] == "bash" && x.args[1] == "-lc" {
			down = append(down, x)
		}
	}
	eq(t, down, []call{{[]string{"bash", "-lc", "docker compose down"}, "docker"}})
	eq(t, readFile(t, filepath.Join(StateDir(p.home, "web"), ProjectFile)), "docker\n")
	n, w := ProjectName(p.home, "web", c, Detect(c), nil) // kept, no Docker needed
	eq(t, []string{n, w}, []string{"docker", ""})
	for _, x := range calls {
		if has(x.args, "--project-name") { // nothing else of this copy's to remove
			t.Fatal(x)
		}
	}
}

func TestOtherStacksOfTheCopyAreRemoved(t *testing.T) {
	p := projEnv{t.TempDir()}
	c := p.copy(t, "web", "compose.yaml", "services: {}\n")
	ov := filepath.Join(StateDir(p.home, "web"), "compose.override.yml")
	ps := "web\t" + c + "/compose.yaml," + ov + "\nold\t" + c + "/compose.yaml," + ov + "\n"
	var calls [][]string
	fakeRun(t, func(x Cmd) (Result, error) {
		calls = append(calls, x.Args)
		if x.Args[0] == "docker" && x.Args[1] == "ps" {
			return Result{Stdout: []byte(ps)}, nil
		}
		return Result{}, nil
	})
	quiet(t)
	n, w := ProjectName(p.home, "web", c, Detect(c), map[string]string{}) // its own is there
	eq(t, []string{n, w}, []string{"web", ""})
	downOthers(p.home, "web", "web", map[string]string{}, c)
	found := false
	for _, x := range calls {
		found = found || strings.Join(x, " ") == "docker compose --project-name old --profile * down"
		if len(x) >= 4 && strings.Join(x[:4], " ") == "docker compose --project-name web" {
			t.Fatal(x)
		}
	}
	if !found {
		t.Fatal(calls)
	}
}

var errExec = errors.New("exec")

// startCopy is Start with Docker left out: (what it said, the commands it ran, the logs'
// env).
func startCopy(t *testing.T, home, name string, svc *OMap[Service]) (string, []call, map[string]string) {
	write(t, filepath.Join(StateDir(home, name), "ports.env"), "PORT=20000\nPORT_1=20001\n")
	var calls []call
	logs := map[string]string{}
	fakeRun(t, func(x Cmd) (Result, error) {
		calls = append(calls, call{x.Args, x.Env["COMPOSE_PROJECT_NAME"]})
		return Result{}, nil
	})
	atHome(t, home)
	out := quiet(t)
	t.Setenv("USER", "pat")
	oN, oG, oC, oE := CheckTools, GrantContainers, ComposeServices, Exec
	CheckTools = func(Recipe, map[string]string) error { return nil }
	GrantContainers = func(string, string, int) bool { return false }
	ComposeServices = func(string, Recipe) ComposeInfo { return ComposeInfo{Services: svc, ExternalNetworks: []string{}} }
	Exec = func(dir, prog string, argv []string, env map[string]string) error {
		for k, v := range env {
			logs[k] = v
		}
		return errExec
	}
	defer func() { CheckTools, GrantContainers, ComposeServices, Exec = oN, oG, oC, oE }()
	if err := Start(name); !errors.Is(err, errExec) {
		t.Fatalf("%v\n%s", err, out)
	}
	return out.String(), calls, logs
}

func TestComposeProfilesReachEveryCommandAndStopTakesEveryProfile(t *testing.T) {
	// A copy's COMPOSE_PROFILES option: up, migrate and the logs start and follow those
	// profiles' services; Stop runs down with every profile (COMPOSE_PROFILES=*).
	p := projEnv{t.TempDir()}
	svc := services("web", Service{"", []int{80}}, "search", Service{"", []int{9200}})
	p.copy(t, "shop", "compose.yaml", "services: {}\n", ".tinyguy.toml", "[serve]\nmigrate = \"./migrate\"\n"+
		"[options.COMPOSE_PROFILES]\nchoices = [\"\", \"search\"]\ndefault = \"\"\n")
	write(t, filepath.Join(StateDir(p.home, "shop"), "options.env"), "COMPOSE_PROFILES=search\n")
	_, _, logs := startCopy(t, p.home, "shop", svc)
	eq(t, logs["COMPOSE_PROFILES"], "search")
	by := map[string]map[string]string{}
	fakeRun(t, func(x Cmd) (Result, error) {
		if x.Args[0] == "bash" && x.Args[1] == "-lc" {
			by[x.Args[len(x.Args)-1]] = x.Env
		}
		return Result{}, nil
	})
	atHome(t, p.home)
	quiet(t)
	Migrate("shop")
	Stop("shop")
	eq(t, by["./migrate"]["COMPOSE_PROFILES"], "search")
	eq(t, by["docker compose down"]["COMPOSE_PROFILES"], "*")
	eq(t, CopyEnv(p.home, "shop")["COMPOSE_PROFILES"], "search") // the copy's Claude too
}

func TestDownWithEveryProfileStopsAProfilesService(t *testing.T) {
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("needs a running Docker")
	}
	// On a real Docker: `down` without the profile leaves its service running, and
	// COMPOSE_PROFILES=* (what Stop uses) stops it.
	p := projEnv{t.TempDir()}
	c := p.copy(t, "prof", "compose.yaml", "services:\n  web:\n    image: busybox:latest\n    command: sleep 300\n"+
		"  search:\n    image: busybox:latest\n    command: sleep 300\n    profiles: [search]\n")
	project := "tgtest-profiles-" + strconv.Itoa(os.Getpid())
	env := append(os.Environ(), "COMPOSE_PROJECT_NAME="+project)
	if exec.Command("docker", "image", "inspect", "busybox:latest").Run() != nil &&
		exec.Command("docker", "pull", "-q", "busybox:latest").Run() != nil {
		t.Skip("no busybox image")
	}
	compose := func(extra string, args ...string) {
		cmd := exec.Command("docker", append([]string{"compose"}, args...)...)
		cmd.Dir, cmd.Env = c, env
		if extra != "" {
			cmd.Env = append(cmd.Env, extra)
		}
		cmd.Run()
	}
	running := func() map[string]bool {
		out, _ := exec.Command("docker", "ps", "-a", "--filter", "label=com.docker.compose.project="+project,
			"--format", `{{.Label "com.docker.compose.service"}}`).Output()
		m := map[string]bool{}
		for _, s := range strings.Fields(string(out)) {
			m[s] = true
		}
		return m
	}
	defer compose("", "--profile", "*", "down")
	compose("COMPOSE_PROFILES=search", "up", "-d")
	eq(t, running(), map[string]bool{"web": true, "search": true})
	compose("", "down")
	eq(t, running(), map[string]bool{"search": true})
	compose("COMPOSE_PROFILES=search", "up", "-d")
	compose("COMPOSE_PROFILES=*", "down")
	eq(t, running(), map[string]bool{})
}

func TestStartUsesTheCopysProject(t *testing.T) {
	p := projEnv{t.TempDir()}
	svc := services("web", Service{"web-nginx", []int{80}}, "php", Service{"web-php", []int{}})
	p.copy(t, "web-b", "docker/docker-compose.yml", "services: {}\n", "docker/up", "#!/bin/bash\ndocker compose up -d\n")
	said, calls, logs := startCopy(t, p.home, "web-b", svc)
	contains(t, said, "compose project web-b (this copy's own)")
	contains(t, said, "container_name reset")
	found := false
	for _, x := range calls {
		found = found || (strings.Join(x.args, " ") == "bash -lc ./up" && x.project == "web-b")
	}
	if !found {
		t.Fatal(calls)
	}
	eq(t, logs["COMPOSE_PROJECT_NAME"], "web-b") // the logs follow the same project
	ov := readFile(t, filepath.Join(StateDir(p.home, "web-b"), "compose.override.yml"))
	eq(t, strings.Count(ov, "container_name: !reset null"), 2)
}

func TestStartSaysWhenAScriptSetsTheName(t *testing.T) {
	p := projEnv{t.TempDir()}
	svc := services("web", Service{"web-nginx", []int{80}})
	p.copy(t, "web-c", "docker/docker-compose.yml", "services: {}\n",
		"docker/up", "#!/bin/bash\ndocker compose --project-name webdev up -d\n")
	said, _, logs := startCopy(t, p.home, "web-c", svc)
	contains(t, said, "tinyguy: warning: Every copy of this repository uses the compose project name webdev (set in docker/up)")
	eq(t, logs["COMPOSE_PROJECT_NAME"], "webdev") // so the logs find its containers
	if strings.Contains(readFile(t, filepath.Join(StateDir(p.home, "web-c"), "compose.override.yml")), "container_name") {
		t.Fatal("container_name reset")
	}
}

func TestHardCodedProjectNamesAreFound(t *testing.T) {
	found := map[string]string{
		"docker compose --project-name webdev up -d":                                                     "webdev",
		"docker compose --project-name=webdev up -d":                                                     "webdev",
		"docker compose -f docker-compose.yml -p webdev up -d":                                           "webdev",
		"docker compose -pwebdev up -d":                                                                  "webdev",
		"/usr/bin/docker-compose -p webdev up -d":                                                        "webdev",
		"exec doppler run --project a --config dev -- \\\n  docker compose --project-name web_dev up -d": "web_dev",
		"COMPOSE_PROJECT_NAME=webdev docker compose up -d":                                               "webdev",
		"export COMPOSE_PROJECT_NAME='webdev'":                                                           "webdev",
		"docker compose --profile x --env-file .env -p 'webdev' up":                                      "webdev",
	}
	for text, name := range found {
		if got := ScriptProject(text); got != name {
			t.Errorf("%q: %q", text, got)
		}
	}
	for _, text := range []string{
		"docker compose up -d",
		"docker compose run -p 8080:80 web", // publishes a port
		"docker run -p 8080:80 nginx",
		"doppler secrets download -p web -c dev",
		`docker compose -p "${COMPOSE_PROJECT_NAME:-webdev}" up -d`, // a variable: each copy's
		"docker compose -p $PROJECT up -d",
		"COMPOSE_PROJECT_NAME=${COMPOSE_PROJECT_NAME:-webdev}",
		"# docker compose -p webdev up -d",
		"ssh -p 22 host 'docker compose up'",
	} {
		if got := ScriptProject(text); got != "" {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func describeJSON(t *testing.T, c string) map[string]any {
	var d map[string]any
	if err := json.Unmarshal([]byte(dumps(Describe(c))), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestASharedNameIsUsedAndWarnedAbout(t *testing.T) {
	p := projEnv{t.TempDir()}
	atHome(t, p.home)
	compose := []string{"docker/docker-compose.yml", "services: {}\n"}
	c := p.copy(t, "web", append(compose, "docker/up", "#!/bin/bash\ndocker compose -p webdev up -d\n")...)
	r := Detect(c)
	eq(t, r.ProjectName, "webdev") // rule 2 reads -p too
	n, w := ProjectName(p.home, "web", c, r, nil)
	eq(t, []string{n, w}, []string{"webdev", "docker/up"})
	c = p.copy(t, "web2", append(compose, "docker/up", "#!/bin/bash\ndocker compose up -d\n",
		"docker/down", "#!/bin/bash\ndocker compose --project-name webdev down\n")...)
	n, w = FixedProject(c, Detect(c))
	eq(t, []string{n, w}, []string{"webdev", "docker/down"})
	c = p.copy(t, "api", "compose.yaml", "services: {}\n", ".tinyguy.toml", "[serve]\nup = \"docker compose -p api up -d\"\n")
	n, w = FixedProject(c, Detect(c))
	eq(t, []string{n, w}, []string{"api", "the up command, docker compose -p api up -d"})
	// a file's project_name is accepted and not used: the copy's own name, said on the gear
	c = p.copy(t, "shop", "compose.yaml", "services: {}\n", ".tinyguy.toml", "[serve]\nproject_name = \"shop\"\n")
	r = Detect(c)
	eq(t, []string{r.Error, r.ProjectName}, []string{"", "shop"})
	n, w = FixedProject(c, r)
	eq(t, []string{n, w}, []string{"", ""})
	n, w = ProjectName(p.home, "shop-2", c, r, nil)
	eq(t, []string{n, w}, []string{"shop-2", ""})
	if strings.Contains(r.ToTOML(), "project_name") {
		t.Fatal(r.ToTOML())
	}
	oldCS := ComposeServices
	defer func() { ComposeServices = oldCS }()
	ComposeServices = func(string, Recipe) ComposeInfo { return ComposeInfo{} }
	d := describeJSON(t, c)
	eq(t, []any{d["project_name_unused"], d["compose_project"].(map[string]any)["name"]}, []any{true, "shop"})
	// a script's hard-coded name still wins over it, and is warned about
	c = p.copy(t, "shop3", "compose.yaml", "services: {}\n", "up.sh", "docker compose -p shopdev up -d\n",
		".tinyguy.toml", "[serve]\nup = \"./up.sh\"\nproject_name = \"shop\"\n")
	n, w = FixedProject(c, Detect(c))
	eq(t, []string{n, w}, []string{"shopdev", "up.sh"})
	c = p.copy(t, "plain", "compose.yaml", "services: {}\n")
	if describeJSON(t, c)["project_name_unused"] != false {
		t.Fatal("unused")
	}
	c = p.copy(t, "site", "compose.yaml", "services: {}\n", "up.sh", "docker compose -p \"${COMPOSE_PROJECT_NAME:-x}\" up -d\n")
	n, w = FixedProject(c, Detect(c))
	eq(t, []string{n, w}, []string{"", ""})
	// the gear: the name, where it's set, and the warning; container names stay as they are
	c = p.copy(t, "web3", append(compose, "docker/up", "#!/bin/bash\ndocker compose -p webdev up -d\n")...)
	ComposeServices = func(string, Recipe) ComposeInfo {
		return ComposeInfo{Services: services("php", Service{"web-php", []int{80}}), ExternalNetworks: []string{}}
	}
	d = describeJSON(t, c)
	cp := d["compose_project"].(map[string]any)
	eq(t, []any{cp["name"], cp["shared"]}, []any{"webdev", "docker/up"})
	contains(t, cp["warning"].(string), "Every copy of this repository uses the compose project name webdev (set in docker/up)")
	eq(t, d["container_names"], map[string]any{})
	c = p.copy(t, "web4", compose...)
	d = describeJSON(t, c)
	eq(t, d["compose_project"], map[string]any{"name": "web4", "shared": "", "warning": ""})
	eq(t, d["container_names"], map[string]any{"php": "web-php"})
}
