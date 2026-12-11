package groups

// The functions other sections call (PORT.md, "Cross-section API").

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

// GroupSlug is group_slug: a label as a group's folder name ("group" when nothing is left).
func GroupSlug(label string) string {
	s := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(label), "-"), "-")
	s = strings.Trim(pystr.Head(s, 40), "-")
	if s == "" {
		return "group"
	}
	return s
}

// OnDisk is _on_disk: which of base, base-2 ... base-40 are already something in their
// ~/projects (as they see it), apart from keep: lists.FreeName doesn't pick those.
func OnDisk(h *helper.Helper, u *users.User, base, keep string) ([]string, error) {
	if h.DryRun {
		return []string{}, nil
	}
	names := []string{base}
	for i := 2; i <= 40; i++ {
		names = append(names, base+"-"+strconv.Itoa(i))
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(names))
	for i, n := range names {
		paths[i] = filepath.Join(home, "projects", n)
	}
	kinds, err := h.Kinds(u.Unix, paths)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for i, k := range kinds {
		if i < len(names) && k != "" && names[i] != keep {
			out = append(out, names[i])
		}
	}
	return out, nil
}
