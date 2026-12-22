package cleanup

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Worktree is one of a copy's git worktrees with work that removing the copy would lose: its
// changed files, and commits on its detached HEAD that are on no branch and no remote (a
// branch's commits are counted with the copy's branches, which its worktrees share).
type Worktree struct {
	Path    string `json:"path"`
	Working int    `json:"working"`
	Commits int    `json:"commits"`
	Files   []File `json:"files,omitempty"` // DetailsOf: the changed files
}

// worktreeFolders is the folders of the copy's git worktrees that are there, wherever they
// are: git status in the copy doesn't show one in an ignored folder or outside the copy.
func worktreeFolders(copy string) []string {
	kept := filepath.Join(copy, ".git", "worktrees")
	entries, err := os.ReadDir(kept)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		own := filepath.Join(kept, e.Name())
		at := pystr.Strip(readText(filepath.Join(own, "gitdir"), 10_000)) // its .git file
		if at == "" {
			continue
		}
		if !filepath.IsAbs(at) { // git's worktree.useRelativePaths
			at = filepath.Join(own, at)
		}
		// Another repository may be at that path since: its .git file must name this entry.
		back, ok := strings.CutPrefix(pystr.Strip(readText(at, 10_000)), "gitdir:")
		if !ok {
			continue
		}
		back = pystr.Strip(back)
		if !filepath.IsAbs(back) {
			back = filepath.Join(filepath.Dir(at), back)
		}
		if sameFolder(back, own) {
			out = append(out, filepath.Dir(at))
		}
	}
	return out
}

func sameFolder(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// worktreesWithWork is the copy's worktrees that have work in them.
func worktreesWithWork(copy string) ([]Worktree, error) {
	var out []Worktree
	for _, at := range worktreeFolders(copy) {
		st, err := Status(at)
		if err != nil {
			return nil, err
		}
		w := Worktree{Path: at, Working: len(st)}
		if detached(at) {
			if w.Commits, err = Unpushed(at, "HEAD", "--branches"); err != nil {
				return nil, err
			}
		}
		if w.Working != 0 || w.Commits != 0 {
			out = append(out, w)
		}
	}
	return out, nil
}
