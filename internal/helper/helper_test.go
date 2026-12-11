package helper

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/users"
)

type pluginErr struct{}

func (pluginErr) Error() string { return "plugins.json doesn't load" }
func (pluginErr) Refusal()      {}

func init() {
	Register("test_echo", ReadOnly, func(h *Helper, req Request) (any, error) {
		n, isInt := req.Int("n")
		return Ok("login", req.Str("login"), "n", n, "int", isInt, "peer", req["_peer_uid"] != nil), nil
	})
	Register("test_refuse", Changes, func(h *Helper, req Request) (any, error) { return nil, Refused("no, not that") })
	Register("test_plugin", Changes, func(h *Helper, req Request) (any, error) { return nil, pluginErr{} })
	Register("test_bad", Changes, func(h *Helper, req Request) (any, error) { return nil, &BadRequest{"n must be a number"} })
	Register("test_crash", Changes, func(h *Helper, req Request) (any, error) { return nil, errors.New("disk on fire") })
	Register("test_panic", Changes, func(h *Helper, req Request) (any, error) {
		var m map[string]int
		m["x"] = 1 // a nil map: a runtime panic
		return Ok(), nil
	})
	RegisterStream("test_put_panic", func(h *Helper, req Request, body io.Reader, ready func() error) (any, error) {
		if err := ready(); err != nil {
			return nil, err
		}
		io.ReadFull(body, make([]byte, 1))
		panic("the stream broke")
	})
	RegisterStream("test_put", func(h *Helper, req Request, body io.Reader, ready func() error) (any, error) {
		n, _ := req.Int("size")
		if err := ready(); err != nil {
			return nil, err
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(body, b); err != nil {
			return nil, Refused("the upload stopped")
		}
		return Ok("got", string(b)), nil
	})
}

func fixture(t *testing.T) *Helper {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nadmin_account = \"tinyguy\"\n"), 0o644)
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "invited"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	h := New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: filepath.Join(root, "m.toml"), CatalogD: filepath.Join(root, "catalog.d")})
	}
	h.RegistryPath, h.ListsDir, h.CatalogD = reg.Path, filepath.Join(root, "lists"), filepath.Join(root, "catalog.d")
	return h
}

func TestHandle(t *testing.T) {
	h := fixture(t)
	if _, err := h.Handle(Request{"op": "nope"}); err == nil || err.Error() != "unknown operation 'nope'" {
		t.Fatal(err)
	}
	for op, want := range map[string]string{"test_refuse": "no, not that", "test_plugin": "plugins.json doesn't load",
		"test_bad":   "bad request: n must be a number",
		"test_crash": "the helper hit an error (*errors.errorString); see journalctl -u tinyguy-provision"} {
		resp := Answer(h.Handle(Request{"op": op}))
		if s := string(mustJSON(t, resp)); !strings.Contains(s, `"ok": false`) || !strings.Contains(s, want) {
			t.Errorf("%s: %s", op, s)
		}
	}
	if _, err := h.Admin(Request{"role": "member", "actor": "x"}); err == nil {
		t.Fatal("admins only")
	}
	if a, err := h.Admin(Request{"role": "admin", "actor": "alice@example.com"}); err != nil || a != "alice@example.com" {
		t.Fatal(a, err)
	}
	if _, err := h.Active(Request{"login": "pat@example.com"}); err == nil || err.Error() != "finish the account step first" {
		t.Fatal("an invited person isn't active", err)
	}
}

