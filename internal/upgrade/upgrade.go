// Package upgrade: finds newer releases, and installs one with its migrations
// (lib/tinyguy/upgrade.py).
//
// A machine installs releases of the repository it was cloned from (git tags vX.Y.Z on
// GitHub), or follows `main` when its config says so:
//
//	[upgrade]
//	channel = "release"   # or "main"
//	auto = false          # true: the daily check installs a newer release by itself
//
// `check` (daily, tinyguy-upgrade.timer, through `auto`) asks GitHub for the repository's
// releases and writes /var/lib/tinyguy/upgrade.json: this machine's version, the newest
// release, the notes of every release between them, and the last three versions installed
// here with their notes (Settings → Upgrades). The dashboard shows admins a banner from
// that file.
//
// `run` installs one (as root, from the account helper, the timer, or `dev upgrade`):
//  1. note the commit the machine is on;
//  2. fetch, and switch the checkout to the release (or fast-forward main);
//  3. build the checkout's own bin/tinyguy (setup/build-tinyguy.sh, when the checkout has
//     it): the migrations and setup below run the release's own program;
//  4. run every migration in migrations/ not yet done on this machine, in order, each in a
//     process of its own (`bin/tinyguy migrate run NNNN`; each is recorded in
//     /var/lib/tinyguy/migrations.done); when one ran and a plugin is requested (migration
//     0001: agent messaging is a plugin), check the plugin sources and handle the requests
//     (`tinyguy pluginjob requests`: offered in Settings → Plugins, or installed with
//     [upgrade] auto = true), saying so in the output and upgrade.json;
//  5. run setup/base.sh (as root) and install.sh (as the machine account).
//
// If a step fails, the checkout goes back to the commit from step 1, its program is made
// again and install.sh runs again there, and upgrade.json records the failure and its
// output. A machine several releases behind goes straight to the newest: steps 4 and 5
// bring it up to date, because migrations run in order and every install step makes the
// machine match the release, whatever it was.
//
// `auto` (the daily timer) runs `check`, installs a newer release when [upgrade] auto =
// true, and then, after that step has ended, the coding agents' step (`tinyguy agentjob
// daily`): their version check, and with [agents] auto_update = true, their newer
// versions; then the plugins' step (`tinyguy pluginjob daily`): every plugin source
// fetched, newer plugin versions counted for the dashboard, and a requested plugin
// installed once its source has a compatible release. The steps never run at the same
// time.
//
//	tinyguy upgrade check | status | run [--to vX.Y.Z] | auto
package upgrade

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/version"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

var (
	// StatePath is upgrade.json: the last check, and the upgrade running or the last one.
	StatePath = env("TINYGUY_UPGRADE_STATE", "/var/lib/tinyguy/upgrade.json")
	// DonePath is migrations.done: one line per migration done on this machine.
	DonePath = env("TINYGUY_MIGRATIONS_DONE", "/var/lib/tinyguy/migrations.done")
)

// MigrationsDir is the checkout's migrations/ folder.
func MigrationsDir() string { return filepath.Join(config.RepoRoot, "migrations") }

// Binary is the checkout's own program, which runs migrations and the jobs after an
// upgrade: a new process of the release just checked out, never this one (the upgrader
// runs as the release it upgrades from).
var Binary = func() string { return filepath.Join(config.RepoRoot, "bin", "tinyguy") }

// TagRE is a release tag: vX.Y.Z.
var TagRE = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)

