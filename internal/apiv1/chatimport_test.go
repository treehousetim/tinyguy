package apiv1_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/config"
)

func chatAPI(t *testing.T) (*copiesAPI, *[]string) {
	a := newCopiesAPI(t)
	spool := filepath.Join(t.TempDir(), "spool")
	old := config.ChatSpool
	config.ChatSpool = spool
	t.Cleanup(func() { config.ChatSpool = old })
	var seen []string
	a.tb.SetFake(func(p map[string]any) map[string]any {
		if p["op"] == "chat_import" {
			b, err := os.ReadFile(filepath.Join(spool, p["file"].(string)))
			seen = append(seen, p["name"].(string)+" "+string(b)+" "+p["login"].(string))
			if err != nil {
				return map[string]any{"ok": false, "error": err.Error()}
			}
			if string(b) == "refuse" {
				return map[string]any{"ok": false, "error": "already there"}
			}
			return j(`{"ok": true, "name": "app", "sessions": 2, "files": 5, "folder": "/f", "notes": []}`)
		}
		return a.fake(p)
	})
	return a, &seen
}

func ticket(t *testing.T, a *copiesAPI, name string) string {
	t.Helper()
	st, out := a.call(t, "POST", "/copies/"+name+"/chat-history", map[string]any{}, "", "")
	if st != 201 {
		t.Fatal(st, out)
	}
	u := out["upload_url"].(string)
	i := strings.Index(u, apiv1.UploadPath)
	if i < 0 || out["method"] != "PUT" || !strings.Contains(out["command"].(string), "curl -fsS -T - "+u) {
		t.Fatal(out)
	}
	return u[i+len(apiv1.UploadPath):]
}

func spoolLeft(t *testing.T) int {
	es, _ := os.ReadDir(config.ChatSpool)
	return len(es)
}

func TestChatUploadImportsOnceAndKeepsNothing(t *testing.T) {
	a, seen := chatAPI(t)
	tok := ticket(t, a, "app")
	st, out := apiv1.Upload(tok, bytes.NewReader([]byte("tar")), 3)
	m := asJSON(t, out)
	if st != 200 || n(m["sessions"]) != 2 || m["folder"] != "/f" {
		t.Fatal(st, m)
	}
	if _, ok := m["ok"]; ok {
		t.Fatal("ok is sent beside the answer", m)
	}
	if len(*seen) != 1 || (*seen)[0] != "app tar a@x.com" {
		t.Fatal(*seen)
	}
	if spoolLeft(t) != 0 {
		t.Fatal("the upload is kept")
	}
	if st, _ := apiv1.Upload(tok, bytes.NewReader([]byte("tar")), 3); st != 404 { // works once
		t.Fatal(st)
	}
}

func TestChatUploadIsRefused(t *testing.T) {
	a, _ := chatAPI(t)
	if st, _ := a.call(t, "POST", "/copies/nope/chat-history", map[string]any{}, "", ""); st != 404 {
		t.Fatal(st)
	}
	ro := a.tb.Token("a@x.com", []string{"read"}, "ro", "", 0)
	if st, _ := a.call(t, "POST", "/copies/app/chat-history", map[string]any{}, ro, ""); st != 403 {
		t.Fatal(st)
	}
	if st, _ := apiv1.Upload("0123456789abcdef0123456789abcdef", bytes.NewReader([]byte("x")), 1); st != 404 {
		t.Fatal(st)
	}
	st, out := apiv1.Upload(ticket(t, a, "app"), bytes.NewReader([]byte("x")), apiv1.ChatMaxUpload+1)
	if st != 413 {
		t.Fatal(st, out)
	}
	if st, _ := apiv1.Upload(ticket(t, a, "app"), bytes.NewReader(nil), 0); st != 400 {
		t.Fatal(st)
	}
	st, out = apiv1.Upload(ticket(t, a, "app"), bytes.NewReader([]byte("refuse")), 6)
	if m := asJSON(t, out); st != 400 || !strings.Contains(js(m["error"]), "already there") {
		t.Fatal(st, m)
	}
	if spoolLeft(t) != 0 {
		t.Fatal("the upload is kept")
	}
}

func TestChatUploadAddressesAreFew(t *testing.T) {
	a, _ := chatAPI(t)
	for i := 0; i < 5; i++ {
		ticket(t, a, "app")
	}
	if st, _ := a.call(t, "POST", "/copies/app/chat-history", map[string]any{}, "", ""); st != 409 {
		t.Fatal(st)
	}
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestResumeChatSendsTheHelperOp(t *testing.T) {
	a, _ := chatAPI(t)
	st, out := a.call(t, "POST", "/copies/app/resume", map[string]any{"session": "11111111-aaaa", "restart": true}, "", "")
	if st != 200 {
		t.Fatal(st, out)
	}
	var op map[string]any
	for _, c := range a.tb.Calls() {
		if c["op"] == "chat_resume" {
			op = c
		}
	}
	if op["name"] != "app" || op["session"] != "11111111-aaaa" || op["restart"] != true {
		t.Fatalf("%v", op)
	}
	if st, _ := a.call(t, "POST", "/copies/app/resume", map[string]any{}, "", ""); st != 400 {
		t.Fatal("no session:", st)
	}
	ro := a.tb.Token("a@x.com", []string{"read"}, "ro", "", 0)
	if st, _ := a.call(t, "POST", "/copies/app/resume", map[string]any{"session": "11111111-aaaa"}, ro, ""); st != 403 {
		t.Fatal(st)
	}
}
