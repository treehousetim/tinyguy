package rcclone

// Remote Control of a copy's Claude, and Get my copy (the clone job).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("rc", helper.Changes, opRC)
	helper.Register("rc_status", helper.ReadOnly, opRCStatus)
	helper.Register("clone", helper.Changes, opClone)
	// The clone job asks, as the person, which group of their list the new copy is in.
	cli.Register(cli.Command{Name: "__group-of", Hidden: true, Run: groupOf})
}

// ---------------------------------------------------------------- seams (tests replace them)

// GitHub is the GitHub section's functions this section calls.
var GitHub = struct {
	Meta   func(h *helper.Helper, u *users.User) (helper.Dict, error)
	Shared func(h *helper.Helper) (helper.Dict, error)
	Pick   func(meta, shared helper.Dict) map[string]github.Pick
	Add    func(h *helper.Helper, u *users.User, token, name string, shared bool) (any, error)
	Ready  func(h *helper.Helper, u *users.User, repo string) (map[string]string, error)
	Relink func(h *helper.Helper, u *users.User, meta, shared helper.Dict) error
}{github.GhMeta, github.GhShared, github.GhPick, github.GithubAdd, github.GhReady, github.GhRelink}

var (
	// Run runs a command as root (subprocess.run with capture_output): systemctl,
	// systemd-run, loginctl, journalctl.
	Run = run
	// AccountExists is account_exists.
	AccountExists = helper.AccountExists
	// Describe is remotecontrol.describe.
	Describe = remotecontrol.Describe
	// Now is the time in seconds; Sleep waits.
	Now   = func() int64 { return time.Now().Unix() }
	Sleep = time.Sleep
	// Where logind and the user managers keep their files.
	LingerDir  = "/var/lib/systemd/linger"
	RunUserDir = "/run/user"
)

func run(args []string, timeout time.Duration) (person.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return person.Result{}, &person.TimeoutError{Args: args, Timeout: timeout}
	}
	res := person.Result{Args: args, Stdout: stdout.String(), Stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		res.Code = exit.ExitCode()
	default:
		return person.Result{}, err
	}
	return res, nil
}

// calledProcessError is subprocess.CalledProcessError (a check=True run that failed).
type calledProcessError struct {
	args []string
	code int
}

func (e calledProcessError) Error() string {
	return fmt.Sprintf("Command '%s' returned non-zero exit status %d.", strings.Join(e.args, " "), e.code)
}
func (e calledProcessError) TypeName() string { return "CalledProcessError" }

// IsActive is `systemctl is-active -q <unit>` succeeding.
func IsActive(unit string) (bool, error) {
	r, err := Run([]string{"systemctl", "is-active", "-q", unit}, 10*time.Second)
	if err != nil {
		return false, err
	}
	return r.Code == 0, nil
}

func lastLine(text string, limit int) string {
	lines := pystr.SplitLines(pystr.Strip(text), false)
	if len(lines) == 0 {
		return "?"
	}
	return pystr.Head(lines[len(lines)-1], limit)
}

func tinyguy() string { return filepath.Join(config.RepoRoot, "bin", "tinyguy") }

// RcNote is rc_note: the last line Remote Control's unit wrote for a copy of theirs.
func RcNote(h *helper.Helper, u *users.User, name string) (string, error) {
	if h.DryRun {
		return "", nil
	}
	pw, err := pwd.ByName(u.Unix)
	if err != nil {
		return "", nil
	}
	r, err := Run([]string{"journalctl", "_SYSTEMD_USER_UNIT=tinyguy-rc@" + name + ".service",
		"_UID=" + strconv.Itoa(pw.UID), "-n", "1", "-o", "cat", "--no-pager"}, 10*time.Second)
	if err != nil {
		return "", err
	}
	if pystr.Strip(r.Stdout) == "" {
		return "", nil
	}
	lines := pystr.SplitLines(pystr.Strip(r.Stdout), false)
	return pystr.Head(lines[len(lines)-1], 300), nil
}

// ---------------------------------------------------------------- Remote Control

// RCSwitch turns Remote Control of a copy or group on, off or restarts it, as the person.
const RCSwitch = `
set -u
name=$1 what=$2 aw=$3
# Claude is the "claude" window of the copy's agent terminal; the other agents' windows stay.
s="claude-$(printf %s "$name" | tr '.:' '__')" unit="tinyguy-rc@$name.service" mark="$HOME/.config/tinyguy/rc/$name"
case $what in
  on)      mkdir -p "${mark%/*}"; : > "$mark"
           "$aw" stop "$s" claude 2>/dev/null        # its Claude restarts with Remote Control (--continue)
           systemctl --user enable -q "$unit" && systemctl --user restart "$unit" ;;
  off)     rm -f "$mark"
           systemctl --user disable -q --now "$unit"     # ends that Claude; Agents starts one without
           "$aw" stop "$s" claude 2>/dev/null; true ;;
  restart) "$aw" stop "$s" claude 2>/dev/null; systemctl --user restart "$unit" ;;
esac
`

