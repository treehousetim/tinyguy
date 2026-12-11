package sshapi

// The account helper's SSH for people (internal/sshkeys) and personal API token
// (internal/apitokens) operations: provision.py's ssh_* and api_token_* ops.

import (
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/apitokens"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/projects"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/sshkeys"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	// The api_token_* operations run under the token file's own lock (apitokens.Locked), never
	// the change lock: every API call checks its token, and must not wait behind a change
	// that takes minutes.
	helper.Register("api_token_check", helper.Unlocked, opAPITokenCheck)
	helper.Register("api_tokens", helper.Unlocked, opAPITokens)
	helper.Register("api_token_create", helper.Unlocked, opAPITokenCreate)
	helper.Register("api_token_revoke", helper.Unlocked, opAPITokenRevoke)
	helper.Register("ssh_keys", helper.ReadOnly, opSSHKeys)
	helper.Register("ssh_get", helper.ReadOnly, opSSHGet)
	helper.Register("ssh_key_add", helper.Changes, opSSHKeyAdd)
	helper.Register("ssh_key_remove", helper.Changes, opSSHKeyRemove)
	helper.Register("ssh_settings", helper.Changes, opSSHSettings)
	helper.Register("ssh_remove", helper.Changes, opSSHRemove)
}

// catalogAdmin is _catalog_admin: the admin asking (on the user list, as an admin, with an
// account), not only "admin" in the request.
var catalogAdmin = projects.CatalogAdmin

// now is the time now, in whole seconds (tests: a fixed clock).
var now = func() int64 { return time.Now().Unix() }

// ----------------------------------------------------------- personal API tokens

// apiRefusal is a token refusal's answer: {"ok": false, "code", "error"}.
func apiRefusal(err error) (any, error) {
	var r *apitokens.Refusal
	if errors.As(err, &r) {
		return pyjson.NewOrdered("ok", false, "code", r.Code, "error", r.Message), nil
	}
	return nil, err
}

