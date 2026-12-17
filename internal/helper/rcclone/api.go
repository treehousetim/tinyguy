package rcclone

// The functions other sections call (PORT.md, "Cross-section API").

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Linger is _linger: their own systemd, running without a login and after a reboot.
func Linger(h *helper.Helper, u *users.User) error {
	if h.DryRun {
		return nil
	}
	pw, err := pwd.ByName(u.Unix)
	if err != nil {
		return fmt.Errorf("getpwnam(): name not found: %s", pystr.Repr(u.Unix))
	}
	if _, err := os.Stat(filepath.Join(LingerDir, u.Unix)); err != nil {
		r, err := Run([]string{"loginctl", "enable-linger", u.Unix}, 30*time.Second)
		if err != nil {
			return err
		}
		if r.Code != 0 {
			return calledProcessError{r.Args, r.Code}
		}
	}
	bus := filepath.Join(RunUserDir, strconv.Itoa(pw.UID), "bus")
	for range 50 { // its user manager comes up in a moment
		if _, err := os.Stat(bus); err == nil {
			return nil
		}
		Sleep(200 * time.Millisecond)
	}
	return helper.Refused("your systemd user session didn't start; try again")
}

// ClaudeReady is claude_ready: Claude Code is installed and signed in for them. An account
// that doesn't exist (yet), or whose files can't be looked at, isn't.
func ClaudeReady(h *helper.Helper, u *users.User) bool {
	if h.DryRun {
		return true
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return false
	}
	kinds, err := h.Kinds(u.Unix, []string{filepath.Join(home, ".claude", ".credentials.json")})
	return err == nil && len(kinds) > 0 && kinds[0] != ""
}

// CloneUnit is clone_unit: tinyguy-clone-<unix>_<name>.service ("_" after the account:
// account names can't contain it, so one person's jobs never match another's).
func CloneUnit(unix, name string) string { return "tinyguy-clone-" + unix + "_" + name + ".service" }

// CloneState is clone_state: from the end of the clone log (read as them, u_copies),
// {cloning, pct, phase} / {failed} / {done}; nil when there is nothing to say.
func CloneState(h *helper.Helper, u *users.User, name, tail string) (helper.Dict, error) {
	if h.DryRun {
		return nil, nil
	}
	st := CloneProgress(tail)
	running, err := IsActive(CloneUnit(u.Unix, name))
	if err != nil {
		return nil, err
	}
	if v, _ := st.Get("done"); v == true {
		home, err := h.Home(u.Unix)
		if err != nil {
			return nil, err
		}
		if err := person.Unlink(u.Unix, filepath.Join(home, "projects", ".cloning-"+name+".log")); err != nil {
			return nil, err
		}
		note, ok := st.Get("note")
		if !ok {
			note = ""
		}
		return helper.Dict{"done": true, "note": note}, nil
	}
	if f, ok := st.Get("failed"); ok {
		return helper.Dict{"failed": f}, nil
	}
	if !running {
		return helper.Dict{"failed": "the clone stopped before it finished"}, nil
	}
	phase, ok := st.Get("phase")
	if !ok {
		phase = ""
	}
	pct, _ := st.Get("pct")
	return helper.Dict{"cloning": true, "phase": phase, "pct": pct}, nil
}

// GhAccess is gh_access: the server's repositories this person's GitHub tokens can push to
// (the dashboard shows them only those, and any they already have a copy of); known false
// when not known yet.
func GhAccess(h *helper.Helper, u *users.User) (repos []string, known bool, err error) {
	if h.DryRun || !AccountExists(u.Unix) {
		return nil, false, nil
	}
	meta, err := GitHub.Meta(h, u)
	if err != nil {
		return nil, false, err
	}
	if len(meta) == 0 { // from before several tokens: their gh login becomes the first
		r, err := person.AsUser(u.Unix, []string{"gh", "auth", "token", "--hostname", "github.com"},
			person.Opts{Timeout: 20 * time.Second})
		if err != nil {
			return nil, false, err
		}
		if tok := pystr.Strip(r.Stdout); r.Code == 0 && github.TokenRE.MatchString(tok) {
			if _, err := GitHub.Add(h, u, tok, "GitHub", false); err != nil && !refused.Is(err) {
				return nil, false, err
			}
			if meta, err = GitHub.Meta(h, u); err != nil {
				return nil, false, err
			}
		}
	}
	shared, err := GitHub.Shared(h)
	if err != nil {
		return nil, false, err
	}
	repos = []string{}
	for r := range GitHub.Pick(meta, shared) {
		repos = append(repos, r)
	}
	sort.Strings(repos)
	return repos, true, nil
}

