// Package scans keeps each person's last scans on the machine.
//
// Where they are kept: Dir/<folder>/scan-YYYYMMDD-HHMMSS.<pdf|jpg|png>, where <folder> is
// Folder(login). Dir is /var/lib/tinyguy/scans, which systemd makes for the dashboard's
// account (tinyguy-dashboard.service's StateDirectory, mode 700). The dashboard writes the
// files (folders 700, files 600, each written to a temporary file and renamed) and keeps
// the newest Keep of each person. Revoking a person removes their folder (the account
// helper, RemovePerson).
//
// Nothing here follows a symbolic link: a folder or file that is one is refused, and a
// file name that isn't exactly the pattern is refused.
package scans

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// Dir is the folder of everyone's kept scans.
var Dir = env("TINYGUY_SCANS", "/var/lib/tinyguy/scans")

// Keep is how many scans are kept for each person.
const Keep = 5

// NameRE is a kept scan's file name.
var NameRE = regexp.MustCompile(`^scan-[0-9]{8}-[0-9]{6}\.(pdf|jpg|png)$`)

var folderRE = regexp.MustCompile(`^[a-z0-9@._-]{1,200}$`)

// Formats are the file extensions, their scan format and content type.
var Formats = map[string][2]string{"pdf": {"pdf", "application/pdf"}, "jpg": {"jpeg", "image/jpeg"},
	"png": {"png", "image/png"}}

// ErrName is a file or folder name that isn't a kept scan's.
var ErrName = errors.New("no such scan")

// Scan is one kept scan.
type Scan struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Time   int64  `json:"time"` // when it was kept, Unix seconds
	Format string `json:"format"`
	Login  string `json:"login,omitempty"`  // All only
	Folder string `json:"folder,omitempty"` // All only
}

// Folder is login's folder name: the login in lower case, each byte other than a-z, 0-9,
// "@", "-" and "." (except a leading ".") written as "_" and two hex digits. Different
// logins give different folders, and Login reverses it. "" when login is empty or too long.
func Folder(login string) string {
	var b strings.Builder
	for i, c := range []byte(strings.ToLower(login)) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '@', c == '-', c == '.' && i > 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "_%02x", c)
		}
	}
	f := b.String()
	if f == "" || len(f) > 200 {
		return ""
	}
	return f
}

// Login is the login a folder name is for, or "" when f isn't exactly a Folder name.
func Login(f string) string {
	if !folderRE.MatchString(f) {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		if f[i] != '_' {
			b.WriteByte(f[i])
			continue
		}
		if i+2 >= len(f) {
			return ""
		}
		n, err := strconv.ParseUint(f[i+1:i+3], 16, 8)
		if err != nil {
			return ""
		}
		b.WriteByte(byte(n))
		i += 2
	}
	login := b.String()
	if Folder(login) != f {
		return ""
	}
	return login
}

// ValidFolder says whether f is exactly some login's folder name.
func ValidFolder(f string) bool { return Login(f) != "" }

// realDir is path when it is a folder and not a symbolic link; made (mode 700) when
// missing and make is true. ok is false when it is missing and make is false.
func realDir(path string, mk bool) (bool, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if !mk {
			return false, nil
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			return false, err
		}
		fi, err = os.Lstat(path)
	}
	if err != nil {
		return false, err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%s isn't a folder", path)
	}
	return true, nil
}

// personDir is folder's path, checked; ok is false when it doesn't exist (and mk is false).
func personDir(folder string, mk bool) (string, bool, error) {
	if !ValidFolder(folder) {
		return "", false, ErrName
	}
	if ok, err := realDir(Dir, mk); !ok || err != nil {
		return "", false, err
	}
	p := filepath.Join(Dir, folder)
	ok, err := realDir(p, mk)
	return p, ok, err
}

// Save keeps data as login's scan name (written to a temporary file, mode 600, then
// renamed), then deletes their scans older than the newest Keep.
func Save(login, name string, data []byte) error {
	if !NameRE.MatchString(name) {
		return ErrName
	}
	folder := Folder(login)
	p, _, err := personDir(folder, true)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(p, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // gone after the rename; left behind only when something failed
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(p, name)); err != nil {
		return err
	}
	return prune(folder)
}