// opAPITokenCheck runs for every API call: whose token it is, and who the call runs as
// (Act-As). Each Act-As call is recorded in the audit log and in the person's "acted as
// you" list.
func opAPITokenCheck(h *helper.Helper, req helper.Request) (any, error) {
	what := ""
	if req.Has("what") {
		what = helper.CleanLabel(req["what"], 200)
	}
	actAs := ""
	if pystr.Truthy(req["act_as"]) {
		actAs = pystr.Head(pystr.Str(req["act_as"]), 200)
	}
	unlock, err := apitokens.Locked(h.APITokens)
	if err != nil {
		return nil, err
	}
	defer unlock()
	data, err := apitokens.Load(h.APITokens)
	if err != nil {
		return apiRefusal(err)
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	exists := helper.AccountExists
	if h.DryRun {
		exists = func(string) bool { return true }
	}
	out, rec, err := apitokens.Check(data, req["token"], apitokens.People(reg.Users), actAs, nil, exists)
	if err != nil {
		return apiRefusal(err)
	}
	changed := apitokens.Touch(rec, nil)
	if a := out.ActingAs; a != nil {
		apitokens.NoteActed(data, a.Account, out.Login, what, rec.Name, nil)
		changed = true
		text := fmt.Sprintf("api as=%s op=%s by=%s via token %s", a.Login, what, out.Login, rec.Name)
		slog.Info(text)
		audit.Line(text)
	}
	if changed {
		if err := apitokens.Save(data, h.APITokens); err != nil {
			return nil, err
		}
	}
	answer := helper.Ok("login", out.Login, "account", out.Account, "role", out.Role, "token", out.Token)
	if out.ActingAs != nil {
		answer.Set("acting_as", out.ActingAs)
	}
	return answer, nil
}

// opAPITokens is Settings → Personal → API tokens: their tokens (never a hash), and the
// last calls an admin made as them.
func opAPITokens(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	unlock, err := apitokens.Locked(h.APITokens)
	if err != nil {
		return nil, err
	}
	data, err := apitokens.Load(h.APITokens)
	unlock()
	if err != nil {
		return apiRefusal(err)
	}
	scopes := []string{}
	for _, s := range apitokens.Scopes {
		if s != "admin" || u.IsAdmin() {
			scopes = append(scopes, s)
		}
	}
	return helper.Ok("tokens", apitokens.Mine(data, u.Unix), "acted", apitokens.ActedOn(data, u.Unix),
		"scopes", scopes, "default_days", apitokens.DefaultDays, "max_days", apitokens.MaxDays), nil
}

// opAPITokenCreate makes a token for them: shown in this answer, once; only its hash is
// kept.
func opAPITokenCreate(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	unlock, err := apitokens.Locked(h.APITokens)
	if err != nil {
		return nil, err
	}
	token, rec, err := func() (string, *apitokens.Token, error) {
		defer unlock()
		data, err := apitokens.Load(h.APITokens)
		if err != nil {
			return "", nil, err
		}
		token, rec, err := apitokens.Create(data, u.Login, u.Unix, u.IsAdmin(), req["name"], req["scopes"], req["days"], nil)
		if err != nil {
			return "", nil, err
		}
		return token, rec, apitokens.Save(data, h.APITokens)
	}()
	if err != nil {
		return apiRefusal(err)
	}
	audit.Log("api-token", fmt.Sprintf("create account=%s id=%s name=%s scopes=%s expires=%d", u.Unix, rec.ID,
		helper.CleanLabel(rec.Name, 60), strings.Join(rec.Scopes, ","), rec.Expires), u.Login)
	return helper.Ok("token", token, "info", apitokens.Public(rec)), nil
}

func opAPITokenRevoke(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	unlock, err := apitokens.Locked(h.APITokens)
	if err != nil {
		return nil, err
	}
	rec, err := func() (*apitokens.Token, error) {
		defer unlock()
		data, err := apitokens.Load(h.APITokens)
		if err != nil {
			return nil, err
		}
		rec, err := apitokens.Revoke(data, u.Unix, req.Str("id"))
		if err != nil {
			return nil, err
		}
		return rec, apitokens.Save(data, h.APITokens)
	}()
	if err != nil {
		return apiRefusal(err)
	}
	audit.Log("api-token", fmt.Sprintf("revoke account=%s id=%s name=%s", u.Unix, rec.ID, helper.CleanLabel(rec.Name, 60)),
		u.Login)
	return helper.Ok(), nil
}

// ----------------------------------------------------------- SSH for people

func publicKeys(keys []sshkeys.Key) []sshkeys.PublicKey {
	out := []sshkeys.PublicKey{}
	for _, k := range keys {
		out = append(out, k.Public())
	}
	return out
}

func opSSHKeys(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	host, err := sshHost(h)
	if err != nil {
		return nil, err
	}
	keys, err := sshkeys.ReadKeys(u.Unix, h.SSHKeysDir)
	if err != nil {
		return nil, err
	}
	return helper.Ok("enabled", sshkeys.ReadSettings(h.SSHSettings).People,
		"login", pyjson.NewOrdered("account", u.Unix, "host", host), "keys", publicKeys(keys)), nil
}

func opSSHKeyAdd(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	var text any = ""
	if req.Has("key") {
		text = req["key"]
	}
	key, err := sshkeys.ParseAny(text, now())
	if err != nil {
		return nil, helper.Refused(err.Error())
	}
	mine, err := sshkeys.ReadKeys(u.Unix, h.SSHKeysDir)
	if err != nil {
		return nil, err
	}
	owner, err := sshkeys.OwnerOf(key, h.SSHKeysDir)
	if err != nil {
		return nil, err
	}
	if owner == u.Unix {
		return nil, helper.Refused("You added this key already. To log in from another device, make a key on that " +
			"device and paste its .pub file.")
	}
	if owner != "" {
		return nil, helper.Refused("This key is on another person's account here. Each person logs in with a key of their " +
			"own: make a new key (Make a key, below) and paste its .pub file.")
	}
	if len(mine) >= sshkeys.MaxKeys {
		return nil, helper.Refusedf("You have %d keys, the most one person can have. Remove one you don't "+
			"use, then add this one.", sshkeys.MaxKeys)
	}
	if err := sshkeys.WriteKeys(u.Unix, append(mine, key), h.SSHKeysDir); err != nil {
		return nil, err
	}
	audit.Log("ssh-key", fmt.Sprintf("add account=%s %s type=%s", u.Unix, key.Fingerprint(), key.Type), u.Login)
	out := helper.Ok("key", key.Public())
	if problem := SSHSync(h, u.Login); problem != "" {
		out.Set("warning", "The key is saved, but sshd's settings couldn't be changed to let you in: "+problem)
	}
	return out, nil
}

// sshRemove takes one key out of a person's key file.
func sshRemove(h *helper.Helper, unix, kid, actor string) (any, error) {
	keys, err := sshkeys.ReadKeys(unix, h.SSHKeysDir)
	if err != nil {
		return nil, err
	}
	var gone *sshkeys.Key
	rest := []sshkeys.Key{}
	for i, k := range keys {
		if k.ID() == kid {
			if gone == nil {
				gone = &keys[i]
			}
		} else {
			rest = append(rest, k)
		}
	}
	if gone == nil {
		return nil, helper.Refused("That key isn't there: it was removed already.")
	}
	if err := sshkeys.WriteKeys(unix, rest, h.SSHKeysDir); err != nil {
		return nil, err
	}
	audit.Log("ssh-key", fmt.Sprintf("remove account=%s %s", unix, gone.Fingerprint()), actor)
	out := helper.Ok()
	if problem := SSHSync(h, actor); problem != "" {
		out.Set("warning", "The key is removed, but sshd's settings couldn't be changed: "+problem)
	}
	return out, nil
}

func opSSHKeyRemove(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	return sshRemove(h, u.Unix, req.Str("id"), u.Login)
}

// personKeys is one person on Settings → Machine → SSH for people.
type personKeys struct {
	Login   string              `json:"login"`
	Account string              `json:"account"`
	Status  string              `json:"status"`
	Allowed bool                `json:"allowed"`
	Keys    []sshkeys.PublicKey `json:"keys"`
}

// opSSHGet is Settings → Machine → SSH for people: the switch, everyone's keys (each active
// person, and anyone else with a key file), and who sshd lets in now.
func opSSHGet(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := catalogAdmin(h, req); err != nil { // an admin on the user list, not only in the request
		return nil, err
	}
	s := sshkeys.ReadSettings(h.SSHSettings)
	have, err := sshkeys.AccountsWithKeys(h.SSHKeysDir)
	if err != nil {
		return nil, err
	}
	allowed, err := sshkeys.Current(h.SSHConf)
	if err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	everyone := append([]*users.User{}, reg.Users...)
	sort.SliceStable(everyone, func(i, j int) bool { return everyone[i].Login < everyone[j].Login })
	people := []personKeys{}
	for _, u := range everyone {
		if u.Status != "active" && !contains(have, u.Unix) {
			continue
		}
		keys, err := sshkeys.ReadKeys(u.Unix, h.SSHKeysDir)
		if err != nil {
			return nil, err
		}
		people = append(people, personKeys{u.Login, u.Unix, u.Status, contains(allowed, u.Unix), publicKeys(keys)})
	}
	host, err := sshHost(h)
	if err != nil {
		return nil, err
	}
	out := helper.Ok("enabled", s.People, "changed_by", s.ChangedBy, "changed_at", s.ChangedAt, "host", host,
		"allowed", allowed, "people", people)
	should, err := SSHShould(h)
	if err != nil {
		return nil, err
	}
	if strings.Join(allowed, " ") != strings.Join(should, " ") {
		lets, ought := strings.Join(allowed, ", "), strings.Join(should, ", ")
		if lets == "" {
			lets = "none of the people"
		}
		if ought == "" {
			ought = "none of them"
		}
		out.Set("problem", "sshd lets in "+lets+"; it should let in "+ought+
			". Saving the switch writes sshd's settings again.")
	}
	return out, nil
}

func pyBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

func opSSHSettings(h *helper.Helper, req helper.Request) (any, error) {
	u, err := catalogAdmin(h, req)
	if err != nil {
		return nil, err
	}
	actor := u.Login
	on, ok := req["enabled"].(bool)
	if !ok {
		return nil, helper.Refused("enabled must be true or false")
	}
	before := sshkeys.ReadSettings(h.SSHSettings)
	if err := sshkeys.WriteSettings(sshkeys.Settings{People: on, ChangedBy: actor, ChangedAt: now()}, h.SSHSettings); err != nil {
		return nil, err
	}
	problem := SSHSync(h, actor)
	if problem != "" && on { // nobody was let in: the switch goes back
		if err := sshkeys.WriteSettings(before, h.SSHSettings); err != nil {
			return nil, err
		}
		audit.Log("ssh-settings", "people=True refused: "+problem, actor)
		state := "off"
		if before.People {
			state = "on"
		}
		return nil, helper.Refusedf("SSH for people stays %s: %s", state, problem)
	}
	audit.Log("ssh-settings", "people="+pyBool(on), actor)
	allowed, err := sshkeys.Current(h.SSHConf)
	if err != nil {
		return nil, err
	}
	out := helper.Ok("enabled", on, "allowed", allowed)
	if problem != "" {
		out.Set("warning", problem)
	}
	return out, nil
}

func opSSHRemove(h *helper.Helper, req helper.Request) (any, error) {
	u, err := catalogAdmin(h, req)
	if err != nil {
		return nil, err
	}
	unix := req.Str("account")
	if !users.UnixRE.MatchString(unix) {
		return nil, helper.Refused("there is no such account")
	}
	return sshRemove(h, unix, req.Str("id"), u.Login)
}
