package dashboard

// Ctx.JSONBody on a POSTS-table route: the body decoded the way Python's json.loads does,
// so the helper sees the numbers as sent and nothing after the object gets through.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// postRaw posts body as sent (postJSON would re-encode it).
func postRaw(t *testing.T, body string) (int, map[string]any, []map[string]any) {
	t.Helper()
	s, _ := dashServer(t)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	h := map[string]string{"Content-Type": "application/json"}
	for k, v := range member {
		h[k] = v
	}
	w := do(s, "POST", "/api/projects/option", h, []byte(body))
	return w.Code, decode(t, w), *seen
}

func TestJSONBodyRefusesExtraData(t *testing.T) {
	for _, body := range []string{`{"name": "a"}garbage`, `{"name": "a"}{}`, `{"name": "a"} 1`} {
		code, d, seen := postRaw(t, body)
		if code != 400 || d["error"] != "bad JSON" || len(seen) != 0 {
			t.Fatal(body, code, d, seen)
		}
	}
	// Whitespace after the object is fine (json.loads allows it).
	code, d, seen := postRaw(t, "{\"name\": \"a\"} \n")
	if code != 200 || len(seen) != 1 {
		t.Fatal(code, d, seen)
	}
}

func TestJSONBodyKeepsNumbersAsSent(t *testing.T) {
	for _, tc := range []struct{ sent, want string }{
		{"7.0", "7.0"}, // a float stays a float: the helper's isinstance(int) refuses it
		{"7", "7"},
		{"12345678901234567890123", "12345678901234567890123"}, // every digit kept
		{"9007199254740993", "9007199254740993"},               // past float64's exact integers
		{"1e3", "1000.0"},                                      // Python's repr of the float
	} {
		code, d, seen := postRaw(t, `{"name": "a", "level": "copy", "key": "k", "value": `+tc.sent+`}`)
		if code != 200 || len(seen) != 1 {
			t.Fatal(tc.sent, code, d)
		}
		v, ok := seen[0]["value"].(json.Number)
		if !ok || string(v) != tc.sent {
			t.Fatalf("%s: helper got %#v", tc.sent, seen[0]["value"])
		}
		// On the wire to the helper (pyjson, as helperclient writes it).
		line := string(pyjson.MustDumps(seen[0], pyjson.Default))
		if !strings.Contains(line, `"value": `+tc.want) {
			t.Fatalf("%s: helper line %s", tc.sent, line)
		}
	}
}
