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

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// ------------------------------------------------------------------ seed data
// A repository's seed files ([seed_files]) are machine-wide, one folder per repository:
// SeedRoot/<owner>__<repo> (lower case), $SEED_DIR for its copies. The account helper
// writes them (an admin's upload, Settings → Machine → Seed files); the dev group reads
// them (SeedRoot is root:dev 750, the folders and files inside readable by all, so a
// database image's own user can read them through a bind mount).
// Whether a copy is seeded is the copy's own state, never in the repository: the marker
// file SeedMarker in its StateDir. `seed` runs when it's missing and writes it; Reset data
// runs `reset` and writes it.

// SeedRoot is SEED_ROOT: the repositories' seed files, one folder per repository.
var SeedRoot = envOr("TINYGUY_SEED_DIR", "/var/lib/tinyguy/seed")

// SeedMarker is SEED_MARKER.
const SeedMarker = "seeded"

// SeedDir is seed_dir: owner/name -> SeedRoot/owner__name (lower case).
func SeedDir(repo string) string {
	return filepath.Join(SeedRoot, strings.ReplaceAll(strings.ToLower(repo), "/", "__"))
}

// Seeded says whether the copy's seed marker is set.
func Seeded(home, copyName string) bool {
	return isFile(filepath.Join(StateDir(home, copyName), SeedMarker))
}

func markSeeded(home, copyName, how string) error {
	sd := StateDir(home, copyName)
	if err := os.MkdirAll(sd, 0o777); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(sd, SeedMarker), []byte(how+" "+now().Format("2006-01-02T15:04:05-0700")+"\n"), 0o666)
}

// missingSeedFiles are the declared seed files that aren't in $SEED_DIR (all of them when
// there's no $SEED_DIR).
func missingSeedFiles(r Recipe, env map[string]string) []string {
	d := env["SEED_DIR"]
	var out []string
	for _, s := range r.SeedFiles {
		if d == "" || !isFile(filepath.Join(d, s[0])) {
			out = append(out, s[0])
		}
	}
	return out
}

func missingSeedMessage(r Recipe, missing []string) string {
	desc := map[string]string{}
	for _, s := range r.SeedFiles {
		desc[s[0]] = s[1]
	}
	parts := make([]string, len(missing))
	for i, n := range missing {
		parts[i] = fmt.Sprintf("%s (%s)", n, desc[n])
	}
	return "seed files missing: " + strings.Join(parts, ", ") +
		". An admin uploads them on the Settings page (Machine, Seed files)."
}

// ------------------------------------------------------------------ containers writing into the copy
// The users container images commonly run their services as (Debian and Alpine www-data,
// nginx, the usual database user, node). Under rootless Docker each maps to one of the
// person's subordinate IDs, which can't read or write the copy (e.g. a .env a script wrote
// with mode 600, or a log folder). Those IDs, and the person, get access to the copy
// through ACLs, with an explicit mask so a file's own mode can't cancel it. The IDs belong
// to that person's own containers only.

// ContainerUIDs is CONTAINER_UIDS.
var ContainerUIDs = []int{33, 82, 101, 999, 1000}

// SubuidFile is /etc/subuid (tests point it elsewhere).
var SubuidFile = "/etc/subuid"

func subuidStart(user string) (int, bool) {
	for _, line := range pystr.SplitLines(read(SubuidFile), false) {
		name, rest, _ := strings.Cut(line, ":")
		if name == user {
			n, err := strconv.Atoi(strings.SplitN(rest, ":", 2)[0])
			return n, err == nil
		}
	}
	return 0, false
}

// ACLSpec is acl_spec: the usual service users, plus the person's own uid as seen inside a
// container (tools that run containers "as me", `docker run --user $(id -u)`, e.g. npm.sh).
func ACLSpec(uid, start int) string {
	seen := map[int]bool{}
	var inside []int
	for _, n := range append(append([]int{}, ContainerUIDs...), uid) {
		if !seen[n] {
			seen[n] = true
			inside = append(inside, n)
		}
	}
	sort.Ints(inside)
	var parts []string
	for _, n := range inside {
		parts = append(parts, fmt.Sprintf("u:%d:rwX", start+n-1))
	}
	parts = append(parts, fmt.Sprintf("u:%d:rwX", uid), "m::rwX")
	return strings.Join(parts, ",")
}

