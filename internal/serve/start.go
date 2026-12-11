package serve

// The runner (as the person): start, stop, migrate and reset a copy's site.

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// CheckNeeds is _check_needs: the copy's Docker, Node and Doppler are there. A variable:
// tests replace it.
var CheckNeeds = checkNeeds

func checkNeeds(r Recipe, env map[string]string) error {
	if has(r.Needs, "docker") {
		res, err := Run(Cmd{Args: []string{"docker", "info"}, Capture: true, Env: env})
		if err != nil || res.Code != 0 {
			return exitf("Your Docker isn't running. An admin can set it up: dev users docker <your login>.")
		}
	}
	if has(r.Needs, "node") && which("node") == "" {
		return exitf("Node isn't installed on this machine.")
	}
	if has(r.Needs, "doppler") {
		if which("doppler") == "" {
			return exitf("This repository gets its settings from Doppler, and the Doppler CLI isn't installed here.")
		}
		if env["DOPPLER_TOKEN"] == "" {
			res, err := Run(Cmd{Args: []string{"doppler", "me", "--json"}, Capture: true, Env: env})
			if err != nil || res.Code != 0 {
				return exitf("This repository gets its settings from Doppler: add a Doppler token for it " +
					"(its card's ⚙ → Doppler).")
			}
		}
	}
	return nil
}

// StartState is START_STATE: where the copy's current start is (StateDir/StartState):
// "starting", "ready" (up, migrated, seeded; following its logs or running its command) or
// "failed <why>". Reset data waits for "ready" when it has to start the copy first.
const StartState = "start.state"

func setStartState(home, copyName, state string) {
	sd := StateDir(home, copyName)
	if os.MkdirAll(sd, 0o777) != nil {
		return
	}
	os.WriteFile(filepath.Join(sd, StartState), []byte(pystr.Head(state, 500)+"\n"), 0o666)
}

// Start starts a copy's site (tinyguy-serve@<copy>.service): up, migrate, seed, then this
// process becomes the logs' follower or the dev server.
func Start(copyName string) error {
	home := Home()
	setStartState(home, copyName, "starting")
	err := start(home, copyName)
	var ex *exitError
	var ce *calledError
	switch {
	case errors.As(err, &ex):
		setStartState(home, copyName, "failed "+ex.msg)
	case errors.As(err, &ce):
		setStartState(home, copyName, "failed `"+ce.cmd[len(ce.cmd)-1]+"` (exit "+strconv.Itoa(ce.code)+")")
	}
	return err
}

// seed: a copy's first start (no seed marker): `seed`, then the marker. Without `seed`,
// the marker alone: the start got this far, so the copy is seeded (e.g. a database image
// that loaded $SEED_DIR itself).
func seed(r Recipe, home, copyName, work string, env map[string]string, copy, who string) error {
	how := "start"
	if r.Seed != "" {
		say("seeding: %s", r.Seed)
		rc, err := bash(r.Seed, work, env)
		if err != nil {
			return err
		}
		GrantContainers(copy, who, os.Getuid())
		if rc != 0 {
			return exitf("`%s` failed (exit %d); see the lines above. The next start runs it again.", r.Seed, rc)
		}
		how = "seed"
	}
	if err := markSeeded(home, copyName, how); err != nil {
		return err
	}
	say("seeded (the copy's seed marker is set)")
	return nil
}

func prepareDue(copy string, r Recipe, env map[string]string, images bool) bool {
	if r.Prepare == "" {
		return false
	}
	switch {
	case r.PrepareWhen == "always":
		return true
	case images && r.PrepareWhen == "images":
		return imagesMissing(copy, r, env)
	case strings.HasPrefix(r.PrepareWhen, "missing:"):
		return !exists(filepath.Join(copy, r.PrepareWhen[8:]))
	}
	return false
}

