package accounts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/apitokens"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/agentops"
	"github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/helper/rcclone"
	"github.com/treehousetim/tinyguy/internal/helper/secrets"
	"github.com/treehousetim/tinyguy/internal/helper/sites"
	"github.com/treehousetim/tinyguy/internal/helper/sshapi"
	"github.com/treehousetim/tinyguy/internal/helper/system"
	"github.com/treehousetim/tinyguy/internal/mail"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/scans"
	"github.com/treehousetim/tinyguy/internal/sshkeys"
	"github.com/treehousetim/tinyguy/internal/users"
)

// DevGroup is everyone with an account; shared project history later.
const DevGroup = "dev"

func init() {
	helper.Register("status", helper.ReadOnly, opStatus)
	helper.Register("welcome", helper.Changes, opWelcome)
	helper.Register("docker", helper.Changes, opDocker)
	helper.Register("git", helper.Changes, opGit)
	helper.Register("list", helper.ReadOnly, opList)
	helper.Register("invite", helper.Changes, opInvite)
	helper.Register("set_role", helper.Changes, opSetRole)
	helper.Register("revoke", helper.Changes, opRevoke)

	// `dev users docker` and `dev users revoke` (as root) run the same steps as the
	// dashboard's: users.Main calls them through these hooks.
	users.Hooks.Docker = func(login string) (bool, string) {
		resp, err := opDocker(helper.New(), helper.Request{"login": strings.ToLower(login)})
		if err != nil {
			return false, err.Error()
		}
		o := resp.(*pyjson.Ordered)
		ok, _ := o.Get("ok")
		note, _ := o.Get("note")
		return ok == true, pystr.Str(note)
	}
	users.Hooks.StopPerson = func(u *users.User) []string {
		done, err := StopPerson(helper.New(), u)
		if err != nil {
			slog.Error("stopping a revoked person", "account", u.Unix, "error", err)
			done = append(done, fmt.Sprintf("✗ %s", err))
		}
		return done
	}
}

// The steps of other sections and packages this one calls, and the machine's commands:
// variables, so that tests replace them (the Python tests' mock.patch).
var (
	ensureClaude       = agentops.EnsureClaude
	ensureGrok         = agentops.EnsureGrok
	ensureAgy          = agentops.EnsureAgy
	ensurePersonAgents = agentops.EnsurePersonAgents
	wantedVersion      = func(id string, c *config.Config) string {
		a, ok := agents.Get(id)
		if !ok {
			return ""
		}
		return agents.Wanted(a, c)
	}

	ghShared = github.GhShared
	ghMeta   = github.GhMeta
	ghPick   = github.GhPick
	ghRelink = github.GhRelink

	linger = rcclone.Linger

	serveDB     = sites.ServeDB
	saveServeDB = sites.SaveServeDB
	writeRoutes = sites.WriteRoutes

	tokens     = secrets.Tokens
	saveTokens = secrets.SaveTokens
	writeValue = secrets.WriteValue
	relink     = secrets.Relink

	// the memory limits of a person's slice (internal/helper/system)
	personLimits = system.ApplyPersonLimits
	dropLimits   = system.RemovePersonLimits

	sshSync         = sshapi.SSHSync
	forgetKeys      = forgetSSHKeys
	forgetAPITokens = forgetPersonTokens
	forgetScans     = scans.RemovePerson // their kept scans (/var/lib/tinyguy/scans/<folder>)

	// mailReadyFn is mail_ready's check (the dry_run rule is mailReady's).
	mailReadyFn = func(h *helper.Helper) bool { return mail.Configured(mail.ReadEnv(h.MailEnv)) }
	mailSend    = func(h *helper.Helper, to []string, subject, body string) error {
		return mail.Send(to, subject, body, mail.ReadEnv(h.MailEnv))
	}

	// Run runs a command as root (subprocess.run): check makes a non-zero exit an error,
	// capture keeps its output out of the journal, timeout 0 is none.
	Run = run
	// chmod is os.chmod (the home folder itself: root's /home holds its name).
	chmod = os.Chmod
)

// ---------------------------------------------------------------- the commands

// CalledProcessError is subprocess.CalledProcessError: a command run with check failed.
type CalledProcessError struct {
	Args []string
	Code int
}

