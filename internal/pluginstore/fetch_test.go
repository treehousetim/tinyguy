package pluginstore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeGit is a git that writes 2 MB into the folder it was given (clone: its last
// argument; fetch: --git-dir's) and then waits, as a large transfer would.
func fakeGit(t *testing.T) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "git")
	script := `#!/bin/sh
dir=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--git-dir" ]; then dir="$a"; fi
  prev="$a"
done
[ -n "$dir" ] || dir="$a"
mkdir -p "$dir/objects/pack"
head -c 2097152 /dev/zero > "$dir/objects/pack/tmp_pack_x"
exec sleep 30
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	oldBin, oldMax, oldEvery := gitBin, MaxCache, watchEvery
	gitBin, MaxCache, watchEvery = bin, 1024*1024, 20*time.Millisecond
	t.Cleanup(func() { gitBin, MaxCache, watchEvery = oldBin, oldMax, oldEvery })
}

func TestFetchStopsATransferLargerThanMaxCache(t *testing.T) {
	fakeGit(t)
	cache := t.TempDir()
	url := "https://example.com/plugins.git"
	want := url + " is larger than 1 MB; its copy was deleted"

	start := time.Now()
	_, err := Fetch(url, cache) // the first time: a clone
	if err == nil || err.Error() != want {
		t.Fatal(err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("git wasn't stopped during the transfer", time.Since(start))
	}
	es, _ := os.ReadDir(cache)
	for _, e := range es {
		if strings.HasPrefix(e.Name(), ".") || e.Name() == filepath.Base(CacheDir(url, cache)) {
			t.Fatal("the clone was left behind:", e.Name())
		}
	}

	d := CacheDir(url, cache) // a clone there already: a fetch
	os.MkdirAll(d, 0o700)
	os.WriteFile(filepath.Join(d, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	start = time.Now()
	if _, err := Fetch(url, cache); err == nil || err.Error() != want {
		t.Fatal(err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("git wasn't stopped during the transfer", time.Since(start))
	}
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatal("the cache was kept", err)
	}
}
