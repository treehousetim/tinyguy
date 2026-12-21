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
