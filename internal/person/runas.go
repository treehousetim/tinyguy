package person

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/refused"
)

// Func is a person-side function: its positional arguments as JSON (what the Python
// function's parameters were), and a JSON-able result. Return a refused.Error to refuse
// (the caller gets it back as one); any other error comes back as an *Error.
type Func func(args []json.RawMessage) (any, error)

var (
	regMu sync.RWMutex
	funcs = map[string]Func{}
)

// Register adds a person-side function under name ("<python module>.<function>"). Call
// it from an init function, so the child process (the same binary) has it too.
func Register(name string, fn Func) {
	regMu.Lock()
	defer regMu.Unlock()
	if _, dup := funcs[name]; dup {
		panic("person: function registered twice: " + name)
	}
	funcs[name] = fn
}

// Registered is the names of every registered function, sorted.
func Registered() []string {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]string, 0, len(funcs))
	for n := range funcs {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func lookup(name string) (Func, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	fn, ok := funcs[name]
	return fn, ok
}

// Error is AsUserError: run_as couldn't complete (the child failed to start, timed out,
// or failed).
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// Typed lets an error name its kind in the child's answer (the Python sends
// type(e).__name__); errors without it are "Error".
type Typed interface{ TypeName() string }

// Args decodes positional arguments into pointers, in order: Args(raw, &paths, &mode).
// Missing trailing arguments leave their pointers as they are (a Python default).
func Args(raw []json.RawMessage, ptrs ...any) error {
	if len(raw) > len(ptrs) {
		return fmt.Errorf("takes %d arguments but %d were given", len(ptrs), len(raw))
	}
	for i, r := range raw {
		if err := json.Unmarshal(r, ptrs[i]); err != nil {
			return fmt.Errorf("argument %d: %w", i+1, err)
		}
	}
	return nil
}

// RunAs runs the registered function fn as the person unix (see runAs); it returns the
// function's result as JSON. Tests replace it (with Inline).
var RunAs = runAs

// Call is RunAs with the result decoded into T: Call[[]string](unix, "provision.u_kinds",
// 30*time.Second, paths).
func Call[T any](unix, fn string, timeout time.Duration, args ...any) (T, error) {
	var out T
	raw, err := RunAs(unix, fn, args, timeout)
	if err != nil {
		return out, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return out, &Error{fmt.Sprintf("%s as %s: its answer doesn't read: %v", fn, unix, err)}
		}
	}
	return out, nil
}

// Exe is the binary the child runs: this one (tests may point it elsewhere).
var Exe = func() string {
	exe, err := os.Executable()
	if err != nil {
		return "/proc/self/exe"
	}
	return exe
}()

type answer struct {
	OK    bool            `json:"ok"`
	Value json.RawMessage `json:"value,omitempty"`
	Type  string          `json:"type,omitempty"`
	Error string          `json:"error,omitempty"`
}

// runAs is run_as: fn(*args) as that person; returns its JSON-able result.
//
// The child process gets (from exec, before the program starts, in this order):
// setgroups(their groups), setgid(gid), setuid(uid); for root these set the real and saved
// IDs too, so no root ID remains. Then (the child's first step) umask 077, cwd /, and an
// environment of HOME/USER/LOGNAME/LANG and a system PATH. A refusal in the child comes
// back as a refused.Error; any other failure as an *Error.
func runAs(unixName, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
	if timeout == 0 {
		timeout = 120 * time.Second
	}
	pw, err := pwd.ByName(unixName)
	if err != nil {
		return nil, fmt.Errorf("no account %s: %w", unixName, err)
	}
	var attr *syscall.SysProcAttr
	if os.Geteuid() == 0 {
		groups := pwd.GroupList(unixName, pw.GID)
		gs := make([]uint32, len(groups))
		for i, g := range groups {
			gs[i] = uint32(g)
		}
		attr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(pw.UID), Gid: uint32(pw.GID), Groups: gs}}
	} else if os.Geteuid() != pw.UID {
		return nil, &Error{"only root can run as " + unixName}
	}
	if args == nil {
		args = []any{}
	}
	in, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, Exe, "__person", fn)
	cmd.Dir = "/"
	cmd.Env = []string{"HOME=" + pw.Dir, "USER=" + unixName, "LOGNAME=" + unixName, "LANG=C.UTF-8",
		"PATH=/usr/local/bin:/usr/bin:/bin"}
	cmd.SysProcAttr = attr
	cmd.Stdin = bytes.NewReader(in)
	cmd.WaitDelay = 5 * time.Second
	killGroup(cmd)
	stdout, stderr := &capped{max: MaxOutput}, &capped{max: MaxOutput}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	_ = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, &Error{fmt.Sprintf("%s as %s took longer than %gs", fn, unixName, timeout.Seconds())}
	}
	if stdout.cut {
		return nil, &Error{fmt.Sprintf("%s as %s failed: its answer is larger than %d MB", fn, unixName, mb(MaxOutput))}
	}
	var res answer
	if err := json.Unmarshal(stdout.buf.Bytes(), &res); err != nil {
		last := "no answer"
		if ls := strings.Split(strings.TrimSpace(stderr.String()), "\n"); len(ls) > 0 && ls[len(ls)-1] != "" {
			last = ls[len(ls)-1]
		}
		return nil, &Error{fmt.Sprintf("%s as %s failed: %s", fn, unixName, head(last, 300))}
	}
	return result(res, fn, unixName)
}

