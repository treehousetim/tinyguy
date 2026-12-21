package copies

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
)

const spoolName = "0123456789abcdef0123456789abcdef.tgz"

// chatFixture is the fixture with a spool folder holding an upload of one conversation.
func chatFixture(t *testing.T) *fixture {
	f := newFixture(t)
	spool := filepath.Join(t.TempDir(), "spool")
	if err := os.MkdirAll(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	set(t, &config.ChatSpool, spool)
	set(t, &chatTmp, t.TempDir())
	set(t, &chown, func(string, int, int) error { return nil })
	set(t, &accountIDs, func(string) (int, int, error) { return 1, 1, nil })
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	body := `{"type":"user","cwd":"/Users/tim/web"}` + "\n"
	tw.WriteHeader(&tar.Header{Name: "-Users-tim-web/s1.jsonl", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write([]byte(body))
	tw.Close()
	zw.Close()
	if err := os.WriteFile(filepath.Join(spool, spoolName), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestChatImportPutsTheConversationsInTheCopy(t *testing.T) {
	f := chatFixture(t)
	f.copy("web-2", 0, nil)
	r, err := f.ask("chat_import", "web-2", "file", spoolName)
	if err != nil || r["ok"] != true || r["sessions"] != float64(1) && js(r["sessions"]) != "1" {
		t.Fatal(r, err)
	}
	dst := filepath.Join(f.home("pat"), "projects", "web-2")
	folder := filepath.Join(f.home("pat"), ".claude", "projects", strings.NewReplacer("/", "-", ".", "-", "_", "-").Replace(dst))
	b, err := os.ReadFile(filepath.Join(folder, "s1.jsonl"))
	if err != nil || !strings.Contains(string(b), `"cwd":"`+dst+`"`) {
		t.Fatal(string(b), err)
	}
	left, _ := filepath.Glob(filepath.Join(chatTmp, "tg-chat-*"))
	if len(left) != 0 {
		t.Fatal("the hand-over folder is still there:", left)
	}
}

func TestChatImportIsRefused(t *testing.T) {
	f := chatFixture(t)
	f.copy("web-2", 0, nil)
	f.copy("gone", 5, nil)
	for name, c := range map[string]struct{ copy, file, want string }{
		"not an upload":  {"web-2", "../../etc/passwd", "isn't an upload"},
		"missing":        {"web-2", "ffffffffffffffffffffffffffffffff.tgz", "isn't there"},
		"removed":        {"gone", spoolName, "is removed"},
		"no such copy":   {"nope", spoolName, "no copy called nope"},
		"folder missing": {"web-2", spoolName, "no ~/projects/web-2"},
	} {
		t.Run(name, func(t *testing.T) {
			if name != "folder missing" {
				os.MkdirAll(filepath.Join(f.home("pat"), "projects", "web-2"), 0o755)
			} else {
				os.RemoveAll(filepath.Join(f.home("pat"), "projects", "web-2"))
			}
			_, err := f.ask("chat_import", c.copy, "file", c.file)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatal(err)
			}
		})
	}
	t.Run("a link", func(t *testing.T) {
		os.MkdirAll(filepath.Join(f.home("pat"), "projects", "web-2"), 0o755)
		link := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.tgz"
		if err := os.Symlink("/etc/hosts", filepath.Join(config.ChatSpool, link)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.ask("chat_import", "web-2", "file", link); err == nil || !strings.Contains(err.Error(), "isn't there") {
			t.Fatal(err)
		}
	})
}

func TestChatResumeSetsTheNextStartAndRestartsOnlyWhenAsked(t *testing.T) {
	f := chatFixture(t)
	f.copy("web-2", 0, nil)
	var restarted []string
	set(t, &rcOp, func(_ *helper.Helper, req helper.Request) (any, error) {
		restarted = append(restarted, req.Str("op")+" "+req.Str("name")+" "+req.Str("on"))
		return helper.Ok(), nil
	})
	if _, err := f.ask("chat_import", "web-2", "file", spoolName); err != nil {
		t.Fatal(err)
	}
	r, err := f.ask("chat_resume", "web-2", "session", "s1")
	if err == nil {
		t.Fatal("a conversation id of one letter", r)
	}
	// the fixture's conversation is "s1.jsonl": too short an id, so import one with a real id
	spool := filepath.Join(config.ChatSpool, "ffffffffffffffffffffffffffffffff.tgz")
	if err := os.WriteFile(spool, tarGz(t, "-Users-tim-web/11111111-aaaa.jsonl", `{"cwd":"/Users/tim/web"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ask("chat_import", "web-2", "file", "ffffffffffffffffffffffffffffffff.tgz"); err != nil {
		t.Fatal(err)
	}
	r, err = f.ask("chat_resume", "web-2", "session", "11111111-aaaa")
	if err != nil || r["ok"] != true || r["restarted"] != false || len(restarted) != 0 {
		t.Fatal(r, err, restarted)
	}
	got, _ := os.ReadFile(filepath.Join(f.home("pat"), ".config", "tinyguy", "resume", "web-2"))
	if string(got) != "11111111-aaaa\n" {
		t.Fatalf("%q", got)
	}
	// restart, with Remote Control off: the id is kept, nothing restarts, and it says so
	r, err = f.ask("chat_resume", "web-2", "session", "11111111-aaaa", "restart", true)
	if err != nil || r["restarted"] != false || !strings.Contains(r["note"].(string), "Remote Control is off") || len(restarted) != 0 {
		t.Fatal(r, err, restarted)
	}
	// restart, with it on
	os.MkdirAll(filepath.Join(f.home("pat"), ".config", "tinyguy", "rc"), 0o755)
	os.WriteFile(filepath.Join(f.home("pat"), ".config", "tinyguy", "rc", "web-2"), nil, 0o644)
	r, err = f.ask("chat_resume", "web-2", "session", "11111111-aaaa", "restart", true)
	if err != nil || r["restarted"] != true || len(restarted) != 1 || restarted[0] != "rc web-2 restart" {
		t.Fatal(r, err, restarted)
	}
	// a conversation the copy doesn't have, and a copy that isn't there
	if _, err := f.ask("chat_resume", "web-2", "session", "99999999-zzzz"); err == nil || !strings.Contains(err.Error(), "import it first") {
		t.Fatal(err)
	}
	if _, err := f.ask("chat_resume", "nope", "session", "11111111-aaaa"); err == nil {
		t.Fatal("no such copy")
	}
}

// tarGz is a gzipped tar with the one file.
func tarGz(t *testing.T, name, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write([]byte(body))
	tw.Close()
	zw.Close()
	return b.Bytes()
}
