package serve

// Errors ([errors]). Read on demand, as the person: the last ErrorsReadBytes of each
// declared file, and of each declared service's `docker compose logs`; error entries picked
// out by format, and repeats grouped (internal/errorlog). Nothing reads them in the
// background. Each start keeps the time and each declared file's size (ErrorsStart), so the
// copy's count is of the errors since it last started.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/errorlog"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// ErrorsReadBytes is how much of each source is read (tests lower it).
var ErrorsReadBytes = 2 * 1024 * 1024

const (
	ErrorsTailLines = 20_000
	ErrorsStart     = "errors.start"
	ErrorsCount     = "errors.count" // the count since the start, kept ErrorsCountTTL seconds
	ErrorsCountTTL  = 30
)

// inside is the file, links resolved, when it is inside the copy ("" when it isn't).
func inside(copy, rel string) string {
	real := resolve(filepath.Join(copy, rel))
	base := resolve(copy)
	if real != base && !strings.HasPrefix(real, strings.TrimSuffix(base, "/")+"/") {
		return ""
	}
	return real
}

func inoSize(p string) (uint64, int64, bool) {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return 0, 0, false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, st.Size(), true
	}
	return uint64(sys.Ino), st.Size(), true
}

// MarkErrorsStart keeps the start's time and each declared file's inode and size.
func MarkErrorsStart(copy string, r Recipe, sd string) error {
	files := newObj()
	for _, s := range r.Errors {
		if !s.IsFile() {
			continue
		}
		var ino uint64
		var size int64
		if f := inside(copy, s.File); f != "" {
			if i, sz, ok := inoSize(f); ok {
				ino, size = i, sz
			}
		}
		files.Set(s.File, []any{ino, size})
	}
	return os.WriteFile(filepath.Join(sd, ErrorsStart), []byte(pyjson.String(newObj("started", unixNow(), "files", files))+"\n"), 0o666)
}

func numberOf(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}

// errorsMark is the copy's last start's mark, or nil.
func errorsMark(sd string) *obj {
	v, err := LoadsJSON(read(filepath.Join(sd, ErrorsStart)))
	mark, _ := v.(*obj)
	if err != nil || mark == nil {
		return nil
	}
	st, _ := mark.Get("started")
	if _, ok := numberOf(st); !ok {
		return nil
	}
	return mark
}

// fileTail is the file from byte start, at most its last ErrorsReadBytes (from a whole
// line).
func fileTail(f string, start int64) (string, error) {
	fh, err := os.Open(f)
	if err != nil {
		return "", err
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return "", err
	}
	at := st.Size() - int64(ErrorsReadBytes)
	if at < start {
		at = start
	}
	if at < 0 {
		at = 0
	}
	if _, err := fh.Seek(at, io.SeekStart); err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(fh, int64(ErrorsReadBytes)))
	if err != nil {
		return "", err
	}
	text := decodeReplace(b)
	if at > start {
		_, after, _ := strings.Cut(text, "\n")
		return after, nil
	}
	return text, nil
}

// osError is an OSError with the Python's message.
type osError struct{ msg string }

func (e *osError) Error() string { return e.msg }

// serviceLogs is a service's output (`docker compose logs`, each line with Docker's time),
// at most its last ErrorsReadBytes.
func serviceLogs(copy string, r Recipe, env map[string]string, service string, since *float64) (string, error) {
	cmd := []string{"docker", "compose", "logs", "--no-color", "--timestamps", "--no-log-prefix", "--tail", strconv.Itoa(ErrorsTailLines)}
	if since != nil && *since != 0 {
		sec := int64(*since)
		cmd = append(cmd, "--since", time.Unix(sec, int64((*since-float64(sec))*1e9)).UTC().Format("2006-01-02T15:04:05Z"))
	}
	p, err := Run(Cmd{Args: append(cmd, service), Dir: filepath.Join(copy, r.Dir), Env: env, Capture: true, Timeout: 15 * time.Second})
	if err != nil {
		return "", err
	}
	if p.Code != 0 {
		lines := pystr.SplitLines(pystr.Strip(decodeReplace(p.Stderr)), false)
		msg := fmt.Sprintf("exit %d", p.Code)
		if len(lines) > 0 {
			msg = lines[len(lines)-1]
		}
		return "", &osError{pystr.Head(msg, 200)}
	}
	out := p.Stdout
	if len(out) > ErrorsReadBytes {
		_, after, _ := strings.Cut(decodeReplace(out[len(out)-ErrorsReadBytes:]), "\n")
		return after, nil
	}
	return decodeReplace(out), nil
}

