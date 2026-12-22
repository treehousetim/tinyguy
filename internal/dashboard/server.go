package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// SecurityHeaders go on every answer (an answer's own headers may replace them).
var SecurityHeaders = [][2]string{
	{"Content-Security-Policy", "default-src 'self'; frame-src 'self'; connect-src 'self'; img-src 'self' data:; " +
		"style-src 'self'; script-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"},
	{"X-Content-Type-Options", "nosniff"},
	{"Referrer-Policy", "no-referrer"},
	{"Cache-Control", "no-store"},
}

// Impersonation is who an admin is viewing the dashboard as (View as).
type Impersonation struct {
	Login string `json:"login"`
	Unix  string `json:"unix"`
	Role  string `json:"role"`
}

// Hub is the live-help hub as the foundation's code uses it; the dashboard-server unit's
// Hub type implements it.
type Hub interface {
	// Saw notes that login asked the dashboard something (Reboot now's list of who is
	// working).
	Saw(login string)
	// Impersonating is who adminLogin is viewing as, or nil.
	Impersonating(adminLogin string) *Impersonation
}

// StateCache is /api/state's cache as the foundation's code uses it (the dashboard-server
// unit's State implements it): a person's list changed, so their next state is built anew.
type StateCache interface {
	Forget(login string)
}

// Handler answers one request.
type Handler func(c *Ctx)

type prefixRoute struct {
	prefix string
	fn     Handler
}

// Server is the dashboard: its access rules, its routes and its live parts.
type Server struct {
	Identity *Identity
	Access   *Access
	Hub      Hub        // nil: no live help (tests)
	State    StateCache // nil: nothing cached
	// Static is the folder the static pages are served from (dashboard/static).
	Static string
	// HelperSocket is the account helper's socket ("" = helperclient.Socket).
	HelperSocket string

	get, post         map[string]Handler
	getPrefix         []prefixRoute
	fallbackGet       Handler
	sitesMu           sync.Mutex
	siteNamesAt       time.Time
	siteDomain, siteD string
}

// NewServer is a dashboard with the foundation's routes (/auth) and static files.
func NewServer(id *Identity, acc *Access) *Server {
	s := &Server{Identity: id, Access: acc, Static: filepath.Join(config.RepoRoot, "dashboard", "static"),
		get: map[string]Handler{}, post: map[string]Handler{}}
	s.fallbackGet = func(c *Ctx) { c.ServeStatic(c.Path) }
	return s
}

// GET adds a route for exactly this path (GET and HEAD).
func (s *Server) GET(path string, fn Handler) { s.get[path] = fn }

// GETPrefix adds a route for every path under prefix, tried in the order added, after the
// exact routes.
func (s *Server) GETPrefix(prefix string, fn Handler) {
	s.getPrefix = append(s.getPrefix, prefixRoute{prefix, fn})
}

// POST adds a route for exactly this path.
func (s *Server) POST(path string, fn Handler) { s.post[path] = fn }

// FallbackGET replaces what answers a GET no route took (default: a static file).
func (s *Server) FallbackGET(fn Handler) { s.fallbackGet = fn }

// Ctx is one request and its answer.
type Ctx struct {
	S    *Server
	W    http.ResponseWriter
	R    *http.Request
	Path string // the request's path (urlsplit(self.path).path: not decoded, not lower-cased)
	sent bool
}

// Header is a request header.
func (c *Ctx) Header(name string) string { return c.R.Header.Get(name) }

// Login is who is asking, from Caddy, which copied it from /auth's answer and stripped any
// browser-sent copy; the socket is reachable from Caddy only.
func (c *Ctx) Login() string { return c.Header("X-Tailnet-User") }

// Actor is {"actor": login, "role": role} for an admin operation's request.
func (c *Ctx) Actor() map[string]any {
	return map[string]any{"actor": c.Login(), "role": c.Header("X-Tinyguy-Role")}
}

