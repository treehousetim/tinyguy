package changes

// Staging, unstaging and discarding: whole files, or lines of a diff the person saw.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/copygit"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

const changedSince = "the file has changed since this was shown: look at it again"

// Files stages, unstages or discards every change of paths.
func Files(copy, action string, paths []string) error {
	if len(paths) == 0 {
		return refused("choose a file first")
	}
	for _, p := range paths {
		if err := checkPath(p); err != nil {
			return err
		}
	}
	paths, err := conflicts(copy, action, paths)
	if err != nil {
		return err
	}
	if action == "stage" && len(paths) == 1 && paths[0] == "." {
		_, err := copygit.StageAll(copy)
		return err
	}
	if err := possible(copy, action, paths); err != nil {
		return err
	}
	// in parts: a command line has a longest length
	for len(paths) > 0 {
		n := min(len(paths), 200)
		if err := someFiles(copy, action, paths[:n]); err != nil {
			return err
		}
		paths = paths[n:]
	}
	return nil
}

// conflicts leaves the files with a merge conflict out of an unstage of everything, and
// refuses to stage one that still has the marks of its conflict or to discard one.
func conflicts(copy, action string, paths []string) ([]string, error) {
	fs, err := files(copy)
	if err != nil {
		return nil, err
	}
	all, some := len(paths) == 1 && paths[0] == ".", false
	var staged []string
	for _, f := range fs {
		if f.X != "" {
			staged = append(staged, f.Path)
		}
		if !f.Conflict {
			continue
		}
		some = true
		if !all && !slices.Contains(paths, f.Path) {
			continue
		}
		switch {
		case action == "discard":
			return nil, refused(f.Path + " has a merge conflict: fix it and stage it")
		case action == "stage" && marked(filepath.Join(copy, f.Path)):
			return nil, refused(f.Path + " still has the marks of its merge conflict (<<<<<<<): fix it first")
		case action == "unstage" && !all:
			return nil, refused(f.Path + " has a merge conflict: nothing of it is staged")
		}
	}
	if action == "unstage" && all && some {
		return staged, nil
	}
	return paths, nil
}

// possible refuses what git would do nothing about, or would lose other files over: a
// repository inside the copy, and discarding a file whose place something else has taken.
func possible(copy, action string, paths []string) error {
	if action == "unstage" {
		return nil
	}
	for _, p := range paths {
		if strings.HasSuffix(p, "/") {
			return refused(strings.TrimSuffix(p, "/") + " is a repository of its own: its files can't be " + action + "d here")
		}
	}
	if action != "discard" {
		return nil
	}
	for part := range slices.Chunk(paths, 200) {
		b, err := git(copy, append([]string{"ls-files", "--stage", "-z", "--"}, part...)...)
		if err != nil {
			return err
		}
		for _, e := range fields(b) {
			if _, p, ok := strings.Cut(e, "\t"); ok && strings.HasPrefix(e, "160000 ") {
				return refused(p + " is a repository of its own: its files can't be discarded here")
			}
		}
	}
	for _, p := range paths {
		if at := instead(copy, p); at != "" {
			return refused(p + " can't be put back while " + at + " is in its place: move or remove that first")
		}
	}
	return nil
}

// instead is what has taken the place of the file p: a folder of its name, or a file or
// link where one of its folders was. "" for nothing.
func instead(copy, p string) string {
	for i, c := range p {
		if c != '/' {
			continue
		}
		if st, err := os.Lstat(filepath.Join(copy, p[:i])); err != nil {
			return ""
		} else if !st.IsDir() {
			return p[:i]
		}
	}
	if st, err := os.Lstat(filepath.Join(copy, p)); err == nil && st.IsDir() {
		return "the folder " + p
	}
	return ""
}

// marked reports whether a file has the lines git marks a conflict with.
func marked(path string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	b = append([]byte("\n"), b...)
	return bytes.Contains(b, []byte("\n<<<<<<< ")) && bytes.Contains(b, []byte("\n>>>>>>> "))
}

