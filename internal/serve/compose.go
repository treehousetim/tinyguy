package serve

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// ------------------------------------------------------------------ compose details (as the person)

// Service is one compose service: its container_name and the container ports it publishes.
type Service struct {
	Container string `json:"container"`
	Targets   []int  `json:"targets"`
}

// ComposeInfo is compose_services' answer: the services (in the file's order) and the
// external networks it uses. Services is empty when compose couldn't be asked.
type ComposeInfo struct {
	Services         *OMap[Service]
	ExternalNetworks []string
}

var portTargetRE = regexp.MustCompile(`(\d+)(?:/\w+)?$`)

// ComposeServices is compose_services: the services from `docker compose config` (Docker
// reads the file; no YAML parsing here). A variable: tests replace it.
var ComposeServices = composeServices

func composeServices(copy string, r Recipe) ComposeInfo {
	empty := ComposeInfo{Services: NewOMap[Service](), ExternalNetworks: []string{}}
	if len(r.ComposeFiles) == 0 {
		return empty
	}
	cmd := []string{"docker", "compose"}
	for _, f := range r.ComposeFiles {
		cmd = append(cmd, "-f", filepath.Join(copy, f))
	}
	cmd = append(cmd, "config", "--no-interpolate", "--format", "json")
	res, err := Run(Cmd{Args: cmd, Capture: true, Timeout: 60 * time.Second, Dir: filepath.Join(copy, r.Dir)})
	if err != nil {
		return empty
	}
	text := string(res.Stdout)
	if text == "" {
		text = "{}"
	}
	var data struct {
		Services OMap[json.RawMessage]     `json:"services"`
		Networks map[string]map[string]any `json:"networks"`
	}
	if json.Unmarshal([]byte(text), &data) != nil {
		return empty
	}
	out := ComposeInfo{Services: NewOMap[Service](), ExternalNetworks: []string{}}
	for _, name := range data.Services.Keys {
		var s struct {
			Ports         []any  `json:"ports"`
			ContainerName string `json:"container_name"`
		}
		json.Unmarshal(data.Services.M[name], &s)
		targets := []int{}
		for _, p := range s.Ports {
			if m, ok := p.(map[string]any); ok {
				if n, ok := toInt(m["target"]); ok {
					targets = append(targets, n)
				}
				continue
			}
			if m := portTargetRE.FindStringSubmatch(pystr.Str(p)); m != nil {
				n, _ := strconv.Atoi(m[1])
				targets = append(targets, n)
			}
		}
		out.Services.Set(name, Service{Container: s.ContainerName, Targets: targets})
	}
	var nets []string
	for k, n := range data.Networks {
		if len(n) > 0 && truthy(n["external"]) {
			name, _ := n["name"].(string)
			if name == "" {
				name = k
			}
			nets = append(nets, name)
		}
	}
	sort.Strings(nets) // a Go map has no order; Python's is the file's
	if nets != nil {
		out.ExternalNetworks = nets
	}
	return out
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case string:
		n, err := strconv.Atoi(x)
		return n, err == nil
	}
	return 0, false
}

// SiteService is the file's site_service; without one, the service publishing 80 or 443,
// else the first (by name) that publishes a port.
func SiteService(services *OMap[Service], pinned string) string {
	if pinned != "" {
		if services.Has(pinned) {
			return pinned
		}
		return ""
	}
	var withPorts []string
	for _, n := range services.Keys {
		if len(services.M[n].Targets) > 0 {
			withPorts = append(withPorts, n)
		}
	}
	sort.Strings(withPorts)
	for _, n := range withPorts {
		for _, t := range services.M[n].Targets {
			if t == 80 || t == 443 {
				return n
			}
		}
	}
	if len(withPorts) > 0 {
		return withPorts[0]
	}
	return ""
}

// PortMap is one published port: (service, container port, host port).
type PortMap struct {
	Service string
	Target  int
	Host    int
}