// ErrorsResult is read_errors' answer (its keys in the Python's order).
type ErrorsResult struct {
	Copy      string            `json:"copy"`
	Declared  bool              `json:"declared"`
	ReadBytes int               `json:"read_bytes"`
	Since     *float64          `json:"since"`
	Sources   []string          `json:"sources"`
	Count     int               `json:"count"`
	Groups    []*errorlog.Group `json:"groups"`
	Notes     []string          `json:"notes"`
}

// ReadErrors is read_errors: the copy's errors, grouped, newest first, with the number of
// error entries (Count) and what couldn't be read (Notes). sinceStart: only those since the
// copy last started (none when it hasn't started since [errors] was read at a start).
func ReadErrors(home, copyName string, sinceStart bool) ErrorsResult {
	copy := copyPath(home, copyName)
	r := Detect(copy)
	sd := StateDir(home, copyName)
	out := ErrorsResult{Copy: copyName, Declared: len(r.Errors) > 0, ReadBytes: ErrorsReadBytes, Sources: []string{},
		Groups: []*errorlog.Group{}, Notes: []string{}}
	for _, s := range r.Errors {
		if s.IsFile() {
			out.Sources = append(out.Sources, s.File)
		} else {
			out.Sources = append(out.Sources, "service "+s.Service)
		}
	}
	if r.Error != "" {
		out.Notes = append(out.Notes, r.Source)
	}
	mark := errorsMark(sd)
	if len(r.Errors) == 0 || (sinceStart && mark == nil) {
		return out
	}
	if sinceStart {
		v, _ := mark.Get("started")
		f, _ := numberOf(v)
		out.Since = &f
	}
	var env map[string]string
	envTried := false
	var parsed []errorlog.Source
	for i, s := range r.Errors {
		label := out.Sources[i]
		err := func() error {
			if s.IsFile() {
				f := inside(copy, s.File)
				if f == "" || !isFile(f) {
					out.Notes = append(out.Notes, label+": no such file in the copy")
					return nil
				}
				var start int64
				if sinceStart {
					files := getObj(mark, "files")
					var ino, size float64
					if v, ok := files.Get(s.File); ok {
						if l, ok := v.([]any); ok && len(l) >= 2 {
							ino, _ = numberOf(l[0])
							size, _ = numberOf(l[1])
						}
					}
					i, sz, ok := inoSize(f)
					if !ok {
						return &osError{"[Errno 2] No such file or directory: " + pystr.Repr(f)}
					}
					// else replaced or emptied: all of it
					if float64(i) == ino && float64(sz) >= size {
						start = int64(size)
					}
				}
				text, err := fileTail(f, start)
				if err != nil {
					return err
				}
				parsed = append(parsed, errorlog.Source{Name: label, Format: s.Format, Entries: errorlog.Parse(text, s.Format, false)})
				return nil
			}
			if len(r.ComposeFiles) == 0 {
				out.Notes = append(out.Notes, label+": services are read with docker compose, and the copy has no compose file")
				return nil
			}
			if !envTried {
				envTried = true
				e, err := composeEnv(home, copyName, copy, r, true)
				if err != nil {
					var ex *exitError
					if !errors.As(err, &ex) {
						return err
					}
					out.Notes = append(out.Notes, label+": the site hasn't been started yet")
					e = nil
				}
				env = e
			}
			if len(env) == 0 {
				return nil
			}
			text, err := serviceLogs(copy, r, env, s.Service, out.Since)
			if err != nil {
				return err
			}
			parsed = append(parsed, errorlog.Source{Name: label, Format: s.Format, Entries: errorlog.Parse(text, s.Format, true)})
			return nil
		}()
		if err != nil {
			out.Notes = append(out.Notes, fmt.Sprintf("%s: couldn't be read (%s)", label, err))
		}
	}
	out.Groups = errorlog.GroupAll(parsed)
	for _, p := range parsed {
		out.Count += len(p.Entries)
	}
	return out
}

