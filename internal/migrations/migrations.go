package migrations

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/refused"
)

// Each migration is a one-time step a release needs on machines that ran an earlier
// version (migrations/README.md). The upgrader runs migrations/NNNN-name.py in number
// order, each in a process of its own; those files are Python shims that run
// `<checkout>/bin/tinyguy migrate run NNNN`, because the release before the Go one
// upgrades with Python and runs them with python3 (PORT.md section 7). The work is here.
//
// A migration runs with the newest release's code, as root, and must be safe to run
// twice and on a machine that never had the old state (a fresh install runs every one).

// Ctx is what a migration gets: the checkout (Repo) and where its log lines go (Log).
type Ctx struct {
	Repo string
	Log  func(line string)
}

// Migration is one migration: its number (ID, "0001"), the rest of its file name (Name,
// "messaging-plugin") and its work. Run returns a short note of what it did; an error
// stops the upgrade.
type Migration struct {
	ID   string
	Name string
	Run  func(ctx Ctx) (string, error)
}

// Stem is the migration's file name without .py: "0001-messaging-plugin".
func (m Migration) Stem() string { return m.ID + "-" + m.Name }

var registry = map[string]Migration{}

// Register adds a migration (from an init function). A number registered twice panics.
func Register(m Migration) {
	if len(m.ID) != 4 || strings.Trim(m.ID, "0123456789") != "" {
		panic("migrations: bad number " + m.ID)
	}
	if _, dup := registry[m.ID]; dup {
		panic("migrations: " + m.ID + " is registered twice")
	}
	registry[m.ID] = m
}

// All is every migration, in number order.
func All() []Migration {
	out := make([]Migration, 0, len(registry))
	for _, m := range registry {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Lookup is the migration with this number ("0001"); its file's stem
// ("0001-messaging-plugin") finds it too.
func Lookup(id string) (Migration, bool) {
	m, ok := registry[strings.SplitN(id, "-", 2)[0]]
	if ok && strings.Contains(id, "-") && id != m.Stem() {
		return Migration{}, false
	}
	return m, ok
}

// ---------------------------------------------------------------- shared seams

var (
	// accountExists is provision.account_exists (tests: a fake).
	accountExists = helper.AccountExists
	// homeOf is provision.Helper._home: the account's home folder from the passwd file.
	homeOf = func(unix string) (string, error) {
		p, err := pwd.ByName(unix)
		if err != nil {
			return "", err
		}
		return p.Dir, nil
	}
)

// personFailure is what the Python caught around run_as (AsUserError, Refused): logged,
// and the migration goes on. Anything else stops it.
func personFailure(err error) bool {
	if _, ok := refused.As(err); ok {
		return true
	}
	var pe *person.Error
	return errors.As(err, &pe)
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// writeAtomic writes path through a file beside it (.<name>.migrating), with mode, renamed
// into place.
func writeAtomic(path, text string, mode os.FileMode) error {
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".migrating")
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// ---------------------------------------------------------------- the command

func init() {
	cli.Register(cli.Command{Name: "migrate", Help: "run one migration (run NNNN) or list them (list)", Run: Main})
}

const usage = "usage: tinyguy migrate {run NNNN | list}\n"

// Main is `tinyguy migrate run NNNN` (what the upgrader and the migrations/NNNN-*.py shims
// run: the log lines on stderr, the note as the last line on stdout; a failure is exit
// status 1 with its reason as stderr's last line) and `tinyguy migrate list`.
func Main(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 1 && args[0] == "list":
		for _, m := range All() {
			fmt.Fprintln(stdout, m.Stem())
		}
		return 0
	case len(args) == 2 && args[0] == "run":
		m, ok := Lookup(args[1])
		if !ok {
			fmt.Fprintf(stderr, "no migration %s in this program\n", args[1])
			return 1
		}
		repo := os.Getenv("TINYGUY_REPO")
		if repo == "" {
			repo = config.RepoRoot
		}
		note, err := m.Run(Ctx{Repo: repo, Log: func(line string) { fmt.Fprintln(stderr, line) }})
		if err != nil { // its message is the error the upgrader reports
			msg := err.Error()
			if msg == "" {
				msg = fmt.Sprintf("%T", err)
			}
			fmt.Fprintln(stderr, msg)
			return 1
		}
		fmt.Fprintln(stdout, note)
		return 0
	}
	fmt.Fprint(stderr, usage)
	return 2
}
