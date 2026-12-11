// Package pwd reads the account and group databases the way the Python's pwd and grp
// modules are used here: /etc/passwd and /etc/group (Tiny Guy's machines keep accounts in
// files; there is no NSS lookup). Tests point PasswdFile and GroupFile at their own files.
package pwd

import (
	"bufio"
	"errors"
	"os"
	"strconv"
	"strings"
)

var (
	PasswdFile = "/etc/passwd"
	GroupFile  = "/etc/group"
)

// ErrNotFound is KeyError: no such account or group.
var ErrNotFound = errors.New("not found")

// Passwd is one /etc/passwd entry.
type Passwd struct {
	Name  string
	UID   int
	GID   int
	Gecos string
	Dir   string
	Shell string
}

// Group is one /etc/group entry.
type Group struct {
	Name string
	GID  int
	Mem  []string
}

func lines(path string) ([][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out [][]string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
			continue
		}
		out = append(out, strings.Split(line, ":"))
	}
	return out, sc.Err()
}

// All is pwd.getpwall().
func All() ([]Passwd, error) {
	rows, err := lines(PasswdFile)
	if err != nil {
		return nil, err
	}
	var out []Passwd
	for _, f := range rows {
		if len(f) < 7 {
			continue
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, Passwd{f[0], uid, gid, f[4], f[5], f[6]})
	}
	return out, nil
}

// ByName is pwd.getpwnam(name); ErrNotFound when there is none.
func ByName(name string) (Passwd, error) {
	all, err := All()
	if err != nil {
		return Passwd{}, err
	}
	for _, p := range all {
		if p.Name == name {
			return p, nil
		}
	}
	return Passwd{}, ErrNotFound
}

// ByUID is pwd.getpwuid(uid).
func ByUID(uid int) (Passwd, error) {
	all, err := All()
	if err != nil {
		return Passwd{}, err
	}
	for _, p := range all {
		if p.UID == uid {
			return p, nil
		}
	}
	return Passwd{}, ErrNotFound
}

// Exists is account_exists: is there an account called name?
func Exists(name string) bool {
	_, err := ByName(name)
	return err == nil
}

// Groups is grp.getgrall().
func Groups() ([]Group, error) {
	rows, err := lines(GroupFile)
	if err != nil {
		return nil, err
	}
	var out []Group
	for _, f := range rows {
		if len(f) < 4 {
			continue
		}
		gid, err := strconv.Atoi(f[2])
		if err != nil {
			continue
		}
		var mem []string
		for _, m := range strings.Split(f[3], ",") {
			if m != "" {
				mem = append(mem, m)
			}
		}
		out = append(out, Group{f[0], gid, mem})
	}
	return out, nil
}

// GroupByGID is grp.getgrgid(gid).
func GroupByGID(gid int) (Group, error) {
	all, err := Groups()
	if err != nil {
		return Group{}, err
	}
	for _, g := range all {
		if g.GID == gid {
			return g, nil
		}
	}
	return Group{}, ErrNotFound
}

// GroupByName is grp.getgrnam(name).
func GroupByName(name string) (Group, error) {
	all, err := Groups()
	if err != nil {
		return Group{}, err
	}
	for _, g := range all {
		if g.Name == name {
			return g, nil
		}
	}
	return Group{}, ErrNotFound
}

// Supplementary is [g.gr_gid for g in grp.getgrall() if name in g.gr_mem]: the groups that
// list name as a member (as_user's extra groups).
func Supplementary(name string) []int {
	all, _ := Groups()
	var out []int
	for _, g := range all {
		for _, m := range g.Mem {
			if m == name {
				out = append(out, g.GID)
				break
			}
		}
	}
	return out
}

// GroupList is os.getgrouplist(name, gid): gid first, then the groups that list name.
func GroupList(name string, gid int) []int {
	out := []int{gid}
	for _, g := range Supplementary(name) {
		if g != gid {
			out = append(out, g)
		}
	}
	return out
}