// ClientIP is the real client: Caddy's forward_auth and reverse_proxy set
// X-Forwarded-For to it. Only Caddy can reach this socket, so it is trusted.
func (c *Ctx) ClientIP() string {
	if xff := c.Header("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	host, _, err := net.SplitHostPort(c.R.RemoteAddr)
	if err != nil {
		return c.R.RemoteAddr
	}
	return host
}

// Send writes an answer: status, body, type, the security headers and extra (extra wins).
// HEAD gets the headers only (net/http drops the body).
func (c *Ctx) Send(code int, body []byte, ctype string, extra map[string]string) {
	if c.sent {
		return
	}
	c.sent = true
	h := c.W.Header()
	h.Set("Server", "tinyguy-dashboard")
	h.Set("Content-Type", ctype)
	h.Set("Content-Length", fmt.Sprint(len(body)))
	for _, kv := range SecurityHeaders {
		h.Set(kv[0], kv[1])
	}
	for k, v := range extra {
		h.Set(k, v)
	}
	c.W.WriteHeader(code)
	c.W.Write(body)
}

// JSON writes obj as json.dumps does, with status code.
func (c *Ctx) JSON(obj any, code int) {
	b, err := pyjson.Dumps(obj, pyjson.Default)
	if err != nil {
		slog.Error("answer doesn't encode", "error", err)
		b = []byte(`{"ok": false, "error": "the answer doesn't encode"}`)
		code = 500
	}
	c.Send(code, b, "application/json", nil)
}

// NotFound is the plain 404.
func (c *Ctx) NotFound() { c.Send(404, []byte("Not found\n"), "text/plain; charset=utf-8", nil) }

// Refuse is /auth's 403, which Caddy hands to the browser as it is: for a page (a browser
// asks for text/html), a small page a phone shows at a readable size; otherwise the plain
// text.
func (c *Ctx) Refuse(text string) {
	if !strings.Contains(c.Header("Accept"), "text/html") {
		c.Send(403, []byte(text), "text/plain; charset=utf-8", nil)
		return
	}
	var paras strings.Builder
	for _, p := range strings.Split(strings.TrimSpace(text), "\n\n") {
		paras.WriteString("<p>" + strings.ReplaceAll(htmlEscape(p), "\n", "<br>") + "</p>")
	}
	page := "<!doctype html><html lang=en><meta charset=utf-8>" +
		"<meta name=viewport content='width=device-width,initial-scale=1'>" +
		"<meta name=color-scheme content='light dark'><title>Not allowed · tinyguy</title>" +
		"<main>" + paras.String() + "</main></html>"
	c.Send(403, []byte(page), "text/html; charset=utf-8", nil)
}

// htmlEscape is Python's html.escape (quotes too).
func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;").Replace(s)
}

// HTMLEscape is html.escape, for the routes that build pages.
func HTMLEscape(s string) string { return htmlEscape(s) }

// ------------------------------------------------ the account helper

// HelperTimeouts are operations that may take longer than the helper's usual 15 minutes (a
// reset loading a large database dump; a cleanup run deleting several copies; a large home
// folder's original being deleted; file systems being made on a large USB drive).
var HelperTimeouts = map[string]time.Duration{"reset": 2*time.Hour + time.Minute, "cleanup_run": 2*time.Hour + time.Minute,
	"usb_original_delete": 2*time.Hour + time.Minute, "usb_disk_partition": 2*time.Hour + time.Minute,
	"usb_volume_format": time.Hour + time.Minute}

// ListOps change the person's own list (their next /api/state is built anew).
var ListOps = map[string]bool{"project_add": true, "project_new": true, "project_remove": true, "group_create": true, "group_update": true,
	"group_remove": true, "copy_remove": true, "copy_keep": true, "copy_rename": true, "copy_note": true, "rc_names": true}

// HelperRequest asks the account helper (a variable: tests replace it).
var HelperRequest = func(payload map[string]any, socket string, timeout time.Duration) (helperclient.Answer, error) {
	return helperclient.Request(payload, socket, timeout)
}

// Audit writes a live-help record (an admin acting as someone).
func Audit(text string) {
	slog.Info("live-help " + text)
	audit.Line(text)
}

// Helper sends payload to the account helper and answers with its answer: 200 when ok,
// 400 when not, 503 without a helper, 502 when it didn't answer. An admin acting as this
// person is put on the record first.
func (c *Ctx) Helper(payload map[string]any) {
	op, _ := payload["op"].(string)
	if actor := c.Header("X-Tinyguy-Actor"); actor != "" { // an admin acting as this person: on the record
		name, _ := payload["name"].(string)
		Audit(fmt.Sprintf("as=%s op=%s name=%s by=%s", c.Login(), op, name, actor))
	}
	resp, failed, code := c.askHelper(payload)
	if failed != nil {
		c.JSON(failed, code)
		return
	}
	if ListOps[op] && resp.OK(false) && c.S.State != nil {
		c.S.State.Forget(c.Login()) // the page's next /api/state shows the change
	}
	if op == "give" && resp.OK(false) && c.S.State != nil {
		if rs, ok := resp["results"].([]any); ok { // each person given something: their next /api/state
			for _, x := range rs {
				if m, ok := x.(map[string]any); ok {
					c.S.State.Forget(fmt.Sprint(m["login"]))
				}
			}
		}
	}
	c.JSON(resp, code)
}

