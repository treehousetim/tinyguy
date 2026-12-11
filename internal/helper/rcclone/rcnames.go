package rcclone

// Remote Control session names (internal/remotecontrol): <machine prefix> · <repository
// prefix> · <copy name> for a copy outside a group, <machine prefix> · <group prefix> for a
// group. The person sets the last two on their list (rc_names); an admin sets the machine
// prefix (rc_prefix).

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("rc_names", helper.Changes, opRCNames)
	// It reads the person's tmux windows, as them.
	helper.Register("rc_names_get", helper.ReadOnly, opRCNamesGet)
	helper.Register("rc_prefix", helper.Changes, opRCPrefix)
}

// rcParts are the parts of a session's name a request may set, for the refusals.
var rcParts = map[string]string{"repo_prefix": "the repository prefix", "copy_name": "this copy's name",
	"group_prefix": "the group prefix", "prefix": "the machine prefix"}

// rcPart is req[key], a part of a session's name: nil or "" is the default (""); else one
// line of up to config.RCPartMax characters, whitespace runs made one space, the ends
// trimmed. (The Python also refuses lone surrogates; a Go request never holds one: JSON
// decoding makes them U+FFFD.)
func rcPart(req helper.Request, key string) (string, error) {
	v := req[key]
	if v == nil {
		return "", nil
	}
	if !config.RCPartOK(v) {
		return "", helper.Refusedf("%s must be one line of up to %d characters", rcParts[key], config.RCPartMax)
	}
	return strings.Join(strings.Fields(v.(string)), " "), nil
}

// RCSync is _rc_sync: remotecontrol.USync as the person, for every session on their list:
// {name: {want, branch?, now?, pending?, on}}; rename: running sessions whose name differs
// are renamed when it is safe. Empty in a dry run.
func RCSync(h *helper.Helper, u *users.User, l lists.PersonalList, c *config.Config, rename bool) (map[string]*remotecontrol.SyncEntry, error) {
	sp := remotecontrol.Spec(l, remotecontrol.MachinePrefix(c))
	if h.DryRun || len(sp) == 0 {
		return map[string]*remotecontrol.SyncEntry{}, nil
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return nil, err
	}
	out, err := person.Call[map[string]*remotecontrol.SyncEntry](u.Unix, "remotecontrol.u_sync", 60*time.Second, home, sp, rename)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]*remotecontrol.SyncEntry{}
	}
	return out, nil
}

// RCNamesInto is _rc_names_into, for copies: each copy's or group's entry of out with Remote
// Control on gets "rc_name", the name its session has (the running one's, else the one it
// starts with), and "rc_name_next" while the running session still has another one. Running
// sessions are renamed here when it is safe (remotecontrol.USync, as the person). A failure
// leaves the entries without names.
func RCNamesInto(h *helper.Helper, u *users.User, l lists.PersonalList, c *config.Config, out *pyjson.Ordered) {
	sync, err := RCSync(h, u, l, c, true)
	if err != nil { // the copies are shown without the names
		slog.Warn(fmt.Sprintf("Remote Control names for %s: %s", u.Unix, err))
		return
	}
	for _, n := range out.Keys() {
		s := sync[n]
		v, _ := out.Get(n)
		cp, ok := v.(*pyjson.Ordered)
		if !ok || s == nil || !s.On || s.Want == "" {
			continue
		}
		now := ""
		if s.Now != nil {
			now = *s.Now
		}
		if now != "" {
			cp.Set("rc_name", now)
		} else {
			cp.Set("rc_name", s.Want)
		}
		if s.Pending || (now != "" && now != s.Want) {
			cp.Set("rc_name_next", s.Want)
		}
	}
}

// rcTarget is "copy" or "group": what name is on their list, for naming its session.
func rcTarget(l lists.PersonalList, name string) (string, error) {
	if l.Group(name) != nil {
		return "group", nil
	}
	if w := l.WorkspaceOf(name); w != nil {
		return "", helper.Refusedf("%s is in the group %s: its Remote Control session is the group's", name, w.Label)
	}
	if _, err := l.Copy(name); err != nil {
		return "", helper.Refusedf("you have no copy or group called %s", name)
	}
	return "copy", nil
}