func (e *CalledProcessError) Error() string {
	q := make([]string, len(e.Args))
	for i, a := range e.Args {
		q[i] = pystr.Repr(a)
	}
	return fmt.Sprintf("Command '[%s]' returned non-zero exit status %d.", strings.Join(q, ", "), e.Code)
}

func (e *CalledProcessError) TypeName() string { return "CalledProcessError" }

func run(args []string, check, capture bool, timeout time.Duration) error {
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if !capture {
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr // the journal (stdout is the helper's own)
	}
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return &person.TimeoutError{Args: args, Timeout: timeout}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if check {
			return &CalledProcessError{Args: args, Code: exit.ExitCode()}
		}
		return nil
	}
	return err
}

// ---------------------------------------------------------------- the checks of what people type

// nameOK is NAME_RE (^[^\x00-\x1f<>]{1,80}$), fullmatch: 1 to 80 characters, no control
// characters below space, no < or >.
func nameOK(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	n := utf8.RuneCountInString(s)
	if n < 1 || n > 80 {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= 0x1f || r == '<' || r == '>' })
}

// EmailOK is EMAIL_RE (^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$), fullmatch, with Python's Unicode
// \s: one @, something before it, and a dot with something on both sides after it; no
// whitespace, < or >.
func EmailOK(s string) bool {
	if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return pystr.IsSpace(r) || r == '<' || r == '>' }) {
		return false
	}
	local, domain, found := strings.Cut(s, "@")
	if !found || local == "" || strings.Contains(domain, "@") || len(domain) < 3 {
		return false
	}
	return strings.Contains(domain[1:len(domain)-1], ".")
}

// isDigits is str.isdigit: at least one character, every one a digit.
func isDigits(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsDigit(r) })
}

// ---------------------------------------------------------------- wizard

func opStatus(h *helper.Helper, req helper.Request) (any, error) {
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	u := reg.ByLogin(req.Str("login"))
	if u == nil {
		return nil, helper.Refused("not on this machine's user list")
	}
	repos, err := h.KnownRepos(u.Unix, c)
	if err != nil {
		return nil, err
	}
	if repos == nil {
		repos = []string{}
	}
	steps := pyjson.NewOrdered("account", false, "git", false, "github", false)
	if c.Agents.Claude {
		steps.Set("claude", false)
	}
	out := pyjson.NewOrdered("login", u.Login, "account", u.Unix, "role", u.Role, "status", u.Status,
		"dashboard", c.DashboardFQDN(), "repos", repos, "steps", steps)
	if u.Status != "active" || !helper.AccountExists(u.Unix) || h.DryRun {
		return out, nil
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return nil, err
	}
	steps.Set("account", true)
	kinds, err := h.Kinds(u.Unix, []string{filepath.Join(home, ".local", "bin", "claude"),
		filepath.Join(home, ".claude", ".credentials.json")})
	if err != nil {
		return nil, err
	}
	claude, creds := kindAt(kinds, 0), kindAt(kinds, 1)
	if c.Agents.Claude && claude == "" {
		note, err := ensureClaude(h, u.Unix, home, true) // self-repair
		if err != nil {
			return nil, err
		}
		out.Set("claude_install", note)
	}
	if c.Agents.Grok {
		k, err := h.Kinds(u.Unix, []string{filepath.Join(home, ".grok", "bin", "grok")})
		if err != nil {
			return nil, err
		}
		if kindAt(k, 0) == "" {
			note, err := ensureGrok(h, u.Unix, true, wantedVersion("grok", c)) // self-repair
			if err != nil {
				return nil, err
			}
			out.Set("grok_install", note)
		}
	}
	if c.Agents.Agy {
		k, err := h.Kinds(u.Unix, []string{filepath.Join(home, ".local", "bin", "agy")})
		if err != nil {
			return nil, err
		}
		if kindAt(k, 0) == "" {
			note, err := ensureAgy(h, u.Unix, true, wantedVersion("agy", c)) // self-repair
			if err != nil {
				return nil, err
			}
			out.Set("agy_install", note)
		}
	}
	r, err := person.AsUser(u.Unix, []string{"git", "config", "--global", "user.email"}, person.Opts{Timeout: 10 * time.Second})
	if err != nil {
		return nil, err
	}
	gitEmail := pystr.Strip(r.Stdout)
	steps.Set("git", r.Code == 0 && gitEmail != "")
	out.Set("git_email", gitEmail)
	r, err = person.AsUser(u.Unix, []string{"git", "config", "--global", "user.name"}, person.Opts{Timeout: 10 * time.Second})
	if err != nil {
		return nil, err
	}
	out.Set("git_name", pystr.Strip(r.Stdout))
	r, err = person.AsUser(u.Unix, []string{"gh", "auth", "status", "--hostname", "github.com"}, person.Opts{Timeout: 20 * time.Second})
	if err != nil {
		return nil, err
	}
	ownGH := r.Code == 0
	// The GitHub step is done with their own gh login, or when every repository on the list
	// has a token their copies use (github_list's "using"): a shared token, or their own.
	shared, using, err := githubUsing(h, u)
	if err != nil {
		return nil, err
	}
	sharedOut := []any{}
	uncovered := []string{}
	all := true
	for _, x := range repos {
		p, ok := using[x]
		if !ok {
			uncovered = append(uncovered, x)
			all = false
			continue
		}
		if p.Shared {
			name := ""
			if t, ok := shared[p.ID].(map[string]any); ok {
				if v, ok := t["name"]; ok {
					name = pystr.Str(v)
				}
			}
			sharedOut = append(sharedOut, pyjson.NewOrdered("repo", x, "name", name))
		}
	}
	out.Set("github_shared", sharedOut)
	out.Set("github_uncovered", uncovered)
	steps.Set("github", ownGH || (len(repos) > 0 && all))
	if ownGH && gitEmail == "" {
		// For the next step: their name and private GitHub address, filled in for them.
		r, err := person.AsUser(u.Unix, []string{"gh", "api", "user", "--jq", `[.login, (.id|tostring), (.name // "")] | @tsv`},
			person.Opts{Timeout: 20 * time.Second})
		if err != nil {
			return nil, err
		}
		var parts []string
		if r.Code == 0 {
			parts = strings.Split(pystr.Strip(r.Stdout), "\t")
		}
		if len(parts) >= 2 && isDigits(parts[1]) {
			name := ""
			if len(parts) > 2 {
				name = parts[2]
			}
			out.Set("github_login", parts[0])
			out.Set("github_name", name)
			out.Set("github_noreply", parts[1]+"+"+parts[0]+"@users.noreply.github.com")
		}
	}
	if c.Agents.Claude {
		steps.Set("claude", creds != "")
	}
	return out, nil
}