// askHelper sends payload to the account helper. Its answer comes with 200 when ok, 400
// when not; without one, failed is the error answer to give instead (503 without a helper,
// 502 when it didn't answer).
func (c *Ctx) askHelper(payload map[string]any) (resp helperclient.Answer, failed any, code int) {
	op, _ := payload["op"].(string)
	timeout := 900 * time.Second
	if t, ok := HelperTimeouts[op]; ok {
		timeout = t
	}
	resp, err := HelperRequest(payload, c.S.HelperSocket, timeout)
	if errors.Is(err, helperclient.ErrNoHelper) {
		return nil, map[string]any{"ok": false, "error": "user management isn't running here (tinyguy-provision)"}, 503
	}
	if err != nil {
		return nil, pyjson.NewOrdered("ok", false, "error", "the account helper didn't answer: "+err.Error()), 502
	}
	if !resp.OK(true) {
		return resp, nil, 400
	}
	return resp, nil, 200
}

// JSONBody reads a JSON object body of at most limit bytes, answering the request itself
// (415, 413, 400) when it isn't one: send JSON only (a cross-site form can't send it).
func (c *Ctx) JSONBody(limit int64) (map[string]any, bool) {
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
		// Numbers stay as sent (json.Number): 7.0 reaches the helper as 7.0, as Python's
		// json.loads gives a float its isinstance(int) checks refuse, and a big integer
		// keeps every digit instead of becoming a float64.
		dec := json.NewDecoder(bytes.NewReader(b))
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

// HelperPost is a POSTS-table route (server.py's POSTS): the JSON body (at most 16 KB)
// made into the helper's request by make. own: the Python's OWN_POSTS text ("" for none):
// a change only the person makes, never an admin viewing the dashboard as them.
func (s *Server) HelperPost(path, own string, make func(c *Ctx, b map[string]any) map[string]any) {
	s.POST(path, func(c *Ctx) {
		if own != "" && c.Header("X-Tinyguy-Actor") != "" {
			c.JSON(map[string]any{"ok": false, "error": "Only the person themselves can " + own + "."}, 403)
			return
		}
		body, ok := c.JSONBody(16384)
		if !ok {
			return
		}
		c.Helper(make(c, body))
	})
}

// ------------------------------------------------ /api/v1 and /mcp

// The API's and MCP's entry points: internal/apiv1 and internal/mcp set them in their
// init functions (the dashboard doesn't import them).
var (
	// APIDispatch answers /api/v1/...: (status, the JSON object).
	APIDispatch func(method, rawPath string, h http.Header, body []byte) (int, any)
	// APIMaxBody is api_v1.MAX_BODY.
	APIMaxBody int64 = 64 * 1024
	// APIUpload answers PUT /api/v1/chat-import/<token>: the body is read from the
	// request, not held, so it may be large. (status, the JSON object).
	APIUpload func(token string, body io.Reader, length int64) (int, any)
	// MCPHandle answers /mcp: (status, extra headers, the JSON object or nil for none).
	MCPHandle func(method string, h http.Header, body []byte) (int, map[string]string, any)
	// MCPMaxBody is mcp.MAX_BODY.
	MCPMaxBody int64 = 1 << 20
)

// chatUploadPath is where apiv1's chat history uploads start.
const chatUploadPath = "/api/v1/chat-import/"

func (c *Ctx) sendAPI(status int, obj any) {
	extra := map[string]string{"Cache-Control": "no-store"}
	if status == 401 {
		extra["WWW-Authenticate"] = `Bearer realm="tinyguy"`
	}
	b, _ := pyjson.Dumps(obj, pyjson.Default)
	c.Send(status, b, "application/json", extra)
}

// apiEntry is true when this request was answered here: the API or MCP, or a request
// /auth let through as APIRole for anything else (refused).
func (c *Ctx) apiEntry() bool {
	raw := c.R.URL.RequestURI()
	if !IsAPIPath(raw) {
		if c.Header("X-Tinyguy-Role") == APIRole {
			c.JSON(map[string]any{"ok": false, "error": "Not allowed."}, 403)
			return true
		}
		return false
	}
	if c.R.Method == "PUT" && APIUpload != nil && strings.HasPrefix(c.R.URL.Path, chatUploadPath) {
		status, obj := APIUpload(strings.TrimPrefix(c.R.URL.Path, chatUploadPath), c.R.Body, c.R.ContentLength)
		c.sendAPI(status, obj)
		return true
	}
	mcp := strings.HasPrefix(CanonicalPath(raw), "/mcp")
	limit := APIMaxBody
	if mcp {
		limit = MCPMaxBody
	}
	n := ContentLength(c.Header("Content-Length"))
	if n < 0 || n > limit {
		code := 400
		if n > 0 {
			code = 413
		}
		c.W.Header().Set("Connection", "close")
		c.sendAPI(code, map[string]any{"error": map[string]any{"code": "bad_request",
			"message": "The request body is too large or its length isn't a number."}})
		return true
	}
	var body []byte
	if n > 0 {
		body, _ = io.ReadAll(io.LimitReader(c.R.Body, n))
	}
	if mcp {
		if MCPHandle == nil {
			c.NotFound()
			return true
		}
		status, extra, obj := MCPHandle(c.R.Method, c.R.Header, body)
		if obj == nil {
			c.Send(status, nil, "application/json", extra)
		} else {
			b, _ := pyjson.Dumps(obj, pyjson.Default)
			c.Send(status, b, "application/json", extra)
		}
		return true
	}
	if len(body) > 0 && !strings.HasPrefix(c.Header("Content-Type"), "application/json") {
		c.sendAPI(415, map[string]any{"error": map[string]any{"code": "bad_request", "message": "Send JSON (Content-Type: application/json)."}})
		return true
	}
	if APIDispatch == nil {
		c.NotFound()
		return true
	}
	status, obj := APIDispatch(c.R.Method, raw, c.R.Header, body)
	c.sendAPI(status, obj)
	return true
}

// ------------------------------------------------ dispatch

// ServeHTTP routes one request the way server.py's do_GET / do_POST / do_DELETE do.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := &Ctx{S: s, W: w, R: r, Path: r.URL.EscapedPath()}
	if c.Path == "" {
		c.Path = "/"
	}
	switch r.Method {
	case "GET", "HEAD":
		if c.Path == "/auth" {
			s.auth(c)
			return
		}
		if c.apiEntry() {
			return
		}
		if strings.HasPrefix(c.Path, "/api/") && s.Hub != nil {
			s.Hub.Saw(c.Login())
		}
		if fn, ok := s.get[c.Path]; ok {
			fn(c)
			return
		}
		for _, p := range s.getPrefix {
			if strings.HasPrefix(c.Path, p.prefix) {
				p.fn(c)
				return
			}
		}
		s.fallbackGet(c)
	case "POST":
		if c.apiEntry() {
			return
		}
		if s.Hub != nil {
			s.Hub.Saw(c.Login())
		}
		if fn, ok := s.post[c.Path]; ok {
			fn(c)
			return
		}
		c.NotFound()
	default:
		if !c.apiEntry() {
			c.NotFound()
		}
	}
}