// rcInfo is the parts of name's session name, their defaults and, from USync's entry s, the
// name it gets (and has).
func rcInfo(l lists.PersonalList, c *config.Config, name string, s *remotecontrol.SyncEntry) (*pyjson.Ordered, error) {
	kind, err := rcTarget(l, name)
	if err != nil {
		return nil, err
	}
	if s == nil {
		s = &remotecontrol.SyncEntry{}
	}
	info := helper.Ok("name", name, "kind", kind, "machine", remotecontrol.MachinePrefix(c))
	if kind == "copy" {
		p, _ := l.Copy(name)
		def := s.Branch
		if def == "" {
			def = name
		}
		info.Set("repo", p.Repo).Set("prefix", l.RepoNameFor(p.Repo)).Set("prefix_default", remotecontrol.RepoDefault(p.Repo)).
			Set("copy_name", p.RCName).Set("copy_default", def)
	} else {
		w := l.Group(name)
		info.Set("prefix", w.RCName).Set("prefix_default", w.Label)
	}
	info.Set("title", s.Want)
	if s.Now != nil && *s.Now != "" {
		info.Set("now", *s.Now)
	}
	if s.Pending {
		info.Set("pending", true)
	}
	info.Set("on", s.On)
	return info, nil
}

func opRCNamesGet(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name := ""
	if pystr.Truthy(req["name"]) {
		name = pystr.Str(req["name"])
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	if _, err := rcTarget(l, name); err != nil {
		return nil, err
	}
	sync, err := RCSync(h, u, l, c, false)
	if err != nil {
		return nil, err
	}
	return rcInfo(l, c, name, sync[name])
}

// opRCNames sets the parts of a session's name the person sets, on their list. A copy
// outside a group: repo_prefix (for every copy of its repository on their list) and
// copy_name; a group: group_prefix. A key left out stays as it is; nil or "" is the
// default. Then their running sessions are renamed, as them.
func opRCNames(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name := ""
	if pystr.Truthy(req["name"]) {
		name = pystr.Str(req["name"])
	}
	var keys []string
	vals := map[string]string{}
	for _, k := range []string{"repo_prefix", "copy_name", "group_prefix"} {
		if _, ok := req[k]; !ok {
			continue
		}
		v, err := rcPart(req, k)
		if err != nil {
			return nil, err
		}
		keys, vals[k] = append(keys, k), v
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	var saved lists.PersonalList
	err = h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		kind, err := rcTarget(l, name)
		if err != nil {
			return l, err
		}
		allowed := map[string]bool{"group_prefix": true}
		if kind == "copy" {
			allowed = map[string]bool{"repo_prefix": true, "copy_name": true}
		}
		var wrong []string
		for _, k := range []string{"copy_name", "group_prefix", "repo_prefix"} { // sorted
			if _, set := vals[k]; set && !allowed[k] {
				wrong = append(wrong, rcParts[k])
			}
		}
		if len(wrong) > 0 {
			return l, helper.Refusedf("a %s has no %s", kind, strings.Join(wrong, " or "))
		}
		if v, ok := vals["repo_prefix"]; ok {
			p, _ := l.Copy(name)
			if l, err = l.WithRepoName(p.Repo, v); err != nil {
				return l, helper.Refused(err.Error())
			}
		}
		for _, k := range []string{"copy_name", "group_prefix"} {
			if v, ok := vals[k]; ok {
				if l, err = l.WithRCName(name, v); err != nil {
					return l, helper.Refused(err.Error())
				}
			}
		}
		saved = l
		return l, nil
	})
	if err != nil {
		return nil, err
	}
	var said []string
	for _, k := range keys {
		said = append(said, k+"="+pystr.Repr(vals[k]))
	}
	audit.Log("rc", "names "+name+" "+strings.Join(said, " ")+" account="+u.Unix, u.Login)
	sync, err := RCSync(h, u, saved, c, true)
	var asUser *person.Error
	var noCopy lists.ErrNoCopy
	if err != nil && (errors.As(err, &asUser) || refused.Is(err) || errors.As(err, &noCopy)) {
		// saved; renamed on the copies list's next look
		slog.Warn(fmt.Sprintf("Remote Control names for %s: %s", u.Unix, err))
		sync, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	return rcInfo(saved, c, name, sync[name])
}

// opRCPrefix sets the machine prefix of every Remote Control session's name (Settings →
// Machine); then each active person's running sessions are renamed, as them. One person's
// failure doesn't stop the rest: "failed" counts them.
func opRCPrefix(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	prefix, err := rcPart(req, "prefix")
	if err != nil {
		return nil, err
	}
	var old string
	var changed bool
	if _, err := h.WithConfigLock(func() (any, error) {
		old, changed, err = saveRCPrefix(h, prefix)
		return nil, err
	}); err != nil {
		return nil, err
	}
	audit.Log("rc", fmt.Sprintf("prefix %s (was %s)", pystr.Repr(prefix), pystr.Repr(old)), actor)
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	renamed, pending, failed := 0, 0, 0
	if changed && !h.DryRun {
		people, err := activePeople(h)
		if err != nil {
			return nil, err
		}
		for _, x := range people {
			sync, err := func() (map[string]*remotecontrol.SyncEntry, error) {
				l, err := h.List(x.Unix)
				if err != nil {
					return nil, err
				}
				return RCSync(h, x, l, c, true)
			}()
			if err != nil { // one person's trouble doesn't stop the rest
				slog.Warn(fmt.Sprintf("Remote Control names for %s: %s", x.Unix, err))
				failed++
				continue
			}
			for _, s := range sync {
				switch {
				case s == nil || !s.On:
				case s.Pending:
					pending++
				case s.Now != nil && *s.Now != "" && *s.Now == s.Want:
					renamed++
				}
			}
		}
	}
	return helper.Ok("prefix", c.RemoteControl.Prefix, "default", remotecontrol.DefaultPrefix(c.DashboardFQDN()),
		"effective", remotecontrol.MachinePrefix(c), "renamed", renamed, "pending", pending, "failed", failed), nil
}

// saveRCPrefix is _save_rc_prefix: [remote_control] prefix in the machine's config, the
// previous file kept as config.toml.bak. A file without the table gets none for the
// default. (the old prefix, whether the file changed)
func saveRCPrefix(h *helper.Helper, prefix string) (string, bool, error) {
	path := h.ConfigPath()
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return "", false, helper.Refusedf("this machine has no %s; run install.sh once first", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	oldConf := string(b)
	var old config.RemoteControlConfig
	newConf := oldConf
	err = func() error {
		raw, err := config.LoadsTOML(oldConf)
		if err != nil {
			return err
		}
		if old, err = config.ParseRemoteControl(raw["remote_control"]); err != nil {
			return err
		}
		if _, has := raw["remote_control"]; has || prefix != "" {
			if newConf, err = config.ReplaceTable(oldConf, "remote_control",
				config.RemoteControlTOML(config.RemoteControlConfig{Prefix: prefix})); err != nil {
				return err
			}
		}
		raw, err = config.LoadsTOML(newConf)
		if err != nil {
			return err
		}
		back, err := config.ParseRemoteControl(raw["remote_control"])
		if err != nil {
			return err
		}
		if back.Prefix != prefix {
			return config.Errorf("the prefix didn't read back as written")
		}
		return nil
	}()
	if err != nil {
		return "", false, helper.Refusedf("%s: %s", path, err)
	}
	if h.DNSWrites && newConf != oldConf {
		if err := helper.WriteRootFile(path+".bak", oldConf, 0o600); err != nil {
			return "", false, err
		}
		if err := helper.WriteRootFile(path, newConf, 0o644); err != nil {
			return "", false, err
		}
	}
	return old.Prefix, newConf != oldConf, nil
}

// activePeople is _people: the active people with an account, in user-list order.
func activePeople(h *helper.Helper) ([]*users.User, error) {
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	var out []*users.User
	for _, x := range reg.Users {
		if x.Status == "active" && AccountExists(x.Unix) {
			out = append(out, x)
		}
	}
	return out, nil
}
