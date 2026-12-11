package helper

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/users"
)

// MaxRequest is the longest request line the socket reads.
const MaxRequest = 64 * 1024

// StreamFunc is an operation that reads a file after its request line (seed_put): it
// calls ready() once it has accepted the request (the socket then writes
// {"ok": true, "ready": true}), reads exactly what the request says from body, and
// returns its answer.
type StreamFunc func(h *Helper, req Request, body io.Reader, ready func() error) (any, error)

var (
	streamMu sync.RWMutex
	streams  = map[string]StreamFunc{}
)

// RegisterStream adds a streaming operation (the sites section's seed_put).
func RegisterStream(name string, fn StreamFunc) {
	streamMu.Lock()
	defer streamMu.Unlock()
	if _, dup := streams[name]; dup {
		panic("helper: stream operation registered twice: " + name)
	}
	streams[name] = fn
}

// readyLine is what the socket writes when a streaming operation is ready for its file.
const readyLine = "{\"ok\": true, \"ready\": true}\n"

// Answer turns an operation's result into the answer the socket writes: the result, or
// {"ok": false, "error": ...} for a refusal (its message), a bad request ("bad request:
// ..."), or any other failure (a fixed message; the error goes to the log).
func Answer(resp any, err error) any {
	if err == nil {
		return resp
	}
	if r, ok := refused.As(err); ok {
		return pyjson.NewOrdered("ok", false, "error", r.Msg)
	}
	if users.IsError(err) {
		return pyjson.NewOrdered("ok", false, "error", err.Error())
	}
	var bad *BadRequest
	if errors.As(err, &bad) {
		return pyjson.NewOrdered("ok", false, "error", "bad request: "+bad.Msg)
	}
	slog.Error("operation failed", "error", err)
	return pyjson.NewOrdered("ok", false, "error",
		fmt.Sprintf("the helper hit an error (%s); see journalctl -u tinyguy-provision", errorKind(err)))
}

// errorKind names an error's kind the way the Python's type(e).__name__ does, as well as
// Go allows: a Typed error's own name, else its Go type.
func errorKind(err error) string {
	type typed interface{ TypeName() string }
	if t, ok := err.(typed); ok {
		return t.TypeName()
	}
	return fmt.Sprintf("%T", err)
}

// PanicError is an operation's panic, as an error: answered as any other failure ("the
// helper hit an error (panic); ..."), so one request's panic never ends the helper.
type PanicError struct{ Value any }

func (e *PanicError) Error() string    { return fmt.Sprintf("panic: %v", e.Value) }
func (e *PanicError) TypeName() string { return "panic" }

// Recovered runs fn; a panic in it is logged with its stack and comes back as a
// *PanicError (the Python's handler catches every exception of one request).
func Recovered(fn func() (any, error)) (resp any, err error) {
	defer func() {
		if v := recover(); v != nil {
			slog.Error("operation panicked", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			resp, err = nil, &PanicError{v}
		}
	}()
	return fn()
}

// ServeConn answers one connection: the peer's uid must be allowedUID or root; one
// request line, one answer line. An operation's panic is answered as an error; the
// helper keeps running.
func (h *Helper) ServeConn(conn net.Conn, allowedUID int) {
	defer conn.Close()
	defer func() { // anything outside the operation itself: the connection ends, the helper doesn't
		if v := recover(); v != nil {
			slog.Error("connection panicked", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
		}
	}()
	uid, err := PeerUID(conn)
	if err != nil || (uid != allowedUID && uid != 0) {
		slog.Warn(fmt.Sprintf("refused a connection from uid %d", uid))
		return
	}
	r := bufio.NewReaderSize(conn, 64*1024)
	line, err := readLine(r, MaxRequest)
	var resp any
	if err != nil && len(line) == 0 {
		resp = pyjson.NewOrdered("ok", false, "error", "bad request: "+err.Error())
	} else if req, derr := DecodeRequest(line); derr != nil {
		resp = pyjson.NewOrdered("ok", false, "error", "bad request: "+derr.Error())
	} else {
		req["_peer_uid"] = uid // who connected (root: a timer of Tiny Guy's), never the request's
		streamMu.RLock()
		stream, isStream := streams[req.Str("op")]
		streamMu.RUnlock()
		if isStream { // a file follows the request line, after {"ok": true, "ready": true}
			conn.SetDeadline(time.Now().Add(600 * time.Second)) // a stalled upload ends
			out, err := Recovered(func() (any, error) {
				return stream(h, req, r, func() error {
					_, err := io.WriteString(conn, readyLine)
					return err
				})
			})
			var ne net.Error
			if err != nil && (errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)) {
				slog.Warn("a seed file upload stopped: " + err.Error())
				return
			}
			resp = Answer(out, err)
		} else {
			resp = Answer(Recovered(func() (any, error) { return h.Handle(req) }))
		}
	}
	pyjson.WriteLine(conn, resp)
}

// readLine reads up to and including "\n", at most limit bytes (Python's readline(limit)).
func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for len(out) < limit {
		b, err := r.ReadByte()
		if err != nil {
			return out, err
		}
		out = append(out, b)
		if b == '\n' {
			break
		}
	}
	return out, nil
}

// Serve listens on the socket (made anew: mode 0660, root:<allowedUID's group>) and
// answers each connection in its own goroutine. path "" is the default socket.
func (h *Helper) Serve(allowedUID int, path string) error {
	if path == "" {
		path = helperclient.Socket
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	gid := 0
	if p, err := pwd.ByUID(allowedUID); err == nil {
		gid = p.GID
	}
	if err := os.Chown(path, 0, gid); err != nil && os.Geteuid() == 0 {
		return err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		return err
	}
	slog.Info(fmt.Sprintf("listening on %s for uid %d", path, allowedUID))
	return h.ServeListener(ln, allowedUID)
}

// ServeListener answers connections from ln until it closes (tests use their own socket).
func (h *Helper) ServeListener(ln net.Listener, allowedUID int) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go h.ServeConn(conn, allowedUID)
	}
}