// Terminal color and cursor codes (install.sh and setup/base.sh color their output): CSI
// sequences such as ESC[32m, OSC sequences, character-set choices such as ESC(B (tput
// sgr0 writes one), and two-character escapes.
var ansiRE = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()*+][0-9A-Za-z]|\x1b[@-Z\\-_]`)

// StripANSI is text without terminal escape codes, for output that is stored and shown on
// a page.
func StripANSI(text string) string { return ansiRE.ReplaceAllString(text, "") }

// Error is UpgradeError: why a check or an upgrade didn't work, for the person.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// ---------------------------------------------------------------- settings

// Settings is [upgrade] as the upgrader reads it: channel ("release" or "main") and auto.
type Settings struct {
	Channel string `json:"channel"`
	Auto    bool   `json:"auto"`
}

// ReadSettings is [upgrade] from the machine's config (path "" = the config's path):
// channel ("release" or "main") and auto. Anything unreadable is the defaults.
func ReadSettings(path string) Settings {
	raw := map[string]any{}
	if path == "" {
		if p, err := config.Path("", ""); err == nil {
			path = p
		}
	}
	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			if d, err := config.LoadsTOML(string(b)); err == nil {
				if m, ok := d["upgrade"].(map[string]any); ok {
					raw = m
				}
			}
		}
	}
	s := Settings{Channel: "release"}
	if ch, ok := raw["channel"].(string); ok && (ch == "release" || ch == "main") {
		s.Channel = ch
	}
	s.Auto = raw["auto"] == true
	return s
}

// settingsFn is ReadSettings("") (tests replace it).
var settingsFn = func() Settings { return ReadSettings("") }

// ---------------------------------------------------------------- versions and releases

// ParseTag is a release tag's numbers; ok false when tag isn't vX.Y.Z.
func ParseTag(tag string) (v [3]int, ok bool) {
	m := TagRE.FindStringSubmatch(tag)
	if m == nil {
		return v, false
	}
	for i := range 3 {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func tagLess(a, b [3]int) bool {
	for i := range 3 {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

var githubRE = regexp.MustCompile(`github\.com[:/]([^/]+)/([^/]+?)(?:\.git)?$`)

// GithubRepo is owner/name of the repository the checkout at root ("" = config.RepoRoot)
// was cloned from.
func GithubRepo(root string) (string, error) {
	if root == "" {
		root = config.RepoRoot
	}
	out, _ := exec.Command("git", "-c", "safe.directory="+root, "-C", root, "remote", "get-url", "origin").Output()
	url := pystr.Strip(string(out))
	m := githubRE.FindStringSubmatch(url)
	if m == nil {
		if url == "" {
			url = "(none)"
		}
		return "", errorf("the checkout's origin isn't a GitHub repository: %s", url)
	}
	return m[1] + "/" + m[2], nil
}

var githubRepoFn = func() (string, error) { return GithubRepo("") }

// Release is one published release, as upgrade.json lists it.
type Release struct {
	Tag   string `json:"tag"`
	Name  string `json:"name"`
	Notes string `json:"notes"`
	URL   string `json:"url"`
	Date  string `json:"date"`
}

func (r Release) ordered() *pyjson.Ordered {
	return pyjson.NewOrdered("tag", r.Tag, "name", r.Name, "notes", r.Notes, "url", r.URL, "date", r.Date)
}

// Opener does one HTTP request (tests: a fake GitHub).
type Opener func(req *http.Request) (*http.Response, error)

// DefaultOpener asks the network, with a 30 second limit.
var DefaultOpener Opener = (&http.Client{Timeout: 30 * time.Second}).Do

// HTTPError is a status GitHub answered that isn't a release list (urllib's HTTPError).
type HTTPError struct {
	Code int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("HTTP Error %d: %s", e.Code, http.StatusText(e.Code))
}

// FetchReleases is the repository's published releases, newest first. GitHub's answer is
// kept in cache ("" = upgrade-releases.json next to StatePath) with its ETag and asked for
// again with If-None-Match: an unchanged list (304) isn't counted in GitHub's hourly
// limit, so the Upgrades page can check every 30 seconds.
func FetchReleases(repo string, opener Opener, cache string) ([]Release, error) {
	if opener == nil {
		opener = DefaultOpener
	}
	if cache == "" {
		cache = filepath.Join(filepath.Dir(StatePath), "upgrade-releases.json")
	}
	kept := map[string]any{}
	if b, err := os.ReadFile(cache); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if dec.Decode(&kept) != nil || kept == nil || kept["repo"] != repo {
			kept = map[string]any{}
		}
	}
	req, err := http.NewRequest("GET", "https://api.github.com/repos/"+repo+"/releases?per_page=100", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "tinyguy-upgrade")
	if etag, _ := kept["etag"].(string); etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := opener(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var data []any
	etag := ""
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		dec := json.NewDecoder(resp.Body)
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("GitHub's answer isn't JSON: %v", err)
		}
		list, ok := v.([]any)
		if !ok {
			return nil, errors.New("GitHub's answer isn't a list of releases")
		}
		data = list
		etag = resp.Header.Get("ETag")
	case resp.StatusCode == 304 && isList(kept["data"]):
		data = kept["data"].([]any)
	case resp.StatusCode == 404:
		return nil, errorf("GitHub has no public repository %s (a private one needs no release check)", repo)
	default:
		return nil, &HTTPError{resp.StatusCode}
	}
	if etag != "" {
		if os.MkdirAll(filepath.Dir(cache), 0o755) == nil {
			tmp := strings.TrimSuffix(cache, filepath.Ext(cache)) + ".tmp"
			b, err := pyjson.Dumps(pyjson.NewOrdered("repo", repo, "etag", etag, "data", data), pyjson.Default)
			if err == nil && os.WriteFile(tmp, b, 0o644) == nil {
				_ = os.Rename(tmp, cache)
			}
		}
	}
	out := []Release{}
	for _, x := range data {
		d, ok := x.(map[string]any)
		if !ok {
			continue
		}
		tag, _ := d["tag_name"].(string)
		if pystr.Truthy(d["draft"]) || pystr.Truthy(d["prerelease"]) {
			continue
		}
		if _, ok := ParseTag(tag); !ok {
			continue
		}
		r := Release{Tag: tag, Name: tag}
		if s, ok := d["name"].(string); ok && s != "" {
			r.Name = s
		}
		r.Notes, _ = d["body"].(string)
		r.URL, _ = d["html_url"].(string)
		r.Date, _ = d["published_at"].(string)
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, _ := ParseTag(out[i].Tag)
		b, _ := ParseTag(out[j].Tag)
		return tagLess(b, a)
	})
	return out, nil
}

func isList(v any) bool { _, ok := v.([]any); return ok }

// Pending is the releases newer than this machine's, newest first.
func Pending(releases []Release, currentTag string) []Release {
	cur, _ := ParseTag(currentTag) // (0, 0, 0) when it isn't one
	out := []Release{}
	for _, r := range releases {
		if t, _ := ParseTag(r.Tag); tagLess(cur, t) {
			out = append(out, r)
		}
	}
	return out
}

// Durations is how many recent upgrades' lengths are kept, for the estimate (Progress).
const Durations = 5

// ProgressInfo is what everyone's page shows while an upgrade runs.
type ProgressInfo struct {
	Running  bool   `json:"running"`
	Started  int64  `json:"started"`
	Finished int64  `json:"finished"`
	Failed   bool   `json:"failed"`
	Target   string `json:"target"`
	Estimate int64  `json:"estimate"`
}

// num is a JSON number's value (Python's isinstance(x, (int, float))).
func num(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// intOf is Python's int(st.get(k) or 0) for a number (0 for anything else).
func intOf(v any) int64 {
	f, _ := num(v)
	return int64(f) // int() truncates toward zero
}

// truthy is Python's bool(x), an object read from upgrade.json included.
func truthy(v any) bool {
	if o, ok := v.(*pyjson.Ordered); ok {
		return o != nil && o.Len() > 0
	}
	return pystr.Truthy(v)
}

func get(st *pyjson.Ordered, k string) any {
	v, _ := st.Get(k)
	return v
}

// Progress is what everyone's page shows while an upgrade runs: running, when it started,
// the release it installs, and the estimate: the average length of the last Durations
// upgrades that worked (0 when none is recorded; before durations were kept, the last
// one's length). st nil reads the state.
func Progress(st *pyjson.Ordered) ProgressInfo {
	if st == nil {
		st = ReadState()
	}
	var took []int64
	if list, ok := get(st, "durations").([]any); ok {
		for _, x := range list {
			if f, ok := num(x); ok && f > 0 {
				took = append(took, int64(f))
			}
		}
	}
	started, _ := num(get(st, "started"))
	finished, _ := num(get(st, "finished"))
	if len(took) == 0 && !truthy(get(st, "error")) && finished > started && started > 0 && !truthy(get(st, "running")) {
		took = []int64{intOf(get(st, "finished")) - intOf(get(st, "started"))}
	}
	var est int64
	if len(took) > 0 {
		var sum int64
		for _, t := range took {
			sum += t
		}
		est = int64(math.RoundToEven(float64(sum) / float64(len(took)))) // Python's round()
	}
	target := ""
	if v := get(st, "target"); truthy(v) {
		target = pystr.Str(v)
	}
	return ProgressInfo{
		Running: truthy(get(st, "running")), Started: intOf(get(st, "started")),
		Finished: intOf(get(st, "finished")), Failed: truthy(get(st, "error")) && !truthy(get(st, "running")),
		Target: target, Estimate: est,
	}
}

// ReadState is upgrade.json, its keys in the file's order (empty when it can't be read).
func ReadState() *pyjson.Ordered {
	b, err := os.ReadFile(StatePath)
	if err != nil {
		return pyjson.NewOrdered()
	}
	v, err := decodeOrdered(b)
	if o, ok := v.(*pyjson.Ordered); ok && err == nil {
		return o
	}
	return pyjson.NewOrdered()
}

// WriteState writes upgrade.json (mode 644) in one step.
func WriteState(st *pyjson.Ordered) error {
	if err := os.MkdirAll(filepath.Dir(StatePath), 0o755); err != nil {
		return err
	}
	b, err := pyjson.Dumps(st, pyjson.Options{Indent: 1, ASCII: true})
	if err != nil {
		return err
	}
	tmp := strings.TrimSuffix(StatePath, filepath.Ext(StatePath)) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, StatePath)
}

// ReleasesFor is how Check asks for the releases (FetchReleases with the defaults).
type ReleasesFor func(repo string) ([]Release, error)

func defaultReleases(repo string) ([]Release, error) { return FetchReleases(repo, nil, "") }

// currentFn is this checkout's version (tests replace it).
var currentFn = version.Current

// Check compares this machine with the repository's releases and keeps the answer for the
// dashboard. releasesFor nil is FetchReleases. The state's write failing is an error.
func Check(releasesFor ReleasesFor) (*pyjson.Ordered, error) {
	if releasesFor == nil {
		releasesFor = defaultReleases
	}
	v := currentFn()
	s := settingsFn()
	st := ReadState()
	repo, err := githubRepoFn()
	var rel []Release
	if err == nil {
		rel, err = releasesFor(repo)
	}
	if err != nil {
		st.Set("checked", time.Now().Unix())
		st.Set("check_error", pystr.Head(err.Error(), 300))
		return st, WriteState(st)
	}
	newer := Pending(rel, v.Tag)
	latest := ""
	if len(rel) > 0 {
		latest = rel[0].Tag
	}
	avail := []any{}
	for _, r := range newer {
		avail = append(avail, r.ordered())
	}
	st.Set("checked", time.Now().Unix())
	st.Set("check_error", "")
	st.Set("repo", repo)
	st.Set("channel", s.Channel)
	st.Set("auto", s.Auto)
	st.Set("current", v.Version)
	st.Set("current_tag", v.Tag)
	st.Set("latest", latest)
	st.Set("available", avail)
	if !truthy(get(st, "running")) { // a running upgrade may still go back
		st.Set("installed", installedNow(st, v.Tag, rel))
	}
	return st, WriteState(st)
}

// Installed is how many of the versions installed on this machine are kept with their notes.
const Installed = 3

// installedTag is one version installed here, and when (0: not known).
type installedTag struct {
	tag string
	at  int64
}

// headMovesFn is the checkout's record of where HEAD moved, newest first, one
// "HEAD@{<unix time>}|<what>" per line (tests replace it).
var headMovesFn = func() string {
	return version.Git("log", "-g", "--date=unix", "--format=%gd|%gs", "HEAD")
}

var (
	movedToTag    = regexp.MustCompile(`^HEAD@\{(\d+)\}\|checkout: moving from \S+ to refs/tags/(\S+)$`)
	movedToCommit = regexp.MustCompile(`^HEAD@\{\d+\}\|checkout: moving from \S+ to [0-9a-f]{40}$`)
)

// installsFromGit is the releases the upgrader switched the checkout to, newest first. One
// followed by a move to a commit failed and went back (Run), so it isn't listed.
func installsFromGit() []installedTag {
	out := []installedTag{}
	wentBack := false
	for _, line := range strings.Split(headMovesFn(), "\n") {
		if m := movedToTag.FindStringSubmatch(line); m != nil {
			if _, ok := ParseTag(m[2]); ok && !wentBack {
				at, _ := strconv.ParseInt(m[1], 10, 64)
				out = append(out, installedTag{m[2], at})
			}
		}
		wentBack = movedToCommit.MatchString(line)
	}
	return out
}

// installedNow is upgrade.json's "installed": the last Installed versions installed here,
// newest first, each release's fields and "installed" (when, 0 when not known). What was
// recorded stays, with the notes as GitHub has them; current goes in front when it isn't
// there. Nothing recorded: the checkout's own record of its releases says what came before.
func installedNow(st *pyjson.Ordered, current string, rel []Release) []any {
	kept := map[string]Release{}
	var list []installedTag
	recorded, _ := get(st, "installed").([]any)
	for _, x := range recorded {
		if o, ok := x.(*pyjson.Ordered); ok {
			s := func(k string) string { v, _ := get(o, k).(string); return v }
			kept[s("tag")] = Release{Tag: s("tag"), Name: s("name"), Notes: s("notes"), URL: s("url"), Date: s("date")}
			list = append(list, installedTag{s("tag"), intOf(get(o, "installed"))})
		}
	}
	if current != "" && (len(list) == 0 || list[0].tag != current) {
		moves := installsFromGit()
		next := installedTag{tag: current}
		if len(moves) > 0 && moves[0].tag == current {
			next.at = moves[0].at
		} else if len(list) > 0 {
			next.at = time.Now().Unix()
		}
		if len(list) == 0 {
			list = moves
		}
		list = append([]installedTag{next}, list...)
	}
	for _, r := range rel {
		kept[r.Tag] = r
	}
	out := []any{}
	seen := map[string]bool{}
	for _, i := range list {
		if seen[i.tag] || len(out) == Installed {
			continue
		}
		seen[i.tag] = true
		r, ok := kept[i.tag]
		if !ok {
			r = Release{Tag: i.tag, Name: i.tag}
		}
		out = append(out, r.ordered().Set("installed", i.at))
	}
	return out
}

var checkFn = func() (*pyjson.Ordered, error) { return Check(nil) }

// ---------------------------------------------------------------- migrations

// MigrationFiles is migrations/NNNN-name.py in folder ("" = MigrationsDir()), in order.
// The files stay Python shims, so that a Python upgrader can run them too (PORT.md
// section 7); their work is `tinyguy migrate run NNNN`.
func MigrationFiles(folder string) []string {
	if folder == "" {
		folder = MigrationsDir()
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if len(n) < 8 || !strings.HasSuffix(n, ".py") || n[4] != '-' {
			continue
		}
		if !allDigits(n[:4]) {
			continue
		}
		out = append(out, filepath.Join(folder, n))
	}
	sort.Strings(out)
	return out
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// DoneIDs is the migrations recorded as done (path "" = DonePath): their numbers.
func DoneIDs(path string) map[string]bool {
	if path == "" {
		path = DonePath
	}
	out := map[string]bool{}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range pystr.SplitLines(string(b), false) {
		if f := pystr.Split(line); len(f) > 0 {
			out[f[0]] = true
		}
	}
	return out
}

func stem(path string) string { return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)) }

// MigrationTimeout is how long one migration may run.
const MigrationTimeout = 1800 * time.Second

// runMigration runs one migration in a new process of the checkout's own program
// (`bin/tinyguy migrate run NNNN`): this process may be the previous release (the upgrader
// runs as the release it upgrades from), and a migration must run the release it belongs
// to. The child writes its log lines on stderr and its note as the last line on stdout; a
// failure is a non-zero exit with the reason as stderr's last line.
var runMigration = func(f string, log func(string)) (string, error) {
	mid := strings.SplitN(stem(f), "-", 2)[0]
	ctx, cancel := context.WithTimeout(context.Background(), MigrationTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, Binary(), "migrate", "run", mid)
	cmd.Env = append(os.Environ(), "TINYGUY_REPO="+config.RepoRoot)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	for _, line := range pystr.SplitLines(stderr.String(), false) {
		log(line)
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("timed out after %d seconds", int(MigrationTimeout.Seconds()))
	}
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return "", err
		}
		lines := pystr.SplitLines(pystr.Strip(stderr.String()), false)
		if len(lines) == 0 {
			return "", fmt.Errorf("exit status %d", ee.ExitCode())
		}
		return "", errors.New(lines[len(lines)-1])
	}
	lines := pystr.SplitLines(pystr.Strip(stdout.String()), false)
	if len(lines) == 0 {
		return "", nil
	}
	return lines[len(lines)-1], nil
}

// RunMigrations runs every migration not yet done here, in order (folder "" =
// MigrationsDir(), donePath "" = DonePath). Each is safe to run twice. It stops at the
// first failure (an *Error). Returns the migrations that ran.
func RunMigrations(folder, donePath string, log func(string)) ([]string, error) {
	if donePath == "" {
		donePath = DonePath
	}
	done := DoneIDs(donePath)
	ran := []string{}
	for _, f := range MigrationFiles(folder) {
		st := stem(f)
		mid := strings.SplitN(st, "-", 2)[0]
		if done[mid] {
			continue
		}
		note, err := runMigration(f, log)
		if err != nil { // a migration's own failure stops the upgrade
			return ran, errorf("migration %s failed: %s", filepath.Base(f), err)
		}
		if err := os.MkdirAll(filepath.Dir(donePath), 0o755); err != nil {
			return ran, err
		}
		fh, err := os.OpenFile(donePath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			return ran, err
		}
		_, err = fmt.Fprintf(fh, "%s %s %d\n", mid, st, time.Now().Unix())
		if cerr := fh.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return ran, err
		}
		if note == "" {
			note = "done"
		}
		log(fmt.Sprintf("migration %s: %s", filepath.Base(f), note))
		ran = append(ran, st)
	}
	return ran, nil
}

var runMigrationsFn = func(log func(string)) ([]string, error) { return RunMigrations("", "", log) }

// ---------------------------------------------------------------- installing a release

// git runs git in the checkout (as asUser through sudo, when given) and returns its
// trimmed output.
var gitFn = func(asUser string, args ...string) (string, error) {
	root := config.RepoRoot
	cmd := append([]string{"git", "-c", "safe.directory=" + root, "-C", root}, args...)
	if asUser != "" {
		cmd = append([]string{"sudo", "-u", asUser, "-H"}, cmd...)
	}
	c := exec.Command(cmd[0], cmd[1:]...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return "", err // git or sudo isn't there: an OSError in the Python
		}
		msg := stderr.String()
		if msg == "" {
			msg = stdout.String()
		}
		return "", errorf("git %s: %s", strings.Join(args, " "), pystr.Head(pystr.Strip(msg), 300))
	}
	return pystr.Strip(stdout.String()), nil
}

// runCombined runs a command with its output and errors together; an error only when it
// couldn't start.
var runCombined = func(cmd []string, dir string) (int, string, error) {
	c := exec.Command(cmd[0], cmd[1:]...)
	c.Dir = dir
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), out.String(), nil
		}
		return 0, "", err
	}
	return 0, out.String(), nil
}

func lastLines(text string, n int) string {
	lines := pystr.SplitLines(text, false)
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// runSetup runs setup/base.sh (as root) and install.sh (as the machine account), logging
// all of their output (the state file keeps the last 8000 characters).
var runSetup = func(owner string, log func(string)) error {
	root := config.RepoRoot
	for _, cmd := range [][]string{
		{"bash", filepath.Join(root, "setup", "base.sh"), "--admin", owner},
		{"sudo", "-u", owner, "-H", "bash", "-lc", "cd " + root + " && ./install.sh"},
	} {
		rc, out, err := runCombined(cmd, "")
		if err != nil {
			return err
		}
		out = pystr.Strip(StripANSI(out))
		log(out)
		if rc != 0 {
			return errorf("%s failed:\n%s", strings.Join(cmd[:3], " "), lastLines(out, 15))
		}
	}
	return nil
}

// prepareBinary builds the checkout's own bin/tinyguy for the commit it is on, before
// anything runs it (the migrations, setup): setup/build-tinyguy.sh, when the checkout has
// it. bin/tinyguy isn't in git, so a checkout switched to another commit still has the
// program of the one before until this runs. It runs as root: the script builds as the
// checkout's owner (the build cache and downloads in the owner's home, bin/tinyguy the
// owner's), and installs the Go toolchain when there is none. A checkout without the
// script (a release from before the Go program, when an upgrade goes back to one) needs
// no program.
var prepareBinary = func(owner string, log func(string)) error {
	script := filepath.Join(config.RepoRoot, "setup", "build-tinyguy.sh")
	if !isRegular(script) {
		return nil
	}
	rc, out, err := runCombined([]string{"bash", script}, config.RepoRoot)
	if err != nil {
		return err
	}
	out = pystr.Strip(StripANSI(out))
	if out != "" {
		log(out)
	}
	if rc != 0 {
		return errorf("setup/build-tinyguy.sh failed:\n%s", lastLines(out, 15))
	}
	return nil
}

func isRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

var (
	geteuid = os.Geteuid
	// ownerOf is the account that owns the checkout (the machine account).
	ownerOf = func(path string) (string, error) {
		fi, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return "", errors.New("no owner for " + path)
		}
		p, err := pwd.ByUID(int(st.Uid))
		if err != nil {
			return "", err
		}
		return p.Name, nil
	}
	fetchReleasesFn = func(repo string) ([]Release, error) { return FetchReleases(repo, nil, "") }
)

// Run installs a release (the newest, or to), or the newest main on the main channel.
// It returns the state afterwards. A failure is an *Error, after the checkout went back.
func Run(to string, log func(string)) (*pyjson.Ordered, error) {
	if geteuid() != 0 {
		return nil, errorf("upgrades run as root (dev upgrade uses sudo)")
	}
	owner, err := ownerOf(config.RepoRoot) // the machine account owns the checkout
	if err != nil {
		return nil, err
	}
	s := settingsFn()
	st := ReadState()
	before, err := gitFn("", "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if !truthy(get(st, "durations")) { // from before lengths were kept: the last one that worked
		if last := Progress(st).Estimate; last != 0 {
			st.Set("durations", []any{last})
		}
	}
	st.Set("running", true)
	st.Set("started", time.Now().Unix())
	st.Set("error", "")
	st.Set("output", "")
	st.Set("target", "")
	if err := WriteState(st); err != nil {
		return nil, err
	}
	var lines []string
	say := func(m string) {
		lines = append(lines, StripANSI(m))
		log(m)
	}
	err = install(st, s, to, owner, say)
	if err != nil {
		var ue *Error
		if !errors.As(err, &ue) { // GitHub didn't answer properly
			err = errorf("couldn't read the releases: %s", err)
		}
		say("failed: " + err.Error())
		// back where it was
		gerr := func() error {
			if _, err := gitFn(owner, "checkout", "--quiet", before); err != nil {
				return err
			}
			if err := prepareBinary(owner, say); err != nil {
				return err
			}
			return runSetup(owner, say)
		}()
		if gerr != nil {
			say("going back failed too: " + gerr.Error())
		} else {
			say("went back to " + pystr.Head(before, 7))
		}
		st.Set("running", false)
		st.Set("error", pystr.Head(err.Error(), 2000))
		st.Set("output", pystr.Tail(strings.Join(lines, "\n"), 8000))
		st.Set("finished", time.Now().Unix())
		_ = WriteState(st)
		return nil, err
	}
	now := time.Now().Unix()
	started := intOf(get(st, "started"))
	if started == 0 {
		started = now
	}
	took := now - started
	durations, _ := get(st, "durations").([]any)
	if took > 0 {
		durations = append(append([]any{}, durations...), took)
	}
	if durations == nil {
		durations = []any{}
	}
	if len(durations) > Durations {
		durations = durations[len(durations)-Durations:]
	}
	st.Set("running", false)
	st.Set("error", "")
	st.Set("output", pystr.Tail(strings.Join(lines, "\n"), 8000))
	st.Set("finished", now)
	st.Set("durations", durations)
	if err := WriteState(st); err != nil {
		return nil, err
	}
	_, _ = checkFn() // the banner reflects the new version
	return ReadState(), nil
}

// install is Run's steps after the state says it is running.
func install(st *pyjson.Ordered, s Settings, to, owner string, say func(string)) error {
	if _, err := gitFn(owner, "fetch", "--tags", "--prune", "--quiet", "origin"); err != nil {
		return err
	}
	var target string
	if s.Channel == "main" && to == "" {
		if _, err := gitFn(owner, "checkout", "--quiet", "main"); err != nil {
			return err
		}
		if _, err := gitFn(owner, "merge", "--ff-only", "--quiet", "origin/main"); err != nil {
			return err
		}
		target = "main"
	} else {
		// Only a release GitHub lists as published (not a draft or prerelease, not just
		// any tag someone pushed), whose commit is on main.
		repo, err := githubRepoFn()
		if err != nil {
			return err
		}
		rel, err := fetchReleasesFn(repo)
		if err != nil {
			return err
		}
		tagList, err := gitFn("", "tag", "--list", "v*")
		if err != nil {
			return err
		}
		tags := map[string]bool{}
		for _, t := range pystr.Split(tagList) {
			tags[t] = true
		}
		if len(rel) == 0 {
			return errorf("this repository has no published releases yet")
		}
		target = to
		if target == "" {
			target = rel[0].Tag
		}
		published := false
		for _, r := range rel {
			published = published || r.Tag == target
		}
		if !published {
			return errorf("%s isn't a published release", target)
		}
		if !tags[target] {
			return errorf("the release %s has no tag in the repository", target)
		}
		if _, err := gitFn("", "merge-base", "--is-ancestor", "refs/tags/"+target+"^{commit}", "origin/main"); err != nil {
			var ue *Error
			if errors.As(err, &ue) {
				return errorf("the release %s isn't on main", target)
			}
			return err
		}
		if _, err := gitFn(owner, "checkout", "--quiet", "refs/tags/"+target); err != nil {
			return err
		}
	}
	say("switched to " + target)
	st.Set("target", target)
	if err := WriteState(st); err != nil {
		return err
	}
	if err := prepareBinary(owner, say); err != nil {
		return err
	}
	ran, err := runMigrationsFn(say)
	if err != nil {
		return err
	}
	if len(ran) > 0 {
		notes := pluginsRequestsFn(say)
		anyNotes := make([]any, len(notes))
		for i, n := range notes {
			anyNotes[i] = n
		}
		st.Set("plugin_notes", anyNotes)
		if err := WriteState(st); err != nil {
			return err
		}
	}
	return runSetup(owner, say)
}

// job runs `bin/tinyguy <args>` of the checkout in a new process (so it runs the code an
// upgrade just installed), in /, its output logged. Returns its output and exit status.
func job(log func(string), args ...string) (string, int) {
	rc, out, err := runCombined(append([]string{Binary()}, args...), "/")
	if err != nil {
		log(err.Error())
		return "", 127
	}
	out = pystr.Strip(StripANSI(out))
	if out != "" {
		log(out)
	}
	return out, rc
}

// AgentsDaily is the daily timer's second step: the coding agents' version check and,
// when [agents] auto_update = true, their updates (`tinyguy agentjob daily`). It starts
// after Tiny Guy's own upgrade step has ended, so the two never overlap, and in a new
// process, so it runs the code an upgrade just installed. A failure here is logged; it
// doesn't change the upgrade's result.
func AgentsDaily(log func(string)) {
	if _, rc := job(log, "agentjob", "daily"); rc != 0 {
		log(fmt.Sprintf("agents: the daily check failed (exit %d)", rc))
	}
}

// PluginsRequests runs right after an upgrade's migrations: when a plugin is requested
// (plugins.json "pending"), `tinyguy pluginjob requests` (the plugin sources checked; each
// request offered to admins, who install it with a click), in a new process running the
// release just checked out. Returns its lines about requests, which the upgrade banner
// shows. A failure here is logged; it doesn't stop the upgrade.
func PluginsRequests(log func(string)) []string {
	if !pluginsPending() {
		return []string{}
	}
	out, rc := job(log, "pluginjob", "requests")
	if rc != 0 {
		log(fmt.Sprintf("plugins: the check after the migrations failed (exit %d)", rc))
	}
	notes := []string{}
	for _, line := range pystr.SplitLines(out, false) {
		if strings.Contains(line, "Settings → Plugins") || strings.Contains(line, " installed") {
			notes = append(notes, line)
		}
	}
	if len(notes) > 10 {
		notes = notes[:10]
	}
	return notes
}

var pluginsRequestsFn = PluginsRequests

// pluginsPending is whether plugins.json has a request (tests replace it).
var pluginsPending = func() bool { return len(plugins.ReadStateOrEmpty("")["pending"]) > 0 }

// PluginsDaily is the daily timer's third step: `tinyguy pluginjob daily`, in a new
// process, after the agents' step. A failure here is logged; it doesn't change the
// upgrade's result.
func PluginsDaily(log func(string)) {
	if _, rc := job(log, "pluginjob", "daily"); rc != 0 {
		log(fmt.Sprintf("plugins: the daily check failed (exit %d)", rc))
	}
}

// lineWriter is print() to w.
func lineWriter(w io.Writer) func(string) {
	bw := bufio.NewWriter(w)
	return func(s string) {
		fmt.Fprintln(bw, s)
		bw.Flush()
	}
}

// Running is bool(read_state().get("running")): upgrade.json says an upgrade is running.
func Running() bool { return truthy(get(ReadState(), "running")) }
