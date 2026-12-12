package scans

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func useDir(t *testing.T) string {
	t.Helper()
	old := Dir
	Dir = filepath.Join(t.TempDir(), "scans")
	t.Cleanup(func() { Dir = old })
	return Dir
}

func names(list []Scan) []string {
	out := []string{}
	for _, s := range list {
		out = append(out, s.Name)
	}
	return out
}

func TestFolder(t *testing.T) {
	for login, want := range map[string]string{
		"pat@example.com": "pat@example.com",
		"Pat@Example.com": "pat@example.com",
		"a_b+c@x.org":     "a_5fb_2bc@x.org",
		"../etc":          "_2e._2fetc",
		".hidden":         "_2ehidden",
		"":                "",
	} {
		if got := Folder(login); got != want {
			t.Errorf("Folder(%q) = %q, want %q", login, got, want)
		}
	}
	if Login("a_5fb_2bc@x.org") != "a_b+c@x.org" || Login("pat@example.com") != "pat@example.com" {
		t.Fatal("Login doesn't reverse Folder")
	}
	for _, bad := range []string{"", ".", "..", "../x", "a/b", "Pat@x", "_2E", "_2", "a_zz", "_61", ".x", "x\x00"} {
		if ValidFolder(bad) {
			t.Errorf("%q is a folder", bad)
		}
	}
}

func TestNames(t *testing.T) {
	for _, good := range []string{"scan-20261212-101010.pdf", "scan-20261212-101010.jpg", "scan-20261212-101010.png"} {
		if !NameRE.MatchString(good) {
			t.Error(good)
		}
	}
	for _, bad := range []string{"", "scan-20261212-101010.jpeg", "../scan-20261212-101010.pdf", "scan-20261212-101010.pdf/",
		"scan-2026121-101010.pdf", ".tmp-1", "scan-20261212-101010.pdf\n", "x/scan-20261212-101010.pdf"} {
		if NameRE.MatchString(bad) {
			t.Error(bad)
		}
	}
	if Stamp(time.Date(2026, 12, 12, 9, 8, 7, 0, time.Local), "jpeg") != "scan-20261212-090807.jpg" {
		t.Fatal(Stamp(time.Now(), "jpeg"))
	}
}

func TestSaveKeepsTheNewestFive(t *testing.T) {
	d := useDir(t)
	for i := 1; i <= 7; i++ {
		if err := Save("pat@example.com", fmt.Sprintf("scan-20261212-10100%d.pdf", i), []byte("%PDF"+fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	list, err := List("pat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"scan-20261212-101007.pdf", "scan-20261212-101006.pdf", "scan-20261212-101005.pdf",
		"scan-20261212-101004.pdf", "scan-20261212-101003.pdf"}
	if !reflect.DeepEqual(names(list), want) || list[0].Size != 5 || list[0].Format != "pdf" {
		t.Fatal(list)
	}
	ents, _ := os.ReadDir(filepath.Join(d, "pat@example.com"))
	if len(ents) != 5 {
		t.Fatal("left behind", ents)
	}
	for _, p := range []string{d, filepath.Join(d, "pat@example.com")} {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o700 {
			t.Fatal(p, fi.Mode())
		}
	}
	if fi, _ := os.Stat(filepath.Join(d, "pat@example.com", want[0])); fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
	if err := Save("pat@example.com", "../x.pdf", nil); !errors.Is(err, ErrName) {
		t.Fatal(err)
	}
}

func TestListLeavesOutOthers(t *testing.T) {
	d := useDir(t)
	Save("pat@example.com", "scan-20261212-101001.png", []byte("png"))
	p := filepath.Join(d, "pat@example.com")
	os.WriteFile(filepath.Join(p, "notes.txt"), []byte("x"), 0o600)
	os.Mkdir(filepath.Join(p, "scan-20261212-101002.pdf"), 0o700)
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("secret"), 0o600)
	os.Symlink(secret, filepath.Join(p, "scan-20261212-101003.pdf"))
	list, _ := List("pat@example.com")
	if !reflect.DeepEqual(names(list), []string{"scan-20261212-101001.png"}) || list[0].Format != "png" {
		t.Fatal(list)
	}
	if _, _, err := Open("pat@example.com", "scan-20261212-101003.pdf"); !errors.Is(err, ErrName) {
		t.Fatal("a symbolic link is followed", err)
	}
	if err := Delete("pat@example.com", "scan-20261212-101003.pdf"); !errors.Is(err, ErrName) {
		t.Fatal(err)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatal(err)
	}
	// a person's folder that is a symbolic link is refused
	os.Symlink(p, filepath.Join(d, "x@example.com"))
	if _, err := List("x@example.com"); err == nil {
		t.Fatal("followed")
	}
	if err := Save("x@example.com", "scan-20261212-101004.pdf", nil); err == nil {
		t.Fatal("followed")
	}
	if list, _ := List("nobody@example.com"); len(list) != 0 {
		t.Fatal(list)
	}
}

func TestOpenDeleteAll(t *testing.T) {
	useDir(t)
	if list, err := All(); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	Save("pat@example.com", "scan-20261212-101001.jpg", []byte("jpg"))
	Save("alice@example.com", "scan-20261212-101002.pdf", []byte("%PDF"))
	data, ctype, err := Open("pat@example.com", "scan-20261212-101001.jpg")
	if err != nil || string(data) != "jpg" || ctype != "image/jpeg" {
		t.Fatal(data, ctype, err)
	}
	if _, _, err := Open("alice@example.com", "scan-20261212-101001.jpg"); !errors.Is(err, ErrName) {
		t.Fatal(err)
	}
	if _, _, err := Open("../pat@example.com", "scan-20261212-101001.jpg"); !errors.Is(err, ErrName) {
		t.Fatal(err)
	}
	all, _ := All()
	if len(all) != 2 || all[0].Login != "alice@example.com" || all[0].Folder != "alice@example.com" || all[1].Login != "pat@example.com" {
		t.Fatal(all)
	}
	if err := Delete("pat@example.com", "scan-20261212-101001.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := Delete("pat@example.com", "scan-20261212-101001.jpg"); !errors.Is(err, ErrName) {
		t.Fatal(err)
	}
	if n, err := RemovePerson("Alice@example.com"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, err := RemovePerson("alice@example.com"); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if all, _ := All(); len(all) != 0 {
		t.Fatal(all)
	}
}
