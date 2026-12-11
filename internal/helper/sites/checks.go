package sites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/serve"
)

// ----------------------------------------------------------- checks
// Run checks is a background job (a transient systemd unit, as the person, like Get my
// copy): `tinyguy serve check <copy>`, which runs each check as them, in a process group
// of its own, enforces its timeout, and keeps the results in their copy's state folder
// (serve.check). RuntimeMaxSec is only a backstop for a stuck runner.

// checksState is what u_checks answers (serve.checks_state): the fields the helper reads.
type checksState struct {
	Checks []struct {
		Name    string      `json:"name"`
		Needs   string      `json:"needs"`
		Timeout json.Number `json:"timeout"`
	} `json:"checks"`
	Running any `json:"running"`
	Error   any `json:"error"`
}

// opChecks is op_checks: the copy's checks and their last results (read-only: the panel
// reads it while they run).
func opChecks(h *helper.Helper, req helper.Request) (any, error) {
	r := helper.Request{}
	for k, v := range req {
		r[k] = v
	}
	r["action"] = "get"
	return opChecksRun(h, r)
}

// activeStates are the site's unit states that count as running.
func activeState(s string) bool { return s == "active" || s == "activating" || s == "reloading" }

func opChecksRun(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name, action, only := req.Str("name"), req.Str("action"), req.Str("check")
	if ok, err := hasCopy(h, u, name); err != nil {
		return nil, err
	} else if !ok {
		return nil, helper.Refusedf("no project called %s", name)
	}
	if action != "get" && action != "run" && action != "stop" {
		return nil, helper.Refused("action must be get, run or stop")
	}
	if only != "" && !serve.CheckNameRE.MatchString(only) {
		return nil, helper.Refusedf("no check called %s", only)
	}
	if h.DryRun {
		return helper.Ok("checks", []any{}, "running", false, "started", action == "run"), nil
	}
	if ok, err := present(h, u, name); err != nil {
		return nil, err
	} else if !ok {
		return nil, helper.Refusedf("you have no copy of %s yet", name)
	}
	unit := ChecksUnit(u.Unix, name)
	if action == "stop" {
		if _, err := Run([]string{"systemctl", "stop", unit}, nil, 60*time.Second); err != nil {
			return nil, err
		}
		audit.Log("checks", fmt.Sprintf("name=%s stop", name), u.Login)
		return helper.Ok(), nil
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return nil, err
	}
	raw, err := person.RunAs(u.Unix, "provision.u_checks", []any{home, name}, 60*time.Second)
	if err != nil {
		return nil, err
	}
	if action == "get" {
		out := helper.Ok()
		if err := mergeObject(out, raw); err != nil {
			return nil, err
		}
		return out, nil
	}
	var st checksState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	if pystr.Truthy(st.Error) {
		return nil, helper.Refused(".tinyguy.toml: " + pystr.Str(st.Error))
	}
	var names []string
	for _, x := range st.Checks {
		names = append(names, x.Name)
	}
	if len(names) == 0 {
		return nil, helper.Refused("this repository has no checks ([checks] in its .tinyguy.toml)")
	}
	if only != "" && !contains(names, only) {
		return nil, helper.Refusedf("no check called %s (its checks: %s)", only, strings.Join(names, ", "))
	}
	r, err := Run([]string{"systemctl", "is-active", "-q", unit}, nil, 10*time.Second)
	if err != nil {
		return nil, err
	}
	if r.Code == 0 || pystr.Truthy(st.Running) {
		return nil, helper.Refused("checks are already running for this copy")
	}
	needsSite := false
	var limitInt int64
	var limitFloat float64
	isFloat := false
	for _, x := range st.Checks {
		if only != "" && x.Name != only {
			continue
		}
		if x.Needs == "site" {
			needsSite = true
		}
		if n, err := x.Timeout.Int64(); err == nil && !strings.ContainsAny(string(x.Timeout), ".eE") {
			limitInt += n
			limitFloat += float64(n)
		} else if f, err := x.Timeout.Float64(); err == nil {
			isFloat = true
			limitFloat += f
		}
	}
	if needsSite {
		state, err := person.AsUser(u.Unix, []string{"systemctl", "--user", "is-active", "tinyguy-serve@" + name + ".service"},
			person.Opts{Timeout: 20 * time.Second})
		if err != nil {
			return nil, err
		}
		if !activeState(pystr.Strip(state.Stdout)) {
			sr := helper.Request{}
			for k, v := range req {
				sr[k] = v
			}
			sr["on"] = "on"
			if _, err := serveFn(h, sr); err != nil { // its ports and address; the job waits for health
				return nil, err
			}
		}
	}
	pw, err := pwd.ByName(u.Unix)
	if err != nil {
		return nil, fmt.Errorf("no account %s", u.Unix)
	}
	limit := fmt.Sprintf("%d", limitInt+serve.SiteWait+600)
	if isFloat {
		limit = pyjson.FloatRepr(limitFloat + serve.SiteWait + 600)
	}
	env := [][2]string{{"HOME", home}, {"USER", u.Unix}, {"LOGNAME", u.Unix}, {"LANG", "C.UTF-8"}, {"PATH", person.UserPath(home)},
		{"XDG_RUNTIME_DIR", fmt.Sprintf("/run/user/%d", pw.UID)},
		{"DBUS_SESSION_BUS_ADDRESS", fmt.Sprintf("unix:path=/run/user/%d/bus", pw.UID)},
		{"DOCKER_HOST", fmt.Sprintf("unix:///run/user/%d/docker.sock", pw.UID)},
		{"TINYGUY_REPO", config.RepoRoot}}
	cmd := []string{"systemd-run", "--quiet", "--collect", "--unit=" + unit, fmt.Sprintf("--uid=%d", pw.UID), fmt.Sprintf("--gid=%d", pw.GID),
		// in the person's slice, inside their memory limits ([limits])
		fmt.Sprintf("--slice=user-%d.slice", pw.UID), "--working-directory=" + home, "--property=RuntimeMaxSec=" + limit}
	for _, kv := range env {
		cmd = append(cmd, "--setenv="+kv[0]+"="+kv[1])
	}
	cmd = append(cmd, "/bin/bash", "-c", `exec "$TINYGUY_REPO/bin/tinyguy" serve check "$@" --quiet`, "check", name)
	if only != "" {
		cmd = append(cmd, only)
	}
	r, err = Run(cmd, nil, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return nil, helper.Refused("couldn't start the checks: " + lastLine(r.Stderr, 200))
	}
	which := only
	if which == "" {
		which = "all"
	}
	audit.Log("checks", fmt.Sprintf("name=%s run=%s account=%s", name, which, u.Unix), u.Login)
	return helper.Ok("started", true), nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// mergeObject adds a JSON object's members to o, in their order ({**st}).
func mergeObject(o *pyjson.Ordered, raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("not an object")
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return err
		}
		o.Set(kt.(string), v)
	}
	return nil
}

