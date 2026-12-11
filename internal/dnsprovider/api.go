package dnsprovider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// NoStatus is APIError.Status for an error inside a successful answer (the Python's None).
const NoStatus = -1

// APIError is the Python's DnsApiError: a provider's API refused or failed a call.
// Status: the HTTP status (0: no answer; NoStatus: an error inside a successful answer).
// Detail: the reason, short, for people.
type APIError struct {
	Msg    string
	Status int
	Detail string
}

func (e *APIError) Error() string { return e.Msg }

// TypeName is the Python's exception class name (the helper names it in its log).
func (e *APIError) TypeName() string { return "DnsApiError" }

func apiError(msg string, status int, detail string) *APIError {
	if detail == "" {
		detail = msg
	}
	return &APIError{Msg: msg, Status: status, Detail: detail}
}

// Exit is the Python's SystemExit(message): a missing credentials file or variable, or no
// tailnet address. `dev dns` prints it and exits 1; the helper answers it as a refusal.
type Exit struct{ Msg string }

func (e *Exit) Error() string { return e.Msg }

// TypeName is the Python's exception class name.
func (e *Exit) TypeName() string { return "SystemExit" }

// MaxAnswer is the most bytes of a provider's answer that are read: a larger one is an
// error (no provider's API answers anything near it).
const MaxAnswer = 4 * 1024 * 1024

// HTTPDo makes one HTTP call (tests: a fake). It returns the answer's status and body; err
// is for no answer at all (the Python's URLError), its text the reason.
var HTTPDo = func(method, rawURL string, header map[string]string, body []byte, timeout time.Duration) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, rd)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return 0, nil, ue.Err
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxAnswer+1))
	if err != nil {
		return 0, nil, err
	}
	if len(b) > MaxAnswer {
		return 0, nil, fmt.Errorf("the answer is larger than %d MB", MaxAnswer/(1024*1024))
	}
	return resp.StatusCode, b, nil
}

// reason is the message in a provider's JSON error answer, or the answer's start.
func reason(body string) string {
	var j any
	if !decode([]byte(body), &j) {
		return pystr.Head(body, 200)
	}
	if m, ok := j.(map[string]any); ok {
		if errs, ok := m["errors"].([]any); ok && len(errs) > 0 { // Cloudflare
			if e0, ok := errs[0].(map[string]any); ok {
				var chain0 map[string]any
				if ch, ok := e0["error_chain"].([]any); ok && len(ch) > 0 {
					chain0, _ = ch[0].(map[string]any)
				}
				var parts []string
				for _, x := range []any{e0["message"], chain0["message"]} {
					if pystr.Truthy(x) {
						parts = append(parts, pystr.Str(x))
					}
				}
				return pystr.Head(strings.Join(parts, "; "), 200)
			}
		}
		if e, ok := m["error"].(map[string]any); ok { // Hetzner
			msg, has := e["message"]
			if !has {
				msg = ""
			}
			return pystr.Head(pystr.Str(msg), 200)
		}
		if pystr.Truthy(m["message"]) { // Porkbun, Gandi, DigitalOcean
			return pystr.Head(pystr.Str(m["message"]), 200)
		}
	}
	return pystr.Head(body, 200)
}

// credentialErrors are answers that mean "these credentials are wrong" though their HTTP
// status says otherwise.
var credentialErrors = []string{"INVALID_API_KEYS", `"code":6003`, `"code": 6003`, "Invalid format for Authorization header"}

// decode reads JSON with json.Number numbers (integers stay integers).
func decode(b []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(v) != nil {
		return false
	}
	// Nothing but space may follow, as json.loads requires.
	_, err := dec.Token()
	return err == io.EOF
}

// request is one JSON call. token: sent as "Authorization: Bearer <token>"; "" with
// noAuth sends no Authorization header (Porkbun takes its keys in the body). body nil
// sends none.
func request(rawURL, method, token string, noAuth bool, body any, what string) (any, error) {
	header := map[string]string{"Content-Type": "application/json", "User-Agent": "tinyguy/1"}
	if !noAuth {
		header["Authorization"] = "Bearer " + token
	}
	var data []byte
	if body != nil {
		var err error
		if data, err = pyjson.Dumps(body, pyjson.Default); err != nil {
			return nil, err
		}
	}
	status, raw, err := HTTPDo(method, rawURL, header, data, 20*time.Second)
	if err != nil {
		why := err.Error()
		return nil, apiError(fmt.Sprintf("%s %s %s: %s", what, method, rawURL, why), 0, pystr.Head(why, 200))
	}
	// urllib answers every status outside 2xx with an HTTPError.
	if status < 200 || status > 299 {
		text := pystr.Head(strings.ToValidUTF8(string(raw), "�"), 2000)
		code := status
		if status == 400 {
			for _, x := range credentialErrors {
				if strings.Contains(text, x) {
					code = 401
					break
				}
			}
		}
		return nil, apiError(fmt.Sprintf("%s %s %s: HTTP %d %s", what, method, rawURL, status, pystr.Head(text, 300)),
			code, pystr.Strip(fmt.Sprintf("HTTP %d: %s", status, reason(text))))
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var out any
	if !decode(raw, &out) {
		// The Python stops here with a JSONDecodeError; the answer as an API error tells
		// the person which call it was.
		return nil, apiError(fmt.Sprintf("%s %s %s: the answer isn't JSON", what, method, rawURL), NoStatus,
			"the answer isn't JSON")
	}
	return out, nil
}

// relativeName is a record's full name relative to its zone: "@" for the zone itself.
func relativeName(fqdn, zone string) string {
	fqdn = strings.TrimRight(fqdn, ".")
	if fqdn == zone {
		return "@"
	}
	if strings.HasSuffix(fqdn, "."+zone) {
		return fqdn[:len(fqdn)-len(zone)-1]
	}
	return fqdn
}

// quote is urllib.parse.quote(s, safe): every byte but letters, digits, "_.-~" and safe
// percent-encoded.
func quote(s, safe string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte("_.-~", c) >= 0 || strings.IndexByte(safe, c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// ---------------------------------------------------------------- decoded JSON

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func arr(v any) []any {
	a, _ := v.([]any)
	return a
}

// str is str(v) of a value that is there; "" for a missing one (nil).
func str(v any) string {
	if v == nil {
		return ""
	}
	return pystr.Str(v)
}

// toInt is int(v) of a JSON number or a numeric string; def when it is neither.
func toInt(v any, def int) int {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
		if f, err := x.Float64(); err == nil {
			return int(f)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
	case float64:
		return int(x)
	case int:
		return x
	}
	return def
}
