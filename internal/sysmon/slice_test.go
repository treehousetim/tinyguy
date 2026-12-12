package sysmon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUserSliceRoot(t *testing.T) {
	d := t.TempDir()
	init := filepath.Join(d, "cgroup")
	for _, c := range []struct{ file, want string }{
		{"0::/init.scope\n", "/sys/fs/cgroup/user.slice"},
		{"0::/docker/18b7023f/init.scope\n", "/sys/fs/cgroup/docker/18b7023f/user.slice"},
		{"", "/sys/fs/cgroup/user.slice"},
	} {
		os.WriteFile(init, []byte(c.file), 0o644)
		if got := userSliceRoot("/sys/fs/cgroup", init); got != c.want {
			t.Errorf("%q: got %s, want %s", c.file, got, c.want)
		}
	}
	if got := userSliceRoot("/sys/fs/cgroup", filepath.Join(d, "missing")); got != "/sys/fs/cgroup/user.slice" {
		t.Errorf("no file: got %s", got)
	}
}