// GrantContainers applies the access (now, and as the default for new files). Runs as the
// person (the runner, and the account helper through run-as), so it changes the files they
// own; files their containers made, owned by their subordinate IDs, keep their
// permissions. A variable: tests replace it.
var GrantContainers = grantContainers

func grantContainers(copy, user string, uid int) bool {
	start, ok := subuidStart(user)
	if !ok || which("setfacl") == "" {
		return false
	}
	spec := ACLSpec(uid, start)
	real := resolve(copy) // a group member's real folder
	for _, args := range [][]string{{"-R", "-m", spec}, {"-R", "-d", "-m", spec}} {
		Run(Cmd{Args: append(append([]string{"setfacl"}, args...), real), Capture: true, Timeout: 600 * time.Second})
	}
	return true
}

// ------------------------------------------------------------------ secrets
// A repository's [secrets] names the values its copies need; the values are kept on the box
// (the account helper: yours, else a shared one), never in the repository. The account
// helper writes the ones for the copy's repository to SecretsFile in the copy's state
// folder (the person's, mode 600) when the site starts and whenever a value changes;
// CopyEnv reads it, so every command, the terminal and Claude get them in their
// environment (never on a command line). DopplerNamesFile: the declared names the copy's
// Doppler token supplies (names only, recorded at Start), which aren't shown as missing.

const (
	SecretsFile      = "secrets.env"     // SECRETS_FILE
	DopplerNamesFile = "secrets.doppler" // DOPPLER_NAMES_FILE
)

// SecretValues are the values of the copy's declared secrets that the box has.
func SecretValues(home, copyName string, declared *OMap[string]) map[string]string {
	out := map[string]string{}
	for k, v := range kv(readText(filepath.Join(StateDir(home, copyName), SecretsFile), 1_000_000)) {
		if declared.Has(k) && OptionAllowed(k) && SecretValueOK(v) {
			out[k] = v
		}
	}
	return out
}

// DopplerNames are the declared secrets the copy's Doppler token supplies (recorded at
// its last start).
func DopplerNames(home, copyName string) []string {
	out := []string{}
	text := read(filepath.Join(StateDir(home, copyName), DopplerNamesFile))
	if text == "" {
		text = "[]"
	}
	var names []any
	if err := json.Unmarshal([]byte(text), &names); err != nil {
		return out
	}
	for _, n := range names {
		if s, ok := n.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// recordDopplerNames: which of the copy's declared secrets its Doppler token supplies, in
// the configs the repository reads: `doppler secrets --only-names` (names, never values).
// Kept when Doppler can't be asked.
func recordDopplerNames(home, copyName string, r Recipe, env map[string]string) {
	if !(r.Secrets.Len() > 0 && len(r.Doppler) > 0 && env["DOPPLER_TOKEN"] != "" && which("doppler") != "") {
		return
	}
	have := map[string]bool{}
	for _, ref := range r.Doppler {
		proj, conf, _ := strings.Cut(ref, "/")
		res, err := Run(Cmd{Args: []string{"doppler", "secrets", "--project", proj, "--config", conf, "--only-names", "--json",
			"--no-check-version"}, Capture: true, Timeout: 30 * time.Second, Env: env})
		if err != nil || res.Code != 0 {
			return
		}
		var names any
		if json.Unmarshal(res.Stdout, &names) != nil || names == nil {
			return // JSON null: Python's names is None, so the file is kept as it was
		}
		switch x := names.(type) {
		case []any:
			for _, n := range x {
				if s, ok := n.(string); ok {
					have[s] = true
				}
			}
		case map[string]any:
			for n := range x {
				have[n] = true
			}
		}
	}
	got := []string{}
	for _, n := range r.Secrets.Keys {
		if have[n] {
			got = append(got, n)
		}
	}
	sort.Strings(got)
	os.WriteFile(filepath.Join(StateDir(home, copyName), DopplerNamesFile), []byte(pyjson.String(got)+"\n"), 0o666)
}

// ------------------------------------------------------------------ the environment

var copyKeyJunk = regexp.MustCompile(`[^A-Z0-9]+`)

// CopyKey is copy_key: web-PROJ-116 -> WEB_PROJ_116, for COPY_<KEY>_URL / _PORT.
func CopyKey(name string) string {
	return strings.Trim(copyKeyJunk.ReplaceAllString(strings.ToUpper(name), "_"), "_")
}

// kv is _kv: NAME=value lines (a # line is a comment).
func kv(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "=") && !strings.HasPrefix(line, "#") {
			k, v, _ := strings.Cut(line, "=")
			out[pystr.Strip(k)] = pystr.Strip(v)
		}
	}
	return out
}

var expandRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Expand is expand: ${NAME} -> env[NAME] (empty when unset); nothing else is interpreted.
func Expand(value string, env map[string]string) string {
	return expandRE.ReplaceAllStringFunc(value, func(m string) string {
		return env[m[2:len(m)-1]]
	})
}

func copyPath(home, copyName string) string { return filepath.Join(home, "projects", copyName) }

// CopyEnv is copy_env: what a copy's commands, its terminal and its Claude get, on top of
// the person's own environment: its ports and address (ports.env), every served copy's
// address and port (COPY_<COPY>_URL / _PORT, so linked repositories find each other: yours,
// not someone else's), its repository's seed files' folder (SEED_DIR, when the file has
// [seed_files]), the repository's [env] (with ${...} expanded), then the person's options
// for it, which win, then the values of its [secrets] (a secret without a value stays
// unset).
func CopyEnv(home, copyName string) map[string]string {
	env := map[string]string{}
	root := StateDir(home, "")
	if isDir(root) {
		files, _ := filepath.Glob(filepath.Join(root, "*", "ports.env"))
		sort.Strings(files)
		for _, f := range files {
			p := kv(read(f))
			key := CopyKey(filepath.Base(filepath.Dir(f)))
			if p["PORT"] != "" {
				env["COPY_"+key+"_PORT"] = p["PORT"]
			}
			if p["SITE_URL"] != "" {
				env["COPY_"+key+"_URL"] = p["SITE_URL"]
			}
		}
	}
	for k, v := range kv(read(filepath.Join(StateDir(home, copyName), "ports.env"))) {
		env[k] = v
	}
	copy := copyPath(home, copyName)
	var r *Recipe
	if isFile(filepath.Join(copy, RecipeFile)) {
		x := Detect(copy)
		r = &x
	}
	repo := RepoOf(copy)
	if r != nil && len(r.SeedFiles) > 0 && repo != "" {
		env["SEED_DIR"] = SeedDir(repo)
	}
	if r != nil && r.Env != nil {
		for _, k := range r.Env.Keys {
			with := map[string]string{}
			for a, b := range env {
				with[a] = b
			}
			with["HOME"] = home
			env[k] = Expand(r.Env.M[k], with)
		}
	}
	for k, v := range kv(read(filepath.Join(StateDir(home, copyName), "options.env"))) {
		if OptionAllowed(k) && OptionValueOK(v) {
			env[k] = v
		}
	}
	if r != nil && r.Secrets.Len() > 0 {
		for k, v := range SecretValues(home, copyName, r.Secrets) {
			env[k] = v
		}
	}
	return env
}

// osEnviron is os.environ as a map.
func osEnviron() map[string]string {
	out := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

func merged(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// envFor is _env_for: the person's environment and the copy's, or an exit for a copy that
// has no ports yet.
func envFor(home, copyName string) (map[string]string, error) {
	env := merged(osEnviron(), CopyEnv(home, copyName))
	if _, ok := env["PORT"]; !ok {
		return nil, exitf("%s has no ports: press Start on its card on the dashboard.", copyName)
	}
	return env, nil
}
