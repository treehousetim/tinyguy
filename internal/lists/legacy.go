package lists

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/users"
)

// ---------------------------------------------------------------- earlier releases' shared list

// LegacyID is how the marker names an entry of the shared list.
func LegacyID(p *config.Project, w *config.Workspace) string {
	if w != nil {
		return "group:" + w.Name
	}
	return "copy:" + p.Name + ":" + strings.ToLower(p.Repo)
}

// PlanImport is one person's list after the shared list's entries not in done are looked
// at: each entry whose ~/projects/<name> they have (folders) becomes a copy (origin
// migrated) unless its name is taken on l; each group becomes one of theirs with the
// members they have folders for (one is enough), unless its name is taken. It returns the
// list and the entries looked at (to add to the marker). It changes nothing else on l.
func PlanImport(projects []config.Project, workspaces []config.Workspace, l PersonalList, folders, done map[string]bool,
	now int64) (PersonalList, map[string]bool, error) {
	seen := map[string]bool{}
	l = l.clone()
	for i := range projects {
		p := projects[i]
		id := LegacyID(&p, nil)
		if done[id] {
			continue
		}
		seen[id] = true
		if folders[p.Name] && !l.Names()[p.Name] {
			l.Copies = append(l.Copies, config.Project{Name: p.Name, Repo: p.Repo, Label: p.Label, Branch: p.Branch,
				Origin: "migrated", Added: now})
		}
	}
	for i := range workspaces {
		w := workspaces[i]
		id := LegacyID(nil, &w)
		if done[id] {
			continue
		}
		seen[id] = true
		if l.Names()[w.Name] {
			continue
		}
		mine := map[string]config.Project{}
		for _, p := range l.Copies {
			mine[p.Name] = p
		}
		var members []config.Project
		for _, m := range w.Members {
			p, ok := mine[m.Name]
			if folders[m.Name] && ok && strings.EqualFold(p.Repo, m.Repo) && l.WorkspaceOf(m.Name) == nil {
				members = append(members, p)
			}
		}
		if len(members) > 0 {
			l.Groups = append(l.Groups, config.Workspace{Name: w.Name, Label: w.Label, Members: members,
				Formerly: w.Formerly, Catalog: w.Name})
		}
	}
	if err := Check(l); err != nil {
		return l, nil, err
	}
	return l, seen, nil
}

// PlanCatalog is the catalog.d and catalog-groups.d files to write for the shared list:
// one per repository (CatalogFromProjects) whose file (lower case, in haveFiles) isn't
// there yet, one per group whose name isn't in haveGroups.
func PlanCatalog(projects []config.Project, workspaces []config.Workspace, haveFiles, haveGroups map[string]bool,
	now int64) ([]config.CatalogEntry, []config.CatalogGroup) {
	var entries []config.CatalogEntry
	for _, e := range config.CatalogFromProjects(projects, "") {
		if !haveFiles[filepath.Base(config.CatalogFile(e.Repo, "."))] {
			e.Source, e.Added = "", now
			entries = append(entries, e)
		}
	}
	var groups []config.CatalogGroup
	for _, w := range workspaces {
		if haveGroups[w.Name] {
			continue
		}
		repos := make([]string, len(w.Members))
		for i, m := range w.Members {
			repos[i] = m.Repo
		}
		groups = append(groups, config.CatalogGroup{Name: w.Name, Label: w.Label, Repos: Distinct(repos), AddedBy: w.AddedBy})
	}
	return entries, groups
}

// People is the accounts to make lists for: everyone on the user list whose account
// exists, and the machine account (the owner works as it before any admin is listed). A
// variable: tests replace it.
var People = people

func people(c *config.Config) ([]string, error) {
	reg, err := users.Load("")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, u := range reg.Users {
		if !contains(out, u.Unix) {
			out = append(out, u.Unix)
		}
	}
	if !contains(out, c.AdminAccount) {
		out = append(out, c.AdminAccount)
	}
	var exists []string
	for _, unix := range out {
		if pwd.Exists(unix) {
			exists = append(exists, unix)
		}
	}
	return exists, nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// homeFolders is which ~/projects/<name> are folders, as unix sees them (following links).
func homeFolders(unix string, names []string) (map[string]bool, error) {
	pw, err := pwd.ByName(unix)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(names))
	for i, n := range names {
		paths[i] = pw.Dir + "/projects/" + n
	}
	kinds, err := person.Kinds(unix, paths, 60*time.Second)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for i, k := range kinds {
		if k == "dir" && i < len(names) {
			out[names[i]] = true
		}
	}
	return out, nil
}