// ------------------------------------------------ static files

var contentTypes = map[string]string{
	".html": "text/html", ".css": "text/css", ".js": "text/javascript", ".svg": "image/svg+xml",
	".png": "image/png", ".ico": "image/vnd.microsoft.icon", ".webmanifest": "application/manifest+json",
	".json": "application/json", ".txt": "text/plain", ".md": "text/markdown", ".woff2": "font/woff2",
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".map": "application/json",
}

// ContentType is Python's mimetypes.guess_type for a file name, with "; charset=utf-8" on
// text types, as _static sends it.
func ContentType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	ctype, ok := contentTypes[ext]
	if !ok {
		ctype = strings.SplitN(mime.TypeByExtension(ext), ";", 2)[0]
	}
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	if strings.HasPrefix(ctype, "text/") || ctype == "application/javascript" {
		ctype += "; charset=utf-8"
	}
	return ctype
}

// SettingsPage answers settings.html; the dashboard-server unit sets it (its admin parts
// only for admins). Until then settings.html is served as it is.
var SettingsPage Handler

// ServeStatic answers a file of the static folder ("/" is index.html); anything outside
// it, or missing, is a 404.
func (c *Ctx) ServeStatic(p string) {
	rel := strings.TrimLeft(p, "/")
	if p == "" || p == "/" {
		rel = "index.html"
	}
	base, err := filepath.EvalSymlinks(c.S.Static)
	if err != nil {
		c.NotFound()
		return
	}
	f, err := filepath.EvalSymlinks(filepath.Join(base, filepath.FromSlash(rel)))
	if err != nil || !strings.HasPrefix(f, base+string(os.PathSeparator)) {
		c.NotFound()
		return
	}
	st, err := os.Stat(f)
	if err != nil || !st.Mode().IsRegular() {
		c.NotFound()
		return
	}
	if strings.ToLower(filepath.Base(f)) == "settings.html" && SettingsPage != nil { // its admin parts only for admins
		SettingsPage(c)
		return
	}
	b, err := os.ReadFile(f)
	if err != nil {
		c.NotFound()
		return
	}
	c.Send(200, b, ContentType(f), nil)
}

