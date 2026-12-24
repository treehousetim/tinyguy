package sites

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/helper"
	gh "github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/printers"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

// ----------------------------------------------------------- live help (admins)

// watched is _watched: the active person an admin's live-help request is about.
func watched(h *helper.Helper, req helper.Request) (*users.User, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	unix := req.Str("unix")
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	for _, x := range reg.Users {
		if x.Unix == unix && x.Status == "active" {
			return x, nil
		}
	}
	return nil, helper.Refused("no active person with that account")
}

// pyInt is int(s) of tmux's text: a bad number is the Python's ValueError.
func pyInt(s string) (int64, error) {
	if s == "" {
		return 0, nil // int(x or 0)
	}
	n, err := strconv.ParseInt(pystr.Strip(s), 10, 64)
	if err != nil {
		return 0, &helper.BadRequest{Msg: fmt.Sprintf("invalid literal for int() with base 10: %s", pystr.Repr(s))}
	}
	return n, nil
}

func opWatchSessions(h *helper.Helper, req helper.Request) (any, error) {
	u, err := watched(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("sessions", []any{}), nil
	}
	r, err := person.AsUser(u.Unix, []string{"tmux", "list-sessions", "-F", "#{session_name}\t#{session_attached}\t#{session_activity}"},
		person.Opts{Timeout: 10 * time.Second})
	if err != nil {
		return nil, err
	}
	type session struct {
		Name     string `json:"name"`
		Attached int64  `json:"attached"`
		Activity int64  `json:"activity"`
	}
	sessions := []session{}
	for _, line := range pystr.SplitLines(r.Stdout, false) {
		x := strings.Split(line, "\t")
		if len(x) == 3 {
			a, err := pyInt(x[1])
			if err != nil {
				return nil, err
			}
			act, err := pyInt(x[2])
			if err != nil {
				return nil, err
			}
			sessions = append(sessions, session{x[0], a, act})
		}
	}
	sort.SliceStable(sessions, func(i, j int) bool { return sessions[i].Activity > sessions[j].Activity })
	return helper.Ok("account", u.Unix, "login", u.Login, "sessions", sessions), nil
}

const watchNotice = `
s=$1 text=$2
if [ -n "$s" ]; then clients=$(tmux list-clients -t "=$s" -F '#{client_name} #{client_readonly}' 2>/dev/null)
else clients=$(tmux list-clients -F '#{client_name} #{client_readonly}' 2>/dev/null); fi
printf '%s\n' "$clients" | while read -r c ro; do
  [ -n "$c" ] && [ "$ro" != 1 ] && tmux display-message -c "$c" -d 4000 "$text" 2>/dev/null
done
exit 0
`

// noticeText is re.sub(r"[^\w@.\- ()]", "", text)[:80]: word characters (Unicode, as
// Python's \w), @ . - space and parentheses.
func noticeText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' || strings.ContainsRune("@.- ()", r) {
			b.WriteRune(r)
		}
	}
	return pystr.Head(b.String(), 80)
}

func opWatchNotice(h *helper.Helper, req helper.Request) (any, error) {
	u, err := watched(h, req)
	if err != nil {
		return nil, err
	}
	session := req.Str("session")
	text := noticeText(req.Str("text"))
	if !h.DryRun {
		if _, err := person.AsUser(u.Unix, []string{"bash", "-c", watchNotice, "notice", session, text},
			person.Opts{Timeout: 10 * time.Second}); err != nil {
			return nil, err
		}
	}
	return helper.Ok(), nil
}

const watchKeys = `
s=$1 quiet=$2
now=$(date +%s)
last=$(tmux list-clients -t "=$s" -F '#{client_activity} #{client_readonly}' 2>/dev/null | awk '$2 != 1 {print $1}' | sort -n | tail -1)
if [ -n "$last" ] && [ $(( now - last )) -lt "$quiet" ]; then echo paused; exit 0; fi
# The keys arrive on stdin and go through a tmux buffer, so they never appear in a
# process's arguments (which every account can list with ps). -r keeps them as typed.
b="tg-keys-$$"
tmux load-buffer -b "$b" - && tmux paste-buffer -d -r -b "$b" -t "=$s:" && echo sent
`

var watchSessionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,80}$`)

// pyFloat is float(x) of a request's value, as Python reads it.
func pyFloat(v any) (float64, error) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case json.Number: // json reads 1e400 as inf (float() of it too): out of range is not an error
		f, err := strconv.ParseFloat(string(x), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return 0, err
		}
		return f, nil
	case float64:
		return x, nil
	case int:
		return float64(x), nil
	case int64:
		return float64(x), nil
	case string:
		s := strings.ToLower(pystr.Strip(x))
		switch strings.TrimLeft(s, "+-") {
		case "inf", "infinity", "nan":
		default:
			if strings.ContainsAny(s, "xp") || s == "" {
				return 0, &helper.BadRequest{Msg: "could not convert string to float: " + pystr.Repr(x)}
			}
		}
		f, err := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) { // float("1e400") is inf
			return 0, &helper.BadRequest{Msg: "could not convert string to float: " + pystr.Repr(x)}
		}
		return f, nil
	}
	return 0, typeError{fmt.Sprintf("float() argument must be a string or a real number, not %s", pyType(v))}
}

type typeError struct{ msg string }

func (e typeError) Error() string    { return e.msg }
func (e typeError) TypeName() string { return "TypeError" }

func pyType(v any) string {
	switch v.(type) {
	case nil:
		return "'NoneType'"
	case []any:
		return "'list'"
	case map[string]any:
		return "'dict'"
	}
	return fmt.Sprintf("'%T'", v)
}

// quietSeconds is max(1, min(10, int(float(quiet) + 0.999))).
func quietSeconds(req helper.Request) (int, error) {
	v, ok := req["quiet"]
	if !ok {
		v = json.Number("2")
	}
	f, err := pyFloat(v)
	if err != nil {
		return 0, err
	}
	f += 0.999
	if math.IsNaN(f) {
		return 0, &helper.BadRequest{Msg: "cannot convert float NaN to integer"}
	}
	if math.IsInf(f, 0) {
		return 0, overflowError{}
	}
	n := math.Trunc(f)
	return int(max(1, min(10, n))), nil
}

type overflowError struct{}

func (overflowError) Error() string    { return "cannot convert float infinity to integer" }
func (overflowError) TypeName() string { return "OverflowError" }

func opWatchKeys(h *helper.Helper, req helper.Request) (any, error) {
	u, err := watched(h, req)
	if err != nil {
		return nil, err
	}
	session := req.Str("session")
	data, isStr := req.String("data")
	if !watchSessionRE.MatchString(session) || !isStr || pystr.Len(data) < 1 || pystr.Len(data) > 2000 {
		return nil, helper.Refused("bad session or keys")
	}
	quiet, err := quietSeconds(req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("paused", false), nil
	}
	r, err := person.AsUser(u.Unix, []string{"bash", "-c", watchKeys, "keys", session, strconv.Itoa(quiet)},
		person.Opts{Stdin: &data, Timeout: 10 * time.Second})
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return nil, helper.Refused("couldn't type into that session: " + lastLine(r.Stderr, 200))
	}
	return helper.Ok("paused", pystr.Strip(r.Stdout) == "paused"), nil
}

// ----------------------------------------------------------- printers (docs/PRINTERS.md)

// The printers package's changes (tests replace them).
var (
	jobOwner          = printers.JobOwner
	printerCancel     = printers.Cancel
	printerAdd        = printers.Add
	printerRemove     = printers.Remove
	printerSetDefault = printers.SetDefault
	printerTestPage   = printers.TestPage
	printerAirPrint   = printers.SetAirPrint
)

// printErr turns a printers.PrintError into a refusal with its message.
func printErr(err error) error {
	var pe *printers.PrintError
	if errors.As(err, &pe) {
		return helper.Refused(pe.Error())
	}
	return err
}

func opPrinters(h *helper.Helper, req helper.Request) (any, error) {
	action := req.Str("action")
	if action == "cancel" {
		job := req.Str("job")
		me, err := h.Active(req)
		if err != nil {
			return nil, err
		}
		if !gh.GhIsAdmin(req, me) { // an admin: the request says so and the person is one
			owner, err := jobOwner(job)
			if err != nil {
				return nil, printErr(err)
			}
			if owner != me.Unix {
				return nil, helper.Refused("you can cancel only your own print jobs")
			}
		}
		if !h.DryRun {
			if err := printerCancel(job); err != nil {
				return nil, printErr(err)
			}
		}
		who := req["actor"]
		if !pystr.Truthy(who) {
			who = req["login"]
		}
		audit.Log("printers", "cancel "+job, pystr.Str(who))
		return helper.Ok(), nil
	}
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	name := req.Str("name")
	if h.DryRun {
		return helper.Ok(), nil
	}
	switch action {
	case "add":
		err = printerAdd(name, req.Str("uri"), req.Bool("default"), req.Str("info"), req.Str("location"))
	case "remove":
		err = printerRemove(name)
	case "default":
		err = printerSetDefault(name)
	case "airprint-on", "airprint-off": // anyone on the local network can print to it
		err = printerAirPrint(name, action == "airprint-on", req.Str("as"), actor)
	case "test":
		out, err := printerTestPage(name)
		if err != nil {
			return nil, printErr(err)
		}
		audit.Log("printers", "test "+name, actor)
		return helper.Ok("job", out), nil
	default:
		return nil, helper.Refused("unknown printer action")
	}
	if err != nil {
		return nil, printErr(err)
	}
	audit.Log("printers", action+" "+name, actor)
	return helper.Ok(), nil
}