func result(res answer, fn, unixName string) (json.RawMessage, error) {
	if res.OK {
		return res.Value, nil
	}
	if res.Type == "Refused" {
		return nil, refused.New(res.Error)
	}
	return nil, &Error{head(fmt.Sprintf("%s as %s: %s: %s", fn, unixName, res.Type, res.Error), 400)}
}

func head(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func run(fn Func, raw []json.RawMessage) (res answer) {
	defer func() {
		if p := recover(); p != nil {
			res = answer{OK: false, Type: "panic", Error: fmt.Sprint(p)}
		}
	}()
	v, err := fn(raw)
	if err != nil {
		typ := "Error"
		if _, ok := refused.As(err); ok {
			typ = "Refused"
		} else if t, ok := err.(Typed); ok {
			typ = t.TypeName()
		}
		return answer{OK: false, Type: typ, Error: err.Error()}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return answer{OK: false, Type: "TypeError", Error: err.Error()}
	}
	return answer{OK: true, Value: b}
}

// Inline runs a registered function in this process, its arguments and result through
// JSON as between the helper and its child (tests: person.RunAs = person.Inline). Each
// call is recorded in InlineCalls.
func Inline(unixName, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
	inlineMu.Lock()
	InlineCalls = append(InlineCalls, [2]string{unixName, fn})
	inlineMu.Unlock()
	f, ok := lookup(fn)
	if !ok {
		return nil, &Error{fmt.Sprintf("%s as %s failed: no such function", fn, unixName)}
	}
	if args == nil {
		args = []any{}
	}
	in, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(in, &raw); err != nil {
		return nil, err
	}
	return result(run(f, raw), fn, unixName)
}

var inlineMu sync.Mutex

// InlineCalls are (account, function) for each Inline call (tests read and reset it).
var InlineCalls [][2]string

func init() {
	cli.Register(cli.Command{Name: "__person", Hidden: true, Run: childMain})
}

// childMain is the child: `tinyguy __person <name>`, already running as the person. It
// reads the arguments as JSON on stdin and writes {"ok": ..., "value"/"error"} on its
// original stdout; anything the function or its subprocesses print goes to stderr.
func childMain(args []string, stdout, stderr io.Writer) int {
	syscall.Umask(0o077)
	out, err := unix.Dup(1)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := unix.Dup2(2, 1); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var res answer
	if len(args) != 1 {
		res = answer{Type: "TypeError", Error: "usage: tinyguy __person <function>"}
	} else if fn, ok := lookup(args[0]); !ok {
		res = answer{Type: "AttributeError", Error: "no person-side function " + args[0]}
	} else {
		var raw []json.RawMessage
		if err := json.NewDecoder(os.Stdin).Decode(&raw); err != nil {
			res = answer{Type: "ValueError", Error: err.Error()}
		} else {
			res = run(fn, raw)
		}
	}
	b, _ := json.Marshal(res)
	f := os.NewFile(uintptr(out), "answer")
	f.Write(b)
	f.Close()
	return 0
}