// opReset is op_reset: Reset data, the copy's `reset` (tinyguy serve reset), as the person.
// A copy that isn't running is started first, and the reset waits for its start.
func opReset(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name := req.Str("name")
	if ok, err := hasCopy(h, u, name); err != nil {
		return nil, err
	} else if !ok {
		return nil, helper.Refusedf("no project called %s", name)
	}
	if h.DryRun {
		return helper.Ok("output", ""), nil
	}
	if ok, err := present(h, u, name); err != nil {
		return nil, err
	} else if !ok {
		return nil, helper.Refusedf("you have no copy of %s yet", name)
	}
	st, err := person.AsUser(u.Unix, []string{"bash", "-c", `systemctl --user is-active "tinyguy-serve@$1.service"`, "st", name},
		person.Opts{Timeout: 30 * time.Second})
	if err != nil {
		return nil, err
	}
	wait := !activeState(pystr.Strip(st.Stdout))
	if wait {
		home, err := h.Home(u.Unix)
		if err != nil {
			return nil, err
		}
		sd := serve.StateDir(home, name)
		if _, err := person.RunAs(u.Unix, "provision.u_unlink", []any{filepath.Join(sd, serve.StartState)}, 30*time.Second); err != nil {
			return nil, err
		}
		helper.ChangeLock.Lock()
		_, err = serveFn(h, helper.Request{"login": u.Login, "name": name, "on": "on"})
		helper.ChangeLock.Unlock()
		if err != nil {
			return nil, err
		}
	}
	args := []string{Tinyguy(), "serve", "reset", name}
	if wait {
		args = append(args, "--wait")
	}
	r, err := person.AsUser(u.Unix, args, person.Opts{Timeout: 2 * time.Hour, ExtraEnv: map[string]string{"TINYGUY_REPO": config.RepoRoot}})
	if err != nil {
		return nil, err
	}
	out := pystr.Strip(r.Stdout + r.Stderr)
	audit.Log("reset", fmt.Sprintf("name=%s started=%s exit=%d", name, pystr.Str(wait), r.Code), u.Login)
	if r.Code != 0 {
		return nil, helper.Refusedf("reset failed (exit %d): %s", r.Code, lastLine(out, 300))
	}
	return helper.Ok("started", wait, "output", tailLines(out, 40)), nil
}