func someFiles(copy, action string, paths []string) error {
	run := func(args []string, paths []string) error {
		if len(paths) == 0 {
			return nil
		}
		_, err := git(copy, append(append(args, "--"), paths...)...)
		return err
	}
	switch action {
	case "stage":
		return run([]string{"add", "--all"}, paths)
	case "unstage":
		if cleanup.HasCommit(copy, "HEAD") {
			return run([]string{"reset", "--quiet", "HEAD"}, paths)
		}
		return run([]string{"rm", "--cached", "--force", "--quiet", "-r"}, paths)
	}
	var tracked, new, added []string
	for _, p := range paths {
		u, err := untracked(copy, p)
		if err != nil {
			return err
		}
		if !u {
			if u, err = onlyNamed(copy, p); err != nil {
				return err
			}
			if u {
				added = append(added, p)
			}
		}
		if u {
			new = append(new, p)
		} else {
			tracked = append(tracked, p)
		}
	}
	if err := run([]string{"restore", "--worktree"}, tracked); err != nil {
		return err
	}
	if err := run([]string{"rm", "--cached", "--force", "--quiet"}, added); err != nil {
		return err
	}
	return run([]string{"clean", "--force", "--quiet"}, new)
}

// onlyNamed reports whether git has been told of the file (git add -N) but has nothing of
// what is in it.
func onlyNamed(copy, path string) (bool, error) {
	b, err := git(copy, "diff", "--name-only", "--no-renames", "--diff-filter=A", "-z", "--", path)
	return err == nil && slices.Contains(fields(b), path), err
}

// Lines stages, unstages or discards the lines of o's diff at o.Lines.
func Lines(copy, action string, o Order) error {
	want := "unstaged"
	if action == "unstage" {
		want = "staged"
	}
	if o.Kind != want || o.Space {
		return refused("these lines can't be " + action + "d here")
	}
	b, err := diff(copy, o.Ask)
	if err != nil {
		return err
	}
	if digest(b) != o.Digest {
		return refused(changedSince)
	}
	chosen := map[int]bool{}
	for _, n := range o.Lines {
		chosen[n] = true
	}
	p, err := Patch(b, chosen, action != "stage")
	if err != nil {
		return err
	}
	if action == "discard" {
		new, err := untracked(copy, o.Path)
		if err != nil {
			return err
		}
		if !new {
			if new, err = onlyNamed(copy, o.Path); err != nil {
				return err
			}
		}
		if new && bytes.Contains(p, []byte("\n+++ /dev/null\n")) {
			return Files(copy, action, []string{o.Path})
		}
	}
	args := []string{"apply", "--whitespace=nowarn", "--unidiff-zero"}
	if action != "discard" {
		args = append(args, "--cached")
	}
	if action != "stage" {
		args = append(args, "--reverse")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := cleanup.GitCmd(ctx, copy, nil, append(args, "-")...)
	cmd.Stdin = bytes.NewReader(p)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return refused("git apply: " + pystr.Tail(text(out), 300))
	}
	return nil
}

