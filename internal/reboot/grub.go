package reboot

import (
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// ------------------------------------------------------------------ kernels

var kernelRE = regexp.MustCompile(`^[0-9][A-Za-z0-9.+_~-]{0,100}$`)
var versionSplit = regexp.MustCompile(`[.+~_-]`)

// compareVersions orders kernel releases: 6.12.99+deb13-amd64 before 6.12.118+deb13-amd64.
// Each part is a number or a word; numbers sort before words at the same place (reboot.py's
// version_key, compared as Python compares its tuples).
func compareVersions(a, b string) int {
	pa, pb := versionSplit.Split(a, -1), versionSplit.Split(b, -1)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if c := comparePart(pa[i], pb[i]); c != 0 {
			return c
		}
	}
	return len(pa) - len(pb)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func comparePart(x, y string) int {
	dx, dy := isDigits(x), isDigits(y)
	switch {
	case dx && dy:
		nx, ex := strconv.ParseUint(x, 10, 64)
		ny, ey := strconv.ParseUint(y, 10, 64)
		if ex == nil && ey == nil {
			switch {
			case nx < ny:
				return -1
			case nx > ny:
				return 1
			}
			return 0
		}
		x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0") // longer than 64 bits
		if len(x) != len(y) {
			return len(x) - len(y)
		}
		return strings.Compare(x, y)
	case dx:
		return -1
	case dy:
		return 1
	}
	return strings.Compare(x, y)
}

// InstalledKernels is the kernels in /boot (vmlinuz-<release>), oldest first.
func InstalledKernels(w Where) []string {
	entries, err := os.ReadDir(w.Boot)
	if err != nil {
		return []string{}
	}
	out := []string{}
	for _, e := range entries {
		if n, ok := strings.CutPrefix(e.Name(), "vmlinuz-"); ok && kernelRE.MatchString(n) {
			out = append(out, n)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return compareVersions(out[i], out[j]) < 0 })
	return out
}

// WaitingKernel is the newest installed kernel when it is newer than the running one, else "".
func WaitingKernel(running string, kernels []string) string {
	if len(kernels) > 0 && compareVersions(kernels[len(kernels)-1], running) > 0 {
		return kernels[len(kernels)-1]
	}
	return ""
}

// ------------------------------------------------------------------ GRUB's menu

// Entry is one menu entry of grub.cfg.
type Entry struct {
	Path     string // what grub-reboot and grub-set-default take: "<submenu id>><entry id>"
	Title    string
	Kernel   string // the release its linux line boots ("" when none)
	Recovery bool
}

var (
	menuRE  = regexp.MustCompile(`^\s*(menuentry|submenu)\s+(?:'([^']*)'|"([^"]*)")`)
	idRE    = regexp.MustCompile(`\$menuentry_id_option\s+(?:'([^']*)'|"([^"]*)")`)
	linuxRE = regexp.MustCompile(`^\s*linux(?:efi|16)?\s+(\S+)`)
)

// either is the first of two alternative groups that took part in the match.
func either(s string, m []int, g1, g2 int) string {
	if m[2*g1] >= 0 {
		return s[m[2*g1]:m[2*g1+1]]
	}
	if m[2*g2] >= 0 {
		return s[m[2*g2]:m[2*g2+1]]
	}
	return ""
}

type block struct {
	kind, id, title, kernel string
}

// ParseGrubCfg is the menu entries of a grub.cfg (as update-grub writes it), each with the
// id path GRUB's commands take (submenu ids, then the entry's, joined by ">") and the
// kernel its linux line boots.
func ParseGrubCfg(text string) []Entry {
	out := []Entry{}
	var stack []*block // open blocks
	for _, line := range pystr.SplitLines(text, false) {
		bare := pystr.Strip(line)
		if bare == "" || strings.HasPrefix(bare, "#") {
			continue
		}
		if m := menuRE.FindStringSubmatchIndex(line); m != nil && strings.HasSuffix(bare, "{") {
			b := &block{kind: line[m[2]:m[3]], title: either(line, m, 2, 3)}
			if im := idRE.FindStringSubmatchIndex(line); im != nil {
				b.id = either(line, im, 1, 2)
			}
			stack = append(stack, b)
			continue
		}
		if strings.HasSuffix(bare, "{") { // if / function blocks
			stack = append(stack, &block{kind: "block"})
			continue
		}
		if strings.HasPrefix(bare, "}") {
			if len(stack) == 0 {
				continue
			}
			b := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if b.kind == "menuentry" {
				var ids []string
				for _, x := range stack {
					if x.kind == "submenu" {
						ids = append(ids, orStr(x.id, x.title))
					}
				}
				ids = append(ids, orStr(b.id, b.title))
				out = append(out, Entry{strings.Join(ids, ">"), b.title, b.kernel,
					strings.Contains(b.id, "recovery") || strings.Contains(b.title, "(recovery mode)")})
			}
			continue
		}
		if lm := linuxRE.FindStringSubmatch(line); lm != nil {
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].kind == "menuentry" {
					name := lm[1][strings.LastIndex(lm[1], "/")+1:]
					if k, ok := strings.CutPrefix(name, "vmlinuz-"); ok {
						stack[i].kernel = k
					}
					break
				}
			}
		}
	}
	return out
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// EntryFor is the id path of kernel's normal (not recovery) entry: its own entry (in
// Advanced options, or the menu's top level without a submenu) before the menu's first
// "simple" entry, which always boots whichever kernel is newest. "" when there is none.
func EntryFor(entries []Entry, kernel string) string {
	var mine, own []Entry
	for _, e := range entries {
		if e.Kernel == kernel && !e.Recovery {
			mine = append(mine, e)
			last := e.Path[strings.LastIndex(e.Path, ">")+1:]
			if !strings.Contains(last, "-simple-") {
				own = append(own, e)
			}
		}
	}
	switch {
	case len(own) > 0:
		return own[0].Path
	case len(mine) > 0:
		return mine[0].Path
	}
	return ""
}

