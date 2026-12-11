//go:build containertest

// Command tgtest is the container tests' way into Tiny Guy's code, in-process and as root,
// the way the Python release's tests used `PYTHONPATH=lib python3 - <<PY`: the account
// helper's operations as the dashboard asks for them, the plugins job's steps, and the
// files a test sets up. tests/container/ssh.sh and plugins.sh build it for the container's
// Linux (go build -tags containertest) and run it inside, next to the checkout the
// installer cloned and built (/home/tinyguy/tinyguy): what runs as a person runs that
// checkout's bin/tinyguy.
//
//	tgtest users <login>=<account>=<role>...     active people on the user list
//	tgtest helper <op> <who> [<json>]            one operation; who is a login, or admin:<login>
//	tgtest agents-and-project                    agy and grok on; a project "web" (acme/web)
//	tgtest plugins-request <source>              plugins.sh step 1: the source, the request,
//	                                             the daily check, the install from the request
//	tgtest handler-probe                         plugins.sh: a handler in a scope of pat's slice
//	tgtest plugin-call                           plugins.sh: messaging's handler, as pat
//	tgtest plugins-off                           plugins.sh: messaging turned off
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pluginapply"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/users"

	// Every package, as cmd/tinyguy has them: their operations and person-side functions.
	_ "github.com/treehousetim/tinyguy/internal/agentjob"
	_ "github.com/treehousetim/tinyguy/internal/agents"
	_ "github.com/treehousetim/tinyguy/internal/apitokens"
	_ "github.com/treehousetim/tinyguy/internal/cleanup"
	_ "github.com/treehousetim/tinyguy/internal/copygit"
	_ "github.com/treehousetim/tinyguy/internal/dns"
	_ "github.com/treehousetim/tinyguy/internal/dnsjob"
	_ "github.com/treehousetim/tinyguy/internal/dnsprovider"
	_ "github.com/treehousetim/tinyguy/internal/errorlog"
	_ "github.com/treehousetim/tinyguy/internal/foldertrust"
	_ "github.com/treehousetim/tinyguy/internal/helper/accounts"
	_ "github.com/treehousetim/tinyguy/internal/helper/agentops"
	_ "github.com/treehousetim/tinyguy/internal/helper/copies"
	_ "github.com/treehousetim/tinyguy/internal/helper/dnsmail"
	_ "github.com/treehousetim/tinyguy/internal/helper/github"
	_ "github.com/treehousetim/tinyguy/internal/helper/groups"
	_ "github.com/treehousetim/tinyguy/internal/helper/options"
	_ "github.com/treehousetim/tinyguy/internal/helper/pluginops"
	_ "github.com/treehousetim/tinyguy/internal/helper/projects"
	_ "github.com/treehousetim/tinyguy/internal/helper/rcclone"
	_ "github.com/treehousetim/tinyguy/internal/helper/secrets"
	_ "github.com/treehousetim/tinyguy/internal/helper/sites"
	_ "github.com/treehousetim/tinyguy/internal/helper/sshapi"
	_ "github.com/treehousetim/tinyguy/internal/helper/system"
	_ "github.com/treehousetim/tinyguy/internal/mail"
	_ "github.com/treehousetim/tinyguy/internal/printers"
	_ "github.com/treehousetim/tinyguy/internal/reboot"
	_ "github.com/treehousetim/tinyguy/internal/remotecontrol"
	_ "github.com/treehousetim/tinyguy/internal/render"
	_ "github.com/treehousetim/tinyguy/internal/serve"
	_ "github.com/treehousetim/tinyguy/internal/sshkeys"
	_ "github.com/treehousetim/tinyguy/internal/upgrade"
)

const admin = "container-test@example.com"

