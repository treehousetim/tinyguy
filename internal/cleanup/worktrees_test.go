package cleanup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkInAWorktreeBlocks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, at := range map[string]string{"ignored": "ignored/wt", "outside": "../elsewhere"} {
		t.Run(name, func(t *testing.T) {
			c := PushedClone(t, filepath.Join(root, name), "web", nil)
			wt := filepath.Join(c, at)
			gitT(t, c, "worktree", "add", "-q", "--detach", wt)
			if b, err := BlockersOf(c); err != nil || b.Blocked {
				t.Fatalf("a clean worktree: %+v %v", b, err)
			}

			write(t, filepath.Join(wt, "README.md"), "changed\n")
			write(t, filepath.Join(wt, "more.txt"), "untracked\n")
			d, err := DetailsOf(c)
			if err != nil || !d.Blocked || d.Working.Count != 0 || len(d.Worktrees) != 1 {
				t.Fatalf("changed files: %+v %v", d, err)
			}
			if x := d.Worktrees[0]; x.Path != wt || x.Working != 2 || len(x.Files) != 2 || x.Commits != 0 {
				t.Fatalf("changed files: %+v", x)
			}

			gitT(t, wt, "add", "-A")
			gitT(t, wt, "commit", "-qm", "on no branch")
			b, err := BlockersOf(c)
			if err != nil || !b.Blocked || len(b.Worktrees) != 1 || b.Worktrees[0].Commits != 1 || b.Worktrees[0].Working != 0 {
				t.Fatalf("a commit on its detached HEAD: %+v %v", b, err)
			}

			// Another repository at the path is not this copy's worktree.
			os.RemoveAll(wt)
			gitT(t, c, "init", "-q", wt)
			write(t, filepath.Join(wt, "theirs.txt"), "x\n")
			if got := worktreeFolders(c); len(got) != 0 {
				t.Fatalf("another repository: %v", got)
			}
		})
	}
}