// ReadMarker is the marker's record: per account, the entries looked at.
func ReadMarker(listsDir string) map[string][]string {
	b, err := os.ReadFile(filepath.Join(dirOr(listsDir), Marker))
	if err != nil {
		return map[string][]string{}
	}
	var d map[string]any
	if json.Unmarshal(b, &d) != nil {
		return map[string][]string{}
	}
	out := map[string][]string{}
	for k, v := range d {
		if xs, ok := v.([]any); ok {
			ss := []string{}
			for _, x := range xs {
				ss = append(ss, fmt.Sprint(x))
			}
			out[k] = ss
		}
	}
	return out
}

// ImportOptions are import_legacy's arguments; "" and nil mean the machine's own.
type ImportOptions struct {
	Config         string
	CheckOnly      bool
	Log            func(line string)
	ListsDir       string
	CatalogD       string
	CatalogGroupsD string
	// Folders: tests' stand-in for looking in a person's ~/projects as them.
	Folders func(unix string, names []string) (map[string]bool, error)
}

// ImportLegacy copies earlier releases' shared list into the catalog and each person's
// list (migration 0003; install.sh's catch-up). Nothing is deleted or moved, in anyone's
// home or in /etc/tinyguy; config.toml, projects.d and groups.d stay as they are. Safe to
// run again: what it did before, it doesn't do again.
func ImportLegacy(o ImportOptions) (string, error) {
	logf := o.Log
	if logf == nil {
		logf = func(line string) { fmt.Println(line) }
	}
	path := o.Config
	if path == "" {
		if st, err := os.Stat(config.MachineConfig); err == nil && st.Mode().IsRegular() {
			path = config.MachineConfig
		} else {
			p, err := config.Path("", "")
			if err != nil {
				return "no config file: nothing to import", nil
			}
			path = p
		}
	}
	// Not strict: once install.sh has removed [[project]] from config.toml, a groups.d group
	// may name projects that were there (the catalog and the marker have them already).
	projects, workspaces, err := config.LoadLegacy(config.LegacyOptions{Path: path, NotStrict: true})
	if err != nil {
		return "", err
	}
	if len(projects) == 0 && len(workspaces) == 0 {
		return "no repositories on the earlier shared list", nil
	}
	cd, cgd := o.CatalogD, o.CatalogGroupsD
	if cd == "" {
		cd = config.CatalogD
	}
	if cgd == "" {
		cgd = config.CatalogGroupsD
	}
	c, err := config.LoadWith(config.LoadOptions{Path: path, CatalogD: cd, CatalogGroupsD: cgd})
	if err != nil {
		return "", err
	}
	now := time.Now().Unix()
	have, haveGroups := map[string]bool{}, map[string]bool{}
	if fs, _ := filepath.Glob(filepath.Join(cd, "*.toml")); fs != nil {
		for _, f := range fs {
			have[filepath.Base(f)] = true
		}
	}
	if fs, _ := filepath.Glob(filepath.Join(cgd, "*.toml")); fs != nil {
		for _, f := range fs {
			haveGroups[strings.TrimSuffix(filepath.Base(f), ".toml")] = true
		}
	}
	entries, groups := PlanCatalog(projects, workspaces, have, haveGroups, now)
	var notes []string
	if o.CheckOnly {
		if len(entries) > 0 || len(groups) > 0 {
			notes = append(notes, fmt.Sprintf("would add %d repositories and %d groups to the catalog", len(entries), len(groups)))
		}
	} else {
		for _, e := range entries {
			if err := config.WriteFile(config.CatalogFile(e.Repo, cd), config.CatalogTOML(e), 0o644); err != nil {
				return "", err
			}
		}
		for _, g := range groups {
			if err := config.WriteFile(config.CatalogGroupFile(g.Name, cgd), config.CatalogGroupTOML(g), 0o644); err != nil {
				return "", err
			}
		}
		if len(entries) > 0 || len(groups) > 0 {
			notes = append(notes, fmt.Sprintf("catalog: added %d repositories and %d groups", len(entries), len(groups)))
		}
	}
	if o.CheckOnly && o.Folders == nil && os.Geteuid() != 0 {
		notes = append(notes, "people's lists: looked at when this runs as root")
		return strings.Join(notes, "; "), nil
	}
	folders := o.Folders
	if folders == nil {
		folders = homeFolders
	}
	var names []string
	for _, p := range projects {
		if !contains(names, p.Name) {
			names = append(names, p.Name)
		}
	}
	for _, w := range workspaces {
		if !contains(names, w.Name) {
			names = append(names, w.Name)
		}
	}
	listsDone := 0
	if !o.CheckOnly {
		lock, err := Locked(o.ListsDir)
		if err != nil {
			return "", err
		}
		defer lock.Unlock()
	}
	marker := ReadMarker(o.ListsDir)
	changedMarker := false
	ppl, err := People(c)
	if err != nil {
		return "", err
	}
	for _, unix := range ppl {
		done := map[string]bool{}
		for _, id := range marker[unix] {
			done[id] = true
		}
		all := true
		for i := range projects {
			all = all && done[LegacyID(&projects[i], nil)]
		}
		for i := range workspaces {
			all = all && done[LegacyID(nil, &workspaces[i])]
		}
		if all {
			continue
		}
		haveFolders, err := folders(unix, names)
		var l PersonalList
		if err == nil {
			l, err = Load(unix, o.ListsDir)
		}
		if err != nil { // their home or list unreadable: looked at again next time
			logf(fmt.Sprintf("  %s: not imported (%s); the next upgrade tries again", unix, err))
			continue
		}
		nl, seen, err := PlanImport(projects, workspaces, l, haveFolders, done, now)
		if err != nil {
			return "", err
		}
		if o.CheckOnly {
			if !nl.Equal(l) {
				notes = append(notes, fmt.Sprintf("would add %d copies and %d groups to %s's list",
					len(nl.Copies)-len(l.Copies), len(nl.Groups)-len(l.Groups), unix))
			}
			continue
		}
		if !nl.Equal(l) {
			if _, err := Save(nl, o.ListsDir); err != nil {
				return "", err
			}
			listsDone++
			logf(fmt.Sprintf("  %s: %d copies, %d groups", unix, len(nl.Copies)-len(l.Copies), len(nl.Groups)-len(l.Groups)))
		}
		for id := range seen {
			done[id] = true
		}
		ids := make([]string, 0, len(done))
		for id := range done {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		marker[unix] = ids
		changedMarker = true
	}
	if changedMarker {
		text := pyjson.MustDumps(marker, pyjson.Options{Indent: 1, SortKeys: true, ASCII: true})
		if err := config.WriteFile(filepath.Join(dirOr(o.ListsDir), Marker), string(text)+"\n", 0o600); err != nil {
			return "", err
		}
	}
	if listsDone > 0 {
		notes = append(notes, fmt.Sprintf("lists: %d people's lists", listsDone))
	}
	if len(notes) == 0 {
		return "nothing to import (done before)", nil
	}
	return strings.Join(notes, "; "), nil
}

func init() {
	cli.Register(cli.Command{Name: "lists", Help: "import-legacy [--check] (earlier releases' shared list)", Run: Main})
}

// Main is `tinyguy lists import-legacy [--check]`.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("lists", stderr)
	check := fs.Bool("check", false, "say what would change; change nothing")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "usage: tinyguy lists {import-legacy} [--check]")
		return 2
	}
	if !cli.Choice(stderr, "tinyguy-lists", "what", pos[0], "import-legacy") {
		return 2
	}
	if !*check && os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "NOT OK: import-legacy writes the catalog and people's lists: run it as root")
		return 1
	}
	note, err := ImportLegacy(ImportOptions{CheckOnly: *check, Log: func(line string) { fmt.Fprintln(stderr, line) }})
	if err != nil {
		fmt.Fprintf(stderr, "NOT OK: %s\n", err)
		return 1
	}
	fmt.Fprintln(stdout, note)
	return 0
}
