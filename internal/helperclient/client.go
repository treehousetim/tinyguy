// Package helperclient is the account helper's client side (provision.py's request and
// request_stream): what the dashboard, the API and the command line tools use to ask the
// root helper for something. It is its own small package so that its callers don't link
// the helper's operations.
//
// The protocol, unchanged from the Python: connect to the Unix socket, send one JSON
// object and "\n", read one JSON object up to "\n". seed_put: after the request line the
// helper answers {"ok": true, "ready": true} (or a refusal, which ends it), then the file's
// bytes follow, then the helper's answer line.
package helperclient

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// Socket is the helper's socket.
var Socket = func() string {
	if v := os.Getenv("TINYGUY_PROVISION_SOCKET"); v != "" {
		return v
	}
	return "/run/tinyguy/provision.sock"
}()

// Answer is the helper's answer: a JSON object (numbers as json.Number).
type Answer map[string]any

// OK is answer.get("ok", default).
func (a Answer) OK(def bool) bool {
	v, ok := a["ok"]
	if !ok {
		return def
	}
	b, _ := v.(bool)
	return b
}

// Error is the answer's "error" text.
func (a Answer) Error() string {
	s, _ := a["error"].(string)
	return s
}

var noAnswer = []byte(`{"ok": false, "error": "no answer from the helper"}`)

// ErrNoHelper is the socket missing (Python's FileNotFoundError): the helper isn't running
// here.
var ErrNoHelper = errors.New("no helper socket")

// ErrNotObject is an answer that is JSON but not an object (a dict in the Python); the API
// says the answer "isn't JSON".
var ErrNotObject = errors.New("the helper's answer isn't a JSON object")

// OSError is the socket failing: its text is the Python OSError's ("timed out",
// "[Errno 111] Connection refused"), which the API shows.
type OSError struct {
	Msg string
	Err error
}

func (e *OSError) Error() string { return e.Msg }
func (e *OSError) Unwrap() error { return e.Err }

// osError is err as Python's socket module would have raised it.
func osError(err error) error {
	if err == nil {
		return nil
	}
	var ne net.Error
	if errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return &OSError{"timed out", err}
	}
	var en syscall.Errno
	if errors.As(err, &en) {
		// strerror's text: Go's is the same words without the capital.
		t := en.Error()
		if t != "" {
			t = strings.ToUpper(t[:1]) + t[1:]
		}
		return &OSError{fmt.Sprintf("[Errno %d] %s", int(en), t), err}
	}
	return &OSError{err.Error(), err}
}

func dial(path string, timeout time.Duration) (net.Conn, error) {
	if path == "" {
		path = Socket
	}
	conn, err := net.DialTimeout("unix", path, timeout)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoHelper
		}
		return nil, osError(err)
	}
	conn.SetDeadline(time.Now().Add(timeout))
	return conn, nil
}

// loads is json.loads(line or the no-answer object): only an empty answer is "no answer"
// (a lone "\n" is a JSON error, as in the Python).
func loads(line []byte, ordered bool) (any, error) {
	if len(line) == 0 {
		line = noAnswer
	}
	return pyLoads(line, ordered)
}

func decode(line []byte) (Answer, error) {
	v, err := loads(line, false)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, ErrNotObject
	}
	return Answer(m), nil
}

// exchange sends the request and reads the answer's line.
func exchange(payload any, path string, timeout time.Duration) ([]byte, error) {
	if timeout == 0 {
		timeout = 900 * time.Second
	}
	conn, err := dial(path, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := pyjson.WriteLine(conn, payload); err != nil {
		return nil, osError(err)
	}
	line, err := bufio.NewReaderSize(conn, 64*1024).ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, osError(err)
	}
	return line, nil
}

// Request is one request, one answer. path "" is Socket; timeout 0 is 900 s. An answer
// can be megabytes (plugin_file). A bad answer is a *ValueError, the socket failing an
// *OSError, both with the Python's text.
func Request(payload any, path string, timeout time.Duration) (Answer, error) {
	line, err := exchange(payload, path, timeout)
	if err != nil {
		return nil, err
	}
	return decode(line)
}

// RequestOrdered is Request with every object of the answer a *pyjson.Ordered, in the
// helper's key order (a Python dict keeps it, and the API's answers show it).
func RequestOrdered(payload any, path string, timeout time.Duration) (*pyjson.Ordered, error) {
	line, err := exchange(payload, path, timeout)
	if err != nil {
		return nil, err
	}
	v, err := loads(line, true)
	if err != nil {
		return nil, err
	}
	o, ok := v.(*pyjson.Ordered)
	if !ok {
		return nil, ErrNotObject
	}
	return o, nil
}

// RequestStream is seed_put's client side: the request, then (after the helper's
// {"ready": true}) size bytes read from src in 1 MB pieces, then the answer. Nothing is
// held in memory but one piece. A src that ends early: the helper gets what came, sees the
// end, and says so. timeout 0 is 600 s.
func RequestStream(payload any, src io.Reader, size int64, path string, timeout time.Duration) (Answer, error) {
	if timeout == 0 {
		timeout = 600 * time.Second
	}
	conn, err := dial(path, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := pyjson.WriteLine(conn, payload); err != nil {
		return nil, osError(err)
	}
	answers := bufio.NewReader(conn)
	first, err := answers.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, osError(err)
	}
	a, err := decode(first)
	if err != nil {
		return nil, err
	}
	if ready, _ := a["ready"].(bool); !ready {
		return a, nil
	}
	left := size
	buf := make([]byte, 1024*1024)
	for left > 0 {
		n := int64(len(buf))
		if left < n {
			n = left
		}
		got, rerr := src.Read(buf[:n])
		if got > 0 {
			if _, err := conn.Write(buf[:got]); err != nil {
				return nil, osError(err)
			}
			left -= int64(got)
		}
		if rerr != nil {
			break
		}
	}
	if left > 0 {
		if uc, ok := conn.(*net.UnixConn); ok {
			uc.CloseWrite()
		}
	}
	line, err := answers.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, osError(err)
	}
	return decode(line)
}
