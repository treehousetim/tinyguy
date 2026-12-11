package serve

// provision.py's person-side functions that read a copy through this package: run as the
// person (root never reads inside a home), registered under their Python names
// ("provision.u_copies", ...) so the helper's sections call them with person.Call.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/treehousetim/tinyguy/internal/person"
)

func init() {
	person.Register("provision.u_copies", func(a []json.RawMessage) (any, error) {
		var home string
		var names []string
		if err := person.Args(a, &home, &names); err != nil {
			return nil, err
		}
		return UCopies(home, names), nil
	})
	person.Register("provision.u_checks", func(a []json.RawMessage) (any, error) {
		var home, name string
		if err := person.Args(a, &home, &name); err != nil {
			return nil, err
		}
		return ChecksState(home, name, nil, false), nil
	})
	person.Register("provision.u_seed_declared", func(a []json.RawMessage) (any, error) {
		var home string
		var names []string
		if err := person.Args(a, &home, &names); err != nil {
			return nil, err
		}
		return USeedDeclared(home, names), nil
	})
	person.Register("provision.u_recipe", func(a []json.RawMessage) (any, error) {
		var copy string
		if err := person.Args(a, &copy); err != nil {
			return nil, err
		}
		return URecipe(copy), nil
	})
	person.Register("provision.u_copy_facts", func(a []json.RawMessage) (any, error) {
		var copy string
		if err := person.Args(a, &copy); err != nil {
			return nil, err
		}
		return UCopyFacts(copy), nil
	})
	person.Register("provision.u_doppler_refs", func(a []json.RawMessage) (any, error) {
		var home string
		var names []string
		if err := person.Args(a, &home, &names); err != nil {
			return nil, err
		}
		return UDopplerRefs(home, names), nil
	})
	person.Register("provision.u_secret_decls", func(a []json.RawMessage) (any, error) {
		var home string
		var names []string
		if err := person.Args(a, &home, &names); err != nil {
			return nil, err
		}
		return USecretDecls(home, names), nil
	})
	person.Register("provision.u_grant_containers", func(a []json.RawMessage) (any, error) {
		var copy, unix string
		var uid int
		if err := person.Args(a, &copy, &unix, &uid); err != nil {
			return nil, err
		}
		return GrantContainers(copy, unix, uid), nil
	})
}

// UCopies is u_copies, for op_copies: each copy's serve recipe (for those with a .git
// folder) and the tail of its clone log (for those being cloned).
func UCopies(home string, names []string) *obj {
	out := newObj()
	for _, n := range names {
		copy := filepath.Join(home, "projects", n)
		x := newObj()
		if isDir(filepath.Join(copy, ".git")) {
			r := Detect(copy)
			links := r.Links
			if links == nil {
				links = [][]string{}
			}
			secrets := r.Secrets.Names()
			if secrets == nil {
				secrets = []string{}
			}
			x.Set("recipe", newObj("kind", r.Kind, "migrate", r.Migrate, "reset", r.Reset, "links", links,
				"health", r.Health, "secrets", secrets, "doppler_secrets", DopplerNames(home, n),
				"errors", len(r.Errors) > 0))
			if len(r.Checks) > 0 {
				x.Set("checks", ChecksState(home, n, &r, true))
			}
		}
		logFile := filepath.Join(home, "projects", ".cloning-"+n+".log")
		if isFile(logFile) {
			if text, ok := tailBytes(logFile, 8192); ok {
				x.Set("clone_log", text)
			}
		}
		out.Set(n, x)
	}
	return out
}

// tailBytes is a file's last n bytes, decoded with errors="replace".
func tailBytes(p string, n int64) (string, bool) {
	f, err := os.Open(p)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", false
	}
	if _, err := f.Seek(max(0, st.Size()-n), io.SeekStart); err != nil {
		return "", false
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return "", false
	}
	return decodeReplace(b), true
}

// USeedDeclared is u_seed_declared: [repository, [[file name, description], ...]] for each
// of these copies whose .tinyguy.toml declares [seed_files].
func USeedDeclared(home string, names []string) []any {
	out := []any{}
	for _, n := range names {
		copy := filepath.Join(home, "projects", n)
		if isDir(filepath.Join(copy, ".git")) && isFile(filepath.Join(copy, RecipeFile)) {
			r := Detect(copy)
			if repo := RepoOf(copy); len(r.SeedFiles) > 0 && repo != "" {
				out = append(out, []any{repo, r.SeedFiles})
			}
		}
	}
	return out
}

// URecipe is u_recipe: detect() of one copy, what op_serve needs.
func URecipe(copy string) *obj {
	r := Detect(copy)
	return newObj("kind", r.Kind, "source", r.Source, "proxy_host", r.ProxyHost)
}

// UCopyFacts is u_copy_facts: a copy's facts for options: is it a clone, of which
// repository, on which branch, and the options its .tinyguy.toml declares.
func UCopyFacts(copy string) *obj {
	if !isDir(filepath.Join(copy, ".git")) {
		return newObj("git", false)
	}
	declared, err := DeclaredOptions(copy)
	return newObj("git", true, "repo", RepoOf(copy), "branch", ReadBranch(copy), "declared", declared, "error", err)
}

// UDopplerRefs is u_doppler_refs: {copy: the Doppler project/configs it reads} for each of
// these copies that exists.
func UDopplerRefs(home string, names []string) *obj {
	out := newObj()
	for _, n := range names {
		copy := filepath.Join(home, "projects", n)
		if isDir(filepath.Join(copy, ".git")) {
			d := Detect(copy).Doppler
			if d == nil {
				d = []string{}
			}
			out.Set(n, d)
		}
	}
	return out
}

// USecretDecls is u_secret_decls: {copy: {"secrets": {NAME: description}, "doppler":
// [names its Doppler token supplies]}} for each of these copies that exists and declares
// secrets.
func USecretDecls(home string, names []string) *obj {
	out := newObj()
	for _, n := range names {
		copy := filepath.Join(home, "projects", n)
		if isDir(filepath.Join(copy, ".git")) {
			if r := Detect(copy); r.Secrets.Len() > 0 {
				out.Set(n, newObj("secrets", r.Secrets, "doppler", DopplerNames(home, n)))
			}
		}
	}
	return out
}