// PortPlan is [(service, container port, host port)]: the site's first, on $PORT.
func PortPlan(services *OMap[Service], site string, base int) []PortMap {
	var order []string
	if services.Has(site) {
		order = append(order, site)
	}
	names := services.Names()
	sort.Strings(names)
	for _, n := range names {
		if n != site {
			order = append(order, n)
		}
	}
	var plan []PortMap
	i := 0
	for _, n := range order {
		for _, t := range services.M[n].Targets {
			if i < PortsPerCopy {
				plan = append(plan, PortMap{n, t, base + i})
				i++
			}
		}
	}
	return plan
}

// OverrideYAML is the copy's override: every published port on its own ports, and
// (resetNames) `container_name: !reset null` for every service that sets one, so Docker
// names those containers by the copy's project. Services that publish no port are listed
// for that too.
func OverrideYAML(plan []PortMap, services *OMap[Service], resetNames bool) string {
	by := NewOMap[[]string]()
	for _, p := range plan {
		l, _ := by.Get(p.Service)
		by.Set(p.Service, append(l, fmt.Sprintf(`"127.0.0.1:%d:%d"`, p.Host, p.Target)))
	}
	var named []string
	if resetNames && services != nil {
		for _, n := range services.Keys {
			if services.M[n].Container != "" {
				named = append(named, n)
			}
		}
		sort.Strings(named)
	}
	lines := []string{"# Written by tinyguy (lib/tinyguy/serve.py) for this copy: every published port on",
		"# 127.0.0.1, on the copy's own ports, and no fixed container names, so copies don't collide.",
		"services:"}
	svcs := by.Names()
	for _, n := range named {
		if !by.Has(n) {
			svcs = append(svcs, n)
		}
	}
	for _, svc := range svcs {
		lines = append(lines, "  "+svc+":")
		if has(named, svc) {
			lines = append(lines, "    container_name: !reset null")
		}
		if ports, ok := by.Get(svc); ok {
			lines = append(lines, "    ports: !override")
			for _, p := range ports {
				lines = append(lines, "      - "+p)
			}
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// ------------------------------------------------------------------ compose project names
// Each copy's compose project is its own: COMPOSE_PROJECT_NAME is the copy's name (as
// compose writes a project name), for every command Tiny Guy runs for it, so two copies of
// one repository don't share containers, networks or volumes. A script that sets a literal
// name (FixedProject) wins over the variable: Tiny Guy uses that name to find the
// containers, and says that every copy shares it.
// A copy started by an earlier release has its containers under the name compose chose
// then (the file's project_name, a compose file's `name:`, or its folder's name). The
// first time this release starts or stops it, it keeps that name (ProjectFile), found from
// the containers that the copy's own override file started, so Stop and Restart stop them
// and its volumes stay.

// ProjectFile is PROJECT_FILE: the kept compose project name, in the copy's state folder.
const ProjectFile = "compose.project"

var notProjectChars = regexp.MustCompile(`[^a-z0-9_-]+`)

// CopyProject is copy_project: the copy's own compose project name, as compose normalizes
// one: web-PROJ-116 -> web-proj-116.
func CopyProject(copyName string) string {
	n := strings.TrimLeft(notProjectChars.ReplaceAllString(strings.ToLower(copyName), ""), "_-")
	if n == "" {
		return "copy"
	}
	return n
}

// StartedHere is started_here: compose projects that have containers (running or not)
// started with this copy's override file: those are the copy's, whatever their project
// name. A variable: tests replace it.
var StartedHere = startedHere

func startedHere(home, copyName string, env map[string]string) map[string]bool {
	ov := filepath.Join(StateDir(home, copyName), "compose.override.yml")
	mine := map[string]bool{ov: true, resolve(ov): true}
	if env == nil {
		env = map[string]string{}
	}
	res, err := Run(Cmd{Args: []string{"docker", "ps", "-a", "--filter", "label=com.docker.compose.project", "--format",
		`{{.Label "com.docker.compose.project"}}` + "\t" + `{{.Label "com.docker.compose.project.config_files"}}`},
		Capture: true, Timeout: 30 * time.Second, Env: env})
	found := map[string]bool{}
	if err != nil {
		return found
	}
	for _, line := range pystr.SplitLines(decodeReplace(res.Stdout), false) {
		proj, files, _ := strings.Cut(line, "\t")
		if proj == "" {
			continue
		}
		for _, f := range strings.Split(files, ",") {
			if mine[f] {
				found[proj] = true
			}
		}
	}
	return found
}

var keptProjectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// ProjectName is project_name: (the copy's compose project name, where a shared name is
// set: "" when it's the copy's own). With env (not nil), an earlier release's running
// stack is looked for and kept. A variable: tests replace it.
var ProjectName = projectName

func projectName(home, copyName, copy string, r Recipe, env map[string]string) (string, string) {
	if name, where := FixedProject(copy, r); name != "" {
		return name, where
	}
	rec := filepath.Join(StateDir(home, copyName), ProjectFile)
	if kept := pystr.Strip(read(rec)); keptProjectRE.MatchString(kept) {
		return kept, ""
	}
	mine := CopyProject(copyName)
	if env != nil {
		found := StartedHere(home, copyName, env)
		if len(found) > 0 && !found[mine] {
			names := make([]string, 0, len(found))
			for n := range found {
				names = append(names, n)
			}
			sort.Strings(names)
			os.WriteFile(rec, []byte(names[0]+"\n"), 0o666)
			return names[0], ""
		}
	}
	return mine, ""
}

// SharedProjectWarning says that every copy of the repository shares one compose project.
func SharedProjectWarning(name, where string) string {
	return fmt.Sprintf("Every copy of this repository uses the compose project name %s (set in %s), so starting "+
		"one copy replaces the containers of any other copy of it running on your Docker. Without a name "+
		"set there, Tiny Guy gives each copy its own (COMPOSE_PROJECT_NAME).", name, where)
}

// downOthers removes the copy's containers under any other project name (an earlier
// release's), so none hold its ports.
func downOthers(home, copyName, keep string, env map[string]string, cwd string) {
	found := StartedHere(home, copyName, env)
	var names []string
	for n := range found {
		if n != keep {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, p := range names {
		say("removing this copy's containers under the compose project name %s", p)
		Run(Cmd{Args: []string{"docker", "compose", "--project-name", p, "--profile", "*", "down"}, Dir: cwd, Env: env})
	}
}

// composeFileVar is COMPOSE_FILE: the repository's compose files, then the copy's
// override when it's there (always, for a start that just wrote it).
func composeFileVar(copy string, r Recipe, ov string, withOverride bool) string {
	var files []string
	for _, f := range r.ComposeFiles {
		files = append(files, filepath.Join(copy, f))
	}
	if withOverride {
		files = append(files, ov)
	}
	return strings.Join(files, ":")
}

// composeEnv is compose_env: the environment the copy's Docker commands run with (its
// override, project, Doppler). needPorts false (checks): also for a copy whose site was
// never started (no PORT).
func composeEnv(home, copyName, copy string, r Recipe, needPorts bool) (map[string]string, error) {
	var env map[string]string
	if needPorts {
		var err error
		if env, err = envFor(home, copyName); err != nil {
			return nil, err
		}
	} else {
		env = merged(osEnviron(), CopyEnv(home, copyName))
	}
	if tok := DopplerToken(home, RepoOf(copy)); tok != "" {
		env["DOPPLER_TOKEN"] = tok
	}
	ov := filepath.Join(StateDir(home, copyName), "compose.override.yml")
	env["COMPOSE_FILE"] = composeFileVar(copy, r, ov, exists(ov))
	env["COMPOSE_PROJECT_NAME"], _ = ProjectName(home, copyName, copy, r, env)
	return env, nil
}