func TestMyList(t *testing.T) {
	h := fixture(t)
	lists.Save(lists.PersonalList{Unix: "alice", Copies: []config.Project{{Name: "web", Repo: "O/web", Label: "Web"}}}, h.ListsDir)
	resp, err := h.Handle(Request{"op": "my_list", "login": "Alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(mustJSON(t, resp))
	if !strings.HasPrefix(s, `{"ok": true, "version": 1, "account": "alice", "copies": [{"name": "web"`) {
		t.Fatal(s)
	}
	if _, err := h.Handle(Request{"op": "my_list", "login": "pat@example.com"}); err == nil {
		t.Fatal("invited")
	}
}

func TestSocketRoundTrip(t *testing.T) {
	h := fixture(t)
	sock := filepath.Join(shortTemp(t), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.ServeListener(ln, os.Getuid())
	a, err := helperclient.Request(map[string]any{"op": "test_echo", "login": "x", "n": 3, "_peer_uid": 0}, sock, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !a.OK(false) || a["login"] != "x" || a["int"] != true || a["peer"] != true {
		t.Fatal(a)
	}
	a, _ = helperclient.Request(map[string]any{"op": "test_echo", "n": 3.5}, sock, 5*time.Second)
	if a["int"] != false {
		t.Fatal("3.5 isn't an int", a)
	}
	a, _ = helperclient.Request(map[string]any{"op": "test_refuse"}, sock, 5*time.Second)
	if a.OK(true) || a.Error() != "no, not that" {
		t.Fatal(a)
	}
	conn, _ := net.Dial("unix", sock)
	conn.Write([]byte("[1, 2]\n"))
	line, _ := io.ReadAll(conn)
	conn.Close()
	if string(line) != "{\"ok\": false, \"error\": \"bad request: not an object\"}\n" {
		t.Fatalf("%q", line)
	}
	a, err = helperclient.RequestStream(map[string]any{"op": "test_put", "size": 5}, strings.NewReader("hello"), 5, sock, 5*time.Second)
	if err != nil || a["got"] != "hello" {
		t.Fatal(a, err)
	}
	a, _ = helperclient.RequestStream(map[string]any{"op": "test_put", "size": 9}, strings.NewReader("short"), 9, sock, 5*time.Second)
	if a.Error() != "the upload stopped" {
		t.Fatal("a file that ends early", a)
	}
	if _, err := helperclient.Request(map[string]any{"op": "x"}, filepath.Join(shortTemp(t), "none.sock"), time.Second); err != helperclient.ErrNoHelper {
		t.Fatal(err)
	}
}

func TestUtilities(t *testing.T) {
	if CleanLabel("  a\x00b​c  ", 60) != "abc" || CleanLabel("abcdef", 3) != "abc" {
		t.Fatalf("%q", CleanLabel("  a\x00b​c  ", 60))
	}
	table := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid\n" +
		"   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 1 1\n" +
		"   1: 0100007F:1F91 00000000:0000 01 00000000:00000000 00:00000000 00000000  1002        0 1 1\n"
	if got := ListenersIn(table, 8080); len(got) != 1 || got[0] != 1001 {
		t.Fatal(got)
	}
}

// shortTemp is a short folder (a Unix socket's path has a length limit; t.TempDir's can
// be too long on macOS).
func shortTemp(t *testing.T) string {
	d, err := os.MkdirTemp("/tmp", "tg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := pyjsonDumps(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A panic in an operation is answered as an error ("the helper hit an error (panic)"), the
// change lock is released, and the helper keeps answering.
func TestPanicIsAnsweredAndTheHelperKeepsRunning(t *testing.T) {
	h := fixture(t)
	sock := filepath.Join(shortTemp(t), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go h.ServeListener(ln, os.Getuid())
	want := "the helper hit an error (panic); see journalctl -u tinyguy-provision"
	for i := 0; i < 2; i++ { // the second time: ChangeLock was released
		a, err := helperclient.Request(map[string]any{"op": "test_panic"}, sock, 5*time.Second)
		if err != nil || a.OK(true) || a.Error() != want {
			t.Fatal(a, err)
		}
	}
	a, err := helperclient.RequestStream(map[string]any{"op": "test_put_panic"}, strings.NewReader("x"), 1, sock, 5*time.Second)
	if err != nil || a.OK(true) || a.Error() != want {
		t.Fatal(a, err)
	}
	a, err = helperclient.Request(map[string]any{"op": "test_echo", "login": "x"}, sock, 5*time.Second)
	if err != nil || !a.OK(false) || a["login"] != "x" {
		t.Fatal(a, err)
	}
	if _, err := Recovered(func() (any, error) { panic(errors.New("boom")) }); err == nil || err.Error() != "panic: boom" {
		t.Fatal(err)
	}
}