// githubUsing is the shared tokens and which token covers each of u's repositories. A
// failure to read them (as the person, or the files) is logged and counts as none; a
// refusal is the answer.
func githubUsing(h *helper.Helper, u *users.User) (helper.Dict, map[string]github.Pick, error) {
	shared, err := ghShared(h)
	var meta helper.Dict
	if err == nil {
		meta, err = ghMeta(h, u)
	}
	if err != nil {
		if refused.Is(err) {
			return nil, nil, err
		}
		slog.Warn(fmt.Sprintf("GitHub tokens of %s: %s", u.Unix, err))
		return helper.Dict{}, map[string]github.Pick{}, nil
	}
	return shared, ghPick(meta, shared), nil
}

func kindAt(kinds []string, i int) string {
	if i < len(kinds) {
		return kinds[i]
	}
	return ""
}

func opWelcome(h *helper.Helper, req helper.Request) (any, error) {
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	lock, err := users.Locked(h.RegistryPath) // held from the load until after the save
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	login := strings.ToLower(req.Str("login"))
	u, err := reg.Redeem(login, req.Str("code"), 0)
	if err != nil {
		return nil, err
	}
	if u.Unix == c.AdminAccount || users.Reserved[u.Unix] {
		return nil, helper.Refusedf("account name %s is reserved: the account name comes from the Tailscale login, so this login can't get one here (ask an admin)", u.Unix)
	}
	if helper.AccountExists(u.Unix) {
		// Only adopt an account that this system made for this person before (a re-run
		// after a failure, or someone revoked and invited again); never someone else's
		// or a system account.
		entry, err := pwd.ByName(u.Unix)
		if err != nil {
			return nil, err
		}
		if entry.UID < 1001 || entry.Gecos != "tinyguy "+u.Login {
			return nil, helper.Refusedf("an account called %s already exists: the account name comes from the Tailscale login, so this login can't get one here (ask an admin)", u.Unix)
		}
	}
	steps := []string{}
	if !h.DryRun {
		if err := Run([]string{"groupadd", "-f", DevGroup}, true, false, 0); err != nil {
			return nil, err
		}
		if !helper.AccountExists(u.Unix) {
			if err := Run([]string{"useradd", "--create-home", "--shell", "/bin/bash", "--groups", DevGroup,
				"--comment", "tinyguy " + u.Login, u.Unix}, true, false, 0); err != nil {
				return nil, err
			}
			steps = append(steps, "created account "+u.Unix)
		} else {
			// A revoked account (op_revoke locked it and set it to expired): its expiry
			// date cleared (their systemd user manager starts through PAM, which checks
			// it), then unlocked (usermod refuses this when there's no lock; harmless).
			if err := Run([]string{"usermod", "--expiredate", "", u.Unix}, false, false, 0); err != nil {
				return nil, err
			}
			if err := Run([]string{"usermod", "--unlock", u.Unix}, false, true, 0); err != nil {
				return nil, err
			}
		}
		home, err := h.Home(u.Unix)
		if err != nil {
			return nil, err
		}
		if err := chmod(home, 0o750); err != nil { // the home folder itself: root's /home holds its name
			return nil, err
		}
		entry, err := pwd.ByName(u.Unix)
		if err != nil {
			return nil, err
		}
		if !(1001 <= entry.UID && entry.UID <= 1299) {
			return nil, helper.Refusedf("account %s got uid %d, outside the web terminal range (1001-1299)", u.Unix, entry.UID)
		}
		// before Docker and the terminal start, so everything of theirs runs inside the limits
		if err := personLimits(h, u.Unix); err != nil {
			return nil, err
		}
		notes, err := ensurePersonAgents(h, u, c)
		if err != nil {
			return nil, err
		}
		steps = append(steps, notes...)
		note, err := EnsureDocker(h, u)
		if err != nil {
			return nil, err
		}
		steps = append(steps, note)
		if _, err := person.AsUser(u.Unix, []string{"bash", "-c", "grep -qs '.local/bin' ~/.bashrc || " +
			"echo 'export PATH=\"$HOME/.local/bin:$PATH\"' >> ~/.bashrc"}, person.Opts{}); err != nil {
			return nil, err
		}
		if err := Run([]string{"systemctl", "enable", "--now", "tinyguy-term@" + u.Unix + ".service"}, true, false, 0); err != nil {
			return nil, err
		}
		steps = append(steps, "started their web terminal")
		shared, err := ghShared(h)
		if err != nil {
			return nil, err
		}
		if len(shared) > 0 {
			// the shared GitHub tokens' links, for the repositories they cover
			if err := ghRelink(h, u, helper.Dict{}, nil); err != nil {
				if refused.Is(err) {
					return nil, err
				}
				slog.Warn(fmt.Sprintf("GitHub links for %s: %s", u.Unix, err))
			}
		}
	}
	if _, err := reg.Activate(login); err != nil {
		return nil, err
	}
	if !h.DryRun {
		if err := reg.Save(); err != nil {
			return nil, err
		}
	}
	audit.Log("welcome", fmt.Sprintf("login=%s account=%s role=%s", u.Login, u.Unix, u.Role), u.Login)
	return helper.Ok("account", u.Unix, "done", steps), nil
}

