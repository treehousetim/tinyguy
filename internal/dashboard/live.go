package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/printers"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/scans"
)

// SessionRE is a tmux session's name, as the watch routes take it.
var SessionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,80}$`)

// LocalPosts are the POSTs answered here, not by the account helper: a scan, live help
// (View as, Watch) and the person's page reporting itself.
var LocalPosts = []string{"/api/scan", "/api/watch/page", "/api/impersonate/start", "/api/impersonate/stop",
	"/api/admin/watch/start", "/api/admin/watch/beat", "/api/admin/watch/draw", "/api/admin/watch/keys",
	"/api/admin/watch/stop", "/api/watch/activity"}

// readJSON is a JSON object body of at most limit bytes, numbers as written (json.Number),
// answering the request itself (415, 413, 400) when it isn't one.
func readJSON(c *Ctx, limit int64) (map[string]any, bool) {
	if !strings.HasPrefix(c.Header("Content-Type"), "application/json") {
		c.JSON(map[string]any{"ok": false, "error": "send JSON"}, 415)
		return nil, false
	}
	n := ContentLength(c.Header("Content-Length"))
	if !(n > 0 && n <= limit) {
		c.JSON(map[string]any{"ok": false, "error": "request too large or empty"}, 413)
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(c.R.Body, n))
	var body map[string]any
	if err == nil {
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.UseNumber()
		err = dec.Decode(&body)
		// json.loads refuses anything after the object ("Extra data"); a Decoder stops there.
		if err == nil {
			if _, extra := dec.Token(); extra != io.EOF {
				err = errors.New("extra data")
			}
		}
	}
	if err != nil || body == nil {
		c.JSON(map[string]any{"ok": false, "error": "bad JSON"}, 400)
		return nil, false
	}
	return body, true
}

// bstr is str(b.get(k, "")).
func bstr(b map[string]any, k string) string { return pystr.Str(bget(b, k, "")) }

func (r *Routes) localPosts() {
	for _, path := range LocalPosts {
		path := path
		limit := int64(32768)
		if path == "/api/watch/page" { // a page snapshot is bigger
			limit = 4 * 1024 * 1024
		}
		r.S.POST(path, func(c *Ctx) {
			body, ok := readJSON(c, limit)
			if ok {
				r.localPost(c, path, body)
			}
		})
	}
}

// helperQuiet tells the helper something and doesn't wait to hear how it went.
func (r *Routes) helperQuiet(payload map[string]any) {
	HelperRequest(payload, r.S.HelperSocket, 15*time.Second)
}

func (r *Routes) localPost(c *Ctx, path string, body map[string]any) {
	if path == "/api/scan" {
		r.scan(c, body)
		return
	}
	me, role, unix, hub := c.Login(), c.role(), c.person(), r.Hub
	cp := CanonicalPath(path)
	if (strings.HasPrefix(cp, "/api/admin/") || strings.HasPrefix(cp, "/api/impersonate/")) && role != "admin" &&
		path != "/api/impersonate/stop" {
		c.JSON(map[string]any{"ok": false, "error": "admins only"}, 403)
		return
	}
	if hub == nil {
		c.JSON(map[string]any{"ok": false, "error": "live help isn't running here"}, 503)
		return
	}
	switch path {
	case "/api/impersonate/start":
		if role != "admin" {
			c.JSON(map[string]any{"ok": false, "error": "admins only"}, 403)
			return
		}
		t := r.S.Target(bstr(body, "login"))
		if t == nil {
			c.JSON(map[string]any{"ok": false, "error": "no active person with that login"}, 400)
			return
		}
		if strings.EqualFold(t.Login, me) {
			c.JSON(map[string]any{"ok": false, "error": "that's you"}, 400)
			return
		}
		if t.Role == "admin" {
			c.JSON(map[string]any{"ok": false, "error": t.Login + " is an admin. Admins can't view the " +
				"dashboard as another admin."}, 403)
			return
		}
		hub.Impersonate(me, *t)
		Audit("impersonate start login=" + t.Login + " by=" + me)
		r.helperQuiet(map[string]any{"op": "watch_notice", "actor": me, "role": "admin", "unix": t.Unix, "session": "",
			"text": me + " is using your account (support)"})
		c.JSON(pyjson.NewOrdered("ok", true, "as", t.Login), 200)
	case "/api/impersonate/stop":
		if x := hub.StopImpersonating(me); x != nil {
			Audit("impersonate stop login=" + x.Login + " by=" + me)
		}
		c.JSON(map[string]any{"ok": true}, 200)
	case "/api/admin/watch/start":
		t := r.S.Target(bstr(body, "unix"))
		session := bstr(body, "session")
		if t == nil || !(SessionRE.MatchString(session) || session == PageSession) {
			c.JSON(map[string]any{"ok": false, "error": "no such person or session"}, 400)
			return
		}
		wid := hub.StartWatch(me, t.Unix, session)
		Audit("watch start account=" + t.Unix + " session=" + session + " by=" + me)
		if session != PageSession { // their page shows its own notice
			r.helperQuiet(map[string]any{"op": "watch_notice", "actor": me, "role": "admin", "unix": t.Unix,
				"session": session, "text": me + " is watching this terminal"})
		}
		c.JSON(pyjson.NewOrdered("ok", true, "id", wid), 200)
	case "/api/admin/watch/beat", "/api/admin/watch/draw", "/api/admin/watch/keys", "/api/admin/watch/stop":
		r.watchPost(c, path, body)
	case "/api/watch/page": // the person's page reports itself (kept only while watched)
		report := map[string]any{}
		for _, k := range []string{"path", "title", "vw", "vh", "scroll", "pointer", "html"} {
			if v, ok := body[k]; ok {
				report[k] = v
			}
		}
		watched := unix != "" && hub.PageReport(unix, report)
		c.JSON(pyjson.NewOrdered("ok", true, "watched", watched), 200)
	case "/api/watch/activity":
		if session := bstr(body, "session"); SessionRE.MatchString(session) && unix != "" {
			hub.Touch(unix, session)
		}
		c.JSON(map[string]any{"ok": true}, 200)
	}
}

// number is a JSON number's value (Python's isinstance(v, (int, float)), a bool counting
// as 0 or 1).
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func (r *Routes) watchPost(c *Ctx, path string, body map[string]any) {
	me, hub := c.Login(), r.Hub
	wid := bstr(body, "id")
	if strings.HasSuffix(path, "/stop") {
		if x, ok := hub.StopWatch(wid, me); ok {
			Audit("watch stop account=" + x.Unix + " session=" + x.Session + " by=" + me)
			r.helperQuiet(map[string]any{"op": "watch_notice", "actor": me, "role": "admin", "unix": x.Unix,
				"session": x.Session, "text": me + " stopped watching"})
		}
		c.JSON(map[string]any{"ok": true}, 200)
		return
	}
	var mode any
	if strings.HasSuffix(path, "/beat") {
		mode = body["mode"]
	}
	x, ok := hub.Beat(wid, me, mode)
	if !ok {
		c.JSON(map[string]any{"ok": false, "error": "that watch has ended"}, 410)
		return
	}
	switch {
	case strings.HasSuffix(path, "/beat"):
		c.JSON(pyjson.NewOrdered("ok", true, "mode", x.Mode), 200)
	case strings.HasSuffix(path, "/draw"):
		kind, _ := body["kind"].(string)
		pts, isList := body["pts"].([]any)
		good := (kind == "stroke" || kind == "dot") && isList && len(pts) > 0 && len(pts) <= 400
		out := make([][2]float64, 0, len(pts))
		for i := 0; good && i < len(pts); i++ {
			p, ok := pts[i].([]any)
			if !ok || len(p) != 2 {
				good = false
				break
			}
			a, ok1 := number(p[0])
			b, ok2 := number(p[1])
			if !ok1 || !ok2 || math.IsInf(a, 0) || math.IsInf(b, 0) {
				good = false
				break
			}
			out = append(out, [2]float64{round2(a), round2(b)})
		}
		if !good {
			c.JSON(map[string]any{"ok": false, "error": "bad drawing"}, 400)
			return
		}
		hub.Draw(x, pyjson.NewOrdered("kind", kind, "pts", out))
		c.JSON(map[string]any{"ok": true}, 200)
	default: // keys: help mode only, and only while the person is quiet
		data, isStr := body["data"].(string)
		if x.Mode != "help" || !isStr || pystr.Len(data) == 0 || pystr.Len(data) > 2000 {
			c.JSON(map[string]any{"ok": false, "error": "help mode is off"}, 400)
			return
		}
		if !hub.IsQuiet(x.Unix, x.Session) {
			c.JSON(pyjson.NewOrdered("ok", true, "paused", true), 200)
			return
		}
		c.Helper(map[string]any{"op": "watch_keys", "actor": me, "role": "admin", "unix": x.Unix,
			"session": x.Session, "data": data, "quiet": Quiet})
	}
}

// round2 is Python's round(x, 2).
func round2(x float64) float64 {
	f, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 2, 64), 64)
	return f
}

// ------------------------------------------------ scan

var scanMu sync.Mutex

// intArg is Python's int(v) of a JSON value, with its error text.
func intArg(v any) (int, error) {
	switch x := v.(type) {
	case json.Number:
		if n, err := strconv.Atoi(x.String()); err == nil {
			return n, nil
		}
		f, err := x.Float64()
		if err != nil {
			return 0, err
		}
		return int(f), nil
	case float64:
		return int(x), nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case string:
		n, err := strconv.Atoi(strings.ReplaceAll(pystr.Strip(x), "_", ""))
		if err != nil {
			return 0, fmt.Errorf("invalid literal for int() with base 10: %s", pystr.Repr(x))
		}
		return n, nil
	case nil:
		return 0, errors.New("int() argument must be a string, a bytes-like object or a real number, not 'NoneType'")
	}
	return 0, fmt.Errorf("int() argument must be a string, a bytes-like object or a real number, not '%s'", pyType(v))
}

func pyType(v any) string {
	switch v.(type) {
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	}
	return "object"
}

// ScanFunc scans (printers.Scan; tests replace it).
var ScanFunc = printers.Scan

// scan is a scan with a scanner on the network. The file comes back as a download and is
// kept for the person who scanned (scans.Save: their newest scans.Keep).
func (r *Routes) scan(c *Ctx, body map[string]any) {
	format := pystr.Str(bget(body, "format", "pdf"))
	if !scanMu.TryLock() {
		c.JSON(map[string]any{"ok": false, "error": "a scan is already running; try again in a moment"}, 409)
		return
	}
	data, err := func() ([]byte, error) {
		defer scanMu.Unlock()
		res, err := intArg(bget(body, "resolution", json.Number("300")))
		if err != nil {
			return nil, err
		}
		return ScanFunc(pystr.Str(bget(body, "device", "")), pystr.Str(bget(body, "mode", "Color")), res, format)
	}()
	if err != nil {
		msg := err.Error()
		if msg == "" {
			msg = "scan failed"
		}
		c.JSON(map[string]any{"ok": false, "error": msg}, 400)
		return
	}
	name := scans.Stamp(Now(), format)
	if err := ScanSave(c.Login(), name, data); err != nil {
		slog.Error("keeping a scan", "login", c.Login(), "error", err)
	}
	Audit(fmt.Sprintf("scan by=%s %d bytes", c.Login(), len(data)))
	c.Send(200, data, printers.Formats[format], map[string]string{"Content-Disposition": `attachment; filename="` + name + `"`})
}

// ------------------------------------------------ seed upload

// SeedMax is the largest seed file (provision.SEED_MAX; the helper's sites.SeedMax).
const SeedMax = 5 << 30

// HelperStream sends a request and then a body to the helper (helperclient.RequestStream;
// tests replace it).
var HelperStream = func(payload any, src io.Reader, size int64) (helperclient.Answer, error) {
	return helperclient.RequestStream(payload, src, size, "", 600*time.Second)
}

// counted reads the request body, counting what was read, and gives a browser that stops
// sending 600 seconds per read before the upload ends.
type counted struct {
	r    io.Reader
	rc   *http.ResponseController
	read int64
}

func (x *counted) Read(p []byte) (int, error) {
	if x.rc != nil {
		x.rc.SetReadDeadline(time.Now().Add(600 * time.Second))
	}
	n, err := x.r.Read(p)
	x.read += int64(n)
	return n, err
}

// seedUpload is POST /api/admin/seed/upload?repo=owner/name&name=file, the file as the body
// (application/octet-stream, with a Content-Length up to SeedMax). The body goes to the
// account helper as it arrives, 1 MB at a time (helperclient.RequestStream): nothing is
// kept here, in memory or on disk. Only the helper writes the file.
func (r *Routes) seedUpload(c *Ctx) {
	refuse := func(code int, msg string) {
		c.W.Header().Set("Connection", "close")
		c.JSON(map[string]any{"ok": false, "error": msg}, code)
	}
	if !c.admin() {
		refuse(403, "admins only")
		return
	}
	if c.Header("Content-Type") != "application/octet-stream" {
		refuse(415, "send the file as application/octet-stream")
		return
	}
	if len(c.R.TransferEncoding) > 0 || c.Header("Transfer-Encoding") != "" {
		refuse(411, "send a Content-Length")
		return
	}
	n := ContentLength(c.Header("Content-Length"))
	if !(n > 0 && n <= SeedMax) {
		refuse(413, fmt.Sprintf("a seed file is 1 byte to %d GB", SeedMax>>30))
		return
	}
	payload := pyjson.NewOrdered("op", "seed_put", "actor", c.Login(), "role", c.role(), "repo", q1(c, "repo"),
		"name", q1(c, "name"), "size", n)
	body := &counted{r: c.R.Body, rc: http.NewResponseController(c.W)}
	resp, err := HelperStream(payload, body, n)
	if errors.Is(err, helperclient.ErrNoHelper) {
		resp = helperclient.Answer{"ok": false, "error": "user management isn't running here (tinyguy-provision)"}
	} else if err != nil {
		resp = helperclient.Answer{"ok": false, "error": "the upload stopped: " + err.Error()}
	}
	if body.read < n { // refused before the end: the rest isn't read
		c.W.Header().Set("Connection", "close")
	}
	code := 200
	if !resp.OK(false) {
		code = 400
	}
	c.JSON(resp, code)
}
