package config

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Path is this machine's config file (see the package comment). machineFile and
// machineConfig "" mean MachineFile and MachineConfig.
func Path(machineFile, machineConfig string) (string, error) {
	if v := os.Getenv("TINYGUY_CONFIG"); v != "" {
		return v, nil
	}
	mc := machineConfig
	if mc == "" {
		mc = MachineConfig
	}
	if isFile(mc) {
		return mc, nil
	}
	mf := machineFile
	if mf == "" {
		mf = MachineFile
	}
	machine := ""
	if b, err := os.ReadFile(mf); err == nil {
		machine = pystr.Strip(string(b))
	}
	if machine == "" {
		if isFile(DefaultConfig) {
			return DefaultConfig, nil
		}
		return "", Errorf("no config file: copy %s to %s and edit it", TemplateConfig, mc)
	}
	if !NameRE.MatchString(machine) {
		return "", Errorf("%s: %s isn't a machine name", mf, pystr.Repr(machine))
	}
	path := filepath.Join(ConfigDir, machine+".toml")
	if !isFile(path) {
		return "", Errorf("%s says %s, but %s doesn't exist", mf, pystr.Repr(machine), path)
	}
	return path, nil
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// ReadTOML reads a TOML file into plain values (map[string]any, []any, string, int64,
// float64, bool, time values), the shape Python's tomllib gives.
func ReadTOML(path string) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, Errorf("%s: %s", path, osErrText(err))
	}
	raw, err := LoadsTOML(string(b))
	if err != nil {
		return nil, Errorf("%s: %s", path, err.Error())
	}
	return raw, nil
}

