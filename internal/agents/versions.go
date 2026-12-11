package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Public is what the dashboard shows of an agent.
func Public(a *Agent, on bool) *pyjson.Ordered {
	return pyjson.NewOrdered("id", a.ID, "label", a.Label, "on", on, "install", a.Install, "version", a.Version,
		"needs", a.Needs, "remote_control", a.RemoteControl, "untested", a.Untested,
		"updates_itself", a.ID == "claude", "exact", a.Exact, "full_label", a.DisplayLabel())
}

// ------------------------------------------------------------------ versions

var versionParts = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)(?:-(.+))?$`)

// cmpNum compares two strings of digits as numbers (of any length, as Python's int).
func cmpNum(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// CompareVersions orders two versions: numbers compared as numbers, a release after its
// pre-releases (1.2.3-beta.1 < 1.2.3). Anything that isn't a version sorts first. -1, 0, 1.
// (The Python's version_key.)
func CompareVersions(a, b string) int {
	ma, mb := versionParts.FindStringSubmatch(a), versionParts.FindStringSubmatch(b)
	switch {
	case ma == nil && mb == nil:
		return 0
	case ma == nil:
		return -1
	case mb == nil:
		return 1
	}
	for i := 1; i <= 3; i++ {
		if c := cmpNum(ma[i], mb[i]); c != 0 {
			return c
		}
	}
	// a release (no pre-release part) after its pre-releases
	preA, preB := ma[4] != "", mb[4] != ""
	if preA != preB {
		if preA {
			return -1
		}
		return 1
	}
	if !preA {
		return 0
	}
	pa, pb := strings.Split(ma[4], "."), strings.Split(mb[4], ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		da, db := isDigits(pa[i]), isDigits(pb[i])
		switch {
		case da && db:
			if c := cmpNum(pa[i], pb[i]); c != 0 {
				return c
			}
		case da:
			return -1 // a number before a word
		case db:
			return 1
		default:
			if c := strings.Compare(pa[i], pb[i]); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(pa) < len(pb):
		return -1
	case len(pa) > len(pb):
		return 1
	}
	return 0
}

// Newer reports whether version a is newer than b.
func Newer(a, b string) bool { return CompareVersions(a, b) > 0 }

// Wanted is the version Tiny Guy installs of a on this machine: the version an admin chose
// ([agents] <id>_version) or the one pinned here, whichever is newer. "" for Claude Code,
// which updates itself.
func Wanted(a *Agent, c *config.Config) string {
	if a.ID == "claude" {
		return ""
	}
	chosen := c.Agents.Version(a.ID)
	if chosen != "" && Newer(chosen, a.Version) {
		return chosen
	}
	return a.Version
}

var findVersionRE = regexp.MustCompile(`\b[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z][0-9A-Za-z._]*)?`)

// FindVersion is the first version in a program's --version output ("" when there is none).
func FindVersion(text string) string {
	m := findVersionRE.FindString(text)
	if m != "" && VersionRE.MatchString(m) {
		return m
	}
	return ""
}

// HTTPGet reads up to 64 KiB of a URL (tests replace it). An answer other than 2xx is an
// error, as urllib's HTTPError.
var HTTPGet = httpGet

func httpGet(url string) (string, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "tinyguy-agents")
	req.Header.Set("Accept", "application/json, text/plain")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", errors.New(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)+" "))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return "", err
	}
	return strings.ToValidUTF8(string(b), "�"), nil
}

// Fetcher is FetchLatest's form (the helper's FetchLatest seam).
type Fetcher func(a *Agent) (string, error)

// FetchLatest is the newest published version of a, from LatestURLs (the first that
// answers). An error when none gives a version.
func FetchLatest(a *Agent) (string, error) {
	why := "no source"
	for _, url := range LatestURLs[a.ID] {
		body, err := HTTPGet(url)
		if err != nil {
			why = url + ": " + err.Error()
			continue
		}
		var v string
		if strings.HasPrefix(url, "https://registry.npmjs.org/") || strings.HasSuffix(url, ".json") {
			var d any
			if json.Unmarshal([]byte(body), &d) == nil {
				if m, ok := d.(map[string]any); ok {
					if x, ok := m["version"]; ok {
						v = pystr.Str(x)
					}
				}
			}
		} else {
			lines := pystr.SplitLines(pystr.Strip(body), false)
			if len(lines) > 0 {
				v = pystr.Strip(lines[0])
			}
		}
		if VersionRE.MatchString(v) {
			return v, nil
		}
		why = url + " didn't give a version"
	}
	return "", errors.New(why)
}

// ReadVersions is the version check's file as it was written ({} when it can't be read).
// path "" = VersionsPath.
func ReadVersions(path string) map[string]any {
	if path == "" {
		path = VersionsPath
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var d map[string]any
	if dec.Decode(&d) != nil || d == nil {
		return map[string]any{}
	}
	return d
}

// WriteVersions writes the version check's file (mode 644, replaced in one step).
func WriteVersions(d any, path string) error {
	if path == "" {
		path = VersionsPath
	}
	return writeJSON(path, d)
}

// writeJSON is a state file: json indent=1, through <name without suffix>.tmp, mode 644.
func writeJSON(path string, d any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := pyjson.Dumps(d, pyjson.Options{Indent: 1, ASCII: true})
	if err != nil {
		return err
	}
	tmp := strings.TrimSuffix(path, filepath.Ext(path)) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// AgentVersions is one agent's entry of the version check.
type AgentVersions struct {
	Label     string
	On        bool
	Pinned    string
	Chosen    string
	Wanted    string
	Latest    string
	Error     string
	Update    bool
	Machine   bool              // a machine-wide agent: Installed is the machine's, no People
	People    map[string]string // per person: {login: version} ("" = not installed)
	Installed string            // the machine's, or the oldest of the people's
}

// MarshalJSON writes the Python's dict in its order.
func (d AgentVersions) MarshalJSON() ([]byte, error) {
	o := pyjson.NewOrdered("label", d.Label, "on", d.On, "pinned", d.Pinned, "chosen", d.Chosen,
		"wanted", d.Wanted, "latest", d.Latest, "error", d.Error, "update", d.Update)
	if d.Machine {
		o.Set("installed", d.Installed)
	} else {
		people := d.People
		if people == nil {
			people = map[string]string{}
		}
		o.Set("people", people)
		o.Set("installed", d.Installed)
	}
	return o.MarshalJSON()
}

// VersionCheck is CheckVersions' result (the version check's file).
type VersionCheck struct {
	Checked    int64
	AutoUpdate bool
	Agents     map[string]*AgentVersions // by id; written in Order
}

// MarshalJSON writes {"checked", "auto_update", "agents": {id: ...}} in the Python's order.
func (v VersionCheck) MarshalJSON() ([]byte, error) {
	agents := pyjson.NewOrdered()
	for _, id := range Order {
		if d, ok := v.Agents[id]; ok {
			agents.Set(id, d)
		}
	}
	for _, id := range sortedKeys(v.Agents) {
		if _, ok := agents.Get(id); !ok {
			agents.Set(id, v.Agents[id])
		}
	}
	return pyjson.NewOrdered("checked", v.Checked, "auto_update", v.AutoUpdate, "agents", agents).MarshalJSON()
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// UpdatesAvailable is the turned-on agents (besides Claude Code) with a newer published
// version, from a CheckVersions result.
func UpdatesAvailable(st VersionCheck) []string {
	var out []string
	for _, id := range Optional {
		if d := st.Agents[id]; d != nil && d.Update {
			out = append(out, id)
		}
	}
	return out
}

// PeopleVersions is {login: {agent: version}} for the agents installed per person (the
// account helper's agents_people_versions, which reads them as each person).
type PeopleVersions func(c *config.Config) (map[string]map[string]string, error)

// Now is the clock (tests replace it).
var Now = time.Now

// CheckVersions is each agent's installed and newest published version, kept in the
// versions file (as root: the people's versions are read as each of them, through people,
// the account helper's).
//
// For each agent: on, pinned, chosen, wanted, latest, error; installed (Codex CLI: the
// machine's) or people ({login: version}: Claude Code, Antigravity CLI, Grok Build); and
// update: a newer published version than the one installed (never for Claude Code).
// fetch nil = FetchLatest; path "" = VersionsPath; prefix "" = NPMPrefix.
func CheckVersions(people PeopleVersions, c *config.Config, fetch Fetcher, path, prefix string) (VersionCheck, error) {
	if fetch == nil {
		fetch = FetchLatest
	}
	pv, err := people(c)
	if err != nil {
		return VersionCheck{}, err
	}
	out := VersionCheck{Checked: Now().Unix(), AutoUpdate: c.Agents.AutoUpdate, Agents: map[string]*AgentVersions{}}
	for _, a := range All() {
		on := c.Agents.On(a.ID)
		d := &AgentVersions{Label: a.Label, On: on, Pinned: a.Version, Chosen: c.Agents.Version(a.ID),
			Wanted: Wanted(a, c)}
		if on {
			v, err := fetch(a)
			if err != nil {
				d.Error = pystr.Head(err.Error(), 200)
			} else {
				d.Latest = v
			}
		}
		var current string
		if a.Install == "machine" {
			d.Machine = true
			d.Installed = NpmInstalledVersion(a, prefix)
		} else {
			d.People = map[string]string{}
			if on {
				for login, v := range pv {
					d.People[login] = v[a.ID]
				}
			}
			var have []string
			for _, v := range d.People {
				if v != "" {
					have = append(have, v)
				}
			}
			sort.SliceStable(have, func(i, j int) bool { return CompareVersions(have[i], have[j]) < 0 })
			if len(have) > 0 {
				d.Installed = have[0]
			}
		}
		current = d.Installed
		if current == "" {
			current = d.Wanted
		}
		d.Update = on && a.ID != "claude" && d.Latest != "" && Newer(d.Latest, current)
		out.Agents[a.ID] = d
	}
	if err := WriteVersions(out, path); err != nil {
		return out, err
	}
	return out, nil
}

// errorf is fmt.Errorf (kept short for the Python's ValueError messages).
func errorf(format string, a ...any) error { return fmt.Errorf(format, a...) }