func start(home, copyName string) error {
	copy := copyPath(home, copyName)
	if !isDir(copy) {
		return exitf("No copy at %s.", copy)
	}
	r := Detect(copy)
	env, err := envFor(home, copyName)
	if err != nil {
		return err
	}
	if tok := DopplerToken(home, RepoOf(copy)); tok != "" { // theirs, else the shared one
		env["DOPPLER_TOKEN"] = tok
	}
	recordDopplerNames(home, copyName, r, env)
	have := SecretValues(home, copyName, r.Secrets)
	for _, n := range DopplerNames(home, copyName) {
		have[n] = "x"
	}
	var missing []string
	for _, n := range r.Secrets.Names() {
		if _, ok := have[n]; !ok {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		say("missing secrets (unset; set them in Settings → Secrets): %s", strings.Join(missing, ", "))
	}
	port, perr := strconv.Atoi(strings.TrimSpace(env["PORT"]))
	if perr != nil {
		return perr
	}
	say("%s: %s (%s); site port %d", copyName, r.Kind, r.Source, port)
	if r.Kind == "none" {
		return exitf("Nothing to serve: %s", r.Source)
	}
	first := !Seeded(home, copyName) // this start seeds (seed, then the marker)
	if first && len(r.SeedFiles) > 0 {
		if m := missingSeedFiles(r, env); len(m) > 0 { // before anything runs
			return exitf("%s", missingSeedMessage(r, m))
		}
	}
	if err := CheckNeeds(r, env); err != nil {
		return err
	}
	work := filepath.Join(copy, r.Dir)
	sd := StateDir(home, copyName)
	if err := os.MkdirAll(sd, 0o777); err != nil {
		return err
	}
	if len(r.Errors) > 0 { // the copy's error count is of errors from here on
		if err := MarkErrorsStart(copy, r, sd); err != nil {
			return err
		}
	}

	who := me()
	if r.Kind == "compose" || r.Kind == "scripts" {
		info := ComposeServices(copy, r)
		services := info.Services
		site := SiteService(services, r.SiteService)
		if site == "" || len(services.M[site].Targets) == 0 {
			names := services.Names()
			sort.Strings(names)
			list := strings.Join(names, ", ")
			if list == "" {
				list = "none found"
			}
			what := r.SiteService
			if what == "" {
				what = "no service"
			}
			return exitf("No site service: %s publishing a port (services: %s). Set site_service in %s.", what, list, RecipeFile)
		}
		plan := PortPlan(services, site, port)
		ov := filepath.Join(sd, "compose.override.yml")
		// Before the override is rewritten: an earlier release's stack is found by it.
		project, shared := ProjectName(home, copyName, copy, r, env)
		// A shared project name: the copies collide anyway, and its scripts may use the names.
		if err := os.WriteFile(ov, []byte(OverrideYAML(plan, services, shared == "")), 0o666); err != nil {
			return err
		}
		env["COMPOSE_FILE"] = composeFileVar(copy, r, ov, true)
		env["COMPOSE_PROJECT_NAME"] = project
		if shared != "" {
			say("warning: %s", SharedProjectWarning(project, shared))
		} else {
			say("compose project %s (this copy's own)", project)
		}
		for _, p := range plan {
			tag := ""
			if p.Service == site {
				tag = "   (the site)"
			}
			say("  %s:%d -> 127.0.0.1:%d%s", p.Service, p.Target, p.Host, tag)
		}
		var named []string
		for _, n := range services.Keys {
			if services.M[n].Container != "" {
				named = append(named, n)
			}
		}
		sort.Strings(named)
		if len(named) > 0 && shared == "" {
			parts := make([]string, len(named))
			for i, n := range named {
				parts[i] = n + " (" + services.M[n].Container + ")"
			}
			say("container_name reset (Docker names them by the project): %s", strings.Join(parts, ", "))
		}
		downOthers(home, copyName, project, env, work)
		for _, net := range info.ExternalNetworks {
			Run(Cmd{Args: []string{"docker", "network", "create", net}, Capture: true, Env: env})
		}
		if GrantContainers(copy, who, os.Getuid()) {
			say("containers may read and write this copy")
		}
		if prepareDue(copy, r, env, true) {
			say("preparing: %s", r.Prepare)
			if err := bashCheck(r.Prepare, work, env); err != nil {
				return err
			}
		}
		say("starting: %s", r.Up)
		rc, err := bash(r.Up, work, env)
		if err != nil {
			return err
		}
		GrantContainers(copy, who, os.Getuid()) // files `up` just wrote (e.g. a 600 .env)
		if rc != 0 {
			return exitf("`%s` failed (exit %d); see the lines above.", r.Up, rc)
		}
		if r.Migrate != "" {
			say("migrating: %s", r.Migrate)
			rc, err := bash(r.Migrate, work, env)
			if err != nil {
				return err
			}
			GrantContainers(copy, who, os.Getuid())
			if rc != 0 {
				return exitf("`%s` failed (exit %d); see the lines above.", r.Migrate, rc)
			}
		}
		if first {
			if err := seed(r, home, copyName, work, env, copy, who); err != nil {
				return err
			}
		}
		setStartState(home, copyName, "ready")
		say("up; following its logs")
		return Exec(work, "docker", []string{"docker", "compose", "logs", "-f", "--no-color", "--tail", "20"}, env)
	}
	// command
	// Dev servers whose scripts run containers too (e.g. Node in Docker): the same access.
	GrantContainers(copy, who, os.Getuid())
	if prepareDue(copy, r, env, false) {
		say("preparing: %s", r.Prepare)
		if err := bashCheck(r.Prepare, work, env); err != nil {
			return err
		}
		GrantContainers(copy, who, os.Getuid())
	}
	if first { // a dev server: before its command starts
		if err := seed(r, home, copyName, work, env, copy, who); err != nil {
			return err
		}
	}
	setStartState(home, copyName, "ready")
	say("running: %s", r.Command)
	return Exec(work, "bash", []string{"bash", "-lc", r.Command}, env)
}

func imagesMissing(copy string, r Recipe, env map[string]string) bool {
	cmd := []string{"docker", "compose"}
	for _, f := range r.ComposeFiles {
		cmd = append(cmd, "-f", filepath.Join(copy, f))
	}
	res, _ := Run(Cmd{Args: append(cmd, "config", "--images"), Capture: true, Dir: filepath.Join(copy, r.Dir), Env: env})
	for _, img := range pystr.Split(string(res.Stdout)) {
		x, err := Run(Cmd{Args: []string{"docker", "image", "inspect", img}, Capture: true, Env: env})
		if err != nil || x.Code != 0 {
			return true
		}
	}
	return false
}

// Migrate is the Migrate button: the copy's migrate script, with its site's environment.
func Migrate(copyName string) (int, error) {
	home := Home()
	copy := copyPath(home, copyName)
	r := Detect(copy)
	if r.Migrate == "" {
		return 0, exitf("This repository has no migrate script (migrate / migrate.sh beside up, or migrate in .tinyguy.toml).")
	}
	say("migrating: %s", r.Migrate)
	env, err := composeEnv(home, copyName, copy, r, true)
	if err != nil {
		return 0, err
	}
	return bash(r.Migrate, filepath.Join(copy, r.Dir), env)
}

// Reset is Reset data: the copy's `reset`, then its seed marker. wait: the copy was just
// started (it wasn't running), so its start finishes first.
func Reset(copyName string, wait bool) (int, error) {
	home := Home()
	copy := copyPath(home, copyName)
	r := Detect(copy)
	if r.Reset == "" {
		return 0, exitf("This repository's .tinyguy.toml has no reset command.")
	}
	if wait {
		say("starting the copy first")
		f := filepath.Join(StateDir(home, copyName), StartState)
		deadline := time.Now().Add(time.Hour)
		for {
			state := pystr.Strip(read(f))
			if state == "ready" {
				break
			}
			if strings.HasPrefix(state, "failed") {
				rs := []rune(state)
				why := ""
				if len(rs) > 7 {
					why = string(rs[7:])
				}
				return 0, exitf("The copy didn't start: %s", why)
			}
			if time.Now().After(deadline) {
				return 0, exitf("The copy didn't start within an hour; see its site log.")
			}
			sleep(2 * time.Second)
		}
	}
	var env map[string]string
	var err error
	if r.Kind == "compose" || r.Kind == "scripts" {
		env, err = composeEnv(home, copyName, copy, r, true)
	} else {
		env, err = envFor(home, copyName)
		if err == nil {
			if tok := DopplerToken(home, RepoOf(copy)); tok != "" {
				env["DOPPLER_TOKEN"] = tok
			}
		}
	}
	if err != nil {
		return 0, err
	}
	if m := missingSeedFiles(r, env); len(m) > 0 {
		return 0, exitf("%s", missingSeedMessage(r, m))
	}
	say("resetting: %s", r.Reset)
	rc, err := bash(r.Reset, filepath.Join(copy, r.Dir), env)
	if err != nil {
		return 0, err
	}
	if rc != 0 {
		return 0, exitf("`%s` failed (exit %d); see the lines above.", r.Reset, rc)
	}
	if err := markSeeded(home, copyName, "reset"); err != nil {
		return 0, err
	}
	say("reset; the copy's data is as it was just after seed")
	return 0, nil
}

// Stop stops a copy's site's containers (its `down`, with every profile).
func Stop(copyName string) (int, error) {
	home := Home()
	copy := copyPath(home, copyName)
	os.Remove(filepath.Join(StateDir(home, copyName), StartState))
	r := Detect(copy)
	if r.Kind != "compose" && r.Kind != "scripts" {
		return 0, nil
	}
	env, err := envFor(home, copyName)
	if err != nil {
		env = osEnviron()
	}
	if tok := DopplerToken(home, RepoOf(copy)); tok != "" {
		env["DOPPLER_TOKEN"] = tok
	}
	ov := filepath.Join(StateDir(home, copyName), "compose.override.yml")
	env["COMPOSE_FILE"] = composeFileVar(copy, r, ov, exists(ov))
	// A copy an earlier release started: its stack's name is found and kept (ProjectName).
	project, _ := ProjectName(home, copyName, copy, r, env)
	env["COMPOSE_PROJECT_NAME"] = project
	// Every profile: a service the copy's COMPOSE_PROFILES started stops too, also when the
	// option has changed since (`down` with no profile leaves a profile's containers running).
	env["COMPOSE_PROFILES"] = "*"
	say("stopping: %s (compose project %s)", r.Down, project)
	rc, err := bash(r.Down, filepath.Join(copy, r.Dir), env)
	if err != nil {
		return 0, err
	}
	downOthers(home, copyName, project, env, filepath.Join(copy, r.Dir))
	return rc, nil
}