// StartClone is start_clone: the clone job for their copy p (on their list). needGH:
// refused unless they can reach GitHub for it (their gh login, or a shared token covering
// it); without it (a copy an admin gave them), the job runs and its card shows a failure.
// Its answer is op_clone's.
func StartClone(h *helper.Helper, u *users.User, p config.Project, needGH bool) (any, error) {
	name := p.Name
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	if err := relinkShared(h, u, p.Repo); err != nil {
		if !refused.Is(err) || needGH {
			return nil, err
		}
	}
	if h.DryRun {
		return helper.Ok("started", true), nil
	}
	pw, err := pwd.ByName(u.Unix)
	if err != nil {
		return nil, fmt.Errorf("getpwnam(): name not found: %s", pystr.Repr(u.Unix))
	}
	home := pw.Dir
	kinds, err := h.Kinds(u.Unix, []string{filepath.Join(home, "projects", name)})
	if err != nil {
		return nil, err
	}
	if len(kinds) > 0 && kinds[0] != "" {
		return nil, helper.Refusedf("you already have ~/projects/%s", name)
	}
	unit := CloneUnit(u.Unix, name)
	if on, err := IsActive(unit); err != nil {
		return nil, err
	} else if on {
		return helper.Ok("started", false, "note", "already cloning"), nil
	}
	// Another copy of the same repository already here: clone from it (local, fast), with
	// its objects copied in (--dissociate), so this copy stands alone.
	var same []string
	for _, x := range l.CopiesOf(p.Repo) {
		if x.Name != name {
			same = append(same, x.Name)
		}
	}
	present, err := h.CopiesPresent(u.Unix, same)
	if err != nil {
		return nil, err
	}
	ref := ""
	if len(present) > 0 {
		ref = present[0]
	}
	if ClaudeReady(h, u) {
		_ = Linger(h, u) // so the job can turn Remote Control on at the end
	}
	// An empty log (as them), so the card shows "Starting" and not the last clone's end.
	if _, err := person.AsUser(u.Unix, []string{"bash", "-c",
		`mkdir -p "$HOME/projects" && : > "$HOME/projects/.cloning-$1.log"`, "log", name},
		person.Opts{Timeout: 10 * time.Second}); err != nil {
		return nil, err
	}
	env := [][2]string{{"HOME", home}, {"USER", u.Unix}, {"LOGNAME", u.Unix}, {"LANG", "C.UTF-8"},
		{"PATH", person.UserPath(home)},
		{"XDG_RUNTIME_DIR", fmt.Sprintf("/run/user/%d", pw.UID)},
		{"DBUS_SESSION_BUS_ADDRESS", fmt.Sprintf("unix:path=/run/user/%d/bus", pw.UID)}}
	cmd := []string{"systemd-run", "--quiet", "--collect", "--unit=" + unit, fmt.Sprintf("--uid=%d", pw.UID),
		fmt.Sprintf("--gid=%d", pw.GID), fmt.Sprintf("--slice=user-%d.slice", pw.UID), // inside their memory limits ([limits])
		"--working-directory=" + home, "--property=RuntimeMaxSec=3600"}
	for _, kv := range env {
		cmd = append(cmd, "--setenv="+kv[0]+"="+kv[1])
	}
	cmd = append(cmd, "--setenv=TINYGUY_REPO="+config.RepoRoot,
		"/bin/bash", "-c", UnitScript(CloneScript), "clone", p.Repo, name, p.Branch, ref)
	r, err := Run(cmd, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return nil, helper.Refused("couldn't start the clone: " + lastLine(r.Stderr, 200))
	}
	branch := p.Branch
	if branch == "" {
		branch = "(default)"
	}
	audit.Log("clone", fmt.Sprintf("name=%s repo=%s branch=%s account=%s", name, p.Repo, branch, u.Unix), u.Login)
	return helper.Ok("started", true), nil
}

// UnitScript is a shell script as an argument of a systemd unit's command: systemd reads
// ${NAME} in a command's arguments as its own variables before the shell sees them, and
// replaced the script's ${repo/\//__} with nothing, so the job never found the person's
// token for the repository. "$$" is systemd's way to write one "$".
func UnitScript(script string) string { return strings.ReplaceAll(script, "$", "$$") }

// relinkShared: when a shared token covers repo for them, their link to it (and git's
// helper), now. A refusal says they can't reach GitHub for it.
func relinkShared(h *helper.Helper, u *users.User, repo string) error {
	env, err := GitHub.Ready(h, u, repo)
	if err != nil || len(env) == 0 {
		return err
	}
	meta, err := GitHub.Meta(h, u)
	if err != nil {
		return err
	}
	return GitHub.Relink(h, u, meta, nil)
}
