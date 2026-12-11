// /mcp through the dashboard's API entry (which this package's init hooks in): what
// Handle returns reaches the client as the HTTP answer, headers and all.
package mcp_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/dashboard"
	"github.com/treehousetim/tinyguy/internal/mcp"
)

func TestThroughTheDashboard(t *testing.T) {
	s := dashboard.NewServer(&dashboard.Identity{}, &dashboard.Access{})
	s.Static = t.TempDir()
	call := func(method, body string, hdr map[string]string) *http.Response {
		r := httptest.NewRequest(method, "/mcp", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if body != "" {
			r.Header.Set("Content-Length", strconv.Itoa(len(body)))
		}
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Result()
	}
	bearer := map[string]string{"Authorization": "Bearer " + tok["all"]}

	resp := call("POST", `{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {}}`, bearer)
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 {
		t.Fatalf("initialize: %d %v", resp.StatusCode, err)
	}
	if resp.Header.Get("Mcp-Session-Id") == "" || out["result"].(map[string]any)["protocolVersion"] != mcp.Protocol {
		t.Fatalf("initialize: %v %v", resp.Header, out)
	}
	resp = call("POST", `{"jsonrpc": "2.0", "method": "notifications/initialized"}`, bearer)
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 202 || len(b) != 0 {
		t.Fatalf("notification: %d %q", resp.StatusCode, b)
	}
	resp = call("POST", `{"jsonrpc": "2.0", "id": 1, "method": "ping"}`, nil)
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != `Bearer realm="tinyguy"` {
		t.Fatalf("no token: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	if resp := call("GET", "", bearer); resp.StatusCode != 405 || resp.Header.Get("Allow") != "POST" {
		t.Fatalf("GET: %d %v", resp.StatusCode, resp.Header)
	}
}
