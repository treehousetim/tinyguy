package sysmon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSliceMemoryHighAndStalled(t *testing.T) {
	root := t.TempDir()
	d := filepath.Join(root, "user-1002.slice")
	os.MkdirAll(d, 0o755)
	if _, ok := SliceMemoryHigh(root, 1002); ok {
		t.Fatal("no file")
	}
	if _, ok := SliceStalled(root, 1002); ok {
		t.Fatal("no file")
	}
	os.WriteFile(filepath.Join(d, "memory.high"), []byte("max\n"), 0o644)
	if _, ok := SliceMemoryHigh(root, 1002); ok {
		t.Fatal("max")
	}
	os.WriteFile(filepath.Join(d, "memory.high"), []byte("8589934592\n"), 0o644)
	if n, ok := SliceMemoryHigh(root, 1002); !ok || n != 8589934592 {
		t.Fatal(n, ok)
	}
	os.WriteFile(filepath.Join(d, "memory.pressure"), []byte("some avg10=99.00 avg60=98.50 avg300=97.00 total=1\n"+
		"full avg10=96.00 avg60=95.25 avg300=94.00 total=1\n"), 0o644)
	if pct, ok := SliceStalled(root, 1002); !ok || pct != 95.25 {
		t.Fatal(pct, ok)
	}
}

func TestSliceProcs(t *testing.T) {
	f, now, calls := newFakeProc(t), time.Unix(1_700_000_000, 0), 0
	slice := "/user.slice/user-4242.slice/user@4242.service/app.slice/"
	f.add(10, "node", 0, 500, 1, slice+"run.scope", "node\x00--test\x00")
	f.add(11, "node", 0, 600, 1, "/user.slice/user-4243.slice/session-1.scope", "node\x00")
	f.add(12, "sshd", 0, 100, 1, "/system.slice/ssh.service", "sshd\x00")
	os.WriteFile(filepath.Join(f.proc, "10", "status"), []byte("Name:\tnode\nVmRSS:\t   9000 kB\nRssAnon:\t    2048 kB\nVmSwap:\t    1024 kB\n"), 0o644)
	os.Symlink("/home/pat/projects/web", filepath.Join(f.proc, "10", "cwd"))
	r := f.reader(&now, &calls)
	got := r.SliceProcs(4242)
	if len(got) != 1 {
		t.Fatal(got)
	}
	p := got[0]
	if p.PID != 10 || p.Comm != "node" || fmt.Sprint(p.Args) != "[node --test]" || p.Start != 500 || p.Mem != 3<<20 ||
		p.Cwd != "/home/pat/projects/web" {
		t.Fatalf("%+v", p)
	}
	if s, ok := r.Started(10); !ok || s != 500 {
		t.Fatal(s, ok)
	}
	if _, ok := r.Started(99); ok {
		t.Fatal("no such process")
	}
}