var hunkRE = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// Patch is the diff d (of one file) with only the chosen changed lines (places in d). The
// other changed lines stay as the side the patch is applied to has them: reverse, the
// patch is applied backwards.
func Patch(d []byte, chosen map[int]bool, reverse bool) ([]byte, error) {
	lines := bytes.SplitAfter(d, []byte("\n"))
	if len(lines) > 0 && len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	first := 0
	for first < len(lines) && !bytes.HasPrefix(lines[first], []byte("@@ ")) {
		first++
	}
	if first == len(lines) {
		return nil, refused("this file has no lines to choose: take the whole file")
	}
	// unchosen lines the side applied to has become context; the others are left out
	keep, drop := byte('-'), byte('+')
	if reverse {
		keep, drop = '+', '-'
	}
	var body bytes.Buffer
	picked, kept, offset := 0, 0, 0
	for i := first; i < len(lines); {
		m := hunkRE.FindSubmatch(lines[i])
		if m == nil {
			return nil, refused("this diff doesn't read")
		}
		oldAt, _ := strconv.Atoi(string(m[1]))
		newAt, _ := strconv.Atoi(string(m[3]))
		oldWas, newWas := size(m[2]), size(m[4])
		var hunk bytes.Buffer
		old, new, some := 0, 0, 0
		oldEnds, newEnds := false, false // that side's last line, without a line end, is written
		for i++; i < len(lines) && !bytes.HasPrefix(lines[i], []byte("@@ ")); i++ {
			l := lines[i]
			c := l[0]
			if bytes.HasPrefix(l, []byte("diff --git ")) { // a file that became a link, or the other way
				return nil, refused("this is another kind of file than before: take the whole file")
			}
			if c == '\\' {
				continue
			}
			switch {
			case (c == '+' || c == '-') && chosen[i]:
				some++
			case c == keep:
				c = ' '
				kept++
			case c == drop:
				continue
			}
			if (c != '+' && oldEnds) || (c != '-' && newEnds) {
				return nil, refused("the file's last line has no line end: choose the lines at its end together")
			}
			hunk.WriteByte(c)
			hunk.Write(l[1:])
			ends := i+1 < len(lines) && lines[i+1][0] == '\\'
			if ends {
				hunk.Write(lines[i+1])
			}
			if c != '+' {
				old++
				oldEnds = ends
			}
			if c != '-' {
				new++
				newEnds = ends
			}
		}
		if some == 0 {
			continue
		}
		picked += some
		// a side without lines names the line before it
		if reverse {
			if newWas > 0 && new == 0 {
				newAt--
			} else if newWas == 0 && new > 0 {
				newAt++
			}
			oldAt = newAt - offset
			oldAt += zero(new) - zero(old)
		} else {
			if oldWas > 0 && old == 0 {
				oldAt--
			} else if oldWas == 0 && old > 0 {
				oldAt++
			}
			newAt = oldAt + offset + zero(old) - zero(new)
		}
		offset += new - old
		fmt.Fprintf(&body, "@@ -%d,%d +%d,%d @@\n", oldAt, old, newAt, new)
		body.Write(hunk.Bytes())
	}
	if picked == 0 {
		return nil, refused("choose changed lines first")
	}
	return append(header(lines[:first], kept > 0, reverse), body.Bytes()...), nil
}

func zero(n int) int {
	if n == 0 {
		return 1
	}
	return 0
}

func size(b []byte) int {
	if len(b) == 0 {
		return 1
	}
	n, _ := strconv.Atoi(string(b))
	return n
}

// header is the diff's first lines for a patch of some of it: without the blob names and a
// change of mode; and, when lines are kept, the file being made (or deleted) is there on
// both sides.
func header(lines [][]byte, kept, reverse bool) []byte {
	var from, to []byte
	for _, l := range lines {
		if bytes.HasPrefix(l, []byte("--- ")) {
			from = l
		} else if bytes.HasPrefix(l, []byte("+++ ")) {
			to = l
		}
	}
	none := []byte("/dev/null\n")
	made, gone := bytes.HasSuffix(from, none), bytes.HasSuffix(to, none)
	if kept && made && reverse {
		from = side(to, "--- ", "a/")
		made = false
	}
	if kept && gone && !reverse {
		to = side(from, "+++ ", "b/")
		gone = false
	}
	var out bytes.Buffer
	for _, l := range lines {
		s := string(l)
		switch {
		case strings.HasPrefix(s, "diff --git "), made && strings.HasPrefix(s, "new file mode "),
			gone && strings.HasPrefix(s, "deleted file mode "):
			out.Write(l)
		}
	}
	out.Write(from)
	out.Write(to)
	return out.Bytes()
}

// side is a "--- a/x" or "+++ b/x" line (its path quoted or not) as the other side's.
func side(line []byte, mark, prefix string) []byte {
	path := string(line[4:])
	if strings.HasPrefix(path, `"`) {
		return []byte(mark + `"` + prefix + path[3:])
	}
	return []byte(mark + prefix + path[2:])
}
