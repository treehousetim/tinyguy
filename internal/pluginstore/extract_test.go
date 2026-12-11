package pluginstore

import (
	"archive/tar"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

// ExtractTests (tests/test_plugins.py). The sources' tests (StoreTests) go through the
// root helper: internal/helper/pluginops.

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	plugins.State = filepath.Join(testenv.Root, "plugins.json")
	plugins.Root = filepath.Join(testenv.Root, "opt")
	plugins.Cache = filepath.Join(testenv.Root, "cache")
	code := m.Run()
	done()
	os.Exit(code)
}

type member struct {
	name, kind string
	data       string
	mode       int64
}

// tarOf is a tar: (name, kind, data or link target[, mode]).
func tarOf(members ...member) *bytes.Buffer {
	var buf bytes.Buffer
	t := tar.NewWriter(&buf)
	for _, m := range members {
		h := &tar.Header{Name: m.name, Mode: 0o644}
		if m.mode != 0 {
			h.Mode = m.mode
		}
		switch m.kind {
		case "file":
			h.Typeflag, h.Size = tar.TypeReg, int64(len(m.data))
			t.WriteHeader(h)
			t.Write([]byte(m.data))
			continue
		case "dir":
			h.Typeflag = tar.TypeDir
		case "sym":
			h.Typeflag, h.Linkname = tar.TypeSymlink, m.data
		case "link":
			h.Typeflag, h.Linkname = tar.TypeLink, m.data
		case "dev":
			h.Typeflag = tar.TypeChar
		case "fifo":
			h.Typeflag = tar.TypeFifo
		}
		t.WriteHeader(h)
	}
	t.Close()
	return &buf
}

func mode(t *testing.T, p string) os.FileMode {
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestExtractPlainFilesAndFolders(t *testing.T) {
	d := t.TempDir()
	buf := tarOf(member{"p/", "dir", "", 0}, member{"p/bin/", "dir", "", 0}, member{"p/bin/x", "file", "#!/bin/sh\n", 0o775},
		member{"p/a.txt", "file", "a", 0o666})
	got, err := Extract(buf, "p", filepath.Join(d, "out"))
	if err != nil || !reflect.DeepEqual(got, []string{"bin/x", "a.txt"}) {
		t.Fatal(got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "out", "a.txt")); string(b) != "a" {
		t.Fatal(string(b))
	}
	if mode(t, filepath.Join(d, "out", "a.txt")) != 0o644 || mode(t, filepath.Join(d, "out", "bin", "x")) != 0o755 ||
		mode(t, filepath.Join(d, "out", "bin")) != 0o755 {
		t.Fatal("modes")
	}
}

func TestExtractRefused(t *testing.T) {
	d := t.TempDir()
	cases := map[string][]member{
		"parent":           {{"p/../evil", "file", "x", 0}},
		"deep parent":      {{"p/a/../../evil", "file", "x", 0}},
		"absolute":         {{"/etc/evil", "file", "x", 0}},
		"another folder":   {{"q/x", "file", "x", 0}},
		"symlink":          {{"p/link", "sym", "/etc/passwd", 0}},
		"relative symlink": {{"p/link", "sym", "../outside", 0}},
		"hard link":        {{"p/a", "file", "x", 0}, {"p/b", "link", "p/a", 0}},
		"device":           {{"p/dev", "dev", "", 0}},
		"fifo":             {{"p/fifo", "fifo", "", 0}},
		"dot part":         {{"p/./x", "file", "x", 0}},
		"file then folder": {{"p/a", "file", "x", 0}, {"p/a/b", "file", "y", 0}},
	}
	i := 0
	for why, members := range cases {
		i++
		dest := filepath.Join(d, fmt.Sprintf("out-%d", i))
		if _, err := Extract(tarOf(members...), "p", dest); err == nil {
			t.Errorf("%s: not refused", why)
		}
	}
	if _, err := os.Lstat(filepath.Join(d, "outside")); err == nil {
		t.Fatal("outside")
	}
	if _, err := os.Lstat("/etc/evil"); err == nil {
		t.Fatal("/etc/evil")
	}
}

func TestExtractSizeLimits(t *testing.T) {
	d := t.TempDir()
	old := MaxFile
	MaxFile = 10
	_, err := Extract(tarOf(member{"p/big", "file", strings.Repeat("x", 11), 0}), "p", filepath.Join(d, "big"))
	MaxFile = old
	if err == nil || !strings.Contains(err.Error(), "too many or too large") {
		t.Fatal(err)
	}
	oldN := MaxFiles
	MaxFiles = 1
	_, err = Extract(tarOf(member{"p/a", "file", "x", 0}, member{"p/b", "file", "y", 0}), "p", filepath.Join(d, "many"))
	MaxFiles = oldN
	if !plugins.IsError(err) {
		t.Fatal(err)
	}
}

func TestMemberRel(t *testing.T) {
	for name, want := range map[string]string{"p": "", "p/": "", "p/a/b.txt": "a/b.txt", "p/.github/x": ".github/x"} {
		got, err := memberRel(name, "p")
		if err != nil || got != want {
			t.Error(name, got, err)
		}
	}
	deep := "p/" + strings.Repeat("a/", MaxDepth) + "x"
	if _, err := memberRel(deep, "p"); err == nil {
		t.Fatal("too deep")
	}
}

func TestCacheDir(t *testing.T) {
	got := CacheDir("https://github.com/treehousetim/tinyguy-plugins", "/c")
	// the Python's hashlib.sha256(url.encode()).hexdigest()[:16]
	if got != "/c/09f64e272397e683" {
		t.Fatal(got)
	}
}