// DockerScript sets up (or repairs) a person's rootless Docker, run as them.
const DockerScript = `
set -u
# Like Docker on a laptop: host.docker.internal is this machine (its loopback, where
# copies publish their ports), so one container can reach another copy's site, e.g. a
# site's dev server proxying to its app. slirp4netns maps 10.0.2.2 to the host's loopback
# once host loopback is allowed.
changed=0
dropin="$HOME/.config/systemd/user/docker.service.d/tinyguy.conf"
want=$'[Service]\nEnvironment=DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false\n'
if [ "$(cat "$dropin" 2>/dev/null)"$'\n' != "$want" ]; then
  mkdir -p "${dropin%/*}"; printf '%s' "$want" > "$dropin"; changed=1
fi
mkdir -p "$HOME/.config/docker"
python3 - "$HOME/.config/docker/daemon.json" <<'PY' && changed=1
import json, sys
f = sys.argv[1]
try:
    d = json.load(open(f))
except (OSError, ValueError):
    d = {}
if d.get("host-gateway-ip") == "10.0.2.2":
    sys.exit(1)
d["host-gateway-ip"] = "10.0.2.2"
json.dump(d, open(f, "w"), indent=1)
PY
# (DOCKER_HOST is set by the helper, so ` + "`docker context show`" + ` would say "default": ask Docker itself)
if systemctl --user is-active -q docker.service && docker info --format '{{.SecurityOptions}}' 2>/dev/null | grep -q rootless; then
  if [ $changed = 1 ] || pgrep -u "$(id -u)" -f -- "rootlesskit.*--disable-host-loopback" >/dev/null; then
    systemctl --user daemon-reload && systemctl --user restart docker.service && echo "updated" && exit 0
  fi
  echo "already"; exit 0
fi
dockerd-rootless-setuptool.sh install >/tmp/tinyguy-docker-setup.$$ 2>&1 || { tail -5 /tmp/tinyguy-docker-setup.$$; rm -f /tmp/tinyguy-docker-setup.$$; exit 1; }
rm -f /tmp/tinyguy-docker-setup.$$
systemctl --user enable -q docker.service
docker context use rootless >/dev/null 2>&1 || true
docker info --format '{{.SecurityOptions}}' 2>/dev/null | grep -q rootless && echo "ok" || { echo "docker isn't answering"; exit 1; }
`