// readText is a file's text, bytes that aren't UTF-8 replaced (Python's errors="replace").
func readText(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return strings.ToValidUTF8(string(b), "�"), true
}

// ReadGrubenv is GRUB's environment file's settings.
func ReadGrubenv(path string) map[string]string {
	out := map[string]string{}
	text, ok := readText(path)
	if !ok {
		return out
	}
	for _, line := range pystr.SplitLines(text, false) {
		if strings.Contains(line, "=") && !strings.HasPrefix(line, "#") {
			k, v, _ := strings.Cut(line, "=")
			out[k] = v
		}
	}
	return out
}

var saveDefaultRE = regexp.MustCompile(`(?m)^\s*savedefault\s*$`)

// GrubProblems is what keeps GRUB from trying a kernel once: no grub.cfg, a grub.cfg not
// written with the saved default and one-time entries (setup's GRUB_DEFAULT=saved), no
// grubenv. text nil reads w.GrubCfg.
func GrubProblems(w Where, text *string) []string {
	if text == nil {
		t, ok := readText(w.GrubCfg)
		if !ok {
			return []string{"this machine doesn't start with GRUB (" + w.GrubCfg + " isn't there), so a new kernel can't be tried once"}
		}
		text = &t
	}
	out := []string{}
	if !strings.Contains(*text, `set default="${saved_entry}"`) {
		out = append(out, "GRUB doesn't boot the saved default (GRUB_DEFAULT=saved isn't in effect: run dev upgrade)")
	}
	if !strings.Contains(*text, "next_entry") {
		out = append(out, "GRUB can't boot an entry once (its configuration has no next_entry)")
	}
	if saveDefaultRE.MatchString(*text) {
		out = append(out, "GRUB saves whichever entry boots (GRUB_SAVEDEFAULT=true), so a failed kernel would stay")
	}
	if !isFile(w.Grubenv) {
		out = append(out, "GRUB has no environment file ("+w.Grubenv+") to keep the saved default")
	}
	return out
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ------------------------------------------------------------------ apt

// Update is one package with a newer version in Debian's lists.
type Update struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Current  string `json:"current"`
	Security bool   `json:"security"`
}

var upgradableRE = regexp.MustCompile(`^([^/\s]+)/(\S+) (\S+) \S+ \[upgradable from: ([^\]]+)\]`)

// ParseUpgradable reads apt list --upgradable's lines: name, the new and the installed
// version, and whether it comes from Debian's security archive.
func ParseUpgradable(text string) []Update {
	out := []Update{}
	for _, line := range pystr.SplitLines(text, false) {
		if m := upgradableRE.FindStringSubmatch(pystr.Strip(line)); m != nil {
			out = append(out, Update{Name: m[1], Version: m[3], Current: m[4], Security: strings.Contains(m[2], "-security")})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Security != out[j].Security {
			return out[i].Security
		}
		return out[i].Name < out[j].Name
	})
	return out
}
