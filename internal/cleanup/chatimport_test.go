package cleanup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type tarFile struct {
	name, body string
	typ        byte
	link       string
	mod        time.Time
}

func makeArchive(t *testing.T, files []tarFile) string {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for _, f := range files {
		typ := f.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: f.name, Typeflag: typ, Mode: 0o644, Size: int64(len(f.body)), Linkname: f.link, ModTime: f.mod}
		if typ == tar.TypeDir {
			h.Size, h.Mode = 0, 0o755
		}
		if typ == tar.TypeSymlink {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			tw.Write([]byte(f.body))
		}
	}
	tw.Close()
	zw.Close()
	p := filepath.Join(t.TempDir(), "a.tgz")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func chatHome(t *testing.T) string {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "projects", "web-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	return home
}

const oldTop = "-Users-tim-dev-web"

func sessionLines(cwds ...string) string {
	var s strings.Builder
	for _, c := range cwds {
		s.WriteString(`{"type":"user","cwd":"` + c + `","message":"hi \"x\" ` + c + `"}` + "\n")
	}
	return s.String()
}

func TestChatImportMovesConversationsAndTheirFolder(t *testing.T) {
	home := chatHome(t)
	a := makeArchive(t, []tarFile{
		{name: oldTop + "/", typ: tar.TypeDir},
		{name: oldTop + "/aaa.jsonl", body: sessionLines("/Users/tim/dev/web", "/Users/tim/dev/web/sub", "/Users/tim/dev/web-other")},
		{name: oldTop + "/aaa/subagents/agent-1.jsonl", body: sessionLines("/Users/tim/dev/web")},
		{name: oldTop + "/memory/MEMORY.md", body: "notes"},
		{name: oldTop + "/link", typ: tar.TypeSymlink, link: "/etc/passwd"},
		{name: oldTop + "/._aaa.jsonl", body: "apple double"},
	})
	res, err := UChatImport(home, "web-2", a)
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	folder := filepath.Join(home, ".claude", "projects", claudeFolder(filepath.Join(home, "projects", "web-2")))
	if res.Folder != folder || res.Sessions != 1 || res.Files != 3 {
		t.Fatalf("%+v", res)
	}
	b, _ := os.ReadFile(filepath.Join(folder, "aaa.jsonl"))
	to := filepath.Join(home, "projects", "web-2")
	for _, want := range []string{`"cwd":"` + to + `"`, `"cwd":"` + to + `/sub"`, `"cwd":"/Users/tim/dev/web-other"`, `hi \"x\" /Users/tim/dev/web"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in\n%s", want, b)
		}
	}
	if _, err := os.Stat(filepath.Join(folder, "aaa", "subagents", "agent-1.jsonl")); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(filepath.Join(folder, "link")); err == nil {
		t.Error("a link was unpacked")
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "1 entries") {
		t.Errorf("notes: %v", res.Notes)
	}
	left, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", ".import-*"))
	if len(left) != 0 {
		t.Errorf("staging left: %v", left)
	}
}

func TestChatImportRefuses(t *testing.T) {
	good := []tarFile{{name: oldTop + "/aaa.jsonl", body: sessionLines("/Users/tim/dev/web")}}
	for name, c := range map[string]struct {
		files []tarFile
		want  string
	}{
		"traversal":  {[]tarFile{{name: oldTop + "/../x.jsonl", body: "x"}}, "leaves its folder"},
		"two":        {[]tarFile{{name: "a/x.jsonl", body: "x"}, {name: "b/y.jsonl", body: "y"}}, "more than one folder"},
		"no session": {[]tarFile{{name: oldTop + "/memory/MEMORY.md", body: "x"}}, "no conversations"},
	} {
		t.Run(name, func(t *testing.T) {
			home := chatHome(t)
			res, err := UChatImport(home, "web-2", makeArchive(t, c.files))
			if err != nil || res.OK || !strings.Contains(res.Error, c.want) {
				t.Fatalf("%+v %v", res, err)
			}
		})
	}
	t.Run("not a gzip", func(t *testing.T) {
		home := chatHome(t)
		p := filepath.Join(t.TempDir(), "x")
		os.WriteFile(p, []byte("plain"), 0o600)
		if res, _ := UChatImport(home, "web-2", p); res.OK || !strings.Contains(res.Error, "gzipped tar") {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("no copy", func(t *testing.T) {
		if res, _ := UChatImport(t.TempDir(), "web-2", makeArchive(t, good)); res.OK || !strings.Contains(res.Error, "no ~/projects/web-2") {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("already there", func(t *testing.T) {
		home := chatHome(t)
		a := makeArchive(t, good)
		if res, _ := UChatImport(home, "web-2", a); !res.OK {
			t.Fatalf("%+v", res)
		}
		folder := filepath.Join(home, ".claude", "projects", claudeFolder(filepath.Join(home, "projects", "web-2")))
		before, _ := os.ReadFile(filepath.Join(folder, "aaa.jsonl"))
		res, _ := UChatImport(home, "web-2", a)
		after, _ := os.ReadFile(filepath.Join(folder, "aaa.jsonl"))
		if res.OK || !strings.Contains(res.Error, "aaa.jsonl") || !bytes.Equal(before, after) {
			t.Fatalf("%+v", res)
		}
	})
}

func TestChatImportListsTheConversations(t *testing.T) {
	home := chatHome(t)
	old := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	mk := func(name, body string, mod time.Time) tarFile {
		return tarFile{name: oldTop + "/" + name, body: body, mod: mod}
	}
	a := makeArchive(t, []tarFile{
		mk("11111111-aaaa.jsonl", `{"type":"user","isMeta":true,"message":{"content":"meta"}}`+"\n"+
			`{"type":"user","cwd":"/Users/tim/dev/web","message":{"content":"<command-name>/x</command-name>"}}`+"\n"+
			`{"type":"user","message":{"content":[{"type":"tool_result","content":"x"}]}}`+"\n"+
			`{"type":"user","message":{"content":"  fix the   login\nredirect "}}`+"\n", old),
		mk("22222222-bbbb.jsonl", `{"type":"user","cwd":"/Users/tim/dev/web","message":{"content":[{"type":"text","text":"hello"}]}}`+"\n"+
			`{"type":"custom-title","customTitle":"macbook","sessionId":"x"}`+"\n", old.Add(time.Hour)),
		mk("33333333-cccc.jsonl", `{"type":"assistant","cwd":"/Users/tim/dev/web"}`+"\n", old.Add(-time.Hour)),
	})
	res, err := UChatImport(home, "web-2", a)
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	got := []ChatConversation{}
	for _, c := range res.Conversations {
		got = append(got, c)
	}
	want := []ChatConversation{{"22222222-bbbb", "macbook", old.Add(time.Hour).Unix()},
		{"11111111-aaaa", "fix the login redirect", old.Unix()}, {"33333333-cccc", "", old.Add(-time.Hour).Unix()}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v\nwant %+v", got, want)
	}
}

func TestResumeSet(t *testing.T) {
	home := chatHome(t)
	a := makeArchive(t, []tarFile{{name: oldTop + "/11111111-aaaa.jsonl", body: sessionLines("/Users/tim/dev/web")}})
	if res, _ := UChatImport(home, "web-2", a); !res.OK {
		t.Fatalf("%+v", res)
	}
	res, err := UResumeSet(home, "web-2", "11111111-aaaa")
	file := filepath.Join(home, ".config", "tinyguy", "resume", "web-2")
	if b, rerr := os.ReadFile(file); err != nil || !res.OK || string(b) != "11111111-aaaa\n" {
		t.Fatalf("%+v %v %q %v", res, err, b, rerr)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
	for id, says := range map[string]string{"99999999-zzzz": "no conversation", "../x": "isn't a conversation id", "": "isn't a conversation id"} {
		if res, _ := UResumeSet(home, "web-2", id); res.OK || !strings.Contains(res.Error, says) {
			t.Errorf("%q: %+v", id, res)
		}
	}
	if res, _ := UResumeSet(home, "a/b", "11111111-aaaa"); res.OK {
		t.Fatal("a name with a slash")
	}
}