// EnsureDocker is ensure_docker: their own Docker (rootless). Containers run as them, not
// as root, so it grants nothing beyond their own account. Its published ports are
// ordinary sockets of theirs, so the firewall applies (unlike the system Docker's).
func EnsureDocker(h *helper.Helper, u *users.User) (string, error) {
	if h.DryRun {
		return "Docker ready", nil
	}
	if err := linger(h, u); err != nil {
		return "", err
	}
	r, err := person.AsUser(u.Unix, []string{"bash", "-c", DockerScript}, person.Opts{Timeout: 300 * time.Second})
	if err != nil {
		return "", err
	}
	if r.Code != 0 {
		slog.Warn(fmt.Sprintf("rootless Docker for %s failed: %s", u.Unix, pystr.Tail(pystr.Strip(r.Stdout), 400)))
		return "Docker didn't set up (an admin can retry: dev users docker <login>)", nil
	}
	last := ""
	if lines := pystr.SplitLines(pystr.Strip(r.Stdout), false); len(lines) > 0 {
		last = lines[len(lines)-1]
	}
	switch last {
	case "already":
		return "Docker already set up", nil
	case "updated":
		return "Docker updated (restarted)", nil
	}
	return "set up your own Docker", nil
}

// opDocker: admins for anyone; a person for themselves.
func opDocker(h *helper.Helper, req helper.Request) (any, error) {
	login := req.Str("login")
	if req.Bool("actor") {
		if actor, isStr := req.String("actor"); !isStr || actor != login {
			if _, err := h.Admin(req); err != nil {
				return nil, err
			}
		}
	}
	u, err := h.Active(helper.Request{"login": login})
	if err != nil {
		return nil, err
	}
	msg, err := EnsureDocker(h, u)
	if err != nil {
		return nil, err
	}
	actor := u.Login
	if req.Bool("actor") {
		actor = req.Str("actor")
	}
	audit.Log("docker", fmt.Sprintf("login=%s account=%s -> %s", u.Login, u.Unix, msg), actor)
	return pyjson.NewOrdered("ok", !strings.HasPrefix(msg, "Docker didn't"), "note", msg), nil
}

func opGit(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name, email := pystr.Strip(req.Str("name")), pystr.Strip(req.Str("email"))
	if !nameOK(name) {
		return nil, helper.Refused("enter your name (up to 80 characters)")
	}
	if !EmailOK(email) {
		return nil, helper.Refused("that doesn't look like an email address")
	}
	if !h.DryRun {
		for _, kv := range [][2]string{{"user.name", name}, {"user.email", email}, {"init.defaultBranch", "main"}} {
			// "--": a value that starts with "-" is never read as an option
			r, err := person.AsUser(u.Unix, []string{"git", "config", "--global", "--", kv[0], kv[1]}, person.Opts{Timeout: 10 * time.Second})
			if err != nil {
				return nil, err
			}
			if r.Code != 0 {
				return nil, helper.Refused("git config failed: " + pystr.Head(pystr.Strip(r.Stderr), 200))
			}
		}
	}
	audit.Log("git", fmt.Sprintf("login=%s account=%s email=%s", u.Login, u.Unix, email), u.Login)
	return helper.Ok(), nil
}

