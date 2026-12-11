package options

// The functions other sections call (PORT.md, "Cross-section API").

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	gh "github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Options is _options: options.json.
func Options(h *helper.Helper) (helper.Dict, error) {
	d := helper.Dict{}
	if b, err := os.ReadFile(OptionsDB); err == nil {
		d = helper.DecodeDict(b)
	}
	for _, k := range []string{"repo", "branch", "copy"} {
		if _, ok := d[k]; !ok {
			d[k] = map[string]any{}
		}
	}
	return d, nil
}

// SaveOptions is _save_options.
func SaveOptions(h *helper.Helper, d helper.Dict) error {
	if h.DryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(OptionsDB), 0o755); err != nil {
		return err
	}
	tmp := strings.TrimSuffix(OptionsDB, filepath.Ext(OptionsDB)) + ".tmp"
	if err := os.WriteFile(tmp, []byte(gh.Dumps1(d, true)), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, OptionsDB)
}

// WriteOptionsEnv is write_options_env: the copy's effective options ->
// ~/.config/tinyguy/serve/<copy>/options.env (theirs). d and facts nil are read.
func WriteOptionsEnv(h *helper.Helper, u *users.User, p config.Project, copyPath string, d, facts helper.Dict) (helper.Dict, error) {
	if h.DryRun {
		return helper.Dict{}, nil
	}
	var err error
	if d == nil {
		if d, err = Options(h); err != nil {
			return nil, err
		}
	}
	var keys []string
	if facts == nil {
		if facts, keys, err = copyFacts(u, copyPath); err != nil {
			return nil, err
		}
	} else {
		keys = gh.SortedKeys(gh.Map(facts["declared"]))
	}
	declared := gh.Map(facts["declared"])
	levels := optionLevels(d, p.Repo, gh.Str(facts["branch"]), u.Unix, p.Name)
	// Repository and branch values reach everyone's copies of the repository: a copy takes
	// only those its own repository file declares, and only when its folder is a clone of
	// that repository (its origin): a list entry naming one repository over a clone of
	// another gets none of the first one's values. Its own copy level may hold any variable.
	sharedOK := originMatches(facts, p)
	for i, l := range levels {
		kept := map[string]any{}
		for k, v := range l.values {
			if _, isDeclared := declared[k]; l.name == "copy" || (sharedOK && isDeclared) {
				kept[k] = v
			}
		}
		levels[i].values = kept
	}
	eff := effectiveOptions(keys, declared, levels)
	out := helper.Dict{}
	var b strings.Builder
	b.WriteString("# Written by tinyguy (options): repository / branch / copy values over the defaults.\n")
	names := eff.Keys()
	sortStrings(names)
	for _, k := range names {
		v, _ := eff.Get(k)
		e := v.(*effective)
		value := pystr.Str(e.Value)
		if !serve.OptionAllowed(k) || !serve.OptionValueOK(value) {
			continue
		}
		out[k] = map[string]any{"value": e.Value, "source": e.Source}
		b.WriteString(k + "=" + value + "\n")
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return nil, err
	}
	if _, err := person.RunAs(u.Unix, "provision.u_write",
		[]any{filepath.Join(serve.StateDir(home, p.Name), "options.env"), b.String(), 0o600}, 30*time.Second); err != nil {
		return nil, err
	}
	return out, nil
}
