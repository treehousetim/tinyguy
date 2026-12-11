package cleanup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func itoa(n int) string { return strconv.Itoa(n) }

// The u_* functions run as the copy's person (person.RunAs). A git error comes back as a
// message ("error") the helper refuses with, never a stack trace.

// CopyPath is ~/projects/<name> in home; a GitError when name isn't a copy's name.
func CopyPath(home, name string) (string, error) {
	if !config.NameRE.MatchString(name) {
		return "", gitErrorf("%s isn't a copy's name", pystr.Repr(name))
	}
	return filepath.Join(home, "projects", name), nil
}

// UBlockers is BlockersOf the copy name in home.
func UBlockers(home, name string) (Blockers, error) {
	c, err := CopyPath(home, name)
	if err != nil {
		return Blockers{}, err
	}
	return BlockersOf(c)
}

// UDetails is DetailsOf the copy; a git error is the answer's "error" (blocked).
func UDetails(home, name string) (any, error) {
	d, err := func() (Details, error) {
		c, err := CopyPath(home, name)
		if err != nil {
			return Details{}, err
		}
		return DetailsOf(c)
	}()
	if IsGitError(err) {
		return pyjson.NewOrdered("exists", true, "git", true, "blocked", true, "error", err.Error(),
			"working", Working{Files: []File{}}, "branches", []any{}, "stash", []any{}), nil
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}

func errorAnswer(err error) (any, error) {
	if IsGitError(err) {
		return pyjson.NewOrdered("error", err.Error()), nil
	}
	return nil, err
}

// UItemFiles is ItemFilesOf a commit or stash entry of the copy, or {"error": ...}.
func UItemFiles(home, name, kind, ref string) (any, error) {
	c, err := CopyPath(home, name)
	if err != nil {
		return errorAnswer(err)
	}
	r, err := ItemFilesOf(c, kind, ref)
	if err != nil {
		return errorAnswer(err)
	}
	return r, nil
}

// UFileDiff is FileDiff in the copy, or {"error": ...}.
func UFileDiff(home, name, kind, ref string, path any) (any, error) {
	p, ok := path.(string)
	if !ok || p == "" || pystr.Len(p) > 4096 || containsNUL(p) {
		return pyjson.NewOrdered("error", "no such file"), nil
	}
	c, err := CopyPath(home, name)
	if err != nil {
		return errorAnswer(err)
	}
	r, err := FileDiff(c, kind, ref, p)
	if err != nil {
		return errorAnswer(err)
	}
	return r, nil
}

func containsNUL(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			return true
		}
	}
	return false
}

// UTeardown is Teardown of the copy name in home; a bad name is a problem.
func UTeardown(home, name string, others []any, recheck bool) (TeardownResult, error) {
	c, err := CopyPath(home, name)
	if err != nil {
		if IsGitError(err) {
			return TeardownResult{Done: []string{}, Problems: []string{err.Error()}}, nil
		}
		return TeardownResult{}, err
	}
	names := make([]string, len(others))
	for i, o := range others {
		names[i] = pystr.Str(o)
	}
	r, err := Teardown(filepath.Dir(filepath.Dir(c)), name, names, recheck)
	if IsGitError(err) {
		return TeardownResult{Done: []string{}, Problems: []string{err.Error()}}, nil
	}
	return r, err
}

var unitLinkRE = regexp.MustCompile(`^tinyguy-(serve|rc)@(.+)\.service$`)

// ULeftoverNames is the person's copies Tiny Guy keeps something for, from their state
// folders (~/.config/tinyguy/serve/<name>) and their site and Remote Control units' links:
// {"names": {name: [what]}}. (UPresent says which of them have a folder.)
func ULeftoverNames(home string) map[string]map[string][]string {
	found := map[string][]string{}
	var order []string
	add := func(n, what string) {
		if _, ok := found[n]; !ok {
			order = append(order, n)
		}
		found[n] = append(found[n], what)
	}
	sd := filepath.Join(home, ".config", "tinyguy", "serve")
	if entries, err := os.ReadDir(sd); err == nil {
		for _, d := range entries {
			st, err := os.Lstat(filepath.Join(sd, d.Name()))
			if err == nil && st.IsDir() {
				add(d.Name(), "state folder")
			}
		}
	}
	wants := filepath.Join(home, ".config", "systemd", "user", "default.target.wants")
	if entries, err := os.ReadDir(wants); err == nil {
		for _, f := range entries {
			if m := unitLinkRE.FindStringSubmatch(f.Name()); m != nil {
				what := "Remote Control unit"
				if m[1] == "serve" {
					what = "site unit"
				}
				add(m[2], what)
			}
		}
	}
	names := map[string][]string{}
	for _, n := range order {
		if config.NameRE.MatchString(n) {
			names[n] = found[n]
		}
	}
	return map[string]map[string][]string{"names": names}
}

// UPresent is which ~/projects/<name> are there (following links), or being cloned.
func UPresent(home string, names []string) []string {
	h := filepath.Join(home, "projects")
	out := []string{}
	for _, n := range names {
		if exists(filepath.Join(h, n)) || exists(filepath.Join(h, ".cloning-"+n)) {
			out = append(out, n)
		}
	}
	return out
}

func init() {
	person.Register("cleanup.u_blockers", func(a []json.RawMessage) (any, error) {
		var home, name string
		if err := person.Args(a, &home, &name); err != nil {
			return nil, err
		}
		return UBlockers(home, name)
	})
	person.Register("cleanup.u_details", func(a []json.RawMessage) (any, error) {
		var home, name string
		if err := person.Args(a, &home, &name); err != nil {
			return nil, err
		}
		return UDetails(home, name)
	})
	person.Register("cleanup.u_item_files", func(a []json.RawMessage) (any, error) {
		var home, name, kind, ref string
		if err := person.Args(a, &home, &name, &kind, &ref); err != nil {
			return nil, err
		}
		return UItemFiles(home, name, kind, ref)
	})
	person.Register("cleanup.u_file_diff", func(a []json.RawMessage) (any, error) {
		var home, name, kind, ref string
		var path any
		if err := person.Args(a, &home, &name, &kind, &ref, &path); err != nil {
			return nil, err
		}
		return UFileDiff(home, name, kind, ref, path)
	})
	person.Register("cleanup.u_teardown", func(a []json.RawMessage) (any, error) {
		var home, name string
		var others []any
		recheck := true
		if err := person.Args(a, &home, &name, &others, &recheck); err != nil {
			return nil, err
		}
		return UTeardown(home, name, others, recheck)
	})
	person.Register("cleanup.u_leftover_names", func(a []json.RawMessage) (any, error) {
		var home string
		if err := person.Args(a, &home); err != nil {
			return nil, err
		}
		return ULeftoverNames(home), nil
	})
	person.Register("cleanup.u_present", func(a []json.RawMessage) (any, error) {
		var home string
		var names []string
		if err := person.Args(a, &home, &names); err != nil {
			return nil, err
		}
		return UPresent(home, names), nil
	})
}

// sortedKeys is a set's members, sorted.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