// rcSet is rc_set. One Claude per copy: Remote Control rides on the copy's terminal Claude
// (systemd/user/tinyguy-rc@.service + bin/claude-shell). Switching restarts that Claude,
// which continues the same conversation.
func rcSet(h *helper.Helper, u *users.User, name, on string) (string, error) {
	if on == "on" || on == "restart" {
		c, err := h.Config()
		if err != nil {
			return "", err
		}
		if !c.Agents.Claude {
			return "", helper.Refused("Remote Control is Claude Code's, and Claude Code isn't turned on on this machine " +
				"(an admin turns it on in Settings → Agents)")
		}
		if !ClaudeReady(h, u) {
			return "", helper.Refused("log in to Claude first: Settings → Claude")
		}
	}
	state := "active"
	if on == "off" {
		state = "off"
	}
	if h.DryRun {
		return state, nil
	}
	if err := Linger(h, u); err != nil {
		return "", err
	}
	r, err := person.AsUser(u.Unix, []string{"bash", "-c", RCSwitch, "rc", name, on,
		filepath.Join(config.RepoRoot, "bin", "agent-window")}, person.Opts{Timeout: 60 * time.Second})
	if err != nil {
		return "", err
	}
	if r.Code != 0 {
		return "", helper.Refused("couldn't switch it: " + lastLine(r.Stderr, 200))
	}
	return state, nil
}

// RC is the rc operation, for another operation that holds the change lock (a copy's
// rename starts its Remote Control again).
func RC(h *helper.Helper, req helper.Request) (any, error) { return opRC(h, req) }