// LoadsTOML is tomllib.loads: the document's tables as plain values.
func LoadsTOML(text string) (map[string]any, error) {
	raw := map[string]any{}
	if _, err := toml.Decode(text, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// osErrText is the part of an OSError's message Python shows: "[Errno 2] No such file or
// directory: '<path>'" there; here the error text without Go's "open <path>: " prefix.
func osErrText(err error) string {
	if pe, ok := err.(*os.PathError); ok {
		return pe.Err.Error()
	}
	return err.Error()
}

// readDir is every *.toml in folder (sorted by name), each with _source = <label>/<file>.
func readDir(folder, label string) ([]map[string]any, error) {
	out := []map[string]any{}
	if folder == "" || !isDir(folder) {
		return out, nil
	}
	files, _ := filepath.Glob(filepath.Join(folder, "*.toml"))
	sort.Strings(files)
	for _, f := range files {
		d, err := ReadTOML(f)
		if err != nil {
			return nil, err
		}
		d["_source"] = label + "/" + filepath.Base(f)
		out = append(out, d)
	}
	return out, nil
}

// LoadOptions name other files than the machine's (tests, `render check`).
type LoadOptions struct {
	// Path: a config file; "" is Path("", ""). An explicit path reads only that file,
	// unless CatalogD is given.
	Path string
	// CatalogD and CatalogGroupsD: the catalog's folders. With Path "" they default to
	// CatalogD and CatalogGroupsD; CatalogGroupsD "" with CatalogD set is the
	// catalog-groups.d beside it.
	CatalogD       string
	CatalogGroupsD string
}

// Load is this machine's config and the catalog (config.load()).
func Load() (*Config, error) { return LoadWith(LoadOptions{}) }

// LoadWith is config.load(path, catalog_d, catalog_groups_d).
func LoadWith(o LoadOptions) (*Config, error) {
	dirs := o.Path == "" || o.CatalogD != ""
	path := o.Path
	if path == "" {
		var err error
		if path, err = Path("", ""); err != nil {
			return nil, err
		}
	}
	raw, err := ReadTOML(path)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"project", "workspace"} {
		if xs, ok := raw[key].([]map[string]any); ok {
			for _, x := range xs {
				if _, has := x["_source"]; !has {
					x["_source"] = filepath.Base(path)
				}
			}
		}
		if xs, ok := raw[key].([]any); ok {
			for _, x := range xs {
				if m, ok := x.(map[string]any); ok {
					if _, has := m["_source"]; !has {
						m["_source"] = filepath.Base(path)
					}
				}
			}
		}
	}
	var entries, groups []map[string]any
	if dirs {
		cd := o.CatalogD
		if cd == "" {
			cd = CatalogD
		}
		cgd := o.CatalogGroupsD
		if cgd == "" {
			if o.CatalogD == "" {
				cgd = CatalogGroupsD
			} else {
				cgd = filepath.Join(filepath.Dir(cd), "catalog-groups.d")
			}
		}
		if entries, err = readDir(cd, "catalog.d"); err != nil {
			return nil, err
		}
		if groups, err = readDir(cgd, "catalog-groups.d"); err != nil {
			return nil, err
		}
	}
	return Parse(raw, entries, groups)
}

// tables normalizes an array of tables as decoded ([]map[string]any) to []any.
func tables(v any) (list []any, ok bool) {
	switch x := v.(type) {
	case []any:
		return x, true
	case []map[string]any:
		out := make([]any, len(x))
		for i, m := range x {
			out[i] = m
		}
		return out, true
	}
	return nil, false
}

// LegacyOptions name the shared list's folders (tests); "" means the defaults.
type LegacyOptions struct {
	Path      string
	ProjectsD string
	GroupsD   string
	// Strict false (`lists import-legacy`): a group member that isn't on the list is left
	// out, and a group left with none is too.
	NotStrict bool
}

// LoadLegacy is earlier releases' shared list, read the way they read it: config.toml's
// [[project]] and [[workspace]], then projects.d and groups.d. Every name unique, every
// group of two or more of the list's projects; anything else is an Error, as it was. Not
// strict: a group member that isn't on the list is left out (a groups.d group of
// [[project]] entries install.sh has since removed from config.toml), and a group left
// with none is too.
func LoadLegacy(o LegacyOptions) ([]Project, []Workspace, error) {
	path := o.Path
	if path == "" {
		var err error
		if path, err = Path("", ""); err != nil {
			return nil, nil, err
		}
	}
	raw, err := ReadTOML(path)
	if err != nil {
		return nil, nil, err
	}
	if _, err := Parse(raw, nil, nil); err != nil { // the rest of the file is as valid as it was
		return nil, nil, err
	}
	var projects, workspaces []any
	if xs, ok := tables(raw["project"]); ok {
		for _, x := range xs {
			if m, ok := x.(map[string]any); ok {
				if _, has := m["_source"]; !has {
					m["_source"] = filepath.Base(path)
				}
				projects = append(projects, m)
			}
		}
	}
	if xs, ok := tables(raw["workspace"]); ok {
		for _, x := range xs {
			if m, ok := x.(map[string]any); ok {
				if _, has := m["_source"]; !has {
					m["_source"] = filepath.Base(path)
				}
				workspaces = append(workspaces, m)
			}
		}
	}
	pd := o.ProjectsD
	if pd == "" {
		pd = ProjectsD
	}
	more, err := readDir(pd, "projects.d")
	if err != nil {
		return nil, nil, err
	}
	for _, m := range more {
		projects = append(projects, m)
	}
	gd := o.GroupsD
	if gd == "" {
		if o.ProjectsD != "" {
			gd = filepath.Join(filepath.Dir(o.ProjectsD), "groups.d")
		} else {
			gd = GroupsD
		}
	}
	moreG, err := readDir(gd, "groups.d")
	if err != nil {
		return nil, nil, err
	}
	for _, m := range moreG {
		workspaces = append(workspaces, m)
	}
	ps, err := parseProjects(projects)
	if err != nil {
		return nil, nil, err
	}
	if projects == nil {
		projects = []any{}
	}
	ws, err := parseWorkspaces(workspaces, ps, !o.NotStrict)
	if err != nil {
		return nil, nil, err
	}
	return ps, ws, nil
}

// Lock is a held flock; Unlock releases it.
type Lock struct{ fd int }

// Unlock releases the lock.
func (l *Lock) Unlock() {
	if l != nil && l.fd >= 0 {
		syscall.Close(l.fd)
		l.fd = -1
	}
}

// FileLock takes an exclusive flock on path (made 600 when missing, never through a
// link), waiting for it.
func FileLock(path string) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	for {
		err = syscall.Flock(fd, syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return &Lock{fd}, nil
}

// ConfigLock holds the lock beside the machine's config (.config.lock): every
// read-modify-write of config.toml (the root helper's DNS, Upgrades, Agents and Plugins
// changes, the plugins job, migrations) holds it, so two writers never lose each other's
// change. config "" is MachineConfig.
func ConfigLock(config string) (*Lock, error) {
	if config == "" {
		config = MachineConfig
	}
	return FileLock(filepath.Join(filepath.Dir(config), ".config.lock"))
}

// WriteFile writes a file in place at once (a file beside it, renamed), making its folder
// (755).
func WriteFile(path, text string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// CatalogFile is catalog.d/<owner>__<name>.toml, in lower case (one file per repository,
// however its name is spelled). catalogD "" is CatalogD.
func CatalogFile(repo, catalogD string) string {
	if catalogD == "" {
		catalogD = CatalogD
	}
	return filepath.Join(catalogD, strings.ToLower(strings.ReplaceAll(repo, "/", "__"))+".toml")
}

// CatalogGroupFile is catalog-groups.d/<name>.toml. catalogGroupsD "" is CatalogGroupsD.
func CatalogGroupFile(name, catalogGroupsD string) string {
	if catalogGroupsD == "" {
		catalogGroupsD = CatalogGroupsD
	}
	return filepath.Join(catalogGroupsD, name+".toml")
}