// ------------------------------------------------ copy sites' names

// IsSiteHost is <label>.<domain>, and not the dashboard's name (the config, read once a
// minute).
func (s *Server) IsSiteHost(host string) bool {
	s.sitesMu.Lock()
	defer s.sitesMu.Unlock()
	if time.Since(s.siteNamesAt) > 60*time.Second {
		s.siteDomain, s.siteD = "", ""
		if c, err := config.Load(); err == nil { // no config: no copy sites
			s.siteDomain, s.siteD = strings.ToLower(c.Domain), strings.ToLower(c.DashboardFQDN())
		}
		s.siteNamesAt = time.Now()
	}
	h := strings.TrimRight(strings.ToLower(strings.SplitN(host, ":", 2)[0]), ".")
	d := s.siteDomain
	return d != "" && strings.HasSuffix(h, "."+d) && h != s.siteD && !strings.Contains(h[:len(h)-len(d)-1], ".")
}

// SetSiteNames fixes the domain and dashboard name IsSiteHost uses (tests).
func (s *Server) SetSiteNames(domain, dashboard string) {
	s.sitesMu.Lock()
	defer s.sitesMu.Unlock()
	s.siteDomain, s.siteD, s.siteNamesAt = domain, dashboard, time.Now().Add(24*time.Hour)
}

// ------------------------------------------------ the socket

// MaxRequests is how many requests are answered at once (long polls hold one each);
// further connections wait for a free slot.
const MaxRequests = 256

var codeRE = regexp.MustCompile(`([?&]code=)[^&\s"]+`)

// logRequests is http.server's request log line, invitation codes kept out of it.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, code: 200}
		next.ServeHTTP(rec, r)
		fwd := r.Header.Get("X-Forwarded-For")
		if fwd == "" {
			fwd = "-"
		}
		line := codeRE.ReplaceAllString(fmt.Sprintf("\"%s %s %s\" %d -", r.Method, r.URL.RequestURI(), r.Proto, rec.code), "${1}REDACTED")
		slog.Info(fwd + " " + line)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection (a stream flushes each event).
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// limit lets at most n requests run at once; the rest wait.
func limit(n int, next http.Handler) http.Handler {
	slots := make(chan struct{}, n)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slots <- struct{}{}
		defer func() { <-slots }()
		next.ServeHTTP(w, r)
	})
}

// Listen serves on listen: unix:<path> on a machine (only root, the edge Caddy, and this
// account can open its folder, so no other account on the machine can reach the dashboard
// except through Caddy and /auth); host:port only for development (`make dashboard`).
func (s *Server) Listen(listen string) error {
	var ln net.Listener
	var err error
	if strings.HasPrefix(listen, "unix:") {
		p := listen[5:]
		os.Remove(p)
		if ln, err = net.Listen("unix", p); err != nil {
			return err
		}
		if err := os.Chmod(p, 0o660); err != nil {
			return err
		}
	} else if ln, err = net.Listen("tcp", listen); err != nil {
		return err
	}
	slog.Info("listening on " + listen)
	srv := &http.Server{Handler: logRequests(limit(MaxRequests, s)), ReadHeaderTimeout: 60 * time.Second}
	return srv.Serve(ln)
}
