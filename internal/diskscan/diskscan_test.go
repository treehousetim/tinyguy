package diskscan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", n)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func paths(es []Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Path)
	}
	return out
}

func has(es []Entry, p string) bool {
	for _, e := range es {
		if e.Path == p {
			return true
		}
	}
	return false
}

var roomy = Limits{Entries: 1_000_000, Time: time.Minute, Depth: 100}

func TestScanRanksFoldersAndFiles(t *testing.T) {
	root := t.TempDir()
	write(t, root+"/big/a.bin", 1<<20)
	write(t, root+"/big/inner/b.bin", 512<<10)
	write(t, root+"/small/c.txt", 10<<10)
	write(t, root+"/d.bin", 256<<10)
	r, err := Scan(root, nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(r.Files); len(got) != 4 || got[0] != root+"/big/a.bin" || got[1] != root+"/big/inner/b.bin" || got[2] != root+"/d.bin" {
		t.Errorf("files %v", got)
	}
	if got := paths(r.Dirs); len(got) != 3 || got[0] != root+"/big" || got[1] != root+"/big/inner" || got[2] != root+"/small" {
		t.Errorf("folders %v", got)
	}
	if r.Dirs[0].Size < r.Files[0].Size+r.Files[1].Size {
		t.Errorf("a folder's size holds what is in it: %+v", r.Dirs[0])
	}
	if r.Partial || r.Entries != 7 || r.Total < r.Dirs[0].Size {
		t.Errorf("%+v", r)
	}
}

func TestScanKeepsTheLargest20(t *testing.T) {
	root := t.TempDir()
	for i := 1; i <= 30; i++ {
		write(t, filepath.Join(root, "d"+strings.Repeat("x", i), "f"), i*8192)
	}
	r, err := Scan(root, nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Files) != Rows || len(r.Dirs) != Rows {
		t.Fatalf("%d files %d folders", len(r.Files), len(r.Dirs))
	}
	if r.Files[0].Path != filepath.Join(root, "d"+strings.Repeat("x", 30), "f") {
		t.Errorf("largest %s", r.Files[0].Path)
	}
	for i := 1; i < Rows; i++ {
		if r.Files[i].Size > r.Files[i-1].Size {
			t.Errorf("not in order at %d", i)
		}
	}
	if has(r.Files, filepath.Join(root, "dx", "f")) {
		t.Error("the smallest is listed")
	}
}

func TestScanDoesNotFollowLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, outside+"/huge.bin", 2<<20)
	write(t, root+"/mine.txt", 4096)
	if err := os.Symlink(outside, root+"/elsewhere"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside+"/huge.bin", root+"/huge-link"); err != nil {
		t.Fatal(err)
	}
	r, err := Scan(root, nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range append(r.Files, r.Dirs...) {
		if strings.Contains(e.Path, "elsewhere") || strings.Contains(e.Path, "huge") {
			t.Errorf("followed a link: %s", e.Path)
		}
	}
	if r.Total >= 2<<20 {
		t.Errorf("total %d counts the link's target", r.Total)
	}
	// The root itself a link: refused.
	if _, err := Scan(root+"/elsewhere", nil, roomy); err == nil {
		t.Error("scanned through a link")
	}
}

func TestScanCountsAHardLinkOnce(t *testing.T) {
	root := t.TempDir()
	write(t, root+"/a/one.bin", 1<<20)
	if err := os.MkdirAll(root+"/b", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(root+"/a/one.bin", root+"/b/two.bin"); err != nil {
		t.Fatal(err)
	}
	r, err := Scan(root, nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Files) != 1 || r.Total >= 2<<20 {
		t.Errorf("files %v total %d", paths(r.Files), r.Total)
	}
}

func TestScanStopsAtTheEntryLimit(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 50; i++ {
		write(t, filepath.Join(root, "f"+strings.Repeat("x", i)), 10)
	}
	r, err := Scan(root, nil, Limits{Entries: 20, Time: time.Minute, Depth: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Partial || r.Stopped != "entries" || r.Entries != 20 {
		t.Errorf("%+v", r)
	}
}

func TestScanStopsAtTheTimeLimit(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 1100; i++ { // the clock is checked every 1024 entries
		write(t, filepath.Join(root, "f"+time.Duration(i).String()), 1)
	}
	r, err := Scan(root, nil, Limits{Entries: 1_000_000, Time: -time.Second, Depth: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Partial || r.Stopped != "time" {
		t.Errorf("%+v", r)
	}
}

func TestScanSkipsFoldersAndDepth(t *testing.T) {
	root := t.TempDir()
	write(t, root+"/proc/x.bin", 1<<20)
	write(t, root+"/keep/deep/deeper/y.bin", 1<<20)
	r, err := Scan(root, []string{root + "/proc"}, Limits{Entries: 1000, Time: time.Minute, Depth: 2})
	if err != nil {
		t.Fatal(err)
	}
	if has(r.Dirs, root+"/proc") || has(r.Files, root+"/proc/x.bin") {
		t.Error("entered a skipped folder")
	}
	if has(r.Files, root+"/keep/deep/deeper/y.bin") || r.Unreadable != 1 {
		t.Errorf("went past the depth limit: %+v", r)
	}
}

func TestScanCountsUnreadableFolders(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	root := t.TempDir()
	write(t, root+"/locked/x.bin", 1<<20)
	os.Chmod(root+"/locked", 0)
	defer os.Chmod(root+"/locked", 0o755)
	r, err := Scan(root, nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	if r.Unreadable != 1 || has(r.Files, root+"/locked/x.bin") {
		t.Errorf("%+v", r)
	}
}

func TestRunRefusesARelativeFolder(t *testing.T) {
	if _, err := Run("home/pat", nil); err == nil {
		t.Error("ran on a relative folder")
	}
}