func opRC(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name, on := req.Str("name"), req.Str("on")
	if on != "on" && on != "off" && on != "restart" {
		return nil, helper.Refused("on must be on, off or restart")
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	w := l.Group(name)
	_, noCopy := l.Copy(name)
	if w == nil && noCopy != nil {
		return nil, helper.Refusedf("no project or workspace called %s", name)
	}
	if w != nil { // a workspace: your copies of every member, then its folder
		var names []string
		for _, m := range w.Members {
			names = append(names, m.Name)
		}
		have := names
		if !h.DryRun {
			if have, err = h.CopiesPresent(u.Unix, names); err != nil {
				return nil, err
			}
		}
		var missing []string
		for _, n := range names {
			if !contains(have, n) {
				missing = append(missing, n)
			}
		}
		if len(missing) > 0 {
			return nil, helper.Refusedf("get a copy of %s first", strings.Join(missing, ", "))
		}
		if !h.DryRun && on != "off" {
			r, err := person.AsUser(u.Unix, []string{tinyguy(), "render", "workspace", name},
				person.Opts{Timeout: 60 * time.Second, ExtraEnv: map[string]string{"TINYGUY_REPO": config.RepoRoot}})
			if err != nil {
				return nil, err
			}
			if r.Code != 0 {
				return nil, helper.Refused("couldn't make the workspace: " + lastLine(r.Stderr, 200))
			}
		}
	} else if !h.DryRun {
		have, err := h.CopiesPresent(u.Unix, []string{name})
		if err != nil {
			return nil, err
		}
		if len(have) == 0 {
			return nil, helper.Refusedf("you have no copy of %s yet", name)
		}
	}
	if w == nil && on != "off" {
		if p, _ := l.Copy(name); p.RemovedAt != 0 {
			return nil, helper.Refusedf("%s is removed: select Keep to use it again", name)
		}
	}
	state, err := rcSet(h, u, name, on)
	if err != nil {
		return nil, err
	}
	audit.Log("rc", fmt.Sprintf("name=%s %s -> %s", name, on, state), u.Login)
	return helper.Ok("name", name, "rc", state), nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// opRCStatus is Remote Control of each copy and group on their list, or of the one called
// name (remotecontrol.describe), read as them. A copy in a group carries the group's
// name: the group's Claude is that copy's. The session name is the running Claude's, else
// the one it gets (remotecontrol.USync, which renames nothing here: copies does).
func opRCStatus(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	var all []string
	kinds := map[string]string{}
	for _, p := range l.Copies {
		if _, ok := kinds[p.Name]; !ok {
			all = append(all, p.Name)
		}
		kinds[p.Name] = "copy"
	}
	for _, w := range l.Groups {
		if _, ok := kinds[w.Name]; !ok {
			all = append(all, w.Name)
		}
		kinds[w.Name] = "group"
	}
	name := ""
	if pystr.Truthy(req["name"]) {
		name = pystr.Str(req["name"])
	}
	if _, ok := kinds[name]; name != "" && !ok {
		return pyjson.NewOrdered("ok", false, "code", "not_found", "error", "you have no copy or group called "+name), nil
	}
	names := all
	if name != "" {
		names = []string{name}
	}
	facts := helper.Dict{}
	if !h.DryRun && len(names) > 0 {
		home, err := h.Home(u.Unix)
		if err != nil {
			return nil, err
		}
		raw, err := person.RunAs(u.Unix, "remotecontrol.u_facts", []any{home, names}, 30*time.Second)
		if err != nil {
			return nil, err
		}
		facts = helper.DecodeDict(raw)
	}
	sync := map[string]*remotecontrol.SyncEntry{}
	if len(names) > 0 {
		if sync, err = RCSync(h, u, l, c, false); err != nil { // described without the name it gets
			slog.Warn(fmt.Sprintf("Remote Control names for %s: %s", u.Unix, err))
			sync = map[string]*remotecontrol.SyncEntry{}
		}
	}
	now := Now()
	out := pyjson.NewOrdered()
	for _, n := range names {
		f, _ := facts[n].(map[string]any)
		if f == nil {
			f = map[string]any{}
		}
		var g *config.Workspace
		if kinds[n] == "copy" {
			g = l.WorkspaceOf(n)
		}
		want := ""
		if g != nil {
			if s := sync[g.Name]; s != nil {
				want = s.Want
			}
		} else if s := sync[n]; s != nil {
			want = s.Want
		}
		e := pyjson.NewOrdered("name", n, "kind", kinds[n])
		d := Describe(n, f, now, want)
		for _, k := range d.Keys() {
			v, _ := d.Get(k)
			e.Set(k, v)
		}
		if g != nil {
			e.Set("group", g.Name)
		}
		out.Set(n, e)
	}
	return helper.Ok("account", u.Unix, "sessions", out), nil
}

// ---------------------------------------------------------------- Get my copy

// CloneScript is the clone job. Get my copy runs as its own background job (a transient
// systemd unit, as the person), so it survives a closed tab, a reload, and a restart of
// the helper. It clones into ~/projects/.cloning-<name>, sets the branch up, and only then
// moves it to ~/projects/<name>, so a half-done copy never looks finished. git's own
// progress goes to ~/projects/.cloning-<name>.log, which `copies` reads (as them) for the
// card. The script opens that log itself, as the person: no root process (systemd
// included) ever opens a path in their home.
const CloneScript = `
set -uo pipefail
repo=$1 name=$2 branch=$3 ref=$4
mkdir -p "$HOME/projects"
exec >>"$HOME/projects/.cloning-$name.log" 2>&1 || exit 1
# The token for this repository: theirs that covers it, else a shared one (else gh's own login).
tf="$HOME/.config/tinyguy/github/repo/${repo/\//__}.token"
if [ -r "$tf" ]; then GH_TOKEN=$(cat "$tf"); export GH_TOKEN; fi
work="$HOME/projects/.cloning-$name" final="$HOME/projects/$name"
tg="${TINYGUY_REPO:-}/bin/tinyguy"
fail() { echo "TINYGUY-FAILED $*"; rm -rf "$work"; exit 1; }
mkdir -p "$HOME/projects"; rm -rf "$work"
echo "TINYGUY-PHASE Connecting to GitHub"
if [ -n "$ref" ]; then
  gh repo clone "$repo" "$work" -- --progress --reference-if-able "$HOME/projects/$ref" --dissociate || fail "git clone failed"
else
  gh repo clone "$repo" "$work" -- --progress || fail "git clone failed"
fi
cd "$work" || fail "no clone"
if [ -n "$branch" ]; then
  echo "TINYGUY-PHASE Switching to $branch"
  if git ls-remote --exit-code --heads origin "$branch" >/dev/null 2>&1; then
    git switch -q -c "$branch" --track "origin/$branch" 2>/dev/null || git switch -q "$branch" || fail "couldn't switch to $branch"
  else
    git switch -q -c "$branch" || fail "couldn't make branch $branch"
    echo "TINYGUY-NOTE new branch $branch, made from the default branch: push it when ready"
  fi
fi
cd "$HOME"
[ ! -e "$final" ] || fail "$final appeared meanwhile"
mv "$work" "$final" || fail "couldn't move it into place"
# A new copy has no seed marker (internal/serve): its first start seeds it.
rm -f "$HOME/.config/tinyguy/serve/$name/seeded"
# The agents' folder trust for it, when it qualifies (internal/foldertrust), before
# anything starts an agent in it.
"$tg" foldertrust mine "$name" >/dev/null 2>&1 \
  || echo "TINYGUY-NOTE the agents' folder trust wasn't recorded, so each agent asks whether you trust this folder"
# In a group: the copy joins the group's folder, and the group's Claude is its Claude.
grp=$("$tg" __group-of "$name" 2>/dev/null)
if [ -n "$grp" ]; then
  echo "TINYGUY-PHASE Joining its group"
  "$tg" render workspace "$grp" >/dev/null 2>&1 || true
fi
if [ -z "$grp" ] && [ -f "$HOME/.claude/.credentials.json" ] && [ -S "${XDG_RUNTIME_DIR:-/nonexistent}/bus" ]; then
  echo "TINYGUY-PHASE Starting Remote Control"
  mkdir -p "$HOME/.config/tinyguy/rc" && : > "$HOME/.config/tinyguy/rc/$name"
  { systemctl --user enable -q "tinyguy-rc@$name.service" && systemctl --user restart "tinyguy-rc@$name.service"; } >/dev/null 2>&1 \
    || echo "TINYGUY-NOTE Remote Control didn't start; turn it on from the card"
fi
echo "TINYGUY-DONE"
`

// groupOf is `tinyguy __group-of <copy>` (the clone job, as the person): the name of the
// group of their own list that copy is in, or nothing.
func groupOf(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: tinyguy __group-of <copy>")
		return 2
	}
	l, err := lists.LoadMine("")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if w := l.WorkspaceOf(args[0]); w != nil {
		fmt.Fprintln(stdout, w.Name)
	} else {
		fmt.Fprintln(stdout)
	}
	return 0
}

var progressRE = regexp.MustCompile(`^(remote: )?(Enumerating objects|Counting objects|Compressing objects|Receiving objects` +
	`|Resolving deltas|Updating files|Checking out files)[^0-9]*([0-9]+)%`)

// CloneProgress is clone_progress: what the card shows, from the end of a clone log (git
// writes progress with \r).
func CloneProgress(tail string) *pyjson.Ordered {
	text := strings.ReplaceAll(tail, "\r", "\n")
	out := pyjson.NewOrdered("phase", "Starting", "pct", nil)
	lastError := ""
	has := func(k string) bool { _, ok := out.Get(k); return ok }
	for _, l := range pystr.SplitLines(text, false) {
		l = pystr.Strip(l)
		if l == "" {
			continue
		}
		switch {
		case strings.HasPrefix(l, "TINYGUY-FAILED"):
			why := pystr.Strip(strings.TrimPrefix(l, "TINYGUY-FAILED"))
			if why == "" {
				why = "failed"
			}
			out = pyjson.NewOrdered("failed", why)
		case strings.HasPrefix(l, "TINYGUY-DONE"):
			out = pyjson.NewOrdered("done", true)
		case strings.HasPrefix(l, "TINYGUY-PHASE"):
			out = pyjson.NewOrdered("phase", pystr.Strip(strings.TrimPrefix(l, "TINYGUY-PHASE")), "pct", nil)
		case strings.HasPrefix(l, "TINYGUY-NOTE"):
			out.Set("note", pystr.Strip(strings.TrimPrefix(l, "TINYGUY-NOTE")))
		case !has("failed") && !has("done"):
			if m := progressRE.FindStringSubmatch(l); m != nil {
				pct, _ := strconv.Atoi(m[3])
				out.Set("phase", m[2]).Set("pct", pct)
			} else if strings.HasPrefix(l, "fatal:") || strings.HasPrefix(l, "error:") ||
				strings.HasPrefix(l, "remote: error") || strings.HasPrefix(l, "GraphQL:") || strings.HasPrefix(l, "HTTP ") {
				lastError = pystr.Head(l, 300)
			}
		}
	}
	if f, ok := out.Get("failed"); ok && lastError != "" {
		out.Set("failed", f.(string)+": "+lastError)
	}
	return out
}

func opClone(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name := req.Str("name")
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	p, err := l.Copy(name)
	if err != nil {
		return nil, helper.Refusedf("you have no copy called %s on your list", name)
	}
	return StartClone(h, u, p, true)
}