// ---------------------------------------------------------------- the user list

func opList(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	list := []any{}
	for _, u := range reg.Users {
		// every field but invite_hash, in the file's order
		list = append(list, pyjson.NewOrdered("login", u.Login, "unix", u.Unix, "role", u.Role, "status", u.Status,
			"name", u.Name, "invite_expires", u.InviteExpires, "created", u.Created))
	}
	return pyjson.NewOrdered("users", list, "mail", mailReady(h)), nil
}

// mailReady is mail_ready: this machine sends mail (never in a dry run).
func mailReady(h *helper.Helper) bool {
	if h.DryRun {
		return false
	}
	return mailReadyFn(h)
}

func opInvite(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	lock, err := users.Locked(h.RegistryPath) // held from the load until after the save
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	role := "member"
	if req.Bool("admin") {
		role = "admin"
	}
	// the account is always derived from the login
	u, code, err := reg.Invite(req.Str("login"), "", role, c.AdminAccount, 0)
	if err != nil {
		return nil, err
	}
	if !h.DryRun {
		if err := reg.Save(); err != nil {
			return nil, err
		}
	}
	audit.Log("invite", fmt.Sprintf("login=%s account=%s role=%s", u.Login, u.Unix, u.Role), actor)
	fqdn := c.DashboardFQDN()
	text := users.InvitationText(fqdn, u.Login, code, "", u.InviteExpires)
	out := helper.Ok("login", u.Login, "account", u.Unix, "role", u.Role, "expires", u.InviteExpires,
		"invitation", text, "mailed", false)
	if req.Bool("email") {
		switch {
		case !EmailOK(u.Login):
			out.Set("mail_error", u.Login+" isn't an email address; copy the invitation instead")
		case !mailReady(h):
			out.Set("mail_error", "this machine doesn't send mail yet (dev mail setup); copy the invitation instead")
		default:
			err := mailSend(h, []string{u.Login}, "Your invitation to "+fqdn,
				text+fmt.Sprintf("\n(Sent for %s from %s.)\n", actor, fqdn))
			var me *mail.Error
			switch {
			case err == nil:
				out.Set("mailed", true)
				audit.Log("invite-mailed", "login="+u.Login, actor)
			case errors.As(err, &me):
				out.Set("mail_error", "email failed: "+me.Error())
			default:
				return nil, err
			}
		}
	}
	return out, nil
}

func opSetRole(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	lock, err := users.Locked(h.RegistryPath) // held from the load until after the save
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	u, err := reg.SetRole(req.Str("login"), req.Str("new_role"))
	if err != nil {
		return nil, err
	}
	if !h.DryRun {
		if err := reg.Save(); err != nil {
			return nil, err
		}
	}
	audit.Log("role", fmt.Sprintf("login=%s role=%s", u.Login, u.Role), actor)
	return helper.Ok(), nil
}

func opRevoke(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	lock, err := users.Locked(h.RegistryPath) // held from the load until after the save
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	u, err := reg.Revoke(req.Str("login"))
	if err != nil {
		return nil, err
	}
	if !h.DryRun {
		if err := reg.Save(); err != nil {
			return nil, err
		}
	}
	lock.Unlock() // the list is saved; StopPerson doesn't change it
	done, err := StopPerson(h, u)
	var stopErr *StopError
	if errors.As(err, &stopErr) {
		// revoked on the list, and every step ran; some failed: say which, with what was done
		audit.Log("revoke", fmt.Sprintf("login=%s account=%s: %s; %s", u.Login, u.Unix, strings.Join(done, "; "), stopErr), actor)
		return pyjson.NewOrdered("ok", false, "error",
			fmt.Sprintf("%s is revoked and can't get in, but %s", u.Login, stopErr), "done", done), nil
	}
	if err != nil {
		return nil, err
	}
	audit.Log("revoke", fmt.Sprintf("login=%s account=%s: %s", u.Login, u.Unix, strings.Join(done, "; ")), actor)
	return helper.Ok("done", done,
		"note", u.Unix+"'s files are kept; their account is locked and nothing of theirs is running."), nil
}