func main() {
	repo := os.Getenv("TINYGUY_REPO")
	if repo == "" {
		repo = "/home/tinyguy/tinyguy"
		os.Setenv("TINYGUY_REPO", repo)
	}
	// What runs as a person is the installed program, which every account may run.
	person.Exe = filepath.Join(repo, "bin", "tinyguy")
	if len(os.Args) < 2 {
		die("usage: tgtest users|helper|agents-and-project|plugins-request|handler-probe|plugin-call|plugins-off ...")
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "users":
		addUsers(args)
	case "helper":
		if len(args) < 2 {
			die("usage: tgtest helper <op> <who> [<json>]")
		}
		body := "{}"
		if len(args) > 2 {
			body = args[2]
		}
		fmt.Println(dumps(handle(helper.New(), args[0], args[1], body)))
	case "agents-and-project":
		agentsAndProject()
	case "plugins-request":
		if len(args) != 1 {
			die("usage: tgtest plugins-request <source>")
		}
		pluginsRequest(args[0])
	case "handler-probe":
		handlerProbe()
	case "plugin-call":
		pluginCall()
	case "plugins-off":
		pluginsOff()
	default:
		die("no command " + os.Args[1])
	}
}

func die(msg string) {
	fmt.Fprintln(os.Stderr, "tgtest:", msg)
	os.Exit(1)
}

func check(ok bool, format string, a ...any) {
	if !ok {
		die("FAILED: " + fmt.Sprintf(format, a...))
	}
}

func must(err error) {
	if err != nil {
		die(err.Error())
	}
}

func dumps(v any) string {
	b, err := pyjson.Dumps(v, pyjson.Default)
	must(err)
	return string(b)
}

// handle runs one operation the way the dashboard asks for it: who is the person's login,
// or admin:<login> for an admin's change; the answer is the socket's.
func handle(h *helper.Helper, op, who, body string) map[string]any {
	req, err := helper.DecodeRequest([]byte(body))
	must(err)
	req["op"] = op
	if a, ok := strings.CutPrefix(who, "admin:"); ok {
		req["actor"], req["role"] = a, "admin"
	} else {
		req["login"] = who
	}
	answer := helper.Answer(h.Handle(req))
	b, err := pyjson.Dumps(answer, pyjson.Default)
	must(err)
	out, err := helper.DecodeRequest(b)
	must(err)
	return out
}

func addUsers(specs []string) {
	reg, err := users.Load("")
	must(err)
	for _, s := range specs {
		f := strings.Split(s, "=")
		if len(f) != 3 {
			die("a person is <login>=<account>=<role>: " + s)
		}
		if reg.ByLogin(f[0]) == nil {
			reg.Users = append(reg.Users, &users.User{Login: f[0], Unix: f[1], Role: f[2], Status: "active"})
		}
	}
	must(reg.Save())
}

func agentsAndProject() {
	p := "/etc/tinyguy/config.toml"
	b, err := os.ReadFile(p)
	must(err)
	text, err := config.ReplaceTable(string(b), "agents", "agy = true\ngrok = true\n")
	must(err)
	must(os.WriteFile(p, []byte(text+"\n[[project]]\nname = \"web\"\nrepo = \"acme/web\"\n"), 0o644))
	_, err = config.Load()
	must(err)
	addUsers([]string{"pat@example.com=pat=member"})
}

func inline() *helper.Helper {
	h := helper.New()
	h.JobsInline = true
	return h
}

func asAdmin(h *helper.Helper, op string, body map[string]any) map[string]any {
	return handle(h, op, "admin:"+admin, dumps(body))
}

