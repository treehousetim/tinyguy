package helper

import (
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Kinds runs u_kinds as the person: "dir" / "file" / "other" / "" for each path.
func (h *Helper) Kinds(unix string, paths []string) ([]string, error) {
	return person.Kinds(unix, paths, 30*time.Second)
}

// AccountExists reports whether there is a Linux account called unix.
func AccountExists(unix string) bool { return pwd.Exists(unix) }

// CleanLabel is a display name: printable characters only (no control characters), trimmed,
// at most limit characters.
func CleanLabel(value any, limit int) string {
	var b strings.Builder
	for _, r := range pystr.Str(value) {
		if pystr.IsPrintable(r) && !(r >= 0xD800 && r <= 0xDFFF) {
			b.WriteRune(r)
		}
	}
	return pystr.Strip(pystr.Head(pystr.Strip(b.String()), limit))
}

// TOMLStr is a TOML basic string of a cleaned label (characters outside the BMP as
// themselves, which TOML wants; "" for an empty value).
func TOMLStr(value string) string {
	if value == "" {
		return `""`
	}
	return pyjson.Quote(CleanLabel(value, 500), false)
}

// HTTPGet is the client SiteHealth uses (tests replace it).
var HTTPGet = func(url, host string, timeout time.Duration) (int, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return 0, err
	}
	req.Host = host
	req.Header.Set("User-Agent", "tinyguy-health")
	c := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// SiteHealth is "ok" / "bad": does the copy's site answer? With a health path, it must
// answer 2xx/3xx; without one, any answer below 500 counts (the site is up, whatever its
// home page). timeout 0 is 1.5 s.
func SiteHealth(port int, path string, timeout time.Duration) string {
	if timeout == 0 {
		timeout = 1500 * time.Millisecond
	}
	p := path
	if p == "" {
		p = "/"
	}
	hostport := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	status, err := HTTPGet("http://"+hostport+p, hostport, timeout)
	if err != nil {
		return "bad"
	}
	if (path != "" && status < 400) || (path == "" && status < 500) {
		return "ok"
	}
	return "bad"
}

// PortListeners is the uids of the sockets listening on this TCP port (any local address),
// from the kernel's socket tables. A rootless Docker container's published port is a
// socket of its person's own rootlesskit, so it shows their uid. tables nil is
// /proc/net/tcp and /proc/net/tcp6.
func PortListeners(port int, tables []string) []int {
	if tables == nil {
		tables = []string{"/proc/net/tcp", "/proc/net/tcp6"}
	}
	var uids []int
	for _, t := range tables {
		b, err := os.ReadFile(t)
		if err != nil {
			continue
		}
		uids = append(uids, ListenersIn(string(b), port)...)
	}
	return uids
}

// ListenersIn reads /proc/net/tcp text: the uids listening (state 0A) on port.
func ListenersIn(table string, port int) []int {
	var out []int
	ls := strings.Split(table, "\n")
	for _, line := range ls[min(1, len(ls)):] {
		f := strings.Fields(line)
		if len(f) > 7 && f[3] == "0A" && strings.Contains(f[1], ":") {
			hex := f[1][strings.LastIndex(f[1], ":")+1:]
			p, err := strconv.ParseInt(hex, 16, 64)
			if err != nil {
				continue
			}
			if int(p) == port {
				uid, err := strconv.Atoi(f[7])
				if err != nil {
					continue
				}
				out = append(out, uid)
			}
		}
	}
	return out
}

// Ok is the usual successful answer's start: {"ok": true} with these key, value pairs, in
// order: Ok("note", "done").
func Ok(kv ...any) *pyjson.Ordered {
	return pyjson.NewOrdered(append([]any{"ok", true}, kv...)...)
}

// Fail is {"ok": false, "error": msg} (an answer, not a refusal: for operations whose
// Python returns it rather than raising).
func Fail(msg string) *pyjson.Ordered { return pyjson.NewOrdered("ok", false, "error", msg) }

// Note joins notes the way the Python's "; ".join does.
func Note(parts ...string) string {
	var keep []string
	for _, p := range parts {
		if p != "" {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, "; ")
}

func pyjsonDumps(v any) ([]byte, error) { return pyjson.Dumps(v, pyjson.Default) }