func prune(folder string) error {
	list, err := List(folder)
	if err != nil {
		return err
	}
	p := filepath.Join(Dir, folder)
	for _, s := range list[min(len(list), Keep):] {
		if err := os.Remove(filepath.Join(p, s.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// List is the scans kept in folder, newest first ([] when there are none). Anything that
// isn't a regular file with a kept scan's name is left out.
func List(folder string) ([]Scan, error) {
	p, ok, err := personDir(folder, false)
	if err != nil || !ok {
		return []Scan{}, err
	}
	ents, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	out := []Scan{}
	for _, e := range ents {
		if !NameRE.MatchString(e.Name()) || !e.Type().IsRegular() {
			continue
		}
		fi, err := e.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		ext := e.Name()[strings.LastIndexByte(e.Name(), '.')+1:]
		out = append(out, Scan{Name: e.Name(), Size: fi.Size(), Time: fi.ModTime().Unix(), Format: Formats[ext][0]})
	}
	sort.Slice(out, func(i, j int) bool { // the name holds when it was scanned
		if out[i].Name != out[j].Name {
			return out[i].Name > out[j].Name
		}
		return out[i].Time > out[j].Time
	})
	return out, nil
}

// All is every person's kept scans, newest first, each with its login and folder.
func All() ([]Scan, error) {
	if ok, err := realDir(Dir, false); err != nil || !ok {
		return []Scan{}, err
	}
	ents, err := os.ReadDir(Dir)
	if err != nil {
		return nil, err
	}
	out := []Scan{}
	for _, e := range ents {
		login := Login(e.Name())
		if login == "" || !e.IsDir() {
			continue
		}
		list, err := List(e.Name())
		if err != nil {
			continue // one person's folder that can't be read doesn't hide the others
		}
		for _, s := range list {
			s.Login, s.Folder = login, e.Name()
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { // the name holds when it was scanned
		if out[i].Name != out[j].Name {
			return out[i].Name > out[j].Name
		}
		return out[i].Time > out[j].Time
	})
	return out, nil
}

// Open is the contents of folder's scan name and its content type.
func Open(folder, name string) ([]byte, string, error) {
	if !NameRE.MatchString(name) {
		return nil, "", ErrName
	}
	p, ok, err := personDir(folder, false)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", ErrName
	}
	f, err := os.OpenFile(filepath.Join(p, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) {
			return nil, "", ErrName
		}
		return nil, "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	if !fi.Mode().IsRegular() {
		return nil, "", ErrName
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, "", err
	}
	return data, Formats[name[strings.LastIndexByte(name, '.')+1:]][1], nil
}

// Delete deletes folder's scan name (ErrName when there is no such scan).
func Delete(folder, name string) error {
	if !NameRE.MatchString(name) {
		return ErrName
	}
	p, ok, err := personDir(folder, false)
	if err != nil {
		return err
	}
	if !ok {
		return ErrName
	}
	f := filepath.Join(p, name)
	fi, err := os.Lstat(f)
	if errors.Is(err, os.ErrNotExist) {
		return ErrName
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return ErrName
	}
	return os.Remove(f)
}

// RemovePerson removes login's kept scans and their folder (nothing to do when there are
// none). A symbolic link in its place is removed, not followed.
func RemovePerson(login string) (int, error) {
	folder := Folder(login)
	if folder == "" {
		return 0, ErrName
	}
	p := filepath.Join(Dir, folder)
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return 0, os.Remove(p)
	}
	n := 0
	if list, err := List(folder); err == nil {
		n = len(list)
	}
	return n, os.RemoveAll(p)
}

// Stamp is a scan's file name for a scan at t in format (pdf, jpeg, png).
func Stamp(t time.Time, format string) string {
	ext := format
	if format == "jpeg" {
		ext = "jpg"
	}
	return t.Format("scan-20060102-150405.") + ext
}
