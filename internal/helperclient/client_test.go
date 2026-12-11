package helperclient

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// The texts are Python 3.13's json.loads(bytes) on the same answers.
func TestLoadsErrors(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"\n", "Expecting value: line 2 column 1 (char 1)"},
		{"x", "Expecting value: line 1 column 1 (char 0)"},
		{`{"a": 1,}`, "Illegal trailing comma before end of object: line 1 column 8 (char 7)"},
		{`[1,]`, "Illegal trailing comma before end of array: line 1 column 3 (char 2)"},
		{`[1,`, "Expecting value: line 1 column 4 (char 3)"},
		{`{"a" 1}`, "Expecting ':' delimiter: line 1 column 6 (char 5)"},
		{`{"a": 1 "b"}`, "Expecting ',' delimiter: line 1 column 9 (char 8)"},
		{`{"a": "b`, "Unterminated string starting at: line 1 column 7 (char 6)"},
		{`{"a": "\q"}`, "Invalid \\escape: line 1 column 8 (char 7)"},
		{`{"a": "\u12"}`, "Invalid \\uXXXX escape: line 1 column 9 (char 8)"},
		{`{"a": "\u12zz"}`, "Invalid \\uXXXX escape: line 1 column 9 (char 8)"},
		{`{1: 2}`, "Expecting property name enclosed in double quotes: line 1 column 2 (char 1)"},
		{`{"a": 1}x`, "Extra data: line 1 column 9 (char 8)"},
		{`[1 2]`, "Expecting ',' delimiter: line 1 column 4 (char 3)"},
		{"{\"a\": \"x\ny\"}", "Invalid control character at: line 1 column 9 (char 8)"},
		{`[01]`, "Expecting ',' delimiter: line 1 column 3 (char 2)"},
		{`{"a":}`, "Expecting value: line 1 column 6 (char 5)"},
		{`nul`, "Expecting value: line 1 column 1 (char 0)"},
		{"{\"a\": 1,\n }", "Illegal trailing comma before end of object: line 1 column 8 (char 7)"},
		{"{\"é\": 1 2}", "Expecting ',' delimiter: line 1 column 9 (char 8)"},
		{"\xff", "'utf-8' codec can't decode byte 0xff in position 0: invalid start byte"},
		{"{\"a\": \"\xc3\"}", "'utf-8' codec can't decode byte 0xc3 in position 7: invalid continuation byte"},
		{"{\"a\": \"\xe2\x82\"}", "'utf-8' codec can't decode bytes in position 7-8: invalid continuation byte"},
		{"{\"a\": \"\xe2\x82", "'utf-8' codec can't decode bytes in position 7-8: unexpected end of data"},
	} {
		_, err := pyLoads([]byte(c.in), false)
		var ve *ValueError
		if !errors.As(err, &ve) || ve.Msg != c.want {
			t.Errorf("%q: %v, want %q", c.in, err, c.want)
		}
	}
}

func TestLoadsValues(t *testing.T) {
	v, err := pyLoads([]byte("\xef\xbb\xbf{\"z\": 1, \"a\": {\"y\": [1.5, \"\\ud83d\\ude00\", null], \"b\": true}, \"z\": 2}\n"), true)
	if err != nil {
		t.Fatal(err)
	}
	// Python's dict: a repeated key keeps its first place and its last value.
	want := `{"z": 2, "a": {"y": [1.5, "` + "\\" + `ud83d` + "\\" + `ude00", null], "b": true}}`
	if got := pyjson.String(v); got != want {
		t.Fatalf("%q", got)
	}
	m, err := pyLoads([]byte(`{"n": 3, "f": 3.0}`), false)
	if err != nil || fmt.Sprint(m.(map[string]any)["n"]) != "3" || fmt.Sprint(m.(map[string]any)["f"]) != "3.0" {
		t.Fatal(m, err)
	}
}

func shortTemp(t *testing.T) string {
	d, err := os.MkdirTemp("/tmp", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// serve answers each connection with answer (after reading the request line); hang: never.
func serve(t *testing.T, answer string, hang bool) string {
	sock := filepath.Join(shortTemp(t), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 4096)
				c.Read(buf)
				if hang {
					time.Sleep(2 * time.Second)
					return
				}
				c.Write([]byte(answer))
			}()
		}
	}()
	return sock
}

func TestRequest(t *testing.T) {
	sock := serve(t, "{\"ok\": true, \"b\": {\"z\": 1, \"a\": 2}, \"a\": 0}\n", false)
	o, err := RequestOrdered(map[string]any{"op": "x"}, sock, 5*time.Second)
	if err != nil || pyjson.String(o) != `{"ok": true, "b": {"z": 1, "a": 2}, "a": 0}` {
		t.Fatal(o, err)
	}
	a, err := Request(map[string]any{"op": "x"}, sock, 5*time.Second)
	if err != nil || !a.OK(false) {
		t.Fatal(a, err)
	}

	// No answer at all is the helper's own "no answer" refusal.
	a, err = Request(map[string]any{"op": "x"}, serve(t, "", false), 5*time.Second)
	if err != nil || a.OK(true) || a.Error() != "no answer from the helper" {
		t.Fatal(a, err)
	}
	// An answer that is JSON but not an object.
	if _, err := Request(map[string]any{"op": "x"}, serve(t, "[1]\n", false), 5*time.Second); err != ErrNotObject {
		t.Fatal(err)
	}
	// A bad answer: the JSONDecodeError's text.
	_, err = Request(map[string]any{"op": "x"}, serve(t, "{\"ok\": tru\n", false), 5*time.Second)
	if err == nil || err.Error() != "Expecting value: line 1 column 8 (char 7)" {
		t.Fatal(err)
	}
	// A timeout: socket.timeout's "timed out".
	_, err = Request(map[string]any{"op": "x"}, serve(t, "", true), 200*time.Millisecond)
	if err == nil || err.Error() != "timed out" {
		t.Fatal(err)
	}
	// A socket nobody listens on: ConnectionRefusedError's text.
	dead := filepath.Join(shortTemp(t), "dead.sock")
	ln, _ := net.Listen("unix", dead)
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	_, err = Request(map[string]any{"op": "x"}, dead, time.Second)
	if want := fmt.Sprintf("[Errno %d] Connection refused", int(syscall.ECONNREFUSED)); err == nil || err.Error() != want {
		t.Fatalf("%v, want %q", err, want)
	}
	if _, err := Request(map[string]any{"op": "x"}, filepath.Join(shortTemp(t), "none.sock"), time.Second); err != ErrNoHelper {
		t.Fatal(err)
	}
}