// ErrorCount is how many errors the copy has had since it last started (ReadErrors), kept
// for ErrorsCountTTL seconds.
func ErrorCount(home, copyName string) int {
	sd := StateDir(home, copyName)
	mark := errorsMark(sd)
	if mark == nil {
		return 0
	}
	started, _ := mark.Get("started")
	startedF, _ := numberOf(started)
	if v, err := LoadsJSON(read(filepath.Join(sd, ErrorsCount))); err == nil {
		if kept, ok := v.(*obj); ok {
			ks, _ := kept.Get("started")
			ka, _ := kept.Get("at")
			kc, _ := kept.Get("count")
			ksF, ok1 := numberOf(ks)
			kaF, ok2 := numberOf(ka)
			kcF, ok3 := numberOf(kc)
			if ok1 && ok2 && ok3 && ksF == startedF {
				if age := unixNow() - kaF; 0 <= age && age < ErrorsCountTTL {
					return int(kcF)
				}
			}
		}
	}
	n := ReadErrors(home, copyName, true).Count
	os.WriteFile(filepath.Join(sd, ErrorsCount), []byte(pyjson.String(newObj("started", started, "at", unixNow(), "count", n))+"\n"), 0o666)
	return n
}

// ErrorsPrompt is what the copy's Claude is told about its errors (bin/claude-shell:
// --append-system-prompt).
func ErrorsPrompt(copyName string, r Recipe) string {
	if len(r.Errors) == 0 {
		return ""
	}
	var where []string
	for _, s := range r.Errors {
		if s.IsFile() {
			where = append(where, s.File+" ("+s.Format+")")
		} else {
			where = append(where, "the "+s.Service+" service's output ("+s.Format+")")
		}
	}
	return fmt.Sprintf("Tiny Guy: this copy's errors are written to %s, from the [errors] table of its .tinyguy.toml. "+
		"`dev errors %s` lists them, grouped by message, newest first, with when each was last seen, "+
		"how many times, and its stack trace; `dev errors %s --since-start` lists only those since the "+
		"site last started.", strings.Join(where, ", "), copyName, copyName)
}

func utcText(t float64) string {
	return time.Unix(int64(t), 0).UTC().Format("2006-01-02 15:04:05") + " UTC"
}

// ErrorsText is ReadErrors as text, for a terminal and the copy's Claude (`dev errors <copy>`).
func ErrorsText(res ErrorsResult) string {
	name := res.Copy
	if !res.Declared {
		return strings.Join(append([]string{name + ": its " + RecipeFile + " has no [errors] table, so Tiny Guy doesn't know where its errors " +
			"appear (docs/REPO-CONFIG.md, [errors])."}, res.Notes...), "\n") + "\n"
	}
	since := ""
	if res.Since != nil && *res.Since != 0 {
		since = " since it started at " + utcText(*res.Since)
	}
	mb := res.ReadBytes / (1024 * 1024)
	n, g := res.Count, len(res.Groups)
	plural := "s"
	if n == 1 {
		plural = ""
	}
	out := []string{fmt.Sprintf("%s: %d error%s%s (%d different), newest first; read from the last %d MB of %s",
		name, n, plural, since, g, mb, strings.Join(res.Sources, ", "))}
	for _, x := range res.Groups {
		seen := "no time in the log"
		if x.LastSeen != nil && *x.LastSeen != 0 {
			seen = utcText(*x.LastSeen)
		}
		out = append(out, "", fmt.Sprintf("%dx %s, last %s, %s", x.Count, x.Level, seen, x.Source), "  "+x.Message)
		for _, d := range x.Detail {
			out = append(out, "    "+d)
		}
	}
	for _, x := range res.Notes {
		out = append(out, "note: "+x)
	}
	return strings.Join(out, "\n") + "\n"
}