func pluginsRequest(src string) {
	h := inline()
	r := asAdmin(h, "plugins_sources", map[string]any{"sources": []string{src}})
	check(r["ok"] == true, "%v", r)
	w := pluginjob.DefaultWhere()
	must(pluginjob.Request(w, "messaging", src, true, "container test"))
	var said []string
	_, err := pluginjob.Daily(h, w, func(line string) { said = append(said, line) })
	must(err)
	fmt.Println(strings.Join(said, "\n"))
	check(slices.ContainsFunc(said, func(l string) bool { return strings.Contains(l, "install it in Settings") }), "%v", said)
	list := asAdmin(h, "plugins_list", map[string]any{})
	reqs, _ := list["requests"].([]any)
	check(len(reqs) == 1, "requests: %v", list["requests"])
	req, _ := reqs[0].(map[string]any)
	fmt.Println("request:", dumps(req))
	commit, _ := req["commit"].(string)
	check(req["version"] == "1.0.0" && len(commit) == 40 && req["on"] == true, "%v", req)
	inst, _ := list["installed"].(map[string]any)
	check(len(inst) == 0, "installed: %v", list["installed"])
	r = asAdmin(h, "plugins_install", map[string]any{"id": "messaging", "source": src, "version": "1.0.0", "commit": commit})
	job := pluginjob.ReadJob("")
	output, _ := job["output"].(string)
	fmt.Println(dumps(r), "\n"+output)
	check(r["ok"] == true && !truthy(job["error"]), "%v", job["error"])
	check(!strings.Contains(output, "pat@example.com"), "the job's output names a login")
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	}
	return true
}

// handlerProbe: a handler (a program printing its own identity) run as pat, in a scope of
// pat's user slice, with pat's groups and only the environment Tiny Guy sets.
func handlerProbe() {
	os.Setenv("SECRET_TOKEN", "x")
	d, err := os.MkdirTemp("/opt/tinyguy", "probe")
	must(err)
	defer os.RemoveAll(d)
	must(os.Chmod(d, 0o755))
	must(os.WriteFile(filepath.Join(d, "handle"), []byte(`#!/usr/bin/python3
import json, os, sys
sys.stdin.read()
print(json.dumps({"groups": sorted(os.getgroups()), "uid": os.getuid(), "cgroup": open("/proc/self/cgroup").read().strip(),
                  "env": sorted(os.environ)}))
`), 0o755))
	must(os.Chmod(filepath.Join(d, "handle"), 0o755))
	check(pluginapply.UseScope(), "no systemd scope for handlers")
	a, err := pluginapply.CallHandler("pat", "probe", d, map[string]any{"request": map[string]any{}}, pluginapply.CallOpts{})
	must(err)
	fmt.Println(dumps(a))
	pw, err := pwd.ByName("pat")
	must(err)
	check(num(a["uid"]) == pw.UID, "uid %v", a["uid"])
	want := pwd.GroupList("pat", pw.GID)
	sort.Ints(want)
	want = slices.Compact(want)
	var got []int
	for _, g := range a["groups"].([]any) {
		got = append(got, num(g))
	}
	check(slices.Equal(got, want), "groups %v, want %v", got, want)
	cg, _ := a["cgroup"].(string)
	check(strings.Contains(cg, "user-"+strconv.Itoa(pw.UID)+".slice") && strings.Contains(cg, "tinyguy-plugin-probe-"), "%s", cg)
	var env []string
	for _, e := range a["env"].([]any) {
		env = append(env, e.(string))
	}
	check(!slices.Contains(env, "SECRET_TOKEN") && slices.Contains(env, "TINYGUY_PLUGIN"), "%v", env)
}

func num(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case interface{ Int64() (int64, error) }:
		n, _ := x.Int64()
		return int(n)
	}
	return -1
}

func pluginCall() {
	r := handle(helper.New(), "plugin_call", "pat@example.com",
		`{"id": "messaging", "name": "web", "request": {"action": "thread"}}`)
	answer, _ := r["answer"].(map[string]any)
	msgs, _ := answer["messages"].([]any)
	var kinds [][3]any
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		kinds = append(kinds, [3]any{mm["kind"], mm["from"], mm["to"]})
	}
	fmt.Println(kinds)
	check(slices.Contains(kinds, [3]any{"ask", "claude", "agy"}) && slices.Contains(kinds, [3]any{"reply", "agy", "claude"}), "%v", r)
	check(num(answer["pending"]) == 0, "pending %v", answer["pending"])
}

func pluginsOff() {
	r := asAdmin(inline(), "plugins_on", map[string]any{"id": "messaging", "on": false})
	job := pluginjob.ReadJob("")
	check(r["ok"] == true && !truthy(job["error"]), "%v", job)
}