// StopPerson is stop_person: a revoked person's sites come off the edge, their shared
// Doppler tokens become private (other people's copies stop using them), their kept scans
// are deleted, and their
// account is locked with everything it runs stopped: the web terminal, clone jobs,
// lingering, their systemd user manager (Remote Control, sites, rootless Docker) and any
// other process. Invited and welcomed again (op_welcome), the account is unlocked and its
// user manager starts its enabled services; each site is routed again when started from
// the dashboard. It returns what was done, one line each.
//
// Every step runs even when one before it fails: the account is locked and its processes
// stopped whatever happened to the sites, tokens and keys. The steps that failed come back
// as a *StopError, with what was done.
func StopPerson(h *helper.Helper, u *users.User) ([]string, error) {
	done := []string{}
	var problems []string
	step := func(name string, fn func() error) {
		if err := fn(); err != nil {
			slog.Error("stopping a revoked person", "account", u.Unix, "step", name, "error", err)
			problems = append(problems, name+": "+err.Error())
		}
	}
	c, cerr := h.Config()
	if cerr != nil {
		step("config", func() error { return cerr })
	}

	step("sites", func() error {
		d, err := serveDB(h)
		if err != nil {
			return err
		}
		siteMap, _ := d["sites"].(map[string]any)
		var gone []string
		for k, s := range siteMap {
			if sd, ok := s.(map[string]any); ok && sd["unix"] == u.Unix {
				gone = append(gone, k)
			}
		}
		sort.Strings(gone)
		if len(gone) == 0 {
			return nil
		}
		if c == nil {
			return cerr
		}
		for _, k := range gone {
			delete(siteMap, k)
		}
		if err := saveServeDB(h, d); err != nil {
			return err
		}
		if err := writeRoutes(h, c, d); err != nil {
			return err
		}
		done = append(done, "sites off: "+strings.Join(gone, ", "))
		return nil
	})

	step("Doppler tokens", func() error {
		toks, err := tokens(h)
		if err != nil {
			return err
		}
		// The tokens in their ids' order: tokens.json's own order, since _save_tokens writes it
		// with sorted keys (a Go map keeps no order of its own).
		ids := make([]string, 0, len(toks))
		for id := range toks {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		var shared []map[string]any
		for _, id := range ids {
			t, ok := toks[id].(map[string]any)
			if ok && pystr.Truthy(t["shared"]) && strings.EqualFold(ownerOf(t), u.Login) {
				shared = append(shared, t)
			}
		}
		if len(shared) == 0 {
			return nil
		}
		for _, t := range shared {
			t["shared"] = false
		}
		var valueErr error
		if !h.DryRun {
			for _, t := range shared {
				tid, okID := t["id"]
				owner, okOwner := t["owner_unix"]
				switch {
				case !okID:
					slog.Warn(fmt.Sprintf("Doppler token %s: %s", pystr.Str(tid), "'id'"))
				case !okOwner:
					slog.Warn(fmt.Sprintf("Doppler token %s: %s", pystr.Str(tid), "'owner_unix'"))
				default:
					if err := writeValue(h, pystr.Str(tid), "", false, pystr.Str(owner)); err != nil {
						if refused.Is(err) && valueErr == nil {
							valueErr = err
						}
						slog.Warn(fmt.Sprintf("Doppler token %s: %s", pystr.Str(tid), err))
					}
				}
			}
			if err := saveTokens(h, toks); err != nil {
				return err
			}
			if c == nil {
				return cerr
			}
			if err := relink(h, c, toks); err != nil {
				return err
			}
		}
		names := make([]string, len(shared))
		for i, t := range shared {
			names[i] = pystr.Str(t["name"])
		}
		done = append(done, "Doppler tokens made private: "+strings.Join(names, ", "))
		return valueErr
	})

	step("SSH keys", func() error {
		fps, err := forgetKeys(u.Unix, h.SSHKeysDir)
		if err != nil {
			return err
		}
		if len(fps) > 0 {
			audit.Log("ssh-key", "remove account="+u.Unix+" "+strings.Join(fps, " ")+" (revoked)", "revoke")
			done = append(done, fmt.Sprintf("SSH keys deleted: %d", len(fps)))
		}
		return nil
	})
	if problem := sshSync(h, "revoke"); problem != "" {
		done = append(done, "SSH: "+problem)
	}
	step("API tokens", func() error {
		tids, err := forgetAPITokens(h.APITokens, u.Unix)
		if err != nil {
			return err
		}
		if len(tids) > 0 {
			audit.Log("api-token", "revoke account="+u.Unix+" "+strings.Join(tids, " ")+" (revoked)", "revoke")
			done = append(done, fmt.Sprintf("API tokens deleted: %d", len(tids)))
		}
		return nil
	})
	if !h.DryRun {
		step("kept scans", func() error {
			n, err := forgetScans(u.Login)
			if err == nil && n > 0 {
				done = append(done, fmt.Sprintf("kept scans deleted: %d", n))
			}
			return err
		})
	}

	if !h.DryRun && helper.AccountExists(u.Unix) {
		cmds := [][]string{
			{"usermod", "--lock", "--expiredate", "1", u.Unix}, // PAM refuses every later start
			{"systemctl", "disable", "--now", "tinyguy-term@" + u.Unix + ".service"},
			{"systemctl", "stop", "tinyguy-clone-" + u.Unix + "_*.service"},
			{"systemctl", "stop", "tinyguy-checks-" + u.Unix + "_*.service"},
			{"loginctl", "disable-linger", u.Unix},
		}
		if entry, err := pwd.ByName(u.Unix); err != nil {
			step("user manager", func() error { return err })
		} else {
			cmds = append(cmds, []string{"systemctl", "stop", fmt.Sprintf("user@%d.service", entry.UID)})
		}
		cmds = append(cmds, []string{"pkill", "-KILL", "-u", u.Unix})
		before := len(problems)
		for _, cmd := range cmds {
			step(strings.Join(cmd, " "), func() error { return Run(cmd, false, true, 120*time.Second) })
		}
		if len(problems) == before {
			done = append(done, "account locked; terminal, clone and check jobs, user services and processes stopped")
		}
		step("memory limits", func() error {
			_, err := dropLimits(h, u.Unix)
			return err
		})
	}
	if len(problems) > 0 {
		return done, &StopError{Problems: problems}
	}
	return done, nil
}

// StopError is the steps of StopPerson that failed, each "<step>: <error>".
type StopError struct{ Problems []string }

func (e *StopError) Error() string { return "some steps failed: " + strings.Join(e.Problems, "; ") }

// forgetSSHKeys is stop_person's read_keys + write_keys(account, []): a revoked person's
// key file deleted. It returns the deleted keys' fingerprints, in the order added; when
// they had none, nothing is written.
func forgetSSHKeys(account, base string) ([]string, error) {
	keys, err := sshkeys.ReadKeys(account, base)
	if err != nil || len(keys) == 0 {
		return nil, err
	}
	if err := sshkeys.WriteKeys(account, nil, base); err != nil {
		return nil, err
	}
	fps := make([]string, len(keys))
	for i, k := range keys {
		fps[i] = k.Fingerprint()
	}
	return fps, nil
}

// forgetPersonTokens is stop_person's `with apitokens.LOCK:` part (and the file's lock): every API token of a
// revoked person out of the store (saved only when there were some). It returns their ids.
func forgetPersonTokens(path, account string) ([]string, error) {
	unlock, err := apitokens.Locked(path)
	if err != nil {
		return nil, err
	}
	defer unlock()
	data, err := apitokens.Load(path)
	if err != nil {
		return nil, err
	}
	gone := apitokens.ForgetPerson(data, account)
	if len(gone) == 0 {
		return nil, nil
	}
	if err := apitokens.Save(data, path); err != nil {
		return nil, err
	}
	ids := make([]string, len(gone))
	for i, t := range gone {
		ids[i] = t.ID
	}
	return ids, nil
}

// ownerOf is str(t.get("owner", "")).
func ownerOf(t map[string]any) string {
	v, ok := t["owner"]
	if !ok {
		return ""
	}
	return pystr.Str(v)
}
